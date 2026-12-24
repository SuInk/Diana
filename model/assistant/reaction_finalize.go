// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/applog"
)

// 贴表情回应（Reaction）：支持 Telegram（setMessageReaction）与 OneBot v11（set_msg_emoji_like）。
// 提供两条互补路径（共用同一套校验与防重；同一条消息同一表情只贴一次，次数不另设上限）：
// 1. 中途即刻发（react 常驻核心工具）：开始查资料/跑命令前立刻先贴 👀/🫡/🔥，不结束本轮；
// 2. 收尾一步发（send.reaction 原生字段）：纯聊天只贴表情（text=""）或边回话边贴，0 额外往返。
// 被 @、点名或直接提问时不能只靠 reaction 代替文字回复。
const (
	dianaReactionToolName           = "react"
	reactionFinalizeFieldName       = "reaction"
	reactionTargetFinalizeFieldName = "reaction_target"
)

// Telegram Bot API 官方 ReactionTypeEmoji 73 项白名单（逐字节核对自 core.telegram.org/bots/api）：
// 注意 Telegram 严格不接受 6 个表情里的 U+FE0F 变体选择符（必须是 ❤、❤‍🔥、✍、☃、🤷‍♂、🤷‍♀）。
var telegramReactionEmojiSet = map[string]bool{
	"👍": true, "👎": true, "❤": true, "🔥": true, "🥰": true, "👏": true, "😁": true,
	"🤔": true, "🤯": true, "😱": true, "🤬": true, "😢": true, "🎉": true, "🤩": true,
	"🤮": true, "💩": true, "🙏": true, "👌": true, "🕊": true, "🤡": true, "🥱": true,
	"🥴": true, "😍": true, "🐳": true, "❤‍🔥": true, "🌚": true, "🌭": true, "💯": true,
	"🤣": true, "⚡": true, "🍌": true, "🏆": true, "💔": true, "🤨": true, "😐": true,
	"🍓": true, "🍾": true, "💋": true, "🖕": true, "😈": true, "😴": true, "😭": true,
	"🤓": true, "👻": true, "👨‍💻": true, "👀": true, "🎃": true, "🙈": true, "😇": true,
	"😨": true, "🤝": true, "✍": true, "🤗": true, "🫡": true, "🎅": true, "🎄": true,
	"☃": true, "💅": true, "🤪": true, "🗿": true, "🆒": true, "💘": true, "🙉": true,
	"🦄": true, "😘": true, "💊": true, "🙊": true, "😎": true, "👾": true, "🤷‍♂": true,
	"🤷": true, "🤷‍♀": true, "😡": true,
}

// 常见但不在 Telegram 官方 reaction 集合里的 emoji 别名归拢到最贴近的合法表情，避免 400。
var telegramReactionEmojiAliases = map[string]string{
	"❤️": "❤", "♥": "❤", "♥️": "❤",
	"😂": "🤣", "😆": "🤣", "😅": "😁", "😄": "😁", "😊": "🥰", "🙂": "😇",
	"🤦": "🤯", "🤦‍♂️": "🤯", "🤦‍♀️": "🤯", "❓": "🤔", "❔": "🤔",
	"✨": "🤩", "⭐": "🤩", "🌟": "🤩", "🚀": "🔥", "💪": "🔥", "🫶": "❤",
	"💀": "😭", "☠": "😭", "☠️": "😭", "😮": "😱", "😲": "😱", "😳": "😱", "🥺": "😢",
	"😓": "😢", "😤": "😡", "😠": "😡", "🙄": "🤨", "😒": "😐", "😶": "😐",
	"😏": "😎", "🤭": "🙈", "🫠": "🥴",
}

