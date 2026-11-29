//go:build unit

package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stubPlazaRecentSource struct {
	rows  []PlazaRecentGroupModel
	err   error
	calls atomic.Int32
	since time.Time
	min   int64
}

func (s *stubPlazaRecentSource) ListRecentGroupModels(_ context.Context, since time.Time, minCalls int64) ([]PlazaRecentGroupModel, error) {
	s.calls.Add(1)
	s.since, s.min = since, minCalls
	return s.rows, s.err
}

func newPlazaServiceWithRecent(groups []Group, src PlazaRecentModelSource) *ModelPlazaService {
	repo := &mockChannelRepository{
		listAllFn: func(ctx context.Context) ([]Channel, error) { return nil, nil },
	}
	return NewModelPlazaService(repo, &stubGroupRepoForAvailable{activeGroups: groups}, nil, nil, nil, src)
}

func plazaModelNames(g PlazaGroup) []string {
	names := make([]string, 0, len(g.Models))
	for _, m := range g.Models {
		names = append(names, m.Name)
	}
	return names
}

func TestListPlazaGroups_NoChannelsUsesGroupPricingAndVideoPrices(t *testing.T) {
	groups := []Group{{
		ID:             1,
		Name:           "seedance",
		Platform:       PlatformOpenAI,
		RateMultiplier: 1,
		ModelPricing: []ChannelModelPricing{{
			Models:          []string{"seedance-2.5-720p", "seedance-*"},
			BillingMode:     BillingModePerRequest,
			PerRequestPrice: testPtrFloat64(0.5),
		}},
	}, {
		ID:               2,
		Name:             "grok",
		Platform:         PlatformGrok,
		RateMultiplier:   0.2,
		VideoModelPrices: map[string]map[string]float64{"grok-imagine-video": {"480p": 0.1, "720p": 0.14}},
	}}
	out, err := newPlazaServiceWithRecent(groups, nil).ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 2)

	// 按倍率升序：grok(0.2) 在前。
	require.Equal(t, "grok", out[0].Name)
	require.Equal(t, []string{"grok-imagine-video"}, plazaModelNames(out[0]))
	video := out[0].Models[0].Pricing
	require.NotNil(t, video)
	require.Equal(t, BillingModeVideo, video.BillingMode)
	require.Len(t, video.Intervals, 2)
	require.Equal(t, "480p", video.Intervals[0].TierLabel)
	require.InDelta(t, 0.1, *video.Intervals[0].PerRequestPrice, 1e-12)

	// 通配符条目不当作模型名展示。
	require.Equal(t, []string{"seedance-2.5-720p"}, plazaModelNames(out[1]))
	require.InDelta(t, 0.5, *out[1].Models[0].Pricing.PerRequestPrice, 1e-12)
}

func TestListPlazaGroups_RecentUsageDropsUnpricedAndRespectsAllowlist(t *testing.T) {
	groups := []Group{{
		ID:             1,
		Name:           "openai",
		Platform:       PlatformOpenAI,
		RateMultiplier: 0.1,
		ModelPricing: []ChannelModelPricing{{
			Models:      []string{"gpt-priced"},
			BillingMode: BillingModeToken,
			InputPrice:  testPtrFloat64(1e-6),
		}},
		ModelAllowlist: GroupModelAllowlist{Enabled: true, Models: []string{"gpt-*"}},
	}}
	src := &stubPlazaRecentSource{rows: []PlazaRecentGroupModel{
		{GroupID: 1, Model: "gpt-priced", Calls: 10},  // 与分组定价重复，去重
		{GroupID: 1, Model: "gpt-unknown", Calls: 10}, // 无计费服务 → 算不出价，丢弃
		{GroupID: 1, Model: "claude-x", Calls: 10},    // 不在白名单，丢弃
		{GroupID: 99, Model: "gpt-other", Calls: 10},  // 非活跃分组，忽略
	}}
	out, err := newPlazaServiceWithRecent(groups, src).ListGroups(context.Background())
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, []string{"gpt-priced"}, plazaModelNames(out[0]))
	require.Equal(t, int64(plazaRecentModelMinCalls), src.min)
}

func TestPlazaRecentModelCache_CachesAndServesStaleOnError(t *testing.T) {
	src := &stubPlazaRecentSource{rows: []PlazaRecentGroupModel{{GroupID: 7, Model: "m1", Calls: 5}}}
	cache := newPlazaRecentModelCache(src)
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return now }

	got := cache.get(context.Background())
	require.Equal(t, []string{"m1"}, got[7])
	require.Equal(t, now.Add(-plazaRecentModelWindow), src.since)

	// 未过期不再查询。
	_ = cache.get(context.Background())
	require.Equal(t, int32(1), src.calls.Load())

	// 过期后刷新失败：保留旧值。
	src.err = errors.New("db down")
	now = now.Add(plazaRecentModelTTL + time.Minute)
	got = cache.get(context.Background()) // 触发后台刷新，立即返回旧值
	require.Equal(t, []string{"m1"}, got[7])
	require.Eventually(t, func() bool { return src.calls.Load() == 2 }, time.Second, 5*time.Millisecond)
	require.Eventually(t, func() bool {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return !cache.refreshing
	}, time.Second, 5*time.Millisecond)
	require.Equal(t, []string{"m1"}, cache.get(context.Background())[7])
}

func TestPlazaRecentModelCache_NilSource(t *testing.T) {
	require.Nil(t, newPlazaRecentModelCache(nil))
	var c *plazaRecentModelCache
	require.Nil(t, c.get(context.Background()))
}
