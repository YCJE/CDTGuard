package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
	"cdtguard/internal/store"
)

type fakeProvider struct {
	mu               sync.Mutex
	traffic          map[string]float64 // scope -> GB
	trafficErr       error
	fetchedAt        time.Time
	instances        map[string]aliyun.InstanceInfo // cloud ID -> info
	controlCalls     []string
	controlErr       error
	balance          aliyun.BillingBalance
	balanceErr       error
	bills            aliyun.BillingCosts
	instanceBillsErr error
	cdtBill          aliyun.BillingCosts
	cdtBillErr       error
}

func newFakeProvider() *fakeProvider {
	return &fakeProvider{
		traffic:   map[string]float64{domain.ScopeChina: 10},
		instances: map[string]aliyun.InstanceInfo{},
		balance:   aliyun.BillingBalance{Amount: 100, Currency: "CNY"},
		bills:     aliyun.BillingCosts{ByItem: map[string]float64{}, Currency: "CNY"},
		cdtBill:   aliyun.BillingCosts{Total: 0, ByItem: map[string]float64{}, Currency: "CNY"},
	}
}

func (f *fakeProvider) DiscoverInstances(ctx context.Context, cred aliyun.Credentials, region string) ([]aliyun.InstanceInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []aliyun.InstanceInfo{}
	for _, info := range f.instances {
		if info.RegionID == region {
			out = append(out, info)
		}
	}
	return out, nil
}

func (f *fakeProvider) GetInstances(ctx context.Context, cred aliyun.Credentials, region string, ids []string) ([]aliyun.InstanceInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []aliyun.InstanceInfo{}
	for _, id := range ids {
		if info, ok := f.instances[id]; ok {
			out = append(out, info)
		}
	}
	return out, nil
}

func (f *fakeProvider) GetTraffic(ctx context.Context, cred aliyun.Credentials, scope string) (aliyun.TrafficResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.trafficErr != nil {
		return aliyun.TrafficResult{}, f.trafficErr
	}
	gb := f.traffic[scope]
	fetched := f.fetchedAt
	if fetched.IsZero() {
		fetched = time.Now().UTC()
	}
	return aliyun.TrafficResult{UsedGB: gb, ByRegion: map[string]float64{"cn-hangzhou": gb}, FetchedAt: fetched}, nil
}

func (f *fakeProvider) ControlInstance(ctx context.Context, cred aliyun.Credentials, region, instanceID, action, stopMode string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.controlCalls = append(f.controlCalls, action+":"+instanceID)
	if f.controlErr != nil {
		return f.controlErr
	}
	if info, ok := f.instances[instanceID]; ok {
		if action == "start" {
			info.Status = domain.StatusRunning
		} else {
			info.Status = domain.StatusStopped
		}
		f.instances[instanceID] = info
	}
	return nil
}

func (f *fakeProvider) GetBalance(ctx context.Context, cred aliyun.Credentials) (aliyun.BillingBalance, error) {
	if f.balanceErr != nil {
		return aliyun.BillingBalance{}, f.balanceErr
	}
	return f.balance, nil
}
func (f *fakeProvider) GetInstanceBills(ctx context.Context, cred aliyun.Credentials, cycle string) (aliyun.BillingCosts, error) {
	if f.instanceBillsErr != nil {
		return aliyun.BillingCosts{}, f.instanceBillsErr
	}
	return f.bills, nil
}
func (f *fakeProvider) GetCDTBill(ctx context.Context, cred aliyun.Credentials, cycle string) (aliyun.BillingCosts, error) {
	if f.cdtBillErr != nil {
		return aliyun.BillingCosts{}, f.cdtBillErr
	}
	return f.cdtBill, nil
}

func (f *fakeProvider) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.controlCalls...)
}

func (f *fakeProvider) setTraffic(scope string, used float64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.traffic[scope] = used
}

func (f *fakeProvider) setStatus(id, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	info := f.instances[id]
	info.Status = status
	f.instances[id] = info
}

type testEnv struct {
	st       *store.Store
	eng      *Engine
	fake     *fakeProvider
	account  domain.CloudAccount
	pool     domain.TrafficPool
	instance domain.Instance
	now      time.Time
}

