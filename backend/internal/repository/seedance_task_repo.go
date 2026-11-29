package repository

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type seedanceTaskRepository struct {
	db *sql.DB
}

// NewSeedanceTaskRepository persists Seedance tasks and their balance holds.
func NewSeedanceTaskRepository(db *sql.DB) service.SeedanceTaskRepository {
	return &seedanceTaskRepository{db: db}
}

const seedanceTaskColumns = `id, task_key, hold_id, user_id, api_key_id, group_id, account_id, model, upstream_model,
	original_model, request_resolution, request_duration, has_video_input, hold_amount, hold_billing_model, hold_tokens,
	status, attempts, not_found_count, price_fail_count, success_observed, success_tokens, success_resolution,
	success_observed_at, next_poll_at, last_error, actual_cost, created_at, updated_at, settled_at`

type seedanceRowScanner interface {
	Scan(dest ...any) error
}

func scanSeedanceTask(row seedanceRowScanner) (*service.SeedanceTask, error) {
	var (
		t          service.SeedanceTask
		groupID    sql.NullInt64
		observedAt sql.NullTime
		actualCost sql.NullFloat64
		settledAt  sql.NullTime
	)
	if err := row.Scan(&t.ID, &t.TaskKey, &t.HoldID, &t.UserID, &t.APIKeyID, &groupID, &t.AccountID, &t.Model,
		&t.UpstreamModel, &t.OriginalModel, &t.RequestResolution, &t.RequestDuration, &t.HasVideoInput, &t.HoldAmount,
		&t.HoldBillingModel, &t.HoldTokens, &t.Status, &t.Attempts, &t.NotFoundCount, &t.PriceFailCount,
		&t.SuccessObserved, &t.SuccessTokens, &t.SuccessResolution, &observedAt, &t.NextPollAt, &t.LastError,
		&actualCost, &t.CreatedAt, &t.UpdatedAt, &settledAt); err != nil {
		return nil, err
	}
	if groupID.Valid {
		v := groupID.Int64
		t.GroupID = &v
	}
	if observedAt.Valid {
		v := observedAt.Time
		t.SuccessObservedAt = &v
	}
	if actualCost.Valid {
		v := actualCost.Float64
		t.ActualCost = &v
	}
	if settledAt.Valid {
		v := settledAt.Time
		t.SettledAt = &v
	}
	return &t, nil
}

