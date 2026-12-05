package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// TelegramOwnerUsername accepts a handle with or without @. Numeric account
// identifiers remain IDs, never usernames. Display names are not accepted.
func TelegramOwnerUsername(value string) string {
	value = strings.TrimPrefix(strings.TrimSpace(value), "@")
	if len(value) < 5 || len(value) > 32 || allASCIIDigits(value) {
		return ""
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_') {
			return ""
		}
	}
	return strings.ToLower(value)
}

// OwnerIDForEvent resolves only the authenticated sender of this event. It
// neither rewrites the saved owner setting nor changes message/routing IDs.
func (cfg BotConfig) OwnerIDForEvent(event MessageEvent) string {
	owner := strings.TrimSpace(cfg.OwnerID)
	// 没填主人的机器人，在 WebUI 聊天页和通话里登录的人就是主人。webChat 只由服务端
	// 自己造的事件带，平台消息伪造不了。
	if owner == "" && event.webChat {
		return strings.TrimSpace(event.UserID)
	}
	// 账号关联到主人：标记只由入站时的 withLinkedOwner 按这台机器人的配置打上（规则见
	// linkedOwnerFor），平台消息伪造不了；机器人、自己发出的消息和别的机器人的配置一律不认。
	if event.linkedOwner && !event.SenderIsBot && !event.Outbound && strings.TrimSpace(event.UserID) != "" &&
		(cfg.ID == "" || event.ProfileID == "" || cfg.ID == event.ProfileID) {
		return strings.TrimSpace(event.UserID)
	}
	if cfg.Platform != PlatformTelegram || event.Platform != PlatformTelegram || event.SenderIsBot || event.Outbound || (cfg.ID != "" && event.ProfileID != "" && cfg.ID != event.ProfileID) {
		return owner
	}
	handle := TelegramOwnerUsername(owner)
	id, err := strconv.ParseInt(event.UserID, 10, 64)
	if handle != "" && err == nil && id > 0 && handle == TelegramOwnerUsername(event.SenderUsername) {
		return event.UserID
	}
	return owner
}

func (cfg BotConfig) IsOwnerEvent(event MessageEvent) bool {
	owner := cfg.OwnerIDForEvent(event)
	return owner != "" && owner == strings.TrimSpace(event.UserID)
}

// IsAdminEvent 报告发送者是不是主人指定的管理员（不含主人本人）。Telegram 上管理员
// 可以写成 @用户名，按发送者的用户名认，规则和主人一致：机器人、自己发出的消息和
// 别的机器人配置的事件都不算。
func (cfg BotConfig) IsAdminEvent(event MessageEvent) bool {
	user := strings.TrimSpace(event.UserID)
	if user == "" || event.SenderIsBot || event.Outbound || (cfg.ID != "" && event.ProfileID != "" && cfg.ID != event.ProfileID) {
		return false
	}
	if cfg.IsOwnerEvent(event) {
		return false
	}
	telegram := cfg.Platform == PlatformTelegram && event.Platform == PlatformTelegram
	sender := TelegramOwnerUsername(event.SenderUsername)
	for _, admin := range cfg.AdminIDs {
		admin = strings.TrimSpace(admin)
		if admin == user {
			return true
		}
		if telegram && sender != "" && TelegramOwnerUsername(admin) == sender {
			return true
		}
	}
	return false
}

// IsManagerEvent 报告发送者有没有管理权限：主人或管理员。宿主命令、插件、配置、扩展
// 这类管理入口用它；好感度、人设、通知、额度这类主人关系仍然只认 IsOwnerEvent。
func (cfg BotConfig) IsManagerEvent(event MessageEvent) bool {
	return cfg.IsOwnerEvent(event) || cfg.IsAdminEvent(event)
}

// managesEvent 是保存前的二次核对：按落库前那一刻的配置重新判一次发起人还有没有
// 管理权限。用完整事件而不是只看账号 ID，否则因账号关联算主人、或主人配成
// Telegram @用户名的人会在这一步被误拒。
func (cfg BotConfig) managesEvent(event MessageEvent) bool {
	return strings.TrimSpace(event.UserID) != "" && cfg.IsManagerEvent(event)
}

