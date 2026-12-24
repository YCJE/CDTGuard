package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"cdtguard/internal/domain"
	"cdtguard/internal/security"
)

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

// ---------- accounts ----------

func (s *Store) CreateAccount(ctx context.Context, siteType, name, akID, akSecret string) (domain.CloudAccount, error) {
	enc, err := s.Encrypt(strings.TrimSpace(akSecret))
	if err != nil {
		return domain.CloudAccount{}, err
	}
	now := unixNow()
	res, err := s.db.ExecContext(ctx, `INSERT INTO cloud_accounts(site_type,name,access_key_id,access_key_secret,enabled,created_at,updated_at) VALUES(?,?,?,?,1,?,?)`,
		siteType, strings.TrimSpace(name), strings.TrimSpace(akID), enc, now, now)
	if err != nil {
		if isUniqueErr(err) {
			return domain.CloudAccount{}, ErrConflict
		}
		return domain.CloudAccount{}, err
	}
	id, _ := res.LastInsertId()
	return s.GetAccount(ctx, id)
}

func scanAccount(scanner interface{ Scan(...any) error }) (domain.CloudAccount, error) {
	var a domain.CloudAccount
	var enabled, verified, deleted sql.NullInt64
	var created, updated int64
	err := scanner.Scan(&a.ID, &a.SiteType, &a.Name, &a.AccessKeyID, &a.AccessKeySecret, &enabled, &verified, &a.LastError, &created, &updated, &deleted)
	if err != nil {
		return a, err
	}
	a.Enabled = boolFromNull(enabled)
	a.SecretConfigured = a.AccessKeySecret != ""
	a.VerifiedAt = timePtrFromNull(verified)
	a.CreatedAt = timeFromUnix(created)
	a.UpdatedAt = timeFromUnix(updated)
	a.DeletedAt = timePtrFromNull(deleted)
	return a, nil
}

const accountCols = `id,site_type,name,access_key_id,access_key_secret,enabled,verified_at,last_error,created_at,updated_at,deleted_at`

func (s *Store) GetAccount(ctx context.Context, id int64) (domain.CloudAccount, error) {
	a, err := scanAccount(s.db.QueryRowContext(ctx, `SELECT `+accountCols+` FROM cloud_accounts WHERE id=? AND deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrNotFound
	}
	if err != nil {
		return a, err
	}
	decrypted, decErr := s.Decrypt(a.AccessKeySecret)
	if decErr != nil {
		return a, decErr
	}
	a.AccessKeySecret = decrypted
	a.SecretEncrypted = ""
	return a, nil
}

func (s *Store) ListAccounts(ctx context.Context) ([]domain.CloudAccount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+accountCols+` FROM cloud_accounts WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.CloudAccount, 0)
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		decrypted, decErr := s.Decrypt(a.AccessKeySecret)
		if decErr != nil {
			return nil, decErr
		}
		a.AccessKeySecret = decrypted
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) UpdateAccount(ctx context.Context, id int64, name, siteType, akID string, akSecret *string) error {
	var enc *string
	if akSecret != nil {
		value, err := s.Encrypt(strings.TrimSpace(*akSecret))
		if err != nil {
			return err
		}
		enc = &value
	}
	var res sql.Result
	var err error
	if enc != nil {
		res, err = s.db.ExecContext(ctx, `UPDATE cloud_accounts SET name=?, site_type=?, access_key_id=?, access_key_secret=?, updated_at=? WHERE id=? AND deleted_at IS NULL`,
			strings.TrimSpace(name), siteType, strings.TrimSpace(akID), *enc, unixNow(), id)
	} else {
		res, err = s.db.ExecContext(ctx, `UPDATE cloud_accounts SET name=?, site_type=?, access_key_id=?, updated_at=? WHERE id=? AND deleted_at IS NULL`,
			strings.TrimSpace(name), siteType, strings.TrimSpace(akID), unixNow(), id)
	}
	if isUniqueErr(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) UpdateAccountHealth(ctx context.Context, id int64, verifiedAt *time.Time, lastErr string) error {
	// nil verifiedAt keeps the existing timestamp so concurrent failing pools do
	// not overwrite a newer verification time from a sibling pool.
	_, err := s.db.ExecContext(ctx, `UPDATE cloud_accounts SET verified_at=COALESCE(?, verified_at), last_error=?, updated_at=? WHERE id=? AND deleted_at IS NULL`,
		unixPtr(verifiedAt), lastErr, unixNow(), id)
	return err
}

func (s *Store) SoftDeleteAccount(ctx context.Context, id int64) error {
	now := unixNow()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE cloud_accounts SET deleted_at=?, updated_at=? WHERE id=? AND deleted_at IS NULL`, now, now, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if _, err = tx.ExecContext(ctx, `UPDATE instances SET deleted_at=?, updated_at=? WHERE deleted_at IS NULL AND pool_id IN (SELECT id FROM traffic_pools WHERE account_id=?)`, now, now, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE traffic_pools SET deleted_at=?, updated_at=? WHERE account_id=? AND deleted_at IS NULL`, now, now, id)
		return err
	})
}

