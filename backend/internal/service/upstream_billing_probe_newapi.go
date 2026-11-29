package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
)

// new-api (QuantumNous/new-api, one-api forks) upstreams do not serve
// /v1/sub2api/billing. They do serve GET /api/log/token, authenticated with the
// same sk- key we relay with, which returns the token's most recent consume
// logs. Each consume log carries the group ratio new-api actually charged
// (other.group_ratio, already resolved against any per-user special ratio), so
// the newest logs tell us the upstream's current account multiplier without any
// extra credential.
//
// The endpoint has no pagination (page_size is ignored, it always returns the
// latest ~1000 rows, oldest first). With gzip the transfer is ~50-70KB; the
// decompressed body is ~1MB and is decoded once and discarded.
const (
	upstreamBillingProbeNewAPILogPath = "/api/log/token"
	// Decompressed body ceiling for the token-log endpoint (1000 rows ≈ 1MB).
	upstreamBillingProbeNewAPIMaxBodyBytes   = 8 << 20
	upstreamBillingProbeNewAPIRequestTimeout = 20 * time.Second
	// A newest consume log older than this no longer describes the current
	// price; such a probe is recorded as failed and nothing is written back.
	upstreamBillingProbeNewAPIMaxLogAge = 72 * time.Hour
	// The newest N consume logs must agree on group and ratio before the value
	// is trusted. Protects against a single outlier row and against keys whose
	// group is "auto" and hops between groups.
	upstreamBillingProbeNewAPIConfirmLogs   = 2
	upstreamBillingProbeNewAPIMaxGroupRunes = 64
	newAPILogTypeConsume                    = 2

	UpstreamBillingProbeSourceNewAPITokenLog = "newapi_token_log"
)

var (
	errNewAPINoConsumeLog   = errors.New("newapi_no_consume_log")
	errNewAPILogStale       = errors.New("newapi_log_stale")
	errNewAPIUnconfirmed    = errors.New("newapi_ratio_unconfirmed")
	errNewAPIRejected       = errors.New("newapi_rejected")
	errNewAPIInvalidPayload = errors.New("newapi_invalid_response")
)

