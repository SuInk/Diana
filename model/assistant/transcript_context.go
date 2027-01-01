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

// transcriptRecentLimit 是重新开始时「# 最近消息」最多取几条聊天记录：配置的「最近消息
// 条数」减去「# 最后消息」那一条。默认共 80 条，机器人和群都能改，见 BotConfig.RecentMessageLimit。
func transcriptRecentLimit(cfg BotConfig) int {
	return clampRecentMessageLimit(cfg.RecentMessageLimit) - 1
}

// transcriptLineTokens 是一条聊天记录折算的 token 数，用来把「最近消息条数」换成总量。
// 按条数重新开始的话，群聊得快时两次回复之间就能进来几十条：2026-12-23 生产里每 5 次
// 回复就重新开始一次，其中多数只有短句，离占满上下文还很远。
const transcriptLineTokens = 100

// transcriptBudget 是累积的聊天记录最多占多少估算 token，默认 8000。超过就重新开始，
// 缓存断一次。
func transcriptBudget(cfg BotConfig) int64 {
	return int64(clampRecentMessageLimit(cfg.RecentMessageLimit)) * transcriptLineTokens
}

// transcriptRestartBudget 是重新开始时带多少，默认 3000，剩下的留给以后往后追加。
// 一开始就带满的话，来几条新消息就超，每轮都得重新开始。
func transcriptRestartBudget(budget int64) int64 {
	return budget * 3 / 8
}

// transcriptTurn 是一个会话累积到现在的聊天记录。
type transcriptTurn struct {
	epoch uint64 // 同群并行时按取得回复权的顺序比较，消息时间可能落在同一秒。
	// revision 每写一次加一，撤回时用来认存着的是不是自己写的那份。
	revision uint64
	// lines 是定稿的聊天记录，只放群历史里的写法，以后每轮原样重发、只往后追加。
	lines []string
	// pending 是上一轮的触发消息、同轮补充和回复，还没进 lines。下一轮从群历史里取它们：
	// 历史里的写法带时间和消息号，也没有那一轮专用的说明。2026-12-23 生产里直接存当时
	// 发出的文字，40% 的上下文里夹着「先回应配文里的问题」这类说明，像是群友说的；
	// 机器人自己的话没有时间和消息号，看不出在回谁。
	pending []transcriptLine
	// seen 仅用于缺少事件键时去重。
	seen map[string]bool
	// sources 用会话内的原始事件键去重，保存上次展示的行以区分补充与重复。
	sources map[string]string
	latest  int64
	// ids 是 lines 里已经出现过的消息 ID：引用的是其中一条时，引用原文不再展开。
	ids map[string]bool
	// lastIDs 是没等到历史、按当时的文字写进 lines 的触发消息的 ID 和事件键。它们以后
	// 出现在历史里时文字不一样，按 ID 跳过。
	lastIDs map[string]bool
	// replied 是没等到历史、按缓存的正文写进 lines 的回复，历史里补上时跳过。
	replied []string
}

