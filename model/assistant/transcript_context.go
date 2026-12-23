// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// transcriptRecentLimit 是「# 最近消息」里最多留几条聊天记录：配置的「最近消息条数」
// 减去「# 最后消息」那一条。默认共 80 条，机器人和群都能改，见 BotConfig.RecentMessageLimit。
func transcriptRecentLimit(cfg BotConfig) int {
	return clampRecentMessageLimit(cfg.RecentMessageLimit) - 1
}

// 每轮只保存新出现的聊天原文（含触发消息）和实际发出的回复。
// 下轮直接拼接时间线，不解析用户正文中的标题，也不沿用旧的记忆、提示和图片。
type transcriptRound struct {
	lines string
	reply string
}

// transcriptTurn 是一个会话累积到现在的各轮。
type transcriptTurn struct {
	epoch  uint64 // 同群并行时按取得回复权的顺序比较，消息时间可能落在同一秒。
	rounds []transcriptRound
	// count 按展示条数计算，包括触发消息、追发和回复。同文消息也各占一条。
	count int
	// seen 仅用于缺少事件键时去重。
	seen map[string]bool
	// sources 用会话内的原始事件键去重，保存上次展示的行以区分补充与重复。
	sources map[string]string
	latest  int64
	// ids 是累积的各轮里已经出现过的消息 ID（聊天记录和各轮的「最后消息」）：引用的
	// 是其中一条时，引用原文不再展开。
	ids map[string]bool
	// lastIDs 是各轮「最后消息」的 ID 和事件键，含同轮补充。下一轮它们换成短时间戳
	// 出现在「最近消息」里，文字和当时不一样，按文字认不出是发过的，按 ID 跳过。
	lastIDs map[string]bool
}

// 低频变化的系统规则和资料放在时间线前。上游有更新时只使用当前版本。
const transcriptStableGroup = "transcript_stable:"

func isTranscriptStable(message llm.Message) bool {
	return strings.HasPrefix(message.ContextGroup, transcriptStableGroup)
}

// transcriptTurnGroup 标出同轮补充。它可能是触发前积压的消息，也可能是触发后的追发。
// 两种都放在「# 最后消息」内，按发送时间和触发消息一起排列，不受历史窗口截断。
const transcriptTurnGroup = "transcript_turn"

// transcriptChatGroup 标出旁听时的同轮消息。没人在问机器人，这几条只是同一个人接连说的
// 闲话：除最晚一条留作「# 最后消息」，其余（含触发消息）按时间放回「# 最近消息」，和
// 别人的话排在一起。2026-12-21 生产：群友先说粉便宜、再说要闭眼点菜、最后发小票，三条
// 被抽出来连着排成一段，中间别人的话都没了，模型读成「闭眼点出了小票上这碗粉」。
const transcriptChatGroup = "transcript_chat"

// transcriptImageGroup 标出最近聊天里的图：第一条是块头，后面每张一条，SourceKey 是它
// 所在的那条消息，HistoryTime 是那条消息的时间。
const transcriptImageGroup = "transcript_image"

// transcriptImages 是最近聊天里的图在本轮请求里的安放结果，只影响本轮，不进累积的各轮。
type transcriptImages struct {
	// lines 是聊天记录逐条的文字，after 是接在第几条后面的图。
	lines []string
	after map[int][]llm.ContentPart
	// block 是对不上本轮新增聊天记录的图。
	block *llm.Message
}

func (images transcriptImages) empty() bool {
	return len(images.after) == 0 && images.block == nil
}

// recentParts 把「# 最近消息」按图的位置切开。没有要插的图时返回 nil，照旧只发文字。
func (images transcriptImages) recentParts() []llm.ContentPart {
	if len(images.after) == 0 {
		return nil
	}
	var parts []llm.ContentPart
	text := "# " + replyRecentTitle + "\n"
	for index, line := range images.lines {
		if index > 0 {
			text += "\n\n"
		}
		text += line
		if media := images.after[index]; len(media) > 0 {
			parts = append(append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: text + "\n"}), media...)
			text = ""
		}
	}
	if text != "" {
		parts = append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: text})
	}
	return parts
}