// ---------- pools ----------

const poolCols = `id,account_id,scope,name,quota_gb,warning_gb,stop_gb,guard_mode,guard_paused,auto_recover,created_at,updated_at,deleted_at`

func scanPool(scanner interface{ Scan(...any) error }) (domain.TrafficPool, error) {
	var p domain.TrafficPool
	var paused, autoRecover, deleted sql.NullInt64
	var created, updated int64
	err := scanner.Scan(&p.ID, &p.AccountID, &p.Scope, &p.Name, &p.QuotaGB, &p.WarningGB, &p.StopGB, &p.GuardMode, &paused, &autoRecover, &created, &updated, &deleted)
	if err != nil {
		return p, err
	}
	p.GuardPaused = boolFromNull(paused)
	p.AutoRecover = boolFromNull(autoRecover)
	p.CreatedAt = timeFromUnix(created)
	p.UpdatedAt = timeFromUnix(updated)
	p.DeletedAt = timePtrFromNull(deleted)
	return p, nil
}

func (s *Store) GetPool(ctx context.Context, id int64) (domain.TrafficPool, error) {
	p, err := scanPool(s.db.QueryRowContext(ctx, `SELECT `+poolCols+` FROM traffic_pools WHERE id=? AND deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

func (s *Store) ListPools(ctx context.Context) ([]domain.TrafficPool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+poolCols+` FROM traffic_pools WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.TrafficPool, 0)
	for rows.Next() {
		p, err := scanPool(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) CreatePool(ctx context.Context, p domain.TrafficPool) (domain.TrafficPool, error) {
	now := unixNow()
	res, err := s.db.ExecContext(ctx, `INSERT INTO traffic_pools(account_id,scope,name,quota_gb,warning_gb,stop_gb,guard_mode,guard_paused,auto_recover,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		p.AccountID, p.Scope, strings.TrimSpace(p.Name), p.QuotaGB, p.WarningGB, p.StopGB, p.GuardMode, boolInt(p.GuardPaused), boolInt(p.AutoRecover), now, now)
	if err != nil {
		if isUniqueErr(err) {
			return domain.TrafficPool{}, ErrConflict
		}
		return domain.TrafficPool{}, err
	}
	id, _ := res.LastInsertId()
	return s.GetPool(ctx, id)
}

func (s *Store) UpdatePool(ctx context.Context, p domain.TrafficPool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE traffic_pools SET name=?, quota_gb=?, warning_gb=?, stop_gb=?, guard_mode=?, guard_paused=?, auto_recover=?, updated_at=? WHERE id=? AND deleted_at IS NULL`,
		strings.TrimSpace(p.Name), p.QuotaGB, p.WarningGB, p.StopGB, p.GuardMode, boolInt(p.GuardPaused), boolInt(p.AutoRecover), unixNow(), p.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SoftDeletePool(ctx context.Context, id int64) error {
	now := unixNow()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE traffic_pools SET deleted_at=?, updated_at=? WHERE id=? AND deleted_at IS NULL`, now, now, id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `UPDATE instances SET deleted_at=?, updated_at=? WHERE pool_id=? AND deleted_at IS NULL`, now, now, id)
		return err
	})
}

// ---------- pool runtime & samples ----------

type rowScanner interface{ Scan(...any) error }

func scanPoolRuntime(row rowScanner) (domain.PoolRuntime, error) {
	var rt domain.PoolRuntime
	var sampled, fetched, attempted, errorAt, stale, staleNotified sql.NullInt64
	var byRegion string
	err := row.Scan(&rt.PoolID, &rt.BillingMonth, &rt.UsedGB, &rt.Percentage, &sampled, &fetched, &attempted, &byRegion, &stale, &rt.LastError, &errorAt, &staleNotified)
	if err != nil {
		return rt, err
	}
	rt.SampledAt = timePtrFromNull(sampled)
	rt.FetchedAt = timePtrFromNull(fetched)
	rt.LastAttemptAt = timePtrFromNull(attempted)
	rt.LastErrorAt = timePtrFromNull(errorAt)
	rt.IsStale = boolFromNull(stale)
	rt.StaleNotified = boolFromNull(staleNotified)
	_ = json.Unmarshal([]byte(byRegion), &rt.ByRegion)
	if rt.ByRegion == nil {
		rt.ByRegion = map[string]float64{}
	}
	return rt, nil
}

const poolRuntimeCols = `pool_id,billing_month,used_gb,percentage,sampled_at,fetched_at,last_attempt_at,by_region_json,is_stale,last_error,last_error_at,stale_notified`

func (s *Store) GetPoolRuntime(ctx context.Context, poolID int64) (domain.PoolRuntime, bool, error) {
	rt, err := scanPoolRuntime(s.db.QueryRowContext(ctx, `SELECT `+poolRuntimeCols+` FROM pool_runtime WHERE pool_id=?`, poolID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.PoolRuntime{PoolID: poolID, ByRegion: map[string]float64{}}, false, nil
	}
	return rt, err == nil, err
}

func (s *Store) ListPoolRuntimes(ctx context.Context) (map[int64]domain.PoolRuntime, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+poolRuntimeCols+` FROM pool_runtime`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]domain.PoolRuntime)
	for rows.Next() {
		rt, err := scanPoolRuntime(rows)
		if err != nil {
			return nil, err
		}
		out[rt.PoolID] = rt
	}
	return out, rows.Err()
}

func (s *Store) MarkPoolAttempt(ctx context.Context, poolID int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO pool_runtime(pool_id,last_attempt_at) VALUES(?,?)
		ON CONFLICT(pool_id) DO UPDATE SET last_attempt_at=excluded.last_attempt_at`, poolID, unix(at))
	return err
}

func (s *Store) SavePoolFailure(ctx context.Context, poolID int64, at time.Time, lastErr string, isStale, staleNotified bool) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO pool_runtime(pool_id,last_attempt_at,last_error,last_error_at,is_stale,stale_notified) VALUES(?,?,?,?,?,?)
		ON CONFLICT(pool_id) DO UPDATE SET
			last_attempt_at=excluded.last_attempt_at,
			last_error=excluded.last_error,
			last_error_at=excluded.last_error_at,
			is_stale=excluded.is_stale,
			stale_notified=excluded.stale_notified`, poolID, unix(at), lastErr, unix(at), boolInt(isStale), boolInt(staleNotified))
	return err
}

func (s *Store) SavePoolSample(ctx context.Context, poolID int64, month string, usedGB, percentage float64, fetchedAt time.Time, byRegion map[string]float64, source string) error {
	encoded, _ := json.Marshal(byRegion)
	hour := fetchedAt.UTC().Truncate(time.Hour)
	day := dayStartBilling(fetchedAt)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO pool_runtime(pool_id,billing_month,used_gb,percentage,sampled_at,fetched_at,last_attempt_at,by_region_json,is_stale,last_error,last_error_at,stale_notified)
			VALUES(?,?,?,?,?,?,?,?,0,'',NULL,0)
			ON CONFLICT(pool_id) DO UPDATE SET
				billing_month=excluded.billing_month,
				used_gb=excluded.used_gb,
				percentage=excluded.percentage,
				sampled_at=excluded.sampled_at,
				fetched_at=excluded.fetched_at,
				last_attempt_at=MAX(COALESCE(pool_runtime.last_attempt_at, 0), excluded.last_attempt_at),
				by_region_json=excluded.by_region_json,
				is_stale=0,
				last_error='',
				last_error_at=NULL,
				stale_notified=0`,
			poolID, month, usedGB, percentage, unix(fetchedAt), unix(fetchedAt), unix(fetchedAt), string(encoded))
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO traffic_samples(pool_id,billing_month,sampled_at,fetched_at,used_gb,source,by_region_json) VALUES(?,?,?,?,?,?,?)`,
			poolID, month, unix(fetchedAt), unix(fetchedAt), usedGB, source, string(encoded)); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO traffic_hourly(pool_id,hour_at,billing_month,used_gb) VALUES(?,?,?,?)
			ON CONFLICT(pool_id,hour_at) DO UPDATE SET used_gb=excluded.used_gb, billing_month=excluded.billing_month`,
			poolID, unix(hour), month, usedGB); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO traffic_daily(pool_id,day_at,billing_month,used_gb) VALUES(?,?,?,?)
			ON CONFLICT(pool_id,day_at) DO UPDATE SET used_gb=excluded.used_gb, billing_month=excluded.billing_month`,
			poolID, unix(day), month, usedGB); err != nil {
			return err
		}
		// Retention is relative to the sample time, not the wall clock, so
		// backfilled or delayed samples are not pruned on insertion and tests
		// with a controlled clock behave deterministically.
		cutoff := unix(fetchedAt) - int64((14 * 24 * time.Hour).Seconds())
		_, err = tx.ExecContext(ctx, `DELETE FROM traffic_samples WHERE pool_id=? AND sampled_at < ?`, poolID, cutoff)
		return err
	})
}

func dayStartBilling(t time.Time) time.Time {
	lt := t.In(domain.BillingZone)
	return time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, domain.BillingZone)
}

// ---------- guard latches ----------

func (s *Store) GetLatch(ctx context.Context, poolID int64, month string) (domain.GuardLatch, bool, error) {
	var l domain.GuardLatch
	var triggered, resolved sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT id,pool_id,billing_month,state,triggered_at,trigger_used_gb,resolved_at,resolved_by FROM guard_latches WHERE pool_id=? AND billing_month=?`, poolID, month).
		Scan(&l.ID, &l.PoolID, &l.BillingMonth, &l.State, &triggered, &l.TriggerUsedGB, &resolved, &l.ResolvedBy)
	if errors.Is(err, sql.ErrNoRows) {
		return l, false, nil
	}
	if err != nil {
		return l, false, err
	}
	if triggered.Valid {
		l.TriggeredAt = timeFromUnix(triggered.Int64)
	}
	l.ResolvedAt = timePtrFromNull(resolved)
	return l, true, nil
}

