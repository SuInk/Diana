// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"testing"

	"github.com/SuInk/diana/model/agent"
)

// 写入跟着模式走：标准模式能写，安全模式不能，要真的落到 agent.Config。
func TestAgentRegistryConfigFileWriteFollowsMode(t *testing.T) {
	runtime := &Runtime{}
	for mode, want := range map[string]bool{AgentModeStandard: true, AgentModeSafe: false} {
		cfg := BotConfig{AgentMode: mode}.WithDefaults()
		if got := runtime.agentRegistryConfig(cfg, MessageEvent{}, false).FileWriteEnabled; got != want {
			t.Fatalf("mode %s reached agent config with FileWriteEnabled=%v", mode, got)
		}
	}
}

// 本地文件工具一个都不该出现在非主人的白名单里。
//
// 身份这一层挡的是「谁的会话里能出现这些工具」。它挡不住提示注入——群里别人的
// 消息和主人的消息在同一个上下文里，模型是读完那些之后才决定调用的——所以配置
// 那一层（安全模式、工作区容器档位）才是真正的边界。但这一层仍然必须在：少了它，
// 任何人跟机器人说话都能让它读写宿主机上的文件。
//
// read 在群里另外放行，但只读得到本群的文件，见 TestMemberReadIsLimitedToGroupFiles。
func TestLocalFileToolsAreOwnerOnly(t *testing.T) {
	allowed := RelationshipPolicy{}.allowedAgentToolNames()
	if allowed == nil {
		t.Fatal("a non-owner policy returned the unfiltered (owner) allowlist")
	}
	for _, name := range []string{"read", "list_files", "grep", "find_files", "write", "edit", "bash"} {
		if allowed[name] {
			t.Fatalf("%s is reachable by non-owners", name)
		}
	}
	// 反过来确认主人这一侧不过滤，否则上面那条会因为「大家都没有」而假通过。
	if (RelationshipPolicy{Owner: true}).allowedAgentToolNames() != nil {
		t.Fatal("the owner policy is no longer unfiltered; this test's premise changed")
	}
}

// 安全模式下注册表里不该有写工具，但只读那几个必须还在。
func TestOwnerRegistryFileWriteFollowsMode(t *testing.T) {
	runtime := &Runtime{}
	for mode, enabled := range map[string]bool{AgentModeStandard: true, AgentModeSafe: false} {
		cfg := BotConfig{AgentMode: mode}.WithDefaults()
		registry, err := agent.NewDefaultToolRegistry(runtime.agentRegistryConfig(cfg, MessageEvent{}, false))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"write", "edit"} {
			if _, ok := registry.Get(name); ok != enabled {
				t.Fatalf("mode %s: %s registered = %v", mode, name, ok)
			}
		}
		for _, name := range []string{"grep", "find_files"} {
			if _, ok := registry.Get(name); !ok {
				t.Fatalf("mode %s: read-only %s went missing", mode, name)
			}
		}
	}
}