// OneBot v11 QQ 表情回应映射表：逐项核对自 QQ 官方表情表态列表
// （https://bot.q.qq.com/wiki/develop/api-v2/openapi/emoji/model.html，含 type=1 系统表情与 type=2 Unicode 码点）。
// 模型传数字 ID、中文名称或通用 emoji 都能直接发；表里没有的单个 emoji 换算成码点
// （见 emojiReactionCodePoint），接口不按客户端面板的范围拦。
var oneBotReactionEmojiIDs = map[string]string{
	// 常用 QQ 群表态中文/简称别名
	"问号":  "10068",  // ❔ 问号
	"捂脸":  "264",    // 捂脸
	"紧张":  "128560", // 😰 紧张
	"辣眼睛": "265",    // 辣眼睛（地铁老人手机）
	"续标识": "424",    // 续标识（狂按红按钮）
	"赞":   "76",     // 赞
	"NO":  "123",    // NO（摇动手指）
	"no":  "123",    // NO（摇动手指）
	"大哭":  "128557", // 😭 大哭
	"拥抱":  "49",     // 拥抱
	"爱心":  "66",     // 爱心
	"OK":  "124",    // OK
	"ok":  "124",    // OK
	"敬礼":  "282",    // 敬礼
	// 常用点赞 / 认可 / 庆祝
	"👍":    "76",     // 赞（或 128077 👍）
	"👎":    "123",    // NO（摇动手指，玩笑意味的不赞同）
	"🙅":    "123",    // NO
	"🙅‍♂️": "123",    // NO
	"🙅‍♀️": "123",    // NO
	"☝️":   "123",    // NO
	"☝":    "123",    // NO
	"❤️":   "66",     // 爱心
	"❤":    "66",     // 爱心
	"♥":    "66",     // 爱心
	"♥️":   "66",     // 爱心
	"🥰":    "319",    // 比心
	"🔥":    "128293", // 🔥 火
	"👏":    "99",     // 鼓掌
	"🎉":    "127881", // 🎉 庆祝
	"✨":    "10024",  // ✨ 闪光
	"🤩":    "318",    // 崇拜
	"💯":    "299",    // 牛啊
	"👌":    "124",    // OK
	"💪":    "128170", // 💪 肌肉
	"🤝":    "78",     // 握手
	"🙏":    "297",    // 拜谢
	"🫡":    "282",    // 敬礼
	"🤗":    "49",     // 拥抱
	// 思考 / 情绪反应
	"🤔":    "10068",  // ❔ 问号（比老黄豆问号脸更自然）
	"❓":    "10068",  // ❔ 问号
	"❔":    "10068",  // ❔ 问号
	"😁":    "128513", // 😁 呲牙
	"😄":    "128516", // 😄 高兴
	"😊":    "128522", // 😊 嘿嘿
	"🤣":    "264",    // 捂脸（QQ 笑哭）
	"😂":    "264",    // 捂脸（QQ 笑哭）
	"😅":    "128531", // 😓 汗
	"😓":    "128531", // 😓 汗
	"🤯":    "424",    // 续标识（太逆天了）
	"😱":    "128560", // 😰 紧张
	"😳":    "128563", // 😳 瞪眼
	"😰":    "128560", // 😰 紧张
	"😢":    "5",      // 流泪
	"😭":    "128557", // 😭 大哭
	"😔":    "128532", // 😔 失落
	"🤦":    "264",    // 捂脸
	"🤦‍♂️": "264",    // 捂脸
	"🤦‍♀️": "264",    // 捂脸
	"😡":    "326",    // 生气
	"😴":    "8",      // 睡
	"🥱":    "104",    // 哈欠
	"😐":    "284",    // 面无表情
	"😒":    "128530", // 😒 不屑
	"😏":    "128527", // 😏 哼哼
	"😎":    "16",     // 酷
	"😘":    "128536", // 😘 飞吻
	// 常见趣味 / 物品
	"🍉": "271",    // 吃瓜
	"🐶": "179",    // doge
	"🐱": "307",    // 喵喵
	"❌": "10060",  // ❌ 错误
	"☕": "9749",   // ☕ 咖啡
	"🍓": "127827", // 🍓 草莓
	"🌹": "127801", // 🌹 玫瑰
	"🍺": "127866", // 🍺 啤酒
	"🍻": "127867", // 🍻 干杯
	"🐳": "128051", // 🐳 鲸鱼
}

