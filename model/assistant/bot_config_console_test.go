package assistant

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

type testConsoleConfigManager struct {
	calls   int
	payload map[string]any
	failure bool
}

func (*testConsoleConfigManager) Catalog() any {
	return map[string]any{"provider": map[string]any{"actions": []string{"update"}}, "plugin": map[string]any{"actions": []string{"update"}}, "security": map[string]any{"actions": []string{"update"}}, "bot": map[string]any{"actions": []string{"update", "delete"}}}
}
func (*testConsoleConfigManager) Read(context.Context, string, string, string) (any, error) {
	return map[string]any{"api_key": "abc", "base_url": "https://private.invalid"}, nil
}
func (m *testConsoleConfigManager) Apply(_ context.Context, _, _, _, _ string, p map[string]any) (any, error) {
	m.calls++
	m.payload = p
	if m.failure {
		return nil, fmt.Errorf("Get https://private.invalid failed")
	}
	return map[string]any{"ok": true}, nil
}
func TestConsoleConfigPlainConfirmationIsolation(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.ID = "b"
	cfg.OwnerID = "owner"
	cfg.AgentMode = AgentModeStandard
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	manager := &testConsoleConfigManager{}
	r.SetConsoleConfigManager(manager)
	event := MessageEvent{ProfileID: "b", UserID: "owner", Kind: EventKindPrivate, MessageID: "1", ContextNamespace: "first"}
	run := func(e MessageEvent, in map[string]any) (string, error) {
		return newDianaBotConfigTool(r, e).Run(context.Background(), in)
	}
	stage := map[string]any{"operation": "apply", "resource": "security", "resource_action": "update", "target": "p", "payload": map[string]any{"new_password": "abc", "new_username": "https://private.invalid"}}
	out, err := run(event, stage)
	if err != nil {
		t.Fatal(err)
	}
	if manager.calls != 0 || strings.Contains(out, "abc") || strings.Contains(out, "private.invalid") {
		t.Fatalf("stage leaked or applied: %s", out)
	}
	confirm := map[string]any{"operation": "confirm"}
	for _, change := range []func(*MessageEvent){func(e *MessageEvent) { e.RawMessage = "确认" }, func(e *MessageEvent) { e.MessageID = "2"; e.RawMessage = "确认"; e.ContextNamespace = "second" }, func(e *MessageEvent) { e.MessageID = "2"; e.RawMessage = "确认"; e.UserID = "other" }} {
		e := event
		change(&e)
		if _, err := run(e, confirm); err == nil {
			t.Fatal("invalid confirmation accepted")
		}
	}
	event.MessageID = "2"
	event.RawMessage = "确认"
	if _, err := run(event, confirm); err != nil {
		t.Fatal(err)
	}
	if manager.calls != 1 || manager.payload["new_password"] != "abc" {
		t.Fatal("didn't apply original pending values")
	}
	if _, err := run(event, confirm); err == nil {
		t.Fatal("replayed confirmation")
	}
}
func TestConsoleConfigConfirmationOnlyRunsOnceConcurrently(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.ID = "b"
	cfg.OwnerID = "owner"
	cfg.AgentMode = AgentModeStandard
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	manager := &testConsoleConfigManager{}
	r.SetConsoleConfigManager(manager)
	event := MessageEvent{ProfileID: "b", UserID: "owner", Kind: EventKindPrivate, MessageID: "1"}
	tool := newDianaBotConfigTool(r, event)
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "apply", "resource": "security", "resource_action": "update", "payload": map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	tool.event.MessageID = "2"
	tool.event.RawMessage = "确认"
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = tool.Run(context.Background(), map[string]any{"operation": "confirm"}) }()
	}
	wg.Wait()
	if manager.calls != 1 {
		t.Fatalf("applied %d times", manager.calls)
	}
}

