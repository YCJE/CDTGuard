package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"cdtguard/internal/domain"
	"cdtguard/internal/security"
)

var (
	ErrNotFound           = errors.New("not found")
	ErrAlreadyInitialized = errors.New("already initialized")
	ErrConflict           = errors.New("conflict")
)

type Store struct {
	db      *sql.DB
	cipher  *security.Cipher
	dataDir string
}

func Open(dataDir string) (*Store, error) {
	return open(dataDir, true)
}

// OpenCLI opens the store for local maintenance commands (reset password,
// rotate setup token). It intentionally does not reset running jobs so the
// command is safe while the service is active.
func OpenCLI(dataDir string) (*Store, error) {
	return open(dataDir, false)
}

func open(dataDir string, recoverJobs bool) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "master.key")); errors.Is(statErr, os.ErrNotExist) {
		if _, dbErr := os.Stat(filepath.Join(dataDir, "data.sqlite")); dbErr == nil {
			return nil, errors.New("master.key 缺失但 data.sqlite 已存在：请从备份恢复 master.key，不要重新生成密钥")
		}
	}
	cipher, err := security.LoadOrCreateCipher(dataDir)
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "data.sqlite")
	// Put PRAGMAs in the DSN so every new connection created by database/sql gets
	// them (including replacements after query cancellation/interrupt, where the
	// driver discards the old handle). Bare db.Exec only configures one handle.
	pragmaVals := url.Values{}
	pragmaVals.Add("_pragma", "busy_timeout(5000)")
	pragmaVals.Add("_pragma", "journal_mode(WAL)")
	pragmaVals.Add("_pragma", "synchronous(NORMAL)")
	pragmaVals.Add("_pragma", "foreign_keys(1)")
	escapedPath := strings.ReplaceAll(url.PathEscape(filepath.ToSlash(dbPath)), "%2F", "/")
	dsn := "file:" + escapedPath + "?" + pragmaVals.Encode()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, pragma := range []string{
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA busy_timeout=5000",
		"PRAGMA foreign_keys=ON",
	} {
		if _, err = db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("configure sqlite: %w", err)
		}
	}
	s := &Store{db: db, cipher: cipher, dataDir: dataDir}
	if err = s.Migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	if recoverJobs {
		if err = s.recoverInterruptedJobs(context.Background()); err != nil {
			db.Close()
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) Close() error    { return s.db.Close() }
func (s *Store) DB() *sql.DB     { return s.db }
func (s *Store) DataDir() string { return s.dataDir }

func (s *Store) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.db.PingContext(ctx)
}

func (s *Store) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Rollback is a no-op after Commit; without this defer a panic inside fn
	// would leak the single SQLite connection and deadlock the whole store.
	defer func() { _ = tx.Rollback() }()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Encrypt(value string) (string, error) { return s.cipher.Encrypt(value) }
func (s *Store) Decrypt(value string) (string, error) { return s.cipher.Decrypt(value) }

