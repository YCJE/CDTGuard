package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/notify"
	"cdtguard/internal/store"
)

type Engine struct {
	store    *store.Store
	provider aliyun.Provider
	notifier *notify.Service
	logger   *slog.Logger
	workers  int
	wake     chan struct{}
	locks    sync.Map
	now      func() time.Time

	// actionMu serializes action/batch enqueue validation so concurrent requests
	// cannot both observe "no pending job" and enqueue conflicting work.
	actionMu        sync.Mutex
	lastMaintenance time.Time
	jobTimeoutFn    func(string) time.Duration
}

// ActionError carries an API-facing error code for instance actions and batches.
type ActionError struct {
	Code    string
	Message string
}

func (e *ActionError) Error() string { return e.Message }

func New(st *store.Store, provider aliyun.Provider, notifier *notify.Service, logger *slog.Logger, workers int) *Engine {
	if workers <= 0 {
		workers = 4
	}
	if workers > 32 {
		workers = 32
	}
	if logger == nil {
		logger = slog.Default()
	}
	if notifier == nil {
		notifier = notify.New()
	}
	return &Engine{
		store:        st,
		provider:     provider,
		notifier:     notifier,
		logger:       logger,
		workers:      workers,
		wake:         make(chan struct{}, workers),
		now:          time.Now,
		jobTimeoutFn: jobTimeout,
	}
}

// SetNow is used by tests to control time.
func (e *Engine) SetNow(fn func() time.Time) { e.now = fn }

func (e *Engine) Start(ctx context.Context) {
	for i := 0; i < e.workers; i++ {
		go e.jobWorker(ctx)
	}
	go e.notificationWorker(ctx)
	go e.schedulerLoop(ctx)
}

func (e *Engine) signal() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) lockFor(key string) func() {
	value, _ := e.locks.LoadOrStore(key, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (e *Engine) poolLock(poolID int64) func() {
	return e.lockFor(fmt.Sprintf("pool:%d", poolID))
}

func (e *Engine) enqueue(ctx context.Context, job domain.Job) (domain.Job, bool, error) {
	created, isNew, err := e.store.EnqueueJob(ctx, job)
	if err == nil && isNew {
		e.signal()
	}
	return created, isNew, err
}

func (e *Engine) schedulerLoop(ctx context.Context) {
	e.runTick(ctx)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.runTick(ctx)
		}
	}
}

func (e *Engine) runTick(ctx context.Context) {
	now := e.now()
	if e.lastMaintenance.IsZero() || now.Sub(e.lastMaintenance) >= time.Hour {
		e.lastMaintenance = now
		maintCtx, maintCancel := context.WithTimeout(ctx, 60*time.Second)
		if err := e.store.PruneRuntimeData(maintCtx, now); err != nil && !errors.Is(err, context.Canceled) {
			e.logger.Error("runtime data maintenance failed", "error", err)
		}
		maintCancel()
	}
	tickCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := e.Tick(tickCtx, now); err != nil && !errors.Is(err, context.Canceled) {
		e.logger.Error("scheduler tick failed", "error", err)
	}
}