// CreateLatch activates the current month's latch. It returns fresh=true when a
// new latch was created or a previously resolved latch was re-armed. Existing
// active or overridden latches are returned unchanged with fresh=false.
func (s *Store) CreateLatch(ctx context.Context, poolID int64, month string, usedGB float64) (domain.GuardLatch, bool, error) {
	now := unixNow()
	existing, ok, err := s.GetLatch(ctx, poolID, month)
	if err != nil {
		return domain.GuardLatch{}, false, err
	}
	if ok {
		if existing.State == domain.LatchActive || existing.State == domain.LatchOverridden {
			return existing, false, nil
		}
		if _, err = s.db.ExecContext(ctx, `UPDATE guard_latches SET state=?, triggered_at=?, trigger_used_gb=?, resolved_at=NULL, resolved_by='' WHERE pool_id=? AND billing_month=?`,
			domain.LatchActive, now, usedGB, poolID, month); err != nil {
			return domain.GuardLatch{}, false, err
		}
		l, _, err := s.GetLatch(ctx, poolID, month)
		return l, true, err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO guard_latches(pool_id,billing_month,state,triggered_at,trigger_used_gb) VALUES(?,?,?,?,?)`,
		poolID, month, domain.LatchActive, now, usedGB)
	if err != nil {
		return domain.GuardLatch{}, false, err
	}
	l, _, err := s.GetLatch(ctx, poolID, month)
	return l, true, err
}

func (s *Store) SetLatchState(ctx context.Context, poolID int64, month, state, resolvedBy string) error {
	var resolved any
	if state != domain.LatchActive {
		resolved = unixNow()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE guard_latches SET state=?, resolved_at=?, resolved_by=? WHERE pool_id=? AND billing_month=?`,
		state, resolved, resolvedBy, poolID, month)
	return err
}