func (s *Store) recoverInterruptedJobs(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
UPDATE jobs SET status='queued', started_at=NULL, updated_at=unixepoch()
WHERE status='running';
UPDATE notification_outbox SET status='queued', updated_at=unixepoch()
WHERE status='sending';
`)
	return err
}

// ---------- time helpers ----------

func unixNow() int64 { return time.Now().UTC().Unix() }

func unix(t time.Time) int64 { return t.UTC().Unix() }

func unixPtr(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Unix()
}

func timeFromUnix(v int64) time.Time { return time.Unix(v, 0).UTC() }

func timePtrFromNull(v sql.NullInt64) *time.Time {
	if !v.Valid || v.Int64 <= 0 {
		return nil
	}
	t := time.Unix(v.Int64, 0).UTC()
	return &t
}

func timePtrFromInt(v int64) *time.Time {
	if v <= 0 {
		return nil
	}
	t := time.Unix(v, 0).UTC()
	return &t
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func boolFromInt(v int64) bool { return v != 0 }

func boolFromNull(v sql.NullInt64) bool { return v.Valid && v.Int64 != 0 }

// ---------- schema ----------

const schemaV1 = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	applied_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS cloud_accounts (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	site_type TEXT NOT NULL,
	name TEXT NOT NULL,
	access_key_id TEXT NOT NULL,
	access_key_secret TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	verified_at INTEGER,
	last_error TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_accounts_active_key
	ON cloud_accounts(site_type, access_key_id) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS traffic_pools (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	account_id INTEGER NOT NULL REFERENCES cloud_accounts(id),
	scope TEXT NOT NULL,
	name TEXT NOT NULL,
	quota_gb REAL NOT NULL,
	warning_gb REAL NOT NULL,
	stop_gb REAL NOT NULL,
	guard_mode TEXT NOT NULL DEFAULT 'stop',
	guard_paused INTEGER NOT NULL DEFAULT 0,
	auto_recover INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_pools_active_scope
	ON traffic_pools(account_id, scope) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS pool_runtime (
	pool_id INTEGER PRIMARY KEY REFERENCES traffic_pools(id) ON DELETE CASCADE,
	billing_month TEXT NOT NULL DEFAULT '',
	used_gb REAL NOT NULL DEFAULT 0,
	percentage REAL NOT NULL DEFAULT 0,
	sampled_at INTEGER,
	fetched_at INTEGER,
	last_attempt_at INTEGER,
	by_region_json TEXT NOT NULL DEFAULT '{}',
	is_stale INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	last_error_at INTEGER,
	stale_notified INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS instances (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	pool_id INTEGER NOT NULL REFERENCES traffic_pools(id),
	region_id TEXT NOT NULL,
	instance_id TEXT NOT NULL,
	name TEXT NOT NULL,
	public_alias TEXT NOT NULL DEFAULT '',
	public_id TEXT NOT NULL,
	display_order INTEGER NOT NULL DEFAULT 0,
	stop_mode TEXT NOT NULL DEFAULT 'KeepCharging',
	guard_auto_stop INTEGER NOT NULL DEFAULT 1,
	keepalive_enabled INTEGER NOT NULL DEFAULT 0,
	schedule_enabled INTEGER NOT NULL DEFAULT 0,
	schedule_mode TEXT NOT NULL DEFAULT 'simple',
	start_time TEXT NOT NULL DEFAULT '08:00',
	stop_time TEXT NOT NULL DEFAULT '23:30',
	start_cron TEXT NOT NULL DEFAULT '',
	stop_cron TEXT NOT NULL DEFAULT '',
	manual_hold INTEGER NOT NULL DEFAULT 0,
	manual_hold_at INTEGER,
	guard_stopped_month TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	deleted_at INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_instances_active_key
	ON instances(pool_id, region_id, instance_id) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_instances_public_id ON instances(public_id);

CREATE TABLE IF NOT EXISTS instance_runtime (
	instance_id INTEGER PRIMARY KEY REFERENCES instances(id) ON DELETE CASCADE,
	status TEXT NOT NULL DEFAULT 'Unknown',
	public_ip TEXT NOT NULL DEFAULT '',
	public_ipv6 TEXT NOT NULL DEFAULT '',
	ip_updated_at INTEGER,
	instance_type TEXT NOT NULL DEFAULT '',
	charge_type TEXT NOT NULL DEFAULT '',
	internet_charge_type TEXT NOT NULL DEFAULT '',
	network_type TEXT NOT NULL DEFAULT '',
	cdt_eligible INTEGER NOT NULL DEFAULT 0,
	eligibility_reason TEXT NOT NULL DEFAULT '',
	status_updated_at INTEGER,
	last_error TEXT NOT NULL DEFAULT '',
	keepalive_failures INTEGER NOT NULL DEFAULT 0,
	keepalive_next_at INTEGER
);

CREATE TABLE IF NOT EXISTS traffic_samples (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	pool_id INTEGER NOT NULL REFERENCES traffic_pools(id) ON DELETE CASCADE,
	billing_month TEXT NOT NULL,
	sampled_at INTEGER NOT NULL,
	fetched_at INTEGER NOT NULL,
	used_gb REAL NOT NULL,
	source TEXT NOT NULL DEFAULT '',
	by_region_json TEXT NOT NULL DEFAULT '{}',
	UNIQUE(pool_id, fetched_at)
);
CREATE INDEX IF NOT EXISTS idx_samples_pool_time ON traffic_samples(pool_id, sampled_at);

CREATE TABLE IF NOT EXISTS traffic_hourly (
	pool_id INTEGER NOT NULL REFERENCES traffic_pools(id) ON DELETE CASCADE,
	hour_at INTEGER NOT NULL,
	billing_month TEXT NOT NULL,
	used_gb REAL NOT NULL,
	PRIMARY KEY (pool_id, hour_at)
);
CREATE TABLE IF NOT EXISTS traffic_daily (
	pool_id INTEGER NOT NULL REFERENCES traffic_pools(id) ON DELETE CASCADE,
	day_at INTEGER NOT NULL,
	billing_month TEXT NOT NULL,
	used_gb REAL NOT NULL,
	PRIMARY KEY (pool_id, day_at)
);

CREATE TABLE IF NOT EXISTS guard_latches (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	pool_id INTEGER NOT NULL REFERENCES traffic_pools(id) ON DELETE CASCADE,
	billing_month TEXT NOT NULL,
	state TEXT NOT NULL,
	triggered_at INTEGER NOT NULL,
	trigger_used_gb REAL NOT NULL,
	resolved_at INTEGER,
	resolved_by TEXT NOT NULL DEFAULT '',
	UNIQUE(pool_id, billing_month)
);

CREATE TABLE IF NOT EXISTS action_events (
	event_key TEXT PRIMARY KEY,
	pool_id INTEGER NOT NULL DEFAULT 0,
	instance_id INTEGER NOT NULL DEFAULT 0,
	type TEXT NOT NULL DEFAULT '',
	billing_month TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_action_events_created ON action_events(created_at);

CREATE TABLE IF NOT EXISTS jobs (
	id TEXT PRIMARY KEY,
	type TEXT NOT NULL,
	account_id INTEGER NOT NULL DEFAULT 0,
	pool_id INTEGER NOT NULL DEFAULT 0,
	instance_id INTEGER NOT NULL DEFAULT 0,
	payload TEXT NOT NULL DEFAULT '{}',
	unique_key TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	max_attempts INTEGER NOT NULL DEFAULT 1,
	available_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	started_at INTEGER,
	finished_at INTEGER,
	result TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_jobs_unique ON jobs(unique_key) WHERE unique_key != '';
CREATE INDEX IF NOT EXISTS idx_jobs_claim ON jobs(status, available_at, created_at);
CREATE INDEX IF NOT EXISTS idx_jobs_active ON jobs(type, account_id, pool_id, instance_id, status);

CREATE TABLE IF NOT EXISTS notification_outbox (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	event_id TEXT NOT NULL,
	channel TEXT NOT NULL,
	payload TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'queued',
	attempts INTEGER NOT NULL DEFAULT 0,
	available_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	last_error TEXT NOT NULL DEFAULT '',
	UNIQUE(event_id, channel)
);
CREATE INDEX IF NOT EXISTS idx_outbox_claim ON notification_outbox(status, available_at);

CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	type TEXT NOT NULL,
	severity TEXT NOT NULL DEFAULT 'info',
	title TEXT NOT NULL,
	message TEXT NOT NULL DEFAULT '',
	pool_id INTEGER NOT NULL DEFAULT 0,
	instance_id INTEGER NOT NULL DEFAULT 0,
	fields_json TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_created ON events(created_at DESC);

CREATE TABLE IF NOT EXISTS audit_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	actor TEXT NOT NULL,
	action TEXT NOT NULL,
	target_type TEXT NOT NULL DEFAULT '',
	target_id INTEGER NOT NULL DEFAULT 0,
	summary TEXT NOT NULL DEFAULT '',
	ip TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_created ON audit_logs(created_at DESC);

CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY,
	csrf_hash TEXT NOT NULL,
	password_hash TEXT NOT NULL DEFAULT '',
	ip TEXT NOT NULL DEFAULT '',
	user_agent TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at);

CREATE TABLE IF NOT EXISTS billing_cache (
	account_id INTEGER NOT NULL REFERENCES cloud_accounts(id) ON DELETE CASCADE,
	kind TEXT NOT NULL,
	billing_cycle TEXT NOT NULL DEFAULT '',
	payload_json TEXT NOT NULL DEFAULT '',
	fetched_at INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	updated_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (account_id, kind, billing_cycle)
);

CREATE TABLE IF NOT EXISTS billing_state (
	account_id INTEGER PRIMARY KEY REFERENCES cloud_accounts(id) ON DELETE CASCADE,
	last_attempt_at INTEGER NOT NULL DEFAULT 0,
	last_success_at INTEGER NOT NULL DEFAULT 0
);
`

func (s *Store) Migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, schemaV1); err != nil {
		return fmt.Errorf("migrate schema: %w", err)
	}
	// Idempotent column addition for databases created before sessions were
	// bound to the admin password hash.
	if _, err := s.db.ExecContext(ctx, `ALTER TABLE sessions ADD COLUMN password_hash TEXT NOT NULL DEFAULT ''`); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
		return fmt.Errorf("migrate sessions.password_hash: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET password_hash=(SELECT value FROM settings WHERE key='admin_password') WHERE password_hash=''`); err != nil {
		return fmt.Errorf("backfill sessions.password_hash: %w", err)
	}
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(1, unixepoch())`)
	return err
}

// ---------- settings ----------

const (
	keyAdminPassword  = "admin_password"
	keyPanelMode      = "panel_mode"
	keyTimezone       = "timezone"
	keyPublicEnabled  = "public_enabled"
	keyPublicHistory  = "public_show_history"
	keyGuardInterval  = "guard_interval_sec"
	keyBillingEnabled = "billing_enabled"
	keyNotifyEmail    = "notify_email_enc"
	keyNotifyTelegram = "notify_telegram_enc"
	keyNotifyWebhook  = "notify_webhook_enc"
	keySetupTokenHash = "setup_token_hash"
)

func (s *Store) settingRaw(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *Store) setSettingRaw(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) GetSettings(ctx context.Context) (domain.Settings, error) {
	out := domain.DefaultSettings()
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err = rows.Scan(&key, &value); err != nil {
			return out, err
		}
		switch key {
		case keyPanelMode:
			if value == domain.PanelMulti {
				out.PanelMode = domain.PanelMulti
			} else if value == domain.PanelSingle {
				out.PanelMode = domain.PanelSingle
			}
		case keyTimezone:
			if value != "" {
				out.Timezone = value
			}
		case keyPublicEnabled:
			out.PublicEnabled = value == "1" || strings.EqualFold(value, "true")
		case keyPublicHistory:
			out.PublicShowHistory = value == "1" || strings.EqualFold(value, "true")
		case keyGuardInterval:
			var n int
			if _, scanErr := fmt.Sscanf(value, "%d", &n); scanErr == nil && n >= 60 && n <= 1800 {
				out.GuardIntervalSec = n
			}
		case keyBillingEnabled:
			out.BillingEnabled = value == "1" || strings.EqualFold(value, "true")
		case keyNotifyEmail:
			if decrypted, decErr := s.cipher.Decrypt(value); decErr == nil && decrypted != "" {
				var cfg domain.EmailConfig
				if json.Unmarshal([]byte(decrypted), &cfg) == nil {
					cfg.PasswordConfigured = cfg.Password != ""
					out.Notifications.Email = cfg
				}
			}
		case keyNotifyTelegram:
			if decrypted, decErr := s.cipher.Decrypt(value); decErr == nil && decrypted != "" {
				var cfg domain.TelegramConfig
				if json.Unmarshal([]byte(decrypted), &cfg) == nil {
					cfg.TokenConfigured = cfg.Token != ""
					out.Notifications.Telegram = cfg
				}
			}
		case keyNotifyWebhook:
			if decrypted, decErr := s.cipher.Decrypt(value); decErr == nil && decrypted != "" {
				var cfg domain.WebhookConfig
				if json.Unmarshal([]byte(decrypted), &cfg) == nil {
					cfg.SecretConfigured = cfg.Secret != ""
					out.Notifications.Webhook = cfg
				}
			}
		}
	}
	return out, rows.Err()
}

func (s *Store) SaveSettings(ctx context.Context, in domain.Settings) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return s.saveSettingsTx(ctx, tx, in)
	})
}

func (s *Store) saveSettingsTx(ctx context.Context, tx *sql.Tx, in domain.Settings) error {
	set := func(key, value string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
		return err
	}
	mode := in.PanelMode
	if mode != domain.PanelMulti {
		mode = domain.PanelSingle
	}
	if err := set(keyPanelMode, mode); err != nil {
		return err
	}
	if in.Timezone == "" {
		in.Timezone = "Asia/Shanghai"
	}
	if err := set(keyTimezone, in.Timezone); err != nil {
		return err
	}
	if err := set(keyPublicEnabled, boolString(in.PublicEnabled)); err != nil {
		return err
	}
	if err := set(keyPublicHistory, boolString(in.PublicShowHistory)); err != nil {
		return err
	}
	interval := in.GuardIntervalSec
	if interval < 60 || interval > 1800 {
		interval = 300
	}
	if err := set(keyGuardInterval, fmt.Sprintf("%d", interval)); err != nil {
		return err
	}
	if err := set(keyBillingEnabled, boolString(in.BillingEnabled)); err != nil {
		return err
	}
	for _, item := range []struct {
		key string
		val any
	}{
		{keyNotifyEmail, in.Notifications.Email},
		{keyNotifyTelegram, in.Notifications.Telegram},
		{keyNotifyWebhook, in.Notifications.Webhook},
	} {
		raw, err := json.Marshal(item.val)
		if err != nil {
			return err
		}
		encrypted, err := s.cipher.Encrypt(string(raw))
		if err != nil {
			return err
		}
		if err = set(item.key, encrypted); err != nil {
			return err
		}
	}
	return nil
}

func boolString(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

func (s *Store) IsInitialized(ctx context.Context) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key=? AND value != ''`, keyAdminPassword).Scan(&count)
	return count > 0, err
}

