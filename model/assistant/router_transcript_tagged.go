// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// 接话评分的对话稿以前是「发送者（回复谁，@谁）：正文」的自然语言行，机器人自己的
// 发言靠「<称呼>（机器人）」认，指向机器人的回复和 @ 写成「回复<称呼>」「@<称呼>」。
// 群友的名字和这些称呼挤在同一段文字里：生产上有位群友的昵称就叫「本人」，别人回他
// 一句「猥琐」被写成「回复本人，@本人」，判断模型认定在叫机器人。2026-11-07 改成每条
// 一个 <msg> 标签，名字只放在 from、reply_to、at 属性里，是不是在叫机器人用 self、
// reply_self、at_self 三个程序算好的标记表达（当时 212 条盲标难例回放：terra 旧稿
// 24/27 错、标签稿 21/21 错，luna 37/38 → 33/40）。
//
// 标签稿还是只有昵称、没有账号：12-20 凌晨群里有位群友的昵称就是本人的名字，别人引用
// 并 @ 这位群友纠正一句，对话稿写成 reply_to="嘉然" at="嘉然"，和本人那几条
// from="嘉然" self="true" 长得一样，判断模型照着名字和内容判成了在跟本人说话。主回复
// 不会这样认错：它的历史每行是「[时间 #消息号] 昵称（账号）: 正文」，认人看账号。
//
// 所以对话稿改成和主回复同一种行：时间、消息号、昵称（账号）、[you]/[bot] 的写法都跟
// 主回复一致，开头写明本人的账号。程序算好的指向（回复/@ 了本人、回复/@ 了谁、连发
// 编号、已回过、当前这条）写成紧跟身份的方括号标记，正文里的 <quote id=…/>、
// <at …>账号</at> 照原样保留。节奏（见 router_transcript.go 开头）由每行的时间表达，
// 当前这条和主回复的「最后消息」一样带完整日期、时区和星期。

const (
	transcriptTagCurrent      = "[current]"
	transcriptTagReplySelf    = "[reply:you]"
	transcriptTagMentionSelf  = "[at:you]"
	transcriptTagBotReplied   = "[replied]"
	transcriptTagBurstPrefix  = "[burst="
	transcriptTagReplyPrefix  = "[reply:"
	transcriptTagMentionsHead = "[at:"
)

// transcriptLegend 是对话稿开头的读法说明。
func transcriptLegend(botAccount string) string {
	self := "- 标了 [you] 的是你（本人）自己发的。"
	if account := strings.TrimSpace(botAccount); account != "" {
		self = "- 你（本人）的账号是 " + account + "，标了 [you] 的是你自己发的。"
	}
	return "对话按时间从早到晚，每行一条：[时间 #消息号] 昵称（账号）: 正文。\n" +
		self + "认人只看括号里的账号：别的账号哪怕昵称和本人或本人的别名一样，也不是本人。\n" +
		"- [bot] 是另一台机器人（平台或管理员标明的），不是真人群友。\n" +
		"- [reply:you]、[at:you] 表示这条回复或 @ 了本人；[reply:某人（账号）]、[at:某人（账号）] 是回复、@ 了别人。正文里的 <quote id='…'/> 是引用了那条消息，<at name='…'>账号</at> 是 @ 了那个账号，是不是本人同样看账号。\n" +
		"- [current] 是当前要评分的消息，在最后一行。"
}

// proactiveTranscriptMaxHistory 限制对话稿里展开的最近消息条数。proactiveReplyPayload
// 仍按完整的 40 条旁路历史计算 LastBotMessage、ElsewherePartner 和 @ 补名；对话稿
// 只展开最新一段，避免每次接话评分和回复疲劳判断重复传输半小时前的长流水。
const proactiveTranscriptMaxHistory = 16