// lastActive 是累积的记录里最晚一条的时间。
func (turn *transcriptTurn) lastActive() int64 {
	latest := turn.latest
	for _, line := range turn.pending {
		latest = max(latest, line.at)
	}
	return latest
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

// transcriptImages 是最近聊天里的图在本轮请求里的安放结果。图只影响本轮，不进累积的记录。
type transcriptImages struct {
	// lines 是聊天记录逐条的文字，after 是接在第几条后面的图。
	lines []string
	after map[int][]llm.ContentPart
	// described 标出哪几条的占位换成了描述，这几条照换好的写法进累积的记录。
	described map[int]bool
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
	placed := transcriptImages{lines: slices.Clone(lines), after: map[int][]llm.ContentPart{}, described: map[int]bool{}}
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
				placed.described[index] = true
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

// setReply 记下本轮的回复。下一轮在群历史里找不到它时才用这份正文。
func (turn *transcriptTurn) setReply(reply, target string, at int64) {
	asked := int64(0)
	for _, line := range turn.pending {
		if !line.reply {
			asked = max(asked, line.at)
		}
	}
	if asked > 0 {
		// 平台时间只到秒，回得快时和触发消息同一秒，按时间排会跑到它前面。
		at = max(at, asked+1)
	}
	turn.pending = append(turn.pending, transcriptLine{own: reply, reply: true, target: target, at: at, asked: asked})
}

// withoutReply 去掉本轮的回复，读过的聊天记录和触发消息留着。
func (turn transcriptTurn) withoutReply() transcriptTurn {
	turn.pending = slices.DeleteFunc(slices.Clone(turn.pending), func(line transcriptLine) bool {
		return line.reply && !line.carried
	})
	return turn
}

// transcriptTurnStore 按配置档和会话记累积的聊天记录，只在内存里，进程重启后从头开始。
type transcriptTurnStore struct {
	mu    sync.Mutex
	turns map[string]transcriptTurn
	// writes 给每次写入编号，见 transcriptTurn.revision。
	writes uint64
	// generations 在会话被重置或删了记忆时加一：这期间跑完的一轮不能再把旧内容写回去。
	generations map[string]uint64
}

func (s *transcriptTurnStore) get(key string) (transcriptTurn, uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	turn, ok := s.turns[key]
	return turn, s.generations[key], ok
}

// putUndoable 把本轮记成上一轮，并在 undo 里记下是哪一次写入。generation 是本轮组装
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
	s.writes++
	turn.revision = s.writes
	s.turns[key] = turn
	undo.note(key, turn.revision, previous, had)
}

// dropReply 撤回一次写入里的回复：只在记录还是那次写的内容时才动。
func (s *transcriptTurnStore) dropReply(key string, revision uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.turns[key]; ok && current.revision == revision {
		s.turns[key] = current.withoutReply()
	}
}

// restore 把记录还原成那次写入之前的样子，条件同 dropReply。
func (s *transcriptTurnStore) restore(key string, revision uint64, previous transcriptTurn, had bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, ok := s.turns[key]; !ok || current.revision != revision {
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
		if slices.ContainsFunc(turn.lines, func(line string) bool { return strings.Contains(line, needle) }) ||
			slices.ContainsFunc(turn.pending, func(line transcriptLine) bool {
				return strings.Contains(line.text, needle) || strings.Contains(line.own, needle)
			}) {
			delete(s.turns, key)
			return
		}
	}
}

// transcriptUndo 记下一次回复尝试写进上一轮的是哪一次写入。上一轮在 Agent 跑完时就写，
// 这时回复还没过审核、也没发出；这一版最后被丢掉的话（发送前收到同一个人的补充要重来、
// 识图被拒重跑、审核拦下……），下一轮看到的「上一轮回复」就是没发出去的草稿。
// 主回复链路总会挂上它，transcriptContext 也只认挂了它的调用。
type transcriptUndo struct {
	mu       sync.Mutex
	key      string
	revision uint64
	// previous 是那次写入之前的记录，had 为假表示之前没有。
	previous transcriptTurn
	had      bool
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

// note 记一次写入（调用方持有存储的锁）。
func (u *transcriptUndo) note(key string, revision uint64, previous transcriptTurn, had bool) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.key, u.revision, u.previous, u.had = key, revision, previous, had
}

// rollbackTranscriptTurn 撤回这次尝试写的回复。只撤回复：那一轮读过的群消息是真发生过的，
// 留着才能接着往后追加。2026-12-23 生产里连它们一起撤，没发出去的一轮之后，历史就会
// 从别的位置重新开始。
func (r *Runtime) rollbackTranscriptTurn(undo *transcriptUndo) {
	if undo == nil {
		return
	}
	undo.mu.Lock()
	key, revision := undo.key, undo.revision
	undo.revision = 0
	undo.mu.Unlock()
	if revision != 0 {
		r.transcriptTurns.dropReply(key, revision)
	}
}

// rewindTranscriptTurn 回到这次尝试之前，给同一轮换一份上下文马上重跑用。识图被拒后原图
// 换成描述，图片那一行要重新写；留着上一版定稿的占位，描述就对不上位置了。
func (r *Runtime) rewindTranscriptTurn(undo *transcriptUndo) {
	if undo == nil {
		return
	}
	undo.mu.Lock()
	key, revision, previous, had := undo.key, undo.revision, undo.previous, undo.had
	undo.revision = 0
	undo.mu.Unlock()
	if revision != 0 {
		r.transcriptTurns.restore(key, revision, previous, had)
	}
}

// transcriptBuild 是按 chatluna 样式组织好的一轮请求。
type transcriptBuild struct {
	appended bool // OAuth 纯文字群聊已在消息序列前放入当轮口吻。
	messages []llm.Message
	// turn 是本轮的聊天记录和触发消息，回复发出后补上回复存成下一轮的上一轮。
	turn transcriptTurn
	// generation 是组装时存储的代数，见 transcriptTurnStore.putUndoable。
	generation uint64
}

// transcriptContext 把组装好的主回复消息改成 chatluna 样式，见 transcriptTurn。
func (r *Runtime) transcriptContext(key string, event MessageEvent, cfg BotConfig, messages []llm.Message) transcriptBuild {
	return r.replyTranscript(key, event, cfg, messages, nil)
}

func (r *Runtime) replyTranscript(key string, event MessageEvent, cfg BotConfig, messages []llm.Message, layout *chatGPTGroupLayout) transcriptBuild {
	name := firstNonEmpty(strings.TrimSpace(cfg.Name), "我")
	botID := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount))
	ownLine := func(message llm.Message, text string) string {
		// 主历史可比旁路快照长。再从旁路反查会让旧回复滑出窗口时丢掉前缀，
		// 原本发过的行因此被当作新消息追加到最近一轮。
		prefix := message.HistoryPrefix
		if prefix == "" {
			prefix = historyLinePrefix(MessageEvent{Time: message.HistoryTime, ProfileID: event.ProfileID})
		}
		speaker := name
		if botID != "" {
			speaker += "（" + botID + "）"
		}
		// 和事件渲染的历史行（historySenderTag）一样，机器人自己说的话也标 [you]。
		speaker += historySenderTagBot
		if message.HistoryReplyTo != "" {
			speaker += " 回复 " + message.HistoryReplyTo
		}
		return prefix + speaker + ": " + stripOwnHistoryLaugh(text)
	}
	budget := min(transcriptBudget(cfg), r.promptContextWindowTokens(event, cfg)/4)
	if layout != nil {
		// 不读取上一轮 pending，撤回、重写、审核失败的内容不能从这里补回。
		return renderTranscript(messages, ownLine, nil, transcriptRecentLimit(cfg), budget, layout)
	}
	var previous *transcriptTurn
	turn, generation, ok := r.transcriptTurns.get(key)
	// 新窗口不能沿用停聊前缓存的对话。仍保留 generation，正常执行撤销和遗忘校验。
	if latest := turn.lastActive(); ok && !(event.Kind == EventKindGroup && latest > 0 && event.Time-latest >= groupChatPauseSeconds) {
		previous = &turn
	}
	build := buildTranscriptContext(messages, ownLine, previous, transcriptRecentLimit(cfg), budget)
	build.generation = generation
	return build
}