func (s *Store) Initialize(ctx context.Context, password string, cfg domain.Settings) error {
	hash, err := security.HashPassword(password)
	if err != nil {
		return err
	}
	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key=? AND value != ''`, keyAdminPassword).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return ErrAlreadyInitialized
		}
		if err := s.saveSettingsTx(ctx, tx, cfg); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, keyAdminPassword, hash); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, keySetupTokenHash)
		return err
	}); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(s.dataDir, "setup.token"))
	return nil
}

func (s *Store) VerifyAdminPassword(ctx context.Context, password string) (bool, error) {
	_, ok, err := s.VerifyAdminPasswordHash(ctx, password)
	return ok, err
}

// VerifyAdminPasswordHash returns the exact password hash string that was
// verified so callers can atomically bind a new session to it.
func (s *Store) VerifyAdminPasswordHash(ctx context.Context, password string) (string, bool, error) {
	encoded, err := s.settingRaw(ctx, keyAdminPassword)
	if err != nil || encoded == "" {
		return "", false, err
	}
	return encoded, security.VerifyPassword(encoded, password), nil
}

func (s *Store) UpdateAdminPassword(ctx context.Context, password, keepTokenHash string) error {
	hash, err := security.HashPassword(password)
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET value=? WHERE key=?`, hash, keyAdminPassword); err != nil {
			return err
		}
		if keepTokenHash != "" {
			_, err = tx.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash != ?`, keepTokenHash)
		} else {
			_, err = tx.ExecContext(ctx, `DELETE FROM sessions`)
		}
		return err
	})
}

// ResetAdminPassword is used by the local CLI. It works while the server is
// running and always revokes every session.
func (s *Store) ResetAdminPassword(ctx context.Context, password string) error {
	hash, err := security.HashPassword(password)
	if err != nil {
		return err
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, keyAdminPassword, hash); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, keySetupTokenHash)
		return err
	})
}

// ---------- setup token ----------

func (s *Store) SetSetupTokenHash(ctx context.Context, hash string) error {
	return s.setSettingRaw(ctx, keySetupTokenHash, hash)
}

func (s *Store) SetupTokenHash(ctx context.Context) (string, error) {
	return s.settingRaw(ctx, keySetupTokenHash)
}

// ---------- sessions ----------

// CreateSession inserts a session bound to the current admin password hash.
// When expectedPassHash is non-empty, the insert only happens if the password in
// settings is still that exact hash, closing the verify-then-insert race with
// concurrent password changes. Returns false when no session was created.
func (s *Store) CreateSession(ctx context.Context, expectedPassHash, tokenHash, csrfHash, ip, userAgent string, ttl time.Duration) (bool, error) {
	now := time.Now().UTC()
	res, err := s.db.ExecContext(ctx, `INSERT INTO sessions(token_hash, csrf_hash, password_hash, ip, user_agent, created_at, expires_at, last_seen_at)
		SELECT ?, ?, s.value, ?, ?, ?, ?, ? FROM settings s WHERE s.key=? AND (?='' OR s.value=?)`,
		tokenHash, csrfHash, ip, userAgent, unix(now), unix(now.Add(ttl)), unix(now), keyAdminPassword, expectedPassHash, expectedPassHash)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ValidateSession(ctx context.Context, tokenHash string) (csrfHash string, valid bool, err error) {
	if tokenHash == "" {
		return "", false, nil
	}
	var expires int64
	// Sessions are only valid while their recorded password hash matches the
	// current admin_password setting (also covers CLI password resets).
	err = s.db.QueryRowContext(ctx, `SELECT s.csrf_hash, s.expires_at FROM sessions s
		JOIN settings p ON p.key='admin_password' AND p.value != '' AND p.value = s.password_hash
		WHERE s.token_hash=?`, tokenHash).Scan(&csrfHash, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	valid = expires > unixNow()
	if valid {
		_, _ = s.db.ExecContext(ctx, `UPDATE sessions SET last_seen_at=? WHERE token_hash=?`, unixNow(), tokenHash)
	}
	return csrfHash, valid, nil
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=?`, tokenHash)
	return err
}