// normalizeAdminIDs 去重去空，并去掉主人自己：主人本来就有全部权限，列进管理员
// 名单只会让「取消管理员」看起来能降主人的权。
func normalizeAdminIDs(ids []string, owner string) []string {
	owner = strings.TrimSpace(owner)
	out := cleanStrings(append([]string(nil), ids...))
	kept := out[:0]
	for _, id := range out {
		if id != owner {
			kept = append(kept, id)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

// callerIdentityForEvent 是交给 MCP 和本地命令的真实调用者。它不经过模型，隐私代理
// 开着也照样是真实 ID：代理只挡模型，不挡主人自己配的扩展。
func callerIdentityForEvent(cfg BotConfig, event MessageEvent) agent.CallerIdentity {
	identity := agent.CallerIdentity{
		Platform:  NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform)),
		BotID:     strings.TrimSpace(firstNonEmpty(event.SelfID, cfg.BotAccount)),
		UserID:    strings.TrimSpace(event.UserID),
		MessageID: strings.TrimSpace(event.MessageID),
		ChatType:  string(EventKindPrivate),
		IsOwner:   cfg.IsOwnerEvent(event),
	}
	if event.Kind == EventKindGroup {
		identity.ChatType = string(EventKindGroup)
		identity.GroupID = strings.TrimSpace(event.GroupID)
	}
	return identity
}

func relationshipPolicyForEvent(cfg BotConfig, profile UserMemoryProfile, event MessageEvent) RelationshipPolicy {
	admin := cfg.IsAdminEvent(event)
	cfg.OwnerID = cfg.OwnerIDForEvent(event)
	policy := RelationshipPolicyForConfig(cfg, profile, event.UserID)
	policy.Admin = admin && !policy.Owner
	return policy
}

// rememberTelegramOwnerID 在主人配成 @用户名时，记下主人发消息时带出的数字 ID。
// Bot API 不能按用户名私聊，给主人发通知只能用数字 ID，而它只有主人开口后才知道。
func (r *Runtime) rememberTelegramOwnerID(event MessageEvent) {
	if r == nil || NormalizePlatformID(event.Platform) != PlatformTelegram {
		return
	}
	cfg := r.effectiveConfigForEvent(event)
	// 只记配置里那个主人的号：因关联算主人的是他的另一个账号，不能顶掉私聊通知的去处。
	event.linkedOwner = false
	handle := TelegramOwnerUsername(cfg.OwnerID)
	if handle == "" || !cfg.IsOwnerEvent(event) || !allASCIIDigits(strings.TrimSpace(event.UserID)) {
		return
	}
	profileID := firstNonEmpty(strings.TrimSpace(event.ProfileID), cfg.ID)
	r.telegramOwnerIDs.Store(profileID, strings.TrimSpace(event.UserID))
	r.pinTelegramOwnerID(profileID, handle, strings.TrimSpace(event.UserID))
}

// errTelegramOwnerAlreadyPinned 表示主人字段已经不是这个 @用户名（改成了数字 ID 或换了人），不用再改。
var errTelegramOwnerAlreadyPinned = errors.New("telegram owner already pinned")

// pinTelegramOwnerID 把配成 @用户名的主人改写成数字 ID 并落盘。
//
// Telegram 用户名主人随时能改，改了以后配置里的旧用户名就对不上任何人，主人的身份就丢了，
// 甚至可能被后来抢注这个用户名的人顶替；数字 ID 不会变。只在主人本人从 Telegram 发来消息时
// 调用：这时的用户名和 ID 都是平台认证过的。发言人名录里查到的旧记录只用来临时认人，不拿来
// 改配置。主人字段已经被改成别的值时不动它。
func (r *Runtime) pinTelegramOwnerID(profileID, handle, userID string) {
	if r == nil || profileID == "" || handle == "" || !allASCIIDigits(userID) {
		return
	}
	r.mu.RLock()
	saver, _ := r.configSaver.(OwnerIDSaver)
	r.mu.RUnlock()
	if saver == nil {
		return
	}
	_, err := r.commitProfileChange(profileID, func(profile *BotConfig) error {
		if NormalizePlatformID(profile.Platform) != PlatformTelegram || TelegramOwnerUsername(profile.OwnerID) != handle {
			return errTelegramOwnerAlreadyPinned
		}
		profile.OwnerID = userID
		return nil
	}, func(BotConfig) error {
		return saver.SaveOwnerID(profileID, userID)
	})
	switch {
	case err == nil:
		log.Printf("diana telegram owner pinned: profile=%s @%s -> %s", profileID, handle, userID)
	case !errors.Is(err, errTelegramOwnerAlreadyPinned):
		log.Printf("diana telegram owner pin failed: profile=%s err=%v", profileID, err)
	}
}

// ownerDeliveryID 返回能私聊到主人的账号 ID。Telegram 主人配成 @用户名时，先用记住的
// 数字 ID，再从本机聊天记录里找主人说过的话；都没有就说清楚为什么发不出去。
func (r *Runtime) ownerDeliveryID(event MessageEvent, cfg BotConfig) (string, error) {
	owner := strings.TrimSpace(cfg.OwnerID)
	if owner == "" {
		return "", fmt.Errorf("没有配置机器人主人")
	}
	handle := TelegramOwnerUsername(owner)
	if NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform)) != PlatformTelegram || handle == "" {
		return owner, nil
	}
	if id, ok := r.telegramOwnerID(firstNonEmpty(strings.TrimSpace(event.ProfileID), cfg.ID), handle); ok {
		return id, nil
	}
	return "", fmt.Errorf("主人配置的是 Telegram 用户名 @%s，Bot API 不能按用户名私聊；请主人先给机器人发一条消息，或把主人改成数字 ID", handle)
}

