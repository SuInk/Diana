// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

const (
	SearchFamilyName     = "search"
	FilesFamilyName      = "files"
	ExtensionsFamilyName = "extensions"
)

// SearchToolFamily 把联网搜索和网页正文读取收成一个 search 族：
// 两个成员对主人和群友都完全一致，常驻在工具定义里不会导致 KV 前缀分叉。
func SearchToolFamily() ToolFamily {
	return ToolFamily{
		Name:        SearchFamilyName,
		Description: "联网搜索或读取网页正文。",
		Members: []ToolFamilyMember{
			{Action: "web", Tool: WebSearchToolName, Summary: "搜索网页，可一次并行搜多条查询"},
			{Action: "read", Tool: browserRenderToolName, Summary: "读取网页正文（支持 urls 并行和 find 定位）"},
		},
	}
}

// FilesToolFamily 把 read/write/edit 之外的工作区辅助文件工具收成一个 files 族：
// 有容器时模型可直接用 bash + read/write/edit；没容器或保存聊天附件时走这里。
func FilesToolFamily() ToolFamily {
	return ToolFamily{
		Name:        FilesFamilyName,
		Description: "工作区文件检索、目录管理、解压与保存附件（读/写/改文件直接用 read/write/edit）。",
		Members: []ToolFamilyMember{
			{Action: "list", Tool: "list_files", Summary: "列出目录内容"},
			{Action: "find", Tool: "find_files", Summary: "按文件名或通配符查找文件"},
			{Action: "grep", Tool: "grep", Summary: "按关键词或正则检索文件内容"},
			{Action: "stat", Tool: ManageFilesToolName, Fixed: map[string]any{"action": "stat"}, Summary: "查看文件大小、类型或图片宽高"},
			{Action: "mkdir", Tool: ManageFilesToolName, Fixed: map[string]any{"action": "mkdir"}, Summary: "创建目录"},
			{Action: "move", Tool: ManageFilesToolName, Fixed: map[string]any{"action": "move"}, Summary: "移动或重命名文件"},
			{Action: "copy", Tool: ManageFilesToolName, Fixed: map[string]any{"action": "copy"}, Summary: "复制文件"},
			{Action: "delete", Tool: ManageFilesToolName, Fixed: map[string]any{"action": "delete"}, Summary: "移入回收站"},
			{Action: "extract", Tool: "extract_archive", Summary: "解压 zip/tar 压缩包"},
			{Action: "save", Tool: "save_to_workspace", Summary: "保存原文件。聊天图片、贴纸或附件用 files(action=save, source=chat, message_id=原消息ID)，从 quote id 或媒体标签取 ID，不填 url。公网直链用 source=url + url，MCP 用 source=mcp + media_id。发原件用 send.files 的 path 和 as=document；有 bash 时可直接按返回的相对路径加工。"},
		},
	}
}

// ExtensionsToolFamily 把 MCP 和 Skill 的安装、启停、权限管理收成一个 extensions 族。
func ExtensionsToolFamily() ToolFamily {
	return ToolFamily{
		Name:        ExtensionsFamilyName,
		Description: "查看、安装、卸载或启停 MCP 服务与 Skill 扩展（仅主人）。",
		Members: []ToolFamilyMember{
			{Action: "list", Tool: extensionsListToolName, Summary: "查看已安装的 Skill 与 MCP 列表"},
			{Action: "mcp_install", Tool: "mcp_install", Summary: "安装 MCP 服务"},
			{Action: "mcp_uninstall", Tool: "mcp_uninstall", Summary: "卸载 MCP 服务"},
			{Action: "mcp_toggle", Tool: "mcp_set_enabled", Summary: "启用或停用 MCP 服务"},
			{Action: "skill_install", Tool: "install_skill", Summary: "安装 Skill"},
			{Action: "skill_uninstall", Tool: "uninstall_skill", Summary: "卸载 Skill"},
			{Action: "access", Tool: "extension_access", Summary: "调整扩展或工具的群友开放名单"},
		},
	}
}
