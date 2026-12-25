// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/upright"
	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/storage"

	"github.com/gin-gonic/gin"
)

type assistantEventDetail struct {
	storage.InboundEventDetail
	Handled   bool   `json:"handled"`
	GroupName string `json:"group_name,omitempty"`
	// SenderAvatarURL 是发送者头像的本机代理地址：公开头像可由后端转发，
	// Telegram 等平台则由对应通道取回图片，浏览器不会接触平台凭据。
	SenderAvatarURL string `json:"sender_avatar_url,omitempty"`
}

type assistantEventsResponse struct {
	Range             string                 `json:"range"`
	Result            string                 `json:"result"`
	Since             *time.Time             `json:"since,omitempty"`
	Events            []assistantEventDetail `json:"events"`
	Total             int64                  `json:"total"`
	FilteredTotal     int64                  `json:"filtered_total"`
	Replied           int64                  `json:"replied"`
	NotReplied        int64                  `json:"not_replied"`
	Processing        int64                  `json:"processing"`
	Pending           int64                  `json:"pending"`
	Errors            int64                  `json:"errors"`
	Notices           int64                  `json:"notices"`
	LLMCalls          int64                  `json:"llm_calls"`
	InputTokens       int64                  `json:"input_tokens"`
	OutputTokens      int64                  `json:"output_tokens"`
	TotalTokens       int64                  `json:"total_tokens"`
	CachedInputTokens int64                  `json:"cached_input_tokens"`
	// 缓存命中率的口径：剔除发送前审核和回复触发判断，见 storage.cacheRateExcludedPurposes。
	CacheRateInputTokens       int64 `json:"cache_rate_input_tokens"`
	CacheRateCachedInputTokens int64 `json:"cache_rate_cached_input_tokens"`
	// LLMDurationMS 是这个范围内所有模型调用的墙钟耗时之和；
	// OutputTokensPerSecond 由它和输出 token 算出，不是各次调用速率的平均。
	LLMDurationMS         int64   `json:"llm_duration_ms"`
	OutputTokensPerSecond float64 `json:"output_tokens_per_second"`
	// AvgTTFTMS 只统计流式跑通的调用；TTFTCalls 为 0 表示这段范围没有可信样本。
	AvgTTFTMS float64 `json:"avg_ttft_ms"`
	TTFTCalls int64   `json:"ttft_calls"`
	// UsageMissingCalls 是上游没报用量的调用数；不为 0 时上面的 token 合计偏少。
	UsageMissingCalls int64 `json:"usage_missing_calls"`
	Page              int   `json:"page"`
	Limit             int   `json:"limit"`
	HasMore           bool  `json:"has_more"`
	// Group 是当前筛选的群号，Groups 是这个时间范围内可选的群。
	Group  string                    `json:"group,omitempty"`
	Groups []assistantEventGroupItem `json:"groups"`
	// Query 是当前的搜索词，回传给前端用于保持输入框与结果一致。
	Query string `json:"query,omitempty"`
	// User 是当前筛选的私聊对象，PrivateChats 是这个时间范围内可选的私聊。
	// 会话筛选器原来只有群，私聊事件在里面完全没有入口。
	User         string                          `json:"user,omitempty"`
	PrivateChats []assistantEventPrivateChatItem `json:"private_chats"`
	// ContextBudget 只在筛了具体某个群时给出：预算是按群算的，全部事件混在
	// 一起没有一个「这个群的预算」可言。
	ContextBudget   *assistant.ContextBudgetBreakdown  `json:"context_budget,omitempty"`
	ResidentContext *assistant.ResidentContextSnapshot `json:"resident_context,omitempty"`
	// RecentRequests 是这个群最近几轮主回复实际发出去的请求，和预算分配并排看。
	// 同 ContextBudget 一样只在选了群时给，列表模式翻页不重算。
	RecentRequests *storage.ReplyRequestStats `json:"recent_requests,omitempty"`
}

