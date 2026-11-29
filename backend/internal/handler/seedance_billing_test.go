//go:build unit

package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type seedanceHandlerRepo struct {
	mu         sync.Mutex
	lookupErr  error
	reserveErr error
	reserved   []service.SeedanceHoldCommand
	finalized  []service.SeedanceFinalizeCommand
	tasks      []*service.SeedanceTask
}

func (r *seedanceHandlerRepo) ReserveSeedanceHold(_ context.Context, cmd *service.SeedanceHoldCommand, t *service.SeedanceTask) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reserveErr != nil {
		return r.reserveErr
	}
	r.reserved = append(r.reserved, *cmd)
	t.ID = int64(len(r.tasks) + 1)
	r.tasks = append(r.tasks, t)
	return nil
}

func (r *seedanceHandlerRepo) ActivateSeedanceTask(_ context.Context, holdID string, a service.SeedanceTaskActivation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.tasks {
		if t.HoldID == holdID && t.Status == service.SeedanceTaskStatusReserving {
			t.TaskKey, t.AccountID, t.Status = a.TaskKey, a.AccountID, service.SeedanceTaskStatusPending
			return nil
		}
	}
	return errors.New("not reserving")
}

func (r *seedanceHandlerRepo) GetSeedanceTaskByKey(_ context.Context, key string) (*service.SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lookupErr != nil {
		return nil, r.lookupErr
	}
	for _, t := range r.tasks {
		if t.TaskKey == key {
			return t, nil
		}
	}
	return nil, nil
}

func (r *seedanceHandlerRepo) ClaimDueSeedanceTasks(context.Context, time.Time, int, time.Duration) ([]*service.SeedanceTask, error) {
	return nil, nil
}

func (r *seedanceHandlerRepo) UpdateSeedanceTaskPoll(context.Context, int64, service.SeedancePollUpdate) error {
	return nil
}

func (r *seedanceHandlerRepo) MarkSeedanceSuccessObserved(context.Context, int64, int, string, time.Time) error {
	return nil
}

func (r *seedanceHandlerRepo) MarkSeedanceTaskStuck(context.Context, int64, string) error { return nil }

func (r *seedanceHandlerRepo) FinalizeSeedanceHold(_ context.Context, cmd *service.SeedanceFinalizeCommand) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.tasks {
		if t.HoldID == cmd.HoldID && t.Status == cmd.ExpectedStatus {
			t.Status = cmd.TaskStatus
			r.finalized = append(r.finalized, *cmd)
			return true, nil
		}
	}
	return false, service.ErrSeedanceTaskStateChanged
}

func (r *seedanceHandlerRepo) GetSeedanceTaskByID(_ context.Context, id int64) (*service.SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.tasks {
		if t.ID == id {
			return t, nil
		}
	}
	return nil, nil
}

func (r *seedanceHandlerRepo) ListSeedanceTasksByStatus(_ context.Context, status string, _ int) ([]*service.SeedanceTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*service.SeedanceTask
	for _, t := range r.tasks {
		if t.Status == status {
			out = append(out, t)
		}
	}
	return out, nil
}

var lastSeedanceBindings *grokMediaSlotBindings

func newSeedanceBillingHandler(t *testing.T) (*OpenAIGatewayHandler, *seedanceHandlerRepo, *grokMediaSlotUpstream) {
	t.Helper()
	h, _, bindings, upstream := newGrokMediaSlotHandler(t, false, false, service.PlatformOpenAI)
	lastSeedanceBindings = bindings
	repo := &seedanceHandlerRepo{}
	svc := service.NewSeedanceBillingService(h.gatewayService, repo, nil, nil, &config.Config{})
	svc.SetTokenPricer(func(_ context.Context, _ *service.APIKey, model string, tokens int) (float64, float64, error) {
		switch model {
		case "doubao-seedance":
			return float64(tokens) * 40e-6, float64(tokens) * 40e-6, nil
		case "free-seedance":
			return 0, 0, nil
		}
		return 0, 0, service.ErrSeedanceHoldUnpriced
	})
	h.gatewayService.SetSeedanceBilling(svc)
	return h, repo, upstream
}

func seedanceCreateContext(body string) (*gin.Context, *httptest.ResponseRecorder) {
	c, w := grokMediaSlotContext(context.Background(), true)
	key, _ := middleware.GetAPIKeyFromContext(c)
	key.Group.Platform = service.PlatformOpenAI
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v3/contents/generations/tasks", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, w
}

const seedanceCreateBody = `{"model":"doubao-seedance","resolution":"720p","duration":4,"callback_url":"https://client/cb","content":[{"type":"text","text":"waves"}]}`

