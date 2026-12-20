package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultIQTestGroupID         int64 = 60
	DefaultIQTestGroupName             = "ora-studio-private"
	DefaultIQTestModel                 = "gpt-6.3-astra"
	DefaultIQTestPrompt                = "创建一个 html 内容是 svg 绘制一个鹈鹕骑自行车的 2D 动画"
	DefaultIQTestIntervalSeconds       = 1800
	iqTestMaxKeepRuns                  = 200
	iqTestRunTimeout                   = 5 * time.Minute
	iqTestPollTick                     = 10 * time.Second
)

var (
	ErrIQTestAlreadyRunning = errors.New("iq test run is already in progress")
	ErrIQTestNotFound       = errors.New("iq test run not found")

	reCodeFenceHTML = regexp.MustCompile("(?is)```(?:html|htm|svg|xml)?\\s*\\r?\\n(.*?)```")
	reHTMLDoc       = regexp.MustCompile("(?is)(<!doctype\\s+html[^>]*>.*?</html>|<html[^>]*>.*?</html>)")
	reSVGBlock      = regexp.MustCompile("(?is)<svg\\b[^>]*>.*?</svg>")
	reSVGAnimSignal = regexp.MustCompile(`(?i)(<animate|<animateTransform|<animateMotion|<set\b|@keyframes|animation\s*:|animation-name\s*:|requestAnimationFrame)`)
)

