package repository

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func newSeedanceRepoMock(t *testing.T) (*seedanceTaskRepository, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return &seedanceTaskRepository{db: db}, mock
}

var (
	seedanceClaimInsert  = regexp.QuoteMeta("INSERT INTO usage_billing_dedup")
	seedanceClaimArchive = regexp.QuoteMeta("FROM usage_billing_dedup_archive")
)

func TestSeedanceReserveHoldMovesBalanceToFrozen(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	mock.ExpectQuery(seedanceClaimInsert).
		WithArgs("seedance_hold:h1", int64(11), "seedance:hold:2.50000000").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("frozen_balance = COALESCE(frozen_balance, 0) + $1")).
		WithArgs(2.5, int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(7.5))
	mock.ExpectCommit()

	require.NoError(t, repo.ReserveSeedanceHold(context.Background(), &service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5}))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceReserveHoldInsufficientBalanceRollsBack(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	mock.ExpectQuery(seedanceClaimInsert).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("frozen_balance = COALESCE(frozen_balance, 0) + $1")).
		WillReturnRows(sqlmock.NewRows([]string{"balance"}))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT 1")).WillReturnRows(sqlmock.NewRows([]string{"x"}).AddRow(1))
	mock.ExpectRollback()

	err := repo.ReserveSeedanceHold(context.Background(), &service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5})
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceFinalizeReleaseRefundsAndMarksTask(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	actual := 1.25
	mock.ExpectBegin()
	mock.ExpectQuery(seedanceClaimInsert).
		WithArgs("seedance_finalize:h1", int64(11), "seedance:release:2.50000000").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("FROM usage_billing_dedup\n")).
		WithArgs("seedance_hold:h1", int64(11)).
		WillReturnRows(sqlmock.NewRows([]string{"x"}).AddRow(1))
	mock.ExpectExec(regexp.QuoteMeta("SET balance = balance + $1")).
		WithArgs(2.5, 2.5, int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("UPDATE seedance_tasks")).
		WithArgs(int64(3), service.SeedanceTaskStatusSettled, actual, "").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	applied, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5},
		Op:                  service.SeedanceHoldOpRelease, TaskID: 3, TaskStatus: service.SeedanceTaskStatusSettled, ActualCost: &actual,
	})
	require.NoError(t, err)
	require.True(t, applied)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceFinalizeCaptureKeepsChargeWithoutRefund(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	mock.ExpectQuery(seedanceClaimInsert).
		WithArgs("seedance_finalize:h1", int64(11), "seedance:capture:2.50000000").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("FROM usage_billing_dedup\n")).WillReturnRows(sqlmock.NewRows([]string{"x"}).AddRow(1))
	mock.ExpectExec(regexp.QuoteMeta("SET balance = balance + $1")).
		WithArgs(float64(0), 2.5, int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	applied, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5},
		Op:                  service.SeedanceHoldOpCapture,
	})
	require.NoError(t, err)
	require.True(t, applied)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceFinalizeAlreadyFinalizedOnlyMarksTask(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	// Claim exists with a different op (e.g. released earlier) → conflict, no money moves.
	mock.ExpectQuery(seedanceClaimInsert).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT request_fingerprint")).
		WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}).AddRow("seedance:release:2.50000000"))
	mock.ExpectExec(regexp.QuoteMeta("UPDATE seedance_tasks")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()

	applied, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5},
		Op:                  service.SeedanceHoldOpCapture, TaskID: 3, TaskStatus: service.SeedanceTaskStatusSettled,
	})
	require.NoError(t, err)
	require.False(t, applied)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceFinalizeSkipsHoldThatWasNeverReserved(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	mock.ExpectQuery(seedanceClaimInsert).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("FROM usage_billing_dedup\n")).WillReturnRows(sqlmock.NewRows([]string{"x"}))
	mock.ExpectQuery(regexp.QuoteMeta("FROM usage_billing_dedup_archive")).WillReturnRows(sqlmock.NewRows([]string{"x"}))
	mock.ExpectCommit()

	applied, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5},
		Op:                  service.SeedanceHoldOpRelease,
	})
	require.NoError(t, err)
	require.False(t, applied, "no phantom refund without a reserved hold")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceClaimDueTasksLeasesRows(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	cols := []string{"id", "task_key", "hold_id", "user_id", "api_key_id", "group_id", "account_id", "model", "upstream_model",
		"original_model", "request_resolution", "request_duration", "has_video_input", "hold_amount", "status", "attempts",
		"not_found_count", "next_poll_at", "last_error", "actual_cost", "created_at", "updated_at", "settled_at"}
	now := mustSeedanceTime()
	mock.ExpectQuery(regexp.QuoteMeta("FOR UPDATE SKIP LOCKED")).
		WithArgs(now, now.Add(seedanceTestLease), 20).
		WillReturnRows(sqlmock.NewRows(cols).AddRow(1, "seedance:t", "h1", 7, 11, 59, 574, "m", "u", "m", "720p", 4, false, 2.5,
			"pending", 1, 0, now, "", nil, now, now, nil))
	tasks, err := repo.ClaimDueSeedanceTasks(context.Background(), now, 20, seedanceTestLease)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.Equal(t, "seedance:t", tasks[0].TaskKey)
	require.Equal(t, int64(59), *tasks[0].GroupID)
	require.Nil(t, tasks[0].ActualCost)
	require.NoError(t, mock.ExpectationsWereMet())
}

const seedanceTestLease = 2 * time.Minute

func mustSeedanceTime() time.Time {
	return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
}
