// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

var explicitQQAccountPattern = regexp.MustCompile(`[1-9][0-9]{4,13}`)

// 图片编辑要用到的头像来源。
//
// 早期实现是拿四张词表去猜用户想编辑谁的头像：正文里出现「头像」就把被引用者拉
// 进来，出现「群头像」取本群，出现「我的头像」取发送者，出现「你的头像」取机器人；
// 取不到人时还会拿群成员的名片和昵称去正文里做无边界子串匹配，靠命中判断「用户
// 说的是这个人」。这是用关键词判断语义意图——同义说法一变就选错人，选错的代价是
// 把不相干的人的头像喂进图生图管线。
//
// 现在由模型在调用 image 时点名要哪几个来源：本群、机器人、发送者，或某个
// 具体成员。名字到 user_id 的对应关系模型本来就能从上下文和群成员工具里拿到，运行时
// 只负责把 id 换成头像地址。成员头像不再核对在不在群：Telegram 隐藏成员的群里
// getChatMember 一律 CHAT_ADMIN_REQUIRED，只靠最近几十条上下文核对，活跃群里半小时
// 前说过话的人就取不到了；头像本身平台就对外可见，按 id 直接取。
const (
	avatarSourceGroup        = "group_avatar"
	avatarSourceGroupPrefix  = "group_avatar:"
	avatarSourceBot          = "bot_avatar"
	avatarSourceSender       = "sender_avatar"
	avatarSourceMemberPrefix = "member_avatar:"

	// avatarSourceParamValues 是 download 和 read 的 avatar 参数共用的取值说明。
	avatarSourceParamValues = avatarSourceBot + `、` + avatarSourceSender + `、` + avatarSourceGroup + `（当前群）、` + avatarSourceGroupPrefix + `<群号>、` + avatarSourceMemberPrefix + `<用户ID>`
)

// image 工具给模型的头像参数。以前是字符串数组 identity_sources，靠 member_avatar:<id>
// 这类前缀区分来源；按需目录只给模型看一行参数签名，签名里只有 string[]，前缀写法
// 模型看不到。线上 terra 在 QQ 官方群里直接填了发送者的 openid，回放里还编出了
// user_avatar、github:SuInk。改成 {type, id} 后，type 的枚举就写在签名里。
const (
	imageAvatarTypeSender = "sender"
	imageAvatarTypeBot    = "bot"
	imageAvatarTypeGroup  = "group"
	imageAvatarTypeMember = "member"
)

// 2026-12-15 用 k3 回放，单说「形象和头像一样」时 12 次都没带头像，
// 明确写出 bot 参数后 8 次有 7 次带上。参数写法跟着改图能力一起提供。
func imageAvatarsParam() map[string]any {
	return describedParam(`用作原图的头像，优先于当前消息里的图。画你自己时默认用 avatars=[{"type":"bot"}]。图片模型自己看得到头像，prompt 里写换成参考头像里的角色即可，别凭猜测或聊天里别的图描述头像人物的外貌。type：sender 发送者，bot 你自己，group 本群（别的群把群号填进 id），member 某个成员（id 填 user_id，当前平台账号，按名字指人先查出 id）`, map[string]any{
		"type": "array",
		"items": toolObjectSchema([]string{"type"}, map[string]any{
			"type": map[string]any{"type": "string", "enum": []string{imageAvatarTypeSender, imageAvatarTypeBot, imageAvatarTypeGroup, imageAvatarTypeMember}},
			"id":   map[string]any{"type": "string"},
		}),
	})
}