// Tick scans configuration and enqueues due work. It is exported for tests.
func (e *Engine) Tick(ctx context.Context, now time.Time) error {
	settings, err := e.store.GetSettings(ctx)
	if err != nil {
		return err
	}
	accounts, err := e.store.ListAccounts(ctx)
	if err != nil {
		return err
	}
	pools, err := e.store.ListPools(ctx)
	if err != nil {
		return err
	}
	instances, err := e.store.ListInstances(ctx)
	if err != nil {
		return err
	}
	poolRTs, err := e.store.ListPoolRuntimes(ctx)
	if err != nil {
		return err
	}
	instRTs, err := e.store.ListInstanceRuntimes(ctx)
	if err != nil {
		return err
	}
	month := now.In(domain.BillingZone).Format("2006-01")
	latches, err := e.store.ListLatchesForMonth(ctx, month)
	if err != nil {
		return err
	}
	interval := time.Duration(settings.GuardIntervalSec) * time.Second
	if interval < 60*time.Second {
		interval = 300 * time.Second
	}

	// 1. Pool traffic/status monitoring.
	for _, pool := range pools {
		if active, _ := e.store.HasActiveJob(ctx, domain.JobMonitorPool, 0, pool.ID, 0); active {
			continue
		}
		if active, _ := e.store.HasActiveJob(ctx, domain.JobRefreshPool, 0, pool.ID, 0); active {
			continue
		}
		rt := poolRTs[pool.ID]
		due := rt.LastAttemptAt == nil || !now.Before(rt.LastAttemptAt.Add(interval))
		if !due {
			continue
		}
		key := fmt.Sprintf("monitor:%d:%d", pool.ID, now.Unix()/int64(interval.Seconds()))
		if _, _, err = e.enqueue(ctx, domain.Job{Type: domain.JobMonitorPool, AccountID: pool.AccountID, PoolID: pool.ID, UniqueKey: key}); err != nil {
			e.logger.Error("enqueue monitor failed", "pool_id", pool.ID, "error", err)
		}
	}

	// 2. Billing refresh (6h cadence, on-demand manual refresh has its own endpoint).
	if settings.BillingEnabled {
		for _, acc := range accounts {
			if active, _ := e.store.HasActiveJob(ctx, domain.JobBillingRefresh, acc.ID, 0, 0); active {
				continue
			}
			last, _ := e.store.BillingLastAttempt(ctx, acc.ID)
			if last != nil && now.Before(last.Add(6*time.Hour)) {
				continue
			}
			_ = e.store.MarkBillingAttempt(ctx, acc.ID, now)
			key := fmt.Sprintf("billing:%d:%d", acc.ID, now.Unix()/int64((6*time.Hour).Seconds()))
			if _, _, err = e.enqueue(ctx, domain.Job{Type: domain.JobBillingRefresh, AccountID: acc.ID, UniqueKey: key}); err != nil {
				e.logger.Error("enqueue billing failed", "account_id", acc.ID, "error", err)
			}
		}
	}

	// 3. Quick status refresh while an instance is transitioning.
	for _, inst := range instances {
		rt, ok := instRTs[inst.ID]
		if !ok || (rt.Status != domain.StatusStarting && rt.Status != domain.StatusStopping) {
			continue
		}
		if rt.StatusUpdatedAt != nil && now.Sub(*rt.StatusUpdatedAt) < 12*time.Second {
			continue
		}
		if active, _ := e.store.HasActiveJob(ctx, domain.JobRefreshStatus, 0, inst.PoolID, inst.ID); active {
			continue
		}
		key := fmt.Sprintf("status:%d:%d", inst.ID, now.Unix()/12)
		if _, _, err = e.enqueue(ctx, domain.Job{Type: domain.JobRefreshStatus, PoolID: inst.PoolID, InstanceID: inst.ID, UniqueKey: key}); err != nil {
			e.logger.Error("enqueue status refresh failed", "instance_id", inst.ID, "error", err)
		}
	}

	loc, err := time.LoadLocation(settings.Timezone)
	if err != nil {
		loc = domain.BillingZone
	}
	poolByID := make(map[int64]domain.TrafficPool, len(pools))
	for _, p := range pools {
		poolByID[p.ID] = p
	}

	// 4. Schedules and keepalive.
	for _, inst := range instances {
		pool, exists := poolByID[inst.PoolID]
		if !exists {
			continue
		}
		rtPool := poolRTs[inst.PoolID]
		stale := poolIsStale(rtPool, now, settings.GuardIntervalSec)
		latched := latchActive(latches, inst.PoolID)

		scheduledStart := false
		if action, ok := dueScheduledAction(inst, now, loc); ok && !(action.Action == domain.ActionStart && inst.ManualHold) {
			claimed, claimErr := e.store.ClaimActionEvent(ctx, action.EventKey, pool.ID, inst.ID, "schedule_"+action.Action, month, action.Action)
			if claimErr != nil {
				e.logger.Error("claim schedule event failed", "error", claimErr)
			} else if claimed {
				payload, _ := json.Marshal(actionPayload{InstanceID: inst.ID, Action: action.Action, Source: domain.SourceSchedule})
				_, created, enqErr := e.enqueue(ctx, domain.Job{
					Type: domain.JobInstanceAction, PoolID: pool.ID, InstanceID: inst.ID,
					Payload: string(payload), UniqueKey: action.EventKey,
				})
				if enqErr != nil {
					_ = e.store.DeleteActionEvent(ctx, action.EventKey)
					e.logger.Error("enqueue scheduled action failed", "instance_id", inst.ID, "error", enqErr)
				} else if created && action.Action == domain.ActionStart {
					scheduledStart = true
				}
			}
		}
		if scheduledStart {
			continue
		}

		// Keep retrying auto-recovery throughout the new billing month until the
		// instance actually leaves guard-stop state. A single transient failure or
		// "still stopping" observation at rollover must not lose recovery for a month.
		if autoRecoverEligible(inst, pool, month) && !latched && !stale {
			if autoRT, ok := instRTs[inst.ID]; ok && autoRT.Status == domain.StatusStopped {
				if err := e.enqueueAutoRecover(ctx, pool, inst, month, now); err != nil {
					e.logger.Error("enqueue auto recover retry failed", "instance_id", inst.ID, "error", err)
				}
			}
		}

		rtInst, ok := instRTs[inst.ID]
		if !ok {
			continue
		}
		if !inst.KeepAliveEnabled || inst.ManualHold || latched || stale || rtInst.Status != domain.StatusStopped {
			continue
		}
		if !runningWindowOpen(inst, now, loc) {
			continue
		}
		if rtInst.KeepAliveNextAt != nil && now.Before(*rtInst.KeepAliveNextAt) {
			continue
		}
		key := fmt.Sprintf("keepalive:%d:%s", inst.ID, now.UTC().Format("200601021504"))
		claimed, claimErr := e.store.ClaimActionEvent(ctx, key, pool.ID, inst.ID, "keepalive", month, "")
		if claimErr != nil || !claimed {
			continue
		}
		if active, _ := e.store.HasActiveJob(ctx, domain.JobInstanceAction, 0, 0, inst.ID); active {
			_ = e.store.DeleteActionEvent(ctx, key)
			continue
		}
		payload, _ := json.Marshal(actionPayload{InstanceID: inst.ID, Action: domain.ActionStart, Source: domain.SourceKeepAlive})
		if _, _, enqErr := e.enqueue(ctx, domain.Job{
			Type: domain.JobInstanceAction, PoolID: pool.ID, InstanceID: inst.ID, Payload: string(payload), UniqueKey: key,
		}); enqErr != nil {
			_ = e.store.DeleteActionEvent(ctx, key)
			e.logger.Error("enqueue keepalive failed", "instance_id", inst.ID, "error", enqErr)
		}
	}
	return nil
}

