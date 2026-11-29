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

func seedanceTestTime() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }

func seedanceReservingTask() *service.SeedanceTask {
	gid := int64(59)
	now := seedanceTestTime()
	return &service.SeedanceTask{TaskKey: "reserving:h1", HoldID: "h1", UserID: 7, APIKeyID: 11, GroupID: &gid,
		Model: "seedance-2.5-720p", HoldAmount: 2.5, HoldBillingModel: "seedance-2.5-720p", HoldTokens: 84000,
		Status: service.SeedanceTaskStatusReserving, NextPollAt: now.Add(10 * time.Minute), CreatedAt: now}
}

func TestSeedanceReserveHoldFreezesAndInsertsReservingRowAtomically(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	mock.ExpectQuery(seedanceClaimInsert).
		WithArgs("seedance_hold:h1", int64(11), "seedance:hold:2.50000000").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("frozen_balance = COALESCE(frozen_balance, 0) + $1")).
		WithArgs(2.5, int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(7.5))
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO seedance_tasks")).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(42))
	mock.ExpectCommit()

	task := seedanceReservingTask()
	require.NoError(t, repo.ReserveSeedanceHold(context.Background(), &service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5}, task))
	require.Equal(t, int64(42), task.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceReserveHoldRowInsertFailureRollsBackHold(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	mock.ExpectQuery(seedanceClaimInsert).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("frozen_balance = COALESCE(frozen_balance, 0) + $1")).
		WillReturnRows(sqlmock.NewRows([]string{"balance"}).AddRow(7.5))
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO seedance_tasks")).WillReturnError(context.DeadlineExceeded)
	mock.ExpectRollback()

	err := repo.ReserveSeedanceHold(context.Background(), &service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5}, seedanceReservingTask())
	require.Error(t, err, "no hold without its row")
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

	err := repo.ReserveSeedanceHold(context.Background(), &service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5}, seedanceReservingTask())
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceActivateFlipsReservingToPending(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	next := seedanceTestTime()
	mock.ExpectExec(regexp.QuoteMeta("WHERE hold_id = $1 AND status = 'reserving'")).
		WithArgs("h1", "seedance:t", int64(574), "doubao", "seedance-2.5-720p", next).
		WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.ActivateSeedanceTask(context.Background(), "h1", service.SeedanceTaskActivation{
		TaskKey: "seedance:t", AccountID: 574, UpstreamModel: "doubao", OriginalModel: "seedance-2.5-720p", NextPollAt: next}))

	mock.ExpectExec(regexp.QuoteMeta("WHERE hold_id = $1 AND status = 'reserving'")).WillReturnResult(sqlmock.NewResult(0, 0))
	require.Error(t, repo.ActivateSeedanceTask(context.Background(), "h1", service.SeedanceTaskActivation{TaskKey: "seedance:t"}))
	require.NoError(t, mock.ExpectationsWereMet())
}

var seedanceRowTransition = regexp.QuoteMeta("WHERE hold_id = $1 AND status = $2")

func TestSeedanceFinalizeTransitionsRowFirstThenRefunds(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	actual := 1.25
	mock.ExpectBegin()
	mock.ExpectExec(seedanceRowTransition).
		WithArgs("h1", service.SeedanceTaskStatusPending, service.SeedanceTaskStatusSettled, actual, "").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(seedanceClaimInsert).
		WithArgs("seedance_finalize:h1", int64(11), "seedance:release:2.50000000").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("FROM usage_billing_dedup\n")).
		WithArgs("seedance_hold:h1", int64(11)).
		WillReturnRows(sqlmock.NewRows([]string{"x"}).AddRow(1))
	mock.ExpectExec(regexp.QuoteMeta("SET balance = balance + $1")).
		WithArgs(2.5, int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	applied, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5},
		ExpectedStatus:      service.SeedanceTaskStatusPending, TaskStatus: service.SeedanceTaskStatusSettled, ActualCost: &actual,
	})
	require.NoError(t, err)
	require.True(t, applied)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceFinalizeStateChangedRollsBackWithoutRefund(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	// The reserving row was activated meanwhile: the conditional transition matches nothing.
	mock.ExpectExec(seedanceRowTransition).
		WithArgs("h1", service.SeedanceTaskStatusReserving, service.SeedanceTaskStatusReleased, nil, "reservation never activated").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()

	applied, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5},
		ExpectedStatus:      service.SeedanceTaskStatusReserving, TaskStatus: service.SeedanceTaskStatusReleased, LastError: "reservation never activated",
	})
	require.ErrorIs(t, err, service.ErrSeedanceTaskStateChanged)
	require.False(t, applied)
	require.NoError(t, mock.ExpectationsWereMet(), "no claim, no balance update")
}