// splitFollowUpImages 分出当前消息之后才发的图（先说话、几秒后补图）。
// 它们按时间排在当前消息后面，合成一块随「# 最后消息」发出。
func splitFollowUpImages(messages []llm.Message, currentTime int64) ([]llm.Message, *llm.Message) {
	if len(messages) < 2 || currentTime <= 0 {
		return messages, nil
	}
	earlier := []llm.Message{messages[0]}
	var later []llm.Message
	for _, message := range messages[1:] {
		if message.HistoryTime > currentTime {
			later = append(later, message)
		} else {
			earlier = append(earlier, message)
		}
	}
	if len(later) == 0 {
		return messages, nil
	}
	block := joinSenderDependency(messages[0].Content, later, "")
	return earlier, &block
}

// placeTranscriptImages 把最近聊天里的图放到各自那条消息后面，和文字一起按发送顺序读。
// 以前统一接在当前消息后面：2026-12-22 生产里甲刚发了张截图，两秒后乙让机器人找图，
// 截图挂在乙那句话下面，机器人就拿截图里的事回了乙。
//
// shown 是本轮新增的聊天记录，在 lines 里从 from 开始。更早几轮的行不动，免得从中间断
// 前缀缓存；那些图和不在记录里的图一起放进 block。attached 是当前消息已经带上的图。
func placeTranscriptImages(messages []llm.Message, shown []transcriptLine, lines []string, from int, attached []llm.ContentPart) transcriptImages {
	placed := transcriptImages{lines: slices.Clone(lines), after: map[int][]llm.ContentPart{}}
	if len(messages) < 2 {
		return placed
	}
	at := map[string]int{}
	for index, line := range shown {
		if line.key != "" {
			at[line.key] = from + index
		}
	}
	seen := map[string]bool{}
	for _, part := range attached {
		if part.ImageURL != "" {
			seen[part.ImageURL] = true
		}
	}
	var rest []llm.Message
	for _, message := range messages[1:] {
		hasImage := llmMessageHasImagePart(message)
		if hasImage {
			message.Parts = slices.DeleteFunc(slices.Clone(message.Parts), func(part llm.ContentPart) bool {
				if part.ImageURL == "" {
					return false
				}
				duplicate := seen[part.ImageURL]
				seen[part.ImageURL] = true
				return duplicate
			})
			if !llmMessageHasImagePart(message) {
				continue
			}
		}
		index, ok := at[string(llm.RoleUser)+":"+message.SourceKey]
		if message.SourceKey == "" || !ok {
			rest = append(rest, message)
			continue
		}
		line := placed.lines[index]
		// 只认这条消息自己的占位，前面引用块里别人的图不动。
		own := 0
		if end := "</" + quotedMessageTag + ">"; strings.Contains(line, end) {
			own = strings.LastIndex(line, end)
		}
		pending := ">" + historyImageDescriptionPending + "</image>"
		if hasImage {
			placed.lines[index] = line[:own] + strings.Replace(line[own:], pending, ">原图附在这条后面</image>", 1)
			placed.after[index] = append(placed.after[index], message.Parts...)
			continue
		}
		text := llmMessageText(message)
		if _, description, ok := strings.Cut(text, senderDependencyDescriptionMark); ok {
			description = compactRecallImageDescription(description)
			if strings.Contains(line, description) {
				continue
			}
			if strings.Contains(line[own:], pending) {
				placed.lines[index] = line[:own] + strings.Replace(line[own:], pending, ">"+description+"</image>", 1)
				continue
			}
		}
		placed.lines[index] = line + "\n" + text
	}
	if len(rest) > 0 {
		block := joinSenderDependency(messages[0].Content, rest, "")
		placed.block = &block
	}
	return placed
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
	return turn.epoch == other.epoch && len(turn.rounds) == len(other.rounds) && turn.last().reply == other.last().reply &&
		turn.last().lines == other.last().lines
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
	if had && turn.epoch != 0 && previous.epoch > turn.epoch {
		return // 先开始的慢请求不能把较新轮次的上下文覆盖掉。
	}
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
			if strings.Contains(round.lines, needle) || strings.Contains(round.reply, needle) {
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
		// 和事件渲染的历史行（historySenderTag）一样，机器人自己说的话也标 [you]。
		return prefix + speaker + historySenderTagBot + ": " + stripOwnHistoryLaugh(text)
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
	stableSeen := map[string]bool{}
	var images []llm.ContentPart
	var recentImages []llm.Message
	turn := []llm.Message{messages[current]}
	chatTurn := false
	for _, message := range messages[head:current] {
		if message.Transient {
			transient = append(transient, message)
			continue
		}
		if message.ContextGroup == transcriptImageGroup {
			recentImages = append(recentImages, message)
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
			if message.ContextGroup == transcriptTurnGroup || message.ContextGroup == transcriptChatGroup {
				chatTurn = chatTurn || message.ContextGroup == transcriptChatGroup
				turn = append(turn, message)
				continue
			}
			text := strings.TrimSpace(llmMessageText(message))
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
	recentImages, followUp := splitFollowUpImages(recentImages, messages[current].HistoryTime)
	if followUp != nil {
		turn = append(turn, *followUp)
	}
	// 触发消息先入列，同秒保留原顺序。没有时间的仍留在后面。
	// 文字、图片标签和原图按同一顺序取出，最后再去重，长图切片不会被打散。
	numberFrom := -1
	if messages[current].HistoryTime > 0 && len(turn) > 1 {
		numberFrom = len(images)
		sort.SliceStable(turn, func(i, j int) bool {
			a, b := turn[i].HistoryTime, turn[j].HistoryTime
			return a > 0 && (b == 0 || a < b)
		})
	}
	// turn 里有时间的已排在前面，没时间的在后面。
	lastTimed := -1
	if chatTurn && messages[current].HistoryTime > 0 {
		for index, message := range turn {
			if message.HistoryTime > 0 {
				lastTimed = index
			}
		}
	}
	var texts, turnIDs []string
	var chatted []transcriptLine
	for index, message := range turn {
		if text := strings.TrimSpace(llmMessageText(message)); text != "" {
			if id := transcriptLineID(text); id != "" {
				turnIDs = append(turnIDs, id)
			}
			if index < lastTimed {
				line := newTranscriptLine(message, text, "")
				// 这一行带着本轮的识图说明，和以后的历史行写法不同。只靠 lastIDs 认，
				// 不留下来比对，免得下一轮被当成「内容更新」。
				line.key = ""
				chatted = append(chatted, line)
			} else {
				texts = append(texts, historyChatlunaTags(text))
			}
		}
		images = append(images, llmImageParts(message)...)
	}
	images = dedupeImageParts(images, numberFrom)
	lastText := strings.Join(texts, "\n\n")

	// 预算只计算一次历史：旧时间线加本轮增量。
	var rounds []transcriptRound
	sent := map[string]bool{}
	seen := map[string]bool{}
	ids := map[string]bool{}
	lastIDs := map[string]bool{}
	var shown []transcriptLine
	sources := map[string]string{}
	var latest int64
	var count int
	var late []transcriptLine
	continued := false
	if previous != nil && len(previous.rounds) > 0 {
		fresh, missed, updates := transcriptFreshLines(recent, previous, lastText)
		var raw []string
		for _, line := range fresh {
			raw = append(raw, line.text)
		}
		delta := renderReplyTurn(lastText, raw, append(updates, background...), hints)
		added := llm.EstimateTextTokens(delta.Content)
		for _, line := range chatted {
			added += llm.EstimateTextTokens(line.text)
		}
		if previous.count+len(fresh)+len(chatted) <= recentLimit &&
			transcriptRoundsTokens(previous.rounds)+added <= budget {
			continued = true
			count = previous.count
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
			latest = previous.latest
			for key, text := range previous.sources {
				sources[key] = text
			}
			shown, late = fresh, missed
			background = append(updates, background...)
		}
	}
	if !continued {
		// 重新开始：只带最近一半，留出往后追加的余量。
		shown = recent[max(0, len(recent)-max(1, recentLimit/2)):]
	}
	if len(chatted) > 0 {
		shown = append(slices.Clone(shown), chatted...)
		sort.SliceStable(shown, func(i, j int) bool { return shown[i].at < shown[j].at })
	}
	for _, message := range stable {
		sent[message.Content] = true
	}
	var shownHints []string
	hintSeen := map[string]bool{}
	for _, hint := range hints {
		if hintSeen[hint] {
			continue
		}
		hintSeen[hint] = true
		shownHints = append(shownHints, hint)
	}
	// 引用的消息已经在上下文里（前面各轮或本轮更早的一行）时，引用原文不再展开：
	// 12-10 生产里一条长消息先作为聊天记录出现，下一轮被引用时又整段贴了一遍。
	shownLines := make([]string, 0, len(shown))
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
	// 补录过的下一轮不再重复。原文没有写进时间线，所以不进 ids，以后引用它时照常展开。
	for _, entry := range late {
		if entry.key != "" {
			sources[entry.key] = entry.text
		}
		seen[entry.text] = true
	}
	// 当前消息的引用始终带着作者和原文：只剩 ID 时模型要自己往上翻，2026-12-23 生产里主人
	// 引用别人问公司内网的话，机器人把内网当成了主人的。存进历史的那份照旧折叠。
	// 原消息已在上下文里才截短，不在时这里是唯一一份，留全文。
	currentText := lastText
	if lastText = transcriptCollapseQuote(lastText, ids); lastText != currentText {
		currentText = transcriptTrimQuotes(currentText)
	}
	// 同轮补充也已写进这一轮的「最后消息」。它的正文包在 <same_turn_supplement> 里，
	// 行首取不到 ID，只能按事件键认。
	for _, message := range turn {
		if message.SourceKey != "" {
			lastIDs[string(message.Role)+":"+message.SourceKey] = true
		}
	}
	for _, id := range turnIDs {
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
	// 以消息结构为界，只把原话写入历史。本轮新增的行下次仍按原顺序拼接。
	lines := make([]string, 0, 2*len(rounds)+len(shownLines))
	for _, round := range rounds {
		lines = append(lines, round.lines)
		if reply := strings.TrimSpace(round.reply); reply != "" {
			lines = append(lines, ownLine(llm.Message{}, transcriptReplyText(reply)))
		}
	}
	placed := placeTranscriptImages(recentImages, shown, append(lines, shownLines...), len(lines), images)
	human := renderReplyTurn(currentText, placed.lines, append(shownBackground, recalled...), shownHints)
	if len(images) > 0 {
		human.Parts = append([]llm.ContentPart{{Type: llm.ContentPartText, Text: human.Content}}, images...)
	}

	out := assembleReplyTranscript(messages[:head], stable, placed, transient, human, messages[current+1:])
	next := transcriptTurn{
		count:   count + len(shownLines) - len(chatted) + len(turn) + 1, // turn 已含触发消息和放回记录的几条，另计本轮回复
		rounds:  append(rounds, transcriptRound{lines: strings.Join(append(shownLines, lastText), "\n\n")}),
		seen:    seen,
		sources: sources,
		latest:  latest,
		ids:     ids,
		lastIDs: lastIDs,
	}
	return transcriptBuild{messages: out, turn: next}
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

var transcriptImagePattern = regexp.MustCompile(`(?s)<image message_id=([^\s>/]+)>(.*?)</image>`)

// 后台识图可能一次补齐多张长图或整段视频。自动补充按原消息共享预览长度，
// 不按图片或关键帧累加。引用时仍从原始历史生成全文，预览不覆盖来源。
const transcriptMediaPreviewRunes = 160

// 图片描述到得比原图晚，单独补到背景里。只认同一条消息的图，不带上引用里的图。
func transcriptImageUpdate(line, id, old string, full bool) string {
	if id == "" || !strings.Contains(line, "</image>") {
		return ""
	}
	matches := transcriptImagePattern.FindAllStringSubmatch(line, -1)
	var tags []string
	for _, tag := range matches {
		if tag[1] == id && !strings.Contains(old, tag[0]) {
			text := tag[0]
			if !full {
				preview := truncateForChat(tag[2], max(1, transcriptMediaPreviewRunes/len(matches)))
				text = "<image message_id=" + id + ">" + preview + "</image>"
			}
			tags = append(tags, text)
		}
	}
	if len(tags) == 0 {
		return ""
	}
	return "早前消息的图片描述补充：\n" + strings.Join(tags, "\n")
}

// 混合媒体的图片和关键帧摘要都是单行。只压缩这些行，保留正文、媒体索引、语音转写和文件信息。
var transcriptVisualSummary = regexp.MustCompile(`(?m)^(?:图片|视频关键帧)[0-9]+摘要=.*$`)

func transcriptMediaPreview(text, id string) string {
	if id == "" {
		return text
	}
	start := strings.Index(text, "\n<media message_id=\""+id+"\" ")
	if start < 0 {
		return text
	}
	header, body, ok := strings.Cut(text[start:], "/>\n")
	if !ok {
		return text
	}
	remaining := transcriptMediaPreviewRunes
	body = transcriptVisualSummary.ReplaceAllStringFunc(body, func(line string) string {
		if remaining <= 0 {
			return ""
		}
		preview := truncateForChat(line, remaining)
		remaining -= len([]rune(preview))
		return preview
	})
	return text[:start] + header + "/>\n" + strings.TrimRight(body, "\n")
}

// 分条标记和引用在出站原文与群历史中的写法不同，展示和去重使用同一份正文。
func transcriptReplyText(text string) string {
	return historyChatlunaTags(strings.ReplaceAll(text, notificationSplitMarker, "\n"))
}

// transcriptReplyKey 认同一句回复：发出去时可能在逗号处拆成几条气泡，群历史里
// 是换行，上一轮记的是逗号。历史那份还去掉了 www，两边都清一次再比。12-14 生产里同一句因此在上下文里出现了两遍。
func transcriptReplyKey(text string) string {
	return strings.Map(func(char rune) rune {
		if unicode.IsSpace(char) || unicode.IsPunct(char) {
			return -1
		}
		return char
	}, transcriptReplyText(stripOwnHistoryLaugh(text)))
}

// 续接时跳过窗口开头未展示的旧记录。已出现过的消息按原始身份识别，
// 迟到的记录和更新只能补充背景，不能越过上一轮的时间重新成为最近消息。
// late 是本轮补录的行，调用方要记成已出现，否则之后每轮都会再补一次。
func transcriptFreshLines(recent []transcriptLine, previous *transcriptTurn, lastText string) (fresh, late []transcriptLine, updates []string) {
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
			replies[transcriptReplyKey(reply)] = true
		}
	}
	for _, line := range recent[start:] {
		id := transcriptLineID(line.text)
		old, seen := previous.sources[line.key]
		trigger := previous.lastIDs[line.key] || previous.lastIDs[id]
		if seen || trigger {
			full := id != "" && strings.Contains(lastText, replyMarkerFor(id))
			if update := transcriptImageUpdate(line.text, id, old, full); update != "" {
				updates = append(updates, update)
			} else if text := transcriptCollapseQuote(line.text, previous.ids); seen && old != line.text && transcriptBody(transcriptCollapseQuote(old, previous.ids)) != transcriptBody(text) {
				// 引用的原消息已在上下文里时只比本条正文，引用块里的描述补上不算内容更新。
				if !full {
					text = transcriptMediaPreview(text, id)
				}
				updates = append(updates, "早前消息的内容更新：\n"+text)
			}
			continue
		}
		if ((line.key == "" || previous.sources == nil) && previous.seen[line.text]) || (line.own != "" && replies[transcriptReplyKey(line.own)]) {
			continue
		}
		if line.at > 0 && line.at < previous.latest {
			late = append(late, line)
			updates = append(updates, "早前消息补录：\n"+line.text)
			continue
		}
		fresh = append(fresh, line)
	}
	return fresh, late, updates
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
	// 短选项离开原题就很难理解。只保留短引用，不在这里猜测数字的含义。
	transcriptChoicePattern  = regexp.MustCompile(`^\s*(?:<at[^>]*>[^<]*</at>\s*)?(?:[1-9１-９]|[a-hA-Hａ-ｈＡ-Ｈ]|第?[一二三四五六七八九]个?)[。.!！]?\s*<quoted_message>`)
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
	_, after, _ := strings.Cut(line, match[0])
	if transcriptChoicePattern.MatchString(after) {
		if quote := transcriptQuotedPattern.FindString(after); len([]rune(quote)) <= 512 {
			return line
		}
	}
	return transcriptQuotedPattern.ReplaceAllString(line, "")
}

// transcriptQuoteLimit 是当前消息里一段引用原文最多留多少字，更长的截断。
const transcriptQuoteLimit = 512

// transcriptTrimQuotes 截短过长的引用原文，作者那行和标签保留，不留半截的标签。
func transcriptTrimQuotes(text string) string {
	return transcriptQuotedPattern.ReplaceAllStringFunc(text, func(block string) string {
		end := "\n</" + quotedMessageTag + ">"
		body := []rune(strings.TrimSuffix(block, end))
		if len(body) <= transcriptQuoteLimit {
			return block
		}
		cut := string(body[:transcriptQuoteLimit])
		if open := strings.LastIndex(cut, "<"); open > strings.LastIndex(cut, ">") {
			cut = cut[:open]
		}
		for _, tag := range []string{"image", "sticker"} {
			if open := strings.LastIndex(cut, "<"+tag+" "); open > strings.LastIndex(cut, "</"+tag+">") {
				cut = cut[:open]
			}
		}
		return strings.TrimRight(cut, "\n ") + "…" + end
	})
}

// transcriptRoundsBudget 是累积各轮的估算 token 上限（再不超过上下文窗口的四分之一），
// 聊天记录很长、还没到条数上限时兜底。超过就重新开始，缓存断一次。
const transcriptRoundsBudget int64 = 32000

func transcriptRoundsTokens(rounds []transcriptRound) int64 {
	var total int64
	for _, round := range rounds {
		total += llm.EstimateTextTokens(round.lines) + llm.EstimateTextTokens(round.reply)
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
// 多条消息合成一轮时，只给本轮去重后留下的原图标签编号。长图的切片共用一个标签。
func dedupeImageParts(parts []llm.ContentPart, numberFrom int) []llm.ContentPart {
	var labels []int
	out := make([]llm.ContentPart, 0, len(parts))
	seen := map[string]bool{}
	var label *llm.ContentPart
	for i, part := range parts {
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
			if numberFrom >= 0 && i > numberFrom && part.Type == llm.ContentPartImageURL && strings.HasPrefix(label.Text, "<image message_id=") {
				labels = append(labels, len(out))
			}
			out = append(out, *label)
			label = nil
		}
		out = append(out, part)
	}
	if label != nil {
		out = append(out, *label)
	}
	if len(labels) > 1 {
		for n, index := range labels {
			out[index].Text = "按发送顺序，第" + itoa(n+1) + "张图：" + out[index].Text
		}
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
