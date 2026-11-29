package service

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeSeedanceRepo models the DB semantics that matter: hold + reserving row
// are atomic, finalize is exactly-once per hold, and charges dedup by request
// id (first fingerprint wins, a different one conflicts).
type fakeSeedanceRepo struct {
	mu         sync.Mutex
	tasks      map[int64]*SeedanceTask
	nextID     int64
	frozen     float64
	reserveErr error
	finalized  []SeedanceFinalizeCommand
	finalKeys  map[string]bool
	finalErr   error
	stuck      map[int64]string
}

func newFakeSeedanceRepo() *fakeSeedanceRepo {
	return &fakeSeedanceRepo{tasks: map[int64]*SeedanceTask{}, finalKeys: map[string]bool{}, stuck: map[int64]string{}}
}

func (r *fakeSeedanceRepo) ReserveSeedanceHold(_ context.Context, cmd *SeedanceHoldCommand, t *SeedanceTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reserveErr != nil {
		return r.reserveErr
	}
	r.nextID++
	t.ID = r.nextID
	cp := *t
	r.tasks[t.ID] = &cp
	r.frozen += cmd.Amount
	return nil
}

func (r *fakeSeedanceRepo) ActivateSeedanceTask(_ context.Context, holdID string, a SeedanceTaskActivation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.tasks {
		if t.HoldID == holdID && t.Status == SeedanceTaskStatusReserving {
			t.TaskKey, t.AccountID, t.UpstreamModel, t.OriginalModel, t.Status, t.NextPollAt = a.TaskKey, a.AccountID, a.UpstreamModel, a.OriginalModel, SeedanceTaskStatusPending, a.NextPollAt
			return nil
		}
	}
	return errors.New("not reserving")
}

func (r *fakeSeedanceRepo) GetSeedanceTaskByKey(_ context.Context, key string) (*SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.tasks {
		if t.TaskKey == key {
			cp := *t
			return &cp, nil
		}
	}
	return nil, nil
}

func (r *fakeSeedanceRepo) ClaimDueSeedanceTasks(_ context.Context, now time.Time, limit int, lease time.Duration) ([]*SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*SeedanceTask
	for id := int64(1); id <= r.nextID; id++ {
		t := r.tasks[id]
		if t == nil || (t.Status != SeedanceTaskStatusPending && t.Status != SeedanceTaskStatusReserving) || t.NextPollAt.After(now) || len(out) >= limit {
			continue
		}
		t.Attempts++
		t.NextPollAt = now.Add(lease)
		cp := *t
		out = append(out, &cp)
	}
	return out, nil
}

func (r *fakeSeedanceRepo) UpdateSeedanceTaskPoll(_ context.Context, id int64, u SeedancePollUpdate) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t := r.tasks[id]; t != nil {
		t.NextPollAt, t.NotFoundCount, t.PriceFailCount, t.LastError = u.NextPollAt, u.NotFoundCount, u.PriceFailCount, u.LastError
	}
	return nil
}

func (r *fakeSeedanceRepo) MarkSeedanceSuccessObserved(_ context.Context, id int64, tokens int, res string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t := r.tasks[id]; t != nil && !t.SuccessObserved {
		t.SuccessObserved, t.SuccessTokens, t.SuccessResolution, t.SuccessObservedAt = true, tokens, res, &at
	}
	return nil
}

func (r *fakeSeedanceRepo) MarkSeedanceTaskStuck(_ context.Context, id int64, lastError string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t := r.tasks[id]; t != nil {
		t.Status, t.LastError = SeedanceTaskStatusStuck, lastError
	}
	r.stuck[id] = lastError
	return nil
}

// FinalizeSeedanceHold mirrors the SQL: the conditional row transition runs
// first; a mismatch moves no money.
func (r *fakeSeedanceRepo) FinalizeSeedanceHold(_ context.Context, cmd *SeedanceFinalizeCommand) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finalErr != nil {
		return false, r.finalErr
	}
	var row *SeedanceTask
	for _, t := range r.tasks {
		if t.HoldID == cmd.HoldID && t.Status == cmd.ExpectedStatus {
			row = t
		}
	}
	if row == nil {
		return false, ErrSeedanceTaskStateChanged
	}
	row.Status, row.ActualCost = cmd.TaskStatus, cmd.ActualCost
	applied := !r.finalKeys[cmd.HoldID]
	r.finalKeys[cmd.HoldID] = true
	if applied {
		r.finalized = append(r.finalized, *cmd)
		r.frozen -= cmd.Amount
	}
	return applied, nil
}