// buildTranscriptContext 是 transcriptContext 不依赖运行时的部分。messages 的最后一条
// 非临时 user 是当前消息，它后面的（工具进度存档这类）原样接在本轮 user 后面。
func buildTranscriptContext(messages []llm.Message, ownLine func(llm.Message, string) string, previous *transcriptTurn, recentLimit int, budget int64) transcriptBuild {
	return renderTranscript(messages, ownLine, previous, recentLimit, budget, nil)
}

func renderTranscript(messages []llm.Message, ownLine func(llm.Message, string) string, previous *transcriptTurn, recentLimit int, budget int64, layout *chatGPTGroupLayout) transcriptBuild {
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
				// 这一行带着本轮的识图说明，和以后的历史行写法不同，只用在本轮。
				chatted = append(chatted, newTranscriptLine(message, text, ""))
			} else {
				texts = append(texts, historyChatlunaTags(text))
			}
		}
		images = append(images, llmImageParts(message)...)
	}
	images = dedupeImageParts(images, numberFrom)
	lastText := strings.Join(texts, "\n\n")

	// 本轮要回的消息，回完以后由历史接手，见 transcriptTurn.pending。
	pending, turnStart := transcriptPending(turn, messages[current])
	inTurn := func(line transcriptLine) bool {
		return slices.ContainsFunc(pending, func(item transcriptLine) bool { return item.sameMessage(line) })
	}

	// 预算只算聊天记录：旧时间线加本轮新增的行。
	var lines []string
	sent := map[string]bool{}
	next := transcriptTurn{seen: map[string]bool{}, sources: map[string]string{}, ids: map[string]bool{}, lastIDs: map[string]bool{}}
	shown := recent
	continued := false
	if previous != nil {
		unrecorded := previous.unrecorded(recent, inTurn, ownLine)
		shown = mergeTranscriptLines(unrecorded, recent)
		fresh := transcriptFreshLines(recent, previous, lastText)
		added := mergeTranscriptLines(unrecorded, fresh.lines)
		// 窗口已满又和上一轮接不上，中间漏了消息，接着写会让前后两段像是连着说的。
		gap := !fresh.connected && len(recent) >= recentLimit
		if !gap && transcriptTokens(previous.lines)+transcriptLinesTokens(added) <= budget {
			continued = true
			shown = added
			lines = slices.Clone(previous.lines)
			next.seen, next.sources = maps.Clone(previous.seen), maps.Clone(previous.sources)
			next.ids, next.lastIDs = maps.Clone(previous.ids), maps.Clone(previous.lastIDs)
			next.latest, next.replied = previous.latest, fresh.replied
			for _, target := range []*map[string]bool{&next.seen, &next.ids, &next.lastIDs} {
				if *target == nil {
					*target = map[string]bool{}
				}
			}
			if next.sources == nil {
				next.sources = map[string]string{}
			}
			// 补录过的下一轮不再重复。原文没有写进时间线，所以不进 ids，以后引用它时照常展开。
			for _, entry := range fresh.settled {
				if entry.key != "" {
					next.sources[entry.key] = entry.text
				}
				next.seen[entry.text] = true
			}
			background = append(fresh.updates, background...)
		}
	}
	appendGroup := layout != nil && len(recentImages) == 0 && len(images) == 0 && len(turn) == 1 && current == len(messages)-1
	if appendGroup {
		shown = layout.window(shown, recentLimit, budget)
	} else if !continued {
		// 重新开始：只带最近一段，留出往后追加的余量。
		shown = transcriptTail(shown, transcriptRestartBudget(budget))
	}
	shown = mergeTranscriptLines(shown, chatted)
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
	// 引用的消息已经在上下文里（累积的记录或本轮更早的一行）时，引用原文不再展开：
	// 12-10 生产里一条长消息先作为聊天记录出现，下一轮被引用时又整段贴了一遍。
	ids := maps.Clone(next.ids)
	shownLines := make([]string, 0, len(shown))
	stickerDescriptions := map[string]string{}
	for _, entry := range shown {
		shownLines = append(shownLines, compactHistoryStickers(transcriptCollapseQuote(entry.text, ids), stickerDescriptions))
		if id := transcriptLineID(entry.text); id != "" {
			ids[id] = true
		}
	}
	// 只有本轮要回的消息之前的记录定稿。从它起往后的几条下一轮重新取：那时它也在历史里
	// 了，能和前后的消息按时间排好。
	settled := len(shown)
	if index := slices.IndexFunc(shown, func(entry transcriptLine) bool {
		return turnStart > 0 && entry.at > turnStart || inTurn(entry)
	}); index >= 0 {
		settled = index
	}
	// 当前消息的引用始终带着作者和原文：只剩 ID 时模型要自己往上翻，2026-12-23 生产里主人
	// 引用别人问公司内网的话，机器人把内网当成了主人的。存进历史的那份照旧折叠。
	// 原消息已在上下文里才截短，不在时这里是唯一一份，留全文。
	currentText := lastText
	if lastText = transcriptCollapseQuote(lastText, ids); lastText != currentText {
		currentText = transcriptTrimQuotes(currentText)
	}
	for _, id := range turnIDs {
		ids[id] = true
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
	if appendGroup {
		return transcriptBuild{appended: true, messages: layout.assemble(messages[:head], stable, transient, shown, shownLines, currentText, append(shownBackground, recalled...), shownHints)}
	}
	placed := placeTranscriptImages(recentImages, shown, append(slices.Clone(lines), shownLines...), len(lines), images)
	human := renderReplyTurn(currentText, placed.lines, append(shownBackground, recalled...), shownHints)
	if len(images) > 0 {
		human.Parts = append([]llm.ContentPart{{Type: llm.ContentPartText, Text: human.Content}}, images...)
	}
	out := assembleReplyTranscript(messages[:head], stable, placed, transient, human, messages[current+1:])

	for index, entry := range shown[:settled] {
		line := shownLines[index]
		// 补进占位的识图描述以后不会再变，跟着定稿。附原图的那一行仍存占位：原图只发这
		// 一轮，下一轮没有图还写着「原图附在这条后面」就错了。
		if placed.described[len(lines)] {
			line = placed.lines[len(lines)]
		}
		next.settle(entry, line)
		lines = append(lines, line)
	}
	next.lines = lines
	// 没等到历史的旧消息和回复还没定稿就接着等。
	for _, entry := range shown[settled:] {
		if entry.carried {
			next.pending = append(next.pending, entry)
		}
	}
	next.pending = append(next.pending, pending...)
	return transcriptBuild{messages: out, turn: next}
}

