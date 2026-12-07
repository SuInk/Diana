// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"sync"
)

// identityAliasRegistryLimit 是全局记住的号码上限，超出时丢最早登记的。
const identityAliasRegistryLimit = 200000

const identityAliasRegistryMinDigits = 7

// identityAliasRegistryMinOpaqueLen 限制进入全局名单的非纯数字平台 ID 最小长度。
//
// QQ 官方的 32 位十六进制 openid、飞书 ou_/oc_ 标识、UUID 这类机器生成的长串不会和
// 普通聊天正文撞词；但 Telegram 短用户名（如 alice、admin）可能就是正常单词，不能进
// 全局正文扫描名单，仍按本轮结构化登记替换。
const identityAliasRegistryMinOpaqueLen = 16

// identityAliasRegistry 记住所有换过别名的稳定平台标识（≥7 位纯数字号码、E.164 手机号、
// 以及 QQ 官方 32 位十六进制 openid 这类明确格式的长不透明标识），整个进程共用。
//
// 别名早就由全局盐确定，同一个号码在哪都一样；但代理只替换它「认得」的标识——正文里
// 的数字和单词不能见一个换一个——而 scope 每轮新建，只认得本轮消息和历史窗口里结构化
// 出现的那些。只追加续接把前几轮的请求原样带着走，旧消息或跨群行掉出窗口后，里面的
// 标识这一轮没人认得，就以真实标识发出去：上一轮同一处还是 im_user_…，前缀从那里
// 断开，后面整段缓存失效，真实标识也漏给了上游。所以见过一次就一直认。
//
// 替换时不拿名单挨个去正文里找（名单会越来越长），而是线性扫正文里的数字串与长不透明
// 词元回来查表，耗时只跟正文长度有关。纯数字仍只收 7 位以上，避免误伤 Telegram 六位
// 递增消息 ID 这类会和金额、编号冲突的短数字。
type identityAliasRegistry struct {
	mu          sync.RWMutex
	roles       map[string]string
	order       []string
	opaqueCount int
}

func isRememberableIdentityID(realID string) (ok bool, opaque bool) {
	if isLikelyMessageID(realID) && len(strings.TrimPrefix(realID, "-")) >= identityAliasRegistryMinDigits {
		return true, false
	}
	if isE164PhoneIdentifier(realID) {
		return true, true
	}
	if len(realID) < identityAliasRegistryMinOpaqueLen || !isOpaqueChatIdentifier(realID) {
		return false, false
	}
	hasAlpha, hasDigit, allHex := false, false, true
	for i := 0; i < len(realID); i++ {
		ch := realID[i]
		if !isOpaqueRegistryTokenByte(ch) {
			return false, false
		}
		isDigit := ch >= '0' && ch <= '9'
		isHexAlpha := (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
		isAlpha := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
		hasDigit = hasDigit || isDigit
		hasAlpha = hasAlpha || isAlpha
		if !isDigit && !isHexAlpha {
			allHex = false
		}
	}
	if (hasAlpha && hasDigit) || (allHex && len(realID) >= 24) {
		return true, true
	}
	return false, false
}

func isOpaqueRegistryTokenByte(ch byte) bool {
	return (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' || ch == '-'
}

func (g *identityAliasRegistry) remember(realID, role string) {
	if g == nil {
		return
	}
	ok, opaque := isRememberableIdentityID(realID)
	if !ok {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.roles == nil {
		g.roles = map[string]string{}
	}
	if _, exists := g.roles[realID]; exists {
		return
	}
	g.roles[realID] = role
	if opaque {
		g.opaqueCount++
	}
	g.order = append(g.order, realID)
	if over := len(g.order) - identityAliasRegistryLimit; over > 0 {
		for _, id := range g.order[:over] {
			delete(g.roles, id)
			if _, wasOpaque := isRememberableIdentityID(id); wasOpaque && g.opaqueCount > 0 {
				g.opaqueCount--
			}
		}
		g.order = append([]string(nil), g.order[over:]...)
	}
}

func (g *identityAliasRegistry) role(realID string) (string, bool) {
	if g == nil {
		return "", false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	role, ok := g.roles[realID]
	return role, ok
}

func (g *identityAliasRegistry) hasOpaque() bool {
	if g == nil {
		return false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.opaqueCount > 0
}

// replaceKnownNumbers 把正文里登记过的数字号码和长不透明平台 ID 换成别名，顺带登记进
// 本轮 scope，模型照抄别名调工具时才还原得回来。
func (s *identityPrivacyScope) replaceKnownNumbers(text string) string {
	if s.known == nil {
		return text
	}
	text = s.replaceKnownOpaqueIDs(text)
	var builder strings.Builder
	last := 0
	for i := 0; i < len(text); {
		if text[i] < '0' || text[i] > '9' {
			i++
			continue
		}
		start := i
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
		}
		digits := text[start:i]
		from, id := start, digits
		if start > 0 && text[start-1] == '-' {
			// 负号开头的消息 ID 和 Telegram 群号都连负号一起换，不能只换后面的数字。
			if role, ok := s.known.role("-" + digits); ok && (role == "message" || role == "group") {
				from, id = start-1, "-"+digits
			}
		}
		role, ok := s.known.role(id)
		if !ok {
			continue
		}
		var alias string
		if role == "message" {
			alias = s.registerMessageID(id)
		} else {
			alias = s.register(id, role)
		}
		if alias == id {
			continue
		}
		builder.WriteString(text[last:from])
		builder.WriteString(alias)
		last = i
	}
	if last == 0 {
		return text
	}
	builder.WriteString(text[last:])
	return builder.String()
}

// replaceKnownOpaqueIDs 线性扫描正文里的不透明平台 ID（32 位十六进制 openid、E.164
// 手机号等），与 replacePrivacyIdentifier 保持同一套 ASCII 标识符边界规则。
func (s *identityPrivacyScope) replaceKnownOpaqueIDs(text string) string {
	if s.known == nil || !s.known.hasOpaque() {
		return text
	}
	var builder strings.Builder
	last := 0
	for i := 0; i < len(text); {
		if text[i] == '+' && i+1 < len(text) && text[i+1] >= '0' && text[i+1] <= '9' {
			start := i
			i++
			for i < len(text) && text[i] >= '0' && text[i] <= '9' {
				i++
			}
			leftBoundary := start > 0 && isOpaqueRegistryTokenByte(text[start-1])
			rightBoundary := i < len(text) && isOpaqueRegistryTokenByte(text[i])
			if !leftBoundary && !rightBoundary {
				id := text[start:i]
				if role, ok := s.known.role(id); ok {
					alias := s.register(id, role)
					if alias != id {
						builder.WriteString(text[last:start])
						builder.WriteString(alias)
						last = i
					}
				}
			}
			continue
		}
		if !isOpaqueRegistryTokenByte(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && isOpaqueRegistryTokenByte(text[i]) {
			i++
		}
		if i-start < identityAliasRegistryMinOpaqueLen {
			continue
		}
		id := text[start:i]
		role, ok := s.known.role(id)
		if !ok {
			continue
		}
		var alias string
		if role == "message" {
			alias = s.registerMessageID(id)
		} else {
			alias = s.register(id, role)
		}
		if alias == id {
			continue
		}
		builder.WriteString(text[last:start])
		builder.WriteString(alias)
		last = i
	}
	if last == 0 {
		return text
	}
	builder.WriteString(text[last:])
	return builder.String()
}
