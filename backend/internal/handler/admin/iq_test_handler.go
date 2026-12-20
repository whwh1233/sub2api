package admin

import (
	"errors"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// IQTestHandler handles admin-only IQ test configuration and run endpoints.
type IQTestHandler struct {
	iqTestSvc *service.IQTestService
}

// NewIQTestHandler creates an IQTestHandler.
func NewIQTestHandler(iqTestSvc *service.IQTestService) *IQTestHandler {
	return &IQTestHandler{iqTestSvc: iqTestSvc}
}

type updateIQTestConfigRequest struct {
	Enabled         *bool `json:"enabled"`
	IntervalSeconds *int  `json:"interval_seconds"`
}

// GetState GET /api/v1/admin/iq-test/state
func (h *IQTestHandler) GetState(c *gin.Context) {
	state, err := h.iqTestSvc.GetState(c.Request.Context())
	if err != nil {
		response.InternalError(c, err.Error())
		return
	}
	response.Success(c, state)
}

// UpdateConfig PUT /api/v1/admin/iq-test/config
func (h *IQTestHandler) UpdateConfig(c *gin.Context) {
	var req updateIQTestConfigRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	cfg, err := h.iqTestSvc.UpdateConfig(c.Request.Context(), req.Enabled, req.IntervalSeconds)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	response.Success(c, cfg)
}

// ListRuns GET /api/v1/admin/iq-test/runs
func (h *IQTestHandler) ListRuns(c *gin.Context) {
	limit := 100
	if raw := c.Query("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	hours := 24
	if raw := c.Query("hours"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 {
			hours = parsed
		}
	}
	runs, err := h.iqTestSvc.ListRuns(c.Request.Context(), limit, hours)
	if err != nil {
		response.InternalError(c, err.Error())
		return
	}
	response.Success(c, runs)
}

// GetRun GET /api/v1/admin/iq-test/runs/:id
func (h *IQTestHandler) GetRun(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "invalid run id")
		return
	}
	run, err := h.iqTestSvc.GetRun(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, service.ErrIQTestNotFound) {
			response.NotFound(c, "iq test run not found")
			return
		}
		response.InternalError(c, err.Error())
		return
	}
	response.Success(c, run)
}

// TriggerNow POST /api/v1/admin/iq-test/run
func (h *IQTestHandler) TriggerNow(c *gin.Context) {
	run, err := h.iqTestSvc.StartRunAsync("manual")
	if err != nil {
		if errors.Is(err, service.ErrIQTestAlreadyRunning) {
			response.Error(c, 409, err.Error())
			return
		}
		response.InternalError(c, err.Error())
		return
	}
	response.Success(c, run)
}

// DeleteRun DELETE /api/v1/admin/iq-test/runs/:id
func (h *IQTestHandler) DeleteRun(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "invalid run id")
		return
	}
	if err := h.iqTestSvc.DeleteRun(c.Request.Context(), id); err != nil {
		if errors.Is(err, service.ErrIQTestNotFound) {
			response.NotFound(c, "iq test run not found")
			return
		}
		response.InternalError(c, err.Error())
		return
	}
	response.Success(c, gin.H{"deleted": true})
}
