// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
	"unicode/utf16"
)

// 提及用平台中立的标记，不让模型直接写 OneBot 的 CQ 码。
//
// 标记照 chatluna-character 写成 <at>用户ID</at>：模型在聊天记录里读到的、回复里写
// 的、入库的和出站前的中间格式都是这一套（聊天记录里带昵称，写成
// <at name='昵称'>ID</at>，见 chatAtTag），出站时按平台翻译：
//
//   - OneBot：换成 CQ at 码，后续照原路进 at 段。
//   - Telegram：换成「@昵称」文本，同时给 sendMessage 传一条 text_mention entity
//     指向这个用户 id。这是 Telegram 给「没有 username 的人」准备的提及方式，
//     显示成可点击的名字，对方有通知——等于把提及虚拟出来，不依赖 username。
//
// 标记里放 id 而不是昵称：昵称会改、会重名，而 id 是 replyMentionCandidates 里
// 给模型的那份候选名单的键。显示用的昵称在出站时按 id 查（见 MentionNames）。
const (
	mentionMarkerPrefix = `<at>`
	mentionMarkerSuffix = `</at>`
)

// mentionMarkerPattern 里的 id 允许字母数字下划线和负号：脱敏开启时模型
// 复制回来的是 im_user_xxx 这种别名，还原成真实 id 之前也要能匹配上。带昵称的
// <at name='…'>ID</at> 由 normalizeAtTags 先收成这个形态。
var mentionMarkerPattern = regexp.MustCompile(`<at>([A-Za-z0-9_-]{1,64})</at>`)

// dianaMentionSpan 是一次提及在渲染结果里的位置，偏移量按 UTF-16 码元计
// ——Telegram 的 entity 就是这么算的，一个 emoji 占两个。
type dianaMentionSpan struct {
	UserID  string
	Display string
	Offset  int
	Length  int
}

// mentionMarkerFor 生成一个提及标记。提示词和工具返回值都用它，避免各处手写。
func mentionMarkerFor(userID string) string {
	return mentionMarkerPrefix + strings.TrimSpace(userID) + mentionMarkerSuffix
}

// mentionedIDsInText 列出正文里被提及的 id，顺序与出现顺序一致，不去重之外的加工。
func mentionedIDsInText(text string) []string {
	matches := mentionMarkerPattern.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	ids := make([]string, 0, len(matches))
	for _, match := range matches {
		id := match[1]
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	return ids
}

// dianaMentionsToCQ 把标记翻成 OneBot 的 CQ at 码。
func dianaMentionsToCQ(text string) string {
	text = upgradeLegacyChatMarkers(text)
	if !strings.Contains(text, mentionMarkerPrefix) {
		return text
	}
	// 代码里的 <at> 是在展示写法，照字面留着。
	return mentionMarkerOutsideCodePattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		return "[CQ:at,qq=" + mentionMarkerOutsideCodePattern.FindStringSubmatch(token)[1] + "]"
	})
}

var mentionMarkerOutsideCodePattern = regexp.MustCompile(mentionCodeSpanAlternation + `<at>([A-Za-z0-9_-]{1,64})</at>`)

// renderDianaMentions 把标记换成可读文本，并给出每个提及在结果里的位置。
// Telegram 侧用它同时拿到正文和 entity 需要的偏移量。
func renderDianaMentions(text string, names map[string]string) (string, []dianaMentionSpan) {
	if !strings.Contains(text, mentionMarkerPrefix) {
		return text, nil
	}
	text = dropUnnamedMentions(text, func(id string) bool { return strings.TrimSpace(names[id]) != "" })
	var builder strings.Builder
	var spans []dianaMentionSpan
	offset := 0
	last := 0
	for _, bounds := range mentionMarkerPattern.FindAllStringSubmatchIndex(text, -1) {
		plain := text[last:bounds[0]]
		builder.WriteString(plain)
		offset += utf16Length(plain)

		userID := text[bounds[2]:bounds[3]]
		display := mentionDisplayText(names[userID])
		builder.WriteString(display)
		length := utf16Length(display)
		spans = append(spans, dianaMentionSpan{UserID: userID, Display: display, Offset: offset, Length: length})
		offset += length
		last = bounds[1]
	}
	builder.WriteString(text[last:])
	return builder.String(), spans
}

// mentionDisplayText 是提及显示成的文字。名字查不到的提及在渲染前已经被
// dropUnnamedMentions 去掉，这里不再退回显示成 @10001：群友看到的是一串数字，
// 不知道在叫谁，也点不出这个人。
func mentionDisplayText(name string) string {
	return "@" + strings.TrimSpace(name)
}

