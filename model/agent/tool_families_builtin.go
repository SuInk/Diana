// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

const (
	SearchFamilyName     = "search"
	DownloadToolName     = "download"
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

func workspaceShellOperation(name string) bool {
	switch name {
	case "list_files", "find_files", "grep", ManageFilesToolName, "extract_archive":
		return true
	}
	return false
}