func setupEnv(t *testing.T, mode string) *testEnv {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := domain.DefaultSettings()
	cfg.PanelMode = mode
	cfg.GuardIntervalSec = 300
	cfg.Notifications.Email.Enabled = false
	ctx := context.Background()
	if err := st.Initialize(ctx, "password-12345", cfg); err != nil {
		t.Fatalf("init: %v", err)
	}
	acc, err := st.CreateAccount(ctx, domain.SiteChina, "测试账号", "AKID", "SECRET")
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	pool, err := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: domain.ScopeChina, Name: "杭州流量池", QuotaGB: 20, WarningGB: 16, StopGB: 18, GuardMode: domain.GuardModeStop})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	inst, err := st.CreateInstance(ctx, domain.Instance{PoolID: pool.ID, RegionID: "cn-hangzhou", InstanceID: "i-test-1", Name: "主实例", PublicAlias: "主实例", StopMode: domain.StopModeStopCharging, GuardAutoStop: true, ScheduleMode: domain.ScheduleSimple, StartTime: "08:00", StopTime: "23:30"})
	if err != nil {
		t.Fatalf("create instance: %v", err)
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, domain.BillingZone)
	fake := newFakeProvider()
	fake.instances["i-test-1"] = aliyun.InstanceInfo{RegionID: "cn-hangzhou", InstanceID: "i-test-1", Name: "主实例", Status: domain.StatusRunning, CDTEligible: true, EligibilityReason: "ok"}
	if err := st.SaveInstanceRuntime(ctx, domain.InstanceRuntime{InstanceID: inst.ID, Status: domain.StatusRunning, CDTEligible: true, EligibilityReason: "ok", StatusUpdatedAt: &now}); err != nil {
		t.Fatalf("save runtime: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := New(st, fake, nil, logger, 2)
	eng.SetNow(func() time.Time { return now })
	return &testEnv{st: st, eng: eng, fake: fake, account: acc, pool: pool, instance: inst, now: now}
}

func (te *testEnv) drain(t *testing.T) []domain.Job {
	t.Helper()
	ctx := context.Background()
	var done []domain.Job
	for i := 0; i < 100; i++ {
		job, err := te.st.ClaimJob(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		te.eng.processJob(ctx, *job)
		j, _ := te.st.GetJob(ctx, job.ID)
		done = append(done, j)
	}
	return done
}

func (te *testEnv) runtime(t *testing.T, id int64) domain.InstanceRuntime {
	t.Helper()
	rt, _, err := te.st.GetInstanceRuntime(context.Background(), id)
	if err != nil {
		t.Fatalf("runtime: %v", err)
	}
	return rt
}

func TestGuardStopSkippedWhenGuardPausedBeforeExecution(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	if _, _, err := te.st.CreateLatch(ctx, te.pool.ID, "2026-12", 19.2); err != nil {
		t.Fatalf("latch: %v", err)
	}
	payload, _ := json.Marshal(actionPayload{InstanceID: te.instance.ID, Action: domain.ActionStop, Source: domain.SourceGuard})
	job, created, err := te.eng.enqueue(ctx, domain.Job{Type: domain.JobInstanceAction, PoolID: te.pool.ID, InstanceID: te.instance.ID, Payload: string(payload)})
	if err != nil || !created || job.ID == "" {
		t.Fatalf("enqueue guard stop: created=%v err=%v", created, err)
	}
	// Pause after the job is queued but before it executes.
	pool := te.pool
	pool.GuardPaused = true
	if err := te.st.UpdatePool(ctx, pool); err != nil {
		t.Fatalf("pause pool: %v", err)
	}
	done := te.drain(t)
	if len(done) != 1 || done[0].Status != domain.JobCompleted {
		t.Fatalf("expected one completed skipped job, got %#v", done)
	}
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("guard-paused pool must not execute queued guard stops, calls=%#v", calls)
	}
	if got := te.runtime(t, te.instance.ID).Status; got != domain.StatusRunning {
		t.Fatalf("instance should remain Running, got %s", got)
	}
}

func TestAutoRecoverRetriesAfterFailureAndClearsGuardStoppedMonth(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	pool := te.pool
	pool.AutoRecover = true
	te.pool.AutoRecover = true
	if err := te.st.UpdatePool(ctx, pool); err != nil {
		t.Fatalf("update pool: %v", err)
	}
	if err := te.st.SetGuardStoppedMonth(ctx, te.instance.ID, "2026-11"); err != nil {
		t.Fatalf("guard month: %v", err)
	}
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopped)
	te.fake.setTraffic(domain.ScopeChina, 1)
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now
	te.fake.mu.Unlock()
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 1, 5, te.now, map[string]float64{"cn-hangzhou": 1}, "auto")
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)

	// First attempt fails transiently; GuardStoppedMonth must survive.
	te.fake.controlErr = errors.New("temporary start failure")
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 1 || calls[0] != "start:i-test-1" {
		t.Fatalf("expected one failed start attempt, got %#v", calls)
	}
	if inst, _ := te.st.GetInstance(ctx, te.instance.ID); inst.GuardStoppedMonth != "2026-11" {
		t.Fatalf("GuardStoppedMonth lost after failed start: %q", inst.GuardStoppedMonth)
	}

	// Retry in the next 15-minute bucket succeeds without Tick/drain blocking on
	// a previously consumed permanent monthly key.
	te.now = te.now.Add(16 * time.Minute)
	te.eng.SetNow(func() time.Time { return te.now })
	te.fake.controlErr = nil
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now
	te.fake.mu.Unlock()
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 1.1, 5.5, te.now, map[string]float64{"cn-hangzhou": 1.1}, "auto")
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 2 {
		t.Fatalf("expected auto-recover retry in next bucket, got %#v", calls)
	}
	if inst, _ := te.st.GetInstance(ctx, te.instance.ID); inst.GuardStoppedMonth != "" {
		t.Fatalf("successful auto-recover must clear GuardStoppedMonth, got %q", inst.GuardStoppedMonth)
	}
	if got := te.runtime(t, te.instance.ID).Status; got != domain.StatusStarting {
		t.Fatalf("expected Starting after start, got %s", got)
	}

	// Once recovered, later unrelated stops in the new month are not auto-recovered.
	te.now = te.now.Add(20 * time.Minute)
	te.eng.SetNow(func() time.Time { return te.now })
	rt = te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)
	_ = te.eng.Tick(ctx, te.now)
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 2 {
		t.Fatalf("cleared guard-stopped instance must not be auto-recovered again, calls=%#v", calls)
	}
}

func TestTickAutoRecoverWaitsForStoppedWithoutBurningBucket(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	pool := te.pool
	pool.AutoRecover = true
	te.pool.AutoRecover = true
	_ = te.st.UpdatePool(ctx, pool)
	_ = te.st.SetGuardStoppedMonth(ctx, te.instance.ID, "2026-11")
	nowVal := te.now
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopping
	rt.StatusUpdatedAt = &nowVal
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopping)
	te.fake.setTraffic(domain.ScopeChina, 1)
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now
	te.fake.mu.Unlock()
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 1, 5, te.now, map[string]float64{"cn-hangzhou": 1}, "auto")
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)

	// While still Stopping, auto-recovery must not attempt or claim the bucket.
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick stopping: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("must not start while instance is Stopping, got %#v", calls)
	}

	// Once it becomes Stopped within the same 15-minute bucket, recovery proceeds.
	te.now = te.now.Add(time.Minute)
	te.eng.SetNow(func() time.Time { return te.now })
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopped)
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick stopped: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 1 || calls[0] != "start:i-test-1" {
		t.Fatalf("expected start once Stopped in same bucket, got %#v", calls)
	}
}

func TestMonitorRejectsAnomalousTrafficCollapseAndStaleSample(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	pool := te.pool
	pool.QuotaGB = 100
	pool.WarningGB = 80
	pool.StopGB = 90
	_ = te.st.UpdatePool(ctx, pool)

	te.fake.setTraffic(domain.ScopeChina, 50)
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now
	te.fake.mu.Unlock()
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("initial monitor: %v", err)
	}

	// Implausible same-month collapse to near zero must not overwrite usage.
	te.fake.setTraffic(domain.ScopeChina, 0.2)
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now.Add(5 * time.Minute)
	te.fake.mu.Unlock()
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err == nil {
		t.Fatal("expected error for anomalous mid-month traffic collapse")
	}
	if rt, _, _ := te.st.GetPoolRuntime(ctx, te.pool.ID); rt.UsedGB != 50 {
		t.Fatalf("collapsed sample overwrote usage: got %.2f want 50", rt.UsedGB)
	}

	// Out-of-order sample older than the stored FetchedAt must be ignored.
	te.fake.setTraffic(domain.ScopeChina, 80)
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now.Add(-time.Minute)
	te.fake.mu.Unlock()
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("out-of-order monitor should skip gracefully: %v", err)
	}
	if rt, _, _ := te.st.GetPoolRuntime(ctx, te.pool.ID); rt.UsedGB != 50 {
		t.Fatalf("stale sample overwrote usage: got %.2f want 50", rt.UsedGB)
	}

	// Normal non-decreasing sample recovers cleanly.
	te.fake.setTraffic(domain.ScopeChina, 50.5)
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now.Add(10 * time.Minute)
	te.fake.mu.Unlock()
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("recovery monitor: %v", err)
	}
	if rt, _, _ := te.st.GetPoolRuntime(ctx, te.pool.ID); rt.UsedGB != 50.5 || rt.IsStale {
		t.Fatalf("expected fresh usage 50.5, got %#v", rt)
	}
}

