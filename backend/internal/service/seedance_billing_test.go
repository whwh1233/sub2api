package service

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestParseSeedanceRequestBillingFields(t *testing.T) {
	info, err := ParseSeedanceRequest([]byte(`{"model":"seedance-2.5-720p","resolution":"1080P","duration":10,
		"content":[{"type":"text","text":"a cat"},{"type":"video_url","video_url":{"url":"https://x/v.mp4"}}]}`))
	require.NoError(t, err)
	require.Equal(t, "1080p", info.Resolution)
	require.True(t, info.DurationSet)
	require.Equal(t, 10, info.DurationSeconds)
	require.True(t, info.HasVideoInput)

	info, err = ParseSeedanceRequest([]byte(`{"model":"m","content":[{"type":"text","text":"a dog --rs 720p --dur 8"}]}`))
	require.NoError(t, err)
	require.Equal(t, "720p", info.Resolution)
	require.True(t, info.DurationSet)
	require.Equal(t, 8, info.DurationSeconds)
	require.False(t, info.HasVideoInput)

	info, err = ParseSeedanceRequest([]byte(`{"model":"m","duration":"auto","content":[{"type":"text","text":"x"}]}`))
	require.NoError(t, err)
	require.True(t, info.DurationSet)
	require.Equal(t, -1, info.DurationSeconds)
	require.Empty(t, info.Resolution)

	info, err = ParseSeedanceRequest([]byte(`{"model":"m","content":[{"type":"text","text":"x"}]}`))
	require.NoError(t, err)
	require.False(t, info.DurationSet)
}

func TestStripSeedanceCallback(t *testing.T) {
	out, err := stripSeedanceCallback([]byte(`{"model":"m","callback_url":"https://evil/cb","content":[]}`))
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(out, "callback_url").Exists())
	require.Equal(t, "m", gjson.GetBytes(out, "model").String())

	same := []byte(`{"model":"m"}`)
	out, err = stripSeedanceCallback(same)
	require.NoError(t, err)
	require.Equal(t, same, out)
}

func TestSeedanceEstimateTokens(t *testing.T) {
	require.Equal(t, 5*49000, seedanceEstimateTokens("", 0, false, false), "missing resolution/duration → 1080p × 5s")
	require.Equal(t, 4*21000, seedanceEstimateTokens("720p", 4, true, false))
	require.Equal(t, 15*21000, seedanceEstimateTokens("720p", -1, true, false), "auto duration → 15s")
	require.Equal(t, 2*8*21000, seedanceEstimateTokens("720p", 8, true, true), "reference video doubles")
	require.Equal(t, 5*9500, seedanceEstimateTokens("480p", 5, true, false))
}

func TestSeedanceBillingModelCandidates(t *testing.T) {
	require.Equal(t, []string{"seedance-2.5-1080p", "seedance-2.5-720p"}, SeedanceBillingModelCandidates("seedance-2.5-720p", "1080p"))
	require.Equal(t, []string{"seedance-2.5-720p"}, SeedanceBillingModelCandidates("seedance-2.5-720p", "720p"))
	require.Equal(t, []string{"doubao-seedance-2-5-260628-1080p", "doubao-seedance-2-5-260628"}, SeedanceBillingModelCandidates("doubao-seedance-2-5-260628", "1080p"))
	require.Equal(t, []string{"m"}, SeedanceBillingModelCandidates("m", ""))
	require.Nil(t, SeedanceBillingModelCandidates("  ", "720p"))
}

func TestParseSeedanceStatus(t *testing.T) {
	info := ParseSeedanceStatus([]byte(`{"status":"succeeded","model":"doubao","resolution":"1080p","duration":15,"usage":{"completion_tokens":100,"total_tokens":331441}}`))
	require.Equal(t, SeedanceStatusInfo{Status: "succeeded", Model: "doubao", Resolution: "1080p", DurationSeconds: 15, TotalTokens: 331441}, info)
	info = ParseSeedanceStatus([]byte(`{"status":"succeeded","usage":{"completion_tokens":83505}}`))
	require.Equal(t, 83505, info.TotalTokens)
	require.True(t, SeedanceTerminalFailure("failed"))
	require.True(t, SeedanceTerminalFailure("cancelled"))
	require.False(t, SeedanceTerminalFailure("running"))
}

