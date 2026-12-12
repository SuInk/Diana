// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/gin-gonic/gin"
)

type memoryDreamRuntime interface {
	RunDreamNow(ctx context.Context, profileID, groupID, session string) (assistant.MemoryLedgerRecord, error)
	DreamTargetsForProfile(ctx context.Context, profileID string) []assistant.DreamTargetSummary
}

type memoryLedgerResponse struct {
	Records      []assistant.MemoryLedgerRecord `json:"records"`
	Summary      assistant.MemoryLedgerSummary  `json:"summary"`
	GroupNames   map[string]string              `json:"group_names,omitempty"`
	NextBeforeID int64                          `json:"next_before_id,omitempty"`
}

type dreamTargetItem struct {
	assistant.DreamTargetSummary
	GroupName string `json:"group_name,omitempty"`
}

type dreamTargetsResponse struct {
	Targets []dreamTargetItem `json:"targets"`
}

type runDreamPayload struct {
	ProfileID string `json:"profile_id"`
	GroupID   string `json:"group_id"`
	Session   string `json:"session"`
}

var memoryLedgerStatuses = map[string]bool{
	assistant.MemoryLedgerStatusApplied: true,
	assistant.MemoryLedgerStatusNoop:    true,
	assistant.MemoryLedgerStatusFailed:  true,
}

// allowedValue 只放行白名单里的取值，别的一律当不限。
func allowedValue(value string, allowed ...string) string {
	value = strings.TrimSpace(value)
	for _, candidate := range allowed {
		if value == candidate {
			return value
		}
	}
	return ""
}

func (h *BotHandler) listMemoryLedger(c *gin.Context) {
	if h.sqlite == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "记忆账本存储未配置"})
		return
	}
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "40"))
	if limit <= 0 || limit > 200 {
		limit = 40
	}
	beforeID, _ := strconv.ParseInt(c.Query("before_id"), 10, 64)
	var since time.Time
	if seconds, err := strconv.ParseInt(c.Query("since"), 10, 64); err == nil && seconds > 0 {
		since = time.Unix(seconds, 0)
	}
	var statuses []string
	if _, present := c.GetQuery("status"); present {
		statuses = []string{}
		for _, status := range strings.Split(c.Query("status"), ",") {
			if status = strings.TrimSpace(status); memoryLedgerStatuses[status] {
				statuses = append(statuses, status)
			}
		}
	}
	profileID := botProfileScope(c)
	filter := assistant.MemoryLedgerFilter{
		BotProfileID:     profileID,
		Stage:            allowedValue(c.Query("stage"), assistant.MemoryLedgerStageWindow, assistant.MemoryLedgerStageDream),
		Statuses:         statuses,
		ChatKind:         allowedValue(c.Query("chat"), assistant.MemoryLedgerChatGroup, assistant.MemoryLedgerChatPrivate),
		GroupID:          strings.TrimSpace(c.Query("group_id")),
		Person:           strings.TrimSpace(c.Query("person")),
		Query:            strings.TrimSpace(c.Query("q")),
		Model:            strings.TrimSpace(c.Query("model")),
		Since:            since,
		ManualOnly:       c.Query("manual") == "1",
		HasMemoryChanges: c.Query("memory_changes") == "1",
		HasStyleUpdate:   c.Query("style_updated") == "1",
		BeforeID:         beforeID,
		Limit:            limit + 1,
	}
	ctx := c.Request.Context()
	records, err := h.sqlite.ListMemoryLedger(ctx, filter)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "memory_ledger_list", err, "", nil)
		return
	}
	summary, err := h.sqlite.SummarizeMemoryLedger(ctx, filter)
	if err != nil {
		h.writeError(c, http.StatusInternalServerError, "memory_ledger_summary", err, "", nil)
		return
	}
	resp := memoryLedgerResponse{
		Records:    records,
		Summary:    summary,
		GroupNames: h.eventGroupNames(ctx, profileID),
	}
	if len(records) > limit {
		resp.Records = records[:limit]
		resp.NextBeforeID = records[limit-1].ID
	}
	c.JSON(http.StatusOK, resp)
}

func (h *BotHandler) listDreamTargets(c *gin.Context) {
	ctx := c.Request.Context()
	profileID := botProfileScope(c)
	groupNames := h.eventGroupNames(ctx, profileID)

	var base []assistant.DreamTargetSummary
	if dreamer, ok := h.runtime.(memoryDreamRuntime); ok && dreamer != nil {
		base = dreamer.DreamTargetsForProfile(ctx, profileID)
	}

	seen := map[string]bool{}
	items := make([]dreamTargetItem, 0, len(base)+8)
	for _, target := range base {
		key := target.ProfileID + "\x00" + target.Session
		seen[key] = true
		if target.GroupID != "" {
			seen["group\x00"+target.ProfileID+"\x00"+target.GroupID] = true
		}
		items = append(items, dreamTargetItem{
			DreamTargetSummary: target,
			GroupName:          groupNames[strings.TrimSpace(target.GroupID)],
		})
	}

	// 进程刚重启尚未收到实时消息时，从近期入站群记录补齐候选群，方便随时手动做梦。
	if h.sqlite != nil && len(items) < 20 {
		if recentGroups, err := h.sqlite.ListInboundEventGroups(ctx, time.Now().Add(-14*24*time.Hour), profileID); err == nil {
			for _, g := range recentGroups {
				gKey := "group\x00" + g.BotProfileID + "\x00" + g.GroupID
				if g.GroupID == "" || seen[gKey] {
					continue
				}
				seen[gKey] = true
				name := strings.TrimSpace(g.GroupName)
				if cached := groupNames[g.GroupID]; cached != "" {
					name = cached
				}
				items = append(items, dreamTargetItem{
					DreamTargetSummary: assistant.DreamTargetSummary{
						ProfileID: g.BotProfileID,
						ChatKind:  assistant.MemoryLedgerChatGroup,
						GroupID:   g.GroupID,
					},
					GroupName: name,
				})
				if len(items) >= 30 {
					break
				}
			}
		}
	}

	c.JSON(http.StatusOK, dreamTargetsResponse{Targets: items})
}

func (h *BotHandler) runMemoryDream(c *gin.Context) {
	dreamer, ok := h.runtime.(memoryDreamRuntime)
	if !ok || dreamer == nil {
		c.JSON(http.StatusNotImplemented, gin.H{"error": "当前运行时不支持手动做梦"})
		return
	}
	var payload runDreamPayload
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&payload); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式无效"})
			return
		}
	}
	profileID := strings.TrimSpace(payload.ProfileID)
	if profileID == "" {
		profileID = botProfileScope(c)
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
	defer cancel()
	record, err := dreamer.RunDreamNow(ctx, profileID, strings.TrimSpace(payload.GroupID), strings.TrimSpace(payload.Session))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"record": record})
}
