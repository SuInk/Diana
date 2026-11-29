// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"time"
)

// 同一个人连着发两条、机器人答两遍的问题。
//
// 「内容是什么？」后面紧跟一个「@Diana」，是很常见的说法——第二条只是把机器人叫
// 过来，不是新问题。但两条各自触发一轮回复，而回复的生成是并发的（投递才串行，
// 见 replyBatchGate），所以第二轮开跑时第一轮的答案还没写进历史：两轮看到的输入
// 一模一样，于是把同一件事完整答了两遍。
//
// 修法不是把第二轮掐掉——第二条有时确实带了新信息，掐掉就成了「问了不理」。这里
// 尚未答完时，重复请求并入正在生成的答案；已经答完后再次提问，则重新理解诉求。
// 不能把「这件事答过」一律当成「当前用户已经满意」，否则不满意后再问会被压成确认。
//
// 只按「会话 + 发言人」计，不按会话：群里两个人先后问不同的问题，本来就该各答各的。

const (
	// 各阶段共用回答前后这条边界，避免生成器愿意重答、路由或审核却当复读丢掉。
	replyAfterAnswerRule = "未答完的同问可合并；答案已发后同一人再问、质疑或换问，须重审上条是否答错、答偏或只在玩梗并直接重答（勿敷衍「答过了」），纯重复投递、催促或确认收尾不算。"

	// consecutiveReplyWindow 是「算作连着说」的时间窗。
	//
	// 取 45 秒：补一个 @、把话说完整、贴个链接补充，都发生在这个尺度上；再长就会
	// 把「过一分钟想起来又问一句」也算进去，那是新问题，不该被要求从简。
	consecutiveReplyWindow = 45 * time.Second

	// consecutiveReplyExcerptRunes 是上一轮答案带进提示词的长度。
	//
	// 只带开头：目的是让模型认出「这件事我答过」，不是让它重读一遍全文。带全文
	// 既费预算，又会诱导它照着改写一遍——那正是要避免的结果。
	consecutiveReplyExcerptRunes = 120
)

// replyTurnRecord 是一次回复轮次的痕迹。
type replyTurnRecord struct {
	startedAt time.Time
	// finishedAt 为零表示这一轮还在生成中。并发的第二轮看到的正是这种状态。
	finishedAt time.Time
	reply      string
	// triggerMessageID / mergedTriggerIDs / sentMessageIDs 用来核对同一个人紧接着发来的
	// 下一条如果带了显式引用，到底是在追问这一轮，还是点回了更早的一条消息。
	triggerMessageID string
	mergedTriggerIDs []string
	sentMessageIDs   []string
}

// inFlight 判断这一轮是不是还没答完。
func (t replyTurnRecord) inFlight() bool { return t.finishedAt.IsZero() }

// consecutiveReplyKey 把痕迹绑到「会话 + 发言人」。取不到任一半就不记：那会退回
// 一个人人都命中的公共桶，反而让不相干的两个人互相压制。
func consecutiveReplyKey(event MessageEvent) string {
	session := strings.TrimSpace(sessionKey(event))
	userID := strings.TrimSpace(event.UserID)
	if session == "" || userID == "" {
		return ""
	}
	return session + "\x00" + userID
}

// beginReplyTurn 登记这一轮开始，并返回同一个人上一轮的痕迹。
//
// 返回的 ok 只在「上一轮落在时间窗内」时为真。过期痕迹顺手清掉：一个热闹的群
// 会留下很多把键，只在被读到时才删的话，不再开口的人会一直挂着。
func (r *Runtime) beginReplyTurn(event MessageEvent, now time.Time) (replyTurnRecord, bool) {
	key := consecutiveReplyKey(event)
	if key == "" || r == nil {
		return replyTurnRecord{}, false
	}
	r.replyTurnMu.Lock()
	defer r.replyTurnMu.Unlock()
	if r.replyTurns == nil {
		r.replyTurns = map[string]replyTurnRecord{}
	}
	for existing, record := range r.replyTurns {
		if now.Sub(record.startedAt) > consecutiveReplyWindow {
			delete(r.replyTurns, existing)
		}
	}
	previous, found := r.replyTurns[key]
	r.replyTurns[key] = replyTurnRecord{
		startedAt:        now,
		triggerMessageID: strings.TrimSpace(event.MessageID),
	}
	if !found || now.Sub(previous.startedAt) > consecutiveReplyWindow {
		return replyTurnRecord{}, false
	}
	return previous, true
}