// settle 记下一条定稿的记录，line 是实际写进去的文字。
func (turn *transcriptTurn) settle(entry transcriptLine, line string) {
	turn.latest = max(turn.latest, entry.at)
	turn.seen[entry.text] = true
	id := transcriptLineID(entry.text)
	if id != "" {
		turn.ids[id] = true
	}
	switch {
	case entry.carried && entry.reply:
		turn.replied = append(turn.replied, entry.own)
	case entry.carried:
		if entry.key != "" {
			turn.lastIDs[entry.key] = true
		}
		if id != "" {
			turn.lastIDs[id] = true
		}
	case entry.key != "":
		turn.sources[entry.key] = entry.text
		if line != entry.text && strings.Contains(entry.text, historyImageDescriptionPending) {
			turn.sources[entry.key] = line
		}
	}
}

// transcriptPending 列出本轮要回的消息（触发消息和同轮补充），并返回其中最早的时间。
func transcriptPending(turn []llm.Message, current llm.Message) (pending []transcriptLine, start int64) {
	for _, message := range turn {
		text := strings.TrimSpace(llmMessageText(message))
		id := transcriptLineID(text)
		// 当前消息之后补发的图也在 turn 里，它们各有自己的历史行，不算要回的消息。
		if text == "" || message.SourceKey == "" && id == "" && text != strings.TrimSpace(llmMessageText(current)) {
			continue
		}
		line := transcriptLine{text: historyChatlunaTags(text), at: message.HistoryTime}
		if message.SourceKey != "" {
			line.key = string(message.Role) + ":" + message.SourceKey
		}
		pending = append(pending, line)
		if line.at > 0 && (start == 0 || line.at < start) {
			start = line.at
		}
	}
	return pending, start
}

