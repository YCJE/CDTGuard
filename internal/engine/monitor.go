package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/store"
)

// runMonitorPool fetches CDT traffic and ECS status for one pool, persists the
// sample and evaluates the guard policy. Pool lock serializes it with actions.
func (e *Engine) runMonitorPool(ctx context.Context, job domain.Job, source string) (string, error) {
	poolID := job.PoolID
	pool, err := e.store.GetPool(ctx, poolID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "流量池已删除，跳过", nil
		}
		return "", err
	}
	unlock := e.poolLock(pool.ID)
	defer unlock()

	pool, err = e.store.GetPool(ctx, poolID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "流量池已删除，跳过", nil
		}
		return "", err
	}
	settings, err := e.store.GetSettings(ctx)
	if err != nil {
		return "", err
	}
	now := e.now()
	oldRT, hasRT, err := e.store.GetPoolRuntime(ctx, pool.ID)
	if err != nil {
		return "", err
	}
	_ = e.store.MarkPoolAttempt(ctx, pool.ID, now)
	acc, err := e.store.GetAccount(ctx, pool.AccountID)
	if err != nil {
		return "", err
	}
	cred := aliyun.Credentials{SiteType: acc.SiteType, AccessKeyID: acc.AccessKeyID, AccessKeySecret: acc.AccessKeySecret}

	traffic, err := e.provider.GetTraffic(ctx, cred, pool.Scope)
	if err != nil {
		e.handlePoolFailure(ctx, settings, pool, acc, oldRT, hasRT, now, err)
		return "", fmt.Errorf("CDT 流量查询失败: %w", err)
	}
	fetchedAt := traffic.FetchedAt
	if fetchedAt.IsZero() {
		fetchedAt = now
	}
	month := fetchedAt.In(domain.BillingZone).Format("2006-01")
	percentage := usagePercent(traffic.UsedGB, pool.QuotaGB)

	// Cumulative monthly CDT usage only resets at the billing month boundary.
	// Never overwrite a newer snapshot with an out-of-order sample, and reject
	// implausible mid-month collapses (for example a transient empty upstream
	// page) so bogus low readings cannot clear IsStale or disarm the guard.
	if hasRT && oldRT.BillingMonth == month {
		if oldRT.FetchedAt != nil && fetchedAt.Before(*oldRT.FetchedAt) {
			return fmt.Sprintf("忽略较旧的流量样本（当前 %.2fGB 保持不变）", oldRT.UsedGB), nil
		}
		if oldRT.UsedGB >= 2 && traffic.UsedGB < oldRT.UsedGB*0.5 {
			cause := fmt.Errorf("CDT 用量在同账期内异常回落（%.2fGB -> %.2fGB），疑似上游异常数据，已保留原保护状态", oldRT.UsedGB, traffic.UsedGB)
			e.handlePoolFailure(ctx, settings, pool, acc, oldRT, hasRT, now, cause)
			return "", cause
		}
	}

	wasStale := oldRT.StaleNotified || oldRT.IsStale
	prevMonth := oldRT.BillingMonth
	if err = e.store.SavePoolSample(ctx, pool.ID, month, traffic.UsedGB, percentage, fetchedAt, traffic.ByRegion, source); err != nil {
		return "", err
	}
	_ = e.store.UpdateAccountHealth(ctx, acc.ID, &now, "")

	// Refresh instance status before guard evaluation so decisions use current state.
	instances, err := e.store.ListInstances(ctx)
	if err != nil {
		return "", err
	}
	poolInstances := make([]domain.Instance, 0, len(instances))
	for _, inst := range instances {
		if inst.PoolID == pool.ID {
			poolInstances = append(poolInstances, inst)
		}
	}
	statuses := e.refreshPoolInstances(ctx, acc, poolInstances, now)

	newRT := domain.PoolRuntime{
		PoolID: pool.ID, BillingMonth: month, UsedGB: traffic.UsedGB, Percentage: percentage,
		SampledAt: &fetchedAt, FetchedAt: &fetchedAt, ByRegion: traffic.ByRegion, IsStale: false,
	}

	if wasStale {
		e.emitEvent(ctx, &settings, domain.Event{Type: "data_recovered", Severity: "info", Title: "流量数据已恢复",
			Message: fmt.Sprintf("流量池 %s 已恢复成功获取流量数据。", pool.Name), PoolID: pool.ID}, true)
	}

	// Month rollover: resolve previous latch and optionally auto-recover instances.
	if prevMonth != "" && prevMonth < month {
		e.handleMonthRollover(ctx, &settings, pool, poolInstances, statuses, prevMonth, month, now)
	}

	e.evaluateGuard(ctx, &settings, pool, newRT, poolInstances, statuses, now, settings.GuardIntervalSec)

	return fmt.Sprintf("流量 %.2fGB / %.2fGB (%.2f%%)", traffic.UsedGB, pool.QuotaGB, percentage), nil
}