func (r *seedanceTaskRepository) GetSeedanceTaskByID(ctx context.Context, id int64) (*service.SeedanceTask, error) {
	t, err := scanSeedanceTask(r.db.QueryRowContext(ctx, `SELECT `+seedanceTaskColumns+` FROM seedance_tasks WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

func (r *seedanceTaskRepository) ListSeedanceTasksByStatus(ctx context.Context, status string, limit int) ([]*service.SeedanceTask, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+seedanceTaskColumns+` FROM seedance_tasks WHERE status = $1 ORDER BY id LIMIT $2`, strings.TrimSpace(status), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*service.SeedanceTask
	for rows.Next() {
		t, err := scanSeedanceTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *seedanceTaskRepository) GetSeedanceTaskByKey(ctx context.Context, taskKey string) (*service.SeedanceTask, error) {
	t, err := scanSeedanceTask(r.db.QueryRowContext(ctx, `SELECT `+seedanceTaskColumns+` FROM seedance_tasks WHERE task_key = $1`, strings.TrimSpace(taskKey)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// ClaimDueSeedanceTasks leases due reserving/pending rows. SKIP LOCKED plus the
// lease on next_poll_at keeps two instances (blue-green) from polling one task.
func (r *seedanceTaskRepository) ClaimDueSeedanceTasks(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]*service.SeedanceTask, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		UPDATE seedance_tasks t
		SET next_poll_at = $2, attempts = t.attempts + 1, updated_at = NOW()
		FROM (
			SELECT id FROM seedance_tasks
			WHERE status IN ('reserving', 'pending') AND next_poll_at <= $1
			ORDER BY next_poll_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		) due
		WHERE t.id = due.id
		RETURNING t.id, t.task_key, t.hold_id, t.user_id, t.api_key_id, t.group_id, t.account_id, t.model,
			t.upstream_model, t.original_model, t.request_resolution, t.request_duration, t.has_video_input,
			t.hold_amount, t.hold_billing_model, t.hold_tokens, t.status, t.attempts, t.not_found_count,
			t.price_fail_count, t.success_observed, t.success_tokens, t.success_resolution, t.success_observed_at,
			t.next_poll_at, t.last_error, t.actual_cost, t.created_at, t.updated_at, t.settled_at
	`, now, now.Add(lease), limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*service.SeedanceTask
	for rows.Next() {
		t, err := scanSeedanceTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (r *seedanceTaskRepository) UpdateSeedanceTaskPoll(ctx context.Context, id int64, u service.SeedancePollUpdate) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE seedance_tasks
		SET next_poll_at = $2, not_found_count = $3, price_fail_count = $4, last_error = $5, updated_at = NOW()
		WHERE id = $1 AND status IN ('reserving', 'pending')
	`, id, u.NextPollAt, u.NotFoundCount, u.PriceFailCount, u.LastError)
	return err
}

func (r *seedanceTaskRepository) ActivateSeedanceTask(ctx context.Context, holdID string, a service.SeedanceTaskActivation) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE seedance_tasks
		SET task_key = $2, account_id = $3, upstream_model = $4, original_model = $5, status = 'pending',
			next_poll_at = $6, updated_at = NOW()
		WHERE hold_id = $1 AND status = 'reserving'
	`, strings.TrimSpace(holdID), a.TaskKey, a.AccountID, a.UpstreamModel, a.OriginalModel, a.NextPollAt)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("seedance reserving task not found")
	}
	return nil
}

// MarkSeedanceSuccessObserved snapshots the first observed success; later
// observations never overwrite it.
func (r *seedanceTaskRepository) MarkSeedanceSuccessObserved(ctx context.Context, id int64, tokens int, resolution string, observedAt time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE seedance_tasks
		SET success_observed = TRUE, success_tokens = $2, success_resolution = $3, success_observed_at = $4, updated_at = NOW()
		WHERE id = $1 AND NOT success_observed
	`, id, tokens, resolution, observedAt)
	return err
}

func (r *seedanceTaskRepository) MarkSeedanceTaskStuck(ctx context.Context, id int64, lastError string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE seedance_tasks
		SET status = 'stuck', last_error = $2, updated_at = NOW()
		WHERE id = $1 AND status IN ('reserving', 'pending')
	`, id, lastError)
	return err
}

func seedanceHoldFingerprint(op string, amount float64) string {
	return "seedance:" + op + ":" + strconv.FormatFloat(amount, 'f', 8, 64)
}