// unrecorded 挑出历史里还没有的触发消息和回复，按缓存的文字补上。inTurn 判断是不是这一轮
// 正要回的那条：重跑的一轮里触发消息还是它，已经在「# 最后消息」里了。
func (turn *transcriptTurn) unrecorded(recent []transcriptLine, inTurn func(transcriptLine) bool, ownLine func(llm.Message, string) string) []transcriptLine {
	var missing []transcriptLine
	for _, line := range turn.pending {
		if line.reply {
			if slices.ContainsFunc(recent, func(item transcriptLine) bool {
				return item.own != "" && turn.sources[item.key] == "" && (item.at == 0 || item.at >= line.asked) && sameTranscriptReply(item.own, line.own)
			}) {
				continue
			}
			line.text = ownLine(llm.Message{HistoryTime: line.at, HistoryReplyTo: line.target}, transcriptReplyText(line.own))
		} else if inTurn(line) || slices.ContainsFunc(recent, line.sameMessage) {
			continue
		}
		line.carried = true
		missing = append(missing, line)
	}
	return missing
}

// mergeTranscriptLines 按时间合并两段记录，同秒的 a 在前。
func mergeTranscriptLines(a, b []transcriptLine) []transcriptLine {
	merged := slices.Concat(a, b)
	sort.SliceStable(merged, func(i, j int) bool { return merged[i].at < merged[j].at })
	return merged
}

