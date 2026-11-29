package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// plazaRecentModelRepository 汇总近期真实调用过的 (分组, 模型)，供「模型价格」页枚举模型。
type plazaRecentModelRepository struct {
	db *sql.DB
}

// NewPlazaRecentModelRepository 创建近期调用模型仓储。
func NewPlazaRecentModelRepository(db *sql.DB) service.PlazaRecentModelSource {
	return &plazaRecentModelRepository{db: db}
}

// plazaRecentModelQueryTimeout 限制单次聚合耗时（线上 7 天窗口约 1.6s 并行扫描）。
const plazaRecentModelQueryTimeout = 20 * time.Second

// 模型名取客户端书写的 requested_model（为空时退回 model），不暴露上游映射名。
const plazaRecentModelSQL = `
SELECT group_id,
       COALESCE(NULLIF(btrim(requested_model), ''), model) AS model_name,
       COUNT(*) AS calls
FROM usage_logs
WHERE created_at >= $1
  AND group_id IS NOT NULL
GROUP BY 1, 2
HAVING COUNT(*) >= $2`

func (r *plazaRecentModelRepository) ListRecentGroupModels(ctx context.Context, since time.Time, minCalls int64) ([]service.PlazaRecentGroupModel, error) {
	if r == nil || r.db == nil {
		return nil, nil
	}
	if minCalls < 1 {
		minCalls = 1
	}
	ctx, cancel := context.WithTimeout(ctx, plazaRecentModelQueryTimeout)
	defer cancel()

	rows, err := r.db.QueryContext(ctx, plazaRecentModelSQL, since, minCalls)
	if err != nil {
		return nil, fmt.Errorf("query recent group models: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]service.PlazaRecentGroupModel, 0, 64)
	for rows.Next() {
		var item service.PlazaRecentGroupModel
		if err := rows.Scan(&item.GroupID, &item.Model, &item.Calls); err != nil {
			return nil, fmt.Errorf("scan recent group model: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent group models: %w", err)
	}
	return out, nil
}