func TestSeedanceBackoff(t *testing.T) {
	require.Equal(t, 30*time.Second, seedanceBackoff(1))
	require.Equal(t, 60*time.Second, seedanceBackoff(2))
	require.Equal(t, 2*time.Minute, seedanceBackoff(3))
	require.Equal(t, 2*time.Minute, seedanceBackoff(10))
}

// --- fakes ---

type fakeSeedanceRepo struct {
	mu         sync.Mutex
	tasks      map[string]*SeedanceTask
	reserved   []SeedanceHoldCommand
	finalized  []SeedanceFinalizeCommand
	polls      map[int64]int // notFoundCount by id
	reserveErr error
	finalKeys  map[string]bool
}

func newFakeSeedanceRepo() *fakeSeedanceRepo {
	return &fakeSeedanceRepo{tasks: map[string]*SeedanceTask{}, polls: map[int64]int{}, finalKeys: map[string]bool{}}
}

func (r *fakeSeedanceRepo) CreateSeedanceTask(_ context.Context, t *SeedanceTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t.ID = int64(len(r.tasks) + 1)
	cp := *t
	r.tasks[t.TaskKey] = &cp
	return nil
}

func (r *fakeSeedanceRepo) GetSeedanceTaskByKey(_ context.Context, key string) (*SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.tasks[key]; ok {
		cp := *t
		return &cp, nil
	}
	return nil, nil
}

