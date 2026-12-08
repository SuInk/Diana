// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"sync"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// transcriptRecentLimit 是「# 最近消息」里最多留几条聊天记录：配置的「最近消息条数」
// 减去「# 最后消息」那一条。默认共 40 条，和 chatluna-character 的 maxMessages 默认值
// 一样；机器人和群都能改，见 BotConfig.RecentMessageLimit。
func transcriptRecentLimit(cfg BotConfig) int {
	return clampRecentMessageLimit(cfg.RecentMessageLimit) - 1
}

// transcriptFold 是前面各轮发过的聊天记录省掉后留下的占位，写法照搬 chatluna-character。
const transcriptFold = "..."

// 主回复（群聊和私聊）的上下文照 chatluna-character（koishi-plugin-chatluna-character
// src/plugins/chat.ts 的 prepareMessages）组织：
//
//	system 人设和规则 → 第 1 轮的 user → 第 1 轮的回复 → … → 上一轮的回复 → 本轮的 user
//
// 本轮的 user 是一整条：「# 最近消息」放最近的聊天记录，机器人自己说过的话和群友的话
// 一样写成一行聊天记录、原文不动；「# 最后消息」放触发这一轮的消息；记忆、便签、表情包
// 目录这些放在后面。以前各轮只留 user 和最终回复，查过的工具结果不留；前面各轮发过的
// 聊天记录不再重发，开头写「...」。
//
// 生产 2026-12-07：以前每条群消息单独一条 user、自己的话是 assistant 消息，一次请求
// 三百多条消息，模型照着历史里自己写过的长段落越写越长，于是改成这样。起初照 chatluna
// 只留上一轮（modelCompletionCount 默认 1）：「上一轮」每回一句就换一次，前缀从第一条
// user 起就和上次不同，12-08 主回复缓存命中从 87% 掉到 58%，每轮首个请求只命中
// system 那一段。现在各轮按当时实际发出的原文累积、只往后接，前缀逐字不变；累积超过
// transcriptRoundsBudget 时只留上一轮的完整版重新开始，缓存断这一次。
type transcriptRound struct {
	// human 是这一轮当时发出的 user 原文（折叠、去重之后的），只有文字，不带图：
	// 带图的那一轮下一次请求从这里起和上次不同，之后又逐字接上。
	human llm.Message
	// reply 是这一轮实际发出去的回复正文。
	reply string
}

// transcriptTurn 是一个会话累积到现在的各轮。
type transcriptTurn struct {
	rounds []transcriptRound
	// full 是最后一轮没折叠、没去重的 user，重新开始时它替换最后一轮，不靠前面被丢掉的轮次。
	full llm.Message
	// recent 是最后一轮「# 最近消息」里的各条（完整版）。seen 是累积的各轮里已经发过的
	// 聊天记录，下一轮里原样再出现的不再发。
	recent []string
	seen   map[string]bool
	// background 是 rounds 里已经发过的「# 记忆与背景」各段，原样再出现就不再发。
	// fullBackground 是 full 里的那几段，重新开始时换成它。
	background     map[string]bool
	fullBackground []string
}

// last 是最后一轮；没有时返回零值。
func (turn transcriptTurn) last() transcriptRound {
	if len(turn.rounds) == 0 {
		return transcriptRound{}
	}
	return turn.rounds[len(turn.rounds)-1]
}

// setReply 补上本轮实际发出的回复。
func (turn *transcriptTurn) setReply(reply string) {
	if len(turn.rounds) > 0 {
		turn.rounds[len(turn.rounds)-1].reply = reply
	}
}

func (turn transcriptTurn) sameAs(other transcriptTurn) bool {
	return len(turn.rounds) == len(other.rounds) && turn.last().reply == other.last().reply &&
		turn.last().human.Content == other.last().human.Content
}

// transcriptTurnStore 按配置档和会话记累积的各轮，只在内存里，进程重启后从头开始。
type transcriptTurnStore struct {
	mu    sync.Mutex
	turns map[string]transcriptTurn
	// generations 在会话被重置或删了记忆时加一：这期间跑完的一轮不能再把旧内容写回去。
	generations map[string]uint64
}

func (s *transcriptTurnStore) get(key string) (transcriptTurn, uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	turn, ok := s.turns[key]
	return turn, s.generations[key], ok
}