func TestEnqueueBillingRefreshUnknownAccountAndClockSkew(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	if _, err := te.eng.EnqueueBillingRefresh(ctx, 999999); err == nil {
		t.Fatal("expected error for nonexistent account")
	} else {
		aerr, ok := err.(*ActionError)
		if !ok || aerr.Code != "not_found" {
			t.Fatalf("expected not_found ActionError, got %#v", err)
		}
	}
	// Future last_attempt_at from clock skew must not suppress manual refresh.
	if err := te.st.MarkBillingAttempt(ctx, te.account.ID, te.now.Add(time.Hour)); err != nil {
		t.Fatalf("mark attempt: %v", err)
	}
	jobs, err := te.eng.EnqueueBillingRefresh(ctx, te.account.ID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected manual billing job despite clock skew, jobs=%d err=%v", len(jobs), err)
	}
}

func TestGuardTriggersOnceStopsAndLatches(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	te.fake.setTraffic(domain.ScopeChina, 19.2)

	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor: %v", err)
	}
	latch, ok, _ := te.st.GetLatch(ctx, te.pool.ID, "2026-12")
	if !ok || latch.State != domain.LatchActive {
		t.Fatalf("expected active latch, got %#v ok=%v", latch, ok)
	}
	jobs := te.drain(t)
	if len(jobs) != 1 || jobs[0].Type != domain.JobInstanceAction || jobs[0].Status != domain.JobCompleted {
		t.Fatalf("expected one completed stop job, got %#v", jobs)
	}
	if calls := te.fake.calls(); len(calls) != 1 || calls[0] != "stop:i-test-1" {
		t.Fatalf("unexpected control calls: %#v", calls)
	}
	inst, _ := te.st.GetInstance(ctx, te.instance.ID)
	if inst.GuardStoppedMonth != "2026-12" {
		t.Fatalf("expected guard stopped month, got %q", inst.GuardStoppedMonth)
	}
	rt := te.runtime(t, te.instance.ID)
	if rt.Status != domain.StatusStopping {
		t.Fatalf("expected Stopping, got %s", rt.Status)
	}

	// A second monitor cycle must not create a second trigger event or extra stop while stopping.
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor 2: %v", err)
	}
	events, _ := te.st.ListEvents(ctx, 100)
	triggerCount := 0
	for _, ev := range events {
		if ev.Type == "guard_triggered" {
			triggerCount++
		}
	}
	if triggerCount != 1 {
		t.Fatalf("expected 1 trigger event, got %d", triggerCount)
	}
	if calls := te.fake.calls(); len(calls) != 1 {
		t.Fatalf("stopping instance should not receive another stop call, got %#v", calls)
	}

	// Manual start is rejected while latch is active.
	if _, err := te.eng.EnqueueInstanceAction(ctx, te.instance.ID, domain.ActionStart, false); err == nil {
		t.Fatal("expected guard_latched error")
	} else {
		var aerr *ActionError
		if !errors.As(err, &aerr) || aerr.Code != "guard_latched" {
			t.Fatalf("expected guard_latched, got %v", err)
		}
	}
}

func TestScheduleStartCannotBypassLatchAndStaleDataBlocksStart(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	// Make 08:00 due and latch the pool.
	te.now = time.Date(2026, 12, 19, 8, 2, 0, 0, domain.BillingZone)
	te.eng.SetNow(func() time.Time { return te.now })
	te.fake.setStatus("i-test-1", domain.StatusStopped)
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	inst := te.instance
	inst.ScheduleEnabled = true
	inst.ScheduleMode = domain.ScheduleSimple
	inst.StartTime = "08:00"
	inst.StopTime = "23:30"
	if err := te.st.UpdateInstance(ctx, inst); err != nil {
		t.Fatalf("update instance: %v", err)
	}
	if _, _, err := te.st.CreateLatch(ctx, te.pool.ID, "2026-12", 19); err != nil {
		t.Fatalf("create latch: %v", err)
	}
	// Fresh pool sample in current month.
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 19, 95, te.now.Add(-time.Minute), map[string]float64{"cn-hangzhou": 19}, "auto")
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("scheduled start must not call StartInstance while latched, got %#v", calls)
	}
	// Job result should exist for the scheduled start and record the skip.
	jobs, _ := te.st.ListEvents(ctx, 20)
	foundSkip := false
	for _, ev := range jobs {
		if ev.Type == "schedule_skipped" {
			foundSkip = true
		}
	}
	if !foundSkip {
		t.Fatal("expected schedule_skipped event")
	}

	// Stale data must also block automatic start when not latched.
	pool2, _ := te.st.CreatePool(ctx, domain.TrafficPool{AccountID: te.account.ID, Scope: domain.ScopeInternational, Name: "海外池", QuotaGB: 200, WarningGB: 160, StopGB: 180, GuardMode: domain.GuardModeStop})
	inst2, _ := te.st.CreateInstance(ctx, domain.Instance{PoolID: pool2.ID, RegionID: "ap-southeast-1", InstanceID: "i-test-2", Name: "海外实例", StopMode: domain.StopModeCharging, GuardAutoStop: true, ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "08:00", StopTime: "23:30"})
	_ = te.st.SaveInstanceRuntime(ctx, domain.InstanceRuntime{InstanceID: inst2.ID, Status: domain.StatusStopped, CDTEligible: true, EligibilityReason: "ok"})
	te.fake.instances["i-test-2"] = aliyun.InstanceInfo{RegionID: "ap-southeast-1", InstanceID: "i-test-2", Name: "海外实例", Status: domain.StatusStopped, CDTEligible: true}
	// Old sample from previous month => stale.
	_ = te.st.SavePoolSample(ctx, pool2.ID, "2026-11", 10, 5, te.now.Add(-48*time.Hour), map[string]float64{"ap-southeast-1": 10}, "auto")
	// Pretend the monitor just attempted (and failed to refresh) so only the scheduled start is due.
	_ = te.st.MarkPoolAttempt(ctx, pool2.ID, te.now)
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	te.drain(t)
	for _, c := range te.fake.calls() {
		if c == "start:i-test-2" {
			t.Fatalf("stale pool must not auto-start, calls=%#v", te.fake.calls())
		}
	}
}

