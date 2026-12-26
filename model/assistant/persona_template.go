// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"slices"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// personaChatStyleHeading 是 SOUL.md 里写闲聊口吻的二级标题。这一节不放在系统提示词
// 开头，而是每次请求时接在最末尾（见 chatStyleTailMessage）：人设在三万 token 请求的
// 最前面，离作答位置太远，句长和口癖拉不回来；2026-12-19 用线上同一模型回放 14 轮
// 群聊，同一段口吻放在开头时每条中位数 19 字、带 www 三成，挪到末尾后 14 字、不到一成，
// 长回答仍按人设展开。
const personaChatStyleHeading = "## 闲聊口吻"

// Expand the supported literal at request time; stored personas stay reusable.
// Unknown tokens and inserted names are never recursively evaluated.
// Leading Markdown H1 titles (e.g. "# 内置默认", used as SOUL.md file/library
// titles) are stripped before sending to the model.
func (cfg BotConfig) personaPrompt() string {
	text := stripLeadingPersonaTitle(cfg.SystemPrompt)
	text = expandPersonaOwner(text, strings.TrimSpace(cfg.OwnerID))
	return strings.ReplaceAll(text, "{{name}}", NormalizeProfileName(cfg.Name))
}

// expandPersonaOwner 把 {{owner}} 换成配置里的主人账号：怎么称呼、怎么对待这个账号由人设
// 自己写，运行时提示里不再说「主人」。发给模型前隐私代理会把账号换成和聊天记录一致的别名
// （主人账号每轮都登记进别名表）。没配主人时整行去掉，免得留下没对象的句子。
func expandPersonaOwner(text, owner string) string {
	if !strings.Contains(text, personaOwnerToken) {
		return text
	}
	if owner != "" {
		return strings.ReplaceAll(text, personaOwnerToken, owner)
	}
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !strings.Contains(line, personaOwnerToken) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

const personaOwnerToken = "{{owner}}"

// 旧版迁移把头像规则写进了人设。主聊天只跳过旧版补的原句，保留用户改写和存档。
const legacySelfAppearanceLine = `- 没有特别说明时，你的形象和你的头像一样，画你自己时 image 的 avatars 带上 {"type":"bot"}。`

func (cfg BotConfig) chatPersonaParts() (string, string) {
	text := cfg.personaPrompt()
	if strings.Contains(text, legacySelfAppearanceLine) {
		lines := slices.DeleteFunc(strings.Split(text, "\n"), func(line string) bool {
			return strings.TrimSpace(line) == legacySelfAppearanceLine
		})
		text = strings.Join(lines, "\n")
	}
	return splitPersonaChatStyle(text)
}

// personaHeadPrompt 是主聊天系统提示词开头的人设：去掉「## 闲聊口吻」一节，
// 那一节由 personaChatStyle 接到请求末尾。
func (cfg BotConfig) personaHeadPrompt() string {
	head, _ := cfg.chatPersonaParts()
	return head
}

// personaChatStyle 返回人设里「## 闲聊口吻」一节的正文，没写就是空。
func (cfg BotConfig) personaChatStyle() string {
	_, style := cfg.chatPersonaParts()
	return style
}

// splitPersonaChatStyle 把「## 闲聊口吻」一节（到下一个一、二级标题为止）从人设里拆出来。
// 标题必须独占一行；正文为空时当作没写，人设原样返回。
func splitPersonaChatStyle(text string) (head, style string) {
	lines := strings.Split(text, "\n")
	start := -1
	for index, line := range lines {
		if strings.TrimSpace(line) == personaChatStyleHeading {
			start = index
			break
		}
	}
	if start < 0 {
		return text, ""
	}
	end := len(lines)
	for index := start + 1; index < len(lines); index++ {
		trimmed := strings.TrimSpace(lines[index])
		if strings.HasPrefix(trimmed, "# ") || strings.HasPrefix(trimmed, "## ") {
			end = index
			break
		}
	}
	style = strings.TrimSpace(strings.Join(lines[start+1:end], "\n"))
	if style == "" {
		return text, ""
	}
	rest := append(append([]string(nil), lines[:start]...), lines[end:]...)
	return strings.TrimSpace(strings.Join(rest, "\n")), style
}

// chatStyleTailMessage 把闲聊口吻作为最后一条系统消息接在请求末尾，不进历史。
func chatStyleTailMessage(style string) llm.Message {
	return llm.Message{
		Role: llm.RoleSystem, Priority: llm.MessagePrioritySystem, TrailingSystem: true, Transient: true,
		Content: "<chat_style>\n" + style + "\n</chat_style>",
	}
}

// stripLeadingPersonaTitle 去掉 SOUL.md 开头用作人设库与文件导入名称的一级 Markdown
// 标题（例如「# 内置默认」及其后的空行），避免把给管理员看的模板名带进发给模型的系统提示词。
// 整份人设只有一行标题、去掉后没有正文时原样保留。
func stripLeadingPersonaTitle(text string) string {
	trimmed := strings.TrimLeft(text, " \t\r\n")
	if !strings.HasPrefix(trimmed, "# ") {
		return text
	}
	_, rest, found := strings.Cut(trimmed, "\n")
	if !found {
		return text
	}
	for {
		line, after, hasNL := strings.Cut(rest, "\n")
		if strings.TrimSpace(line) != "" {
			break
		}
		if !hasNL {
			return text
		}
		rest = after
	}
	return rest
}