const oneBotReactionPalette = "10068问号（太抽象/什么鬼）、128560紧张（有点恶心/太超前）、" +
	"265辣眼睛（地铁老人手机：轻度逆天）、424续标识（狂按红按钮：太逆天了，常用）、76赞、" +
	"123NO（摇手指调侃不赞同）、128557大哭（玩笑式“不——”）、49拥抱（安慰）、66爱心、" +
	"124OK、282敬礼、10024✨、128293🔥、127881🎉。"

func offersReactionFinalizeField(platform string, event MessageEvent) bool {
	if event.Kind == EventKindGroup && (platform == PlatformTelegram || IsOneBotPlatform(platform)) {
		return true
	}
	return platform == PlatformTelegram && event.Kind == EventKindPrivate
}

func reactionFinalizeFields(platform string) []agent.FinalizeField {
	desc := "贴 Telegram 支持的 reaction emoji（如 👍❤️🔥🤣🤔😱🎉👏）；可只贴不发文字，被 @/提问时不能代替回复。"
	if IsOneBotPlatform(platform) {
		desc = "贴 QQ 表情回应（数字 ID 或任意单个 emoji）；可只贴不发文字，被 @/提问时不能代替回复。"
	}
	return []agent.FinalizeField{
		{
			Name:        reactionFinalizeFieldName,
			Delivers:    true,
			Description: desc,
		},
		{
			Name:        reactionTargetFinalizeFieldName,
			Description: "目标消息 message_id（留空贴当前消息）",
		},
	}
}

type finalizeReactionKey struct{}

type finalizeReaction struct {
	mu                 sync.Mutex
	emoji              string
	targetID           string
	reactedMidTurn     bool
	proactiveTriggered bool
}

func withFinalizeReaction(ctx context.Context, proactiveTriggered bool) (context.Context, *finalizeReaction) {
	holder := &finalizeReaction{proactiveTriggered: proactiveTriggered}
	return context.WithValue(ctx, finalizeReactionKey{}, holder), holder
}

func finalizeReactionFromContext(ctx context.Context) *finalizeReaction {
	holder, _ := ctx.Value(finalizeReactionKey{}).(*finalizeReaction)
	return holder
}

func (f *finalizeReaction) set(emoji, targetID string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.emoji = strings.TrimSpace(emoji)
	f.targetID = strings.TrimSpace(targetID)
	f.mu.Unlock()
}

func (f *finalizeReaction) markMidTurn() {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.reactedMidTurn = true
	f.mu.Unlock()
}

func (f *finalizeReaction) hadMidTurn() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reactedMidTurn
}

