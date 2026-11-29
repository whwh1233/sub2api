package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// Seedance hold-and-settle billing (balance-billed groups only).
//
// Mirrors the upstream NewAPI flow: an estimate is frozen from the user's
// balance when the task is accepted, a background poller follows the task
// without relying on client status polls, and on success the real usage is
// billed through the normal RecordUsage path while the hold is refunded in full
// (net effect: charge actual, refund or top up the difference). Failed,
// cancelled, vanished or expired tasks refund the hold in full.

const (
	SeedanceTaskStatusPending  = "pending"
	SeedanceTaskStatusSettled  = "settled"
	SeedanceTaskStatusReleased = "released"
	SeedanceTaskStatusExpired  = "expired"

	seedanceHoldRequestPrefix     = "seedance_hold:"
	seedanceFinalizeRequestPrefix = "seedance_finalize:"

	// SeedanceHoldOpRelease refunds the hold to the user's balance.
	SeedanceHoldOpRelease = "release"
	// SeedanceHoldOpCapture keeps the held amount as the charge (used only when
	// the actual usage can no longer be priced, so the task is never free).
	SeedanceHoldOpCapture = "capture"

	seedanceDefaultDurationSeconds = 5
	seedanceAutoDurationSeconds    = 15
	seedanceHoldSafetyFactor       = 1.1
	seedanceVideoInputFactor       = 2.0

	seedancePollInterval      = 15 * time.Second
	seedancePollBatch         = 20
	seedancePollLease         = 2 * time.Minute
	seedancePollInitialDelay  = 30 * time.Second
	seedancePollMaxBackoff    = 2 * time.Minute
	seedanceTaskMaxAge        = 48 * time.Hour
	seedanceNotFoundThreshold = 3
	seedanceStatusTimeout     = 30 * time.Second
	seedanceFinalizeTimeout   = 60 * time.Second
)

// seedanceTokensPerSecond approximates Ark output tokens per second of video,
// measured on real tasks: 720p 83,505 tokens / 4 s, 1080p 731,025 tokens / 15 s.
var seedanceTokensPerSecond = map[string]int{
	"480p":  9500,
	"720p":  21000,
	"1080p": 49000,
}

var (
	// ErrSeedanceHoldUnpriced is returned when no billing model can price the estimate.
	ErrSeedanceHoldUnpriced = errors.New("seedance pricing is not configured for this model")

	seedanceResolutionSuffix = regexp.MustCompile(`(?i)-(480p|720p|1080p)$`)
	seedanceResolutionFlag   = regexp.MustCompile(`(?i)--(?:resolution|rs)\s+(\S+)`)
	seedanceDurationFlag     = regexp.MustCompile(`(?i)--(?:duration|dur)\s+(-?\d+)`)
)

// SeedanceTask is the durable record of a balance-billed Seedance task.
type SeedanceTask struct {
	ID                int64
	TaskKey           string
	HoldID            string
	UserID            int64
	APIKeyID          int64
	GroupID           *int64
	AccountID         int64
	Model             string
	UpstreamModel     string
	OriginalModel     string
	RequestResolution string
	RequestDuration   int
	HasVideoInput     bool
	HoldAmount        float64
	Status            string
	Attempts          int
	NotFoundCount     int
	NextPollAt        time.Time
	LastError         string
	ActualCost        *float64
	CreatedAt         time.Time
	UpdatedAt         time.Time
	SettledAt         *time.Time
}

// SeedanceHoldCommand moves a Seedance hold between balance and frozen_balance.
type SeedanceHoldCommand struct {
	HoldID   string
	UserID   int64
	APIKeyID int64
	Amount   float64
}

// SeedanceFinalizeCommand finishes a hold exactly once and marks the task row.
type SeedanceFinalizeCommand struct {
	SeedanceHoldCommand
	Op         string // SeedanceHoldOpRelease / SeedanceHoldOpCapture
	TaskID     int64  // 0 when no task row exists yet
	TaskStatus string
	ActualCost *float64
	LastError  string
}

