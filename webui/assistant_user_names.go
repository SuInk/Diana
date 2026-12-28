// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/assistant"
	"github.com/gin-gonic/gin"
)

// 账号昵称查询：控制台里凡是「填一个 QQ 号 / 用户 ID」的输入框都靠它把一串数字
// 变回看得懂的名字。纯读接口，不写任何东西。
//
// 两个来源，先本地后远端：
//   - 本地人员画像，机器人见过这个人就有名字，零成本；
//   - OneBot get_stranger_info，没见过的人也认得，但要打一次网络请求。
//
// 查不到就返回空，前端什么都不显示——输入框里那串号码本来就还是有效的，
// 没必要为了「查不到」再占一行去解释。

const (
	// userNameLookupLimit 是单次请求最多查几个号。放开等于让一次粘贴把一长串号码
	// 全丢给 OneBot。
	userNameLookupLimit = 20
	// userNameLookupCallTimeout 是单次 OneBot 调用的上限，
	// userNameLookupBudget 是整个请求的上限——不封顶的话 20 个号能串成 50 秒。
	userNameLookupCallTimeout = 2500 * time.Millisecond
	userNameLookupBudget      = 4 * time.Second
	userNameCacheTTL          = 5 * time.Minute
	userNameCacheMaxSize      = 512
)

// qqOfficialOpenIDPattern 匹配 QQ 官方机器人给的用户 openid：32 位十六进制。
// 官方机器人拿不到 QQ 号，主人账号只能填它。
var qqOfficialOpenIDPattern = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)

type userNameCacheEntry struct {
	name       string
	externalID string
	fetchedAt  time.Time
}

type assistantUserNamesResponse struct {
	// Names 只放查到的，查不到的号直接不出现在 map 里。
	Names map[string]string `json:"names"`
	// ExternalIDs 放查到的外部平台用户标识（可选扩展字段），无值时不返回。
	ExternalIDs map[string]string `json:"external_ids,omitempty"`
}

// lookupAssistantUserNames 批量把用户 ID 换成昵称与可选的外部展示标识。
func (h *BotHandler) lookupAssistantUserNames(c *gin.Context) {
	ids := parseUserNameLookupIDs(c.Query("ids"))
	names := make(map[string]string, len(ids))
	externalIDs := make(map[string]string)
	if len(ids) == 0 {
		c.JSON(http.StatusOK, assistantUserNamesResponse{Names: names})
		return
	}
	profileID, ok := h.requireBotProfileScope(c)
	if !ok {
		return
	}
	pending := make([]string, 0, len(ids))
	for _, id := range ids {
		if entry, ok := h.cachedUserName(profileID, id); ok {
			if entry.name != "" {
				names[id] = entry.name
			}
			if entry.externalID != "" {
				externalIDs[id] = entry.externalID
			}
			continue
		}
		pending = append(pending, id)
	}

	lookupCtx, cancel := context.WithTimeout(c.Request.Context(), userNameLookupBudget)
	defer cancel()
	for _, id := range pending {
		if lookupCtx.Err() != nil {
			break
		}
		name, externalID := h.resolveUserIdentityHint(lookupCtx, profileID, id)
		// 预算耗尽导致的空结果不能进缓存，否则一次超时能让这个号五分钟查不出名字。
		if lookupCtx.Err() == nil {
			h.storeUserName(profileID, id, name, externalID)
		}
		if name != "" {
			names[id] = name
		}
		if externalID != "" {
			externalIDs[id] = externalID
		}
	}
	resp := assistantUserNamesResponse{Names: names}
	if len(externalIDs) > 0 {
		resp.ExternalIDs = externalIDs
	}
	c.JSON(http.StatusOK, resp)
}

