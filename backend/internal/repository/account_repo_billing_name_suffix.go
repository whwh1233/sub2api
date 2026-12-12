package repository

import (
	"context"
	"database/sql"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// SumAccountProfitSince returns user-billed revenue minus account cost for one
// account since the given instant. Cost uses the per-row snapshot
// (account_stats_cost or total_cost times account_rate_multiplier), the same
// formula as the admin dashboard account_cost columns.
func (r *accountRepository) SumAccountProfitSince(ctx context.Context, accountID int64, since time.Time) (float64, error) {
	var profit sql.NullFloat64
	rows, err := r.sql.QueryContext(ctx, `
		SELECT COALESCE(SUM(
			actual_cost - COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)
		), 0)::float8
		FROM usage_logs
		WHERE account_id = $1 AND created_at >= $2
	`, accountID, since)
	if err != nil {
		return 0, err
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		if err := rows.Scan(&profit); err != nil {
			return 0, err
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return profit.Float64, nil
}

// UpdateAccountNameIfMatch renames an account only while its stored name still
// equals expected, so an admin edit made between read and write is never
// overwritten. It reports whether the row changed.
func (r *accountRepository) UpdateAccountNameIfMatch(ctx context.Context, accountID int64, expected, name string) (bool, error) {
	result, err := r.sql.ExecContext(ctx, `
		UPDATE accounts
		SET name = $3, updated_at = NOW()
		WHERE id = $1 AND name = $2 AND deleted_at IS NULL
	`, accountID, expected, name)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	if err := enqueueSchedulerOutbox(ctx, r.sql, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil); err != nil {
		logger.LegacyPrintf("repository.account", "[SchedulerOutbox] enqueue name suffix change failed: account=%d err=%v", accountID, err)
	}
	return true, nil
}
