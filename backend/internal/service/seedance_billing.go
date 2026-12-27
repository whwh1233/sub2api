package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"
)

// Seedance hold-and-settle billing (balance-billed groups only).
//
// Mirrors the upstream NewAPI flow. Before forwarding a create, an estimate is
// frozen from the user's balance and a "reserving" task row is inserted in the
// same transaction, so no hold can be orphaned. Once upstream accepts, the row
// becomes "pending" and a background poller follows the task without relying
// on client status polls:
//   - success: the first observation is snapshotted (tokens, resolution); the
//     actual usage is billed through RecordUsage, then the hold is refunded in
//     full (net effect: charge actual, refund or top up the difference).
//   - success that cannot be priced/tokenised, or that later expires/vanishes:
//     the hold is captured, i.e. billed through RecordUsage as a fixed charge
//     with the same request id, so it can never double-charge with a racing
//     normal settle (dedup lets exactly one charge win), then released.
//   - failure/cancel/expiry/vanished before any success: refund in full.
//
// Known accepted gap: if upstream accepted a create but the client-side call
// timed out (no task id), the reserving row is released after the cutoff and
// that video is free.

const (
	SeedanceTaskStatusReserving = "reserving"
	SeedanceTaskStatusPending   = "pending"
	SeedanceTaskStatusSettled   = "settled"
	SeedanceTaskStatusReleased  = "released"
	SeedanceTaskStatusExpired   = "expired"
	SeedanceTaskStatusStuck     = "stuck"

	seedanceHoldRequestPrefix     = "seedance_hold:"
	seedanceFinalizeRequestPrefix = "seedance_finalize:"
	seedanceReservingKeyPrefix    = "reserving:"

	seedanceDefaultDurationSeconds = 5
	seedanceAutoDurationSeconds    = 15
	seedanceHoldSafetyFactor       = 1.1
	seedanceVideoInputFactor       = 2.0

	seedancePollInterval    = 15 * time.Second
	seedancePollBatch       = 5
	seedanceStatusTimeout   = 30 * time.Second
	seedanceFinalizeTimeout = 60 * time.Second
	seedanceTaskWorkTimeout = 50 * time.Second // per claimed task (status query + finalize)
	seedancePollLease       = 5 * time.Minute  // > batch x task work timeout (250s) + margin
	// A create may legitimately still be forwarding for response_header_timeout
	// (600s default) plus slot waits; only release reserving rows well beyond it.
	seedanceReservingCutoff    = 30 * time.Minute
	seedancePriceFailMinSpan   = 5 * time.Minute // capture only if pricing kept failing this long
	seedanceStuckReportEvery   = 40              // poll rounds (~10 min) between stuck summaries
	seedancePollInitialDelay   = 30 * time.Second
	seedancePollMaxBackoff     = 2 * time.Minute
	seedanceTaskMaxAge         = 48 * time.Hour
	seedanceNotFoundThreshold  = 3
	seedancePriceFailThreshold = 3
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
	// ErrSeedanceTaskStateChanged means the row was no longer in the expected
	// status, so the finalize (and its money movement) was rolled back.
	ErrSeedanceTaskStateChanged = errors.New("seedance task state changed concurrently")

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
	HoldBillingModel  string
	HoldTokens        int
	Status            string
	Attempts          int
	NotFoundCount     int
	PriceFailCount    int
	SuccessObserved   bool
	SuccessTokens     int
	SuccessResolution string
	SuccessObservedAt *time.Time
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

// SeedanceFinalizeCommand refunds a hold exactly once and marks its task row
// (matched by hold id) terminal in the same transaction.
type SeedanceFinalizeCommand struct {
	SeedanceHoldCommand
	// ExpectedStatus must match the row's current status; the row transition
	// runs first and a mismatch rolls back the refund (ErrSeedanceTaskStateChanged).
	ExpectedStatus string
	TaskStatus     string
	ActualCost     *float64
	LastError      string
}

// SeedanceTaskActivation binds an accepted upstream task to a reserving row.
type SeedanceTaskActivation struct {
	TaskKey       string
	AccountID     int64
	UpstreamModel string
	OriginalModel string
	NextPollAt    time.Time
}

// SeedancePollUpdate records a non-terminal poll outcome.
type SeedancePollUpdate struct {
	NextPollAt     time.Time
	NotFoundCount  int
	PriceFailCount int
	LastError      string
}

// SeedanceTaskRepository persists Seedance tasks and their balance holds.
type SeedanceTaskRepository interface {
	// ReserveSeedanceHold moves cmd.Amount from balance to frozen_balance and
	// inserts task (status reserving) in one transaction. Strict: returns
	// ErrInsufficientBalance when balance < Amount.
	ReserveSeedanceHold(ctx context.Context, cmd *SeedanceHoldCommand, task *SeedanceTask) error
	// ActivateSeedanceTask flips a reserving row to pending with the upstream task key.
	ActivateSeedanceTask(ctx context.Context, holdID string, activation SeedanceTaskActivation) error
	GetSeedanceTaskByKey(ctx context.Context, taskKey string) (*SeedanceTask, error)
	ClaimDueSeedanceTasks(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]*SeedanceTask, error)
	UpdateSeedanceTaskPoll(ctx context.Context, id int64, update SeedancePollUpdate) error
	MarkSeedanceSuccessObserved(ctx context.Context, id int64, tokens int, resolution string, observedAt time.Time) error
	MarkSeedanceTaskStuck(ctx context.Context, id int64, lastError string) error
	GetSeedanceTaskByID(ctx context.Context, id int64) (*SeedanceTask, error)
	ListSeedanceTasksByStatus(ctx context.Context, status string, limit int) ([]*SeedanceTask, error)
	// FinalizeSeedanceHold refunds the hold exactly once and marks the row.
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

// SeedanceTokenPrice prices output tokens for a billing model: base is the
// price at multiplier 1 (used to decide whether a model is priced at all),
// actual applies the user/group/peak multiplier RecordUsage would use.
type SeedanceTokenPrice func(ctx context.Context, apiKey *APIKey, model string, tokens int) (base, actual float64, err error)

func (s *OpenAIGatewayService) seedanceTokenCost(ctx context.Context, apiKey *APIKey, model string, tokens int) (float64, float64, error) {
	if s == nil || s.billingService == nil || apiKey == nil {
		return 0, 0, ErrSeedanceHoldUnpriced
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
	cost, err := s.calculateOpenAIRecordUsageTokenCost(ctx, apiKey, model, multiplier, now, UsageTokens{OutputTokens: tokens}, 0, false, "", "", nil, false)
	if err != nil {
		return 0, 0, err
	}
	if cost == nil || !seedanceFiniteNonNegative(cost.TotalCost) || !seedanceFiniteNonNegative(cost.ActualCost) {
		return 0, 0, ErrSeedanceHoldUnpriced
	}
	// A zero actual cost (rate multiplier 0) is a valid price.
	return cost.TotalCost, cost.ActualCost, nil
}

func seedanceFiniteNonNegative(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

// ResolveSeedanceBillingModel picks the first candidate that can be priced.
func (s *OpenAIGatewayService) ResolveSeedanceBillingModel(ctx context.Context, apiKey *APIKey, model, resolution string) (string, bool) {
	return resolveSeedanceBillingModel(ctx, s.seedanceTokenCost, apiKey, model, resolution)
}

// resolveSeedanceBillingModel requires a positive base price, so a sibling
// configured without a price (0) cannot shadow the priced base model. The
// real multiplier is applied afterwards and may legitimately be 0.
func resolveSeedanceBillingModel(ctx context.Context, price SeedanceTokenPrice, apiKey *APIKey, model, resolution string) (string, bool) {
	for _, candidate := range SeedanceBillingModelCandidates(model, resolution) {
		if base, _, err := price(ctx, apiKey, candidate, 1_000_000); err == nil && base > 0 {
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
