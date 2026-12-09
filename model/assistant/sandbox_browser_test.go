// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestGroupMembersGetPublicSandboxBrowser(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	runtime := &Runtime{}
	runtime.SetBrowserBox(screenshotTakeoverBrowser{})
	group := MessageEvent{Kind: EventKindGroup, UserID: "member", GroupID: "20001"}
	for _, tc := range []struct {
		name    string
		cfg     BotConfig
		event   MessageEvent
		owner   bool
		sandbox bool
	}{
		{"member-group", BotConfig{AgentMode: AgentModeStandard, AgentBrowserAccess: BoxAccessAll}, group, false, true},
		{"member-private", BotConfig{AgentMode: AgentModeStandard, AgentBrowserAccess: BoxAccessAll}, MessageEvent{Kind: EventKindPrivate, UserID: "member"}, false, true},
		{"owner-only-by-default", BotConfig{AgentMode: AgentModeStandard}, group, false, false},
		{"off", BotConfig{AgentMode: AgentModeStandard, AgentBrowserAccess: BoxAccessOff}, group, false, false},
		{"safe-mode", BotConfig{AgentMode: AgentModeSafe, AgentBrowserAccess: BoxAccessAll}, group, false, false},
		{"operations-disabled", BotConfig{AgentMode: AgentModeStandard, AgentBrowserAccess: BoxAccessAll, AgentBrowserOperationAccess: BrowserOperationAccess{Mode: BrowserAccessDisabled}}, group, false, false},
		{"owner", BotConfig{AgentMode: AgentModeStandard, AgentBrowserAccess: BoxAccessAll}, group, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry, err := runtime.newAgentRegistry(context.Background(), tc.cfg.WithDefaults(), tc.event, RelationshipPolicy{Owner: tc.owner})
			if err != nil {
				t.Fatal(err)
			}
			defer registry.Close()
			if !tc.owner {
				for _, name := range []string{"browser_open", "browser_click", "browser_type", "browser_scroll", "browser_wait", "browser_screenshot"} {
					if _, got := registry.Get(name); got != tc.sandbox {
						t.Fatalf("%s visible=%v want %v", name, got, tc.sandbox)
					}
				}
				for _, name := range []string{"browser_eval", "browser_select", "read", "bash"} {
					if _, got := registry.Get(name); got {
						t.Fatalf("member got %s", name)
					}
				}
			}
			click, ok := registry.Get("browser_click")
			if !ok {
				return
			}
			_, indexed := click.(interface{ InputSchema() map[string]any }).InputSchema()["properties"].(map[string]any)["index"]
			if indexed != tc.sandbox {
				t.Fatalf("click index=%v want %v", indexed, tc.sandbox)
			}
		})
	}
	if runtime.sandboxBrowsers != nil {
		runtime.sandboxBrowsers.Stop()
	}
}

// 「关闭」档连主人也不给交互式浏览器：内置浏览器、扩展和 browser_open 这组都不接。
func TestBrowserAccessOffHidesOwnerBrowsers(t *testing.T) {
	runtime := &Runtime{}
	runtime.SetBrowserBox(stubBuiltinBrowser{url: "http://127.0.0.1:1234"})
	runtime.SetBrowserControl(stubBrowserControl{})
	off := BotConfig{AgentMode: AgentModeStandard, AgentBrowserAccess: BoxAccessOff}.WithDefaults()
	if runtime.browserBoxFor(off) != nil || runtime.browserControlFor(off) != nil || !runtime.browserToolsDisabledFor(off) {
		t.Fatal("关闭档仍然交出了浏览器")
	}
	owner := BotConfig{AgentMode: AgentModeStandard}.WithDefaults()
	if runtime.browserBoxFor(owner) == nil || runtime.browserControlFor(owner) == nil {
		t.Fatal("默认的仅主人档没交出浏览器")
	}
}

// 旧的「允许群友使用沙箱浏览器」打开过的，升级后是「所有人」；没开过的是「仅主人」。
// 换算完旧字段清空，保存时不再输出。
func TestLegacySandboxBrowserSwitchMigratesToBrowserAccess(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want string
	}{
		{`{"agent_sandbox_browser_enabled":true}`, BoxAccessAll},
		{`{}`, BoxAccessOwner},
		{`{"agent_sandbox_browser_enabled":true,"agent_browser_access":"off"}`, BoxAccessOff},
	} {
		var cfg BotConfig
		if err := json.Unmarshal([]byte(tc.raw), &cfg); err != nil {
			t.Fatal(err)
		}
		cfg = cfg.WithDefaults()
		if cfg.AgentBrowserAccess != tc.want {
			t.Fatalf("%s -> %q, want %q", tc.raw, cfg.AgentBrowserAccess, tc.want)
		}
		out, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "agent_sandbox_browser_enabled") {
			t.Fatalf("legacy key still written: %s", out)
		}
		if restored := ConfigFromPayload(PayloadFromConfig(cfg), BotConfig{}); restored.AgentBrowserAccess != tc.want {
			t.Fatalf("round trip lost browser access: %q", restored.AgentBrowserAccess)
		}
	}
}
