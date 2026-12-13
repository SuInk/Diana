// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"maps"
	"regexp"
	"sort"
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
// 一样写成一行聊天记录、原文不动；「# 最后消息」放触发这一轮的消息。记忆线索和便签
// 只随本轮发送，避免把已经纠正的旧版留在前面。以前各轮只留 user 和最终回复，查过的工具结果不留；前面各轮发过的
// 聊天记录不再重发，开头写「...」。
//
// 生产 2026-12-07：以前每条群消息单独一条 user、自己的话是 assistant 消息，一次请求
// 三百多条消息，模型照着历史里自己写过的长段落越写越长，于是改成这样。起初照 chatluna
// 只留上一轮（modelCompletionCount 默认 1）：「上一轮」每回一句就换一次，前缀从第一条
// user 起就和上次不同，12-08 主回复缓存命中从 87% 掉到 58%，每轮首个请求只命中
// system 那一段。现在各轮按当时实际发出的原文累积、只往后接，前缀逐字不变。
//
// 上下文里的聊天记录不超过配置的「最近消息条数」：重新开始时只带最近一半，之后每轮
// 只追加新的，累积到上限（或估算超过 transcriptRoundsBudget）就丢掉前面各轮、
// 再从最近一半开始，缓存断这一次。一开始就带满窗口的话，来一条新消息就超，每轮都得
// 重新开始，前缀永远接不上。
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
	// seen 是累积的各轮里已经发过的聊天记录，下一轮里原样再出现的不再发；它的条数
	// 就是上下文里现有的聊天记录条数。
	seen map[string]bool
	// sources 用会话内的原始事件键去重，保存上次展示的行以区分补充与重复。
	sources map[string]string
	latest  int64
	// ids 是累积的各轮里已经出现过的消息 ID（聊天记录和各轮的「最后消息」）：引用的
	// 是其中一条时，引用原文不再展开。
	ids map[string]bool
	// lastIDs 是各轮「最后消息」的 ID。下一轮它换成短时间戳出现在「最近消息」里，
	// 文字和当时不一样，按文字认不出是发过的，按 ID 跳过。
	lastIDs map[string]bool
	// background 是各轮里已经发过的「# 记忆与背景」「# 提示」里的常驻块，原样再出现就不再发。
	background map[string]bool
	// stable 是重新开始那一轮冻结下来的常驻块（见 transcriptStableGroup），放在 system
	// 后面、各轮前面，累积期间逐字不变。
	stable []llm.Message
}

// transcriptStableGroup 是常驻块的 ContextGroup 前缀：实体索引、结论来源、表情包目录、
// 主人账号这些很少变、也不跟着本轮发言者变的块。它们放在累积的各轮前面，累积到上限
// 重新开始时，前缀照样从 system 一直接到这些块末尾（12-08 回放：放在每轮末尾时每次
// 重新开始都只命中 system 那一段）。累积期间新出现或变了的块只在当轮发一次，
// 冻结的那份等下次重新开始再换。同名提醒、权限、记忆联想这些跟着本轮变的不标。
const transcriptStableGroup = "transcript_stable:"

func isTranscriptStable(message llm.Message) bool {
	return strings.HasPrefix(message.ContextGroup, transcriptStableGroup)
}