// IQTestConfig holds persistent configuration for the admin-only IQ test runner.
type IQTestConfig struct {
	Enabled         bool      `json:"enabled"`
	GroupID         int64     `json:"group_id"`
	GroupName       string    `json:"group_name"`
	Model           string    `json:"model"`
	Prompt          string    `json:"prompt"`
	IntervalSeconds int       `json:"interval_seconds"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// IQTestRun records a single IQ test execution and its extracted HTML/SVG artifact.
type IQTestRun struct {
	ID            int64      `json:"id"`
	GroupID       int64      `json:"group_id"`
	GroupName     string     `json:"group_name"`
	AccountID     int64      `json:"account_id"`
	AccountName   string     `json:"account_name"`
	Model         string     `json:"model"`
	ResponseModel string     `json:"response_model"`
	Prompt        string     `json:"prompt"`
	Status        string     `json:"status"`
	DurationMs    int64      `json:"duration_ms"`
	RawOutput     string     `json:"raw_output,omitempty"`
	ExtractedHTML string     `json:"extracted_html,omitempty"`
	ExtractedSVG  string     `json:"extracted_svg,omitempty"`
	HasSVG        bool       `json:"has_svg"`
	HasAnimation  bool       `json:"has_animation"`
	ErrorMessage  string     `json:"error_message,omitempty"`
	TriggerSource string     `json:"trigger_source"`
	CreatedAt     time.Time  `json:"created_at"`
	CompletedAt   *time.Time `json:"completed_at,omitempty"`
}

// IQTestStatusSummary aggregates runtime state + 24h metrics for the UI header.
type IQTestStatusSummary struct {
	Config        *IQTestConfig `json:"config"`
	Running       bool          `json:"running"`
	LastRunAt     *time.Time    `json:"last_run_at,omitempty"`
	NextRunAt     *time.Time    `json:"next_run_at,omitempty"`
	Total24h      int           `json:"total_24h"`
	Success24h    int           `json:"success_24h"`
	Failed24h     int           `json:"failed_24h"`
	WithSVG24h    int           `json:"with_svg_24h"`
	AccountCount  int           `json:"account_count"`
	ResolvedGroup string        `json:"resolved_group"`
}

// IQTestRepository persists IQ test config and runs.
type IQTestRepository interface {
	GetConfig(ctx context.Context) (*IQTestConfig, error)
	UpdateConfig(ctx context.Context, cfg *IQTestConfig) (*IQTestConfig, error)
	CreateRun(ctx context.Context, run *IQTestRun) (*IQTestRun, error)
	CompleteRun(ctx context.Context, run *IQTestRun) error
	GetRunByID(ctx context.Context, id int64) (*IQTestRun, error)
	ListRuns(ctx context.Context, limit int, hours int) ([]*IQTestRun, error)
	GetLatestRunTime(ctx context.Context) (*time.Time, error)
	DeleteRun(ctx context.Context, id int64) error
	PruneOldRuns(ctx context.Context, keepCount int) error
	MarkStaleRunningAsFailed(ctx context.Context) error
}

// IQTestService manages config, manual/scheduled execution, and run history.
type IQTestService struct {
	repo           IQTestRepository
	groupRepo      GroupRepository
	accountRepo    AccountRepository
	accountTestSvc *AccountTestService

	running     atomic.Bool
	accountSeq  atomic.Uint64
	mu          sync.Mutex
	stopCh      chan struct{}
	wakeCh      chan struct{}
	started     bool
	wg          sync.WaitGroup
}

// NewIQTestService creates an IQTestService.
func NewIQTestService(
	repo IQTestRepository,
	groupRepo GroupRepository,
	accountRepo AccountRepository,
	accountTestSvc *AccountTestService,
) *IQTestService {
	return &IQTestService{
		repo:           repo,
		groupRepo:      groupRepo,
		accountRepo:    accountRepo,
		accountTestSvc: accountTestSvc,
		stopCh:         make(chan struct{}),
		wakeCh:         make(chan struct{}, 1),
	}
}

// Start launches the background scheduler loop.
func (s *IQTestService) Start() {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.mu.Unlock()

	// Clean up any runs interrupted by a prior server restart.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := s.repo.MarkStaleRunningAsFailed(ctx); err != nil {
		slog.Warn("iq_test: failed to clean stale running rows", "error", err)
	}
	cancel()

	s.wg.Add(1)
	go s.loop()
}

// Stop gracefully shuts down the background scheduler.
func (s *IQTestService) Stop() {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	s.started = false
	close(s.stopCh)
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *IQTestService) notifyScheduler() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *IQTestService) loop() {
	defer s.wg.Done()
	ticker := time.NewTicker(iqTestPollTick)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.maybeRunScheduled()
		case <-s.wakeCh:
			s.maybeRunScheduled()
		}
	}
}

func (s *IQTestService) maybeRunScheduled() {
	if s.running.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	cfg, err := s.repo.GetConfig(ctx)
	if err != nil {
		cancel()
		return
	}
	if !cfg.Enabled {
		cancel()
		return
	}
	lastRunAt, err := s.repo.GetLatestRunTime(ctx)
	cancel()
	if err != nil {
		return
	}

	interval := time.Duration(cfg.IntervalSeconds) * time.Second
	if interval < 60*time.Second {
		interval = DefaultIQTestIntervalSeconds * time.Second
	}
	if lastRunAt != nil && time.Since(*lastRunAt) < interval {
		return
	}

	if _, err := s.StartRunAsync("scheduled"); err != nil && !errors.Is(err, ErrIQTestAlreadyRunning) {
		slog.Warn("iq_test: scheduled trigger failed", "error", err)
	}
}

// GetState returns config, runtime status, 24h summary, and resolved group info.
func (s *IQTestService) GetState(ctx context.Context) (*IQTestStatusSummary, error) {
	cfg, err := s.repo.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	lastRunAt, _ := s.repo.GetLatestRunTime(ctx)
	runs24h, err := s.repo.ListRuns(ctx, 200, 24)
	if err != nil {
		return nil, err
	}

	summary := &IQTestStatusSummary{
		Config:        cfg,
		Running:       s.running.Load(),
		LastRunAt:     lastRunAt,
		ResolvedGroup: cfg.GroupName,
	}

	if cfg.Enabled {
		interval := time.Duration(cfg.IntervalSeconds) * time.Second
		if interval < 60*time.Second {
			interval = DefaultIQTestIntervalSeconds * time.Second
		}
		var next time.Time
		if lastRunAt != nil {
			next = lastRunAt.Add(interval)
			if next.Before(time.Now()) {
				next = time.Now().Add(iqTestPollTick)
			}
		} else {
			next = time.Now().Add(iqTestPollTick)
		}
		summary.NextRunAt = &next
	}

	for _, r := range runs24h {
		if r.Status == "running" {
			continue
		}
		summary.Total24h++
		if r.Status == "success" {
			summary.Success24h++
			if r.HasSVG {
				summary.WithSVG24h++
			}
		} else if r.Status == "failed" {
			summary.Failed24h++
		}
	}

	if grp, accounts, err := s.resolveTargetGroupAndAccounts(ctx, cfg); err == nil && grp != nil {
		summary.ResolvedGroup = grp.Name
		summary.AccountCount = len(accounts)
	}

	return summary, nil
}

// UpdateConfig updates the toggle switch and optional settings.
func (s *IQTestService) UpdateConfig(ctx context.Context, enabled *bool, intervalSeconds *int) (*IQTestConfig, error) {
	cfg, err := s.repo.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	if enabled != nil {
		cfg.Enabled = *enabled
	}
	if intervalSeconds != nil {
		if *intervalSeconds < 60 || *intervalSeconds > 86400 {
			return nil, fmt.Errorf("interval_seconds must be between 60 and 86400")
		}
		cfg.IntervalSeconds = *intervalSeconds
	}
	updated, err := s.repo.UpdateConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if updated.Enabled {
		s.notifyScheduler()
	}
	return updated, nil
}

// ListRuns returns recent IQ test runs.
func (s *IQTestService) ListRuns(ctx context.Context, limit int, hours int) ([]*IQTestRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	return s.repo.ListRuns(ctx, limit, hours)
}

// GetRun returns a single run including full raw output and extracted HTML/SVG.
func (s *IQTestService) GetRun(ctx context.Context, id int64) (*IQTestRun, error) {
	return s.repo.GetRunByID(ctx, id)
}

// DeleteRun removes a single run record.
func (s *IQTestService) DeleteRun(ctx context.Context, id int64) error {
	return s.repo.DeleteRun(ctx, id)
}

// StartRunAsync starts a single IQ test run in the background and immediately
// returns the created running record so the UI can show progress right away.
func (s *IQTestService) StartRunAsync(triggerSource string) (*IQTestRun, error) {
	if triggerSource != "manual" {
		triggerSource = "scheduled"
	}
	if !s.running.CompareAndSwap(false, true) {
		return nil, ErrIQTestAlreadyRunning
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	cfg, err := s.repo.GetConfig(ctx)
	if err != nil {
		cancel()
		s.running.Store(false)
		return nil, err
	}

	grp, accounts, resolveErr := s.resolveTargetGroupAndAccounts(ctx, cfg)
	groupID := cfg.GroupID
	groupName := cfg.GroupName
	if grp != nil {
		groupID = grp.ID
		groupName = grp.Name
	}

	run := &IQTestRun{
		GroupID:       groupID,
		GroupName:     groupName,
		Model:         cfg.Model,
		Prompt:        cfg.Prompt,
		Status:        "running",
		TriggerSource: triggerSource,
	}
	created, createErr := s.repo.CreateRun(ctx, run)
	cancel()
	if createErr != nil {
		s.running.Store(false)
		return nil, createErr
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.running.Store(false)
		s.executeRun(created, accounts, resolveErr)
	}()

	return created, nil
}

func (s *IQTestService) resolveTargetGroupAndAccounts(ctx context.Context, cfg *IQTestConfig) (*Group, []Account, error) {
	var grp *Group
	if cfg.GroupID > 0 {
		if g, err := s.groupRepo.GetByID(ctx, cfg.GroupID); err == nil && g != nil {
			grp = g
		}
	}
	if grp == nil && strings.TrimSpace(cfg.GroupName) != "" {
		groups, err := s.groupRepo.ListActiveByPlatform(ctx, PlatformOpenAI)
		if err != nil {
			return nil, nil, fmt.Errorf("list openai groups: %w", err)
		}
		for i := range groups {
			if strings.EqualFold(strings.TrimSpace(groups[i].Name), strings.TrimSpace(cfg.GroupName)) {
				g := groups[i]
				grp = &g
				break
			}
		}
	}
	if grp == nil {
		return nil, nil, fmt.Errorf("target group %q (id=%d) not found", cfg.GroupName, cfg.GroupID)
	}

	accounts, err := s.accountRepo.ListSchedulableByGroupID(ctx, grp.ID)
	if err != nil {
		return grp, nil, fmt.Errorf("list schedulable accounts for group %d: %w", grp.ID, err)
	}
	if len(accounts) == 0 {
		return grp, nil, fmt.Errorf("no active schedulable accounts in group %q (id=%d)", grp.Name, grp.ID)
	}
	return grp, accounts, nil
}

func (s *IQTestService) executeRun(run *IQTestRun, accounts []Account, resolveErr error) {
	startedAt := time.Now()
	finish := func(status string, errMsg string) {
		now := time.Now()
		run.Status = status
		run.ErrorMessage = errMsg
		run.DurationMs = time.Since(startedAt).Milliseconds()
		run.CompletedAt = &now

		saveCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.repo.CompleteRun(saveCtx, run); err != nil {
			slog.Error("iq_test: failed to persist run result", "run_id", run.ID, "error", err)
		}
		_ = s.repo.PruneOldRuns(saveCtx, iqTestMaxKeepRuns)
	}

	if resolveErr != nil || len(accounts) == 0 {
		msg := "no schedulable accounts available"
		if resolveErr != nil {
			msg = resolveErr.Error()
		}
		finish("failed", msg)
		return
	}

	// Round-robin starting account across group accounts, with fallback to next account on error.
	startIdx := int(s.accountSeq.Add(1)-1) % len(accounts)
	var lastErr error

	for attempt := 0; attempt < len(accounts); attempt++ {
		acc := accounts[(startIdx+attempt)%len(accounts)]
		run.AccountID = acc.ID
		run.AccountName = acc.Name

		runCtx, cancel := context.WithTimeout(context.Background(), iqTestRunTimeout)
		res, err := s.accountTestSvc.RunOpenAIRawPrompt(runCtx, &acc, run.Model, run.Prompt)
		cancel()
		if err != nil {
			lastErr = err
			slog.Warn("iq_test: account attempt failed",
				"run_id", run.ID,
				"account_id", acc.ID,
				"account_name", acc.Name,
				"model", run.Model,
				"error", err,
			)
			continue
		}

		run.ResponseModel = res.ResponseModel
		run.RawOutput = res.RawOutput
		extractedHTML, extractedSVG, hasSVG, hasAnim := ExtractHTMLAndSVG(res.RawOutput)
		run.ExtractedHTML = extractedHTML
		run.ExtractedSVG = extractedSVG
		run.HasSVG = hasSVG
		run.HasAnimation = hasAnim
		finish("success", "")
		return
	}

	errMsg := "all accounts failed"
	if lastErr != nil {
		errMsg = lastErr.Error()
	}
	finish("failed", errMsg)
}

// ExtractHTMLAndSVG pulls out the rendered HTML document and SVG block from raw model output.
func ExtractHTMLAndSVG(raw string) (extractedHTML string, extractedSVG string, hasSVG bool, hasAnimation bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false, false
	}

	// 1. Prefer fenced code blocks (```html ... ``` or ```svg ... ```).
	matches := reCodeFenceHTML.FindAllStringSubmatch(trimmed, -1)
	for _, m := range matches {
		candidate := strings.TrimSpace(m[1])
		if candidate == "" {
			continue
		}
		lower := strings.ToLower(candidate)
		if strings.Contains(lower, "<html") || strings.Contains(lower, "<!doctype") || strings.Contains(lower, "<svg") {
			extractedHTML = candidate
			break
		}
	}

	// 2. Fallback: raw HTML document in output without markdown fences.
	if extractedHTML == "" {
		if m := reHTMLDoc.FindString(trimmed); m != "" {
			extractedHTML = strings.TrimSpace(m)
		}
	}

	// 3. Extract <svg>...</svg> from extractedHTML or raw output.
	searchSpace := extractedHTML
	if searchSpace == "" {
		searchSpace = trimmed
	}
	if svg := reSVGBlock.FindString(searchSpace); svg != "" {
		extractedSVG = strings.TrimSpace(svg)
		hasSVG = true
	}

	// 4. If only raw SVG was returned without an HTML wrapper, wrap it for clean iframe preview.
	if extractedHTML == "" && extractedSVG != "" {
		extractedHTML = "<!DOCTYPE html><html><head><meta charset=\"utf-8\"><style>html,body{margin:0;padding:0;width:100%;height:100%;display:flex;align-items:center;justify-content:center;background:#0f172a;overflow:hidden;}svg{max-width:100%;max-height:100%;width:100%;height:100%;}</style></head><body>" + extractedSVG + "</body></html>"
	}

	checkAnimSpace := extractedHTML
	if checkAnimSpace == "" {
		checkAnimSpace = extractedSVG
	}
	if checkAnimSpace != "" && reSVGAnimSignal.MatchString(checkAnimSpace) {
		hasAnimation = true
	}

	return extractedHTML, extractedSVG, hasSVG, hasAnimation
}
