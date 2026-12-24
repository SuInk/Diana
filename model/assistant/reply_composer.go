// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.
package assistant

import (
	"context"
	"log"
	"math"
	"strings"
	"unicode"

	"github.com/SuInk/diana/model/llm"
)

// 改写轮只能看到人设、可见聊天和草稿。工具参数、内部指令与执行结果留在内容轮。
func (r *Runtime) replyToneMessages(cfg BotConfig, event MessageEvent, source []llm.Message, draft string) []llm.Message {
	identity := "你是" + firstNonEmpty(cfg.Name, "Diana") + "。"
	system := joinPromptSections(identity, cfg.Soul.Render(), cfg.personaPrompt(), "本轮语气", replyToneStyle(cfg), replyToneTask)
	out := []llm.Message{{Role: llm.RoleSystem, Content: system, Priority: llm.MessagePrioritySystem}}
	for _, message := range source {
		if message.Role != llm.RoleUser && message.Role != llm.RoleAssistant {
			continue
		}
		// 机器人自己的历史发言是 send 调用（见 llm.HistoryReplyCallIDPrefix），改写模型不带
		// 工具，取出正文当普通发言给它看。
		if message.Role == llm.RoleAssistant && llm.IsHistoryReplyMessage(message) {
			message.Content, message.ToolCalls = llm.HistoryReplyText(message), nil
		}
		if message.AtomicText || len(message.ToolCalls) != 0 || message.ToolCallID != "" || message.ToolName != "" {
			continue
		}
		switch message.Priority {
		case llm.MessagePriorityHistory, llm.MessagePriorityRecentHistory, llm.MessagePriorityCurrent:
		default:
			continue
		}
		if strings.TrimSpace(message.Content) == "" && len(message.Parts) == 0 {
			continue
		}
		out = append(out, llm.Message{
			Role: message.Role, Content: message.Content, Parts: append([]llm.ContentPart(nil), message.Parts...),
			Priority: message.Priority, ContextGroup: message.ContextGroup,
		})
	}
	scene := "私聊"
	if event.Kind == EventKindGroup {
		scene = "群聊"
	}
	target := scene + "中要回复的人是" + firstNonEmpty(event.SenderName, event.UserID, "对方") + "。"
	if event.Quoted != nil && event.Quoted.MessageID != "" {
		target += "对方引用了消息 " + event.Quoted.MessageID + "。"
	}
	return append(out, llm.Message{
		Role: llm.RoleUser, Priority: llm.MessagePriorityCurrent,
		Content: joinPromptSections(target, "对方的消息", r.cleanInput(event, event.RawMessage), "待发送的草稿", draft),
	})
}

func (r *Runtime) rewriteReplyTone(ctx context.Context, cfg BotConfig, event MessageEvent, messages []llm.Message, draft string) string {
	body, intent := consumeReplyControlIntent(draft)
	replyID, body, quoted := extractOutgoingReplyMarker(body)
	// 改写稿里的 @ 一律去掉、再按草稿还原，这里只认标准标记；投递前才扶正的写法
	// （<@ID>、「@成员ID」等）先扶正，否则会随改写丢掉。
	body = r.canonicalizeMentions(event, body)
	mentionIDs := mentionedIDsInText(body)
	body = strings.TrimSpace(mentionMarkerPattern.ReplaceAllString(body, ""))
	if body == "" {
		return draft
	}

	// 改写提示词不认识 Diana 的分条和换行标记，原样塞进去它只会当成一串字面量，
	// 草稿分好的几条消息和清单行就被揉成一段。换成真实的空行和换行再给它看。
	draftParts := strings.Split(body, notificationSplitMarker)
	reference := strings.ReplaceAll(body, notificationSplitMarker, "\n\n")
	reference = restoreExplicitReplyLines(reference)
	request := r.replyToneMessages(cfg, event, messages, reference)
	callCtx := withLLMUsagePurpose(ctx, PurposeReplyTone)
	rendered, err := r.runLLMProviderForGroup(callCtx, llm.GroupChat, func(client LLMProvider) (string, error) {
		response, err := client.Generate(callCtx, llm.GenerateRequest{Messages: request})
		if err != nil {
			return "", err
		}
		return response.Text, nil
	})
	if err != nil || strings.TrimSpace(rendered) == "" {
		if err != nil {
			log.Printf("diana tone rewrite failed, keeping content draft: %v", err)
		}
		return draft
	}

	// Delivery decisions belong to Diana's content pass. The replyer may change
	// wording only, so discard any control markers it invents before restoring
	// the original draft's reply target, mentions and delivery mode.
	rendered, _ = consumeReplyControlIntent(rendered)
	_, rendered, _ = extractOutgoingReplyMarker(rendered)
	rendered = strings.TrimSpace(mentionMarkerPattern.ReplaceAllString(rendered, ""))
	if rendered == "" {
		return draft
	}
	rendered = restoreToneLayout(rendered, cfg, event, intent, draftParts)
	if len(mentionIDs) > 0 {
		markers := make([]string, 0, len(mentionIDs))
		for _, id := range mentionIDs {
			markers = append(markers, mentionMarkerFor(id))
		}
		rendered = strings.Join(markers, " ") + " " + rendered
	}
	if quoted {
		rendered = replyMarkerFor(replyID) + rendered
	}
	return restoreReplyControlIntent(rendered, intent)
}

