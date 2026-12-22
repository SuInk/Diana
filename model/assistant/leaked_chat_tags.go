package assistant

import (
	"regexp"
	"strings"

	"github.com/SuInk/diana/model/agent"
)

// 出站兜底：模型在提示词里见过的 Diana 自己的标签，前面的解析不管漏掉哪种写法，
// 都不能原样发进聊天。2026-12-17 线上模型写了 <at>昵称～</at>，只认 ID 的 @ 解析没
// 认出来，整个标签发进了群。这里按标签名拦，不按某一种写法拦：
//
//   - 能用的标准标记照旧放行（<at>ID</at>、<quote id='ID'/>、分条换行标签），后面的
//     发送步骤要消费它们；
//   - 包着正文的标签（@、引用、分条容器）只拆标签、留下文字，免得句子少一截；
//   - 思考、状态、上下文块和工具调用格式连内容整块删掉，那是模型内部的东西；
//   - 代码块里的不动，群友贴的普通 HTML（<div>、<br>、<b>）也不动。
//
// 认不出来的 @ 留下文字，但只剩一个账号就一并去掉：光秃秃的号码发出去没有意义。

// leakedChatWrapperTags 是包着正文的标签：拆掉标签，保留里面的文字。
var leakedChatWrapperTags = map[string]bool{
	"at": true, "quote": true, "message": true, "send": true, "reply": true,
	"qqbot-at-user": true, "reported_speech": true,
}

// leakedChatBlockTags 是提示词里的上下文块、模型的思考和状态、工具调用格式：连内容一起删。
var leakedChatBlockTags = map[string]bool{
	"think": true, "thinking": true, "status": true, "silent": true, "wait": true,
	"quoted_message": true, "message_id": true, "message_time": true,
	"persona": true, "chat_style": true, "rules": true, "platform": true, "privacy_proxy": true, "id_proxy": true,
	"skills": true, "entity_index": true, "notebook_hits": true, "owner": true,
	"speaker_identity": true, "tool_status": true, "system-reminder": true, "system_note": true,
	"same_turn_supplement": true, "session_state": true, "research_guidance": true,
	"poke_notice": true, "plugin_facts": true, "memory_cues": true, "interjections": true,
	"file_content": true, "earlier_summary": true, "earlier_messages": true, "recalled_context": true,
	"long_term_memory": true, "self_facts": true, "sender_earlier_images": true,
	"recent_context_images": true, "image_descriptions": true, "resolved_reference": true,
	"claim_sources": true, "burst_carry": true, "history_and_identity": true,
	"delivery_and_format": true, "speaker_tools": true, "tools_catalog": true,
	"unfinished_page": true, "chat_in": true, "verification": true,
	"tool_call": true, "tool_calls": true, "function_calls": true, "invoke": true, "parameter": true,
}

// leakedToolCallTag 认写成标签的工具调用：标签名是注册过的工具就连内容删掉。2026-12-19
// 线上模型发出 <image>operation=edit prompt="…"</image>，没真正调用，整段进了群。react、
// sticker 是聊天允许的内联表达，由前面的表达清理消费；send 在上面按包装拆。
func leakedToolCallTag(name string) bool {
	return name != "react" && name != "sticker" && agent.IsRegisteredToolName(name)
}

// leakedFinalizeFieldTag 认写成标签的 send 附加字段（<rich>…</rich>）：拆标签留正文。
// react、sticker 同样是聊天允许的内联表达，留给前面的表达清理消费。
func leakedFinalizeFieldTag(name string) bool {
	return name != "react" && name != "sticker" && agent.IsFinalizeFieldName(name)
}

var leakedChatTagPattern = regexp.MustCompile(mentionCodeSpanAlternation +
	`<[ \t]*(/?)[ \t]*([A-Za-z][A-Za-z0-9_-]{0,40})\b[^<>\n]*?(/?)[ \t]*>`)

var leakedChatAccountOnly = regexp.MustCompile(`^[ \t]*@?[A-Za-z0-9_-]{1,64}[ \t]*$`)

