package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newAPIProbeResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newAPIProbeNotFound() *http.Response {
	return newAPIProbeResponse(http.StatusNotFound, `{"error":{"message":"Invalid URL (GET /v1/sub2api/billing)"}}`)
}

type newAPIProbeLog struct {
	id        int64
	createdAt time.Time
	logType   int
	group     string
	other     string // raw JSON for the "other" field (already encoded)
}

func newAPIProbeLogBody(logs ...newAPIProbeLog) string {
	rows := make([]string, 0, len(logs))
	for _, l := range logs {
		rows = append(rows, fmt.Sprintf(`{"id":%d,"created_at":%d,"type":%d,"group":%q,"model_name":"m","quota":100,"other":%s}`,
			l.id, l.createdAt.Unix(), l.logType, l.group, l.other))
	}
	return `{"success":true,"message":"","data":[` + strings.Join(rows, ",") + `]}`
}

// newAPIOther encodes other the way new-api does: a JSON string holding JSON.
func newAPIOther(groupRatio float64) string {
	inner := fmt.Sprintf(`{"group_ratio":%v,"model_ratio":2,"user_group_ratio":-1}`, groupRatio)
	encoded, _ := json.Marshal(inner)
	return string(encoded)
}

func newAPIProbeAccount(rate float64, sync bool) *Account {
	extra := map[string]any{UpstreamBillingProbeEnabledExtraKey: true}
	if sync {
		extra[UpstreamBillingRateSyncEnabledExtraKey] = true
	}
	return &Account{
		ID:             552,
		Name:           "moniker",
		Platform:       PlatformOpenAI,
		Type:           AccountTypeAPIKey,
		Status:         StatusActive,
		Concurrency:    1,
		RateMultiplier: &rate,
		Credentials:    map[string]any{"api_key": "sk-newapi", "base_url": "https://newapi.example/v1"},
		Extra:          extra,
	}
}

func TestUpstreamBillingProbeNewAPIFallbackSyncsNewestGroupRatio(t *testing.T) {
	now := time.Date(2026, time.November, 29, 13, 0, 0, 0, time.UTC)
	account := newAPIProbeAccount(1.0, true)
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	// Oldest first, like new-api; the price dropped from 0.25 to 0.15.
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newAPIProbeNotFound(),
		newAPIProbeResponse(http.StatusOK, newAPIProbeLogBody(
			newAPIProbeLog{id: 1, createdAt: now.Add(-3 * time.Hour), logType: 2, group: "codex-pro-vip", other: newAPIOther(0.25)},
			newAPIProbeLog{id: 2, createdAt: now.Add(-2 * time.Hour), logType: 5, group: "codex-pro-vip", other: `""`},
			newAPIProbeLog{id: 3, createdAt: now.Add(-90 * time.Minute), logType: 2, group: "codex-pro-vip", other: newAPIOther(0.15)},
			newAPIProbeLog{id: 4, createdAt: now.Add(-time.Hour), logType: 2, group: "codex-pro-vip", other: newAPIOther(0.15)},
		)),
	}}
	svc := newUpstreamBillingProbeTestService(repo, upstream, &upstreamBillingProbeSettingRepo{})
	svc.now = func() time.Time { return now }

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)

	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.Len(t, upstream.requests, 2)
	logReq := upstream.requests[1]
	require.Equal(t, "https://newapi.example/api/log/token", logReq.URL.String())
	require.Equal(t, http.MethodGet, logReq.Method)
	require.Equal(t, "Bearer sk-newapi", logReq.Header.Get("Authorization"))
	require.Equal(t, "gzip", logReq.Header.Get("Accept-Encoding"))
	require.True(t, HTTPUpstreamRedirectsDisabled(logReq.Context()))

	require.Equal(t, UpstreamBillingProbeSourceNewAPITokenLog, snapshot.Data["source"])
	require.Equal(t, "codex-pro-vip", snapshot.Data["upstream_group"])
	require.Equal(t, 0.15, snapshot.Data["resolved_rate_multiplier"])
	require.Equal(t, 0.15, snapshot.Data["effective_rate_multiplier"])
	require.Equal(t, false, snapshot.Data["peak_rate_enabled"])
	require.Equal(t, now.Add(-time.Hour).Format(time.RFC3339Nano), snapshot.Data["observed_at"])
	rate, ok := upstreamBillingRateAt(snapshot.Data, now)
	require.True(t, ok)
	require.Equal(t, 0.15, rate)

	require.NotNil(t, snapshot.SyncedRateMultiplier)
	require.Equal(t, 0.15, *snapshot.SyncedRateMultiplier)
	require.Equal(t, 0.15, *account.RateMultiplier)
	require.Zero(t, snapshot.FailureCount)
}

