// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

const (
	dianaChatHistoryToolName      = "chat_history"
	defaultChatHistoryRecentLimit = 20
	// defaultChatHistoryLimit 是读消息（recent、按条件查、按时段读）的默认条数，照
	// 雨夹雪 tg_messages 的默认 100。以前 recent/search 20、range 60，生产 2026-11-18
	// 「总结这周」每天只读到零点后几分钟。
	defaultChatHistoryLimit       = 100
	defaultChatHistoryBefore      = 10
	defaultChatHistoryAfter       = 10
	defaultChatHistorySearchHours = 24
	maximumChatHistorySearchHours = 24 * 365 * 100
	chatHistoryLookupTimeout      = 3 * time.Second
)

// chatHistorySearchTimeout 是关键词检索的单次期限。检索不缩时间窗，查不完宁可
// 多等，也不拿一天的结果冒充全部历史；候选只走索引后，高频词查全部历史生产上
// 0.1 秒内，这个期限只兜冷启动读盘这类极端情况。测试会改它。
var chatHistorySearchTimeout = 10 * time.Second

type dianaChatHistoryTool struct {
	*historyMediaState
	textOnly         bool // 脚本和跟评只读消息，不触发附件下载。
	currentDescribed bool // 当前轮的图只在提示词中给了描述，允许按 ID 取回尚未入库的原图。
	imageMode        ImageInputMode
	runtime          *Runtime
	event            MessageEvent
	// recallSink 收集本轮读到的撤回记录，供回复阶段按既有链路投递转发卡片。
	recallSink *recallDisclosureSink
}

type dianaChatHistoryResult struct {
	Scope           string           `json:"scope,omitempty"`
	Sender          string           `json:"sender_user_id,omitempty"`
	ResolvedSenders []MessageSpeaker `json:"resolved_senders,omitempty"` // sender_name 解析出的账号，多个时结果是合并
	GroupID         string           `json:"group_id,omitempty"`
	ReturnedCount   int              `json:"returned_count"`
	RemainingCount  int              `json:"remaining_count"`
	Offset          int              `json:"offset"`
	HasMore         bool             `json:"has_more"`
	// PageWindow 是本页第一条到最后一条的本地时间。有后续页时给出，模型据此知道
	// 已经看到哪一段、没看到的在哪一边，不用自己猜续查的时间范围。
	PageWindow string `json:"page_window,omitempty"`
	// UnreturnedIDs 是不分页的操作（ids、around、recent、recalls）里没装进本次结果的
	// 消息，用 ids 分批读。
	UnreturnedIDs   []string `json:"unreturned_message_ids,omitempty"`
	SearchComplete  bool     `json:"search_complete"`
	TotalIsExact    bool     `json:"total_is_exact"`
	NextCursor      string   `json:"next_cursor,omitempty"`
	Order           string   `json:"order,omitempty"`
	Guidance        string   `json:"guidance,omitempty"`
	searchPage      *historySearchCursor
	rangeTimes      []int64
	OK              bool   `json:"ok"`
	Action          string `json:"action"`
	Message         string `json:"message"`
	AnchorMessageID string `json:"anchor_message_id,omitempty"`
	Query           string `json:"query,omitempty"`
	Window          string `json:"window,omitempty"`
	// Items 只给撤回记录（recalls）用：那里每条要带状态、原发时间和探测发现时间，
	// 拆成字段更不容易读错。读消息的操作一律用 Messages。
	Items []dianaChatHistoryItem `json:"items,omitempty"`
	// Messages 是本页消息，一条一行，写法和主上下文里的群聊记录相同（见 chatHistoryLine）。
	// 以前每条是一个 JSON 对象，生产 12-12「总结最近 1k 条」那页平均一条 406 字、正文只占
	// 13%，模型只好在 codemode 里自己挑字段，挑的时候连贴纸、图片的占位一起丢了。
	Messages string `json:"messages,omitempty"`
	// currentGroupID 是发起查询的群：本群的消息不再逐行标群号。
	currentGroupID string
	Total          int  `json:"total"`
	Limited        bool `json:"limited,omitempty"`
	// NextFromTime 在时间段没读完时给出续读起点，让模型能一段段读完再总结。
	NextFromTime int64 `json:"next_from_time,omitempty"`
	// Related 是带 query 搜索时顺带命中的长期记忆、人物画像和笔记本，见 history_related.go。
	Related *historyRelated `json:"related,omitempty"`
	// TelegramRecallProbe explains the bounded active check used because the
	// ordinary Bot API does not push deletion updates for normal group chats.
	TelegramRecallProbe *telegramRecallProbeSummary `json:"telegram_recall_probe,omitempty"`
	// PageNote 放在 messages 之后、整个结果末尾，确保未读完提醒与 codemode 续读指引
	// 紧贴模型决策边界，不被上万字的正文淹没。
	PageNote string `json:"page_note,omitempty"`
}

type dianaChatHistoryItem struct {
	MessageID               string   `json:"message_id,omitempty"`
	Time                    int64    `json:"event_time,omitempty"`
	LocalTime               string   `json:"local_time,omitempty"`
	OriginalTime            int64    `json:"original_event_time,omitempty"`
	OriginalLocalTime       string   `json:"original_local_time,omitempty"`
	DiscoveredAt            int64    `json:"discovered_at,omitempty"`
	DiscoveredLocalTime     string   `json:"discovered_local_time,omitempty"`
	TimeSemantics           string   `json:"time_semantics,omitempty"`
	OperatorRole            string   `json:"operator_role,omitempty"`
	Status                  string   `json:"status,omitempty"`
	Sender                  string   `json:"sender"`
	SenderUserID            string   `json:"sender_user_id,omitempty"`
	SenderRole              string   `json:"sender_role,omitempty"`
	Text                    string   `json:"text,omitempty"`
	ContentTypes            []string `json:"content_types,omitempty"`
	ImageCount              int      `json:"image_count,omitempty"`
	ImageDescriptions       []string `json:"image_descriptions,omitempty"`
	VideoCount              int      `json:"video_count,omitempty"`
	FileCount               int      `json:"file_count,omitempty"`
	FileNames               []string `json:"file_names,omitempty"`
	QuotedMessageID         string   `json:"quoted_message_id,omitempty"`
	QuotedSender            string   `json:"quoted_sender,omitempty"`
	QuotedSenderUserID      string   `json:"quoted_sender_user_id,omitempty"`
	QuotedSenderRole        string   `json:"quoted_sender_role,omitempty"`
	QuotedText              string   `json:"quoted_text,omitempty"`
	QuotedImageCount        int      `json:"quoted_image_count,omitempty"`
	QuotedImageDescriptions []string `json:"quoted_image_descriptions,omitempty"`
	GroupID                 string   `json:"group_id,omitempty"`
	// PrivateChatUserID 标出不在当前对话里的私聊消息是和哪个账号的私聊（主人跨对话检索）。
	PrivateChatUserID string `json:"private_chat_user_id,omitempty"`
	// BotProfileID 和 BotPlatform 标出主人跨对话检索命中的、主人名下其他机器人那边的消息。
	BotProfileID string `json:"bot_profile_id,omitempty"`
	BotPlatform  string `json:"bot_platform,omitempty"`
}

// withRecallSink 绑定本轮的撤回响应收集器。只有正式回复路径需要它：读到撤回记录后
// 转发卡片仍由回复阶段按既有链路投递。
func (t *dianaChatHistoryTool) withRecallSink(sink *recallDisclosureSink) *dianaChatHistoryTool {
	if t != nil {
		t.recallSink = sink
	}
	return t
}

// recalls 读本群最近窗口内的撤回记录。
//
// 这条路以前不是工具：插件用词表扫消息里有没有「撤回」加「谁/什么/看看」，命中就
// 劫持整条回复。判断用户想不想看撤回记录是语义问题，本项目一律交给模型。
func (t *dianaChatHistoryTool) recalls(ctx context.Context, input map[string]any) (dianaChatHistoryResult, error) {
	if scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input); err != nil {
		return dianaChatHistoryResult{}, err
	} else if moved {
		scoped := *t
		scoped.event = scopedEvent
		t = &scoped
	}
	if t.event.Kind != EventKindGroup || strings.TrimSpace(t.event.GroupID) == "" {
		return dianaChatHistoryResult{}, fmt.Errorf("撤回记录只在群聊中可用")
	}
	plugin, ok := t.runtime.messageHistoryPlugin()
	if !ok {
		return dianaChatHistoryResult{}, fmt.Errorf("消息历史插件未启用，无法读取撤回记录")
	}
	platform := t.runtime.currentPlatform(t.event)
	disclosureEvent := t.event
	disclosureEvent.Platform = firstNonEmpty(disclosureEvent.Platform, platform)
	var telegramProbe *telegramRecallProbeSummary
	if platform == PlatformTelegram {
		// Older queued/manual events may omit binding fields even though a single
		// configured profile identifies them unambiguously. Resolve the scope once
		// and use it for probing, persistence, and disclosure filtering.
		t.event.Platform = PlatformTelegram
		t.event.ProfileID = firstNonEmpty(strings.TrimSpace(t.event.ProfileID), t.runtime.eventProfileID(t.event))
		t.event.SelfID = firstNonEmpty(strings.TrimSpace(t.event.SelfID), t.runtime.botSelfAccount(t.event))
		if strings.TrimSpace(t.event.ContextNamespace) == "" {
			t.event.ContextNamespace = t.event.ProfileID
		}
		disclosureEvent = t.event
		probe := t.probeTelegramRecalls(ctx, input)
		telegramProbe = &probe
	}
	t.runtime.mu.RLock()
	channel := t.runtime.channel
	t.runtime.mu.RUnlock()
	// Telegram identities already come from the cached event. The plugin's
	// optional channel lookup is a OneBot get_group_member_info call and must not
	// be sent to Telegram (or accidentally routed to OneBot in MultiChannel).
	if platform == PlatformTelegram {
		channel = nil
	}
	response, recalls, referenceTime := plugin.RecallDisclosureResponse(
		ctx, channel, disclosureEvent, t.runtime.contextHistory(disclosureEvent), t.runtime.recallHistory(disclosureEvent))
	if response == nil {
		return dianaChatHistoryResult{}, fmt.Errorf("撤回记录只在群聊中可用")
	}
	if telegramProbe != nil {
		telegramProbe.KnownRecallCount = len(recalls)
	}
	// 交回本轮，由回复阶段沿用原有的转发卡片与自动撤回投递。
	t.recallSink.add(*response)
	if len(recalls) == 0 {
		message := "最近 24 小时没有记录到群消息撤回。"
		if telegramProbe != nil {
			message = telegramRecallProbeMessage(*telegramProbe)
		}
		return dianaChatHistoryResult{
			OK:                  true,
			Action:              "recalls",
			Message:             message,
			Items:               []dianaChatHistoryItem{},
			TelegramRecallProbe: telegramProbe,
		}, nil
	}
	// 线上：一天里攒了 40 条撤回，工具按时间升序给出，输出预算从尾部裁，
	// 裁掉的正好是刚刚发生的那 21 条。被问到「他刚才撤回了什么」时，手里只剩
	// 一天前的旧记录。撤回记录一律最新优先，更早的再用 limit 往回要。
	total := len(recalls)
	limit := chatHistoryCount(input, "limit", defaultChatHistoryRecentLimit)
	newestFirst := make([]MessageEvent, len(recalls))
	for i, record := range recalls {
		newestFirst[len(recalls)-1-i] = record
	}
	if len(newestFirst) > limit {
		newestFirst = newestFirst[:limit]
	}
	items := t.items(ctx, t.runtime.enrichRecallImageDescriptions(ctx, t.event, newestFirst))
	message := fmt.Sprintf("已读取本群最近 24 小时的 %d 条撤回记录，最新的在前。", len(items))
	if telegramProbe != nil {
		message = fmt.Sprintf("已读取本群最近 24 小时的 %d 条消息不可访问记录，最新的在前。", len(items))
		message = telegramRecallProbeMessage(*telegramProbe) + " " + message
	}
	if total > len(items) {
		message += fmt.Sprintf("另有 %d 条更早的没有列出，需要时把 limit 调大再查一次。", total-len(items))
	}
	recallReplyMode := normalizeRecallReplyMode(t.runtime.effectiveConfigForEvent(t.event).RecallReplyMode)
	if platform == PlatformTelegram {
		message += "这些记录只证明消息在探测时已不可访问。"
		if recallReplyMode == RecallReplyModeOriginalForward {
			message += "完整缓存原文和可用媒体会在本轮以普通 Telegram 消息另行发出；最终回复只需简短说明，并明确实际删除时间、操作者和原因未知。"
		} else {
			message += "当前配置只发送模型摘要；请在最终回复中引用或概述 items 里的缓存内容，并明确实际删除时间、操作者和原因未知。"
		}
	} else {
		message += "你只需要围绕它们写一句说明，不要逐条复述，也要讲清这些消息已被撤回。"
		if recallReplyMode == RecallReplyModeOriginalForward {
			message += "原文将在本轮回复时另行以合并转发卡片发出。"
		}
	}
	return dianaChatHistoryResult{
		OK:                  true,
		Action:              "recalls",
		Message:             message,
		Window:              chatHistoryWindowLabel(referenceTime-int64(recallDefaultWindow/time.Second), referenceTime, profileLocation(t.event.ProfileID)),
		Items:               items,
		Total:               total,
		TelegramRecallProbe: telegramProbe,
	}, nil
}