// restoreToneLayout 把改写稿里的真实换行转成 <diana-br/>，避免版式整理时
// 把列表压成一行。保留换行时（本轮要求优先，其次是这条
// 消息的设置，最后是机器人配置，默认保留）才转换；收拢模式照旧交给后面压平。
// 代码块里的行原样保留：缩进和空行是代码的一部分，去掉了复制出去就跑不了。
//
// 分几条是内容那一轮定的，改写只换措辞。草稿分成了几条（draftParts 多于一条）时，
// 改写稿按空行切成段落，每段对回草稿里最像的那一条，对到的条目变了才另起一条。
// 不能直接把空行当分界：改写模型常在清单每一项之间都空一行，那样一份三行的清单
// 会被拆成三个气泡。草稿只有一条时空行照旧丢掉，不凭空多拆。
func restoreToneLayout(rendered string, cfg BotConfig, event MessageEvent, intent replyControlIntent, draftParts []string) string {
	mode := intent.LineBreakMode
	if mode == "" {
		mode = event.replyLineBreakMode
	}
	if mode == "" && !boolValue(cfg.ReplyPreserveLineBreaks, true) {
		mode = replyLinesCompact
	}
	if mode == replyLinesCompact {
		return rendered
	}
	rendered = strings.ReplaceAll(strings.ReplaceAll(rendered, "\r\n", "\n"), "\r", "\n")
	var paragraphs [][]string
	inFence, pendingBreak := false, true
	add := func(line string) {
		if pendingBreak {
			paragraphs = append(paragraphs, nil)
			pendingBreak = false
		}
		paragraphs[len(paragraphs)-1] = append(paragraphs[len(paragraphs)-1], line)
	}
	for _, line := range strings.Split(rendered, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			add(trimmed)
			continue
		}
		if inFence {
			add(strings.TrimRight(line, " \t"))
			continue
		}
		if trimmed == "" {
			pendingBreak = true
			continue
		}
		add(trimmed)
	}
	parts := alignReplyParagraphs(paragraphs, draftParts)
	var out strings.Builder
	for index, paragraph := range paragraphs {
		if index > 0 {
			if parts[index] != parts[index-1] {
				out.WriteString(notificationSplitMarker)
			} else {
				out.WriteString(notificationLineMarker)
			}
		}
		out.WriteString(strings.Join(paragraph, notificationLineMarker))
	}
	return out.String()
}

// alignReplyParagraphs 给每个段落找它对应草稿里的第几条：按字的二元组算余弦相似度
// 取最像的那条（除以两边规模，长条目不会单凭字多压过短条目），只许往后对不许往回，
// 和哪条都不沾边的段落跟着上一段。
func alignReplyParagraphs(paragraphs [][]string, draftParts []string) []int {
	parts := make([]int, len(paragraphs))
	if len(draftParts) < 2 {
		return parts
	}
	drafts := make([]map[string]bool, len(draftParts))
	for index, part := range draftParts {
		drafts[index] = textBigrams(part)
	}
	current := 0
	for index, paragraph := range paragraphs {
		grams := textBigrams(strings.Join(paragraph, "\n"))
		best, bestScore := current, 0.0
		for candidate := current; candidate < len(drafts); candidate++ {
			shared := 0
			for gram := range grams {
				if drafts[candidate][gram] {
					shared++
				}
			}
			if shared == 0 {
				continue
			}
			score := float64(shared) / math.Sqrt(float64(len(grams)*len(drafts[candidate])))
			if score > bestScore {
				best, bestScore = candidate, score
			}
		}
		current = best
		parts[index] = current
	}
	return parts
}

func textBigrams(text string) map[string]bool {
	var runes []rune
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			runes = append(runes, r)
		}
	}
	grams := make(map[string]bool, len(runes))
	for index := 1; index < len(runes); index++ {
		grams[string(runes[index-1:index+1])] = true
	}
	return grams
}
