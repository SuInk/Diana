// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

func TestReplyAgentRegistryUsesSlimAlignedCatalog(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	forceBox(t, true)
	cfg := standardModeBotConfig()
	cfg.BotAccount, cfg.OwnerID = "10000", "10001"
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
	// 核心短名与各领域工具族呈现给模型。
	for _, want := range []string{
		"bash", "sh_reset", "read", "write", "edit",
		agent.SearchFamilyName, dianaCronFamilyName, agent.DownloadToolName, agent.ExtensionsFamilyName,
		dianaNotesFamilyName, dianaMediaFamilyName, dianaSocialFamilyName, dianaWorkFamilyName,
		dianaInfoFamilyName, dianaAdminFamilyName,
	} {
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
		"files", "list_files", "find_files", "grep", "manage_files", "extract_archive", "save_to_workspace",
		"list_capabilities", "mcp_install", "mcp_uninstall", "mcp_set_enabled", "install_skill", "uninstall_skill", "extension_access",
		"memory", "notebook", "thread_state",
		"history_media", "plugin_media", "mcp_media", "telegram_images",
		"relationship", "poke", "group_wordcloud", "feed_post",
		"subtask", "task", "job", "tasks",
		"runtime_model", "capabilities", "version",
		"llm_usage", "host_stats", "bot_config", "llm_config", "runtime_config",
		"plugin_manage", "bot_admins", "bot_markers", "identity_links", "identity_check", "sticker_remove",
	} {
		if presented[unwanted] {
			t.Errorf("PresentedNames should not expose %q: %v", unwanted, reg.PresentedNames())
		}
	}
	if _, ok := reg.Get("files"); ok {
		t.Fatal("files 不应再注册")
	}
	download, ok := reg.Get(agent.DownloadToolName)
	if !ok {
		t.Fatal("missing download")
	}
	fields := download.(agent.ToolInputSchema).InputSchema()["properties"].(map[string]any)
	for _, key := range []string{"message_id", "url", "media_id", "media_index", "path", "keep", "overwrite", "description"} {
		if fields[key] == nil {
			t.Errorf("download 缺少 %s", key)
		}
	}
	if fields["source"] != nil || fields["action"] != nil {
		t.Fatalf("download 不应要求 action 或 source: %v", fields)
	}
	media, ok := reg.Get(dianaMediaFamilyName)
	if !ok {
		t.Fatal("missing media family")
	}
	if _, err := media.Run(context.Background(), map[string]any{"action": "history", "message_id": "42"}); err == nil || !strings.Contains(err.Error(), "没有 action=") {
		t.Fatalf("media 族不应再路由历史附件: %v", err)
	}
	// 下线工具连直接查找也应不存在。
	for _, removed := range []string{"view_image", "remote_image", "ai_image_detect", "match_avatar", "group_relations", "history_media"} {
		if _, ok := reg.Get(removed); ok {
			t.Errorf("removed tool %q should not be registered", removed)
		}
	}
}

func TestSharedDomainToolFamiliesStayPurelyShared(t *testing.T) {
	shared := (RelationshipPolicy{}).allowedAgentToolNames()
	// 模型身份对所有人公开时 sharedAgentTools 把 runtime_model 算作公共，info 族才带它。
	shared[dianaRuntimeModelToolName] = true
	for _, family := range []agent.ToolFamily{
		cronToolFamily(),
		notesToolFamily(),
		mediaToolFamily(),
		socialToolFamily(),
		workToolFamily(),
		infoToolFamily(false, false),
		infoToolFamily(true, true),
	} {
		for _, member := range family.Members {
			if !shared[member.Tool] {
				t.Errorf("shared family %q includes non-shared member %q (breaks KV cache prefix stability)", family.Name, member.Tool)
			}
		}
	}
}

