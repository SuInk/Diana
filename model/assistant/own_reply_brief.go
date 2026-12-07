// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// ownReplyBriefMaxRunes 是一行里找不到分句标点时留下的字数。
const ownReplyBriefMaxRunes = 30

// ownReplyBriefMinClauseRunes 是首个分句至少要有的字数，太短（「诶，」「啊这，」）就往后找。
const ownReplyBriefMinClauseRunes = 4

var (
	ownReplyLineSeparator    = regexp.MustCompile(`\r?\n|<diana-message/>|<diana-br/>`)
	ownReplyLeadingMarker    = regexp.MustCompile(`^\s*<(?:diana-quote|reply)\b[^>]*/>`)
	ownReplyClausePunctuator = "，。！？；,!?;"
)

// withBriefOwnRepliesRun 让群聊主回复请求里，机器人以前说过的话每行只留第一个分句。
//
// 生产 2026-12-07：同一个群里另一台机器人每条十几个字，这边平均 47 字、一行塞好几句。
// 请求里几十条机器人自己以前写的长段落，模型照着往下写，回复越写越长，长回复又进了下一轮
// 的历史。k3 回放 6 个生产请求各 2 遍：
//   - 原样 128 字一次；只改人设 126 字，提示词压不住；
//   - 照 chatluna-character 把这些发言改写成聊天记录行（user 角色、内容不变）132 字，
//     说明模型学的是内容本身，和挂在哪个角色上无关；
//   - 每行只留第一个分句、别的不动 68 字，再配上「一句话说完」的人设 38 字。
//
// 只改最后一条 user 消息之前的发言（纯文本，或只含 send 调用的那种），之后是本轮的工具
// 循环，原样不动。改写放在发给模型前的最后一步：续接记录里还是原文，去重和续接照旧；
// 同一段前缀每一轮改出来都一样，前缀缓存照常命中。群友引用机器人的话时，被引用的原文
// 另在「【被引用的消息】」里完整给出，不受影响。只管群聊：私聊一对一，前文细节更要紧。
func (r *Runtime) withBriefOwnRepliesRun(ctx context.Context, run llmProviderRunFunc) llmProviderRunFunc {
	if run == nil || !chatGatewayActive(ctx) {
		return run
	}
	event, _ := ctx.Value(modelEventContextKey{}).(MessageEvent)
	if event.Kind != EventKindGroup {
		return run
	}
	return func(provider LLMProvider) (string, error) {
		return run(&briefOwnRepliesProvider{provider: provider})
	}
}

type briefOwnRepliesProvider struct {
	provider LLMProvider
}

func (p *briefOwnRepliesProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	req.Messages = briefOwnReplies(req.Messages)
	return p.provider.Generate(ctx, req)
}

// briefOwnReplies 把最后一条 user 消息之前的机器人发言每行压到第一个分句，见
// withBriefOwnRepliesRun。没有要改的就原样返回同一个切片。
func briefOwnReplies(messages []llm.Message) []llm.Message {
	last := -1
	for index, message := range messages {
		if message.Role == llm.RoleUser {
			last = index
		}
	}
	var out []llm.Message
	for index := 0; index < last; index++ {
		brief, ok := briefOwnReplyMessage(messages[index])
		if !ok {
			continue
		}
		if out == nil {
			out = append([]llm.Message(nil), messages...)
		}
		out[index] = brief
	}
	if out == nil {
		return messages
	}
	return out
}

// briefOwnReplyMessage 认出机器人以前的一次发言并压短：不带工具调用的 assistant 纯文本，
// 或者只含 send 调用（含按聊天记录拼的历史发言调用）的 assistant 消息。带别的工具调用的
// 是真干过活的步骤，原样保留。内容没变时返回 false。
func briefOwnReplyMessage(message llm.Message) (llm.Message, bool) {
	if message.Role != llm.RoleAssistant {
		return message, false
	}
	for _, call := range message.ToolCalls {
		if call.Name != agent.FinalizeToolName {
			return message, false
		}
	}
	changed := false
	if brief := briefOwnReplyText(message.Content); brief != message.Content {
		message.Content, changed = brief, true
	}
	if len(message.ToolCalls) > 0 {
		calls := make([]llm.ToolCall, len(message.ToolCalls))
		for index, call := range message.ToolCalls {
			calls[index] = call
			parts := agent.SendMessages(call)
			if len(parts) == 0 {
				continue
			}
			briefParts := make([]string, len(parts))
			partChanged := false
			for i, part := range parts {
				briefParts[i] = briefOwnReplyText(part)
				partChanged = partChanged || briefParts[i] != part
			}
			if !partChanged {
				continue
			}
			arguments := make(map[string]any, len(call.Arguments))
			for key, value := range call.Arguments {
				arguments[key] = value
			}
			delete(arguments, "text")
			delete(arguments, "content")
			arguments["messages"] = briefParts
			calls[index].Arguments = arguments
			changed = true
		}
		if changed {
			message.ToolCalls = calls
		}
	}
	// 压短后的发言不再是供应商当时的原始输出，不能再按原样回放推理内容或输出项。
	if changed {
		message.ResponsesOutput, message.AnthropicThinking, message.ReasoningContent = nil, nil, nil
	}
	return message, changed
}

// briefOwnReplyText 每行只留第一个分句：开头的引用标记原样保留，首个分句标点（至少
// ownReplyBriefMinClauseRunes 字之后）前的部分留下；没有分句标点就留前 ownReplyBriefMaxRunes 字。
func briefOwnReplyText(text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	var lines []string
	for _, line := range ownReplyLineSeparator.Split(text, -1) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		marker := ""
		for {
			found := ownReplyLeadingMarker.FindString(line)
			if found == "" {
				break
			}
			marker += strings.TrimSpace(found)
			line = strings.TrimSpace(line[len(found):])
		}
		lines = append(lines, marker+firstOwnReplyClause(line))
	}
	brief := strings.Join(lines, "\n")
	if brief == strings.TrimSpace(text) {
		return text
	}
	return brief
}

func firstOwnReplyClause(line string) string {
	runes := []rune(line)
	for index, char := range runes {
		if strings.ContainsRune(ownReplyClausePunctuator, char) {
			if index >= ownReplyBriefMinClauseRunes {
				return string(runes[:index])
			}
			break
		}
	}
	if utf8.RuneCountInString(line) <= ownReplyBriefMaxRunes {
		return line
	}
	return string(runes[:ownReplyBriefMaxRunes])
}