func TestManualStopSetsHoldAndManualStartClearsIt(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	// Enable keepalive and put the instance inside its always-open window.
	inst := te.instance
	inst.KeepAliveEnabled = true
	if err := te.st.UpdateInstance(ctx, inst); err != nil {
		t.Fatalf("update: %v", err)
	}
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 10, 50, te.now.Add(-time.Minute), map[string]float64{"cn-hangzhou": 10}, "auto")
	job, err := te.eng.EnqueueInstanceAction(ctx, inst.ID, domain.ActionStop, false)
	if err != nil {
		t.Fatalf("enqueue stop: %v", err)
	}
	if job.Status != domain.JobQueued {
		t.Fatalf("job status: %s", job.Status)
	}
	te.drain(t)
	inst, _ = te.st.GetInstance(ctx, inst.ID)
	if !inst.ManualHold {
		t.Fatal("manual stop must set manual hold")
	}
	rt := te.runtime(t, inst.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopped)
	before := len(te.fake.calls())
	if err := te.eng.Tick(ctx, te.now.Add(2*time.Minute)); err != nil {
		t.Fatalf("tick: %v", err)
	}
	te.drain(t)
	if len(te.fake.calls()) != before {
		t.Fatalf("keepalive must not start manually stopped instance, calls=%#v", te.fake.calls())
	}
	// Manual start clears the hold.
	if _, err := te.eng.EnqueueInstanceAction(ctx, inst.ID, domain.ActionStart, false); err != nil {
		t.Fatalf("enqueue start: %v", err)
	}
	te.drain(t)
	inst, _ = te.st.GetInstance(ctx, inst.ID)
	if inst.ManualHold {
		t.Fatal("manual start should clear manual hold")
	}
	if calls := te.fake.calls(); len(calls) == 0 || calls[len(calls)-1] != "start:i-test-1" {
		t.Fatalf("expected start call, got %#v", calls)
	}
}

func TestMonthRolloverAutoRecoverRespectsSwitchAndManualHold(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	// Previous month ended latched, instance was stopped by guard.
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-11", 19, 95, time.Date(2026, 11, 30, 23, 0, 0, 0, domain.BillingZone), map[string]float64{"cn-hangzhou": 19}, "auto")
	if _, _, err := te.st.CreateLatch(ctx, te.pool.ID, "2026-11", 19); err != nil {
		t.Fatalf("latch: %v", err)
	}
	if err := te.st.SetGuardStoppedMonth(ctx, te.instance.ID, "2026-11"); err != nil {
		t.Fatalf("guard month: %v", err)
	}
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopped)
	te.fake.setTraffic(domain.ScopeChina, 0.5)

	// auto_recover off: no start.
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("auto recover off must not start, calls=%#v", calls)
	}
	prevLatch, _, _ := te.st.GetLatch(ctx, te.pool.ID, "2026-11")
	if prevLatch.State != domain.LatchResolved {
		t.Fatalf("previous latch should be resolved, got %s", prevLatch.State)
	}

	// auto_recover on but manual hold set: still no start.
	pool := te.pool
	pool.AutoRecover = true
	_ = te.st.UpdatePool(ctx, pool)
	_ = te.st.SetManualHold(ctx, te.instance.ID, true, &te.now)
	te.fake.setTraffic(domain.ScopeChina, 0.6)
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor 2: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("manual hold must block auto recover, calls=%#v", calls)
	}

	// Clear hold, simulate a new month rollover from a guard-stopped month again.
	_ = te.st.SetManualHold(ctx, te.instance.ID, false, nil)
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 0.7, 3.5, time.Date(2026, 12, 1, 0, 1, 0, 0, domain.BillingZone), map[string]float64{"cn-hangzhou": 0.7}, "auto")
	_ = te.st.SetGuardStoppedMonth(ctx, te.instance.ID, "2026-12")
	rt = te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.now = time.Date(2027, 1, 1, 0, 5, 0, 0, domain.BillingZone)
	te.eng.SetNow(func() time.Time { return te.now })
	te.fake.setTraffic(domain.ScopeChina, 0.02)
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now
	te.fake.instances["i-test-1"] = func() aliyun.InstanceInfo {
		info := te.fake.instances["i-test-1"]
		info.Status = domain.StatusStopped
		return info
	}()
	te.fake.mu.Unlock()
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor 3: %v", err)
	}
	te.drain(t)
	found := false
	for _, c := range te.fake.calls() {
		if c == "start:i-test-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected auto recover start, calls=%#v", te.fake.calls())
	}
}

func TestGuardStopFailureKeepsLatch(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	te.fake.setTraffic(domain.ScopeChina, 19.5)
	te.fake.controlErr = errors.New("simulated aliyun failure")
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor: %v", err)
	}
	jobs := te.drain(t)
	if len(jobs) != 1 || jobs[0].Status != domain.JobFailed {
		t.Fatalf("expected failed stop job, got %#v", jobs)
	}
	latch, ok, _ := te.st.GetLatch(ctx, te.pool.ID, "2026-12")
	if !ok || latch.State != domain.LatchActive {
		t.Fatalf("latch must remain active after failure: %#v", latch)
	}
	events, _ := te.st.ListEvents(ctx, 50)
	found := false
	for _, ev := range events {
		if ev.Type == "guard_stop_failed" && ev.Severity == "critical" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected critical guard_stop_failed event")
	}
}