// search 的 chat 带着 cursor；recall 并进 chat 后，search 的 recall 动作和旧 recall 工具名
// 都改投到 chat，并把 user 换成 sender_*。
func TestSearchFamilyFoldsRecallIntoChat(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	forceBox(t, true)
	cfg := standardModeBotConfig()
	cfg.BotAccount, cfg.OwnerID = "10000", "10001"
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	defer rt.closeAgentRegistryCache()

	event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "10001", SelfID: "10000", Platform: PlatformOneBotV11}
	reg, err := rt.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{Owner: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()

	search, ok := reg.Get(agent.SearchFamilyName)
	if !ok {
		t.Fatal("search not registered")
	}
	properties, _ := search.(agent.ToolInputSchema).InputSchema()["properties"].(map[string]any)
	actions, _ := properties["action"].(map[string]any)["enum"].([]any)
	if !reflect.DeepEqual(actions, []any{"web", "chat", "image", "tools"}) {
		t.Fatalf("search actions = %v, want web/chat/image/tools", actions)
	}
	if cursor, _ := properties["cursor"].(map[string]any); cursor["type"] != "string" {
		t.Fatalf("search should expose cursor as string, got %#v", properties["cursor"])
	}
	if _, ok := reg.Get("recall"); ok {
		t.Fatal("recall tool should be gone")
	}

	family := assistantSearchToolFamily()
	if got := family.Redirects["read"]; got.Tool != agent.BrowserToolFamilyName || got.Action != "read" {
		t.Fatalf("search read redirect = %#v", got)
	}
	if got := family.Redirects["recall"]; got.Tool != agent.SearchFamilyName || got.Action != "chat" || got.Rewrite == nil {
		t.Fatalf("search recall redirect = %#v", got)
	}
	former := family.FormerNames["recall"]
	if former == nil {
		t.Fatal("search should take over the former recall tool name")
	}
	if got := former(map[string]any{"query": "老梗", "user": "小明"}); !reflect.DeepEqual(got, map[string]any{"action": "chat", "query": "老梗", "sender_name": "小明"}) {
		t.Fatalf("former recall input = %v", got)
	}
	for _, tc := range []struct {
		in, want map[string]any
	}{
		{map[string]any{"query": "老梗", "user": "小明", "limit": 6}, map[string]any{"query": "老梗", "sender_name": "小明"}},
		{map[string]any{"query": "老梗", "user": "10005"}, map[string]any{"query": "老梗", "sender_user_id": "10005"}},
		{map[string]any{"user": "self"}, map[string]any{"sender_user_id": "self"}},
	} {
		if got := recallInputToChat(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("recallInputToChat = %v, want %v", got, tc.want)
		}
	}
}

// 所有成员的参数都在原生定义里，包括翻页、时间窗和按消息 ID 查询。
func TestSearchFamilyExposesAllMemberParams(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	forceBox(t, true)
	cfg := standardModeBotConfig()
	cfg.BotAccount, cfg.OwnerID = "10000", "10001"
	rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	defer rt.closeAgentRegistryCache()
	event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "10001", SelfID: "10000", Platform: PlatformOneBotV11}
	reg, err := rt.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{Owner: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	search, ok := reg.Get(agent.SearchFamilyName)
	if !ok {
		t.Fatal("missing search family")
	}
	exposed := search.(agent.ToolInputSchema).InputSchema()["properties"].(map[string]any)
	for _, member := range assistantSearchToolFamily().Members {
		tool, ok := reg.Get(member.Tool)
		if !ok {
			continue
		}
		memberProperties, _ := tool.(agent.ToolInputSchema).InputSchema()["properties"].(map[string]any)
		for name := range memberProperties {
			if _, ok := exposed[name]; !ok {
				t.Errorf("search action %q hides %s.%s", member.Action, member.Tool, name)
			}
		}
	}
}