func (e *Engine) handlePoolFailure(ctx context.Context, settings domain.Settings, pool domain.TrafficPool, acc domain.CloudAccount, oldRT domain.PoolRuntime, hasRT bool, now time.Time, cause error) {
	month := now.In(domain.BillingZone).Format("2006-01")
	stale := true
	if hasRT && !oldRT.IsStale && oldRT.FetchedAt != nil && oldRT.BillingMonth == month {
		age := now.Sub(*oldRT.FetchedAt)
		limit := time.Duration(settings.GuardIntervalSec) * time.Second * 3
		if limit < 15*time.Minute {
			limit = 15 * time.Minute
		}
		if age < 0 {
			age = 0
		}
		if age <= limit {
			stale = false
		}
	}
	notified := oldRT.StaleNotified
	if stale && !notified {
		e.emitEvent(ctx, &settings, domain.Event{
			Type: "data_stale", Severity: "warning", Title: "流量数据已过期",
			Message: fmt.Sprintf("流量池 %s 无法获取最新流量数据：%s。保护策略在数据恢复前不会自动开机。", pool.Name, cause.Error()),
			PoolID:  pool.ID, Fields: map[string]string{"流量池": pool.Name, "错误": cause.Error()},
		}, true)
		notified = true
	}
	_ = e.store.SavePoolFailure(ctx, pool.ID, now, cause.Error(), stale, notified)
	// Do not touch verified_at on failure: a sibling pool of the same account may
	// have succeeded more recently, and failure is not a credential verification.
	_ = e.store.UpdateAccountHealth(ctx, acc.ID, nil, cause.Error())
}

func (e *Engine) refreshPoolInstances(ctx context.Context, acc domain.CloudAccount, instances []domain.Instance, now time.Time) map[int64]string {
	statuses := make(map[int64]string, len(instances))
	if len(instances) == 0 {
		return statuses
	}
	byRegion := map[string][]domain.Instance{}
	for _, inst := range instances {
		byRegion[inst.RegionID] = append(byRegion[inst.RegionID], inst)
	}
	cred := aliyun.Credentials{SiteType: acc.SiteType, AccessKeyID: acc.AccessKeyID, AccessKeySecret: acc.AccessKeySecret}
	for region, list := range byRegion {
		ids := make([]string, 0, len(list))
		for _, inst := range list {
			ids = append(ids, inst.InstanceID)
		}
		infos, err := e.provider.GetInstances(ctx, cred, region, ids)
		infoByID := map[string]aliyun.InstanceInfo{}
		if err == nil {
			for _, info := range infos {
				infoByID[info.InstanceID] = info
			}
		}
		for _, inst := range list {
			rt, ok, rtErr := e.store.GetInstanceRuntime(ctx, inst.ID)
			if rtErr != nil {
				continue
			}
			if !ok {
				rt = domain.InstanceRuntime{InstanceID: inst.ID, Status: domain.StatusUnknown}
			}
			if err != nil {
				rt.LastError = "status refresh failed: " + err.Error()
				_ = e.store.SaveInstanceRuntime(ctx, rt)
				statuses[inst.ID] = rt.Status
				continue
			}
			info, found := infoByID[inst.InstanceID]
			if !found {
				rt.LastError = "instance not found in DescribeInstances"
				_ = e.store.SaveInstanceRuntime(ctx, rt)
				statuses[inst.ID] = rt.Status
				continue
			}
			rt.Status = info.Status
			rt.StatusUpdatedAt = &now
			clearKeepAlive := false
			if rt.Status == domain.StatusRunning {
				clearKeepAlive = rt.KeepAliveFailures != 0 || rt.KeepAliveNextAt != nil
				rt.KeepAliveFailures = 0
				rt.KeepAliveNextAt = nil
				if inst.GuardStoppedMonth != "" {
					_ = e.store.SetGuardStoppedMonth(ctx, inst.ID, "")
				}
			}
			rt.InstanceType = info.InstanceType
			rt.ChargeType = info.ChargeType
			rt.InternetChargeType = info.InternetChargeType
			rt.NetworkType = info.NetworkType
			rt.CDTEligible = info.CDTEligible
			rt.EligibilityReason = info.EligibilityReason
			if rt.PublicIP != info.PublicIP || rt.PublicIPv6 != info.PublicIPv6 || rt.IPUpdatedAt == nil {
				rt.PublicIP = info.PublicIP
				rt.PublicIPv6 = info.PublicIPv6
				rt.IPUpdatedAt = &now
			}
			rt.LastError = ""
			_ = e.store.SaveInstanceRuntime(ctx, rt)
			if clearKeepAlive {
				_ = e.store.UpdateKeepAliveState(ctx, inst.ID, 0, nil)
			}
			statuses[inst.ID] = rt.Status
		}
	}
	return statuses
}

