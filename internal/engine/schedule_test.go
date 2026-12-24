package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"cdtguard/internal/aliyun"
	"cdtguard/internal/domain"
)

func TestDueScheduledActionSimpleSimpleAndOvernight(t *testing.T) {
	loc := domain.BillingZone
	inst := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "08:00", StopTime: "23:30"}

	act, ok := dueScheduledAction(inst, time.Date(2026, 12, 19, 8, 5, 0, 0, loc), loc)
	if !ok || act.Action != domain.ActionStart || act.EventKey != "schedule:0:2026-12-19:start" {
		t.Fatalf("expected start action, got %#v ok=%v", act, ok)
	}
	act, ok = dueScheduledAction(inst, time.Date(2026, 12, 19, 23, 35, 0, 0, loc), loc)
	if !ok || act.Action != domain.ActionStop || act.EventKey != "schedule:0:2026-12-19:stop" {
		t.Fatalf("expected stop action, got %#v ok=%v", act, ok)
	}
	if _, ok = dueScheduledAction(inst, time.Date(2026, 12, 19, 12, 0, 0, 0, loc), loc); ok {
		t.Fatal("no action should be due at noon")
	}
	if _, ok = dueScheduledAction(inst, time.Date(2026, 12, 19, 8, 25, 0, 0, loc), loc); ok {
		t.Fatal("action outside 10-minute compensation window must not be due")
	}

	// Overnight window: 23:00 -> 07:00. The 07:02 stop belongs to the cycle that began yesterday.
	overnight := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "23:00", StopTime: "07:00"}
	act, ok = dueScheduledAction(overnight, time.Date(2026, 12, 20, 7, 2, 0, 0, loc), loc)
	if !ok || act.Action != domain.ActionStop || act.EventKey != "schedule:0:2026-12-19:stop" {
		t.Fatalf("expected overnight stop keyed to 2026-12-19, got %#v ok=%v", act, ok)
	}
	if !inSimpleRunningWindow(time.Date(2026, 12, 20, 6, 0, 0, 0, loc), "23:00", "07:00") {
		t.Fatal("06:00 should be inside overnight window")
	}
	if inSimpleRunningWindow(time.Date(2026, 12, 20, 12, 0, 0, 0, loc), "23:00", "07:00") {
		t.Fatal("12:00 should be outside overnight window")
	}

	// Compensation window must still catch a 23:58 action when the tick happens after midnight.
	late := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "23:58", StopTime: "07:00"}
	act, ok = dueScheduledAction(late, time.Date(2026, 12, 20, 0, 2, 0, 0, loc), loc)
	if !ok || act.Action != domain.ActionStart || act.EventKey != "schedule:0:2026-12-19:start" {
		t.Fatalf("expected cross-midnight compensation start, got %#v ok=%v", act, ok)
	}
}

func TestDueScheduledActionAfterMidnightKeepsPreviousCycleKey(t *testing.T) {
	loc := domain.BillingZone
	inst := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "08:00", StopTime: "23:55"}
	// The 23:55 stop from Dec 19 caught at 00:02 on Dec 20 must stay keyed to
	// Dec 19; claiming the Dec 20 key would suppress the Dec 20 stop later.
	act, ok := dueScheduledAction(inst, time.Date(2026, 12, 20, 0, 2, 0, 0, loc), loc)
	if !ok || act.Action != domain.ActionStop || act.EventKey != "schedule:0:2026-12-19:stop" {
		t.Fatalf("expected previous-day stop key, got %#v ok=%v", act, ok)
	}
	act2, ok := dueScheduledAction(inst, time.Date(2026, 12, 20, 23, 56, 0, 0, loc), loc)
	if !ok || act2.Action != domain.ActionStop || act2.EventKey != "schedule:0:2026-12-20:stop" {
		t.Fatalf("expected current-day stop key, got %#v ok=%v", act2, ok)
	}
	if act.EventKey == act2.EventKey {
		t.Fatal("compensated stop and next-day stop must use distinct event keys")
	}
}

func TestDueScheduledActionStopTakesPrecedenceOverStart(t *testing.T) {
	loc := domain.BillingZone
	inst := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleAdvanced, StartCron: "0 8 * * *", StopCron: "0 8 * * *"}
	now := time.Date(2026, 12, 19, 8, 2, 0, 0, loc)
	act, ok := dueScheduledAction(inst, now, loc)
	if !ok || act.Action != domain.ActionStop {
		t.Fatalf("stop must take precedence when both cron expressions fire, got %#v ok=%v", act, ok)
	}
	if err := ValidateSchedule(domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleAdvanced}); err == nil {
		t.Fatal("advanced schedule without cron expressions must be rejected")
	}
	if err := ValidateSchedule(domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "25:00", StopTime: "07:00"}); err == nil {
		t.Fatal("invalid clock time must be rejected")
	}
	if err := ValidateSchedule(domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "8:00", StopTime: "08:00"}); err == nil {
		t.Fatal("equivalent clock times must be rejected regardless of zero padding")
	}
}

