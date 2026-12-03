// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

func TestReplyAgentRegistryUsesSlimAlignedCatalog(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	forceBox(t, true)
	cfg := standardModeBotConfig()
	cfg.BotAccount, cfg.OwnerID = "10000", "10001"
	cfg.AgentFileWriteEnabled = true
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	defer rt.closeAgentRegistryCache()

	event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "10001", SelfID: "10000", Platform: PlatformOneBotV11}
	reg, err := rt.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{Owner: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	presented := map[string]bool{}
	for _, name := range reg.PresentedNames() {
		presented[name] = true
	}
	// 核心短名与四个工具族呈现给模型。
	for _, want := range []string{"bash", "sh_reset", "read", "write", "edit", agent.SearchFamilyName, dianaCronFamilyName, agent.FilesFamilyName, agent.ExtensionsFamilyName} {
		if !presented[want] {
			t.Errorf("PresentedNames missing %q: %v", want, reg.PresentedNames())
		}
	}
	// 被收编的族成员与下线的冗余图片/头像工具不再出现在对外目录中。
	for _, unwanted := range []string{
		"run_command", "box_reset", "read_file", "write_file", "edit_file",
		"view_image", "remote_image", "ai_image_detect", "match_avatar",
		"web_search", "browser_render",
		"reminder", "subscription", "event_trigger",
		"list_files", "find_files", "grep", "manage_files", "extract_archive", "save_to_workspace",
		"list_capabilities", "mcp_install", "mcp_uninstall", "mcp_set_enabled", "install_skill", "uninstall_skill", "extension_access",
	} {
		if presented[unwanted] {
			t.Errorf("PresentedNames should not expose %q: %v", unwanted, reg.PresentedNames())
		}
	}
	// 下线工具连直接查找也应不存在。
	for _, removed := range []string{"view_image", "remote_image", "ai_image_detect", "match_avatar"} {
		if _, ok := reg.Get(removed); ok {
			t.Errorf("removed tool %q should not be registered", removed)
		}
	}
}