func newDianaChatHistoryTool(runtime *Runtime, event MessageEvent) *dianaChatHistoryTool {
	return &dianaChatHistoryTool{runtime: runtime, event: event, historyMediaState: &historyMediaState{}}
}

func (t *dianaChatHistoryTool) Name() string {
	return dianaChatHistoryToolName
}

func (t *dianaChatHistoryTool) CodeModeParallel() bool { return true }

func (t *dianaChatHistoryTool) CollapseCatalogSignature() bool { return true }

func (t *dianaChatHistoryTool) CatalogDescription() string {
	return "读取本地聊天记录、附件或群发言/表情/撤回统计，搜关键词时附带相关记忆、画像和笔记本；引用指代、上文不够、拿不准的人名梗或问长期历史时必先查（勿说看不到，最近几十条已在上下文勿重读，对方说时间才限时）"
}

func (t *dianaChatHistoryTool) Description() string {
	// 照参考 bot（mizorewww/pi-extension-telegram-agent 的 tg_messages）写：一个工具、
	// 筛选条件叠加取交集、给可照抄的参数示例。以前要先选 operation，一次只能做一件事，
	// 11-12 一条「再试下」连走 recent、recent、search、around、recalls 五步，前两步还是
	// 在重读上下文里已有的最近消息（每步模型要想 13～60 秒）。
	// 「别说看不到」防模型不查记录就回「看不到之前的消息」。
	// speakers/reactions 分开写：曾拿发言排行冒充点赞名单（#553）。
	// 「对方说了时间才加」：11-20 生产 56 次检索里模型自己加了 19 次 days/hours，「你在
	// 雨夹雪群里找找」照着参数说明里的「默认 24 小时」填了 hours=24，用户追问「查久一点」
	// 才放宽；以前示例里的 "days":3 也在教它限时。
	return `读取本地聊天记录，或做群发言/表情统计。引用指代、上文不够或问长期历史时先查，别说看不到；最近几十条已在上下文，不用重读。` +
		`陌生人名、外号、梗拿不准先用 query 查，别凭读音或印象猜；带 query 的结果附 related（相关记忆、画像、笔记本）。` +
		`查消息可省 operation，发送者、关键词、时间和 ids 取交集。` +
		`对方说了时间才加时间条件，不加查全部历史。` +
		`例：某人发言 {"sender_name":"小明","limit":20}；某人提某词 {"sender_user_id":"…","query":"部署"}；跨群开启时默认混排，统一排序用 scope=all；` +
		`查黑话/老梗或来龙去脉：先升序找最早出处 {"query":"词","order":"oldest","limit":10}，再用 {"from_message_id":"最早ID","order":"oldest"} 或 around 往后读，或用 {"query":"描述","order":"relevance"} 按对话窗口召回；` +
		`看图传 message_id 或 ids；文本文件转 MD 加预览图用 send 的 files 传 message_id 和 as=markdown；看前后文 {"operation":"around","message_id":"…"}。` +
		`翻页传结果里的 cursor=next_cursor；跨时段或上百条总结用 codemode 按 cursor 循环或并行调 tools.chat_history（limit:500）。` +
		`发言排行用 speakers，点赞/表情回应用 reactions，撤回用 recalls。`
}

// InputSchema 声明参数契约。哪个 operation 配哪些参数写在字段说明里，
// 比在散文里列一遍内联 JSON 更不容易看漏。range 的分页续读提示在结果的
// Guidance 里给出，这里不重复。
func (t *dianaChatHistoryTool) InputSchema() map[string]any {
	properties := map[string]any{
		"operation":            toolEnumParam("默认按条件查消息，附件只列标记，直接传消息 ID 看图、视频帧、语音转写或文件摘要；recalls 近24h撤回；sessions 列主人各平台会话", "around", "recent", "range", "search", "recalls", "speakers", "reactions", "sessions"),
		"ids":                  toolStringArrayParam("同一会话的消息 ID，批量读原文和附件"),
		"message_id":           toolStringParam("直接读这条消息及附件，或指定 around 中心消息、reactions 目标"),
		"from_message_id":      toolStringParam("起始消息 ID（含）"),
		"through_message_id":   toolStringParam("结束消息 ID（含）"),
		"before":               toolCountParam("around 前条数，默认 "+itoa(defaultChatHistoryBefore), 0),
		"after":                toolCountParam("around 后条数，默认 "+itoa(defaultChatHistoryAfter), 0),
		"query":                toolStringParam("关键词（与发送者、时间取交集）"),
		"sender_user_id":       toolStringParam(`账号 ID；"self" 为当前发言者`),
		"sender_name":          toolStringParam("按昵称/@用户名找人"),
		"order":                toolEnumParam("排序，默认 newest（relevance 不分页）", "newest", "oldest", "relevance"),
		"cursor":               toolStringParam("翻页 next_cursor"),
		"group_id":             toolStringParam("目标群 ID"),
		"private_chat_user_id": toolStringParam("主人读别人和你的私聊：对方账号 ID（检索结果行首 [私聊 …] 里的账号），用于 around、ids 和 message_id"),
		"profile_id":           toolStringParam("主人读其他机器人的会话：填检索结果行首 [机器人 …] 里的第一项，配 group_id 或 private_chat_user_id"),
		"kind":                 toolEnumParam("sessions：会话类型，默认 all", "all", "group", "private"),
		"from_time":            toolStringParam(`起始时间（Unix 秒或 "2006-01-02 15:04"）`),
		"through_time":         toolStringParam("结束时间，格式同 from_time"),
		"scope":                toolEnumParam("开跨群记忆时，群内查词或发言人默认 mixed（本群七成、其他可见群三成，不足互补）。current 只查当前会话；all 跨对话统一排序，主人还含私聊及名下其他机器人；统计跨群用 all", "current", chatHistoryScopeMixed, chatHistoryScopeAll),
		"hours":                toolIntParam("最近 N 小时（对方提时间才填）", 1, 24*365),
		"days":                 toolIntParam("最近 N 天（对方提时间才填）", 1, 365),
		"all_time":             toolBoolParam("查全部历史"),
		"limit":                toolCountParam("返回条数，默认 "+itoa(defaultChatHistoryLimit), 1),
		"offset":               toolCountParam("speakers/reactions 偏移量（0 起）", 0),
	}
	for key, spec := range t.mediaProperties() {
		properties[key] = spec
	}
	return toolObjectSchema(nil, properties)
}

// OutputSchema 是供 codemode 使用的紧凑返回签名，脚本内只返回文字。
func (t *dianaChatHistoryTool) OutputSchema() map[string]any {
	recall := toolObjectSchema([]string{"sender"}, map[string]any{
		"message_id":     map[string]any{"type": "string"},
		"local_time":     map[string]any{"type": "string"},
		"sender":         map[string]any{"type": "string"},
		"sender_user_id": map[string]any{"type": "string"},
		"text":           map[string]any{"type": "string"},
	})
	rank := toolObjectSchema([]string{"rank", "user_id", "count"}, map[string]any{
		"rank":      map[string]any{"type": "integer"},
		"user_id":   map[string]any{"type": "string"},
		"user_name": map[string]any{"type": "string"},
		"count":     map[string]any{"type": "integer"},
	})
	return toolObjectSchema([]string{"action", "total"}, map[string]any{
		"action":         map[string]any{"type": "string"},
		"total":          map[string]any{"type": "integer"},
		"has_more":       map[string]any{"type": "boolean"},
		"next_cursor":    map[string]any{"type": "string"},
		"next_from_time": map[string]any{"type": "integer"},
		"messages":       map[string]any{"type": "string", "description": "本页消息，一条一行"},
		"items":          map[string]any{"type": "array", "items": recall, "description": "只有 recalls 返回"},
		"ranks":          map[string]any{"type": "array", "items": rank},
	})
}

// chatHistoryFiltered 报告调用里有没有按条件查消息的参数。没写 operation 时，有就按
// 条件查（search），没有才读最近消息或引用前后文。
func chatHistoryFiltered(input map[string]any) bool {
	for _, key := range []string{"query", "sender_user_id", "sender_name", "from_time", "through_time"} {
		if strings.TrimSpace(configToolString(input, key)) != "" {
			return true
		}
	}
	if intFromAny(input["hours"]) > 0 || intFromAny(input["days"]) > 0 || chatHistoryBool(input, "all_time") {
		return true
	}
	scope := strings.TrimSpace(configToolString(input, "scope"))
	return scope != "" && scope != "current"
}

// chatHistoryContentFiltered 报告调用里有没有时间以外的筛选：关键词、发送者或跨对话范围。
func chatHistoryContentFiltered(input map[string]any) bool {
	for _, key := range []string{"query", "sender_user_id", "sender_name"} {
		if strings.TrimSpace(configToolString(input, key)) != "" {
			return true
		}
	}
	scope := strings.TrimSpace(configToolString(input, "scope"))
	return scope != "" && scope != "current"
}

func hasMessageIDRange(input map[string]any) bool {
	return strings.TrimSpace(configToolString(input, "from_message_id")) != "" ||
		strings.TrimSpace(configToolString(input, "through_message_id")) != ""
}

// 并行查询各自持有画面和 PDF 缓存。脚本不能放宽跟评已有的只读文字限制。
func (t *dianaChatHistoryTool) NewReadTool(textOnly bool) agent.Tool {
	reader := *t
	reader.textOnly = t.textOnly || textOnly
	reader.historyMediaState = &historyMediaState{}
	return &reader
}

