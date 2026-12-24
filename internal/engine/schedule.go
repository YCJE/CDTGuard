package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"cdtguard/internal/domain"
	"cdtguard/internal/scheduler"
	"cdtguard/internal/store"
)

const scheduleCompensationWindow = 10 * time.Minute

func parseClockTime(value string) (int, int, error) {
	parts := strings.Split(strings.TrimSpace(strings.ReplaceAll(value, "：", ":")), ":")
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("invalid time %q, expected HH:MM", value)
	}
	hour, errH := strconv.Atoi(parts[0])
	minute, errM := strconv.Atoi(parts[1])
	if errH != nil || errM != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, 0, fmt.Errorf("invalid time %q, expected HH:MM", value)
	}
	return hour, minute, nil
}

func ValidateClockTime(value string) error {
	_, _, err := parseClockTime(value)
	return err
}

// clockDueOccurrence returns today's or yesterday's occurrence of hhmm when it
// falls inside the compensation window ending at now. Returning the actual
// occurrence (instead of just a boolean) lets callers key the event to the
// correct day even when a late tick runs after midnight.
func clockDueOccurrence(now time.Time, hhmm string, window time.Duration) (time.Time, bool) {
	hour, minute, err := parseClockTime(hhmm)
	if err != nil {
		return time.Time{}, false
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
	for _, target := range []time.Time{today, today.AddDate(0, 0, -1)} {
		delta := now.Sub(target)
		if delta >= 0 && delta <= window {
			return target, true
		}
	}
	return time.Time{}, false
}

func isOvernight(start, stop string) bool {
	sh, sm, errS := parseClockTime(start)
	eh, em, errE := parseClockTime(stop)
	if errS != nil || errE != nil {
		return false
	}
	return sh*60+sm > eh*60+em
}

// simpleCycleDate identifies the date on which a schedule occurrence belongs.
// For an overnight window the early-morning stop still belongs to the cycle
// that began the previous day. The date is derived from the occurrence itself
// rather than the current time so a compensation-window stop caught at 00:02
// does not claim the following day's stop event key.
func simpleCycleDate(occurrence time.Time, start, stop string) string {
	if isOvernight(start, stop) {
		if sh, sm, err := parseClockTime(start); err == nil && occurrence.Hour()*60+occurrence.Minute() < sh*60+sm {
			return occurrence.AddDate(0, 0, -1).Format("2006-01-02")
		}
	}
	return occurrence.Format("2006-01-02")
}

func inSimpleRunningWindow(now time.Time, start, stop string) bool {
	sh, sm, errS := parseClockTime(start)
	eh, em, errE := parseClockTime(stop)
	if errS != nil || errE != nil {
		return false
	}
	current := now.Hour()*60 + now.Minute()
	startMin := sh*60 + sm
	stopMin := eh*60 + em
	if startMin == stopMin {
		return false
	}
	if startMin < stopMin {
		return current >= startMin && current < stopMin
	}
	return current >= startMin || current < stopMin
}

// runningWindowOpen reports whether keepalive is allowed to start an instance now.
// Without a schedule it is always open. With a schedule, invalid configuration fails closed.
func runningWindowOpen(inst domain.Instance, now time.Time, loc *time.Location) bool {
	if !inst.ScheduleEnabled {
		return true
	}
	local := now.In(loc)
	mode := inst.ScheduleMode
	if mode == "" {
		mode = domain.ScheduleSimple
	}
	if mode == domain.ScheduleAdvanced {
		if inst.StartCron == "" {
			return false
		}
		return scheduler.InRunningWindow(inst.StartCron, inst.StopCron, local)
	}
	if inst.StartTime == "" {
		return false
	}
	return inSimpleRunningWindow(local, inst.StartTime, inst.StopTime)
}

type ScheduledAction struct {
	Action   string
	EventKey string
}

// dueScheduledAction returns the single most recent scheduled action due for an
// instance within the compensation window. When start and stop both fall inside
// the window, the later occurrence wins (for example stop 08:00 + start 08:05
// recovered at 08:06 must start, not stop); ties at the same minute break in favor
// of stop. Keying by the chosen occurrence's own cycle keeps compensation safe.
func dueScheduledAction(inst domain.Instance, now time.Time, loc *time.Location) (ScheduledAction, bool) {
	if !inst.ScheduleEnabled {
		return ScheduledAction{}, false
	}
	local := now.In(loc)
	mode := inst.ScheduleMode
	if mode == "" {
		mode = domain.ScheduleSimple
	}
	type candidate struct {
		action     string
		occurrence time.Time
		due        bool
	}
	if mode == domain.ScheduleAdvanced {
		candidates := []candidate{
			{action: domain.ActionStop},
			{action: domain.ActionStart},
		}
		expressions := []string{inst.StopCron, inst.StartCron}
		best := -1
		for i, expr := range expressions {
			if strings.TrimSpace(expr) == "" {
				continue
			}
			occ, ok := scheduler.LastOccurrenceWithin(expr, local, scheduleCompensationWindow)
			if !ok {
				continue
			}
			candidates[i].occurrence = occ
			candidates[i].due = true
			if best == -1 || occ.After(candidates[best].occurrence) ||
				(occ.Equal(candidates[best].occurrence) && candidates[i].action == domain.ActionStop) {
				best = i
			}
		}
		if best >= 0 {
			c := candidates[best]
			return ScheduledAction{
				Action:   c.action,
				EventKey: fmt.Sprintf("cron:%d:%d:%s", inst.ID, c.occurrence.UTC().Unix(), c.action),
			}, true
		}
		return ScheduledAction{}, false
	}
	candidates := []candidate{{action: domain.ActionStop}, {action: domain.ActionStart}}
	times := []string{inst.StopTime, inst.StartTime}
	best := -1
	for i, value := range times {
		if value == "" {
			continue
		}
		occ, ok := clockDueOccurrence(local, value, scheduleCompensationWindow)
		if !ok {
			continue
		}
		candidates[i].occurrence = occ
		candidates[i].due = true
		if best == -1 || occ.After(candidates[best].occurrence) ||
			(occ.Equal(candidates[best].occurrence) && candidates[i].action == domain.ActionStop) {
			best = i
		}
	}
	if best >= 0 {
		c := candidates[best]
		action := "stop"
		if c.action == domain.ActionStart {
			action = "start"
		}
		return ScheduledAction{
			Action:   c.action,
			EventKey: fmt.Sprintf("schedule:%d:%s:%s", inst.ID, simpleCycleDate(c.occurrence, inst.StartTime, inst.StopTime), action),
		}, true
	}
	return ScheduledAction{}, false
}

func poolIsStale(rt domain.PoolRuntime, now time.Time, intervalSec int) bool {
	if rt.IsStale || rt.FetchedAt == nil || rt.BillingMonth == "" {
		return true
	}
	lt := now.In(domain.BillingZone)
	if rt.BillingMonth != lt.Format("2006-01") {
		return true
	}
	age := now.Sub(*rt.FetchedAt)
	if age < 0 {
		age = 0
	}
	d := time.Duration(intervalSec) * time.Second * 3
	if d < 15*time.Minute {
		d = 15 * time.Minute
	}
	return age > d
}

func latchActive(latches map[int64]domain.GuardLatch, poolID int64) bool {
	l, ok := latches[poolID]
	return ok && l.State == domain.LatchActive
}

func keepaliveBackoff(failures int) time.Duration {
	switch {
	case failures <= 0:
		return time.Minute
	case failures == 1:
		return time.Minute
	case failures == 2:
		return 2 * time.Minute
	case failures == 3:
		return 4 * time.Minute
	case failures == 4:
		return 8 * time.Minute
	default:
		return 15 * time.Minute
	}
}

func usagePercent(used, quota float64) float64 {
	if quota <= 0 {
		return 0
	}
	return used / quota * 100
}

// ValidateSchedule validates an instance's schedule config and returns a user-facing error.
func ValidateSchedule(inst domain.Instance) error {
	if !inst.ScheduleEnabled {
		return nil
	}
	mode := inst.ScheduleMode
	if mode == "" {
		mode = domain.ScheduleSimple
	}
	switch mode {
	case domain.ScheduleSimple:
		startH, startM, err := parseClockTime(inst.StartTime)
		if err != nil {
			return fmt.Errorf("开始时间格式错误: %w", err)
		}
		stopH, stopM, err := parseClockTime(inst.StopTime)
		if err != nil {
			return fmt.Errorf("停止时间格式错误: %w", err)
		}
		if startH*60+startM == stopH*60+stopM {
			return fmt.Errorf("开始时间和停止时间不能相同")
		}
		return nil
	case domain.ScheduleAdvanced:
		if strings.TrimSpace(inst.StartCron) == "" && strings.TrimSpace(inst.StopCron) == "" {
			return fmt.Errorf("进阶计划至少需要一个 Cron 表达式")
		}
		if strings.TrimSpace(inst.StartCron) != "" {
			if _, err := scheduler.Parse(inst.StartCron); err != nil {
				return fmt.Errorf("开机 Cron 无效: %w", err)
			}
		}
		if strings.TrimSpace(inst.StopCron) != "" {
			if _, err := scheduler.Parse(inst.StopCron); err != nil {
				return fmt.Errorf("关机 Cron 无效: %w", err)
			}
		}
		return nil
	default:
		return fmt.Errorf("未知的计划模式 %q", mode)
	}
}

func cronPreview(expression, timezone string, from time.Time, count int) ([]time.Time, error) {
	if strings.TrimSpace(expression) == "" {
		return nil, fmt.Errorf("cron expression is empty")
	}
	return scheduler.NextOccurrences(expression, timezone, from, count)
}

var _ = store.ErrNotFound