// ---------- workers ----------

func (e *Engine) jobWorker(ctx context.Context) {
	ticker := time.NewTicker(700 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-ticker.C:
		}
		for {
			job, err := e.store.ClaimJob(ctx)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				if ctx.Err() == nil {
					e.logger.Error("claim job failed", "error", err)
				}
				break
			}
			e.processJob(ctx, *job)
		}
	}
}

// jobTimeout bounds how long a single background job may run (including any
// upstream retries) so a hung call cannot occupy a worker and pool lock forever.
func jobTimeout(jobType string) time.Duration {
	switch jobType {
	case domain.JobRefreshStatus:
		return 90 * time.Second
	case domain.JobInstanceAction, domain.JobTestNotification:
		return 2 * time.Minute
	case domain.JobMonitorPool, domain.JobRefreshPool, domain.JobBillingRefresh:
		return 4 * time.Minute
	case domain.JobBatch:
		return 20 * time.Minute
	default:
		return 5 * time.Minute
	}
}

func (e *Engine) processJob(ctx context.Context, job domain.Job) {
	defer func() {
		if recovered := recover(); recovered != nil {
			e.logger.Error("job panic", "job_id", job.ID, "type", job.Type, "panic", recovered)
			_ = e.store.FailJob(context.Background(), job.ID, fmt.Sprintf("internal error: %v", recovered))
		}
	}()
	timeoutFn := e.jobTimeoutFn
	if timeoutFn == nil {
		timeoutFn = jobTimeout
	}
	jobCtx, cancel := context.WithTimeout(ctx, timeoutFn(job.Type))
	defer cancel()

	var result string
	var err error
	switch job.Type {
	case domain.JobMonitorPool:
		result, err = e.runMonitorPool(jobCtx, job, "auto")
	case domain.JobRefreshPool:
		result, err = e.runMonitorPool(jobCtx, job, "manual")
	case domain.JobRefreshStatus:
		result, err = e.runRefreshStatus(jobCtx, job)
	case domain.JobInstanceAction:
		result, err = e.runActionJob(jobCtx, job)
	case domain.JobBatch:
		result, err = e.runBatchJob(jobCtx, job)
	case domain.JobBillingRefresh:
		result, err = e.runBillingJob(jobCtx, job)
	case domain.JobTestNotification:
		result, err = e.runTestNotificationJob(jobCtx, job)
	default:
		err = fmt.Errorf("unknown job type %q", job.Type)
	}
	// Persist terminal status with a fresh short-lived context: when jobCtx has
	// timed out or the worker is shutting down, using jobCtx here would silently
	// leave the job 'running' forever and block all future jobs for the instance.
	statusCtx, statusCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer statusCancel()
	if err != nil {
		_ = e.store.FailJob(statusCtx, job.ID, err.Error())
		return
	}
	_ = e.store.CompleteJob(statusCtx, job.ID, result)
}