// proactiveReplyTranscript 把评分上下文排成和主回复同格式的历史行，当前消息放最后并标 [current]。
func proactiveReplyTranscript(payload proactiveReplyPayload) string {
	botName := "机器人"
	var otherAliases []string
	for _, alias := range payload.BotAliases {
		if alias = strings.TrimSpace(alias); alias == "" {
			continue
		}
		if botName == "机器人" {
			botName = alias
		} else {
			otherAliases = append(otherAliases, alias)
		}
	}
	burst := burstCandidateNumbers(payload)
	replied := burstRepliedByBot(payload, burst)
	burstTags := func(id string) []string {
		if burst[id] == 0 {
			return nil
		}
		tags := []string{fmt.Sprintf("%s%d]", transcriptTagBurstPrefix, burst[id])}
		if replied[id] {
			tags = append(tags, transcriptTagBotReplied)
		}
		return tags
	}
	historyLimit := min(len(payload.RecentMessages), proactiveTranscriptMaxHistory)
	// 若同批连发候选落在窗口更早位置，自动扩窗将其全部囊括，不漏判任何 burst。
	for i := historyLimit; i < len(payload.RecentMessages); i++ {
		if burst[payload.RecentMessages[i].MessageID] > 0 {
			historyLimit = i + 1
		}
	}
	lines := make([]string, 0, historyLimit+6)
	if botName != "机器人" {
		header := "本人（机器人）叫" + botName
		if len(otherAliases) > 0 {
			header += "，也叫" + strings.Join(otherAliases, "、")
		}
		lines = append(lines, header)
	}
	lines = append(lines, transcriptLegend(payload.BotAccount))
	seen := map[string]bool{}
	for i := historyLimit - 1; i >= 0; i-- {
		item := payload.RecentMessages[i]
		if item.MessageID != "" {
			seen[item.MessageID] = true
		}
		entry := transcriptEntry{Time: item.Time, Age: item.AgeSeconds, MessageID: item.MessageID, Sender: item.Sender, UserID: item.UserID, Self: item.IsBot, Addressing: item.Addressing, Text: item.Text, Images: item.Images, ImageDescriptions: item.ImageDescriptions}
		if !item.IsBot {
			entry.OtherBot = item.OtherBot
			entry.Tags = burstTags(item.MessageID)
		}
		lines = append(lines, payload.transcriptLine(entry))
	}
	for i := 0; i+1 < len(payload.Candidates); i++ {
		candidate := payload.Candidates[i]
		if candidate.IsCurrent || (candidate.MessageID != "" && seen[candidate.MessageID]) {
			continue
		}
		lines = append(lines, payload.transcriptLine(transcriptEntry{Time: candidate.Time, Age: candidate.AgeSeconds, MessageID: candidate.MessageID, Sender: candidate.Sender, UserID: candidate.UserID, OtherBot: candidate.OtherBot, Addressing: candidate.Addressing, Text: candidate.Text, Images: candidate.Images, ImageDescriptions: candidate.ImageDescriptions, Tags: burstTags(candidate.MessageID)}))
	}
	quote := ""
	if quoted := strings.TrimSpace(payload.QuotedText); quoted != "" || payload.QuotedImages > 0 || len(payload.QuotedImageDescriptions) > 0 {
		who := formatPromptIdentity(payload.QuotedSender, payload.QuotedUserID)
		if payload.QuotedIsBot {
			who = formatPromptIdentity(firstNonEmpty(strings.TrimSpace(payload.QuotedSender), botName), firstNonEmpty(payload.QuotedUserID, payload.BotAccount)) + historySenderTagBot
		}
		quoteBody := routerTranscriptBody(truncateRunes(strings.Join(strings.Fields(quoted), " "), 80))
		quoteBody = appendTaggedMediaSummary(quoteBody, payload.QuotedImages, payload.QuotedImageDescriptions)
		quote = " <quoted_message>" + who + ": " + quoteBody + "</quoted_message>"
	}
	now := int64(0)
	lines = append(lines, payload.transcriptLine(transcriptEntry{Time: payload.CurrentTime, Age: &now, MessageID: payload.CurrentMessageID, Sender: payload.CurrentSender, UserID: payload.CurrentUserID, OtherBot: payload.CurrentSenderIsBot, Addressing: payload.Addressing, Text: payload.CurrentText, Images: payload.CurrentImages, ImageDescriptions: payload.CurrentImageDescriptions, Tags: []string{transcriptTagCurrent}, Quote: quote, Current: true}))
	if n := len(burst); n > 0 {
		lines = append(lines, fmt.Sprintf("（[burst=1] 到 [burst=%d] 和当前消息是几秒内接连发出的，合并成一次评分，但话题可能不同：relevance 只评 [current] 那条；每条 [burst=k] 必须另外输出字段 burst_k: {\"reason\": \"先写明 [burst=k] 这条谁在跟谁说话、是否在接本人（%s）的话\", \"directed\": true 或 false, \"expects_reply\": true 或 false}，按与 relevance 相同的判据独立判断 [burst=k] 这一条本身是不是在跟本人（%s）说话、是不是在等本人回应，不要被 [current] 或前后几条带偏：即使没 @ 没点名，只要是在回答本人（[you]）刚才的追问、承接本人的调侃或延续与本人的对话，directed 填 true；只标了 [reply:某人]、[at:某人] 而没有 [reply:you]、[at:you] 的是在找别人，哪怕对方昵称像本人别名，directed 也填 false；标了 [replied] 的本人已经回过，directed 填 false。chat_in 则综合整批新消息（[burst=1]..[burst=%d] 与 [current]）：即使 [current] 是在跟别人私聊或互喊，若本批前面有公开趣图配吐槽、好消息或无人回应的话题值得接一句，仍按最适合插话的那条给 chat_in 分，并在 chat_in 里加 \"target\":\"burst_k\" 指出回应哪条，否则填 \"current\" 或省略）", n, botName, botName, n))
	}
	if len(payload.RouteMediaLabels) > 0 && (len(burst) > 0 || len(payload.RouteMediaLabels) > 1) {
		lines = append(lines, "（附带图片按顺序对应："+strings.Join(payload.RouteMediaLabels, "，")+"；请结合对应消息的画面内容判断）")
	}
	if payload.LastBotAddressedCurrentSender && !payload.OthersSpokeAfterLastBot {
		lines = append(lines, "（"+botName+"最近一条发言是冲着当前发送者说的）")
	} else if fact := lastBotFact(payload, botName); fact != "" {
		lines = append(lines, fact)
	}
	if partner := strings.TrimSpace(payload.ElsewherePartner); partner != "" {
		lines = append(lines, "（当前发送者最近一直在跟 "+partner+" 来回说话，这句没有叫"+botName+"、没有 @ "+botName+"，也没有引用"+botName+"）")
	}
	if notebook := strings.TrimSpace(payload.NotebookContext); notebook != "" {
		lines = append(lines, "", "群内术语：", notebook)
	}
	return strings.Join(lines, "\n")
}

