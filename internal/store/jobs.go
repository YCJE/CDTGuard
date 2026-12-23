package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"cdtguard/internal/domain"
	"cdtguard/internal/security"
)

const jobCols = `id,type,account_id,pool_id,instance_id,payload,unique_key,status,attempts,max_attempts,available_at,created_at,updated_at,started_at,finished_at,result,error`

func scanJob(row rowScanner) (domain.Job, error) {
	var j domain.Job
	var available, created, updated int64
	var started, finished sql.NullInt64
	err := row.Scan(&j.ID, &j.Type, &j.AccountID, &j.PoolID, &j.InstanceID, &j.Payload, &j.UniqueKey, &j.Status, &j.Attempts, &j.MaxAttempts, &available, &created, &updated, &started, &finished, &j.Result, &j.Error)
	if err != nil {
		return j, err
	}
	j.AvailableAt = timeFromUnix(available)
	j.CreatedAt = timeFromUnix(created)
	j.UpdatedAt = timeFromUnix(updated)
	j.StartedAt = timePtrFromNull(started)
	j.FinishedAt = timePtrFromNull(finished)
	return j, nil
}

func (s *Store) GetJob(ctx context.Context, id string) (domain.Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return j, ErrNotFound
	}
	return j, err
}

// EnqueueJob inserts a job. When uniqueKey collides, the existing job is returned
// with created=false so callers can reuse the pending job id.
func (s *Store) EnqueueJob(ctx context.Context, job domain.Job) (domain.Job, bool, error) {
	now := unixNow()
	if job.ID == "" {
		token, err := security.NewToken(12)
		if err != nil {
			return domain.Job{}, false, err
		}
		job.ID = "job_" + token
	}
	if job.Status == "" {
		job.Status = domain.JobQueued
	}
	if job.MaxAttempts <= 0 {
		job.MaxAttempts = 1
	}
	if job.Payload == "" {
		job.Payload = "{}"
	}
	if job.AvailableAt.IsZero() {
		job.AvailableAt = time.Now()
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO jobs(id,type,account_id,pool_id,instance_id,payload,unique_key,status,attempts,max_attempts,available_at,created_at,updated_at,result,error)
		VALUES(?,?,?,?,?,?,?,?,0,?,?,?,?,'','')`,
		job.ID, job.Type, job.AccountID, job.PoolID, job.InstanceID, job.Payload, job.UniqueKey, job.Status, job.MaxAttempts, unix(job.AvailableAt), now, now)
	if err != nil {
		return domain.Job{}, false, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		created, err := s.GetJob(ctx, job.ID)
		return created, true, err
	}
	if job.UniqueKey != "" {
		existing, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE unique_key=?`, job.UniqueKey))
		if err == nil {
			return existing, false, nil
		}
	}
	return domain.Job{}, false, ErrConflict
}

func (s *Store) HasActiveJob(ctx context.Context, typ string, accountID, poolID, instanceID int64) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs WHERE type=? AND status IN ('queued','running')
		AND (?=0 OR account_id=?) AND (?=0 OR pool_id=?) AND (?=0 OR instance_id=?)`,
		typ, accountID, accountID, poolID, poolID, instanceID, instanceID).Scan(&count)
	return count > 0, err
}

// FindActiveJob returns the newest queued/running job matching the filters.
func (s *Store) FindActiveJob(ctx context.Context, typ string, accountID, poolID, instanceID int64) (domain.Job, bool, error) {
	job, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE type=? AND status IN ('queued','running')
		AND (?=0 OR account_id=?) AND (?=0 OR pool_id=?) AND (?=0 OR instance_id=?)
		ORDER BY created_at DESC, id DESC LIMIT 1`,
		typ, accountID, accountID, poolID, poolID, instanceID, instanceID))
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Job{}, false, nil
	}
	return job, err == nil, err
}