// 「谁能问出所用模型」设成所有人时，群友那份目录得在公共的 info 族里看到查模型；以前它只在
// admin 族，群友目录里 admin 整族列成「仅主人可用，其他人调用会被拒绝」，模型就不去查
// （生产 12-09 Telegram 群：「diana是什么模型」答成「不太方便透露」）。仅主人时照旧不给群友。
func TestMemberCatalogOffersRuntimeModelOnlyWhenDisclosedToEveryone(t *testing.T) {
	for _, tc := range []struct {
		disclosure ModelDisclosure
		want       bool
	}{
		{ModelDisclosureEveryone, true},
		{"", true},
		{ModelDisclosureOwner, false},
		{ModelDisclosureNone, false},
	} {
		t.Run(string(tc.disclosure), func(t *testing.T) {
			t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
			cfg := standardModeBotConfig()
			cfg.BotAccount, cfg.OwnerID = "10000", "10001"
			cfg.ModelDisclosure = tc.disclosure
			rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
			defer rt.closeAgentRegistryCache()

			event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: "20001", SelfID: "10000", Platform: PlatformOneBotV11}
			member := RelationshipPolicy{}
			reg, err := rt.newReplyAgentRegistry(context.Background(), cfg, event, member, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			// 和 generateReply 一样按 modelDisclosedTo 注册。
			if modelDisclosedTo(cfg, member.toolScope().Owner) {
				reg.Register(newDianaRuntimeModelTool(nil, event))
			}

			shared := rt.sharedAgentTools(event)
			if shared[dianaRuntimeModelToolName] != tc.want {
				t.Fatalf("shared[runtime_model] = %v, want %v", shared[dianaRuntimeModelToolName], tc.want)
			}
			info, ok := reg.Get(dianaInfoFamilyName)
			if !ok {
				t.Fatal("info family not registered")
			}
			properties, _ := info.(agent.ToolInputSchema).InputSchema()["properties"].(map[string]any)
			actions, _ := properties["action"].(map[string]any)["enum"].([]any)
			hasModel := false
			for _, action := range actions {
				hasModel = hasModel || action == "model"
			}
			if hasModel != tc.want {
				t.Fatalf("info actions = %v, want model present = %v", actions, tc.want)
			}

			// info 族要整族算公共，不能因为带了 runtime_model 被挤进「仅主人可用」。
			for _, entry := range reg.OwnerToolCatalog(shared, replyAgentCoreTools) {
				if entry.Name == dianaInfoFamilyName {
					t.Fatalf("info family listed as owner-only: %+v", entry)
				}
				for _, tool := range entry.Tools {
					if tool == dianaRuntimeModelToolName && tc.want {
						t.Fatalf("runtime_model still listed as owner-only under %q", entry.Name)
					}
				}
			}
		})
	}
}

// 公开模型时 admin 族不再带 model，但主人和老对话写的 admin(action=model) 照旧改投到 info。
func TestAdminFamilyRedirectsModelToInfoWhenPublic(t *testing.T) {
	if got := adminToolFamily(true).Redirects["model"]; got.Tool != dianaInfoFamilyName || got.Action != "model" {
		t.Fatalf("admin model redirect = %#v", got)
	}
	for _, member := range adminToolFamily(true).Members {
		if member.Tool == dianaRuntimeModelToolName {
			t.Fatal("public admin family should not carry runtime_model")
		}
	}
	if adminToolFamily(false).Members[0].Tool != dianaRuntimeModelToolName {
		t.Fatal("owner-only admin family should keep runtime_model")
	}
}

func TestDownloadRegistryRespectsGroupAndWriteAccess(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	forceBox(t, false)
	for _, tc := range []struct {
		name string
		kind EventKind
		mode string
		want bool
	}{
		{"group", EventKindGroup, AgentModeStandard, true},
		{"private", EventKindPrivate, AgentModeStandard, false},
		{"safe", EventKindGroup, AgentModeSafe, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := standardModeBotConfig()
			cfg.ID, cfg.OwnerID, cfg.AgentMode = "bot-a", "10001", tc.mode
			rt := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
			defer rt.closeAgentRegistryCache()
			event := MessageEvent{ProfileID: cfg.ID, Kind: tc.kind, UserID: "7", Platform: PlatformTelegram}
			if tc.kind == EventKindGroup {
				event.GroupID = "20001"
			}
			reg, err := rt.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			_, ok := reg.Get(agent.DownloadToolName)
			if ok != tc.want {
				t.Fatalf("download=%v, want %v: %v", ok, tc.want, reg.PresentedNames())
			}
			aliases := reg.CallableAliases()
			if slices.Contains(aliases, "save_to_workspace") || slices.Contains(aliases, "files") {
				t.Fatalf("已删除的旧入口仍有别名: %v", aliases)
			}
		})
	}
}
