// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"sync"

	"github.com/SuInk/diana/model/agent"
)

// ownerToolCatalogStore 按会话（appendContextKey）记下主人最近一次回复时「仅主人可用」的
// 那段工具目录（agent.Config.OwnerTools）。
//
// 工具目录对同一个会话里的每个发言者是同一份：主人能用的工具也列给群友看，注明仅主人
// 可用，执行时再按注册表拒绝。以前这些工具按发言者放在历史之后的 <speaker_tools> 段，
// 主人和群友每交替一次就要追加或撤回一段（生产 12-06 每次换人都带一份 admin/files/
// github 目录）。群友的注册表里没有这些工具，构造它们又要按主人身份把整套注册表搭一遍
// （会拉起只给主人开的 MCP），所以取主人自己那轮的快照：主人的工具面变了，下一次主人
// 说话时快照跟着更新，群友那边同一时间换成新目录。进程重启后、主人还没说过话之前，
// 群友的目录里没有这一段。
type ownerToolCatalogStore struct {
	byKey sync.Map // appendContextKey → []agent.OwnerTool
}

// ownerToolsForRun 给本轮 Runner 取「仅主人可用」目录：主人本人回复时从自己的注册表
// 现算并记下，其他人（含管理员：他们拿主人那套工具，但少了只给主人本人的几个）用记下的
// 那份。当前发言者自己能用、却不在公共名单和快照里的工具（本轮临时注册的、单独放行的
// 扩展、还没有快照时）补在后面，否则它们在目录里根本看不到。WebUI 管理会话、子任务
// 这些不进群聊记录的运行不记也不用快照，只列自己的。
func (r *Runtime) ownerToolsForRun(ctx context.Context, event MessageEvent, relationship RelationshipPolicy, registry *agent.ToolRegistry, runCfg agent.Config) []agent.OwnerTool {
	if r == nil || registry == nil || runCfg.SharedTools == nil {
		return nil
	}
	own := registry.OwnerToolCatalog(runCfg.SharedTools, runCfg.CoreTools)
	if isAdminChatRun(ctx) || subtaskAgentRawResult(ctx) {
		return own
	}
	if purpose := llmUsagePurposeFromContext(ctx); purpose != "" && purpose != PurposeReply {
		return own
	}
	key := appendContextKey(event)
	if relationship.Owner && !relationship.Admin {
		r.ownerToolCatalogs.byKey.Store(key, own)
		return own
	}
	stored, _ := r.ownerToolCatalogs.byKey.Load(key)
	snapshot, _ := stored.([]agent.OwnerTool)
	listed := make(map[string]bool, len(snapshot))
	for _, tool := range snapshot {
		listed[tool.Name] = true
	}
	out := append([]agent.OwnerTool(nil), snapshot...)
	for _, tool := range own {
		if !listed[tool.Name] {
			out = append(out, tool)
		}
	}
	return out
}
