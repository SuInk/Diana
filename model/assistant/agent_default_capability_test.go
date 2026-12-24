// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

// 新建配置装完就能用：写入默认打开，标准模式下直接生效（安全模式下不挂，见
// agent_safe_mode_test.go）。run_command 不在默认注册表里：它跑在工作区容器里，见 boxCommandTool。
func TestDefaultBotConfigShipsUsableAgentCapabilities(t *testing.T) {
	cfg := standardModeBotConfig()
	registry, err := agent.NewDefaultToolRegistry((&Runtime{}).agentRegistryConfig(cfg.WithDefaults(), MessageEvent{}, true))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"write", "edit", "grep", "find_files"} {
		if _, ok := registry.Get(name); !ok {
			t.Fatalf("默认配置下 %s 没有注册", name)
		}
	}
	if _, ok := registry.Get("bash"); ok {
		t.Fatal("默认注册表里构造了宿主机上的 run_command")
	}
	member, err := agent.NewDefaultToolRegistry((&Runtime{}).agentRegistryConfig(cfg.WithDefaults(), MessageEvent{}, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := member.Get("bash"); ok {
		t.Fatal("成员的注册表里构造了 run_command")
	}
}

// forceBox 让工作区容器可不可用不取决于跑测试的机器有没有 Docker。
func forceBox(t *testing.T, available bool) {
	t.Helper()
	previous := boxAvailable
	boxAvailable = func() bool { return available }
	t.Cleanup(func() { boxAvailable = previous })
}

// Bash 按三档开关开放；清空整个会话工作区只允许主人。
func TestBoxToolsFollowAccessLevelAndDocker(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	member := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "30001", ProfileID: "bot-a"}
	// 档位按运行时里这台机器人的配置判断，所以每种配置各起一个运行时。
	registryHas := func(cfg BotConfig, policy RelationshipPolicy) bool {
		t.Helper()
		cfg.OwnerID = "owner"
		event := member
		if policy.Owner {
			event.UserID = cfg.OwnerID
		}
		runtime := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
		defer runtime.closeAgentRegistryCache()
		registry, err := runtime.newAgentRegistry(context.Background(), cfg.WithDefaults(), event, policy)
		if err != nil {
			t.Fatal(err)
		}
		defer registry.Close()
		cmd, command := registry.Get(boxCommandToolName)
		if command {
			for _, hint := range []string{"批处理", "计算后绘图", "send(files)"} {
				if !strings.Contains(cmd.Description(), hint) {
					t.Errorf("bash 缺少工作区指引 %q", hint)
				}
			}
		}
		_, reset := registry.Get(boxResetToolName)
		if reset != (command && policy.Owner) {
			t.Fatalf("run_command=%v box_reset=%v", command, reset)
		}
		return command
	}
	forceBox(t, true)
	owner, memberPolicy := RelationshipPolicy{Owner: true}, RelationshipPolicy{}
	ownerOnly := standardModeBotConfig()
	if got := ownerOnly.WithDefaults().AgentBoxAccess; got != BoxAccessOwner {
		t.Fatalf("默认档位 = %q，想要仅主人", got)
	}
	if !registryHas(ownerOnly, owner) || registryHas(ownerOnly, memberPolicy) {
		t.Fatal("仅主人：主人应有、成员不应有 run_command")
	}
	on := standardModeBotConfig()
	on.AgentBoxAccess = BoxAccessAll
	if !registryHas(on, memberPolicy) || !registryHas(on, owner) || !registryHas(on, RelationshipPolicy{Admin: true}) {
		t.Fatal("所有人：成员和主人都应有 run_command")
	}
	off := standardModeBotConfig()
	off.AgentBoxAccess = BoxAccessOff
	if registryHas(off, owner) {
		t.Fatal("关闭时却挂了 run_command")
	}
	safe := on
	safe.AgentMode = AgentModeSafe
	if registryHas(safe, RelationshipPolicy{Owner: true}) {
		t.Fatal("安全模式下挂了 run_command")
	}
	forceBox(t, false)
	if registryHas(on, RelationshipPolicy{Owner: true}) {
		t.Fatal("没有 Docker 时挂了 run_command")
	}
}

// 每个机器人的每个会话一个 box；同一个群里谁说话都是同一个。
func TestBoxKeyPerBotAndSession(t *testing.T) {
	r := &Runtime{}
	a := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "30001", ProfileID: "bot-a"}
	b := a
	b.UserID = "30002"
	if r.boxKey(a) != r.boxKey(b) {
		t.Fatal("同一个群的成员应共用一个 box")
	}
	other := a
	other.GroupID = "20002"
	otherBot := a
	otherBot.ProfileID = "bot-b"
	private := MessageEvent{Kind: EventKindPrivate, UserID: "30001", ProfileID: "bot-a"}
	for _, e := range []MessageEvent{other, otherBot, private} {
		if r.boxKey(e) == r.boxKey(a) {
			t.Fatalf("%+v 不该和群 20001 共用 box", e)
		}
	}
}