// finishReplyTurn 记下这一轮实际说了什么，以及本轮实际发出的消息 ID。
//
// 只记有正文的：空回复说明这一轮最后没开口（被拦下、或只发了媒体），把它当成
// 「刚答过」会让下一条消息被无故要求从简。
func (r *Runtime) finishReplyTurn(event MessageEvent, reply string, now time.Time, sentMessageIDs ...string) {
	key := consecutiveReplyKey(event)
	if key == "" || r == nil || strings.TrimSpace(reply) == "" {
		return
	}
	triggerID := strings.TrimSpace(event.MessageID)
	r.replyTurnMu.Lock()
	defer r.replyTurnMu.Unlock()
	if r.replyTurns == nil {
		return
	}
	record, ok := r.replyTurns[key]
	if !ok {
		return
	}
	if record.triggerMessageID != "" && triggerID != "" && record.triggerMessageID != triggerID {
		return
	}
	record.finishedAt = now
	record.reply = strings.TrimSpace(reply)
	record.sentMessageIDs = dedupeTrimmedIDs(sentMessageIDs)
	if len(event.replyQuoteCandidates) > 0 {
		merged := make([]string, 0, len(event.replyQuoteCandidates))
		for _, candidate := range event.replyQuoteCandidates {
			if id := strings.TrimSpace(candidate.MessageID); id != "" && id != triggerID {
				merged = append(merged, id)
			}
		}
		record.mergedTriggerIDs = dedupeTrimmedIDs(merged)
	}
	r.replyTurns[key] = record
}

func dedupeTrimmedIDs(ids []string) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// explicitQuotedMessageID 返回这条消息里用户显式点击引用的原消息 ID。
// 语义指代（event.Quoted.Semantic）是运行时推断的，不算用户显式点击的引用。
func explicitQuotedMessageID(event MessageEvent) string {
	if event.Quoted != nil && !event.Quoted.Semantic {
		if id := strings.TrimSpace(event.Quoted.MessageID); id != "" {
			return id
		}
	}
	if ids := replyReferenceIDs(event.Segments); len(ids) > 0 {
		return strings.TrimSpace(ids[0])
	}
	return ""
}

// quotesDifferentMessageThanPreviousTurn 判断当前消息是否显式引用了「上一轮之外」
// 的另一条消息（例如点回更早的一条机器人发言、或引用了别人的消息）。
func quotesDifferentMessageThanPreviousTurn(previous replyTurnRecord, event MessageEvent) bool {
	quotedID := explicitQuotedMessageID(event)
	if quotedID == "" {
		return false
	}
	if previous.triggerMessageID != "" && quotedID == previous.triggerMessageID {
		return false
	}
	for _, id := range previous.mergedTriggerIDs {
		if quotedID == id {
			return false
		}
	}
	if previous.inFlight() {
		if previous.triggerMessageID != "" {
			return true
		}
		if event.Quoted != nil && !event.Quoted.Semantic {
			if group := strings.TrimSpace(event.Quoted.GroupID); group != "" && strings.TrimSpace(event.GroupID) != "" && group != strings.TrimSpace(event.GroupID) {
				return true
			}
			if quotedUser := strings.TrimSpace(event.Quoted.UserID); quotedUser != "" && strings.TrimSpace(event.UserID) != "" && quotedUser != strings.TrimSpace(event.UserID) {
				return true
			}
		}
		return false
	}
	for _, id := range previous.sentMessageIDs {
		if quotedID == id {
			return false
		}
	}
	if len(previous.sentMessageIDs) > 0 {
		return true
	}
	if event.Quoted != nil && !event.Quoted.Semantic {
		if group := strings.TrimSpace(event.Quoted.GroupID); group != "" && strings.TrimSpace(event.GroupID) != "" && group != strings.TrimSpace(event.GroupID) {
			return true
		}
		quotedUser := strings.TrimSpace(event.Quoted.UserID)
		botID := strings.TrimSpace(event.SelfID)
		senderID := strings.TrimSpace(event.UserID)
		if quotedUser != "" && botID != "" && quotedUser != botID && quotedUser != senderID {
			return true
		}
	}
	return false
}