// imageAvatarSources 把 avatars 换成内部的来源写法，填错当场报错让模型改。
func imageAvatarSources(raw any) ([]string, error) {
	items, ok := raw.([]any)
	if raw == nil || (ok && len(items) == 0) {
		return nil, nil
	}
	if !ok {
		return nil, fmt.Errorf(`avatars 要写成数组，例如 [{"type":"sender"}] 或 [{"type":"member","id":"<user_id>"}]`)
	}
	var out []string
	for _, item := range items {
		entry, _ := item.(map[string]any)
		kind, _ := entry["type"].(string)
		id, _ := entry["id"].(string)
		id = strings.TrimSpace(id)
		switch strings.TrimSpace(kind) {
		case imageAvatarTypeSender:
			out = append(out, avatarSourceSender)
		case imageAvatarTypeBot:
			out = append(out, avatarSourceBot)
		case imageAvatarTypeGroup:
			if id == "" {
				out = append(out, avatarSourceGroup)
			} else {
				out = append(out, avatarSourceGroupPrefix+id)
			}
		case imageAvatarTypeMember:
			if id == "" {
				return nil, fmt.Errorf(`avatars 里 type=member 要在 id 填这个人的 user_id；发送者自己用 {"type":"sender"}`)
			}
			out = append(out, avatarSourceMemberPrefix+id)
		default:
			return nil, fmt.Errorf("avatars 的 type 只能是 sender、bot、group、member，收到 %q", kind)
		}
	}
	return out, nil
}

// avatarIdentityImageURLs 把模型点名的来源换成图片地址。
func (r *Runtime) avatarIdentityImageURLs(ctx context.Context, event MessageEvent, selected []string) []string {
	resolved, _ := r.avatarIdentitySources(ctx, event, selected)
	var out []string
	for _, source := range resolved {
		out = appendImageEditSourceImages(out, source.URL)
	}
	return out
}

// resolvedImageEditSource 是一张解析出来的原图和它的来历。来历要一路带到工具结果
// 里：模型只有看到「这次真正用的是谁的头像、哪条消息的图」，才不会嘴上说用了 A、
// 实际交给图片模型的是 B。
type resolvedImageEditSource struct {
	URL  string
	Used imageEditSourceUsed
}

// avatarIdentitySources 和 avatarIdentityImageURLs 同一套解析规则，另外交出每张头像
// 的来历，以及没能解析的来源（平台取不到头像、群号不在当前会话里）。
func (r *Runtime) avatarIdentitySources(ctx context.Context, event MessageEvent, selected []string) ([]resolvedImageEditSource, []string) {
	if len(selected) == 0 || (event.Kind != EventKindGroup && event.Kind != EventKindPrivate) {
		return nil, selected
	}
	botID := r.avatarBotID(event)
	var (
		out    []resolvedImageEditSource
		failed []string
		seen   = map[string]bool{}
	)
	add := func(url string, used imageEditSourceUsed) bool {
		url = strings.TrimSpace(url)
		if url == "" {
			return false
		}
		if !seen[url] {
			seen[url] = true
			out = append(out, resolvedImageEditSource{URL: url, Used: used})
		}
		return true
	}
	for _, raw := range selected {
		if len(out) >= maxAvatarImageSources {
			break
		}
		id := normalizeAvatarIdentitySource(raw)
		ok := false
		switch {
		case id == avatarSourceGroup:
			if event.Kind == EventKindGroup && strings.TrimSpace(event.GroupID) != "" {
				ok = add(r.avatarSourceURL(ctx, event, event.GroupID, true), imageEditSourceUsed{Kind: avatarSourceGroup, GroupID: strings.TrimSpace(event.GroupID)})
			}
		case strings.HasPrefix(id, avatarSourceGroupPrefix):
			groupID := strings.TrimSpace(strings.TrimPrefix(id, avatarSourceGroupPrefix))
			if groupID == "" {
				break
			}
			if (event.Kind == EventKindGroup && groupID == strings.TrimSpace(event.GroupID)) ||
				(event.Kind == EventKindPrivate && r.privateGroupAvatarAllowed(ctx, event, groupID)) {
				ok = add(r.avatarSourceURL(ctx, event, groupID, true), imageEditSourceUsed{Kind: avatarSourceGroup, GroupID: groupID})
			}
		case id == avatarSourceBot:
			if botID != "" {
				ok = add(r.avatarSourceURL(ctx, event, botID, false), imageEditSourceUsed{Kind: avatarSourceBot, UserID: botID})
			}
		case id == avatarSourceSender:
			if userID := strings.TrimSpace(event.UserID); userID != "" {
				ok = add(r.avatarSourceURL(ctx, event, userID, false), imageEditSourceUsed{Kind: avatarSourceSender, UserID: userID, User: strings.TrimSpace(event.SenderName)})
			}
		case strings.HasPrefix(id, avatarSourceMemberPrefix):
			userID := strings.TrimSpace(strings.TrimPrefix(id, avatarSourceMemberPrefix))
			if userID == "" {
				break
			}
			ok = add(r.avatarSourceURL(ctx, event, userID, false), imageEditSourceUsed{Kind: "member_avatar", UserID: userID, User: r.knownDisplayName(event, userID)})
		}
		if !ok && id != "" {
			failed = append(failed, id)
		}
	}
	return out, failed
}

