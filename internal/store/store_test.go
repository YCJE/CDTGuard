package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cdtguard/internal/domain"
)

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