func (f *finalizeReaction) take() (string, string) {
	if f == nil {
		return "", ""
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	emoji, target := f.emoji, f.targetID
	f.emoji, f.targetID = "", ""
	return emoji, target
}

type dianaReactionTool struct {
	runtime  *Runtime
	event    MessageEvent
	platform string
}

func newDianaReactionTool(runtime *Runtime, event MessageEvent) *dianaReactionTool {
	platform := NormalizePlatformID(event.Platform)
	if runtime != nil {
		platform = runtime.currentPlatform(event)
	}
	return &dianaReactionTool{runtime: runtime, event: event, platform: platform}
}

func (t *dianaReactionTool) Name() string { return dianaReactionToolName }

func (t *dianaReactionTool) Description() string {
	if t != nil && IsOneBotPlatform(t.platform) {
		return "中途立刻给 QQ 消息贴表情回应（不结束本轮；被 @/点名/提问时不能代替文字）。传数字 ID 或任意单个 emoji，推荐：" + oneBotReactionPalette
	}
	return "中途立刻给消息贴一个表情回应（不结束本轮）。开始查资料、拉仓库跑代码前可先贴 👀/🫡/🔥 让对方立刻看到反馈，也可中途给好笑、精彩或纯表情包的消息贴表情；被 @、点名或直接提问时不能只靠贴表情代替文字回复。"
}

func (t *dianaReactionTool) InputSchema() map[string]any {
	emojiDesc := "Telegram 支持的 reaction emoji（如 👍 ❤️ 🔥 🤣 🤔 🤯 😱 😢 🎉 👏 💯 🙏 👌 🫡 👀）"
	if t != nil && IsOneBotPlatform(t.platform) {
		emojiDesc = "QQ 表情数字 ID 或任意单个 emoji（见工具说明里的推荐表态，如 10068/265/424/76/123/128557/49/66/124/282）"
	}
	return withOwnerTargetParams(toolObjectSchema([]string{"emoji"}, map[string]any{
		"emoji":      toolStringParam(emojiDesc),
		"message_id": toolStringParam("要贴表情的本会话消息 message_id（原样复制上文标识）；留空默认贴给当前触发消息"),
	}))
}

func (t *dianaReactionTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("react tool: runtime is not configured")
	}
	if scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input); err != nil {
		return "", err
	} else if moved {
		scoped := *t
		scoped.event = scopedEvent
		t = &scoped
	}
	emoji := strings.TrimSpace(configToolString(input, "emoji"))
	targetID := strings.TrimSpace(configToolString(input, "message_id"))
	var result reactionDeliverResult
	err := t.runtime.withReplySuppressionOutboundGate(ctx, t.event, func(sendCtx context.Context) error {
		result = t.runtime.deliverReaction(sendCtx, t.event, emoji, targetID)
		return nil
	})
	if err != nil {
		return marshalReactionToolResult(map[string]any{
			"ok":     false,
			"action": "skipped",
			"reason": err.Error(),
		})
	}
	if !result.sent {
		return marshalReactionToolResult(map[string]any{
			"ok":     false,
			"action": "skipped",
			"reason": result.reason,
		})
	}
	finalizeReactionFromContext(ctx).markMidTurn()
	return marshalReactionToolResult(map[string]any{
		"ok":         true,
		"action":     "reacted",
		"message_id": result.targetID,
		"emoji":      result.emoji,
		"message":    "表情回应已贴上；可继续调用其他工具或用 send 补文字，若不想打字最后 send silent=true 即可。",
	})
}