// putUndoable 把本轮记成上一轮，并在 undo 里记下写之前的那份。generation 是本轮组装
// 上下文时读到的代数，期间会话被重置或删了记忆就不写。
func (s *transcriptTurnStore) putUndoable(undo *transcriptUndo, key string, generation uint64, turn transcriptTurn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.generations[key] != generation {
		return
	}
	previous, had := s.turns[key]
	if s.turns == nil {
		s.turns = map[string]transcriptTurn{}
	}
	s.turns[key] = turn
	undo.note(key, previous, had, turn)
}

// restore 撤回一次写入：只在记录还是那次写的内容时才换回写之前的那份。
func (s *transcriptTurnStore) restore(key string, previous transcriptTurn, had bool, written transcriptTurn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.turns[key]
	if !ok || !current.sameAs(written) {
		return
	}
	if had {
		s.turns[key] = previous
	} else {
		delete(s.turns, key)
	}
}

func (s *transcriptTurnStore) bumpLocked(key string) {
	if s.generations == nil {
		s.generations = map[string]uint64{}
	}
	s.generations[key]++
}

// dropSession 在 /new 重置会话时清掉这个会话所有配置档的上一轮。
func (s *transcriptTurnStore) dropSession(session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.turns {
		if strings.HasSuffix(key, "\x00"+session) {
			delete(s.turns, key)
			s.bumpLocked(key)
		}
	}
}

// forget 在记忆被删掉时，把正文里还带着那条记忆的上一轮丢掉，下一轮不再原样重发；
// 正在跑的那一轮也不再写回。
func (s *transcriptTurnStore) forget(key string, needles ...string) {
	needles = normalizeForgottenMemoryNeedles(needles)
	if len(needles) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bumpLocked(key)
	turn, ok := s.turns[key]
	if !ok {
		return
	}
	for _, needle := range needles {
		if strings.Contains(turn.full.Content, needle) {
			delete(s.turns, key)
			return
		}
		for _, round := range turn.rounds {
			if strings.Contains(round.human.Content, needle) {
				delete(s.turns, key)
				return
			}
		}
	}
}

// transcriptUndo 记下一次回复尝试写进上一轮的那份和写之前的那份。上一轮在 Agent 跑完
// 时就写，这时回复还没过审核、也没发出；这一版最后被丢掉的话（发送前收到同一个人的
// 补充要重来、识图被拒重跑、审核拦下……），下一轮看到的「上一轮回复」就是没发出去的草稿。
// 主回复链路总会挂上它，transcriptContext 也只认挂了它的调用。
type transcriptUndo struct {
	mu       sync.Mutex
	key      string
	previous transcriptTurn
	had      bool
	written  transcriptTurn
	noted    bool
}

type transcriptUndoKey struct{}

func withTranscriptUndo(ctx context.Context) (context.Context, *transcriptUndo) {
	undo := &transcriptUndo{}
	return context.WithValue(ctx, transcriptUndoKey{}, undo), undo
}

func transcriptUndoFromContext(ctx context.Context) *transcriptUndo {
	undo, _ := ctx.Value(transcriptUndoKey{}).(*transcriptUndo)
	return undo
}

// note 记一次写入（调用方持有存储的锁）。同一次尝试里写了几回时，previous 留第一回
// 写之前的那份。
func (u *transcriptUndo) note(key string, previous transcriptTurn, had bool, written transcriptTurn) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.noted || u.key != key {
		u.key, u.previous, u.had, u.noted = key, previous, had, true
	}
	u.written = written
}

// rollbackTranscriptTurn 撤回这次尝试写的上一轮。
func (r *Runtime) rollbackTranscriptTurn(undo *transcriptUndo) {
	if undo == nil {
		return
	}
	undo.mu.Lock()
	key, previous, had, written, noted := undo.key, undo.previous, undo.had, undo.written, undo.noted
	undo.noted = false
	undo.mu.Unlock()
	if noted {
		r.transcriptTurns.restore(key, previous, had, written)
	}
}

// transcriptBuild 是按 chatluna 样式组织好的一轮请求。
type transcriptBuild struct {
	messages []llm.Message
	// turn 是本轮的 user 和聊天记录，回复发出后补上 reply 存成下一轮的上一轮。
	turn transcriptTurn
	// generation 是组装时存储的代数，见 transcriptTurnStore.putUndoable。
	generation uint64
}