// dropUnnamedMentions 去掉查不到名字的提及标记，连同它后面跟着的空格；标记在行尾时
// 去掉前面的空格。named 报告某个 id 有没有可显示的名字。
func dropUnnamedMentions(text string, named func(id string) bool) string {
	if !strings.Contains(text, mentionMarkerPrefix) {
		return text
	}
	var out strings.Builder
	last := 0
	for _, bounds := range mentionMarkerPattern.FindAllStringSubmatchIndex(text, -1) {
		if named(text[bounds[2]:bounds[3]]) {
			continue
		}
		out.WriteString(text[last:bounds[0]])
		end := bounds[1]
		for end < len(text) && text[end] == ' ' {
			end++
		}
		if end == len(text) || text[end] == '\n' {
			trimmed := strings.TrimRight(out.String(), " ")
			out.Reset()
			out.WriteString(trimmed)
		}
		last = end
	}
	out.WriteString(text[last:])
	return out.String()
}

// utf16Length 返回字符串占多少个 UTF-16 码元。Telegram 的 entity 偏移量按这个算，
// 按字节或按 rune 数都会在 emoji 和生僻字上错位。
func utf16Length(text string) int {
	if text == "" {
		return 0
	}
	return len(utf16.Encode([]rune(text)))
}

// 出站前的标记归一与清理。
//
// 标记的语法是模型手写的，写歪就没人认得出来。线上 9/20 换上 mimo-x-flash-preview
// 之后一天里写出六种形态：<diana-at:ID>、(diana-at:ID)、[ diana-at:ID ]、
// @diana-at-ID，以及光秃秃一个 @diana-at。mentionMarkerPattern 一个都不认，
// 于是它们原样当正文发进群——截图里那句「@diana-at-30007 撤啥呀」就是这么来的。
//
// 提示词已经写明唯一合法写法，但小模型记得有这个标记、不记得确切语法是常态，
// 只靠提示词堵不住。出站前因此过两道：
//
//   - normalizeDianaMentionVariants：外壳换成方括号、分隔符换成冒号，只要 id 还
//     认得出来就还原成真提及——模型本来就是想 @ 这个人，没理由因为括号打错就不 @。
//   - dropUnusableDianaMentions：id 认不出来（占位符、编出来的、只写了半个标记）
//     的整个丢掉。不降级成纯文本的「@昵称」：那个点不动也没通知，读的人以为被叫
//     了其实没有；少一个 @ 只是这句话没点名，句子本身照样完整。
//
// 两道都跳过代码块和行内代码：Diana 在群里讲自己怎么实现时会把标记写进反引号，
// 那是在展示写法，不是要提及谁。
const mentionCodeSpanAlternation = "(?s)```.*?```|~~~.*?~~~|`[^`\n]*`|"

// canonicalIDTagAlternation 匹配一个完整的标准 @ 或引用标签，接在正则开头的
// 分支里，让写歪标记的兜底规则把它当整块跳过。
const canonicalIDTagAlternation = `<at>[^<\n]{1,200}</at>|<quote id='[^'\n]{1,200}'/>|`

func isCanonicalIDTag(token string) bool {
	return strings.HasPrefix(token, mentionMarkerPrefix) || strings.HasPrefix(token, replyMarkerPrefix)
}

var (
	// 变体的核心：diana-at 后面跟一个分隔符和一个还认得出的 id。
	dianaMentionVariantCore = `[Dd]iana[-_ ]?at[ \t]*[:：=-][ \t]*([A-Za-z0-9_-]{1,64})`
	// 连同外壳一起吃掉：方括号、尖括号、圆括号、花括号、中文方括号，或者一个 @。
	// 标准标签整块先吃掉、原样放回，免得 id 里恰好带着 diana-at 字样时被拆开改写。
	dianaMentionVariantPattern = regexp.MustCompile(mentionCodeSpanAlternation + canonicalIDTagAlternation +
		`[\[<({【]?[ \t]*@?[ \t]*` + dianaMentionVariantCore + `[ \t]*[\]>)}】]?`)
	dianaMentionVariantIDPattern = regexp.MustCompile(dianaMentionVariantCore)
	// 归一之后还剩下的标记残骸：括号里裹着 diana-at 的任何东西，以及没带 id 的裸写。
	dianaMentionResiduePattern = regexp.MustCompile(mentionCodeSpanAlternation +
		`[\[<({【][^\[\]<>(){}【】\n]{0,80}?[Dd]iana[-_ ]?at[^\[\]<>(){}【】\n]{0,80}?[\]>)}】]` +
		`|@?[ \t]*[Dd]iana[-_ ]?at(?:[ \t]*[:：=-][ \t]*[A-Za-z0-9_-]{0,64})?`)
)

// normalizeDianaMentionVariants 把写歪的提及标记改回正规形态。
func normalizeDianaMentionVariants(text string) string {
	if !strings.Contains(strings.ToLower(text), "diana") {
		return text
	}
	return dianaMentionVariantPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) || isCanonicalIDTag(token) {
			return token
		}
		match := dianaMentionVariantIDPattern.FindStringSubmatch(token)
		if match == nil {
			return token
		}
		return mentionMarkerFor(match[1])
	})
}