func TestBatchStopAndUpdateSettings(t *testing.T) {
	te := setupEnv(t, domain.PanelMulti)
	ctx := context.Background()
	inst2, _ := te.st.CreateInstance(ctx, domain.Instance{PoolID: te.pool.ID, RegionID: "cn-hangzhou", InstanceID: "i-test-2", Name: "第二台", StopMode: domain.StopModeCharging, GuardAutoStop: true, ScheduleMode: domain.ScheduleSimple, StartTime: "08:00", StopTime: "23:30"})
	_ = te.st.SaveInstanceRuntime(ctx, domain.InstanceRuntime{InstanceID: inst2.ID, Status: domain.StatusRunning, CDTEligible: true, EligibilityReason: "ok"})
	te.fake.instances["i-test-2"] = aliyun.InstanceInfo{RegionID: "cn-hangzhou", InstanceID: "i-test-2", Name: "第二台", Status: domain.StatusRunning, CDTEligible: true}

	if _, err := te.eng.EnqueueBatch(ctx, BatchRequest{Action: domain.ActionStop, InstanceIDs: []int64{te.instance.ID, inst2.ID}}); err == nil {
		t.Fatal("batch stop without confirm must fail")
	}
	job, err := te.eng.EnqueueBatch(ctx, BatchRequest{Action: domain.ActionStop, InstanceIDs: []int64{te.instance.ID, inst2.ID}, Confirm: true})
	if err != nil {
		t.Fatalf("enqueue batch stop: %v", err)
	}
	te.drain(t)
	got, _ := te.st.GetJob(ctx, job.ID)
	if got.Status != domain.JobCompleted {
		t.Fatalf("batch job should complete, got %s: %s", got.Status, got.Error)
	}
	var result BatchResult
	if err := json.Unmarshal([]byte(got.Result), &result); err != nil {
		t.Fatalf("unmarshal batch result: %v", err)
	}
	if result.Summary.Completed != 2 || len(result.Items) != 2 {
		t.Fatalf("unexpected batch result: %#v", result)
	}
	for _, id := range []int64{te.instance.ID, inst2.ID} {
		inst, _ := te.st.GetInstance(ctx, id)
		if !inst.ManualHold {
			t.Fatalf("instance %d should have manual hold after batch stop", id)
		}
	}

	mode := domain.StopModeStopCharging
	keep := false
	job2, err := te.eng.EnqueueBatch(ctx, BatchRequest{Action: "update_settings", InstanceIDs: []int64{te.instance.ID, inst2.ID}, Settings: &BatchSettings{StopMode: &mode, KeepAliveEnabled: &keep}})
	if err != nil {
		t.Fatalf("enqueue batch update: %v", err)
	}
	te.drain(t)
	got2, _ := te.st.GetJob(ctx, job2.ID)
	if got2.Status != domain.JobCompleted {
		t.Fatalf("batch update failed: %s", got2.Error)
	}
	inst, _ := te.st.GetInstance(ctx, te.instance.ID)
	if inst.StopMode != domain.StopModeStopCharging || inst.KeepAliveEnabled {
		t.Fatalf("batch settings not applied: %#v", inst)
	}
}

func TestBatchUpdateSettingsSkipsIneligibleGuardAutoStop(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	rt := te.runtime(t, te.instance.ID)
	rt.CDTEligible = false
	if err := te.st.SaveInstanceRuntime(ctx, rt); err != nil {
		t.Fatalf("save runtime: %v", err)
	}
	guard := true
	job, err := te.eng.EnqueueBatch(ctx, BatchRequest{Action: "update_settings", InstanceIDs: []int64{te.instance.ID}, Settings: &BatchSettings{GuardAutoStop: &guard}})
	if err != nil {
		t.Fatalf("enqueue batch: %v", err)
	}
	te.drain(t)
	got, _ := te.st.GetJob(ctx, job.ID)
	if got.Status != domain.JobCompleted {
		t.Fatalf("batch job should complete, got %s: %s", got.Status, got.Error)
	}
	var result BatchResult
	if err := json.Unmarshal([]byte(got.Result), &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if result.Summary.Skipped != 1 || result.Summary.Failed != 0 || len(result.Items) != 1 || result.Items[0].Status != "skipped" {
		t.Fatalf("ineligible guard auto-stop must be skipped, got %#v", result)
	}
}

func TestScheduledStartStopAndKeepaliveHappyPaths(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	inst := te.instance
	inst.ScheduleEnabled = true
	inst.ScheduleMode = domain.ScheduleSimple
	inst.StartTime = "08:00"
	inst.StopTime = "23:30"
	inst.KeepAliveEnabled = false
	if err := te.st.UpdateInstance(ctx, inst); err != nil {
		t.Fatalf("update instance: %v", err)
	}
	// Instance starts the day stopped; a fresh pool sample exists.
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopped)

	te.now = time.Date(2026, 12, 19, 8, 1, 0, 0, domain.BillingZone)
	te.eng.SetNow(func() time.Time { return te.now })
	te.fake.setTraffic(domain.ScopeChina, 5)
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now.Add(-time.Minute)
	te.fake.mu.Unlock()
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 5, 25, te.now.Add(-time.Minute), map[string]float64{"cn-hangzhou": 5}, "auto")
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick start: %v", err)
	}
	jobs := te.drain(t)
	actionJobs := make([]domain.Job, 0, 1)
	for _, j := range jobs {
		if j.Type == domain.JobInstanceAction {
			actionJobs = append(actionJobs, j)
		}
	}
	if len(actionJobs) != 1 || actionJobs[0].Status != domain.JobCompleted {
		t.Fatalf("expected one completed scheduled start job, got %#v (all=%#v)", actionJobs, jobs)
	}
	if calls := te.fake.calls(); len(calls) != 1 || calls[0] != "start:i-test-1" {
		t.Fatalf("expected start call, got %#v", calls)
	}
	rt = te.runtime(t, te.instance.ID)
	if rt.Status != domain.StatusStarting {
		t.Fatalf("expected Starting after scheduled start, got %s", rt.Status)
	}
	// Duplicate tick inside the same compensation window must not start twice.
	if err := te.eng.Tick(ctx, te.now.Add(2*time.Minute)); err != nil {
		t.Fatalf("tick duplicate: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 1 {
		t.Fatalf("scheduled start must be idempotent per cycle, calls=%#v", calls)
	}

	// Scheduled stop at 23:30.
	te.now = time.Date(2026, 12, 19, 23, 31, 0, 0, domain.BillingZone)
	te.eng.SetNow(func() time.Time { return te.now })
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now.Add(-time.Minute)
	te.fake.mu.Unlock()
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 6, 30, te.now.Add(-time.Minute), map[string]float64{"cn-hangzhou": 6}, "auto")
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)
	// Pretend the quick status refresh finished.
	rt = te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusRunning
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusRunning)
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick stop: %v", err)
	}
	te.drain(t)
	calls := te.fake.calls()
	if len(calls) != 2 || calls[1] != "stop:i-test-1" {
		t.Fatalf("expected scheduled stop call, got %#v", calls)
	}
	inst, _ = te.st.GetInstance(ctx, te.instance.ID)
	if inst.ManualHold {
		t.Fatal("scheduled stop must not set manual hold")
	}

	// Positive keepalive path: no schedule, stopped unexpectedly, fresh data.
	inst.ScheduleEnabled = false
	inst.KeepAliveEnabled = true
	_ = te.st.UpdateInstance(ctx, inst)
	rt = te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	rt.KeepAliveFailures = 2
	rt.KeepAliveNextAt = nil
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	_ = te.st.UpdateKeepAliveState(ctx, te.instance.ID, 2, nil)
	te.fake.setStatus("i-test-1", domain.StatusStopped)
	te.now = time.Date(2026, 12, 19, 23, 36, 0, 0, domain.BillingZone)
	te.eng.SetNow(func() time.Time { return te.now })
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 6.1, 30.5, te.now.Add(-time.Minute), map[string]float64{"cn-hangzhou": 6.1}, "auto")
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick keepalive: %v", err)
	}
	te.drain(t)
	calls = te.fake.calls()
	if len(calls) != 3 || calls[2] != "start:i-test-1" {
		t.Fatalf("expected keepalive start call, got %#v", calls)
	}
	rt = te.runtime(t, te.instance.ID)
	if rt.KeepAliveFailures != 0 || rt.KeepAliveNextAt != nil {
		t.Fatalf("successful keepalive must reset failure state: %#v", rt)
	}
}