func TestSeedanceFinalizeAlreadyFinalizedOnlyMarksRow(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	mock.ExpectExec(seedanceRowTransition).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(seedanceClaimInsert).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT request_fingerprint")).
		WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}).AddRow("seedance:release:9.00000000"))
	mock.ExpectCommit()

	applied, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5},
		ExpectedStatus:      service.SeedanceTaskStatusStuck, TaskStatus: service.SeedanceTaskStatusReleased,
	})
	require.NoError(t, err)
	require.False(t, applied, "no second refund")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceFinalizeSkipsHoldThatWasNeverReserved(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectBegin()
	mock.ExpectExec(seedanceRowTransition).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(seedanceClaimInsert).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectQuery(seedanceClaimArchive).WillReturnRows(sqlmock.NewRows([]string{"request_fingerprint"}))
	mock.ExpectQuery(regexp.QuoteMeta("FROM usage_billing_dedup\n")).WillReturnRows(sqlmock.NewRows([]string{"x"}))
	mock.ExpectQuery(regexp.QuoteMeta("FROM usage_billing_dedup_archive")).WillReturnRows(sqlmock.NewRows([]string{"x"}))
	mock.ExpectCommit()

	applied, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", UserID: 7, APIKeyID: 11, Amount: 2.5},
		ExpectedStatus:      service.SeedanceTaskStatusReserving, TaskStatus: service.SeedanceTaskStatusReleased,
	})
	require.NoError(t, err)
	require.False(t, applied, "no phantom refund without a reserved hold")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceFinalizeRejectsCommandWithoutExpectedStatus(t *testing.T) {
	repo, _ := newSeedanceRepoMock(t)
	_, err := repo.FinalizeSeedanceHold(context.Background(), &service.SeedanceFinalizeCommand{
		SeedanceHoldCommand: service.SeedanceHoldCommand{HoldID: "h1", Amount: 1}, TaskStatus: service.SeedanceTaskStatusReleased,
	})
	require.Error(t, err)
}

func TestSeedanceListByStatusAndGetByID(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	mock.ExpectQuery(regexp.QuoteMeta("FROM seedance_tasks WHERE status = $1 ORDER BY id LIMIT $2")).
		WithArgs("stuck", 50).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	tasks, err := repo.ListSeedanceTasksByStatus(context.Background(), "stuck", 50)
	require.NoError(t, err)
	require.Empty(t, tasks)
	mock.ExpectQuery(regexp.QuoteMeta("FROM seedance_tasks WHERE id = $1")).WithArgs(int64(9)).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	task, err := repo.GetSeedanceTaskByID(context.Background(), 9)
	require.NoError(t, err)
	require.Nil(t, task)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceClaimDueTasksLeasesReservingAndPending(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	cols := []string{"id", "task_key", "hold_id", "user_id", "api_key_id", "group_id", "account_id", "model", "upstream_model",
		"original_model", "request_resolution", "request_duration", "has_video_input", "hold_amount", "hold_billing_model",
		"hold_tokens", "status", "attempts", "not_found_count", "price_fail_count", "success_observed", "success_tokens",
		"success_resolution", "success_observed_at", "next_poll_at", "last_error", "actual_cost", "created_at", "updated_at", "settled_at"}
	now := seedanceTestTime()
	lease := 5 * time.Minute
	mock.ExpectQuery(regexp.QuoteMeta("WHERE status IN ('reserving', 'pending') AND next_poll_at <= $1")).
		WithArgs(now, now.Add(lease), 5).
		WillReturnRows(sqlmock.NewRows(cols).AddRow(1, "seedance:t", "h1", 7, 11, 59, 574, "m", "u", "m", "720p", 4, false, 2.5,
			"m", 84000, "pending", 1, 0, 0, true, 83505, "720p", now, now, "", nil, now, now, nil))
	tasks, err := repo.ClaimDueSeedanceTasks(context.Background(), now, 5, lease)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	require.True(t, tasks[0].SuccessObserved)
	require.Equal(t, 83505, tasks[0].SuccessTokens)
	require.NotNil(t, tasks[0].SuccessObservedAt)
	require.Equal(t, int64(59), *tasks[0].GroupID)
	require.Nil(t, tasks[0].ActualCost)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSeedanceMarkSuccessObservedAndStuck(t *testing.T) {
	repo, mock := newSeedanceRepoMock(t)
	now := seedanceTestTime()
	mock.ExpectExec(regexp.QuoteMeta("WHERE id = $1 AND NOT success_observed")).
		WithArgs(int64(1), 83505, "720p", now).WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.MarkSeedanceSuccessObserved(context.Background(), 1, 83505, "720p", now))
	mock.ExpectExec(regexp.QuoteMeta("SET status = 'stuck'")).WithArgs(int64(1), "boom").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.MarkSeedanceTaskStuck(context.Background(), 1, "boom"))
	require.NoError(t, mock.ExpectationsWereMet())
}