func (e *Engine) handleMonthRollover(ctx context.Context, settings *domain.Settings, pool domain.TrafficPool, instances []domain.Instance, statuses map[int64]string, prevMonth, month string, now time.Time) {
	if prevLatch, ok, _ := e.store.GetLatch(ctx, pool.ID, prevMonth); ok && (prevLatch.State == domain.LatchActive || prevLatch.State == domain.LatchOverridden) {
		_ = e.store.SetLatchState(ctx, pool.ID, prevMonth, domain.LatchResolved, "month_rollover")
	}
	e.emitEvent(ctx, settings, domain.Event{Type: "month_rollover", Severity: "info", Title: "进入新账期",
		Message: fmt.Sprintf("流量池 %s 已进入 %s 账期，上一账期熔断锁存已解除。", pool.Name, month),
		PoolID:  pool.ID, Fields: map[string]string{"流量池": pool.Name, "新账期": month, "自动恢复": map[bool]string{true: "开启", false: "关闭"}[pool.AutoRecover]}}, false)
	if !pool.AutoRecover {
		return
	}
	for _, inst := range instances {
		if !autoRecoverEligible(inst, pool, month) {
			continue
		}
		if st := statuses[inst.ID]; st == domain.StatusRunning || st == domain.StatusStarting {
			continue
		}
		if err := e.enqueueAutoRecover(ctx, pool, inst, month, now); err != nil {
			e.logger.Error("enqueue auto recover failed", "instance_id", inst.ID, "error", err)
		}
	}
}

// autoRecoverEligible reports whether an instance is still stopped due to a guard
// stop from an earlier billing month and has not been manually held or recovered.
func autoRecoverEligible(inst domain.Instance, pool domain.TrafficPool, month string) bool {
	return pool.AutoRecover && !inst.ManualHold && inst.GuardStoppedMonth != "" && inst.GuardStoppedMonth < month
}

// enqueueAutoRecover queues an auto-recovery start, throttled to one attempt per
// 15-minute bucket per instance. Bucketed UniqueKey deduplicates concurrent
// enqueues atomically in SQLite without permanently consuming a monthly key when
// an attempt is skipped (still stopping, stale data) or fails transiently.
func (e *Engine) enqueueAutoRecover(ctx context.Context, pool domain.TrafficPool, inst domain.Instance, month string, now time.Time) error {
	if active, err := e.store.HasActiveJob(ctx, domain.JobInstanceAction, 0, 0, inst.ID); err != nil {
		return err
	} else if active {
		return nil
	}
	key := fmt.Sprintf("autorecover:%d:%s:%d", inst.ID, month, now.Unix()/900)
	payload, _ := json.Marshal(actionPayload{InstanceID: inst.ID, Action: domain.ActionStart, Source: domain.SourceAutoRecover})
	_, _, err := e.enqueue(ctx, domain.Job{Type: domain.JobInstanceAction, PoolID: pool.ID, InstanceID: inst.ID, Payload: string(payload), UniqueKey: key})
	return err
}