func (t *dianaChatHistoryTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("diana chat history: runtime is not configured")
	}
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	ids := configToolStringSlice(input, "ids")
	t.setResultParts(nil)
	if operation == "" || operation == "ids" {
		id := strings.TrimSpace(configToolString(input, "message_id"))
		if id != "" {
			ids = append(ids, id)
		}
		implicitMedia := len(input) == 0 && (len(eventSemanticSourceMessageIDs(t.event)) > 0 ||
			(t.currentDescribed && hasImageSegment(t.event.Segments)) ||
			(t.event.Quoted != nil && hasImageSegment(t.event.Quoted.Segments)))
		if !t.textOnly && (len(ids) > 0 || historyMediaOptions(input) || implicitMedia) {
			return t.readMedia(ctx, input)
		}
	}
	if len(ids) > 0 && (operation == "" || operation == "ids") {
		operation = "ids"
	}
	if operation == "" {
		switch {
		case hasMessageIDRange(input) && !chatHistoryFiltered(input):
			operation = "range"
		case chatHistoryFiltered(input):
			operation = "search"
		case t.event.Quoted != nil && strings.TrimSpace(t.event.Quoted.MessageID) != "":
			operation = "around"
		default:
			operation = "recent"
		}
	}

	// 显式写了 recent/range 又带了筛选条件时改走按条件查：recent 和 range 只认时间与
	// 消息范围，以前 {"operation":"range","sender_user_id":…} 会静默返回所有人的消息，
	// scope=all 也只读当前会话，结果还不说明。search 没有关键词时自己退回 range。
	switch operation {
	case "recent", "list":
		if chatHistoryFiltered(input) || hasMessageIDRange(input) {
			operation = "search"
		}
	case "range", "timeline", "between", "window":
		if chatHistoryContentFiltered(input) {
			operation = "search"
		}
	}

	// 列名下各机器人的会话、读别的机器人的会话都只给主人，见 history_owned_bots.go。
	profileID := strings.TrimSpace(configToolString(input, "profile_id"))
	if profileID == strings.TrimSpace(t.event.ProfileID) {
		profileID = ""
	}
	if operation == "sessions" || profileID != "" {
		if !t.runtime.relationshipPolicy(ctx, t.event).Owner {
			return "", fmt.Errorf("列出各机器人的会话、读其他机器人的会话只有机器人主人能用")
		}
		if operation == "sessions" {
			return t.ownedBotSessions(ctx, input)
		}
		return t.runOnOwnedBot(ctx, operation, ids, input)
	}

	// offset 只给发言/表情统计翻页。读消息翻页用 cursor：以前 range 和 search 收到
	// offset 一声不吭地忽略，模型拿 offset 循环读，每次都读回第一页（生产 2026-12-07）。
	if intFromAny(input["offset"]) > 0 {
		switch operation {
		case "speakers", "speaker_stats", "reactions", "likes":
		default:
			return "", fmt.Errorf("offset 只用于 speakers/reactions 统计翻页；读消息翻页请传上次结果的 cursor=next_cursor，其他参数不变")
		}
	}

	// 统计自己认 scope 和 group_id，放在 group_id 的限制前面。
	switch operation {
	case "speakers", "speaker_stats":
		return t.speakerStats(ctx, input)
	case "reactions", "likes":
		return t.reactionStats(ctx, input)
	}

	groupID := strings.TrimSpace(configToolString(input, "group_id"))
	if groupID != "" && operation != "search" && operation != "find" && operation != "around" && operation != "context" && operation != "ids" {
		return "", fmt.Errorf("group_id 仅支持按条件查、ids、around、speakers 和 reactions；不能忽略目标群后查询当前会话")
	}

	result, err := t.runOperation(ctx, operation, ids, input)
	if err != nil {
		return "", err
	}
	if (operation == "search" || operation == "find") && configToolString(input, "cursor") == "" {
		user := strings.TrimSpace(configToolString(input, "sender_user_id"))
		if user == "" {
			user = strings.TrimSpace(configToolString(input, "sender_name"))
		}
		resolved := make([]string, 0, len(result.ResolvedSenders))
		for _, speaker := range result.ResolvedSenders {
			resolved = append(resolved, speaker.UserID)
		}
		// 只有明确限定单群才收窄附带记忆，默认单群仍保留本人的跨会话记忆。
		lookup := &historyRelatedLookup{runtime: t.runtime, event: t.event, mixed: result.Scope == chatHistoryScopeMixed,
			currentOnly: groupID != "" || strings.TrimSpace(configToolString(input, "scope")) == "current"}
		// 指定其他群时只返回目标群的原文，不能混入当前会话的附带资料。
		if groupID == "" || groupID == t.event.GroupID {
			result.Related = lookup.lookup(ctx, configToolString(input, "query"), user, resolved)
		}
	}
	// 私聊里说「群里那款」时，模型照默认的 current 只翻了私聊，回一句「今天还没看到」
	// 就让主人自己发图（生产 2026-11-03）。能跨群查的时候提醒它换范围。
	if t.event.Kind == EventKindPrivate && result.Scope != chatHistoryScopeAll && groupID == "" && t.crossGroupSearchError(ctx) == nil {
		result.Message = strings.TrimSpace(result.Message + " 这里只有这个私聊的记录，不含群聊；要找群里的消息，用 search 加 scope=all 跨对话检索，或传 group_id 指定群。")
	}
	if strings.TrimSpace(result.Message) != "" {
		result.Message = strings.TrimSpace(result.Message) + " " + t.idNotice()
	}
	return t.marshalResult(ctx, result)
}

// runOperation 执行一种读记录的操作，返回未序列化的结果。
func (t *dianaChatHistoryTool) runOperation(ctx context.Context, operation string, ids []string, input map[string]any) (dianaChatHistoryResult, error) {
	switch operation {
	case "ids":
		return t.messagesByID(ctx, input, ids)
	case "around", "context":
		return t.around(ctx, input)
	case "recent", "list":
		return t.recent(ctx, input)
	case "range", "timeline", "between", "window":
		return t.window(ctx, input)
	case "search", "find":
		return t.search(ctx, input)
	case "recalls", "recall":
		return t.recalls(ctx, input)
	}
	return dianaChatHistoryResult{}, fmt.Errorf("operation 必须是 around、recent、range、search、recalls、speakers、reactions 或 sessions")
}

// aroundWidenSteps 是 around 读前后文时逐级放宽的时间窗；都不够时再往前读到最早、
// 往后读到现在。
var aroundWidenSteps = []struct{ lookback, lookahead time.Duration }{
	{semanticReferenceQuotedLookback, semanticReferenceQuotedLookahead},
	{3 * 24 * time.Hour, 24 * time.Hour},
	{30 * 24 * time.Hour, 7 * 24 * time.Hour},
}

func (t *dianaChatHistoryTool) around(ctx context.Context, input map[string]any) (dianaChatHistoryResult, error) {
	if scoped, userID, err := t.privateChatScoped(ctx, input); err != nil {
		return dianaChatHistoryResult{}, err
	} else if userID != "" {
		result, err := scoped.around(ctx, input)
		if err != nil {
			return result, err
		}
		return markPrivateChatResult(result, userID), nil
	}
	if scoped, err := t.groupHistoryScoped(ctx, input); err != nil {
		return dianaChatHistoryResult{}, err
	} else if scoped != t {
		return scoped.around(ctx, input)
	}
	messageID := strings.TrimSpace(configToolString(input, "message_id"))
	if messageID == "" && t.event.Quoted != nil {
		messageID = strings.TrimSpace(t.event.Quoted.MessageID)
	}
	if messageID == "" {
		messageID = strings.TrimSpace(t.event.SemanticSourceMessageID)
	}
	if messageID == "" {
		return dianaChatHistoryResult{}, fmt.Errorf("around 需要 message_id；当前消息也没有引用可作为默认锚点")
	}
	anchor, found := t.runtime.findSemanticReferenceEvent(ctx, t.event, messageID)
	if !found {
		// 跨群检索的命中带着 group_id，模型想看前后文时经常忘了一起传，这里就会在当前群里
		// 扑空。线上一次提问因此连报两次「找不到消息」，模型换了几轮关键词后放弃，转去网上
		// 搜了个不相干的项目。消息明明在库里，只是在别的群：权限允许时直接去找。
		if strings.TrimSpace(configToolString(input, "group_id")) == "" {
			if result, located, err := t.aroundInOtherGroup(ctx, input, messageID); located {
				return result, err
			}
			if result, located, err := t.aroundInOtherPrivateChat(ctx, input, messageID); located {
				return result, err
			}
		}
		return dianaChatHistoryResult{}, fmt.Errorf("当前会话中找不到消息 %s；如果它来自 scope=all 的检索结果，调用 around 时同时传该结果的 group_id 或 private_chat_user_id", messageID)
	}
	before := chatHistoryNonNegative(input, "before", defaultChatHistoryBefore)
	after := chatHistoryNonNegative(input, "after", defaultChatHistoryAfter)
	// 先读锚点前 6 小时、后 30 分钟；冷清的群里凑不够 before/after 条就逐级放宽，
	// 直到条数够了或读到全部历史。以前固定窗口，before=20 在冷清群里只给三五条，
	// 结果还不说明是被时间窗截掉的。
	now := time.Now().Unix()
	var timeline []MessageEvent
	anchorIndex := -1
	from := anchor.Time - int64(aroundWidenSteps[0].lookback/time.Second)
	through := anchor.Time + int64(aroundWidenSteps[0].lookahead/time.Second)
	for step := 0; ; step++ {
		loaded, err := t.timeline(ctx, from, through)
		if err != nil {
			return dianaChatHistoryResult{}, err
		}
		timeline = mergeSemanticReferenceHistory(loaded, []MessageEvent{anchor})
		anchorIndex = -1
		for index := range timeline {
			if strings.TrimSpace(timeline[index].MessageID) == messageID {
				anchorIndex = index
				break
			}
		}
		if anchorIndex < 0 {
			return dianaChatHistoryResult{}, fmt.Errorf("当前会话中无法定位消息 %s 的相邻记录", messageID)
		}
		// 窗口已经读到现在时，后面不够 after 条只是还没人说话，不用再放宽。
		enoughBefore := anchorIndex >= before || from <= 0
		enoughAfter := len(timeline)-anchorIndex-1 >= after || through >= now
		if enoughBefore && enoughAfter {
			break
		}
		// 哪一侧够了就不再往那边放宽，免得锚点是最早一条时把到现在的全部消息都读一遍。
		next := step + 1
		if !enoughBefore {
			from = 0
			if next < len(aroundWidenSteps) {
				from = anchor.Time - int64(aroundWidenSteps[next].lookback/time.Second)
			}
		}
		if !enoughAfter {
			through = max(now, anchor.Time)
			if next < len(aroundWidenSteps) {
				through = anchor.Time + int64(aroundWidenSteps[next].lookahead/time.Second)
			}
		}
	}
	left := anchorIndex - before
	if left < 0 {
		left = 0
	}
	right := anchorIndex + after + 1
	if right > len(timeline) {
		right = len(timeline)
	}
	items := t.items(ctx, timeline[left:right])
	return dianaChatHistoryResult{
		OK:              true,
		Action:          "around",
		Message:         "已从当前会话的本地持久化记录读取引用消息前后文。",
		AnchorMessageID: messageID,
		Items:           items,
		Total:           len(items),
	}, nil
}

// groupHistoryScoped 给 around、ids 和附件共用同一套跨群权限检查。
// 目标和当前会话相同时直接返回原工具，保留当前引用。
func (t *dianaChatHistoryTool) groupHistoryScoped(ctx context.Context, input map[string]any) (*dianaChatHistoryTool, error) {
	groupID := strings.TrimSpace(configToolString(input, "group_id"))
	if groupID == "" || groupID == t.event.GroupID {
		return t, nil
	}
	if err := t.crossGroupSearchError(ctx); err != nil {
		return nil, err
	}
	if !newCrossGroupReadGuard(ctx, t).allows(ctx, groupID) {
		return nil, fmt.Errorf("你不在群 %s 里，不能读取那个群的记录", groupID)
	}
	scoped := *t
	scoped.event.Kind = EventKindGroup
	scoped.event.GroupID = groupID
	scoped.event.MessageThreadID = ""
	scoped.event.tempSessionGroupID = ""
	scoped.event.replyHistory = nil
	scoped.event.replyHistoryLoaded = false
	scoped.event.Quoted = nil
	scoped.event.SemanticSourceMessageID = ""
	return &scoped, nil
}