// transcriptContext 把组装好的主回复消息改成 chatluna 样式，见 transcriptTurn。
func (r *Runtime) transcriptContext(key string, event MessageEvent, cfg BotConfig, messages []llm.Message) transcriptBuild {
	events := map[string]MessageEvent{}
	for _, item := range r.contextHistory(event) {
		if key := messageHistoryDedupeKey(item); key != "" {
			events[key] = item
		}
	}
	name := firstNonEmpty(strings.TrimSpace(cfg.Name), "我")
	botID := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount))
	ownLine := func(message llm.Message, text string) string {
		prefix := "[历史] "
		if item, ok := events[message.SourceKey]; ok {
			prefix = historyLinePrefix(item)
		}
		speaker := name
		if botID != "" {
			speaker += "（" + botID + "）"
		}
		return prefix + speaker + ": " + text
	}
	var previous *transcriptTurn
	turn, generation, ok := r.transcriptTurns.get(key)
	if ok {
		previous = &turn
	}
	budget := min(transcriptRoundsBudget, r.promptContextWindowTokens(event, cfg)/4)
	build := buildTranscriptContext(messages, ownLine, previous, transcriptRecentLimit(cfg), budget)
	build.generation = generation
	return build
}

// buildTranscriptContext 是 transcriptContext 不依赖运行时的部分。messages 的最后一条
// user 是当前消息，它后面的（工具进度存档这类）原样接在本轮 user 后面。
func buildTranscriptContext(messages []llm.Message, ownLine func(llm.Message, string) string, previous *transcriptTurn, recentLimit int, budget int64) transcriptBuild {
	head := 0
	for head < len(messages) && messages[head].Role == llm.RoleSystem && !messages[head].TrailingSystem {
		head++
	}
	current := -1
	for index := len(messages) - 1; index >= head; index-- {
		if messages[index].Role == llm.RoleUser {
			current = index
			break
		}
	}
	if current < 0 {
		return transcriptBuild{messages: messages}
	}
	var recent, background, hints []string
	var images []llm.ContentPart
	for _, message := range messages[head:current] {
		switch message.Role {
		case llm.RoleSystem:
			if text := strings.TrimSpace(message.Content); text != "" {
				hints = append(hints, text)
			}
		case llm.RoleAssistant:
			if text := ownReplyText(message); text != "" {
				recent = append(recent, ownLine(message, text))
			}
		case llm.RoleUser:
			text := strings.TrimSpace(llmMessageText(message))
			images = append(images, llmImageParts(message)...)
			if text == "" {
				continue
			}
			if isHistoryMessage(message) || message.Priority == llm.MessagePriorityCurrent {
				recent = append(recent, text)
			} else {
				background = append(background, text)
			}
		}
		// 以前几轮的工具调用和结果不进聊天记录，chatluna 里也没有。
	}
	if len(recent) > recentLimit {
		recent = recent[len(recent)-recentLimit:]
	}
	last := messages[current]
	images = append(images, llmImageParts(last)...)
	lastText := strings.TrimSpace(llmMessageText(last))

	// 聊天记录里的 @ 和引用照 chatluna 写成 <at>、<quote> 标签，见 historyChatlunaTags。
	for index := range recent {
		recent[index] = historyChatlunaTags(recent[index])
	}
	lastText = historyChatlunaTags(lastText)

	render := func(lines, background []string) string {
		var b strings.Builder
		b.WriteString("# 最近消息\n")
		b.WriteString(strings.Join(lines, "\n\n"))
		b.WriteString("\n\n# 最后消息\n")
		b.WriteString(lastText)
		if len(background) > 0 {
			b.WriteString("\n\n# 记忆与背景\n")
			b.WriteString(strings.Join(background, "\n\n"))
		}
		if len(hints) > 0 {
			b.WriteString("\n\n# 提示\n")
			b.WriteString(strings.Join(hints, "\n\n"))
		}
		return b.String()
	}
	full := llm.Message{Role: llm.RoleUser, Content: render(recent, background), Priority: llm.MessagePriorityCurrent}

	// 接着上文累积；超出预算就只留上一轮的完整版重新开始。
	var rounds []transcriptRound
	sent := map[string]bool{}
	seen := map[string]bool{}
	if previous != nil && len(previous.rounds) > 0 {
		rounds = append(rounds, previous.rounds...)
		for block := range previous.background {
			sent[block] = true
		}
		for line := range previous.seen {
			seen[line] = true
		}
		if transcriptRoundsTokens(rounds)+llm.EstimateTextTokens(full.Content) > budget {
			last := previous.last()
			rounds = []transcriptRound{{human: previous.full, reply: last.reply}}
			sent, seen = map[string]bool{}, map[string]bool{}
			for _, block := range previous.fullBackground {
				sent[block] = true
			}
			for _, line := range previous.recent {
				seen[line] = true
			}
		}
	}
	// 前面各轮发过的聊天记录不再发，只发新的和变了的（图片描述补上了、引用内容变了）。
	// 以前照 chatluna 只折「上一轮末尾 = 本轮开头」的连续一段，中间一条变了就整段不折：
	// 12-08 生产连续 16 轮里只有 2 轮折上，每轮照样重发 3～10k 字聊天记录。
	shown := recent
	if len(seen) > 0 {
		shown = []string{transcriptFold}
		for _, line := range recent {
			if !seen[line] {
				shown = append(shown, line)
			}
		}
	}
	for _, line := range recent {
		seen[line] = true
	}
	var shownBackground []string
	for _, block := range background {
		if !sent[block] {
			shownBackground = append(shownBackground, block)
		}
		sent[block] = true
	}
	human := full
	human.Content = render(shown, shownBackground)
	sentHuman := human
	if len(images) > 0 {
		human.Parts = append([]llm.ContentPart{{Type: llm.ContentPartText, Text: human.Content}}, images...)
	}

	out := append([]llm.Message(nil), messages[:head]...)
	for _, round := range rounds {
		if strings.TrimSpace(round.reply) == "" {
			continue
		}
		out = append(out, round.human, llm.Message{Role: llm.RoleAssistant, Content: round.reply, Priority: llm.MessagePriorityHistory})
	}
	out = append(out, human)
	out = append(out, messages[current+1:]...)
	next := transcriptTurn{
		rounds:         append(rounds, transcriptRound{human: sentHuman}),
		full:           full,
		recent:         recent,
		seen:           seen,
		background:     sent,
		fullBackground: background,
	}
	return transcriptBuild{messages: out, turn: next}
}

