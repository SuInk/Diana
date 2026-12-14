// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/SuInk/diana/internal/secretmask"
	"github.com/SuInk/diana/model/llm"
)

// 原生调用是本步唯一的执行依据。只移除旁白中的调用副本，不从副本提取动作或 send 内容。
func plainTextToolProgress(raw string, calls []llm.ToolCall) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	var defs []llm.ToolDefinition
	for _, call := range calls {
		if isFinalizeCallName(call.Name) {
			return ""
		}
		defs = append(defs, llm.ToolDefinition{Name: call.Name, Parameters: map[string]any{"properties": call.Arguments}})
	}
	text := stripProgressCalls(raw, defs)
	text, silent, _ := parsePlainTextReplyOutput(text)
	if silent || text == "" {
		return ""
	}
	// 裸调用没有闭合标签，只处理它所在的行。
	lines := strings.Split(stripProgressTags(text), "\n")
	keep := lines[:0]
	for _, line := range lines {
		cleaned := stripBareCall(line, calls)
		if cleaned != "" || line == "" {
			keep = append(keep, cleaned)
		}
	}
	return strings.TrimSpace(secretmask.Text(strings.Join(keep, "\n")))
}

// 自动进度只保留标签外的文字。成对标签内可能是参数或贴纸关键词，整块移除。
// 用现有的标签扫描规则处理属性值里的 >，分条标记保留为换行。
func stripProgressTags(text string) string {
	if !strings.ContainsAny(text, "<>") {
		return text
	}
	var out bytes.Buffer
	type tag struct {
		name   string
		offset int
	}
	var stack []tag
	for {
		before, _, found := strings.Cut(text, "<")
		out.WriteString(strings.ReplaceAll(before, ">", ""))
		if !found {
			break
		}
		text = text[len(before):]
		raw := progressTag.FindString(text)
		if raw == "" {
			break
		}
		text = text[len(raw):]
		switch raw {
		case "<diana-message/>", "<diana-br/>":
			out.WriteByte('\n')
			continue
		}
		body := strings.TrimSpace(raw[1 : len(raw)-1])
		if body == "" || strings.HasSuffix(body, "/") {
			continue
		}
		if name, close := strings.CutPrefix(body, "/"); close {
			if n := len(stack); n > 0 && strings.EqualFold(stack[n-1].name, name) {
				out.Truncate(stack[n-1].offset)
				stack = stack[:n-1]
			}
		} else {
			stack = append(stack, tag{strings.Fields(body)[0], out.Len()})
		}
	}
	return out.String()
}

var progressOperation = regexp.MustCompile(`(?i)^<(?:sticker|react)(?:\s+[^<>]*\b(?:operation|action)\s*=|>\s*<(?:operation|action)>)`)
var progressEnvelope = regexp.MustCompile("^" + toolTagPattern)
var progressToken = regexp.MustCompile(`<(/?)([A-Za-z_][\w.:-]*)|([A-Za-z_][\w.-]*)\s*\(\s*\{|[\[{]`)

// 单引号和双引号内的 > 不是标签的结束位置。
var progressTag = regexp.MustCompile(`^<(?:[^"'>]|"[^"]*"|'[^']*')*>`)

func stripProgressCalls(text string, defs []llm.ToolDefinition) string {
	names := map[string]bool{ToolsExecuteToolName: true}
	for _, def := range defs {
		names[strings.ToLower(def.Name)] = true
	}
	var out strings.Builder
	last := 0
	for _, m := range progressToken.FindAllStringSubmatchIndex(text, -1) {
		start := m[0]
		if start < last {
			continue
		}
		rest := text[start:]
		end := len(text) // 调用被截断时，只保留调用之前的正文。
		if m[4] >= 0 {
			name := strings.ToLower(text[m[4]:m[5]])
			// sticker 和 react 也是聊天标记，只有携带工具操作参数时才剥离。
			if (name == "sticker" || name == "react") && !progressOperation.MatchString(rest) {
				continue
			}
			reserved := progressEnvelope.MatchString(rest) || names[name] || names[strings.TrimSuffix(name, "-operations")]
			if !reserved && name != "think" {
				continue
			}
			open := progressTag.FindString(rest)
			if open != "" {
				after := start + len(open)
				if m[2] != m[3] || strings.HasSuffix(open, "/>") {
					end = after
				} else {
					close := "</" + text[m[4]:m[5]] + ">"
					if i := strings.Index(text[after:], close); i >= 0 {
						end = after + i + len(close)
					}
				}
			}
		} else {
			object := start
			function := m[6] >= 0
			if function {
				if !names[strings.ToLower(text[m[6]:m[7]])] {
					continue
				}
				object = m[1] - 1
			}
			decoder := decoderFromString(text[object:])
			var raw json.RawMessage
			if err := decoder.Decode(&raw); err == nil {
				if !function && !ContainsToolMarkup(string(raw), defs) {
					match := toolJSONName.FindSubmatch(raw)
					if match == nil || strings.EqualFold(string(match[1]), "name") || !names[strings.ToLower(string(match[2]))] {
						continue
					}
				}
				end = object + int(decoder.InputOffset())
				if function {
					tail := strings.TrimLeftFunc(text[end:], unicode.IsSpace)
					if strings.HasPrefix(tail, ")") {
						end = len(text) - len(tail) + 1
					}
				}
			} else if !function {
				// 普通方括号可能出现在真正调用之前，不能从这里删到结尾。
				head, _, _ := strings.Cut(rest, "<")
				if rest[0] != '{' || !ContainsToolMarkup(head, defs) {
					continue
				}
			}
		}
		out.WriteString(text[last:start])
		last = end
	}
	if last == 0 {
		return text
	}
	out.WriteString(text[last:])
	return strings.TrimSpace(xmlToolCallBlankLines.ReplaceAllString(out.String(), "\n\n"))
}

// 没有括号的调用只对照本步的 ID、工具名及其参数边界，正文中的查询词照常保留。
var progressWord = regexp.MustCompile(`[\p{L}\p{N}_-]+`)

func stripBareCall(line string, calls []llm.ToolCall) string {
	spans := progressWord.FindAllStringIndex(line, -1)
	word := func(i int) string { return strings.ToLower(norm.NFKC.String(line[spans[i][0]:spans[i][1]])) }
	for i, pos := range spans {
		token := word(i)
		for _, call := range calls {
			if call.ID != "" && strings.EqualFold(token, call.ID) {
				return strings.TrimSpace(line[:pos[0]])
			}
			if !strings.EqualFold(token, call.Name) {
				continue
			}
			if i+1 < len(spans) {
				next := word(i + 1)
				action, _ := call.Arguments["action"].(string)
				if _, ok := call.Arguments[next]; !ok && !strings.EqualFold(action, next) {
					continue
				}
			} else if i != 0 {
				continue
			}
			return strings.TrimSpace(line[:pos[0]])
		}
	}
	return line
}