func TestSeedanceCreateHoldsAndRegistersTask(t *testing.T) {
	h, repo, upstream := newSeedanceBillingHandler(t)
	var forwarded string
	upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
		b, _ := io.ReadAll(req.Body)
		forwarded = string(b)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"task-ark"}`))}, nil
	}
	c, w := seedanceCreateContext(seedanceCreateBody)
	h.SeedanceTasks(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Len(t, repo.reserved, 1)
	require.InDelta(t, 4*21000*40e-6*1.1, repo.reserved[0].Amount, 1e-9)
	require.Len(t, repo.tasks, 1)
	require.Equal(t, "seedance:task-ark", repo.tasks[0].TaskKey)
	require.Equal(t, service.SeedanceTaskStatusPending, repo.tasks[0].Status)
	require.Equal(t, repo.reserved[0].HoldID, repo.tasks[0].HoldID)
	require.Empty(t, repo.finalized, "registered hold stays frozen until settlement")
	require.Empty(t, lastSeedanceBindings.pending, "hold-managed task stores no legacy per-poll pending billing")
	require.NotContains(t, forwarded, "callback_url", "client callbacks are never forwarded upstream")
}

func TestSeedanceCreateRejectsInsufficientBalanceWithoutForwarding(t *testing.T) {
	h, repo, upstream := newSeedanceBillingHandler(t)
	repo.reserveErr = service.ErrInsufficientBalance
	c, w := seedanceCreateContext(seedanceCreateBody)
	h.SeedanceTasks(c)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Zero(t, upstream.calls, "nothing forwarded when the hold is rejected")
	require.Empty(t, repo.tasks)
}

func TestSeedanceCreateRejectsUnpricedModel(t *testing.T) {
	h, _, upstream := newSeedanceBillingHandler(t)
	c, w := seedanceCreateContext(`{"model":"unpriced","content":[{"type":"text","text":"x"}]}`)
	h.SeedanceTasks(c)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Zero(t, upstream.calls)
}

func TestSeedanceCreateReleasesHoldOnUpstreamError(t *testing.T) {
	h, repo, upstream := newSeedanceBillingHandler(t)
	upstream.call = func(*http.Request, int64) (*http.Response, error) {
		return &http.Response{StatusCode: 400, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"InvalidParameter"}}`))}, nil
	}
	c, w := seedanceCreateContext(seedanceCreateBody)
	h.SeedanceTasks(c)
	require.Equal(t, 400, w.Code, w.Body.String())
	require.Len(t, repo.reserved, 1)
	require.Len(t, repo.finalized, 1)
	require.Equal(t, repo.reserved[0].HoldID, repo.finalized[0].HoldID)
	require.Equal(t, repo.reserved[0].Amount, repo.finalized[0].Amount)
	require.Equal(t, service.SeedanceTaskStatusReleased, repo.tasks[0].Status, "reserving row marked released with the refund")
}

func TestSeedanceCreateZeroCostPassesWithoutHold(t *testing.T) {
	h, repo, upstream := newSeedanceBillingHandler(t)
	upstream.call = func(*http.Request, int64) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"task-free"}`))}, nil
	}
	c, w := seedanceCreateContext(`{"model":"free-seedance","resolution":"720p","content":[{"type":"text","text":"x"}]}`)
	h.SeedanceTasks(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Empty(t, repo.reserved, "zero estimate: no hold, legacy billing")
	require.Len(t, lastSeedanceBindings.pending, 1, "legacy pending billing kept for unheld tasks")
	require.Equal(t, 1, upstream.calls)
}

func TestSeedanceLegacyPendingTaskStillBilledWhenTaskLookupFails(t *testing.T) {
	h, repo, upstream := newSeedanceBillingHandler(t)
	upstream.call = func(req *http.Request, _ int64) (*http.Response, error) {
		body := `{"id":"task-free"}`
		if req.Method == http.MethodGet {
			body = `{"id":"task-free","status":"succeeded","usage":{"total_tokens":1000}}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	c, w := seedanceCreateContext(`{"model":"free-seedance","resolution":"720p","content":[{"type":"text","text":"x"}]}`)
	h.SeedanceTasks(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Len(t, lastSeedanceBindings.pending, 1)

	repo.lookupErr = errors.New("db timeout")
	c, w = grokMediaSlotContext(context.Background(), false)
	key, _ := middleware.GetAPIKeyFromContext(c)
	key.Group.Platform = service.PlatformOpenAI
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v3/contents/generations/tasks/task-free", nil)
	c.Params = gin.Params{{Key: "task_id", Value: "task-free"}}
	h.SeedanceTasks(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Len(t, lastSeedanceBindings.billed, 1, "legacy Redis pending owns the task: billed despite the DB error")
}

func TestSeedanceAdminListAndResolveStuckTask(t *testing.T) {
	h, repo, upstream := newSeedanceBillingHandler(t)
	upstream.call = func(*http.Request, int64) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"id":"task-stuck"}`))}, nil
	}
	c, w := seedanceCreateContext(seedanceCreateBody)
	h.SeedanceTasks(c)
	require.Equal(t, 200, w.Code, w.Body.String())
	repo.tasks[0].Status = service.SeedanceTaskStatusStuck

	gin.SetMode(gin.TestMode)
	lw := httptest.NewRecorder()
	lc, _ := gin.CreateTestContext(lw)
	lc.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/seedance/tasks?status=stuck", nil)
	h.AdminListSeedanceTasks(lc)
	require.Equal(t, 200, lw.Code, lw.Body.String())
	require.Contains(t, lw.Body.String(), `"count":1`)

	resolve := func(action string) *httptest.ResponseRecorder {
		rw := httptest.NewRecorder()
		rc, _ := gin.CreateTestContext(rw)
		rc.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/seedance/tasks/1/resolve", strings.NewReader(`{"action":"`+action+`"}`))
		rc.Request.Header.Set("Content-Type", "application/json")
		rc.Params = gin.Params{{Key: "id", Value: "1"}}
		h.AdminResolveSeedanceTask(rc)
		return rw
	}
	require.Equal(t, http.StatusBadRequest, resolve("delete").Code)
	rw := resolve("release")
	require.Equal(t, 200, rw.Code, rw.Body.String())
	require.Equal(t, service.SeedanceTaskStatusReleased, repo.tasks[0].Status)
	require.Len(t, repo.finalized, 1)
	require.Equal(t, http.StatusConflict, resolve("release").Code, "second resolve moves no money")
	require.Len(t, repo.finalized, 1)
}