func (r *fakeSeedanceRepo) GetSeedanceTaskByID(_ context.Context, id int64) (*SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t := r.tasks[id]; t != nil {
		cp := *t
		return &cp, nil
	}
	return nil, nil
}

func (r *fakeSeedanceRepo) ListSeedanceTasksByStatus(_ context.Context, status string, limit int) ([]*SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*SeedanceTask
	for id := int64(1); id <= r.nextID && len(out) < limit; id++ {
		if t := r.tasks[id]; t != nil && t.Status == status {
			cp := *t
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *fakeSeedanceRepo) task(id int64) SeedanceTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	return *r.tasks[id]
}

// fakeUsageDedup emulates usage_billing_dedup: one charge per request id.
type fakeUsageDedup struct {
	mu      sync.Mutex
	charged map[string]string // request id -> fingerprint
	charges []float64
	err     error
}

func (d *fakeUsageDedup) record(_ context.Context, in *OpenAIRecordUsageInput) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	amount := float64(in.Result.Usage.OutputTokens) * 53.35e-6
	fp := in.Result.BillingModel
	if in.Result.FixedActualCost != nil {
		amount = *in.Result.FixedActualCost
		fp = "fixed"
	}
	if prev, ok := d.charged[in.Result.RequestID]; ok {
		if prev != fp {
			return ErrUsageBillingRequestConflict
		}
		return nil
	}
	d.charged[in.Result.RequestID] = fp
	d.charges = append(d.charges, amount)
	return nil
}

type seedanceTestEnv struct {
	svc        *SeedanceBillingService
	repo       *fakeSeedanceRepo
	usage      *fakeUsageDedup
	statuses   []*SeedanceStatusInfo
	codes      []int
	now        time.Time
	apiKey     *APIKey
	keyErr     error
	multiplier float64
}

func newSeedanceTestEnv() *seedanceTestEnv {
	env := &seedanceTestEnv{repo: newFakeSeedanceRepo(), usage: &fakeUsageDedup{charged: map[string]string{}}, now: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC), multiplier: 1}
	gid := int64(59)
	env.apiKey = &APIKey{ID: 11, UserID: 7, User: &User{ID: 7}, GroupID: &gid, Group: &Group{ID: gid}}
	env.svc = &SeedanceBillingService{
		repo: env.repo,
		now:  func() time.Time { return env.now },
		loadAPIKey: func(context.Context, int64) (*APIKey, error) {
			if env.keyErr != nil {
				return nil, env.keyErr
			}
			return env.apiKey, nil
		},
		loadAccount: func(_ context.Context, id int64) (*Account, error) { return &Account{ID: id}, nil },
		queryStatus: func(context.Context, *Account, string) (*SeedanceStatusInfo, int, error) {
			code := http.StatusOK
			if len(env.codes) > 0 {
				code, env.codes = env.codes[0], env.codes[1:]
			}
			if code != http.StatusOK {
				return nil, code, errors.New("upstream error")
			}
			info := env.statuses[0]
			if len(env.statuses) > 1 {
				env.statuses = env.statuses[1:]
			}
			return info, code, nil
		},
		recordUsage: func(ctx context.Context, in *OpenAIRecordUsageInput) error { return env.usage.record(ctx, in) },
		// Only the -1080p sibling and the raw 720p name are priced (per token).
		priceTokens: func(_ context.Context, _ *APIKey, model string, tokens int) (float64, float64, error) {
			var p float64
			switch model {
			case "seedance-2.5-1080p":
				p = 53.35e-6
			case "seedance-2.5-720p":
				p = 43.44e-6
			case "free", "zero-1080p", "free-1080p":
				p = 0
			case "zero":
				p = 40e-6
			default:
				return 0, 0, ErrSeedanceHoldUnpriced
			}
			base := float64(tokens) * p
			return base, base * env.multiplier, nil
		},
	}
	return env
}

func (env *seedanceTestEnv) reserve(t *testing.T, info GrokMediaRequestInfo) *SeedanceHold {
	t.Helper()
	hold, err := env.svc.ReserveCreateHold(context.Background(), env.apiKey, info)
	require.NoError(t, err)
	require.NotNil(t, hold)
	return hold
}