// messagesByID 一次读出几条指定消息的原文。以前要看几条消息只能逐条 around，
// 每条一步、每步都要等模型想一遍。找的范围和 around 相同：当前会话，或 group_id
// 指定的群；当前群找不到时按 around 的规矩去允许的群里找。
func (t *dianaChatHistoryTool) messagesByID(ctx context.Context, input map[string]any, ids []string) (dianaChatHistoryResult, error) {
	if scoped, userID, err := t.privateChatScoped(ctx, input); err != nil {
		return dianaChatHistoryResult{}, err
	} else if userID != "" {
		result, err := scoped.messagesByID(ctx, input, ids)
		if err != nil {
			return result, err
		}
		return markPrivateChatResult(result, userID), nil
	}
	scoped, err := t.groupHistoryScoped(ctx, input)
	if err != nil {
		return dianaChatHistoryResult{}, err
	}
	var found []MessageEvent
	var missing []string
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if event, ok := scoped.runtime.findSemanticReferenceEvent(ctx, scoped.event, id); ok {
			found = append(found, event)
			continue
		}
		missing = append(missing, id)
	}
	return scoped.idsResult(ctx, found, missing), nil
}

func (t *dianaChatHistoryTool) idsResult(ctx context.Context, found []MessageEvent, missing []string) dianaChatHistoryResult {
	items := t.items(ctx, found)
	result := dianaChatHistoryResult{
		OK:      true,
		Action:  "ids",
		GroupID: t.event.GroupID,
		Message: "已读取指定消息的原文。",
		Items:   items,
		Total:   len(items),
	}
	if len(missing) > 0 {
		result.Message += "当前会话找不到：" + strings.Join(missing, "、") + "；来自跨对话检索的群消息要同时传它的 group_id，别人的私聊传 private_chat_user_id。"
	}
	return result
}

func (t *dianaChatHistoryTool) recent(ctx context.Context, input map[string]any) (dianaChatHistoryResult, error) {
	limit := chatHistoryCount(input, "limit", defaultChatHistoryLimit)
	t.runtime.mu.RLock()
	store := t.runtime.messageStore
	memory := append([]MessageEvent(nil), t.runtime.history[sessionKey(t.event)]...)
	t.runtime.mu.RUnlock()
	events := memory
	if store != nil {
		loadCtx, cancel := context.WithTimeout(ctx, chatHistoryLookupTimeout)
		stored, err := store.ListRecentMessageEvents(loadCtx, sessionKey(t.event), limit)
		cancel()
		if err != nil {
			return dianaChatHistoryResult{}, fmt.Errorf("读取当前会话最近记录失败: %w", err)
		}
		events = mergeMessageHistory(memory, stored, limit)
	} else if len(events) > limit {
		events = events[len(events)-limit:]
	}
	items := t.items(ctx, events)
	return dianaChatHistoryResult{
		OK:      true,
		Action:  "recent",
		GroupID: t.event.GroupID,
		Message: "已读取当前会话最近的本地聊天记录。",
		Items:   items,
		Total:   len(items),
		Limited: len(items) >= limit,
	}, nil
}

func (t *dianaChatHistoryTool) search(ctx context.Context, input map[string]any) (dianaChatHistoryResult, error) {
	if groupID := strings.TrimSpace(configToolString(input, "group_id")); groupID != "" {
		if scope := strings.TrimSpace(configToolString(input, "scope")); scope != "" && scope != "current" {
			return dianaChatHistoryResult{}, fmt.Errorf("指定 group_id 时 scope 必须为 current，不能同时使用 mixed 或 all")
		}
		if groupID != t.event.GroupID || t.event.Kind != EventKindGroup {
			if err := t.crossGroupSearchError(ctx); err != nil {
				return dianaChatHistoryResult{}, err
			}
			if !newCrossGroupReadGuard(ctx, t).allows(ctx, groupID) {
				return dianaChatHistoryResult{}, fmt.Errorf("你不在群 %s 里，不能读取那个群的记录", groupID)
			}
			scoped := *t
			scoped.event.Kind = EventKindGroup
			scoped.event.GroupID = groupID
			scoped.event.replyHistory = nil
			scoped.event.replyHistoryLoaded = false
			scoped.event.Quoted = nil
			scoped.event.SemanticSourceMessageID = ""
			return scoped.search(ctx, input)
		}
	}
	query := dropHistorySearchOperators(strings.TrimSpace(configToolString(input, "query")))
	senderInput := t.historySenderFilter(input)
	senderName := strings.TrimSpace(configToolString(input, "sender_name"))
	if query == "" && senderInput == "" && senderName == "" {
		if scope := strings.TrimSpace(configToolString(input, "scope")); scope != "" && scope != "current" {
			return dianaChatHistoryResult{}, fmt.Errorf("跨对话 search 必须提供 query、sender_user_id 或 sender_name；不能改查当前会话时间线")
		}
		result, err := t.window(ctx, input)
		result.Scope, result.GroupID = "current", t.event.GroupID
		return result, err
	}
	if len([]rune(query)) > 512 {
		return dianaChatHistoryResult{}, fmt.Errorf("检索关键词过长，请缩短至 512 字以内")
	}
	limit := chatHistoryCount(input, "limit", defaultChatHistoryLimit)
	order := firstNonEmpty(strings.TrimSpace(configToolString(input, "order")), "newest")
	if order != "newest" && order != "oldest" && order != "relevance" {
		return dianaChatHistoryResult{}, fmt.Errorf("order 必须是 newest、oldest 或 relevance")
	}
	if query == "" && order == "relevance" {
		order = "newest"
	}
	if order == "relevance" && configToolString(input, "cursor") != "" {
		return dianaChatHistoryResult{}, fmt.Errorf("相关性召回不能精确分页，请使用 oldest 或 newest")
	}
	t.runtime.mu.RLock()
	store := t.runtime.messageStore
	t.runtime.mu.RUnlock()
	searchStore, searchable := store.(MessageHistorySearchStore)
	scope := strings.TrimSpace(configToolString(input, "scope"))
	switch {
	case scope == "":
		scope = "current"
		if searchable && t.event.Kind == EventKindGroup && t.event.GroupID != "" &&
			strings.TrimSpace(configToolString(input, "group_id")) == "" && boolValue(t.runtime.effectiveConfigForEvent(t.event).CrossGroupMemoryEnabled, false) {
			scope = chatHistoryScopeMixed
		}
	case isChatHistoryScopeAll(scope):
		scope = chatHistoryScopeAll
	case scope == chatHistoryScopeMixed:
		if t.event.Kind != EventKindGroup || t.event.GroupID == "" {
			return dianaChatHistoryResult{}, fmt.Errorf("mixed 只用于群聊检索")
		}
	case scope != "current":
		return dianaChatHistoryResult{}, fmt.Errorf("scope 必须是 current、mixed 或 all")
	}
	mixed := scope == chatHistoryScopeMixed
	crossGroup := mixed || scope == chatHistoryScopeAll
	var view crossGroupView
	if crossGroup {
		if err := t.crossGroupSearchError(ctx); err != nil {
			return dianaChatHistoryResult{}, err
		}
		// 检索、按昵称找人和总数都只算提问人自己也在的群：以前只把命中的消息滤掉，
		// resolved_senders 和 total 照样把群外人的账号、发言条数带了出来。
		view = t.runtime.crossGroupVisibility(ctx, t.event)
	}
	visibleSessions := view.searchSessions(sessionKey(t.event))
	// 主人跨对话检索所有对话：群之外再加上全部私聊，以及他名下其他机器人（别的平台）
	// 的群和私聊。其他人只搜可见的群和当前对话。
	var extraPrefixes, otherBotPrefixes []string
	if scope == chatHistoryScopeAll && !view.restricted {
		otherBotPrefixes = t.runtime.ownedOtherBotHistoryPrefixes(t.event)
		extraPrefixes = append([]string{privateHistorySessionPrefix(t.event)}, otherBotPrefixes...)
	}
	senders, resolvedSenders, senderNote, err := t.resolveSearchSenders(ctx, senderInput, senderName, crossGroup, visibleSessions, extraPrefixes)
	if err != nil {
		return dianaChatHistoryResult{}, err
	}
	sender := strings.Join(senders, ",")
	from, through := t.resolveWindow(input)
	// 没给时间范围的检索查全部历史。原来 newest/relevance 默认只看 24 小时，
	// 问「前几天谁说过 X」时模型常不带 days，结果 0 条就回「没找到」
	// （生产 2026-11-05：「心海」7 天内 3 条、24 小时内 0 条）。
	if !hasChatHistoryTimeValue(input, "from_time") && intFromAny(input["days"]) <= 0 && intFromAny(input["hours"]) <= 0 {
		from = 0
	}
	// from_message_id/through_message_id 收窄到那两条消息的时间；以前按条件查时这两个
	// 参数被忽略，「从这条往后谁提过部署」查的是全部历史。
	from, through, err = t.narrowWindowByMessageIDs(ctx, input, from, through)
	if err != nil {
		return dianaChatHistoryResult{}, err
	}
	page := historySearchCursor{Version: 1, Scope: historySearchScope(sessionKey(t.event), query+"\x00"+sender, scope, order), From: from, Through: through}
	if cursor := configToolString(input, "cursor"); cursor != "" {
		decoded, err := decodeHistorySearchCursor(cursor)
		if err != nil || decoded.Scope != page.Scope {
			return dianaChatHistoryResult{}, fmt.Errorf("无效续查游标，必须保持会话、query、scope 和 order 相同")
		}
		page = decoded
	}
	if page.From > page.Through {
		return dianaChatHistoryResult{}, fmt.Errorf("起始时间不得晚于结束时间")
	}
	var matched []MessageEvent
	total := 0
	if searchable {
		loadCtx, cancel := context.WithTimeout(ctx, chatHistorySearchTimeout)
		var err error
		q := MessageHistorySearchQuery{
			Session: sessionKey(t.event), SessionPrefix: groupHistorySessionPrefix(t.event),
			Text: query, Terms: structuredMemorySearchTerms(query, 48),
			FromTime: page.From, ThroughTime: page.Through, Limit: limit,
			CrossSession: crossGroup, Sort: order, Offset: page.Offset, SenderUserIDs: senders,
			Sessions: visibleSessions, ExtraSessionPrefixes: extraPrefixes,
		}
		if mixed {
			matched, total, err = t.mixedGroupSearch(loadCtx, searchStore, q, page, view)
		} else {
			matched, total, err = searchStore.SearchMessageEvents(loadCtx, q)
		}
		cancel()
		if err != nil {
			return dianaChatHistoryResult{}, fmt.Errorf("检索持久化聊天记录失败: %w", err)
		}
	} else {
		if crossGroup {
			return dianaChatHistoryResult{}, fmt.Errorf("当前历史存储不支持跨对话检索")
		}
		timeline, err := t.timeline(ctx, page.From, page.Through)
		if err != nil {
			return dianaChatHistoryResult{}, err
		}
		sort.SliceStable(timeline, func(i, j int) bool {
			if timeline[i].Time == timeline[j].Time {
				if order == "oldest" {
					return timeline[i].MessageID < timeline[j].MessageID
				}
				return timeline[i].MessageID > timeline[j].MessageID
			}
			if order == "oldest" {
				return timeline[i].Time < timeline[j].Time
			}
			return timeline[i].Time > timeline[j].Time
		})
		for _, event := range timeline {
			if len(senders) > 0 && !containsTrimmed(senders, event.UserID) {
				continue
			}
			searchable := strings.Join([]string{event.MessageID, event.UserID, event.SenderNameOrID(), historyToolEventText(event), quotedPlainText(event.Quoted), t.runtime.messageImageDescriptionText(ctx, event)}, "\n")
			if !strings.Contains(strings.ToLower(searchable), strings.ToLower(query)) {
				continue
			}
			if total >= page.Offset && len(matched) < limit {
				matched = append(matched, event)
			}
			total++
		}
	}
	if order == "relevance" && !mixed {
		if semantic := t.runtime.semanticSearchEvents(ctx, t.event, query, MessageHistoryVectorQuery{
			FromTime: page.From, ThroughTime: page.Through, CrossSession: crossGroup, ExtraSessionPrefixes: extraPrefixes, Sessions: visibleSessions,
		}); len(semantic) > 0 {
			// 向量检索不认发言人条件，查某个人时把别人的话去掉。
			if len(senders) > 0 {
				semantic = slices.DeleteFunc(semantic, func(event MessageEvent) bool {
					return !containsTrimmed(senders, event.UserID)
				})
			}
			matched = mergeSearchResultsRRF(matched, semantic, limit)
			matched = t.expandSemanticConversationWindows(ctx, matched, semantic, page.From, page.Through, senders, crossGroup, limit)
			total = max(total, len(matched))
		}
	}
	label := "当前会话"
	if strings.TrimSpace(configToolString(input, "group_id")) != "" {
		label = "指定群"
	}
	if crossGroup {
		label = "同一机器人的所有群和当前对话"
		if len(extraPrefixes) > 0 {
			label = "同一机器人的所有群和私聊"
		}
		if len(otherBotPrefixes) > 0 {
			label = "你名下所有机器人（含其他平台）的群和私聊"
		}
		if view.restricted {
			// 关键词检索已限定在可见的群里，这里兜住语义检索混进来的候选。
			prefix := groupHistorySessionPrefix(t.event)
			kept := matched[:0:0]
			for _, event := range matched {
				groupID := strings.TrimSpace(event.GroupID)
				if groupID == "" || groupID == strings.TrimSpace(t.event.GroupID) || view.allowsSession(prefix+groupID) {
					kept = append(kept, event)
				}
			}
			if dropped := len(matched) - len(kept); dropped > 0 {
				total = max(len(kept), total-dropped)
			}
			matched = kept
			label = "你所在的各个群"
		}
	}
	items := t.items(ctx, matched)
	result := dianaChatHistoryResult{
		Scope: scope,
		OK:    true, Action: "search", Query: query, Order: order, Items: items, Total: total,
		Message: "已在" + label + "内按指定时间顺序进行关键词检索，返回命中消息原文。",
		Sender:  sender, ResolvedSenders: resolvedSenders,
		Window: chatHistoryWindowLabel(page.From, page.Through, profileLocation(t.event.ProfileID)), searchPage: &page,
		Guidance: "看前后文用 around，看图传 message_id；文本文件转 MD 加预览图直接用 send 的 files 传 message_id、as=markdown 和 preview=true；行首标了 [群 …] 的是别的群的消息，同时传那个 group_id；标了 [私聊 账号] 的是和该账号的私聊，不在当前对话里，传 private_chat_user_id；标了 [机器人 … ] 的是你名下其他机器人那边的消息，续读时再传 profile_id（取方括号里的第一项）。has_more=true 时继续使用 next_cursor，保持 query、scope、order 相同。search_complete 仅表示当前关键词与范围已枚举完，不等于事件事实完整；未核对原文和完整范围时只能说目前查到最早，不能断言最早就是。时间分页采用关键词匹配，不混入不具备完整总数的语义候选。",
	}
	if !crossGroup {
		result.GroupID = t.event.GroupID
	}
	if query == "" {
		result.Message = "已在" + label + "内按时间列出该账号的发言。"
	}
	if senderNote != "" {
		result.Message += senderNote
	}
	if order != "relevance" && len(uniqueLowerFields(query)) > 1 {
		result.Message += "多个词时先列同时含全部词的消息，再列只含部分词的，每档内按指定时间顺序。"
	}
	if order == "relevance" {
		result.searchPage = nil
		result.Limited = true
		result.Message = "已召回相关候选，关键词与可用语义结果按相关性融合；total 不是完整总数。"
		result.Guidance = "相关性召回不可穷尽，search_complete=false、total_is_exact=false；不要断言最早或没有更多。追溯起点改用 oldest 配合 all_time，按 next_cursor 继续；查看所选候选用 around。"
	}
	if mixed {
		result.Message += " 本群和其他可见群分别排序，按七三混排，不足互补。仅其他群标注群号，不能把别群的事当作本群经历，勿披露个人隐私。"
	}
	return result, nil
}