// telegramOwnerMissTTL 是名录里查不到主人数字 ID 后多久再查一次。
const telegramOwnerMissTTL = time.Minute

// telegramOwnerID 找出主人配成 @用户名时对应的数字 ID：先用这次进程里记下的，再翻内存里的
// 近期聊天，最后查持久化的发言人名录，找到就记下。
//
// 只靠内存记下的 ID 不够：进程一重启就没了，主人重启后还没在 Telegram 上开口时，跨平台
// 读写、关联账号算主人这些核对都会把这台机器人当成别人的，从 QQ 让它往 Telegram 群发消息
// 就会说「不在那个群」。名录里的 @用户名取自平台认证过的发送者，和 rememberTelegramOwnerID
// 认主人用的是同一个来源。同一个用户名先后归过几个账号时，取最近说过话的那个。
func (r *Runtime) telegramOwnerID(profileID, handle string) (string, bool) {
	profileID, handle = strings.TrimSpace(profileID), TelegramOwnerUsername(handle)
	if r == nil || handle == "" {
		return "", false
	}
	if id, ok := r.telegramOwnerIDs.Load(profileID); ok {
		return id.(string), true
	}
	// 主人一开口 rememberTelegramOwnerID 就会记下，查不到的这一分钟里不必反复翻历史和查库。
	if missed, ok := r.telegramOwnerMisses.Load(profileID); ok && time.Since(missed.(time.Time)) < telegramOwnerMissTTL {
		return "", false
	}
	if id := r.telegramOwnerIDFromHistory(profileID, handle); id != "" {
		r.telegramOwnerIDs.Store(profileID, id)
		return id, true
	}
	store := r.speakerStore()
	if store == nil || profileID == "" {
		r.telegramOwnerMisses.Store(profileID, time.Now())
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	speakers, err := store.ListMessageSpeakers(ctx, MessageSpeakerQuery{SessionPrefix: profileID + ":", CrossSession: true, Name: "@" + handle})
	if err != nil {
		log.Printf("diana telegram owner lookup failed: profile=%s err=%v", profileID, err)
		return "", false
	}
	var best MessageSpeaker
	for _, speaker := range speakers {
		if TelegramOwnerUsername(speaker.Username) != handle || !allASCIIDigits(strings.TrimSpace(speaker.UserID)) {
			continue
		}
		if best.UserID == "" || speaker.LastSeen > best.LastSeen {
			best = speaker
		}
	}
	if best.UserID == "" {
		r.telegramOwnerMisses.Store(profileID, time.Now())
		return "", false
	}
	id := strings.TrimSpace(best.UserID)
	r.telegramOwnerIDs.Store(profileID, id)
	return id, true
}

func (r *Runtime) telegramOwnerIDFromHistory(profileID, handle string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, history := range r.history {
		for i := len(history) - 1; i >= 0; i-- {
			item := history[i]
			if item.Outbound || item.SenderIsBot || TelegramOwnerUsername(item.SenderUsername) != handle || !allASCIIDigits(strings.TrimSpace(item.UserID)) {
				continue
			}
			if profileID != "" && strings.TrimSpace(item.ProfileID) != "" && item.ProfileID != profileID {
				continue
			}
			return strings.TrimSpace(item.UserID)
		}
	}
	return ""
}
