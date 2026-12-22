// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"strings"

	"github.com/SuInk/diana/model/agent"
)

// 群聊主回复对所有人发同一份工具声明。
//
// 参考 Yuki 的 docs/architecture/tool-kernel.md：「角色或入口不会动态裁剪冻结清单」，
// 「执行时由后端依据真实 actor、来源、当前权限、委托、工具状态与工作预算核验」。
// 声明取自按主人身份另建的一份工具表，建完只留文字就关掉，里面的工具一个都不会执行；
// 真正执行用的仍是按发言者本人装配的那份，见 agent.ToolRegistry.DeclareFrom。

type toolDeclarationContextKey struct{}

// isToolDeclarationRun 报告现在是不是在建只用来取声明的工具表。这时不许为它启动
// MCP 或插件进程：群友说一句闲话不该拉起第三方程序，已经在跑的可以借用。
func isToolDeclarationRun(ctx context.Context) bool {
	declaring, _ := ctx.Value(toolDeclarationContextKey{}).(bool)
	return declaring
}

// toolDeclarationEvent 把事件换成「主人在同一个群里说话」。发言者的账号、昵称和群身份
// 全部去掉，声明才不会随人变化。
func toolDeclarationEvent(cfg BotConfig, event MessageEvent) MessageEvent {
	event.UserID = strings.TrimSpace(cfg.OwnerID)
	event.linkedOwner = true
	event.SenderIsBot, event.Outbound = false, false
	event.SenderName, event.SenderUsername, event.SenderRole = "", "", ""
	return event
}

// declareGroupTools 让这一轮的工具表按统一声明对外。extra 是装配完以后才补登记的
// 工具，对应的主人那份也要带上。建不出来时照旧用发言者自己的声明，只是缓存命中差些。
func (r *Runtime) declareGroupTools(ctx context.Context, cfg BotConfig, event MessageEvent, registry *agent.ToolRegistry, extra ...agent.Tool) {
	if event.Kind != EventKindGroup || registry == nil || strings.TrimSpace(cfg.OwnerID) == "" || isAdminChatRun(ctx) {
		return
	}
	ctx = context.WithValue(ctx, toolDeclarationContextKey{}, true)
	full, err := r.newReplyAgentRegistry(ctx, cfg, toolDeclarationEvent(cfg, event), RelationshipPolicyFor(cfg.OwnerID, strings.TrimSpace(cfg.OwnerID)), nil)
	if err != nil {
		log.Printf("diana agent: 生成统一工具声明失败，本轮按发言者自己的工具声明: %v", err)
		return
	}
	defer full.Close()
	for _, tool := range extra {
		full.Register(tool)
	}
	registry.DeclareFrom(full)
}