// expandSemanticConversationWindows 把语义命中的锚点消息扩展成闭合的对话窗口：
// 沿时间线向前后取同一会话 30 分钟静默边界内的相邻对话（前 2 条、后 3 条，单窗口不超过 800 字），
// 让「前一条提问、后一条回答」在一次相关性检索里成段返回，避免只拿到孤立半句话。
func (t *dianaChatHistoryTool) expandSemanticConversationWindows(
	ctx context.Context,
	matched []MessageEvent,
	semantic []MessageEvent,
	fromTime, throughTime int64,
	senders []string,
	crossGroup bool,
	limit int,
) []MessageEvent {
	if crossGroup || len(senders) > 0 || len(matched) == 0 || len(semantic) == 0 {
		return matched
	}
	semanticIDs := make(map[string]bool, len(semantic))
	for _, item := range semantic {
		if id := strings.TrimSpace(item.MessageID); id != "" {
			semanticIDs[id] = true
		}
	}
	expanded := make([]MessageEvent, 0, min(limit, len(matched)*3))
	seen := make(map[string]bool, len(matched)*3)
	appendEvent := func(event MessageEvent) {
		if limit > 0 && len(expanded) >= limit {
			return
		}
		id := strings.TrimSpace(event.MessageID)
		if id != "" {
			if seen[id] {
				return
			}
			seen[id] = true
		}
		expanded = append(expanded, event)
	}
	anchorsExpanded := 0
	for _, hit := range matched {
		hitID := strings.TrimSpace(hit.MessageID)
		if hitID == "" || !semanticIDs[hitID] || hit.Time <= 0 || anchorsExpanded >= semanticWindowMaxAnchors {
			appendEvent(hit)
			continue
		}
		windowFrom := max(fromTime, hit.Time-semanticWindowMaxGapSeconds)
		windowThrough := min(throughTime, hit.Time+semanticWindowMaxGapSeconds)
		timeline, err := t.timeline(ctx, windowFrom, windowThrough)
		if err != nil || len(timeline) <= 1 {
			appendEvent(hit)
			continue
		}
		anchorIndex := -1
		for idx := range timeline {
			if strings.TrimSpace(timeline[idx].MessageID) == hitID {
				anchorIndex = idx
				break
			}
		}
		if anchorIndex < 0 {
			appendEvent(hit)
			continue
		}
		anchorsExpanded++
		windowRunes := len([]rune(historyToolEventText(timeline[anchorIndex])))
		left := anchorIndex
		for step := 0; step < semanticWindowExpandBefore && left > 0; step++ {
			prev := timeline[left-1]
			curr := timeline[left]
			if prev.Time <= 0 || curr.Time <= 0 || curr.Time-prev.Time > semanticWindowMaxGapSeconds {
				break
			}
			runes := len([]rune(historyToolEventText(prev)))
			if windowRunes+runes > semanticWindowMaxRunes {
				break
			}
			windowRunes += runes
			left--
		}
		right := anchorIndex
		for step := 0; step < semanticWindowExpandAfter && right+1 < len(timeline); step++ {
			curr := timeline[right]
			next := timeline[right+1]
			if curr.Time <= 0 || next.Time <= 0 || next.Time-curr.Time > semanticWindowMaxGapSeconds {
				break
			}
			runes := len([]rune(historyToolEventText(next)))
			if windowRunes+runes > semanticWindowMaxRunes {
				break
			}
			windowRunes += runes
			right++
		}
		for idx := left; idx <= right; idx++ {
			appendEvent(timeline[idx])
		}
	}
	return expanded
}

// window 按时间段完整列出当前会话的消息。search 只能按关键词命中，回答
// 「总结昨天 12 点到 17 点」这类请求时没有关键词可用，需要的是整段记录。
//
// 排序照 order，默认 newest，和雨夹雪 tg_messages 默认 desc 一样。以前这里写死从旧
// 到新、静默忽略 newest：生产 2026-11-18「总结这周」按天传 newest，每天拿到的都是
// 零点后 5～10 分钟，最新的消息一条没看到。
func (t *dianaChatHistoryTool) window(ctx context.Context, input map[string]any) (dianaChatHistoryResult, error) {
	order := firstNonEmpty(strings.TrimSpace(configToolString(input, "order")), "newest")
	switch order {
	case "relevance":
		// 没有关键词时没有相关性可言，和 search 一样退回 newest。
		order = "newest"
	case "newest", "oldest":
	default:
		return dianaChatHistoryResult{}, fmt.Errorf("order 必须是 newest、oldest 或 relevance")
	}
	fromTime, throughTime := t.resolveWindow(input)
	fromMsgID := strings.TrimSpace(configToolString(input, "from_message_id"))
	throughMsgID := strings.TrimSpace(configToolString(input, "through_message_id"))
	if fromMsgID != "" {
		anchor, found := t.runtime.findSemanticReferenceEvent(ctx, t.event, fromMsgID)
		if !found {
			return dianaChatHistoryResult{}, fmt.Errorf("当前会话中找不到起始消息 %s（可能早于入库时间或属于其他会话）", fromMsgID)
		}
		if anchor.Time > 0 {
			fromTime = anchor.Time
		}
	}
	if throughMsgID != "" {
		anchor, found := t.runtime.findSemanticReferenceEvent(ctx, t.event, throughMsgID)
		if !found {
			return dianaChatHistoryResult{}, fmt.Errorf("当前会话中找不到结束消息 %s（可能早于入库时间或属于其他会话）", throughMsgID)
		}
		if anchor.Time > 0 {
			throughTime = anchor.Time
		}
	}
	page := historySearchCursor{Version: 1, Scope: historySearchScope(sessionKey(t.event), "", "range", order), From: fromTime, Through: throughTime}
	if token := configToolString(input, "cursor"); token != "" {
		decoded, err := decodeHistorySearchCursor(token)
		if err != nil || decoded.Scope != page.Scope {
			return dianaChatHistoryResult{}, fmt.Errorf("无效时间线游标，续读时 order 要和上一页相同")
		}
		page = decoded
	}
	if page.From > page.Through {
		return dianaChatHistoryResult{}, fmt.Errorf("起始时间不得晚于结束时间")
	}
	limit := chatHistoryCount(input, "limit", defaultChatHistoryLimit)
	timeline, err := t.timeline(ctx, page.From, page.Through)
	if err != nil {
		return dianaChatHistoryResult{}, err
	}
	if fromMsgID != "" {
		for idx := range timeline {
			if strings.TrimSpace(timeline[idx].MessageID) == fromMsgID {
				timeline = timeline[idx:]
				break
			}
		}
	}
	if throughMsgID != "" {
		for idx := len(timeline) - 1; idx >= 0; idx-- {
			if strings.TrimSpace(timeline[idx].MessageID) == throughMsgID {
				timeline = timeline[:idx+1]
				break
			}
		}
	}
	items := t.items(ctx, timeline)
	message := "已按时间从新到旧读取本地记录，最新的在前；是否读完以 has_more 为准。"
	var times []int64
	if order == "newest" {
		slices.Reverse(items)
	} else {
		// next_from_time 只对从旧到新读有意义：从新到旧续读用 next_cursor。
		times = make([]int64, len(items))
		for i := range items {
			times[i] = items[i].Time
		}
		message = "已按时间从旧到新读取本地记录；是否读完以 has_more 为准。"
	}
	total := len(items)
	start := min(page.Offset, total)
	items = items[start:min(start+limit, total)]
	if total == 0 {
		message = "这个时间段在本地记录里没有消息，可能当时没人说话，或机器人那会儿不在这个会话里；不要凭空编造内容。"
	}
	return dianaChatHistoryResult{
		OK: true, Action: "range", GroupID: t.event.GroupID, Order: order, Items: items, Total: total,
		Window: chatHistoryWindowLabel(page.From, page.Through, profileLocation(t.event.ProfileID)), searchPage: &page, rangeTimes: times,
		Message:  message,
		Guidance: "有 next_cursor 时使用 range 和 cursor 续查，游标固定时间范围且不会跳过同一秒的消息。next_from_time 仅在时间边界无重复时提供。has_more=true 时还没读完，不得当成完整时段总结，也不得据此断言没有其他记录。",
	}, nil
}

