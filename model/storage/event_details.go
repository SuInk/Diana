// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"
)

// InboundEventDetail is the durable message-processing audit row exposed to
// the WebUI.
type InboundEventDetail struct {
	ID              string    `json:"id"`
	At              time.Time `json:"at"`
	Kind            string    `json:"kind"`
	Platform        string    `json:"platform,omitempty"`
	ProfileID       string    `json:"profile_id,omitempty"`
	GroupID         string    `json:"group_id,omitempty"`
	ExternalGroupID string    `json:"external_group_id,omitempty"`
	UserID          string    `json:"user_id,omitempty"`
	ExternalUserID  string    `json:"external_user_id,omitempty"`
	SenderName      string    `json:"sender_name,omitempty"`
	SenderRole      string    `json:"sender_role,omitempty"`
	// SenderLevel 是发言者的群等级。回复门槛按等级卡人，排查「为什么这条没回」
	// 时得能直接看到当时的等级，而不是回群里翻资料卡。
	SenderLevel       int        `json:"sender_level,omitempty"`
	SenderLevelLabel  string     `json:"sender_level_label,omitempty"`
	SubType           string     `json:"sub_type,omitempty"`
	OriginalTime      *time.Time `json:"original_time,omitempty"`
	Edited            bool       `json:"edited,omitempty"`
	EditTime          *time.Time `json:"edit_time,omitempty"`
	OperatorID        string     `json:"operator_id,omitempty"`
	OperatorName      string     `json:"operator_name,omitempty"`
	OperatorRole      string     `json:"operator_role,omitempty"`
	MessageID         string     `json:"message_id,omitempty"`
	Text              string     `json:"text,omitempty"`
	Status            string     `json:"status"`
	Outcome           string     `json:"outcome,omitempty"`
	Decision          string     `json:"decision,omitempty"`
	Reason            string     `json:"reason,omitempty"`
	Reply             string     `json:"reply,omitempty"`
	Error             string     `json:"error,omitempty"`
	DurationMS        int64      `json:"duration_ms,omitempty"`
	DeliveryStage     string     `json:"delivery_stage,omitempty"`
	OutboundMessageID string     `json:"outbound_message_id,omitempty"`
	ReplyGeneratedAt  *time.Time `json:"reply_generated_at,omitempty"`
	SendAttemptedAt   *time.Time `json:"send_attempted_at,omitempty"`
	SendAckedAt       *time.Time `json:"send_acked_at,omitempty"`
	SelfEchoAt        *time.Time `json:"self_echo_at,omitempty"`
	DeliveryError     string     `json:"delivery_error,omitempty"`
	LLMCalls          int64      `json:"llm_calls,omitempty"`
	ToolCalls         int64      `json:"tool_calls,omitempty"` // Agent 实际执行的工具次数，一条消息跑过几轮（比如重试）就加总
	InputTokens       int64      `json:"input_tokens,omitempty"`
	OutputTokens      int64      `json:"output_tokens,omitempty"`
	TotalTokens       int64      `json:"total_tokens,omitempty"`
	CachedInputTokens int64      `json:"cached_input_tokens,omitempty"`
	// 缓存命中率的口径：剔除发送前审核和回复触发判断，见 cacheRateExcludedPurposes。
	CacheRateInputTokens       int64 `json:"cache_rate_input_tokens,omitempty"`
	CacheRateCachedInputTokens int64 `json:"cache_rate_cached_input_tokens,omitempty"`
	// LLMDurationMS 是这条消息所有模型调用的墙钟耗时之和，和上面的 DurationMS
	// （整条消息的处理耗时）不是一回事：后者还包含插件、发送和等待。
	LLMDurationMS int64 `json:"llm_duration_ms,omitempty"`
	// OutputTokensPerSecond 由 OutputTokens 和 LLMDurationMS 算出，不是各次调用
	// 速率的平均——那个数没有物理意义。
	OutputTokensPerSecond float64 `json:"output_tokens_per_second,omitempty"`
	// AvgTTFTMS 是首 token 时延的均值，只统计真正流式跑通的那些调用；
	// TTFTCalls 是其中的调用数，为 0 说明这段范围里没有可信的 TTFT 样本。
	AvgTTFTMS float64 `json:"avg_ttft_ms,omitempty"`
	TTFTCalls int64   `json:"ttft_calls,omitempty"`
	// UsageMissingCalls 是上游没报用量的调用数（按张计费的生图中转常见）。不为 0
	// 时上面的 token 数是偏少的，界面要说出来，不能让人以为这些调用没花钱。
	UsageMissingCalls int64 `json:"usage_missing_calls,omitempty"`
	// ReplyModels 是这条消息主回复（purpose=reply）实际用到的模型，按首次调用排序。
	// 带图的轮次会先走视觉模型再回到对话模型，所以可能不止一个。
	ReplyModels []string `json:"reply_models,omitempty"`
	// Models 是这条消息所有模型调用按模型汇总的次数，路由、审核、记忆抽取都算。
	Models []InboundEventModelUsage `json:"models,omitempty"`
	// Purposes 是这条消息的模型调用按用途汇总的次数、输入和缓存命中，记录页据此
	// 分用途显示命中率：主回复和审核、触发判断的命中率差得很远，合在一起看不出谁拖后腿。
	Purposes []InboundEventPurposeUsage `json:"purposes,omitempty"`
	Images   []InboundEventImage        `json:"images,omitempty"`
	Memories []InboundEventMemory       `json:"memories,omitempty"`
	// TemporaryMemories 是本轮实际进入模型上下文的短期状态：会话线程便签和
	// thread_state 私有任务状态。它们只通过管理员事件接口返回。
	TemporaryMemories []InboundEventTemporaryMemory `json:"temporary_memories,omitempty"`
	// Subtasks 是这条消息触发的后台子任务（生成图片、文档 OCR 等）。图片是任务跑完
	// 之后异步发出去的，事件详情里只有一句文字回复时看不出它从哪来。
	Subtasks []assistant.InboundEventSubtask `json:"subtasks,omitempty"`
	// Delivery 是这一轮实际发出去的内容概览。Reply 只是文本，说不出还发了转发
	// 卡片、几张图或一个视频。
	Delivery assistant.OutboundDelivery `json:"delivery,omitempty"`
	// Recalls 是这一轮发出去的消息后来被撤回的记录，控制台据此把撤回通知那一行
	// 合进原回复。
	Recalls []InboundEventRecall `json:"recalls,omitempty"`
	// Quote 是这条消息引用的原消息。它不再以「[回复 某人：原话]」夹在 Text 里，
	// 控制台单独画成正文上方的引用块。
	Quote *assistant.DisplayQuote `json:"quote,omitempty"`
}

// InboundEventImage intentionally contains display metadata only. The WebUI
// serves image bytes through an authenticated event-scoped endpoint so local
// cache paths and temporary OneBot URLs never leak into the event list.
type InboundEventImage struct {
	Index       int    `json:"index"`
	Summary     string `json:"summary,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

type InboundEventMemory struct {
	ID              string  `json:"id,omitempty"`
	Kind            string  `json:"kind,omitempty"`
	Topic           string  `json:"topic,omitempty"`
	Entity          string  `json:"entity,omitempty"`
	Content         string  `json:"content"`
	SourceType      string  `json:"source_type,omitempty"`
	ScopeKey        string  `json:"scope_key,omitempty"`
	SourceGroupID   string  `json:"source_group_id,omitempty"`
	SourceMessageID string  `json:"source_message_id,omitempty"`
	Visibility      string  `json:"visibility,omitempty"`
	Sensitive       bool    `json:"sensitive,omitempty"`
	Confidence      float64 `json:"confidence,omitempty"`
	Importance      float64 `json:"importance,omitempty"`
	RetrievalScore  float64 `json:"retrieval_score,omitempty"`
	RetrievalReason string  `json:"retrieval_reason,omitempty"`
}

type InboundEventTemporaryMemory struct {
	ID              string `json:"id,omitempty"`
	Kind            string `json:"kind"`
	Scope           string `json:"scope,omitempty"`
	TaskKind        string `json:"task_kind,omitempty"`
	Topic           string `json:"topic,omitempty"`
	Content         any    `json:"content"`
	Version         int    `json:"version,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	SourceMessageID string `json:"source_message_id,omitempty"`
}

type InboundEventDetailPage struct {
	HasMore           bool
	Events            []InboundEventDetail
	Total             int64
	FilteredTotal     int64
	Replied           int64
	NotReplied        int64
	Processing        int64
	Pending           int64
	Errors            int64
	Notices           int64
	LLMCalls          int64
	InputTokens       int64
	OutputTokens      int64
	TotalTokens       int64
	CachedInputTokens int64
	// CacheRateInputTokens/CacheRateCachedInputTokens 是算缓存命中率用的口径：剔除了
	// 发送前审核和回复触发判断，见 cacheRateExcludedPurposes。
	CacheRateInputTokens       int64
	CacheRateCachedInputTokens int64
	// LLMDurationMS/OutputTokensPerSecond 与单条事件同义，范围是整个筛选窗口。
	LLMDurationMS         int64
	OutputTokensPerSecond float64
	AvgTTFTMS             float64
	TTFTCalls             int64
	UsageMissingCalls     int64
}

// InboundEventResultFilter limits event detail rows without changing the
// aggregate overview for the selected time range.
type InboundEventResultFilter string

