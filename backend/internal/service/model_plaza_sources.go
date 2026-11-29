package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// PlazaRecentGroupModel 近期窗口内某分组真实调用过的模型（客户端书写的模型名）。
type PlazaRecentGroupModel struct {
	GroupID int64
	Model   string
	Calls   int64
}

// PlazaRecentModelSource 提供近期真实调用的 (分组, 模型) 汇总。
// 线上未配置渠道时，模型价格页靠它和分组配置枚举模型。
type PlazaRecentModelSource interface {
	ListRecentGroupModels(ctx context.Context, since time.Time, minCalls int64) ([]PlazaRecentGroupModel, error)
}

const (
	// plazaRecentModelWindow 统计近 7 天的真实调用。
	plazaRecentModelWindow = 7 * 24 * time.Hour
	// plazaRecentModelMinCalls 过滤偶发的探测/拼错模型名。
	plazaRecentModelMinCalls = 3
	// plazaRecentModelTTL 聚合结果缓存时长；过期后先返回旧值、后台刷新。
	plazaRecentModelTTL = 30 * time.Minute
	// plazaRecentModelRetryAfter 聚合失败后的重试间隔，避免每次请求都去扫表。
	plazaRecentModelRetryAfter = 2 * time.Minute
)

// plazaRecentModelCache 缓存近期调用模型：首次同步加载，之后过期走后台刷新（stale-while-revalidate）。
type plazaRecentModelCache struct {
	source PlazaRecentModelSource
	now    func() time.Time

	loadMu sync.Mutex // 串行化同步加载，避免冷启动并发扫表

	mu         sync.Mutex
	byGroup    map[int64][]string
	loaded     bool
	expiresAt  time.Time
	refreshing bool
}

func newPlazaRecentModelCache(source PlazaRecentModelSource) *plazaRecentModelCache {
	if source == nil {
		return nil
	}
	return &plazaRecentModelCache{source: source, now: time.Now}
}

// get 返回 groupID → 模型名列表；source 为空或加载失败时返回 nil（不影响其余来源）。
func (c *plazaRecentModelCache) get(ctx context.Context) map[int64][]string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	if c.loaded {
		data := c.byGroup
		if c.now().After(c.expiresAt) && !c.refreshing {
			c.refreshing = true
			go c.refresh(context.WithoutCancel(ctx))
		}
		c.mu.Unlock()
		return data
	}
	c.mu.Unlock()

	c.loadMu.Lock()
	defer c.loadMu.Unlock()
	c.mu.Lock()
	if c.loaded {
		data := c.byGroup
		c.mu.Unlock()
		return data
	}
	c.mu.Unlock()
	c.refresh(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.byGroup
}

func (c *plazaRecentModelCache) refresh(ctx context.Context) {
	now := c.now()
	rows, err := c.source.ListRecentGroupModels(ctx, now.Add(-plazaRecentModelWindow), plazaRecentModelMinCalls)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshing = false
	if err != nil {
		slog.Warn("model_plaza_recent_models_failed", "error", err)
		// 有旧值则继续用旧值；都没有就标记已加载（空），稍后重试。
		c.loaded = true
		c.expiresAt = now.Add(plazaRecentModelRetryAfter)
		return
	}
	byGroup := make(map[int64][]string)
	for _, row := range rows {
		name := strings.TrimSpace(row.Model)
		if name == "" {
			continue
		}
		byGroup[row.GroupID] = append(byGroup[row.GroupID], name)
	}
	c.byGroup = byGroup
	c.loaded = true
	c.expiresAt = now.Add(plazaRecentModelTTL)
}

// plazaGroupConfiguredModels 返回分组配置里点名的具体模型（不含通配符）：
// 分组模型定价、视频模型定价、已启用的模型白名单。
func plazaGroupConfiguredModels(g *Group) []string {
	if g == nil {
		return nil
	}
	var out []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || strings.Contains(name, "*") {
			return
		}
		out = append(out, name)
	}
	for i := range g.ModelPricing {
		for _, name := range g.ModelPricing[i].Models {
			add(name)
		}
	}
	for name := range g.VideoModelPrices {
		add(name)
	}
	if g.ModelAllowlistEnabled() {
		for _, name := range g.ModelAllowlist.Models {
			add(name)
		}
	}
	return out
}

// plazaVideoTiers 视频分辨率档位（与 video_model_prices 的档位键一致）。
var plazaVideoTiers = []string{"480p", "720p", "1080p"}

// plazaGroupVideoPricing 用分组 video_model_prices 合成视频模型展示定价：
// 每档 PerRequestPrice 为「每秒」单价（计费 = 每秒价 × 时长 × 条数 × 倍率）。
// 分组未给该模型配视频价时返回 nil。
func plazaGroupVideoPricing(g *Group, model string) *ChannelModelPricing {
	if g == nil || len(g.VideoModelPrices) == 0 {
		return nil
	}
	prices := NormalizeVideoModelPrices(g.VideoModelPrices)
	intervals := make([]PricingInterval, 0, len(plazaVideoTiers))
	for i, tier := range plazaVideoTiers {
		price := LookupVideoModelPrice(prices, model, tier)
		if price == nil {
			continue
		}
		intervals = append(intervals, PricingInterval{
			TierLabel:       tier,
			PerRequestPrice: price,
			SortOrder:       i,
		})
	}
	if len(intervals) == 0 {
		return nil
	}
	return &ChannelModelPricing{BillingMode: BillingModeVideo, Intervals: intervals}
}