// ---------- notifications ----------

func (e *Engine) emitEvent(ctx context.Context, settings *domain.Settings, ev domain.Event, notifyOutbox bool) {
	if ev.Severity == "" {
		ev.Severity = "info"
	}
	if ev.Fields == nil {
		ev.Fields = map[string]string{}
	}
	if _, err := e.store.AddEvent(ctx, ev); err != nil {
		e.logger.Error("add event failed", "error", err)
	}
	if !notifyOutbox {
		return
	}
	if settings == nil {
		if s, err := e.store.GetSettings(ctx); err == nil {
			settings = &s
		}
	}
	if settings == nil {
		return
	}
	channels := notify.EnabledChannels(settings.Notifications)
	if len(channels) == 0 {
		return
	}
	ne := domain.NotificationEvent{
		Type: ev.Type, Title: ev.Title, Summary: ev.Message, PoolID: ev.PoolID, InstanceID: ev.InstanceID,
		Fields: ev.Fields, CreatedAt: e.now().UTC(),
	}
	if err := e.store.AddOutbox(ctx, ne, channels); err != nil {
		e.logger.Error("add notification outbox failed", "error", err)
		return
	}
	e.signal()
}

func (e *Engine) notificationWorker(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.wake:
		case <-ticker.C:
		}
		for {
			item, err := e.store.ClaimOutbox(ctx)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				if ctx.Err() == nil {
					e.logger.Error("claim outbox failed", "error", err)
				}
				break
			}
			var event domain.NotificationEvent
			if unmarshalErr := json.Unmarshal([]byte(item.Payload), &event); unmarshalErr != nil {
				_ = e.store.FailOutbox(ctx, *item, "invalid payload: "+unmarshalErr.Error())
				continue
			}
			settings, cfgErr := e.store.GetSettings(ctx)
			if cfgErr != nil {
				_ = e.store.FailOutbox(ctx, *item, cfgErr.Error())
				continue
			}
			if !channelEnabled(settings.Notifications, item.Channel) {
				// The channel was disabled after this alert was queued; drop it.
				_ = e.store.CompleteOutbox(ctx, item.ID)
				continue
			}
			sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			sendErr := e.notifier.Send(sendCtx, item.Channel, event, settings.Notifications)
			cancel()
			if sendErr != nil {
				_ = e.store.FailOutbox(ctx, *item, sendErr.Error())
				continue
			}
			_ = e.store.CompleteOutbox(ctx, item.ID)
		}
	}
}

func channelEnabled(cfg domain.NotificationConfig, channel string) bool {
	for _, enabled := range notify.EnabledChannels(cfg) {
		if enabled == channel {
			return true
		}
	}
	return false
}

// ---------- test notification job ----------

func (e *Engine) EnqueueTestNotification(ctx context.Context, channel string) (domain.Job, error) {
	switch channel {
	case domain.ChannelEmail, domain.ChannelTelegram, domain.ChannelWebhook:
	default:
		return domain.Job{}, &ActionError{Code: "invalid_channel", Message: "不支持的通知渠道"}
	}
	payload, _ := json.Marshal(map[string]string{"channel": channel})
	job, _, err := e.enqueue(ctx, domain.Job{Type: domain.JobTestNotification, Payload: string(payload)})
	return job, err
}

func (e *Engine) runTestNotificationJob(ctx context.Context, job domain.Job) (string, error) {
	var payload struct {
		Channel string `json:"channel"`
	}
	if err := json.Unmarshal([]byte(job.Payload), &payload); err != nil {
		return "", err
	}
	settings, err := e.store.GetSettings(ctx)
	if err != nil {
		return "", err
	}
	event := domain.NotificationEvent{
		Type: "test", Title: "CDT Guard 测试通知", Summary: "这是一条来自 CDT Guard 的测试通知，说明当前渠道配置可用。",
		Fields: map[string]string{"时间": e.now().In(domain.BillingZone).Format("2006-01-02 15:04:05")}, CreatedAt: e.now().UTC(),
	}
	sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := e.notifier.Send(sendCtx, payload.Channel, event, settings.Notifications); err != nil {
		return "", err
	}
	return "测试通知已发送", nil
}

