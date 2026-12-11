// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"regexp"
	"sort"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// 有的模型（Qwen3-Coder、GLM、Kimi、MiniMax 一系）训练时的工具调用格式是一段 XML，
// 供应商或中转网关没把它解析成 tool_calls 时，这段 XML 就原样留在正文里：
//
//	<tool_call>
//	<function=tools_execute>
//	<parameter=name>search</parameter>
//	<parameter=input>{"action":"web","queries":["…"]}</parameter>
//	</function>
//	</tool_call>
//
// 线上 2026-12-08：k3 经 openai_responses 网关返回时 tool_calls 已经解析好了，
// 正文里却还留着上面这整段；PlainTextSendToolCallText 把「调工具同一步写的正文」当中途
// 消息先发，于是这段 XML 被按行拆成五条发进了群。
//
// 这里认三种写法：上面的 <function=名字>/<parameter=键>，<invoke name="名字">/
// <parameter name="键">（MiniMax、Anthropic 风格），以及 <tool_call>{"name":…,"arguments":…}</tool_call>
// （Hermes 风格）。外层的 <tool_call>、<function_calls>、<minimax:tool_call> 只在认出调用时
// 一起剥掉。结尾标签可有可无：流被截断时也不能把半截协议当正文。
//
// 另外认一种不是 XML 的：整行写成函数调用 名字({json})。线上 2026-12-11：
// k3 在纯文本直出模式下写了「懂了…\ntools_execute({"name": "image", "input": {…}})」，
// 没有原生调用，整段被当回复按行发进了群，图也没画。这类形状是模型照着历史里
// 早先漏出去的调用文本学的，漏一次就多一种花样；这里只补这一种，不追着每种变体加。
// 要求整行只有这一个调用、括号里是一个能解出来的 JSON 对象，正文里随口写的
// world.execute(me) 之类不会被误认。
var (
	xmlFunctionCallPattern  = regexp.MustCompile(`(?s)<function=([A-Za-z_][A-Za-z0-9_.\-]{0,63})>(.*?)(?:</function>|\z)`)
	xmlFunctionParamPattern = regexp.MustCompile(`(?s)<parameter=([A-Za-z_][A-Za-z0-9_\-]{0,63})>(.*?)(?:</parameter>|\z)`)
	xmlInvokeCallPattern    = regexp.MustCompile(`(?s)<invoke\s+name\s*=\s*["']([A-Za-z_][A-Za-z0-9_.\-]{0,63})["']\s*>(.*?)(?:</invoke>|\z)`)
	xmlInvokeParamPattern   = regexp.MustCompile(`(?s)<parameter\s+name\s*=\s*["']([A-Za-z_][A-Za-z0-9_\-]{0,63})["']\s*>(.*?)(?:</parameter>|\z)`)
	xmlHermesCallPattern    = regexp.MustCompile(`(?s)<tool_call>\s*(\{.*?\})\s*(?:</tool_call>|\z)`)
	xmlToolCallWrapperTag   = regexp.MustCompile(`(?i)<\s*/?\s*(?:tool_calls?|function_calls|minimax:tool_call)\s*>`)
	xmlToolCallBlankLines   = regexp.MustCompile(`\n[ \t]*\n(?:[ \t]*\n)+`)
	callSyntaxHeadPattern   = regexp.MustCompile(`(?m)^[ \t]*([A-Za-z_][A-Za-z0-9_.\-]{0,63})\(\s*\{`)
	callSyntaxTailPattern   = regexp.MustCompile(`^\s*\)[ \t;]*(?:\n|\z)`)
)

// callSyntaxToolCalls 认整行的 名字({json}) 调用，返回每个调用在 text 里的起止。
func callSyntaxToolCalls(text string) (calls []llm.ToolCall, bounds [][2]int) {
	for _, head := range callSyntaxHeadPattern.FindAllStringSubmatchIndex(text, -1) {
		objectStart := head[1] - 1
		decoder := decoderFromString(text[objectStart:])
		var arguments map[string]any
		if err := decoder.Decode(&arguments); err != nil {
			continue
		}
		objectEnd := objectStart + int(decoder.InputOffset())
		tail := callSyntaxTailPattern.FindStringIndex(text[objectEnd:])
		if tail == nil {
			continue
		}
		calls = append(calls, llm.ToolCall{Name: text[head[2]:head[3]], Arguments: arguments})
		bounds = append(bounds, [2]int{head[0], objectEnd + tail[1]})
	}
	return calls, bounds
}