func (s *Store) ListLatchesForMonth(ctx context.Context, month string) (map[int64]domain.GuardLatch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,pool_id,billing_month,state,triggered_at,trigger_used_gb,resolved_at,resolved_by FROM guard_latches WHERE billing_month=?`, month)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]domain.GuardLatch)
	for rows.Next() {
		var l domain.GuardLatch
		var triggered, resolved sql.NullInt64
		if err = rows.Scan(&l.ID, &l.PoolID, &l.BillingMonth, &l.State, &triggered, &l.TriggerUsedGB, &resolved, &l.ResolvedBy); err != nil {
			return nil, err
		}
		if triggered.Valid {
			l.TriggeredAt = timeFromUnix(triggered.Int64)
		}
		l.ResolvedAt = timePtrFromNull(resolved)
		out[l.PoolID] = l
	}
	return out, rows.Err()
}

// ---------- instances ----------

const instanceCols = `id,pool_id,region_id,instance_id,name,public_alias,public_id,display_order,stop_mode,guard_auto_stop,keepalive_enabled,schedule_enabled,schedule_mode,start_time,stop_time,start_cron,stop_cron,manual_hold,manual_hold_at,guard_stopped_month,created_at,updated_at,deleted_at`

func scanInstance(row rowScanner) (domain.Instance, error) {
	var inst domain.Instance
	var autoStop, keepalive, schedEnabled, hold, deleted sql.NullInt64
	var holdAt, created, updated sql.NullInt64
	err := row.Scan(&inst.ID, &inst.PoolID, &inst.RegionID, &inst.InstanceID, &inst.Name, &inst.PublicAlias, &inst.PublicID, &inst.DisplayOrder, &inst.StopMode,
		&autoStop, &keepalive, &schedEnabled, &inst.ScheduleMode, &inst.StartTime, &inst.StopTime, &inst.StartCron, &inst.StopCron, &hold, &holdAt, &inst.GuardStoppedMonth, &created, &updated, &deleted)
	if err != nil {
		return inst, err
	}
	inst.GuardAutoStop = boolFromNull(autoStop)
	inst.KeepAliveEnabled = boolFromNull(keepalive)
	inst.ScheduleEnabled = boolFromNull(schedEnabled)
	inst.ManualHold = boolFromNull(hold)
	inst.ManualHoldAt = timePtrFromNull(holdAt)
	inst.CreatedAt = timeFromUnix(created.Int64)
	inst.UpdatedAt = timeFromUnix(updated.Int64)
	inst.DeletedAt = timePtrFromNull(deleted)
	return inst, nil
}

func (s *Store) GetInstance(ctx context.Context, id int64) (domain.Instance, error) {
	inst, err := scanInstance(s.db.QueryRowContext(ctx, `SELECT `+instanceCols+` FROM instances WHERE id=? AND deleted_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return inst, ErrNotFound
	}
	return inst, err
}