// resolveUserIdentityHint 先查本地画像，再问 OneBot。
func (h *BotHandler) resolveUserIdentityHint(ctx context.Context, profileID string, userID string) (string, string) {
	var name, externalID string
	if h.sqlite != nil {
		profile, found, err := h.sqlite.GetUserMemory(ctx, profileID, userID)
		if err == nil && found {
			// 画像里没抓到昵称时 DisplayName 会退化成用户 ID 本身，
			// 那不是昵称，原样返回等于在号码旁边再写一遍号码。
			if candidate := strings.TrimSpace(profile.DisplayName); candidate != "" && candidate != userID {
				name = candidate
			}
			if candidate := strings.TrimSpace(profile.ExternalUserID); candidate != "" && candidate != userID {
				externalID = candidate
			}
		}
	}
	if name == "" {
		remoteName, remoteExternalID := h.strangerIdentityHint(ctx, profileID, userID)
		if name == "" {
			name = remoteName
		}
		if externalID == "" {
			externalID = remoteExternalID
		}
	}
	return name, externalID
}

// strangerIdentityHint 问 OneBot 要陌生人昵称与可选的外部用户标识。
func (h *BotHandler) strangerIdentityHint(ctx context.Context, profileID string, userID string) (string, string) {
	// 只有 OneBot 有 get_stranger_info。Telegram 的 Bot API 没有「查任意用户」这种
	// 接口，机器人只认得跟自己说过话的人，所以那边只能靠本地画像。
	if h == nil || h.runtime == nil || !h.isOneBotProfile(profileID) {
		return "", ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, userNameLookupCallTimeout)
	defer cancel()
	data, err := h.runtime.CallOneBotAPI(callCtx, "get_stranger_info", map[string]any{
		"user_id":  oneBotIDParam(userID),
		"no_cache": false,
	})
	if err != nil {
		return "", ""
	}
	name := strings.TrimSpace(firstNonEmptyWebUI(stringFromAnyWebUI(data["nickname"]), stringFromAnyWebUI(data["nick"])))
	if name == userID {
		name = ""
	}
	return name, assistant.ExternalUserIDFromData(data, userID)
}

// parseUserNameLookupIDs 解析 ids=1,2,3，顺带去重和限流。
func parseUserNameLookupIDs(raw string) []string {
	seen := make(map[string]struct{}, userNameLookupLimit)
	ids := make([]string, 0, userNameLookupLimit)
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' }) {
		id := strings.TrimSpace(part)
		// 只认纯数字和 QQ 官方的 openid：这些输入框填的是 QQ 号、Telegram 数字 ID，
		// 或官方机器人拿到的 openid。放开别的字符等于把任意字符串转手发给 OneBot；
		// openid 不是数字，strangerNickname 也不会拿它去问 OneBot，只查本地画像。
		if _, err := strconv.ParseInt(id, 10, 64); err != nil && !qqOfficialOpenIDPattern.MatchString(id) {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
		if len(ids) >= userNameLookupLimit {
			break
		}
	}
	return ids
}

func userNameCacheKey(profileID string, userID string) string {
	return profileID + "\x00" + userID
}

func (h *BotHandler) cachedUserName(profileID string, userID string) (userNameCacheEntry, bool) {
	h.userNameMu.Lock()
	defer h.userNameMu.Unlock()
	entry, ok := h.userNameCache[userNameCacheKey(profileID, userID)]
	if !ok || time.Since(entry.fetchedAt) >= userNameCacheTTL {
		return userNameCacheEntry{}, false
	}
	return entry, true
}

// storeUserName 记下结果，查不到也记——不然每敲一次键盘都要再问一次 OneBot。
func (h *BotHandler) storeUserName(profileID string, userID string, name string, externalID string) {
	h.userNameMu.Lock()
	defer h.userNameMu.Unlock()
	if h.userNameCache == nil {
		h.userNameCache = make(map[string]userNameCacheEntry, userNameCacheMaxSize)
	}
	// 边打字边查会把没写完的号码也攒进来，满了就整份丢掉重来：
	// 丢了最多多打一次请求，不值得为它上一套 LRU。
	if len(h.userNameCache) >= userNameCacheMaxSize {
		h.userNameCache = make(map[string]userNameCacheEntry, userNameCacheMaxSize)
	}
	h.userNameCache[userNameCacheKey(profileID, userID)] = userNameCacheEntry{name: name, externalID: externalID, fetchedAt: time.Now()}
}
