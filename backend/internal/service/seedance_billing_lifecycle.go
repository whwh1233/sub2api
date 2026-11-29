package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"golang.org/x/sync/singleflight"
)

// SeedanceHold is a reserved create-time hold (its row is still reserving).
type SeedanceHold struct {
	ID              string
	UserID          int64
	APIKeyID        int64
	Amount          float64
	BillingModel    string
	Resolution      string
	DurationSeconds int
	HasVideoInput   bool
}

// SeedanceBillingService owns Seedance holds, task rows and the poller.
type SeedanceBillingService struct {
	gateway     *OpenAIGatewayService
	repo        SeedanceTaskRepository
	apiKeys     *APIKeyService
	billing     *BillingCacheService
	cfg         *config.Config
	now         func() time.Time
	loadAPIKey  func(ctx context.Context, id int64) (*APIKey, error)
	loadAccount func(ctx context.Context, id int64) (*Account, error)
	queryStatus func(ctx context.Context, account *Account, taskKey string) (*SeedanceStatusInfo, int, error)
	recordUsage func(ctx context.Context, input *OpenAIRecordUsageInput) error
	priceTokens SeedanceTokenPrice
	flight      singleflight.Group
	rounds      int

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// NewSeedanceBillingService builds the service; dependencies may be nil in tests.
func NewSeedanceBillingService(gateway *OpenAIGatewayService, repo SeedanceTaskRepository, apiKeys *APIKeyService, billing *BillingCacheService, cfg *config.Config) *SeedanceBillingService {
	s := &SeedanceBillingService{gateway: gateway, repo: repo, apiKeys: apiKeys, billing: billing, cfg: cfg, now: time.Now}
	if apiKeys != nil {
		s.loadAPIKey = apiKeys.GetByID
	}
	if gateway != nil {
		if gateway.accountRepo != nil {
			s.loadAccount = gateway.accountRepo.GetByID
		}
		s.queryStatus = gateway.QuerySeedanceTaskStatus
		s.recordUsage = gateway.RecordUsage
		s.priceTokens = gateway.seedanceTokenCost
	}
	return s
}

// SetTokenPricer overrides how Seedance tokens are priced (tests/alternate pricing).
func (s *SeedanceBillingService) SetTokenPricer(fn SeedanceTokenPrice) {
	if s != nil {
		s.priceTokens = fn
	}
}

// SetSeedanceBilling attaches the Seedance billing service to the gateway.
func (s *OpenAIGatewayService) SetSeedanceBilling(svc *SeedanceBillingService) {
	if s != nil {
		s.seedanceBilling = svc
	}
}

// SeedanceBilling returns the attached Seedance billing service (may be nil).
func (s *OpenAIGatewayService) SeedanceBilling() *SeedanceBillingService {
	if s == nil {
		return nil
	}
	return s.seedanceBilling
}

// AppliesTo reports whether hold-and-settle billing is used for this request.
func (s *SeedanceBillingService) AppliesTo(apiKey *APIKey, subscription *UserSubscription) bool {
	if s == nil || s.repo == nil || s.priceTokens == nil || apiKey == nil || apiKey.User == nil {
		return false
	}
	if s.cfg != nil && s.cfg.RunMode == config.RunModeSimple {
		return false
	}
	if apiKey.Group != nil && apiKey.Group.IsSubscriptionType() && subscription != nil {
		return false
	}
	return true
}

// ReserveCreateHold estimates and freezes the hold before forwarding a create.
// It returns (nil, nil) when the estimate is a valid zero (free model or rate
// multiplier 0): no hold is needed and legacy poll billing applies.
func (s *SeedanceBillingService) ReserveCreateHold(ctx context.Context, apiKey *APIKey, info GrokMediaRequestInfo) (*SeedanceHold, error) {
	resolution := normalizeSeedanceResolution(info.Resolution)
	estimateResolution := resolution
	if estimateResolution == "" {
		estimateResolution = "1080p"
	}
	billingModel, priced := s.resolveBillingModel(ctx, apiKey, info.Model, estimateResolution)
	if !priced {
		if s.hasZeroPrice(ctx, apiKey, info.Model, estimateResolution) {
			return nil, nil // free model: nothing to hold, legacy billing applies
		}
		return nil, ErrSeedanceHoldUnpriced
	}
	tokens := seedanceEstimateTokens(resolution, info.DurationSeconds, info.DurationSet, info.HasVideoInput)
	_, cost, err := s.priceTokens(ctx, apiKey, billingModel, tokens)
	if err != nil {
		return nil, ErrSeedanceHoldUnpriced
	}
	amount := roundSeedanceAmount(cost * seedanceHoldSafetyFactor)
	if amount <= 0 {
		return nil, nil
	}
	hold := &SeedanceHold{
		ID:              uuid.NewString(),
		UserID:          apiKey.User.ID,
		APIKeyID:        apiKey.ID,
		Amount:          amount,
		BillingModel:    billingModel,
		Resolution:      resolution,
		DurationSeconds: info.DurationSeconds,
		HasVideoInput:   info.HasVideoInput,
	}
	now := s.now()
	task := &SeedanceTask{
		TaskKey:           seedanceReservingKeyPrefix + hold.ID,
		HoldID:            hold.ID,
		UserID:            hold.UserID,
		APIKeyID:          hold.APIKeyID,
		GroupID:           apiKey.GroupID,
		Model:             strings.TrimSpace(info.Model),
		RequestResolution: resolution,
		RequestDuration:   info.DurationSeconds,
		HasVideoInput:     info.HasVideoInput,
		HoldAmount:        amount,
		HoldBillingModel:  billingModel,
		HoldTokens:        tokens,
		Status:            SeedanceTaskStatusReserving,
		NextPollAt:        now.Add(seedanceReservingCutoff),
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	if err := s.repo.ReserveSeedanceHold(ctx, &SeedanceHoldCommand{HoldID: hold.ID, UserID: hold.UserID, APIKeyID: hold.APIKeyID, Amount: hold.Amount}, task); err != nil {
		return nil, err
	}
	s.invalidateUser(ctx, hold.UserID)
	return hold, nil
}

// hasZeroPrice reports a model explicitly priced at 0: no candidate has a
// positive base price, but pricing resolves without error.
func (s *SeedanceBillingService) hasZeroPrice(ctx context.Context, apiKey *APIKey, model, resolution string) bool {
	for _, candidate := range SeedanceBillingModelCandidates(model, resolution) {
		if base, _, err := s.priceTokens(ctx, apiKey, candidate, 1_000_000); err == nil && base == 0 {
			return true
		}
	}
	return false
}

func roundSeedanceAmount(v float64) float64 {
	const scale = 1e8
	return float64(int64(v*scale+0.5)) / scale
}

// ReleaseUncommittedHold refunds a hold whose create was not accepted. On
// failure the reserving row stays and the poller releases it after the cutoff.
func (s *SeedanceBillingService) ReleaseUncommittedHold(ctx context.Context, hold *SeedanceHold) {
	if s == nil || hold == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seedanceFinalizeTimeout)
	defer cancel()
	if _, err := s.repo.FinalizeSeedanceHold(ctx, &SeedanceFinalizeCommand{
		SeedanceHoldCommand: SeedanceHoldCommand{HoldID: hold.ID, UserID: hold.UserID, APIKeyID: hold.APIKeyID, Amount: hold.Amount},
		ExpectedStatus:      SeedanceTaskStatusReserving,
		TaskStatus:          SeedanceTaskStatusReleased,
		LastError:           "create not accepted",
	}); err != nil {
		logger.L().Error("seedance.hold_release_failed_poller_will_retry", zap.String("hold_id", hold.ID), zap.Int64("user_id", hold.UserID), zap.Error(err))
		return
	}
	s.invalidateUser(ctx, hold.UserID)
}

// RegisterTask binds an accepted upstream task to its reserving row (retries once).
func (s *SeedanceBillingService) RegisterTask(ctx context.Context, hold *SeedanceHold, taskKey string, account *Account, upstreamModel, originalModel string) error {
	if s == nil || hold == nil || account == nil || strings.TrimSpace(taskKey) == "" {
		return errors.New("seedance task registration is incomplete")
	}
	activation := SeedanceTaskActivation{
		TaskKey:       strings.TrimSpace(taskKey),
		AccountID:     account.ID,
		UpstreamModel: strings.TrimSpace(upstreamModel),
		OriginalModel: strings.TrimSpace(originalModel),
		NextPollAt:    s.now().Add(seedancePollInitialDelay),
	}
	ctx = context.WithoutCancel(ctx)
	err := s.repo.ActivateSeedanceTask(ctx, hold.ID, activation)
	if err != nil {
		err = s.repo.ActivateSeedanceTask(ctx, hold.ID, activation)
	}
	return err
}

// ObserveStatus handles a client status poll. It returns true when legacy
// per-poll billing must be skipped: the task is hold-managed, or the lookup
// failed so it might be (billing is then left to the poller).
func (s *SeedanceBillingService) ObserveStatus(ctx context.Context, taskKey string, userID, apiKeyID int64, info *SeedanceStatusInfo) bool {
	if s == nil || s.repo == nil {
		return false
	}
	task, err := s.repo.GetSeedanceTaskByKey(ctx, taskKey)
	if err != nil {
		logger.L().Warn("seedance.task_lookup_failed_skip_poll_billing", zap.String("task", taskKey), zap.Error(err))
		return true
	}
	if task == nil || task.UserID != userID || task.APIKeyID != apiKeyID {
		return false
	}
	if task.Status != SeedanceTaskStatusPending || info == nil {
		return true
	}
	if SeedanceTerminalSuccess(info.Status) || SeedanceTerminalFailure(info.Status) {
		snapshot := *info
		go func() {
			defer s.recoverPanic("status_poll_finalize", task.TaskKey)
			fctx, cancel := context.WithTimeout(context.Background(), seedanceFinalizeTimeout)
			defer cancel()
			if err := s.finalizeOnce(fctx, task, &snapshot, false); err != nil && !errors.Is(err, errSeedanceRetryLater) {
				logger.L().Warn("seedance.status_poll_finalize_failed", zap.String("task", task.TaskKey), zap.Error(err))
			}
		}()
	}
	return true
}

func (s *SeedanceBillingService) recoverPanic(where, taskKey string) {
	if r := recover(); r != nil {
		logger.L().Error("seedance.panic_recovered", zap.String("where", where), zap.String("task", taskKey), zap.Any("panic", r), zap.Stack("stack"))
	}
}

// errSeedanceRetryLater marks a non-terminal outcome already recorded on the row.
var errSeedanceRetryLater = errors.New("seedance settlement deferred")

// finalizeOnce collapses concurrent finalization of one task (client polls and
// the poller) into a single in-flight run per process.
func (s *SeedanceBillingService) finalizeOnce(ctx context.Context, task *SeedanceTask, info *SeedanceStatusInfo, fromPoller bool) error {
	_, err, _ := s.flight.Do(task.TaskKey, func() (any, error) {
		return nil, s.finalize(ctx, task, info, fromPoller)
	})
	return err
}

// finalize settles, captures or releases a task for a terminal upstream status.
func (s *SeedanceBillingService) finalize(ctx context.Context, task *SeedanceTask, info *SeedanceStatusInfo, fromPoller bool) error {
	if SeedanceTerminalSuccess(info.Status) {
		return s.settle(ctx, task, info, fromPoller)
	}
	if task.SuccessObserved {
		return s.capture(ctx, task, "upstream status "+info.Status+" after success")
	}
	return s.release(ctx, task, SeedanceTaskStatusReleased, "upstream status "+info.Status)
}

func (s *SeedanceBillingService) release(ctx context.Context, task *SeedanceTask, status, reason string) error {
	_, err := s.repo.FinalizeSeedanceHold(ctx, &SeedanceFinalizeCommand{
		SeedanceHoldCommand: SeedanceHoldCommand{HoldID: task.HoldID, UserID: task.UserID, APIKeyID: task.APIKeyID, Amount: task.HoldAmount},
		ExpectedStatus:      task.Status,
		TaskStatus:          status,
		LastError:           reason,
	})
	if err != nil {
		return err
	}
	s.invalidateUser(ctx, task.UserID)
	return nil
}

// seedancePricingAt fixes the pricing time so settle retries price identically.
func seedancePricingAt(task *SeedanceTask) time.Time {
	if task.CreatedAt.IsZero() {
		return time.Now()
	}
	return task.CreatedAt
}

func (s *SeedanceBillingService) loadBillingSubjects(ctx context.Context, task *SeedanceTask) (*APIKey, *Account, error) {
	if s.loadAPIKey == nil || s.loadAccount == nil || s.recordUsage == nil {
		return nil, nil, errors.New("seedance settlement dependencies are not configured")
	}
	apiKey, err := s.loadAPIKey(ctx, task.APIKeyID)
	if err != nil || apiKey == nil {
		return nil, nil, fmt.Errorf("load api key %d: %v", task.APIKeyID, err)
	}
	if apiKey.User == nil {
		return nil, nil, fmt.Errorf("api key %d has no user loaded", task.APIKeyID)
	}
	account, err := s.loadAccount(ctx, task.AccountID)
	if err != nil || account == nil {
		return nil, nil, fmt.Errorf("load account %d: %v", task.AccountID, err)
	}
	return apiKey, account, nil
}

// chargeUsage bills the task exactly once under its stable request id. A
// conflict means another path (settle vs capture, or a pre-crash attempt with
// different inputs) already charged it, which counts as billed.
func (s *SeedanceBillingService) chargeUsage(ctx context.Context, task *SeedanceTask, apiKey *APIKey, account *Account, result *OpenAIForwardResult) error {
	var quotaUpdater APIKeyQuotaUpdater
	if s.apiKeys != nil {
		quotaUpdater = s.apiKeys
	}
	result.RequestID = StableGrokVideoBillingRequestID(task.TaskKey)
	result.ResponseID = task.TaskKey
	err := s.recordUsage(ctx, &OpenAIRecordUsageInput{
		Result:             result,
		APIKey:             apiKey,
		User:               apiKey.User,
		Account:            account,
		InboundEndpoint:    "/api/v3/contents/generations/tasks",
		UpstreamEndpoint:   "/api/v3/contents/generations/tasks",
		RequestPayloadHash: HashUsageRequestPayload([]byte(task.TaskKey)),
		APIKeyService:      quotaUpdater,
		QuotaPlatform:      QuotaPlatform(ctx, apiKey),
		PricingAt:          seedancePricingAt(task),
		ChannelUsageFields: ChannelUsageFields{OriginalModel: firstNonEmpty(task.OriginalModel, task.Model), ChannelMappedModel: task.Model},
	})
	if errors.Is(err, ErrUsageBillingRequestConflict) {
		logger.L().Info("seedance.usage_already_billed", zap.String("task", task.TaskKey))
		return nil
	}
	return err
}

func (s *SeedanceBillingService) settle(ctx context.Context, task *SeedanceTask, info *SeedanceStatusInfo, fromPoller bool) error {
	if !task.SuccessObserved {
		observedAt := s.now()
		resolution := firstNonEmpty(info.Resolution, task.RequestResolution)
		if err := s.repo.MarkSeedanceSuccessObserved(ctx, task.ID, info.TotalTokens, resolution, observedAt); err != nil {
			return fmt.Errorf("persist success snapshot: %w", err)
		}
		task.SuccessObserved, task.SuccessTokens, task.SuccessResolution, task.SuccessObservedAt = true, info.TotalTokens, resolution, &observedAt
	}
	if task.SuccessTokens <= 0 {
		return s.capture(ctx, task, "succeeded without usage tokens")
	}
	apiKey, account, err := s.loadBillingSubjects(ctx, task)
	if err != nil {
		return err
	}
	billingModel, priced := s.resolveBillingModel(ctx, apiKey, task.Model, task.SuccessResolution)
	var actual float64
	if priced {
		_, actual, err = s.priceTokens(ctx, apiKey, billingModel, task.SuccessTokens)
	}
	if !priced || err != nil {
		if !fromPoller {
			// Client polls never count toward capture; the poller retries on its cadence.
			return errSeedanceRetryLater
		}
		fails := task.PriceFailCount + 1
		failingSince := task.SuccessObservedAt
		if fails >= seedancePriceFailThreshold && failingSince != nil && s.now().Sub(*failingSince) >= seedancePriceFailMinSpan {
			return s.capture(ctx, task, "pricing unavailable after retries")
		}
		task.PriceFailCount = fails
		_ = s.repo.UpdateSeedanceTaskPoll(ctx, task.ID, SeedancePollUpdate{
			NextPollAt: s.now().Add(seedanceBackoff(task.Attempts)), NotFoundCount: task.NotFoundCount, PriceFailCount: fails,
			LastError: "pricing unavailable",
		})
		return errSeedanceRetryLater
	}
	if err := s.chargeUsage(ctx, task, apiKey, account, &OpenAIForwardResult{
		Model:         task.Model,
		BillingModel:  billingModel,
		UpstreamModel: firstNonEmpty(info.Model, task.UpstreamModel),
		Usage:         OpenAIUsage{OutputTokens: task.SuccessTokens},
		Duration:      seedanceE2EDuration(task),
	}); err != nil {
		return fmt.Errorf("record seedance usage: %w", err)
	}
	_, err = s.repo.FinalizeSeedanceHold(ctx, &SeedanceFinalizeCommand{
		SeedanceHoldCommand: SeedanceHoldCommand{HoldID: task.HoldID, UserID: task.UserID, APIKeyID: task.APIKeyID, Amount: task.HoldAmount},
		ExpectedStatus:      task.Status,
		TaskStatus:          SeedanceTaskStatusSettled,
		ActualCost:          &actual,
	})
	if errors.Is(err, ErrSeedanceTaskStateChanged) {
		return nil // finalized by a concurrent path; the charge itself is deduped
	}
	if err != nil {
		return err
	}
	s.invalidateUser(ctx, task.UserID)
	return nil
}

// capture bills the held amount as a fixed charge (same request id as a
// normal settle, so only one of them can ever charge) and refunds the hold.
func (s *SeedanceBillingService) capture(ctx context.Context, task *SeedanceTask, reason string) error {
	apiKey, account, err := s.loadBillingSubjects(ctx, task)
	if err != nil {
		return err
	}
	fixed := task.HoldAmount
	logger.L().Warn("seedance.hold_captured", zap.String("task", task.TaskKey), zap.Float64("amount", fixed), zap.String("reason", reason))
	if err := s.chargeUsage(ctx, task, apiKey, account, &OpenAIForwardResult{
		Model:           task.Model,
		BillingModel:    firstNonEmpty(task.HoldBillingModel, task.Model),
		UpstreamModel:   task.UpstreamModel,
		Usage:           OpenAIUsage{OutputTokens: max(0, task.SuccessTokens)},
		Duration:        seedanceE2EDuration(task),
		FixedActualCost: &fixed,
	}); err != nil {
		return fmt.Errorf("record seedance capture: %w", err)
	}
	_, err = s.repo.FinalizeSeedanceHold(ctx, &SeedanceFinalizeCommand{
		SeedanceHoldCommand: SeedanceHoldCommand{HoldID: task.HoldID, UserID: task.UserID, APIKeyID: task.APIKeyID, Amount: task.HoldAmount},
		ExpectedStatus:      task.Status,
		TaskStatus:          SeedanceTaskStatusSettled,
		ActualCost:          &fixed,
		LastError:           "captured: " + reason,
	})
	if errors.Is(err, ErrSeedanceTaskStateChanged) {
		return nil // finalized by a concurrent path; the charge itself is deduped
	}
	if err != nil {
		return err
	}
	s.invalidateUser(ctx, task.UserID)
	return nil
}

func seedanceE2EDuration(task *SeedanceTask) time.Duration {
	end := time.Now()
	if task.SuccessObservedAt != nil {
		end = *task.SuccessObservedAt
	}
	if task.CreatedAt.IsZero() || end.Before(task.CreatedAt) {
		return 0
	}
	return end.Sub(task.CreatedAt)
}

func (s *SeedanceBillingService) invalidateUser(ctx context.Context, userID int64) {
	if s == nil || userID <= 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if s.billing != nil {
		_ = s.billing.InvalidateUserBalance(ctx, userID)
	}
	if s.apiKeys != nil {
		s.apiKeys.InvalidateAuthCacheByUserID(ctx, userID)
	}
}

// Start launches the background poller.
func (s *SeedanceBillingService) Start() {
	if s == nil || s.repo == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	go func(done chan struct{}) {
		defer close(done)
		ticker := time.NewTicker(seedancePollInterval)
		defer ticker.Stop()
		for {
			func() {
				defer s.recoverPanic("poll_round", "")
				s.PollOnce(ctx)
				s.rounds++
				if s.rounds%seedanceStuckReportEvery == 1 {
					s.ReportStuck(ctx)
				}
			}()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}(s.done)
}

// Stop stops the poller and waits for the current round.
func (s *SeedanceBillingService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// PollOnce claims due tasks and advances each one.
func (s *SeedanceBillingService) PollOnce(ctx context.Context) {
	if s == nil || s.repo == nil {
		return
	}
	tasks, err := s.repo.ClaimDueSeedanceTasks(ctx, s.now(), seedancePollBatch, seedancePollLease)
	if err != nil {
		if ctx.Err() == nil {
			logger.L().Warn("seedance.poll_claim_failed", zap.Error(err))
		}
		return
	}
	for _, task := range tasks {
		if ctx.Err() != nil {
			return
		}
		s.pollTask(ctx, task)
	}
}

func seedanceBackoff(attempts int) time.Duration {
	d := seedancePollInitialDelay
	for i := 1; i < attempts && d < seedancePollMaxBackoff; i++ {
		d *= 2
	}
	if d > seedancePollMaxBackoff {
		d = seedancePollMaxBackoff
	}
	return d
}

// bookkeepingCtx survives the per-task work timeout for short row updates.
func bookkeepingCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

func (s *SeedanceBillingService) deferPoll(ctx context.Context, task *SeedanceTask, notFound int, lastError string) {
	ctx, cancel := bookkeepingCtx(ctx)
	defer cancel()
	_ = s.repo.UpdateSeedanceTaskPoll(ctx, task.ID, SeedancePollUpdate{
		NextPollAt:     s.now().Add(seedanceBackoff(task.Attempts)),
		NotFoundCount:  notFound,
		PriceFailCount: task.PriceFailCount,
		LastError:      lastError,
	})
}

// endTask finishes a task that must not be polled again: capture after an
// observed success, otherwise refund. If that fails the row is marked stuck
// (hold stays frozen) for manual review instead of being re-polled forever.
func (s *SeedanceBillingService) endTask(ctx context.Context, task *SeedanceTask, status, reason string) {
	var err error
	if task.SuccessObserved {
		err = s.capture(ctx, task, reason)
	} else {
		err = s.release(ctx, task, status, reason)
	}
	if errors.Is(err, ErrSeedanceTaskStateChanged) {
		return // moved by another path (e.g. activated or settled meanwhile)
	}
	if err != nil {
		msg := truncateSeedanceError(fmt.Errorf("%s: %w", reason, err))
		logger.L().Error("seedance.task_stuck_manual_review", zap.String("task", task.TaskKey), zap.Int64("user_id", task.UserID),
			zap.Float64("hold", task.HoldAmount), zap.Bool("success_observed", task.SuccessObserved), zap.String("error", msg))
		bctx, cancel := bookkeepingCtx(ctx)
		defer cancel()
		_ = s.repo.MarkSeedanceTaskStuck(bctx, task.ID, msg)
	}
}

func (s *SeedanceBillingService) pollTask(parent context.Context, task *SeedanceTask) {
	defer s.recoverPanic("poll_task", task.TaskKey)
	// Bound each task so a whole batch always finishes inside its lease.
	ctx, cancel := context.WithTimeout(parent, seedanceTaskWorkTimeout)
	defer cancel()
	now := s.now()
	log := logger.L().With(zap.String("component", "service.seedance_billing"), zap.String("task", task.TaskKey), zap.Int64("user_id", task.UserID))
	if task.Status == SeedanceTaskStatusReserving {
		// Never activated (crash during forwarding or a failed release). The
		// row transition is conditional on still being reserving, so a create
		// activated meanwhile is never refunded.
		if !task.CreatedAt.IsZero() && now.Sub(task.CreatedAt) > seedanceTaskMaxAge {
			s.endTask(ctx, task, SeedanceTaskStatusReleased, "reservation never activated (48h)")
			return
		}
		err := s.release(ctx, task, SeedanceTaskStatusReleased, "reservation never activated")
		if err != nil && !errors.Is(err, ErrSeedanceTaskStateChanged) {
			log.Warn("seedance.reserving_release_failed", zap.Error(err))
			s.deferPoll(ctx, task, task.NotFoundCount, truncateSeedanceError(err))
		}
		return
	}
	if !task.CreatedAt.IsZero() && now.Sub(task.CreatedAt) > seedanceTaskMaxAge {
		log.Error("seedance.task_expired", zap.Float64("hold", task.HoldAmount), zap.Bool("success_observed", task.SuccessObserved))
		s.endTask(ctx, task, SeedanceTaskStatusExpired, "task older than 48h")
		return
	}
	if s.loadAccount == nil || s.queryStatus == nil {
		s.deferPoll(ctx, task, task.NotFoundCount, "status query unavailable")
		return
	}
	account, err := s.loadAccount(ctx, task.AccountID)
	if err != nil || account == nil {
		s.deferPoll(ctx, task, task.NotFoundCount, fmt.Sprintf("load account: %v", err))
		return
	}
	info, status, err := s.queryStatus(ctx, account, task.TaskKey)
	if status == http.StatusNotFound {
		notFound := task.NotFoundCount + 1
		if notFound >= seedanceNotFoundThreshold {
			log.Warn("seedance.task_not_found", zap.Int("not_found_count", notFound))
			s.endTask(ctx, task, SeedanceTaskStatusReleased, "upstream task not found")
			return
		}
		s.deferPoll(ctx, task, notFound, "upstream task not found")
		return
	}
	if err != nil || info == nil {
		s.deferPoll(ctx, task, 0, truncateSeedanceError(err))
		return
	}
	if SeedanceTerminalSuccess(info.Status) || SeedanceTerminalFailure(info.Status) {
		if err := s.finalizeOnce(ctx, task, info, true); err != nil && !errors.Is(err, errSeedanceRetryLater) {
			log.Warn("seedance.finalize_failed", zap.Error(err))
			s.deferPoll(ctx, task, 0, truncateSeedanceError(err))
		}
		return
	}
	s.deferPoll(ctx, task, 0, "")
}

func truncateSeedanceError(err error) string {
	if err == nil {
		return "empty status response"
	}
	msg := err.Error()
	if len(msg) > 500 {
		msg = msg[:500]
	}
	return msg
}

// ReportStuck logs an error-level summary of tasks needing manual review.
func (s *SeedanceBillingService) ReportStuck(ctx context.Context) {
	if s == nil || s.repo == nil {
		return
	}
	tasks, err := s.repo.ListSeedanceTasksByStatus(ctx, SeedanceTaskStatusStuck, 50)
	if err != nil || len(tasks) == 0 {
		return
	}
	ids := make([]int64, 0, len(tasks))
	held := 0.0
	for _, t := range tasks {
		ids = append(ids, t.ID)
		held += t.HoldAmount
	}
	logger.L().Error("seedance.stuck_tasks_need_review", zap.Int("count", len(tasks)), zap.Int64s("task_ids", ids), zap.Float64("frozen_total", held),
		zap.String("hint", "GET /api/v1/admin/seedance/tasks?status=stuck, POST /api/v1/admin/seedance/tasks/:id/resolve"))
}

// ListTasksByStatus lists Seedance tasks for admin review.
func (s *SeedanceBillingService) ListTasksByStatus(ctx context.Context, status string, limit int) ([]*SeedanceTask, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("seedance billing is not configured")
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return s.repo.ListSeedanceTasksByStatus(ctx, status, limit)
}

// Admin resolutions for stuck tasks.
const (
	SeedanceResolveRelease = "release"
	SeedanceResolveCapture = "capture"
)

// ErrSeedanceTaskNotStuck is returned when resolving a task that is not stuck.
var ErrSeedanceTaskNotStuck = errors.New("seedance task is not stuck")

// ResolveStuckTask releases (refund) or captures (bill the hold) a stuck task
// exactly once: the finalize claim and the stuck->terminal row transition are
// both conditional, so repeated or concurrent calls cannot move money twice.
func (s *SeedanceBillingService) ResolveStuckTask(ctx context.Context, id int64, action string) (*SeedanceTask, error) {
	if s == nil || s.repo == nil {
		return nil, errors.New("seedance billing is not configured")
	}
	task, err := s.repo.GetSeedanceTaskByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if task == nil || task.Status != SeedanceTaskStatusStuck {
		return task, ErrSeedanceTaskNotStuck
	}
	switch action {
	case SeedanceResolveRelease:
		err = s.release(ctx, task, SeedanceTaskStatusReleased, "admin release")
	case SeedanceResolveCapture:
		err = s.capture(ctx, task, "admin capture")
	default:
		return task, fmt.Errorf("unknown action %q (use release or capture)", action)
	}
	if errors.Is(err, ErrSeedanceTaskStateChanged) {
		return task, ErrSeedanceTaskNotStuck
	}
	if err != nil {
		return task, err
	}
	return s.repo.GetSeedanceTaskByID(ctx, id)
}