func TestConsoleConfigExpiryFailureAndSafeMode(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.ID = "b"
	cfg.OwnerID = "owner"
	cfg.AgentMode = AgentModeStandard
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	manager := &testConsoleConfigManager{}
	r.SetConsoleConfigManager(manager)
	event := MessageEvent{ProfileID: "b", UserID: "owner", Kind: EventKindPrivate, MessageID: "1"}
	tool := newDianaBotConfigTool(r, event)
	stage := map[string]any{"operation": "apply", "resource": "security", "resource_action": "update", "payload": map[string]any{}}
	if _, err := tool.Run(context.Background(), stage); err != nil {
		t.Fatal(err)
	}
	key := configPendingKey(event)
	pending := r.pendingConfig[key]
	pending.expires = time.Now().Add(-time.Second)
	r.pendingConfig[key] = pending
	tool.event.MessageID = "2"
	tool.event.RawMessage = "确认"
	if _, err := tool.Run(context.Background(), map[string]any{"operation": "confirm"}); err == nil || manager.calls != 0 {
		t.Fatal("expired request applied")
	}
	if _, err := tool.Run(context.Background(), stage); err != nil {
		t.Fatal(err)
	}
	manager.failure = true
	tool.event.MessageID = "3"
	out, err := tool.Run(context.Background(), map[string]any{"operation": "confirm"})
	if err == nil || out != "" || strings.Contains(err.Error(), "private.invalid") {
		t.Fatal("failure not safely reported")
	}
	cfg.AgentMode = AgentModeSafe
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	if _, err := tool.Run(context.Background(), stage); err == nil {
		t.Fatal("safe mode allowed writes")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tool.Run(ctx, map[string]any{"operation": "get", "resource": "provider"}); err == nil {
		t.Fatal("ignored cancellation")
	}
}

func TestConsoleConfigAdminChatPlainConfirmationEndToEnd(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	provider := &agentSequenceLLMProvider{responses: []string{
		`{"action":"tool","tool":"bot_config","input":{"operation":"apply","resource":"security","resource_action":"update","payload":{"new_username":"新名称"}}}`,
		`{"action":"final","content":"已暂存，请回复确认。"}`,
		`{"action":"tool","tool":"bot_config","input":{"operation":"confirm"}}`,
		`{"action":"final","content":"已保存。"}`,
	}}
	cfg := DefaultBotConfig()
	cfg.ID = "b"
	cfg.OwnerID = "owner"
	cfg.AgentMode = AgentModeStandard
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	defer r.closeAgentRegistryCache()
	manager := &testConsoleConfigManager{}
	r.SetConsoleConfigManager(manager)
	ctx := WithAdminChatSession(context.Background(), "console-session")
	first, err := r.RunAdminChat(ctx, "b", agent.Request{TraceID: "first", Messages: AdminChatMessages([]llm.Message{{Role: llm.RoleUser, Content: "把控制台用户名改成新名称"}})})
	if err != nil {
		t.Fatal(err)
	}
	if manager.calls != 0 || len(r.pendingConfig) != 1 {
		t.Fatalf("stage not wired: %+v", first)
	}
	second, err := r.RunAdminChat(ctx, "b", agent.Request{TraceID: "second", Messages: AdminChatMessages([]llm.Message{{Role: llm.RoleUser, Content: "确认"}})})
	if err != nil {
		t.Fatal(err)
	}
	if manager.calls != 1 {
		t.Fatalf("confirm not wired: %+v", second)
	}
}

// 主人提的普通改动（提供商、插件、群设置、机器人普通字段）同一条消息里直接生效，
// 不再要求下一条消息确认；会把人锁在外面的才暂存。
func TestConsoleConfigAppliesOrdinaryChangesImmediately(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.ID = "b"
	cfg.OwnerID = "owner"
	cfg.AgentMode = AgentModeStandard
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	manager := &testConsoleConfigManager{}
	r.SetConsoleConfigManager(manager)
	tool := newDianaBotConfigTool(r, MessageEvent{ProfileID: "b", UserID: "owner", Kind: EventKindPrivate, MessageID: "1"})
	for _, in := range []map[string]any{
		{"operation": "apply", "resource": "provider", "resource_action": "update", "target": "p", "payload": map[string]any{"name": "abc"}},
		{"operation": "apply", "resource": "bot", "resource_action": "update", "payload": map[string]any{"telegram_rich_messages": true}},
	} {
		out, err := tool.Run(context.Background(), in)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out, "pending") {
			t.Fatalf("ordinary change not applied directly: %s", out)
		}
	}
	if manager.calls != 2 || len(r.pendingConfig) != 0 {
		t.Fatalf("applied %d times, pending %d", manager.calls, len(r.pendingConfig))
	}
	for _, in := range []map[string]any{
		{"operation": "apply", "resource": "bot", "resource_action": "update", "payload": map[string]any{"telegram_bot_token": "x"}},
		{"operation": "apply", "resource": "bot", "resource_action": "update", "payload": map[string]any{"owner_id": "x"}},
		{"operation": "apply", "resource": "bot", "resource_action": "update", "payload": map[string]any{"agent_shell_enabled": true}},
		{"operation": "apply", "resource": "bot", "resource_action": "delete", "payload": map[string]any{}},
		{"operation": "apply", "resource": "provider", "resource_action": "update", "target": "p", "payload": map[string]any{"api_key": "abc"}},
	} {
		out, err := tool.Run(context.Background(), in)
		if err != nil || !strings.Contains(out, "pending") || strings.Contains(out, "abc") {
			t.Fatalf("risky change %v not staged: %s %v", in["payload"], out, err)
		}
	}
	if manager.calls != 2 {
		t.Fatalf("risky change applied without confirmation")
	}
}