func (s *Store) DeleteAllSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions`)
	return err
}

func (s *Store) PurgeExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= unixepoch()`)
	return err
}

// ---------- events & audit ----------

func (s *Store) AddEvent(ctx context.Context, ev domain.Event) (int64, error) {
	fields, _ := json.Marshal(ev.Fields)
	res, err := s.db.ExecContext(ctx, `INSERT INTO events(type,severity,title,message,pool_id,instance_id,fields_json,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		ev.Type, ev.Severity, ev.Title, ev.Message, ev.PoolID, ev.InstanceID, string(fields), unixNow())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) ListEvents(ctx context.Context, limit int) ([]domain.Event, error) {
	return s.ListEventsFiltered(ctx, limit, 0, 0)
}

// ListEventsFiltered returns recent events. Non-zero poolID/instanceID restrict
// results to events for that pool/instance plus global (zero-scoped) events;
// this matches the per-pool and per-instance event previews without letting
// unrelated pools crowd them out of a global limit.
func (s *Store) ListEventsFiltered(ctx context.Context, limit int, poolID, instanceID int64) ([]domain.Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,type,severity,title,message,pool_id,instance_id,fields_json,created_at FROM events
		WHERE (?=0 OR pool_id=0 OR pool_id=?) AND (?=0 OR instance_id=0 OR instance_id=?)
		ORDER BY id DESC LIMIT ?`, poolID, poolID, instanceID, instanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Event, 0)
	for rows.Next() {
		var ev domain.Event
		var fieldsJSON string
		var created int64
		if err = rows.Scan(&ev.ID, &ev.Type, &ev.Severity, &ev.Title, &ev.Message, &ev.PoolID, &ev.InstanceID, &fieldsJSON, &created); err != nil {
			return nil, err
		}
		ev.CreatedAt = timeFromUnix(created)
		_ = json.Unmarshal([]byte(fieldsJSON), &ev.Fields)
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) RecordAudit(ctx context.Context, entry domain.AuditLog) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO audit_logs(actor,action,target_type,target_id,summary,ip,created_at) VALUES(?,?,?,?,?,?,?)`,
		entry.Actor, entry.Action, entry.TargetType, entry.TargetID, entry.Summary, entry.IP, unixNow())
	return err
}

func (s *Store) ListAuditLogs(ctx context.Context, limit int) ([]domain.AuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,actor,action,target_type,target_id,summary,ip,created_at FROM audit_logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.AuditLog, 0)
	for rows.Next() {
		var e domain.AuditLog
		var created int64
		if err = rows.Scan(&e.ID, &e.Actor, &e.Action, &e.TargetType, &e.TargetID, &e.Summary, &e.IP, &created); err != nil {
			return nil, err
		}
		e.CreatedAt = timeFromUnix(created)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---------- action events ----------

// ClaimActionEvent inserts an idempotency key. It returns false when the key already exists.
func (s *Store) ClaimActionEvent(ctx context.Context, key string, poolID, instanceID int64, typ, billingMonth, detail string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO action_events(event_key,pool_id,instance_id,type,billing_month,status,detail,created_at) VALUES(?,?,?,?,?,?,?,?)`,
		key, poolID, instanceID, typ, billingMonth, "recorded", detail, unixNow())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) DeleteActionEvent(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM action_events WHERE event_key=?`, key)
	return err
}

func (s *Store) ActionEventExists(ctx context.Context, key string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM action_events WHERE event_key=?`, key).Scan(&count)
	return count > 0, err
}