func TestDueScheduledActionPicksMostRecentWithinWindow(t *testing.T) {
	loc := domain.BillingZone
	// Cron: stop at 08:00, start at 08:05. Recovering at 08:06 must run START.
	cronInst := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleAdvanced, StopCron: "0 8 * * *", StartCron: "5 8 * * *"}
	now := time.Date(2026, 12, 19, 8, 6, 0, 0, loc)
	act, ok := dueScheduledAction(cronInst, now, loc)
	if !ok || act.Action != domain.ActionStart {
		t.Fatalf("expected most recent action (start at 08:05) after restart at 08:06, got %#v ok=%v", act, ok)
	}
	// Reverse order: start at 08:00, stop at 08:05 -> most recent is stop.
	cronInst.StartCron, cronInst.StopCron = "0 8 * * *", "5 8 * * *"
	act, ok = dueScheduledAction(cronInst, now, loc)
	if !ok || act.Action != domain.ActionStop {
		t.Fatalf("expected most recent action (stop at 08:05), got %#v ok=%v", act, ok)
	}

	// Simple schedule where start and stop are close in a narrow window:
	// stop=08:00, start=08:05 (startMin > stopMin). At 08:06 the latest action is start.
	simpleInst := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StopTime: "08:00", StartTime: "08:05"}
	act, ok = dueScheduledAction(simpleInst, now, loc)
	if !ok || act.Action != domain.ActionStart || act.EventKey != "schedule:0:2026-12-19:start" {
		t.Fatalf("expected simple start 08:05 to win over stop 08:00 at 08:06, got %#v ok=%v", act, ok)
	}
	// At 08:00:30 (same minute only stop fired), start is not yet due -> stop wins.
	act, ok = dueScheduledAction(simpleInst, time.Date(2026, 12, 19, 8, 0, 30, 0, loc), loc)
	if !ok || act.Action != domain.ActionStop {
		t.Fatalf("expected stop at 08:00 before start 08:05, got %#v ok=%v", act, ok)
	}
}

func TestProcessJobTimeoutMarksFailedAndPersistsKeepAliveBackoff(t *testing.T) {
	te := setupEnv(t, domain.PanelSingle)
	ctx := context.Background()

	// Provider whose ControlInstance hangs until the job context expires.
	te.fake.controlErr = nil
	hangProvider := &ctxBlockingProvider{Provider: te.fake}
	te.eng.provider = hangProvider
	te.eng.jobTimeoutFn = func(string) time.Duration { return 60 * time.Millisecond }

	inst := te.instance
	inst.KeepAliveEnabled = true
	_ = te.st.UpdateInstance(ctx, inst)
	rt := te.runtime(t, te.instance.ID)
	rt.Status = domain.StatusStopped
	_ = te.st.SaveInstanceRuntime(ctx, rt)
	te.fake.setStatus("i-test-1", domain.StatusStopped)
	// Fresh traffic so stale data does not skip the keepalive job.
	_ = te.st.SavePoolSample(ctx, te.pool.ID, "2026-12", 5, 25, te.now, map[string]float64{"cn-hangzhou": 5}, "auto")

	payload, _ := json.Marshal(actionPayload{InstanceID: te.instance.ID, Action: domain.ActionStart, Source: domain.SourceKeepAlive})
	job, _, err := te.eng.enqueue(ctx, domain.Job{Type: domain.JobInstanceAction, PoolID: te.pool.ID, InstanceID: te.instance.ID, Payload: string(payload)})
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	te.drain(t)

	stored, err := te.st.GetJob(ctx, job.ID)
	if err != nil || stored.Status != domain.JobFailed {
		t.Fatalf("expected timed-out job persisted as failed (not stuck running), got %#v err=%v", stored, err)
	}
	// Even though jobCtx was already canceled when ControlInstance returned,
	// handleActionFailure must persist keepalive backoff with detached context.
	after := te.runtime(t, te.instance.ID)
	if after.KeepAliveFailures != 1 || after.KeepAliveNextAt == nil {
		t.Fatalf("keepalive failure state lost after job timeout: failures=%d next=%v", after.KeepAliveFailures, after.KeepAliveNextAt)
	}
}

type ctxBlockingProvider struct {
	aliyun.Provider
}

func (p *ctxBlockingProvider) ControlInstance(ctx context.Context, cred aliyun.Credentials, region, instanceID, action, stopMode string) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestRunningWindowOpen(t *testing.T) {
	loc := domain.BillingZone
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, loc)
	if !runningWindowOpen(domain.Instance{}, now, loc) {
		t.Fatal("keepalive window without schedule should be open")
	}
	sched := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "08:00", StopTime: "23:30"}
	if !runningWindowOpen(sched, now, loc) {
		t.Fatal("10:00 should be inside 08:00-23:30")
	}
	sched.StartTime = "23:30"
	sched.StopTime = "08:00"
	if !runningWindowOpen(sched, time.Date(2026, 12, 19, 1, 0, 0, 0, loc), loc) {
		t.Fatal("01:00 should be inside overnight 23:30-08:00")
	}
	if runningWindowOpen(sched, now, loc) {
		t.Fatal("10:00 should be outside overnight 23:30-08:00")
	}
	bad := domain.Instance{ScheduleEnabled: true, ScheduleMode: domain.ScheduleSimple, StartTime: "bad", StopTime: "08:00"}
	if runningWindowOpen(bad, now, loc) {
		t.Fatal("invalid schedule must fail closed for keepalive")
	}
}
