package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/store"
)

type actionPayload struct {
	InstanceID int64  `json:"instance_id"`
	Action     string `json:"action"`
	Source     string `json:"source"`
	AllowStale bool   `json:"allow_stale,omitempty"`
	Override   bool   `json:"override,omitempty"`
}

type BatchSettings struct {
	StopMode         *string `json:"stop_mode,omitempty"`
	GuardAutoStop    *bool   `json:"guard_auto_stop,omitempty"`
	KeepAliveEnabled *bool   `json:"keepalive_enabled,omitempty"`
	ScheduleEnabled  *bool   `json:"schedule_enabled,omitempty"`
	ScheduleMode     *string `json:"schedule_mode,omitempty"`
	StartTime        *string `json:"start_time,omitempty"`
	StopTime         *string `json:"stop_time,omitempty"`
	StartCron        *string `json:"start_cron,omitempty"`
	StopCron         *string `json:"stop_cron,omitempty"`
}

type BatchRequest struct {
	Action      string         `json:"action"`
	InstanceIDs []int64        `json:"instance_ids"`
	Confirm     bool           `json:"confirm"`
	Settings    *BatchSettings `json:"settings,omitempty"`
}

type BatchItemResult struct {
	InstanceID int64  `json:"instance_id"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Message    string `json:"message"`
}

type BatchResult struct {
	Action  string            `json:"action"`
	Items   []BatchItemResult `json:"items"`
	Summary struct {
		Completed int `json:"completed"`
		Skipped   int `json:"skipped"`
		Failed    int `json:"failed"`
	} `json:"summary"`
}

// EnqueueInstanceAction validates the current snapshot and enqueues a manual action.
func (e *Engine) EnqueueInstanceAction(ctx context.Context, instanceID int64, action string, allowStale bool) (domain.Job, error) {
	action = strings.ToLower(strings.TrimSpace(action))
	if action != domain.ActionStart && action != domain.ActionStop {
		return domain.Job{}, &ActionError{Code: "invalid_action", Message: "动作必须是 start 或 stop"}
	}
	inst, err := e.store.GetInstance(ctx, instanceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.Job{}, &ActionError{Code: "not_found", Message: "实例不存在"}
		}
		return domain.Job{}, err
	}
	e.actionMu.Lock()
	defer e.actionMu.Unlock()
	if active, ok, err := e.store.FindActiveJob(ctx, domain.JobInstanceAction, 0, 0, instanceID); err != nil {
		return domain.Job{}, err
	} else if ok {
		var pending actionPayload
		// Only reuse an identical manual request (double-click idempotency).
		// Automatic jobs have different side effects (manual_hold, allow_stale),
		// so they must not be returned as if a manual action had been accepted.
		sameRequest := json.Unmarshal([]byte(active.Payload), &pending) == nil &&
			strings.EqualFold(pending.Action, action) &&
			pending.Source == domain.SourceManual
		if sameRequest && action == domain.ActionStart && pending.AllowStale != allowStale {
			sameRequest = false
		}
		if sameRequest {
			return active, nil
		}
		// A different action/job is already queued/running for this instance;
		// never hand back an unrelated job as if the requested action succeeded.
		return domain.Job{}, &ActionError{Code: "instance_action_pending", Message: "该实例有其它动作正在执行，请稍后再试"}
	}
	if inBatch, err := e.instanceInActiveBatch(ctx, instanceID); err != nil {
		return domain.Job{}, err
	} else if inBatch {
		return domain.Job{}, &ActionError{Code: "instance_action_pending", Message: "该实例正在执行批量任务，请稍后再试"}
	}
	rt, _, err := e.store.GetInstanceRuntime(ctx, instanceID)
	if err != nil {
		return domain.Job{}, err
	}
	if rt.Status == domain.StatusStarting || rt.Status == domain.StatusStopping {
		return domain.Job{}, &ActionError{Code: "instance_transitioning", Message: fmt.Sprintf("实例正在%s，请稍后再试", map[string]string{domain.StatusStarting: "启动", domain.StatusStopping: "停止"}[rt.Status])}
	}
	if action == domain.ActionStart {
		if rt.Status == domain.StatusRunning {
			return domain.Job{}, &ActionError{Code: "already_running", Message: "实例已经在运行"}
		}
		pool, err := e.store.GetPool(ctx, inst.PoolID)
		if err != nil {
			return domain.Job{}, err
		}
		settings, err := e.store.GetSettings(ctx)
		if err != nil {
			return domain.Job{}, err
		}
		month := e.now().In(domain.BillingZone).Format("2006-01")
		if latch, ok, _ := e.store.GetLatch(ctx, pool.ID, month); ok && latch.State == domain.LatchActive {
			return domain.Job{}, &ActionError{Code: "guard_latched", Message: "流量熔断锁存中，请先解除熔断或选择本月放行"}
		}
		poolRT, _, _ := e.store.GetPoolRuntime(ctx, pool.ID)
		if poolIsStale(poolRT, e.now(), settings.GuardIntervalSec) && !allowStale {
			return domain.Job{}, &ActionError{Code: "data_stale_confirmation_required", Message: "流量数据已过期，需确认后才能手动开机"}
		}
	}
	payload, _ := json.Marshal(actionPayload{InstanceID: instanceID, Action: action, Source: domain.SourceManual, AllowStale: allowStale})
	job, _, err := e.enqueue(ctx, domain.Job{Type: domain.JobInstanceAction, PoolID: inst.PoolID, InstanceID: inst.ID, Payload: string(payload)})
	return job, err
}

// instanceInActiveBatch reports whether a queued/running start/stop batch
// includes the instance. Manual actions are rejected to avoid ordering races
// between a batch item and a single-instance job.
func (e *Engine) instanceInActiveBatch(ctx context.Context, instanceID int64) (bool, error) {
	jobs, err := e.store.ListActiveJobs(ctx, domain.JobBatch)
	if err != nil {
		return false, err
	}
	for _, job := range jobs {
		var req BatchRequest
		if json.Unmarshal([]byte(job.Payload), &req) != nil {
			continue
		}
		if req.Action != domain.ActionStart && req.Action != domain.ActionStop {
			continue
		}
		for _, id := range req.InstanceIDs {
			if id == instanceID {
				return true, nil
			}
		}
	}
	return false, nil
}

func (e *Engine) runActionJob(ctx context.Context, job domain.Job) (string, error) {
	var p actionPayload
	if err := json.Unmarshal([]byte(job.Payload), &p); err != nil {
		return "", err
	}
	if p.InstanceID == 0 {
		p.InstanceID = job.InstanceID
	}
	result, skipped, err := e.executeInstanceAction(ctx, p)
	if err != nil {
		e.handleActionFailure(ctx, p, err)
		return "", err
	}
	_ = skipped
	return result, nil
}

// executeInstanceAction performs one start/stop under the pool lock.
func (e *Engine) executeInstanceAction(ctx context.Context, p actionPayload) (string, bool, error) {
	inst, err := e.store.GetInstance(ctx, p.InstanceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "实例已删除，跳过", true, nil
		}
		return "", false, err
	}
	unlock := e.poolLock(inst.PoolID)
	defer unlock()

	inst, err = e.store.GetInstance(ctx, p.InstanceID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "实例已删除，跳过", true, nil
		}
		return "", false, err
	}
	pool, err := e.store.GetPool(ctx, inst.PoolID)
	if err != nil {
		return "", false, err
	}
	acc, err := e.store.GetAccount(ctx, pool.AccountID)
	if err != nil {
		return "", false, err
	}
	settings, err := e.store.GetSettings(ctx)
	if err != nil {
		return "", false, err
	}
	rt, _, err := e.store.GetInstanceRuntime(ctx, inst.ID)
	if err != nil {
		return "", false, err
	}
	if rt.Status == "" {
		rt.Status = domain.StatusUnknown
	}
	now := e.now()
	month := now.In(domain.BillingZone).Format("2006-01")
	isManual := p.Source == domain.SourceManual
	poolRT, _, _ := e.store.GetPoolRuntime(ctx, pool.ID)
	stale := poolIsStale(poolRT, now, settings.GuardIntervalSec)
	latch, hasLatch, _ := e.store.GetLatch(ctx, pool.ID, month)
	latched := hasLatch && latch.State == domain.LatchActive
	cred := aliyun.Credentials{SiteType: acc.SiteType, AccessKeyID: acc.AccessKeyID, AccessKeySecret: acc.AccessKeySecret}

	if p.Action == domain.ActionStart {
		switch rt.Status {
		case domain.StatusRunning:
			if p.Source == domain.SourceKeepAlive {
				_ = e.store.UpdateKeepAliveState(ctx, inst.ID, 0, nil)
			}
			if p.Source == domain.SourceAutoRecover && inst.GuardStoppedMonth != "" {
				_ = e.store.SetGuardStoppedMonth(ctx, inst.ID, "")
			}
			return "实例已在运行，跳过", true, nil
		case domain.StatusStarting:
			if isManual {
				return "", false, &ActionError{Code: "instance_transitioning", Message: "实例正在启动"}
			}
			return "实例正在启动，跳过", true, nil
		case domain.StatusStopping:
			if isManual {
				return "", false, &ActionError{Code: "instance_transitioning", Message: "实例正在停止，请稍后再试"}
			}
			return "实例正在停止，跳过", true, nil
		}
		// Automatic sources must never start an instance the admin manually
		// stopped. This also covers jobs that were queued before the hold was set.
		if !isManual && inst.ManualHold {
			return "实例处于人工停机状态，跳过自动开机", true, nil
		}
		if latched {
			if isManual {
				return "", false, &ActionError{Code: "guard_latched", Message: "流量熔断锁存中，请先解除熔断或选择本月放行"}
			}
			if p.Source == domain.SourceSchedule {
				e.emitEvent(ctx, &settings, domain.Event{Type: "schedule_skipped", Severity: "info", Title: "定时开机已跳过",
					Message: fmt.Sprintf("实例 %s 所在流量池处于熔断锁存状态，未执行定时开机。", inst.Name), PoolID: pool.ID, InstanceID: inst.ID}, false)
			}
			return "流量熔断锁存中，跳过自动开机", true, nil
		}
		if stale {
			if isManual {
				if !p.AllowStale {
					return "", false, &ActionError{Code: "data_stale_confirmation_required", Message: "流量数据已过期，需确认后才能手动开机"}
				}
			} else {
				if p.Source == domain.SourceSchedule {
					e.emitEvent(ctx, &settings, domain.Event{Type: "schedule_skipped", Severity: "warning", Title: "定时开机已跳过",
						Message: fmt.Sprintf("实例 %s 所在流量池数据已过期，未执行定时开机。", inst.Name), PoolID: pool.ID, InstanceID: inst.ID}, false)
				}
				return "流量数据过期，跳过自动开机", true, nil
			}
		}
		if err = e.provider.ControlInstance(ctx, cred, inst.RegionID, inst.InstanceID, domain.ActionStart, inst.StopMode); err != nil {
			rt.LastError = "start failed: " + err.Error()
			_ = saveRuntimeDetached(ctx, e.store, rt)
			return "", false, fmt.Errorf("调用阿里云开机失败: %w", err)
		}
		rt.Status = domain.StatusStarting
		rt.StatusUpdatedAt = &now
		rt.LastError = ""
		rt.KeepAliveFailures = 0
		rt.KeepAliveNextAt = nil
		if err = saveRuntimeDetached(ctx, e.store, rt); err != nil {
			return "", false, err
		}
		resetKeepAliveDetached(ctx, e.store, inst.ID)
		if isManual {
			_ = e.store.SetManualHold(ctx, inst.ID, false, nil)
		}
		// Both manual start and auto-recover start take the instance out of
		// guard-stop recovery: auto-recover only targets instances still stopped
		// by guard and not yet recovered or started by other means.
		if (isManual || p.Source == domain.SourceAutoRecover) && inst.GuardStoppedMonth != "" {
			_ = e.store.SetGuardStoppedMonth(ctx, inst.ID, "")
		}
		switch p.Source {
		case domain.SourceAutoRecover:
			e.emitEvent(ctx, &settings, domain.Event{Type: "auto_recovered", Severity: "info", Title: "次月自动恢复开机",
				Message: fmt.Sprintf("新账期开始，已对实例 %s 发送开机指令。", inst.Name), PoolID: pool.ID, InstanceID: inst.ID,
				Fields: map[string]string{"实例": inst.Name, "流量池": pool.Name}}, true)
		case domain.SourceSchedule:
			e.emitEvent(ctx, &settings, domain.Event{Type: "schedule_start", Severity: "info", Title: "定时开机已执行",
				Message: fmt.Sprintf("已对实例 %s 发送开机指令。", inst.Name), PoolID: pool.ID, InstanceID: inst.ID}, false)
		case domain.SourceKeepAlive:
			e.emitEvent(ctx, &settings, domain.Event{Type: "keepalive_start", Severity: "info", Title: "保活开机已执行",
				Message: fmt.Sprintf("检测到实例 %s 处于停止状态，已发送开机指令。", inst.Name), PoolID: pool.ID, InstanceID: inst.ID}, false)
		}
		return "开机指令已发送", false, nil
	}

	if p.Action != domain.ActionStop {
		return "", false, fmt.Errorf("unsupported action %q", p.Action)
	}
	if p.Source == domain.SourceGuard && (!latched || pool.GuardPaused || pool.GuardMode != domain.GuardModeStop || !inst.GuardAutoStop) {
		return "熔断锁存未生效、保护已暂停或实例未启用自动关机，跳过自动关机", true, nil
	}

	switch rt.Status {
	case domain.StatusStopped:
		if isManual {
			if err = e.store.SetManualHold(ctx, inst.ID, true, &now); err != nil {
				return "", false, err
			}
			return "实例已在停止状态，已暂停自动任务", true, nil
		}
		if p.Source == domain.SourceGuard && inst.GuardStoppedMonth != "" {
			_ = e.store.SetGuardStoppedMonth(ctx, inst.ID, month)
		}
		return "实例已在停止状态，跳过", true, nil
	case domain.StatusStopping:
		if isManual {
			_ = e.store.SetManualHold(ctx, inst.ID, true, &now)
			return "实例正在停止，已暂停自动任务", true, nil
		}
		if p.Source == domain.SourceGuard && inst.GuardStoppedMonth != "" {
			_ = e.store.SetGuardStoppedMonth(ctx, inst.ID, month)
		}
		return "实例正在停止，跳过", true, nil
	}
	if err = e.provider.ControlInstance(ctx, cred, inst.RegionID, inst.InstanceID, domain.ActionStop, inst.StopMode); err != nil {
		rt.LastError = "stop failed: " + err.Error()
		_ = saveRuntimeDetached(ctx, e.store, rt)
		return "", false, fmt.Errorf("调用阿里云关机失败: %w", err)
	}
	rt.Status = domain.StatusStopping
	rt.StatusUpdatedAt = &now
	rt.LastError = ""
	if err = saveRuntimeDetached(ctx, e.store, rt); err != nil {
		return "", false, err
	}
	if isManual {
		_ = e.store.SetManualHold(ctx, inst.ID, true, &now)
	}
	if p.Source == domain.SourceGuard {
		_ = e.store.SetGuardStoppedMonth(ctx, inst.ID, month)
		e.emitEvent(ctx, &settings, domain.Event{Type: "guard_stop_sent", Severity: "warning", Title: "熔断停机指令已发送",
			Message: fmt.Sprintf("流量池 %s 达到停机线，已对实例 %s 发送关机指令。", pool.Name, inst.Name), PoolID: pool.ID, InstanceID: inst.ID}, false)
	}
	if p.Source == domain.SourceSchedule {
		e.emitEvent(ctx, &settings, domain.Event{Type: "schedule_stop", Severity: "info", Title: "定时关机已执行",
			Message: fmt.Sprintf("已对实例 %s 发送关机指令。", inst.Name), PoolID: pool.ID, InstanceID: inst.ID}, false)
	}
	return "关机指令已发送", false, nil
}

func (e *Engine) handleActionFailure(ctx context.Context, p actionPayload, actionErr error) {
	// Persist failure bookkeeping even when the job's context timed out (e.g.
	// ControlInstance hung until job deadline) or the server is shutting down.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	inst, err := e.store.GetInstance(ctx, p.InstanceID)
	if err != nil {
		return
	}
	settings, _ := e.store.GetSettings(ctx)
	pool, _ := e.store.GetPool(ctx, inst.PoolID)
	poolName := pool.Name
	switch p.Source {
	case domain.SourceGuard:
		e.emitEvent(ctx, &settings, domain.Event{Type: "guard_stop_failed", Severity: "critical", Title: "熔断停机失败",
			Message: fmt.Sprintf("流量池 %s 的实例 %s 自动关机失败：%s。熔断锁存保持生效，稍后重试。", poolName, inst.Name, actionErr.Error()),
			PoolID:  inst.PoolID, InstanceID: inst.ID,
			Fields: map[string]string{"实例": inst.Name, "流量池": poolName, "错误": actionErr.Error()}}, true)
	case domain.SourceKeepAlive:
		// Serialize the failure-state read/modify/write with monitor cycles and
		// other actions so a concurrent runtime refresh cannot drop the backoff.
		unlock := e.poolLock(inst.PoolID)
		rt, _, _ := e.store.GetInstanceRuntime(ctx, inst.ID)
		if rt.Status == domain.StatusRunning {
			// A concurrent monitor refresh already observed the instance running;
			// this failure is stale and must not poison the next failure streak.
			_ = e.store.UpdateKeepAliveState(ctx, inst.ID, 0, nil)
			unlock()
			return
		}
		failures := rt.KeepAliveFailures + 1
		next := e.now().Add(keepaliveBackoff(failures))
		_ = e.store.UpdateKeepAliveState(ctx, inst.ID, failures, &next)
		unlock()
		severity := "warning"
		notifyOutbox := failures == 3 || (failures >= 10 && failures%10 == 0)
		if failures < 3 {
			severity = "info"
		}
		e.emitEvent(ctx, &settings, domain.Event{Type: "keepalive_failed", Severity: severity, Title: "保活启动失败",
			Message: fmt.Sprintf("实例 %s 保活启动失败（连续第 %d 次）：%s", inst.Name, failures, actionErr.Error()),
			PoolID:  inst.PoolID, InstanceID: inst.ID,
			Fields: map[string]string{"实例": inst.Name, "连续失败": fmt.Sprintf("%d 次", failures), "错误": actionErr.Error()}}, notifyOutbox)
	case domain.SourceAutoRecover:
		// Auto-recovery retries on subsequent buckets; keep logging every failure
		// to events but cap external push notifications to once per instance/day
		// so a persistent cloud-side error cannot spam channels.
		dayKey := fmt.Sprintf("autorecover_notify:%d:%s", inst.ID, e.now().In(domain.BillingZone).Format("2006-01-02"))
		notifyOutbox := false
		if claimed, claimErr := e.store.ClaimActionEvent(ctx, dayKey, inst.PoolID, inst.ID, "auto_recover_notify", "", ""); claimErr == nil && claimed {
			notifyOutbox = true
		}
		e.emitEvent(ctx, &settings, domain.Event{Type: "auto_action_failed", Severity: "warning", Title: "次月自动恢复失败",
			Message: fmt.Sprintf("实例 %s 自动开机失败：%s（稍后将自动重试）", inst.Name, actionErr.Error()),
			PoolID:  inst.PoolID, InstanceID: inst.ID,
			Fields: map[string]string{"实例": inst.Name, "动作": actionCN(p.Action), "错误": actionErr.Error()}}, notifyOutbox)
	case domain.SourceSchedule:
		e.emitEvent(ctx, &settings, domain.Event{Type: "auto_action_failed", Severity: "warning", Title: "定时任务失败",
			Message: fmt.Sprintf("实例 %s 自动%s失败：%s", inst.Name, actionCN(p.Action), actionErr.Error()),
			PoolID:  inst.PoolID, InstanceID: inst.ID,
			Fields: map[string]string{"实例": inst.Name, "动作": actionCN(p.Action), "错误": actionErr.Error()}}, true)
	}
}

func saveRuntimeDetached(ctx context.Context, st *store.Store, rt domain.InstanceRuntime) error {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return st.SaveInstanceRuntime(wctx, rt)
}

func resetKeepAliveDetached(ctx context.Context, st *store.Store, instanceID int64) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = st.UpdateKeepAliveState(wctx, instanceID, 0, nil)
}

func actionCN(action string) string {
	if action == domain.ActionStart {
		return "开机"
	}
	return "关机"
}

// ---------- batch ----------

func (e *Engine) EnqueueBatch(ctx context.Context, req BatchRequest) (domain.Job, error) {
	switch req.Action {
	case "refresh", domain.ActionStart, domain.ActionStop, "update_settings":
	default:
		return domain.Job{}, &ActionError{Code: "invalid_action", Message: "不支持的批量动作"}
	}
	if len(req.InstanceIDs) == 0 {
		return domain.Job{}, &ActionError{Code: "invalid_request", Message: "请至少选择一个实例"}
	}
	if len(req.InstanceIDs) > 200 {
		return domain.Job{}, &ActionError{Code: "invalid_request", Message: "单次批量操作最多 200 个实例"}
	}
	seen := map[int64]bool{}
	ids := make([]int64, 0, len(req.InstanceIDs))
	for _, id := range req.InstanceIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	req.InstanceIDs = ids
	if len(req.InstanceIDs) == 0 {
		return domain.Job{}, &ActionError{Code: "invalid_request", Message: "请至少选择一个有效实例"}
	}
	if req.Action == domain.ActionStop && !req.Confirm {
		return domain.Job{}, &ActionError{Code: "confirm_required", Message: "批量关机需要二次确认"}
	}
	if req.Action == "update_settings" {
		s := req.Settings
		if s == nil || (s.StopMode == nil && s.GuardAutoStop == nil && s.KeepAliveEnabled == nil &&
			s.ScheduleEnabled == nil && s.ScheduleMode == nil && s.StartTime == nil && s.StopTime == nil &&
			s.StartCron == nil && s.StopCron == nil) {
			return domain.Job{}, &ActionError{Code: "invalid_request", Message: "缺少批量设置内容"}
		}
	}
	e.actionMu.Lock()
	defer e.actionMu.Unlock()
	if active, _ := e.store.HasActiveJob(ctx, domain.JobBatch, 0, 0, 0); active {
		return domain.Job{}, &ActionError{Code: "batch_in_progress", Message: "已有一个批量任务正在执行，请等待完成"}
	}
	payload, _ := json.Marshal(req)
	job, _, err := e.enqueue(ctx, domain.Job{Type: domain.JobBatch, Payload: string(payload)})
	return job, err
}

func (e *Engine) runBatchJob(ctx context.Context, job domain.Job) (string, error) {
	var req BatchRequest
	if err := json.Unmarshal([]byte(job.Payload), &req); err != nil {
		return "", err
	}
	instances := make([]domain.Instance, 0, len(req.InstanceIDs))
	for _, id := range req.InstanceIDs {
		inst, err := e.store.GetInstance(ctx, id)
		if err != nil {
			continue
		}
		instances = append(instances, inst)
	}
	// Preserve request order; missing instances still produce a failed item.
	byID := make(map[int64]domain.Instance, len(instances))
	for _, inst := range instances {
		byID[inst.ID] = inst
	}
	results := make([]BatchItemResult, len(req.InstanceIDs))

	switch req.Action {
	case "refresh":
		type poolRun struct {
			msg string
			err error
		}
		poolMsgs := map[int64]poolRun{}
		seenPools := map[int64]bool{}
		for _, id := range req.InstanceIDs {
			inst, ok := byID[id]
			if !ok {
				continue
			}
			if !seenPools[inst.PoolID] {
				seenPools[inst.PoolID] = true
				msg, err := e.runMonitorPool(ctx, domain.Job{PoolID: inst.PoolID, AccountID: 0}, "manual")
				poolMsgs[inst.PoolID] = poolRun{msg: msg, err: err}
			}
		}
		for i, id := range req.InstanceIDs {
			inst, ok := byID[id]
			if !ok {
				results[i] = BatchItemResult{InstanceID: id, Status: "failed", Message: "实例不存在"}
				continue
			}
			run := poolMsgs[inst.PoolID]
			if run.err != nil {
				results[i] = BatchItemResult{InstanceID: id, Name: inst.Name, Status: "failed", Message: run.err.Error()}
			} else {
				results[i] = BatchItemResult{InstanceID: id, Name: inst.Name, Status: "completed", Message: "流量与状态已刷新"}
			}
		}
	case domain.ActionStart, domain.ActionStop:
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for i, id := range req.InstanceIDs {
			inst, ok := byID[id]
			if !ok {
				results[i] = BatchItemResult{InstanceID: id, Status: "failed", Message: "实例不存在"}
				continue
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(i int, inst domain.Instance) {
				defer wg.Done()
				defer func() { <-sem }()
				if active, checkErr := e.store.HasActiveJob(ctx, domain.JobInstanceAction, 0, 0, inst.ID); checkErr != nil {
					results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "failed", Message: "无法检查实例任务状态"}
					return
				} else if active {
					results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "skipped", Message: "实例有其它动作正在执行，已跳过"}
					return
				}
				p := actionPayload{InstanceID: inst.ID, Action: req.Action, Source: domain.SourceManual}
				msg, skipped, err := e.executeInstanceAction(ctx, p)
				switch {
				case err != nil:
					var aerr *ActionError
					if errors.As(err, &aerr) {
						switch aerr.Code {
						case "guard_latched", "data_stale_confirmation_required", "instance_transitioning", "already_running":
							results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "skipped", Message: aerr.Message}
							return
						}
					}
					results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "failed", Message: sanitizeBatchError(err)}
				case skipped:
					results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "skipped", Message: msg}
				default:
					results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "completed", Message: msg}
				}
			}(i, inst)
		}
		wg.Wait()
	case "update_settings":
		for i, id := range req.InstanceIDs {
			inst, ok := byID[id]
			if !ok {
				results[i] = BatchItemResult{InstanceID: id, Status: "failed", Message: "实例不存在"}
				continue
			}
			unlock := e.poolLock(inst.PoolID)
			fresh, err := e.store.GetInstance(ctx, inst.ID)
			if err == nil {
				rt, _, _ := e.store.GetInstanceRuntime(ctx, inst.ID)
				err = applyBatchSettings(&fresh, rt, req.Settings)
				if err == nil {
					err = e.store.UpdateInstancePatch(ctx, fresh.ID, batchSettingsPatch(req.Settings, fresh))
				}
				if err == nil && req.Settings != nil && req.Settings.KeepAliveEnabled != nil && !*req.Settings.KeepAliveEnabled {
					_ = e.store.UpdateKeepAliveState(ctx, fresh.ID, 0, nil)
				}
			}
			unlock()
			if err != nil {
				if errors.Is(err, errBatchGuardNotEligible) {
					results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "skipped", Message: err.Error()}
					continue
				}
				msg := err.Error()
				if errors.Is(err, store.ErrNotFound) {
					msg = "实例不存在"
				}
				results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "failed", Message: msg}
				continue
			}
			results[i] = BatchItemResult{InstanceID: inst.ID, Name: inst.Name, Status: "completed", Message: "设置已更新"}
		}
	}
	// Stable order by request order; items hold index in request order already.
	out := BatchResult{Action: req.Action, Items: results}
	for _, item := range results {
		switch item.Status {
		case "completed":
			out.Summary.Completed++
		case "skipped":
			out.Summary.Skipped++
		default:
			out.Summary.Failed++
		}
	}
	raw, _ := json.Marshal(out)
	return string(raw), nil
}

func sanitizeBatchError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if runes := []rune(msg); len(runes) > 240 {
		msg = string(runes[:240]) + "…"
	}
	return msg
}

var errBatchGuardNotEligible = errors.New("该实例不适用 CDT 计费，不能开启熔断自动关机")

func applyBatchSettings(inst *domain.Instance, rt domain.InstanceRuntime, patch *BatchSettings) error {
	if patch == nil {
		return errors.New("missing settings")
	}
	if patch.StopMode != nil {
		mode := *patch.StopMode
		if mode != domain.StopModeStopCharging && mode != domain.StopModeCharging {
			return errors.New("停机模式无效")
		}
		inst.StopMode = mode
	}
	if patch.GuardAutoStop != nil {
		if *patch.GuardAutoStop && !rt.CDTEligible {
			return errBatchGuardNotEligible
		}
		inst.GuardAutoStop = *patch.GuardAutoStop
	}
	if patch.KeepAliveEnabled != nil {
		inst.KeepAliveEnabled = *patch.KeepAliveEnabled
	}
	if patch.ScheduleMode != nil {
		if *patch.ScheduleMode != domain.ScheduleSimple && *patch.ScheduleMode != domain.ScheduleAdvanced {
			return errors.New("计划模式无效")
		}
		inst.ScheduleMode = *patch.ScheduleMode
	}
	if patch.ScheduleEnabled != nil {
		inst.ScheduleEnabled = *patch.ScheduleEnabled
	}
	if patch.StartTime != nil {
		inst.StartTime = strings.TrimSpace(*patch.StartTime)
	}
	if patch.StopTime != nil {
		inst.StopTime = strings.TrimSpace(*patch.StopTime)
	}
	if patch.StartCron != nil {
		inst.StartCron = strings.TrimSpace(*patch.StartCron)
	}
	if patch.StopCron != nil {
		inst.StopCron = strings.TrimSpace(*patch.StopCron)
	}
	return ValidateSchedule(*inst)
}

// batchSettingsPatch builds a column-scoped patch containing only fields present
// in the batch request so unrelated fields edited concurrently by admins persist.
func batchSettingsPatch(p *BatchSettings, merged domain.Instance) store.InstancePatch {
	out := store.InstancePatch{}
	if p == nil {
		return out
	}
	if p.StopMode != nil {
		v := merged.StopMode
		out.StopMode = &v
	}
	if p.GuardAutoStop != nil {
		v := merged.GuardAutoStop
		out.GuardAutoStop = &v
	}
	if p.KeepAliveEnabled != nil {
		v := merged.KeepAliveEnabled
		out.KeepAliveEnabled = &v
	}
	if p.ScheduleEnabled != nil {
		v := merged.ScheduleEnabled
		out.ScheduleEnabled = &v
	}
	if p.ScheduleMode != nil {
		v := merged.ScheduleMode
		out.ScheduleMode = &v
	}
	if p.StartTime != nil {
		v := merged.StartTime
		out.StartTime = &v
	}
	if p.StopTime != nil {
		v := merged.StopTime
		out.StopTime = &v
	}
	if p.StartCron != nil {
		v := merged.StartCron
		out.StartCron = &v
	}
	if p.StopCron != nil {
		v := merged.StopCron
		out.StopCron = &v
	}
	return out
}

// runRefreshStatus refreshes one instance's ECS details after a transition or on demand.
func (e *Engine) runRefreshStatus(ctx context.Context, job domain.Job) (string, error) {
	inst, err := e.store.GetInstance(ctx, job.InstanceID)
	if err != nil {
		return "", err
	}
	unlock := e.poolLock(inst.PoolID)
	defer unlock()
	inst, err = e.store.GetInstance(ctx, job.InstanceID)
	if err != nil {
		return "", err
	}
	pool, err := e.store.GetPool(ctx, inst.PoolID)
	if err != nil {
		return "", err
	}
	acc, err := e.store.GetAccount(ctx, pool.AccountID)
	if err != nil {
		return "", err
	}
	rt, _, err := e.store.GetInstanceRuntime(ctx, inst.ID)
	if err != nil {
		return "", err
	}
	cred := aliyun.Credentials{SiteType: acc.SiteType, AccessKeyID: acc.AccessKeyID, AccessKeySecret: acc.AccessKeySecret}
	infos, err := e.provider.GetInstances(ctx, cred, inst.RegionID, []string{inst.InstanceID})
	if err != nil {
		rt.LastError = "status refresh failed: " + err.Error()
		_ = e.store.SaveInstanceRuntime(ctx, rt)
		return "", err
	}
	var found *aliyun.InstanceInfo
	for i := range infos {
		if infos[i].InstanceID == inst.InstanceID {
			found = &infos[i]
			break
		}
	}
	now := e.now()
	if found == nil {
		rt.LastError = "instance not found in DescribeInstances"
		_ = e.store.SaveInstanceRuntime(ctx, rt)
		return "", fmt.Errorf("实例 %s 未在阿里云返回结果中找到", inst.InstanceID)
	}
	rt.Status = found.Status
	rt.StatusUpdatedAt = &now
	clearKeepAlive := false
	if rt.Status == domain.StatusRunning {
		// The instance has recovered (possibly externally); clear any stale
		// keepalive failure streak so UI state and future notifications reset.
		clearKeepAlive = rt.KeepAliveFailures != 0 || rt.KeepAliveNextAt != nil
		rt.KeepAliveFailures = 0
		rt.KeepAliveNextAt = nil
		if inst.GuardStoppedMonth != "" {
			_ = e.store.SetGuardStoppedMonth(ctx, inst.ID, "")
		}
	}
	rt.InstanceType = found.InstanceType
	rt.ChargeType = found.ChargeType
	rt.InternetChargeType = found.InternetChargeType
	rt.NetworkType = found.NetworkType
	rt.CDTEligible = found.CDTEligible
	rt.EligibilityReason = found.EligibilityReason
	if rt.PublicIP != found.PublicIP || rt.PublicIPv6 != found.PublicIPv6 || rt.IPUpdatedAt == nil {
		rt.PublicIP = found.PublicIP
		rt.PublicIPv6 = found.PublicIPv6
		rt.IPUpdatedAt = &now
	}
	rt.LastError = ""
	if err = e.store.SaveInstanceRuntime(ctx, rt); err != nil {
		return "", err
	}
	if clearKeepAlive {
		_ = e.store.UpdateKeepAliveState(ctx, inst.ID, 0, nil)
	}
	return "状态已更新: " + rt.Status, nil
}