const (
	InboundEventResultAll        InboundEventResultFilter = "all"
	InboundEventResultReplied    InboundEventResultFilter = "replied"
	InboundEventResultNotReplied InboundEventResultFilter = "not_replied"
	InboundEventResultProcessing InboundEventResultFilter = "processing"
	InboundEventResultPending    InboundEventResultFilter = "pending"
	InboundEventResultError      InboundEventResultFilter = "error"
	InboundEventResultNotice     InboundEventResultFilter = "notice"
)

const (
	inboundEventRepliedCondition = `(i.status = 'done' AND ((COALESCE(i.outcome, '') = 'error_replied' AND COALESCE(i.delivery_stage, '') IN ('acknowledged', 'echo_persisted')) OR (COALESCE(i.outcome, '') != 'error_replied' AND (COALESCE(i.decision, '') = 'replied' OR (COALESCE(i.decision, '') = '' AND (COALESCE(i.outcome, '') = 'replied' OR COALESCE(i.outcome, '') LIKE 'replied_%'))))))`
	inboundEventErrorCondition   = `(i.status = 'done' AND NOT ` + inboundEventRepliedCondition + ` AND (COALESCE(i.decision, '') = 'error' OR COALESCE(i.outcome, '') IN ('error_send_unconfirmed', 'processing_error', 'dropped_outbound_delivery', 'dropped_outbound_unconfirmed', 'dropped_send_rejected', 'dropped_retries_exhausted') OR (COALESCE(i.outcome, '') = 'error_replied' AND COALESCE(i.delivery_stage, '') NOT IN ('acknowledged', 'echo_persisted')) OR (COALESCE(i.decision, '') = '' AND (NULLIF(TRIM(i.processing_error), '') IS NOT NULL OR NULLIF(TRIM(i.last_error), '') IS NOT NULL))))`
	inboundEventNoticeCondition  = `(i.status = 'done' AND COALESCE(i.decision, '') = 'notice')`
	// 主回复发完、触发的后台任务还在跑的消息也算处理中：机器人这边还没忙完。
	inboundEventProcessingCondition = `(i.status = 'processing' OR (i.status = 'done' AND COALESCE(i.decision, '') = 'processing') OR EXISTS (SELECT 1 FROM inbound_event_subtasks st WHERE st.event_id = i.id AND st.finished_at IS NULL))`
	inboundEventPendingCondition    = `((i.status != 'done' AND i.status != 'processing') OR (i.status = 'done' AND COALESCE(i.decision, '') = 'pending'))`
	inboundEventNotRepliedCondition = `(i.status = 'done' AND COALESCE(i.decision, '') NOT IN ('pending', 'processing') AND NOT ` + inboundEventRepliedCondition + ` AND NOT ` + inboundEventErrorCondition + ` AND NOT ` + inboundEventNoticeCondition + `)`
)

// ParseInboundEventResultFilter accepts only the stable result categories
// exposed by the event API.
func ParseInboundEventResultFilter(raw string) (InboundEventResultFilter, bool) {
	filter := InboundEventResultFilter(strings.TrimSpace(raw))
	if filter == "" {
		filter = InboundEventResultAll
	}
	switch filter {
	case InboundEventResultAll, InboundEventResultReplied, InboundEventResultNotReplied, InboundEventResultProcessing, InboundEventResultPending, InboundEventResultError, InboundEventResultNotice:
		return filter, true
	default:
		return "", false
	}
}

func inboundEventResultCondition(filter InboundEventResultFilter) (string, bool) {
	switch filter {
	case InboundEventResultAll:
		return "1 = 1", true
	case InboundEventResultReplied:
		return inboundEventRepliedCondition, true
	case InboundEventResultNotReplied:
		return inboundEventNotRepliedCondition, true
	case InboundEventResultProcessing:
		return inboundEventProcessingCondition, true
	case InboundEventResultPending:
		return inboundEventPendingCondition, true
	case InboundEventResultError:
		return inboundEventErrorCondition, true
	case InboundEventResultNotice:
		return inboundEventNoticeCondition, true
	default:
		return "", false
	}
}

// ListInboundEventDetails returns one page of durable inbound decisions and
// aggregate counts for the entire selected time range.
// InboundEventQuery 是事件列表的查询条件。
//
// 原先是 since/limit/offset 加一个变参 result，再想按群、按用户筛就只能继续往
// 位置参数上堆，调用方读起来全是没有名字的值。条件写成结构体之后，加一维筛选
// 不动签名，也不动只关心其中两三项的调用方。
type InboundEventQuery struct {
	Lightweight bool
	SummaryOnly bool
	Since       time.Time
	Until       time.Time
	Limit       int
	Offset      int
	Result      InboundEventResultFilter
	// GroupID 只看这一个群，留空表示不限。
	GroupID string
	// UserID 只看和这个人的私聊，留空表示不限。私聊没有群号，光靠 GroupID
	// 筛不出来，控制台的会话筛选器因此一直漏掉私聊。
	UserID string
	// Search 按关键词过滤，留空表示不限。匹配消息正文、回复内容、发送者昵称和
	// 消息号——事件多起来之后，翻页找一条消息是不现实的。
	Search string
	// ProfileID 只看这一台机器人，留空表示不限。多机器人部署里，控制台的
	// 「当前机器人」切换靠它生效。
	ProfileID string
}

