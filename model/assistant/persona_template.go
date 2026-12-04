// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "strings"

// Expand the supported literal at request time; stored personas stay reusable.
// Unknown tokens and inserted names are never recursively evaluated.
// Leading Markdown H1 titles (e.g. "# 内置默认", used as SOUL.md file/library
// titles) are stripped before sending to the model.
func (cfg BotConfig) personaPrompt() string {
	text := stripLeadingPersonaTitle(cfg.SystemPrompt)
	return strings.ReplaceAll(text, "{{name}}", NormalizeProfileName(cfg.Name))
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