// transcriptTurnGroup 标出同轮补充：触发这一轮之后、回复发出之前同一个人接着发的
// 消息。它们比触发消息晚，渲染时按时间接在「# 最后消息」里触发消息后面，不当聊天
// 记录放进「# 最近消息」。生产 12-11：连发三张表情包，后两张被排在「最近消息」里、
// 第一张成了「最后消息」，模型读成先笑后坐牢，回了一句顺序颠倒的话。
const transcriptTurnGroup = "transcript_turn"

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
		for _, round := range turn.rounds {
			if strings.Contains(round.human.Content, needle) {
				delete(s.turns, key)
				return
			}
		}
		for _, message := range turn.stable {
			if strings.Contains(message.Content, needle) {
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
	name := firstNonEmpty(strings.TrimSpace(cfg.Name), "我")
	botID := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount))
	ownLine := func(message llm.Message, text string) string {
		// 主历史可比旁路快照长。再从旁路反查会让旧回复滑出窗口时丢掉前缀，
		// 原本发过的行因此被当作新消息追加到最近一轮。
		prefix := message.HistoryPrefix
		if prefix == "" {
			prefix = "[历史] "
		}
		speaker := name
		if botID != "" {
			speaker += "（" + botID + "）"
		}
		return prefix + speaker + ": " + text
	}
	var previous *transcriptTurn
	turn, generation, ok := r.transcriptTurns.get(key)
	// 新窗口不能沿用停聊前缓存的对话。仍保留 generation，正常执行撤销和遗忘校验。
	if ok && !(event.Kind == EventKindGroup && turn.latest > 0 && event.Time-turn.latest >= groupChatPauseSeconds) {
		previous = &turn
	}
	budget := min(transcriptRoundsBudget, r.promptContextWindowTokens(event, cfg)/4)
	build := buildTranscriptContext(messages, ownLine, previous, transcriptRecentLimit(cfg), budget)
	build.generation = generation
	if build.turn.lastIDs != nil {
		build.turn.latest = max(build.turn.latest, event.Time)
		if source := messageHistoryDedupeKey(event); source != "" {
			build.turn.lastIDs[string(llm.RoleUser)+":"+source] = true
		}
	}
	return build
}