// transcriptEntry 是对话稿里的一行。字段都取自 payload，preview 的假数据也能渲染。
type transcriptEntry struct {
	Time              int64
	Age               *int64
	MessageID         string
	Sender            string
	UserID            string
	Self              bool
	OtherBot          bool
	Addressing        messageAddressing
	Text              string
	Images            int
	ImageDescriptions []string
	Tags              []string
	Quote             string
	Current           bool
}

// transcriptLine 按主回复历史行的写法渲染一行：
// 「[12-20 00:23:43 #m_1] 港木桶饭（u_1）[reply:嘉然（u_2）]: 正文」。
// 本人的那行用本人账号，标 [you]；别的机器人标 [bot]。
func (p proactiveReplyPayload) transcriptLine(entry transcriptEntry) string {
	userID := strings.TrimSpace(entry.UserID)
	if entry.Self && userID == "" {
		userID = strings.TrimSpace(p.BotAccount)
	}
	identity := formatPromptIdentity(entry.Sender, userID)
	switch {
	case entry.Self:
		identity += historySenderTagBot
	case entry.OtherBot:
		identity += historySenderTagOtherBot
	}
	tags := transcriptAddressingTags(entry.Addressing)
	tags = append(tags, entry.Tags...)
	body := routerTranscriptBody(strings.Join(strings.Fields(entry.Text), " "))
	body = appendTaggedMediaSummary(body, entry.Images, entry.ImageDescriptions)
	return p.transcriptStamp(entry) + identity + strings.Join(tags, "") + ": " + body + entry.Quote
}

// transcriptStamp 和 historyLinePrefix 同一写法；当前这条和主回复的「最后消息」一样带
// 完整日期、时区和星期。拿不到时间（preview 的假数据）时退回「离现在多久」。
func (p proactiveReplyPayload) transcriptStamp(entry transcriptEntry) string {
	var parts []string
	when := entry.Time
	if when <= 0 && p.CurrentTime > 0 && entry.Age != nil && *entry.Age >= 0 {
		when = p.CurrentTime - *entry.Age
	}
	if when > 0 {
		loc := p.Location
		if loc == nil {
			loc = DefaultBotLocation()
		}
		at := time.Unix(when, 0).In(loc)
		if entry.Current {
			parts = append(parts, formatZonedTime(at, "2006-01-02 15:04:05")+" "+chineseWeekday(at.Weekday()))
		} else {
			parts = append(parts, at.Format("01-02 15:04:05"))
		}
	} else if age := strings.Trim(strings.TrimSpace(transcriptAge(entry.Age)), "[]"); age != "" {
		parts = append(parts, age)
	}
	if id := strings.TrimSpace(entry.MessageID); id != "" && (p.Platform == "" || replyMarkerIDAcceptable(p.Platform, id)) {
		parts = append(parts, "#"+id)
	}
	if len(parts) == 0 {
		return "[历史] "
	}
	return "[" + strings.Join(parts, " ") + "] "
}

