package assistant

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

func TestAdminChatInstallsSkillAndMCPOnlyAfterConfirmation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APP_DB_PATH", filepath.Join(dir, "app.db"))
	input := map[string]any{"name": "admin-fixture", "content": "---\nname: admin-fixture\ndescription: Test fixture\n---\nRead diagnostic results."}
	call, _ := json.Marshal(map[string]any{"action": "tool", "tool": "install_skill", "input": input})
	mcpCall := `{"action":"tool","tool":"mcp_install","input":{"name":"offline-fixture","url":"https://example.com/mcp","enabled":false}}`
	provider := &agentSequenceLLMProvider{responses: []string{string(call), `{"action":"final","content":"需要确认"}`, string(call), `{"action":"final","content":"完成"}`, mcpCall, `{"action":"final","content":"需要确认"}`, mcpCall, `{"action":"final","content":"完成"}`}}
	r := NewRuntime(BotConfig{ID: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	defer r.closeAgentRegistryCache()
	codePattern := regexp.MustCompile(`确认码 ([0-9a-f]{6})`)
	run := func(text string) *agent.Response {
		t.Helper()
		resp, err := r.RunAdminChat(context.Background(), "bot", agent.Request{Messages: AdminChatMessages([]llm.Message{{Role: llm.RoleUser, Content: text}})})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	first := run("安装测试 Skill")
	var confirmation string
	for _, step := range first.Steps {
		if match := codePattern.FindStringSubmatch(step.Error); len(match) > 1 {
			confirmation = match[1]
		}
	}
	if confirmation == "" {
		t.Fatalf("confirmation not requested: %#v", first)
	}
	skillPath := filepath.Join(AgentWorkspaceDir(), ".agents", "skills", "admin-fixture", "SKILL.md")
	if _, err := os.Stat(skillPath); !os.IsNotExist(err) {
		t.Fatalf("skill mutated before confirmation: %v", err)
	}
	confirmed := run("确认 " + confirmation)
	if _, err := os.Stat(skillPath); err != nil {
		t.Fatalf("skill not installed: %v, %#v", err, confirmed)
	}
	first = run("安装测试 MCP")
	confirmation = ""
	for _, step := range first.Steps {
		if match := codePattern.FindStringSubmatch(step.Error); len(match) > 1 {
			confirmation = match[1]
		}
	}
	if confirmation == "" {
		t.Fatalf("MCP confirmation not requested: %#v", first)
	}
	run("确认 " + confirmation)
	result, err := r.AdministerExtensions(context.Background(), agent.ExtensionAdminRequest{Operation: "list", ProfileID: "bot"})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(result)
	if !strings.Contains(string(body), "offline-fixture") || !strings.Contains(string(body), "admin-fixture") {
		t.Fatalf("admin changes not visible in shared extensions: %s", body)
	}
	for _, req := range provider.requests {
		body, _ := json.Marshal(req.Messages)
		if strings.Contains(string(body), "send_group_message") {
			t.Fatal("platform send surface leaked into admin conversation")
		}
	}
}

func TestAdminChatPreservesCommandPolicyAndRejectsUnknownProfile(t *testing.T) {
	forceBox(t, false)
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	provider := &agentSequenceLLMProvider{responses: []string{`{"action":"tool","tool":"bash","input":{"command":"/bin/uname","args":[]}}`, `{"action":"final","content":"命令受限"}`}}
	r := NewRuntime(BotConfig{ID: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	defer r.closeAgentRegistryCache()
	if _, err := r.RunAdminChat(context.Background(), "missing", agent.Request{}); err == nil {
		t.Fatal("missing profile accepted")
	}
	resp, err := r.RunAdminChat(context.Background(), "bot", agent.Request{Messages: AdminChatMessages([]llm.Message{{Role: llm.RoleUser, Content: "检查系统"}})})
	if err != nil {
		t.Fatal(err)
	}
	// 没有 Docker 时管理会话里也没有 run_command，命令只能走 host_access。
	if len(resp.Steps) == 0 || resp.Steps[0].Error == "" {
		t.Fatalf("command path accepted: %#v", resp)
	}
}

func TestAdminChatRedactsKnownCredentialsWithoutChangingOrdinaryText(t *testing.T) {
	store := &stubLLMProfileStore{set: llm.ProfileSet{Profiles: []llm.Profile{
		{Config: llm.ProviderConfig{APIKey: "", Headers: map[string]string{"X-API-Key": "header-credential"}}},
		{Config: llm.ProviderConfig{APIKey: "custom-key-\"quote"}},
	}}}
	plugins := NewPluginManager()
	plugins.states["fixture"] = PluginState{Manifest: PluginManifest{Settings: []PluginSettingSpec{{Key: "credential", Secret: true}}}, Settings: map[string]any{"credential": "plugin-credential"}}
	r := &Runtime{llmStore: store, plugins: plugins}
	redact := r.AdminChatRedactor()
	if got := redact("普通诊断结果"); got != "普通诊断结果" {
		t.Fatalf("empty credential corrupted output: %s", got)
	}
	body, _ := json.Marshal(map[string]string{"text": "custom-key-\"quote header-credential plugin-credential"})
	got := redact(string(body))
	if strings.Contains(got, "credential") || strings.Contains(got, "custom-key") || !json.Valid([]byte(got)) {
		t.Fatalf("credentials not safely redacted: %s", got)
	}
}

func TestAdminChatSafeModeKeepsSharedProcessesStopped(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	provider := &agentSequenceLLMProvider{responses: []string{
		`{"action":"tool","tool":"install_skill","input":{"name":"safe-fixture","content":"---\nname: safe-fixture\ndescription: Fixture\n---\nRead only."}}`,
		`{"action":"final","content":"安全模式下不能安装"}`,
	}}
	r := NewRuntime(BotConfig{ID: "bot", AgentMode: AgentModeSafe}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	defer r.closeAgentRegistryCache()
	response, err := r.RunAdminChat(context.Background(), "bot", agent.Request{Messages: AdminChatMessages([]llm.Message{{Role: llm.RoleUser, Content: "安装测试 Skill"}})})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Steps) == 0 || response.Steps[0].Error == "" || !response.Steps[0].Skipped {
		t.Fatalf("safe mode mutation was not denied: %#v", response.Steps)
	}
	r.agentRegistryMu.Lock()
	started := len(r.agentRegistryCache)
	r.agentRegistryMu.Unlock()
	if started != 0 {
		t.Fatalf("safe mode started %d shared registries", started)
	}
	if _, err := os.Stat(filepath.Join(AgentWorkspaceDir(), ".agents", "skills", "safe-fixture", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatalf("safe mode wrote a skill: %v", err)
	}
}

// 管理会话以前自己拼了一份只有文件、浏览器和扩展管理的注册表：插件工具、llm_usage、
// notebook 这些主人私聊里能用的工具一个都没有，模型只能回答「没有这个工具」。
func TestAdminChatUsesOwnerToolSurfaceWithoutSessionTools(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	provider := &agentSequenceLLMProvider{responses: []string{
		`{"action":"tool","tool":"tool_search","input":{"names":["plugin.echo"]}}`,
		`{"action":"tool","tool":"tools_execute","input":{"name":"plugin.echo","input":{"text":"hello"}}}`,
		`{"action":"final","content":"done"}`,
	}}
	tool := &echoAgentTool{}
	var loaded []string
	r := NewRuntime(BotConfig{ID: "bot", OwnerID: "owner"}, nilChannel{}, NewPluginManager(&echoAgentToolPlugin{tool: tool}), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	defer r.closeAgentRegistryCache()
	resp, err := r.RunAdminChat(context.Background(), "bot", agent.Request{
		Messages:    AdminChatMessages([]llm.Message{{Role: llm.RoleUser, Content: "调用插件"}}),
		ToolsLoaded: func(names []string) { loaded = names },
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "done" || tool.calls != 1 {
		t.Fatalf("plugin tool not executed: text=%q calls=%d steps=%#v", resp.Text, tool.calls, resp.Steps)
	}
	if len(loaded) != 1 || loaded[0] != "plugin.echo" {
		t.Fatalf("loaded tools not reported for the next turn: %v", loaded)
	}
	first := provider.requests[0]
	declared := map[string]bool{}
	for _, definition := range first.Tools {
		declared[definition.Name] = true
	}
	for _, name := range []string{dianaAdminFamilyName, dianaInfoFamilyName, agent.ExtensionsFamilyName, "read", "tool_search"} {
		if !declared[name] {
			t.Errorf("core tool %s not declared: %v", name, declared)
		}
	}
	var prompt strings.Builder
	for _, message := range first.Messages {
		prompt.WriteString(message.Content)
	}
	for _, name := range []string{"plugin.echo", dianaNotesFamilyName, dianaWorkFamilyName} {
		if !strings.Contains(prompt.String(), "- "+name+"(") {
			t.Errorf("deferred tool %s missing from catalog", name)
		}
	}
	for _, name := range adminChatSessionBoundTools {
		if declared[name] || strings.Contains(prompt.String(), "- "+name+"(") {
			t.Errorf("session-bound tool %s leaked into admin chat", name)
		}
	}
}

func TestAdminChatPlanOnlyOverridesOneRun(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	plan := &agentSequenceLLMProvider{responses: []string{`{"action":"final","content":"plan"}`}}
	regular := &agentSequenceLLMProvider{responses: []string{`{"action":"final","content":"regular"}`}}
	r := NewRuntime(BotConfig{ID: "bot"}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return regular, nil })
	defer r.closeAgentRegistryCache()
	req := agent.Request{Messages: AdminChatMessages([]llm.Message{{Role: llm.RoleUser, Content: "hello"}})}
	res, err := r.RunAdminChat(WithAdminChatPlan(t.Context(), plan), "bot", req)
	if err != nil || res.Text != "plan" || len(regular.requests) != 0 {
		t.Fatalf("plan routing: %v %v", res, err)
	}
	res, err = r.RunAdminChat(t.Context(), "bot", req)
	if err != nil || res.Text != "regular" || len(plan.requests) != 1 {
		t.Fatalf("regular routing: %v %v", res, err)
	}
}
