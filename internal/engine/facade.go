package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/store"
)

// EnqueuePoolRefresh returns an existing active refresh/monitor job or enqueues a manual one.
func (e *Engine) EnqueuePoolRefresh(ctx context.Context, poolID int64) (domain.Job, error) {
	if _, err := e.store.GetPool(ctx, poolID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.Job{}, &ActionError{Code: "not_found", Message: "流量池不存在"}
		}
		return domain.Job{}, err
	}
	// Serialize the check-and-enqueue so concurrent refresh requests reuse one
	// active job. No time-bucketed unique_key is used: EnqueueJob returns an
	// existing job on key collision even when it already completed, which would
	// make a second manual refresh within the same bucket a silent no-op.
	unlock := e.lockFor(fmt.Sprintf("refresh-enqueue:%d", poolID))
	defer unlock()
	if job, ok, err := e.store.FindActiveJob(ctx, domain.JobRefreshPool, 0, poolID, 0); err != nil {
		return domain.Job{}, err
	} else if ok {
		return job, nil
	}
	if job, ok, err := e.store.FindActiveJob(ctx, domain.JobMonitorPool, 0, poolID, 0); err != nil {
		return domain.Job{}, err
	} else if ok {
		return job, nil
	}
	job, _, err := e.enqueue(ctx, domain.Job{Type: domain.JobRefreshPool, PoolID: poolID})
	return job, err
}

// EnqueuePoolRecheck always queues a fresh refresh job for a pool, even when a
// monitor/refresh job is already running. Used after administrative changes
// (threshold/mode edits, re-arm) so the new policy is evaluated promptly
// instead of reusing an in-flight job that already passed evaluation.
func (e *Engine) EnqueuePoolRecheck(ctx context.Context, poolID int64) (domain.Job, error) {
	if _, err := e.store.GetPool(ctx, poolID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.Job{}, &ActionError{Code: "not_found", Message: "流量池不存在"}
		}
		return domain.Job{}, err
	}
	job, _, err := e.enqueue(ctx, domain.Job{Type: domain.JobRefreshPool, PoolID: poolID})
	return job, err
}

// ResolveLatchAfterConfig releases an active latch when new thresholds make the
// current usage safe again. It deliberately does not start stopped instances.
func (e *Engine) ResolveLatchAfterConfig(ctx context.Context, poolID int64) error {
	pool, err := e.store.GetPool(ctx, poolID)
	if err != nil {
		return err
	}
	rt, ok, err := e.store.GetPoolRuntime(ctx, poolID)
	if err != nil || !ok || rt.BillingMonth == "" {
		return err
	}
	latch, has, err := e.store.GetLatch(ctx, poolID, rt.BillingMonth)
	if err != nil || !has || latch.State != domain.LatchActive {
		return err
	}
	if rt.UsedGB >= pool.StopGB {
		return nil
	}
	if err = e.store.SetLatchState(ctx, poolID, rt.BillingMonth, domain.LatchResolved, "config_changed"); err != nil {
		return err
	}
	settings, _ := e.store.GetSettings(ctx)
	e.emitEvent(ctx, &settings, domain.Event{Type: "guard_resolved", Severity: "info", Title: "熔断锁存已解除",
		Message: fmt.Sprintf("流量池 %s 的额度或停机线已调整，当前用量低于新的停机线，熔断锁存已解除。已停机的实例不会自动开机。", pool.Name),
		PoolID:  pool.ID}, false)
	return nil
}

// DiscoverInstances validates credentials and lists ECS instances in one region.
func (e *Engine) DiscoverInstances(ctx context.Context, siteType, akID, akSecret, region string) ([]domain.DiscoveredInstance, error) {
	if akID == "" || akSecret == "" || region == "" {
		return nil, &ActionError{Code: "invalid_request", Message: "AccessKey ID、Secret 和地域不能为空"}
	}
	if !aliyun.ValidRegion(region) {
		return nil, &ActionError{Code: "invalid_request", Message: "地域 ID 格式无效"}
	}
	cred := aliyun.Credentials{SiteType: siteType, AccessKeyID: akID, AccessKeySecret: akSecret}
	infos, err := e.provider.DiscoverInstances(ctx, cred, region)
	if err != nil {
		return nil, &ActionError{Code: "aliyun_error", Message: "阿里云校验失败: " + err.Error()}
	}
	out := make([]domain.DiscoveredInstance, 0, len(infos))
	for _, info := range infos {
		out = append(out, domain.DiscoveredInstance{
			RegionID: info.RegionID, InstanceID: info.InstanceID, Name: info.Name, InstanceType: info.InstanceType,
			Status: info.Status, ChargeType: info.ChargeType, InternetChargeType: info.InternetChargeType,
			NetworkType: info.NetworkType, CDTEligible: info.CDTEligible, EligibilityReason: info.EligibilityReason,
		})
	}
	return out, nil
}

// VerifyInstances fetches current details for selected instance IDs.
func (e *Engine) VerifyInstances(ctx context.Context, siteType, akID, akSecret, region string, ids []string) ([]aliyun.InstanceInfo, error) {
	if akID == "" || akSecret == "" || region == "" || len(ids) == 0 {
		return nil, &ActionError{Code: "invalid_request", Message: "缺少账号或实例信息"}
	}
	if !aliyun.ValidRegion(region) {
		return nil, &ActionError{Code: "invalid_request", Message: "地域 ID 格式无效"}
	}
	cred := aliyun.Credentials{SiteType: siteType, AccessKeyID: akID, AccessKeySecret: akSecret}
	infos, err := e.provider.GetInstances(ctx, cred, region, ids)
	if err != nil {
		return nil, &ActionError{Code: "aliyun_error", Message: "阿里云校验失败: " + err.Error()}
	}
	return infos, nil
}

// PreviewCron computes upcoming occurrences for a five-field cron expression.
func (e *Engine) PreviewCron(expression, timezone string, from time.Time, count int) ([]time.Time, error) {
	if timezone == "" {
		timezone = "Asia/Shanghai"
	}
	return cronPreview(expression, timezone, from, count)
}
