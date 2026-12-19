// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/llm"
)

const dianaPluginMediaToolName = "plugin_media"

// 下载结果只属于本轮会话；模型只能用返回的 ID 查看或发送，不能指定本地路径。
type dianaPluginMediaTool struct {
	runtime *Runtime
	event   MessageEvent
	mu      sync.Mutex
	results map[string]PluginResponse
	sent    map[string]bool
	parts   []llm.ContentPart
}

func (t *dianaPluginMediaTool) Name() string { return dianaPluginMediaToolName }

func (t *dianaPluginMediaTool) CatalogDescription() string {
	return "主动解析社交链接或卡片消息、下载视频/图集、抽帧看视频画面（view_video）或发送解析结果（历史消息里已有的视频用 chat_history，勿凭标题猜视频、勿自拼链接）"
}

func (t *dianaPluginMediaTool) Description() string {
	return "主动解析社交链接、下载视频或图集、抽帧读取视频、发送解析结果。resolve 下载但不发送，返回 media_id；聊天里只有分享卡片、看不到链接时传那条消息的 message_id，从卡片里取链接解析。view_video 用 media_id、公网视频直链或卡片消息的 message_id 读取真实画面；send 用 ID 发到当前会话。历史消息里已带【媒体】标注的视频用 chat_history；获取和发表情包用 sticker。遵守插件开关和大小限制，画面不含音轨，不能凭标题猜视频内容，也不要自己拼 BV 号等链接。"
}

func (t *dianaPluginMediaTool) InputSchema() map[string]any {
	return withOwnerTargetParams(toolObjectSchema([]string{"action"}, map[string]any{
		"action":     toolEnumParam("先解析，再按需读取或发送", "resolve", "view_video", "send"),
		"url":        toolStringParam("resolve 的社交网页链接，或 view_video 的公网视频直链；只填聊天里原样出现或查到的链接，勿自拼 BV 号等；不接受本地路径"),
		"media_id":   toolStringParam("本轮 resolve 返回的 ID；send 必填，view_video 与 url、message_id 三选一"),
		"message_id": toolStringParam("resolve/view_video：聊天里分享卡片或带链接那条消息的 ID，从中取链接解析；与 url 二选一"),
	}))
}

// pluginMediaNoSourceHint 是没拿到可解析来源时给模型的去向：历史消息里已经缓存好的视频走
// history，别凭标题去猜或拼链接。
const pluginMediaNoSourceHint = "历史消息里已有的视频（含自动解析发出、带【媒体】标注的那条）用 chat_history 传那条的 message_id 查看；不要凭标题猜或自拼链接"