// ---------- billing ----------

func (e *Engine) EnqueueBillingRefresh(ctx context.Context, accountID int64) ([]domain.Job, error) {
	accounts, err := e.store.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	if accountID > 0 {
		found := false
		for _, acc := range accounts {
			if acc.ID == accountID {
				found = true
				break
			}
		}
		if !found {
			return nil, &ActionError{Code: "not_found", Message: "云账号不存在"}
		}
	}
	now := e.now()
	jobs := make([]domain.Job, 0)
	for _, acc := range accounts {
		if accountID > 0 && acc.ID != accountID {
			continue
		}
		if active, _ := e.store.HasActiveJob(ctx, domain.JobBillingRefresh, acc.ID, 0, 0); active {
			continue
		}
		last, _ := e.store.BillingLastAttempt(ctx, acc.ID)
		if last != nil {
			if since := now.Sub(*last); since >= 0 && since < 10*time.Minute {
				continue
			}
		}
		_ = e.store.MarkBillingAttempt(ctx, acc.ID, now)
		key := fmt.Sprintf("billing_manual:%d:%d", acc.ID, now.Unix()/600)
		job, _, enqErr := e.enqueue(ctx, domain.Job{Type: domain.JobBillingRefresh, AccountID: acc.ID, UniqueKey: key})
		if enqErr != nil {
			return jobs, enqErr
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func (e *Engine) runBillingJob(ctx context.Context, job domain.Job) (string, error) {
	acc, err := e.store.GetAccount(ctx, job.AccountID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "账号已删除，跳过账单刷新", nil
		}
		return "", err
	}
	cred := aliyun.Credentials{SiteType: acc.SiteType, AccessKeyID: acc.AccessKeyID, AccessKeySecret: acc.AccessKeySecret}
	cycle := e.now().In(domain.BillingZone).Format("2006-01")
	now := e.now()
	var errs []string
	if balance, balErr := e.provider.GetBalance(ctx, cred); balErr != nil {
		if saveErr := e.store.SaveBillingError(ctx, acc.ID, "balance", "", balErr.Error()); saveErr != nil {
			errs = append(errs, "余额错误状态保存失败: "+saveErr.Error())
		}
		errs = append(errs, "余额: "+balErr.Error())
	} else if saveErr := e.store.SaveBillingSuccess(ctx, acc.ID, "balance", "", map[string]any{"amount": balance.Amount, "currency": balance.Currency}, now); saveErr != nil {
		errs = append(errs, "余额缓存保存失败: "+saveErr.Error())
	}
	if bills, billErr := e.provider.GetInstanceBills(ctx, cred, cycle); billErr != nil {
		if saveErr := e.store.SaveBillingError(ctx, acc.ID, "instance_bill", cycle, billErr.Error()); saveErr != nil {
			errs = append(errs, "实例账单错误状态保存失败: "+saveErr.Error())
		}
		errs = append(errs, "实例账单: "+billErr.Error())
	} else if saveErr := e.store.SaveBillingSuccess(ctx, acc.ID, "instance_bill", cycle, map[string]any{"costs": bills.ByItem, "currency": bills.Currency}, now); saveErr != nil {
		errs = append(errs, "实例账单缓存保存失败: "+saveErr.Error())
	}
	if cdt, cdtErr := e.provider.GetCDTBill(ctx, cred, cycle); cdtErr != nil {
		if saveErr := e.store.SaveBillingError(ctx, acc.ID, "cdt_bill", cycle, cdtErr.Error()); saveErr != nil {
			errs = append(errs, "CDT 账单错误状态保存失败: "+saveErr.Error())
		}
		errs = append(errs, "CDT账单: "+cdtErr.Error())
	} else if saveErr := e.store.SaveBillingSuccess(ctx, acc.ID, "cdt_bill", cycle, map[string]any{"total": cdt.Total, "currency": cdt.Currency}, now); saveErr != nil {
		errs = append(errs, "CDT 账单缓存保存失败: "+saveErr.Error())
	}
	if len(errs) > 0 {
		return "", errors.New(strings.Join(errs, "; "))
	}
	return "账单已刷新", nil
}