func TestUpstreamBillingProbeNewAPIWithoutSyncKeepsAccountRate(t *testing.T) {
	now := time.Date(2026, time.November, 29, 13, 0, 0, 0, time.UTC)
	account := newAPIProbeAccount(1.0, false)
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newAPIProbeNotFound(),
		newAPIProbeResponse(http.StatusOK, newAPIProbeLogBody(
			newAPIProbeLog{id: 1, createdAt: now.Add(-2 * time.Minute), logType: 2, group: "max", other: newAPIOther(0.9)},
			newAPIProbeLog{id: 2, createdAt: now.Add(-time.Minute), logType: 2, group: "max", other: newAPIOther(0.9)},
		)),
	}}
	svc := newUpstreamBillingProbeTestService(repo, upstream, &upstreamBillingProbeSettingRepo{})
	svc.now = func() time.Time { return now }

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)

	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.Equal(t, 0.9, snapshot.Data["resolved_rate_multiplier"])
	require.Nil(t, snapshot.SyncedRateMultiplier)
	require.Equal(t, 1.0, *account.RateMultiplier)
}

func TestUpstreamBillingProbeNewAPIGuardsNeverWriteRate(t *testing.T) {
	now := time.Date(2026, time.November, 29, 13, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		resp       *http.Response
		wantStatus string
		wantError  string
	}{
		{
			name: "newest two logs disagree",
			resp: newAPIProbeResponse(http.StatusOK, newAPIProbeLogBody(
				newAPIProbeLog{id: 1, createdAt: now.Add(-2 * time.Minute), logType: 2, group: "g", other: newAPIOther(0.25)},
				newAPIProbeLog{id: 2, createdAt: now.Add(-time.Minute), logType: 2, group: "g", other: newAPIOther(0.15)},
			)),
			wantStatus: UpstreamBillingProbeStatusFailed,
			wantError:  "newapi_ratio_unconfirmed",
		},
		{
			name: "group changed between newest logs",
			resp: newAPIProbeResponse(http.StatusOK, newAPIProbeLogBody(
				newAPIProbeLog{id: 1, createdAt: now.Add(-2 * time.Minute), logType: 2, group: "a", other: newAPIOther(0.15)},
				newAPIProbeLog{id: 2, createdAt: now.Add(-time.Minute), logType: 2, group: "b", other: newAPIOther(0.15)},
			)),
			wantStatus: UpstreamBillingProbeStatusFailed,
			wantError:  "newapi_ratio_unconfirmed",
		},
		{
			name: "single consume log",
			resp: newAPIProbeResponse(http.StatusOK, newAPIProbeLogBody(
				newAPIProbeLog{id: 1, createdAt: now.Add(-time.Minute), logType: 2, group: "g", other: newAPIOther(0.15)},
			)),
			wantStatus: UpstreamBillingProbeStatusFailed,
			wantError:  "newapi_ratio_unconfirmed",
		},
		{
			name: "newest log older than three days",
			resp: newAPIProbeResponse(http.StatusOK, newAPIProbeLogBody(
				newAPIProbeLog{id: 1, createdAt: now.Add(-80 * time.Hour), logType: 2, group: "g", other: newAPIOther(0.15)},
				newAPIProbeLog{id: 2, createdAt: now.Add(-73 * time.Hour), logType: 2, group: "g", other: newAPIOther(0.15)},
			)),
			wantStatus: UpstreamBillingProbeStatusFailed,
			wantError:  "newapi_log_stale",
		},
		{
			name: "only zero or missing ratios",
			resp: newAPIProbeResponse(http.StatusOK, newAPIProbeLogBody(
				newAPIProbeLog{id: 1, createdAt: now.Add(-2 * time.Minute), logType: 2, group: "g", other: newAPIOther(0)},
				newAPIProbeLog{id: 2, createdAt: now.Add(-time.Minute), logType: 2, group: "g", other: `"{}"`},
				newAPIProbeLog{id: 3, createdAt: now.Add(-time.Minute), logType: 5, group: "g", other: newAPIOther(0.15)},
			)),
			wantStatus: UpstreamBillingProbeStatusFailed,
			wantError:  "newapi_no_consume_log",
		},
		{
			name:       "new-api refuses the key",
			resp:       newAPIProbeResponse(http.StatusUnauthorized, `{"success":false,"message":"secret upstream text"}`),
			wantStatus: UpstreamBillingProbeStatusFailed,
			wantError:  "newapi_rejected",
		},
		{
			name:       "rate limited",
			resp:       newAPIProbeResponse(http.StatusTooManyRequests, `{"success":false,"message":"slow down"}`),
			wantStatus: UpstreamBillingProbeStatusFailed,
			wantError:  "http_error",
		},
		{
			name: "not a new-api site",
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/html"}},
				Body:       io.NopCloser(strings.NewReader("<!doctype html><html></html>")),
			},
			wantStatus: UpstreamBillingProbeStatusUnsupported,
			wantError:  "unsupported",
		},
		{
			name:       "log path also missing",
			resp:       newAPIProbeResponse(http.StatusNotFound, `not found`),
			wantStatus: UpstreamBillingProbeStatusUnsupported,
			wantError:  "unsupported",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lastSuccess := now.Add(-time.Hour)
			previous := &UpstreamBillingProbeSnapshot{
				Status:     UpstreamBillingProbeStatusOK,
				Data:       map[string]any{"resolved_rate_multiplier": 0.3},
				ReceivedAt: &lastSuccess,
			}
			account := newAPIProbeAccount(0.3, true)
			account.Extra[UpstreamBillingProbeExtraKey] = previous
			repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
			upstream := &httpUpstreamRecorder{responses: []*http.Response{newAPIProbeNotFound(), tc.resp}}
			svc := newUpstreamBillingProbeTestService(repo, upstream, &upstreamBillingProbeSettingRepo{})
			svc.now = func() time.Time { return now }

			snapshot, err := svc.ProbeAccount(context.Background(), account.ID)

			require.NoError(t, err)
			require.Equal(t, tc.wantStatus, snapshot.Status)
			require.Equal(t, tc.wantError, snapshot.LastError)
			require.NotContains(t, snapshot.LastError, "secret")
			require.Nil(t, snapshot.SyncedRateMultiplier)
			require.Equal(t, 0.3, *account.RateMultiplier, "a failed probe must keep the current rate")
			require.Equal(t, previous.Data, snapshot.Data, "the last successful data is kept for display")
		})
	}
}