// consecutiveReplyContext 把「刚答过同一个人」写成提示词段落。arrivedAt 是这条
// 消息到达的时间：早于上一条答案发出，说明对方是在答案出来前补的这句，上一条
// 答案没看到它（连发补充不打断生成，没赶上的补充交回来单独一轮），不能当成看了
// 答案以后的追问。
//
// 如果当前消息显式引用了「上一轮之外」的另一条消息（比如点回更早的一条回复），
// 则明确提醒模型以被引用消息为对象作答，不要顺着刚发出的上一条回复答偏。
func consecutiveReplyContext(previous replyTurnRecord, event MessageEvent, arrivedAt time.Time) string {
	var builder strings.Builder
	builder.WriteString("【同一个人的连续消息】\n")
	if quotesDifferentMessageThanPreviousTurn(previous, event) {
		if previous.inFlight() {
			builder.WriteString("这个人刚刚还发过另一条你正在处理的消息，但当前这条显式引用了别的消息，不是对正在处理那条的补充。请以当前消息显式引用的那条消息为对象作答，不要混入正在处理的另一件事。")
			return builder.String()
		}
		// 这里刻意不重复上一条回复的正文摘录：339217 现网回放表明，把刚才那条无关回复再贴一遍
		// 会把低思考模型重新拉回旧话题；直接指明「当前消息显式引用了另一条消息」即可 3/3 命中引用对象。
		builder.WriteString("虽然你刚刚回过这个人的上一条消息，但当前这条显式引用了另一条消息，不是在追问或回应刚发出的那一条。请直接针对当前消息显式引用的那条消息作答，不要顺着上一条回复的话题答偏。")
		return builder.String()
	}
	if !previous.inFlight() && !arrivedAt.IsZero() && arrivedAt.Before(previous.finishedAt) {
		builder.WriteString("这条是对方在你回答上一条之前补的，你那条回复生成时没看到它，现在已经发出去了")
		if excerpt := truncateReplyExcerpt(previous.reply, consecutiveReplyExcerptRunes); excerpt != "" {
			builder.WriteString("，说的是：")
			builder.WriteString(excerpt)
		}
		builder.WriteString("。")
		builder.WriteString("\n对方还没看到那条回复时说的这句，不是看完以后的追问或反驳。那条回复已经顾及这句（只是补个 @、催一下、重复一遍，或者答案里已经有了）就不用再回，选择静默；这句带来新的条件、纠正或问题时，只回应新增的部分，接着上一条往下说，不要把上一条重说一遍，也不要为上一条没看到它道歉。")
		return builder.String()
	}
	if previous.inFlight() {
		// 并发的那一路：答案还没生成完，只能告诉它「正在答」。
		builder.WriteString("这个人上一条消息你正在回答，那条回复马上就会发出去。")
		builder.WriteString("\n这条多半是同一件事的补充，或者只是补一个 @、把话说完整。")
		builder.WriteString("正在生成的答案与这条消息合并回复，已经纳入的内容不要再说一遍；新增条件和纠正则更新同一份答案。")
	} else {
		builder.WriteString("你刚刚已经回答过这个人的上一条消息")
		if excerpt := truncateReplyExcerpt(previous.reply, consecutiveReplyExcerptRunes); excerpt != "" {
			builder.WriteString("，说的是：")
			builder.WriteString(excerpt)
		}
		builder.WriteString("。")
		builder.WriteString("\n上一条答案已发出。这条如果仍在提问、反驳或质疑，应按未解决的问题重新审视并作答：上一条确实错了就改，没错就坚持并讲清理由，不要顺势认错；重答需要的内容可以重复，不要压成一句确认或沿用上一条的玩笑。")
	}
	builder.WriteString("确实是另一件事时照常正常回答。")
	return builder.String()
}

// messageSentAt 取这条消息最早的可信时间：进程内记下的到达时间，或平台给的发送
// 时间（秒级）。交回队列重排后到达记录可能是重排那一刻，平台时间不会变；秒级
// 截断最多把答案发出后一秒内的消息算成发出前，那么短的时间对方也来不及看答案。
func (r *Runtime) messageSentAt(event MessageEvent) time.Time {
	arrived := r.senderTurnArrivedAt(event, time.Time{})
	if event.Time > 0 {
		if sent := time.Unix(event.Time, 0); arrived.IsZero() || sent.Before(arrived) {
			return sent
		}
	}
	return arrived
}

// runningReplyContext 写给「同一个人前一条还没回完」的那一轮。
func runningReplyContext(note string, quotedDifferent bool) string {
	if quotedDifferent {
		return "【同一个人的上一条还在处理】\n这个人上一条消息你还在处理，" + note + "，做完会由那一轮把结果发出去。" +
			"\n但当前这条显式引用了另一条消息，不是在催上一条；请以当前消息显式引用的那条消息为对象正常作答，不要替还在处理的那一轮回答。"
	}
	return "【同一个人的上一条还在处理】\n这个人上一条消息你还在处理，" + note + "，做完会由那一轮把结果发出去。" +
		"\n这条如果是在催、问你在不在、怎么不说话，或者把同一个问题再问一遍：根据实际进度简短回答，不要自己回答那个问题，也不要重新去查。" +
		"这条如果是另一件事，照常回答它。"
}

// truncateReplyExcerpt 取回复开头的一段，压成一行。
func truncateReplyExcerpt(reply string, limit int) string {
	text := strings.Join(strings.Fields(reply), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return strings.TrimSpace(string(runes[:limit])) + "…"
}