func (e *Engine) evaluateGuard(ctx context.Context, settings *domain.Settings, pool domain.TrafficPool, rt domain.PoolRuntime, instances []domain.Instance, statuses map[int64]string, now time.Time, intervalSec int) {
	if pool.GuardPaused || pool.GuardMode == domain.GuardModeOff || rt.UsedGB < 0 {
		return
	}
	month := rt.BillingMonth
	latch, hasLatch, _ := e.store.GetLatch(ctx, pool.ID, month)
	latched := hasLatch && latch.State == domain.LatchActive
	overridden := hasLatch && latch.State == domain.LatchOverridden

	// Warning line is notified once per pool per billing month.
	if pool.WarningGB > 0 && rt.UsedGB >= pool.WarningGB && (pool.StopGB <= 0 || rt.UsedGB < pool.StopGB) {
		key := fmt.Sprintf("warning:%d:%s", pool.ID, month)
		if claimed, err := e.store.ClaimActionEvent(ctx, key, pool.ID, 0, "warning", month, ""); err == nil && claimed {
			e.emitEvent(ctx, settings, domain.Event{Type: "guard_warning", Severity: "warning", Title: "流量预警",
				Message: fmt.Sprintf("流量池 %s 已用 %.2fGB，达到预警线 %.2fGB（%.2f%%）。", pool.Name, rt.UsedGB, pool.WarningGB, usagePercent(rt.UsedGB, pool.QuotaGB)),
				PoolID:  pool.ID, Fields: map[string]string{
					"流量池": pool.Name, "当前流量": fmt.Sprintf("%.2f GB", rt.UsedGB), "额度": fmt.Sprintf("%.2f GB", pool.QuotaGB),
					"预警线": fmt.Sprintf("%.2f GB", pool.WarningGB), "使用率": fmt.Sprintf("%.2f%%", usagePercent(rt.UsedGB, pool.QuotaGB)),
				}}, true)
		}
	}

	switch pool.GuardMode {
	case domain.GuardModeStop:
		if pool.StopGB <= 0 || rt.UsedGB < pool.StopGB {
			return
		}
		if overridden {
			return
		}
		if latched {
			e.enqueueGuardStops(ctx, pool, instances, statuses, month, now, intervalSec)
			return
		}
		newLatch, fresh, err := e.store.CreateLatch(ctx, pool.ID, month, rt.UsedGB)
		if err != nil {
			e.logger.Error("create guard latch failed", "pool_id", pool.ID, "error", err)
			return
		}
		if fresh {
			// Pool settings may have changed while this monitor cycle was
			// fetching traffic (config updates run without the pool lock). If
			// the latest configuration no longer calls for a latch, resolve the
			// one we just armed instead of leaving a stale latch behind.
			if latest, getErr := e.store.GetPool(ctx, pool.ID); getErr == nil {
				if latest.GuardPaused || latest.GuardMode != domain.GuardModeStop || latest.StopGB <= 0 || rt.UsedGB < latest.StopGB {
					_ = e.store.SetLatchState(ctx, pool.ID, month, domain.LatchResolved, "config_changed")
					return
				}
			} else if errors.Is(getErr, store.ErrNotFound) {
				return
			}
			e.emitEvent(ctx, settings, domain.Event{
				Type: "guard_triggered", Severity: "critical", Title: "流量达到停机线，触发熔断",
				Message: fmt.Sprintf("流量池 %s 已用 %.2fGB / %.2fGB（%.2f%%），达到停机线 %.2fGB，已触发熔断并锁存至本账期结束。",
					pool.Name, rt.UsedGB, pool.QuotaGB, usagePercent(rt.UsedGB, pool.QuotaGB), pool.StopGB),
				PoolID: pool.ID, Fields: map[string]string{
					"流量池": pool.Name, "当前流量": fmt.Sprintf("%.2f GB", rt.UsedGB), "额度": fmt.Sprintf("%.2f GB", pool.QuotaGB),
					"停机线": fmt.Sprintf("%.2f GB", pool.StopGB), "保护动作": "自动关机", "账期": month,
				},
			}, true)
		}
		_ = newLatch
		e.enqueueGuardStops(ctx, pool, instances, statuses, month, now, intervalSec)
	case domain.GuardModeNotifyOnly:
		if pool.StopGB <= 0 || rt.UsedGB < pool.StopGB {
			return
		}
		key := fmt.Sprintf("stop_line:%d:%s", pool.ID, month)
		if claimed, err := e.store.ClaimActionEvent(ctx, key, pool.ID, 0, "stop_line", month, ""); err == nil && claimed {
			e.emitEvent(ctx, settings, domain.Event{
				Type: "guard_stop_line", Severity: "warning", Title: "流量达到停机线（仅通知）",
				Message: fmt.Sprintf("流量池 %s 已用 %.2fGB，达到停机线 %.2fGB；当前保护模式为仅通知，未执行自动关机。", pool.Name, rt.UsedGB, pool.StopGB),
				PoolID:  pool.ID, Fields: map[string]string{
					"流量池": pool.Name, "当前流量": fmt.Sprintf("%.2f GB", rt.UsedGB), "停机线": fmt.Sprintf("%.2f GB", pool.StopGB),
				},
			}, true)
		}
	}
}

func (e *Engine) enqueueGuardStops(ctx context.Context, pool domain.TrafficPool, instances []domain.Instance, statuses map[int64]string, month string, now time.Time, intervalSec int) {
	if intervalSec < 60 {
		intervalSec = 60
	}
	bucket := now.Unix() / int64(intervalSec)
	for _, inst := range instances {
		if !inst.GuardAutoStop {
			continue
		}
		status := statuses[inst.ID]
		if status == domain.StatusStopped || status == domain.StatusStopping {
			continue
		}
		if active, _ := e.store.HasActiveJob(ctx, domain.JobInstanceAction, 0, 0, inst.ID); active {
			continue
		}
		key := fmt.Sprintf("guard_stop:%d:%s:%d:%d", pool.ID, month, inst.ID, bucket)
		payload, _ := json.Marshal(actionPayload{InstanceID: inst.ID, Action: domain.ActionStop, Source: domain.SourceGuard})
		if _, _, err := e.enqueue(ctx, domain.Job{Type: domain.JobInstanceAction, PoolID: pool.ID, InstanceID: inst.ID, Payload: string(payload), UniqueKey: key}); err != nil {
			e.logger.Error("enqueue guard stop failed", "instance_id", inst.ID, "error", err)
		}
	}
}