// stripLeakedChatTags 删掉没被前面步骤消费掉的 Diana 标签，见文件开头的说明。
func stripLeakedChatTags(text string, acceptable func(string) bool) string {
	if !strings.Contains(text, "<") {
		return text
	}
	var builder strings.Builder
	pos, changed := 0, false
	// 删掉标签后两边的空格会挨在一起，只在接缝处吞掉一个，不动正文别处的空白。
	skipSeam := func() {
		if pos < len(text) && text[pos] == ' ' && strings.HasSuffix(builder.String(), " ") {
			pos++
		}
	}
	for pos < len(text) {
		if changed {
			skipSeam()
		}
		bounds := leakedChatTagPattern.FindStringSubmatchIndex(text[pos:])
		if bounds == nil {
			break
		}
		start, end := pos+bounds[0], pos+bounds[1]
		token := text[start:end]
		if isMentionCodeSpan(token) || isConsumableDianaTag(token) {
			builder.WriteString(text[pos:end])
			pos = end
			continue
		}
		closing := bounds[2] != bounds[3]
		selfClosing := bounds[6] != bounds[7]
		name := strings.ToLower(text[pos+bounds[4] : pos+bounds[5]])
		switch {
		case !closing && name == "at" && !selfClosing:
			// 标准 @ 标记要整段认：<at>ID</at>。
			if marker := mentionMarkerPattern.FindStringSubmatchIndex(text[start:]); marker != nil && marker[0] == 0 && acceptable(text[start+marker[2]:start+marker[3]]) {
				builder.WriteString(text[pos : start+marker[1]])
				pos = start + marker[1]
				continue
			}
			builder.WriteString(text[pos:start])
			inner, after := leakedTagInner(text, end, name)
			if after >= 0 {
				if !leakedChatAccountOnly.MatchString(inner) {
					builder.WriteString(strings.TrimSpace(inner))
				}
				pos, changed = after, true
				continue
			}
			pos, changed = end, true
		case !closing && name == "quote" && strings.HasPrefix(token, replyMarkerPrefix) && strings.HasSuffix(token, replyMarkerSuffix):
			builder.WriteString(text[pos:end])
			pos = end
		case leakedChatWrapperTags[name] || leakedFinalizeFieldTag(name):
			builder.WriteString(text[pos:start])
			pos, changed = end, true
		case leakedChatBlockTags[name] || leakedToolCallTag(name):
			builder.WriteString(text[pos:start])
			pos, changed = end, true
			if !closing && !selfClosing {
				if _, after := leakedTagInner(text, end, name); after >= 0 {
					pos = after
				}
			}
		case !htmlElementNames[name] && !(start > 0 && isIdentifierByte(text[start-1])):
			// 认不出的标签一律不外发：模型自造的 <rich>、<answer>、<foo_bar> 说不准哪天冒出来，
			// 按清单补永远慢一步。拆标签、留正文。标准 HTML 元素是封闭集合，群友讲写法时会用到；
			// 紧贴在标识符后面的是泛型（List<String>），都放过。
			builder.WriteString(text[pos:start])
			pos, changed = end, true
		default:
			builder.WriteString(text[pos:end])
			pos = end
		}
	}
	if !changed {
		return text
	}
	builder.WriteString(text[pos:])
	return strings.TrimSpace(builder.String())
}

// leakedTagInner 找 open 之后对应的闭合标签，返回中间的文字和闭合标签之后的位置；
// 没有闭合标签时 after 为 -1。
func leakedTagInner(text string, from int, name string) (inner string, after int) {
	lower := strings.ToLower(text[from:])
	idx := strings.Index(lower, "</"+name)
	if idx < 0 {
		return "", -1
	}
	closeEnd := strings.IndexByte(text[from+idx:], '>')
	if closeEnd < 0 {
		return "", -1
	}
	return text[from : from+idx], from + idx + closeEnd + 1
}

func isIdentifierByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// htmlElementNames 是 HTML 规范里的元素名（含常见已废弃的），聊天里讲写法时会原样出现。
var htmlElementNames = func() map[string]bool {
	names := map[string]bool{}
	for _, name := range strings.Fields(`a abbr address area article aside audio b base bdi bdo blockquote body br button
		canvas caption center cite code col colgroup data datalist dd del details dfn dialog div dl dt em embed
		fieldset figcaption figure font footer form h1 h2 h3 h4 h5 h6 head header hgroup hr html i iframe img input
		ins kbd label legend li link main map mark marquee menu meta meter nav noscript object ol optgroup option
		output p param picture pre progress q rp rt ruby s samp script search section select slot small source span
		strike strong style sub summary sup svg table tbody td template textarea tfoot th thead time title tr track
		tt u ul var video wbr math tg-spoiler tg-emoji`) {
		names[name] = true
	}
	return names
}()