func (s *SQLiteStore) ListInboundEventDetails(ctx context.Context, query InboundEventQuery) (InboundEventDetailPage, error) {
	defer s.observeStorage(ctx, "ListInboundEventDetails", "read")()
	page := InboundEventDetailPage{Events: []InboundEventDetail{}}
	if s == nil || s.db == nil {
		return page, nil
	}
	limit := query.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	offset := query.Offset
	if offset < 0 {
		offset = 0
	}
	resultFilter := query.Result
	if strings.TrimSpace(string(resultFilter)) == "" {
		resultFilter = InboundEventResultAll
	}
	resultCondition, ok := inboundEventResultCondition(resultFilter)
	if !ok {
		return InboundEventDetailPage{}, fmt.Errorf("unsupported inbound event result filter %q", resultFilter)
	}
	sinceUnix := int64(0)
	if !query.Since.IsZero() {
		sinceUnix = query.Since.Unix()
	}
	// 群筛选要同时作用在两个计数和列表上，否则顶部统计说的是全部事件、
	// 下面列的却是一个群，两个数字对不上。
	groupCondition := ""
	scopeArgs := []any{sinceUnix}
	if !query.Until.IsZero() {
		groupCondition += " AND i.event_time < ?"
		scopeArgs = append(scopeArgs, query.Until.Unix())
	}
	if groupID := strings.TrimSpace(query.GroupID); groupID != "" {
		groupCondition = " AND i.group_id = ?"
		scopeArgs = append(scopeArgs, groupID)
	} else if userID := strings.TrimSpace(query.UserID); userID != "" {
		// 私聊：按对方账号筛，并且必须排掉群消息——同一个人在群里发的消息
		// 不属于这段私聊会话。
		groupCondition = " AND i.user_id = ? AND COALESCE(TRIM(i.group_id), '') = ''"
		scopeArgs = append(scopeArgs, userID)
	}
	// 机器人筛选和群筛选一样要同时作用在计数和列表上，否则顶部统计与下面的
	// 列表说的不是同一批事件。
	if profileID := strings.TrimSpace(query.ProfileID); profileID != "" {
		groupCondition += " AND i.profile_id = ?"
		scopeArgs = append(scopeArgs, profileID)
	}
	// 搜索同样要作用在计数和列表两处。inbound_events.payload 是实际处理过的
	// 快照，message_events.payload 是编辑后的当前版本；两份都搜，既能按新正文
	// 找到事件，也保留审计旧版本的入口。回复内容单独存在 reply_text 列。
	// LIKE 里的 % 和 _ 是通配符，用户搜这两个字符时得转义，否则「100%」会变成
	// 匹配任意内容。
	if search := strings.TrimSpace(query.Search); search != "" {
		pattern := "%" + escapeSQLiteLike(search) + "%"
		groupCondition += ` AND (
  i.payload LIKE ? ESCAPE '\'
  OR EXISTS (
    SELECT 1 FROM message_events AS current_message
    WHERE current_message.id = i.id AND current_message.payload LIKE ? ESCAPE '\'
  )
  OR COALESCE(i.reply_text, '') LIKE ? ESCAPE '\'
  OR COALESCE(i.message_id, '') LIKE ? ESCAPE '\'
)`
		scopeArgs = append(scopeArgs, pattern, pattern, pattern, pattern)
	}

	if !query.Lightweight {
		if err := s.eventReader().QueryRowContext(ctx, `
SELECT
  COUNT(*),
	COALESCE(SUM(CASE WHEN `+inboundEventRepliedCondition+` THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN `+inboundEventNotRepliedCondition+` THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN `+inboundEventProcessingCondition+` THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN `+inboundEventPendingCondition+` THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN `+inboundEventErrorCondition+` THEN 1 ELSE 0 END), 0),
	COALESCE(SUM(CASE WHEN `+inboundEventNoticeCondition+` THEN 1 ELSE 0 END), 0)
FROM inbound_events AS i
WHERE i.event_time >= ?`+groupCondition+`
`, scopeArgs...).Scan(&page.Total, &page.Replied, &page.NotReplied, &page.Processing, &page.Pending, &page.Errors, &page.Notices); err != nil {
			return InboundEventDetailPage{}, fmt.Errorf("count inbound event details: %w", err)
		}
		page.FilteredTotal = page.Total
		if resultFilter != InboundEventResultAll {
			if err := s.eventReader().QueryRowContext(ctx, `
SELECT COUNT(*)
FROM inbound_events AS i
WHERE i.event_time >= ?`+groupCondition+` AND (`+resultCondition+`)
`, scopeArgs...).Scan(&page.FilteredTotal); err != nil {
				return InboundEventDetailPage{}, fmt.Errorf("count filtered inbound event details: %w", err)
			}
		}

	}
	if query.SummaryOnly {
		_, usage, err := s.inboundEventTokenUsageScoped(ctx, query, nil)
		if err != nil {
			return page, err
		}
		applyEventUsageSummary(&page, usage)
		return page, nil
	}
	fetchLimit := limit
	if query.Lightweight {
		fetchLimit++
	}

	// 画像名用标量子查询取，不用 LEFT JOIN。
	//
	// user_profiles 的主键是 (bot_profile_id, user_id)：同一个人每台机器人各存一份。
	// 原先这里 LEFT JOIN 只按 user_id 匹配，两台机器人都见过的人，他的每条事件都会被
	// 乘上画像行数——列表里同一条事件出现两遍，一次挂 A 认识的名字一次挂 B 的。
	// 而上面两个计数根本不 join，于是界面显示成「已显示 36 / 22」，显示数比总数还大。
	//
	// 补全 join 键也能修，但那还是把「不会重复」寄托在键的假设上——这个 bug 正是
	// 那个假设漂移造成的。标量子查询在结构上就只能返回一个值，加列、改键都不会再翻倍。
	// IN (自己那台, '') 加上 ORDER BY 优先自己那台：多机器人之前写的画像 bot_profile_id
	// 是空串，还能继续兜住，不会因为这次修改丢掉老数据的昵称。
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT
  i.id, i.event_time, i.kind, COALESCE(i.profile_id, ''), COALESCE(i.group_id, ''), COALESCE(i.user_id, ''),
  COALESCE(NULLIF(TRIM(m.sender_name), ''), NULLIF(TRIM((
    SELECT u.display_name FROM user_profiles AS u
    WHERE u.user_id = i.user_id AND u.bot_profile_id IN (COALESCE(i.profile_id, ''), '')
    ORDER BY (u.bot_profile_id = COALESCE(i.profile_id, '')) DESC
    LIMIT 1
  )), ''), ''),
  COALESCE(i.message_id, ''), COALESCE(m.text, ''), COALESCE(m.payload, ''),
  i.status, COALESCE(i.outcome, ''), COALESCE(i.decision, ''), COALESCE(i.decision_reason, ''),
  COALESCE(i.reply_text, ''), COALESCE(NULLIF(TRIM(i.processing_error), ''), i.last_error, ''),
  COALESCE(i.duration_ms, 0), COALESCE(i.delivery_stage, ''), COALESCE(i.outbound_message_id, ''),
  COALESCE(i.reply_generated_at, 0), COALESCE(i.send_attempted_at, 0), COALESCE(i.send_acked_at, 0),
  COALESCE(i.self_echo_at, 0), COALESCE(i.delivery_error, ''),
  COALESCE(i.created_at, 0), COALESCE(i.completed_at, 0), COALESCE(i.delivery_json, '')
FROM inbound_events AS i
LEFT JOIN message_events AS m ON m.id = i.id
WHERE i.event_time >= ?`+groupCondition+` AND (`+resultCondition+`)
ORDER BY i.event_time DESC, i.created_at DESC, i.id DESC
LIMIT ? OFFSET ?
`, append(append([]any(nil), scopeArgs...), fetchLimit, offset)...)
	if err != nil {
		return InboundEventDetailPage{}, fmt.Errorf("list inbound event details: %w", err)
	}
	defer func() { _ = rows.Close() }()

	mentionIDs := make(map[string]struct{})
	var pending []pendingMentionText
	for rows.Next() {
		var item InboundEventDetail
		var payload string
		var eventTime, replyGeneratedAt, sendAttemptedAt, sendAckedAt, selfEchoAt, createdAt, completedAt int64
		var deliveryJSON string
		if err := rows.Scan(
			&item.ID, &eventTime, &item.Kind, &item.ProfileID, &item.GroupID, &item.UserID,
			&item.SenderName, &item.MessageID, &item.Text, &payload, &item.Status,
			&item.Outcome, &item.Decision, &item.Reason, &item.Reply, &item.Error,
			&item.DurationMS, &item.DeliveryStage, &item.OutboundMessageID,
			&replyGeneratedAt, &sendAttemptedAt, &sendAckedAt, &selfEchoAt, &item.DeliveryError,
			&createdAt, &completedAt, &deliveryJSON,
		); err != nil {
			return InboundEventDetailPage{}, fmt.Errorf("scan inbound event detail: %w", err)
		}
		item.ProfileID = strings.TrimSpace(item.ProfileID)
		if strings.TrimSpace(deliveryJSON) != "" {
			// 旧记录没有这一列，解析失败也不该让整页事件查不出来。
			if err := json.Unmarshal([]byte(deliveryJSON), &item.Delivery); err != nil {
				item.Delivery = assistant.OutboundDelivery{}
			}
			// 来源是服务器上的本地路径或上游 URL，列表里不下发；控制台按序号走
			// InboundEventOutboundMedia 取图。
			for index := range item.Delivery.Media {
				item.Delivery.Media[index].Source = ""
			}
		}
		item.At = time.Unix(eventTime, 0)
		item.Status = strings.TrimSpace(item.Status)
		item.Outcome = strings.TrimSpace(item.Outcome)
		item.Decision = strings.TrimSpace(item.Decision)
		item.Reason = strings.TrimSpace(item.Reason)
		item.Error = strings.TrimSpace(item.Error)
		item.DeliveryStage = strings.TrimSpace(item.DeliveryStage)
		item.OutboundMessageID = strings.TrimSpace(item.OutboundMessageID)
		item.DeliveryError = strings.TrimSpace(item.DeliveryError)
		item.ReplyGeneratedAt = unixNanoTimePointer(replyGeneratedAt)
		item.SendAttemptedAt = unixNanoTimePointer(sendAttemptedAt)
		item.SendAckedAt = unixNanoTimePointer(sendAckedAt)
		item.SelfEchoAt = unixNanoTimePointer(selfEchoAt)
		if source, ok := decodeInboundEventMessage(payload, item.Text); ok {
			item.Platform = strings.TrimSpace(source.Platform)
			if srcProfile := strings.TrimSpace(source.ProfileID); srcProfile != "" {
				item.ProfileID = srcProfile
			}
			item.SubType = strings.TrimSpace(source.SubType)
			item.OperatorID = strings.TrimSpace(source.OperatorID)
			item.OperatorName = strings.TrimSpace(source.OperatorName)
			item.OperatorRole = strings.TrimSpace(source.OperatorRole)
			item.ExternalUserID = strings.TrimSpace(source.ExternalUserID)
			item.ExternalGroupID = strings.TrimSpace(source.ExternalGroupID)
			// SQL 那边只找过 message_events.sender_name 和画像里的显示名，两处都空
			// 时列表上就只剩一串账号。payload 里存着这条消息发出去那一刻的群名片，
			// 而且已经解析出来了，白放着不用。
			if item.SenderName == "" {
				item.SenderName = strings.TrimSpace(source.SenderName)
			}
			item.SenderRole = strings.TrimSpace(source.SenderRole)
			item.SenderLevel = source.SenderLevel
			item.SenderLevelLabel = strings.TrimSpace(source.SenderLevelLabel)
			if source.OriginalTime > 0 {
				originalAt := time.Unix(source.OriginalTime, 0).UTC()
				item.OriginalTime = &originalAt
			}
			item.Edited = source.Edited
			if source.EditTime > 0 {
				editAt := time.Unix(source.EditTime, 0).UTC()
				item.EditTime = &editAt
			}
			segments := inboundEventDisplaySegments(source, item.Text)
			item.Images = inboundEventImages(segments)
			// 正文留到补齐 @ 昵称之后再渲染：昵称要查库，攒成一批比逐行查快得多。
			collectMentionIDs(segments, mentionIDs)
			collectQuotedMentionIDs(source.Quoted, mentionIDs)
			pending = append(pending, pendingMentionText{index: len(page.Events), segments: segments, quoted: source.Quoted})
		}
		if item.DurationMS <= 0 && completedAt > createdAt && createdAt > 0 {
			item.DurationMS = (completedAt - createdAt) / int64(time.Millisecond)
		}
		page.Events = append(page.Events, item)
	}
	if err := rows.Err(); err != nil {
		return InboundEventDetailPage{}, fmt.Errorf("iterate inbound event details: %w", err)
	}
	_ = rows.Close()
	if query.Lightweight && len(page.Events) > limit {
		page.HasMore = true
		page.Events = page.Events[:limit]
		kept := pending[:0]
		for _, item := range pending {
			if item.index < limit {
				kept = append(kept, item)
			}
		}
		pending = kept
	}
	mentionNames, err := s.resolveMentionNames(ctx, mentionIDs)
	if err != nil {
		return InboundEventDetailPage{}, err
	}
	for _, item := range pending {
		applyMentionNames(item.segments, mentionNames)
		if item.quoted != nil {
			applyMentionNames(item.quoted.Segments, mentionNames)
		}
		// 昵称已经写回 segment，所以这里不再传解析器；引用块则要靠 quoted 才说得
		// 出回的是谁的哪句话，否则控制台上只有一串消息 ID。
		displayText, quote := assistant.DisplaySegmentsBody(item.segments, item.quoted, quotedSenderNameResolver(item.quoted, mentionNames))
		page.Events[item.index].Quote = quote
		if displayText != "" || quote != nil || len(page.Events[item.index].Images) > 0 {
			// A CQ-only image message has no textual body. Clearing the raw CQ
			// code lets the WebUI render the structured image instead.
			page.Events[item.index].Text = displayText
		}
	}
	eventIDs := make([]string, 0, len(page.Events))
	for index := range page.Events {
		eventIDs = append(eventIDs, page.Events[index].ID)
	}
	subtasks, err := s.LoadInboundEventSubtasks(ctx, eventIDs)
	if err != nil {
		return InboundEventDetailPage{}, err
	}
	for index := range page.Events {
		page.Events[index].Subtasks = subtasks[page.Events[index].ID]
	}
	if err := s.attachInboundEventRecalls(ctx, page.Events); err != nil {
		return InboundEventDetailPage{}, err
	}
	if !query.Lightweight {
		if err := s.attachInboundEventMemories(ctx, page.Events); err != nil {
			return InboundEventDetailPage{}, err
		}
	}
	var usageByMessage map[string]inboundEventTokenTotals
	var usage inboundEventTokenTotals
	if query.Lightweight {
		usageByMessage, usage, err = s.inboundEventTokenUsageScoped(ctx, query, page.Events)
	} else {
		usageByMessage, usage, err = s.inboundEventTokenUsageScoped(ctx, query, nil)
	}
	if err != nil {
		return InboundEventDetailPage{}, err
	}
	if !query.Lightweight {
		applyEventUsageSummary(&page, usage)
	}
	for index := range page.Events {
		if eventUsage, found := lookupInboundEventUsage(usageByMessage, page.Events[index]); found {
			page.Events[index].LLMCalls = eventUsage.LLMCalls
			page.Events[index].InputTokens = eventUsage.InputTokens
			page.Events[index].OutputTokens = eventUsage.OutputTokens
			page.Events[index].TotalTokens = eventUsage.TotalTokens
			page.Events[index].CachedInputTokens = eventUsage.CachedInputTokens
			page.Events[index].CacheRateInputTokens = eventUsage.CacheRateInputTokens
			page.Events[index].CacheRateCachedInputTokens = eventUsage.CacheRateCachedInputTokens
			page.Events[index].LLMDurationMS = eventUsage.DurationMS
			page.Events[index].OutputTokensPerSecond = eventUsage.tokensPerSecond()
			page.Events[index].AvgTTFTMS = eventUsage.avgTTFTMS()
			page.Events[index].TTFTCalls = eventUsage.TTFTCalls
			page.Events[index].UsageMissingCalls = eventUsage.UsageMissingCalls
			page.Events[index].ReplyModels = eventUsage.replyModels
			page.Events[index].Models = eventUsage.models
			page.Events[index].Purposes = eventUsage.purposes
		}
	}
	toolCalls, err := s.inboundEventToolCalls(ctx, query.Since, page.Events)
	if err != nil {
		return InboundEventDetailPage{}, err
	}
	for index := range page.Events {
		page.Events[index].ToolCalls = lookupInboundEventToolCalls(toolCalls, page.Events[index])
	}
	return page, nil
}

func (s *SQLiteStore) attachInboundEventMemories(ctx context.Context, events []InboundEventDetail) error {
	defer s.observeStorage(ctx, "attachInboundEventMemories", "read")()
	messageIDs := make([]string, 0, len(events))
	seen := map[string]bool{}
	for _, event := range events {
		if id := strings.TrimSpace(event.MessageID); id != "" && !seen[id] {
			seen[id] = true
			messageIDs = append(messageIDs, id)
		}
	}
	if len(messageIDs) == 0 {
		return nil
	}
	args := make([]any, len(messageIDs))
	for index, id := range messageIDs {
		args[index] = id
	}
	rows, err := s.eventReader().QueryContext(ctx, `SELECT action, target, metadata FROM app_logs WHERE action IN ('memory_retrieved', 'memory_temporary') AND target IN (`+placeholders(len(args))+`) ORDER BY created_at ASC`, args...)
	if err != nil {
		return fmt.Errorf("load inbound event memories: %w", err)
	}
	defer func() { _ = rows.Close() }()
	type traceIdentity struct {
		ProfileID string `json:"profile_id"`
		GroupID   string `json:"group_id"`
		UserID    string `json:"user_id"`
		MessageID string `json:"message_id"`
	}
	type retrievedTrace struct {
		traceIdentity
		Memories []InboundEventMemory `json:"memories"`
	}
	type temporaryTrace struct {
		traceIdentity
		Memories []InboundEventTemporaryMemory `json:"memories"`
	}
	byKey := map[string][]InboundEventMemory{}
	temporaryByKey := map[string][]InboundEventTemporaryMemory{}
	for rows.Next() {
		var action, target, raw string
		if err := rows.Scan(&action, &target, &raw); err != nil {
			return err
		}
		switch action {
		case "memory_retrieved":
			var item retrievedTrace
			if json.Unmarshal([]byte(raw), &item) != nil {
				continue
			}
			if item.MessageID == "" {
				item.MessageID = target
			}
			key := eventMemoryTraceKey(item.MessageID, item.ProfileID, item.GroupID, item.UserID)
			byKey[key] = appendUniqueInboundEventMemories(byKey[key], item.Memories...)
		case "memory_temporary":
			var item temporaryTrace
			if json.Unmarshal([]byte(raw), &item) != nil {
				continue
			}
			if item.MessageID == "" {
				item.MessageID = target
			}
			key := eventMemoryTraceKey(item.MessageID, item.ProfileID, item.GroupID, item.UserID)
			temporaryByKey[key] = appendUniqueInboundEventTemporaryMemories(temporaryByKey[key], item.Memories...)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for index := range events {
		event := &events[index]
		key := eventMemoryTraceKey(event.MessageID, event.ProfileID, event.GroupID, event.UserID)
		event.Memories = byKey[key]
		event.TemporaryMemories = temporaryByKey[key]
	}
	return nil
}

func appendUniqueInboundEventTemporaryMemories(existing []InboundEventTemporaryMemory, items ...InboundEventTemporaryMemory) []InboundEventTemporaryMemory {
	seen := make(map[string]bool, len(existing))
	for _, item := range existing {
		seen[item.ID+"\x00"+item.Kind+"\x00"+item.TaskKind] = true
	}
	for _, item := range items {
		key := item.ID + "\x00" + item.Kind + "\x00" + item.TaskKind
		if item.Content == nil || seen[key] {
			continue
		}
		seen[key] = true
		existing = append(existing, item)
	}
	return existing
}

func eventMemoryTraceKey(messageID, profileID, groupID, userID string) string {
	return strings.Join([]string{strings.TrimSpace(messageID), strings.TrimSpace(profileID), strings.TrimSpace(groupID), strings.TrimSpace(userID)}, "\x00")
}

func appendUniqueInboundEventMemories(existing []InboundEventMemory, items ...InboundEventMemory) []InboundEventMemory {
	seen := make(map[string]bool, len(existing))
	for _, item := range existing {
		seen[item.ID+"\x00"+item.Content] = true
	}
	for _, item := range items {
		key := item.ID + "\x00" + item.Content
		if strings.TrimSpace(item.Content) == "" || seen[key] {
			continue
		}
		seen[key] = true
		existing = append(existing, item)
	}
	return existing
}

func unixNanoTimePointer(value int64) *time.Time {
	if value <= 0 {
		return nil
	}
	at := time.Unix(0, value).UTC()
	return &at
}

// InboundEventImageSegment returns one current-message image by its one-based
// display index. It never exposes the containing event or media source path.
// InboundEventOutboundMedia 取出一轮回复里发出去的第 index 张图（从 1 开始），
// 带着落库时记下的来源，供控制台预览机器人发了什么（比如哪个表情包）。
func (s *SQLiteStore) InboundEventOutboundMedia(ctx context.Context, eventID string, index int) (assistant.OutboundMedia, bool, error) {
	defer s.observeStorage(ctx, "InboundEventOutboundMedia", "read")()
	if s == nil || s.db == nil || strings.TrimSpace(eventID) == "" || index <= 0 {
		return assistant.OutboundMedia{}, false, nil
	}
	var deliveryJSON string
	err := s.eventReader().QueryRowContext(ctx, `SELECT COALESCE(delivery_json, '') FROM inbound_events WHERE id = ? LIMIT 1`, strings.TrimSpace(eventID)).Scan(&deliveryJSON)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return assistant.OutboundMedia{}, false, nil
		}
		return assistant.OutboundMedia{}, false, fmt.Errorf("load outbound media: %w", err)
	}
	var delivery assistant.OutboundDelivery
	if strings.TrimSpace(deliveryJSON) == "" || json.Unmarshal([]byte(deliveryJSON), &delivery) != nil || index > len(delivery.Media) {
		return assistant.OutboundMedia{}, false, nil
	}
	return delivery.Media[index-1], true, nil
}

func (s *SQLiteStore) InboundEventImageSegment(ctx context.Context, eventID string, imageIndex int) (assistant.MessageSegment, bool, error) {
	defer s.observeStorage(ctx, "InboundEventImageSegment", "read")()
	if s == nil || s.db == nil || strings.TrimSpace(eventID) == "" || imageIndex <= 0 {
		return assistant.MessageSegment{}, false, nil
	}
	var payload, text string
	err := s.eventReader().QueryRowContext(ctx, `
SELECT COALESCE(m.payload, ''), COALESCE(m.text, '')
FROM inbound_events AS i
JOIN message_events AS m ON m.id = i.id
WHERE i.id = ?
LIMIT 1
`, strings.TrimSpace(eventID)).Scan(&payload, &text)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return assistant.MessageSegment{}, false, nil
		}
		return assistant.MessageSegment{}, false, fmt.Errorf("load inbound event image: %w", err)
	}
	source, ok := decodeInboundEventMessage(payload, text)
	if !ok {
		return assistant.MessageSegment{}, false, nil
	}
	current := 0
	for _, segment := range inboundEventDisplaySegments(source, text) {
		if !inboundEventStillImage(segment) {
			continue
		}
		current++
		if current == imageIndex {
			return segment, true, nil
		}
	}
	return assistant.MessageSegment{}, false, nil
}

func decodeInboundEventMessage(payload, fallbackText string) (assistant.MessageEvent, bool) {
	var event assistant.MessageEvent
	if strings.TrimSpace(payload) != "" && json.Unmarshal([]byte(payload), &event) == nil {
		return event, true
	}
	fallbackText = strings.TrimSpace(fallbackText)
	if fallbackText == "" {
		return assistant.MessageEvent{}, false
	}
	return assistant.MessageEvent{RawMessage: fallbackText}, true
}

func inboundEventDisplaySegments(event assistant.MessageEvent, fallbackText string) []assistant.MessageSegment {
	var segments []assistant.MessageSegment
	if len(event.Segments) > 0 {
		segments = event.Segments
	} else {
		raw := strings.TrimSpace(event.RawMessage)
		if raw == "" {
			raw = strings.TrimSpace(fallbackText)
		}
		if raw != "" {
			segments = assistant.CQToSegments(raw)
		}
	}
	// 历史入库的 QQ 官方群 @ 消息当初被剥掉了指向自己的 at 段，只留了 ToMe=true；
	// 排掉纯引用机器人发言的情况后补回该段，让旧记录在事件明细页也能看到 @自己。
	selfID := strings.TrimSpace(event.SelfID)
	quotedSelf := event.Quoted != nil && strings.TrimSpace(event.Quoted.UserID) != "" && strings.TrimSpace(event.Quoted.UserID) == selfID
	if assistant.NormalizePlatformID(event.Platform) == assistant.PlatformQQOfficial &&
		event.Kind == assistant.EventKindGroup && event.ToMe && !event.SenderIsBot &&
		selfID != "" && !quotedSelf && !inboundSegmentsHaveAt(segments, selfID) {
		insertAt := 0
		if len(segments) > 0 && segments[0].Type == "reply" {
			insertAt = 1
		}
		withSelf := make([]assistant.MessageSegment, 0, len(segments)+1)
		withSelf = append(withSelf, segments[:insertAt]...)
		withSelf = append(withSelf, assistant.MessageSegment{Type: "at", Data: map[string]string{"qq": selfID}})
		withSelf = append(withSelf, segments[insertAt:]...)
		return withSelf
	}
	return segments
}

func inboundSegmentsHaveAt(segments []assistant.MessageSegment, target string) bool {
	for _, seg := range segments {
		if seg.Type == "at" && strings.TrimSpace(seg.Data["qq"]) == target {
			return true
		}
	}
	return false
}

// pendingMentionText 记住一条事件的 segment，等昵称查回来后再渲染正文。quoted 是
// 这条消息引用的原消息，渲染引用标记时要用它写清回的是谁的哪句话。
type pendingMentionText struct {
	index    int
	segments []assistant.MessageSegment
	quoted   *assistant.QuotedMessage
}

// collectMentionIDs 收出 at 段里还没有昵称的账号。已经带昵称的（部分 OneBot 实现
// 会附上）不必再查库。
func collectMentionIDs(segments []assistant.MessageSegment, into map[string]struct{}) {
	for _, segment := range segments {
		if segment.Type != "at" {
			continue
		}
		qq := strings.TrimSpace(segment.Data["qq"])
		if qq == "" || qq == "all" || assistant.AtMentionName(segment) != "" {
			continue
		}
		into[qq] = struct{}{}
	}
}

// collectQuotedMentionIDs 把被引用消息里的 at 和它的发送者一起收进待查名单：引用
// 标记要写出「回复 某人」，被引用的正文里也可能提到别人。
func collectQuotedMentionIDs(quoted *assistant.QuotedMessage, into map[string]struct{}) {
	if quoted == nil {
		return
	}
	collectMentionIDs(quoted.Segments, into)
	if strings.TrimSpace(quoted.SenderName) != "" {
		return
	}
	if userID := strings.TrimSpace(quoted.UserID); userID != "" {
		into[userID] = struct{}{}
	}
}

// quotedSenderNameResolver 只为被引用消息的发送者供一个昵称。段里的 at 昵称已经由
// applyMentionNames 写回去了，这里不必再兜一遍。
func quotedSenderNameResolver(quoted *assistant.QuotedMessage, names map[string]string) assistant.AtMentionNameResolver {
	if quoted == nil || len(names) == 0 {
		return nil
	}
	return func(userID string) string { return strings.TrimSpace(names[strings.TrimSpace(userID)]) }
}

// applyMentionNames 把查到的昵称写回 at 段，PlainText 随后就能渲染成「@昵称（账号）」。
func applyMentionNames(segments []assistant.MessageSegment, names map[string]string) {
	for _, segment := range segments {
		if segment.Type != "at" || segment.Data == nil {
			continue
		}
		qq := strings.TrimSpace(segment.Data["qq"])
		if qq == "" || qq == "all" || assistant.AtMentionName(segment) != "" {
			continue
		}
		if name := strings.TrimSpace(names[qq]); name != "" {
			segment.Data["name"] = name
		}
	}
}

// resolveMentionNames 批量解析被提及者的昵称。优先用最近一次发言时的群名片——那是
// 群里其他人当时看到的称呼；没有发过言就退回全局资料里的显示名。
func (s *SQLiteStore) resolveMentionNames(ctx context.Context, ids map[string]struct{}) (map[string]string, error) {
	defer s.observeStorage(ctx, "resolveMentionNames", "read")()
	if len(ids) == 0 {
		return nil, nil
	}
	list := make([]any, 0, len(ids))
	for id := range ids {
		list = append(list, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(list)), ",")
	names := make(map[string]string, len(list))

	profiles, err := s.eventReader().QueryContext(ctx, `
SELECT user_id, COALESCE(TRIM(display_name), '')
FROM user_profiles
WHERE user_id IN (`+placeholders+`) AND TRIM(COALESCE(display_name, '')) <> ''
`, list...)
	if err != nil {
		return nil, fmt.Errorf("resolve mention display names: %w", err)
	}
	if err := scanMentionNames(profiles, names); err != nil {
		return nil, err
	}

	// 每个号只取最近一条带群名片的消息。原来按 user_id 分组取 MAX(event_time)，
	// 要把这些人的全部历史逐行回表读一遍，活跃的人一个就是几万行，事件列表一页
	// 最长要 1.7 秒；现在每个号沿 (user_id, event_time DESC) 索引从新往旧找，
	// 通常第一行就是。
	values := strings.TrimSuffix(strings.Repeat("(?),", len(list)), ",")
	cards, err := s.eventReader().QueryContext(ctx, `
WITH ids(user_id) AS (VALUES `+values+`)
SELECT ids.user_id, COALESCE((
  SELECT m.sender_name FROM message_events AS m
  WHERE m.user_id = ids.user_id AND TRIM(COALESCE(m.sender_name, '')) <> ''
  ORDER BY m.event_time DESC
  LIMIT 1
), '')
FROM ids
`, list...)
	if err != nil {
		return nil, fmt.Errorf("resolve mention sender names: %w", err)
	}
	if err := scanMentionNames(cards, names); err != nil {
		return nil, err
	}
	return names, nil
}

func scanMentionNames(rows *sql.Rows, into map[string]string) error {
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var userID, name string
		if err := rows.Scan(&userID, &name); err != nil {
			return fmt.Errorf("scan mention name: %w", err)
		}
		if userID = strings.TrimSpace(userID); userID == "" {
			continue
		}
		if name = strings.TrimSpace(name); name != "" {
			into[userID] = name
		}
	}
	return rows.Err()
}

func inboundEventImages(segments []assistant.MessageSegment) []InboundEventImage {
	images := make([]InboundEventImage, 0)
	for _, segment := range segments {
		if !inboundEventStillImage(segment) {
			continue
		}
		summary := strings.TrimSpace(segment.Data["summary"])
		if summary == "" {
			summary = strings.TrimSpace(segment.Data["name"])
		}
		images = append(images, InboundEventImage{
			Index:       len(images) + 1,
			Summary:     summary,
			Unavailable: strings.EqualFold(strings.TrimSpace(segment.Data["image_unavailable"]), "true"),
		})
	}
	return images
}

func inboundEventStillImage(segment assistant.MessageSegment) bool {
	return segment.Type == "image" && !strings.EqualFold(strings.TrimSpace(segment.Data["source_type"]), "video_frame")
}

// InboundEventModelUsage 是某个模型在一条消息里被调用的次数。
type InboundEventModelUsage struct {
	Model    string `json:"model"`
	Provider string `json:"provider,omitempty"`
	Calls    int64  `json:"calls"`
}

type InboundEventPurposeUsage struct {
	Purpose           string `json:"purpose"`
	Calls             int64  `json:"calls"`
	InputTokens       int64  `json:"input_tokens"`
	CachedInputTokens int64  `json:"cached_input_tokens"`
	// TotalTokens 让记录页写明 token 花在哪：没回复的消息也会因为后台识图之类的调用记账。
	TotalTokens int64 `json:"total_tokens"`
}

// cacheRateExcludedPurposes 不计入缓存命中率的用途：发送前审核和回复触发判断。它们
// 每次只带当前消息和一段规则，请求短、前缀几乎不复用，调用次数却和主回复一个量级，
// 混在一起会把主回复、记忆这些长请求的命中率拉低一截。前端 llm-usage.ts 的
// cacheExcludedPurposes 是同一份名单，用途名见 assistant 包的 Purpose* 常量。
var cacheRateExcludedPurposes = map[string]bool{
	// 回复判断
	"proactive_reply_router": true,
	"reply_intent_router":    true,
	"reply_rule_router":      true,
	"reply_fatigue_gate":     true,
	"marked_bot_private":     true,
	"marked_bot_mention":     true,
	// 发送前审核与联网细节复核
	"reply_send_audit":        true,
	"reply_account_safety":    true,
	"proactive_reply_quality": true,
	"research_detail_review":  true,
}

type inboundEventTokenTotals struct {
	LLMCalls          int64
	InputTokens       int64
	OutputTokens      int64
	TotalTokens       int64
	CachedInputTokens int64
	// 计入缓存命中率的那部分输入和命中，见 cacheRateExcludedPurposes。
	CacheRateInputTokens       int64
	CacheRateCachedInputTokens int64
	DurationMS                 int64
	// TTFTSumMS/TTFTCalls 只累计有 ttft_ms 的调用。没开流式、或者底层退化成非
	// 流式的调用不带这个键，不能拿它们当 0 参与平均——那会把均值稀释成假的。
	TTFTSumMS         int64
	TTFTCalls         int64
	UsageMissingCalls int64
	// replyModels、models 和 purposes 只在按消息汇总时有用，范围合计不填。
	replyModels []string
	purposes    []InboundEventPurposeUsage
	models      []InboundEventModelUsage
}

// addModel 按首次出现的顺序记下模型；老日志没有 model 字段时跳过。
func (t *inboundEventTokenTotals) addModel(model, provider, purpose string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return
	}
	if purpose == "reply" && !slices.Contains(t.replyModels, model) {
		t.replyModels = append(t.replyModels, model)
	}
	for index := range t.models {
		if t.models[index].Model == model {
			t.models[index].Calls++
			return
		}
	}
	t.models = append(t.models, InboundEventModelUsage{Model: model, Provider: strings.TrimSpace(provider), Calls: 1})
}

func (t *inboundEventTokenTotals) addPurpose(purpose string, call inboundEventTokenTotals) {
	if purpose == "" {
		purpose = "unlabeled"
	}
	for index := range t.purposes {
		if t.purposes[index].Purpose == purpose {
			t.purposes[index].Calls++
			t.purposes[index].InputTokens += call.InputTokens
			t.purposes[index].CachedInputTokens += call.CachedInputTokens
			t.purposes[index].TotalTokens += call.TotalTokens
			return
		}
	}
	t.purposes = append(t.purposes, InboundEventPurposeUsage{Purpose: purpose, Calls: 1, InputTokens: call.InputTokens, CachedInputTokens: call.CachedInputTokens, TotalTokens: call.TotalTokens})
}

// avgTTFTMS 是有样本的那些调用的均值。没有样本时返回 0。
func (t inboundEventTokenTotals) avgTTFTMS() float64 {
	if t.TTFTCalls <= 0 {
		return 0
	}
	return math.Round(float64(t.TTFTSumMS)/float64(t.TTFTCalls)*10) / 10
}

// tokensPerSecond 先把 token 和耗时分别加总再算，不平均每次调用的速率。
func (t inboundEventTokenTotals) tokensPerSecond() float64 {
	return assistant.TokensPerSecond(t.OutputTokens, time.Duration(t.DurationMS)*time.Millisecond)
}

// groupID 非空时只统计这个群的用量：顶部的 token 统计必须和下面列出的事件同范围，
// 否则筛了一个群、token 数还是全站的，那个数就没法用来判断这个群贵不贵。
// 用量日志的 metadata 里带 group_id，直接按它过滤，不用回表连 inbound_events。
func (s *SQLiteStore) inboundEventTokenUsage(ctx context.Context, since time.Time, groupID string) (map[string]inboundEventTokenTotals, inboundEventTokenTotals, error) {
	return s.inboundEventTokenUsageScoped(ctx, InboundEventQuery{Since: since, GroupID: groupID}, nil)
}

func (s *SQLiteStore) inboundEventTokenUsageScoped(ctx context.Context, query InboundEventQuery, events []InboundEventDetail) (map[string]inboundEventTokenTotals, inboundEventTokenTotals, error) {
	defer s.observeStorage(ctx, "inboundEventTokenUsageForPage", "read")()
	groupID := strings.TrimSpace(query.GroupID)
	userID := strings.TrimSpace(query.UserID)
	profileID := strings.TrimSpace(query.ProfileID)
	sinceText := time.Unix(0, 0).UTC().Format(time.RFC3339Nano)
	if !query.Since.IsZero() {
		sinceText = query.Since.UTC().Format(time.RFC3339Nano)
	}
	args := []any{sinceText}
	targetCondition := ""
	if !query.Until.IsZero() && events == nil {
		targetCondition += " AND created_at < ?"
		args = append(args, query.Until.UTC().Format(time.RFC3339Nano))
	}
	if events != nil {
		if len(events) == 0 {
			return map[string]inboundEventTokenTotals{}, inboundEventTokenTotals{}, nil
		}
		ids := make([]string, 0, len(events))
		for _, event := range events {
			ids = append(ids, event.MessageID)
			args = append(args, event.MessageID)
		}
		targetCondition += " AND target IN (" + placeholders(len(ids)) + ")"
	}
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT target, metadata
FROM app_logs
WHERE created_at >= ? AND action = 'llm_usage'
`+targetCondition+`
ORDER BY created_at`, args...)
	if err != nil {
		return nil, inboundEventTokenTotals{}, fmt.Errorf("query event token usage: %w", err)
	}
	defer func() { _ = rows.Close() }()

	byMessage := map[string]inboundEventTokenTotals{}
	var total inboundEventTokenTotals
	var legacyProfileTargets map[string]bool
	loadLegacyProfileTargets := func() (map[string]bool, error) {
		if legacyProfileTargets != nil {
			return legacyProfileTargets, nil
		}
		legacyProfileTargets = map[string]bool{}
		sinceUnix := int64(0)
		if !query.Since.IsZero() {
			sinceUnix = query.Since.Unix()
		}
		qArgs := []any{sinceUnix, profileID}
		cond := ""
		if !query.Until.IsZero() {
			cond += " AND event_time < ?"
			qArgs = append(qArgs, query.Until.Unix())
		}
		if groupID != "" {
			cond += " AND group_id = ?"
			qArgs = append(qArgs, groupID)
		} else if userID != "" {
			cond += " AND COALESCE(TRIM(group_id), '') = '' AND user_id = ?"
			qArgs = append(qArgs, userID)
		}
		mRows, qErr := s.eventReader().QueryContext(ctx, `
SELECT DISTINCT message_id FROM inbound_events
WHERE event_time >= ? AND COALESCE(profile_id, '') = ? AND COALESCE(TRIM(message_id), '') != ''`+cond, qArgs...)
		if qErr != nil {
			return nil, qErr
		}
		defer func() { _ = mRows.Close() }()
		for mRows.Next() {
			var mid string
			if err := mRows.Scan(&mid); err == nil {
				legacyProfileTargets[strings.TrimSpace(mid)] = true
			}
		}
		return legacyProfileTargets, mRows.Err()
	}

	for rows.Next() {
		var target, metadata sql.NullString
		if err := rows.Scan(&target, &metadata); err != nil {
			return nil, inboundEventTokenTotals{}, fmt.Errorf("scan event token usage: %w", err)
		}
		meta := map[string]any{}
		if metadata.Valid && strings.TrimSpace(metadata.String) != "" {
			_ = json.Unmarshal([]byte(metadata.String), &meta)
		}
		messageID := strings.TrimSpace(target.String)
		if messageID == "" {
			messageID = metadataStringField(meta, "message_id")
		}
		metaGroup := metadataGroupID(meta)
		metaUser := metadataStringField(meta, "user_id")
		metaProfile := metadataStringField(meta, "profile_id")
		if groupID != "" && metaGroup != "" && metaGroup != groupID {
			continue
		}
		if groupID != "" && metaGroup == "" && events == nil {
			continue
		}
		if groupID == "" && userID != "" && (metaGroup != "" || (metaUser != "" && metaUser != userID) || (metaUser == "" && events == nil)) {
			continue
		}
		if profileID != "" {
			if metaProfile != "" {
				if metaProfile != profileID {
					continue
				}
			} else if events == nil {
				if messageID == "" {
					continue
				}
				allowed, lErr := loadLegacyProfileTargets()
				if lErr != nil {
					return nil, inboundEventTokenTotals{}, fmt.Errorf("query legacy profile event targets: %w", lErr)
				}
				if !allowed[messageID] {
					continue
				}
			}
		}
		inputTokens := int64FromAny(meta["input_tokens"])
		outputTokens := int64FromAny(meta["output_tokens"])
		totalTokens := int64FromAny(meta["total_tokens"])
		if totalTokens <= 0 && (inputTokens > 0 || outputTokens > 0) {
			totalTokens = inputTokens + outputTokens
		}
		current := inboundEventTokenTotals{
			LLMCalls:          1,
			InputTokens:       inputTokens,
			OutputTokens:      outputTokens,
			TotalTokens:       totalTokens,
			CachedInputTokens: int64FromAny(meta["cached_input_tokens"]),
			// 老日志没有这个字段，取出来是 0，聚合后速率自然为 0 而不是错的数。
			DurationMS: int64FromAny(meta["duration_ms"]),
		}
		if purpose, _ := meta["purpose"].(string); !cacheRateExcludedPurposes[strings.TrimSpace(purpose)] {
			current.CacheRateInputTokens = current.InputTokens
			current.CacheRateCachedInputTokens = current.CachedInputTokens
		}
		if missing, _ := meta["usage_missing"].(bool); missing {
			current.UsageMissingCalls = 1
		}
		if ttft := int64FromAny(meta["ttft_ms"]); ttft > 0 {
			current.TTFTSumMS = ttft
			current.TTFTCalls = 1
		}
		total.add(current)
		if messageID != "" {
			key := inboundEventLogScopeKey(metaProfile, metaGroup, metaUser, messageID)
			item := byMessage[key]
			item.add(current)
			model, _ := meta["model"].(string)
			provider, _ := meta["provider"].(string)
			purpose, _ := meta["purpose"].(string)
			item.addModel(model, provider, strings.TrimSpace(purpose))
			item.addPurpose(strings.TrimSpace(purpose), current)
			byMessage[key] = item
		}
	}
	if err := rows.Err(); err != nil {
		return nil, inboundEventTokenTotals{}, fmt.Errorf("iterate event token usage: %w", err)
	}
	return byMessage, total, nil
}