func TestUpstreamBillingProbeNewAPIRateLimitHonorsRetryAfter(t *testing.T) {
	now := time.Date(2026, time.November, 29, 13, 0, 0, 0, time.UTC)
	account := newAPIProbeAccount(0.3, true)
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	limited := newAPIProbeResponse(http.StatusTooManyRequests, `{"success":false,"message":"slow down"}`)
	limited.Header.Set("Retry-After", "7200")
	upstream := &httpUpstreamRecorder{responses: []*http.Response{newAPIProbeNotFound(), limited}}
	svc := newUpstreamBillingProbeTestService(repo, upstream, &upstreamBillingProbeSettingRepo{})
	svc.now = func() time.Time { return now }

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)

	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusFailed, snapshot.Status)
	require.False(t, snapshot.NextProbeAt.Before(now.Add(2*time.Hour)))
}

func TestUpstreamBillingProbeNewAPIAcceptsObjectOtherAndPagedData(t *testing.T) {
	now := time.Date(2026, time.November, 29, 13, 0, 0, 0, time.UTC)
	body := fmt.Sprintf(`{"success":true,"data":{"items":[
		{"id":8,"created_at":%d,"type":2,"group":"max","other":{"group_ratio":0.9}},
		{"id":9,"created_at":%d,"type":2,"group":"max","other":{"group_ratio":0.9}}
	]}}`, now.Add(-2*time.Minute).Unix(), now.Add(-time.Minute).Unix())
	account := newAPIProbeAccount(1.0, true)
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{newAPIProbeNotFound(), newAPIProbeResponse(http.StatusOK, body)}}
	svc := newUpstreamBillingProbeTestService(repo, upstream, &upstreamBillingProbeSettingRepo{})
	svc.now = func() time.Time { return now }

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)

	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.Equal(t, 0.9, *account.RateMultiplier)
}

