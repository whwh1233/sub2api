package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

const (
	SeedanceEndpointCreate           GrokMediaEndpoint        = "seedance_create"
	SeedanceEndpointStatus           GrokMediaEndpoint        = "seedance_status"
	SeedanceEndpointDelete           GrokMediaEndpoint        = "seedance_delete"
	OpenAIEndpointCapabilitySeedance OpenAIEndpointCapability = "seedance"
)

func (e GrokMediaEndpoint) IsSeedance() bool {
	return e == SeedanceEndpointCreate || e == SeedanceEndpointStatus || e == SeedanceEndpointDelete
}

// SeedanceTaskKey isolates ownership and billing keys from other video providers.
func SeedanceTaskKey(id string) string { return "seedance:" + strings.TrimSpace(id) }

func ParseSeedanceRequest(body []byte) (GrokMediaRequestInfo, error) {
	var info GrokMediaRequestInfo
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return info, fmt.Errorf("request body must be a JSON object")
	}
	model := gjson.GetBytes(body, "model")
	if model.Type != gjson.String || strings.TrimSpace(model.String()) == "" {
		return info, fmt.Errorf("model is required")
	}
	content := gjson.GetBytes(body, "content")
	if !content.IsArray() || len(content.Array()) == 0 {
		return info, fmt.Errorf("content must be a non-empty array")
	}
	info.Model = strings.TrimSpace(model.String())
	var texts []string
	for _, item := range content.Array() {
		switch item.Get("type").String() {
		case "text":
			texts = append(texts, item.Get("text").String())
		case "image_url":
			info.InputImageURLs = append(info.InputImageURLs, item.Get("image_url.url").String())
		case "video_url":
			info.HasVideoInput = true
		}
	}
	info.Prompt = strings.Join(texts, "\n")
	flagResolution, flagDuration, flagDurationSet := parseSeedanceTextFlags(info.Prompt)
	info.Resolution = normalizeSeedanceResolution(gjson.GetBytes(body, "resolution").String())
	if info.Resolution == "" {
		info.Resolution = flagResolution
	}
	if duration := gjson.GetBytes(body, "duration"); duration.Exists() {
		info.DurationSet = true
		if duration.Type == gjson.Number {
			info.DurationSeconds = int(duration.Int())
		} else {
			info.DurationSeconds = -1 // invalid/auto: estimate with the maximum
		}
	} else if flagDurationSet {
		info.DurationSet = true
		info.DurationSeconds = flagDuration
	}
	return info, nil
}

// stripSeedanceCallback removes client callback URLs: Ark would otherwise call
// the client directly with upstream task details, bypassing the gateway.
func stripSeedanceCallback(body []byte) ([]byte, error) {
	if !gjson.GetBytes(body, "callback_url").Exists() {
		return body, nil
	}
	return sjson.DeleteBytes(body, "callback_url")
}

func buildSeedanceURL(base string, endpoint GrokMediaEndpoint, taskID string) (string, error) {
	base = strings.TrimRight(base, "/")
	// Accept an origin, a proxy prefix, or the full Ark API base.
	if !strings.HasSuffix(base, "/api/v3") && !strings.HasSuffix(base, "/v3") {
		base += "/api/v3"
	}
	base += "/contents/generations/tasks"
	if endpoint != SeedanceEndpointCreate {
		if err := validateUpstreamPathSegment("Seedance task ID", taskID); err != nil || strings.TrimSpace(taskID) == "" {
			return "", fmt.Errorf("invalid Seedance task ID")
		}
		base += "/" + taskID
	}
	return base, nil
}