// inboundEventToolCalls 按消息号汇总 Agent 执行过的工具次数。数的是每轮 Agent 结束时那条
// agent_run 日志：它的 target 是消息号，走得上 (action, target) 索引。
// 老日志没有 tools_executed，退回 tool_call——那是占预算的次数，少算 tools_load 和自省，但有总比没有强。
func (s *SQLiteStore) inboundEventToolCalls(ctx context.Context, since time.Time, events []InboundEventDetail) (map[string]int64, error) {
	defer s.observeStorage(ctx, "inboundEventToolCalls", "read")()
	byMessage := map[string]int64{}
	sinceText := time.Unix(0, 0).UTC().Format(time.RFC3339Nano)
	if !since.IsZero() {
		sinceText = since.UTC().Format(time.RFC3339Nano)
	}
	args := []any{}
	for _, event := range events {
		if messageID := strings.TrimSpace(event.MessageID); messageID != "" {
			args = append(args, messageID)
		}
	}
	if len(args) == 0 {
		return byMessage, nil
	}
	count := len(args)
	args = append(args, sinceText)
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT target, metadata
FROM app_logs
WHERE action = 'agent_run' AND target IN (`+placeholders(count)+`) AND created_at >= ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("query event tool calls: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var target, metadata sql.NullString
		if err := rows.Scan(&target, &metadata); err != nil {
			return nil, fmt.Errorf("scan event tool calls: %w", err)
		}
		meta := map[string]any{}
		if metadata.Valid && strings.TrimSpace(metadata.String) != "" {
			_ = json.Unmarshal([]byte(metadata.String), &meta)
		}
		if phase, _ := meta["phase"].(string); phase != "completed" && phase != "failed" {
			continue
		}
		calls, found := meta["tools_executed"]
		if !found {
			calls = meta["tool_call"]
		}
		key := inboundEventLogScopeKey(
			metadataStringField(meta, "profile_id"),
			metadataGroupID(meta),
			metadataStringField(meta, "user_id"),
			strings.TrimSpace(target.String),
		)
		byMessage[key] += int64FromAny(calls)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate event tool calls: %w", err)
	}
	return byMessage, nil
}