// ListActiveJobs returns every queued/running job of one type, oldest first.
func (s *Store) ListActiveJobs(ctx context.Context, typ string) ([]domain.Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE type=? AND status IN ('queued','running') ORDER BY created_at, id`, typ)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Job, 0)
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, job)
	}
	return out, rows.Err()
}

func (s *Store) ClaimJob(ctx context.Context) (*domain.Job, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var id string
	now := unixNow()
	err = tx.QueryRowContext(ctx, `SELECT id FROM jobs WHERE status='queued' AND available_at<=? ORDER BY created_at, id LIMIT 1`, now).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, sql.ErrNoRows
	}
	if err != nil {
		return nil, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE jobs SET status='running', attempts=attempts+1, started_at=?, updated_at=? WHERE id=? AND status='queued'`, now, now, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, sql.ErrNoRows
	}
	job, err := scanJob(tx.QueryRowContext(ctx, `SELECT `+jobCols+` FROM jobs WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return &job, nil
}

func (s *Store) CompleteJob(ctx context.Context, id, result string) error {
	now := unixNow()
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status='completed', result=?, error='', finished_at=?, updated_at=? WHERE id=?`, result, now, now, id)
	return err
}

func (s *Store) FailJob(ctx context.Context, id, errMsg string) error {
	now := unixNow()
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status='failed', error=?, finished_at=?, updated_at=? WHERE id=?`, errMsg, now, now, id)
	return err
}

// ---------- notification outbox ----------

type OutboxItem struct {
	ID       int64
	EventID  string
	Channel  string
	Payload  string
	Attempts int
}

func (s *Store) AddOutbox(ctx context.Context, ev domain.NotificationEvent, channels []string) error {
	if len(channels) == 0 {
		return nil
	}
	if ev.ID == "" {
		token, err := security.NewToken(9)
		if err != nil {
			return err
		}
		ev.ID = "evt_" + token
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	now := unixNow()
	for _, channel := range channels {
		if _, err = s.db.ExecContext(ctx, `INSERT OR IGNORE INTO notification_outbox(event_id,channel,payload,status,attempts,available_at,created_at,updated_at) VALUES(?,?,?,?,0,?,?,?)`,
			ev.ID, channel, string(payload), domain.JobQueued, now, now, now); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ClaimOutbox(ctx context.Context) (*OutboxItem, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var item OutboxItem
	now := unixNow()
	err = tx.QueryRowContext(ctx, `SELECT id,event_id,channel,payload,attempts FROM notification_outbox WHERE status='queued' AND available_at<=? ORDER BY id LIMIT 1`, now).
		Scan(&item.ID, &item.EventID, &item.Channel, &item.Payload, &item.Attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, sql.ErrNoRows
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE notification_outbox SET status='sending', attempts=attempts+1, updated_at=? WHERE id=?`, now, item.ID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	item.Attempts++
	return &item, nil
}