// SeedanceTaskRepository persists Seedance tasks and their balance holds.
type SeedanceTaskRepository interface {
	CreateSeedanceTask(ctx context.Context, task *SeedanceTask) error
	GetSeedanceTaskByKey(ctx context.Context, taskKey string) (*SeedanceTask, error)
	ClaimDueSeedanceTasks(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]*SeedanceTask, error)
	UpdateSeedanceTaskPoll(ctx context.Context, id int64, nextPollAt time.Time, notFoundCount int, lastError string) error
	// ReserveSeedanceHold moves Amount from balance to frozen_balance. Strict:
	// returns ErrInsufficientBalance when balance < Amount.
	ReserveSeedanceHold(ctx context.Context, cmd *SeedanceHoldCommand) error
	// FinalizeSeedanceHold releases or captures the hold exactly once (shared
	// finalize claim) and marks the task row terminal in the same transaction.
	// Returns applied=false when the hold was already finalized or never reserved.
	FinalizeSeedanceHold(ctx context.Context, cmd *SeedanceFinalizeCommand) (bool, error)
}

func SeedanceHoldRequestID(holdID string) string {
	return seedanceHoldRequestPrefix + strings.TrimSpace(holdID)
}

func SeedanceFinalizeRequestID(holdID string) string {
	return seedanceFinalizeRequestPrefix + strings.TrimSpace(holdID)
}

// SeedanceStatusInfo is the billing-relevant part of an Ark task status body.
type SeedanceStatusInfo struct {
	Status          string
	Model           string
	Resolution      string
	DurationSeconds int
	TotalTokens     int
}

// ParseSeedanceStatus extracts status/usage from an Ark task status response.
func ParseSeedanceStatus(body []byte) SeedanceStatusInfo {
	info := SeedanceStatusInfo{
		Status:     strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "status").String())),
		Model:      strings.TrimSpace(gjson.GetBytes(body, "model").String()),
		Resolution: normalizeSeedanceResolution(gjson.GetBytes(body, "resolution").String()),
	}
	if d := gjson.GetBytes(body, "duration"); d.Exists() {
		info.DurationSeconds = int(d.Int())
	}
	tokens := gjson.GetBytes(body, "usage.total_tokens").Int()
	if tokens <= 0 {
		tokens = gjson.GetBytes(body, "usage.completion_tokens").Int()
	}
	if tokens > 0 {
		info.TotalTokens = int(tokens)
	}
	return info
}

// SeedanceTerminalSuccess / SeedanceTerminalFailure classify Ark task states.
func SeedanceTerminalSuccess(status string) bool { return status == "succeeded" }

func SeedanceTerminalFailure(status string) bool {
	switch status {
	case "failed", "cancelled", "canceled", "expired":
		return true
	}
	return false
}

func normalizeSeedanceResolution(value string) string {
	v := strings.ToLower(strings.TrimSpace(value))
	if _, ok := seedanceTokensPerSecond[v]; ok {
		return v
	}
	return ""
}

// parseSeedanceTextFlags reads legacy "--rs 1080p --dur 10" prompt flags.
func parseSeedanceTextFlags(text string) (resolution string, duration int, hasDuration bool) {
	if m := seedanceResolutionFlag.FindStringSubmatch(text); len(m) == 2 {
		resolution = normalizeSeedanceResolution(m[1])
	}
	if m := seedanceDurationFlag.FindStringSubmatch(text); len(m) == 2 {
		var d int
		if _, err := fmt.Sscanf(m[1], "%d", &d); err == nil {
			duration, hasDuration = d, true
		}
	}
	return resolution, duration, hasDuration
}

// seedanceEstimateTokens returns the token estimate used for the hold.
func seedanceEstimateTokens(resolution string, durationSeconds int, durationSet, hasVideoInput bool) int {
	res := normalizeSeedanceResolution(resolution)
	if res == "" {
		res = "1080p"
	}
	duration := durationSeconds
	switch {
	case !durationSet:
		duration = seedanceDefaultDurationSeconds
	case duration <= 0:
		duration = seedanceAutoDurationSeconds
	}
	tokens := float64(duration * seedanceTokensPerSecond[res])
	if hasVideoInput {
		tokens *= seedanceVideoInputFactor
	}
	return int(tokens)
}

// SeedanceBillingModelCandidates returns resolution-specific billing model names
// first, so that a 720p model name cannot be used to buy 1080p at 720p prices.
func SeedanceBillingModelCandidates(model, resolution string) []string {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil
	}
	res := normalizeSeedanceResolution(resolution)
	out := make([]string, 0, 2)
	if res != "" {
		if seedanceResolutionSuffix.MatchString(model) {
			out = append(out, seedanceResolutionSuffix.ReplaceAllString(model, "-"+res))
		} else {
			out = append(out, model+"-"+res)
		}
	}
	if len(out) == 0 || !strings.EqualFold(out[0], model) {
		out = append(out, model)
	}
	return out
}