func TestBillingRefreshStoresCache(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	te.fake.balance = aliyun.BillingBalance{Amount: 88.5, Currency: "CNY"}
	te.fake.bills = aliyun.BillingCosts{ByItem: map[string]float64{"i-test-1": 12.34}, Currency: "CNY"}
	te.fake.cdtBill = aliyun.BillingCosts{Total: 3.21, Currency: "CNY"}
	job, _, err := te.eng.enqueue(ctx, domain.Job{Type: domain.JobBillingRefresh, AccountID: te.account.ID})
	if err != nil {
		t.Fatalf("enqueue billing: %v", err)
	}
	te.drain(t)
	got, _ := te.st.GetJob(ctx, job.ID)
	if got.Status != domain.JobCompleted {
		t.Fatalf("billing job failed: %s", got.Error)
	}
	view, err := te.st.BuildBillingView(ctx, te.now)
	if err != nil {
		t.Fatalf("billing view: %v", err)
	}
	if len(view.Accounts) != 1 {
		t.Fatalf("expected 1 account, got %#v", view.Accounts)
	}
	a := view.Accounts[0]
	if a.Balance == nil || *a.Balance != 88.5 || a.CDTBill == nil || *a.CDTBill != 3.21 || len(a.InstanceBills) != 1 || a.InstanceBills[0].Amount == nil || *a.InstanceBills[0].Amount != 12.34 {
		t.Fatalf("unexpected billing view: %#v", a)
	}
}

func TestBillingPartialFailureMarksJobFailed(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	te.fake.balanceErr = errors.New("balance forbidden")
	job, _, err := te.eng.enqueue(ctx, domain.Job{Type: domain.JobBillingRefresh, AccountID: te.account.ID})
	if err != nil {
		t.Fatalf("enqueue billing: %v", err)
	}
	te.drain(t)
	got, _ := te.st.GetJob(ctx, job.ID)
	if got.Status != domain.JobFailed {
		t.Fatalf("partial billing failure must fail job, got status=%s result=%q", got.Status, got.Result)
	}
	if !strings.Contains(got.Error, "余额") || !strings.Contains(got.Error, "balance forbidden") {
		t.Fatalf("job error should describe failed component: %q", got.Error)
	}
	view, err := te.st.BuildBillingView(ctx, te.now)
	if err != nil {
		t.Fatalf("billing view: %v", err)
	}
	if len(view.Accounts) != 1 {
		t.Fatalf("expected one account, got %#v", view.Accounts)
	}
	if view.Accounts[0].BalanceError == "" {
		t.Fatalf("balance error must be persisted for UI: %#v", view.Accounts[0])
	}
	if view.Accounts[0].CDTBill == nil {
		t.Fatalf("successful CDT bill should still be cached on partial failure: %#v", view.Accounts[0])
	}
}

func TestRefreshStatusResetsKeepAliveFailuresOnRunning(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	rt.KeepAliveFailures = 3
	nextAt := te.now.Add(15 * time.Minute)
	rt.KeepAliveNextAt = &nextAt
	if err := te.st.SaveInstanceRuntime(ctx, rt); err != nil {
		t.Fatalf("save runtime: %v", err)
	}
	if err := te.st.UpdateKeepAliveState(ctx, te.instance.ID, 3, &nextAt); err != nil {
		t.Fatalf("seed keepalive state: %v", err)
	}
	// The provider fake reports the instance as Running (set in setupEnv).
	if _, err := te.eng.runRefreshStatus(ctx, domain.Job{InstanceID: te.instance.ID}); err != nil {
		t.Fatalf("refresh status: %v", err)
	}
	got := te.runtime(t, te.instance.ID)
	if got.Status != domain.StatusRunning || got.KeepAliveFailures != 0 || got.KeepAliveNextAt != nil {
		t.Fatalf("observing Running must clear stale keepalive failure state: %#v", got)
	}
}

func TestMonitorRefreshResetsKeepAliveFailuresOnRunning(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	rt.KeepAliveFailures = 2
	nextAt := te.now.Add(10 * time.Minute)
	rt.KeepAliveNextAt = &nextAt
	if err := te.st.SaveInstanceRuntime(ctx, rt); err != nil {
		t.Fatalf("save runtime: %v", err)
	}
	if err := te.st.UpdateKeepAliveState(ctx, te.instance.ID, 2, &nextAt); err != nil {
		t.Fatalf("seed keepalive state: %v", err)
	}
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor: %v", err)
	}
	got := te.runtime(t, te.instance.ID)
	if got.Status != domain.StatusRunning || got.KeepAliveFailures != 0 || got.KeepAliveNextAt != nil {
		t.Fatalf("monitor status refresh must clear stale keepalive failure state: %#v", got)
	}
}

func TestKeepAliveFailureOnAlreadyRunningInstanceClearsState(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusRunning
	rt.KeepAliveFailures = 2
	nextAt := te.now.Add(5 * time.Minute)
	rt.KeepAliveNextAt = &nextAt
	if err := te.st.SaveInstanceRuntime(ctx, rt); err != nil {
		t.Fatalf("save runtime: %v", err)
	}
	if err := te.st.UpdateKeepAliveState(ctx, te.instance.ID, 2, &nextAt); err != nil {
		t.Fatalf("seed keepalive state: %v", err)
	}
	te.eng.handleActionFailure(ctx, actionPayload{InstanceID: te.instance.ID, Source: domain.SourceKeepAlive}, errors.New("stale already-running error"))
	got := te.runtime(t, te.instance.ID)
	if got.KeepAliveFailures != 0 || got.KeepAliveNextAt != nil {
		t.Fatalf("stale failure on a running instance must clear keepalive state: %#v", got)
	}
	events, _ := te.st.ListEvents(ctx, 20)
	for _, ev := range events {
		if ev.Type == "keepalive_failed" {
			t.Fatalf("stale failure on running instance must not emit keepalive_failed: %#v", ev)
		}
	}
}

func TestHistoryUsesHourlyRollupForMonth(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 0, 10, 0, 0, domain.BillingZone)
	for i := 0; i < 30; i++ {
		_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", float64(i)*0.5, float64(i)*2.5, base.Add(time.Duration(i)*time.Hour), map[string]float64{"cn-hangzhou": float64(i) * 0.5}, "auto")
	}
	hist, err := te.st.GetHistory(ctx, te.pool.ID, "month", te.now)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(hist.Points) < 20 {
		t.Fatalf("expected hourly history points, got %d", len(hist.Points))
	}
	if hist.Points[0].UsedGB != 0 {
		t.Fatalf("first point: %#v", hist.Points[0])
	}
}