func marshalReactionToolResult(payload map[string]any) (string, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func normalizeTelegramReactionEmoji(raw string) (string, bool) {
	emoji := strings.TrimSpace(raw)
	if emoji == "" {
		return "", false
	}
	if telegramReactionEmojiSet[emoji] {
		return emoji, true
	}
	if mapped, ok := telegramReactionEmojiAliases[emoji]; ok && telegramReactionEmojiSet[mapped] {
		return mapped, true
	}
	stripped := strings.ReplaceAll(emoji, "\ufe0f", "")
	if stripped != emoji {
		if telegramReactionEmojiSet[stripped] {
			return stripped, true
		}
		if mapped, ok := telegramReactionEmojiAliases[stripped]; ok && telegramReactionEmojiSet[mapped] {
			return mapped, true
		}
	}
	return "", false
}

func normalizeOneBotReactionEmojiID(raw string) (string, bool) {
	val := strings.TrimSpace(raw)
	id := val
	if !isNumericReactionID(val) {
		plain := emojiModifierStripper.Replace(val)
		id = firstNonEmpty(oneBotReactionEmojiIDs[val], oneBotReactionEmojiIDs[plain])
		if id == "" {
			alias := ""
			if tg, ok := normalizeTelegramReactionEmoji(val); ok {
				alias = oneBotReactionEmojiIDs[tg]
			}
			// 归到捂脸的别名（😆）照旧跳过，其余优先贴它自己，贴不了才用相近的。
			if alias != "264" {
				id = emojiReactionCodePoint(plain)
			}
			id = firstNonEmpty(id, alias)
		}
	}
	// 统一按最终 QQ 编号跳过捂脸。保留别名映射，避免 🤦 回退到 Telegram 的 🤯 后误贴 424。
	if id == "" || strings.TrimLeft(id, "0") == "264" {
		return "", false
	}
	return id, true
}

// emojiModifierStripper 去掉变体选择符和肤色，剩下的才能当一个码点贴。
var emojiModifierStripper = strings.NewReplacer("\ufe0f", "", "\U0001F3FB", "", "\U0001F3FC", "", "\U0001F3FD", "", "\U0001F3FE", "", "\U0001F3FF", "")

// emojiReactionCodePoint 把单个 emoji 换算成 set_msg_emoji_like 要的十进制码点。国旗、家庭
// 这类由几个码点拼成的一个数字表示不了，返回空。
func emojiReactionCodePoint(emoji string) string {
	runes := []rune(emoji)
	if len(runes) != 1 || !isEmojiRune(runes[0]) {
		return ""
	}
	return strconv.Itoa(int(runes[0]))
}

func isEmojiRune(r rune) bool {
	switch {
	case r >= 0x1F1E6 && r <= 0x1F1FF, r >= 0x1F3FB && r <= 0x1F3FF: // 国旗的半边、单独的肤色
		return false
	case r >= 0x1F000 && r <= 0x1FAFF, r >= 0x2190 && r <= 0x2BFF:
		return true
	}
	return strings.ContainsRune("©®‼⁉™ℹ〰〽㊗㊙", r)
}

func isNumericReactionID(id string) bool {
	if len(id) == 0 || len(id) > 10 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

func (r *Runtime) reactionMessageInSession(event MessageEvent, messageID string) bool {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return false
	}
	if strings.TrimSpace(event.MessageID) == messageID {
		return true
	}
	if event.Quoted != nil && strings.TrimSpace(event.Quoted.MessageID) == messageID {
		return true
	}
	for _, item := range event.carryOver {
		if strings.TrimSpace(item.MessageID) == messageID {
			return true
		}
	}
	for _, item := range event.replyQuoteCandidates {
		if strings.TrimSpace(item.MessageID) == messageID {
			return true
		}
	}
	for _, item := range event.backlogTurn {
		if strings.TrimSpace(item.Event.MessageID) == messageID {
			return true
		}
	}
	r.mu.RLock()
	history := r.history[sessionKey(event)]
	for i := len(history) - 1; i >= 0; i-- {
		if strings.TrimSpace(history[i].MessageID) == messageID {
			r.mu.RUnlock()
			return true
		}
	}
	r.mu.RUnlock()
	return false
}

func (r *Runtime) claimReactionSend(event MessageEvent, messageID, normalizedEmoji string, now time.Time) bool {
	session := sessionKey(event)
	dedupeKey := session + "|" + messageID + "|" + normalizedEmoji
	r.reactionMu.Lock()
	defer r.reactionMu.Unlock()
	if r.reactionMessageSent == nil {
		r.reactionMessageSent = map[string]time.Time{}
	}
	if _, existed := r.reactionMessageSent[dedupeKey]; existed {
		return false
	}
	r.reactionMessageSent[dedupeKey] = now
	for key, at := range r.reactionMessageSent {
		if now.Sub(at) > 2*time.Hour {
			delete(r.reactionMessageSent, key)
		}
	}
	return true
}

func (r *Runtime) releaseReactionSend(event MessageEvent, messageID, normalizedEmoji string) {
	session := sessionKey(event)
	dedupeKey := session + "|" + messageID + "|" + normalizedEmoji
	r.reactionMu.Lock()
	defer r.reactionMu.Unlock()
	delete(r.reactionMessageSent, dedupeKey)
}

type reactionDeliverResult struct {
	sent     bool
	targetID string
	emoji    string
	reason   string
}

// sendFinalizeReaction 给本会话指定消息（默认当前触发消息）贴一个表情回应。
// 失败、限流或不支持时只记日志，不阻断正文发送。
func (r *Runtime) sendFinalizeReaction(ctx context.Context, event MessageEvent, rawEmoji, targetID string) {
	_ = r.deliverReaction(ctx, event, rawEmoji, targetID)
}

func (r *Runtime) deliverReaction(ctx context.Context, event MessageEvent, rawEmoji, targetID string) reactionDeliverResult {
	if r == nil || ctx.Err() != nil {
		return reactionDeliverResult{reason: "上下文已取消"}
	}
	rawEmoji = strings.TrimSpace(rawEmoji)
	if rawEmoji == "" {
		return reactionDeliverResult{reason: "未提供表情"}
	}
	targetID = strings.TrimSpace(targetID)
	if targetID == "" {
		targetID = strings.TrimSpace(event.MessageID)
	}
	if targetID == "" || !r.reactionMessageInSession(event, targetID) {
		return reactionDeliverResult{reason: "目标消息不属于当前会话或缺少 message_id"}
	}
	channel, platform, err := r.outboundChannelForEvent(event)
	if err != nil || !offersReactionFinalizeField(platform, event) {
		return reactionDeliverResult{reason: "当前平台或会话不支持贴表情回应"}
	}

	callCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	var normalized string
	var sendErr error
	switch {
	case platform == PlatformTelegram:
		emoji, ok := normalizeTelegramReactionEmoji(rawEmoji)
		if !ok {
			return reactionDeliverResult{reason: "该表情不在 Telegram 支持的 reaction 集合里"}
		}
		msgID, parseErr := strconv.ParseInt(targetID, 10, 64)
		if parseErr != nil || msgID <= 0 {
			return reactionDeliverResult{reason: "Telegram message_id 无效"}
		}
		chatID := strings.TrimSpace(event.GroupID)
		if event.Kind == EventKindPrivate {
			chatID = strings.TrimSpace(event.UserID)
		}
		if chatID == "" {
			return reactionDeliverResult{reason: "缺少 chat_id"}
		}
		normalized = emoji
		if !r.claimReactionSend(event, targetID, normalized, time.Now()) {
			return reactionDeliverResult{reason: "这条消息已贴过相同表情"}
		}
		_, sendErr = channel.CallAPI(callCtx, "setMessageReaction", map[string]any{
			"chat_id":    chatID,
			"message_id": msgID,
			"reaction":   []map[string]any{{"type": "emoji", "emoji": emoji}},
		})
	case IsOneBotPlatform(platform):
		emojiID, ok := normalizeOneBotReactionEmojiID(rawEmoji)
		if !ok {
			return reactionDeliverResult{reason: "该表情无法映射到 QQ 表情 ID"}
		}
		normalized = emojiID
		if !r.claimReactionSend(event, targetID, normalized, time.Now()) {
			return reactionDeliverResult{reason: "这条消息已贴过相同表情"}
		}
		_, sendErr = channel.CallAPI(callCtx, "set_msg_emoji_like", map[string]any{
			"message_id": oneBotIDParam(targetID),
			"emoji_id":   emojiID,
			"set":        true,
		})
	default:
		return reactionDeliverResult{reason: "当前平台不支持贴表情回应"}
	}

	if sendErr != nil {
		r.releaseReactionSend(event, targetID, normalized)
		log.Printf("diana reaction failed: platform=%s message_id=%s emoji=%s err=%v", platform, targetID, normalized, sendErr)
		return reactionDeliverResult{reason: fmt.Sprintf("平台贴表情失败: %v", sendErr)}
	}
	r.rememberSentReaction(event, targetID, reactionLabel(rawEmoji, normalized))
	if writer := r.appLogWriter(); writer != nil {
		logCtx, cancelLog := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancelLog()
		_ = writer.AppendLog(logCtx, applog.Entry{
			Kind:    applog.KindOperation,
			Level:   applog.LevelInfo,
			Action:  "message_reaction_sent",
			Message: fmt.Sprintf("已给消息 %s 贴表情回应 %s", targetID, normalized),
			Metadata: map[string]any{
				"platform":   platform,
				"group_id":   event.GroupID,
				"message_id": targetID,
				"emoji":      normalized,
			},
		})
	}
	return reactionDeliverResult{sent: true, targetID: targetID, emoji: normalized}
}