func TestUpstreamBillingProbeNewAPINeverProbesOfficialAPI(t *testing.T) {
	account := newAPIProbeAccount(1.0, true)
	account.Credentials["base_url"] = ""
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	upstream := &httpUpstreamRecorder{resp: newAPIProbeNotFound()}
	svc := newUpstreamBillingProbeTestService(repo, upstream, &upstreamBillingProbeSettingRepo{})

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)

	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusUnsupported, snapshot.Status)
	require.Len(t, upstream.requests, 1, "the key must not be sent to api.openai.com/api/log/token")
	require.Equal(t, "https://api.openai.com/v1/sub2api/billing", upstream.requests[0].URL.String())
}

func TestUpstreamBillingProbeNewAPISuccessResetsUnsupportedHistory(t *testing.T) {
	now := time.Date(2026, time.November, 29, 13, 0, 0, 0, time.UTC)
	account := newAPIProbeAccount(1.0, false)
	account.Extra[UpstreamBillingProbeExtraKey] = &UpstreamBillingProbeSnapshot{
		Status:       UpstreamBillingProbeStatusUnsupported,
		FailureCount: 40,
		LastError:    "unsupported",
	}
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{account.ID: account}}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		newAPIProbeNotFound(),
		newAPIProbeResponse(http.StatusOK, newAPIProbeLogBody(
			newAPIProbeLog{id: 1, createdAt: now.Add(-2 * time.Minute), logType: 2, group: "g", other: newAPIOther(0.06)},
			newAPIProbeLog{id: 2, createdAt: now.Add(-time.Minute), logType: 2, group: "g", other: newAPIOther(0.06)},
		)),
	}}
	svc := newUpstreamBillingProbeTestService(repo, upstream, &upstreamBillingProbeSettingRepo{})
	svc.now = func() time.Time { return now }

	snapshot, err := svc.ProbeAccount(context.Background(), account.ID)

	require.NoError(t, err)
	require.Equal(t, UpstreamBillingProbeStatusOK, snapshot.Status)
	require.Zero(t, snapshot.FailureCount)
	require.Empty(t, snapshot.LastError)
	// Normal cadence again, not the stretched unsupported backoff.
	require.False(t, snapshot.NextProbeAt.After(now.Add(36*time.Minute)))
}

func TestSanitizeNewAPIGroupName(t *testing.T) {
	require.Equal(t, "codex-企业专线", sanitizeNewAPIGroupName("  codex-企业专线 "))
	require.Equal(t, "", sanitizeNewAPIGroupName("bad\x00name"))
	require.Equal(t, "", sanitizeNewAPIGroupName(string([]byte{0xff, 0xfe})))
	require.Len(t, []rune(sanitizeNewAPIGroupName(strings.Repeat("组", 100))), upstreamBillingProbeNewAPIMaxGroupRunes)
}

func TestNewAPITokenLogURLUsesSiteRoot(t *testing.T) {
	for base, want := range map[string]string{
		"https://newapi.example":           "https://newapi.example/api/log/token",
		"https://newapi.example/v1":        "https://newapi.example/api/log/token",
		"https://newapi.example:8443/api/": "https://newapi.example:8443/api/log/token",
	} {
		got, err := newAPITokenLogURL(base)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
}