func (env *seedanceTestEnv) createTask(t *testing.T) *SeedanceHold {
	t.Helper()
	hold := env.reserve(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p", DurationSeconds: 4, DurationSet: true})
	require.NoError(t, env.svc.RegisterTask(context.Background(), hold, "seedance:task1", &Account{ID: 574}, "doubao", "seedance-2.5-720p"))
	return hold
}

func (env *seedanceTestEnv) advance(d time.Duration) { env.now = env.now.Add(d) }

func TestSeedanceReserveCreateHoldEstimateAndReservingRow(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.reserve(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p", DurationSeconds: 4, DurationSet: true})
	require.Equal(t, "seedance-2.5-720p", hold.BillingModel)
	require.InDelta(t, 4*21000*43.44e-6*1.1, hold.Amount, 1e-6)
	row := env.repo.task(1)
	require.Equal(t, SeedanceTaskStatusReserving, row.Status, "row inserted with the hold")
	require.Equal(t, "reserving:"+hold.ID, row.TaskKey)
	require.Equal(t, env.now.Add(30*time.Minute), row.NextPollAt, "released only well beyond the forward timeout")

	hold = env.reserve(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p"})
	require.Equal(t, "seedance-2.5-1080p", hold.BillingModel, "missing resolution estimated as 1080p")
	require.InDelta(t, 5*49000*53.35e-6*1.1, hold.Amount, 1e-6)

	_, err := env.svc.ReserveCreateHold(context.Background(), env.apiKey, GrokMediaRequestInfo{Model: "unknown"})
	require.ErrorIs(t, err, ErrSeedanceHoldUnpriced)

	env.repo.reserveErr = ErrInsufficientBalance
	_, err = env.svc.ReserveCreateHold(context.Background(), env.apiKey, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	require.ErrorIs(t, err, ErrInsufficientBalance)
}

func TestSeedanceZeroCostEstimateSkipsHold(t *testing.T) {
	env := newSeedanceTestEnv()
	hold, err := env.svc.ReserveCreateHold(context.Background(), env.apiKey, GrokMediaRequestInfo{Model: "free", Resolution: "720p"})
	require.NoError(t, err, "a valid zero price is priced, not rejected")
	require.Nil(t, hold, "no hold: legacy billing applies")
	require.Empty(t, env.repo.tasks)
}

func TestSeedanceCrashedReservationIsReleasedByPoller(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.reserve(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	// Process dies during forwarding: no RegisterTask, no ReleaseUncommittedHold.
	env.advance(20 * time.Minute)
	env.svc.PollOnce(context.Background())
	require.Empty(t, env.repo.finalized, "not before the reserving cutoff")

	env.advance(11 * time.Minute)
	env.svc.PollOnce(context.Background())
	require.Len(t, env.repo.finalized, 1)
	require.Equal(t, hold.Amount, env.repo.finalized[0].Amount)
	require.Equal(t, SeedanceTaskStatusReleased, env.repo.task(1).Status)
	require.Zero(t, env.repo.frozen)
	require.Empty(t, env.usage.charges)
}

func TestSeedanceFailedUncommittedReleaseIsRetriedByPoller(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.reserve(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	env.repo.finalErr = errors.New("db down")
	env.svc.ReleaseUncommittedHold(context.Background(), hold)
	require.Equal(t, SeedanceTaskStatusReserving, env.repo.task(1).Status)
	env.repo.finalErr = nil
	env.advance(31 * time.Minute)
	env.svc.PollOnce(context.Background())
	require.Equal(t, SeedanceTaskStatusReleased, env.repo.task(1).Status)
	require.Zero(t, env.repo.frozen)
}

func TestSeedancePollerSettlesSuccessAtActualResolution(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.createTask(t)
	env.statuses = []*SeedanceStatusInfo{{Status: "succeeded", Resolution: "1080p", TotalTokens: 731025}}

	env.svc.PollOnce(context.Background())
	require.Empty(t, env.usage.charges, "not due before the initial delay")

	env.advance(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Len(t, env.usage.charges, 1)
	require.InDelta(t, 731025*53.35e-6, env.usage.charges[0], 1e-9, "1080p output priced as 1080p despite the 720p name")
	require.Len(t, env.repo.finalized, 1)
	require.Equal(t, hold.Amount, env.repo.finalized[0].Amount, "hold refunded after billing actual")
	row := env.repo.task(1)
	require.Equal(t, SeedanceTaskStatusSettled, row.Status)
	require.True(t, row.SuccessObserved)
	require.Equal(t, "1080p", row.SuccessResolution)

	require.True(t, env.svc.ObserveStatus(context.Background(), "seedance:task1", 7, 11, &SeedanceStatusInfo{Status: "succeeded", TotalTokens: 731025}))
	time.Sleep(20 * time.Millisecond)
	require.Len(t, env.usage.charges, 1, "late client poll does not bill again")
}

func TestSeedanceCaptureRacingSettleChargesExactlyOnce(t *testing.T) {
	env := newSeedanceTestEnv()
	env.createTask(t)
	task := env.repo.task(1)
	task.SuccessObserved, task.SuccessTokens, task.SuccessResolution = true, 731025, "1080p"
	info := &SeedanceStatusInfo{Status: "succeeded", Resolution: "1080p", TotalTokens: 731025}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); a := task; _ = env.svc.settle(context.Background(), &a, info, true) }()
		go func() { defer wg.Done(); a := task; _ = env.svc.capture(context.Background(), &a, "race") }()
	}
	wg.Wait()
	require.Len(t, env.usage.charges, 1, "settle and capture share one request id: exactly one charge")
	require.Len(t, env.repo.finalized, 1, "hold refunded exactly once")
	require.Zero(t, env.repo.frozen)
}

func TestSeedanceSettleConflictAfterCrashCountsAsBilled(t *testing.T) {
	env := newSeedanceTestEnv()
	env.createTask(t)
	// A pre-crash attempt billed the task with different inputs.
	env.usage.charged[StableGrokVideoBillingRequestID("seedance:task1")] = "other-fingerprint"
	env.usage.charges = []float64{1.23}
	env.statuses = []*SeedanceStatusInfo{{Status: "succeeded", Resolution: "720p", TotalTokens: 83505}}
	env.advance(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Equal(t, SeedanceTaskStatusSettled, env.repo.task(1).Status, "conflict treated as already billed")
	require.Len(t, env.repo.finalized, 1)
	require.Equal(t, []float64{1.23}, env.usage.charges, "no second charge")
}

func TestSeedanceSettleRecordsFixedPricingTime(t *testing.T) {
	env := newSeedanceTestEnv()
	env.createTask(t)
	created := env.repo.task(1).CreatedAt
	var pricingAt time.Time
	env.svc.recordUsage = func(_ context.Context, in *OpenAIRecordUsageInput) error { pricingAt = in.PricingAt; return nil }
	env.statuses = []*SeedanceStatusInfo{{Status: "succeeded", Resolution: "720p", TotalTokens: 83505}}
	env.advance(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Equal(t, created, pricingAt, "settle retries price at the task's creation time")
}

func TestSeedanceTransientPricingErrorDoesNotCapture(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.createTask(t)
	price := env.svc.priceTokens
	env.svc.priceTokens = func(context.Context, *APIKey, string, int) (float64, float64, error) {
		return 0, 0, errors.New("resolver hiccup")
	}
	env.statuses = []*SeedanceStatusInfo{{Status: "succeeded", Resolution: "720p", TotalTokens: 83505}}
	for i := 0; i < 2; i++ {
		env.advance(3 * time.Minute)
		env.svc.PollOnce(context.Background())
	}
	require.Empty(t, env.usage.charges, "two pricing failures only defer")
	require.Equal(t, 2, env.repo.task(1).PriceFailCount)

	env.svc.priceTokens = price
	env.advance(3 * time.Minute)
	env.svc.PollOnce(context.Background())
	require.Len(t, env.usage.charges, 1)
	require.InDelta(t, 83505*53.35e-6, env.usage.charges[0], 1e-9, "recovered pricing bills the actual usage")

	env2 := newSeedanceTestEnv()
	hold = env2.createTask(t)
	env2.svc.priceTokens = func(context.Context, *APIKey, string, int) (float64, float64, error) {
		return 0, 0, ErrSeedanceHoldUnpriced
	}
	env2.statuses = []*SeedanceStatusInfo{{Status: "succeeded", Resolution: "720p", TotalTokens: 83505}}
	for i := 0; i < 3; i++ {
		env2.advance(3 * time.Minute)
		env2.svc.PollOnce(context.Background())
	}
	require.Equal(t, []float64{hold.Amount}, env2.usage.charges, "third failure captures the hold via a fixed charge")
	require.Equal(t, SeedanceTaskStatusSettled, env2.repo.task(1).Status)
}

func TestSeedanceSucceededWithoutTokensCapturesHold(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.createTask(t)
	env.statuses = []*SeedanceStatusInfo{{Status: "succeeded"}}
	env.advance(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Equal(t, []float64{hold.Amount}, env.usage.charges)
	require.Equal(t, SeedanceTaskStatusSettled, env.repo.task(1).Status)
}

func TestSeedanceSuccessObservedThenNotFoundOrExpiryCaptures(t *testing.T) {
	for _, scenario := range []string{"not_found", "expiry"} {
		t.Run(scenario, func(t *testing.T) {
			env := newSeedanceTestEnv()
			hold := env.createTask(t)
			// Success observed but settle fails (API key temporarily unavailable).
			env.keyErr = errors.New("api key soft-deleted")
			env.statuses = []*SeedanceStatusInfo{{Status: "succeeded", Resolution: "720p", TotalTokens: 83505}}
			env.advance(31 * time.Second)
			env.svc.PollOnce(context.Background())
			require.True(t, env.repo.task(1).SuccessObserved)
			require.Empty(t, env.usage.charges)
			env.keyErr = nil

			if scenario == "not_found" {
				env.codes = []int{http.StatusNotFound, http.StatusNotFound, http.StatusNotFound}
				for i := 0; i < 3; i++ {
					env.advance(3 * time.Minute)
					env.svc.PollOnce(context.Background())
				}
			} else {
				env.advance(49 * time.Hour)
				env.svc.PollOnce(context.Background())
			}
			require.Equal(t, []float64{hold.Amount}, env.usage.charges, "observed success is never released for free")
			require.Equal(t, SeedanceTaskStatusSettled, env.repo.task(1).Status)
		})
	}
}

func TestSeedanceReleasesFailedNotFoundAndExpiredWithoutSuccess(t *testing.T) {
	env := newSeedanceTestEnv()
	env.createTask(t)
	env.statuses = []*SeedanceStatusInfo{{Status: "running"}, {Status: "failed"}}
	env.advance(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Equal(t, env.now.Add(30*time.Second), env.repo.task(1).NextPollAt, "running backs off")
	env.advance(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Equal(t, SeedanceTaskStatusReleased, env.repo.task(1).Status)
	require.Empty(t, env.usage.charges)

	env = newSeedanceTestEnv()
	env.createTask(t)
	env.codes = []int{http.StatusNotFound, http.StatusNotFound, http.StatusNotFound}
	for i := 0; i < 3; i++ {
		env.advance(3 * time.Minute)
		env.svc.PollOnce(context.Background())
	}
	require.Equal(t, SeedanceTaskStatusReleased, env.repo.task(1).Status)

	env = newSeedanceTestEnv()
	env.createTask(t)
	env.advance(49 * time.Hour)
	env.svc.PollOnce(context.Background())
	require.Equal(t, SeedanceTaskStatusExpired, env.repo.task(1).Status)
}

func TestSeedanceExpiryWithFailingReleaseMarksStuck(t *testing.T) {
	env := newSeedanceTestEnv()
	env.createTask(t)
	env.repo.finalErr = errors.New("user deleted")
	env.advance(49 * time.Hour)
	env.svc.PollOnce(context.Background())
	require.Equal(t, SeedanceTaskStatusStuck, env.repo.task(1).Status, "not re-polled forever")
	require.Contains(t, env.repo.stuck[1], "user deleted")
}

func TestSeedancePollerRecoversPanicsAndNilUser(t *testing.T) {
	env := newSeedanceTestEnv()
	env.createTask(t)
	env.svc.queryStatus = func(context.Context, *Account, string) (*SeedanceStatusInfo, int, error) { panic("boom") }
	env.advance(31 * time.Second)
	require.NotPanics(t, func() { env.svc.PollOnce(context.Background()) })

	env = newSeedanceTestEnv()
	env.createTask(t)
	env.apiKey.User = nil
	env.statuses = []*SeedanceStatusInfo{{Status: "succeeded", Resolution: "720p", TotalTokens: 83505}}
	env.advance(31 * time.Second)
	require.NotPanics(t, func() { env.svc.PollOnce(context.Background()) })
	require.Empty(t, env.usage.charges)
	require.Equal(t, SeedanceTaskStatusPending, env.repo.task(1).Status, "deferred, not crashed")
}

func TestSeedanceObserveStatusOwnershipLookupErrorAndSingleflight(t *testing.T) {
	env := newSeedanceTestEnv()
	require.False(t, env.svc.ObserveStatus(context.Background(), "seedance:none", 7, 11, &SeedanceStatusInfo{Status: "succeeded"}), "no row → legacy billing")
	env.createTask(t)
	require.False(t, env.svc.ObserveStatus(context.Background(), "seedance:task1", 8, 11, nil), "other user's poll does not match")

	var calls int
	var mu sync.Mutex
	gate := make(chan struct{})
	env.svc.recordUsage = func(ctx context.Context, in *OpenAIRecordUsageInput) error {
		mu.Lock()
		calls++
		mu.Unlock()
		<-gate
		return env.usage.record(ctx, in)
	}
	for i := 0; i < 10; i++ {
		require.True(t, env.svc.ObserveStatus(context.Background(), "seedance:task1", 7, 11, &SeedanceStatusInfo{Status: "succeeded", Resolution: "720p", TotalTokens: 83505}))
	}
	time.Sleep(30 * time.Millisecond)
	close(gate)
	time.Sleep(30 * time.Millisecond)
	mu.Lock()
	require.Equal(t, 1, calls, "concurrent client polls collapse into one settle")
	mu.Unlock()

	var nilSvc *SeedanceBillingService
	require.False(t, nilSvc.ObserveStatus(context.Background(), "seedance:task1", 7, 11, nil))
	require.False(t, nilSvc.AppliesTo(env.apiKey, nil))
}

type erroringSeedanceRepo struct{ *fakeSeedanceRepo }

func (erroringSeedanceRepo) GetSeedanceTaskByKey(context.Context, string) (*SeedanceTask, error) {
	return nil, errors.New("db timeout")
}

func TestSeedanceObserveStatusLookupErrorSkipsLegacyBilling(t *testing.T) {
	env := newSeedanceTestEnv()
	env.svc.repo = erroringSeedanceRepo{env.repo}
	require.True(t, env.svc.ObserveStatus(context.Background(), "seedance:x", 7, 11, &SeedanceStatusInfo{Status: "succeeded"}),
		"lookup error must not fall back to legacy per-poll billing")
}

func TestSeedanceAppliesToBalanceModeOnly(t *testing.T) {
	env := newSeedanceTestEnv()
	require.True(t, env.svc.AppliesTo(env.apiKey, nil))
	subKey := *env.apiKey
	subKey.Group = &Group{ID: 59, SubscriptionType: SubscriptionTypeSubscription}
	require.False(t, env.svc.AppliesTo(&subKey, &UserSubscription{ID: 1}))
}

// --- round 2 ---

func TestSeedanceReservingReleaseNeverRefundsAnActivatedTask(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.reserve(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	env.advance(31 * time.Minute)
	// The poller claimed the reserving row, then the slow create was accepted
	// and activated before the poller's release ran.
	claimed, err := env.repo.ClaimDueSeedanceTasks(context.Background(), env.now, 5, seedancePollLease)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.NoError(t, env.svc.RegisterTask(context.Background(), hold, "seedance:late", &Account{ID: 574}, "doubao", "seedance-2.5-720p"))
	env.svc.pollTask(context.Background(), claimed[0])
	require.Empty(t, env.repo.finalized, "no refund for an activated task")
	require.Equal(t, SeedanceTaskStatusPending, env.repo.task(1).Status)
	require.InDelta(t, hold.Amount, env.repo.frozen, 1e-9, "hold stays frozen for settlement")
}

func TestSeedanceClientPollsDoNotCountPricingFailures(t *testing.T) {
	env := newSeedanceTestEnv()
	env.createTask(t)
	env.svc.priceTokens = func(context.Context, *APIKey, string, int) (float64, float64, error) {
		return 0, 0, errors.New("outage")
	}
	task := env.repo.task(1)
	info := &SeedanceStatusInfo{Status: "succeeded", Resolution: "720p", TotalTokens: 83505}
	for i := 0; i < 10; i++ {
		cp := env.repo.task(1)
		require.ErrorIs(t, env.svc.settle(context.Background(), &cp, info, false), errSeedanceRetryLater)
	}
	require.Zero(t, env.repo.task(1).PriceFailCount, "client polls never increment")
	require.Empty(t, env.usage.charges)
	_ = task

	// Even poller failures must span >= 5 minutes before capturing.
	for i := 0; i < 5; i++ {
		cp := env.repo.task(1)
		cp.Attempts = 1
		env.advance(10 * time.Second)
		_ = env.svc.settle(context.Background(), &cp, info, true)
		env.repo.mu.Lock()
		env.repo.tasks[1].PriceFailCount = cp.PriceFailCount
		env.repo.mu.Unlock()
	}
	require.Empty(t, env.usage.charges, "fast failures inside 5 minutes do not capture")
	env.advance(5 * time.Minute)
	cp := env.repo.task(1)
	require.NoError(t, env.svc.settle(context.Background(), &cp, info, true))
	require.Len(t, env.usage.charges, 1, "persistent pricing outage finally captures")
}

func TestSeedanceZeroPricedSiblingDoesNotShadowPricedModel(t *testing.T) {
	env := newSeedanceTestEnv()
	// "zero-1080p" resolves with price 0, base model "zero" is priced.
	model, priced := env.svc.resolveBillingModel(context.Background(), env.apiKey, "zero", "1080p")
	require.True(t, priced)
	require.Equal(t, "zero", model, "unpriced 0 sibling must not win")
	hold := env.reserve(t, GrokMediaRequestInfo{Model: "zero", Resolution: "1080p"})
	require.Positive(t, hold.Amount)

	// Truly free model: no hold, legacy billing (not 403).
	h, err := env.svc.ReserveCreateHold(context.Background(), env.apiKey, GrokMediaRequestInfo{Model: "free", Resolution: "1080p"})
	require.NoError(t, err)
	require.Nil(t, h)

	// Rate multiplier 0 on a priced model: priced, zero estimate, no hold.
	env.multiplier = 0
	h, err = env.svc.ReserveCreateHold(context.Background(), env.apiKey, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	require.NoError(t, err)
	require.Nil(t, h)
}

func TestSeedanceReservingReleaseFailingPast48hMarksStuck(t *testing.T) {
	env := newSeedanceTestEnv()
	env.reserve(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	env.repo.finalErr = errors.New("user deleted")
	env.advance(49 * time.Hour)
	env.svc.PollOnce(context.Background())
	require.Equal(t, SeedanceTaskStatusStuck, env.repo.task(1).Status)
}

func TestSeedanceAdminResolveStuckTaskExactlyOnce(t *testing.T) {
	for _, action := range []string{SeedanceResolveRelease, SeedanceResolveCapture} {
		t.Run(action, func(t *testing.T) {
			env := newSeedanceTestEnv()
			hold := env.createTask(t)
			require.NoError(t, env.repo.MarkSeedanceTaskStuck(context.Background(), 1, "manual"))
			env.svc.ReportStuck(context.Background())

			stuck, err := env.svc.ListTasksByStatus(context.Background(), SeedanceTaskStatusStuck, 0)
			require.NoError(t, err)
			require.Len(t, stuck, 1)

			var wg sync.WaitGroup
			for i := 0; i < 4; i++ {
				wg.Add(1)
				go func() { defer wg.Done(); _, _ = env.svc.ResolveStuckTask(context.Background(), 1, action) }()
			}
			wg.Wait()
			require.Len(t, env.repo.finalized, 1, "hold finalized exactly once")
			if action == SeedanceResolveCapture {
				require.Equal(t, []float64{hold.Amount}, env.usage.charges)
				require.Equal(t, SeedanceTaskStatusSettled, env.repo.task(1).Status)
			} else {
				require.Empty(t, env.usage.charges)
				require.Equal(t, SeedanceTaskStatusReleased, env.repo.task(1).Status)
			}
			_, err = env.svc.ResolveStuckTask(context.Background(), 1, action)
			require.ErrorIs(t, err, ErrSeedanceTaskNotStuck)
		})
	}
	env := newSeedanceTestEnv()
	env.createTask(t)
	_, err := env.svc.ResolveStuckTask(context.Background(), 1, SeedanceResolveRelease)
	require.ErrorIs(t, err, ErrSeedanceTaskNotStuck, "pending tasks cannot be resolved manually")
	_, err = env.svc.ResolveStuckTask(context.Background(), 99, SeedanceResolveRelease)
	require.ErrorIs(t, err, ErrSeedanceTaskNotStuck)
}