// transcriptTail 取最近不超过 budget 的几条，至少留一条。
func transcriptTail(lines []transcriptLine, budget int64) []transcriptLine {
	start := len(lines)
	for start > 0 {
		budget -= llm.EstimateTextTokens(lines[start-1].text)
		if budget < 0 && start < len(lines) {
			break
		}
		start--
	}
	return lines[start:]
}

func transcriptTokens(lines []string) int64 {
	var total int64
	for _, line := range lines {
		total += llm.EstimateTextTokens(line)
	}
	return total
}

func transcriptLinesTokens(lines []transcriptLine) int64 {
	var total int64
	for _, line := range lines {
		total += llm.EstimateTextTokens(line.text)
	}
	return total
}

type transcriptLine struct {
	text, key string
	at        int64
	// own 是机器人自己这条发言的正文，别人的为空。
	own string
	// reply 标出还没进历史的回复，target 是回复对象，asked 是触发消息的时间。
	reply  bool
	target string
	asked  int64
	// carried 表示历史里还没有这条，用的是缓存的文字。
	carried bool
}

// sameMessage 按事件键或消息号认同一条消息。
func (line transcriptLine) sameMessage(other transcriptLine) bool {
	if line.key != "" && line.key == other.key {
		return true
	}
	id := transcriptLineID(line.text)
	return id != "" && id == transcriptLineID(other.text) && (line.own == "") == (other.own == "")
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
// 是换行，缓存的是逗号。历史那份还去掉了 www，表情符号也可能换了写法，都去掉再比。
// 12-14 生产里同一句因此在上下文里出现了两遍。
func transcriptReplyKey(text string) string {
	text = transcriptReplyText(stripOwnHistoryLaugh(text))
	key := strings.Map(func(char rune) rune {
		if unicode.IsSpace(char) || unicode.IsPunct(char) || unicode.IsSymbol(char) || unicode.Is(unicode.M, char) || unicode.Is(unicode.Cf, char) {
			return -1
		}
		return char
	}, text)
	if key == "" {
		return strings.TrimSpace(text) // 整句都是表情符号
	}
	return key
}

// transcriptReplyFragment 是一条气泡至少多长，才能凭「是那句回复的一段」认出来。
const transcriptReplyFragment = 4

// sameTranscriptReply 判断历史里的一条发言是不是那次回复，或拆开发出的其中一段。
func sameTranscriptReply(recorded, reply string) bool {
	a, b := transcriptReplyKey(recorded), transcriptReplyKey(reply)
	if a == b {
		return true
	}
	if len([]rune(a)) > len([]rune(b)) {
		a, b = b, a
	}
	return len([]rune(a)) >= transcriptReplyFragment && strings.Contains(b, a)
}

// transcriptFresh 是本轮新出现的记录。
type transcriptFresh struct {
	lines []transcriptLine
	// settled 是不写进时间线、但要记成已出现的行：本轮补录的，和已按缓存正文写过的回复。
	// 不记的话之后每轮都会再出现一次。
	settled []transcriptLine
	updates []string
	replied []string
	// connected 表示窗口里还有上一轮见过的消息。
	connected bool
}

// transcriptFreshLines 跳过窗口开头未展示的旧记录。已出现过的消息按原始身份识别，
// 迟到的记录和更新只能补充背景，不能越过上一轮的时间重新成为最近消息。
func transcriptFreshLines(recent []transcriptLine, previous *transcriptTurn, lastText string) transcriptFresh {
	fresh := transcriptFresh{replied: slices.Clone(previous.replied)}
	start := slices.IndexFunc(recent, func(line transcriptLine) bool {
		return previous.sources[line.key] != "" || previous.seen[line.text] || previous.ids[transcriptLineID(line.text)] || previous.lastIDs[line.key] ||
			slices.ContainsFunc(previous.pending, line.sameMessage)
	})
	fresh.connected = start >= 0
	for _, line := range recent[max(0, start):] {
		id := transcriptLineID(line.text)
		old, seen := previous.sources[line.key]
		if seen || previous.lastIDs[line.key] || previous.lastIDs[id] {
			full := id != "" && strings.Contains(lastText, replyMarkerFor(id))
			// 已经写着描述的不用再补，除非现在引用了它、要给全文。
			described := strings.Contains(old, "</image>") && !strings.Contains(old, historyImageDescriptionPending)
			if update := transcriptImageUpdate(line.text, id, old, full); update != "" && (full || !described) {
				fresh.updates = append(fresh.updates, update)
			} else if text := transcriptCollapseQuote(line.text, previous.ids); seen && old != line.text && !sameTranscriptBody(transcriptCollapseQuote(old, previous.ids), text, described) {
				// 引用的原消息已在上下文里时只比本条正文，引用块里的描述补上不算内容更新。
				if !full {
					text = transcriptMediaPreview(text, id)
				}
				fresh.updates = append(fresh.updates, "早前消息的内容更新：\n"+text)
			}
			continue
		}
		if (line.key == "" || previous.sources == nil) && previous.seen[line.text] {
			continue
		}
		if line.own != "" {
			if index := slices.IndexFunc(fresh.replied, func(reply string) bool { return sameTranscriptReply(line.own, reply) }); index >= 0 {
				// 整句对上就算认领完，以后再说同一句是新的一条。
				if transcriptReplyKey(line.own) == transcriptReplyKey(fresh.replied[index]) {
					fresh.replied = slices.Delete(fresh.replied, index, index+1)
				}
				fresh.settled = append(fresh.settled, line)
				continue
			}
		}
		if line.at > 0 && line.at < previous.latest {
			fresh.settled = append(fresh.settled, line)
			fresh.updates = append(fresh.updates, "早前消息补录：\n"+line.text)
			continue
		}
		fresh.lines = append(fresh.lines, line)
	}
	return fresh
}

// sameTranscriptBody 比两行的正文。described 表示图片描述已经给过，换一种说法不算更新。
func sameTranscriptBody(old, text string, described bool) bool {
	old, text = transcriptBody(old), transcriptBody(text)
	if described {
		old = transcriptImagePattern.ReplaceAllString(old, "<image message_id=$1/>")
		text = transcriptImagePattern.ReplaceAllString(text, "<image message_id=$1/>")
	}
	return old == text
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

// transcriptEarlierRecallFresh 去掉召回块里已经在上下文里的消息（累积的聊天记录、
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