// ReserveSeedanceHold freezes the hold and inserts its reserving row atomically,
// so a crash after commit always leaves a row the poller can release.
func (r *seedanceTaskRepository) ReserveSeedanceHold(ctx context.Context, cmd *service.SeedanceHoldCommand, t *service.SeedanceTask) (err error) {
	if cmd == nil || t == nil || strings.TrimSpace(cmd.HoldID) == "" || cmd.Amount <= 0 {
		return errors.New("invalid seedance hold")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()
	claims := &usageBillingRepository{db: r.db}
	applied, err := claims.claimUsageBillingRequest(ctx, tx, service.SeedanceHoldRequestID(cmd.HoldID), cmd.APIKeyID, seedanceHoldFingerprint("hold", cmd.Amount))
	if err != nil {
		return err
	}
	if !applied {
		return nil
	}
	var balance float64
	err = tx.QueryRowContext(ctx, `
		UPDATE users
		SET balance = balance - $1,
			frozen_balance = COALESCE(frozen_balance, 0) + $1,
			updated_at = NOW()
		WHERE id = $2 AND deleted_at IS NULL AND balance >= $1
		RETURNING balance
	`, cmd.Amount, cmd.UserID).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		exists, existsErr := userExistsForBilling(ctx, tx, cmd.UserID)
		if existsErr != nil {
			return existsErr
		}
		if !exists {
			return service.ErrUserNotFound
		}
		return service.ErrInsufficientBalance
	}
	if err != nil {
		return err
	}
	var groupID any
	if t.GroupID != nil {
		groupID = *t.GroupID
	}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO seedance_tasks (task_key, hold_id, user_id, api_key_id, group_id, account_id, model, upstream_model,
			original_model, request_resolution, request_duration, has_video_input, hold_amount, hold_billing_model,
			hold_tokens, status, next_poll_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $18)
		RETURNING id
	`, t.TaskKey, t.HoldID, t.UserID, t.APIKeyID, groupID, t.AccountID, t.Model, t.UpstreamModel, t.OriginalModel,
		t.RequestResolution, t.RequestDuration, t.HasVideoInput, t.HoldAmount, t.HoldBillingModel, t.HoldTokens,
		t.Status, t.NextPollAt, t.CreatedAt,
	).Scan(&t.ID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	tx = nil
	return nil
}

// FinalizeSeedanceHold moves the row from ExpectedStatus to TaskStatus first
// and only then refunds the hold exactly once (finalize claim), all in one
// transaction. If the row is no longer in ExpectedStatus (e.g. a reserving
// row was activated meanwhile) nothing is refunded: ErrSeedanceTaskStateChanged.
func (r *seedanceTaskRepository) FinalizeSeedanceHold(ctx context.Context, cmd *service.SeedanceFinalizeCommand) (_ bool, err error) {
	if cmd == nil || strings.TrimSpace(cmd.HoldID) == "" || strings.TrimSpace(cmd.ExpectedStatus) == "" || strings.TrimSpace(cmd.TaskStatus) == "" {
		return false, errors.New("invalid seedance finalize command")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()
	var actual any
	if cmd.ActualCost != nil {
		actual = *cmd.ActualCost
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE seedance_tasks
		SET status = $3, actual_cost = COALESCE($4, actual_cost), last_error = $5, settled_at = NOW(), updated_at = NOW()
		WHERE hold_id = $1 AND status = $2
	`, strings.TrimSpace(cmd.HoldID), cmd.ExpectedStatus, cmd.TaskStatus, actual, cmd.LastError)
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, service.ErrSeedanceTaskStateChanged
	}
	claims := &usageBillingRepository{db: r.db}
	applied, err := claims.claimUsageBillingRequest(ctx, tx, service.SeedanceFinalizeRequestID(cmd.HoldID), cmd.APIKeyID, seedanceHoldFingerprint("release", cmd.Amount))
	if errors.Is(err, service.ErrUsageBillingRequestConflict) {
		// Already finalized with other inputs (ON CONFLICT DO NOTHING keeps tx usable).
		applied, err = false, nil
	}
	if err != nil {
		return false, err
	}
	if applied && cmd.Amount > 0 {
		held, err := batchImageHoldClaimExists(ctx, tx, service.SeedanceHoldRequestID(cmd.HoldID), cmd.APIKeyID)
		if err != nil {
			return false, err
		}
		if !held {
			applied = false
		} else {
			res, err := tx.ExecContext(ctx, `
				UPDATE users
				SET balance = balance + $1,
					frozen_balance = COALESCE(frozen_balance, 0) - $1,
					updated_at = NOW()
				WHERE id = $2 AND deleted_at IS NULL AND COALESCE(frozen_balance, 0) >= $1
			`, cmd.Amount, cmd.UserID)
			if err != nil {
				return false, err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return false, errors.New("seedance frozen balance is insufficient or user is gone")
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	tx = nil
	return applied, nil
}