// seedanceTokenCost prices output tokens for a billing model with the same
// group/channel pricing and user multiplier RecordUsage would use.
func (s *OpenAIGatewayService) seedanceTokenCost(ctx context.Context, apiKey *APIKey, model string, tokens int) (float64, error) {
	if s == nil || s.billingService == nil || apiKey == nil {
		return 0, ErrSeedanceHoldUnpriced
	}
	multiplier := 1.0
	if s.cfg != nil {
		multiplier = s.cfg.Default.RateMultiplier
	}
	if apiKey.GroupID != nil && apiKey.Group != nil {
		userID := apiKey.UserID
		if apiKey.User != nil {
			userID = apiKey.User.ID
		}
		multiplier = s.ResolveUserGroupRateMultiplier(ctx, userID, *apiKey.GroupID, apiKey.Group.RateMultiplier)
	}
	now := time.Now()
	multiplier, _ = computePeakAwareMultipliers(apiKey, multiplier, now)
	cost, err := s.calculateOpenAIRecordUsageTokenCost(ctx, apiKey, model, multiplier, now, UsageTokens{OutputTokens: tokens}, "", "", nil, false)
	if err != nil {
		return 0, err
	}
	if cost == nil || !validCost(cost.ActualCost) {
		return 0, ErrSeedanceHoldUnpriced
	}
	return cost.ActualCost, nil
}

// ResolveSeedanceBillingModel picks the first candidate that can be priced.
func (s *OpenAIGatewayService) ResolveSeedanceBillingModel(ctx context.Context, apiKey *APIKey, model, resolution string) (string, bool) {
	return resolveSeedanceBillingModel(ctx, s.seedanceTokenCost, apiKey, model, resolution)
}

func resolveSeedanceBillingModel(ctx context.Context, price func(context.Context, *APIKey, string, int) (float64, error), apiKey *APIKey, model, resolution string) (string, bool) {
	for _, candidate := range SeedanceBillingModelCandidates(model, resolution) {
		if _, err := price(ctx, apiKey, candidate, 1_000_000); err == nil {
			return candidate, true
		}
	}
	return strings.TrimSpace(model), false
}

func (s *SeedanceBillingService) resolveBillingModel(ctx context.Context, apiKey *APIKey, model, resolution string) (string, bool) {
	if s.priceTokens == nil {
		return strings.TrimSpace(model), false
	}
	return resolveSeedanceBillingModel(ctx, s.priceTokens, apiKey, model, resolution)
}