func metadataStringField(meta map[string]any, field string) string {
	value, _ := meta[field].(string)
	return strings.TrimSpace(value)
}

func inboundEventLogScopeKey(profileID, groupID, userID, messageID string) string {
	messageID = strings.TrimSpace(messageID)
	profileID = strings.TrimSpace(profileID)
	groupID = strings.TrimSpace(groupID)
	userID = strings.TrimSpace(userID)
	if profileID == "" && groupID == "" && userID == "" {
		return messageID
	}
	return eventMemoryTraceKey(messageID, profileID, groupID, userID)
}

func lookupInboundEventUsage(byKey map[string]inboundEventTokenTotals, event InboundEventDetail) (inboundEventTokenTotals, bool) {
	messageID := strings.TrimSpace(event.MessageID)
	if messageID == "" || len(byKey) == 0 {
		return inboundEventTokenTotals{}, false
	}
	scoped := inboundEventLogScopeKey(event.ProfileID, event.GroupID, event.UserID, messageID)
	if item, ok := byKey[scoped]; ok {
		return item, true
	}
	item, ok := byKey[messageID]
	return item, ok
}

func lookupInboundEventToolCalls(byKey map[string]int64, event InboundEventDetail) int64 {
	messageID := strings.TrimSpace(event.MessageID)
	if messageID == "" || len(byKey) == 0 {
		return 0
	}
	scoped := inboundEventLogScopeKey(event.ProfileID, event.GroupID, event.UserID, messageID)
	if count, ok := byKey[scoped]; ok {
		return count
	}
	return byKey[messageID]
}