// dropUnusableDianaMentions 丢掉 id 不可用的标记，正规且 id 可用的原样留下。
func dropUnusableDianaMentions(text string, acceptable func(id string) bool) string {
	if !strings.Contains(strings.ToLower(text), "diana") {
		return text
	}
	var builder strings.Builder
	last := 0
	for _, bounds := range dianaMentionResiduePattern.FindAllStringIndex(text, -1) {
		token := text[bounds[0]:bounds[1]]
		if isMentionCodeSpan(token) || usableMentionMarker(token, acceptable) {
			continue
		}
		builder.WriteString(text[last:bounds[0]])
		last = bounds[1]
		// 标记连着的那个空格是给提及和正文分隔用的，标记没了它就成了多余的缩进。
		if last < len(text) && text[last] == ' ' {
			last++
		}
	}
	if last == 0 {
		return text
	}
	builder.WriteString(text[last:])
	return strings.TrimSpace(builder.String())
}

// plainIDMentionPattern 匹配正文里手写的「@<账号 ID>」。前面必须是行首或空白、
// 后面不能紧跟账号字符，免得把邮箱、链接里的 @ 当成提及。
var plainIDMentionPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`(^|[\s>）)】\]])@([A-Za-z0-9_-]{5,64})([^A-Za-z0-9_-]|$)`)

// namedIDMentionPattern 匹配照抄聊天记录写法的「@昵称（账号 ID）」「@昵称 (账号 ID)」。
var namedIDMentionPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`(^|[\s>）)】\]])@([^\s@（()<>]{1,32}?) ?[（(]([A-Za-z0-9_-]{5,64})[）)]`)

// promotePlainIDMentions 把「@<成员 ID>」「@昵称（成员 ID）」纯文本改回提及标记。
//
// 模型偶尔不写 <at>ID</at>，直接写「@im_user_xxx」：它照抄的是自己历史发言里渲染
// 出来的样子（见 assistantHistoryPlainText）。隐私代理把别名还原成真实 ID 之后，
// 这串数字就当正文发进了群，对方没有提醒，读的人也认不出是谁。模型本意就是 @ 这个
// 人，所以只要 ID 是本会话里认得的成员，就当成真提及发；认不出的数字原样留着，
// 可能本来就是在说一个号码。
//
// 聊天记录里 @ 写成「@昵称（ID）」，模型也会照抄这种写法：2026-12-08 生产上回复末尾
// 写了「@Yuki（u_1qxas）」，别名还原后成了「@Yuki（真实 QQ 号）」原样发进群。
func promotePlainIDMentions(text string, known func(id string) bool) string {
	if !strings.Contains(text, "@") {
		return text
	}
	text = namedIDMentionPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		match := namedIDMentionPattern.FindStringSubmatch(token)
		if match == nil || !known(match[3]) {
			return token
		}
		return match[1] + mentionMarkerFor(match[3])
	})
	// 匹配会吃掉提及后面那个分隔字符，「@a @b」一遍只认得出 @a，所以重复到不再变化。
	for range 8 {
		next := plainIDMentionPattern.ReplaceAllStringFunc(text, func(token string) string {
			if isMentionCodeSpan(token) {
				return token
			}
			match := plainIDMentionPattern.FindStringSubmatch(token)
			if match == nil || !known(match[2]) {
				return token
			}
			return match[1] + mentionMarkerFor(match[2]) + match[3]
		})
		if next == text {
			break
		}
		text = next
	}
	return text
}

// usableMentionMarker 判断这段残骸是不是一个照常发出去就行的正规标记。
func usableMentionMarker(token string, acceptable func(id string) bool) bool {
	match := mentionMarkerPattern.FindStringSubmatch(token)
	if match == nil || match[0] != token {
		return false
	}
	return acceptable(match[1])
}

func isMentionCodeSpan(token string) bool {
	return strings.HasPrefix(token, "`") || strings.HasPrefix(token, "~")
}

// mentionIDAcceptable 判断这个 id 能不能当成 platform 上的账号发出去。
//
// OneBot 和 Telegram 的用户 ID 都是纯数字，卡死数字最省事。其余平台的 ID 形态各
// 不相同（QQ 官方机器人是 32 位十六进制的 openid），没法统一断言，
// 只排掉两种确定不是账号的：把标记名写进 id 的，和没还原成功的脱敏别名——别名能
// 对上就一定在 restoreText 那步换成真 ID 了，还留着 im_ 前缀说明这个 id 是编的。
func mentionIDAcceptable(platform, id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	if strings.Contains(strings.ToLower(id), "diana") || isIdentityAliasToken(id) {
		return false
	}
	switch NormalizePlatformID(platform) {
	case PlatformOneBotV11, PlatformOneBotV11Ext, PlatformTelegram:
		return numericChatID(id)
	}
	return true
}

func numericChatID(id string) bool {
	for index := 0; index < len(id); index++ {
		if id[index] < '0' || id[index] > '9' {
			return false
		}
	}
	return len(id) > 0
}