// transcriptRoundsBudget 是累积各轮的估算 token 上限（再不超过上下文窗口的四分之一）。
// 超过就从上一轮的完整版重新累积，缓存断一次。
const transcriptRoundsBudget int64 = 32000

func transcriptRoundsTokens(rounds []transcriptRound) int64 {
	var total int64
	for _, round := range rounds {
		total += llm.EstimateTextTokens(round.human.Content) + llm.EstimateTextTokens(round.reply)
	}
	return total
}

// ownReplyText 认出机器人以前发出的一次回复（纯文本，或只含 send 调用的那种），
// 返回发出去的正文；带别的工具调用的步骤返回空。
func ownReplyText(message llm.Message) string {
	var parts []string
	for _, call := range message.ToolCalls {
		if call.Name != agent.FinalizeToolName {
			return ""
		}
		parts = append(parts, agent.SendMessages(call)...)
	}
	if text := strings.TrimSpace(message.Content); text != "" {
		parts = append([]string{text}, parts...)
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// llmMessageText 取消息里的文字：有分段时拼文字段，否则用 Content。
func llmMessageText(message llm.Message) string {
	if len(message.Parts) == 0 {
		return message.Content
	}
	var texts []string
	for index, part := range message.Parts {
		if part.Type == llm.ContentPartText && strings.TrimSpace(part.Text) != "" && !isImageLabelPart(message.Parts, index) {
			texts = append(texts, part.Text)
		}
	}
	if len(texts) == 0 {
		return message.Content
	}
	return strings.Join(texts, "\n")
}

// llmImageParts 取消息里的非文字分段（图片、视频帧这些），连同紧挨在图前面的标签。
// 图片都挪到整段聊天记录后面，标签要跟着走，不然模型分不清哪张图是哪条消息的：
// 当前消息的 <image message_id=…/>、候选图的「图1：谁几点发的图」都靠这个对上。
func llmImageParts(message llm.Message) []llm.ContentPart {
	var parts []llm.ContentPart
	for index, part := range message.Parts {
		if part.Type != llm.ContentPartText || isImageLabelPart(message.Parts, index) {
			parts = append(parts, part)
		}
	}
	return parts
}

// isImageLabelPart 认出图的标签：紧挨在图前面的文字段。第一段文字是正文，不算标签。
func isImageLabelPart(parts []llm.ContentPart, index int) bool {
	if parts[index].Type != llm.ContentPartText || index+1 >= len(parts) || parts[index+1].Type == llm.ContentPartText {
		return false
	}
	for before := 0; before < index; before++ {
		if parts[before].Type == llm.ContentPartText {
			return true
		}
	}
	return false
}
