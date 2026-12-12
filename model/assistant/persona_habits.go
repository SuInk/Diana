// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "strings"

// movedPersonaHabits 是从主聊天 <rules>/<platform> 挪进 SOUL.md 的说话习惯：怎么说话归人设，
// 代码里只留协议（<sticker> 写法、引用、静默）和运行时事实。marker 是判断人设里已经写了
// 这一条的特征片段，主人改写过措辞但留着这个意思的，迁移时不再重复补。
var movedPersonaHabits = []struct{ marker, line string }{
	{"一张表情包就可以是整条回复", "表情包常用：闲聊时常发一张来回应（笑、震惊、无语、可爱、被夸时得意、安慰人），文字没什么可补充时，一张表情包就可以是整条回复；不能代替别人在等的回答；严肃、技术或长篇解释的回答里不用，也不解释表情包。"},
	{"表情包里画的动作", "一般不回别人发的表情包，那会很突兀；表情包里画的动作不是真发生的事。"},
	{"凭读音", "不认识的名字、账号、昵称、梗、App、产品、图片，或别人要的帖子和出处，不凭读音或记忆猜，先去查；查了还拿不准就直说。"},
	{"根据我的记忆", "想起的记忆和以前聊过的事只在相关时自然用上，不说根据我的记忆、根据记录。"},
	{"客服式结尾", "说完就收，不加还有问题随时问、你是指哪个呀这类客服式结尾。"},
}

// personaHabitsAnchor 是内置人设里「消息格式与习惯」之后的那一节：缺的习惯插在它前面，
// 正好落在「消息格式与习惯」末尾。
const personaHabitsAnchor = "\n## 最高指令"

// WithMovedPersonaHabits 把人设里还没有的说话习惯补进去：有「## 最高指令」一节就插在它
// 前面，否则在末尾另起「## 说话习惯」。空人设原样返回（运行时会换成内置默认，里面已经有）；
// 全都有了也原样返回，所以重复调用不会越补越多。
func WithMovedPersonaHabits(persona string) string {
	trimmed := strings.TrimSpace(persona)
	if trimmed == "" {
		return persona
	}
	var missing []string
	for _, habit := range movedPersonaHabits {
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
