package engine

import (
	"testing"
	"time"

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