func (t *inboundEventTokenTotals) add(other inboundEventTokenTotals) {
	if t == nil {
		return
	}
	t.LLMCalls += other.LLMCalls
	t.InputTokens += other.InputTokens
	t.OutputTokens += other.OutputTokens
	t.TotalTokens += other.TotalTokens
	t.CachedInputTokens += other.CachedInputTokens
	t.CacheRateInputTokens += other.CacheRateInputTokens
	t.CacheRateCachedInputTokens += other.CacheRateCachedInputTokens
	t.DurationMS += other.DurationMS
	t.TTFTSumMS += other.TTFTSumMS
	t.TTFTCalls += other.TTFTCalls
	t.UsageMissingCalls += other.UsageMissingCalls
}

// metadataGroupID 取用量日志里记的群号。私聊那条是空的，按群筛选时自然不匹配。
func metadataGroupID(meta map[string]any) string {
	value, _ := meta["group_id"].(string)
	return strings.TrimSpace(value)
}

// InboundEventGroup 是某个范围内出现过事件的一个群，用于给筛选器列选项。
type InboundEventGroup struct {
	GroupID         string `json:"group_id"`
	ExternalGroupID string `json:"external_group_id,omitempty"`
	// GroupName 取自最近一条事件里平台给出的群名。没有「列出我加入的群」接口的
	// 平台（Telegram 等）只能这样拿到名字，否则控制台只能显示一串 ID。
	GroupName string `json:"group_name,omitempty"`
	// BotProfileID 是最近一条事件所属的机器人配置档。控制台靠它判断这个群属于
	// 哪个平台——比如该不该按 QQ 的规则去拼群头像地址。
	BotProfileID string `json:"bot_profile_id,omitempty"`
	Events       int64  `json:"events"`
}