func (s *Store) ListInstances(ctx context.Context) ([]domain.Instance, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+instanceCols+` FROM instances WHERE deleted_at IS NULL ORDER BY display_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Instance, 0)
	for rows.Next() {
		inst, err := scanInstance(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

func (s *Store) CountInstancesForPool(ctx context.Context, poolID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM instances WHERE pool_id=? AND deleted_at IS NULL`, poolID).Scan(&n)
	return n, err
}

func (s *Store) CountActiveInstances(ctx context.Context) (pools, instances int, err error) {
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM traffic_pools WHERE deleted_at IS NULL`).Scan(&pools); err != nil {
		return
	}
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM instances WHERE deleted_at IS NULL`).Scan(&instances)
	return
}

func (s *Store) CreateInstance(ctx context.Context, inst domain.Instance) (domain.Instance, error) {
	now := unixNow()
	if inst.PublicID == "" {
		token, err := security.NewToken(12)
		if err != nil {
			return domain.Instance{}, err
		}
		inst.PublicID = token
	}
	if inst.PublicAlias == "" {
		inst.PublicAlias = inst.Name
	}
	if inst.StopMode != domain.StopModeStopCharging {
		inst.StopMode = domain.StopModeCharging
	}
	if inst.ScheduleMode == "" {
		inst.ScheduleMode = domain.ScheduleSimple
	}
	if inst.StartTime == "" {
		inst.StartTime = "08:00"
	}
	if inst.StopTime == "" {
		inst.StopTime = "23:30"
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO instances(pool_id,region_id,instance_id,name,public_alias,public_id,display_order,stop_mode,guard_auto_stop,keepalive_enabled,schedule_enabled,schedule_mode,start_time,stop_time,start_cron,stop_cron,manual_hold,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?)`,
		inst.PoolID, inst.RegionID, inst.InstanceID, strings.TrimSpace(inst.Name), strings.TrimSpace(inst.PublicAlias), inst.PublicID, inst.DisplayOrder, inst.StopMode,
		boolInt(inst.GuardAutoStop), boolInt(inst.KeepAliveEnabled), boolInt(inst.ScheduleEnabled), inst.ScheduleMode, inst.StartTime, inst.StopTime, inst.StartCron, inst.StopCron, now, now)
	if err != nil {
		if isUniqueErr(err) {
			return domain.Instance{}, ErrConflict
		}
		return domain.Instance{}, err
	}
	id, _ := res.LastInsertId()
	return s.GetInstance(ctx, id)
}

func (s *Store) UpdateInstance(ctx context.Context, inst domain.Instance) error {
	if inst.StopMode != domain.StopModeStopCharging {
		inst.StopMode = domain.StopModeCharging
	}
	if inst.ScheduleMode == "" {
		inst.ScheduleMode = domain.ScheduleSimple
	}
	if inst.PublicAlias == "" {
		inst.PublicAlias = inst.Name
	}
	res, err := s.db.ExecContext(ctx, `UPDATE instances SET name=?, public_alias=?, display_order=?, stop_mode=?, guard_auto_stop=?, keepalive_enabled=?, schedule_enabled=?, schedule_mode=?, start_time=?, stop_time=?, start_cron=?, stop_cron=?, updated_at=? WHERE id=? AND deleted_at IS NULL`,
		strings.TrimSpace(inst.Name), strings.TrimSpace(inst.PublicAlias), inst.DisplayOrder, inst.StopMode,
		boolInt(inst.GuardAutoStop), boolInt(inst.KeepAliveEnabled), boolInt(inst.ScheduleEnabled), inst.ScheduleMode, inst.StartTime, inst.StopTime, inst.StartCron, inst.StopCron, unixNow(), inst.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// InstancePatch describes a partial configuration update. Only non-nil fields
// are written, so concurrent HTTP and batch updates to disjoint fields never
// overwrite each other via full-row read-modify-write.
type InstancePatch struct {
	Name             *string
	PublicAlias      *string
	DisplayOrder     *int
	StopMode         *string
	GuardAutoStop    *bool
	KeepAliveEnabled *bool
	ScheduleEnabled  *bool
	ScheduleMode     *string
	StartTime        *string
	StopTime         *string
	StartCron        *string
	StopCron         *string
}

func (s *Store) UpdateInstancePatch(ctx context.Context, id int64, p InstancePatch) error {
	sets := make([]string, 0, 13)
	args := make([]any, 0, 14)
	add := func(col string, val any) {
		sets = append(sets, col+"=?")
		args = append(args, val)
	}
	if p.Name != nil {
		add("name", strings.TrimSpace(*p.Name))
	}
	if p.PublicAlias != nil {
		alias := strings.TrimSpace(*p.PublicAlias)
		if alias == "" && p.Name != nil {
			alias = strings.TrimSpace(*p.Name)
		}
		add("public_alias", alias)
	}
	if p.DisplayOrder != nil {
		add("display_order", *p.DisplayOrder)
	}
	if p.StopMode != nil {
		mode := *p.StopMode
		if mode != domain.StopModeStopCharging {
			mode = domain.StopModeCharging
		}
		add("stop_mode", mode)
	}
	if p.GuardAutoStop != nil {
		add("guard_auto_stop", boolInt(*p.GuardAutoStop))
	}
	if p.KeepAliveEnabled != nil {
		add("keepalive_enabled", boolInt(*p.KeepAliveEnabled))
	}
	if p.ScheduleEnabled != nil {
		add("schedule_enabled", boolInt(*p.ScheduleEnabled))
	}
	if p.ScheduleMode != nil {
		mode := *p.ScheduleMode
		if mode == "" {
			mode = domain.ScheduleSimple
		}
		add("schedule_mode", mode)
	}
	if p.StartTime != nil {
		add("start_time", strings.TrimSpace(*p.StartTime))
	}
	if p.StopTime != nil {
		add("stop_time", strings.TrimSpace(*p.StopTime))
	}
	if p.StartCron != nil {
		add("start_cron", strings.TrimSpace(*p.StartCron))
	}
	if p.StopCron != nil {
		add("stop_cron", strings.TrimSpace(*p.StopCron))
	}
	add("updated_at", unixNow())
	args = append(args, id)
	res, err := s.db.ExecContext(ctx, `UPDATE instances SET `+strings.Join(sets, ", ")+` WHERE id=? AND deleted_at IS NULL`, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SoftDeleteInstance(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE instances SET deleted_at=?, updated_at=? WHERE id=? AND deleted_at IS NULL`, unixNow(), unixNow(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetManualHold(ctx context.Context, id int64, hold bool, at *time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE instances SET manual_hold=?, manual_hold_at=?, updated_at=? WHERE id=? AND deleted_at IS NULL`,
		boolInt(hold), unixPtr(at), unixNow(), id)
	return err
}

func (s *Store) SetGuardStoppedMonth(ctx context.Context, id int64, month string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE instances SET guard_stopped_month=?, updated_at=? WHERE id=? AND deleted_at IS NULL`, month, unixNow(), id)
	return err
}

// ---------- instance runtime ----------

const instanceRuntimeCols = `instance_id,status,public_ip,public_ipv6,ip_updated_at,instance_type,charge_type,internet_charge_type,network_type,cdt_eligible,eligibility_reason,status_updated_at,last_error,keepalive_failures,keepalive_next_at`

func scanInstanceRuntime(row rowScanner) (domain.InstanceRuntime, error) {
	var rt domain.InstanceRuntime
	var ipAt, statusAt, nextAt sql.NullInt64
	var eligible sql.NullInt64
	err := row.Scan(&rt.InstanceID, &rt.Status, &rt.PublicIP, &rt.PublicIPv6, &ipAt, &rt.InstanceType, &rt.ChargeType, &rt.InternetChargeType, &rt.NetworkType, &eligible, &rt.EligibilityReason, &statusAt, &rt.LastError, &rt.KeepAliveFailures, &nextAt)
	if err != nil {
		return rt, err
	}
	rt.IPUpdatedAt = timePtrFromNull(ipAt)
	rt.StatusUpdatedAt = timePtrFromNull(statusAt)
	rt.KeepAliveNextAt = timePtrFromNull(nextAt)
	rt.CDTEligible = boolFromNull(eligible)
	return rt, nil
}

func (s *Store) GetInstanceRuntime(ctx context.Context, instanceID int64) (domain.InstanceRuntime, bool, error) {
	rt, err := scanInstanceRuntime(s.db.QueryRowContext(ctx, `SELECT `+instanceRuntimeCols+` FROM instance_runtime WHERE instance_id=?`, instanceID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.InstanceRuntime{InstanceID: instanceID, Status: domain.StatusUnknown}, false, nil
	}
	return rt, err == nil, err
}

func (s *Store) ListInstanceRuntimes(ctx context.Context) (map[int64]domain.InstanceRuntime, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+instanceRuntimeCols+` FROM instance_runtime`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]domain.InstanceRuntime)
	for rows.Next() {
		rt, err := scanInstanceRuntime(rows)
		if err != nil {
			return nil, err
		}
		out[rt.InstanceID] = rt
	}
	return out, rows.Err()
}

func (s *Store) SaveInstanceRuntime(ctx context.Context, rt domain.InstanceRuntime) error {
	if rt.Status == "" {
		rt.Status = domain.StatusUnknown
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO instance_runtime(instance_id,status,public_ip,public_ipv6,ip_updated_at,instance_type,charge_type,internet_charge_type,network_type,cdt_eligible,eligibility_reason,status_updated_at,last_error,keepalive_failures,keepalive_next_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(instance_id) DO UPDATE SET
			status=excluded.status, public_ip=excluded.public_ip, public_ipv6=excluded.public_ipv6, ip_updated_at=excluded.ip_updated_at,
			instance_type=excluded.instance_type, charge_type=excluded.charge_type, internet_charge_type=excluded.internet_charge_type,
			network_type=excluded.network_type, cdt_eligible=excluded.cdt_eligible, eligibility_reason=excluded.eligibility_reason,
			status_updated_at=excluded.status_updated_at, last_error=excluded.last_error`,
		rt.InstanceID, rt.Status, rt.PublicIP, rt.PublicIPv6, unixPtr(rt.IPUpdatedAt), rt.InstanceType, rt.ChargeType, rt.InternetChargeType, rt.NetworkType,
		boolInt(rt.CDTEligible), rt.EligibilityReason, unixPtr(rt.StatusUpdatedAt), rt.LastError, rt.KeepAliveFailures, unixPtr(rt.KeepAliveNextAt))
	return err
}

func (s *Store) UpdateKeepAliveState(ctx context.Context, instanceID int64, failures int, nextAt *time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE instance_runtime SET keepalive_failures=?, keepalive_next_at=? WHERE instance_id=?`, failures, unixPtr(nextAt), instanceID)
	return err
}

// ---------- history ----------

func (s *Store) GetHistory(ctx context.Context, poolID int64, rangeKey string, now time.Time) (domain.HistoryResponse, error) {
	month := now.In(domain.BillingZone).Format("2006-01")
	out := domain.HistoryResponse{Range: rangeKey, BillingMonth: month, Points: []domain.HistoryPoint{}}
	if rangeKey != "24h" && rangeKey != "month" {
		rangeKey = "month"
	}
	if rangeKey == "24h" {
		cutoff := now.Add(-24 * time.Hour)
		rows, err := s.db.QueryContext(ctx, `SELECT sampled_at, used_gb FROM traffic_samples WHERE pool_id=? AND sampled_at>=? ORDER BY sampled_at`, poolID, unix(cutoff))
		if err != nil {
			return out, err
		}
		defer rows.Close()
		for rows.Next() {
			var at int64
			var used float64
			if err = rows.Scan(&at, &used); err != nil {
				return out, err
			}
			out.Points = append(out.Points, domain.HistoryPoint{At: timeFromUnix(at), UsedGB: used})
		}
		if err = rows.Err(); err != nil {
			return out, err
		}
	} else {
		lt := now.In(domain.BillingZone)
		monthStart := time.Date(lt.Year(), lt.Month(), 1, 0, 0, 0, 0, domain.BillingZone)
		rows, err := s.db.QueryContext(ctx, `SELECT hour_at, used_gb FROM traffic_hourly WHERE pool_id=? AND billing_month=? AND hour_at>=? ORDER BY hour_at`, poolID, month, unix(monthStart))
		if err != nil {
			return out, err
		}
		defer rows.Close()
		var lastAt int64
		for rows.Next() {
			var at int64
			var used float64
			if err = rows.Scan(&at, &used); err != nil {
				return out, err
			}
			out.Points = append(out.Points, domain.HistoryPoint{At: timeFromUnix(at), UsedGB: used})
			lastAt = at
		}
		if err = rows.Err(); err != nil {
			return out, err
		}
		// Ensure the latest sample is visible only when its hour bucket was not
		// already written (compare whole-hour buckets, not second timestamps).
		rt, ok, rtErr := s.GetPoolRuntime(ctx, poolID)
		if rtErr == nil && ok && rt.FetchedAt != nil && rt.BillingMonth == month &&
			(len(out.Points) == 0 || rt.FetchedAt.UTC().Truncate(time.Hour).Unix() > lastAt) {
			out.Points = append(out.Points, domain.HistoryPoint{At: *rt.FetchedAt, UsedGB: rt.UsedGB})
		}
	}
	out.Range = rangeKey
	out.Points = downsample(out.Points, 360)
	return out, nil
}

func downsample(points []domain.HistoryPoint, max int) []domain.HistoryPoint {
	if max <= 0 || len(points) <= max {
		return points
	}
	out := make([]domain.HistoryPoint, 0, max)
	step := float64(len(points)-1) / float64(max-1)
	for i := 0; i < max; i++ {
		idx := int(math.Round(float64(i) * step))
		if idx >= len(points) {
			idx = len(points) - 1
		}
		out = append(out, points[idx])
	}
	return out
}
