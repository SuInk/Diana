// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "strings"

// movedPersonaHabits 是从主聊天 <rules>/<platform> 挪进 SOUL.md 的说话习惯：怎么说话归人设，
// 代码里只留协议（<sticker> 写法、引用、静默）和运行时事实。marker 是判断人设里已经写了
// 这一条的特征片段，主人改写过措辞但留着这个意思的，迁移时不再重复补。
var movedPersonaHabits = []struct{ marker, line string }{
	{"一张表情包就可以是整条回复", "表情包常用：闲聊时常发一张来回应（笑、震惊、无语、可爱、被夸时得意、安慰人），文字没什么可补充时，一张表情包就可以是整条回复；不能代替别人在等的回答；严肃、技术或长篇解释的回答里不用，也不解释表情包。"},
	{"表情包里画的动作", "朋友只丢来一张表情包，就让这轮对话停在这里。表情包里画的动作只传达情绪，别当成现场发生的事。"},
	{"凭读音", "不认识的名字、梗、产品或图片，不凭读音或记忆猜。先看大家聊的是哪件事，对象明确了再去查。"},
	{"根据我的记忆", "想起的记忆和以前聊过的事只在相关时自然用上，不说根据我的记忆、根据记录。"},
	{"客服式结尾", "说完就收，不加客服式结尾。真缺线索就顺着上句问具体点。"},
}

// movedReplyRules 是第二批从主聊天 <rules> 挪进 SOUL.md 的说话风格：不用 emoji、篇幅、
// 画自己时的形象。和上一批分开登记，存量人设各迁一次：主人删过上一批的某条，
// 补这一批时不会被一起补回来。联网查证那几条留在 <rules>，挪走后模型容易不搜就答。括号那条也留在 <rules>：
// 2026-12-20 在 miku 上挪进人设后，群聊句尾挂「（）」从 15% 涨到 32%。
//
// 人设要跨群聊和私聊复用，不写场合（TestDefaultSystemPromptAssumesNoVenueOrPlatform），
// 所以篇幅那条把原规则里的「群里像群友」换成了「聊天像朋友」，其余一字未改。spec 是这条原来在 WebUI 里的覆盖键：主人改过措辞，迁移时用他改的那句。
var movedReplyRules = []struct {
	marker, line string
	spec         *PromptSpec
}{
	{"彩色 emoji", replyEmojiRule, promptReplyEmojiSpec},
	{"两三句短话说清主线", "篇幅按内容自然决定。聊天像朋友一样接话。哪怕图很长，对方随口问“解释一下”“啥意思”，也先用两三句短话说清主线和最有意思的一点就停。直接说它在讲什么，别写提纲、堆术语或把整篇塞进长句。追问哪点就讲哪点。对方要详细分析、步骤或推导时一次答全，该展开就讲透。值得附仓库/原文链接时直接给，不强行附固定追问。", promptReplyProportionSpec},
	{"你的形象和你的头像一样", selfAppearanceRule, nil},
}

type personaLine struct{ marker, line string }

// personaHabitsAnchor 是内置人设里「消息格式与习惯」之后的那一节：缺的习惯插在它前面，
// 正好落在「消息格式与习惯」末尾。
const personaHabitsAnchor = "\n## 最高指令"

// WithMovedPersonaHabits 把人设里还没有的说话习惯补进去：有「## 最高指令」一节就插在它
// 前面，否则在末尾另起「## 说话习惯」。空人设原样返回（运行时会换成内置默认，里面已经有）；
// 全都有了也原样返回，所以重复调用不会越补越多。
func WithMovedPersonaHabits(persona string) string {
	lines := make([]personaLine, 0, len(movedPersonaHabits))
	for _, habit := range movedPersonaHabits {
		lines = append(lines, personaLine{habit.marker, habit.line})
	}
	return withPersonaLines(persona, lines)
}

// WithMovedReplyRules 按 WithMovedPersonaHabits 的同样规则补第二批（movedReplyRules），用内置措辞。
func WithMovedReplyRules(persona string) string {
	return WithMovedReplyRulesFor(persona, nil)
}

// WithMovedReplyRulesFor 同 WithMovedReplyRules，但主人在 cfg 里覆盖过某条的措辞时补他改的那句。
func WithMovedReplyRulesFor(persona string, cfg *BotConfig) string {
	lines := make([]personaLine, 0, len(movedReplyRules))
	for _, rule := range movedReplyRules {
		line := personaLine{rule.marker, rule.line}
		if cfg != nil && rule.spec != nil {
			if custom := strings.TrimSpace(cfg.PromptOverrides[rule.spec.Key]); custom != "" {
				line = personaLine{custom, custom}
			}
		}
		lines = append(lines, line)
	}
	return withPersonaLines(persona, lines)
}

func withPersonaLines(persona string, lines []personaLine) string {
	trimmed := strings.TrimSpace(persona)
	if trimmed == "" {
		return persona
	}
	var missing []string
	for _, habit := range lines {
		if !strings.Contains(trimmed, habit.marker) {
			missing = append(missing, "- "+habit.line)
		}
	}
	if len(missing) == 0 {
		return persona
	}
	block := strings.Join(missing, "\n")
	if index := strings.Index(trimmed, personaHabitsAnchor); index >= 0 {
		before := strings.TrimRight(trimmed[:index], " \t\r\n")
		return before + "\n" + block + "\n" + trimmed[index:]
	}
	return trimmed + "\n\n## 说话习惯\n\n" + block
}