type newAPITokenLogEnvelope struct {
	Success *bool           `json:"success"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

type newAPITokenLogEntry struct {
	ID        int64           `json:"id"`
	CreatedAt int64           `json:"created_at"`
	Type      int             `json:"type"`
	Group     string          `json:"group"`
	Other     json.RawMessage `json:"other"`
}

type newAPIConsumeSample struct {
	id        int64
	createdAt time.Time
	group     string
	ratio     float64
}

func (s *UpstreamBillingProbeService) probeNewAPIAccount(
	ctx context.Context,
	account *Account,
	intervalMinutes int,
	now time.Time,
) (*UpstreamBillingProbeSnapshot, error) {
	data, reply, err := s.fetchNewAPITokenLogBilling(ctx, account, now)
	if errors.Is(err, ErrUpstreamBillingProbeIdentityChanged) {
		return nil, err
	}
	if err != nil {
		return s.persistProbeFailure(ctx, account, intervalMinutes, now, reply.status, err.Error(), reply.retryAfter)
	}
	return s.persistProbeSuccess(ctx, account, intervalMinutes, now, reply.status, data, BillingGroupInfo{})
}

func (s *UpstreamBillingProbeService) fetchNewAPITokenLogBilling(
	ctx context.Context,
	account *Account,
	now time.Time,
) (map[string]any, upstreamBillingReply, error) {
	var reply upstreamBillingReply
	if s.accountTestService == nil || s.accountTestService.httpUpstream == nil {
		return nil, reply, errors.New("transport_unavailable")
	}
	apiKey := account.GetCredential("api_key")
	if apiKey == "" {
		return nil, reply, errors.New("missing_api_key")
	}
	baseURL := upstreamBillingProbeRawBaseURL(account)
	// Never present the key to an official provider API path (OpenAI accounts
	// with an empty base_url probed api.openai.com for the sub2api endpoint).
	if upstreamBillingProbeTargetIsOfficialAPI(baseURL) {
		return nil, reply, errBillingUnsupported
	}
	normalizedBaseURL, err := s.accountTestService.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, reply, errors.New("invalid_base_url")
	}
	logURL, err := newAPITokenLogURL(normalizedBaseURL)
	if err != nil {
		return nil, reply, errors.New("invalid_base_url")
	}
	proxyURL, err := upstreamBillingProbeProxyURL(account)
	if err != nil {
		return nil, reply, err
	}

	probeCtx, cancel := context.WithTimeout(ctx, upstreamBillingProbeNewAPIRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, logURL, nil)
	if err != nil {
		return nil, reply, errors.New("request_build_failed")
	}
	reqCtx := WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileDefault)
	req = req.WithContext(WithHTTPUpstreamRedirectsDisabled(reqCtx))
	req.Header.Set("Accept", "application/json")
	// The upstream transport decompresses explicitly requested encodings.
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	var tlsProfile *tlsfingerprint.Profile
	if s.accountTestService.tlsFPProfileService != nil {
		tlsProfile = s.accountTestService.tlsFPProfileService.ResolveTLSProfile(account)
	}
	resp, err := s.accountTestService.httpUpstream.DoWithTLS(req, proxyURL, account.ID, account.Concurrency, tlsProfile)
	if err != nil {
		return nil, reply, errors.New("request_failed")
	}
	if resp == nil || resp.Body == nil {
		return nil, reply, errors.New("empty_response")
	}
	defer func() { _ = resp.Body.Close() }()
	reply.status = resp.StatusCode
	reply.retryAfter = retryAfter(resp.Header, now)
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, upstreamBillingProbeNewAPIMaxBodyBytes+1))
	if readErr != nil {
		return nil, reply, errors.New("response_read_failed")
	}
	if len(body) > upstreamBillingProbeNewAPIMaxBodyBytes {
		return nil, reply, errors.New("response_too_large")
	}

	envelope, isNewAPI := decodeNewAPIEnvelope(body)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		// Transient on a host that already answered the sub2api probe.
		return nil, reply, errors.New("http_error")
	case !isNewAPI:
		// 404, an SPA index page, or any other non-new-api answer: this
		// upstream is simply not supported, exactly as before this adapter.
		return nil, reply, errBillingUnsupported
	case !*envelope.Success:
		// new-api understood the request but refused it (disabled/expired key,
		// endpoint switched off, ...). Never persist the upstream message.
		return nil, reply, errNewAPIRejected
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, reply, errors.New("http_error")
	}

	sample, err := newestConfirmedNewAPISample(envelope.Data, now)
	if err != nil {
		return nil, reply, err
	}
	return newAPIBillingData(sample), reply, nil
}

// newAPITokenLogURL addresses the new-api console API, which always lives at
// the site root regardless of any /v1 or provider path in the relay base URL.
func newAPITokenLogURL(normalizedBaseURL string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(normalizedBaseURL))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", errors.New("invalid base url")
	}
	return (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: upstreamBillingProbeNewAPILogPath}).String(), nil
}

func decodeNewAPIEnvelope(body []byte) (newAPITokenLogEnvelope, bool) {
	var envelope newAPITokenLogEnvelope
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return envelope, false
	}
	if err := json.Unmarshal(trimmed, &envelope); err != nil || envelope.Success == nil {
		return envelope, false
	}
	return envelope, true
}

func newestConfirmedNewAPISample(raw json.RawMessage, now time.Time) (newAPIConsumeSample, error) {
	entries, err := decodeNewAPILogEntries(raw)
	if err != nil {
		return newAPIConsumeSample{}, errNewAPIInvalidPayload
	}
	samples := make([]newAPIConsumeSample, 0, len(entries))
	futureLimit := now.Add(5 * time.Minute)
	for _, entry := range entries {
		if entry.Type != newAPILogTypeConsume || entry.CreatedAt <= 0 {
			continue
		}
		createdAt := time.Unix(entry.CreatedAt, 0).UTC()
		if createdAt.After(futureLimit) {
			continue
		}
		ratio, ok := newAPILogGroupRatio(entry.Other)
		if !ok {
			continue
		}
		samples = append(samples, newAPIConsumeSample{
			id:        entry.ID,
			createdAt: createdAt,
			group:     entry.Group,
			ratio:     ratio,
		})
	}
	if len(samples) == 0 {
		return newAPIConsumeSample{}, errNewAPINoConsumeLog
	}
	// The endpoint returns oldest first today; sort anyway so a future change
	// in ordering cannot make us read a stale row as the newest.
	sort.SliceStable(samples, func(i, j int) bool {
		if !samples[i].createdAt.Equal(samples[j].createdAt) {
			return samples[i].createdAt.After(samples[j].createdAt)
		}
		return samples[i].id > samples[j].id
	})
	newest := samples[0]
	if now.Sub(newest.createdAt) > upstreamBillingProbeNewAPIMaxLogAge {
		return newAPIConsumeSample{}, errNewAPILogStale
	}
	if len(samples) < upstreamBillingProbeNewAPIConfirmLogs {
		return newAPIConsumeSample{}, errNewAPIUnconfirmed
	}
	for _, sample := range samples[1:upstreamBillingProbeNewAPIConfirmLogs] {
		if sample.group != newest.group || !equalBillingMultiplier(sample.ratio, newest.ratio) {
			return newAPIConsumeSample{}, errNewAPIUnconfirmed
		}
	}
	return newest, nil
}

func decodeNewAPILogEntries(raw json.RawMessage) ([]newAPITokenLogEntry, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var entries []newAPITokenLogEntry
	if trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			return nil, err
		}
		return entries, nil
	}
	// Some forks wrap the rows in a page object.
	var page struct {
		Items []newAPITokenLogEntry `json:"items"`
	}
	if err := json.Unmarshal(trimmed, &page); err != nil {
		return nil, err
	}
	return page.Items, nil
}

// newAPILogGroupRatio reads other.group_ratio. new-api stores "other" as a JSON
// string; some forks return it as an object.
func newAPILogGroupRatio(raw json.RawMessage) (float64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	if trimmed[0] == '"' {
		var encoded string
		if err := json.Unmarshal(trimmed, &encoded); err != nil || strings.TrimSpace(encoded) == "" {
			return 0, false
		}
		trimmed = []byte(encoded)
	}
	var other struct {
		GroupRatio *float64 `json:"group_ratio"`
	}
	if err := json.Unmarshal(trimmed, &other); err != nil || other.GroupRatio == nil {
		return 0, false
	}
	ratio := *other.GroupRatio
	// 0 is not a price we would ever sync (and the write-back refuses it);
	// treat it like a row without a ratio rather than a confirmed value.
	if ratio <= 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return 0, false
	}
	return ratio, true
}

// newAPIBillingData projects a confirmed sample onto the same snapshot shape the
// sub2api billing endpoint produces, so display, scheduling and write-back code
// need no new-api specific branches.
func newAPIBillingData(sample newAPIConsumeSample) map[string]any {
	data := map[string]any{
		"object":                    "newapi.token_log",
		"schema_version":            1,
		"billing_scope":             "token",
		"source":                    UpstreamBillingProbeSourceNewAPITokenLog,
		"group_rate_multiplier":     sample.ratio,
		"resolved_rate_multiplier":  sample.ratio,
		"peak_rate_enabled":         false,
		"effective_rate_multiplier": sample.ratio,
		"observed_at":               sample.createdAt.UTC().Format(time.RFC3339Nano),
	}
	if group := sanitizeNewAPIGroupName(sample.group); group != "" {
		data["upstream_group"] = group
	}
	return data
}

// sanitizeNewAPIGroupName keeps the group label safe for a JSONB column and the
// admin tooltip: valid UTF-8, no control characters, bounded length.
func sanitizeNewAPIGroupName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || !utf8.ValidString(value) {
		return ""
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return ""
		}
	}
	if utf8.RuneCountInString(value) > upstreamBillingProbeNewAPIMaxGroupRunes {
		runes := []rune(value)
		value = string(runes[:upstreamBillingProbeNewAPIMaxGroupRunes])
	}
	return value
}