// normalizeAvatarIdentitySource 把裸 user_id 当成 member_avatar:<id>。模型那边已经
// 改用 avatars，这里兜意图路由那条路：它的输出格式仍是 identity_sources 字符串。
// 裸 id 的意思没有歧义：固定来源名和带前缀的写法都不是纯 id，群头像必须写
// group_avatar:<群号>。
func normalizeAvatarIdentitySource(raw string) string {
	id := strings.TrimSpace(raw)
	switch {
	case id == "", id == avatarSourceGroup, id == avatarSourceBot, id == avatarSourceSender,
		strings.Contains(id, ":"):
		return id
	}
	return avatarSourceMemberPrefix + id
}

// knownDisplayName 从当前会话的历史里找这个人的昵称，找不到就留空，不去打接口。
func (r *Runtime) knownDisplayName(event MessageEvent, userID string) string {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return ""
	}
	if userID == strings.TrimSpace(event.UserID) && strings.TrimSpace(event.SenderName) != "" {
		return strings.TrimSpace(event.SenderName)
	}
	history := r.contextHistory(event)
	for index := len(history) - 1; index >= 0; index-- {
		item := history[index]
		if strings.TrimSpace(item.UserID) == userID && strings.TrimSpace(item.SenderName) != "" {
			return strings.TrimSpace(item.SenderName)
		}
		if item.Quoted != nil && strings.TrimSpace(item.Quoted.UserID) == userID && strings.TrimSpace(item.Quoted.SenderName) != "" {
			return strings.TrimSpace(item.Quoted.SenderName)
		}
	}
	return ""
}

// avatarBotID 是 bot_avatar 指向的账号：配置里写了机器人账号就用它，否则用事件上报的自身 ID。
func (r *Runtime) avatarBotID(event MessageEvent) string {
	if botID := strings.TrimSpace(r.effectiveConfigForEvent(event).BotAccount); botID != "" {
		return botID
	}
	return strings.TrimSpace(event.SelfID)
}

func (r *Runtime) privateGroupAvatarAllowed(ctx context.Context, event MessageEvent, groupID string) bool {
	if IsOneBotPlatform(r.currentPlatform(event)) {
		return explicitAccountIDs(event.Segments)[groupID]
	}
	if groupID == "" {
		return false
	}
	// A private Telegram group ID is negative. Knowing its ID alone does not
	// authorize an outsider to see its avatar through the bot.
	pattern := regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])` + regexp.QuoteMeta(groupID) + `(?:[^A-Za-z0-9_-]|$)`)
	if !pattern.MatchString(PlainText(event.Segments)) {
		return false
	}
	_, err := r.getGroupMemberInfoForEvent(ctx, event, groupID, event.UserID)
	return err == nil
}

func explicitAccountIDs(segments []MessageSegment) map[string]bool {
	ids := map[string]bool{}
	for _, segment := range segments {
		if segment.Type != "text" {
			continue
		}
		for _, id := range explicitQQAccountPattern.FindAllString(segment.Data["text"], -1) {
			ids[id] = true
		}
	}
	return ids
}

// defaultAvatarIdentitySources 是模型没有点名时的兜底：只取被 @ 的成员。@ 是用户
// 亲手打出的结构化指向，不需要再去读措辞；其余来源必须由模型显式选择。
func defaultAvatarIdentitySources(event MessageEvent, botID string) []string {
	var ids []string
	for _, userID := range mentionedUserIDs(event.Segments) {
		if strings.TrimSpace(userID) == strings.TrimSpace(botID) {
			continue
		}
		ids = append(ids, avatarSourceMemberPrefix+userID)
	}
	return ids
}
