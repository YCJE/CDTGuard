package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cdtguard/internal/domain"
)

func TestSavePoolSampleKeepsLatestAttemptTime(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	acc, err := st.CreateAccount(ctx, domain.SiteChina, "acc", "AK-attempt", "SECRET")
	if err != nil {
		t.Fatalf("account: %v", err)
	}
	pool, err := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: domain.ScopeChina, Name: "p", QuotaGB: 20, WarningGB: 16, StopGB: 18, GuardMode: domain.GuardModeStop})
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	if err = st.MarkPoolAttempt(ctx, pool.ID, now); err != nil {
		t.Fatalf("mark attempt: %v", err)
	}
	// A cached traffic response can carry a fetchedAt older than the attempt.
	if err = st.SavePoolSample(ctx, pool.ID, "2026-12", 5, 25, now.Add(-30*time.Second), map[string]float64{}, "auto"); err != nil {
		t.Fatalf("sample: %v", err)
	}
	rt, ok, err := st.GetPoolRuntime(ctx, pool.ID)
	if err != nil || !ok {
		t.Fatalf("runtime: ok=%v err=%v", ok, err)
	}
	if rt.LastAttemptAt == nil || !rt.LastAttemptAt.Equal(now) {
		t.Fatalf("last_attempt_at regressed: got %v want %v", rt.LastAttemptAt, now)
	}
}

func TestBuildBillingViewGeneratedAtUsesPersistedTimestamps(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	acc, err := st.CreateAccount(ctx, domain.SiteChina, "acc", "AK-bill-ts", "SECRET")
	if err != nil {
		t.Fatalf("account: %v", err)
	}
	t1 := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	t2 := t1.Add(5 * time.Minute)
	if err = st.SaveBillingSuccess(ctx, acc.ID, "balance", "", map[string]any{"amount": 10.5, "currency": "CNY"}, t1); err != nil {
		t.Fatalf("save balance: %v", err)
	}
	if err = st.SaveBillingSuccess(ctx, acc.ID, "cdt_bill", "2026-12", map[string]any{"total": 3.25, "currency": "CNY"}, t2); err != nil {
		t.Fatalf("save cdt: %v", err)
	}
	v1, err := st.BuildBillingView(ctx, t1)
	if err != nil {
		t.Fatalf("view1: %v", err)
	}
	v2, err := st.BuildBillingView(ctx, t2.Add(2*time.Hour))
	if err != nil {
		t.Fatalf("view2: %v", err)
	}
	if !v1.GeneratedAt.Equal(t2) || !v1.GeneratedAt.Equal(v2.GeneratedAt) {
		t.Fatalf("GeneratedAt must equal latest persisted timestamp (%v), got %v and %v", t2, v1.GeneratedAt, v2.GeneratedAt)
	}
}

func TestPragmasPersistAcrossConnectionReplacement(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "space dir 数据")
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open store with spaced unicode path: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	// Force database/sql to discard the startup connection and open a brand-new
	// connection (equivalent to replacement after a query interrupt).
	st.DB().SetConnMaxLifetime(time.Millisecond)
	time.Sleep(20 * time.Millisecond)

	var fk, bt, syncMode int
	if err = st.WithTx(ctx, func(tx *sql.Tx) error {
		if e := tx.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); e != nil {
			return e
		}
		if e := tx.QueryRowContext(ctx, `PRAGMA busy_timeout`).Scan(&bt); e != nil {
			return e
		}
		return tx.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&syncMode)
	}); err != nil {
		t.Fatalf("read pragmas: %v", err)
	}
	if fk != 1 || bt != 5000 || syncMode != 1 {
		t.Fatalf("pragmas lost on new connection: foreign_keys=%d (want 1), busy_timeout=%d (want 5000), synchronous=%d (want 1)", fk, bt, syncMode)
	}
}