func (t *dianaPluginMediaTool) Run(ctx context.Context, input map[string]any) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parts = nil
	if t.runtime == nil {
		return "", fmt.Errorf("媒体工具未配置")
	}
	ctx, deliveryErr := t.runtime.ownerDeliveryContext(ctx, t.event, input)
	if deliveryErr != nil {
		return "", deliveryErr
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	action := configToolString(input, "action")
	id := strings.TrimSpace(configToolString(input, "media_id"))
	raw := strings.TrimSpace(configToolString(input, "url"))
	messageID := strings.TrimSpace(configToolString(input, "message_id"))
	encode := func(value any) (string, error) { data, err := json.Marshal(value); return string(data), err }
	check := func(pluginID string) error {
		plugin, _, enabled := t.runtime.pluginWithSettingsForEvent(pluginID, t.event)
		if !enabled || plugin == nil || !pluginSupportsPlatform(withBuiltinPlatformSupport(plugin.Manifest()), t.runtime.currentPlatform(t.event)) {
			return fmt.Errorf("当前会话未启用或不支持插件 %s", pluginID)
		}
		return nil
	}
	if action != "view_video" || id != "" || messageID != "" {
		if err := check(resolverPluginID); err != nil {
			return "", err
		}
	}
	switch action {
	case "resolve":
		if raw != "" && messageID != "" {
			return "", fmt.Errorf("url 与 message_id 二选一")
		}
		if raw == "" && messageID != "" {
			link, err := t.messageLink(ctx, messageID)
			if err != nil {
				return "", err
			}
			raw = link
		}
		id, resp, err := t.resolve(ctx, raw)
		if err != nil {
			return "", err
		}
		if id == "" {
			return encode(map[string]any{"ok": false, "message": "没有可用解析结果；可能受平台或群等级限制。未发送任何内容。"})
		}
		return encode(map[string]any{"ok": true, "media_id": id, "context": resp.Context, "videos": len(resp.VideoURLs), "images": len(resp.ImageURLs), "message": "已解析，尚未发送；视频内容需 view_video 查看。"})
	case "send":
		resp, ok := t.results[id]
		if !ok {
			return "", fmt.Errorf("media_id 不属于本轮解析结果，请先 resolve")
		}
		if t.sent[id] {
			return encode(map[string]any{"ok": true, "message": "该结果已发送，不再重复发送。"})
		}
		dest := ownerDeliveryEvent(ctx, t.event)
		reservation, duplicate := t.runtime.reserveResolverDelivery(dest, resp.ResolverResourceKeys)
		if duplicate {
			t.runtime.recordResolverDuplicateSuppressed(ctx, dest, resp.ResolverResourceKeys)
			if t.sent == nil {
				t.sent = map[string]bool{}
			}
			t.sent[id] = true
			return encode(map[string]any{"ok": true, "message": "该链接的解析卡片刚刚已在当前会话自动发出，已跳过重复发送。"})
		}
		delivered := false
		defer func() { t.runtime.finishResolverDelivery(reservation, delivered) }()
		if _, err := t.runtime.deliverResolverResponse(ctx, dest, resp); err != nil {
			return "", err
		}
		delivered = true
		if t.sent == nil {
			t.sent = map[string]bool{}
		}
		t.sent[id] = true
		return encode(map[string]any{"ok": true, "message": "解析结果已发送到当前会话，不要重复发送。"})
	case "view_video":
		if err := check(fileParserPluginID); err != nil {
			return "", err
		}
		given := 0
		for _, value := range []string{id, raw, messageID} {
			if value != "" {
				given++
			}
		}
		if given > 1 {
			return "", fmt.Errorf("media_id、url、message_id 三选一")
		}
		var sources []string
		switch {
		case id != "":
			resp, ok := t.results[id]
			if !ok {
				return "", fmt.Errorf("media_id 不属于本轮解析结果，请先 resolve")
			}
			sources = resp.VideoURLs
		case messageID != "":
			link, err := t.messageLink(ctx, messageID)
			if err != nil {
				return "", err
			}
			resolvedID, resp, err := t.resolve(ctx, link)
			if err != nil {
				return "", err
			}
			if resolvedID == "" {
				return "", fmt.Errorf("message_id=%s 里的链接没有可用解析结果；%s", messageID, pluginMediaNoSourceHint)
			}
			sources = resp.VideoURLs
		case raw != "":
			if err := validatePluginMediaURL(raw); err != nil {
				return "", err
			}
			sources = []string{raw}
		default:
			return "", fmt.Errorf("view_video 需要 media_id、url 或 message_id；%s", pluginMediaNoSourceHint)
		}
		if len(sources) == 0 {
			return "", fmt.Errorf("解析结果不含可读取的视频")
		}
		ctx, cancel := context.WithTimeout(t.runtime.withFileParserVideoLimit(ctx, t.event), 2*time.Minute)
		defer cancel()
		frames, reason := extractVideoContextFramesDetailed(ctx, sources, 0)
		// 抽帧目录还含暂存的视频副本，转成 data URL 后整目录删除。
		defer cleanupVideoContextFrames(frames)
		for _, image := range llmReadyImageURLs(ctx, frames) {
			t.parts = append(t.parts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: image, Detail: "high"})
		}
		if len(t.parts) == 0 {
			return "", fmt.Errorf("视频未读出画面：%s", firstNonEmpty(reason, "画面加载失败"))
		}
		return encode(map[string]any{"ok": true, "frames": len(t.parts), "message": "视频采样画面已附加，不包含音轨，也不代表完整逐帧内容。"})
	default:
		return "", fmt.Errorf("action 必须是 resolve、view_video 或 send")
	}
}