// buildTranscriptContext 是 transcriptContext 不依赖运行时的部分。messages 的最后一条
// 非临时 user 是当前消息，它后面的（工具进度存档这类）原样接在本轮 user 后面。
func buildTranscriptContext(messages []llm.Message, ownLine func(llm.Message, string) string, previous *transcriptTurn, recentLimit int, budget int64) transcriptBuild {
	head := 0
	for head < len(messages) && messages[head].Role == llm.RoleSystem && !messages[head].TrailingSystem && !messages[head].Transient {
		head++
	}
	current := -1
	for index := len(messages) - 1; index >= head; index-- {
		if messages[index].Role == llm.RoleUser && !messages[index].Transient {
			current = index
			break
		}
	}
	if current < 0 {
		return transcriptBuild{messages: messages}
	}
	var recent []transcriptLine
	var background, hints []string
	var stable []llm.Message
	var transient []llm.Message
	// stableHint 记下哪些提示是常驻块：没冻结进前面那份的，和背景一样只发一次。
	stableHint := map[string]bool{}
	stableSeen := map[string]bool{}
	var images, turnImages []llm.ContentPart
	var turn []string
	for _, message := range messages[head:current] {
		if message.Transient {
			transient = append(transient, message)
			continue
		}
		if isTranscriptStable(message) {
			text := strings.TrimSpace(llmMessageText(message))
			if text == "" {
				continue
			}
			// 相同的常驻内容只注入一次，系统指令与用户资料分开判断。
			key := string(message.Role) + "\x00" + text
			if stableSeen[key] {
				continue
			}
			stableSeen[key] = true
			stable = append(stable, llm.Message{Role: message.Role, Content: text, Priority: message.Priority, AtomicText: true, ContextGroup: message.ContextGroup})
			if message.Role == llm.RoleSystem {
				hints = append(hints, text)
				stableHint[text] = true
			} else {
				background = append(background, text)
			}
			continue
		}
		switch message.Role {
		case llm.RoleSystem:
			if text := strings.TrimSpace(message.Content); text != "" {
				hints = append(hints, text)
			}
		case llm.RoleAssistant:
			if text := ownReplyText(message); text != "" {
				recent = append(recent, newTranscriptLine(message, ownLine(message, text), text))
			}
		case llm.RoleUser:
			text := strings.TrimSpace(llmMessageText(message))
			if message.ContextGroup == transcriptTurnGroup {
				turnImages = append(turnImages, llmImageParts(message)...)
				if text != "" {
					turn = append(turn, text)
				}
				continue
			}
			images = append(images, llmImageParts(message)...)
			if text == "" {
				continue
			}
			if isHistoryMessage(message) || message.Priority == llm.MessagePriorityCurrent {
				recent = append(recent, newTranscriptLine(message, text, ""))
			} else {
				background = append(background, text)
			}
		}
		// 以前几轮的工具调用和结果不进聊天记录，chatluna 里也没有。
	}
	// 稳定历史为复用缓存把迟到的记录接在末尾。首次渲染或重开窗口时也要
	// 先恢复时序再截断，避免很早的补录挤掉真正的近况。同秒保留原顺序。
	sort.SliceStable(recent, func(i, j int) bool {
		return recent[i].at < recent[j].at
	})
	if len(recent) > recentLimit {
		recent = recent[len(recent)-recentLimit:]
	}
	last := messages[current]
	// 同轮补充的图排在触发消息的图后面；触发消息往往已经把它们一并附上了（见
	// attachInboundTurnMedia），同一张图只留第一次出现的那份。
	images = dedupeImageParts(append(append(images, llmImageParts(last)...), turnImages...))
	lastText := strings.TrimSpace(llmMessageText(last))

	// 聊天记录里的 @ 和引用照 chatluna 写成 <at>、<quote> 标签，见 historyChatlunaTags。
	lastText = historyChatlunaTags(lastText)
	for _, text := range turn {
		lastText += "\n\n" + historyChatlunaTags(text)
	}

	render := func(lines, background, hints []string) string {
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
	var raw []string
	for _, line := range recent {
		raw = append(raw, line.text)
	}
	full := llm.Message{Role: llm.RoleUser, Content: render(raw, background, hints), Priority: llm.MessagePriorityCurrent}

	// 接着上文累积：前面各轮发过的聊天记录不再发，只发新的和变了的（图片描述补上了、
	// 引用内容变了）。以前照 chatluna 只折「上一轮末尾 = 本轮开头」的连续一段，中间
	// 一条变了就整段不折：12-08 生产连续 16 轮里只有 2 轮折上，每轮照样重发 3～10k 字。
	var rounds []transcriptRound
	sent := map[string]bool{}
	seen := map[string]bool{}
	ids := map[string]bool{}
	lastIDs := map[string]bool{}
	var shown []transcriptLine
	sources := map[string]string{}
	var latest int64
	var frozen []llm.Message
	continued := false
	// 常驻实体可能被更正或遗忘。只要这块有变化就重建前缀，不能一边
	// 沿用旧版，一边在本轮末尾补新版。表情包目录等仍按原策略冻结。
	if previous != nil && len(previous.rounds) > 0 && transcriptEntityIndex(previous.stable) == transcriptEntityIndex(stable) {
		fresh, updates := transcriptFreshLines(recent, previous)
		if len(previous.seen)+len(fresh) <= recentLimit &&
			transcriptRoundsTokens(previous.rounds)+llm.EstimateTextTokens(full.Content) <= budget {
			continued = true
			rounds = append(rounds, previous.rounds...)
			for line := range previous.seen {
				seen[line] = true
			}
			for id := range previous.ids {
				ids[id] = true
			}
			for id := range previous.lastIDs {
				lastIDs[id] = true
			}
			for block := range previous.background {
				sent[block] = true
			}
			frozen = previous.stable
			latest = previous.latest
			for key, text := range previous.sources {
				sources[key] = text
			}
			shown = fresh
			background = append(updates, background...)
		}
	}
	if !continued {
		// 重新开始：只带最近一半，留出往后追加的余量；常驻块冻结成现在这份。
		shown = recent[max(0, len(recent)-max(1, recentLimit/2)):]
		frozen = stable
	}
	for _, message := range frozen {
		sent[message.Content] = true
	}
	var shownHints, retainedHints []string
	hintSeen := map[string]bool{}
	for _, hint := range hints {
		if hintSeen[hint] {
			continue
		}
		hintSeen[hint] = true
		if stableHint[hint] {
			if sent[hint] {
				continue
			}
			sent[hint] = true
		}
		shownHints = append(shownHints, hint)
		// 发言者身份和未回复的连发只管当轮，换人后不能继续沿用。
		if !strings.Contains(hint, currentSpeakerIdentityMarker) && !strings.HasPrefix(hint, "<burst_carry>") {
			retainedHints = append(retainedHints, hint)
		}
	}
	// 引用的消息已经在上下文里（前面各轮或本轮更早的一行）时，引用原文不再展开：
	// 12-10 生产里一条长消息先作为聊天记录出现，下一轮被引用时又整段贴了一遍。
	shownLines := make([]string, 0, len(shown))
	if continued {
		shownLines = append(shownLines, transcriptFold)
	}
	stickerDescriptions := map[string]string{}
	for _, entry := range shown {
		line := entry.text
		latest = max(latest, entry.at)
		if entry.key != "" {
			sources[entry.key] = line
		}
		seen[line] = true
		shownLines = append(shownLines, compactHistoryStickers(transcriptCollapseQuote(line, ids), stickerDescriptions))
		if id := transcriptLineID(line); id != "" {
			ids[id] = true
		}
	}
	lastText = transcriptCollapseQuote(lastText, ids)
	if id := transcriptLineID(lastText); id != "" {
		ids[id] = true
		lastIDs[id] = true
	}
	var shownBackground, recalled []string
	var recallIDs map[string]bool
	for _, block := range background {
		if strings.HasPrefix(block, earlierRecallPromptPrefix) {
			// 召回只对当前问题有效。去重时不能污染持久 ID 集合，否则后续
			// 真正引用这条消息时，原文已经不在窗口里却仍会被折叠。
			if recallIDs == nil {
				recallIDs = maps.Clone(ids)
			}
			if block = transcriptEarlierRecallFresh(block, recallIDs); block != "" {
				recalled = append(recalled, block)
			}
			continue
		}
		if !sent[block] {
			shownBackground = append(shownBackground, block)
		}
		sent[block] = true
	}
	human := full
	human.Content = render(shownLines, shownBackground, retainedHints)
	sentHuman := human
	if len(recalled) > 0 || len(retainedHints) != len(shownHints) {
		human.Content = render(shownLines, append(shownBackground, recalled...), shownHints)
	}
	if len(images) > 0 {
		human.Parts = append([]llm.ContentPart{{Type: llm.ContentPartText, Text: human.Content}}, images...)
	}

	out := append([]llm.Message(nil), messages[:head]...)
	// 常驻块紧跟 system：系统那几段并成一条接在开头的 system 后面，资料那几段并成一条
	// user（来自群聊记忆，只当资料，不升成 system）。
	var stableSystem, stableData []string
	for _, message := range frozen {
		if message.Role == llm.RoleSystem {
			stableSystem = append(stableSystem, message.Content)
		} else {
			stableData = append(stableData, message.Content)
		}
	}
	if len(stableSystem) > 0 {
		out = append(out, llm.Message{Role: llm.RoleSystem, Content: strings.Join(stableSystem, "\n\n"), Priority: llm.MessagePrioritySystem})
	}
	if len(stableData) > 0 {
		out = append(out, llm.Message{Role: llm.RoleUser, Content: "# 常驻资料\n" + strings.Join(stableData, "\n\n"), Priority: llm.MessagePriorityMemory, AtomicText: true})
	}
	for _, round := range rounds {
		if strings.TrimSpace(round.reply) == "" {
			continue
		}
		out = append(out, round.human, llm.Message{Role: llm.RoleAssistant, Content: round.reply, Priority: llm.MessagePriorityHistory})
	}
	out = append(out, transient...)
	out = append(out, human)
	out = append(out, messages[current+1:]...)
	next := transcriptTurn{
		rounds:     append(rounds, transcriptRound{human: sentHuman}),
		seen:       seen,
		sources:    sources,
		latest:     latest,
		ids:        ids,
		lastIDs:    lastIDs,
		background: sent,
		stable:     frozen,
	}
	return transcriptBuild{messages: out, turn: next}
}

func transcriptEntityIndex(messages []llm.Message) string {
	for _, message := range messages {
		if message.ContextGroup == transcriptStableGroup+"entity_index" {
			return message.Content
		}
	}
	return ""
}

type transcriptLine struct {
	text, key, own string
	at             int64
}

func newTranscriptLine(message llm.Message, text, own string) transcriptLine {
	line := transcriptLine{text: historyChatlunaTags(text), own: own, at: message.HistoryTime}
	// 一个带媒体的出站事件可以同时有回复正文和媒体行，两者都要保留。
	if message.SourceKey != "" && (message.HistoryTime != 0 || message.HistoryPrefix != "" || transcriptLineID(text) != "") {
		line.key = string(message.Role) + ":" + message.SourceKey
	} else if id := transcriptLineID(text); id != "" {
		line.key = "id:" + id
	}
	return line
}

var transcriptStickerPattern = regexp.MustCompile(`<sticker message_id=([^\s>/]+)>([^<>]+)</sticker>`)

// 仅压缩同一批历史中完全相同的描述，保留每次发送的身份、时间和消息 ID。
// 不判断两张图是否相同，也不跨轮引用可能被裁掉的旧记录。
func compactHistoryStickers(line string, descriptions map[string]string) string {
	if !strings.Contains(line, "</sticker>") {
		return line
	}
	id := transcriptLineID(line)
	if id == "" {
		return line
	}
	return transcriptStickerPattern.ReplaceAllStringFunc(line, func(tag string) string {
		m := transcriptStickerPattern.FindStringSubmatch(tag)
		if m[1] != id {
			return tag
		}
		first := descriptions[m[2]]
		if first == "" {
			descriptions[m[2]] = id
			return tag
		}
		ref := "描述同 #" + first
		if first == id || len(ref) >= len(m[2]) {
			return tag
		}
		return "<sticker message_id=" + id + ">" + ref + "</sticker>"
	})
}

var transcriptImagePattern = regexp.MustCompile(`(?s)<image message_id=([^\s>/]+)>.*?</image>`)

// 图片描述到得比原图晚，单独补到背景里。只认同一条消息的图，不带上引用里的图。
func transcriptImageUpdate(line, id, old string) string {
	if id == "" || !strings.Contains(line, "</image>") {
		return ""
	}
	var tags []string
	for _, tag := range transcriptImagePattern.FindAllStringSubmatch(line, -1) {
		if tag[1] == id && !strings.Contains(old, tag[0]) {
			tags = append(tags, tag[0])
		}
	}
	if len(tags) == 0 {
		return ""
	}
	return "早前消息的图片描述补充：\n" + strings.Join(tags, "\n")
}

// 续接时跳过窗口开头未展示的旧记录。已出现过的消息按原始身份识别，
// 迟到的记录和更新只能补充背景，不能越过上一轮的时间重新成为最近消息。
func transcriptFreshLines(recent []transcriptLine, previous *transcriptTurn) ([]transcriptLine, []string) {
	start := 0
	for index, line := range recent {
		if previous.sources[line.key] != "" || previous.seen[line.text] || previous.ids[transcriptLineID(line.text)] || previous.lastIDs[line.key] {
			start = index
			break
		}
	}
	replies := map[string]bool{}
	for _, round := range previous.rounds {
		if reply := strings.TrimSpace(round.reply); reply != "" {
			replies[strings.ReplaceAll(reply, notificationSplitMarker, "\n")] = true
		}
	}
	var fresh []transcriptLine
	var updates []string
	for _, line := range recent[start:] {
		id := transcriptLineID(line.text)
		old, seen := previous.sources[line.key]
		trigger := previous.lastIDs[line.key] || (line.at == 0 && previous.lastIDs[id])
		if seen || trigger {
			if update := transcriptImageUpdate(line.text, id, old); update != "" {
				updates = append(updates, update)
			} else if seen && old != line.text && transcriptBody(old) != transcriptBody(line.text) {
				updates = append(updates, "早前消息的内容更新：\n"+line.text)
			}
			continue
		}
		if ((line.key == "" || previous.sources == nil) && previous.seen[line.text]) || replies[line.own] {
			continue
		}
		if line.at > 0 && line.at < previous.latest {
			updates = append(updates, "早前消息补录：\n"+line.text)
			continue
		}
		fresh = append(fresh, line)
	}
	return fresh, updates
}

func transcriptBody(line string) string {
	if _, body, ok := strings.Cut(line, ": "); ok {
		return body
	}
	return line
}

// transcriptLineIDPattern 取聊天记录行首方括号里的消息 ID（historyLinePrefix 写的
// 「[12-10 02:33:14 #ID]」，「最后消息」是带年份和星期的长写法，同样以「#ID]」结尾）。
var transcriptLineIDPattern = regexp.MustCompile(`^\[[^\]\n]*#([^\s\]]+)\]`)

// transcriptEarlierRecallFresh 去掉召回块里已经在上下文里的消息（前面各轮的聊天记录、
// 最后消息、本轮已召回的），剩下的消息 ID 记进 ids；一条不剩时返回空。每条消息以带时间的
// 行首开头，正文里的换行和引用跟着它走；没有消息 ID 的认不出发没发过，照留。
func transcriptEarlierRecallFresh(block string, ids map[string]bool) string {
	body := strings.TrimSuffix(strings.TrimPrefix(block, earlierRecallPromptPrefix), earlierRecallPromptSuffix)
	var entries []string
	for _, line := range strings.Split(strings.TrimRight(body, "\n"), "\n") {
		if len(entries) == 0 || transcriptEntryStartPattern.MatchString(line) {
			entries = append(entries, line)
			continue
		}
		entries[len(entries)-1] += "\n" + line
	}
	var fresh []string
	for _, entry := range entries {
		id := transcriptLineID(entry)
		if id != "" && ids[id] {
			continue
		}
		if id != "" {
			ids[id] = true
		}
		fresh = append(fresh, entry)
	}
	if len(fresh) == 0 {
		return ""
	}
	return earlierRecallPromptPrefix + strings.Join(fresh, "\n") + "\n" + earlierRecallPromptSuffix
}

// transcriptEntryStartPattern 是一条历史行的开头（historyLinePrefix）。正文里有人手写
// 同样格式的一行时，那行起会被当成另一条：ID 发过就少发这一截，没发过照发，原文不改，
// 伪造不出身份（身份标记另由 neutralizeIdentityMarkers 中和）。
var transcriptEntryStartPattern = regexp.MustCompile(`^\[(\d\d-\d\d \d\d:\d\d:\d\d|历史)[ \]]`)

func transcriptLineID(line string) string {
	if match := transcriptLineIDPattern.FindStringSubmatch(line); match != nil {
		return match[1]
	}
	return ""
}

// transcriptQuotedPattern 匹配引用 <quote id='ID'/> 后面附的那段 <quoted_message>。
// 指代判断选中的 <resolved_reference> 带着「是哪条」的判断，不折。
var (
	transcriptQuoteIDPattern = regexp.MustCompile(`<quote id='([^'\n]+)'/>`)
	transcriptQuotedPattern  = regexp.MustCompile(`(?s)\n?<` + quotedMessageTag + `>\n.*?\n</` + quotedMessageTag + `>`)
)

// transcriptCollapseQuote 在被引用的消息已经在上下文里时去掉附的引用原文，只留
// <quote id/>，模型按 ID 往前找得到那条。
func transcriptCollapseQuote(line string, present map[string]bool) string {
	if !strings.Contains(line, "<"+quotedMessageTag+">") {
		return line
	}
	match := transcriptQuoteIDPattern.FindStringSubmatch(line)
	if match == nil || !present[match[1]] {
		return line
	}
	return transcriptQuotedPattern.ReplaceAllString(line, "")
}

// transcriptRoundsBudget 是累积各轮的估算 token 上限（再不超过上下文窗口的四分之一），
// 聊天记录很长、还没到条数上限时兜底。超过就重新开始，缓存断一次。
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

// dedupeImageParts 去掉重复的图（按 ImageURL），连同紧挨在它前面的标签一起去掉。
func dedupeImageParts(parts []llm.ContentPart) []llm.ContentPart {
	out := make([]llm.ContentPart, 0, len(parts))
	seen := map[string]bool{}
	var label *llm.ContentPart
	for _, part := range parts {
		if part.Type == llm.ContentPartText {
			if label != nil {
				out = append(out, *label)
			}
			label = &part
			continue
		}
		if part.Type == llm.ContentPartImageURL && part.ImageURL != "" {
			if seen[part.ImageURL] {
				label = nil
				continue
			}
			seen[part.ImageURL] = true
		}
		if label != nil {
			out = append(out, *label)
			label = nil
		}
		out = append(out, part)
	}
	if label != nil {
		out = append(out, *label)
	}
	return out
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