func TestWithTxRollsBackOnPanicReleasesConnection(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected inner panic")
			}
		}()
		_ = st.WithTx(context.Background(), func(tx *sql.Tx) error {
			if _, e := tx.ExecContext(context.Background(), `INSERT INTO settings(key,value) VALUES('panic_key','1')`); e != nil {
				return e
			}
			panic("simulated closure panic")
		})
	}()

	// Without rollback-on-panic, the only SQLite connection is leaked and this
	// next statement blocks forever. Give it a hard deadline.
	wctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err = st.DB().ExecContext(wctx, `INSERT INTO settings(key,value) VALUES('after_panic','1')`); err != nil {
		t.Fatalf("database unusable after WithTx panic: %v", err)
	}
	var cnt int
	if err = st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key='panic_key'`).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("panicked transaction was not rolled back: count=%d err=%v", cnt, err)
	}
}

func TestUpdateInstancePatchKeepsDisjointConcurrentFields(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	acc, _ := st.CreateAccount(ctx, domain.SiteChina, "acc", "AK-patch", "SEC")
	pool, _ := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: domain.ScopeChina, Name: "p", QuotaGB: 20, WarningGB: 16, StopGB: 18, GuardMode: domain.GuardModeStop})
	inst, err := st.CreateInstance(ctx, domain.Instance{PoolID: pool.ID, RegionID: "cn-hangzhou", InstanceID: "i-1", Name: "keep-name", StopMode: domain.StopModeCharging, ScheduleMode: domain.ScheduleSimple, StartTime: "08:00", StopTime: "23:30", GuardAutoStop: true})
	if err != nil {
		t.Fatalf("create instance: %v", err)
	}
	sm := domain.StopModeStopCharging
	if err = st.UpdateInstancePatch(ctx, inst.ID, InstancePatch{StopMode: &sm}); err != nil {
		t.Fatalf("patch stop_mode: %v", err)
	}
	stTime := "22:15"
	if err = st.UpdateInstancePatch(ctx, inst.ID, InstancePatch{StopTime: &stTime}); err != nil {
		t.Fatalf("patch stop_time: %v", err)
	}
	got, err := st.GetInstance(ctx, inst.ID)
	if err != nil {
		t.Fatalf("get instance: %v", err)
	}
	if got.StopMode != domain.StopModeStopCharging || got.StopTime != "22:15" || got.Name != "keep-name" || got.StartTime != "08:00" {
		t.Fatalf("patch clobbered unrelated fields: %#v", got)
	}
}

func TestSaveInstanceRuntimePreservesKeepAliveColumns(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	acc, _ := st.CreateAccount(ctx, domain.SiteChina, "acc", "AK-ka", "SEC")
	pool, _ := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: domain.ScopeChina, Name: "p", QuotaGB: 20, WarningGB: 16, StopGB: 18, GuardMode: domain.GuardModeStop})
	inst, _ := st.CreateInstance(ctx, domain.Instance{PoolID: pool.ID, RegionID: "cn-hangzhou", InstanceID: "i-ka", Name: "ka", StopMode: domain.StopModeCharging, GuardAutoStop: true})
	_ = st.SaveInstanceRuntime(ctx, domain.InstanceRuntime{InstanceID: inst.ID, Status: domain.StatusStopped})

	// Simulate slow status refresh holding stale rt with failures=4, then admin
	// disabling keepalive which resets state to 0, then stale Save completing.
	future := time.Now().Add(30 * time.Minute)
	staleRT := domain.InstanceRuntime{InstanceID: inst.ID, Status: domain.StatusStopped, KeepAliveFailures: 4, KeepAliveNextAt: &future}
	if err = st.UpdateKeepAliveState(ctx, inst.ID, 0, nil); err != nil {
		t.Fatalf("reset keepalive: %v", err)
	}
	if err = st.SaveInstanceRuntime(ctx, staleRT); err != nil {
		t.Fatalf("save stale runtime: %v", err)
	}
	got, _, err := st.GetInstanceRuntime(ctx, inst.ID)
	if err != nil {
		t.Fatalf("get runtime: %v", err)
	}
	if got.KeepAliveFailures != 0 || got.KeepAliveNextAt != nil {
		t.Fatalf("SaveInstanceRuntime clobbered concurrent keepalive reset: %#v", got)
	}
}

func TestAccountHealthFailureKeepsVerifiedAt(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	acc, _ := st.CreateAccount(ctx, domain.SiteChina, "acc", "AK-health", "SEC")
	t1 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	_ = st.UpdateAccountHealth(ctx, acc.ID, &t1, "")
	_ = st.UpdateAccountHealth(ctx, acc.ID, nil, "pool A fetch failed")
	got, err := st.GetAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("get account: %v", err)
	}
	if got.VerifiedAt == nil || got.VerifiedAt.Unix() != t1.Unix() || got.LastError != "pool A fetch failed" {
		t.Fatalf("verified_at regressed or error missing: verifiedAt=%v lastErr=%q", got.VerifiedAt, got.LastError)
	}
}

func TestMonthHistoryDoesNotAppendDuplicateSameHourTail(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	acc, _ := st.CreateAccount(ctx, domain.SiteChina, "acc", "AK-hist2", "SEC")
	pool, _ := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: domain.ScopeChina, Name: "p", QuotaGB: 20, WarningGB: 16, StopGB: 18, GuardMode: domain.GuardModeStop})
	// Non-exact-hour sample: hourly bucket 11:00 IS written by SavePoolSample.
	fetched := time.Date(2026, 12, 19, 11, 23, 45, 0, time.UTC)
	if err = st.SavePoolSample(ctx, pool.ID, "2026-12", 10, 50, fetched, map[string]float64{}, "auto"); err != nil {
		t.Fatalf("sample: %v", err)
	}
	hist, err := st.GetHistory(ctx, pool.ID, "month", time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(hist.Points) != 1 || hist.Points[0].At.Minute() != 0 || hist.Points[0].At.Hour() != 11 {
		t.Fatalf("expected only hourly bucket point, got %#v", hist.Points)
	}
}

func TestSessionsBoundToPasswordHashWithAtomicInsert(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	if err = st.Initialize(ctx, "InitialPass123!", domain.DefaultSettings()); err != nil {
		t.Fatalf("init: %v", err)
	}
	passHash, ok, err := st.VerifyAdminPasswordHash(ctx, "InitialPass123!")
	if err != nil || !ok || passHash == "" {
		t.Fatalf("verify hash failed: ok=%v err=%v", ok, err)
	}
	created, err := st.CreateSession(ctx, passHash, "th-old", "csrf-old", "127.0.0.1", "ua", time.Hour)
	if err != nil || !created {
		t.Fatalf("create session: created=%v err=%v", created, err)
	}
	if _, valid, _ := st.ValidateSession(ctx, "th-old"); !valid {
		t.Fatal("session should be valid before password change")
	}

	if err = st.UpdateAdminPassword(ctx, "InitialPass123!", "NewPass123!"); err != nil {
		t.Fatalf("update password: %v", err)
	}
	// Even if an in-flight login inserted a session AFTER password change, its
	// recorded hash no longer matches current password hash -> invalid.
	created, err = st.CreateSession(ctx, passHash, "th-stale-insert", "csrf-s", "127.0.0.1", "ua", time.Hour)
	if err != nil {
		t.Fatalf("stale create err: %v", err)
	}
	if created {
		t.Fatal("CreateSession with old expected hash must not insert after password changed")
	}
	for _, th := range []string{"th-old", "th-stale-insert"} {
		if _, valid, _ := st.ValidateSession(ctx, th); valid {
			t.Fatalf("session %s survived password change", th)
		}
	}

	newHash, ok, _ := st.VerifyAdminPasswordHash(ctx, "NewPass123!")
	created, err = st.CreateSession(ctx, newHash, "th-new", "csrf-new", "127.0.0.1", "ua", time.Hour)
	if err != nil || !created {
		t.Fatalf("new session insert failed: created=%v err=%v", created, err)
	}
	if _, valid, _ := st.ValidateSession(ctx, "th-new"); !valid {
		t.Fatal("new password session should be valid")
	}
}

func TestMigrateAddsSessionPasswordHashToLegacyDB(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	if err = st.Initialize(ctx, "InitPass123!", domain.DefaultSettings()); err != nil {
		t.Fatalf("init: %v", err)
	}
	// Simulate pre-upgrade table without password_hash and a legacy session row.
	if _, err = st.DB().ExecContext(ctx, `ALTER TABLE sessions DROP COLUMN password_hash`); err != nil {
		t.Fatalf("drop column: %v", err)
	}
	if _, err = st.DB().ExecContext(ctx, `INSERT INTO sessions(token_hash,csrf_hash,ip,user_agent,created_at,expires_at,last_seen_at) VALUES('legacy-t','legacy-c','127.0.0.1','ua',1,?,1)`, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatalf("insert legacy session: %v", err)
	}
	if err = st.Migrate(ctx); err != nil {
		t.Fatalf("migrate legacy schema: %v", err)
	}
	// Reopen via Open() too to verify startup Migrate path is idempotent.
	if err = st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer st2.Close()
	if _, valid, err := st2.ValidateSession(ctx, "legacy-t"); err != nil || !valid {
		t.Fatalf("backfilled legacy session should remain valid, valid=%v err=%v", valid, err)
	}
}

func TestPruneRuntimeData(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	if err = st.Initialize(ctx, "password-12345", domain.DefaultSettings()); err != nil {
		t.Fatalf("init: %v", err)
	}
	acc, err := st.CreateAccount(ctx, domain.SiteChina, "测试账号", "AKID", "SECRET")
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	pool, err := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: domain.ScopeChina, Name: "流量池", QuotaGB: 20, WarningGB: 16, StopGB: 18, GuardMode: domain.GuardModeStop})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, domain.BillingZone)
	day := int64(86400)
	nowUnix := unix(now)

	db := st.DB()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("exec %q: %v", query, err)
		}
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", query, err)
		}
		return n
	}

	exec(`INSERT INTO sessions(token_hash,csrf_hash,created_at,expires_at,last_seen_at) VALUES('old','x',?,?,?)`, nowUnix-100, nowUnix-10, nowUnix-10)
	exec(`INSERT INTO sessions(token_hash,csrf_hash,created_at,expires_at,last_seen_at) VALUES('new','y',?,?,?)`, nowUnix-100, nowUnix+3600, nowUnix)
	exec(`INSERT INTO events(type,title,created_at) VALUES('old','old',?)`, nowUnix-200*day)
	exec(`INSERT INTO events(type,title,created_at) VALUES('new','new',?)`, nowUnix-10*day)
	exec(`INSERT INTO audit_logs(actor,action,created_at) VALUES('admin','old',?)`, nowUnix-400*day)
	exec(`INSERT INTO audit_logs(actor,action,created_at) VALUES('admin','new',?)`, nowUnix-10*day)
	exec(`INSERT INTO action_events(event_key,created_at) VALUES('old_key',?)`, nowUnix-70*day)
	exec(`INSERT INTO action_events(event_key,created_at) VALUES('new_key',?)`, nowUnix-10*day)
	exec(`INSERT INTO jobs(id,type,status,attempts,max_attempts,available_at,created_at,updated_at,finished_at) VALUES('job_old','x','completed',1,1,?,?,?,?)`, nowUnix-20*day, nowUnix-20*day, nowUnix-20*day, nowUnix-20*day)
	exec(`INSERT INTO jobs(id,type,status,attempts,max_attempts,available_at,created_at,updated_at,finished_at) VALUES('job_new','x','completed',1,1,?,?,?,?)`, nowUnix-day, nowUnix-day, nowUnix-day, nowUnix-day)
	exec(`INSERT INTO jobs(id,type,status,attempts,max_attempts,available_at,created_at,updated_at,started_at) VALUES('job_run','x','running',1,1,?,?,?,?)`, nowUnix-20*day, nowUnix-20*day, nowUnix-20*day, nowUnix-20*day)
	exec(`INSERT INTO notification_outbox(event_id,channel,payload,status,attempts,available_at,created_at,updated_at) VALUES('e1','webhook','{}','completed',1,?,?,?)`, nowUnix-20*day, nowUnix-20*day, nowUnix-20*day)
	exec(`INSERT INTO notification_outbox(event_id,channel,payload,status,attempts,available_at,created_at,updated_at) VALUES('e2','webhook','{}','completed',1,?,?,?)`, nowUnix-day, nowUnix-day, nowUnix-day)
	exec(`INSERT INTO traffic_hourly(pool_id,hour_at,billing_month,used_gb) VALUES(?,1,'2024-01',1)`, pool.ID)
	exec(`INSERT INTO traffic_hourly(pool_id,hour_at,billing_month,used_gb) VALUES(?,2,'2026-11',1)`, pool.ID)
	exec(`INSERT INTO traffic_daily(pool_id,day_at,billing_month,used_gb) VALUES(?,1,'2023-01',1)`, pool.ID)
	exec(`INSERT INTO traffic_daily(pool_id,day_at,billing_month,used_gb) VALUES(?,2,'2026-01',1)`, pool.ID)
	exec(`INSERT INTO traffic_samples(pool_id,billing_month,sampled_at,fetched_at,used_gb,source,by_region_json) VALUES(?,'2026-12',?,?,1,'auto','{}')`, pool.ID, nowUnix-20*day, nowUnix-20*day)
	exec(`INSERT INTO traffic_samples(pool_id,billing_month,sampled_at,fetched_at,used_gb,source,by_region_json) VALUES(?,'2026-12',?,?,2,'auto','{}')`, pool.ID, nowUnix-day, nowUnix-day)

	if err = st.PruneRuntimeData(ctx, now); err != nil {
		t.Fatalf("prune: %v", err)
	}
	checks := []struct {
		name  string
		query string
		want  int
	}{
		{"expired session removed", `SELECT COUNT(*) FROM sessions WHERE token_hash='old'`, 0},
		{"live session kept", `SELECT COUNT(*) FROM sessions WHERE token_hash='new'`, 1},
		{"old event removed", `SELECT COUNT(*) FROM events WHERE type='old'`, 0},
		{"recent event kept", `SELECT COUNT(*) FROM events WHERE type='new'`, 1},
		{"old audit removed", `SELECT COUNT(*) FROM audit_logs WHERE action='old'`, 0},
		{"recent audit kept", `SELECT COUNT(*) FROM audit_logs WHERE action='new'`, 1},
		{"old action event removed", `SELECT COUNT(*) FROM action_events WHERE event_key='old_key'`, 0},
		{"recent action event kept", `SELECT COUNT(*) FROM action_events WHERE event_key='new_key'`, 1},
		{"old job removed", `SELECT COUNT(*) FROM jobs WHERE id='job_old'`, 0},
		{"recent job kept", `SELECT COUNT(*) FROM jobs WHERE id='job_new'`, 1},
		{"running job kept", `SELECT COUNT(*) FROM jobs WHERE id='job_run'`, 1},
		{"old outbox removed", `SELECT COUNT(*) FROM notification_outbox WHERE event_id='e1'`, 0},
		{"recent outbox kept", `SELECT COUNT(*) FROM notification_outbox WHERE event_id='e2'`, 1},
		{"old hourly rollup removed", `SELECT COUNT(*) FROM traffic_hourly WHERE billing_month='2024-01'`, 0},
		{"recent hourly rollup kept", `SELECT COUNT(*) FROM traffic_hourly WHERE billing_month='2026-11'`, 1},
		{"old daily rollup removed", `SELECT COUNT(*) FROM traffic_daily WHERE billing_month='2023-01'`, 0},
		{"recent daily rollup kept", `SELECT COUNT(*) FROM traffic_daily WHERE billing_month='2026-01'`, 1},
	}
	for _, c := range checks {
		if got := count(c.query); got != c.want {
			t.Fatalf("%s: got %d rows, want %d", c.name, got, c.want)
		}
	}
	if got := count(`SELECT COUNT(*) FROM traffic_samples WHERE sampled_at=?`, nowUnix-20*day); got != 0 {
		t.Fatalf("old traffic sample removed: got %d rows, want 0", got)
	}
	if got := count(`SELECT COUNT(*) FROM traffic_samples WHERE sampled_at=?`, nowUnix-day); got != 1 {
		t.Fatalf("recent traffic sample kept: got %d rows, want 1", got)
	}
}

func TestOpenRefusesMissingMasterKeyForExistingDatabase(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	ctx := context.Background()
	if err = st.Initialize(ctx, "password-12345", domain.DefaultSettings()); err != nil {
		t.Fatalf("init: %v", err)
	}
	if err = st.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err = os.Remove(filepath.Join(dir, "master.key")); err != nil {
		t.Fatalf("remove key: %v", err)
	}
	if _, err = Open(dir); err == nil {
		t.Fatal("open must fail when master.key is missing for an existing database")
	} else if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected raw not-exist error: %v", err)
	}
}

func TestMonthHistoryFallsBackToRuntimeSample(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	if err = st.Initialize(ctx, "password-12345", domain.DefaultSettings()); err != nil {
		t.Fatalf("init: %v", err)
	}
	acc, err := st.CreateAccount(ctx, domain.SiteChina, "测试账号", "AKID", "SECRET")
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	pool, err := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: domain.ScopeChina, Name: "流量池", QuotaGB: 20, WarningGB: 16, StopGB: 18, GuardMode: domain.GuardModeStop})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, domain.BillingZone)
	if err = st.SavePoolSample(ctx, pool.ID, "2026-12", 5.5, 27.5, now.Add(-time.Minute), map[string]float64{"cn-hangzhou": 5.5}, "auto"); err != nil {
		t.Fatalf("save sample: %v", err)
	}
	if _, err = st.DB().ExecContext(ctx, `DELETE FROM traffic_hourly`); err != nil {
		t.Fatalf("clear hourly: %v", err)
	}
	hist, err := st.GetHistory(ctx, pool.ID, "month", now)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(hist.Points) != 1 || hist.Points[0].UsedGB != 5.5 {
		t.Fatalf("expected runtime fallback point, got %#v", hist.Points)
	}
}

func TestSavePoolSampleRetentionUsesSampleTime(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	if err = st.Initialize(ctx, "password-12345", domain.DefaultSettings()); err != nil {
		t.Fatalf("init: %v", err)
	}
	acc, err := st.CreateAccount(ctx, domain.SiteChina, "测试账号", "AKID-RET", "SECRET")
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	pool, err := st.CreatePool(ctx, domain.TrafficPool{AccountID: acc.ID, Scope: domain.ScopeChina, Name: "流量池", QuotaGB: 20, WarningGB: 16, StopGB: 18, GuardMode: domain.GuardModeStop})
	if err != nil {
		t.Fatalf("create pool: %v", err)
	}
	base := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, offset := range []time.Duration{0, 10 * 24 * time.Hour, 20 * 24 * time.Hour} {
		at := base.Add(offset)
		if err = st.SavePoolSample(ctx, pool.ID, at.In(domain.BillingZone).Format("2006-01"), 1, 5, at, map[string]float64{"cn-hangzhou": 1}, "auto"); err != nil {
			t.Fatalf("save sample at %s: %v", at, err)
		}
	}
	var kept int
	if err = st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM traffic_samples WHERE pool_id=?`, pool.ID).Scan(&kept); err != nil {
		t.Fatalf("count samples: %v", err)
	}
	if kept != 2 {
		t.Fatalf("expected the two samples within 14 days of the latest sample to remain, got %d", kept)
	}
}