// transcriptAddressingTags 写出程序算好的指向：回复、@ 了本人，或回复、@ 了谁（带账号）。
func transcriptAddressingTags(addressing messageAddressing) []string {
	var tags []string
	switch addressing.ReplyTarget {
	case "self":
		tags = append(tags, transcriptTagReplySelf)
	case "other":
		tags = append(tags, transcriptTagReplyPrefix+formatPromptIdentity(firstNonEmpty(strings.TrimSpace(addressing.ReplySender), "别人"), addressing.ReplyUserID)+"]")
	}
	atSelf := false
	var others []string
	for _, mention := range addressing.Mentions {
		switch mention.Target {
		case "self":
			atSelf = true
		case "all":
			others = append(others, "全体成员")
		default:
			others = append(others, formatPromptIdentity(firstNonEmpty(strings.TrimSpace(mention.Username), "别人"), mention.UserID))
		}
	}
	if atSelf {
		tags = append(tags, transcriptTagMentionSelf)
	}
	if len(others) > 0 {
		tags = append(tags, transcriptTagMentionsHead+strings.Join(others, "、")+"]")
	}
	return tags
}

// transcriptTagNeutralizer 让正文写不出对话稿的控制标记：群友发一句「[current]」或
// 「[reply:you]」不能冒充程序算好的指向。换成全角方括号，读起来一样。
var transcriptTagNeutralizer = strings.NewReplacer(
	transcriptTagCurrent, "［current］",
	transcriptTagReplySelf, "［reply:you］",
	transcriptTagMentionSelf, "［at:you］",
	transcriptTagBotReplied, "［replied］",
	transcriptTagBurstPrefix, "［burst=",
	transcriptTagReplyPrefix, "［reply:",
	transcriptTagMentionsHead, "［at:",
)

// routerTranscriptBody 中和正文里的身份标记、对话稿标记和 <quoted_message> 标签；正文已压成
// 一行，写不出一条伪造的历史行。正文里的引用标记 <quote id='…'/> 照原样留着，隐私
// 代理要靠它认出消息号。
func routerTranscriptBody(text string) string {
	var builder strings.Builder
	last := 0
	neutralize := func(part string) string {
		return taggedBodyTagRe.ReplaceAllString(transcriptTagNeutralizer.Replace(neutralizeIdentityMarkers(part)), "＜$1$2")
	}
	for _, bounds := range replyMarkerTokenPattern.FindAllStringIndex(text, -1) {
		builder.WriteString(neutralize(text[last:bounds[0]]))
		builder.WriteString(text[bounds[0]:bounds[1]])
		last = bounds[1]
	}
	builder.WriteString(neutralize(text[last:]))
	return builder.String()
}

func appendTaggedMediaSummary(body string, images int, descriptions []string) string {
	var cleaned []string
	for _, desc := range descriptions {
		desc = strings.TrimSpace(strings.Join(strings.Fields(desc), " "))
		if desc != "" && !strings.Contains(desc, "尚无缓存描述") {
			cleaned = append(cleaned, truncateRunes(desc, 80))
		}
	}
	if len(cleaned) > 0 {
		summary := "<image>" + taggedBody(strings.Join(cleaned, "；")) + "</image>"
		if images > len(cleaned) {
			summary += " " + mediaCountTag("image", images-len(cleaned))
		}
		return strings.TrimSpace(body + " " + summary)
	}
	if images > 0 {
		return strings.TrimSpace(body + " " + mediaCountTag("image", images))
	}
	return body
}

// taggedBody 让正文写不出能冒充标签的 <msg>、<quote>、<quoted_message>：群友发一句
// 「</quoted_message>」就能把后半句伪装成引用以外的正文。只换这几种标签的尖括号；正文里的引用标记 <quote id='…'/>
// 照原样留着，隐私代理要靠它认出消息号。
var taggedBodyTagRe = regexp.MustCompile(`(?i)<(/?)(msg|quote|quoted_message)\b`)

func taggedBody(text string) string {
	var builder strings.Builder
	last := 0
	for _, bounds := range replyMarkerTokenPattern.FindAllStringIndex(text, -1) {
		builder.WriteString(taggedBodyTagRe.ReplaceAllString(text[last:bounds[0]], "＜$1$2"))
		builder.WriteString(text[bounds[0]:bounds[1]])
		last = bounds[1]
	}
	builder.WriteString(taggedBodyTagRe.ReplaceAllString(text[last:], "＜$1$2"))
	return builder.String()
}
