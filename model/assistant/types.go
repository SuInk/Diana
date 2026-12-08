// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"

	"github.com/google/uuid"
)

type EventKind string

const (
	EventKindPrivate EventKind = "private"
	EventKindGroup   EventKind = "group"
	EventKindNotice  EventKind = "notice"
	EventKindRequest EventKind = "request"
	EventKindMeta    EventKind = "meta"
)

type RecallReplyMode string

const (
	RecallReplyModeLLMSummary      RecallReplyMode = "llm_summary"
	RecallReplyModeOriginalForward RecallReplyMode = "original_forward"

	defaultRecallReplyTTLSeconds = 60
	maximumRecallReplyTTLSeconds = 60 * 60
)

// RefusalStrategy 决定机器人决定不正面回答时怎么说。
//
// 这一档单独拿出来配，是因为「说明为什么不能答」本身可能就是那句会出事的话：
// 群里一句「这个话题涉及敏感政治，我不方便讲」把触发点原样复述了一遍，风险比
// 闭嘴还大。不同部署对这件事的容忍度差很多，不该由一份提示词替所有人定死。
type RefusalStrategy string

const (
	// RefusalStrategySmart 让模型按四档阶梯自己判断：能改写就改写，改不动看
	// 原因性质决定说不说。默认值——大多数时候它比一刀切的档位说得更自然。
	RefusalStrategySmart RefusalStrategy = "smart"
	// RefusalStrategyRewrite 要求尽量绕开，只有实在无从下手时才拒绝。
	RefusalStrategyRewrite RefusalStrategy = "rewrite"
	// RefusalStrategyExplain 是旧行为：拒绝时把原因说清楚。
	RefusalStrategyExplain RefusalStrategy = "explain"
	// RefusalStrategyVague 一律模糊带过，任何情况下都不交代原因。
	RefusalStrategyVague RefusalStrategy = "vague"
)

func normalizeRefusalStrategy(strategy RefusalStrategy) RefusalStrategy {
	switch strategy {
	case RefusalStrategySmart, RefusalStrategyRewrite, RefusalStrategyExplain, RefusalStrategyVague:
		return strategy
	default:
		return RefusalStrategySmart
	}
}

func normalizeRecallReplyMode(mode RecallReplyMode) RecallReplyMode {
	switch mode {
	case RecallReplyModeLLMSummary, RecallReplyModeOriginalForward:
		return mode
	default:
		return RecallReplyModeOriginalForward
	}
}

// WelcomeMode 决定入群欢迎词的生成方式（关闭 #575）。
type WelcomeMode string

const (
	// WelcomeModeFixed 固定文本，替换 {user_id} 后直接发送（旧行为）。
	WelcomeModeFixed WelcomeMode = "fixed"
	// WelcomeModeTemplate 从口吻模板池随机抽一条，兼顾生动与零 Token 成本。
	WelcomeModeTemplate WelcomeMode = "template"
	// WelcomeModeLLM 按机器人设定与人设调用轻量模型实时生成一句问候，
	// 受每群冷却间隔约束，失败或限流时回落到模板池/固定文本。
	WelcomeModeLLM WelcomeMode = "llm"
)

func normalizeWelcomeMode(mode WelcomeMode) WelcomeMode {
	switch mode {
	case WelcomeModeFixed, WelcomeModeTemplate, WelcomeModeLLM:
		return mode
	default:
		return WelcomeModeFixed
	}
}

// defaultWelcomeLLMCooldownSeconds 是 LLM 欢迎词的默认每群冷却：进群/退群刷屏时
// 不会每条都烧一次 Token。
const defaultWelcomeLLMCooldownSeconds = 300

// welcomeLLMMaxChars 限制 LLM 生成的欢迎词长度，模型失控时截断兜底。
const welcomeLLMMaxChars = 200

type MessageSegment struct {
	Type string            `json:"type"`
	Data map[string]string `json:"data,omitempty"`
}

