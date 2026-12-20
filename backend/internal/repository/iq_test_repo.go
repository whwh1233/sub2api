package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

type iqTestRepository struct {
	db *sql.DB
}

// NewIQTestRepository creates a PostgreSQL-backed IQTestRepository.
func NewIQTestRepository(db *sql.DB) service.IQTestRepository {
	return &iqTestRepository{db: db}
}

func (r *iqTestRepository) GetConfig(ctx context.Context) (*service.IQTestConfig, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT enabled, group_id, group_name, model, prompt, interval_seconds, updated_at
		FROM iq_test_config
		WHERE id = 1
	`)
	cfg := &service.IQTestConfig{}
	err := row.Scan(
		&cfg.Enabled,
		&cfg.GroupID,
		&cfg.GroupName,
		&cfg.Model,
		&cfg.Prompt,
		&cfg.IntervalSeconds,
		&cfg.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return &service.IQTestConfig{
			Enabled:         false,
			GroupID:         service.DefaultIQTestGroupID,
			GroupName:       service.DefaultIQTestGroupName,
			Model:           service.DefaultIQTestModel,
			Prompt:          service.DefaultIQTestPrompt,
			IntervalSeconds: service.DefaultIQTestIntervalSeconds,
			UpdatedAt:       time.Now(),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return cfg, nil
}

func (r *iqTestRepository) UpdateConfig(ctx context.Context, cfg *service.IQTestConfig) (*service.IQTestConfig, error) {
	row := r.db.QueryRowContext(ctx, `
		INSERT INTO iq_test_config (id, enabled, group_id, group_name, model, prompt, interval_seconds, updated_at)
		VALUES (1, $1, $2, $3, $4, $5, $6, NOW())
		ON CONFLICT (id) DO UPDATE SET
			enabled = EXCLUDED.enabled,
			group_id = EXCLUDED.group_id,
			group_name = EXCLUDED.group_name,
			model = EXCLUDED.model,
			prompt = EXCLUDED.prompt,
			interval_seconds = EXCLUDED.interval_seconds,
			updated_at = NOW()
		RETURNING enabled, group_id, group_name, model, prompt, interval_seconds, updated_at
	`, cfg.Enabled, cfg.GroupID, cfg.GroupName, cfg.Model, cfg.Prompt, cfg.IntervalSeconds)

	out := &service.IQTestConfig{}
	if err := row.Scan(
		&out.Enabled,
		&out.GroupID,
		&out.GroupName,
		&out.Model,
		&out.Prompt,
		&out.IntervalSeconds,
		&out.UpdatedAt,
	); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *iqTestRepository) CreateRun(ctx context.Context, run *service.IQTestRun) (*service.IQTestRun, error) {
	row := r.db.QueryRowContext(ctx, `
		INSERT INTO iq_test_runs (
			group_id, group_name, account_id, account_name, model, response_model,
			prompt, status, duration_ms, raw_output, extracted_html, extracted_svg,
			has_svg, has_animation, error_message, trigger_source, created_at
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, NOW())
		RETURNING id, group_id, group_name, account_id, account_name, model, response_model,
			prompt, status, duration_ms, raw_output, extracted_html, extracted_svg,
			has_svg, has_animation, error_message, trigger_source, created_at, completed_at
	`,
		run.GroupID, run.GroupName, run.AccountID, run.AccountName, run.Model, run.ResponseModel,
		run.Prompt, run.Status, run.DurationMs, run.RawOutput, run.ExtractedHTML, run.ExtractedSVG,
		run.HasSVG, run.HasAnimation, run.ErrorMessage, run.TriggerSource,
	)
	return scanIQTestRun(row)
}

func (r *iqTestRepository) CompleteRun(ctx context.Context, run *service.IQTestRun) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE iq_test_runs
		SET account_id = $2,
			account_name = $3,
			response_model = $4,
			status = $5,
			duration_ms = $6,
			raw_output = $7,
			extracted_html = $8,
			extracted_svg = $9,
			has_svg = $10,
			has_animation = $11,
			error_message = $12,
			completed_at = $13
		WHERE id = $1
	`,
		run.ID, run.AccountID, run.AccountName, run.ResponseModel, run.Status,
		run.DurationMs, run.RawOutput, run.ExtractedHTML, run.ExtractedSVG,
		run.HasSVG, run.HasAnimation, run.ErrorMessage, run.CompletedAt,
	)
	return err
}