// groupIdentityFromEventPayload 从事件 payload 里取群名和外部群标识。payload 是完整事件的
// JSON，解析失败或没有该字段都按空处理——它们只用于显示，不该让一条格式异常的历史事件把
// 整个群列表拖垮。
func groupNameFromEventPayload(payload string) string {
	name, _ := groupIdentityFromEventPayload(payload)
	return name
}

func groupIdentityFromEventPayload(payload string) (string, string) {
	if strings.TrimSpace(payload) == "" {
		return "", ""
	}
	var envelope struct {
		GroupName       string `json:"group_name"`
		ExternalGroupID string `json:"external_group_id"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		return "", ""
	}
	return strings.TrimSpace(envelope.GroupName), strings.TrimSpace(envelope.ExternalGroupID)
}

// InboundEventPrivateChat 是一段私聊会话在筛选器里的样子。
type InboundEventPrivateChat struct {
	UserID         string `json:"user_id"`
	ExternalUserID string `json:"external_user_id,omitempty"`
	// UserName 取自最近一条事件里的发送者昵称，没有就只能显示账号。
	UserName     string `json:"user_name,omitempty"`
	BotProfileID string `json:"bot_profile_id,omitempty"`
	Events       int64  `json:"events"`
}

// escapeSQLiteLike 转义 LIKE 模式里的通配符。不转义的话，用户搜「100%」会被
// 当成「以 100 开头的任意内容」，搜「a_b」会匹配到「axb」。
func escapeSQLiteLike(value string) string {
	replacer := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`)
	return replacer.Replace(value)
}