func TestListEventsFilteredKeepsScopedAndGlobalEvents(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	seed := []domain.Event{
		{Type: "pool5_inst7", Title: "pool5_inst7", PoolID: 5, InstanceID: 7},
		{Type: "pool5_pool", Title: "pool5_pool", PoolID: 5},
		{Type: "pool5_inst8", Title: "pool5_inst8", PoolID: 5, InstanceID: 8},
		{Type: "pool6_pool", Title: "pool6_pool", PoolID: 6},
		{Type: "global", Title: "global"},
	}
	for _, ev := range seed {
		if _, err = st.AddEvent(ctx, ev); err != nil {
			t.Fatalf("add event: %v", err)
		}
	}
	items, err := st.ListEventsFiltered(ctx, 10, 5, 7)
	if err != nil {
		t.Fatalf("list filtered: %v", err)
	}
	got := map[string]bool{}
	for _, ev := range items {
		got[ev.Type] = true
	}
	for _, want := range []string{"pool5_inst7", "pool5_pool", "global"} {
		if !got[want] {
			t.Fatalf("missing expected event %q in %#v", want, got)
		}
	}
	for _, unwanted := range []string{"pool5_inst8", "pool6_pool"} {
		if got[unwanted] {
			t.Fatalf("unexpected event %q in %#v", unwanted, got)
		}
	}
}

func TestUpdateAccountReturnsNotFoundForMissingRow(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	if err = st.UpdateAccount(context.Background(), 999, "name", domain.SiteChina, "AK", nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestEncryptsSecretsWithEncryptedPrefix(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	secret := "enc:v1:AK-secret-starting-with-prefix"
	acc, err := st.CreateAccount(ctx, domain.SiteChina, "账号", "AKID-PREFIX", secret)
	if err != nil {
		t.Fatalf("create account: %v", err)
	}
	loaded, err := st.GetAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("get account: %v", err)
	}
	if loaded.AccessKeySecret != secret {
		t.Fatalf("secret round trip failed: %q", loaded.AccessKeySecret)
	}
	var stored string
	if err = st.DB().QueryRowContext(ctx, `SELECT access_key_secret FROM cloud_accounts WHERE id=?`, acc.ID).Scan(&stored); err != nil {
		t.Fatalf("query stored secret: %v", err)
	}
	if stored == secret || !strings.HasPrefix(stored, "enc:v1:") {
		t.Fatalf("secret with prefix must be encrypted at rest, stored=%q", stored)
	}
}