// QuerySeedanceTaskStatus fetches an Ark task status without a gin context.
func (s *OpenAIGatewayService) QuerySeedanceTaskStatus(ctx context.Context, account *Account, taskKey string) (*SeedanceStatusInfo, int, error) {
	if s == nil || account == nil {
		return nil, 0, errors.New("seedance status query requires an account")
	}
	base, err := s.validateUpstreamBaseURL(account.GetCredential("base_url"))
	if err != nil {
		return nil, 0, err
	}
	target, err := buildSeedanceURL(base, SeedanceEndpointStatus, strings.TrimPrefix(strings.TrimSpace(taskKey), "seedance:"))
	if err != nil {
		return nil, 0, err
	}
	token := strings.TrimSpace(account.GetCredential("api_key"))
	if token == "" {
		return nil, 0, errors.New("seedance account missing api_key")
	}
	ctx, cancel := context.WithTimeout(ctx, seedanceStatusTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode >= 300 {
		return nil, resp.StatusCode, fmt.Errorf("seedance status upstream returned %d: %s", resp.StatusCode, strings.TrimSpace(string(bytes.TrimSpace(body[:min(len(body), 200)]))))
	}
	info := ParseSeedanceStatus(body)
	return &info, resp.StatusCode, nil
}

// SeedanceHold is a reserved create-time hold not yet bound to a task row.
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
	priceTokens func(ctx context.Context, apiKey *APIKey, model string, tokens int) (float64, error)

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
func (s *SeedanceBillingService) SetTokenPricer(fn func(ctx context.Context, apiKey *APIKey, model string, tokens int) (float64, error)) {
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
func (s *SeedanceBillingService) ReserveCreateHold(ctx context.Context, apiKey *APIKey, info GrokMediaRequestInfo) (*SeedanceHold, error) {
	resolution := normalizeSeedanceResolution(info.Resolution)
	estimateResolution := resolution
	if estimateResolution == "" {
		estimateResolution = "1080p"
	}
	billingModel, priced := s.resolveBillingModel(ctx, apiKey, info.Model, estimateResolution)
	if !priced {
		return nil, ErrSeedanceHoldUnpriced
	}
	tokens := seedanceEstimateTokens(resolution, info.DurationSeconds, info.DurationSet, info.HasVideoInput)
	cost, err := s.priceTokens(ctx, apiKey, billingModel, tokens)
	if err != nil {
		return nil, ErrSeedanceHoldUnpriced
	}
	hold := &SeedanceHold{
		ID:              uuid.NewString(),
		UserID:          apiKey.User.ID,
		APIKeyID:        apiKey.ID,
		Amount:          roundSeedanceAmount(cost * seedanceHoldSafetyFactor),
		BillingModel:    billingModel,
		Resolution:      resolution,
		DurationSeconds: info.DurationSeconds,
		HasVideoInput:   info.HasVideoInput,
	}
	if err := s.repo.ReserveSeedanceHold(ctx, &SeedanceHoldCommand{HoldID: hold.ID, UserID: hold.UserID, APIKeyID: hold.APIKeyID, Amount: hold.Amount}); err != nil {
		return nil, err
	}
	s.invalidateUser(ctx, hold.UserID)
	return hold, nil
}

func roundSeedanceAmount(v float64) float64 {
	const scale = 1e8
	return float64(int64(v*scale+0.5)) / scale
}

// ReleaseUncommittedHold refunds a hold whose task was never registered.
func (s *SeedanceBillingService) ReleaseUncommittedHold(ctx context.Context, hold *SeedanceHold) {
	if s == nil || hold == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seedanceFinalizeTimeout)
	defer cancel()
	cmd := &SeedanceFinalizeCommand{
		SeedanceHoldCommand: SeedanceHoldCommand{HoldID: hold.ID, UserID: hold.UserID, APIKeyID: hold.APIKeyID, Amount: hold.Amount},
		Op:                  SeedanceHoldOpRelease,
	}
	if _, err := s.repo.FinalizeSeedanceHold(ctx, cmd); err != nil {
		logger.L().Error("seedance.hold_release_failed", zap.String("hold_id", hold.ID), zap.Int64("user_id", hold.UserID), zap.Error(err))
		return
	}
	s.invalidateUser(ctx, hold.UserID)
}

// RegisterTask binds an accepted upstream task to its hold (retries once).
func (s *SeedanceBillingService) RegisterTask(ctx context.Context, hold *SeedanceHold, taskKey string, apiKey *APIKey, account *Account, model, upstreamModel, originalModel string) error {
	if s == nil || hold == nil || apiKey == nil || account == nil || strings.TrimSpace(taskKey) == "" {
		return errors.New("seedance task registration is incomplete")
	}
	now := s.now()
	task := &SeedanceTask{
		TaskKey:           strings.TrimSpace(taskKey),
		HoldID:            hold.ID,
		UserID:            hold.UserID,
		APIKeyID:          hold.APIKeyID,
		GroupID:           apiKey.GroupID,
		AccountID:         account.ID,
		Model:             strings.TrimSpace(model),
		UpstreamModel:     strings.TrimSpace(upstreamModel),
		OriginalModel:     strings.TrimSpace(originalModel),
		RequestResolution: hold.Resolution,
		RequestDuration:   hold.DurationSeconds,
		HasVideoInput:     hold.HasVideoInput,
		HoldAmount:        hold.Amount,
		Status:            SeedanceTaskStatusPending,
		NextPollAt:        now.Add(seedancePollInitialDelay),
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	ctx = context.WithoutCancel(ctx)
	err := s.repo.CreateSeedanceTask(ctx, task)
	if err != nil {
		err = s.repo.CreateSeedanceTask(ctx, task)
	}
	return err
}

// ObserveStatus handles a client status poll. It returns true when the task is
// managed by hold-and-settle billing (the legacy poll billing must be skipped).
func (s *SeedanceBillingService) ObserveStatus(ctx context.Context, taskKey string, userID, apiKeyID int64, info *SeedanceStatusInfo) bool {
	if s == nil || s.repo == nil {
		return false
	}
	task, err := s.repo.GetSeedanceTaskByKey(ctx, taskKey)
	if err != nil {
		logger.L().Warn("seedance.task_lookup_failed", zap.String("task", taskKey), zap.Error(err))
		return false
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
			fctx, cancel := context.WithTimeout(context.Background(), seedanceFinalizeTimeout)
			defer cancel()
			if err := s.finalize(fctx, task, &snapshot); err != nil {
				logger.L().Warn("seedance.status_poll_finalize_failed", zap.String("task", task.TaskKey), zap.Error(err))
			}
		}()
	}
	return true
}

// finalize settles or releases a pending task for a terminal status.
func (s *SeedanceBillingService) finalize(ctx context.Context, task *SeedanceTask, info *SeedanceStatusInfo) error {
	if SeedanceTerminalSuccess(info.Status) {
		return s.settle(ctx, task, info)
	}
	return s.release(ctx, task, SeedanceTaskStatusReleased, "upstream status "+info.Status)
}

func (s *SeedanceBillingService) release(ctx context.Context, task *SeedanceTask, status, reason string) error {
	_, err := s.repo.FinalizeSeedanceHold(ctx, &SeedanceFinalizeCommand{
		SeedanceHoldCommand: SeedanceHoldCommand{HoldID: task.HoldID, UserID: task.UserID, APIKeyID: task.APIKeyID, Amount: task.HoldAmount},
		Op:                  SeedanceHoldOpRelease,
		TaskID:              task.ID,
		TaskStatus:          status,
		LastError:           reason,
	})
	if err != nil {
		return err
	}
	s.invalidateUser(ctx, task.UserID)
	return nil
}

func (s *SeedanceBillingService) settle(ctx context.Context, task *SeedanceTask, info *SeedanceStatusInfo) error {
	if info.TotalTokens <= 0 {
		return errors.New("seedance succeeded without usage tokens")
	}
	if s.loadAPIKey == nil || s.loadAccount == nil || s.recordUsage == nil || s.priceTokens == nil {
		return errors.New("seedance settlement dependencies are not configured")
	}
	apiKey, err := s.loadAPIKey(ctx, task.APIKeyID)
	if err != nil || apiKey == nil {
		return fmt.Errorf("load api key %d: %w", task.APIKeyID, err)
	}
	account, err := s.loadAccount(ctx, task.AccountID)
	if err != nil || account == nil {
		return fmt.Errorf("load account %d: %w", task.AccountID, err)
	}
	resolution := firstNonEmpty(info.Resolution, task.RequestResolution)
	billingModel, priced := s.resolveBillingModel(ctx, apiKey, task.Model, resolution)
	if !priced {
		// Never make a finished video free: keep the hold as the charge.
		logger.L().Error("seedance.settle_unpriced_hold_captured", zap.String("task", task.TaskKey), zap.String("model", task.Model), zap.Float64("hold", task.HoldAmount))
		actual := task.HoldAmount
		_, err := s.repo.FinalizeSeedanceHold(ctx, &SeedanceFinalizeCommand{
			SeedanceHoldCommand: SeedanceHoldCommand{HoldID: task.HoldID, UserID: task.UserID, APIKeyID: task.APIKeyID, Amount: task.HoldAmount},
			Op:                  SeedanceHoldOpCapture,
			TaskID:              task.ID,
			TaskStatus:          SeedanceTaskStatusSettled,
			ActualCost:          &actual,
			LastError:           "pricing unavailable; hold captured",
		})
		if err == nil {
			s.invalidateUser(ctx, task.UserID)
		}
		return err
	}
	actual, costErr := s.priceTokens(ctx, apiKey, billingModel, info.TotalTokens)
	result := &OpenAIForwardResult{
		RequestID:     StableGrokVideoBillingRequestID(task.TaskKey),
		ResponseID:    task.TaskKey,
		Model:         task.Model,
		BillingModel:  billingModel,
		UpstreamModel: firstNonEmpty(info.Model, task.UpstreamModel),
		Usage:         OpenAIUsage{OutputTokens: info.TotalTokens},
		Duration:      GrokVideoE2EDuration(task.CreatedAt.UTC().Format(time.RFC3339Nano), s.now()),
	}
	var quotaUpdater APIKeyQuotaUpdater
	if s.apiKeys != nil {
		quotaUpdater = s.apiKeys
	}
	if err := s.recordUsage(ctx, &OpenAIRecordUsageInput{
		Result:             result,
		APIKey:             apiKey,
		User:               apiKey.User,
		Account:            account,
		InboundEndpoint:    "/api/v3/contents/generations/tasks",
		UpstreamEndpoint:   "/api/v3/contents/generations/tasks",
		RequestPayloadHash: HashUsageRequestPayload([]byte(task.TaskKey)),
		APIKeyService:      quotaUpdater,
		QuotaPlatform:      QuotaPlatform(ctx, apiKey),
		ChannelUsageFields: ChannelUsageFields{OriginalModel: firstNonEmpty(task.OriginalModel, task.Model), ChannelMappedModel: task.Model},
	}); err != nil {
		return fmt.Errorf("record seedance usage: %w", err)
	}
	var actualPtr *float64
	if costErr == nil {
		actualPtr = &actual
	}
	_, err = s.repo.FinalizeSeedanceHold(ctx, &SeedanceFinalizeCommand{
		SeedanceHoldCommand: SeedanceHoldCommand{HoldID: task.HoldID, UserID: task.UserID, APIKeyID: task.APIKeyID, Amount: task.HoldAmount},
		Op:                  SeedanceHoldOpRelease,
		TaskID:              task.ID,
		TaskStatus:          SeedanceTaskStatusSettled,
		ActualCost:          actualPtr,
	})
	if err != nil {
		return err
	}
	s.invalidateUser(ctx, task.UserID)
	return nil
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
			s.PollOnce(ctx)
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
	now := s.now()
	tasks, err := s.repo.ClaimDueSeedanceTasks(ctx, now, seedancePollBatch, seedancePollLease)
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
		s.pollTask(ctx, task, now)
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

func (s *SeedanceBillingService) pollTask(ctx context.Context, task *SeedanceTask, now time.Time) {
	log := logger.L().With(zap.String("component", "service.seedance_billing"), zap.String("task", task.TaskKey), zap.Int64("user_id", task.UserID))
	if !task.CreatedAt.IsZero() && now.Sub(task.CreatedAt) > seedanceTaskMaxAge {
		log.Error("seedance.task_expired_hold_released", zap.Float64("hold", task.HoldAmount))
		if err := s.release(ctx, task, SeedanceTaskStatusExpired, "task older than 48h"); err != nil {
			log.Error("seedance.expire_release_failed", zap.Error(err))
		}
		return
	}
	next := now.Add(seedanceBackoff(task.Attempts))
	if s.loadAccount == nil || s.queryStatus == nil {
		_ = s.repo.UpdateSeedanceTaskPoll(ctx, task.ID, next, task.NotFoundCount, "status query unavailable")
		return
	}
	account, err := s.loadAccount(ctx, task.AccountID)
	if err != nil || account == nil {
		_ = s.repo.UpdateSeedanceTaskPoll(ctx, task.ID, next, task.NotFoundCount, fmt.Sprintf("load account: %v", err))
		return
	}
	info, status, err := s.queryStatus(ctx, account, task.TaskKey)
	if status == http.StatusNotFound {
		notFound := task.NotFoundCount + 1
		if notFound >= seedanceNotFoundThreshold {
			log.Warn("seedance.task_not_found_hold_released", zap.Int("not_found_count", notFound))
			if relErr := s.release(ctx, task, SeedanceTaskStatusReleased, "upstream task not found"); relErr != nil {
				log.Error("seedance.not_found_release_failed", zap.Error(relErr))
			}
			return
		}
		_ = s.repo.UpdateSeedanceTaskPoll(ctx, task.ID, next, notFound, "upstream task not found")
		return
	}
	if err != nil || info == nil {
		_ = s.repo.UpdateSeedanceTaskPoll(ctx, task.ID, next, 0, truncateSeedanceError(err))
		return
	}
	if SeedanceTerminalSuccess(info.Status) || SeedanceTerminalFailure(info.Status) {
		if err := s.finalize(ctx, task, info); err != nil {
			log.Warn("seedance.finalize_failed", zap.Error(err))
			_ = s.repo.UpdateSeedanceTaskPoll(ctx, task.ID, next, 0, truncateSeedanceError(err))
		}
		return
	}
	_ = s.repo.UpdateSeedanceTaskPoll(ctx, task.ID, next, 0, "")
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
