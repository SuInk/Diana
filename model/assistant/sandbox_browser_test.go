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
				for _, name := range []string{"browser_eval", "browser_select", "list_files", "bash"} {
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

func TestBrowserPermissionsMigrateAndRoundTrip(t *testing.T) {
	for _, tc := range []struct{ raw, browser, sandbox string }{
		{`{}`, BoxAccessOwner, BoxAccessOff},
		{`{"agent_sandbox_browser_enabled":true}`, BoxAccessOwner, BoxAccessAll},
		{`{"agent_browser_access":"all"}`, BoxAccessOwner, BoxAccessAll},
		{`{"agent_browser_access":"owner"}`, BoxAccessOwner, BoxAccessOff},
		{`{"agent_sandbox_browser_enabled":true,"agent_browser_access":"off"}`, BoxAccessOff, BoxAccessOff},
		{`{"agent_browser_access":"all","agent_sandbox_browser_access":"off"}`, BoxAccessOwner, BoxAccessOff},
		{`{"agent_browser_access":"off","agent_sandbox_browser_access":"all"}`, BoxAccessOff, BoxAccessAll},
		{`{"agent_browser_access":"owner","agent_sandbox_browser_access":"owner"}`, BoxAccessOwner, BoxAccessOwner},
		{`{"agent_browser_access":"off","agent_sandbox_browser_access":"bad"}`, BoxAccessOff, BoxAccessOff},
	} {
		var cfg BotConfig
		if err := json.Unmarshal([]byte(tc.raw), &cfg); err != nil {
			t.Fatal(err)
		}
		cfg = cfg.WithDefaults()
		out, err := json.Marshal(cfg)
		if err != nil || strings.Contains(string(out), "agent_sandbox_browser_enabled") {
			t.Fatalf("persist legacy key or marshal error: %v", err)
		}
		for _, got := range []BotConfig{cfg, ConfigFromPayload(PayloadFromConfig(cfg), BotConfig{})} {
			if got.AgentBrowserAccess != tc.browser || got.AgentSandboxBrowserAccess != tc.sandbox {
				t.Errorf("%s -> browser=%q sandbox=%q", tc.raw, got.AgentBrowserAccess, got.AgentSandboxBrowserAccess)
			}
		}
	}
}

func TestIndependentBrowserPermissions(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	r := &Runtime{}
	r.SetBrowserBox(screenshotTakeoverBrowser{})
	r.SetBrowserControl(stubBrowserControl{})
	defer func() {
		if r.sandboxBrowsers != nil {
			r.sandboxBrowsers.Stop()
		}
	}()
	event := MessageEvent{Kind: EventKindGroup, UserID: "member", GroupID: "20001"}
	for _, tc := range []struct {
		name, browser, sandbox     string
		owner, loggedIn, temporary bool
	}{
		{"owner-both", BoxAccessOwner, BoxAccessOwner, true, true, true},
		{"owner-all", BoxAccessOwner, BoxAccessAll, true, true, true},
		{"owner-sandbox-only", BoxAccessOff, BoxAccessOwner, true, false, true},
		{"owner-logged-in-only", BoxAccessOwner, BoxAccessOff, true, true, false},
		{"owner-off", BoxAccessOff, BoxAccessOff, true, false, false},
		{"member-owner-only", BoxAccessOwner, BoxAccessOwner, false, false, false},
		{"member-sandbox-only", BoxAccessOff, BoxAccessAll, false, false, true},
		{"member-all", BoxAccessOwner, BoxAccessAll, false, false, true},
		{"safe", BoxAccessOwner, BoxAccessAll, true, false, false},
		{"disabled", BoxAccessOff, BoxAccessAll, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := BotConfig{AgentMode: AgentModeStandard, AgentBrowserAccess: tc.browser, AgentSandboxBrowserAccess: tc.sandbox}
			if tc.name == "safe" {
				cfg.AgentMode = AgentModeSafe
			}
			if tc.name == "disabled" {
				cfg.AgentBrowserOperationAccess.Mode = BrowserAccessDisabled
			}
			registry, err := r.newAgentRegistry(context.Background(), cfg.WithDefaults(), event, RelationshipPolicy{Owner: tc.owner})
			if err != nil {
				t.Fatal(err)
			}
			defer registry.Close()
			for _, name := range []string{"browser_eval", "browser_ext_tabs", "browser_select"} {
				if _, ok := registry.Get(name); ok != tc.loggedIn {
					t.Errorf("%s visibility = %t", name, ok)
				}
			}
			for _, prefix := range []string{"", "sandbox_"} {
				second := prefix != ""
				want := tc.loggedIn || tc.temporary
				if second {
					want = tc.loggedIn && tc.temporary
				}
				for _, name := range []string{"browser", "browser_open", "browser_click", "browser_tabs", "browser_screenshot", "browser_navigate", "browser_wait", "browser_type", "browser_upload", "browser_scroll", "browser_text", "browser_press_key", "browser_captcha"} {
					tool, ok := registry.Get(prefix + name)
					if ok != want {
						t.Errorf("%s%s visibility = %t", prefix, name, ok)
					}
					if !ok || name != "browser_click" {
						continue
					}
					props := tool.(interface{ InputSchema() map[string]any }).InputSchema()["properties"].(map[string]any)
					if _, indexed := props["index"]; indexed != (second || !tc.loggedIn) {
						t.Errorf("%s%s sandbox index = %t", prefix, name, indexed)
					}
				}
			}
			for _, name := range []string{"sandbox_browser_eval", "sandbox_browser_select", "sandbox_browser_ext_open"} {
				if _, ok := registry.Get(name); ok {
					t.Errorf("unexpected %s", name)
				}
			}
		})
	}
}