// narrowWindowByMessageIDs 把时间窗收窄到 from_message_id 到 through_message_id 之间，
// 消息在当前会话（或 group_id 指定的群）里找不到时报错，不静默忽略。
func (t *dianaChatHistoryTool) narrowWindowByMessageIDs(ctx context.Context, input map[string]any, from, through int64) (int64, int64, error) {
	for _, bound := range []struct {
		key, label string
		start      bool
	}{{"from_message_id", "起始", true}, {"through_message_id", "结束", false}} {
		id := strings.TrimSpace(configToolString(input, bound.key))
		if id == "" {
			continue
		}
		anchor, found := t.runtime.findSemanticReferenceEvent(ctx, t.event, id)
		if !found {
			return 0, 0, fmt.Errorf("当前会话中找不到%s消息 %s（可能早于入库时间或属于其他会话；其他群的消息要同时传 group_id）", bound.label, id)
		}
		if anchor.Time <= 0 {
			continue
		}
		if bound.start {
			from = max(from, anchor.Time)
		} else {
			through = min(through, anchor.Time)
		}
	}
	return from, through, nil
}

// resolveWindow 解析检索时间窗。from_time、through_time 既收 Unix 秒也收本地
// 时间字符串——让模型把「昨天 12 点」直接写成字面时间，比让它算时间戳稳。
func (t *dianaChatHistoryTool) resolveWindow(input map[string]any) (fromTime, throughTime int64) {
	throughTime = t.event.Time
	if throughTime <= 0 {
		throughTime = time.Now().Unix()
	}
	if value, dateOnly, ok := chatHistoryTimeValue(input, "through_time", profileLocation(t.event.ProfileID)); ok {
		throughTime = value
		if dateOnly {
			// 只给日期时按整天算，否则「through=昨天」会截在零点。
			throughTime += int64(24*time.Hour/time.Second) - 1
		}
	}
	switch {
	case chatHistoryBool(input, "all_time"):
		fromTime = 0
	case hasChatHistoryTimeValue(input, "from_time"):
		value, _, _ := chatHistoryTimeValue(input, "from_time", profileLocation(t.event.ProfileID))
		fromTime = value
	case intFromAny(input["days"]) > 0:
		days := min(chatHistoryCount(input, "days", 1), maximumChatHistorySearchHours/24)
		fromTime = throughTime - int64(time.Duration(days)*24*time.Hour/time.Second)
	default:
		hours := min(chatHistoryCount(input, "hours", defaultChatHistorySearchHours), maximumChatHistorySearchHours)
		fromTime = throughTime - int64(time.Duration(hours)*time.Hour/time.Second)
	}
	if fromTime < 0 {
		fromTime = 0
	}
	return fromTime, throughTime
}

var chatHistoryTimeLayouts = []struct {
	layout   string
	dateOnly bool
}{
	{"2006-01-02 15:04:05", false},
	{"2006-01-02T15:04:05", false},
	{"2006-01-02 15:04", false},
	{"2006-01-02T15:04", false},
	{"2006/01/02 15:04", false},
	{"2006-01-02", true},
	{"2006/01/02", true},
}

func hasChatHistoryTimeValue(input map[string]any, key string) bool {
	_, _, ok := chatHistoryTimeValue(input, key, time.UTC)
	return ok
}

// chatHistoryTimeValue 把 Unix 秒或本地时间字符串解析成时间戳。不带时区的字面时间
// 按 location（机器人时区）理解，和历史行上标的时间同一个时区。
func chatHistoryTimeValue(input map[string]any, key string, location *time.Location) (value int64, dateOnly, ok bool) {
	raw, exists := input[key]
	if !exists || raw == nil {
		return 0, false, false
	}
	if text, isText := raw.(string); isText {
		text = strings.TrimSpace(text)
		if text == "" {
			return 0, false, false
		}
		if seconds, err := strconv.ParseInt(text, 10, 64); err == nil && seconds > 0 {
			return seconds, false, true
		}
		if parsed, err := time.Parse(time.RFC3339, text); err == nil {
			return parsed.Unix(), false, true
		}
		for _, candidate := range chatHistoryTimeLayouts {
			if parsed, err := time.ParseInLocation(candidate.layout, text, location); err == nil {
				return parsed.Unix(), candidate.dateOnly, true
			}
		}
		return 0, false, false
	}
	if seconds := intFromAny(raw); seconds > 0 {
		return int64(seconds), false, true
	}
	return 0, false, false
}

func chatHistoryWindowLabel(fromTime, throughTime int64, location *time.Location) string {
	layout := "2006-01-02 15:04:05"
	from := "最早"
	if fromTime > 0 {
		from = time.Unix(fromTime, 0).In(location).Format(layout)
	}
	return from + " ~ " + time.Unix(throughTime, 0).In(location).Format(layout)
}

func (t *dianaChatHistoryTool) timeline(ctx context.Context, fromTime, throughTime int64) ([]MessageEvent, error) {
	if fromTime < 0 {
		fromTime = 0
	}
	t.runtime.mu.RLock()
	store := t.runtime.messageStore
	memory := append([]MessageEvent(nil), t.runtime.history[sessionKey(t.event)]...)
	t.runtime.mu.RUnlock()
	filteredMemory := make([]MessageEvent, 0, len(memory))
	for _, event := range memory {
		if event.Kind == EventKindNotice || (event.Time > 0 && (event.Time < fromTime || event.Time > throughTime)) {
			continue
		}
		filteredMemory = append(filteredMemory, event)
	}
	if timelineStore, ok := store.(MessageTimelineStore); ok {
		loadCtx, cancel := context.WithTimeout(ctx, chatHistoryLookupTimeout)
		stored, err := timelineStore.ListMessageEventsBetween(loadCtx, sessionKey(t.event), fromTime, throughTime)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("读取当前会话持久化时间线失败: %w", err)
		}
		return mergeSemanticReferenceHistory(stored, filteredMemory), nil
	}
	return mergeSemanticReferenceHistory(filteredMemory), nil
}

// chatHistoryCount 读模型给的条数，不设上限：要多少给多少，装不下单次结果的
// 部分按整条分页（见 marshalHistoryResultPage）。没给或给了非正数时用默认值。
func chatHistoryCount(input map[string]any, key string, fallback int) int {
	if value := intFromAny(input[key]); value > 0 {
		return value
	}
	return fallback
}

// chatHistoryNonNegative 和 chatHistoryCount 一样不设上限，但允许 0（around 只看一侧）。
func chatHistoryNonNegative(input map[string]any, key string, fallback int) int {
	raw, exists := input[key]
	if !exists {
		return fallback
	}
	return max(0, intFromAny(raw))
}

func chatHistoryBool(input map[string]any, key string) bool {
	return toolInputBool(input, key)
}

func (t *dianaChatHistoryTool) items(ctx context.Context, events []MessageEvent) []dianaChatHistoryItem {
	items := make([]dianaChatHistoryItem, 0, len(events))
	cfg := t.runtime.effectiveConfigForEvent(t.event)
	cfg.BotAccount = firstNonEmpty(cfg.BotAccount, t.event.SelfID)
	plainSkipped := t.runtime.contextImagesStayUndescribed(ctx, cfg)
	resolveAt := t.runtime.atMentionNameResolver(ctx, t.event, events...)
	// 账号写进了行内的「昵称（账号）」，不再是隐私代理按 JSON 键认得出的 sender_user_id；
	// 和召回的早先历史一样（renderEarlierHistoryRecall），读到的每条都先登记进本轮 scope，
	// 发给模型前账号、群号和消息号才会换成别名。
	scope := identityPrivacyScopeFromContext(ctx)
	for _, event := range events {
		if event.Kind == EventKindNotice {
			continue
		}
		if scope != nil {
			scope.registerEvent(event)
		}
		event = applyAtMentionNames(event, resolveAt)
		item := chatHistoryItem(event, cfg)
		if event.Kind == EventKindPrivate && sessionKey(event) != sessionKey(t.event) {
			item.PrivateChatUserID = strings.TrimSpace(event.UserID)
		}
		if namespace := strings.TrimSpace(event.ContextNamespace); namespace != "" && namespace != strings.TrimSpace(t.event.ContextNamespace) {
			item.BotProfileID, item.BotPlatform = namespace, NormalizePlatformID(event.Platform)
		}
		if item.ImageCount > 0 {
			item.ImageDescriptions = t.runtime.historyImageCachedSegmentDescriptions(ctx, event.Segments)
		}
		if item.QuotedImageCount > 0 && event.Quoted != nil {
			item.QuotedImageDescriptions = t.runtime.historyImageCachedSegmentDescriptions(ctx, event.Quoted.Segments)
		}
		if plainSkipped {
			// 只是列出来，没打开看；要看哪张再按 message_id 取。
			event = withoutPlainImages(event)
		}
		t.runtime.enqueueHistoryImageDescriptionsNow(event)
		items = append(items, item)
	}
	return items
}

func chatHistoryItem(event MessageEvent, configs ...BotConfig) dianaChatHistoryItem {
	sender := event
	sender.UserID = historySenderUserID(event, configs...)
	item := dianaChatHistoryItem{
		MessageID:    event.MessageID,
		Time:         event.Time,
		Sender:       sender.SenderNameOrID(),
		SenderUserID: sender.UserID,
		SenderRole:   historySenderRole(event, configs...),
		Text:         historyChatlunaTags(strings.TrimSpace(historyToolEventText(event))), // @ 和引用和「# 最近消息」一样写成 <at>、<quote> 标签
		GroupID:      strings.TrimSpace(event.GroupID),
	}
	if item.SenderRole == "bot" {
		item.Text = cleanStickerHistory(item.Text)
	}
	if event.Time > 0 {
		item.LocalTime = time.Unix(event.Time, 0).In(profileLocation(event.ProfileID)).Format("2006-01-02 15:04:05 -07:00")
	}
	item.OperatorRole = strings.TrimSpace(event.OperatorRole)
	if event.OriginalTime > 0 {
		item.OriginalTime = event.OriginalTime
		item.OriginalLocalTime = time.Unix(event.OriginalTime, 0).In(profileLocation(event.ProfileID)).Format("2006-01-02 15:04:05 -07:00")
	}
	if strings.EqualFold(item.OperatorRole, telegramRecallProbeOperatorRole) {
		item.DiscoveredAt = event.Time
		item.DiscoveredLocalTime = item.LocalTime
		item.TimeSemantics = "event_time_is_probe_discovery_time"
		item.Status = "unavailable_at_probe"
	}
	for _, segment := range event.Segments {
		switch segment.Type {
		case "text":
			if strings.TrimSpace(segment.Data["text"]) != "" {
				item.ContentTypes = appendUniqueStrings(item.ContentTypes, "text")
			}
		case "image":
			if segment.Data["source_type"] != "video_frame" {
				item.ImageCount++
				item.ContentTypes = appendUniqueStrings(item.ContentTypes, "image")
			}
		case "video":
			item.VideoCount++
			item.ContentTypes = appendUniqueStrings(item.ContentTypes, "video")
		case "file":
			if videoFileSegment(segment) {
				item.VideoCount++
				item.ContentTypes = appendUniqueStrings(item.ContentTypes, "video")
			} else {
				item.FileCount++
				item.ContentTypes = appendUniqueStrings(item.ContentTypes, "file")
				// 只用平台给的文件名：OneBot 的 file 字段常是哈希或文件 ID，拿来顶替会误导模型。
				// 转图和交付文件可直接用消息 ID，不把正文送入模型。
				item.FileNames = append(item.FileNames, firstNonEmpty(strings.TrimSpace(segment.Data["name"]), strings.TrimSpace(segment.Data["filename"]), "未命名文件"))
			}
		case "forward":
			item.ContentTypes = appendUniqueStrings(item.ContentTypes, "forward")
		}
	}
	if event.Quoted != nil {
		item.QuotedMessageID = strings.TrimSpace(event.Quoted.MessageID)
		item.QuotedSender = strings.TrimSpace(firstNonEmpty(event.Quoted.SenderName, event.Quoted.UserID))
		item.QuotedSenderUserID = strings.TrimSpace(event.Quoted.UserID)
		item.QuotedSenderRole = historySenderRole(quotedHistoryIdentityEvent(event), configs...)
		item.QuotedText = historyChatlunaTags(strings.TrimSpace(historyToolQuotedText(event.Quoted)))
		for _, segment := range event.Quoted.Segments {
			if recallStillImageSegment(segment) {
				item.QuotedImageCount++
			}
		}
	}
	sort.Strings(item.ContentTypes)
	return item
}