func (s *Store) CompleteOutbox(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notification_outbox SET status='completed', last_error='', updated_at=? WHERE id=?`, unixNow(), id)
	return err
}

func (s *Store) FailOutbox(ctx context.Context, item OutboxItem, errMsg string) error {
	now := time.Now()
	if item.Attempts >= 5 {
		_, err := s.db.ExecContext(ctx, `UPDATE notification_outbox SET status='failed', last_error=?, updated_at=? WHERE id=?`, errMsg, unix(now), item.ID)
		return err
	}
	backoff := 15 * time.Second * time.Duration(1<<uint(min(item.Attempts, 5)))
	if backoff > 5*time.Minute {
		backoff = 5 * time.Minute
	}
	_, err := s.db.ExecContext(ctx, `UPDATE notification_outbox SET status='queued', last_error=?, available_at=?, updated_at=? WHERE id=?`, errMsg, unix(now.Add(backoff)), unix(now), item.ID)
	return err
}

// ---------- billing cache ----------

func (s *Store) SaveBillingSuccess(ctx context.Context, accountID int64, kind, cycle string, payload any, fetchedAt time.Time) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	now := unixNow()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO billing_cache(account_id,kind,billing_cycle,payload_json,fetched_at,last_error,updated_at) VALUES(?,?,?,?,?,'',?)
			ON CONFLICT(account_id,kind,billing_cycle) DO UPDATE SET payload_json=excluded.payload_json, fetched_at=excluded.fetched_at, last_error='', updated_at=excluded.updated_at`,
			accountID, kind, cycle, string(raw), unix(fetchedAt), now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO billing_state(account_id,last_attempt_at,last_success_at) VALUES(?,?,?)
			ON CONFLICT(account_id) DO UPDATE SET last_attempt_at=excluded.last_attempt_at, last_success_at=excluded.last_success_at`, accountID, now, unix(fetchedAt))
		return err
	})
}

func (s *Store) SaveBillingError(ctx context.Context, accountID int64, kind, cycle, errMsg string) error {
	now := unixNow()
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO billing_cache(account_id,kind,billing_cycle,payload_json,fetched_at,last_error,updated_at) VALUES(?,?,?,'',0,?,?)
			ON CONFLICT(account_id,kind,billing_cycle) DO UPDATE SET last_error=excluded.last_error, updated_at=excluded.updated_at`,
			accountID, kind, cycle, errMsg, now); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO billing_state(account_id,last_attempt_at,last_success_at) VALUES(?,?,0)
			ON CONFLICT(account_id) DO UPDATE SET last_attempt_at=excluded.last_attempt_at`, accountID, now)
		return err
	})
}

func (s *Store) GetBillingCache(ctx context.Context, accountID int64, kind, cycle string) (payload []byte, fetchedAt *time.Time, lastErr string, exists bool, err error) {
	var raw string
	var fetched int64
	err = s.db.QueryRowContext(ctx, `SELECT payload_json,fetched_at,last_error FROM billing_cache WHERE account_id=? AND kind=? AND billing_cycle=?`, accountID, kind, cycle).Scan(&raw, &fetched, &lastErr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, "", false, nil
	}
	if err != nil {
		return nil, nil, "", false, err
	}
	return []byte(raw), timePtrFromInt(fetched), lastErr, true, nil
}

func (s *Store) BillingLastAttempt(ctx context.Context, accountID int64) (*time.Time, error) {
	var at int64
	err := s.db.QueryRowContext(ctx, `SELECT last_attempt_at FROM billing_state WHERE account_id=?`, accountID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return timePtrFromInt(at), nil
}

func (s *Store) MarkBillingAttempt(ctx context.Context, accountID int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO billing_state(account_id,last_attempt_at,last_success_at) VALUES(?,?,0)
		ON CONFLICT(account_id) DO UPDATE SET last_attempt_at=excluded.last_attempt_at`, accountID, unix(at))
	return err
}

// PruneRuntimeData removes historical operational rows that are no longer needed.
// Traffic rollups keep a longer window than operational job/outbox records.
func (s *Store) PruneRuntimeData(ctx context.Context, now time.Time) error {
	const day = int64(86400)
	nowUnix := unix(now)
	hourCutoff := now.In(domain.BillingZone).AddDate(0, -13, 0).Format("2006-01")
	dayCutoff := now.In(domain.BillingZone).AddDate(0, -24, 0).Format("2006-01")
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		steps := []struct {
			query string
			arg   any
		}{
			{`DELETE FROM jobs WHERE status IN ('completed','failed') AND COALESCE(finished_at, updated_at) < ?`, nowUnix - 14*day},
			{`DELETE FROM notification_outbox WHERE status IN ('completed','failed') AND updated_at < ?`, nowUnix - 14*day},
			{`DELETE FROM sessions WHERE expires_at <= ?`, nowUnix},
			{`DELETE FROM action_events WHERE created_at < ?`, nowUnix - 60*day},
			{`DELETE FROM events WHERE created_at < ?`, nowUnix - 180*day},
			{`DELETE FROM audit_logs WHERE created_at < ?`, nowUnix - 365*day},
			{`DELETE FROM traffic_samples WHERE sampled_at < ?`, nowUnix - 14*day},
			{`DELETE FROM traffic_hourly WHERE billing_month < ?`, hourCutoff},
			{`DELETE FROM traffic_daily WHERE billing_month < ?`, dayCutoff},
		}
		for _, step := range steps {
			if _, err := tx.ExecContext(ctx, step.query, step.arg); err != nil {
				return err
			}
		}
		return nil
	})
}
