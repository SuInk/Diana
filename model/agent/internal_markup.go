// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"regexp"
	"strings"
	"sync"

	"github.com/SuInk/diana/model/llm"
)

// 模型把工具参数或 send 字段写成标签（<reply_to>…</reply_to>、<queries>[…]</queries>）时，
// 标签名都来自给它看过的声明，所以名字从声明里取，不手写清单。
//
// 不能反过来「不认识就删」：2026-12 查生产记录，正文里的 <https://…>、#include <stdio.h>、
// /proc/<pid>/smaps 和虚拟机 XML 配置都是正常内容。参数名又常和占位符重名（path、id），
// 所以只认成对的，并且要单独成行或内容是 JSON，单独一个 <path> 不动。

// registeredParameterNames 记下进程里声明过的工具参数名，给拿不到本次声明的出站清理用。
var registeredParameterNames sync.Map

func rememberParameterNames(definitions []llm.ToolDefinition) {
	for _, def := range definitions {
		for name := range toolParameterProperties(def) {
			registeredParameterNames.Store(strings.ToLower(name), struct{}{})
		}
	}
}

func toolParameterProperties(def llm.ToolDefinition) map[string]any {
	props, _ := def.Parameters["properties"].(map[string]any)
	return props
}

func isRegisteredParameterName(name string) bool {
	_, ok := registeredParameterNames.Load(name)
	return ok || IsFinalizeFieldName(name)
}

var (
	internalOpenTag = regexp.MustCompile(toolCodePattern + `|<([A-Za-z_][\w-]{0,40})(\s[^<>]*)?>`)
	// <|im_end|>、<｜tool▁sep｜>：对话模板的特殊记号。
	modelSpecialToken = regexp.MustCompile(toolCodePattern + `|<[|｜]/?[\w▁-]{1,40}[|｜]>`)
	// </antml：parameter>、</… :parameter>：带命名空间的调用标签，冒号有全角和分号的写法。
	namespacedCallTag = regexp.MustCompile(toolCodePattern + `|(?i)<\s*/?\s*[^\s<>:：;/]{1,16}\s*[:：;]\s*(?:parameter|invoke|function_calls|tool_calls?)\b[^<>\n]*>`)
)

// internalEnvelopeTags 自己就是协议外壳，里面的参数标签照查。message、send、rich 的
// 拆壳在出站步骤做。
var internalEnvelopeTags = map[string]bool{
	"message": true, "send": true, "rich": true, "output": true,
	"tool_call": true, "tool_calls": true, "function_calls": true,
}

// inlineReplyTags 是聊天允许写在正文里的标签，和参数重名时也不算泄漏。
var inlineReplyTags = map[string]bool{
	"sticker": true, "react": true, "at": true, "quote": true, "reply": true, "silent": true, "wait": true,
}

// parameterBodyNames 装的是要发的正文，拆掉标签时留下内容。
var parameterBodyNames = map[string]bool{"text": true, "content": true, "messages": true, "caption": true}

type internalSpan struct{ start, end, bodyStart, bodyEnd int }

func parameterMarkupSpans(text string, isParameter func(string) bool) []internalSpan {
	var spans []internalSpan
	for pos := 0; pos < len(text); {
		m := internalOpenTag.FindStringSubmatchIndex(text[pos:])
		if m == nil {
			break
		}
		start, end := pos+m[0], pos+m[1]
		pos = end
		if m[2] < 0 || strings.HasSuffix(text[start:end], "/>") {
			continue
		}
		name := strings.ToLower(text[start+1 : start+1+m[3]-m[2]])
		if internalEnvelopeTags[name] || IsRegisteredToolName(name) && !isParameter(name) {
			continue
		}
		closeTag := "</" + name + ">"
		closing := strings.Index(asciiLower(text[end:]), closeTag)
		if closing < 0 {
			continue
		}
		bodyEnd := end + closing
		after := bodyEnd + len(closeTag)
		body := strings.TrimSpace(text[end:bodyEnd])
		known := name == "args" || name == "argument" || name == "arguments" || isParameter(name)
		if known && m[4] < 0 && !inlineReplyTags[name] &&
			(standaloneMarkup(text, start, after) || strings.HasPrefix(body, "{") || strings.HasPrefix(body, "[")) {
			span := internalSpan{start: start, end: after}
			if parameterBodyNames[name] {
				span.bodyStart, span.bodyEnd = end, bodyEnd
			}
			spans = append(spans, span)
			pos = after
			continue
		}
		// 别的成对标签（XML 配置、网页源码）整块跳过，里面的 <size> 不是我们的参数。
		if !inlineReplyTags[name] {
			pos = after
		}
	}
	return spans
}

// standaloneMarkup 判断标签块前后是不是行边界或另一个标签。夹在句子里的是在举例。
func standaloneMarkup(text string, start, end int) bool {
	before := strings.TrimRight(text[strings.LastIndexByte(text[:start], '\n')+1:start], " \t")
	after := text[end:]
	if newline := strings.IndexByte(after, '\n'); newline >= 0 {
		after = after[:newline]
	}
	after = strings.TrimLeft(after, " \t\r")
	return (before == "" || strings.HasSuffix(before, ">")) && (after == "" || strings.HasPrefix(after, "<"))
}

// asciiLower 只转 ASCII 字母，字节位置不变。
func asciiLower(text string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, text)
}

func hasTagMatch(pattern *regexp.Regexp, text string) bool {
	for _, token := range pattern.FindAllString(text, -1) {
		if strings.HasPrefix(token, "<") {
			return true
		}
	}
	return false
}

// containsInternalMarkup 判断正文里有没有写成标签的参数、send 字段或模型特殊记号，
// 参数名只认本次请求声明过的。
func containsInternalMarkup(text string, tools []llm.ToolDefinition, fields []FinalizeField) bool {
	if !strings.Contains(text, "<") {
		return false
	}
	names := map[string]bool{}
	for _, def := range tools {
		for name := range toolParameterProperties(def) {
			names[strings.ToLower(name)] = true
		}
	}
	for _, field := range fields {
		names[strings.ToLower(field.Name)] = true
	}
	return hasTagMatch(modelSpecialToken, text) || hasTagMatch(namespacedCallTag, text) ||
		len(parameterMarkupSpans(text, func(name string) bool { return names[name] })) > 0
}

// StripInternalMarkup 是重写一次后仍然带标签时的兜底：参数标签连内容删，装正文的只拆
// 标签，特殊记号直接去掉。要在分条之前调用，分条后开闭标签会落进不同的气泡。
func StripInternalMarkup(text string) string {
	if !strings.Contains(text, "<") {
		return text
	}
	original := text
	if spans := parameterMarkupSpans(text, isRegisteredParameterName); len(spans) > 0 {
		var out strings.Builder
		last := 0
		for _, span := range spans {
			out.WriteString(text[last:span.start])
			out.WriteString(text[span.bodyStart:span.bodyEnd])
			last = span.end
		}
		out.WriteString(text[last:])
		text = out.String()
	}
	for _, pattern := range []*regexp.Regexp{modelSpecialToken, namespacedCallTag} {
		text = pattern.ReplaceAllStringFunc(text, func(token string) string {
			if strings.HasPrefix(token, "<") {
				return ""
			}
			return token
		})
	}
	if text == original {
		return original
	}
	return strings.TrimSpace(text)
}
