// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 复用本轮实际选中的候选，避免按全局默认值或模型名猜计费方式。
// 混合备援链可能转到 API Key，整条链继续用通用布局。
func (p *runtimeAgentLLMProvider) chatGPTGroupReply(event MessageEvent, messages []llm.Message) bool {
	if event.Kind != EventKindGroup || event.GroupID == "" || messagesContainAudio(messages) {
		return false
	}
	p.runtime.mu.RLock()
	configured := p.runtime.llmStore != nil
	p.runtime.mu.RUnlock()
	if !configured {
		return false
	}
	provider, err := p.providerForGroup(llm.GroupChat)
	if err != nil {
		return false
	}
	switch client := unwrapLLMDecorators(provider).(type) {
	case *profileFailoverLLMProvider:
		return len(client.profiles) > 0 && !slices.ContainsFunc(client.profiles, func(profile llm.Profile) bool {
			return profile.Config.ChatGPTBinding == ""
		})
	case *registryFailoverLLMProvider:
		return len(client.candidates) > 0 && !slices.ContainsFunc(client.candidates, func(candidate registryFailoverCandidate) bool {
			return candidate.profile.Config.ChatGPTBinding == ""
		})
	}
	return false
}

// ChatGPT 的隐式缓存按消息结尾匹配。每次从当前可见的群记录重建相同的
// user/assistant 序列，避免把上轮提问并回一大段 user 文本。旧请求、草稿、
// 工具结果和个人记忆均不存入下一轮。资料变更时允许前缀失效。
type chatGPTGroupLayout struct {
	session   *groupPromptSession
	profileID string
	style     string
	identity  string
}

// 窗口满时分段滚动，给后续追加留出空间。只记第一条的键，不留存正文。
// 编辑、补录或撤回以本轮的可见记录为准。首条消失时从剩余记录重新选取。
func (layout *chatGPTGroupLayout) window(lines []transcriptLine, limit int, budget int64) []transcriptLine {
	s := layout.session
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.invalidated {
		return nil
	}
	if start := s.chatGPTWindowStart; start != "" {
		if i := slices.IndexFunc(lines, func(line transcriptLine) bool { return line.key == start }); i >= 0 {
			lines = lines[i:]
		} else {
			s.chatGPTWindowStart = ""
		}
	}
	if len(lines) > 0 && (len(lines) >= limit || transcriptLinesTokens(lines) > budget) {
		keep := max(1, limit/2)
		lines = transcriptTail(lines[max(0, len(lines)-keep):], transcriptRestartBudget(budget))
		s.chatGPTWindowStart = lines[0].key
	}
	return lines
}

func (layout *chatGPTGroupLayout) assemble(head, stable, transient []llm.Message, recent []transcriptLine, lines []string, current string, background, hints []string) []llm.Message {
	// 内部仍以真实提问结尾。身份与检索资料分开标记，口吻保持原位。
	// 发送时才从已过滤撤回、隐私替换和预算裁剪后的消息生成临时备注。
	for i := range transient {
		transient[i].ChatGPTGroupNote = transient[i].Role == llm.RoleUser
	}
	if layout.style != "" {
		transient = append(transient, chatStyleTailMessage(layout.style))
	}
	// 身份只取本轮关系策略生成的原文。只从运行时系统提示移除这一段，
	// 不从昵称、历史、记忆或提问中解析标签，也不把其余提示当成身份。
	if layout.identity != "" {
		for i, hint := range hints {
			before, after, ok := strings.Cut(hint, layout.identity)
			if !ok {
				continue
			}
			hints = slices.Clone(hints)
			if rest := joinPromptSections(before, after); rest != "" {
				hints[i] = rest
			} else {
				hints = slices.Delete(hints, i, i+1)
			}
			transient = append(transient, llm.Message{
				Role: llm.RoleUser, Content: layout.identity, Priority: llm.MessagePriorityCurrent,
				AtomicText: true, Transient: true, ChatGPTGroupIdentity: true,
			})
			break
		}
	}
	human := renderReplyTurn(current, nil, background, hints)
	_, human, _ = cutReplySection(human, replyRecentTitle)
	if data, rest, ok := cutReplySection(human, replyBackgroundTitle); ok {
		data.ChatGPTGroupNote = true
		data.Transient = true
		transient = append(transient, data)
		human = rest
	}
	out := assembleReplyTranscript(head, stable, transcriptImages{}, transient, human, nil)
	last := out[len(out)-1]
	out = out[:len(out)-1]
	if hint, rest, ok := cutReplySection(last, replyHintsTitle); ok {
		out = append(out, hint)
		last = rest
	}
	for i, line := range recent {
		role := llm.RoleUser
		if line.own != "" {
			role = llm.RoleAssistant
		}
		out = append(out, llm.Message{Role: role, Content: layout.datedLine(lines[i], line.at),
			Priority: llm.MessagePriorityRecentHistory, AtomicText: true})
	}
	// 最新一条与下一轮中的历史行使用同一格式。只操作模板创建的标题。
	last.Content = strings.TrimPrefix(last.Content, "# "+replyLastTitle+"\n")
	last.TextSections = nil
	last.ChatGPTGroupQuestion = true
	return append(out, last)
}

// 扩展确认码只取发言者直接发送的正文。空字符串也不能回退到带引用、昵称的提示词。
func chatGPTGroupConfirmationText(event MessageEvent) *string {
	segments := event.Segments
	if len(segments) == 0 {
		segments = CQToSegments(event.RawMessage)
	}
	var parts []string
	for _, segment := range segments {
		if segment.Type == "text" && segment.Data["source_type"] == "" {
			parts = append(parts, segment.Data["text"])
		}
	}
	text := strings.Join(parts, "\n")
	return &text
}

// 群历史默认只带月日。使用消息自身的时区、日期、星期，与
// chatGatewayCurrentMessageText 保持一致，不把往日时间当作当前时间。
func (layout *chatGPTGroupLayout) datedLine(line string, unix int64) string {
	if unix <= 0 {
		return line
	}
	at := time.Unix(unix, 0).In(profileLocation(layout.profileID))
	rest, ok := strings.CutPrefix(line, "["+at.Format("01-02 15:04:05"))
	if !ok {
		return line
	}
	return "[" + chatGatewayTimestamp(at) + rest
}