func (r *iqTestRepository) GetRunByID(ctx context.Context, id int64) (*service.IQTestRun, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, group_id, group_name, account_id, account_name, model, response_model,
			prompt, status, duration_ms, raw_output, extracted_html, extracted_svg,
			has_svg, has_animation, error_message, trigger_source, created_at, completed_at
		FROM iq_test_runs
		WHERE id = $1
	`, id)
	run, err := scanIQTestRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrIQTestNotFound
	}
	return run, err
}

func (r *iqTestRepository) ListRuns(ctx context.Context, limit int, hours int) ([]*service.IQTestRun, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if hours > 0 {
		cutoff := time.Now().Add(-time.Duration(hours) * time.Hour)
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, group_id, group_name, account_id, account_name, model, response_model,
				prompt, status, duration_ms, '' AS raw_output, extracted_html, extracted_svg,
				has_svg, has_animation, error_message, trigger_source, created_at, completed_at
			FROM iq_test_runs
			WHERE created_at >= $1
			ORDER BY created_at DESC
			LIMIT $2
		`, cutoff, limit)
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, group_id, group_name, account_id, account_name, model, response_model,
				prompt, status, duration_ms, '' AS raw_output, extracted_html, extracted_svg,
				has_svg, has_animation, error_message, trigger_source, created_at, completed_at
			FROM iq_test_runs
			ORDER BY created_at DESC
			LIMIT $1
		`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	results := make([]*service.IQTestRun, 0)
	for rows.Next() {
		run, scanErr := scanIQTestRun(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		results = append(results, run)
	}
	return results, rows.Err()
}

func (r *iqTestRepository) GetLatestRunTime(ctx context.Context) (*time.Time, error) {
	var ts sql.NullTime
	err := r.db.QueryRowContext(ctx, `SELECT MAX(created_at) FROM iq_test_runs`).Scan(&ts)
	if err != nil {
		return nil, err
	}
	if !ts.Valid {
		return nil, nil
	}
	t := ts.Time
	return &t, nil
}

func (r *iqTestRepository) DeleteRun(ctx context.Context, id int64) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM iq_test_runs WHERE id = $1`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return service.ErrIQTestNotFound
	}
	return nil
}

func (r *iqTestRepository) PruneOldRuns(ctx context.Context, keepCount int) error {
	if keepCount <= 0 {
		return nil
	}
	_, err := r.db.ExecContext(ctx, `
		DELETE FROM iq_test_runs
		WHERE id NOT IN (
			SELECT id FROM iq_test_runs ORDER BY created_at DESC LIMIT $1
		)
	`, keepCount)
	return err
}

func (r *iqTestRepository) MarkStaleRunningAsFailed(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE iq_test_runs
		SET status = 'failed',
			error_message = CASE WHEN error_message = '' THEN 'interrupted by server restart' ELSE error_message END,
			completed_at = COALESCE(completed_at, NOW())
		WHERE status = 'running'
	`)
	return err
}

type iqRunScanner interface {
	Scan(dest ...any) error
}

func scanIQTestRun(scanner iqRunScanner) (*service.IQTestRun, error) {
	run := &service.IQTestRun{}
	var completedAt sql.NullTime
	err := scanner.Scan(
		&run.ID,
		&run.GroupID,
		&run.GroupName,
		&run.AccountID,
		&run.AccountName,
		&run.Model,
		&run.ResponseModel,
		&run.Prompt,
		&run.Status,
		&run.DurationMs,
		&run.RawOutput,
		&run.ExtractedHTML,
		&run.ExtractedSVG,
		&run.HasSVG,
		&run.HasAnimation,
		&run.ErrorMessage,
		&run.TriggerSource,
		&run.CreatedAt,
		&completedAt,
	)
	if err != nil {
		return nil, err
	}
	if completedAt.Valid {
		t := completedAt.Time
		run.CompletedAt = &t
	}
	return run, nil
}