// resolve 用链接解析插件解析一个链接，结果记进本轮。没有可用结果时 id 为空、err 为 nil。
func (t *dianaPluginMediaTool) resolve(ctx context.Context, raw string) (string, PluginResponse, error) {
	if raw == "" {
		return "", PluginResponse{}, fmt.Errorf("resolve 需要 url 或 message_id；%s", pluginMediaNoSourceHint)
	}
	if err := validatePluginMediaURL(raw); err != nil {
		return "", PluginResponse{}, err
	}
	if len(t.results) >= 5 {
		return "", PluginResponse{}, fmt.Errorf("本轮最多解析 5 个媒体链接")
	}
	// 保留真实身份与群等级，但不把原消息里的其它链接重新解析一次。
	event := t.event
	event.Platform = t.runtime.currentPlatform(t.event)
	event.RawMessage, event.Segments, event.Quoted = "", nil, nil
	resp, err := t.runtime.plugins.RunOneWithGroupOverrides(ctx, resolverPluginID, PluginRequest{
		Event: event, Text: raw, OwnerID: t.runtime.effectiveConfigForEvent(t.event).OwnerIDForEvent(t.event),
		Channel: t.runtime.channel, AppLogs: t.runtime.appLogWriter(),
		TranslateResolver:       t.runtime.translateResolverText,
		SandboxedBrowserEnabled: t.runtime.sandboxedBrowserEnabled(t.event),
	}, t.runtime.pluginOverridesForEvent(t.event), t.runtime.pluginSettingOverridesForEvent(t.event))
	if err != nil {
		return "", PluginResponse{}, err
	}
	if resp == nil || (resolverVisibleReply(*resp) == "" && len(resp.ImageURLs)+len(resp.VideoURLs)+len(resp.ForwardMessages) == 0) {
		return "", PluginResponse{}, nil
	}
	if t.results == nil {
		t.results = map[string]PluginResponse{}
	}
	id := fmt.Sprintf("media_%d", len(t.results)+1)
	t.results[id] = *resp
	cleanupLocalMediaFilesLater(resp.VideoURLs, resolverLocalMediaTTL)
	return id, *resp, nil
}

// messageLink 取出某条聊天消息里可解析的第一个链接。分享卡片给模型的正文有意不带
// jumpUrl（见 onebot.go），模型手里只有标题；这里按链接解析插件同一套规则，从原始串和
// 消息段里把卡片跳转地址抠出来，免得模型凭标题自拼链接。
func (t *dianaPluginMediaTool) messageLink(ctx context.Context, messageID string) (string, error) {
	source, ok := t.sourceEvent(ctx, messageID)
	if !ok {
		return "", fmt.Errorf("找不到 message_id=%s 的消息；%s", messageID, pluginMediaNoSourceHint)
	}
	urls := extractResolverRequestURLs(PluginRequest{Event: source})
	if len(urls) == 0 {
		return "", fmt.Errorf("message_id=%s 里没有可解析的链接；%s", messageID, pluginMediaNoSourceHint)
	}
	return urls[0], nil
}

func (t *dianaPluginMediaTool) sourceEvent(ctx context.Context, messageID string) (MessageEvent, bool) {
	if messageID == strings.TrimSpace(t.event.MessageID) {
		return t.event, true
	}
	if quoted := t.event.Quoted; quoted != nil && strings.TrimSpace(quoted.MessageID) == messageID {
		source := t.event
		source.MessageID, source.RawMessage, source.Segments, source.Quoted = quoted.MessageID, quoted.RawMessage, quoted.Segments, nil
		return source, true
	}
	return t.runtime.findSemanticReferenceEvent(ctx, t.event, messageID)
}

func validatePluginMediaURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return fmt.Errorf("url 必须是 HTTP(S) 公网链接，不接受本地路径或带凭据的 URL")
	}
	// DNS、重定向和内网地址由下载层的 netguard 校验。
	return nil
}

func (t *dianaPluginMediaTool) ToolResultParts(string) []llm.ContentPart {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]llm.ContentPart(nil), t.parts...)
}