func TestEvaluateGuardResolvesLatchWhenConfigChangedMidCycle(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	// The monitor cycle still carries the old thresholds (stop 18GB), but the
	// pool was updated meanwhile to safe thresholds (stop 90GB).
	updated := te.pool
	updated.QuotaGB, updated.WarningGB, updated.StopGB = 100, 80, 90
	if err := te.st.UpdatePool(ctx, updated); err != nil {
		t.Fatalf("update pool: %v", err)
	}
	settings, err := te.st.GetSettings(ctx)
	if err != nil {
		t.Fatalf("settings: %v", err)
	}
	rt := domain.PoolRuntime{PoolID: te.pool.ID, BillingMonth: "2026-12", UsedGB: 19.2, Percentage: 96}
	instances := []domain.Instance{te.instance}
	statuses := map[int64]string{te.instance.ID: domain.StatusRunning}
	te.eng.evaluateGuard(ctx, &settings, te.pool, rt, instances, statuses, te.now, settings.GuardIntervalSec)
	latch, ok, err := te.st.GetLatch(ctx, te.pool.ID, "2026-12")
	if err != nil {
		t.Fatalf("get latch: %v", err)
	}
	if ok && latch.State != domain.LatchResolved {
		t.Fatalf("latch armed from stale thresholds must be resolved immediately, got %#v", latch)
	}
	events, _ := te.st.ListEvents(ctx, 20)
	for _, ev := range events {
		if ev.Type == "guard_triggered" {
			t.Fatalf("stale-threshold latch must not emit guard_triggered: %#v", ev)
		}
	}
	if active, _ := te.st.ListActiveJobs(ctx, domain.JobInstanceAction); len(active) != 0 {
		t.Fatalf("stale-threshold latch must not enqueue stops: %#v", active)
	}
}

func TestGuardModeOffDoesNotEmitWarning(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	te.pool.GuardMode = domain.GuardModeOff
	if err := te.st.UpdatePool(ctx, te.pool); err != nil {
		t.Fatalf("update pool: %v", err)
	}
	te.fake.setTraffic(domain.ScopeChina, 17)
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor: %v", err)
	}
	events, _ := te.st.ListEvents(ctx, 100)
	for _, ev := range events {
		if ev.Type == "guard_warning" || ev.Type == "guard_triggered" || ev.Type == "guard_stop_line" {
			t.Fatalf("guard mode off must not emit guard events, got %#v", ev)
		}
	}
}

func TestGuardStopSkippedWhenLatchOverriddenBeforeExecution(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	te.fake.setTraffic(domain.ScopeChina, 19.2)
	if _, err := te.eng.runMonitorPool(ctx, domain.Job{PoolID: te.pool.ID}, "auto"); err != nil {
		t.Fatalf("monitor: %v", err)
	}
	if err := te.st.SetLatchState(ctx, te.pool.ID, "2026-12", domain.LatchOverridden, "admin_override"); err != nil {
		t.Fatalf("override latch: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("pending guard stop must not execute after override, got %#v", calls)
	}
	latch, _, _ := te.st.GetLatch(ctx, te.pool.ID, "2026-12")
	if latch.State != domain.LatchOverridden {
		t.Fatalf("latch should remain overridden, got %#v", latch)
	}
}

func TestBatchStopFailurePreservesManualHold(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	if err := te.st.SetManualHold(ctx, te.instance.ID, true, &te.now); err != nil {
		t.Fatalf("set hold: %v", err)
	}
	te.fake.controlErr = errors.New("aliyun stop failed")
	job, err := te.eng.EnqueueBatch(ctx, BatchRequest{Action: domain.ActionStop, InstanceIDs: []int64{te.instance.ID}, Confirm: true})
	if err != nil {
		t.Fatalf("enqueue batch: %v", err)
	}
	te.drain(t)
	inst, _ := te.st.GetInstance(ctx, te.instance.ID)
	if !inst.ManualHold {
		t.Fatal("failed batch stop must not clear an existing manual hold")
	}
	got, _ := te.st.GetJob(ctx, job.ID)
	if got.Status != domain.JobCompleted {
		t.Fatalf("batch job should complete with failed item, got %#v", got)
	}
}

func TestEnqueueInstanceActionRejectsConflictingPendingAction(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	first, err := te.eng.EnqueueInstanceAction(ctx, te.instance.ID, domain.ActionStop, false)
	if err != nil {
		t.Fatalf("enqueue stop: %v", err)
	}
	again, err := te.eng.EnqueueInstanceAction(ctx, te.instance.ID, domain.ActionStop, false)
	if err != nil || again.ID != first.ID {
		t.Fatalf("same action should reuse active job: %#v err=%v", again, err)
	}
	_, err = te.eng.EnqueueInstanceAction(ctx, te.instance.ID, domain.ActionStart, false)
	var aerr *ActionError
	if !errors.As(err, &aerr) || aerr.Code != "instance_action_pending" {
		t.Fatalf("expected instance_action_pending for conflicting action, got %v", err)
	}
}

func TestConcurrentManualActionsEnqueueSingleJob(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	const workers = 8
	start := make(chan struct{})
	ids := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			job, err := te.eng.EnqueueInstanceAction(ctx, te.instance.ID, domain.ActionStop, false)
			ids[index], errs[index] = job.ID, err
		}(i)
	}
	close(start)
	wg.Wait()
	first := ""
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d: %v", i, errs[i])
		}
		if first == "" {
			first = ids[i]
		}
		if ids[i] != first {
			t.Fatalf("concurrent identical requests must reuse one job, got %q and %q", ids[i], first)
		}
	}
	active, err := te.st.ListActiveJobs(ctx, domain.JobInstanceAction)
	if err != nil {
		t.Fatalf("list active jobs: %v", err)
	}
	if len(active) != 1 {
		t.Fatalf("expected exactly 1 queued action job, got %d: %#v", len(active), active)
	}
}

func TestEnqueueInstanceActionDoesNotReuseAutomaticJob(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	payload, _ := json.Marshal(actionPayload{InstanceID: te.instance.ID, Action: domain.ActionStop, Source: domain.SourceGuard})
	if _, _, err := te.st.EnqueueJob(ctx, domain.Job{
		Type: domain.JobInstanceAction, PoolID: te.pool.ID, InstanceID: te.instance.ID, Payload: string(payload),
	}); err != nil {
		t.Fatalf("seed guard job: %v", err)
	}
	// A manual stop must not be merged into a pending guard stop: the manual
	// hold side effect would be lost.
	_, err := te.eng.EnqueueInstanceAction(ctx, te.instance.ID, domain.ActionStop, false)
	var aerr *ActionError
	if !errors.As(err, &aerr) || aerr.Code != "instance_action_pending" {
		t.Fatalf("expected instance_action_pending instead of reusing guard job, got %v", err)
	}
}

