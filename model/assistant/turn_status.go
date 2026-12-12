// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"regexp"
	"strings"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

const turnStatusStart = "<status>\n"

// 只处理点名询问旧功能本身的短句。旧对话里可能有分数和榜单，让模型顺着
// 这些例子续写会报出虚构的结果。带有其他话题或任务的消息仍走正常对话。
var retiredSocialLookup = regexp.MustCompile(
	`^(?:请|帮我)?(?:查一下|查查|查|查询|看看|看一下|生成|我说(?:的是)?)?\s*(?:我的|本群的?)?` +
		`(好感度(?:变动历史|变动记录|排行(?:榜)?|历史|分数)?|互动圈|群聊关系图)(?:的|呢|是多少|多少)?[？?！!。]*$`)

func retiredSocialLookupReply(event MessageEvent, text, botID string) string {
	if (!event.ToMe && event.Kind != EventKindPrivate) || event.proactiveReply || retiredSocialFeatureStatus(text) == "" {
		return ""
	}
	query := stripReplyMarkers(botMentionStrippedText(event, text, botID))
	match := retiredSocialLookup.FindStringSubmatch(strings.TrimSpace(query))
	if match == nil {
		return ""
	}
	if strings.HasPrefix(match[1], "好感度") {
		return "好感度已经停用了，不再计分，也查不了分数、排行和变动记录。"
	}
	return "互动圈已经停用了，现在不能生成群聊关系图了。"
}

// 老对话和长期记忆里可能还写着旧功能的查询结果。只在当事人提到它们时
// 说明机器人的现状，不改写历史，也不据此选择工具或触发回复。
func retiredSocialFeatureStatus(text string) string {
	if strings.Contains(text, "好感度") || strings.Contains(text, "互动圈") || strings.Contains(text, "群聊关系图") {
		return "好感度与互动圈已下线。好感度已经停止计分，当前分数、历史变动、排行和群友关系图都不能查。旧对话里的说法已失效，不要沿用，也不要猜旧数据是否还在。"
	}
	return ""
}

// turnStatusMessage projects live state for this reply. Individual tools still
// own the underlying records and enforce access when reading or changing them.
func turnStatusMessage(ctx context.Context, registry *agent.ToolRegistry, currentSections ...string) llm.Message {
	sections := make([]string, 0, len(currentSections)+3)
	for _, section := range currentSections {
		if section != "" {
			sections = append(sections, section)
		}
	}
	if registry != nil {
		githubTool, _ := registry.Get("github")
		if github, ok := githubTool.(*dianaGitHubTool); ok {
			if drafts := github.pendingDraftStatus(ctx); drafts != "" {
				sections = append(sections, drafts)
			}
		}
		configTool, _ := registry.Get(botConfigToolName)
		if cfg, ok := configTool.(*dianaBotConfigTool); ok {
			if pending := cfg.pendingConfigStatus(ctx); pending != "" {
				sections = append(sections, pending)
			}
		}
		taskTool, _ := registry.Get(dianaBackgroundTaskToolName)
		if task, ok := taskTool.(*dianaBackgroundTaskTool); ok {
			if tasks := task.activeTaskStatus(); tasks != "" {
				sections = append(sections, tasks)
			}
		}
	}
	if len(sections) == 0 {
		return llm.Message{}
	}
	return llm.Message{
		Role:       llm.RoleUser,
		Content:    turnStatusStart + "运行时提供的本轮状态。心情只用于调整语气，其余条目仅在与当前消息相关时使用。\n" + strings.Join(sections, "\n\n") + "\n</status>",
		Priority:   llm.MessagePriorityPlugin,
		AtomicText: true,
		Transient:  true,
	}
}