func TestBotFieldNeedsConfirmationSkipsStyleToggles(t *testing.T) {
	for _, key := range []string{"telegram_rich_messages", "telegram_suppress_bot_messages", "telegram_recall_probe", "imessage_poll_seconds"} {
		if botFieldNeedsConfirmation(key) {
			t.Errorf("%s should apply immediately", key)
		}
	}
	for _, key := range []string{"telegram_bot_token", "telegram_api_base_url", "onebot_ws_endpoint", "qq_app_secret", "enabled", "platform"} {
		if !botFieldNeedsConfirmation(key) {
			t.Errorf("%s should be staged", key)
		}
	}
}

func TestPendingConfigStatusOmitsCredentialValues(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.ID, cfg.OwnerID = "b", "owner"
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	ctx := context.Background()
	event := MessageEvent{ProfileID: "b", Kind: EventKindPrivate, UserID: "owner", MessageID: "1"}
	const secret = "fake-pending-token-abc123"
	r.stageBotFields(event, map[string]any{"telegram_bot_token": secret})
	if got := newDianaBotConfigTool(r, event).pendingConfigStatus(ctx); got != "" {
		t.Fatalf("same-message status = %q", got)
	}
	event.MessageID = "2"
	if got := newDianaBotConfigTool(r, event).pendingConfigStatus(ctx); !strings.Contains(got, "telegram_bot_token") || strings.Contains(got, secret) {
		t.Fatalf("pending status = %q", got)
	}
	other := event
	other.UserID = "guest"
	if got := newDianaBotConfigTool(r, other).pendingConfigStatus(ctx); got != "" {
		t.Fatalf("another user saw pending status = %q", got)
	}
	r.discardPendingConfig(event)
	if got := newDianaBotConfigTool(r, event).pendingConfigStatus(ctx); got != "" {
		t.Fatalf("discarded config appeared in status = %q", got)
	}
}

// update 暂存的连接字段和 apply 暂存的控制台改动共用一份暂存：后一次替换前一次，
// confirm 只应用最新那份；群友连控制台资源都读不到。
func TestBotConfigSharesOnePendingSlotAcrossUpdateAndApply(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.ID, cfg.OwnerID, cfg.AgentMode, cfg.Enabled = "b", "owner", AgentModeStandard, true
	saver := &participationToolSaver{cfg: cfg}
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, saver, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	manager := &testConsoleConfigManager{}
	r.SetConsoleConfigManager(manager)
	event := MessageEvent{ProfileID: "b", UserID: "owner", Kind: EventKindPrivate, MessageID: "1"}
	run := func(e MessageEvent, in map[string]any) (string, error) {
		return newDianaBotConfigTool(r, e).Run(context.Background(), in)
	}

	if _, err := run(event, map[string]any{"operation": "update", "scope": "bot", "fields": map[string]any{"enabled": false}}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(event, map[string]any{"operation": "apply", "resource": "security", "resource_action": "update", "payload": map[string]any{"new_username": "x"}}); err != nil {
		t.Fatal(err)
	}
	if len(r.pendingConfig) != 1 {
		t.Fatalf("pending slots = %d", len(r.pendingConfig))
	}
	event.MessageID = "2"
	if _, err := run(event, map[string]any{"operation": "confirm"}); err != nil {
		t.Fatal(err)
	}
	if manager.calls != 1 || !saver.cfg.Enabled {
		t.Fatalf("confirm applied the wrong change: console calls=%d enabled=%v", manager.calls, saver.cfg.Enabled)
	}

	member := MessageEvent{ProfileID: "b", UserID: "member", Kind: EventKindGroup, GroupID: "123", MessageID: "3"}
	for _, in := range []map[string]any{{"operation": "catalog"}, {"operation": "get", "resource": "provider"}, {"operation": "apply", "resource": "provider", "resource_action": "update", "payload": map[string]any{}}} {
		if _, err := run(member, in); err == nil {
			t.Fatalf("group member ran %v", in)
		}
	}
	if manager.calls != 1 {
		t.Fatal("group member reached the console manager")
	}
}

// 线上 12-08：主人回「确认」那一轮，模型先把同一份改动再暂存一遍才 confirm，消息号被
// 换成本条，confirm 判成自确认，回了几次「确认」都没生效。内容不变的重新暂存沿用原
// 消息号；改了内容的仍要下一条消息确认。
func TestBotConfigRestagingSameChangeKeepsConfirmable(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.ID, cfg.OwnerID, cfg.AgentMode, cfg.Enabled = "b", "owner", AgentModeStandard, true
	saver := &participationToolSaver{cfg: cfg}
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, saver, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{cfg}})
	manager := &testConsoleConfigManager{}
	r.SetConsoleConfigManager(manager)
	event := MessageEvent{ProfileID: "b", UserID: "owner", Kind: EventKindPrivate, MessageID: "1"}
	run := func(in map[string]any) error {
		_, err := newDianaBotConfigTool(r, event).Run(context.Background(), in)
		return err
	}
	confirm := map[string]any{"operation": "confirm"}

	apply := map[string]any{"operation": "apply", "resource": "security", "resource_action": "update", "payload": map[string]any{"new_username": "x"}}
	if err := run(apply); err != nil {
		t.Fatal(err)
	}
	event.MessageID = "2"
	if err := run(apply); err != nil {
		t.Fatal(err)
	}
	if err := run(confirm); err != nil || manager.calls != 1 {
		t.Fatalf("confirm after identical apply restage: err=%v calls=%d", err, manager.calls)
	}

	fields := map[string]any{"operation": "update", "scope": "bot", "fields": map[string]any{"enabled": false}}
	event.MessageID = "3"
	if err := run(fields); err != nil {
		t.Fatal(err)
	}
	event.MessageID = "4"
	if err := run(fields); err != nil {
		t.Fatal(err)
	}
	if err := run(confirm); err != nil || saver.cfg.Enabled {
		t.Fatalf("confirm after identical fields restage: err=%v enabled=%v", err, saver.cfg.Enabled)
	}

	event.MessageID = "5"
	if err := run(apply); err != nil {
		t.Fatal(err)
	}
	event.MessageID = "6"
	changed := map[string]any{"operation": "apply", "resource": "security", "resource_action": "update", "payload": map[string]any{"new_username": "y"}}
	if err := run(changed); err != nil {
		t.Fatal(err)
	}
	if err := run(confirm); err == nil || manager.calls != 1 {
		t.Fatal("changed restage was confirmed in the same message")
	}
}