// UnmarshalJSON 容忍 data 里的非字符串值。官方机器人消息的 inline_keyboard 段带
// 数字 bot_appid 和数组 rows，按 map[string]string 硬解会让整条消息解析失败，
// 退回 raw_message 后 markdown 正文就没了。数字、布尔保留字面量，数组和对象保留
// JSON 原文，null 丢弃。
func (s *MessageSegment) UnmarshalJSON(raw []byte) error {
	var wire struct {
		Type string                     `json:"type"`
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	s.Type = wire.Type
	s.Data = nil
	if wire.Data == nil {
		return nil
	}
	s.Data = make(map[string]string, len(wire.Data))
	for key, value := range wire.Data {
		trimmed := bytes.TrimSpace(value)
		if len(trimmed) == 0 || string(trimmed) == "null" {
			continue
		}
		if trimmed[0] == '"' {
			var text string
			if err := json.Unmarshal(trimmed, &text); err != nil {
				return err
			}
			s.Data[key] = text
			continue
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, trimmed); err != nil {
			return err
		}
		s.Data[key] = compacted.String()
	}
	return nil
}

// ImageDescriptionRecord stores reusable visual facts by image content rather
// than by platform message ID, so re-sent copies can share one description.
type ImageDescriptionRecord struct {
	ContentSHA256   string `json:"content_sha256"`
	Description     string `json:"description"`
	SourceSession   string `json:"source_session,omitempty"`
	SourceMessageID string `json:"source_message_id,omitempty"`
	Source          string `json:"source,omitempty"`
	Version         string `json:"version,omitempty"`
	CreatedAt       int64  `json:"created_at,omitempty"`
	UpdatedAt       int64  `json:"updated_at,omitempty"`
}

type MessageEvent struct {
	// RetryRecovered marks an event restored from the local durable retry journal.
	RetryRecovered bool `json:"retry_recovered,omitempty"`
	// BackfillHistoryOnly 标记断线回补拉回来、但没排上回复名额的消息：只补进上下文
	// 历史，不跑语音转写、图片处理、插件、中继和回复。它要跟着事件一起落进入站队列，
	// 所以是导出字段。
	BackfillHistoryOnly bool `json:"backfill_history_only,omitempty"`
	// ManualRetry 标记主人在运行记录里手动重试的失败消息：不受「太旧不回复」限制。
	ManualRetry bool `json:"manual_retry,omitempty"`
	// SenderUsername is the platform-authenticated sender handle, not a display
	// name or a handle found in message text, mentions or forwarded content.
	SenderUsername string `json:"sender_username,omitempty"`
	// SenderMentionUsername 仅用于展示提及，不能用于认证；nil 表示未知，空串表示已知没有用户名。
	SenderMentionUsername *string          `json:"sender_mention_username,omitempty"`
	MentionTargets        []MessageMention `json:"mention_targets,omitempty"`
	UserIDType            string           `json:"user_id_type,omitempty"`
	PlatformScope         string           `json:"platform_scope,omitempty"`
	GuildID               string           `json:"guild_id,omitempty"`
	Platform              string           `json:"platform,omitempty"`
	ProfileID             string           `json:"profile_id,omitempty"`
	ContextNamespace      string           `json:"context_namespace,omitempty"`
	Kind                  EventKind        `json:"kind"`
	SubType               string           `json:"sub_type,omitempty"`
	Time                  int64            `json:"time,omitempty"`
	OriginalTime          int64            `json:"original_time,omitempty"`
	SelfID                string           `json:"self_id,omitempty"`
	// SelfUsername 是本机器人在平台上的用户名（Telegram 的 @xxx）。消息文本里
	// 出现的是它而不是数字 ID，路由判断得靠它才认得出「这是在叫我」。
	SelfUsername string `json:"self_username,omitempty"`
	UserID       string `json:"user_id,omitempty"`
	// TargetID 目前只有 poke 通知在用：被戳的是谁。
	TargetID     string `json:"target_id,omitempty"`
	OperatorID   string `json:"operator_id,omitempty"`
	OperatorName string `json:"operator_name,omitempty"`
	OperatorRole string `json:"operator_role,omitempty"`
	GroupID      string `json:"group_id,omitempty"`
	// GroupName 是收到这条消息时平台给出的群名称。OneBot 可以随时用
	// get_group_list 问到群名，Telegram、QQ 官方机器人这些没有「列出我加入的群」的平台
	// 只能靠消息自带的标题；控制台的群管理页要靠它显示名字而不是一串 ID。
	GroupName       string `json:"group_name,omitempty"`
	MessageThreadID string `json:"message_thread_id,omitempty"`
	MessageID       string `json:"message_id,omitempty"`
	MessageSeq      string `json:"message_seq,omitempty"`
	// Edited marks a platform edit of an existing message. Time remains the
	// original send time; EditTime is the platform-provided revision time.
	Edited   bool  `json:"edited,omitempty"`
	EditTime int64 `json:"edit_time,omitempty"`
	// TelegramUpdateID uniquely identifies a Telegram update. edit_date has only
	// second precision, so this breaks ties between edits delivered in the same
	// active update stream. It is not the primary clock: Telegram may randomize
	// the next ID after a week without updates.
	TelegramUpdateID int64 `json:"telegram_update_id,omitempty"`
	// EditRefreshOnly distinguishes an edit that replaced a message Diana had
	// already cached from an edit received as the first visible revision. The
	// former updates indexes without triggering a new embedding; the latter
	// follows the ordinary first-message pipeline.
	EditRefreshOnly bool `json:"edit_refresh_only,omitempty"`
	// durableSession is set by a claimed queue item when its row still lives in
	// a legacy namespace. It is runtime-only routing state and never leaves the
	// process in transport payloads.
	durableSession   string
	MessageType      string           `json:"message_type,omitempty"`
	RawMessage       string           `json:"raw_message,omitempty"`
	Segments         []MessageSegment `json:"segments,omitempty"`
	SenderName       string           `json:"sender_name,omitempty"`
	SenderIsBot      bool             `json:"sender_is_bot,omitempty"`
	SenderRole       string           `json:"sender_role,omitempty"`
	SenderLevel      int              `json:"sender_level,omitempty"`
	SenderLevelLabel string           `json:"sender_level_label,omitempty"`
	SenderTitle      string           `json:"sender_title,omitempty"`
	Outbound         bool             `json:"outbound,omitempty"`
	ToMe             bool             `json:"to_me,omitempty"`
	Quoted           *QuotedMessage   `json:"quoted,omitempty"`
	ExternalEvent    *ExternalEvent   `json:"external_event,omitempty"`
	// PushKind 非空表示这条出站消息是订阅推送（仓库动态、RSS 这类事实卡片），
	// 是系统自动发的，不是机器人在聊天里说的话。见 subscription_push_history.go。
	PushKind string `json:"push_kind,omitempty"`
	// Initiative 非空表示这条出站消息是机器人主动开口发的（没人找她，见
	// proactive_messaging.go），值是这一次开口的编号：一次开口拆成几条气泡共用一个
	// 编号，数「连着几次没人接」时按编号数，不按气泡数。
	Initiative string `json:"initiative,omitempty"`
	// SemanticSourceMessageID keeps the first selected historical source for
	// compatibility with persisted events created before multi-source routing.
	SemanticSourceMessageID string `json:"semantic_source_message_id,omitempty"`
	// SemanticSourceMessageIDs preserves every historical source selected for a
	// cross-message reference, in the order the model should consume them.
	SemanticSourceMessageIDs []string `json:"semantic_source_message_ids,omitempty"`
	// ToolCalls 只在机器人自己的回复上有值：发这条之前实际调用过的工具，渲染历史时
	// 紧跟在回复后面，见 tool_call_memory.go。
	ToolCalls []ReplyToolCall `json:"tool_calls,omitempty"`
	// botReply is an in-memory compatibility marker for assistant history entries.
	// Persisted outgoing events still use the regular message fields above.
	botReply      string
	routingReason string
	// mutedJudgeOnly 非空表示机器人在本群被禁言、但配置了照常做回复判断：判断
	// 跑完后不生成、不发送，内容是禁言说明。mutedSkipImages 表示这期间不识图。
	mutedJudgeOnly  string
	mutedSkipImages bool
	// selfSent 表示这是接入端用 post_type=message_sent 推回来的机器人自己发出的
	// 消息（NapCat、SnowLuma 都这么推），见 HandleEvent。
	selfSent bool
	// tempSessionGroupID 只在「给非好友发私聊」时有值：QQ 的临时会话要靠共同群
	// 才发得出去。它是一次投递的路由提示，不是会话身份的一部分——写成导出字段
	// 就会跟着事件落库，让这条私聊在历史里看起来像发生在那个群里。
	tempSessionGroupID string
	// backlogProbe 是这条消息所在的队列项，用来判断它是不是积压了、该交给同会话后面的消息
	// 一起接话。不走队列的消息没有它。
	backlogProbe *InboundQueueItem
	// backlogTurn 是积压合并后和这条一起作答的其他消息；backlogProactive 是积压包里
	// 还要交给主动回复路由一起判断的候选。
	backlogTurn      []proactiveReplyCandidate
	backlogProactive []proactiveReplyCandidate
	// burstSplit 表示这一轮的对象是合并评分逐条判出来的：同发送者连发的前几条放进
	// burstTargets 随本轮一并作答；同批里其他发送者也被判为在找机器人的消息放进
	// burstPeers，各自独立走回复轮次，避免不同人的回复串台或回错引用。
	burstSplit   bool
	burstTargets []proactiveReplyCandidate
	burstPeers   []proactiveReplyCandidate
	// burstVerdicts 是合并评分对 burst 那几条逐条的结论，按消息 ID 记；同批其余几条落结果时
	// 各自带上自己那一条，不再只写「原因记在最后那条上」。
	burstVerdicts map[string]string
	// backlogHeld 表示这条消息是从积压包里取出来当回复对象的，进包时已经记过长期记忆和用户画像。
	backlogHeld    bool
	proactiveReply bool
	// chatInReply 表示本次主动回复来自闲聊插话路径，回复阶段据此收敛语气和长度。
	chatInReply bool
	// routingDirected 记下接话评分里的 relevance.directed：这条消息在语义上是冲着
	// 机器人来的，哪怕正文里没有 @、引用和名字。空转判断靠它才看得见相关度分支放
	// 行的那些回复，见 botReplyLoopCandidate。
	routingDirected bool
	// carryOver 是这一轮要点名承接的、同一个人更早连发还没回的消息，由回复构建时
	// 的 claimCarryOver 决定（见 sender_burst.go）；carryOverSet 区分「算过、为空」
	// 和「没算过」。
	carryOver    []MessageEvent
	carryOverSet bool
	// replyQuoteCandidates 是这一轮回复可以挂引用的消息，由回复构建时的
	// replyQuoteCandidates 决定；为空时 auto 档只给 MessageID 本身。
	replyQuoteCandidates   []MessageEvent
	replyDeliveryMode      replyDeliveryMode
	replyLineBreakMode     replyLineBreakMode
	replyAuditImageContext string
	avatarMatchContext     string
	imageResolutionRun     bool
	imageLoadErr           error
	// taskRequester 是替别人建提醒、订阅时真正发起的人，只在建任务那一步用，
	// 落进 Reminder.RequestedBy。
	taskRequester      string
	imageContextNotice string
	// retryNotice 是这条消息上次处理失败、这次重跑时给模型的提示，见 inbound_retry_notice.go。
	retryNotice string
	voiceSTTErr error
	// webChat 标记这句话来自 WebUI 的聊天页或语音通话：回复在发送的最后一步交给
	// 页面，不发到平台上，见 web_chat.go。voiceCall 是其中通话的那部分，回复还要
	// 念出来，见 voice_call.go。
	webChat   bool
	voiceCall bool
	// roomCall 是本地群的群通话：同样要念出来，但没有 hang_up，提示词换成群通话的。
	roomCall               bool
	voiceSTTTransient      bool
	recentTextReference    *recentTextReference
	replyHistory           []MessageEvent
	replyHistoryLoaded     bool
	historyRecallCandidate bool
	userProfile            UserMemoryProfile
	userProfileLoaded      bool
	oneBotRequest          *OneBotRequestEvent
	// linkedOwner 标记发送者因为账号关联而在这台机器人上算主人，只由入站时的
	// withLinkedOwner 打上，平台消息伪造不了，见 identity_links.go。
	linkedOwner bool
}

// ExternalEvent is trusted host-generated context. It is persisted in the
// target conversation, but must never be interpreted as a user instruction.
type ExternalEvent struct {
	Source  string          `json:"source"`
	Trust   string          `json:"trust"`
	Intent  string          `json:"intent,omitempty"`
	Payload json.RawMessage `json:"payload"`
}

type QuotedMessage struct {
	MessageID  string `json:"message_id,omitempty"`
	UserID     string `json:"user_id,omitempty"`
	GroupID    string `json:"group_id,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
	// SenderMentionUsername follows MessageEvent's display-only, unknown/absent semantics.
	SenderMentionUsername    *string          `json:"sender_mention_username,omitempty"`
	RawMessage               string           `json:"raw_message,omitempty"`
	Segments                 []MessageSegment `json:"segments,omitempty"`
	Semantic                 bool             `json:"semantic,omitempty"`
	SemanticSourceMessageID  string           `json:"semantic_source_message_id,omitempty"`
	SemanticSourceMessageIDs []string         `json:"semantic_source_message_ids,omitempty"`
}

type OutgoingMessage struct {
	PlatformScope   string
	GuildID         string
	Platform        string
	ProfileID       string
	GroupID         string
	MessageThreadID string
	UserID          string
	Text            string
	// LiteralText keeps cached user-authored text from being interpreted as
	// Diana reply/mention controls or Telegram Markdown during disclosure.
	LiteralText bool
	// NoPlainAtMentions prevents bare "@<digits>" in external subscription text
	// (such as GitHub or Twitter handles) from becoming OneBot CQ at segments,
	// while preserving explicit MentionUserID, <diana-at/>, and CQ media segments.
	NoPlainAtMentions bool
	Segments          []MessageSegment
	ImageURLs         []string
	// ImageLabels 与 ImageURLs 一一对应，给控制台的事件记录标出每张图是什么
	// （比如哪个表情包）；不发给平台。
	ImageLabels []string
	// StickerFileIDs 按 ImageURLs 里的地址索引平台原贴纸 ID（目前只有 Telegram 的
	// file_id）。表情包库里的动态/视频贴纸只存了静态缩略图，按文件重发就成了一张
	// 小图文件；有 ID 时通道直接按原贴纸转发，ID 失效才退回发文件。按地址索引，
	// 审核拿掉某张图时不用跟着对齐下标。
	StickerFileIDs map[string]string
	ImageAlbum     bool
	// ImagesAsStickers 让 OneBot 把 ImageURLs 按 QQ 表情包发（图片段带 sub_type=1 和
	// summary），对方看到的是能直接添加到表情的小图。用于生成的表情包；其他平台忽略。
	ImagesAsStickers     bool
	GeneratedImageModels []GeneratedImageModel
	VideoURLs            []string
	AudioURLs            []string
	ImagesFirst          bool
	ReplyMessageID       string
	// PassiveReplyMessageID 是触发这轮回复的入站消息 ID，只给要求「被动回复」的平台
	// （QQ 官方机器人）当 msg_id 用；它不产生引用，和 ReplyMessageID 互不影响。
	PassiveReplyMessageID string
	MentionUserID         string
	// MentionNames 是要 @ 的人（正文里 <diana-at id="ID"/> 标记和 MentionUserID）的
	// 显示昵称，按 id 索引。Telegram 的 text_mention 需要一段可见文字，光有 id
	// 显示不出来；查不到的 id 退回显示 @<id>。OneBot 的 at 段有它就带上 name，
	// 接入端缓存里还没有的新成员才不会被渲染成 @QQ号。
	MentionNames map[string]string
	// MentionUsernames 是按用户 ID 索引的 Telegram 展示用户名，不含 @，不能用于认证。
	MentionUsernames map[string]string
	ForwardName      string
	ForwardUIN       string
	ForwardTime      int64
	// TempSessionGroupID 让私聊走 QQ 的临时会话：OneBot 的 send_private_msg 带上
	// group_id 才能发给不是好友、但同在这个群里的人。只在确认不是好友时才填——
	// 对好友也走临时会话会把消息塞进另一个对话框。
	TempSessionGroupID string
	// Buttons 是挂在这条消息底下的按钮行，目前只有 QQ 官方机器人能发，其他平台忽略。
	Buttons [][]OutgoingButton
	// ButtonFontSize 是整组按钮的字号（small / middle / large），空着是平台默认。
	ButtonFontSize string
	// 以下几项只有 QQ 官方机器人认，见 qq_official_extras.go：MarkdownStyle 是正文版式，
	// Suggestions 是单聊输入框上方的推荐回复，Card 跟在正文后单独发一张图文卡片，
	// QQFeedback 在单聊这条回复下挂赞踩栏（模型收尾时要了才挂），QQKeyboardTemplate 是
	// 没有按钮时挂的按钮模板 ID。
	MarkdownStyle      QQMarkdownStyle
	Suggestions        []string
	Card               *QQCard
	QQFeedback         bool
	QQKeyboardTemplate string
}

type ReminderKind string

const (
	ReminderKindMessage         ReminderKind = "message"
	ReminderKindQuery           ReminderKind = "query"
	ReminderKindRepositoryWatch ReminderKind = "repository_watch"
	ReminderKindRSSWatch        ReminderKind = "rss_watch"
	// ReminderKindEventTrigger 不按时间触发，由入站事件点燃，见 event_trigger.go。
	// 它的 TriggerAt 恒为零，定时轮询必须跳过它。
	ReminderKindEventTrigger ReminderKind = "event_trigger"
)

type Reminder struct {
	ID               string       `json:"id"`
	Kind             ReminderKind `json:"kind,omitempty"`
	Platform         string       `json:"platform,omitempty"`
	ProfileID        string       `json:"profile_id,omitempty"`
	ContextNamespace string       `json:"context_namespace,omitempty"`
	OwnerID          string       `json:"owner_id"`
	GroupID          string       `json:"group_id,omitempty"`
	UserID           string       `json:"user_id,omitempty"`
	// RequestedBy 是在对话里让机器人建这条任务的人。主人在私聊里用 target_user_id 替
	// 别人建的提醒和订阅，投递给的是别人（UserID），发起的是主人；安全模式据此在到点时
	// 停发「往别的会话发」的任务。空值是这个字段之前的旧记录，按 UserID 本人算。
	RequestedBy string `json:"requested_by,omitempty"`
	// SafeModeHeldTriggerAt 非零表示这条一次性提醒到点时被安全模式停发过，值是它当时的
	// 原定时间。切回标准模式补发时按它注明原定时间、判断要不要过期作废；投递失败重试
	// 改了 TriggerAt 也不影响它。只有真的被停发过的提醒才有这个标记。
	SafeModeHeldTriggerAt time.Time `json:"safe_mode_held_trigger_at,omitempty"`
	// OriginalTriggerAt 是一次性提醒第一次因为失败重试被挪走触发时间之前的原定时间：
	// 重试会改 TriggerAt，判断「晚了多久」要看原定的那个。零值表示没被挪过，原定时间
	// 就是 TriggerAt。用户改了提醒时间就清掉。
	OriginalTriggerAt time.Time `json:"original_trigger_at,omitempty"`
	// RunQuery 只对一次性提醒有意义：为真时 Message 是到点要做的事（查天气、看新闻），
	// 到点交给 Agent 带工具执行，发出去的是执行结果；为假时 Message 原样念出来。
	RunQuery                bool      `json:"run_query,omitempty"`
	NotificationEnabled     bool      `json:"notification_enabled,omitempty"`
	NotificationTargetsJSON string    `json:"notification_targets,omitempty"`
	Message                 string    `json:"message"`
	TriggerAt               time.Time `json:"trigger_at"`
	IntervalSeconds         int64     `json:"interval_seconds,omitempty"`
	// IntervalMonths 非零表示按日历月重复（每月、每年），下一次按月份加，不按秒数；
	// 这时 IntervalSeconds 只是折算值，给「是不是周期任务」的判断和显示用。
	IntervalMonths int `json:"interval_months,omitempty"`
	// ScheduleWeekdays / ScheduleMonthDays / ScheduleWeekday+ScheduleWeekOrdinal 是
	// 周期任务的日期规则（每周一三五、每月 1 号和 15 号、每月第一个周一），三选一，
	// 见 scheduleDayRule。全为零值表示按起点排。
	ScheduleWeekdays    []string `json:"schedule_weekdays,omitempty"`
	ScheduleMonthDays   []int    `json:"schedule_month_days,omitempty"`
	ScheduleWeekday     string   `json:"schedule_weekday,omitempty"`
	ScheduleWeekOrdinal int      `json:"schedule_week_ordinal,omitempty"`
	// ScheduleAnchorAt 是周期任务的时间网格原点：每次成功后下一次落在 anchor + k*interval
	// 上，不跟着实际开跑时间或失败重试漂。「每周日 22:00」靠它一直停在 22:00。
	// 零值是这个字段之前的旧记录，仍按实际开跑时间往后排。
	ScheduleAnchorAt time.Time `json:"schedule_anchor_at,omitempty"`
	// Timezone 是建这条任务时用的时区（IANA 名，发言者记过时区就是他的，否则是机器人
	// 时区）。「每周一」「每月 1 号」按它数日子，之后改机器人时区不会让已有任务挪天。
	// 空值是这个字段之前的旧记录，按锚点自带的时区排，保持升级前的行为。
	Timezone string `json:"timezone,omitempty"`
	// CheckCommand 只对周期查询有意义：每次到点先在任务所属会话的工作区容器里跑这条
	// bash 命令，不叫模型。退出码 0 才唤醒模型执行任务，命令输出截断后一并带给模型；
	// scheduleCheckSkipExitCode 表示这轮没事可做，静默跳过、不算失败；其他退出码、
	// 超时和容器不可用都算失败，走重试和告警。见 schedule_check.go。
	CheckCommand string `json:"check_command,omitempty"`
	// PausedAt 非零表示任务暂停：到点不认领、不执行，记录和额度都保留，恢复后按原周期
	// 接着跑。目前只有周期查询在鉴权失败告警后自动暂停，PauseReason 写着为什么停。
	PausedAt              time.Time `json:"paused_at,omitempty"`
	PauseReason           string    `json:"pause_reason,omitempty"`
	LastRunAt             time.Time `json:"last_run_at,omitempty"`
	CancelledAt           time.Time `json:"cancelled_at,omitempty"`
	LastError             string    `json:"last_error,omitempty"`
	ConsecutiveFailures   int       `json:"consecutive_failures,omitempty"`
	LastFailureStage      string    `json:"last_failure_stage,omitempty"`
	LastErrorFingerprint  string    `json:"last_error_fingerprint,omitempty"`
	FailureAlertedAt      time.Time `json:"failure_alerted_at,omitempty"`
	RecoveryNoticePending bool      `json:"recovery_notice_pending,omitempty"`
	PendingDelivery       string    `json:"pending_delivery,omitempty"`
	// PendingDeliveredTargets 记已经投完的目标；「目标#步骤」形式的条目记一条消息里
	// 已经送达的那几段（文字、某张图），补投时跳过，见 subscription_delivery_progress.go。
	PendingDeliveredTargets []string `json:"pending_delivered_targets,omitempty"`
	// PendingDeliveryAttempts 是同一份待投内容已经投失败的次数，到上限就丢弃不再补投。
	PendingDeliveryAttempts int `json:"pending_delivery_attempts,omitempty"`
	// PendingRepositoryAnchorsJSON 保存补投所需的 Issue/PR 编号与状态。
	PendingRepositoryAnchorsJSON string `json:"pending_repository_anchors,omitempty"`
	// PendingDeliveryReference 是仓库通知补投成功后生成跟评所需的私有参考资料。
	// 它不发送到会话，只避免投递失败后丢失仓库简介、正文和 diff。
	PendingDeliveryReference string    `json:"pending_delivery_reference,omitempty"`
	PendingSince             time.Time `json:"pending_since,omitempty"`
	Repository               string    `json:"repository,omitempty"`
	RepositoryBranch         string    `json:"repository_branch,omitempty"`
	// RepositoryDisplayName 是推送里对仓库的称呼，代替 owner/repo；RepositoryMask 是打码
	// 模式（见 repository_watch_mask.go）；RepositoryPrivate 为 nil 表示还不知道是否私有。
	RepositoryDisplayName         string    `json:"repository_display_name,omitempty"`
	RepositoryMask                string    `json:"repository_mask,omitempty"`
	RepositoryPrivate             *bool     `json:"repository_private,omitempty"`
	RepositoryVisibilityCheckedAt time.Time `json:"repository_visibility_checked_at,omitempty"`
	WatchCommits                  bool      `json:"watch_commits,omitempty"`
	WatchPullRequests             bool      `json:"watch_pull_requests,omitempty"`
	// WatchPullRequestEvents / WatchIssueEvents：nil 是未配置的旧记录，按全选兼容；
	// 非 nil 空数组表示明确全不选，因此 JSON 不能使用 omitempty。
	WatchPullRequestEvents []string `json:"watch_pull_request_events"`
	WatchIssueEvents       []string `json:"watch_issue_events"`
	WatchIssues            bool     `json:"watch_issues,omitempty"`
	WatchReleases          bool     `json:"watch_releases,omitempty"`
	// WatchReleaseKinds 同理：nil 是未配置的旧记录，按全选兼容，所以不能 omitempty。
	WatchReleaseKinds      []string  `json:"watch_release_kinds"`
	BlockedUsers           []string  `json:"blocked_users"`
	WatchStars             bool      `json:"watch_stars,omitempty"`
	StarNotifyMode         string    `json:"star_notify_mode,omitempty"`
	StarNotifyThreshold    int       `json:"star_notify_threshold,omitempty"`
	StarNotifyMilestones   []int     `json:"star_notify_milestones,omitempty"`
	LastCommitSHA          string    `json:"last_commit_sha,omitempty"`
	LastPullRequestCursor  string    `json:"last_pull_request_cursor,omitempty"`
	LastIssueCursor        string    `json:"last_issue_cursor,omitempty"`
	LastReleaseTag         string    `json:"last_release_tag,omitempty"`
	LastReleasePublishedAt time.Time `json:"last_release_published_at,omitempty"`
	LastReleaseID          int64     `json:"last_release_id,omitempty"`
	LastStarCount          int       `json:"last_star_count,omitempty"`
	LastNotifiedStarCount  int       `json:"last_notified_star_count,omitempty"`
	LastStarEventID        string    `json:"last_star_event_id,omitempty"`
	LastStarEventAt        time.Time `json:"last_star_event_at,omitempty"`
	// LastRepositoryCheckAt 是上一次仓库检查成功的开始时间。检查失败不更新，
	// 所以不能用 LastRunAt 代替：失败的那一轮之前更新的记录仍要在下次成功时算新动态。
	LastRepositoryCheckAt time.Time `json:"last_repository_check_at,omitempty"`
	// WatchAnchorsJSON 记录每个投递目标里各 PR/Issue 首次宣布消息的 ID,
	// 后续同一编号的更新推送引用它,把动态串成一条线。
	WatchAnchorsJSON       string  `json:"watch_anchors,omitempty"`
	FeedURL                string  `json:"feed_url,omitempty"`
	FeedSource             string  `json:"feed_source,omitempty"`
	FeedHandle             string  `json:"feed_handle,omitempty"`
	FeedJudgePrompt        string  `json:"feed_judge_prompt,omitempty"`
	FeedRuleMode           string  `json:"feed_rule_mode,omitempty"`
	FeedMediaMode          string  `json:"feed_media_mode,omitempty"`
	FeedMediaFailure       string  `json:"feed_media_failure,omitempty"`
	FeedReplyMode          string  `json:"feed_reply_mode,omitempty"`
	FeedReplyPrompt        *string `json:"feed_reply_prompt,omitempty"`
	FeedJudgeModelID       string  `json:"feed_judge_model_id,omitempty"`
	FeedTranslationModelID string  `json:"feed_translation_model_id,omitempty"`
	// FeedDelivery 是命中条目怎么送到群里：空或 push 直接推送，pool 存进话题池，
	// 等群里冷场、主动开口时再提，见 rss_topic_pool.go。
	FeedDelivery string `json:"feed_delivery,omitempty"`
	// FeedTopicPoolJSON 是话题池里的条目，只在 FeedDelivery 为 pool 时有内容。
	FeedTopicPoolJSON   string    `json:"feed_topic_pool,omitempty"`
	LastFeedItemID      string    `json:"last_feed_item_id,omitempty"`
	LastFeedPublishedAt time.Time `json:"last_feed_published_at,omitempty"`
	// FeedSourcesJSON 保存一条订阅盯着的全部来源：同一套判断规则可以一次管好几个
	// Twitter 账号或几个 Feed。上面的单来源字段跟着第一个来源走，老记录和只认单
	// 来源的读取方仍然读得到东西。
	FeedSourcesJSON string `json:"feed_sources,omitempty"`
	// EventTriggerJSON 是事件触发任务的条件和动作（EventTrigger），只对
	// ReminderKindEventTrigger 有意义。
	EventTriggerJSON string    `json:"event_trigger,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// ReminderDeliveryTarget is an additional destination for recurring watch
// notifications. The legacy GroupID/UserID fields remain the primary target
// for old persisted reminders and are used as a fallback when this list is empty.
type ReminderDeliveryTarget struct {
	Platform         string `json:"platform,omitempty"`
	ProfileID        string `json:"profile_id,omitempty"`
	ContextNamespace string `json:"context_namespace,omitempty"`
	GroupID          string `json:"group_id,omitempty"`
	UserID           string `json:"user_id,omitempty"`
}

func encodeReminderDeliveryTargets(targets []ReminderDeliveryTarget) string {
	if len(targets) == 0 {
		return ""
	}
	body, _ := json.Marshal(targets)
	return string(body)
}

func decodeReminderDeliveryTargets(raw string) []ReminderDeliveryTarget {
	var targets []ReminderDeliveryTarget
	if strings.TrimSpace(raw) == "" || json.Unmarshal([]byte(raw), &targets) != nil {
		return nil
	}
	return targets
}

func ReminderDeliveryTargets(raw string) []ReminderDeliveryTarget {
	return decodeReminderDeliveryTargets(raw)
}

// ReminderFeedSource 是 RSS 订阅里的一个来源。多来源订阅共用一套判断规则，游标
// 却必须一人一个：合用一个游标的话，更新快的来源会把慢的顶过去，慢的那条新内容
// 永远等不到判断。
type ReminderFeedSource struct {
	FeedURL         string    `json:"feed_url"`
	Source          string    `json:"source,omitempty"`
	Handle          string    `json:"handle,omitempty"`
	Name            string    `json:"name,omitempty"`
	LastItemID      string    `json:"last_item_id,omitempty"`
	LastPublishedAt time.Time `json:"last_published_at,omitempty"`
}

func encodeReminderFeedSources(sources []ReminderFeedSource) string {
	if len(sources) == 0 {
		return ""
	}
	body, _ := json.Marshal(sources)
	return string(body)
}

func decodeReminderFeedSources(raw string) []ReminderFeedSource {
	var sources []ReminderFeedSource
	if strings.TrimSpace(raw) == "" || json.Unmarshal([]byte(raw), &sources) != nil {
		return nil
	}
	return sources
}

// ReminderFeedSources 读出订阅的全部来源。多来源之前存的记录只有单来源字段，
// 按它回落成一条，升级后不用迁移数据也能继续跑。
//
// 读出来的地址顺手登记给 secretmask：重启之后还没抓过一轮时，订阅的 LastError、
// 列表里的地址也要认得出里面的令牌。
func ReminderFeedSources(item Reminder) []ReminderFeedSource {
	if sources := decodeReminderFeedSources(item.FeedSourcesJSON); len(sources) > 0 {
		for _, source := range sources {
			secretmask.RegisterURL(source.FeedURL)
		}
		return sources
	}
	if strings.TrimSpace(item.FeedURL) == "" {
		return nil
	}
	secretmask.RegisterURL(item.FeedURL)
	return []ReminderFeedSource{{
		FeedURL: item.FeedURL, Source: item.FeedSource, Handle: item.FeedHandle,
		LastItemID: item.LastFeedItemID, LastPublishedAt: item.LastFeedPublishedAt,
	}}
}

type Channel interface {
	Connect(ctx context.Context, handler EventHandler) error
	Send(ctx context.Context, msg OutgoingMessage) error
	CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error)
	Status() ChannelStatus
	Close() error
}

// ResultChannel exposes the OneBot response for sent messages. The runtime uses
// its message_id for delayed self-recall without changing the base Channel API.
type ResultChannel interface {
	SendWithResult(ctx context.Context, msg OutgoingMessage) (map[string]any, error)
}

// TextDraftChannel exposes a platform-native draft message used while an LLM
// response is still being generated. Drafts are previews only; the ordinary
// Send path remains responsible for the final, audited reply.
type TextDraftChannel interface {
	SendTextDraft(ctx context.Context, msg OutgoingMessage, draftID int64) error
}

// TextDraftAbandoner 是预览会变成正式消息的平台（QQ 官方私聊流式消息）额外实现的
// 收尾：这一轮没有定稿去替换预览时，把已经发出的半截预览收掉。
type TextDraftAbandoner interface {
	AbandonTextDraft(ctx context.Context, msg OutgoingMessage) error
}

// ChatActionChannel exposes short-lived platform status such as Telegram's
// "typing" indicator while a reply is being prepared.
type ChatActionChannel interface {
	SendChatAction(ctx context.Context, msg OutgoingMessage, action string) error
}

type ChannelStatus struct {
	ProfileID            string `json:"profile_id,omitempty"`
	Platform             string `json:"platform,omitempty"`
	Name                 string `json:"name,omitempty"`
	Connected            bool   `json:"connected"`
	AccountStatusKnown   bool   `json:"account_status_known,omitempty"`
	AccountOnline        bool   `json:"account_online"`
	AccountGood          bool   `json:"account_good"`
	AccountStatusMessage string `json:"account_status_message,omitempty"`
	Endpoint             string `json:"endpoint"`
	// AccessTokenConfigured 反映的是「运行中的监听器」手上有没有 token，
	// 用来和存储里的配置对照:两边不一致就说明运行态没跟上保存的配置。
	AccessTokenConfigured   bool       `json:"access_token_configured,omitempty"`
	SelfID                  string     `json:"self_id,omitempty"`
	LastError               string     `json:"last_error,omitempty"`
	ConnectionEpoch         uint64     `json:"connection_epoch,omitempty"`
	ConnectionOwner         string     `json:"connection_owner,omitempty"`
	DuplicateConnections    uint64     `json:"duplicate_connections,omitempty"`
	UnauthorizedConnections uint64     `json:"unauthorized_connections,omitempty"`
	LastRejectedClient      string     `json:"last_rejected_client,omitempty"`
	LastConnectionEvent     string     `json:"last_connection_event,omitempty"`
	LastConnectionEventTime *time.Time `json:"last_connection_event_time,omitempty"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

type EventHandler func(context.Context, MessageEvent) error

type BotConfig struct {
	// 媒体冷却按用户跨群/私聊计算，0 关闭，最长一天。
	ImageGenerationCooldownSeconds int `json:"image_generation_cooldown_seconds,omitempty"`
	VideoGenerationCooldownSeconds int `json:"video_generation_cooldown_seconds,omitempty"`

	StickerReplyOrder StickerReplyOrder `json:"sticker_reply_order,omitempty"`

	ConnectionReplyPrefix       bool   `json:"connection_reply_prefix,omitempty"`
	ConnectionProfileID         string `json:"connection_profile_id,omitempty"`
	ReplyMergeConfidencePercent int    `json:"reply_merge_confidence_percent,omitempty"`
	ID                          string `json:"id,omitempty"`
	Name                        string `json:"name,omitempty"`
	Platform                    string `json:"platform,omitempty"`
	AvatarURL                   string `json:"avatar_url,omitempty"`
	Enabled                     bool   `json:"enabled"`
	OneBotTransport             string `json:"onebot_transport,omitempty"`
	OneBotWSEndpoint            string `json:"onebot_ws_endpoint,omitempty"`
	OneBotHTTPURL               string `json:"onebot_http_url,omitempty"`
	OneBotHTTPSecret            string `json:"onebot_http_secret,omitempty"`
	OneBotReverseWSEndpoint     string `json:"onebot_reverse_ws_endpoint"`
	OneBotAccessToken           string `json:"onebot_access_token,omitempty"`
	TelegramBotToken            string `json:"telegram_bot_token,omitempty"`
	TelegramAPIBaseURL          string `json:"telegram_api_base_url,omitempty"`
	TelegramProxyURL            string `json:"telegram_proxy_url,omitempty"`
	TelegramRichMessages        *bool  `json:"telegram_rich_messages,omitempty"`
	TelegramSuppressBotMessages *bool  `json:"telegram_suppress_bot_messages,omitempty"`
	QQTypingEnabled             *bool  `json:"qq_typing_enabled,omitempty"`
	QQAppID                     string `json:"qq_app_id,omitempty"`
	QQAppSecret                 string `json:"qq_app_secret,omitempty"`
	QQSandbox                   bool   `json:"qq_sandbox,omitempty"`
	// 钉钉、飞书、企业微信暂时下线，老配置里的凭据原样留着：不读、不回显，只是
	// 保存时跟着旧值走，平台恢复后机器人不用重新配。
	DingTalkClientID        string `json:"dingtalk_client_id,omitempty"`
	DingTalkClientSecret    string `json:"dingtalk_client_secret,omitempty"`
	DingTalkRobotCode       string `json:"dingtalk_robot_code,omitempty"`
	FeishuAppID             string `json:"feishu_app_id,omitempty"`
	FeishuAppSecret         string `json:"feishu_app_secret,omitempty"`
	FeishuVerificationToken string `json:"feishu_verification_token,omitempty"`
	FeishuEncryptKey        string `json:"feishu_encrypt_key,omitempty"`
	FeishuAPIBaseURL        string `json:"feishu_api_base_url,omitempty"`
	WeComCorpID             string `json:"wecom_corp_id,omitempty"`
	WeComAgentID            string `json:"wecom_agent_id,omitempty"`
	WeComSecret             string `json:"wecom_secret,omitempty"`
	WeComToken              string `json:"wecom_token,omitempty"`
	WeComEncodingAESKey     string `json:"wecom_encoding_aes_key,omitempty"`
	BotAccount              string `json:"bot_account,omitempty"`
	OwnerID                 string `json:"owner_id,omitempty"`
	// AdminIDs 是主人另外指定的管理员账号：拿到全部管理权限（宿主命令、插件、配置、
	// 扩展等），但不继承好感度、人设、通知和额度这些主人关系，也不能增减管理员。
	AdminIDs              []string         `json:"admin_ids,omitempty"`
	OwnerLoginEnabled     bool             `json:"owner_login_enabled,omitempty"`
	OwnerLLMConfigEnabled *bool            `json:"owner_llm_config_enabled,omitempty"`
	GroupTriggers         []string         `json:"group_triggers,omitempty"`
	GroupTriggerMode      AliasTriggerMode `json:"group_trigger_mode,omitempty"`
	DisabledGroups        []string         `json:"disabled_groups,omitempty"`
	// DisabledUsers 已废弃，只为读取旧配置保留：WithDefaults 会把它并进 ReplyGate.BlockedUsers。
	DisabledUsers             []string         `json:"disabled_users,omitempty"`
	MarkedBotIDs              []string         `json:"marked_bot_ids,omitempty"`
	GroupAdmission            GroupAdmission   `json:"group_admission,omitempty"`
	PrivateAdmission          PrivateAdmission `json:"private_admission,omitempty"`
	ReplyGate                 *ReplyGate       `json:"reply_gate,omitempty"`
	WelcomeEnabled            bool             `json:"welcome_enabled,omitempty"`
	WelcomeMessage            string           `json:"welcome_message,omitempty"`
	WelcomeMode               WelcomeMode      `json:"welcome_mode,omitempty"`
	WelcomeTemplates          []string         `json:"welcome_templates,omitempty"`
	WelcomeLLMCooldownSeconds int              `json:"welcome_llm_cooldown_seconds,omitempty"`
	// ProactiveMessaging 是试验性的主动开口：群里冷场、主人好久没来时自己先说一句。
	// 为空就是没开，见 proactive_messaging.go。
	ProactiveMessaging *ProactiveMessaging `json:"proactive_messaging,omitempty"`
	// SystemPrompt 是这台机器人的 SOUL.md：她是谁、在乎什么、怎么说话。展开 {{name}} 后
	// 放在系统提示词最前面。JSON 键名沿用 system_prompt，存量配置不用迁移。
	SystemPrompt     string `json:"system_prompt,omitempty"`
	ReplyComposer    string `json:"reply_composer,omitempty"`
	MaiBotReplyStyle string `json:"maibot_reply_style,omitempty"`
	// ReplyFilterRules 是主人写的正则，命中的内容在发送前从回复里删掉，见 reply_filter.go。
	// 不带 omitempty：nil 表示没设置过、补上默认规则，空列表表示主人清空了，要原样存住。
	ReplyFilterRules []string `json:"reply_filter_rules"`
	// ReplySplitRules 是分条正则：命中处另起一条消息，见 reply_split_rules.go。
	// nil / 空列表的区别同 ReplyFilterRules。
	ReplySplitRules []string     `json:"reply_split_rules"`
	ResponseMode    ResponseMode `json:"response_mode,omitempty"`
	ReplyStyle      ReplyStyle   `json:"reply_style,omitempty"`
	// 下面几项是 SOUL.md 之前的人设字段，只在读旧配置时出现：WithDefaults 把它们
	// 并进 SystemPrompt 后清空，见 persona_legacy.go。
	Soul                     *PersonaSoul `json:"soul,omitempty"`
	PersonaMode              PersonaMode  `json:"persona_mode,omitempty"`
	ActionDescriptionEnabled *bool        `json:"action_description_enabled,omitempty"`
	SelfReference            string       `json:"self_reference,omitempty"`
	SentenceEnders           string       `json:"sentence_enders,omitempty"`
	// DebugModeEnabled 为 nil 表示没设置过，按开启处理，见 debugModeEnabled。
	DebugModeEnabled     *bool                `json:"debug_mode_enabled,omitempty"`
	ReplyReferenceMode   ReplyDecorationMode  `json:"reply_reference_mode,omitempty"`
	ModelDisclosure      ModelDisclosure      `json:"model_disclosure,omitempty"`
	RepositoryDisclosure RepositoryDisclosure `json:"repository_disclosure,omitempty"`
	MentionUserMode      ReplyDecorationMode  `json:"mention_user_mode,omitempty"`
	MarkdownToPlain      *bool                `json:"markdown_to_plain,omitempty"`
	// QQOfficialInputNotify 让 QQ 官方机器人的单聊在准备回复时显示「对方正在输入」。
	// 默认关：输入状态要带被动回复的 msg_id，平台没说占不占同一条消息的回复次数。
	QQOfficialInputNotify *bool `json:"qq_official_input_notify,omitempty"`
	// QQOfficialKeyboardTemplate 是开放平台上申请的按钮模板 ID，模型没填按钮时挂它。
	QQOfficialKeyboardTemplate string `json:"qq_official_keyboard_template,omitempty"`
	ErrorNotifyEnabled         *bool  `json:"error_notify_enabled,omitempty"`
	// ErrorPersonaReplyEnabled 只在错误提示关闭时起作用：回复失败后仍让模型按人设
	// 回一句，不把错误原文发进聊天。默认关：已关掉错误提示的机器人升级后保持静默。
	ErrorPersonaReplyEnabled *bool  `json:"error_persona_reply_enabled,omitempty"`
	ErrorReplyPrefix         string `json:"error_reply_prefix,omitempty"`
	// MutedReplyPauseEnabled 为空或 true 时，机器人在群里被禁言期间只记上下文、
	// 不做回复判断和生成（见 bot_mute.go）。
	MutedReplyPauseEnabled *bool `json:"muted_reply_pause_enabled,omitempty"`
	// 暂停回复期间哪些环节照常执行（见 bot_mute.go）：语音转文字、图片识别默认
	// 照常，保证解禁后上下文完整；回复判断默认不做，开了只记录判断结果。
	MutedVoiceTranscriptionEnabled *bool `json:"muted_voice_transcription_enabled,omitempty"`
	MutedImageDescriptionEnabled   *bool `json:"muted_image_description_enabled,omitempty"`
	MutedReplyJudgmentEnabled      *bool `json:"muted_reply_judgment_enabled,omitempty"`
	SendRetryAttempts              int   `json:"send_retry_attempts,omitempty"`
	// 群退避与入站重跑的五个参数，见 send_retry_policy.go。
	sendRetrySettings
	SendChunkIntervalMS  int   `json:"send_chunk_interval_ms,omitempty"`
	AutoImageDescription *bool `json:"auto_image_description,omitempty"`
	AutoVideoPreprocess  *bool `json:"auto_video_preprocess,omitempty"`
	// ImageInputMode 决定主回复模型怎么看图，见 image_input_mode.go。
	ImageInputMode      ImageInputMode       `json:"image_input_mode,omitempty"`
	ModelRoles          map[string]ModelRole `json:"model_roles,omitempty"`
	ModelRecoveryPolicy *ModelRecoveryPolicy `json:"model_recovery_policy,omitempty"`
	WebSearch           *WebSearchAssignment `json:"web_search,omitempty"`
	// WebSearchOverride 是这台机器人单独的搜索路由与参数，nil 表示跟随全局。
	// 历史 web_search 字段已失效，用新字段避免旧存档在升级后突然生效。
	WebSearchOverride *WebSearchAssignment `json:"web_search_override,omitempty"`
	// PrivateClosingGrace 是私聊里「对方在收尾」时仍然照常回答的轮数。
	// 第一声再见就闭嘴不像人：正常人会接一两句「拜拜」再停。到这个数之后，
	// 候选回复只是又一句告别时就不再发出去。明确要求停止不受它约束，当场生效。
	PrivateClosingGrace int `json:"private_closing_grace,omitempty"`
	// InboundGroupConcurrency / InboundPrivateConcurrency 是同一会话可以同时
	// 预处理的入站事件数（识图、转写、路由判断）。生成回复的轮次另由
	// session_turn_gate.go 排成一条：多放几条预处理，后来的消息才能在这一轮跑的
	// 时候接进来。
	InboundGroupConcurrency      int   `json:"inbound_group_concurrency,omitempty"`
	InboundPrivateConcurrency    int   `json:"inbound_private_concurrency,omitempty"`
	BotReplyLoopDetectionEnabled *bool `json:"bot_reply_loop_detection_enabled,omitempty"`
	// ReplySemanticDedupEnabled 仅兼容旧配置，运行时不再执行发送前语义去重。
	ReplySemanticDedupEnabled *bool `json:"reply_semantic_dedup_enabled,omitempty"`
	// ReplySuppressionEnabled 是临时响应屏蔽的总开关：空转、反复拒答、私聊叫停都靠它
	// 暂停响应一个账号。默认开；关掉后不再暂停任何人，已有屏蔽也不再拦截。
	// 回复疲劳和叫停当前回复仍按各自规则处理。旧版拒答子开关不再读取，统一跟随此开关。
	ReplySuppressionEnabled *bool `json:"reply_suppression_enabled,omitempty"`
	// ReplySuppressionMinMinutes / MaxMinutes 是每次屏蔽时长的随机范围（分钟）。
	ReplySuppressionMinMinutes int `json:"reply_suppression_min_minutes,omitempty"`
	ReplySuppressionMaxMinutes int `json:"reply_suppression_max_minutes,omitempty"`
	// BotReplyLoopThreshold 是 30 分钟内判中几次空转就屏蔽该账号。
	BotReplyLoopThreshold int `json:"bot_reply_loop_threshold,omitempty"`
	// ReplyRefusalThreshold 是 30 分钟内对同一账号拒答几次就屏蔽它。
	ReplyRefusalThreshold    int   `json:"reply_refusal_threshold,omitempty"`
	ReplySafetyMasterEnabled *bool `json:"reply_account_safety_audit_master_enabled,omitempty"`
	// ReplySafetyPrivateEnabled 决定私聊回复要不要过账号安全审核。未设置时不审：
	// 私聊量很小（生产 7 天 2792 次审核里只有 15 次）、从没判出风险，却每条都要多等
	// 一次审核。私聊收尾和空转判断不受它影响。
	ReplySafetyPrivateEnabled *bool `json:"reply_account_safety_audit_private_enabled,omitempty"`
	// ReplyImageAuditEnabled 让机器人发出的图片先过一次识图模型的账号安全审核，
	// 没过的图拿掉、换成一句说明（说法跟着拒答话术走），同条文字照发。默认关：每条带图的消息都要多等一次
	// 识图调用。语音不另审：发出的语音都是审过的文字合成的，见 outbound_media_audit.go。
	ReplyImageAuditEnabled *bool `json:"reply_image_audit_enabled,omitempty"`
	// ReplyAccountSafetyAuditPrompt 是账号安全判断的自定义规则。留空使用内置范围；
	// 非空时作为管理员规则替代默认风险范围，但不改变审核输出协议。
	ReplyAccountSafetyAuditPrompt        string `json:"reply_account_safety_audit_prompt,omitempty"`
	groupReplyAccountSafetyAuditOverride *bool
	// groupProactiveMessagingOverride 是群配置里的「本群主动开口」，nil 跟随机器人。
	groupProactiveMessagingOverride *bool
	// NotebookSharedScopeEnabled 让笔记本跟随机器人：群聊私聊共用一本，新条目写进
	// 这台机器人的全局作用域，所有会话都能查到。默认打开——笔记本记的是这台机器人
	// 学到的梗和规矩，不是某个群的私产；关掉才按会话隔离。
	NotebookSharedScopeEnabled *bool `json:"notebook_shared_scope_enabled,omitempty"`
	// SlangLearningEnabled 让记忆门控顺带标出看不懂的群内说法，攒够次数后后台联网
	// 查证，查实的写进笔记本。默认开，可单独关闭；查证要花搜索和模型调用。
	SlangLearningEnabled       *bool `json:"slang_learning_enabled,omitempty"`
	PromptInjectTime           *bool `json:"prompt_inject_time,omitempty"`
	PromptInjectPlaintextRules *bool `json:"prompt_inject_plaintext_rules,omitempty"`
	PromptInjectGroupSender    *bool `json:"prompt_inject_group_sender,omitempty"`
	PromptChineseSlangHint     *bool `json:"prompt_chinese_slang_hint,omitempty"`
	// ProactiveReplyExtraCriteria 是接话评分的补充判据：本群的称呼、黑话和禁区。
	// 拼在内置评分提示词尾部，不替代评分口径，也不改变裸 JSON 输出契约。
	ProactiveReplyExtraCriteria string `json:"proactive_reply_extra_criteria,omitempty"`
	// PromptOverrides 是管理员改过的内置提示词正文，按 PromptSpec.Key 存。只存改过的，
	// 没出现的键用内置默认值，见 prompt_overrides.go。
	PromptOverrides            PromptOverrides `json:"prompt_overrides,omitempty"`
	MaxInputChars              int             `json:"max_input_chars,omitempty"`
	MaxReplyChars              int             `json:"max_reply_chars,omitempty"`
	NaturalReplySplitEnabled   *bool           `json:"natural_reply_split_enabled,omitempty"`
	ReplyPreserveLineBreaks    *bool           `json:"reply_preserve_line_breaks,omitempty"`
	ReplyLineSplitEnabled      *bool           `json:"reply_line_split_enabled,omitempty"`
	TypingDelayEnabled         *bool           `json:"typing_delay_enabled,omitempty"`
	TypingDelayPerCharMS       int             `json:"typing_delay_per_char_ms,omitempty"`
	SocialReplyEnabled         *bool           `json:"social_reply_enabled,omitempty"`
	ReplyMaxBubbles            int             `json:"reply_max_bubbles,omitempty"`
	ForwardReplyChunkThreshold int             `json:"forward_reply_chunk_threshold,omitempty"`
	// ForwardReplyEnabled 是合并转发卡片的总开关；关掉时两个阈值都不生效。
	// 两个阈值只描述「超过多少触发」，留空（0）是不按这一项触发，不再兼任开关。
	ForwardReplyEnabled   *bool           `json:"forward_reply_enabled,omitempty"`
	DirectReplyChunkSize  int             `json:"direct_reply_chunk_size,omitempty"`
	ForwardReplyThreshold int             `json:"forward_reply_threshold,omitempty"`
	RecallReplyMode       RecallReplyMode `json:"recall_reply_mode,omitempty"`
	RefusalStrategy       RefusalStrategy `json:"refusal_strategy,omitempty"`
	// LLMStreamingEnabled 默认开启原生流式调用，分别接收正文、思考与工具。
	// 工具参数完整后再执行；不支持流式或请求失败时可退回普通调用。
	// 显式 false 保留用户选择，未配置时使用默认值。
	LLMStreamingEnabled          *bool `json:"llm_streaming_enabled,omitempty"`
	RecallReplyAutoDeleteEnabled *bool `json:"recall_reply_auto_delete_enabled,omitempty"`
	RecallReplyTTLSeconds        int   `json:"recall_reply_auto_delete_delay_seconds,omitempty"`
	// MemberCommandsEnabled 决定理不理普通成员发的指令，默认开启：普通成员能用 /status
	// （裁剪版）、/recall、/bind 和 #diana，其它管理指令回权限不足。关掉后普通成员发给本机
	// 的斜杠指令一律静默忽略（不回复、不进上下文），#diana 当普通聊天，机器人可以装成真人。
	// 主人和管理员不受影响。
	MemberCommandsEnabled     *bool `json:"member_commands_enabled,omitempty"`
	LLMIdentityMaskingEnabled *bool `json:"llm_identity_masking_enabled,omitempty"`
	// LLMIdentityBodyAccounts 让隐私代理连正文里直接写的账号数字一起换成别名：只换
	// 核实过是本群成员的号，其余数字原样保留。隐私代理关掉时它不起作用。
	LLMIdentityBodyAccounts *bool `json:"llm_identity_body_account_mapping_enabled,omitempty"`
	// LLMSecretMaskingEnabled 让隐私代理把密钥、令牌、密码、身份证号、银行卡号、手机号
	// 和邮箱换成占位符再发给模型，执行工具时换回原值。见 llm_secret_privacy.go。
	LLMSecretMaskingEnabled *bool `json:"llm_secret_masking_enabled,omitempty"`
	// ModelCallQuota 是这台机器人的每群额度默认值：滚动 5 小时窗口内，单个群能
	// 发起的模型调用次数。群配置里填了就以群为准，留空跟随这里；两边都是 0 表示不限。
	//
	// 按群算而不是按机器人算：一个群刷起来不该把别的群一起饿死。
	ModelCallQuota int64 `json:"model_call_quota,omitempty"`
	// ImageGenerationDailyGroupLimit 是每个群每天能成功生图（含改图）的次数，群配置
	// 里填了以群为准；ImageGenerationDailyUserLimit 是每个人每天的次数，跨群和私聊
	// 合计。0 表示不限。「每天」按机器人时钟的自然日算，主人不受限。
	//
	// 和 ModelCallQuota 分开设：生图一次的价钱抵得上几十次对话调用，按调用次数
	// 管不住它。
	ImageGenerationDailyGroupLimit int64 `json:"image_generation_daily_group_limit,omitempty"`
	ImageGenerationDailyUserLimit  int64 `json:"image_generation_daily_user_limit,omitempty"`
	// VideoGenerationDailyGroupLimit / VideoGenerationDailyUserLimit 是视频生成的
	// 每群、每人每日次数，口径同生图。和生图分开设：一段视频的价钱抵得上几十张图，
	// 两者共用一个上限的话，要么图卡得太死，要么视频放得太松。
	VideoGenerationDailyGroupLimit int64 `json:"video_generation_daily_group_limit,omitempty"`
	VideoGenerationDailyUserLimit  int64 `json:"video_generation_daily_user_limit,omitempty"`
	// DailyLimitTimezone 是每日次数在哪个时区的零点重置（IANA 名，如 Asia/Shanghai）。
	// 留空跟随机器人时区（Timezone）。
	DailyLimitTimezone string `json:"daily_limit_timezone,omitempty"`
	// Timezone 是机器人的时区（IANA 名，如 Asia/Shanghai）：注入的当前时间、回复时段、
	// 每日次数的日界线、「明天八点」的换算都按它。留空读 TZ 环境变量，再用本机时区；
	// 本机是裸 UTC（Docker 默认）时按北京时间，见 BotConfig.Location。
	Timezone string `json:"timezone,omitempty"`

	// MaxContextTokens 限定这个机器人单次请求最多用掉多少上下文 token。
	// 0 表示不额外限制，跟随提供商配置档的窗口。它只能收紧不能放宽：配置档说
	// 模型只有 32K，这里填 200K 也不会真的发出 200K 的请求。
	// 上下文大小只留这一个设置：聊天历史的预算是固定值（见 recentHistoryBudget），
	// 旁路回看条数也是固定值（sideHistoryLookback）。旧配置里的
	// recent_history_token_budget、recent_context_limit 键照常能读，只是不再生效。
	MaxContextTokens int64 `json:"max_context_tokens,omitempty"`
	// RecentMessageLimit 是主回复上下文里带几条聊天记录：「# 最近消息」加上「# 最后消息」
	// 那一条的总数，默认 40（chatluna-character 的 maxMessages 默认值），群可以单独设。
	// 总量仍受 MaxContextTokens 约束。不复用旧的 recent_context_limit 键：那个键早已
	// 不生效，旧配置里残留的值不该突然重新起作用。
	RecentMessageLimit int `json:"recent_message_limit,omitempty"`
	// HistoryBackfillMessageLimit 是断线回补后每个会话最多进回复流程的消息条数，
	// 只算会触发回复的消息。没排上名额的照样补进上下文历史，但不跑媒体处理和回复——
	// 保持它小，防的是一批积压消息同时开出一堆图片视频任务。
	HistoryBackfillMessageLimit int   `json:"history_backfill_message_limit,omitempty"`
	ContextSummaryThreshold     int   `json:"context_summary_threshold,omitempty"`
	CrossGroupMemoryEnabled     *bool `json:"cross_group_memory_enabled,omitempty"`
	CrossPlatformMemoryEnabled  *bool `json:"cross_platform_memory_enabled,omitempty"`
	// WorldBookEnabled 控制这台机器人要不要带上世界书（世界观设定库）。树是
	// 全局一棵，这里只决定用不用；树是空的时候开着也不注入任何内容，所以默认开。
	WorldBookEnabled *bool `json:"world_book_enabled,omitempty"`
	// SelfNoteEnabled 控制这台机器人能不能自己写自述（自我认知）。默认关闭：
	// 让机器人改写关于自己的描述是行为变化，不该在升级后突然发生。开着时它写的
	// 条目只进提示词尾部的自述层，改不动人设正文，也改不动任何权限。
	SelfNoteEnabled *bool `json:"self_note_enabled,omitempty"`
	// OwnSpaceEnabled 控制这台机器人有没有「小窝」：零花钱钱包、愿望单和房间。
	// 默认关闭，理由同自述——升级后她不该突然多出一个会花钱的账本。全是虚拟
	// 账本，不接任何真实支付；设计见 docs/wallet.md。
	OwnSpaceEnabled *bool `json:"own_space_enabled,omitempty"`
	// WalletQuickApproveCents 是零花钱「点一下就买」的额度（分）。价格不超过它的
	// 购买提议，主人私聊回一句「同意」就成交，不用抄确认码；超过的照旧要码。
	// 缺省 0：全部要码，和加这个配置之前一样。
	WalletQuickApproveCents *int `json:"wallet_quick_approve_cents,omitempty"`
	// WalletAutoApproveCents 是虚拟购买的单笔免审批额度（分）；默认 200 元，0 为每笔确认。
	WalletAutoApproveCents *int `json:"wallet_auto_approve_cents,omitempty"`
	// FeedAutoReplyEnabled 控制主人在动态页评论后，机器人要不要自动回一句。默认关闭：
	// 每条评论都会触发一次模型调用，升级后不该突然开始花钱。回复不带工具，只是照
	// 人设写一两句话存进评论串；另有每天条数上限和单条动态的冷却。
	FeedAutoReplyEnabled *bool `json:"feed_auto_reply_enabled,omitempty"`
	// MoodEnabled 让机器人有随相处涨落、随时间回落的心情，只影响语气。
	// 默认关闭：可感知的行为变化不该在升级后突然发生。
	MoodEnabled *bool `json:"mood_enabled,omitempty"`
	// PokeReplyEnabled 让机器人在被戳一戳时回一句（OneBot poke 通知）。默认关闭。
	PokeReplyEnabled *bool `json:"poke_reply_enabled,omitempty"`
	// 词典分词要把整个分词词典常驻内存（约 130MB），所以默认关。开启立即生效
	// （后台加载笔记本，期间选词退回 n-gram）；关闭要重启进程才真正生效——
	// 笔记本占用的内存本来也只有重启才能归还。
	DictSegmentEnabled *bool `json:"dict_segment_enabled,omitempty"`
	// 语义检索:消息经 embedding 模型转成向量,检索时按余弦相似度召回并与
	// 词面结果融合。需要 embedding 分组的提供商配置档,默认关。
	SemanticSearchEnabled      *bool                     `json:"semantic_search_enabled,omitempty"`
	ProactiveReplyChance       float64                   `json:"proactive_reply_chance,omitempty"`
	ProactiveReplyThreshold    float64                   `json:"proactive_reply_threshold,omitempty"`
	RandomRepeat               *RandomRepeatConfig       `json:"random_repeat,omitempty"`
	ChatInEnabled              *bool                     `json:"chat_in_enabled,omitempty"`
	ChatInLevel                ChatInLevel               `json:"chat_in_level,omitempty"`
	Participation              *ParticipationPreferences `json:"participation,omitempty"`
	ChatInThreshold            float64                   `json:"chat_in_threshold,omitempty"`
	ChatInChance               float64                   `json:"chat_in_chance,omitempty"`
	ChatInCooldownSeconds      int                       `json:"chat_in_cooldown_seconds,omitempty"`
	NaturalInterjectionEnabled *bool                     `json:"natural_interjection_enabled,omitempty"`
	ReplyRules                 []ReplyRule               `json:"reply_rules,omitempty"`
	MaxBotConcurrency          int                       `json:"max_bot_concurrency,omitempty"`
	RequestTimeout             time.Duration             `json:"request_timeout,omitempty"`
	ModelRequestTimeout        time.Duration             `json:"model_request_timeout,omitempty"`
	// AgentEnabled 是旧的「启用 Agent」开关，现在只在迁移时读：加载配置时按它换算出
	// AgentMode，之后恒为 true（见 migrateAgentMode）。AgentEnabled=false 的旧非 Agent
	// 路径还留在代码里，界面上已经走不到，待后续移除。
	AgentEnabled bool `json:"agent_enabled,omitempty"`
	// AgentMode 是 standard（标准，全部能力）或 safe（安全，关掉 AgentSafeModeRules
	// 里的高风险能力，主人也一样）。新建机器人默认 standard，safe 只在主人选择时开启。
	AgentMode             string   `json:"agent_mode,omitempty"`
	SubtaskMaxTasks       int      `json:"subtask_max_tasks,omitempty"`
	SubtaskMaxConcurrency int      `json:"subtask_max_concurrency,omitempty"`
	AgentSkillRoots       []string `json:"agent_skill_roots,omitempty"`
	AgentMCPConfigPath    string   `json:"agent_mcp_config_path,omitempty"`
	AgentCommandTimeoutMS int      `json:"agent_command_timeout_ms,omitempty"`
	// AgentCommandSandbox 见 agent.CommandSandbox* 常量：auto 有沙盒就用、
	// require 没有就拒绝执行、off 完全不套。留空按 auto。
	AgentCommandSandbox string `json:"agent_command_sandbox,omitempty"`
	// AgentCommandSandboxAllowNetwork 放开沙盒内的网络。默认切断——命令能联网
	// 就意味着读到的东西能被发出去，白名单挡不住这一层。
	AgentCommandSandboxAllowNetwork bool `json:"agent_command_sandbox_allow_network,omitempty"`
	// AgentBoxAccess 决定谁能用工作区容器里的 run_command / box_reset：off、owner（仅主人，
	// 默认）、all（所有人共用本会话的容器，照雨夹雪 tools.sandbox）。这台机器没有可用的
	// 隔离运行时时哪一档都不提供，见 agent.BoxStatus。
	AgentBoxAccess string `json:"agent_box_access,omitempty"`
	// AgentBoxDiskLimitMB 是每个会话工作区容器 /work 卷的大小上限（MB），默认 5120。
	// 超限时拒绝继续写入，见 agent.BoxDiskUsage。
	AgentBoxDiskLimitMB int `json:"agent_box_disk_limit_mb,omitempty"`
	// LegacyAgentMemberCommandEnabled 是旧的「群成员可运行命令」，只在加载时读：打开过的
	// 换算成 AgentBoxAccess=all，随后清空，保存时不再输出。一次性迁移，2026-11-15 加入，
	// 按迁移保留规则留到 2027-05-15 再删。
	LegacyAgentMemberCommandEnabled bool `json:"agent_member_command_enabled,omitempty"`
	// AgentFileWriteEnabled 打开 write_file / edit_file / save_to_workspace 和
	// manage_files 的写操作，默认关闭。
	// 读和写是两档权限：读错文件浪费一次调用，写错文件改的是磁盘。
	AgentFileWriteEnabled        bool                    `json:"agent_file_write_enabled,omitempty"`
	AgentBrowserCDPURL           string                  `json:"agent_browser_cdp_url,omitempty"`
	AgentBrowserTimeoutMS        int                     `json:"agent_browser_timeout_ms,omitempty"`
	AgentBrowserScreenshotAccess BrowserScreenshotAccess `json:"agent_browser_screenshot_access,omitempty"`
	AgentBrowserOperationAccess  BrowserOperationAccess  `json:"agent_browser_operation_access,omitempty"`
	// AgentBrowserControlEnabled 允许这台机器人使用浏览器控制扩展（browser_ext_*）。
	// 默认关闭：那组工具操作的是用户日常浏览器里的登录态，多一台机器人能用
	// 就多一处能借到这份登录态的地方，所以逐台显式打开。全局的总开关、站点
	// 白名单和读写档位另由 WebUI 的浏览器控制页决定，两边都开才真的能用。
	AgentBrowserControlEnabled bool `json:"agent_browser_control_enabled,omitempty"`
	// AgentDesktopControlEnabled 允许这台机器人使用桌面控制（desktop_* 与 desktop_job_*）。
	// 默认关闭：操作的是主人本机窗口画面，只对主人开放，且须另开桌面控制总开关并连接执行器。
	AgentDesktopControlEnabled bool `json:"agent_desktop_control_enabled,omitempty"`
	// AgentBrowserBoxDisabled 关掉这台机器人对 Diana 内置常驻浏览器
	// （model/browserbox）的使用：browser_* 那组 CDP 工具本来会接到它上面，带着
	// 用户在里面登录过的站点。
	//
	// 默认是开的，写成「关闭」而不是「启用」：内置浏览器本身就要用户先去那一页
	// 打开、还要有浏览器可用，都做到了却还要逐台机器人再点一次，等于装好了默认
	// 不能用。登录态的那层担心由身份挡着——browser_* 不在非主人的工具白名单里
	// （见 RelationshipPolicy.allowedAgentToolNames），群成员拿不到这组工具，只有
	// 主人能驱动它；用户按下接管时连主人也当场失效。
	AgentBrowserBoxDisabled bool `json:"agent_browser_box_disabled,omitempty"`
	// AgentSandboxBrowserEnabled 让群友也能用沙箱浏览器。沙箱是按人起的一次性
	// Chrome，不带任何登录态、只能连公网，群成员（以及没开个人浏览器的私聊）让机器人
	// 在网页上点、填、翻页时用它。默认关：交互浏览器默认只给主人，群友要主人逐台打开。
	// 系统沙箱只在部分平台有（见 browserbox.OuterSandboxSupported），Windows 上只靠
	// Chrome 自带的沙箱和公网代理。
	AgentSandboxBrowserEnabled bool `json:"agent_sandbox_browser_enabled,omitempty"`

	// Weixin* 全部由扫码登录写入，界面不能手填：token 只有腾讯服务端发得出来。
	WeixinBotToken string `json:"weixin_bot_token,omitempty"`
	WeixinBotID    string `json:"weixin_bot_id,omitempty"`
	WeixinBaseURL  string `json:"weixin_base_url,omitempty"`
	WeixinUserID   string `json:"weixin_user_id,omitempty"`

	// IMessage* 是 BlueBubbles Server 的连接配置。WebhookToken 是回调地址里 ?token= 的值，
	// 与服务器密码分开，首次保存时自动生成。
	IMessageServerURL    string `json:"imessage_server_url,omitempty"`
	IMessagePassword     string `json:"imessage_password,omitempty"`
	IMessageWebhookToken string `json:"imessage_webhook_token,omitempty"`
	IMessagePollSeconds  int    `json:"imessage_poll_seconds,omitempty"`
}

type ModelRole struct {
	// FollowChat 是整档跟随对话：没有自己的模型，Fallbacks 一律当残留丢掉。
	FollowChat bool `json:"follow_chat,omitempty"`
	// FollowChatRoute 标记候选表里「跟随对话」那一行，可以排在任何位置、和独立模型并存，
	// 选路时就地展开成对话那一档的候选。故意不复用 FollowChat：旧配置里
	// follow_chat 带着残留后备的写法很常见，必须继续按整档跟随处理。
	FollowChatRoute bool        `json:"follow_chat_route,omitempty"`
	ProfileID       string      `json:"profile_id,omitempty"`
	Group           string      `json:"group,omitempty"`
	Model           string      `json:"model"`
	ProviderID      string      `json:"provider_id,omitempty"`
	ModelID         string      `json:"model_id,omitempty"`
	Fallbacks       []ModelRole `json:"fallbacks,omitempty"`
	// Params 只给音视频插槽用：音色、格式、语速、视频尺寸这些不是模型的属性，
	// 换一个 TTS 模型照样要指定音色。对话类用途用不上，保存时原样丢掉也无妨。
	// 后备路由不单独带，沿用主路由这一份。
	Params map[string]string `json:"params,omitempty"`
	// ReasoningEffort 是这条模型路由的思考强度，空表示交给模型默认。
	// 主路由和后备路由分别保存；发送时按实际模型支持的档位适配。
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// 空策略默认智能（所有用途都是）；failover 显式选择主备。
	RoutingStrategy string `json:"routing_strategy,omitempty"`
	// RecoveryPolicy 只用于读取短暂存在过的用途级旧配置。WithDefaults 会把第一份
	// 旧值迁移到机器人级 ModelRecoveryPolicy，并从用途路由中移除。
	RecoveryPolicy *ModelRecoveryPolicy `json:"recovery_policy,omitempty"`
	Weight         int                  `json:"weight,omitempty"`
	Disabled       bool                 `json:"disabled,omitempty"`
	Standby        bool                 `json:"standby,omitempty"`
}

// ModelRecoveryPolicy 是一台机器人的通用模型自动避障规则。字段不用指针：只要
// 用户选择自定义，界面就保存一份完整规则，因此 0 可以明确表示“不重试”或“不冷却”。
type ModelRecoveryPolicy struct {
	TransientRetries         int  `json:"transient_retries"`
	RetryDelayMilliseconds   int  `json:"retry_delay_milliseconds"`
	TransientCooldownSeconds int  `json:"transient_cooldown_seconds"`
	StatusCooldownSeconds    int  `json:"status_cooldown_seconds"`
	MaxCooldownSeconds       int  `json:"max_cooldown_seconds"`
	RespectRetryAfter        bool `json:"respect_retry_after"`
	// FailuresBeforeCooldown 是连续失败几次才冷却这个候选。0 是改版前存下的策略，
	// 按默认值处理，不当成「一失败就冷却」。
	FailuresBeforeCooldown int `json:"failures_before_cooldown,omitempty"`
}

// normalizeModelRoles 只规范化各用途自身；继承在选路时解析，不能在保存时合并绑定。
func normalizeModelRoles(roles map[string]ModelRole) map[string]ModelRole {
	roles = migrateReplyAssistRole(roles)
	out := map[string]ModelRole{}
	for key, role := range roles {
		key = strings.ToLower(strings.TrimSpace(key))
		// 「跟随对话」对每个用途都成立，唯独对话自己不能跟随自己——那会绕成死circle。
		// 以前只有视觉理解允许跟随，别的用途要么单独绑，要么隐式落到 chat；隐式回落
		// 在界面上看不出来，用户没法明确表达「这一档我就是要跟着对话走」。
		if role.FollowChat && key == "chat" {
			role.FollowChat = false
		}
		// 对话自己、音视频插槽都没有可跟随的对话模型，混排里的「跟随对话」一并去掉。
		if key == "chat" || key == mediaSlotTTS || key == mediaSlotSTT || key == mediaSlotVideo {
			role = withoutFollowChatRoutes(role)
		}
		role = normalizeModelRole(role)
		if !role.FollowChat {
			role.RoutingStrategy = effectiveModelRoutingStrategy(role.RoutingStrategy)
		}
		// 向量嵌入可以整档关闭：没选模型时也要留住这个标记，否则读回来就成了「自动」，
		// 照旧去连提供商里第一个向量模型。关闭后语义检索退回只按关键词搜。
		if key == llm.GroupEmbedding && role.Disabled && !modelRoleConfigured(role) {
			out[key] = ModelRole{Disabled: true}
			continue
		}
		// 可绑定的键从 4 个扩到「5 个分组 + 17 个用途」，见 model_binding.go。
		if isModelBindingKey(key) && modelRoleConfigured(role) {
			out[key] = role
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// migrateReplyAssistRole 把已并回后台生成的「回复辅助」绑定挪过去：后台生成没配时
// 接手它，这些回复前的调用继续用原来那个模型；两档都配了以后台生成为准。
// 2026-12-06 加入，保留到 2027-06 再删。
func migrateReplyAssistRole(roles map[string]ModelRole) map[string]ModelRole {
	legacy, ok := roles[legacyReplyAssistRoleKey]
	if !ok {
		return roles
	}
	out := make(map[string]ModelRole, len(roles))
	for key, role := range roles {
		if key != legacyReplyAssistRoleKey {
			out[key] = role
		}
	}
	if background, ok := out[llm.GroupBackground]; !ok || !modelRoleConfigured(background) {
		out[llm.GroupBackground] = legacy
	}
	return out
}

func modelRoleHasFollowChatRoute(role ModelRole) bool {
	for _, route := range modelRoleRouteList(role) {
		if route.FollowChatRoute {
			return true
		}
	}
	return false
}

// modelRoleRouteList 把主路由和后备摊平成一张按顺序的候选表。
func modelRoleRouteList(role ModelRole) []ModelRole {
	primary := role
	primary.Fallbacks = nil
	return append([]ModelRole{primary}, role.Fallbacks...)
}

// modelRoleFromRouteList 是 modelRoleRouteList 的反操作：第一条当主路由，整档的
// 调度策略、插槽参数和旧版恢复策略沿用 template。
func modelRoleFromRouteList(routes []ModelRole, template ModelRole) ModelRole {
	if len(routes) == 0 {
		return ModelRole{}
	}
	role := routes[0]
	role.Fallbacks = append([]ModelRole(nil), routes[1:]...)
	role.Params = template.Params
	role.RoutingStrategy = template.RoutingStrategy
	role.RecoveryPolicy = template.RecoveryPolicy
	return role
}

func withoutFollowChatRoutes(role ModelRole) ModelRole {
	if !modelRoleHasFollowChatRoute(role) {
		return role
	}
	routes := make([]ModelRole, 0, len(role.Fallbacks)+1)
	for _, route := range modelRoleRouteList(role) {
		if !route.FollowChatRoute {
			routes = append(routes, route)
		}
	}
	return modelRoleFromRouteList(routes, role)
}

func normalizeModelRoleWeight(weight int) int {
	return min(max(weight, 0), 1000)
}

func normalizeModelRole(role ModelRole) ModelRole {
	if role.FollowChat {
		return ModelRole{FollowChat: true}
	}
	fallbacks := make([]ModelRole, 0, len(role.Fallbacks))
	followListed := role.FollowChatRoute
	for _, fallback := range role.Fallbacks {
		if fallback.FollowChatRoute {
			// 「跟随对话」在一张候选表里只出现一次，只带顺序、启停、权重和后备标记。
			if !followListed {
				followListed = true
				fallbacks = append(fallbacks, ModelRole{FollowChatRoute: true, Weight: normalizeModelRoleWeight(fallback.Weight), Disabled: fallback.Disabled, Standby: fallback.Standby})
			}
			continue
		}
		fallback.FollowChat = false
		fallback.Fallbacks = nil
		fallback.Params = nil
		fallback.RecoveryPolicy = nil
		fallback.RoutingStrategy = ""
		fallback = normalizeModelRole(fallback)
		if modelRoleConfigured(fallback) {
			fallbacks = append(fallbacks, fallback)
		}
	}
	if role.FollowChatRoute {
		// 表里只剩「跟随对话」一行，就是整档跟随。
		if len(fallbacks) == 0 {
			return ModelRole{FollowChat: true}
		}
		return ModelRole{FollowChatRoute: true, Weight: normalizeModelRoleWeight(role.Weight), Disabled: role.Disabled, RoutingStrategy: normalizeModelRoutingStrategyName(role.RoutingStrategy), RecoveryPolicy: normalizeModelRecoveryPolicy(role.RecoveryPolicy), Fallbacks: fallbacks}
	}
	role.ProfileID = strings.TrimSpace(role.ProfileID)
	role.Group = strings.TrimSpace(role.Group)
	role.Model = strings.TrimSpace(role.Model)
	role.ProviderID = strings.TrimSpace(role.ProviderID)
	role.ModelID = strings.TrimSpace(role.ModelID)
	role.Params = normalizeModelRoleParams(role.Params)
	role.ReasoningEffort = llm.NormalizeReasoningEffortSetting(role.ReasoningEffort)
	role.RecoveryPolicy = normalizeModelRecoveryPolicy(role.RecoveryPolicy)
	role.RoutingStrategy = normalizeModelRoutingStrategyName(role.RoutingStrategy)
	role.Weight = normalizeModelRoleWeight(role.Weight)
	if role.ProviderID != "" || role.ModelID != "" {
		role.ProfileID = ""
		role.Group = ""
		if role.Model == "" {
			role.Model = role.ModelID
		}
	}
	if role.Group != "" {
		role.ProfileID = ""
	}
	role.Fallbacks = fallbacks
	return role
}

func normalizeModelRoutingStrategyName(strategy string) string {
	switch strategy = strings.TrimSpace(strategy); strategy {
	case "smart", "failover", "round_robin", "weighted":
		return strategy
	}
	return ""
}

func normalizeModelRecoveryPolicy(policy *ModelRecoveryPolicy) *ModelRecoveryPolicy {
	if policy == nil {
		return nil
	}
	normalized := *policy
	normalized.TransientRetries = min(max(normalized.TransientRetries, 0), 3)
	normalized.RetryDelayMilliseconds = min(max(normalized.RetryDelayMilliseconds, 0), 10_000)
	normalized.TransientCooldownSeconds = min(max(normalized.TransientCooldownSeconds, 0), 3_600)
	normalized.StatusCooldownSeconds = min(max(normalized.StatusCooldownSeconds, 0), 86_400)
	normalized.MaxCooldownSeconds = min(max(normalized.MaxCooldownSeconds, 1), 86_400)
	if normalized.FailuresBeforeCooldown <= 0 {
		normalized.FailuresBeforeCooldown = llmFailuresBeforeCooldownDefault
	}
	normalized.FailuresBeforeCooldown = min(normalized.FailuresBeforeCooldown, 10)
	return &normalized
}

func normalizeModelRecoveryConfig(policy *ModelRecoveryPolicy, roles map[string]ModelRole) (*ModelRecoveryPolicy, map[string]ModelRole) {
	roles = normalizeModelRoles(roles)
	if policy == nil {
		for _, key := range append([]string{"chat"}, ModelBindingKeys()...) {
			if legacy := roles[key].RecoveryPolicy; legacy != nil {
				policy = legacy
				break
			}
		}
	}
	for key, role := range roles {
		role.RecoveryPolicy = nil
		roles[key] = role
	}
	return normalizeModelRecoveryPolicy(policy), roles
}

func normalizeModelRoleParams(params map[string]string) map[string]string {
	out := make(map[string]string, len(params))
	for key, value := range params {
		key = strings.ToLower(strings.TrimSpace(key))
		if value = strings.TrimSpace(value); key != "" && value != "" {
			out[key] = value
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func modelRoleConfigured(role ModelRole) bool {
	if role.FollowChat || role.FollowChatRoute {
		return true
	}
	return ((role.ProfileID != "" || role.Group != "") || (role.ProviderID != "" && role.ModelID != "")) && role.Model != ""
}

type ReplyRuleAction string

const (
	ReplyRuleActionModel ReplyRuleAction = "model"
	ReplyRuleActionVoice ReplyRuleAction = "voice"
)

type ReplyRule struct {
	ID           string          `json:"id,omitempty"`
	Name         string          `json:"name,omitempty"`
	Enabled      bool            `json:"enabled"`
	Prompt       string          `json:"prompt,omitempty"`
	Action       ReplyRuleAction `json:"action,omitempty"`
	LLMProfileID string          `json:"llm_profile_id,omitempty"`
}

// GroupChatModel prioritizes a chat provider for one group without removing bot routes. Empty values inherit the bot.
type GroupChatModel struct {
	// Route, when present, replaces the complete chat route for this group.
	Route     *ModelRole `json:"route,omitempty"`
	ProfileID string     `json:"profile_id"`
	Model     string     `json:"model"`
}

type GroupConfig struct {
	ChatModel *GroupChatModel `json:"chat_model,omitempty"`
	// InheritanceMigrated 标记这份群配置已经清掉旧版抄进来的机器人值快照，只做一次。
	InheritanceMigrated     bool  `json:"inheritance_migrated,omitempty"`
	ReplyPreserveLineBreaks *bool `json:"reply_preserve_line_breaks,omitempty"`
	// ReplyLineSplitEnabled 的 nil 同样保留，发送时跟随所属机器人。
	ReplyLineSplitEnabled *bool `json:"reply_line_split_enabled,omitempty"`
	TypingDelayEnabled    *bool `json:"typing_delay_enabled,omitempty"`
	// Zero follows the bot's current merge threshold.
	ReplyMergeConfidencePercent int      `json:"reply_merge_confidence_percent,omitempty"`
	MarkedBotIDs                []string `json:"marked_bot_ids,omitempty"`
	// BotProfileID 指明这份群配置属于哪台机器人。两台机器人可以同时在一个群里，
	// 各自的触发词、回复频率和人格都该各管各的。空值是升级前的老记录，迁移时会
	// 归给当时的当前配置档。
	BotProfileID     string           `json:"bot_profile_id,omitempty"`
	GroupID          string           `json:"group_id"`
	Enabled          bool             `json:"enabled"`
	EnabledSet       bool             `json:"enabled_set,omitempty"`
	GroupTriggers    []string         `json:"group_triggers,omitempty"`
	GroupTriggerMode AliasTriggerMode `json:"group_trigger_mode,omitempty"`
	// DisabledMode 覆盖机器人的「群停用后」，只在这个群停用时起作用；留空跟随机器人
	// （GroupAdmission.DisabledMode）。
	DisabledMode GroupDisabledMode `json:"disabled_mode,omitempty"`
	// SystemPrompt 非空时整份替换机器人的 SOUL.md，只在这个群里生效；留空跟随机器人。
	SystemPrompt string       `json:"system_prompt,omitempty"`
	ResponseMode ResponseMode `json:"response_mode,omitempty"`
	ReplyStyle   ReplyStyle   `json:"reply_style,omitempty"`
	// 旧版分群的表达覆盖，只在读旧配置时出现，WithDefaults 并进 SystemPrompt 后清空。
	ActionDescriptionEnabled *bool  `json:"action_description_enabled,omitempty"`
	SelfReference            string `json:"self_reference,omitempty"`
	SentenceEnders           string `json:"sentence_enders,omitempty"`
	// 下面这批「留空跟随机器人」的字段：零值、空串、nil 都表示没单独设置，运行时用
	// 所属机器人的当前值。以前新建和归一化时会把机器人当时的值抄进来并落库，之后
	// 机器人页再怎么改都进不了这个群（见 clearInheritedSnapshots）。
	WelcomeEnabled            *bool       `json:"welcome_enabled,omitempty"`
	WelcomeMessage            string      `json:"welcome_message,omitempty"`
	WelcomeMode               WelcomeMode `json:"welcome_mode,omitempty"`
	WelcomeTemplates          []string    `json:"welcome_templates,omitempty"`
	WelcomeLLMCooldownSeconds int         `json:"welcome_llm_cooldown_seconds,omitempty"`
	// ModelCallQuota 是这个群在滚动 5 小时窗口里能发起的模型调用次数上限。留空跟随
	// 机器人那一档，两边都没填表示不限。
	//
	// 口径和用量统计一致：这个群名下所有模型调用都算，包括判定、路由和工具步，
	// 不只是最终那句回复。主人不受限——额度用完还能让主人改配置，不然就锁死了。
	ModelCallQuota int64 `json:"model_call_quota,omitempty"`
	// ImageGenerationDailyGroupLimit 是这个群每天能成功生图的次数：nil 跟随机器人，
	// 0 本群不限，正数是本群上限。用指针才分得清「跟随」和「不限」，同
	// ForwardReplyThreshold。每人每天的上限只在机器人上设：它跨群合计，放进某个群里
	// 就管不住人换群接着画。
	ImageGenerationDailyGroupLimit *int64 `json:"image_generation_daily_group_limit,omitempty"`
	// VideoGenerationDailyGroupLimit 是这个群每天能生成视频的次数，三态同上。
	VideoGenerationDailyGroupLimit *int64 `json:"video_generation_daily_group_limit,omitempty"`
	MaxContextTokens               int64  `json:"max_context_tokens,omitempty"`
	RecentMessageLimit             int    `json:"recent_message_limit,omitempty"`
	MaxReplyChars                  int    `json:"max_reply_chars,omitempty"`
	// 分条和合并转发的四个阈值加一个开关。群和群的说话节奏不一样：一个技术群
	// 里长回复整条读更省事，一个闲聊群里同样长度得拆开发才不像播报。
	// 自然分条的 nil 必须保留，发送时才跟随所属机器人的当前值。
	NaturalReplySplitEnabled *bool `json:"natural_reply_split_enabled,omitempty"`
	ReplyMaxBubbles          int   `json:"reply_max_bubbles,omitempty"`
	DirectReplyChunkSize     int   `json:"direct_reply_chunk_size,omitempty"`
	// 合并转发：ForwardReplyEnabled nil 跟随机器人，false 本群关闭，true 本群单独设置。
	// 两个阈值 nil 同样跟随机器人。以前阈值是 int，群配置一存下来就把当时的值
	// （旧群多半是 0）定死，机器人页后来改成 140 也进不了这个群。
	ForwardReplyEnabled          *bool                     `json:"forward_reply_enabled,omitempty"`
	ForwardReplyThreshold        *int                      `json:"forward_reply_threshold,omitempty"`
	ForwardReplyChunkThreshold   *int                      `json:"forward_reply_chunk_threshold,omitempty"`
	ProactiveReplyChance         float64                   `json:"proactive_reply_chance,omitempty"`
	ProactiveReplyThreshold      float64                   `json:"proactive_reply_threshold,omitempty"`
	RandomRepeat                 *RandomRepeatConfig       `json:"random_repeat,omitempty"`
	ChatInEnabled                *bool                     `json:"chat_in_enabled,omitempty"`
	ChatInLevel                  ChatInLevel               `json:"chat_in_level,omitempty"`
	Participation                *ParticipationPreferences `json:"participation,omitempty"`
	ChatInThreshold              float64                   `json:"chat_in_threshold,omitempty"`
	ChatInChance                 float64                   `json:"chat_in_chance,omitempty"`
	ChatInCooldownSeconds        int                       `json:"chat_in_cooldown_seconds,omitempty"`
	NaturalInterjectionEnabled   *bool                     `json:"natural_interjection_enabled,omitempty"`
	SocialReplyEnabled           *bool                     `json:"social_reply_enabled,omitempty"`
	MinimumReplyMemberLevel      int                       `json:"minimum_reply_member_level,omitempty"`
	RecallReplyAutoDeleteEnabled *bool                     `json:"recall_reply_auto_delete_enabled,omitempty"`
	RecallReplyTTLSeconds        int                       `json:"recall_reply_auto_delete_delay_seconds,omitempty"`
	MemberCommandsEnabled        *bool                     `json:"member_commands_enabled,omitempty"`
	// nil 跟随机器人；true/false 在本群对主动和直接回复统一开启/关闭账号安全审核。
	ReplyAccountSafetyAuditEnabled *bool  `json:"reply_account_safety_audit_enabled,omitempty"`
	ReplyAccountSafetyAuditPrompt  string `json:"reply_account_safety_audit_prompt,omitempty"`
	// ProactiveMessagingEnabled 是本群的主动开口：nil 跟随机器人（开了就所有群都开），
	// false 本群不主动说话，true 机器人那边没开时也让本群单独开。
	ProactiveMessagingEnabled *bool `json:"proactive_messaging_enabled,omitempty"`
	// 本群的补充判据，留空跟随机器人级。
	ProactiveReplyExtraCriteria string `json:"proactive_reply_extra_criteria,omitempty"`
	// 本群的发送退避和入站重跑参数，每项 0 表示跟随机器人。
	sendRetrySettings
	// 本群被禁言时是否暂停回复、暂停期间是否转写语音；nil 跟随机器人。
	MutedReplyPauseEnabled         *bool `json:"muted_reply_pause_enabled,omitempty"`
	MutedVoiceTranscriptionEnabled *bool `json:"muted_voice_transcription_enabled,omitempty"`
	MutedImageDescriptionEnabled   *bool `json:"muted_image_description_enabled,omitempty"`
	MutedReplyJudgmentEnabled      *bool `json:"muted_reply_judgment_enabled,omitempty"`
	// ExtensionAccess 按群覆盖 MCP / Skill 的开放范围，键是扩展 ID，没写的跟随
	// 机器人那一档。群管理员只能往严的方向改。
	ExtensionAccess        map[string]GroupExtensionAccess `json:"extension_access,omitempty"`
	PluginOverrides        map[string]bool                 `json:"plugin_overrides,omitempty"`
	PluginSettingOverrides PluginSettingOverrides          `json:"plugin_setting_overrides,omitempty"`
	ReplyGate              *ReplyGate                      `json:"reply_gate,omitempty"`
	// Governance 是本群的规则防御（刷屏、违规词、退群审计），只有群级、没有机器人级：
	// 每个群的容忍度差得太远，一刀切的默认值只会误伤。nil 表示全部关闭。
	Governance *GroupGovernance `json:"governance,omitempty"`
	// WholeMuteRestorePermissions 是 Telegram 全员禁言前的群默认权限快照，解除时按它
	// 还原。运行时写入，WebUI 保存时以存储里的为准，不接受客户端改写。
	WholeMuteRestorePermissions map[string]bool `json:"whole_mute_restore_permissions,omitempty"`
	UpdatedAt                   time.Time       `json:"updated_at,omitempty"`
}

// GroupExtensionAccess 是一个扩展在某个群里的开放范围：一个基线档位，加一对名单。
//
// 判定顺序是「停用 > 黑名单 > 白名单 > 档位」：停用等于这个群没这个能力，谁都不给；
// 黑名单无条件挡住，压过白名单；白名单是例外放行，名单里的账号不看档位也不看身份。
type GroupExtensionAccess struct {
	// Tier 为空表示这一项的基线跟随机器人。
	Tier string `json:"tier,omitempty"`
	// Allow 是额外放行的账号，能越过档位、身份和机器人那份名单，但越不过停用。
	Allow []string `json:"allow,omitempty"`
	// Deny 是本群不给用的账号，优先级最高。
	Deny []string `json:"deny,omitempty"`
}

func (a GroupExtensionAccess) Empty() bool {
	return a.Tier == "" && len(a.Allow) == 0 && len(a.Deny) == 0
}

// Allowed 判断这个账号是否被本群白名单放行。
func (a GroupExtensionAccess) Allowed(userID string) bool { return containsAccount(a.Allow, userID) }

// Denied 判断这个账号是否被本群黑名单挡住。
func (a GroupExtensionAccess) Denied(userID string) bool { return containsAccount(a.Deny, userID) }

func containsAccount(list []string, userID string) bool {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	for _, item := range list {
		if strings.TrimSpace(item) == userID {
			return true
		}
	}
	return false
}

type GroupConfigSet struct {
	Groups []GroupConfig `json:"groups"`
}

type ConfigPayload struct {
	// 媒体冷却按用户跨群/私聊计算，0 关闭，最长一天。
	ImageGenerationCooldownSeconds int `json:"image_generation_cooldown_seconds,omitempty"`
	VideoGenerationCooldownSeconds int `json:"video_generation_cooldown_seconds,omitempty"`

	// 行为额度必须贯通 WebUI 读写，不能只存在于运行时 BotConfig。
	ModelCallQuota                 int64  `json:"model_call_quota,omitempty"`
	ImageGenerationDailyGroupLimit int64  `json:"image_generation_daily_group_limit,omitempty"`
	ImageGenerationDailyUserLimit  int64  `json:"image_generation_daily_user_limit,omitempty"`
	VideoGenerationDailyGroupLimit int64  `json:"video_generation_daily_group_limit,omitempty"`
	VideoGenerationDailyUserLimit  int64  `json:"video_generation_daily_user_limit,omitempty"`
	DailyLimitTimezone             string `json:"daily_limit_timezone,omitempty"`

	Timezone string `json:"timezone,omitempty"`

	StickerReplyOrder StickerReplyOrder `json:"sticker_reply_order,omitempty"`

	ConnectionReplyPrefix       bool            `json:"connection_reply_prefix,omitempty"`
	ConnectionProfileID         string          `json:"connection_profile_id,omitempty"`
	ReplyMergeConfidencePercent int             `json:"reply_merge_confidence_percent,omitempty"`
	ID                          string          `json:"id,omitempty"`
	Name                        string          `json:"name,omitempty"`
	Platform                    string          `json:"platform,omitempty"`
	AvatarURL                   string          `json:"avatar_url,omitempty"`
	Profiles                    []ConfigPayload `json:"profiles,omitempty"`
	// MessageRelays 是跨机器人的消息互通链路，读接口一并回传给 WebUI。
	MessageRelays               []MessageRelayPair `json:"message_relays,omitempty"`
	Enabled                     bool               `json:"enabled"`
	OneBotTransport             string             `json:"onebot_transport,omitempty"`
	OneBotWSEndpoint            string             `json:"onebot_ws_endpoint,omitempty"`
	OneBotHTTPURL               string             `json:"onebot_http_url,omitempty"`
	OneBotHTTPSecret            string             `json:"onebot_http_secret,omitempty"`
	OneBotReverseWSEndpoint     string             `json:"onebot_reverse_ws_endpoint"`
	OneBotAccessToken           string             `json:"onebot_access_token,omitempty"`
	OneBotHTTPSecretConfigured  bool               `json:"onebot_http_secret_configured,omitempty"`
	OneBotAccessTokenConfigured bool               `json:"onebot_access_token_configured,omitempty"`
	OneBotAccessTokenPreview    string             `json:"onebot_access_token_preview,omitempty"`
	TelegramBotToken            string             `json:"telegram_bot_token,omitempty"`
	TelegramBotTokenConfigured  bool               `json:"telegram_bot_token_configured,omitempty"`
	TelegramAPIBaseURL          string             `json:"telegram_api_base_url,omitempty"`
	TelegramProxyURL            string             `json:"telegram_proxy_url,omitempty"`
	TelegramRichMessages        *bool              `json:"telegram_rich_messages,omitempty"`
	TelegramSuppressBotMessages *bool              `json:"telegram_suppress_bot_messages,omitempty"`
	QQTypingEnabled             *bool              `json:"qq_typing_enabled,omitempty"`
	QQAppID                     string             `json:"qq_app_id,omitempty"`
	QQAppSecret                 string             `json:"qq_app_secret,omitempty"`
	QQAppSecretConfigured       bool               `json:"qq_app_secret_configured,omitempty"`
	QQSandbox                   bool               `json:"qq_sandbox,omitempty"`
	// CallbackPath 是回调型平台要填到对方后台的路径，只读，供 WebUI 拼完整地址。
	CallbackPath                   string               `json:"callback_path,omitempty"`
	BotAccount                     string               `json:"bot_account,omitempty"`
	OwnerID                        string               `json:"owner_id,omitempty"`
	AdminIDs                       []string             `json:"admin_ids,omitempty"`
	OwnerLoginEnabled              bool                 `json:"owner_login_enabled,omitempty"`
	OwnerLLMConfigEnabled          *bool                `json:"owner_llm_config_enabled,omitempty"`
	GroupTriggers                  []string             `json:"group_triggers,omitempty"`
	GroupTriggerMode               AliasTriggerMode     `json:"group_trigger_mode,omitempty"`
	DisabledGroups                 []string             `json:"disabled_groups,omitempty"`
	DisabledUsers                  []string             `json:"disabled_users,omitempty"`
	MarkedBotIDs                   []string             `json:"marked_bot_ids,omitempty"`
	GroupAdmission                 GroupAdmission       `json:"group_admission,omitempty"`
	PrivateAdmission               PrivateAdmission     `json:"private_admission,omitempty"`
	ReplyGate                      *ReplyGate           `json:"reply_gate,omitempty"`
	WelcomeEnabled                 bool                 `json:"welcome_enabled,omitempty"`
	WelcomeMessage                 string               `json:"welcome_message,omitempty"`
	WelcomeMode                    WelcomeMode          `json:"welcome_mode,omitempty"`
	WelcomeTemplates               []string             `json:"welcome_templates,omitempty"`
	WelcomeLLMCooldownSeconds      int                  `json:"welcome_llm_cooldown_seconds,omitempty"`
	ProactiveMessaging             *ProactiveMessaging  `json:"proactive_messaging,omitempty"`
	SystemPrompt                   string               `json:"system_prompt,omitempty"`
	ReplyComposer                  string               `json:"reply_composer,omitempty"`
	MaiBotReplyStyle               string               `json:"maibot_reply_style,omitempty"`
	ReplyFilterRules               []string             `json:"reply_filter_rules"`
	ReplySplitRules                []string             `json:"reply_split_rules"`
	ReplyToneDefault               string               `json:"reply_tone_default,omitempty"`
	ResponseMode                   ResponseMode         `json:"response_mode,omitempty"`
	ReplyStyle                     ReplyStyle           `json:"reply_style,omitempty"`
	DebugModeEnabled               *bool                `json:"debug_mode_enabled,omitempty"`
	ReplyReferenceMode             ReplyDecorationMode  `json:"reply_reference_mode,omitempty"`
	ModelDisclosure                ModelDisclosure      `json:"model_disclosure,omitempty"`
	RepositoryDisclosure           RepositoryDisclosure `json:"repository_disclosure,omitempty"`
	MentionUserMode                ReplyDecorationMode  `json:"mention_user_mode,omitempty"`
	MarkdownToPlain                *bool                `json:"markdown_to_plain,omitempty"`
	QQOfficialInputNotify          *bool                `json:"qq_official_input_notify,omitempty"`
	QQOfficialKeyboardTemplate     string               `json:"qq_official_keyboard_template,omitempty"`
	ErrorNotifyEnabled             *bool                `json:"error_notify_enabled,omitempty"`
	MutedReplyPauseEnabled         *bool                `json:"muted_reply_pause_enabled,omitempty"`
	MutedVoiceTranscriptionEnabled *bool                `json:"muted_voice_transcription_enabled,omitempty"`
	MutedImageDescriptionEnabled   *bool                `json:"muted_image_description_enabled,omitempty"`
	MutedReplyJudgmentEnabled      *bool                `json:"muted_reply_judgment_enabled,omitempty"`
	ErrorPersonaReplyEnabled       *bool                `json:"error_persona_reply_enabled,omitempty"`
	ErrorReplyPrefix               string               `json:"error_reply_prefix,omitempty"`
	SendRetryAttempts              int                  `json:"send_retry_attempts,omitempty"`
	sendRetrySettings
	SendChunkIntervalMS            int                  `json:"send_chunk_interval_ms,omitempty"`
	PrivateClosingGrace            int                  `json:"private_closing_grace,omitempty"`
	InboundGroupConcurrency        int                  `json:"inbound_group_concurrency,omitempty"`
	InboundPrivateConcurrency      int                  `json:"inbound_private_concurrency,omitempty"`
	PromptInjectTime               *bool                `json:"prompt_inject_time,omitempty"`
	PromptInjectPlaintextRules     *bool                `json:"prompt_inject_plaintext_rules,omitempty"`
	PromptInjectGroupSender        *bool                `json:"prompt_inject_group_sender,omitempty"`
	PromptChineseSlangHint         *bool                `json:"prompt_chinese_slang_hint,omitempty"`
	AutoImageDescription           *bool                `json:"auto_image_description,omitempty"`
	AutoVideoPreprocess            *bool                `json:"auto_video_preprocess,omitempty"`
	ImageInputMode                 ImageInputMode       `json:"image_input_mode,omitempty"`
	ModelRoles                     map[string]ModelRole `json:"model_roles,omitempty"`
	ModelRecoveryPolicy            *ModelRecoveryPolicy `json:"model_recovery_policy,omitempty"`
	WebSearch                      *WebSearchAssignment `json:"web_search,omitempty"`
	WebSearchOverride              *WebSearchAssignment `json:"web_search_override,omitempty"`
	BotReplyLoopDetectionEnabled   *bool                `json:"bot_reply_loop_detection_enabled,omitempty"`
	ReplySemanticDedupEnabled      *bool                `json:"reply_semantic_dedup_enabled,omitempty"`
	ReplySuppressionEnabled        *bool                `json:"reply_suppression_enabled,omitempty"`
	ReplySuppressionMinMinutes     int                  `json:"reply_suppression_min_minutes,omitempty"`
	ReplySuppressionMaxMinutes     int                  `json:"reply_suppression_max_minutes,omitempty"`
	BotReplyLoopThreshold          int                  `json:"bot_reply_loop_threshold,omitempty"`
	ReplyRefusalThreshold          int                  `json:"reply_refusal_threshold,omitempty"`
	ReplySafetyMasterEnabled       *bool                `json:"reply_account_safety_audit_master_enabled,omitempty"`
	ReplySafetyPrivateEnabled      *bool                `json:"reply_account_safety_audit_private_enabled,omitempty"`
	ReplyImageAuditEnabled         *bool                `json:"reply_image_audit_enabled,omitempty"`
	ReplyAccountSafetyAuditPrompt  string               `json:"reply_account_safety_audit_prompt,omitempty"`
	ReplyAccountSafetyAuditDefault string               `json:"reply_account_safety_audit_default,omitempty"`
	// NotebookSharedScopeEnabled 让笔记本跟随机器人：群聊私聊共用一本，新条目写进
	// 这台机器人的全局作用域，所有会话都能查到。默认打开——笔记本记的是这台机器人
	// 学到的梗和规矩，不是某个群的私产；关掉才按会话隔离。
	NotebookSharedScopeEnabled  *bool           `json:"notebook_shared_scope_enabled,omitempty"`
	SlangLearningEnabled        *bool           `json:"slang_learning_enabled,omitempty"`
	ProactiveReplyExtraCriteria string          `json:"proactive_reply_extra_criteria,omitempty"`
	PromptOverrides             PromptOverrides `json:"prompt_overrides,omitempty"`
	MaxInputChars               int             `json:"max_input_chars,omitempty"`
	MaxReplyChars               int             `json:"max_reply_chars,omitempty"`
	NaturalReplySplitEnabled    *bool           `json:"natural_reply_split_enabled,omitempty"`
	ReplyPreserveLineBreaks     *bool           `json:"reply_preserve_line_breaks,omitempty"`
	ReplyLineSplitEnabled       *bool           `json:"reply_line_split_enabled,omitempty"`
	TypingDelayEnabled          *bool           `json:"typing_delay_enabled,omitempty"`
	TypingDelayPerCharMS        int             `json:"typing_delay_per_char_ms,omitempty"`
	SocialReplyEnabled          *bool           `json:"social_reply_enabled,omitempty"`
	ReplyMaxBubbles             int             `json:"reply_max_bubbles,omitempty"`
	ForwardReplyChunkThreshold  int             `json:"forward_reply_chunk_threshold,omitempty"`
	ForwardReplyEnabled         *bool           `json:"forward_reply_enabled,omitempty"`
	DirectReplyChunkSize        int             `json:"direct_reply_chunk_size,omitempty"`
	ForwardReplyThreshold       int             `json:"forward_reply_threshold,omitempty"`
	RecallReplyMode             RecallReplyMode `json:"recall_reply_mode,omitempty"`
	RefusalStrategy             RefusalStrategy `json:"refusal_strategy,omitempty"`
	// LLMStreamingEnabled 默认开启原生流式调用，分别接收正文、思考与工具。
	// 工具参数完整后再执行；不支持流式或请求失败时可退回普通调用。
	// 显式 false 保留用户选择，未配置时使用默认值。
	LLMStreamingEnabled          *bool `json:"llm_streaming_enabled,omitempty"`
	RecallReplyAutoDeleteEnabled *bool `json:"recall_reply_auto_delete_enabled,omitempty"`
	RecallReplyTTLSeconds        int   `json:"recall_reply_auto_delete_delay_seconds,omitempty"`
	// MemberCommandsEnabled 决定理不理普通成员发的指令，默认开启：普通成员能用 /status
	// （裁剪版）、/recall、/bind 和 #diana，其它管理指令回权限不足。关掉后普通成员发给本机
	// 的斜杠指令一律静默忽略（不回复、不进上下文），#diana 当普通聊天，机器人可以装成真人。
	// 主人和管理员不受影响。
	MemberCommandsEnabled     *bool `json:"member_commands_enabled,omitempty"`
	LLMIdentityMaskingEnabled *bool `json:"llm_identity_masking_enabled,omitempty"`
	LLMIdentityBodyAccounts   *bool `json:"llm_identity_body_account_mapping_enabled,omitempty"`
	LLMSecretMaskingEnabled   *bool `json:"llm_secret_masking_enabled,omitempty"`
	// MaxContextTokens 限定这个机器人单次请求最多用掉多少上下文 token。
	// 0 表示不额外限制，跟随提供商配置档的窗口。它只能收紧不能放宽：配置档说
	// 模型只有 32K，这里填 200K 也不会真的发出 200K 的请求。
	MaxContextTokens                int64                     `json:"max_context_tokens,omitempty"`
	RecentMessageLimit              int                       `json:"recent_message_limit,omitempty"`
	HistoryBackfillMessageLimit     int                       `json:"history_backfill_message_limit,omitempty"`
	ContextSummaryThreshold         int                       `json:"context_summary_threshold,omitempty"`
	CrossGroupMemoryEnabled         *bool                     `json:"cross_group_memory_enabled,omitempty"`
	CrossPlatformMemoryEnabled      *bool                     `json:"cross_platform_memory_enabled,omitempty"`
	WorldBookEnabled                *bool                     `json:"world_book_enabled,omitempty"`
	SelfNoteEnabled                 *bool                     `json:"self_note_enabled,omitempty"`
	OwnSpaceEnabled                 *bool                     `json:"own_space_enabled,omitempty"`
	WalletQuickApproveCents         *int                      `json:"wallet_quick_approve_cents,omitempty"`
	WalletAutoApproveCents          *int                      `json:"wallet_auto_approve_cents,omitempty"`
	FeedAutoReplyEnabled            *bool                     `json:"feed_auto_reply_enabled,omitempty"`
	MoodEnabled                     *bool                     `json:"mood_enabled,omitempty"`
	PokeReplyEnabled                *bool                     `json:"poke_reply_enabled,omitempty"`
	DictSegmentEnabled              *bool                     `json:"dict_segment_enabled,omitempty"`
	SemanticSearchEnabled           *bool                     `json:"semantic_search_enabled,omitempty"`
	ProactiveReplyChance            float64                   `json:"proactive_reply_chance,omitempty"`
	ProactiveReplyThreshold         float64                   `json:"proactive_reply_threshold,omitempty"`
	RandomRepeat                    *RandomRepeatConfig       `json:"random_repeat,omitempty"`
	ChatInEnabled                   *bool                     `json:"chat_in_enabled,omitempty"`
	ChatInLevel                     ChatInLevel               `json:"chat_in_level,omitempty"`
	Participation                   *ParticipationPreferences `json:"participation,omitempty"`
	ChatInThreshold                 float64                   `json:"chat_in_threshold,omitempty"`
	ChatInChance                    float64                   `json:"chat_in_chance,omitempty"`
	ChatInCooldownSeconds           int                       `json:"chat_in_cooldown_seconds,omitempty"`
	NaturalInterjectionEnabled      *bool                     `json:"natural_interjection_enabled,omitempty"`
	ReplyRules                      []ReplyRule               `json:"reply_rules,omitempty"`
	MaxBotConcurrency               int                       `json:"max_bot_concurrency,omitempty"`
	RequestTimeoutMS                int64                     `json:"request_timeout_ms,omitempty"`
	ModelRequestTimeoutMS           int64                     `json:"model_request_timeout_ms,omitempty"`
	AgentEnabled                    bool                      `json:"agent_enabled,omitempty"`
	AgentMode                       string                    `json:"agent_mode,omitempty"`
	SubtaskMaxTasks                 int                       `json:"subtask_max_tasks,omitempty"`
	SubtaskMaxConcurrency           int                       `json:"subtask_max_concurrency,omitempty"`
	AgentSkillRoots                 []string                  `json:"agent_skill_roots,omitempty"`
	AgentMCPConfigPath              string                    `json:"agent_mcp_config_path,omitempty"`
	AgentCommandTimeoutMS           int                       `json:"agent_command_timeout_ms,omitempty"`
	AgentCommandSandbox             string                    `json:"agent_command_sandbox,omitempty"`
	AgentCommandSandboxAllowNetwork bool                      `json:"agent_command_sandbox_allow_network,omitempty"`
	AgentBoxAccess                  string                    `json:"agent_box_access,omitempty"`
	AgentBoxDiskLimitMB             int                       `json:"agent_box_disk_limit_mb,omitempty"`
	AgentFileWriteEnabled           bool                      `json:"agent_file_write_enabled,omitempty"`
	AgentBrowserCDPURL              string                    `json:"agent_browser_cdp_url,omitempty"`
	AgentBrowserTimeoutMS           int                       `json:"agent_browser_timeout_ms,omitempty"`
	AgentBrowserScreenshotAccess    *BrowserScreenshotAccess  `json:"agent_browser_screenshot_access,omitempty"`
	AgentBrowserOperationAccess     *BrowserOperationAccess   `json:"agent_browser_operation_access,omitempty"`
	AgentBrowserControlEnabled      bool                      `json:"agent_browser_control_enabled,omitempty"`
	AgentDesktopControlEnabled      bool                      `json:"agent_desktop_control_enabled,omitempty"`
	AgentBrowserBoxDisabled         bool                      `json:"agent_browser_box_disabled,omitempty"`
	AgentSandboxBrowserEnabled      bool                      `json:"agent_sandbox_browser_enabled,omitempty"`

	// 微信只回显绑定的是哪个号；token 只在显式索取时回传，保存时永远不从 payload 读。
	WeixinBotID              string `json:"weixin_bot_id,omitempty"`
	WeixinUserID             string `json:"weixin_user_id,omitempty"`
	WeixinBotToken           string `json:"weixin_bot_token,omitempty"`
	WeixinBotTokenConfigured bool   `json:"weixin_bot_token_configured,omitempty"`

	// iMessage 的服务器密码和 webhook token 只回 configured 标志，显式索取时才回明文。
	IMessageServerURL              string `json:"imessage_server_url,omitempty"`
	IMessagePassword               string `json:"imessage_password,omitempty"`
	IMessagePasswordConfigured     bool   `json:"imessage_password_configured,omitempty"`
	IMessageWebhookToken           string `json:"imessage_webhook_token,omitempty"`
	IMessageWebhookTokenConfigured bool   `json:"imessage_webhook_token_configured,omitempty"`
	IMessagePollSeconds            int    `json:"imessage_poll_seconds,omitempty"`
}

// GroupDisabledMode 决定停用的群还做哪些事。机器人设一份（GroupAdmission），单个群
// 可以在群配置里覆盖。
// 两档都不回复，都把消息落进本地历史，群重新打开后上下文接得上；区别只在要不要为它
// 花后台模型 token。
type GroupDisabledMode string

const (
	// GroupDisabledDormant 彻底休眠：长期记忆提取、会话摘要、语音转写、语义索引
	// 这些后台模型调用全部不跑。空值等同于它，是默认档。
	GroupDisabledDormant GroupDisabledMode = "dormant"
	// GroupDisabledObserve 静默旁观：不回复，但照常提取长期记忆、做摘要和索引，
	// 以前停用的群就是这个行为。
	GroupDisabledObserve GroupDisabledMode = "observe"
)

// Normalized 认得 dormant 和 observe，其余归成空。机器人级的空值就是彻底休眠；
// 群配置里的空值表示跟随机器人，所以显式的 dormant 要留着。
func (m GroupDisabledMode) Normalized() GroupDisabledMode {
	switch value := GroupDisabledMode(strings.ToLower(strings.TrimSpace(string(m)))); value {
	case GroupDisabledDormant, GroupDisabledObserve:
		return value
	default:
		return ""
	}
}

// Observes 报告停用时是否仍旁观学习。
func (m GroupDisabledMode) Observes() bool {
	return m.Normalized() == GroupDisabledObserve
}

// DefaultGroupConfig 返回指定群的默认行为配置，只包含群作用域字段。
func DefaultGroupConfig(groupID string, base BotConfig) GroupConfig {
	base = base.WithDefaults()
	// 只放群自己的状态。触发词、欢迎、上下文预算、撤回回复这些「留空跟随机器人」的
	// 字段一律不抄：抄进来就是一份快照，存盘后机器人页改了也进不了这个群。
	return GroupConfig{
		GroupID: strings.TrimSpace(groupID),
		// 新建的群配置跟着机器人的新群默认走：白名单模式下新群默认不工作，
		// 建一条配置出来不该把它悄悄打开。
		Enabled:                 base.GroupAdmission.NewGroupEnabled(),
		EnabledSet:              true,
		InheritanceMigrated:     true,
		MinimumReplyMemberLevel: 0,
		PluginOverrides:         map[string]bool{},
		PluginSettingOverrides:  PluginSettingOverrides{},
	}
}

// clearInheritedSnapshots 清掉旧版抄进群配置的机器人值。
//
// 旧版新建群配置、每次保存归一化时都把机器人当时的值写进群里，于是「留空跟随机器人」
// 的字段全成了定死的快照。分不出哪些是用户单独填的，只能按值判断：和所属机器人现在
// 的值相同的清成跟随，清完这一刻行为完全不变。不同的保留——它可能是过期快照，也可能
// 是真的单独设置（比如机器人开着、本群特意关掉），没法替用户猜，界面上显示成本群单独
// 设置，想跟随时清空即可。不拿系统默认值比：开关类的「关」往往就是默认值，会把本群
// 特意关掉的设置误清。
//
// 入群欢迎开关旧版是 bool，false 不落盘：读回来的 nil 按旧行为当成关闭再比较，
// 免得机器人开着欢迎时，一批本来不欢迎的群升级后突然开始欢迎。
func (cfg GroupConfig) clearInheritedSnapshots(base BotConfig) GroupConfig {
	bot := base.WithDefaults()
	sameStrings := func(value []string, pick func(BotConfig) []string) bool {
		return len(value) > 0 && slices.Equal(value, cleanStrings(pick(bot)))
	}
	sameBool := func(value *bool, pick func(BotConfig) bool) bool {
		return value != nil && *value == pick(bot)
	}
	clearInt := func(value *int, pick func(BotConfig) int) {
		if *value > 0 && *value == pick(bot) {
			*value = 0
		}
	}
	clearInt64 := func(value *int64, pick func(BotConfig) int64) {
		if *value > 0 && *value == pick(bot) {
			*value = 0
		}
	}
	clearFloat := func(value *float64, pick func(BotConfig) float64) {
		if *value > 0 && *value == pick(bot) {
			*value = 0
		}
	}
	if sameStrings(cfg.GroupTriggers, func(c BotConfig) []string { return c.GroupTriggers }) {
		cfg.GroupTriggers = nil
	}
	if cfg.GroupTriggerMode != "" && cfg.GroupTriggerMode == bot.GroupTriggerMode {
		cfg.GroupTriggerMode = ""
	}
	if cfg.WelcomeEnabled == nil {
		cfg.WelcomeEnabled = boolPointer(false)
	}
	if sameBool(cfg.WelcomeEnabled, func(c BotConfig) bool { return c.WelcomeEnabled }) {
		cfg.WelcomeEnabled = nil
	}
	if cfg.WelcomeMessage != "" && cfg.WelcomeMessage == strings.TrimSpace(bot.WelcomeMessage) {
		cfg.WelcomeMessage = ""
	}
	if cfg.WelcomeMode != "" && cfg.WelcomeMode == bot.WelcomeMode {
		cfg.WelcomeMode = ""
	}
	if sameStrings(cfg.WelcomeTemplates, func(c BotConfig) []string { return c.WelcomeTemplates }) {
		cfg.WelcomeTemplates = nil
	}
	clearInt(&cfg.WelcomeLLMCooldownSeconds, func(c BotConfig) int { return c.WelcomeLLMCooldownSeconds })
	clearInt64(&cfg.MaxContextTokens, func(c BotConfig) int64 { return c.MaxContextTokens })
	clearInt(&cfg.RecentMessageLimit, func(c BotConfig) int { return c.RecentMessageLimit })
	clearInt(&cfg.MaxReplyChars, func(c BotConfig) int { return c.MaxReplyChars })
	clearInt(&cfg.ReplyMaxBubbles, func(c BotConfig) int { return c.ReplyMaxBubbles })
	clearInt(&cfg.DirectReplyChunkSize, func(c BotConfig) int { return c.DirectReplyChunkSize })
	clearInt(&cfg.RecallReplyTTLSeconds, func(c BotConfig) int { return c.RecallReplyTTLSeconds })
	clearInt(&cfg.ChatInCooldownSeconds, func(c BotConfig) int { return c.ChatInCooldownSeconds })
	clearFloat(&cfg.ProactiveReplyChance, func(c BotConfig) float64 { return c.ProactiveReplyChance })
	clearFloat(&cfg.ProactiveReplyThreshold, func(c BotConfig) float64 { return c.ProactiveReplyThreshold })
	clearFloat(&cfg.ChatInThreshold, func(c BotConfig) float64 { return c.ChatInThreshold })
	clearFloat(&cfg.ChatInChance, func(c BotConfig) float64 { return c.ChatInChance })
	if sameBool(cfg.ChatInEnabled, func(c BotConfig) bool { return boolValue(c.ChatInEnabled, true) }) {
		cfg.ChatInEnabled = nil
	}
	if cfg.ChatInLevel != "" && cfg.ChatInLevel == bot.ChatInLevel.Normalized() {
		cfg.ChatInLevel = ""
	}
	if sameBool(cfg.NaturalInterjectionEnabled, func(c BotConfig) bool { return boolValue(c.NaturalInterjectionEnabled, false) }) {
		cfg.NaturalInterjectionEnabled = nil
	}
	if sameBool(cfg.SocialReplyEnabled, func(c BotConfig) bool { return boolValue(c.SocialReplyEnabled, false) }) {
		cfg.SocialReplyEnabled = nil
	}
	if sameBool(cfg.RecallReplyAutoDeleteEnabled, func(c BotConfig) bool { return boolValue(c.RecallReplyAutoDeleteEnabled, false) }) {
		cfg.RecallReplyAutoDeleteEnabled = nil
	}
	if sameBool(cfg.MemberCommandsEnabled, func(c BotConfig) bool { return boolValue(c.MemberCommandsEnabled, true) }) {
		cfg.MemberCommandsEnabled = nil
	}
	cfg.InheritanceMigrated = true
	return cfg
}

// positiveOptionalCount 复制一个可选计数；nil 和不大于 0 的值都当作没填，跟随上级。
// 关掉走 ForwardReplyEnabled，这里不让 0 兼任「关闭」。
func positiveOptionalCount(value *int) *int {
	if value == nil || *value <= 0 {
		return nil
	}
	count := *value
	return &count
}

// WithDefaults 补齐群配置的空值，避免旧数据或局部提交破坏运行时默认行为。
func (cfg GroupConfig) WithDefaults(groupID string, base BotConfig) GroupConfig {
	if cfg.ChatModel != nil {
		cfg.ChatModel = NormalizeGroupChatModel(cfg.ChatModel)
	}
	cfg.ReplyMergeConfidencePercent = max(0, min(100, cfg.ReplyMergeConfidencePercent))
	cfg.sendRetrySettings = cfg.sendRetrySettings.clamped()
	cfg.MarkedBotIDs = cleanStrings(append([]string(nil), cfg.MarkedBotIDs...))
	cfg.Participation = copyParticipation(cfg.Participation)
	defaults := DefaultGroupConfig(groupID, base)
	cfg.GroupID = strings.TrimSpace(cfg.GroupID)
	if cfg.GroupID == "" {
		cfg.GroupID = defaults.GroupID
	}
	cfg.SystemPrompt = strings.TrimSpace(cfg.SystemPrompt)
	if strings.TrimSpace(string(cfg.ResponseMode)) != "" {
		cfg.ResponseMode = cfg.ResponseMode.Normalized()
	}
	// 只有拿到这个群自己那台机器人的配置时才允许继承人设。批量归一化仍可能被
	// 塞进另一台机器人的 base（例如「全部机器人」视图里的单群归一化），这时
	// 宁可让人设留空、运行时按机器人解析，也不能把别人的人设抄进来。
	if cfg.SystemPrompt != "" || cfg.BotProfileID == "" || cfg.BotProfileID == base.ID {
		if knownReplyStyle(string(cfg.ReplyStyle)) && cfg.SystemPrompt == "" {
			cfg.SystemPrompt = inheritedPersonaForStyleMigration(base.SystemPrompt)
		}
		cfg.SystemPrompt = migratePersonaStyle(cfg.SystemPrompt, &cfg.ReplyStyle, &cfg.ActionDescriptionEnabled)
	}
	// 旧版分群的自称、语气词、动作描写只能并进这个群自己的 SOUL.md。群没有自己的
	// 正文时丢掉它们：抄一份机器人的正文进来会让这个群从此和机器人的人设脱钩。
	if cfg.SystemPrompt != "" {
		cfg.SystemPrompt = foldLegacyPersona(cfg.SystemPrompt, nil, cfg.SelfReference, cfg.SentenceEnders, cfg.ActionDescriptionEnabled)
	}
	cfg.ActionDescriptionEnabled = nil
	cfg.SelfReference = ""
	cfg.SentenceEnders = ""
	if !cfg.EnabledSet {
		cfg.Enabled = true
		cfg.EnabledSet = true
	}
	// 下面只做清洗和钳制，不再从机器人补值：空着就是跟随机器人，运行时再取。
	cfg.DisabledMode = cfg.DisabledMode.Normalized()
	cfg.GroupTriggers = cleanStrings(cfg.GroupTriggers)
	cfg.WelcomeMessage = strings.TrimSpace(cfg.WelcomeMessage)
	if strings.TrimSpace(string(cfg.WelcomeMode)) != "" {
		cfg.WelcomeMode = normalizeWelcomeMode(cfg.WelcomeMode)
	}
	cfg.WelcomeTemplates = cleanStrings(cfg.WelcomeTemplates)
	cfg.WelcomeEnabled = copyBoolPointer(cfg.WelcomeEnabled)
	cfg.WelcomeLLMCooldownSeconds = max(0, cfg.WelcomeLLMCooldownSeconds)
	cfg.MaxContextTokens = max(0, cfg.MaxContextTokens)
	if cfg.RecentMessageLimit > 0 {
		cfg.RecentMessageLimit = clampRecentMessageLimit(cfg.RecentMessageLimit)
	}
	cfg.MaxReplyChars = max(0, cfg.MaxReplyChars)
	cfg.ReplyMaxBubbles = max(0, cfg.ReplyMaxBubbles)
	cfg.DirectReplyChunkSize = max(0, cfg.DirectReplyChunkSize)
	cfg.ForwardReplyThreshold = positiveOptionalCount(cfg.ForwardReplyThreshold)
	cfg.ForwardReplyChunkThreshold = positiveOptionalCount(cfg.ForwardReplyChunkThreshold)
	cfg.ForwardReplyEnabled = copyBoolPointer(cfg.ForwardReplyEnabled)
	cfg.ProactiveReplyChance = max(0, min(1, cfg.ProactiveReplyChance))
	cfg.ProactiveReplyThreshold = max(0, min(1, cfg.ProactiveReplyThreshold))
	cfg.RandomRepeat = copyRandomRepeat(cfg.RandomRepeat)
	cfg.ChatInEnabled = copyBoolPointer(cfg.ChatInEnabled)
	cfg.SocialReplyEnabled = copyBoolPointer(cfg.SocialReplyEnabled)
	cfg.ChatInLevel = cfg.ChatInLevel.Normalized()
	cfg.ChatInThreshold = clampChatInRatio(cfg.ChatInThreshold)
	cfg.ChatInChance = clampChatInRatio(cfg.ChatInChance)
	if cfg.ChatInCooldownSeconds < 0 {
		cfg.ChatInCooldownSeconds = 0
	}
	cfg.NaturalInterjectionEnabled = copyBoolPointer(cfg.NaturalInterjectionEnabled)
	if cfg.MinimumReplyMemberLevel < 0 {
		cfg.MinimumReplyMemberLevel = 0
	} else if cfg.MinimumReplyMemberLevel > maximumReplyMemberLevel {
		cfg.MinimumReplyMemberLevel = maximumReplyMemberLevel
	}
	cfg.RecallReplyAutoDeleteEnabled = copyBoolPointer(cfg.RecallReplyAutoDeleteEnabled)
	cfg.MemberCommandsEnabled = copyBoolPointer(cfg.MemberCommandsEnabled)
	cfg.RecallReplyTTLSeconds = max(0, min(maximumRecallReplyTTLSeconds, cfg.RecallReplyTTLSeconds))
	if cfg.PluginOverrides == nil {
		cfg.PluginOverrides = map[string]bool{}
	}
	if cfg.PluginSettingOverrides == nil {
		cfg.PluginSettingOverrides = PluginSettingOverrides{}
	}
	if cfg.ReplyGate != nil {
		normalized := cfg.ReplyGate.WithDefaults()
		cfg.ReplyGate = &normalized
	}
	if cfg.Governance != nil {
		normalized := cfg.Governance.Normalized()
		cfg.Governance = &normalized
	}
	// 旧数据里抄进来的机器人值快照只清一次。必须拿到这个群自己那台机器人才动手：
	// 拿别的机器人比，会把真正的单独设置当成快照清掉。
	if !cfg.InheritanceMigrated && (cfg.BotProfileID == "" || cfg.BotProfileID == base.ID) {
		cfg = cfg.clearInheritedSnapshots(base)
	}
	if cfg.UpdatedAt.IsZero() {
		cfg.UpdatedAt = time.Now()
	}
	return cfg
}

// ConfigForGroup 返回指定群配置。
// ConfigForGroup 找这台机器人在这个群里的配置。
//
// 先按 (机器人, 群) 精确找；找不到再回落到没有机器人标记的老记录——迁移会把它们
// 填上，这里的回落只是保险，避免迁移之前的一瞬间群配置整体失效。
func (s GroupConfigSet) ConfigForGroup(botProfileID, groupID string) (GroupConfig, bool) {
	botProfileID, groupID = strings.TrimSpace(botProfileID), strings.TrimSpace(groupID)
	var legacy *GroupConfig
	for index := range s.Groups {
		cfg := s.Groups[index]
		if cfg.GroupID != groupID {
			continue
		}
		if strings.TrimSpace(cfg.BotProfileID) == botProfileID {
			return cfg, true
		}
		if strings.TrimSpace(cfg.BotProfileID) == "" && legacy == nil {
			legacy = &s.Groups[index]
		}
	}
	if legacy != nil {
		return *legacy, true
	}
	return GroupConfig{}, false
}

// ConfigForGroupAnyProfile 不区分机器人地找这个群的配置，返回排在最前的一份。
//
// 只给「还不知道是哪台机器人在问」的入口用——群管理员自助那条链路的会话里目前
// 没有机器人身份。它保持了改造前的行为；等那条链路把 profile 带上，这个方法就该
// 从调用点撤掉。
func (s GroupConfigSet) ConfigForGroupAnyProfile(groupID string) (GroupConfig, bool) {
	groupID = strings.TrimSpace(groupID)
	for _, cfg := range s.Groups {
		if cfg.GroupID == groupID {
			return cfg, true
		}
	}
	return GroupConfig{}, false
}

// GroupsForProfile 返回这台机器人的全部群配置；botProfileID 留空表示不筛。
func (s GroupConfigSet) GroupsForProfile(botProfileID string) []GroupConfig {
	botProfileID = strings.TrimSpace(botProfileID)
	if botProfileID == "" {
		return append([]GroupConfig(nil), s.Groups...)
	}
	out := make([]GroupConfig, 0, len(s.Groups))
	for _, cfg := range s.Groups {
		if strings.TrimSpace(cfg.BotProfileID) == botProfileID {
			out = append(out, cfg)
		}
	}
	return out
}

// BotConfigResolver 按机器人档案 ID 找回它自己的配置。
//
// 群配置默认跟随它所属的那台机器人，可归一化和写入这两条路径拿到的往往只有
// 「当前这台」。有了这个解析器，批量处理才能一条一条地问「这个群是谁的」，而
// 不是把一台机器人的默认值糊到所有群上。返回 false 表示这个档案已经不在了，
// 调用方回落到传进来的 base。
type BotConfigResolver func(profileID string) (BotConfig, bool)

// baseBot 挑出这条群配置真正该跟随的机器人。
func (cfg GroupConfig) baseBot(base BotConfig, resolve BotConfigResolver) BotConfig {
	profileID := strings.TrimSpace(cfg.BotProfileID)
	if profileID == "" || resolve == nil {
		return base
	}
	if owner, ok := resolve(profileID); ok {
		return owner
	}
	return base
}

// WithDefaultsResolved 先按 bot_profile_id 找出这个群所属的机器人，再补默认值。
// resolve 为空或找不到档案时退回 base，行为与 WithDefaults 一致。
func (cfg GroupConfig) WithDefaultsResolved(groupID string, base BotConfig, resolve BotConfigResolver) GroupConfig {
	return cfg.WithDefaults(groupID, cfg.baseBot(base, resolve))
}

// WithDefaults migrates and normalizes all persisted group policies.
func (s GroupConfigSet) WithDefaults(base BotConfig) GroupConfigSet {
	return s.WithDefaultsResolved(base, nil)
}

// WithDefaultsResolved 归一化整份群配置，每个群各自跟随自己那台机器人。
func (s GroupConfigSet) WithDefaultsResolved(base BotConfig, resolve BotConfigResolver) GroupConfigSet {
	groups := make([]GroupConfig, 0, len(s.Groups))
	for _, cfg := range s.Groups {
		groups = append(groups, cfg.WithDefaultsResolved(cfg.GroupID, base, resolve))
	}
	s.Groups = groups
	return s
}

// Upsert 写入或替换指定群配置。
func (s GroupConfigSet) Upsert(cfg GroupConfig, base BotConfig) GroupConfigSet {
	return s.UpsertResolved(cfg, base, nil)
}

// UpsertResolved 写入或替换指定群配置，按 bot_profile_id 决定跟随哪台机器人。
func (s GroupConfigSet) UpsertResolved(cfg GroupConfig, base BotConfig, resolve BotConfigResolver) GroupConfigSet {
	cfg = cfg.WithDefaultsResolved(cfg.GroupID, base, resolve)
	cfg.EnabledSet = true
	cfg.UpdatedAt = time.Now()
	next := make([]GroupConfig, 0, len(s.Groups)+1)
	replaced := false
	for _, existing := range s.Groups {
		// 同一个群号在不同机器人下是两份配置，只替换属于同一台的那一份。
		if existing.GroupID == cfg.GroupID && strings.TrimSpace(existing.BotProfileID) == strings.TrimSpace(cfg.BotProfileID) {
			next = append(next, cfg)
			replaced = true
			continue
		}
		next = append(next, existing)
	}
	if !replaced {
		next = append(next, cfg)
	}
	s.Groups = next
	return s
}

const (
	DefaultProfileName = "默认机器人"
	DefaultPlatform    = PlatformOneBotV11
)

// ProfileSet 是全部机器人的配置。没有「当前」或「激活」的那一台：运行时按消息所属的
// 机器人取配置，WebUI 编辑哪一台由前端自己记。旧数据里的 active_id 字段读取时直接忽略。
type ProfileSet struct {
	Profiles []BotConfig `json:"profiles"`
	// MessageRelays 是「消息互通」的链路表。它跨机器人，不属于任何一台，所以
	// 放在配置集这一层而不是单台机器人的配置里。
	MessageRelays []MessageRelayPair `json:"message_relays,omitempty"`
}

var (
	ErrMissingOneBotEndpoint  = errors.New("diana: onebot reverse websocket endpoint is required")
	ErrMissingTelegramToken   = errors.New("assistant: telegram bot token is required")
	ErrInvalidTelegramToken   = errors.New("Telegram Bot Token 格式无效，应为 @BotFather 提供的「数字ID:密钥」格式")
	ErrInvalidTelegramAPIBase = errors.New("assistant: telegram api base url must be http(s)")
	ErrInvalidOneBotEndpoint  = errors.New("diana: onebot reverse websocket endpoint must use ws or wss and include a host")
	ErrBotDisabled            = errors.New("diana: bot is disabled")

	ErrMissingQQCredentials       = errors.New("assistant: qq official bot app id and app secret are required")
	ErrInvalidWeixinBaseURL       = errors.New("assistant: weixin base url must be an https weixin.qq.com address")
	ErrMissingIMessageCredentials = errors.New("assistant: bluebubbles server url and password are required")
	ErrInvalidIMessageServerURL   = errors.New("assistant: bluebubbles server url must be http(s)")
	ErrInvalidIMessagePoll        = errors.New("assistant: imessage poll interval must be 0 or between 5 and 3600 seconds")
	ErrWeakIMessageWebhookToken   = errors.New("assistant: imessage webhook token must be at least 16 characters")
)

// NewProfileSet 基于单个机器人配置创建配置集。
func NewProfileSet(cfg BotConfig) ProfileSet {
	profile := cfg.WithDefaults()
	profile.ID = uuid.NewString()
	return ProfileSet{Profiles: []BotConfig{profile}}
}

// WithMessageRelays 换一整份互通配置。
func (s ProfileSet) WithMessageRelays(pairs []MessageRelayPair) ProfileSet {
	s.MessageRelays = pairs
	return s.WithDefaults()
}

// WithProfileEnabled 只切换单台机器人的启用状态，其余档案原样保留。
// 档案不存在时返回 ok=false，调用方按 404 处理。
func (s ProfileSet) WithProfileEnabled(id string, enabled bool) (ProfileSet, bool) {
	id = strings.TrimSpace(id)
	profiles := make([]BotConfig, len(s.Profiles))
	copy(profiles, s.Profiles)
	for i := range profiles {
		if strings.TrimSpace(profiles[i].ID) != id {
			continue
		}
		profiles[i].Enabled = enabled
		s.Profiles = profiles
		return s.WithDefaults(), true
	}
	return s, false
}

// WithAgentBrowser 只改一台机器人的交互式浏览器接入参数。
//
// 单独开一条路而不是让界面回存整份配置：交互式浏览器的入口在扩展页，那一页没有、
// 也不该有整份机器人配置。把整份配置读出来改一个字段再存回去，等于让这一页替所有
// 别的字段负责——凭据、平台连接、人设，任何一处读回来是脱敏值就会被写坏。
func (s ProfileSet) WithAgentBrowser(id, cdpURL string, timeoutMS int, screenshotAccess *BrowserScreenshotAccess, operationAccess *BrowserOperationAccess) (ProfileSet, bool) {
	id = strings.TrimSpace(id)
	profiles := make([]BotConfig, len(s.Profiles))
	copy(profiles, s.Profiles)
	for i := range profiles {
		if strings.TrimSpace(profiles[i].ID) != id {
			continue
		}
		profiles[i].AgentBrowserCDPURL = strings.TrimSpace(cdpURL)
		profiles[i].AgentBrowserTimeoutMS = timeoutMS
		// nil 表示界面没提交这一项，保留原值。
		if screenshotAccess != nil {
			profiles[i].AgentBrowserScreenshotAccess = screenshotAccess.WithDefaults()
		}
		if operationAccess != nil {
			profiles[i].AgentBrowserOperationAccess = operationAccess.WithDefaults()
		}
		s.Profiles = profiles
		// WithDefaults 会把空地址和越界超时补回默认值，省得界面自己复述一遍规则。
		return s.WithDefaults(), true
	}
	return s, false
}

// WithAllProfilesEnabled 把全部机器人的启用状态统一改成 enabled。
func (s ProfileSet) WithAllProfilesEnabled(enabled bool) ProfileSet {
	profiles := make([]BotConfig, len(s.Profiles))
	copy(profiles, s.Profiles)
	for i := range profiles {
		profiles[i].Enabled = enabled
	}
	s.Profiles = profiles
	return s.WithDefaults()
}

// NormalizeProfileName 规范化机器人配置名称。
func NormalizeProfileName(name string) string {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		return trimmed
	}
	return DefaultProfileName
}

// ConfigForProfile 按 ID 取出这台机器人的配置。
func (s ProfileSet) ConfigForProfile(id string) (BotConfig, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return BotConfig{}, false
	}
	for _, profile := range s.Profiles {
		if strings.TrimSpace(profile.ID) == id {
			return profile.WithDefaults(), true
		}
	}
	return BotConfig{}, false
}

// Resolver 把配置集包成 BotConfigResolver，供群配置按机器人归一化使用。
func (s ProfileSet) Resolver() BotConfigResolver {
	return s.ConfigForProfile
}

// Delete 从配置集中删除指定机器人配置。
func (s ProfileSet) Delete(id string) ProfileSet {
	id = strings.TrimSpace(id)
	if len(s.Profiles) == 0 {
		return s
	}
	next := make([]BotConfig, 0, len(s.Profiles))
	for _, profile := range s.Profiles {
		if profile.ID == id {
			continue
		}
		next = append(next, profile)
	}
	s.Profiles = next
	// 机器人没了，指向它的互通链路也就断了。留着只会让转发一直往一个不存在的
	// 机器人发，然后每条消息都在日志里失败一次。
	s.MessageRelays = messageRelaysWithoutProfile(s.MessageRelays, id)
	return s
}

// WithDefaults 补齐机器人配置集的默认字段和唯一 ID。
func (s ProfileSet) WithDefaults() ProfileSet {
	s.MessageRelays = NormalizeMessageRelays(s.MessageRelays)
	if len(s.Profiles) > 0 {
		profiles := make([]BotConfig, len(s.Profiles))
		copy(profiles, s.Profiles)
		s.Profiles = profiles
	}
	seen := make(map[string]struct{}, len(s.Profiles))
	for i := range s.Profiles {
		id := strings.TrimSpace(s.Profiles[i].ID)
		if id == "" {
			id = uuid.NewString()
		}
		if _, ok := seen[id]; ok {
			id = uuid.NewString()
		}
		seen[id] = struct{}{}
		s.Profiles[i].ID = id
		s.Profiles[i] = s.Profiles[i].WithDefaults()
	}
	return s
}

// DefaultBotConfig 返回 OneBot v11 机器人默认配置。
func DefaultBotConfig() BotConfig {
	// 默认不开启机器人，避免首次启动服务就暴露 OneBot 连接面。
	return BotConfig{
		StickerReplyOrder:       StickerReplyOrderBefore,
		ReplyFilterRules:        defaultReplyFilterRules(),
		ReplySplitRules:         defaultReplySplitRules(),
		Name:                    DefaultProfileName,
		Platform:                DefaultPlatform,
		Enabled:                 false,
		OneBotReverseWSEndpoint: "ws://127.0.0.1:18080/onebot/v11/ws",
		GroupTriggers:           []string{"Diana", "diana"},
		GroupTriggerMode:        defaultAliasTriggerMode,
		// 引用和 @ 默认交给模型自己判断。「每条都带」和「一条都不带」都不像真人，
		// 而 auto 拿得到插话人数这类算得出来的信号（见 replyDecorationPrompt），
		// 冷清时不带、需要点名时才带。
		ReplyReferenceMode:        ReplyDecorationAuto,
		MentionUserMode:           ReplyDecorationAuto,
		DisabledGroups:            []string{},
		DisabledUsers:             []string{},
		GroupAdmission:            GroupAdmission{}.WithDefaults(),
		PrivateAdmission:          PrivateAdmission{}.WithDefaults(),
		WelcomeEnabled:            false,
		WelcomeMessage:            "欢迎加入本群，可以直接 @我 开始聊天。",
		WelcomeMode:               WelcomeModeFixed,
		WelcomeLLMCooldownSeconds: defaultWelcomeLLMCooldownSeconds,
		SystemPrompt:              defaultSystemPrompt,
		ResponseMode:              ResponseModeStandard,
		ErrorReplyPrefix:          "出错了：",
		SendRetryAttempts:         3,
		// 连发间隔和每条长度取的是聊天体量：几百字一坨、300ms 连发怎么看都不像
		// 真人。这两个数原先是群友风格在 apply 里钳出来的，风格不再改配置之后
		// 搬到这里当默认值——想要长一点的气泡、快一点的连发就在 WebUI 里改。
		SendChunkIntervalMS:          chatSendChunkIntervalMS,
		TypingDelayEnabled:           boolPointer(true),
		PrivateClosingGrace:          defaultPrivateClosingGrace,
		InboundGroupConcurrency:      defaultInboundGroupConcurrency,
		InboundPrivateConcurrency:    defaultInboundPrivateConcurrency,
		ChatInEnabled:                boolPointer(true),
		ChatInLevel:                  defaultChatInLevel,
		NaturalInterjectionEnabled:   boolPointer(false),
		ReplyMergeConfidencePercent:  defaultReplyMergeConfidencePercent,
		MaxReplyChars:                3500,
		ReplyMaxBubbles:              replyMaxChatBubbles,
		ForwardReplyChunkThreshold:   forwardReplyChunkCountThreshold,
		ForwardReplyEnabled:          boolPointer(false),
		DirectReplyChunkSize:         chatReplyChunkSize,
		ForwardReplyThreshold:        defaultForwardReplyThreshold,
		RecallReplyMode:              RecallReplyModeOriginalForward,
		RefusalStrategy:              RefusalStrategySmart,
		LLMStreamingEnabled:          boolPointer(true),
		RecallReplyAutoDeleteEnabled: boolPointer(false),
		RecallReplyTTLSeconds:        defaultRecallReplyTTLSeconds,
		MemberCommandsEnabled:        boolPointer(true),
		LLMIdentityMaskingEnabled:    boolPointer(true),
		LLMIdentityBodyAccounts:      boolPointer(true),
		LLMSecretMaskingEnabled:      boolPointer(true),
		BotReplyLoopDetectionEnabled: boolPointer(false),
		ReplySemanticDedupEnabled:    boolPointer(true),
		ReplySuppressionEnabled:      boolPointer(true),
		ReplySuppressionMinMinutes:   defaultReplySuppressionMinMinutes,
		ReplySuppressionMaxMinutes:   defaultReplySuppressionMaxMinutes,
		BotReplyLoopThreshold:        defaultBotReplyLoopThreshold,
		ReplyRefusalThreshold:        defaultReplyRefusalThreshold,
		ReplySafetyMasterEnabled:     boolPointer(false),
		TelegramRichMessages:         boolPointer(true),
		TelegramSuppressBotMessages:  boolPointer(true),
		QQTypingEnabled:              boolPointer(true),
		NotebookSharedScopeEnabled:   boolPointer(true),
		HistoryBackfillMessageLimit:  1,
		ContextSummaryThreshold:      100,
		CrossGroupMemoryEnabled:      boolPointer(false),
		CrossPlatformMemoryEnabled:   boolPointer(false),
		WorldBookEnabled:             boolPointer(true),
		SelfNoteEnabled:              boolPointer(false),
		OwnSpaceEnabled:              boolPointer(false),
		FeedAutoReplyEnabled:         boolPointer(false),
		MoodEnabled:                  boolPointer(false),
		PokeReplyEnabled:             boolPointer(false),
		DictSegmentEnabled:           boolPointer(false),
		SemanticSearchEnabled:        boolPointer(false),
		ProactiveReplyChance:         defaultProactiveReplyChance,
		ProactiveReplyThreshold:      defaultProactiveReplyThreshold,
		ReplyRules:                   []ReplyRule{},
		MaxBotConcurrency:            8,
		RequestTimeout:               180 * time.Second,
		AgentEnabled:                 true,
		// 新建的机器人默认标准模式，安全模式由主人在设置里明确选择。
		// 存量机器人不受影响，它们的模式由 migrateAgentMode 按旧开关换算。
		AgentMode:             AgentModeStandard,
		SubtaskMaxTasks:       defaultSubtaskMaxTasks,
		SubtaskMaxConcurrency: defaultSubtaskMaxConcurrency,
		AgentSkillRoots:       []string{},
		AgentCommandTimeoutMS: agent.DefaultCommandTimeoutMS,
		AgentCommandSandbox:   agent.CommandSandboxAuto,
		// 写入锁在数据目录下的 workspace 里，碰不到配置和数据库，所以默认打开。
		AgentFileWriteEnabled: true,
		AgentBrowserCDPURL:    defaultAgentBrowserCDPURL,
		AgentBrowserTimeoutMS: agent.DefaultBrowserTimeoutMS,
	}
}

// WithDefaults 补齐 OneBot v11 机器人配置默认值。
const (
	defaultRecentMessageLimit = 40
	minRecentMessageLimit     = 5
	maxRecentMessageLimit     = 200
)

// clampRecentMessageLimit 把「最近消息条数」收进 5–200；0 或负数取默认 40。
func clampRecentMessageLimit(limit int) int {
	if limit <= 0 {
		return defaultRecentMessageLimit
	}
	return min(max(limit, minRecentMessageLimit), maxRecentMessageLimit)
}

func (cfg BotConfig) WithDefaults() BotConfig {
	cfg.ImageGenerationCooldownSeconds = min(max(cfg.ImageGenerationCooldownSeconds, 0), 86400)
	cfg.VideoGenerationCooldownSeconds = min(max(cfg.VideoGenerationCooldownSeconds, 0), 86400)
	cfg.StickerReplyOrder = normalizeStickerReplyOrder(cfg.StickerReplyOrder)
	cfg.ReplyMergeConfidencePercent = normalizeReplyMergeConfidencePercent(cfg.ReplyMergeConfidencePercent)
	cfg.Participation = copyParticipation(cfg.Participation)
	defaults := DefaultBotConfig()
	hasResponseMode := strings.TrimSpace(string(cfg.ResponseMode)) != ""
	// WithDefaults 会补齐运行所需的安全默认值，同时清理重复触发词/禁用群。
	cfg.Name = NormalizeProfileName(cfg.Name)
	cfg.Platform = NormalizePlatformID(cfg.Platform)
	if cfg.OneBotTransport == "" {
		cfg.OneBotTransport = OneBotTransportReverseWS
	}
	if strings.TrimSpace(cfg.OneBotReverseWSEndpoint) == "" {
		cfg.OneBotReverseWSEndpoint = defaults.OneBotReverseWSEndpoint
	}
	if len(cfg.GroupTriggers) == 0 {
		cfg.GroupTriggers = append([]string(nil), defaults.GroupTriggers...)
	}
	if cfg.DisabledGroups == nil {
		cfg.DisabledGroups = append([]string(nil), defaults.DisabledGroups...)
	}
	cfg = cfg.migrateDisabledUsers()
	cfg.GroupAdmission = cfg.GroupAdmission.WithDefaults()
	cfg.PrivateAdmission = cfg.PrivateAdmission.WithDefaults()
	if cfg.ReplyGate != nil {
		normalized := cfg.ReplyGate.WithDefaults()
		cfg.ReplyGate = &normalized
	}
	cfg.ProactiveMessaging = cfg.ProactiveMessaging.normalized()
	if strings.TrimSpace(cfg.SystemPrompt) == "" {
		cfg.SystemPrompt = defaults.SystemPrompt
	} else {
		cfg.SystemPrompt = strings.TrimSpace(cfg.SystemPrompt)
	}
	if cfg.ReplyComposer != "maibot" {
		cfg.ReplyComposer = ""
	}
	cfg.MaiBotReplyStyle = strings.TrimSpace(cfg.MaiBotReplyStyle)
	if cfg.ReplySplitRules == nil {
		cfg.ReplySplitRules = defaults.ReplySplitRules
	} else {
		cfg.ReplySplitRules = cleanStrings(cfg.ReplySplitRules)
	}
	if cfg.ReplyFilterRules == nil {
		cfg.ReplyFilterRules = defaults.ReplyFilterRules
	} else {
		cfg.ReplyFilterRules = cleanStrings(cfg.ReplyFilterRules)
	}
	if hasResponseMode {
		cfg.ResponseMode = cfg.ResponseMode.Normalized()
	} else {
		// Existing installations may already have hand-tuned chat-in values.
		cfg.ResponseMode = ResponseModeCustom
	}
	cfg.SystemPrompt = migratePersonaStyle(cfg.SystemPrompt, &cfg.ReplyStyle, &cfg.ActionDescriptionEnabled)
	// 旧版的品格层、自称、语气词、动作描写并进 SOUL.md 后清空，见 persona_legacy.go。
	cfg.SystemPrompt = foldLegacyPersona(cfg.SystemPrompt, cfg.Soul.Normalized(), cfg.SelfReference, cfg.SentenceEnders, cfg.ActionDescriptionEnabled)
	cfg.Soul = nil
	cfg.PersonaMode = ""
	cfg.ActionDescriptionEnabled = nil
	cfg.SelfReference = ""
	cfg.SentenceEnders = ""
	cfg.PromptOverrides = normalizePromptOverrides(cfg.PromptOverrides)
	cfg.RandomRepeat = copyRandomRepeat(cfg.RandomRepeat)
	if cfg.ChatInEnabled == nil {
		cfg.ChatInEnabled = defaults.ChatInEnabled
	}
	if !cfg.ChatInLevel.Valid() {
		cfg.ChatInLevel = defaults.ChatInLevel
	} else {
		cfg.ChatInLevel = cfg.ChatInLevel.Normalized()
	}
	cfg.ChatInThreshold = clampChatInRatio(cfg.ChatInThreshold)
	cfg.ChatInChance = clampChatInRatio(cfg.ChatInChance)
	if cfg.ChatInCooldownSeconds < 0 {
		cfg.ChatInCooldownSeconds = 0
	}
	if cfg.NaturalInterjectionEnabled == nil {
		cfg.NaturalInterjectionEnabled = copyBoolPointer(defaults.NaturalInterjectionEnabled)
	}
	if hasResponseMode {
		cfg.ResponseMode.apply(&cfg)
	}
	if strings.TrimSpace(cfg.WelcomeMessage) == "" {
		cfg.WelcomeMessage = defaults.WelcomeMessage
	}
	cfg.WelcomeMode = normalizeWelcomeMode(cfg.WelcomeMode)
	cfg.WelcomeTemplates = cleanStrings(cfg.WelcomeTemplates)
	if cfg.WelcomeLLMCooldownSeconds <= 0 {
		cfg.WelcomeLLMCooldownSeconds = defaults.WelcomeLLMCooldownSeconds
	}
	if strings.TrimSpace(cfg.ErrorReplyPrefix) == "" {
		cfg.ErrorReplyPrefix = defaults.ErrorReplyPrefix
	}
	if cfg.SendRetryAttempts <= 0 {
		cfg.SendRetryAttempts = defaults.SendRetryAttempts
	}
	if cfg.SendRetryAttempts > 5 {
		cfg.SendRetryAttempts = 5
	}
	cfg.sendRetrySettings = cfg.sendRetrySettings.clamped().withFallback(defaultSendRetrySettings())
	if cfg.ReplyReferenceMode == "" {
		cfg.ReplyReferenceMode = defaults.ReplyReferenceMode
	}
	cfg.ModelDisclosure = normalizeModelDisclosure(cfg.ModelDisclosure)
	cfg.RepositoryDisclosure = normalizeRepositoryDisclosure(cfg.RepositoryDisclosure)
	if cfg.MentionUserMode == "" {
		cfg.MentionUserMode = defaults.MentionUserMode
	}
	if cfg.SendChunkIntervalMS <= 0 {
		cfg.SendChunkIntervalMS = defaults.SendChunkIntervalMS
	}
	if cfg.SendChunkIntervalMS > 5000 {
		cfg.SendChunkIntervalMS = 5000
	}
	cfg.TypingDelayPerCharMS = max(0, min(maxTypingDelayPerCharMS, cfg.TypingDelayPerCharMS))
	if cfg.TypingDelayEnabled == nil {
		cfg.TypingDelayEnabled = boolPointer(!typingDelayDefaultDisabled.Load())
	}
	// 0 表示没配过，用默认；负数是明显的错值，同样退回默认。想「第一声再见就
	// 不回」的人把它设成 1，那是配置的自由，不是这里该纠正的。
	if cfg.PrivateClosingGrace < 0 {
		cfg.PrivateClosingGrace = 0
	}
	if cfg.PrivateClosingGrace == 0 {
		cfg.PrivateClosingGrace = defaults.PrivateClosingGrace
	}
	// 0 或负数表示没配过，用默认；上限一天、二十次，再大就等于永久屏蔽或永不屏蔽，
	// 那两种分别该用拉黑和总开关。
	cfg.ReplySuppressionMinMinutes = replySuppressionMinMinutes(cfg)
	cfg.ReplySuppressionMaxMinutes = replySuppressionMaxMinutes(cfg)
	cfg.BotReplyLoopThreshold = botReplyLoopThreshold(cfg)
	cfg.ReplyRefusalThreshold = replyRefusalThreshold(cfg)
	if cfg.InboundGroupConcurrency <= 0 {
		cfg.InboundGroupConcurrency = defaults.InboundGroupConcurrency
	}
	if cfg.InboundGroupConcurrency > maxInboundSessionConcurrency {
		cfg.InboundGroupConcurrency = maxInboundSessionConcurrency
	}
	if cfg.InboundPrivateConcurrency <= 0 {
		cfg.InboundPrivateConcurrency = defaults.InboundPrivateConcurrency
	}
	if cfg.InboundPrivateConcurrency > maxInboundSessionConcurrency {
		cfg.InboundPrivateConcurrency = maxInboundSessionConcurrency
	}
	// 单次输入默认不设上限，-1 表示不限制；填了正数才截，太小会把正常消息也截掉，最少 MinMaxInputChars。
	if cfg.MaxInputChars <= 0 {
		cfg.MaxInputChars = MaxInputCharsUnlimited
	} else {
		cfg.MaxInputChars = max(cfg.MaxInputChars, MinMaxInputChars)
	}
	if cfg.MaxReplyChars <= 0 {
		cfg.MaxReplyChars = defaults.MaxReplyChars
	}
	if cfg.DirectReplyChunkSize <= 0 {
		cfg.DirectReplyChunkSize = defaults.DirectReplyChunkSize
	}
	if cfg.ReplyMaxBubbles <= 0 {
		cfg.ReplyMaxBubbles = defaults.ReplyMaxBubbles
	}
	// 两个合并转发阈值上 0 是「关掉这条触发」，不是「没填」：这里不能回落到
	// 默认值，否则用户清空输入框就被默认值顶回去，关不掉。新建配置的默认值由
	// DefaultBotConfig 给，群级覆盖同样只做钳零。
	cfg.ForwardReplyChunkThreshold = max(0, cfg.ForwardReplyChunkThreshold)
	cfg.ForwardReplyThreshold = max(0, cfg.ForwardReplyThreshold)
	// 旧配置没有总开关：两个阈值都是 0 的本来就不会出卡片，记成关闭；填过阈值的
	// 记成开启。这样升级后行为不变，开关显示的也是实际状态。
	if cfg.ForwardReplyEnabled == nil {
		cfg.ForwardReplyEnabled = boolPointer(cfg.ForwardReplyThreshold > 0 || cfg.ForwardReplyChunkThreshold > 0)
	}
	cfg.RecallReplyMode = normalizeRecallReplyMode(cfg.RecallReplyMode)
	cfg.ImageInputMode = normalizeImageInputMode(cfg.ImageInputMode)
	cfg.RefusalStrategy = normalizeRefusalStrategy(cfg.RefusalStrategy)
	if cfg.LLMStreamingEnabled == nil {
		cfg.LLMStreamingEnabled = copyBoolPointer(defaults.LLMStreamingEnabled)
	}
	if cfg.RecallReplyAutoDeleteEnabled == nil {
		cfg.RecallReplyAutoDeleteEnabled = copyBoolPointer(defaults.RecallReplyAutoDeleteEnabled)
	}
	if cfg.MemberCommandsEnabled == nil {
		cfg.MemberCommandsEnabled = copyBoolPointer(defaults.MemberCommandsEnabled)
	}
	if cfg.RecallReplyTTLSeconds <= 0 {
		cfg.RecallReplyTTLSeconds = defaults.RecallReplyTTLSeconds
	} else if cfg.RecallReplyTTLSeconds > maximumRecallReplyTTLSeconds {
		cfg.RecallReplyTTLSeconds = maximumRecallReplyTTLSeconds
	}
	if cfg.LLMIdentityMaskingEnabled == nil {
		cfg.LLMIdentityMaskingEnabled = boolPointer(true)
	}
	if cfg.LLMSecretMaskingEnabled == nil {
		cfg.LLMSecretMaskingEnabled = boolPointer(true)
	}
	if cfg.LLMIdentityBodyAccounts == nil {
		cfg.LLMIdentityBodyAccounts = boolPointer(true)
	}
	if cfg.ReplySafetyMasterEnabled == nil {
		cfg.ReplySafetyMasterEnabled = boolPointer(false)
	}
	if cfg.NotebookSharedScopeEnabled == nil {
		cfg.NotebookSharedScopeEnabled = boolPointer(true)
	}
	if cfg.BotReplyLoopDetectionEnabled == nil {
		cfg.BotReplyLoopDetectionEnabled = boolPointer(false)
	}
	if cfg.ReplySemanticDedupEnabled == nil {
		cfg.ReplySemanticDedupEnabled = boolPointer(true)
	}
	if cfg.ReplySuppressionEnabled == nil {
		cfg.ReplySuppressionEnabled = boolPointer(true)
	}
	if cfg.TelegramRichMessages == nil {
		cfg.TelegramRichMessages = boolPointer(true)
	}
	if cfg.TelegramSuppressBotMessages == nil {
		cfg.TelegramSuppressBotMessages = boolPointer(true)
	}
	if cfg.QQTypingEnabled == nil {
		cfg.QQTypingEnabled = boolPointer(true)
	}
	if cfg.MaxContextTokens < 0 {
		cfg.MaxContextTokens = 0
	}
	cfg.RecentMessageLimit = clampRecentMessageLimit(cfg.RecentMessageLimit)
	if cfg.HistoryBackfillMessageLimit <= 0 {
		cfg.HistoryBackfillMessageLimit = defaults.HistoryBackfillMessageLimit
	}
	if cfg.HistoryBackfillMessageLimit > 100 {
		cfg.HistoryBackfillMessageLimit = 100
	}
	if cfg.ContextSummaryThreshold <= 0 {
		cfg.ContextSummaryThreshold = defaults.ContextSummaryThreshold
	}
	cfg.ContextSummaryThreshold = contextSummaryTriggerThreshold(sideHistoryLookback, cfg.ContextSummaryThreshold)
	if cfg.CrossGroupMemoryEnabled == nil {
		cfg.CrossGroupMemoryEnabled = boolPointer(false)
	}
	if cfg.CrossPlatformMemoryEnabled == nil {
		cfg.CrossPlatformMemoryEnabled = boolPointer(false)
	}
	if cfg.WorldBookEnabled == nil {
		cfg.WorldBookEnabled = boolPointer(true)
	}
	if cfg.SelfNoteEnabled == nil {
		cfg.SelfNoteEnabled = boolPointer(false)
	}
	if cfg.OwnSpaceEnabled == nil {
		cfg.OwnSpaceEnabled = boolPointer(false)
	}
	if cfg.FeedAutoReplyEnabled == nil {
		cfg.FeedAutoReplyEnabled = boolPointer(false)
	}
	if cfg.MoodEnabled == nil {
		cfg.MoodEnabled = boolPointer(false)
	}
	if cfg.PokeReplyEnabled == nil {
		cfg.PokeReplyEnabled = boolPointer(false)
	}
	if cfg.DictSegmentEnabled == nil {
		cfg.DictSegmentEnabled = boolPointer(false)
	}
	if cfg.SemanticSearchEnabled == nil {
		cfg.SemanticSearchEnabled = boolPointer(false)
	}
	if cfg.ProactiveReplyChance <= 0 {
		cfg.ProactiveReplyChance = defaults.ProactiveReplyChance
	}
	if cfg.ProactiveReplyChance > 1 {
		cfg.ProactiveReplyChance = 1
	}
	if cfg.ProactiveReplyThreshold <= 0 {
		cfg.ProactiveReplyThreshold = defaults.ProactiveReplyThreshold
	}
	if cfg.ProactiveReplyThreshold > 1 {
		cfg.ProactiveReplyThreshold = 1
	}
	if cfg.MaxBotConcurrency <= 0 {
		cfg.MaxBotConcurrency = defaults.MaxBotConcurrency
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = defaults.RequestTimeout
	}
	// 空值留空：那表示还没迁移过，由加载路径按旧开关换算，这里不替它做决定。
	cfg.AgentMode = NormalizeAgentMode(cfg.AgentMode)
	cfg.AgentEnabled = true
	if cfg.SubtaskMaxTasks <= 0 {
		cfg.SubtaskMaxTasks = defaults.SubtaskMaxTasks
	}
	if cfg.SubtaskMaxTasks > maximumSubtaskMaxTasks {
		cfg.SubtaskMaxTasks = maximumSubtaskMaxTasks
	}
	if cfg.SubtaskMaxConcurrency <= 0 {
		cfg.SubtaskMaxConcurrency = defaults.SubtaskMaxConcurrency
	}
	if cfg.SubtaskMaxConcurrency > maximumSubtaskMaxConcurrency {
		cfg.SubtaskMaxConcurrency = maximumSubtaskMaxConcurrency
	}
	if cfg.LegacyAgentMemberCommandEnabled && strings.TrimSpace(cfg.AgentBoxAccess) == "" {
		cfg.AgentBoxAccess = BoxAccessAll
	}
	cfg.LegacyAgentMemberCommandEnabled = false
	cfg.AgentBoxAccess = NormalizeBoxAccess(cfg.AgentBoxAccess)
	if cfg.AgentBoxDiskLimitMB <= 0 {
		cfg.AgentBoxDiskLimitMB = DefaultBoxDiskLimitMB
	}
	cfg.AgentBoxDiskLimitMB = max(cfg.AgentBoxDiskLimitMB, minBoxDiskLimitMB)
	if cfg.AgentCommandTimeoutMS <= 0 {
		cfg.AgentCommandTimeoutMS = defaults.AgentCommandTimeoutMS
	}
	if cfg.AgentCommandTimeoutMS > agent.MaxAllowedCommandTimeoutMS {
		cfg.AgentCommandTimeoutMS = agent.MaxAllowedCommandTimeoutMS
	}
	// 未知值按 auto 处理而不是静默关掉：配置写错不该变成「沙盒没了」。
	cfg.AgentCommandSandbox = agent.NormalizeCommandSandboxMode(cfg.AgentCommandSandbox)
	cfg.AgentBrowserScreenshotAccess = cfg.AgentBrowserScreenshotAccess.WithDefaults()
	cfg.AgentBrowserOperationAccess = cfg.AgentBrowserOperationAccess.WithDefaults()
	if cfg.AgentBrowserTimeoutMS <= 0 {
		cfg.AgentBrowserTimeoutMS = defaults.AgentBrowserTimeoutMS
	}
	if cfg.AgentBrowserTimeoutMS > agent.MaxAllowedBrowserTimeoutMS {
		cfg.AgentBrowserTimeoutMS = agent.MaxAllowedBrowserTimeoutMS
	}
	if strings.TrimSpace(cfg.AgentBrowserCDPURL) == "" {
		cfg.AgentBrowserCDPURL = defaults.AgentBrowserCDPURL
	}
	agentDefaults := agent.Config{
		WorkDir:       AgentWorkspaceDir(),
		SkillRoots:    cfg.AgentSkillRoots,
		MCPConfigPath: cfg.AgentMCPConfigPath,
	}.WithDefaults()
	cfg.AgentSkillRoots = cleanStrings(agentDefaults.SkillRoots)
	cfg.AgentMCPConfigPath = agentDefaults.MCPConfigPath
	cfg.GroupTriggers = cleanStrings(cfg.GroupTriggers)
	cfg.DisabledGroups = cleanStrings(cfg.DisabledGroups)
	cfg.MarkedBotIDs = cleanStrings(append([]string(nil), cfg.MarkedBotIDs...))
	cfg.AdminIDs = normalizeAdminIDs(cfg.AdminIDs, cfg.OwnerID)
	cfg.ReplyRules = normalizeReplyRules(cfg.ReplyRules)
	cfg.ModelRecoveryPolicy, cfg.ModelRoles = normalizeModelRecoveryConfig(cfg.ModelRecoveryPolicy, cfg.ModelRoles)
	cfg.WebSearch = normalizeWebSearchAssignment(cfg.WebSearch)
	cfg.WebSearchOverride = normalizeWebSearchAssignment(cfg.WebSearchOverride)
	return cfg
}

// Validate 校验 OneBot v11 机器人配置是否可运行。
func (cfg BotConfig) Validate() error {
	if cfg.ModelRequestTimeout < 0 {
		return fmt.Errorf("单次模型请求超时必须为非负数且不超过 %d 毫秒", int64((1<<63-1)/time.Millisecond))
	}
	if err := cfg.WebSearchOverride.Validate(); err != nil {
		return err
	}
	if len(cfg.WelcomeTemplates) > 50 {
		return fmt.Errorf("欢迎词模板最多 50 条")
	}
	for _, template := range cfg.WelcomeTemplates {
		if len([]rune(template)) > 200 {
			return fmt.Errorf("欢迎词模板不能超过 200 字")
		}
	}
	if cfg.WelcomeLLMCooldownSeconds < 0 || cfg.WelcomeLLMCooldownSeconds > 24*60*60 {
		return fmt.Errorf("欢迎词 LLM 冷却必须在 0 到 86400 秒之间")
	}
	if err := cfg.ProactiveMessaging.validate(); err != nil {
		return err
	}
	if criteria := strings.TrimSpace(cfg.ProactiveReplyExtraCriteria); len([]rune(criteria)) > routerCriteriaMaxRunes {
		return fmt.Errorf("主动回复补充判据不能超过 %d 字", routerCriteriaMaxRunes)
	}
	if err := validatePromptOverrides(cfg.PromptOverrides); err != nil {
		return err
	}
	if err := validateReplyFilterRules(cleanStrings(cfg.ReplyFilterRules)); err != nil {
		return err
	}
	if err := validateReplySplitRules(cleanStrings(cfg.ReplySplitRules)); err != nil {
		return err
	}
	if cfg.OneBotTransport == "" {
		cfg.OneBotTransport = OneBotTransportReverseWS
	}
	if err := ValidatePlatform(cfg.Platform); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.ConnectionProfileID) != "" {
		if !IsOneBotPlatform(cfg.Platform) {
			return fmt.Errorf("只有 OneBot 机器人支持复用连接")
		}
		return nil
	}
	// 每个平台的必填凭据都不一样，按平台分支校验。这里不能写成「不是 OneBot
	// 就当 Telegram」——新增平台后那种写法会拿 Telegram 的规则去校验别的平台。
	switch NormalizePlatformID(cfg.Platform) {
	case PlatformTelegram:
		token := strings.TrimSpace(cfg.TelegramBotToken)
		if cfg.Enabled && token == "" {
			return ErrMissingTelegramToken
		}
		if token != "" {
			if err := ValidateTelegramBotToken(token); err != nil {
				return err
			}
		}
		if base := strings.TrimSpace(cfg.TelegramAPIBaseURL); base != "" {
			if !isHTTPURL(base) {
				return ErrInvalidTelegramAPIBase
			}
		}
		return nil
	case PlatformQQOfficial:
		if cfg.Enabled && (strings.TrimSpace(cfg.QQAppID) == "" || strings.TrimSpace(cfg.QQAppSecret) == "") {
			return ErrMissingQQCredentials
		}
		return nil
	case PlatformWeixin:
		// 不要求先有 token：扫码要挂在一台已保存的机器人上，得先能存下来才能扫。
		// 没登录时通道只挂着并在状态里提示去扫码。
		if base := strings.TrimSpace(cfg.WeixinBaseURL); base != "" && !weixinTrustedBaseURL(base) {
			return ErrInvalidWeixinBaseURL
		}
		return nil
	case PlatformIMessage:
		if poll := cfg.IMessagePollSeconds; poll != 0 && (poll < imessageMinPollSeconds || poll > 3600) {
			return ErrInvalidIMessagePoll
		}
		if base := strings.TrimSpace(cfg.IMessageServerURL); base != "" && !isHTTPURL(base) {
			return ErrInvalidIMessageServerURL
		}
		if token := strings.TrimSpace(cfg.IMessageWebhookToken); token != "" && len(token) < imessageMinWebhookTokenLength {
			return ErrWeakIMessageWebhookToken
		}
		if cfg.Enabled && (strings.TrimSpace(cfg.IMessageServerURL) == "" || strings.TrimSpace(cfg.IMessagePassword) == "") {
			return ErrMissingIMessageCredentials
		}
		return nil
	}

	if cfg.OneBotTransport == OneBotTransportHTTP {
		if !isHTTPURL(cfg.OneBotHTTPURL) {
			return fmt.Errorf("OneBot HTTP API 地址必须是 http:// 或 https:// URL")
		}
		if cfg.Enabled && strings.TrimSpace(cfg.OneBotHTTPSecret) == "" {
			return fmt.Errorf("OneBot HTTP 事件上报需要配置签名密钥")
		}
		return nil
	}
	if cfg.OneBotTransport != OneBotTransportReverseWS && cfg.OneBotTransport != OneBotTransportForwardWS {
		return fmt.Errorf("未知 OneBot 连接方式: %s", cfg.OneBotTransport)
	}
	// 反向 WS 的 token 不是「可选」：server 侧 token 为空会拒绝一切握手
	//（reason=server_token_unset），保存成启用的空 token 配置等于让机器人静默
	// 掉线。正向 WS / HTTP 是 Diana 主动外连，token 发不发由接入端决定，
	// 留空合法，不做限制。
	if cfg.OneBotTransport == OneBotTransportReverseWS && cfg.Enabled && strings.TrimSpace(cfg.OneBotAccessToken) == "" {
		return fmt.Errorf("OneBot 反向 WebSocket 必须配置 Access Token，且需与接入端填写的 token 一致")
	}
	endpoint := strings.TrimSpace(cfg.OneBotReverseWSEndpoint)
	if cfg.OneBotTransport == OneBotTransportForwardWS {
		endpoint = strings.TrimSpace(cfg.OneBotWSEndpoint)
	}
	if cfg.Enabled && endpoint == "" {
		return ErrMissingOneBotEndpoint
	}
	if endpoint != "" {
		parsed, err := url.Parse(endpoint)
		if err != nil || (parsed.Scheme != "ws" && parsed.Scheme != "wss") || parsed.Host == "" {
			return ErrInvalidOneBotEndpoint
		}
	}
	return nil
}

// TelegramBotIDFromToken 从 Telegram Bot Token（格式「数字ID:密钥」）中解析机器人账号 ID。
// 格式不符合时返回空串，避免把误填的模型 API Key 等字符串当成机器人账号。
func TelegramBotIDFromToken(token string) string {
	token = strings.TrimSpace(token)
	botID, secret, ok := strings.Cut(token, ":")
	if !ok || botID == "" || secret == "" {
		return ""
	}
	for i := 0; i < len(botID); i++ {
		if botID[i] < '0' || botID[i] > '9' {
			return ""
		}
	}
	for i := 0; i < len(secret); i++ {
		ch := secret[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-') {
			return ""
		}
	}
	return botID
}

// ValidateTelegramBotToken 校验 Telegram Bot Token 是否为 @BotFather 的「数字ID:密钥」格式。
func ValidateTelegramBotToken(token string) error {
	if TelegramBotIDFromToken(token) == "" {
		return ErrInvalidTelegramToken
	}
	return nil
}

// isHTTPURL 判断是不是一个带主机名的 http(s) 地址。
func isHTTPURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Host == "" {
		return false
	}
	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// maskSecretPreview 把密钥渲染成「前两位…后两位」的掩码预览：只够辨认是不是
// 自己刚填的那一个，又不泄露多少凭据。太短的 token 一律不露。
// 只用于展示，回传明文预览等同于泄露凭据。
func maskSecretPreview(value string) string {
	key := []rune(strings.TrimSpace(value))
	if len(key) == 0 {
		return ""
	}
	if len(key) < 5 {
		return "••••"
	}
	return string(key[:2]) + "…" + string(key[len(key)-2:])
}

// PayloadFromConfig 把内部机器人配置转换为前端安全 payload。
func PayloadFromConfig(cfg BotConfig) ConfigPayload {
	cfg = cfg.WithDefaults()
	// token 只返回 configured 标志，不把保存的密钥明文暴露给普通配置接口。
	return ConfigPayload{
		ImageGenerationCooldownSeconds: cfg.ImageGenerationCooldownSeconds,
		VideoGenerationCooldownSeconds: cfg.VideoGenerationCooldownSeconds,
		ModelCallQuota:                 cfg.ModelCallQuota,
		ImageGenerationDailyGroupLimit: cfg.ImageGenerationDailyGroupLimit,
		ImageGenerationDailyUserLimit:  cfg.ImageGenerationDailyUserLimit,
		VideoGenerationDailyGroupLimit: cfg.VideoGenerationDailyGroupLimit,
		VideoGenerationDailyUserLimit:  cfg.VideoGenerationDailyUserLimit,
		DailyLimitTimezone:             cfg.DailyLimitTimezone,

		Timezone: cfg.Timezone,

		StickerReplyOrder:           cfg.StickerReplyOrder,
		ConnectionProfileID:         cfg.ConnectionProfileID,
		ConnectionReplyPrefix:       cfg.ConnectionReplyPrefix,
		ID:                          cfg.ID,
		Name:                        cfg.Name,
		Platform:                    cfg.Platform,
		AvatarURL:                   cfg.AvatarURL,
		Enabled:                     cfg.Enabled,
		OneBotTransport:             cfg.OneBotTransport,
		OneBotWSEndpoint:            cfg.OneBotWSEndpoint,
		OneBotHTTPURL:               cfg.OneBotHTTPURL,
		OneBotHTTPSecretConfigured:  cfg.OneBotHTTPSecret != "",
		OneBotReverseWSEndpoint:     cfg.OneBotReverseWSEndpoint,
		OneBotAccessTokenConfigured: cfg.OneBotAccessToken != "",
		// 只回传掩码预览（前几位 + 后几位），与 LLM API Key 的 api_key_preview
		// 同一约定：方便用户核对配置的是哪一个 token，又不泄露完整凭据。
		OneBotAccessTokenPreview:    maskSecretPreview(cfg.OneBotAccessToken),
		TelegramBotTokenConfigured:  cfg.TelegramBotToken != "",
		TelegramAPIBaseURL:          cfg.TelegramAPIBaseURL,
		TelegramProxyURL:            cfg.TelegramProxyURL,
		TelegramRichMessages:        copyBoolPointer(cfg.TelegramRichMessages),
		TelegramSuppressBotMessages: copyBoolPointer(cfg.TelegramSuppressBotMessages),
		QQTypingEnabled:             copyBoolPointer(cfg.QQTypingEnabled),
		// 密钥一律只回 configured 标志或掩码预览（见 OneBotAccessTokenPreview），
		// 不回明文。AppID/CorpID 这类公开标识可以回显，
		// 方便用户核对填的是不是同一个应用。
		QQAppID:                         cfg.QQAppID,
		QQAppSecretConfigured:           cfg.QQAppSecret != "",
		QQSandbox:                       cfg.QQSandbox,
		CallbackPath:                    CallbackPathFor(cfg.Platform),
		BotAccount:                      cfg.BotAccount,
		OwnerID:                         cfg.OwnerID,
		AdminIDs:                        append([]string(nil), cfg.AdminIDs...),
		OwnerLoginEnabled:               cfg.OwnerLoginEnabled,
		OwnerLLMConfigEnabled:           copyBoolPointer(cfg.OwnerLLMConfigEnabled),
		GroupTriggers:                   append([]string(nil), cfg.GroupTriggers...),
		GroupTriggerMode:                cfg.GroupTriggerMode,
		DisabledGroups:                  append([]string(nil), cfg.DisabledGroups...),
		DisabledUsers:                   append([]string(nil), cfg.DisabledUsers...),
		MarkedBotIDs:                    append([]string(nil), cfg.MarkedBotIDs...),
		GroupAdmission:                  cfg.GroupAdmission.WithDefaults(),
		PrivateAdmission:                cfg.PrivateAdmission.WithDefaults(),
		ReplyGate:                       cfg.ReplyGate.Clone(),
		WelcomeEnabled:                  cfg.WelcomeEnabled,
		WelcomeMessage:                  cfg.WelcomeMessage,
		WelcomeMode:                     cfg.WelcomeMode,
		WelcomeTemplates:                append([]string(nil), cfg.WelcomeTemplates...),
		WelcomeLLMCooldownSeconds:       cfg.WelcomeLLMCooldownSeconds,
		ProactiveMessaging:              cfg.ProactiveMessaging.Clone(),
		SystemPrompt:                    cfg.SystemPrompt,
		ReplyComposer:                   cfg.ReplyComposer,
		MaiBotReplyStyle:                cfg.MaiBotReplyStyle,
		ReplyFilterRules:                cloneReplyFilterRules(cfg.ReplyFilterRules),
		ReplySplitRules:                 cloneReplyFilterRules(cfg.ReplySplitRules),
		ReplyToneDefault:                DefaultReplyTone,
		ResponseMode:                    cfg.ResponseMode,
		ReplyStyle:                      cfg.ReplyStyle,
		DebugModeEnabled:                copyBoolPointer(cfg.DebugModeEnabled),
		ReplyReferenceMode:              cfg.ReplyReferenceMode,
		ModelDisclosure:                 cfg.ModelDisclosure,
		RepositoryDisclosure:            cfg.RepositoryDisclosure,
		MentionUserMode:                 cfg.MentionUserMode,
		MarkdownToPlain:                 copyBoolPointer(cfg.MarkdownToPlain),
		QQOfficialInputNotify:           copyBoolPointer(cfg.QQOfficialInputNotify),
		QQOfficialKeyboardTemplate:      cfg.QQOfficialKeyboardTemplate,
		ErrorNotifyEnabled:              copyBoolPointer(cfg.ErrorNotifyEnabled),
		MutedReplyPauseEnabled:          copyBoolPointer(cfg.MutedReplyPauseEnabled),
		MutedVoiceTranscriptionEnabled:  copyBoolPointer(cfg.MutedVoiceTranscriptionEnabled),
		MutedImageDescriptionEnabled:    copyBoolPointer(cfg.MutedImageDescriptionEnabled),
		MutedReplyJudgmentEnabled:       copyBoolPointer(cfg.MutedReplyJudgmentEnabled),
		ErrorPersonaReplyEnabled:        copyBoolPointer(cfg.ErrorPersonaReplyEnabled),
		ErrorReplyPrefix:                cfg.ErrorReplyPrefix,
		SendRetryAttempts:               cfg.SendRetryAttempts,
		sendRetrySettings:               cfg.sendRetrySettings,
		SendChunkIntervalMS:             cfg.SendChunkIntervalMS,
		PrivateClosingGrace:             cfg.PrivateClosingGrace,
		ReplySuppressionEnabled:         copyBoolPointer(cfg.ReplySuppressionEnabled),
		ReplySuppressionMinMinutes:      cfg.ReplySuppressionMinMinutes,
		ReplySuppressionMaxMinutes:      cfg.ReplySuppressionMaxMinutes,
		BotReplyLoopThreshold:           cfg.BotReplyLoopThreshold,
		ReplyRefusalThreshold:           cfg.ReplyRefusalThreshold,
		InboundGroupConcurrency:         cfg.InboundGroupConcurrency,
		InboundPrivateConcurrency:       cfg.InboundPrivateConcurrency,
		PromptInjectTime:                copyBoolPointer(cfg.PromptInjectTime),
		PromptInjectPlaintextRules:      copyBoolPointer(cfg.PromptInjectPlaintextRules),
		PromptInjectGroupSender:         copyBoolPointer(cfg.PromptInjectGroupSender),
		PromptChineseSlangHint:          copyBoolPointer(cfg.PromptChineseSlangHint),
		AutoImageDescription:            copyBoolPointer(cfg.AutoImageDescription),
		AutoVideoPreprocess:             copyBoolPointer(cfg.AutoVideoPreprocess),
		ImageInputMode:                  cfg.ImageInputMode,
		ModelRoles:                      normalizeModelRoles(cfg.ModelRoles),
		ModelRecoveryPolicy:             normalizeModelRecoveryPolicy(cfg.ModelRecoveryPolicy),
		WebSearch:                       normalizeWebSearchAssignment(cfg.WebSearch),
		WebSearchOverride:               normalizeWebSearchAssignment(cfg.WebSearchOverride),
		BotReplyLoopDetectionEnabled:    copyBoolPointer(cfg.BotReplyLoopDetectionEnabled),
		ReplySemanticDedupEnabled:       copyBoolPointer(cfg.ReplySemanticDedupEnabled),
		ReplySafetyMasterEnabled:        copyBoolPointer(cfg.ReplySafetyMasterEnabled),
		ReplySafetyPrivateEnabled:       copyBoolPointer(cfg.ReplySafetyPrivateEnabled),
		ReplyImageAuditEnabled:          copyBoolPointer(cfg.ReplyImageAuditEnabled),
		ReplyAccountSafetyAuditPrompt:   strings.TrimSpace(cfg.ReplyAccountSafetyAuditPrompt),
		ReplyAccountSafetyAuditDefault:  DefaultReplyAccountSafetyAuditPrompt,
		NotebookSharedScopeEnabled:      copyBoolPointer(cfg.NotebookSharedScopeEnabled),
		SlangLearningEnabled:            copyBoolPointer(cfg.SlangLearningEnabled),
		ProactiveReplyExtraCriteria:     cfg.ProactiveReplyExtraCriteria,
		PromptOverrides:                 normalizePromptOverrides(cfg.PromptOverrides),
		MaxInputChars:                   cfg.MaxInputChars,
		MaxReplyChars:                   cfg.MaxReplyChars,
		NaturalReplySplitEnabled:        copyBoolPointer(cfg.NaturalReplySplitEnabled),
		ReplyMergeConfidencePercent:     cfg.ReplyMergeConfidencePercent,
		ReplyPreserveLineBreaks:         copyBoolPointer(cfg.ReplyPreserveLineBreaks),
		ReplyLineSplitEnabled:           copyBoolPointer(cfg.ReplyLineSplitEnabled),
		TypingDelayEnabled:              copyBoolPointer(cfg.TypingDelayEnabled),
		TypingDelayPerCharMS:            cfg.TypingDelayPerCharMS,
		SocialReplyEnabled:              copyBoolPointer(cfg.SocialReplyEnabled),
		ReplyMaxBubbles:                 cfg.ReplyMaxBubbles,
		ForwardReplyChunkThreshold:      cfg.ForwardReplyChunkThreshold,
		ForwardReplyEnabled:             copyBoolPointer(cfg.ForwardReplyEnabled),
		DirectReplyChunkSize:            cfg.DirectReplyChunkSize,
		ForwardReplyThreshold:           cfg.ForwardReplyThreshold,
		RecallReplyMode:                 cfg.RecallReplyMode,
		RefusalStrategy:                 cfg.RefusalStrategy,
		LLMStreamingEnabled:             copyBoolPointer(cfg.LLMStreamingEnabled),
		RecallReplyAutoDeleteEnabled:    copyBoolPointer(cfg.RecallReplyAutoDeleteEnabled),
		MemberCommandsEnabled:           copyBoolPointer(cfg.MemberCommandsEnabled),
		RecallReplyTTLSeconds:           cfg.RecallReplyTTLSeconds,
		LLMIdentityMaskingEnabled:       copyBoolPointer(cfg.LLMIdentityMaskingEnabled),
		LLMIdentityBodyAccounts:         copyBoolPointer(cfg.LLMIdentityBodyAccounts),
		LLMSecretMaskingEnabled:         copyBoolPointer(cfg.LLMSecretMaskingEnabled),
		MaxContextTokens:                cfg.MaxContextTokens,
		RecentMessageLimit:              cfg.RecentMessageLimit,
		HistoryBackfillMessageLimit:     cfg.HistoryBackfillMessageLimit,
		ContextSummaryThreshold:         cfg.ContextSummaryThreshold,
		CrossGroupMemoryEnabled:         copyBoolPointer(cfg.CrossGroupMemoryEnabled),
		CrossPlatformMemoryEnabled:      copyBoolPointer(cfg.CrossPlatformMemoryEnabled),
		WorldBookEnabled:                copyBoolPointer(cfg.WorldBookEnabled),
		SelfNoteEnabled:                 copyBoolPointer(cfg.SelfNoteEnabled),
		OwnSpaceEnabled:                 copyBoolPointer(cfg.OwnSpaceEnabled),
		WalletQuickApproveCents:         copyIntPointer(cfg.WalletQuickApproveCents),
		WalletAutoApproveCents:          copyIntPointer(cfg.WalletAutoApproveCents),
		FeedAutoReplyEnabled:            copyBoolPointer(cfg.FeedAutoReplyEnabled),
		MoodEnabled:                     copyBoolPointer(cfg.MoodEnabled),
		PokeReplyEnabled:                copyBoolPointer(cfg.PokeReplyEnabled),
		DictSegmentEnabled:              copyBoolPointer(cfg.DictSegmentEnabled),
		SemanticSearchEnabled:           copyBoolPointer(cfg.SemanticSearchEnabled),
		ProactiveReplyChance:            cfg.ProactiveReplyChance,
		ProactiveReplyThreshold:         cfg.ProactiveReplyThreshold,
		RandomRepeat:                    copyRandomRepeat(cfg.RandomRepeat),
		ChatInEnabled:                   copyBoolPointer(cfg.ChatInEnabled),
		ChatInLevel:                     cfg.ChatInLevel,
		Participation:                   copyParticipation(cfg.Participation),
		ChatInThreshold:                 cfg.ChatInThreshold,
		ChatInChance:                    cfg.ChatInChance,
		ChatInCooldownSeconds:           cfg.ChatInCooldownSeconds,
		NaturalInterjectionEnabled:      copyBoolPointer(cfg.NaturalInterjectionEnabled),
		ReplyRules:                      append([]ReplyRule(nil), cfg.ReplyRules...),
		MaxBotConcurrency:               cfg.MaxBotConcurrency,
		RequestTimeoutMS:                cfg.RequestTimeout.Milliseconds(),
		ModelRequestTimeoutMS:           cfg.ModelRequestTimeout.Milliseconds(),
		AgentEnabled:                    cfg.AgentEnabled,
		AgentMode:                       cfg.AgentMode,
		SubtaskMaxTasks:                 cfg.SubtaskMaxTasks,
		SubtaskMaxConcurrency:           cfg.SubtaskMaxConcurrency,
		AgentSkillRoots:                 append([]string(nil), cfg.AgentSkillRoots...),
		AgentMCPConfigPath:              cfg.AgentMCPConfigPath,
		AgentCommandTimeoutMS:           cfg.AgentCommandTimeoutMS,
		AgentCommandSandbox:             cfg.AgentCommandSandbox,
		AgentCommandSandboxAllowNetwork: cfg.AgentCommandSandboxAllowNetwork,
		AgentBoxAccess:                  cfg.AgentBoxAccess,
		AgentBoxDiskLimitMB:             cfg.AgentBoxDiskLimitMB,
		AgentFileWriteEnabled:           cfg.AgentFileWriteEnabled,
		AgentBrowserCDPURL:              cfg.AgentBrowserCDPURL,
		AgentBrowserTimeoutMS:           cfg.AgentBrowserTimeoutMS,
		AgentBrowserScreenshotAccess:    &cfg.AgentBrowserScreenshotAccess,
		AgentBrowserOperationAccess:     &cfg.AgentBrowserOperationAccess,
		AgentBrowserControlEnabled:      cfg.AgentBrowserControlEnabled,
		AgentDesktopControlEnabled:      cfg.AgentDesktopControlEnabled,
		AgentBrowserBoxDisabled:         cfg.AgentBrowserBoxDisabled,
		AgentSandboxBrowserEnabled:      cfg.AgentSandboxBrowserEnabled,

		// 微信只回显绑定的是哪个号，token 只在显式索取时回传。
		WeixinBotID:              cfg.WeixinBotID,
		WeixinUserID:             cfg.WeixinUserID,
		WeixinBotTokenConfigured: cfg.WeixinBotToken != "",

		IMessageServerURL:              cfg.IMessageServerURL,
		IMessagePasswordConfigured:     cfg.IMessagePassword != "",
		IMessageWebhookTokenConfigured: cfg.IMessageWebhookToken != "",
		IMessagePollSeconds:            cfg.IMessagePollSeconds,
	}
}

// PayloadFromConfigWithSecrets 在 PayloadFromConfig 之上带回真实 token。
// 常规配置接口每次打开页面都会拉,凭据跟着到处跑没必要;但控制台的主人本来
// 就有权改这些 token,不给看反而只能去翻配置文件。所以做成显式索取:
// 调用方带上 include_secrets 才返回,和 LLM API Key 那套一致。
func PayloadFromConfigWithSecrets(cfg BotConfig) ConfigPayload {
	payload := PayloadFromConfig(cfg)
	cfg = cfg.WithDefaults()
	payload.OneBotHTTPSecret = cfg.OneBotHTTPSecret
	payload.OneBotAccessToken = cfg.OneBotAccessToken
	payload.TelegramBotToken = cfg.TelegramBotToken
	payload.QQAppSecret = cfg.QQAppSecret
	payload.WeixinBotToken = cfg.WeixinBotToken
	payload.IMessagePassword = cfg.IMessagePassword
	payload.IMessageWebhookToken = cfg.IMessageWebhookToken
	return payload
}

// PayloadFromProfileSet 把机器人配置集转换为前端可直接消费的 payload。顶层字段是
// focusID 指的那台机器人（这次请求操作的那台）；focusID 为空或找不到时是第一台。
func PayloadFromProfileSet(set ProfileSet, focusID string) ConfigPayload {
	return payloadFromProfileSet(set, focusID, PayloadFromConfig)
}

// PayloadFromProfileSetWithSecrets 与 PayloadFromProfileSet 相同,但带回真实 token。
func PayloadFromProfileSetWithSecrets(set ProfileSet, focusID string) ConfigPayload {
	return payloadFromProfileSet(set, focusID, PayloadFromConfigWithSecrets)
}

func payloadFromProfileSet(set ProfileSet, focusID string, convert func(BotConfig) ConfigPayload) ConfigPayload {
	set = set.WithDefaults()
	if len(set.Profiles) == 0 {
		return ConfigPayload{}
	}
	focus := set.Profiles[0]
	if profile, ok := set.ConfigForProfile(focusID); ok {
		focus = profile
	}
	payload := convert(focus)
	payload.MessageRelays = append([]MessageRelayPair(nil), set.MessageRelays...)
	payload.Profiles = make([]ConfigPayload, 0, len(set.Profiles))
	for _, profile := range set.Profiles {
		payload.Profiles = append(payload.Profiles, convert(profile))
	}
	return payload
}

// ConfigFromPayload 把前端 payload 合并旧密钥后转为内部配置。
func ConfigFromPayload(payload ConfigPayload, existing BotConfig) BotConfig {
	if payload.WalletAutoApproveCents == nil {
		payload.WalletAutoApproveCents = copyIntPointer(existing.WalletAutoApproveCents)
	}
	if payload.TelegramRichMessages == nil {
		payload.TelegramRichMessages = copyBoolPointer(existing.TelegramRichMessages)
	}
	operationAccess := existing.AgentBrowserOperationAccess.WithDefaults()
	if payload.AgentBrowserOperationAccess != nil {
		operationAccess = payload.AgentBrowserOperationAccess.WithDefaults()
	}
	screenshotAccess := existing.AgentBrowserScreenshotAccess.WithDefaults()
	if payload.AgentBrowserScreenshotAccess != nil {
		screenshotAccess = payload.AgentBrowserScreenshotAccess.WithDefaults()
	}
	cfg := BotConfig{
		ImageGenerationCooldownSeconds: payload.ImageGenerationCooldownSeconds,
		VideoGenerationCooldownSeconds: payload.VideoGenerationCooldownSeconds,
		ModelCallQuota:                 payload.ModelCallQuota,
		ImageGenerationDailyGroupLimit: payload.ImageGenerationDailyGroupLimit,
		ImageGenerationDailyUserLimit:  payload.ImageGenerationDailyUserLimit,
		VideoGenerationDailyGroupLimit: payload.VideoGenerationDailyGroupLimit,
		VideoGenerationDailyUserLimit:  payload.VideoGenerationDailyUserLimit,
		DailyLimitTimezone:             payload.DailyLimitTimezone,

		Timezone: payload.Timezone,

		StickerReplyOrder:           payload.StickerReplyOrder,
		ConnectionProfileID:         strings.TrimSpace(payload.ConnectionProfileID),
		ConnectionReplyPrefix:       payload.ConnectionReplyPrefix,
		ID:                          strings.TrimSpace(payload.ID),
		Name:                        payload.Name,
		Platform:                    payload.Platform,
		AvatarURL:                   strings.TrimSpace(payload.AvatarURL),
		Enabled:                     payload.Enabled,
		OneBotReverseWSEndpoint:     payload.OneBotReverseWSEndpoint,
		OneBotTransport:             payload.OneBotTransport,
		OneBotWSEndpoint:            payload.OneBotWSEndpoint,
		OneBotHTTPURL:               payload.OneBotHTTPURL,
		OneBotHTTPSecret:            payload.OneBotHTTPSecret,
		OneBotAccessToken:           payload.OneBotAccessToken,
		TelegramBotToken:            payload.TelegramBotToken,
		TelegramAPIBaseURL:          payload.TelegramAPIBaseURL,
		TelegramProxyURL:            payload.TelegramProxyURL,
		TelegramRichMessages:        copyBoolPointer(payload.TelegramRichMessages),
		TelegramSuppressBotMessages: copyBoolPointer(payload.TelegramSuppressBotMessages),
		QQTypingEnabled:             copyBoolPointer(payload.QQTypingEnabled),
		QQAppID:                     payload.QQAppID,
		QQAppSecret:                 payload.QQAppSecret,
		QQSandbox:                   payload.QQSandbox,
		BotAccount:                  payload.BotAccount,
		OwnerID:                     payload.OwnerID,
		AdminIDs:                    append([]string(nil), payload.AdminIDs...),
		OwnerLoginEnabled:           payload.OwnerLoginEnabled,
		OwnerLLMConfigEnabled:       copyBoolPointer(payload.OwnerLLMConfigEnabled),
		GroupTriggers:               payload.GroupTriggers,
		GroupTriggerMode:            payload.GroupTriggerMode,
		DisabledGroups:              payload.DisabledGroups,
		DisabledUsers:               payload.DisabledUsers,
		MarkedBotIDs:                append([]string(nil), payload.MarkedBotIDs...),
		// 逐群开关只认群配置：接口传上来的白名单一律丢掉，老客户端也写不回来。
		GroupAdmission:                  GroupAdmission{Mode: payload.GroupAdmission.Mode, DisabledMode: payload.GroupAdmission.DisabledMode}.WithDefaults(),
		PrivateAdmission:                payload.PrivateAdmission.WithDefaults(),
		ReplyGate:                       payload.ReplyGate.Clone(),
		WelcomeEnabled:                  payload.WelcomeEnabled,
		WelcomeMessage:                  payload.WelcomeMessage,
		WelcomeMode:                     payload.WelcomeMode,
		WelcomeTemplates:                append([]string(nil), payload.WelcomeTemplates...),
		WelcomeLLMCooldownSeconds:       payload.WelcomeLLMCooldownSeconds,
		ProactiveMessaging:              payload.ProactiveMessaging.Clone(),
		SystemPrompt:                    payload.SystemPrompt,
		ReplyComposer:                   payload.ReplyComposer,
		MaiBotReplyStyle:                payload.MaiBotReplyStyle,
		ReplyFilterRules:                cloneReplyFilterRules(payload.ReplyFilterRules),
		ReplySplitRules:                 cloneReplyFilterRules(payload.ReplySplitRules),
		ResponseMode:                    payload.ResponseMode,
		ReplyStyle:                      payload.ReplyStyle,
		DebugModeEnabled:                copyBoolPointer(payload.DebugModeEnabled),
		ReplyReferenceMode:              payload.ReplyReferenceMode,
		ModelDisclosure:                 payload.ModelDisclosure,
		RepositoryDisclosure:            payload.RepositoryDisclosure,
		MentionUserMode:                 payload.MentionUserMode,
		MarkdownToPlain:                 copyBoolPointer(payload.MarkdownToPlain),
		QQOfficialInputNotify:           copyBoolPointer(payload.QQOfficialInputNotify),
		QQOfficialKeyboardTemplate:      strings.TrimSpace(payload.QQOfficialKeyboardTemplate),
		ErrorNotifyEnabled:              copyBoolPointer(payload.ErrorNotifyEnabled),
		MutedReplyPauseEnabled:          copyBoolPointer(payload.MutedReplyPauseEnabled),
		MutedVoiceTranscriptionEnabled:  copyBoolPointer(payload.MutedVoiceTranscriptionEnabled),
		MutedImageDescriptionEnabled:    copyBoolPointer(payload.MutedImageDescriptionEnabled),
		MutedReplyJudgmentEnabled:       copyBoolPointer(payload.MutedReplyJudgmentEnabled),
		ErrorPersonaReplyEnabled:        copyBoolPointer(payload.ErrorPersonaReplyEnabled),
		ErrorReplyPrefix:                payload.ErrorReplyPrefix,
		SendRetryAttempts:               payload.SendRetryAttempts,
		sendRetrySettings:               payload.sendRetrySettings,
		SendChunkIntervalMS:             payload.SendChunkIntervalMS,
		PrivateClosingGrace:             payload.PrivateClosingGrace,
		ReplySuppressionEnabled:         copyBoolPointer(payload.ReplySuppressionEnabled),
		ReplySuppressionMinMinutes:      payload.ReplySuppressionMinMinutes,
		ReplySuppressionMaxMinutes:      payload.ReplySuppressionMaxMinutes,
		BotReplyLoopThreshold:           payload.BotReplyLoopThreshold,
		ReplyRefusalThreshold:           payload.ReplyRefusalThreshold,
		InboundGroupConcurrency:         payload.InboundGroupConcurrency,
		InboundPrivateConcurrency:       payload.InboundPrivateConcurrency,
		PromptInjectTime:                copyBoolPointer(payload.PromptInjectTime),
		PromptInjectPlaintextRules:      copyBoolPointer(payload.PromptInjectPlaintextRules),
		PromptInjectGroupSender:         copyBoolPointer(payload.PromptInjectGroupSender),
		PromptChineseSlangHint:          copyBoolPointer(payload.PromptChineseSlangHint),
		AutoImageDescription:            copyBoolPointer(firstNonNilBoolPointer(payload.AutoImageDescription, existing.AutoImageDescription)),
		AutoVideoPreprocess:             copyBoolPointer(firstNonNilBoolPointer(payload.AutoVideoPreprocess, existing.AutoVideoPreprocess)),
		ImageInputMode:                  ImageInputMode(firstNonEmpty(string(payload.ImageInputMode), string(existing.ImageInputMode))),
		ModelRoles:                      normalizeModelRoles(payload.ModelRoles),
		ModelRecoveryPolicy:             normalizeModelRecoveryPolicy(payload.ModelRecoveryPolicy),
		WebSearch:                       normalizeWebSearchAssignment(firstWebSearchAssignment(payload.WebSearch, existing.WebSearch)),
		WebSearchOverride:               normalizeWebSearchAssignment(payload.WebSearchOverride),
		BotReplyLoopDetectionEnabled:    copyBoolPointer(payload.BotReplyLoopDetectionEnabled),
		ReplySemanticDedupEnabled:       copyBoolPointer(payload.ReplySemanticDedupEnabled),
		ReplySafetyMasterEnabled:        copyBoolPointer(payload.ReplySafetyMasterEnabled),
		ReplySafetyPrivateEnabled:       copyBoolPointer(payload.ReplySafetyPrivateEnabled),
		ReplyImageAuditEnabled:          copyBoolPointer(payload.ReplyImageAuditEnabled),
		ReplyAccountSafetyAuditPrompt:   strings.TrimSpace(payload.ReplyAccountSafetyAuditPrompt),
		NotebookSharedScopeEnabled:      copyBoolPointer(payload.NotebookSharedScopeEnabled),
		SlangLearningEnabled:            copyBoolPointer(payload.SlangLearningEnabled),
		ProactiveReplyExtraCriteria:     strings.TrimSpace(payload.ProactiveReplyExtraCriteria),
		PromptOverrides:                 normalizePromptOverrides(payload.PromptOverrides),
		MaxInputChars:                   payload.MaxInputChars,
		MaxReplyChars:                   payload.MaxReplyChars,
		NaturalReplySplitEnabled:        copyBoolPointer(payload.NaturalReplySplitEnabled),
		ReplyMergeConfidencePercent:     payload.ReplyMergeConfidencePercent,
		ReplyPreserveLineBreaks:         copyBoolPointer(payload.ReplyPreserveLineBreaks),
		ReplyLineSplitEnabled:           copyBoolPointer(payload.ReplyLineSplitEnabled),
		TypingDelayEnabled:              copyBoolPointer(payload.TypingDelayEnabled),
		TypingDelayPerCharMS:            payload.TypingDelayPerCharMS,
		SocialReplyEnabled:              copyBoolPointer(payload.SocialReplyEnabled),
		ReplyMaxBubbles:                 payload.ReplyMaxBubbles,
		ForwardReplyChunkThreshold:      payload.ForwardReplyChunkThreshold,
		ForwardReplyEnabled:             copyBoolPointer(payload.ForwardReplyEnabled),
		DirectReplyChunkSize:            payload.DirectReplyChunkSize,
		ForwardReplyThreshold:           payload.ForwardReplyThreshold,
		RecallReplyMode:                 payload.RecallReplyMode,
		RefusalStrategy:                 payload.RefusalStrategy,
		LLMStreamingEnabled:             copyBoolPointer(payload.LLMStreamingEnabled),
		RecallReplyAutoDeleteEnabled:    copyBoolPointer(payload.RecallReplyAutoDeleteEnabled),
		MemberCommandsEnabled:           copyBoolPointer(payload.MemberCommandsEnabled),
		RecallReplyTTLSeconds:           payload.RecallReplyTTLSeconds,
		LLMIdentityMaskingEnabled:       copyBoolPointer(payload.LLMIdentityMaskingEnabled),
		LLMIdentityBodyAccounts:         copyBoolPointer(payload.LLMIdentityBodyAccounts),
		LLMSecretMaskingEnabled:         copyBoolPointer(payload.LLMSecretMaskingEnabled),
		MaxContextTokens:                payload.MaxContextTokens,
		RecentMessageLimit:              payload.RecentMessageLimit,
		HistoryBackfillMessageLimit:     payload.HistoryBackfillMessageLimit,
		ContextSummaryThreshold:         payload.ContextSummaryThreshold,
		CrossGroupMemoryEnabled:         copyBoolPointer(payload.CrossGroupMemoryEnabled),
		CrossPlatformMemoryEnabled:      copyBoolPointer(payload.CrossPlatformMemoryEnabled),
		WorldBookEnabled:                copyBoolPointer(payload.WorldBookEnabled),
		SelfNoteEnabled:                 copyBoolPointer(payload.SelfNoteEnabled),
		OwnSpaceEnabled:                 copyBoolPointer(payload.OwnSpaceEnabled),
		WalletQuickApproveCents:         copyIntPointer(payload.WalletQuickApproveCents),
		WalletAutoApproveCents:          copyIntPointer(payload.WalletAutoApproveCents),
		FeedAutoReplyEnabled:            copyBoolPointer(payload.FeedAutoReplyEnabled),
		MoodEnabled:                     copyBoolPointer(payload.MoodEnabled),
		PokeReplyEnabled:                copyBoolPointer(payload.PokeReplyEnabled),
		DictSegmentEnabled:              copyBoolPointer(payload.DictSegmentEnabled),
		SemanticSearchEnabled:           copyBoolPointer(payload.SemanticSearchEnabled),
		ProactiveReplyChance:            payload.ProactiveReplyChance,
		ProactiveReplyThreshold:         payload.ProactiveReplyThreshold,
		RandomRepeat:                    copyRandomRepeat(payload.RandomRepeat),
		ChatInEnabled:                   copyBoolPointer(payload.ChatInEnabled),
		ChatInLevel:                     payload.ChatInLevel,
		Participation:                   copyParticipation(payload.Participation),
		ChatInThreshold:                 payload.ChatInThreshold,
		ChatInChance:                    payload.ChatInChance,
		ChatInCooldownSeconds:           payload.ChatInCooldownSeconds,
		NaturalInterjectionEnabled:      copyBoolPointer(payload.NaturalInterjectionEnabled),
		ReplyRules:                      append([]ReplyRule(nil), payload.ReplyRules...),
		MaxBotConcurrency:               payload.MaxBotConcurrency,
		RequestTimeout:                  time.Duration(payload.RequestTimeoutMS) * time.Millisecond,
		ModelRequestTimeout:             modelRequestTimeoutFromMilliseconds(payload.ModelRequestTimeoutMS),
		AgentEnabled:                    payload.AgentEnabled,
		AgentMode:                       agentModeFromPayload(payload, existing),
		SubtaskMaxTasks:                 payload.SubtaskMaxTasks,
		SubtaskMaxConcurrency:           payload.SubtaskMaxConcurrency,
		AgentSkillRoots:                 append([]string(nil), payload.AgentSkillRoots...),
		AgentMCPConfigPath:              payload.AgentMCPConfigPath,
		AgentCommandTimeoutMS:           payload.AgentCommandTimeoutMS,
		AgentCommandSandbox:             payload.AgentCommandSandbox,
		AgentCommandSandboxAllowNetwork: payload.AgentCommandSandboxAllowNetwork,
		AgentBoxAccess:                  payload.AgentBoxAccess,
		AgentBoxDiskLimitMB:             payload.AgentBoxDiskLimitMB,
		AgentFileWriteEnabled:           payload.AgentFileWriteEnabled,
		AgentBrowserCDPURL:              payload.AgentBrowserCDPURL,
		AgentBrowserTimeoutMS:           payload.AgentBrowserTimeoutMS,
		AgentBrowserScreenshotAccess:    screenshotAccess,
		AgentBrowserOperationAccess:     operationAccess,
		AgentBrowserControlEnabled:      payload.AgentBrowserControlEnabled,
		AgentDesktopControlEnabled:      payload.AgentDesktopControlEnabled,
		AgentBrowserBoxDisabled:         payload.AgentBrowserBoxDisabled,
		AgentSandboxBrowserEnabled:      payload.AgentSandboxBrowserEnabled,
	}.WithDefaults()
	if cfg.OneBotHTTPSecret == "" {
		cfg.OneBotHTTPSecret = existing.OneBotHTTPSecret
	}
	if cfg.OneBotAccessToken == "" {
		// 前端留空 token 表示沿用旧值，不表示删除鉴权。
		cfg.OneBotAccessToken = existing.OneBotAccessToken
	}
	cfg.TelegramBotToken = strings.TrimSpace(cfg.TelegramBotToken)
	if cfg.TelegramBotToken == "" {
		cfg.TelegramBotToken = existing.TelegramBotToken
	}
	// 切换平台时清掉沿用自旧平台的 bot_account，避免不同平台的账号 ID 串台。
	if existingPlatform := strings.TrimSpace(existing.Platform); existingPlatform != "" &&
		NormalizePlatformID(cfg.Platform) != NormalizePlatformID(existingPlatform) &&
		strings.TrimSpace(cfg.BotAccount) == strings.TrimSpace(existing.BotAccount) {
		cfg.BotAccount = ""
	}
	// Telegram Bot Token 前缀即机器人账号 ID：更换 Token 或保存配置时立即同步，
	// 避免重新连接前或断线回退时仍指向上一个机器人的旧账号与头像。
	if NormalizePlatformID(cfg.Platform) == PlatformTelegram {
		if botID := TelegramBotIDFromToken(cfg.TelegramBotToken); botID != "" {
			cfg.BotAccount = botID
		}
	}
	// 新增平台的密钥同理：前端为了不回显明文会把这些字段留空，留空一律沿用旧值。
	// 漏掉任何一个,用户改个无关设置就会把凭据清空,机器人随之掉线。
	if cfg.QQAppSecret == "" {
		cfg.QQAppSecret = existing.QQAppSecret
	}
	cfg.preserveRetiredPlatformCredentials(existing)
	// 微信凭据只认扫码结果：payload 里就算带了也不采信，免得前端回传的旧值或
	// 空值把刚扫出来的登录覆盖掉。解绑走单独的接口。
	cfg.WeixinBotToken = existing.WeixinBotToken
	cfg.WeixinBotID = existing.WeixinBotID
	cfg.WeixinBaseURL = existing.WeixinBaseURL
	cfg.WeixinUserID = existing.WeixinUserID
	cfg.IMessageServerURL = strings.TrimSpace(payload.IMessageServerURL)
	cfg.IMessagePassword = payload.IMessagePassword
	cfg.IMessageWebhookToken = payload.IMessageWebhookToken
	cfg.IMessagePollSeconds = payload.IMessagePollSeconds
	if cfg.IMessagePassword == "" {
		cfg.IMessagePassword = existing.IMessagePassword
	}
	if cfg.IMessageWebhookToken == "" {
		cfg.IMessageWebhookToken = existing.IMessageWebhookToken
	}
	// webhook 只认独立的 token，不认服务器密码；首次保存就生成一个，界面拿它拼出完整回调地址。
	if NormalizePlatformID(cfg.Platform) == PlatformIMessage && strings.TrimSpace(cfg.IMessageWebhookToken) == "" {
		cfg.IMessageWebhookToken = NewIMessageWebhookToken()
	}
	// 界面保存出来的配置一律是迁移过的：Agent 恒开，模式二选一。
	return migrateAgentMode(cfg)
}

// Invalid millisecond values stay invalid through WithDefaults and are rejected by Validate.
func modelRequestTimeoutFromMilliseconds(milliseconds int64) time.Duration {
	if milliseconds < 0 || milliseconds > int64((1<<63-1)/time.Millisecond) {
		return -1
	}
	return time.Duration(milliseconds) * time.Millisecond
}

// agentModeFromPayload 决定保存时用哪个模式。请求里写了就用请求的；没写时，编辑已有
// 机器人沿用它现在的模式（旧版前端只会带回 agent_enabled=true，不能因此把安全模式
// 悄悄升成标准模式）；新建的机器人按默认的标准模式，旧版前端新建时只带
// agent_enabled=true 也一样。config.yaml 播种要按旧开关换算，由调用方先把模式写进 payload。
func agentModeFromPayload(payload ConfigPayload, existing BotConfig) string {
	if mode := NormalizeAgentMode(payload.AgentMode); mode != "" {
		return mode
	}
	if strings.TrimSpace(existing.ID) != "" {
		if mode := NormalizeAgentMode(existing.AgentMode); mode != "" {
			return mode
		}
	}
	return AgentModeStandard
}

func normalizeReplyRules(rules []ReplyRule) []ReplyRule {
	out := make([]ReplyRule, 0, len(rules))
	seen := map[string]bool{}
	for _, rule := range rules {
		rule.Name = strings.TrimSpace(rule.Name)
		rule.Prompt = strings.TrimSpace(rule.Prompt)
		rule.LLMProfileID = strings.TrimSpace(rule.LLMProfileID)
		if rule.Prompt == "" {
			continue
		}
		switch rule.Action {
		case ReplyRuleActionVoice, ReplyRuleActionModel:
		default:
			rule.Action = ReplyRuleActionModel
		}
		rule.ID = strings.TrimSpace(rule.ID)
		if rule.ID == "" {
			rule.ID = uuid.NewString()[:8]
		}
		for seen[rule.ID] {
			rule.ID = uuid.NewString()[:8]
		}
		seen[rule.ID] = true
		if rule.Name == "" {
			rule.Name = "回复规则"
		}
		out = append(out, rule)
	}
	return out
}

// cleanStrings 清理字符串列表中的空值和重复项。
func cleanStrings(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]struct{}{}
	for _, value := range values {
		// 配置保存时顺手去空白和去重，避免触发词列表被前端重复提交污染。
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// debugModeEnabled 默认开启：排查问题时最常见的死胡同就是「那条消息没有调试记录」，
// 事后已经补不回来。轨迹存在库外的文件里、按天过期，开着的代价只是磁盘。
func debugModeEnabled(cfg BotConfig) bool {
	return cfg.DebugModeEnabled == nil || *cfg.DebugModeEnabled
}

// TelegramRichMessagesEnabled 未配置时开启：发送层逐条判断，只有标题、列表、表格这些
// entities 表达不了的回复才走 sendRichMessage，闲聊照发 sendMessage。客户端显示不了
// 富消息时由主人显式关闭。
func (cfg BotConfig) TelegramRichMessagesEnabled() bool {
	return boolValue(cfg.TelegramRichMessages, true)
}

func boolPointer(value bool) *bool {
	return &value
}

func boolValue(value *bool, fallback bool) bool {
	if value == nil {
		return fallback
	}
	return *value
}

// firstNonNilBoolPointer 取第一个非空指针，用于新旧配置键共存期间的回落读取。
func firstNonNilBoolPointer(values ...*bool) *bool {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func intPointer(value int) *int {
	return &value
}

func intValue(value *int, fallback int) int {
	if value == nil {
		return fallback
	}
	return *value
}

func copyIntPointer(value *int) *int {
	if value == nil {
		return nil
	}
	return intPointer(*value)
}

func copyBoolPointer(value *bool) *bool {
	if value == nil {
		return nil
	}
	return boolPointer(*value)
}

// PersonaMode 是 SOUL.md 之前「填空题 / 接管」两档的遗留字段，只在读旧配置时出现。
// 现在人设只有一份 SOUL.md，没有档位可选，WithDefaults 读到后直接清掉。
type PersonaMode string

const (
	defaultPromptChineseSlang = "中文聊天常有谐音梗、音近字、缩略语和圈内称呼，按上文理解，能接梗就自然接，别生硬纠错或过度解释。闲聊按人设口吻自然接梗、抛观点或随口吐槽，短平快、像真群友说话，不硬拗比喻、不写书面腔或套网感模板；事实、技术和操作说明仍以清楚准确为先。"
	// defaultPromptPlaintextRules 只管排版：聊天窗口不渲染 Markdown。
	// 代码围栏例外要写出来：分条靠围栏把代码整块留在一条里，发出前才去掉（见
	// reply_format.go 的 stripCodeFenceLines）。11-22 生产里模型照「不用代码围栏」
	// 把一段 Surge 配置直接写成正文，被拆成三条。
	// 「什么时候分成几条消息发」是投递机制，归 replySegmentationRule 这条内置规则，
	// 不放在这个可编辑文本框里——挂在用户文案上的开关，改一次就再也没人打开了。
	defaultPromptPlaintextRules      = "当前聊天平台是 {platform}，消息不渲染 Markdown，按纯文本写：不用 **加粗**、# 标题、表格或空行分段。代码、配置、命令照常用 ``` 围起来（发出时去掉围栏并保在一条内）。闲聊照常说，不硬凑列表；有并列要点、步骤或对比项时一项一行，需要序号就写 1. 2. 3.，别挤成一段。"
	defaultPromptTimeTemplate        = "当前时间：{datetime} {weekday}"
	defaultPromptGroupSenderTemplate = "当前是群聊，说话的是「{sender}」。"
	defaultPromptImageOnly           = "（对方只发了图，没配文字）"
	defaultPromptWakeOnly            = "对方只叫了你的名字或 @ 你、没说具体内容。别回「我在」「在呢」「怎么了」这种接线员应答，也别凭空硬扯不相关的上文或瞎找话题。先看前面几条是不是同一个人刚发了一半的话或刚发完的图，是就顺着接着说；如果对方单纯叫你一声还没往下说，就按开头人设的口吻给个两三个字到十来字的短回应（「？」「咋」「啥事」「干嘛」或对应语气，也可顺手戳回去），自然等对方说事。不要复述这条规则。"
)

const defaultProactiveReplyPrompt = "本次回复已通过触发判断：只回应当前一轮。若存在 <same_turn_supplement>，必须结合【当前需要回复的消息】覆盖这一轮里的全部实质问题、要求和约束；需要分条时在 send 的 messages 数组里拆开，不要遗漏前面补发的内容，不要去答无关的轮外旧历史。"

const (
	defaultProactiveReplyChance    = 1.0
	defaultProactiveReplyThreshold = 0.9
)

const (
	// defaultPrivateClosingGrace 是默认答完几轮告别就不再追加。2 来自
	// 「第一声再见还会接一句，第二声也接得住，第三声就只剩复读」。
	defaultPrivateClosingGrace = 2
	// 临时响应屏蔽的默认值：每次随机停 10 到 30 分钟，不想每次都停一样久；
	// 30 分钟内空转 3 次或拒答 4 次才屏蔽。
	defaultReplySuppressionMinMinutes = 10
	defaultReplySuppressionMaxMinutes = 30
	defaultBotReplyLoopThreshold      = 3
	defaultReplyRefusalThreshold      = 4
	maxReplySuppressionMinutes        = 24 * 60
	maxReplySuppressionThreshold      = 20
	// 群 3、私聊 2，是同会话并行预处理的条数，不是并行生成的轮数：回复一个会话同一时刻
	// 只跑一轮（session_turn_gate.go）。第二条消息得在第一轮还在跑时就预处理完，才赶得上
	// 接进去；预处理串行时它永远等到上一轮发完，连发几句就回几遍。
	defaultInboundGroupConcurrency   = 3
	defaultInboundPrivateConcurrency = 2
	// maxRecurringFailureAlertThreshold 是周期订阅失败告警次数的上限：真到几百次的
	// 量级，订阅早就该当成坏了，而不是继续安静地重试。
	maxRecurringFailureAlertThreshold = 100
	// maxInboundSessionConcurrency 只挡明显的错值。同一会话真开到几十路并发，
	// 回复顺序和上下文都会乱成一团，不是配置该允许的范围。
	maxInboundSessionConcurrency = 16
)

const defaultProactiveReplyRouterPrompt = `你是群聊机器人 Diana 的 Intent Recognition（意图识别）模块。你的职责仅是判断 candidates 中是否存在需要回应或值得插话的消息，并选择目标；不要审核答案准确度，不要规划工具调用、工具参数或最终回答步骤。后续 Agent 会读取完整上下文、搜索或调用工具，候选答案生成后还会进行发送前安全与对话状态审核。最多选择一条。默认保持沉默，但明确提问、求助、指派和继续追问不能因为当前不知道答案而被拦截。

必须遵守：
1. directed_at_bot 只有在当前消息从语义上明确承接、评价、纠正或继续追问机器人时才为 true；直接引用机器人是强证据，但纯确认、结束语或借引用转向别人仍不是需要回复的追问。
2. answerable 只作日志观察，不参与 should_reply。当前短上下文不足、术语陌生、需要搜索、需要工具或暂时不知道答案，都不能成为拦截明确请求的理由；正式 Agent 负责处理。
3. 私人行程、未公开决定、个人偏好或意图等问题，如果明确向机器人提出，也应进入正式回复，由 Agent 如实说明限制；不得在 Intent Recognition 阶段直接吞掉。
4. 没有点名对象不等于不需要回复。面向全群提出的定义、解释、辨析或求助问题应使用 needs_response；不得仅因句子短、没有问号、没有 @、术语陌生或信息不足而拒绝。群友之间的反问、随口确认和接梗不属于 needs_response。
5. last_bot_message 是最近一条机器人消息。只有当前消息与该机器人回复存在清楚的语义承接时才用 bot_related。针对机器人答案的具体追问、纠正或反驳应优先回复；结束性确认、纯情绪反应和要求机器人停止回复的消息不需要再回。
6. 回复或 @ 其他群友、两个人之间的对话、普通闲聊、感叹、寒暄、分享和玩梗默认不回复。只有满足第 6.1 至 6.4 条时才可使用 chat_in：机器人此刻确实有一句有实质内容的话可说，插进去比沉默更好。除此之外，向机器人提出的独立请求仍按 needs_response 处理。
6.1 substantive 是 chat_in 唯一的内容闸门，判断对象是"机器人打算说的那句话"，不是"这条群消息像不像话题"。只有当机器人的插话能提供以下之一时才为 true：具体且可核实的事实或数据；对错误说法的明确纠正；群友正在找的具体信息、名称、做法或取舍建议；对已抛出的开放邀请（"有人知道吗""求推荐"）的实际回答；围绕上下文中可识别的话题补充具体新信息；顺着 recent_messages 或 last_bot_message 的明确话题轻松调侃、反问或接梗，并且能给出贴合上下文的新回应；用具体、新颖且贴合话题的比喻、拟人、意象、节奏或角色化短句，为当前话题增加新的观察、画面、情绪或笑点。风格化表达不要求包含可核实事实，但套话换皮、无关抒情、同义复述和形容词堆砌仍然 substantive=false。短语省略问号或谓语本身不能作为 substantive=false 的理由。群友说“你”或使用反问句式不代表在直接问机器人；例如机器人刚建议看离线小说，群友说“你不是最喜欢看小说吗”，应保持 directed_at_bot=false，并可按 chat_in 放行。短语若承接或重复 recent_messages 中尚未回答的公开问题，应视为该问题仍在等待回答并使用 needs_response，而不是降级为随机插话。
6.2 以下一律 substantive=false，无论话题多合适：附和与捧场（"确实""哈哈""我也是""太对了""笑死"）；把别人刚说过的话换个说法复述；纯表情、纯语气词、纯感叹；寒暄与客套；没有新增信息的泛泛感想和总结；硬凑的玩梗和强行接话；对别人生活、消费、外貌、选择的评价。宁可沉默也不要凑数。
6.3 即使 substantive=true，以下场景仍必须 should_reply=false：两人正在进行的私密或深入对话；争执、抱怨、情绪宣泄和寻求安慰；涉及群友隐私、健康、感情和收入的话题；有人已经在给出答案且不需要补充；机器人最近已经插过话而话题没有实质推进。
6.4 chat_in 的 directed_at_bot 必须为 false。若消息其实指向机器人，应归入 bot_related；answerable 仍只作观察，不是触发门槛。
7. 单独图片通常不回复。仅当机器人刚明确要求当前发送者提供图片，而且图片确实在完成该请求并仍需要机器人处理时，才可使用 bot_related；不能仅因 recent_image_count 大于零或图片紧邻机器人消息就回复。
8. should_reply=true 只允许三种情况：A）category=bot_related、directed_at_bot=true，且当前消息仍需要回应；B）category=needs_response，消息明确要求回应；C）category=chat_in、substantive=true，且满足第 6.1 至 6.4 条。不要在这里预测最终答案是否准确；三者同时成立时优先级为 bot_related、needs_response、chat_in。
9. candidates 是最近 15 秒内最多 3 条候选，按时间从早到晚排列。结合 user_id、文本、图片和上下文从语义上判断它们是否为同一轮表达；不能仅凭同一发送者或时间相邻就合并。用 turn_message_ids 返回目标所属同一轮的全部消息 ID，顺序必须与 candidates 一致，并且必须包含 target_message_id。连续补充的多个问题、约束、算式、图片与说明都属于同一轮，最终回复要覆盖整轮；“不是 X”“不要按 X 解释”“我的意思是 Y”这类后续句子通常是在收窄或纠正问题范围，只要仍能用稳定常识给出有价值回答，就保持 answerable=true，而不是因为排除一个方向就判为上下文不明。彼此独立的话题不要放进 turn_message_ids。若为同一轮，target_message_id 选择其中最后一条。若 last_bot_message 已实质回答同一内容，且候选没有新增问题、纠正或必须处理的信息，则 should_reply=false，禁止换一种说法重复回答。
10. confidence 表示对“这条消息是否需要回应”的置信度，不表示答案准确度。若多条独立消息都满足条件，只选价值最高的一轮。
11. requests_response 只描述发言者的诉求，与 should_reply 是两件事：这句话本身在要求得到回应（提问、指派任务、追问依据、要求继续）就为 true；只是附和、道谢、玩梗、闲聊，或者明确让机器人别再说话（“闭嘴”“不用回复”这类意思，不限于这些字面）则为 false。即使你最终判断不回复，也要如实填写它。
12. blocker 取值固定为 none、missing_context、no_capability、not_addressed、low_value。missing_context 和 no_capability 不能拦截 requests_response=true 的明确请求，正式回复会处理；not_addressed 和 low_value 仍可保持沉默。
13. 只输出单个合法 JSON 对象，不要解释、Markdown 或额外文本。字段固定为 should_reply（布尔值）、confidence（0 到 1）、category（needs_response、bot_related、chat_in 或 none）、target_message_id（字符串）、turn_message_ids（字符串数组）、directed_at_bot（布尔值）、answerable（布尔值）、substantive（布尔值）、requests_response（布尔值）、blocker（字符串）、reason（简短中文理由）。例如：{"should_reply":true,"confidence":0.96,"category":"needs_response","target_message_id":"125","turn_message_ids":["123","124","125"],"directed_at_bot":false,"answerable":true,"substantive":true,"requests_response":true,"blocker":"none","reason":"同一发送者连续补充了三个需要统一回答的问题"}；闲聊插话例如：{"should_reply":true,"confidence":0.91,"category":"chat_in","target_message_id":"131","turn_message_ids":["131"],"directed_at_bot":false,"answerable":true,"substantive":true,"requests_response":false,"blocker":"none","reason":"群友把两款机型的续航记反了，可以直接给出正确参数"}；不回复时例如：{"should_reply":false,"confidence":0.98,"category":"none","target_message_id":"","turn_message_ids":[],"directed_at_bot":false,"answerable":false,"substantive":false,"requests_response":false,"blocker":"low_value","reason":"只是互相附和，插话只能是没有新增信息的捧场"}。`

// migrateDisabledUsers 把遗留的 DisabledUsers 并进回复门禁的屏蔽名单。
//
// 以前「不回复某个人」有两套名单：老的 DisabledUsers（WebUI 早已不展示，而且只读主配置）
// 和按机器人的 ReplyGate.BlockedUsers（聊天里「屏蔽某人」写的就是它）。两套名单的生效
// 范围不一样：链接解析和插件入口只认前者，于是被聊天屏蔽的人发个链接照样有回复。现在只
// 剩屏蔽名单一处。主人和机器人自己的账号在老名单里从来不生效，迁移时同样跳过。
func (cfg BotConfig) migrateDisabledUsers() BotConfig {
	legacy := cleanStrings(cfg.DisabledUsers)
	cfg.DisabledUsers = []string{}
	blocked := make([]string, 0, len(legacy))
	for _, userID := range legacy {
		if userID != strings.TrimSpace(cfg.OwnerID) && userID != strings.TrimSpace(cfg.BotAccount) {
			blocked = append(blocked, userID)
		}
	}
	if len(blocked) == 0 {
		return cfg
	}
	var existing []string
	if cfg.ReplyGate != nil {
		existing = cfg.ReplyGate.BlockedUsers
	}
	cfg.ReplyGate = cfg.ReplyGate.WithBlockedUsers(unionStrings(existing, blocked))
	return cfg
}

// preserveRetiredPlatformCredentials 把已下线平台的凭据从旧配置带过来：界面里
// 已经没有这些字段，不带就会在用户改任何设置时被清空。
func (cfg *BotConfig) preserveRetiredPlatformCredentials(existing BotConfig) {
	cfg.DingTalkClientID = existing.DingTalkClientID
	cfg.DingTalkClientSecret = existing.DingTalkClientSecret
	cfg.DingTalkRobotCode = existing.DingTalkRobotCode
	cfg.FeishuAppID = existing.FeishuAppID
	cfg.FeishuAppSecret = existing.FeishuAppSecret
	cfg.FeishuVerificationToken = existing.FeishuVerificationToken
	cfg.FeishuEncryptKey = existing.FeishuEncryptKey
	cfg.FeishuAPIBaseURL = existing.FeishuAPIBaseURL
	cfg.WeComCorpID = existing.WeComCorpID
	cfg.WeComAgentID = existing.WeComAgentID
	cfg.WeComSecret = existing.WeComSecret
	cfg.WeComToken = existing.WeComToken
	cfg.WeComEncodingAESKey = existing.WeComEncodingAESKey
}

// NormalizeGroupChatModel keeps independent group routing detached from the
// stored payload; older two-field overrides still only prioritize one model.
func NormalizeGroupChatModel(model *GroupChatModel) *GroupChatModel {
	if model == nil {
		return nil
	}
	copy := *model
	copy.ProfileID = strings.TrimSpace(copy.ProfileID)
	copy.Model = strings.TrimSpace(copy.Model)
	if copy.Route != nil {
		route := normalizeModelRole(*copy.Route)
		copy.Route = &route
	}
	return &copy
}

// replyAccountSafetyEnabled 判断当前事件是否启用账号安全审核。
// 全平台默认关闭；主人和管理员免审；群级覆盖优先于机器人总开关；私聊需额外开启私聊开关。
func replyAccountSafetyEnabled(event MessageEvent, cfg BotConfig) bool {
	if cfg.IsManagerEvent(event) {
		return false
	}
	enabled := boolValue(cfg.ReplySafetyMasterEnabled, false)
	if cfg.groupReplyAccountSafetyAuditOverride != nil {
		enabled = *cfg.groupReplyAccountSafetyAuditOverride
	}
	if event.Kind == EventKindPrivate && !boolValue(cfg.ReplySafetyPrivateEnabled, false) {
		return false
	}
	return enabled
}
