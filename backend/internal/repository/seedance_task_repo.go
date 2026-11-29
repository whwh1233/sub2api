package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	original_model, request_resolution, request_duration, has_video_input, hold_amount, status, attempts,
	not_found_count, next_poll_at, last_error, actual_cost, created_at, updated_at, settled_at`

type seedanceRowScanner interface {
	Scan(dest ...any) error
}

func scanSeedanceTask(row seedanceRowScanner) (*service.SeedanceTask, error) {
	var (
		t          service.SeedanceTask
		groupID    sql.NullInt64
		actualCost sql.NullFloat64
		settledAt  sql.NullTime
	)
	if err := row.Scan(&t.ID, &t.TaskKey, &t.HoldID, &t.UserID, &t.APIKeyID, &groupID, &t.AccountID, &t.Model,
		&t.UpstreamModel, &t.OriginalModel, &t.RequestResolution, &t.RequestDuration, &t.HasVideoInput, &t.HoldAmount,
		&t.Status, &t.Attempts, &t.NotFoundCount, &t.NextPollAt, &t.LastError, &actualCost, &t.CreatedAt, &t.UpdatedAt,
		&settledAt); err != nil {
		return nil, err
	}
	if groupID.Valid {
		v := groupID.Int64
		t.GroupID = &v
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

func (r *seedanceTaskRepository) CreateSeedanceTask(ctx context.Context, t *service.SeedanceTask) error {
	if t == nil {
		return errors.New("seedance task is nil")
	}
	var groupID any
	if t.GroupID != nil {
		groupID = *t.GroupID
	}
	return r.db.QueryRowContext(ctx, `
		INSERT INTO seedance_tasks (task_key, hold_id, user_id, api_key_id, group_id, account_id, model, upstream_model,
			original_model, request_resolution, request_duration, has_video_input, hold_amount, status, next_poll_at,
			created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $16)
		ON CONFLICT (hold_id) DO UPDATE SET updated_at = seedance_tasks.updated_at
		RETURNING id
	`, t.TaskKey, t.HoldID, t.UserID, t.APIKeyID, groupID, t.AccountID, t.Model, t.UpstreamModel, t.OriginalModel,
		t.RequestResolution, t.RequestDuration, t.HasVideoInput, t.HoldAmount, t.Status, t.NextPollAt, t.CreatedAt,
	).Scan(&t.ID)
}

func (r *seedanceTaskRepository) GetSeedanceTaskByKey(ctx context.Context, taskKey string) (*service.SeedanceTask, error) {
	t, err := scanSeedanceTask(r.db.QueryRowContext(ctx, `SELECT `+seedanceTaskColumns+` FROM seedance_tasks WHERE task_key = $1`, strings.TrimSpace(taskKey)))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return t, err
}

// ClaimDueSeedanceTasks leases due pending rows. SKIP LOCKED plus the lease on
// next_poll_at keeps two instances (blue-green) from polling the same task.
func (r *seedanceTaskRepository) ClaimDueSeedanceTasks(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]*service.SeedanceTask, error) {
	if limit <= 0 {
		return nil, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		UPDATE seedance_tasks t
		SET next_poll_at = $2, attempts = t.attempts + 1, updated_at = NOW()
		FROM (
			SELECT id FROM seedance_tasks
			WHERE status = 'pending' AND next_poll_at <= $1
			ORDER BY next_poll_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		) due
		WHERE t.id = due.id
		RETURNING t.id, t.task_key, t.hold_id, t.user_id, t.api_key_id, t.group_id, t.account_id, t.model,
			t.upstream_model, t.original_model, t.request_resolution, t.request_duration, t.has_video_input,
			t.hold_amount, t.status, t.attempts, t.not_found_count, t.next_poll_at, t.last_error, t.actual_cost,
			t.created_at, t.updated_at, t.settled_at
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

func (r *seedanceTaskRepository) UpdateSeedanceTaskPoll(ctx context.Context, id int64, nextPollAt time.Time, notFoundCount int, lastError string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE seedance_tasks
		SET next_poll_at = $2, not_found_count = $3, last_error = $4, updated_at = NOW()
		WHERE id = $1 AND status = 'pending'
	`, id, nextPollAt, notFoundCount, lastError)
	return err
}

func seedanceHoldFingerprint(op string, amount float64) string {
	return "seedance:" + op + ":" + strconv.FormatFloat(amount, 'f', 8, 64)
}

func (r *seedanceTaskRepository) ReserveSeedanceHold(ctx context.Context, cmd *service.SeedanceHoldCommand) (err error) {
	if cmd == nil || strings.TrimSpace(cmd.HoldID) == "" || cmd.Amount <= 0 {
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
	if err := tx.Commit(); err != nil {
		return err
	}
	tx = nil
	return nil
}

func (r *seedanceTaskRepository) FinalizeSeedanceHold(ctx context.Context, cmd *service.SeedanceFinalizeCommand) (_ bool, err error) {
	if cmd == nil || strings.TrimSpace(cmd.HoldID) == "" {
		return false, errors.New("invalid seedance finalize command")
	}
	if cmd.Op != service.SeedanceHoldOpRelease && cmd.Op != service.SeedanceHoldOpCapture {
		return false, fmt.Errorf("invalid seedance finalize op %q", cmd.Op)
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
	claims := &usageBillingRepository{db: r.db}
	// One finalize key for both release and capture: whichever runs first wins,
	// a different op/amount later gets a fingerprint conflict (already final).
	applied, err := claims.claimUsageBillingRequest(ctx, tx, service.SeedanceFinalizeRequestID(cmd.HoldID), cmd.APIKeyID, seedanceHoldFingerprint(cmd.Op, cmd.Amount))
	if errors.Is(err, service.ErrUsageBillingRequestConflict) {
		applied, err = false, nil
		// The failed INSERT aborted nothing (ON CONFLICT DO NOTHING), keep using tx.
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
			balanceDelta := cmd.Amount
			if cmd.Op == service.SeedanceHoldOpCapture {
				balanceDelta = 0
			}
			res, err := tx.ExecContext(ctx, `
				UPDATE users
				SET balance = balance + $1,
					frozen_balance = COALESCE(frozen_balance, 0) - $2,
					updated_at = NOW()
				WHERE id = $3 AND deleted_at IS NULL AND COALESCE(frozen_balance, 0) >= $2
			`, balanceDelta, cmd.Amount, cmd.UserID)
			if err != nil {
				return false, err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return false, errors.New("seedance frozen balance is insufficient")
			}
		}
	}
	if cmd.TaskID > 0 && cmd.TaskStatus != "" {
		var actual any
		if cmd.ActualCost != nil {
			actual = *cmd.ActualCost
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE seedance_tasks
			SET status = $2, actual_cost = COALESCE($3, actual_cost), last_error = $4, settled_at = NOW(), updated_at = NOW()
			WHERE id = $1 AND status = 'pending'
		`, cmd.TaskID, cmd.TaskStatus, actual, cmd.LastError); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	tx = nil
	return applied, nil
}
