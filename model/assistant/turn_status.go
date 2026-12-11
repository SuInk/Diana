// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

const turnStatusStart = "<status>\n"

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