// ListInboundEventPrivateChats 列出这段时间里有私聊事件的对话人。
//
// 控制台的会话筛选器原来只列群（ListInboundEventGroups 明确排掉了空群号），
// 于是「全部会话」里从来看不到私聊，也没法只看某个人的私聊。私聊没有群号，
// 只能按对方账号聚合。
func (s *SQLiteStore) ListInboundEventPrivateChats(ctx context.Context, since time.Time, botProfileID string) ([]InboundEventPrivateChat, error) {
	defer s.observeStorage(ctx, "ListInboundEventPrivateChats", "read")()
	chats := []InboundEventPrivateChat{}
	if s == nil || s.db == nil {
		return chats, nil
	}
	sinceUnix := int64(0)
	if !since.IsZero() {
		sinceUnix = since.Unix()
	}
	scopeCondition, scopeCondition2 := "", ""
	botProfileID = strings.TrimSpace(botProfileID)
	if botProfileID != "" {
		scopeCondition = " AND i.profile_id = ?"
		scopeCondition2 = " AND COALESCE(j.profile_id, '') = ?"
	}
	args := []any{}
	for range 2 {
		args = append(args, sinceUnix)
		if botProfileID != "" {
			args = append(args, botProfileID)
		}
	}
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT i.user_id, COUNT(*),
  (SELECT j.payload FROM inbound_events AS j
   WHERE j.user_id = i.user_id AND COALESCE(TRIM(j.group_id), '') = '' AND j.event_time >= ?`+scopeCondition2+`
   ORDER BY j.event_time DESC, j.id DESC LIMIT 1)
FROM inbound_events AS i
WHERE i.event_time >= ? AND COALESCE(TRIM(i.group_id), '') = '' AND COALESCE(TRIM(i.user_id), '') != ''`+scopeCondition+`
GROUP BY i.user_id
ORDER BY COUNT(*) DESC, i.user_id ASC
`, args...)
	if err != nil {
		return nil, fmt.Errorf("list inbound event private chats: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var chat InboundEventPrivateChat
		var payload sql.NullString
		if err := rows.Scan(&chat.UserID, &chat.Events, &payload); err != nil {
			return nil, fmt.Errorf("scan inbound event private chat: %w", err)
		}
		chat.UserName, chat.BotProfileID, chat.ExternalUserID = privateChatIdentityFromEventPayload(payload.String)
		chats = append(chats, chat)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate inbound event private chats: %w", err)
	}
	return chats, nil
}

// privateChatIdentityFromEventPayload 从事件 payload 里取发送者昵称、归属机器人和外部用户标识。
// 解析失败按「只有账号」处理：它们只用于显示，不该让一条异常事件拖垮整个列表。
func privateChatIdentityFromEventPayload(payload string) (string, string, string) {
	if strings.TrimSpace(payload) == "" {
		return "", "", ""
	}
	var envelope struct {
		SenderName     string `json:"sender_name"`
		ProfileID      string `json:"profile_id"`
		ExternalUserID string `json:"external_user_id"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		return "", "", ""
	}
	return strings.TrimSpace(envelope.SenderName), strings.TrimSpace(envelope.ProfileID), strings.TrimSpace(envelope.ExternalUserID)
}

// ListInboundEventGroups 列出这个时间范围里有事件的群，按事件数从多到少。
// 筛选器只列真正有数据的群：机器人可能进了几十个群，绝大多数一条事件都没有，
// 全列出来反而找不到要看的那个。
// ListInboundEventGroups 列出这段时间里出现过的群。botProfileID 非空时只看那台
// 机器人见过的群——Telegram 的 Bot API 没有「列出我加入的群」这种接口，控制台
// 只能靠本地事件推断它在哪些群里。
func (s *SQLiteStore) ListInboundEventGroups(ctx context.Context, since time.Time, botProfileID string) ([]InboundEventGroup, error) {
	defer s.observeStorage(ctx, "ListInboundEventGroups", "read")()
	groups := []InboundEventGroup{}
	if s == nil || s.db == nil {
		return groups, nil
	}
	sinceUnix := int64(0)
	if !since.IsZero() {
		sinceUnix = since.Unix()
	}
	// 参数顺序跟着 SQL 走：两个子查询（取群名、取归属机器人）在 SELECT 列表里，
	// 先于外层 WHERE 求值。
	scopeCondition, scopeCondition2, scopeCondition3 := "", "", ""
	botProfileID = strings.TrimSpace(botProfileID)
	if botProfileID != "" {
		scopeCondition = " AND i.profile_id = ?"
		scopeCondition2 = " AND COALESCE(j.profile_id, '') = ?"
		scopeCondition3 = " AND COALESCE(k.profile_id, '') = ?"
	}
	args := []any{}
	for range 3 {
		args = append(args, sinceUnix)
		if botProfileID != "" {
			args = append(args, botProfileID)
		}
	}
	// 群名取自事件 payload：没有单独的列，也不值得为它做一次迁移——payload 本来
	// 就是完整事件，而且这样连历史数据都能直接用上。同一个群可能改过名字，取
	// event_time 最大的那条，也就是最近一次见到的名字。
	rows, err := s.eventReader().QueryContext(ctx, `
SELECT i.group_id, COUNT(*),
  (SELECT j.payload FROM inbound_events AS j
   WHERE j.group_id = i.group_id AND j.event_time >= ?`+scopeCondition2+`
   ORDER BY j.event_time DESC, j.id DESC LIMIT 1),
  (SELECT COALESCE(k.profile_id, '') FROM inbound_events AS k
   WHERE k.group_id = i.group_id AND k.event_time >= ?`+scopeCondition3+`
   ORDER BY k.event_time DESC, k.id DESC LIMIT 1)
FROM inbound_events AS i
WHERE i.event_time >= ? AND COALESCE(TRIM(i.group_id), '') != ''`+scopeCondition+`
GROUP BY i.group_id
ORDER BY COUNT(*) DESC, i.group_id ASC
`, args...)
	if err != nil {
		return nil, fmt.Errorf("list inbound event groups: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var group InboundEventGroup
		var payload, profileID sql.NullString
		if err := rows.Scan(&group.GroupID, &group.Events, &payload, &profileID); err != nil {
			return nil, fmt.Errorf("scan inbound event group: %w", err)
		}
		group.GroupName, group.ExternalGroupID = groupIdentityFromEventPayload(payload.String)
		group.BotProfileID = strings.TrimSpace(profileID.String)
		groups = append(groups, group)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate inbound event groups: %w", err)
	}
	return groups, nil
}

// ResolveUserDisplayNames 批量把账号换成昵称，供控制台里那些「只剩一串号码」的地方
// 回显。查不到昵称的号不出现在结果里，调用方照旧显示号码。
//
// 昵称等于账号本身的也当查不到：没拿到名字的档案会把 display_name 退化成账号，照它
// 渲染只会写出「10004（10004）」这种重复。
func (s *SQLiteStore) ResolveUserDisplayNames(ctx context.Context, userIDs []string) (map[string]string, error) {
	if s == nil || s.db == nil || len(userIDs) == 0 {
		return map[string]string{}, nil
	}
	ids := make(map[string]struct{}, len(userIDs))
	for _, userID := range userIDs {
		if userID = strings.TrimSpace(userID); userID != "" {
			ids[userID] = struct{}{}
		}
	}
	names, err := s.resolveMentionNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	resolved := make(map[string]string, len(names))
	for userID, name := range names {
		if name != userID {
			resolved[userID] = name
		}
	}
	return resolved, nil
}

// GroupMemberRef 指某个群里的某个人。
type GroupMemberRef struct {
	GroupID string
	UserID  string
}

// ResolveGroupMemberNames 批量取每个人在指定群里最近用的名字：OneBot 存的 sender_name
// 是群名片，没设名片才退回昵称。ResolveUserDisplayNames 给的是跨群的名字，同一个人在
// 不同群里名片不一样，日志按群显示时得用这个。查不到的不出现在结果里。
func (s *SQLiteStore) ResolveGroupMemberNames(ctx context.Context, refs []GroupMemberRef) (map[GroupMemberRef]string, error) {
	defer s.observeStorage(ctx, "ResolveGroupMemberNames", "read")()
	resolved := map[GroupMemberRef]string{}
	if s == nil || s.db == nil || len(refs) == 0 {
		return resolved, nil
	}
	seen := make(map[GroupMemberRef]struct{}, len(refs))
	args := make([]any, 0, len(refs)*2)
	for _, ref := range refs {
		ref = GroupMemberRef{GroupID: strings.TrimSpace(ref.GroupID), UserID: strings.TrimSpace(ref.UserID)}
		if ref.GroupID == "" || ref.UserID == "" {
			continue
		}
		if _, ok := seen[ref]; ok {
			continue
		}
		seen[ref] = struct{}{}
		args = append(args, ref.GroupID, ref.UserID)
	}
	if len(args) == 0 {
		return resolved, nil
	}
	// 和 resolveMentionNames 一样沿 (user_id, event_time DESC) 索引从新往旧找，
	// 只多一个群号条件。
	values := strings.TrimSuffix(strings.Repeat("(?,?),", len(args)/2), ",")
	rows, err := s.eventReader().QueryContext(ctx, `
WITH refs(group_id, user_id) AS (VALUES `+values+`)
SELECT refs.group_id, refs.user_id, COALESCE((
  SELECT m.sender_name FROM message_events AS m
  WHERE m.user_id = refs.user_id AND m.group_id = refs.group_id AND TRIM(COALESCE(m.sender_name, '')) <> ''
  ORDER BY m.event_time DESC
  LIMIT 1
), '')
FROM refs
`, args...)
	if err != nil {
		return nil, fmt.Errorf("resolve group member names: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ref GroupMemberRef
		var name string
		if err := rows.Scan(&ref.GroupID, &ref.UserID, &name); err != nil {
			return nil, fmt.Errorf("scan group member name: %w", err)
		}
		// 名字等于账号本身的也当查不到，理由同 ResolveUserDisplayNames。
		if name = strings.TrimSpace(name); name != "" && name != ref.UserID {
			resolved[ref] = name
		}
	}
	return resolved, rows.Err()
}

func applyEventUsageSummary(page *InboundEventDetailPage, usage inboundEventTokenTotals) {
	page.LLMCalls = usage.LLMCalls
	page.InputTokens = usage.InputTokens
	page.OutputTokens = usage.OutputTokens
	page.TotalTokens = usage.TotalTokens
	page.CachedInputTokens = usage.CachedInputTokens
	page.CacheRateInputTokens = usage.CacheRateInputTokens
	page.CacheRateCachedInputTokens = usage.CacheRateCachedInputTokens
	page.LLMDurationMS = usage.DurationMS
	page.OutputTokensPerSecond = usage.tokensPerSecond()
	page.AvgTTFTMS = usage.avgTTFTMS()
	page.TTFTCalls = usage.TTFTCalls
	page.UsageMissingCalls = usage.UsageMissingCalls
}