func TestEnqueuePoolRefreshDoesNotReuseCompletedJob(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	first, err := te.eng.EnqueuePoolRefresh(ctx, te.pool.ID)
	if err != nil {
		t.Fatalf("enqueue refresh: %v", err)
	}
	second, err := te.eng.EnqueuePoolRefresh(ctx, te.pool.ID)
	if err != nil || second.ID != first.ID {
		t.Fatalf("active refresh should be reused: %#v err=%v", second, err)
	}
	te.drain(t)
	got, _ := te.st.GetJob(ctx, first.ID)
	if got.Status != domain.JobCompleted {
		t.Fatalf("refresh job status = %s: %s", got.Status, got.Error)
	}
	third, err := te.eng.EnqueuePoolRefresh(ctx, te.pool.ID)
	if err != nil {
		t.Fatalf("third refresh: %v", err)
	}
	if third.ID == first.ID || third.Status != domain.JobQueued {
		t.Fatalf("manual refresh after completion must enqueue a fresh job, got %#v (first=%s)", third, first.ID)
	}
}

func TestManualHoldBlocksScheduledStart(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	inst := te.instance
	inst.ScheduleEnabled = true
	inst.ScheduleMode = domain.ScheduleSimple
	inst.StartTime = "08:00"
	inst.StopTime = "23:30"
	if err := te.st.UpdateInstance(ctx, inst); err != nil {
		t.Fatalf("update instance: %v", err)
	}
	if err := te.st.SetManualHold(ctx, inst.ID, true, &te.now); err != nil {
		t.Fatalf("set manual hold: %v", err)
	}
	rt := te.runtime(t, inst.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopped)

	te.now = time.Date(2026, 12, 19, 8, 2, 0, 0, domain.BillingZone)
	te.eng.SetNow(func() time.Time { return te.now })
	te.fake.mu.Lock()
	te.fake.fetchedAt = te.now.Add(-time.Minute)
	te.fake.mu.Unlock()
	te.fake.setTraffic(domain.ScopeChina, 5)
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 5, 25, te.now.Add(-time.Minute), map[string]float64{"cn-hangzhou": 5}, "auto")
	_ = te.st.MarkPoolAttempt(ctx, te.pool.ID, te.now)
	if err := te.eng.Tick(ctx, te.now); err != nil {
		t.Fatalf("tick: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("scheduled start must not run while manual hold is set, calls=%#v", calls)
	}

	// A scheduled start job that was already queued before the hold still gets skipped.
	payload, _ := json.Marshal(actionPayload{InstanceID: inst.ID, Action: domain.ActionStart, Source: domain.SourceSchedule})
	if _, _, err := te.eng.enqueue(ctx, domain.Job{Type: domain.JobInstanceAction, PoolID: te.pool.ID, InstanceID: inst.ID, Payload: string(payload)}); err != nil {
		t.Fatalf("enqueue queued start: %v", err)
	}
	te.drain(t)
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("already queued auto start must be skipped under manual hold, calls=%#v", calls)
	}
}

func TestManualStartClearsGuardStoppedMonth(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	if err := te.st.SetGuardStoppedMonth(ctx, te.instance.ID, "2026-12"); err != nil {
		t.Fatalf("set guard month: %v", err)
	}
	if err := te.st.SetManualHold(ctx, te.instance.ID, true, &te.now); err != nil {
		t.Fatalf("set manual hold: %v", err)
	}
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopped)
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 5, 25, te.now.Add(-time.Minute), map[string]float64{"cn-hangzhou": 5}, "auto")
	if _, err := te.eng.EnqueueInstanceAction(ctx, te.instance.ID, domain.ActionStart, false); err != nil {
		t.Fatalf("enqueue start: %v", err)
	}
	te.drain(t)
	inst, _ := te.st.GetInstance(ctx, te.instance.ID)
	if inst.ManualHold || inst.GuardStoppedMonth != "" {
		t.Fatalf("manual start must clear manual hold and guard-stopped month, got %#v", inst)
	}
	if calls := te.fake.calls(); len(calls) != 1 || calls[0] != "start:i-test-1" {
		t.Fatalf("unexpected calls: %#v", calls)
	}
}

func TestManualActionRejectedWhileBatchQueued(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	if _, err := te.eng.EnqueueBatch(ctx, BatchRequest{Action: domain.ActionStop, InstanceIDs: []int64{te.instance.ID}, Confirm: true}); err != nil {
		t.Fatalf("enqueue batch: %v", err)
	}
	_, err := te.eng.EnqueueInstanceAction(ctx, te.instance.ID, domain.ActionStart, false)
	var aerr *ActionError
	if !errors.As(err, &aerr) || aerr.Code != "instance_action_pending" {
		t.Fatalf("expected instance_action_pending while batch covers instance, got %v", err)
	}
}

func TestBatchSkipsInstanceWithActiveSingleAction(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()
	payload, _ := json.Marshal(actionPayload{InstanceID: te.instance.ID, Action: domain.ActionStart, Source: domain.SourceManual})
	if _, _, err := te.st.EnqueueJob(ctx, domain.Job{Type: domain.JobInstanceAction, PoolID: te.pool.ID, InstanceID: te.instance.ID, Payload: string(payload)}); err != nil {
		t.Fatalf("seed active action: %v", err)
	}
	batch, err := te.eng.EnqueueBatch(ctx, BatchRequest{Action: domain.ActionStop, InstanceIDs: []int64{te.instance.ID}, Confirm: true})
	if err != nil {
		t.Fatalf("enqueue batch: %v", err)
	}
	result, err := te.eng.runBatchJob(ctx, batch)
	if err != nil {
		t.Fatalf("run batch: %v", err)
	}
	var parsed BatchResult
	if err := json.Unmarshal([]byte(result), &parsed); err != nil {
		t.Fatalf("parse batch result: %v", err)
	}
	if parsed.Summary.Skipped != 1 || parsed.Summary.Failed != 0 || len(parsed.Items) != 1 || parsed.Items[0].Status != "skipped" {
		t.Fatalf("unexpected batch result: %#v", parsed)
	}
	if calls := te.fake.calls(); len(calls) != 0 {
		t.Fatalf("batch must not act while a single-instance action is pending, calls=%#v", calls)
	}
}

var _ = filepath.Join
