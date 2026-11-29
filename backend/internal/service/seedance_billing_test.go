package service

import (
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