// crossGroupSearchError 判断这一轮能不能检索其他群，不能时给出准确的原因。
//
// 检索范围是这个机器人所在的全部群。私聊以前一律拒绝：任何人私聊都能搜的话，陌生人
// 就能翻自己不在的群。但主人本来就看得到全部配置和工具，把他也挡在外面没有意义。
//
// 旧报错把「跨群记忆没开」和「当前不是群聊」并成了一句，模型只能照着说「还没开」——
// 主人在后台早就开了开关，机器人还一口咬定没开。两个原因现在分开报。
func (t *dianaChatHistoryTool) crossGroupSearchError(ctx context.Context) error {
	cfg := t.runtime.effectiveConfigForEvent(t.event)
	if !boolValue(cfg.CrossGroupMemoryEnabled, false) {
		if t.runtime.relationshipPolicy(ctx, t.event).Owner {
			return fmt.Errorf("跨群记忆未开启，不能检索其他群；主人查看名下各机器人的活跃群与私聊用 operation=sessions，读某个群或私聊带 profile_id 和 group_id/private_chat_user_id")
		}
		return fmt.Errorf("跨群记忆未开启，不能检索其他群")
	}
	switch t.event.Kind {
	case EventKindGroup:
		return nil
	case EventKindPrivate:
		if t.runtime.relationshipPolicy(ctx, t.event).Owner {
			return nil
		}
		return fmt.Errorf("私聊里只有机器人主人能检索其他群；跨群记忆本身已开启")
	}
	return fmt.Errorf("当前会话类型不支持检索其他群")
}

// crossGroupReadGuard 决定跨群检索能读哪些群。
//
// 检索范围是这个机器人所在的全部群。主人本来就能看全部配置和记录，不受限制；其他人
// 只能读自己也在的群，否则群成员就能翻自己不在的群。成员身份用群成员接口核实，
// 和跨群上下文自动带入时核对原发言者是同一个口径。
type crossGroupReadGuard struct {
	tool    *dianaChatHistoryTool
	owner   bool
	checked map[string]bool
}

func newCrossGroupReadGuard(ctx context.Context, t *dianaChatHistoryTool) *crossGroupReadGuard {
	return &crossGroupReadGuard{tool: t, owner: t.runtime.relationshipPolicy(ctx, t.event).Owner, checked: map[string]bool{}}
}

func (g *crossGroupReadGuard) allows(ctx context.Context, groupID string) bool {
	groupID = strings.TrimSpace(groupID)
	if g.owner || groupID == "" || (g.tool.event.Kind == EventKindGroup && groupID == strings.TrimSpace(g.tool.event.GroupID)) {
		return true
	}
	if allowed, ok := g.checked[groupID]; ok {
		return allowed
	}
	requester := strings.TrimSpace(g.tool.event.UserID)
	allowed := false
	if requester != "" {
		member, err := g.tool.runtime.getGroupMemberInfoForEvent(ctx, g.tool.event, groupID, requester)
		allowed = err == nil && strings.TrimSpace(member.UserID) == requester
	}
	g.checked[groupID] = allowed
	return allowed
}

// aroundInOtherGroup 在这个机器人所在的其他群里找当前会话里没有的消息，找到就读它的
// 前后文。located=false 表示没找到或没有跨群权限，调用方按原来的报错处理。
func (t *dianaChatHistoryTool) aroundInOtherGroup(ctx context.Context, input map[string]any, messageID string) (dianaChatHistoryResult, bool, error) {
	if t.crossGroupSearchError(ctx) != nil {
		return dianaChatHistoryResult{}, false, nil
	}
	guard := newCrossGroupReadGuard(ctx, t)
	groups := slices.DeleteFunc(t.runtime.groupsContainingMessage(ctx, t.event, messageID), func(groupID string) bool {
		return !guard.allows(ctx, groupID)
	})
	switch len(groups) {
	case 0:
		return dianaChatHistoryResult{}, false, nil
	case 1:
	default:
		return dianaChatHistoryResult{}, true, fmt.Errorf("消息 %s 在多个群里都有记录（group_id：%s），请从检索结果里取这条命中的 group_id 一起传给 around", messageID, strings.Join(groups, "、"))
	}
	scopedInput := make(map[string]any, len(input)+1)
	for key, value := range input {
		scopedInput[key] = value
	}
	scopedInput["group_id"] = groups[0]
	result, err := t.around(ctx, scopedInput)
	if err != nil {
		return result, true, err
	}
	result.Message = fmt.Sprintf("消息 %s 不在当前会话，是群 %s 里的消息，已读取它在那个群里的前后文。", messageID, groups[0])
	for index := range result.Items {
		if result.Items[index].GroupID == "" {
			result.Items[index].GroupID = groups[0]
		}
	}
	return result, true, nil
}

// privateChatScoped 让主人读别人和机器人的私聊：传了 private_chat_user_id 时，把会话换成
// 和那个账号的私聊。主人有全部权限，不受跨群记忆开关和共同群限制；其他人一律拒绝。
// 返回的 userID 为空表示不用换（没传，或者就是当前这个私聊）。
func (t *dianaChatHistoryTool) privateChatScoped(ctx context.Context, input map[string]any) (*dianaChatHistoryTool, string, error) {
	userID := strings.TrimSpace(configToolString(input, "private_chat_user_id"))
	if userID == "" || (t.event.Kind == EventKindPrivate && userID == strings.TrimSpace(t.event.UserID)) {
		return t, "", nil
	}
	if strings.TrimSpace(configToolString(input, "group_id")) != "" {
		return nil, "", fmt.Errorf("group_id 和 private_chat_user_id 只能传一个")
	}
	if !t.runtime.relationshipPolicy(ctx, t.event).Owner {
		return nil, "", fmt.Errorf("只有机器人主人能读别人的私聊")
	}
	scoped := *t
	scoped.event.Kind = EventKindPrivate
	scoped.event.GroupID = ""
	scoped.event.MessageThreadID = ""
	scoped.event.tempSessionGroupID = ""
	scoped.event.UserID = userID
	scoped.event.replyHistory = nil
	scoped.event.replyHistoryLoaded = false
	scoped.event.Quoted = nil
	scoped.event.SemanticSourceMessageID = ""
	return &scoped, userID, nil
}

// markPrivateChatResult 给读自别人私聊的结果标上对方账号，说明不在当前对话里。
func markPrivateChatResult(result dianaChatHistoryResult, userID string) dianaChatHistoryResult {
	result.GroupID = ""
	result.Message = strings.TrimSpace("以下是和账号 " + userID + " 的私聊记录，不在当前对话里。" + result.Message)
	for index := range result.Items {
		result.Items[index].PrivateChatUserID = userID
	}
	return result
}

// aroundInOtherPrivateChat 是主人版的 aroundInOtherGroup：当前会话和群里都找不到时，
// 去别人和机器人的私聊里找这条消息，找到就读它的前后文。
func (t *dianaChatHistoryTool) aroundInOtherPrivateChat(ctx context.Context, input map[string]any, messageID string) (dianaChatHistoryResult, bool, error) {
	if !t.runtime.relationshipPolicy(ctx, t.event).Owner {
		return dianaChatHistoryResult{}, false, nil
	}
	users := t.runtime.privateChatsContainingMessage(ctx, t.event, messageID)
	switch len(users) {
	case 0:
		return dianaChatHistoryResult{}, false, nil
	case 1:
	default:
		return dianaChatHistoryResult{}, true, fmt.Errorf("消息 %s 在多个私聊里都有记录（private_chat_user_id：%s），请从检索结果里取这条命中的 private_chat_user_id 一起传给 around", messageID, strings.Join(users, "、"))
	}
	scopedInput := make(map[string]any, len(input)+1)
	for key, value := range input {
		scopedInput[key] = value
	}
	scopedInput["private_chat_user_id"] = users[0]
	result, err := t.around(ctx, scopedInput)
	return result, true, err
}

// privateChatsContainingMessage 返回当前会话以外、含有这条消息的私聊对方账号（已排序）。
// 只查存储：私聊记录只有主人能跨会话读，调用方先核对主人身份。
func (r *Runtime) privateChatsContainingMessage(ctx context.Context, event MessageEvent, messageID string) []string {
	r.mu.RLock()
	lookup, _ := r.messageStore.(MessageEventPrefixLookupStore)
	r.mu.RUnlock()
	if lookup == nil {
		return nil
	}
	prefix := privateHistorySessionPrefix(event)
	loadCtx, cancel := context.WithTimeout(ctx, chatHistoryLookupTimeout)
	events, err := lookup.FindMessageEventsBySessionPrefix(loadCtx, prefix, messageID, 5)
	cancel()
	if err != nil {
		return nil
	}
	current := sessionKey(event)
	var users []string
	for _, candidate := range events {
		if candidate.Session == current {
			continue
		}
		if userID := strings.TrimPrefix(candidate.Session, prefix); userID != "" && !slices.Contains(users, userID) {
			users = append(users, userID)
		}
	}
	sort.Strings(users)
	return users
}

// findMessageOutsideSession 在当前会话以外按 around 的同一口径找一条消息：开了跨群记忆
// 时找请求者也在的群（主人不限），主人还找别人和机器人的私聊。取媒体、存附件、复用
// Telegram 原图都只认当前会话的话，scope=all 检索到的群消息能读能引用却拿不到附件：
// 12-06 生产 Telegram 主人私聊让找群里发过的两份提示词文件，搜到了，media 两种取法和
// download 都报「当前会话找不到」。同号消息落在多个会话里时不猜，按没找到处理。
func (r *Runtime) findMessageOutsideSession(ctx context.Context, event MessageEvent, messageID string) (MessageEvent, bool) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return MessageEvent{}, false
	}
	tool := newDianaChatHistoryTool(r, event)
	var candidates []MessageEvent
	if tool.crossGroupSearchError(ctx) == nil {
		guard := newCrossGroupReadGuard(ctx, tool)
		for _, groupID := range r.groupsContainingMessage(ctx, event, messageID) {
			if !guard.allows(ctx, groupID) {
				continue
			}
			scoped := event
			scoped.Kind = EventKindGroup
			scoped.GroupID = groupID
			scoped.MessageThreadID = ""
			scoped.tempSessionGroupID = ""
			if found, ok := r.findSemanticReferenceEvent(ctx, scoped, messageID); ok {
				candidates = append(candidates, found)
			}
		}
	}
	if r.relationshipPolicy(ctx, event).Owner {
		for _, userID := range r.privateChatsContainingMessage(ctx, event, messageID) {
			scoped := event
			scoped.Kind = EventKindPrivate
			scoped.GroupID = ""
			scoped.MessageThreadID = ""
			scoped.tempSessionGroupID = ""
			scoped.UserID = userID
			if found, ok := r.findSemanticReferenceEvent(ctx, scoped, messageID); ok {
				candidates = append(candidates, found)
			}
		}
	}
	if len(candidates) != 1 {
		return MessageEvent{}, false
	}
	return candidates[0], true
}

