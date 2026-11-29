package service

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSanitizeSeedanceSuccessBodyDropsRelayBillingFields(t *testing.T) {
	body := []byte(`{"id":"task_x","doubao-id":"cgt-1","model":"doubao-seedance-2-5-260628","status":"succeeded","group_ratio":0.42,"model_ratio":35,"quota":123,"content":{"video_url":"https://ark-acg-beijing.tos-cn-beijing.volces.com/v.mp4"},"usage":{"completion_tokens":83505,"total_tokens":83505}}`)
	out := sanitizeSeedanceSuccessBody(body)
	for _, f := range []string{"group_ratio", "model_ratio", "quota"} {
		require.False(t, gjson.GetBytes(out, f).Exists(), f)
	}
	for _, f := range []string{"id", "doubao-id", "model", "status", "content.video_url", "usage.total_tokens"} {
		require.True(t, gjson.GetBytes(out, f).Exists(), f)
	}
	require.Equal(t, int64(83505), gjson.GetBytes(out, "usage.total_tokens").Int())
	require.Equal(t, []byte("not json"), sanitizeSeedanceSuccessBody([]byte("not json")))
}

func TestSanitizeSeedanceUpstreamErrorHidesRelayDetails(t *testing.T) {
	relayQuota := []byte(`{"code":"insufficient_user_quota","message":"预扣费额度失败, 用户剩余额度: ¥3.331270, 需要预扣费额度: ¥14.700000","data":null}`)
	status, payload := sanitizeSeedanceUpstreamError(http.StatusForbidden, relayQuota)
	require.Equal(t, http.StatusServiceUnavailable, status)
	text := string(payload)
	for _, leak := range []string{"3.33", "14.7", "额度", "quota", "insufficient_user_quota"} {
		require.NotContains(t, text, leak)
	}
	require.Equal(t, "upstream_error", gjson.Get(text, "error.type").String())

	for _, code := range []int{http.StatusUnauthorized, http.StatusPaymentRequired} {
		s, _ := sanitizeSeedanceUpstreamError(code, []byte(`{"error":{"message":"invalid token for channel 12"}}`))
		require.Equal(t, http.StatusServiceUnavailable, s)
	}
	s, p := sanitizeSeedanceUpstreamError(http.StatusInternalServerError, []byte(`{"error":{"message":"new-api panic"}}`))
	require.Equal(t, http.StatusBadGateway, s)
	require.NotContains(t, string(p), "new-api")
	s, p = sanitizeSeedanceUpstreamError(http.StatusTooManyRequests, nil)
	require.Equal(t, http.StatusTooManyRequests, s)
	require.Equal(t, "rate_limit_error", gjson.GetBytes(p, "error.type").String())
}

func TestSanitizeSeedanceUpstreamErrorKeepsSafeArkValidationMessages(t *testing.T) {
	ark := []byte(`{"error":{"code":"InvalidParameter","message":"The parameter resolution specified in the request is not valid for model doubao-seedance-2-5. Request id: 0217954abc-def"}}`)
	status, payload := sanitizeSeedanceUpstreamError(http.StatusBadRequest, ark)
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "InvalidParameter", gjson.GetBytes(payload, "error.code").String())
	msg := gjson.GetBytes(payload, "error.message").String()
	require.True(t, strings.HasPrefix(msg, "The parameter resolution"))
	require.NotContains(t, strings.ToLower(msg), "request id")
	require.Equal(t, "invalid_request_error", gjson.GetBytes(payload, "error.type").String())

	// Unsafe text in a 400 falls back to a generic message and drops the code.
	status, payload = sanitizeSeedanceUpstreamError(http.StatusBadRequest, []byte(`{"error":{"code":"insufficient_quota","message":"group default quota exhausted"}}`))
	require.Equal(t, http.StatusBadRequest, status)
	require.Equal(t, "Invalid Seedance request", gjson.GetBytes(payload, "error.message").String())
	require.False(t, gjson.GetBytes(payload, "error.code").Exists())

	status, payload = sanitizeSeedanceUpstreamError(http.StatusNotFound, []byte(`{"code":"task_not_exist","message":"task_not_exist","data":null}`))
	require.Equal(t, http.StatusNotFound, status)
	require.Equal(t, "Seedance task not found", gjson.GetBytes(payload, "error.message").String())
}