// extractXMLToolCalls 从正文里认出 XML 写法的工具调用。found 为真时 calls 至少有一个，
// rest 是剥掉调用和外层标签后剩下的正文（可能为空）。
func extractXMLToolCalls(text string) (calls []llm.ToolCall, rest string, found bool) {
	if !strings.ContainsAny(text, "<(") {
		return nil, text, false
	}
	type span struct {
		start, end int
		call       llm.ToolCall
	}
	var spans []span
	syntaxCalls, syntaxBounds := callSyntaxToolCalls(text)
	for index, call := range syntaxCalls {
		spans = append(spans, span{syntaxBounds[index][0], syntaxBounds[index][1], call})
	}
	for _, match := range xmlFunctionCallPattern.FindAllStringSubmatchIndex(text, -1) {
		spans = append(spans, span{match[0], match[1], llm.ToolCall{
			Name:      text[match[2]:match[3]],
			Arguments: xmlParameters(xmlFunctionParamPattern, text[match[4]:match[5]]),
		}})
	}
	for _, match := range xmlInvokeCallPattern.FindAllStringSubmatchIndex(text, -1) {
		spans = append(spans, span{match[0], match[1], llm.ToolCall{
			Name:      text[match[2]:match[3]],
			Arguments: xmlParameters(xmlInvokeParamPattern, text[match[4]:match[5]]),
		}})
	}
	for _, match := range xmlHermesCallPattern.FindAllStringSubmatchIndex(text, -1) {
		var payload struct {
			Name       string `json:"name"`
			Arguments  any    `json:"arguments"`
			Parameters any    `json:"parameters"`
		}
		if err := decoderFromString(text[match[2]:match[3]]).Decode(&payload); err != nil || strings.TrimSpace(payload.Name) == "" {
			continue
		}
		arguments := argumentsToMap(payload.Arguments)
		if arguments == nil {
			arguments = argumentsToMap(payload.Parameters)
		}
		spans = append(spans, span{match[0], match[1], llm.ToolCall{Name: strings.TrimSpace(payload.Name), Arguments: arguments}})
	}
	if len(spans) == 0 {
		return nil, text, false
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out strings.Builder
	last := 0
	for _, s := range spans {
		if s.start < last {
			continue
		}
		out.WriteString(text[last:s.start])
		last = s.end
		calls = append(calls, s.call)
	}
	out.WriteString(text[last:])
	rest = xmlToolCallWrapperTag.ReplaceAllString(out.String(), "")
	rest = strings.TrimSpace(xmlToolCallBlankLines.ReplaceAllString(rest, "\n\n"))
	return calls, rest, true
}

// xmlParameters 把 <parameter> 列表转成参数表。值是 JSON 对象或数组时按 JSON 解，
// 其余按字符串原样保留（只去掉首尾空白，Qwen 习惯在值前后换行）。
func xmlParameters(pattern *regexp.Regexp, body string) map[string]any {
	arguments := map[string]any{}
	for _, param := range pattern.FindAllStringSubmatch(body, -1) {
		value := strings.TrimSpace(param[2])
		if strings.HasPrefix(value, "{") || strings.HasPrefix(value, "[") {
			var decoded any
			if err := decoderFromString(value).Decode(&decoded); err == nil {
				arguments[param[1]] = decoded
				continue
			}
		}
		arguments[param[1]] = value
	}
	return arguments
}

// stripDuplicateXMLToolCalls 处理网关已经把 XML 解析成 tool_calls、却把原文留在正文里的
// 响应：调用以 tool_calls 为准，正文只留调用之外的话。不剥的话这段 XML 会被当成「调工具
// 同一步写的正文」先发出去，也会原样进下一轮的历史。
func stripDuplicateXMLToolCalls(resp *llm.GenerateResponse) {
	if resp == nil || len(resp.ToolCalls) == 0 {
		return
	}
	if _, rest, found := extractXMLToolCalls(resp.Text); found {
		resp.Text = rest
	}
}

func isFinalizeCallName(name string) bool {
	return name == finalizeToolName || name == legacyFinalizeToolName
}

// xmlToolCallAction 把正文里的 XML 调用转成内部动作：有真正的工具就执行第一个
// （和非原生 JSON 协议一样每步一个），只有 send 时按收尾解码。
func xmlToolCallAction(text string) (llmAction, bool) {
	calls, rest, found := extractXMLToolCalls(text)
	if !found {
		return llmAction{}, false
	}
	var sends []llm.ToolCall
	for _, call := range calls {
		if isFinalizeCallName(call.Name) {
			call.Name = finalizeToolName
			sends = append(sends, call)
			continue
		}
		return llmAction{Action: "tool", Tool: call.Name, Input: call.Arguments}, true
	}
	return finalizeAction(sends, rest), true
}

// SalvageXMLToolCalls 在正文已经不可能再执行工具的地方（收尾、出站）用：剥掉 XML
// 写法的工具调用，剩下的正文照发；只剩调用时，send 里的正文救回来，别的工具调用
// 什么都不留。found 为假时原文没有这种调用。
func SalvageXMLToolCalls(text string) (body string, found bool) {
	calls, rest, found := extractXMLToolCalls(text)
	if !found || rest != "" {
		return rest, found
	}
	var sends []llm.ToolCall
	for _, call := range calls {
		if isFinalizeCallName(call.Name) {
			sends = append(sends, call)
		}
	}
	if len(sends) == 0 {
		return "", true
	}
	return finalizeAction(sends, "").Content, true
}