func (r *fakeSeedanceRepo) ClaimDueSeedanceTasks(_ context.Context, now time.Time, limit int, lease time.Duration) ([]*SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*SeedanceTask
	for _, t := range r.tasks {
		if t.Status == SeedanceTaskStatusPending && !t.NextPollAt.After(now) && len(out) < limit {
			t.Attempts++
			t.NextPollAt = now.Add(lease)
			cp := *t
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (r *fakeSeedanceRepo) UpdateSeedanceTaskPoll(_ context.Context, id int64, next time.Time, notFound int, lastError string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.tasks {
		if t.ID == id {
			t.NextPollAt, t.NotFoundCount, t.LastError = next, notFound, lastError
		}
	}
	r.polls[id] = notFound
	return nil
}

func (r *fakeSeedanceRepo) ReserveSeedanceHold(_ context.Context, cmd *SeedanceHoldCommand) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reserveErr != nil {
		return r.reserveErr
	}
	r.reserved = append(r.reserved, *cmd)
	return nil
}

func (r *fakeSeedanceRepo) FinalizeSeedanceHold(_ context.Context, cmd *SeedanceFinalizeCommand) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	applied := !r.finalKeys[cmd.HoldID]
	r.finalKeys[cmd.HoldID] = true
	if applied {
		r.finalized = append(r.finalized, *cmd)
	}
	for _, t := range r.tasks {
		if t.ID == cmd.TaskID && t.Status == SeedanceTaskStatusPending && cmd.TaskStatus != "" {
			t.Status = cmd.TaskStatus
			t.ActualCost = cmd.ActualCost
		}
	}
	return applied, nil
}

type seedanceTestEnv struct {
	svc      *SeedanceBillingService
	repo     *fakeSeedanceRepo
	statuses []*SeedanceStatusInfo
	codes    []int
	records  []*OpenAIRecordUsageInput
	now      time.Time
}

func newSeedanceTestEnv() *seedanceTestEnv {
	env := &seedanceTestEnv{repo: newFakeSeedanceRepo(), now: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	user := &User{ID: 7}
	gid := int64(59)
	apiKey := &APIKey{ID: 11, UserID: 7, User: user, GroupID: &gid, Group: &Group{ID: gid}}
	env.svc = &SeedanceBillingService{
		repo: env.repo,
		now:  func() time.Time { return env.now },
		loadAPIKey: func(context.Context, int64) (*APIKey, error) {
			return apiKey, nil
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
		recordUsage: func(_ context.Context, in *OpenAIRecordUsageInput) error {
			env.records = append(env.records, in)
			return nil
		},
		// Only the -1080p sibling and the raw 720p name are priced (per token).
		priceTokens: func(_ context.Context, _ *APIKey, model string, tokens int) (float64, error) {
			switch model {
			case "seedance-2.5-1080p":
				return float64(tokens) * 53.35e-6, nil
			case "seedance-2.5-720p":
				return float64(tokens) * 43.44e-6, nil
			}
			return 0, ErrSeedanceHoldUnpriced
		},
	}
	return env
}

func (env *seedanceTestEnv) apiKey() *APIKey {
	k, _ := env.svc.loadAPIKey(context.Background(), 11)
	return k
}

func (env *seedanceTestEnv) createTask(t *testing.T, info GrokMediaRequestInfo) *SeedanceHold {
	t.Helper()
	hold, err := env.svc.ReserveCreateHold(context.Background(), env.apiKey(), info)
	require.NoError(t, err)
	require.NoError(t, env.svc.RegisterTask(context.Background(), hold, "seedance:task1", env.apiKey(), &Account{ID: 574}, info.Model, "doubao", info.Model))
	return hold
}

func TestSeedanceReserveCreateHoldEstimate(t *testing.T) {
	env := newSeedanceTestEnv()
	hold, err := env.svc.ReserveCreateHold(context.Background(), env.apiKey(), GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p", DurationSeconds: 4, DurationSet: true})
	require.NoError(t, err)
	require.Equal(t, "seedance-2.5-720p", hold.BillingModel, "720p request priced with the 720p model")
	require.InDelta(t, 4*21000*43.44e-6*1.1, hold.Amount, 1e-6)
	require.Len(t, env.repo.reserved, 1)
	require.Equal(t, int64(7), env.repo.reserved[0].UserID)

	// Missing resolution is estimated as 1080p with the 1080p price.
	hold, err = env.svc.ReserveCreateHold(context.Background(), env.apiKey(), GrokMediaRequestInfo{Model: "seedance-2.5-720p"})
	require.NoError(t, err)
	require.Equal(t, "seedance-2.5-1080p", hold.BillingModel)
	require.InDelta(t, 5*49000*53.35e-6*1.1, hold.Amount, 1e-6)

	_, err = env.svc.ReserveCreateHold(context.Background(), env.apiKey(), GrokMediaRequestInfo{Model: "unknown"})
	require.ErrorIs(t, err, ErrSeedanceHoldUnpriced)

	env.repo.reserveErr = ErrInsufficientBalance
	_, err = env.svc.ReserveCreateHold(context.Background(), env.apiKey(), GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	require.ErrorIs(t, err, ErrInsufficientBalance)
}

func TestSeedancePollerSettlesSuccessAtActualResolution(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.createTask(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p", DurationSeconds: 4, DurationSet: true})
	env.statuses = []*SeedanceStatusInfo{{Status: "succeeded", Resolution: "1080p", TotalTokens: 731025}}

	env.svc.PollOnce(context.Background())
	require.Empty(t, env.records, "not due before the initial delay")

	env.now = env.now.Add(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Len(t, env.records, 1)
	rec := env.records[0].Result
	require.Equal(t, "seedance-2.5-1080p", rec.BillingModel, "1080p output priced as 1080p despite the 720p name")
	require.Equal(t, 731025, rec.Usage.OutputTokens)
	require.Equal(t, StableGrokVideoBillingRequestID("seedance:task1"), rec.RequestID)

	require.Len(t, env.repo.finalized, 1)
	fin := env.repo.finalized[0]
	require.Equal(t, SeedanceHoldOpRelease, fin.Op, "hold refunded in full after billing actual usage")
	require.Equal(t, hold.Amount, fin.Amount)
	require.Equal(t, SeedanceTaskStatusSettled, fin.TaskStatus)
	require.NotNil(t, fin.ActualCost)
	require.InDelta(t, 731025*53.35e-6, *fin.ActualCost, 1e-6)

	task, _ := env.repo.GetSeedanceTaskByKey(context.Background(), "seedance:task1")
	require.Equal(t, SeedanceTaskStatusSettled, task.Status)

	// A late client status poll is idempotent: no second bill.
	require.True(t, env.svc.ObserveStatus(context.Background(), "seedance:task1", 7, 11, &SeedanceStatusInfo{Status: "succeeded", TotalTokens: 731025}))
	time.Sleep(20 * time.Millisecond)
	require.Len(t, env.records, 1)
}

func TestSeedancePollerReleasesFailedAndBacksOffRunning(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.createTask(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p", DurationSeconds: 4, DurationSet: true})
	env.statuses = []*SeedanceStatusInfo{{Status: "running"}, {Status: "failed"}}

	env.now = env.now.Add(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Empty(t, env.repo.finalized)
	task, _ := env.repo.GetSeedanceTaskByKey(context.Background(), "seedance:task1")
	require.Equal(t, env.now.Add(30*time.Second), task.NextPollAt, "first attempt backs off 30s")

	env.now = env.now.Add(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Len(t, env.repo.finalized, 1)
	require.Equal(t, SeedanceHoldOpRelease, env.repo.finalized[0].Op)
	require.Equal(t, hold.Amount, env.repo.finalized[0].Amount)
	require.Equal(t, SeedanceTaskStatusReleased, env.repo.finalized[0].TaskStatus)
	require.Empty(t, env.records, "failed task is never billed")
}

func TestSeedancePollerReleasesAfterRepeatedNotFoundAndExpiry(t *testing.T) {
	env := newSeedanceTestEnv()
	env.createTask(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	env.codes = []int{http.StatusNotFound, http.StatusNotFound, http.StatusNotFound}
	for i := 0; i < 3; i++ {
		env.now = env.now.Add(3 * time.Minute)
		env.svc.PollOnce(context.Background())
	}
	require.Len(t, env.repo.finalized, 1)
	require.Equal(t, SeedanceTaskStatusReleased, env.repo.finalized[0].TaskStatus)

	env2 := newSeedanceTestEnv()
	env2.createTask(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	env2.now = env2.now.Add(49 * time.Hour)
	env2.svc.PollOnce(context.Background())
	require.Len(t, env2.repo.finalized, 1)
	require.Equal(t, SeedanceTaskStatusExpired, env2.repo.finalized[0].TaskStatus)
}

func TestSeedanceSettleUnpricedCapturesHold(t *testing.T) {
	env := newSeedanceTestEnv()
	hold := env.createTask(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	env.svc.priceTokens = func(context.Context, *APIKey, string, int) (float64, error) { return 0, ErrSeedanceHoldUnpriced }
	env.statuses = []*SeedanceStatusInfo{{Status: "succeeded", TotalTokens: 1000}}
	env.now = env.now.Add(31 * time.Second)
	env.svc.PollOnce(context.Background())
	require.Empty(t, env.records)
	require.Len(t, env.repo.finalized, 1)
	require.Equal(t, SeedanceHoldOpCapture, env.repo.finalized[0].Op, "never free: hold kept as the charge")
	require.Equal(t, hold.Amount, *env.repo.finalized[0].ActualCost)
}

func TestSeedanceObserveStatusOwnershipAndLegacyFallback(t *testing.T) {
	env := newSeedanceTestEnv()
	require.False(t, env.svc.ObserveStatus(context.Background(), "seedance:none", 7, 11, &SeedanceStatusInfo{Status: "succeeded"}), "no row → legacy billing")
	env.createTask(t, GrokMediaRequestInfo{Model: "seedance-2.5-720p", Resolution: "720p"})
	require.False(t, env.svc.ObserveStatus(context.Background(), "seedance:task1", 8, 11, nil), "other user's poll does not match")
	require.True(t, env.svc.ObserveStatus(context.Background(), "seedance:task1", 7, 11, &SeedanceStatusInfo{Status: "running"}))
	var nilSvc *SeedanceBillingService
	require.False(t, nilSvc.ObserveStatus(context.Background(), "seedance:task1", 7, 11, nil))
	require.False(t, nilSvc.AppliesTo(env.apiKey(), nil))
}

func TestSeedanceAppliesToBalanceModeOnly(t *testing.T) {
	env := newSeedanceTestEnv()
	key := env.apiKey()
	require.True(t, env.svc.AppliesTo(key, nil))
	subKey := *key
	subKey.Group = &Group{ID: 59, SubscriptionType: SubscriptionTypeSubscription}
	require.False(t, env.svc.AppliesTo(&subKey, &UserSubscription{ID: 1}))
}