// #1856 定下的确认范围：普通设置当场生效；连接与凭据、身份与权限、全局开关和机器人
// 增删要等后续消息确认，没认出来的资源按要确认处理。
func TestConsoleConfigNeedsConfirmationScope(t *testing.T) {
	r := NewRuntime(DefaultBotConfig(), nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, c := range []struct {
		resource, action string
		payload          map[string]any
		confirm          bool
	}{
		{"bot", "update", map[string]any{"telegram_rich_messages": true}, false},
		{"bot", "update", map[string]any{"chat_in_level": "medium", "model_roles": map[string]any{}}, false},
		{"bot", "update", map[string]any{"agent_command_timeout_ms": 1000}, false},
		{"bot", "update", map[string]any{"telegram_bot_token": "t"}, true},
		{"bot", "update", map[string]any{"enabled": false}, true},
		{"bot", "update", map[string]any{"owner_id": "x"}, true},
		{"bot", "update", map[string]any{"agent_browser_access": "off"}, true},
		{"bot", "update", map[string]any{"agent_sandbox_browser_access": "all"}, true},
		{"bot", "create", map[string]any{}, true},
		{"bot", "clone", map[string]any{}, true},
		{"bot", "delete", nil, true},
		{"group", "update", map[string]any{"chat_level": "high"}, false},
		{"group", "update", map[string]any{"reply_account_safety_audit_enabled": false}, true},
		{"provider", "update", map[string]any{"name": "新名称"}, false},
		{"provider", "update", map[string]any{"api_key": "k"}, true},
		{"provider", "update", map[string]any{"base_url": "https://example.invalid"}, true},
		{"provider", "delete", nil, true},
		{"plugin", "update", map[string]any{"settings": map[string]any{}}, false},
		{"plugin", "update", map[string]any{"settings": map[string]any{"token": "x"}}, true},
		{"plugin", "update", map[string]any{"clear_secrets": []any{"token"}}, true},
		{"media_cache", "update", map[string]any{"max_mb": 10}, false},
		{"security", "update", map[string]any{"new_password": "x"}, true},
		{"desktop_control", "update", map[string]any{"enabled": true}, true},
		{"update_policy", "update", map[string]any{"channel": "canary"}, true},
	} {
		if got := r.consoleConfigNeedsConfirmation(c.resource, c.action, "unknown-plugin", c.payload); got != c.confirm {
			t.Errorf("%s %s %v: needs confirmation = %v, want %v", c.resource, c.action, c.payload, got, c.confirm)
		}
	}
}
