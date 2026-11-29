package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// AdminListSeedanceTasks lists Seedance billing tasks by status (default stuck).
// GET /api/v1/admin/seedance/tasks?status=stuck&limit=100
func (h *OpenAIGatewayHandler) AdminListSeedanceTasks(c *gin.Context) {
	svc := h.seedanceBillingForAdmin(c)
	if svc == nil {
		return
	}
	status := strings.TrimSpace(c.DefaultQuery("status", service.SeedanceTaskStatusStuck))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "100"))
	tasks, err := svc.ListTasksByStatus(c.Request.Context(), status, limit)
	if err != nil {
		response.InternalError(c, err.Error())
		return
	}
	if tasks == nil {
		tasks = []*service.SeedanceTask{}
	}
	response.Success(c, gin.H{"items": tasks, "count": len(tasks)})
}

type seedanceResolveRequest struct {
	Action string `json:"action"`
}

// AdminResolveSeedanceTask releases or captures the hold of one stuck task.
// POST /api/v1/admin/seedance/tasks/:id/resolve {"action":"release"|"capture"}
func (h *OpenAIGatewayHandler) AdminResolveSeedanceTask(c *gin.Context) {
	svc := h.seedanceBillingForAdmin(c)
	if svc == nil {
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "invalid task id")
		return
	}
	var req seedanceResolveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action != service.SeedanceResolveRelease && action != service.SeedanceResolveCapture {
		response.BadRequest(c, "action must be release or capture")
		return
	}
	task, err := svc.ResolveStuckTask(c.Request.Context(), id, action)
	switch {
	case errors.Is(err, service.ErrSeedanceTaskNotStuck):
		if task == nil {
			response.NotFound(c, "seedance task not found")
			return
		}
		response.Error(c, http.StatusConflict, "seedance task is not stuck (status "+task.Status+")")
	case err != nil:
		response.InternalError(c, err.Error())
	default:
		response.Success(c, task)
	}
}

func (h *OpenAIGatewayHandler) seedanceBillingForAdmin(c *gin.Context) *service.SeedanceBillingService {
	if h == nil || h.gatewayService == nil || h.gatewayService.SeedanceBilling() == nil {
		response.Error(c, http.StatusServiceUnavailable, "seedance billing is not configured")
		return nil
	}
	return h.gatewayService.SeedanceBilling()
}