// ForwardSeedance preserves the Ark protocol, including multimodal content and
// future fields. Only model is rewritten using the account's configured mapping.
func (s *OpenAIGatewayService) ForwardSeedance(ctx context.Context, c *gin.Context, account *Account, endpoint GrokMediaEndpoint, taskID string, body []byte) (*OpenAIForwardResult, error) {
	if !account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilitySeedance) || !endpoint.IsSeedance() {
		return nil, fmt.Errorf("seedance requires an OpenAI API key account with a custom base URL")
	}
	base, err := s.validateUpstreamBaseURL(account.GetCredential("base_url"))
	if err != nil {
		return nil, err
	}
	target, err := buildSeedanceURL(base, endpoint, strings.TrimPrefix(taskID, "seedance:"))
	if err != nil {
		return nil, err
	}
	model, upstreamModel := "", ""
	method := http.MethodGet
	switch endpoint {
	case SeedanceEndpointCreate:
		info, parseErr := ParseSeedanceRequest(body)
		if parseErr != nil {
			return nil, parseErr
		}
		model = info.Model
		upstreamModel = account.GetMappedModel(model)
		body, err = sjson.SetBytes(body, "model", upstreamModel)
		if err != nil {
			return nil, err
		}
		body, err = stripSeedanceCallback(body)
		if err != nil {
			return nil, err
		}
		method = http.MethodPost
	case SeedanceEndpointDelete:
		method = http.MethodDelete
	}
	token := strings.TrimSpace(account.GetCredential("api_key"))
	if token == "" {
		return nil, fmt.Errorf("seedance account missing api_key")
	}
	started := time.Now()
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	resp, err := s.httpUpstream.Do(req, proxy, account.ID, account.Concurrency)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		return nil, err
	}
	// Do not retry ambiguous asynchronous creates: the upstream may already have
	// accepted a billable job. Never pass the upstream error body through: relay
	// errors carry our upstream balance, pre-deduct rules and relay identity.
	if resp.StatusCode >= 300 {
		status, payload := sanitizeSeedanceUpstreamError(resp.StatusCode, responseBody)
		logger.L().Warn("seedance.upstream_error",
			zap.Int64("account_id", account.ID),
			zap.String("endpoint", string(endpoint)),
			zap.Int("upstream_status", resp.StatusCode),
			zap.Int("client_status", status),
			zap.String("upstream_body", truncateSeedanceLog(responseBody)),
		)
		c.Data(status, "application/json; charset=utf-8", payload)
		return nil, fmt.Errorf("seedance upstream status %d", resp.StatusCode)
	}
	result := &OpenAIForwardResult{Model: model, BillingModel: model, UpstreamModel: upstreamModel, Duration: time.Since(started), ResponseHeaders: resp.Header.Clone()}
	if endpoint == SeedanceEndpointCreate {
		id := strings.TrimSpace(gjson.GetBytes(responseBody, "id").String())
		if id == "" {
			return nil, fmt.Errorf("seedance create response missing task ID")
		}
		result.ResponseID = SeedanceTaskKey(id)
	}
	if endpoint == SeedanceEndpointStatus {
		result.ResponseID = taskID
		status := ParseSeedanceStatus(responseBody)
		result.UpstreamModel = status.Model
		result.SeedanceStatus = &status
		if SeedanceTerminalSuccess(status.Status) {
			// Ark bills total tokens (video edits include input video tokens).
			result.Usage.OutputTokens = max(0, status.TotalTokens)
		}
	}
	writeGrokMediaResponse(c, resp, sanitizeSeedanceSuccessBody(responseBody), s.responseHeaderFilter)
	return result, nil
}

// seedanceRelayOnlyFields are added by relay platforms (NewAPI and similar) on
// top of the official Ark task object. They expose upstream pricing (for
// example group_ratio = our upstream discount) and must never reach users.
var seedanceRelayOnlyFields = []string{
	"group_ratio", "model_ratio", "model_price", "completion_ratio",
	"quota", "pre_consumed_quota", "actual_quota", "other",
	"user_id", "token_id", "channel_id",
}