// groupsContainingMessage 返回同一机器人命名空间下、当前会话以外含有这条消息的群。
func (r *Runtime) groupsContainingMessage(ctx context.Context, event MessageEvent, messageID string) []string {
	prefix := groupHistorySessionPrefix(event)
	current := sessionKey(event)
	found := map[string]bool{}
	var groups []string
	add := func(candidate MessageEvent, session string) {
		if session == current || !strings.HasPrefix(session, prefix) {
			return
		}
		groupID := strings.TrimSpace(candidate.GroupID)
		if groupID == "" {
			groupID = strings.TrimPrefix(session, prefix)
		}
		if groupID == "" || groupID == strings.TrimSpace(event.GroupID) || found[groupID] {
			return
		}
		found[groupID] = true
		groups = append(groups, groupID)
	}
	r.mu.RLock()
	for session, history := range r.history {
		if !strings.HasPrefix(session, prefix) || session == current {
			continue
		}
		for index := len(history) - 1; index >= 0; index-- {
			if history[index].MessageID == messageID {
				add(history[index], session)
				break
			}
		}
	}
	store := r.messageStore
	r.mu.RUnlock()
	if lookup, ok := store.(MessageEventPrefixLookupStore); ok {
		loadCtx, cancel := context.WithTimeout(ctx, chatHistoryLookupTimeout)
		events, err := lookup.FindMessageEventsBySessionPrefix(loadCtx, prefix, messageID, 5)
		cancel()
		if err == nil {
			for _, candidate := range events {
				add(candidate.Event, candidate.Session)
			}
		}
	}
	sort.Strings(groups)
	return groups
}

func groupHistorySessionPrefix(event MessageEvent) string {
	prefix := strings.TrimSpace(event.ContextNamespace)
	if prefix != "" {
		prefix += ":"
	}
	return prefix + "group:"
}

// privateHistorySessionPrefix 是同一命名空间下私聊会话键的前缀，见 sessionKey。
func privateHistorySessionPrefix(event MessageEvent) string {
	prefix := strings.TrimSpace(event.ContextNamespace)
	if prefix != "" {
		prefix += ":"
	}
	return prefix + "private:"
}

func historyToolEventText(event MessageEvent) string {
	text := strings.TrimSpace(PlainText(event.Segments))
	if hasImageSegment(event.Segments) {
		text = rawMessageWithoutImagePlaceholders(text)
	}
	if text != "" {
		return text
	}
	labels := make([]string, 0, 4)
	for _, segment := range event.Segments {
		switch segment.Type {
		case "video":
			labels = appendUniqueStrings(labels, mediaTagVideo)
		case "file":
			labels = appendUniqueStrings(labels, mediaTagFile)
		case "forward":
			labels = appendUniqueStrings(labels, mediaTagForward)
		}
	}
	if len(labels) > 0 {
		return strings.Join(labels, " ")
	}
	if hasImageSegment(event.Segments) {
		return ""
	}
	return rawMessagePlainText(event.RawMessage)
}

func historyToolQuotedText(quoted *QuotedMessage) string {
	if quoted == nil {
		return ""
	}
	text := strings.TrimSpace(PlainText(quoted.Segments))
	if hasImageSegment(quoted.Segments) {
		text = rawMessageWithoutImagePlaceholders(text)
	}
	if text != "" {
		return text
	}
	for _, segment := range quoted.Segments {
		switch segment.Type {
		case "video":
			return mediaTagVideo
		case "file":
			return mediaTagFile
		case "forward":
			return mediaTagForward
		}
	}
	if hasImageSegment(quoted.Segments) {
		return ""
	}
	return rawMessagePlainText(quoted.RawMessage)
}

func truncateChatHistoryText(text string, limit int) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if limit <= 0 || len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "..."
}

// chatHistoryScopeAll 是跨对话检索：本机器人全部可见的群，加上当前这个对话；主人还含全部私聊。
// 以前叫 all_groups，只搜群会话，私聊里查自己在这个私聊说过的话反而搜不到
// （生产 2026-12-05：私聊让记住的理发师号码，跨群检索只命中了群里的两次追问）。
const chatHistoryScopeAll = "all"

// isChatHistoryScopeAll 也认旧写法：聊天上下文和记忆里还留着 scope=all_groups 的调用。
func isChatHistoryScopeAll(scope string) bool {
	switch scope {
	case chatHistoryScopeAll, "all_groups", "cross_group", "groups":
		return true
	}
	return false
}

// chatHistoryIDNotice 跟着每个结果一起回去。系统提示词里已经有同样的规则，
// 但模型是在读完这份结果、手里正攥着一串 message_id 的时候动笔的，就近再说
// 一遍比隔着几千 token 的规则管用。
// chatHistoryIDNotice 说明 messages 的行格式，和主上下文的群聊记录同一套写法与身份说明。
const chatHistoryIDNotice = "messages 每行是“[月-日 时:分:秒 #message_id] 昵称（账号）: 内容”，↪ 后是它引用的那条；<sticker ref=…/> 是前面带过描述的同一张表情包；message_id 只用于继续调用历史工具，不得写进给用户的回复；指认某条消息时用时间、发送者和内容描述。" + historyPromptIdentityNotice

// chatHistoryQuoteNotice 在禁令之外给出真正该做的动作：把那条消息引用出来。
// 平台只能引用当前会话里的消息：私聊里引用跨对话搜到的群消息，出站时查不到就被丢掉，
// 用户只看到一段没有引用框的正文（12-05 私聊「引用那条消息」）。所以要写明跨会话
// 引用不了，改用文字说清。
const chatHistoryQuoteNotice = "要让用户直接定位到当前会话里的某条消息，在回复最开头写 " + replyMarkerPrefix + "该消息的 message_id" + replyMarkerSuffix + "，客户端会渲染成引用框。只能引用当前会话里的消息：从别的群或私聊查到的消息引用不了，写了也会被丢掉，改用时间、发送者和内容说清是哪条；对方要你引用这种消息时，直说它不在这个会话里、引用不了。"

const chatHistoryEvidenceNotice = " 历史里的机器人回复只证明机器人说过这些话，不是其中人物资料、统计或已执行操作的独立证据；需要回查原始消息或工具结果，不能用旧回答给旧回答作证。"

// idNotice 按本会话的引用配置决定提醒内容：引用被关掉时只留禁令，不教一个
// 注定会被丢掉的动作。
func (t *dianaChatHistoryTool) idNotice() string {
	if t == nil || t.runtime == nil {
		return chatHistoryIDNotice + chatHistoryEvidenceNotice
	}
	if replyReferenceMode(t.runtime.effectiveConfigForEvent(t.event)) != ReplyDecorationAuto {
		return chatHistoryIDNotice + chatHistoryEvidenceNotice
	}
	return chatHistoryIDNotice + chatHistoryEvidenceNotice + " " + chatHistoryQuoteNotice
}

// marshalResult 序列化一页结果；发起查询的群记进 currentGroupID，本群的行不再标群号。
func (t *dianaChatHistoryTool) marshalResult(ctx context.Context, result dianaChatHistoryResult) (string, error) {
	result.currentGroupID = strings.TrimSpace(t.event.GroupID)
	return marshalHistoryResultPage(ctx, result)
}

// dropHistorySearchOperators 去掉模型照搜索引擎习惯写进关键词的布尔运算符。检索本来
// 就是任一词命中、按命中词数分档，运算符只会被当成一个词去匹配：生产 2026-12-16
// 查「nhentai OR e-hentai OR exhentai OR 链接」，「or」作为子串命中了上千条英文和
// 截图摘要，真正发过链接的那条被挤出前几页，模型据此回了「没发过」。全是运算符时
// 原样保留。
func dropHistorySearchOperators(query string) string {
	fields := strings.Fields(query)
	kept := fields[:0:0]
	for _, field := range fields {
		switch field {
		case "OR", "AND", "|", "||", "&&":
			continue
		}
		kept = append(kept, field)
	}
	if len(kept) == 0 || len(kept) == len(fields) {
		return query
	}
	return strings.Join(kept, " ")
}

// uniqueLowerFields 取按空格分开、至少两个字的去重词，和存储层按命中词数分档的口径一致。
func uniqueLowerFields(text string) []string {
	seen := make(map[string]struct{})
	var words []string
	for _, word := range strings.Fields(strings.ToLower(text)) {
		if len([]rune(word)) < 2 {
			continue
		}
		if _, ok := seen[word]; !ok {
			seen[word] = struct{}{}
			words = append(words, word)
		}
	}
	return words
}

// resolveSearchSenders 把 sender_user_id / sender_name 落成账号列表。
//
// Telegram 拉不到全群成员表，模型常常只有昵称；以前只能把昵称塞进 query 做全文检索，
// 结果混着「别人提到他」的消息，而且对方改过昵称就整段漏掉。这里走聊天记录汇总的
// 发言人名录：昵称、旧昵称、@用户名都能解析回账号，再按账号过滤。
//
// 模型把昵称误填进 sender_user_id 也很常见（按账号过滤必然查空），名录里该值不是任何
// 账号、却能对上昵称时按昵称处理，并在结果里说明。
func (t *dianaChatHistoryTool) resolveSearchSenders(ctx context.Context, senderID, senderName string, crossGroup bool, sessions, extraPrefixes []string) ([]string, []MessageSpeaker, string, error) {
	if senderID != "" {
		if senderName != "" || t.runtime.speakerStore() == nil {
			return []string{senderID}, nil, "", nil
		}
		speakers, err := t.runtime.resolveSpeakers(ctx, t.event, senderID, crossGroup, sessions, extraPrefixes, 50)
		if err != nil || len(speakers) == 0 {
			return []string{senderID}, nil, "", nil
		}
		for _, speaker := range speakers {
			if speaker.UserID == senderID {
				return []string{senderID}, nil, "", nil
			}
		}
		senderName = senderID
		resolved := preferExactSpeakers(speakers, maximumResolvedSenders)
		return speakerIDs(resolved), resolved, "sender_user_id 填的不是账号，已按昵称解析成 resolved_senders 里的账号。", nil
	}
	if senderName == "" {
		return nil, nil, "", nil
	}
	if t.runtime.speakerStore() == nil {
		return nil, nil, "", fmt.Errorf("当前历史存储不支持按昵称找人；请改用 sender_user_id，或把昵称放进 query 做全文检索")
	}
	speakers, err := t.runtime.resolveSpeakers(ctx, t.event, senderName, crossGroup, sessions, extraPrefixes, 50)
	if err != nil {
		return nil, nil, "", fmt.Errorf("按昵称查找发言人失败: %w", err)
	}
	if len(speakers) == 0 {
		return nil, nil, "", fmt.Errorf("聊天记录里没有昵称、旧昵称或用户名含“%s”的发言人；换个写法，或不填 sender_name、把昵称放进 query 做全文检索", senderName)
	}
	candidates := len(preferExactSpeakers(speakers, 0))
	resolved := preferExactSpeakers(speakers, maximumResolvedSenders)
	note := ""
	if len(resolved) > 1 {
		note = "昵称对应多个账号，结果是 resolved_senders 里这些人的合并；只看其中一人时改用 sender_user_id。"
	}
	// 以前超出合并上限的账号直接丢掉不说，模型会把只含前几个人的结果当成全部。
	if dropped := candidates - len(resolved); dropped > 0 {
		note += fmt.Sprintf("另有 %d 个账号的昵称也匹配，没有合并进来（一次最多 %d 个）；换更准确的昵称，或用 sender_user_id 查他们。", dropped, maximumResolvedSenders)
	}
	return speakerIDs(resolved), resolved, note, nil
}

func speakerIDs(speakers []MessageSpeaker) []string {
	ids := make([]string, 0, len(speakers))
	for _, speaker := range speakers {
		ids = append(ids, speaker.UserID)
	}
	return ids
}

func containsTrimmed(values []string, target string) bool {
	target = strings.TrimSpace(target)
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

// historySenderFilter 读 sender_user_id；"self"/"me" 指当前发言者。
func (t *dianaChatHistoryTool) historySenderFilter(input map[string]any) string {
	sender := strings.TrimSpace(configToolString(input, "sender_user_id"))
	switch strings.ToLower(sender) {
	case "self", "me", "current", "当前发言者", "我":
		return strings.TrimSpace(t.event.UserID)
	}
	return sender
}