// assistantEventGroupItem 在事件数之外补上群名：筛选器只列群号的话，
// 机器人进了几十个群时根本认不出要看的是哪个。
type assistantEventGroupItem struct {
	storage.InboundEventGroup
	GroupName string `json:"group_name,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
}

// namedEventGroups 给筛选器里的群补上名字。
func (h *BotHandler) namedEventGroups(ctx context.Context, profileID string, groups []storage.InboundEventGroup) []assistantEventGroupItem {
	items := make([]assistantEventGroupItem, 0, len(groups))
	names := h.eventGroupNames(ctx, profileID)
	for _, group := range groups {
		groupID := strings.TrimSpace(group.GroupID)
		name := names[groupID]
		if name == "" {
			// 实时列表没有的群（Telegram 这类平台、机器人已退的群）用事件里记的名字。
			name = strings.TrimSpace(group.GroupName)
		}
		items = append(items, assistantEventGroupItem{
			InboundEventGroup: group,
			GroupName:         name,
			// 头像地址是纯拼接，不需要额外请求；由后端给而不是前端拼，
			// 免得把 QQ 的地址格式写死在界面里——别的平台不长这样。
			// 按群自己所属的机器人拼：「全部机器人」视图下 profileID 为空，
			// 会把 Telegram 群号当 QQ 群号去 qlogo 取头像。
			AvatarURL: h.consoleAvatarURL(avatarKindGroup, firstNonEmptyWebUI(group.BotProfileID, profileID), groupID),
		})
	}
	return items
}

// assistantEventPrivateChatItem 给筛选器里的私聊补上头像，和群选项一样由后端拼地址。
type assistantEventPrivateChatItem struct {
	storage.InboundEventPrivateChat
	AvatarURL string `json:"avatar_url,omitempty"`
}

// avatarEventPrivateChats 按私聊自己所属的机器人拼头像：「全部机器人」视图下
// profileID 为空，拿它拼会把 Telegram 账号当 QQ 号去取头像。
func (h *BotHandler) avatarEventPrivateChats(profileID string, chats []storage.InboundEventPrivateChat) []assistantEventPrivateChatItem {
	items := make([]assistantEventPrivateChatItem, 0, len(chats))
	for _, chat := range chats {
		items = append(items, assistantEventPrivateChatItem{
			InboundEventPrivateChat: chat,
			AvatarURL:               h.consoleAvatarURL(avatarKindMember, firstNonEmptyWebUI(chat.BotProfileID, profileID), strings.TrimSpace(chat.UserID)),
		})
	}
	return items
}

type assistantEventTraceResponse struct {
	Memories          []storage.InboundEventMemory          `json:"memories,omitempty"`
	TemporaryMemories []storage.InboundEventTemporaryMemory `json:"temporary_memories,omitempty"`
	EventID           string                                `json:"event_id"`
	MessageID         string                                `json:"message_id,omitempty"`
	Steps             []storage.AppLogEntry                 `json:"steps"`
	// EmptyReason 在 Steps 为空时说明真实原因，界面原样显示。
	EmptyReason string `json:"empty_reason,omitempty"`
}

func (h *BotHandler) eventTrace(c *gin.Context) {
	if h.sqlite == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "事件存储未配置"})
		return
	}
	eventID := strings.TrimSpace(c.Param("id"))
	trace, found, err := h.sqlite.InboundEventDebugTraceDetail(c.Request.Context(), eventID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "事件不存在"})
		return
	}
	memories, err := h.sqlite.LoadEventMemories(c.Request.Context(), eventID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, assistantEventTraceResponse{
		Memories:          memories.Memories,
		TemporaryMemories: memories.TemporaryMemories,
		EventID:           eventID,
		MessageID:         trace.MessageID,
		Steps:             compactTraceSteps(trace.Steps),
		EmptyReason:       trace.EmptyReason,
	})
}

// traceInlineRequestMaxBytes 是调试轨迹列表里直接带上模型请求上下文的上限。每次模型
// 请求都带着完整上下文和工具定义，一条通常几十 KB；12-15 一轮派了子任务的回复有 250
// 步、16MB，列表接口过隧道要 30 多秒，界面上一直转圈，等于看不到。超过上限的只留
// 字节数，点开那一步再按需取（eventTraceStep）。
const traceInlineRequestMaxBytes = 4 << 10

// traceRequestOmittedKey 标出这一步的 request 没随列表下发，值是它的 JSON 字节数。
const traceRequestOmittedKey = "request_omitted_bytes"

func compactTraceSteps(steps []storage.AppLogEntry) []storage.AppLogEntry {
	out := make([]storage.AppLogEntry, len(steps))
	for index, step := range steps {
		out[index] = step
		request, ok := step.Metadata["request"]
		if !ok || request == nil {
			continue
		}
		body, err := json.Marshal(request)
		if err != nil || len(body) <= traceInlineRequestMaxBytes {
			continue
		}
		metadata := make(map[string]any, len(step.Metadata))
		for key, value := range step.Metadata {
			if key != "request" {
				metadata[key] = value
			}
		}
		metadata[traceRequestOmittedKey] = len(body)
		out[index].Metadata = metadata
	}
	return out
}

// eventTraceStep 返回调试轨迹里的一步，带完整的模型请求上下文。
func (h *BotHandler) eventTraceStep(c *gin.Context) {
	if h.sqlite == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "事件存储未配置"})
		return
	}
	trace, found, err := h.sqlite.InboundEventDebugTraceDetail(c.Request.Context(), strings.TrimSpace(c.Param("id")))
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if found {
		stepID := strings.TrimSpace(c.Param("step"))
		for _, step := range trace.Steps {
			if step.ID == stepID {
				c.JSON(http.StatusOK, gin.H{"step": step})
				return
			}
		}
	}
	c.JSON(http.StatusNotFound, gin.H{"error": "这一步的调试记录不存在，可能已按保留期清理"})
}

func (h *BotHandler) eventImage(c *gin.Context) {
	if h.sqlite == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "事件存储未配置"})
		return
	}
	imageIndex, err := strconv.Atoi(strings.TrimSpace(c.Param("index")))
	if err != nil || imageIndex <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "图片序号无效"})
		return
	}
	segment, found, err := h.sqlite.InboundEventImageSegment(c.Request.Context(), c.Param("id"), imageIndex)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取事件图片失败"})
		return
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "事件图片不存在"})
		return
	}
	h.writeEventImage(c, segment)
}

// eventOutboundImage 返回这一轮机器人发出去的第 index 张图，比如表情包工具发的那张。
func (h *BotHandler) eventOutboundImage(c *gin.Context) {
	if h.sqlite == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "事件存储未配置"})
		return
	}
	index, err := strconv.Atoi(strings.TrimSpace(c.Param("index")))
	if err != nil || index <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "图片序号无效"})
		return
	}
	media, found, err := h.sqlite.InboundEventOutboundMedia(c.Request.Context(), c.Param("id"), index)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "读取出站图片失败"})
		return
	}
	if !found || media.Kind != "image" || strings.TrimSpace(media.Source) == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "出站图片不存在或未保存来源"})
		return
	}
	data := map[string]string{"file": media.Source}
	// 贴纸、本地图片发出去时记的是给协议端回源的分享地址，主机名是协议端视角的
	// （比如 host.docker.internal），WebUI 所在进程自己往往解析不了。能认出是本机
	// 分享的，就直接读背后的文件。
	if resolver, ok := h.localMedia.(assistant.LocalMediaPathResolver); ok {
		if path, found := resolver.ResolveSharedPath(media.Source); found {
			data["cached_file"] = path
		}
	}
	h.writeEventImage(c, assistant.MessageSegment{Type: "image", Data: data})
}

func (h *BotHandler) writeEventImage(c *gin.Context, segment assistant.MessageSegment) {
	body, contentType, err := assistant.ReadMessageImageSegment(c.Request.Context(), segment)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "图片源已失效或不可读取"})
		return
	}
	contentType, ok := eventRasterImageContentType(contentType)
	if !ok {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "事件图片不是受支持的栅格格式"})
		return
	}
	if c.Query("thumbnail") == "1" {
		if thumbnail, thumbnailType, thumbnailErr := eventImageThumbnail(body); thumbnailErr == nil {
			body = thumbnail
			contentType = thumbnailType
		}
	}
	c.Header("Cache-Control", "private, max-age=300")
	c.Header("Content-Disposition", "inline")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, contentType, body)
}

const eventImageThumbnailMaxDimension = 192

func eventImageThumbnail(body []byte) ([]byte, string, error) {
	source, _, err := upright.Decode(body)
	if err != nil {
		return nil, "", err
	}
	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width <= 0 || height <= 0 {
		return nil, "", image.ErrFormat
	}
	targetWidth, targetHeight := width, height
	if width > eventImageThumbnailMaxDimension || height > eventImageThumbnailMaxDimension {
		if width >= height {
			targetWidth = eventImageThumbnailMaxDimension
			targetHeight = max(1, height*eventImageThumbnailMaxDimension/width)
		} else {
			targetHeight = eventImageThumbnailMaxDimension
			targetWidth = max(1, width*eventImageThumbnailMaxDimension/height)
		}
	}
	thumbnail := image.NewRGBA(image.Rect(0, 0, targetWidth, targetHeight))
	for y := 0; y < targetHeight; y++ {
		sourceY := bounds.Min.Y + y*height/targetHeight
		for x := 0; x < targetWidth; x++ {
			sourceX := bounds.Min.X + x*width/targetWidth
			thumbnail.Set(x, y, source.At(sourceX, sourceY))
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, thumbnail); err != nil {
		return nil, "", err
	}
	return encoded.Bytes(), "image/png", nil
}

func eventRasterImageContentType(contentType string) (string, bool) {
	contentType = strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	switch contentType {
	case "image/jpeg", "image/png", "image/gif", "image/webp", "image/avif", "image/bmp", "image/x-icon":
		return contentType, true
	default:
		return "", false
	}
}

func (h *BotHandler) listEvents(c *gin.Context) {
	if h.sqlite == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "事件存储未配置"})
		return
	}
	mode := c.DefaultQuery("mode", "full")
	if mode != "full" && mode != "list" && mode != "summary" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "mode 必须为 full、list 或 summary"})
		return
	}
	queryCtx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	c.Request = c.Request.WithContext(queryCtx)
	rangeID := strings.TrimSpace(c.DefaultQuery("range", "24h"))
	since, until, ok := assistantEventsBounds(rangeID, c.Query("since"), c.Query("until"), time.Now())
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "range 仅支持 today、1h、12h、24h、7d、30d、90d、365d、custom、all"})
		return
	}
	resultFilter, ok := storage.ParseInboundEventResultFilter(c.DefaultQuery("result", string(storage.InboundEventResultAll)))
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "result 仅支持 all、replied、not_replied、pending、error、notice"})
		return
	}
	page := queryPositiveInt(c.Query("page"), 1)
	limit := queryPositiveInt(c.Query("limit"), 50)
	if limit > 100 {
		limit = 100
	}
	groupID := strings.TrimSpace(c.Query("group"))
	userID := strings.TrimSpace(c.Query("user"))
	search := strings.TrimSpace(c.Query("q"))
	profileID := strings.TrimSpace(c.Query("profile"))
	cacheKey := c.Request.URL.Query().Encode()
	if mode == "summary" {
		if cached, ok := h.cachedEventSummary(cacheKey); ok {
			c.JSON(http.StatusOK, cached)
			return
		}
	}
	stored, err := h.sqlite.ListInboundEventDetails(c.Request.Context(), storage.InboundEventQuery{
		Lightweight: mode == "list",
		SummaryOnly: mode == "summary",
		Since:       since,
		Until:       until,
		Limit:       limit,
		Offset:      (page - 1) * limit,
		Result:      resultFilter,
		GroupID:     groupID,
		UserID:      userID,
		Search:      search,
		ProfileID:   profileID,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	recentByProfile := map[string]assistant.EventRecord{}
	recentAnyProfile := map[string]assistant.EventRecord{}
	if h.runtime != nil {
		// RecentEvents 按最新在前排列，同键只保留第一条（最新结论），避免同一条消息
		// 早先记下的「排队等接话判断」占位把后来落库的真实评分原因覆盖回去。
		for _, event := range h.runtime.Status().RecentEvents {
			baseKey := assistantEventKey(string(event.Kind), event.GroupID, event.UserID, event.MessageID)
			if baseKey == "" {
				continue
			}
			if _, exists := recentAnyProfile[baseKey]; !exists {
				recentAnyProfile[baseKey] = event
			}
			if eventProfile := strings.TrimSpace(event.ProfileID); eventProfile != "" {
				scopedKey := eventProfile + "|" + baseKey
				if _, exists := recentByProfile[scopedKey]; !exists {
					recentByProfile[scopedKey] = event
				}
			}
		}
	}
	events := make([]assistantEventDetail, 0, len(stored.Events))
	groupNames := h.eventGroupNames(c.Request.Context(), profileID)
	for _, item := range stored.Events {
		decision, reason, handled := assistant.DescribeEventOutcome(item.Outcome)
		unconfirmedErrorReply := item.Outcome == "error_replied" && item.DeliveryStage != string(assistant.OutboundDeliveryAcknowledged) && item.DeliveryStage != string(assistant.OutboundDeliveryEchoPersisted)
		if unconfirmedErrorReply {
			decision, handled = "error", false
			reason = "错误说明曾发起发送，但历史记录没有可核验的 ACK 或自回显证据"
		} else if item.Decision != "" {
			decision = item.Decision
			handled = decision == "replied"
		} else if item.Status == "done" && item.Error != "" && decision != "replied" {
			// Older rows may have persisted the processing error before durable
			// decision fields existed. Keep their list badge aligned with the
			// storage-level error filter.
			decision, handled = "error", false
		}
		if item.Reason != "" && !unconfirmedErrorReply {
			reason = item.Reason
		} else if decision == "error" && item.Error != "" && !unconfirmedErrorReply {
			reason = "消息处理失败：" + item.Error
		}
		if item.Status != "done" {
			handled = false
			if item.Status == "processing" {
				decision = "processing"
				if item.Reason == "" && item.Error == "" {
					reason = "机器人正在处理这条消息"
				}
			} else {
				decision = "pending"
			}
			if item.Error != "" {
				reason = "处理失败，正在等待自动重试：" + item.Error
			}
		}
		item.Decision = decision
		item.Reason = reason
		detail := assistantEventDetail{
			InboundEventDetail: item,
			Handled:            handled,
			GroupName:          groupNames[strings.TrimSpace(item.GroupID)],
		}
		baseKey := assistantEventKey(item.Kind, item.GroupID, item.UserID, item.MessageID)
		var live assistant.EventRecord
		var found bool
		if itemProfile := strings.TrimSpace(item.ProfileID); itemProfile != "" {
			live, found = recentByProfile[itemProfile+"|"+baseKey]
			if !found {
				if candidate, ok := recentAnyProfile[baseKey]; ok && strings.TrimSpace(candidate.ProfileID) == "" {
					live, found = candidate, true
				}
			}
		} else {
			live, found = recentAnyProfile[baseKey]
		}
		if found {
			if detail.Platform == "" {
				detail.Platform = live.Platform
			}
			if detail.ProfileID == "" {
				detail.ProfileID = live.ProfileID
			}
			staleParkedLive := live.Outcome == "merged_into_backlog_turn" && item.Outcome != "" && item.Outcome != "merged_into_backlog_turn"
			requeuedPending := item.Status == "pending" && item.Outcome == "" && item.Reason == "" && live.Outcome != "merged_into_backlog_turn"
			if !staleParkedLive && !requeuedPending {
				if live.Reply != "" || detail.Reply == "" {
					detail.Reply = live.Reply
				}
				if live.Decision != "" && !unconfirmedErrorReply {
					detail.Decision = live.Decision
					detail.Reason = live.Reason
					detail.Handled = live.Handled
				}
				if live.Duration > 0 {
					detail.DurationMS = live.Duration
				}
				if live.Error != "" {
					detail.Error = live.Error
				}
			}
		}
		// 头像放在这里算：上面那段可能刚从实时记录里补上 platform，早算会漏掉。
		detail.SenderAvatarURL = h.consoleAvatarURL(avatarKindMember, detail.ProfileID, detail.UserID)
		events = append(events, detail)
	}
	response := assistantEventsResponse{
		Range:             rangeID,
		Result:            string(resultFilter),
		Events:            events,
		Total:             stored.Total,
		FilteredTotal:     stored.FilteredTotal,
		Replied:           stored.Replied,
		NotReplied:        stored.NotReplied,
		Processing:        stored.Processing,
		Pending:           stored.Pending,
		Errors:            stored.Errors,
		Notices:           stored.Notices,
		LLMCalls:          stored.LLMCalls,
		InputTokens:       stored.InputTokens,
		OutputTokens:      stored.OutputTokens,
		TotalTokens:       stored.TotalTokens,
		CachedInputTokens: stored.CachedInputTokens,

		CacheRateInputTokens:       stored.CacheRateInputTokens,
		CacheRateCachedInputTokens: stored.CacheRateCachedInputTokens,

		LLMDurationMS:         stored.LLMDurationMS,
		OutputTokensPerSecond: stored.OutputTokensPerSecond,
		AvgTTFTMS:             stored.AvgTTFTMS,
		TTFTCalls:             stored.TTFTCalls,
		UsageMissingCalls:     stored.UsageMissingCalls,

		Page:         page,
		Limit:        limit,
		HasMore:      int64(page*limit) < stored.FilteredTotal,
		Group:        groupID,
		Groups:       []assistantEventGroupItem{},
		User:         userID,
		Query:        search,
		PrivateChats: []assistantEventPrivateChatItem{},
	}
	if mode == "list" {
		response.HasMore = stored.HasMore
	}
	if mode != "list" {
		if chats, err := h.sqlite.ListInboundEventPrivateChats(c.Request.Context(), since, botProfileScope(c)); err == nil {
			response.PrivateChats = h.avatarEventPrivateChats(botProfileScope(c), chats)
		}
		if groups, err := h.sqlite.ListInboundEventGroups(c.Request.Context(), since, botProfileScope(c)); err == nil {
			response.Groups = h.namedEventGroups(c.Request.Context(), botProfileScope(c), groups)
		} else {
			// 筛选器列不出来不该让整页打不开：事件本身已经查到了。
			log.Printf("assistant events: list groups failed: %v", err)
		}
	}
	if budgetRuntime, ok := h.runtime.(contextBudgetRuntime); ok && groupID != "" {
		breakdown := budgetRuntime.ContextBudgetBreakdownForGroup(profileID, groupID)
		response.ContextBudget = &breakdown
	}
	if groupID != "" && mode != "list" && h.sqlite != nil {
		// 只看最近一天、最近 50 轮：要的是「现在长什么样」，不是历史均值。
		if stats, err := h.sqlite.GroupReplyRequestStats(c.Request.Context(), profileID, groupID, time.Now().Add(-24*time.Hour), 50); err == nil && stats.Turns > 0 {
			response.RecentRequests = &stats
		} else if err != nil {
			log.Printf("assistant events: reply request stats failed: %v", err)
		}
	}
	// 常驻上下文不要求选中群：不选群就是这台机器人私聊场景下的底价，选了群再叠上
	// 分群覆盖和这个会话的便签。它只在概览里给，列表模式每翻一页重算一遍不值当。
	if residentRuntime, ok := h.runtime.(residentContextRuntime); ok && mode != "list" {
		snapshot := residentRuntime.ResidentContextForGroup(c.Request.Context(), profileID, groupID)
		response.ResidentContext = &snapshot
	}
	if !since.IsZero() {
		response.Since = &since
	}
	if mode == "summary" {
		h.cacheEventSummary(cacheKey, response)
	}
	c.JSON(http.StatusOK, response)
}

func assistantEventsSince(rangeID string, now time.Time) (time.Time, bool) {
	switch rangeID {
	case "1h", "24h", "7d", "30d", "all":
		since, _, ok := assistantEventsBounds(rangeID, "", "", now)
		return since, ok
	default:
		return time.Time{}, false
	}
}

func assistantEventsBounds(rangeID, rawSince, rawUntil string, now time.Time) (time.Time, time.Time, bool) {
	rawSince = strings.TrimSpace(rawSince)
	rawUntil = strings.TrimSpace(rawUntil)
	if rawSince != "" || rawUntil != "" || rangeID == "custom" {
		var since, until time.Time
		var err error
		if rawSince != "" {
			since, err = time.Parse(time.RFC3339Nano, rawSince)
			if err != nil {
				return time.Time{}, time.Time{}, false
			}
		}
		if rawUntil != "" {
			until, err = time.Parse(time.RFC3339Nano, rawUntil)
			if err != nil {
				return time.Time{}, time.Time{}, false
			}
		}
		if !since.IsZero() && !until.IsZero() && !since.Before(until) {
			return time.Time{}, time.Time{}, false
		}
		return since, until, true
	}
	switch rangeID {
	case "today":
		loc := now.Location()
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc), time.Time{}, true
	case "1h":
		return now.Add(-time.Hour), time.Time{}, true
	case "12h":
		return now.Add(-12 * time.Hour), time.Time{}, true
	case "24h":
		return now.Add(-24 * time.Hour), time.Time{}, true
	case "7d":
		return now.Add(-7 * 24 * time.Hour), time.Time{}, true
	case "30d":
		return now.Add(-30 * 24 * time.Hour), time.Time{}, true
	case "90d":
		return now.Add(-90 * 24 * time.Hour), time.Time{}, true
	case "365d":
		return now.AddDate(-1, 0, 0), time.Time{}, true
	case "all":
		return time.Time{}, time.Time{}, true
	default:
		return time.Time{}, time.Time{}, false
	}
}

func queryPositiveInt(raw string, fallback int) int {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

func assistantEventKey(kind, groupID, userID, messageID string) string {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return ""
	}
	return strings.Join([]string{strings.TrimSpace(kind), strings.TrimSpace(groupID), strings.TrimSpace(userID), messageID}, "|")
}