// sanitizeSeedanceSuccessBody drops relay-only billing fields from a 2xx task
// response. Official Ark fields (id, model, status, content, usage, ...) stay.
func sanitizeSeedanceSuccessBody(body []byte) []byte {
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return body
	}
	out := body
	for _, field := range seedanceRelayOnlyFields {
		if gjson.GetBytes(out, field).Exists() {
			if next, err := sjson.DeleteBytes(out, field); err == nil {
				out = next
			}
		}
	}
	return out
}

var (
	seedanceErrorCodePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]{0,63}$`)
	seedanceRequestIDPattern = regexp.MustCompile(`(?i)\s*[(（]?\s*request[ _-]?id\s*[:：]\s*[A-Za-z0-9_-]+\s*[)）]?`)
	// Messages mentioning money, quota, keys, relay software or URLs are replaced
	// with a generic text instead of being shown to the user.
	seedanceUnsafeMessageTerms = []string{
		"¥", "$", "额度", "余额", "预扣", "扣费", "充值", "quota", "balance", "credit", "billing",
		"new-api", "newapi", "one-api", "oneapi", "channel", "渠道", "分组", "group", "ratio",
		"token", "api key", "apikey", "令牌", "http://", "https://",
	}
)

// sanitizeSeedanceUpstreamError maps an upstream error to a client status and an
// OpenAI-style error body without upstream-specific details.
//   - 400/404/422 (request problems): keep the status; keep the official Ark
//     error code and message only when the message is free of sensitive terms.
//   - 429: busy, retry later.
//   - 401/402/403 and others (upstream account, balance, permission) and 5xx:
//     the user cannot fix these, so report the service as unavailable.
func sanitizeSeedanceUpstreamError(upstreamStatus int, body []byte) (int, []byte) {
	status := http.StatusServiceUnavailable
	errType := "upstream_error"
	message := "Seedance video service is temporarily unavailable, please retry later"
	code := ""
	switch {
	case upstreamStatus == http.StatusBadRequest || upstreamStatus == http.StatusNotFound || upstreamStatus == http.StatusUnprocessableEntity:
		status = upstreamStatus
		errType = "invalid_request_error"
		message = "Invalid Seedance request"
		if upstreamStatus == http.StatusNotFound {
			errType = "not_found_error"
			message = "Seedance task not found"
		}
		upstreamCode := strings.TrimSpace(gjson.GetBytes(body, "error.code").String())
		upstreamMessage := strings.TrimSpace(gjson.GetBytes(body, "error.message").String())
		upstreamMessage = strings.TrimSpace(seedanceRequestIDPattern.ReplaceAllString(upstreamMessage, ""))
		if upstreamMessage != "" && seedanceMessageIsSafe(upstreamMessage) {
			message = upstreamMessage
			if seedanceErrorCodePattern.MatchString(upstreamCode) {
				code = upstreamCode
			}
		}
	case upstreamStatus == http.StatusTooManyRequests:
		status = http.StatusTooManyRequests
		errType = "rate_limit_error"
		message = "Seedance video service is busy, please retry later"
	case upstreamStatus >= 500:
		status = http.StatusBadGateway
	}
	errObj := map[string]any{"message": message, "type": errType}
	if code != "" {
		errObj["code"] = code
	}
	payload, err := json.Marshal(map[string]any{"error": errObj})
	if err != nil {
		payload = []byte(`{"error":{"message":"Seedance video service is temporarily unavailable, please retry later","type":"upstream_error"}}`)
	}
	return status, payload
}

func seedanceMessageIsSafe(message string) bool {
	if len(message) > 500 {
		return false
	}
	lower := strings.ToLower(message)
	for _, term := range seedanceUnsafeMessageTerms {
		if strings.Contains(lower, term) {
			return false
		}
	}
	return true
}

func truncateSeedanceLog(body []byte) string {
	const limit = 2048
	if len(body) > limit {
		return string(body[:limit]) + "...(truncated)"
	}
	return string(body)
}
