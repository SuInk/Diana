// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/SuInk/diana/model/assistant"
	"github.com/gin-gonic/gin"
)

type goalRuntime interface {
	Goals() []assistant.GoalStatus
	GoalHistory(ctx context.Context, limit int) ([]assistant.GoalStatus, error)
	ClearGoal(id string) error
	EditGoal(id, goal string) error
}

func (h *BotHandler) goalRuntime(c *gin.Context) (goalRuntime, bool) {
	r, ok := h.runtime.(goalRuntime)
	if !ok {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "目标不可用"})
	}
	return r, ok
}

func (h *BotHandler) listGoals(c *gin.Context) {
	r, ok := h.goalRuntime(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": r.Goals()})
}

func (h *BotHandler) listGoalHistory(c *gin.Context) {
	r, ok := h.goalRuntime(c)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(c.Query("limit"))
	items, err := r.GoalHistory(c.Request.Context(), limit)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "goal_history", err, "", nil)
		return
	}
	if items == nil {
		items = []assistant.GoalStatus{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (h *BotHandler) clearGoal(c *gin.Context) {
	r, ok := h.goalRuntime(c)
	if !ok {
		return
	}
	id := c.Param("id")
	if err := r.ClearGoal(id); err != nil {
		h.writeError(c, goalErrorStatus(err), "goal_clear", err, id, nil)
		return
	}
	recordRequestOperation(c, h.logs, "goal_clear", "目标已结束", id, map[string]any{"id": id})
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func (h *BotHandler) editGoal(c *gin.Context) {
	r, ok := h.goalRuntime(c)
	if !ok {
		return
	}
	var payload struct {
		Goal string `json:"goal"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "目标请求格式错误"})
		return
	}
	id := c.Param("id")
	if err := r.EditGoal(id, payload.Goal); err != nil {
		h.writeError(c, goalErrorStatus(err), "goal_edit", err, id, nil)
		return
	}
	recordRequestOperation(c, h.logs, "goal_edit", "目标已修改", id, map[string]any{"id": id})
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func goalErrorStatus(err error) int {
	if errors.Is(err, assistant.ErrGoalNotFound) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}