// forceBoxStore 让工作区落在「容器」里：每个会话范围是 root 下的一个宿主目录，按
// boxKey 分开，用例不用真起容器就能看到按范围隔离的效果。
func forceBoxStore(t *testing.T, root string) {
	t.Helper()
	forceBox(t, true)
	previous := boxScopeStore
	boxScopeStore = func(key string, _ int64) (agent.FileStore, error) {
		return agent.HostFileStore(agent.Config{WorkDir: filepath.Join(root, fmt.Sprintf("%x", sha256.Sum256([]byte(key)))[:16])}), nil
	}
	t.Cleanup(func() { boxScopeStore = previous })
}

// 工作区放在哪：容器可用且没关时是本会话的范围目录，群和群、群和私聊各一处；容器关掉
// （off）或 Docker 不可用时回到宿主工作目录。
func TestWorkspaceStoreFollowsBox(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	forceBoxStore(t, t.TempDir())
	r := NewRuntime(BotConfig{OwnerID: "owner", AgentBoxAccess: BoxAccessOwner}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	group := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "30001", ProfileID: "bot-a"}
	other := MessageEvent{Kind: EventKindGroup, GroupID: "20002", UserID: "30001", ProfileID: "bot-a"}
	ctx := context.Background()
	store := r.boxWorkspaceStore(group)
	if store == nil {
		t.Fatal("box 可用时成员（不能跑命令）的工作区也该在容器里")
	}
	if err := store.WriteFile(ctx, "downloads/a.txt", []byte("group a"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := r.boxWorkspaceStore(other).Stat(ctx, "downloads/a.txt"); err == nil {
		t.Fatal("另一个群看到了这个群的文件")
	}
	data, err := toolFileSource(r, group, false, map[string]any{"path": "downloads/a.txt"}, 1024)
	if err != nil || string(data) != "group a" {
		t.Fatalf("本群成员按路径取本群文件：%q %v", data, err)
	}
	if _, err := toolFileSource(r, other, false, map[string]any{"path": "downloads/a.txt"}, 1024); err == nil {
		t.Fatal("别的群按同一路径取到了文件")
	}
	off := NewRuntime(BotConfig{OwnerID: "owner", AgentBoxAccess: BoxAccessOff}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	if off.boxWorkspaceStore(group) != nil {
		t.Fatal("容器关掉后工作区应回到宿主")
	}
	forceBox(t, false)
	if r.boxWorkspaceStore(group) != nil {
		t.Fatal("Docker 不可用时工作区应回到宿主")
	}
}

// 命令白名单已删除：旧配置里的 agent_command_allowlist 读取时忽略（空白名单也不再
// 关掉 run_command），保存时不再输出。
func TestLegacyCommandAllowlistIsIgnored(t *testing.T) {
	for _, raw := range []string{`{"agent_command_allowlist":[]}`, `{"agent_command_allowlist":["uptime"]}`} {
		var cfg BotConfig
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		cfg.AgentMode = AgentModeStandard
		body, err := json.Marshal(PayloadFromConfig(cfg.WithDefaults()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "agent_command_allowlist") {
			t.Fatal("removed setting still serialized")
		}
	}
}

func TestLegacyStepSettingIsIgnored(t *testing.T) {
	var cfg BotConfig
	if err := json.Unmarshal([]byte(`{"agent_max_steps":1}`), &cfg); err != nil {
		t.Fatal(err)
	}
	runtime := NewRuntime(cfg.WithDefaults(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, owner := range []bool{false, true} {
		if got := runtime.agentRegistryConfig(cfg.WithDefaults(), MessageEvent{}, owner).WithDefaults().MaxSteps; got != 0 {
			t.Fatalf("owner=%v budget=%d", owner, got)
		}
	}
	body, err := json.Marshal(PayloadFromConfig(cfg.WithDefaults()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "agent_max_steps") {
		t.Fatal("removed setting still serialized")
	}
}

// 旧配置打开过「群成员可运行命令」的，升级后换算成「所有人」；没打开过的按默认仅主人。
// 迁移后旧键不再输出。
func TestLegacyMemberCommandSwitchMigratesToBoxAccess(t *testing.T) {
	for raw, want := range map[string]string{
		`{"agent_member_command_enabled":true}`:  BoxAccessAll,
		`{"agent_member_command_enabled":false}`: BoxAccessOwner,
		`{}`:                                     BoxAccessOwner,
		`{"agent_member_command_enabled":true,"agent_box_access":"off"}`:   BoxAccessOff,
		`{"agent_member_command_enabled":true,"agent_box_access":"owner"}`: BoxAccessOwner,
	} {
		var cfg BotConfig
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		migrated := cfg.WithDefaults()
		if migrated.AgentBoxAccess != want {
			t.Fatalf("%s → %q, want %q", raw, migrated.AgentBoxAccess, want)
		}
		body, err := json.Marshal(migrated)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), "agent_member_command_enabled") {
			t.Fatalf("%s: legacy key still serialized: %s", raw, body)
		}
	}
}

// 工作区磁盘上限默认 5 GB，太小的值抬到最小值。
func TestBoxDiskLimitDefaults(t *testing.T) {
	for in, want := range map[int]int{0: 5120, -1: 5120, 10: 100, 2048: 2048} {
		if got := (BotConfig{AgentBoxDiskLimitMB: in}).WithDefaults().AgentBoxDiskLimitMB; got != want {
			t.Fatalf("%d → %d, want %d", in, got, want)
		}
	}
}

// 工作区容器对所有人开放时，run_command 直接晋升本轮常驻工具；仅主人模式
// 不晋升以免前缀按发言者分叉，但 run_command 仍在 replyFeaturedTools 展示完整说明。
func TestBoxAllPromotesCommandToCoreTools(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	forceBox(t, true)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "30001", ProfileID: "bot-a"}
	plugins := NewPluginManager(NewFileDeliveryPlugin())

	makeCore := func(access string, owner bool) []string {
		t.Helper()
		cfg := standardModeBotConfig()
		cfg.OwnerID = "owner"
		cfg.AgentBoxAccess = access
		rt := NewRuntime(cfg, nilChannel{}, plugins, nil, nil, nil, nil)
		defer rt.closeAgentRegistryCache()
		policy := RelationshipPolicy{Owner: owner}
		reg, err := rt.newAgentRegistry(context.Background(), cfg.WithDefaults(), event, policy)
		if err != nil {
			t.Fatal(err)
		}
		defer reg.Close()
		return rt.agentCoreTools(event, reg)
	}

	allMember := makeCore(BoxAccessAll, false)
	allOwner := makeCore(BoxAccessAll, true)
	for _, tool := range []string{boxCommandToolName} {
		if !slicesContains(allMember, tool) || !slicesContains(allOwner, tool) {
			t.Fatalf("BoxAccessAll 缺少常驻工具 %s: member=%v owner=%v", tool, allMember, allOwner)
		}
	}
	ownerOnly := makeCore(BoxAccessOwner, true)
	if slicesContains(ownerOnly, boxCommandToolName) {
		t.Fatalf("BoxAccessOwner 不应把 %s 晋升进常驻名单: %v", boxCommandToolName, ownerOnly)
	}
	if !slicesContains(replyFeaturedTools, boxCommandToolName) {
		t.Fatalf("replyFeaturedTools 缺少 %s", boxCommandToolName)
	}
}

func TestBoxResetRejectsNonOwnerAtExecution(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	forceBox(t, true)
	cfg := standardModeBotConfig()
	cfg.OwnerID, cfg.AdminIDs, cfg.AgentBoxAccess = "10001", []string{"10002"}, BoxAccessAll
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	defer r.closeAgentRegistryCache()
	for _, id := range []string{"10002", "10003"} {
		event := MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: id}
		tool := &boxResetTool{runtime: r, event: event}
		if _, err := tool.Run(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "只有机器人主人") {
			t.Fatalf("越权调用未拦截: %v", err)
		}
		req := ChatCommandRequest{runtime: r, Event: event, Manager: true, Command: PluginCommandSpec{Name: "box"}, Args: "reset"}
		if got := (&SessionCommandsPlugin{}).RunChatCommand(context.Background(), req); !strings.Contains(got, "只有机器人主人") {
			t.Fatalf("/box reset 越权: %s", got)
		}
		req.Args = "clean cache"
		if got := (&SessionCommandsPlugin{}).RunChatCommand(context.Background(), req); !strings.Contains(got, "只有机器人主人") {
			t.Fatalf("/box clean 越权: %s", got)
		}
	}
	// 认不出的范围不能当成清空整个工作区。
	owner := &boxResetTool{runtime: r, event: MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10001"}}
	if _, err := owner.Run(context.Background(), map[string]any{"scope": "downloads"}); err == nil || !strings.Contains(err.Error(), "scope") {
		t.Fatalf("未知 scope: %v", err)
	}
	forceBox(t, false)
	req := ChatCommandRequest{runtime: r, Event: MessageEvent{Kind: EventKindGroup, GroupID: "20001", UserID: "10002"}, Manager: true, Command: PluginCommandSpec{Name: "new"}}
	if got := (&SessionCommandsPlugin{}).RunChatCommand(context.Background(), req); !strings.Contains(got, "工作区文件保留") {
		t.Fatalf("管理员 /new: %s", got)
	}
}
