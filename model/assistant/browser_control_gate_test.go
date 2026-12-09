// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/browserctl"
)

type stubBrowserControl struct{}

func (stubBrowserControl) Ready() bool { return true }

func (stubBrowserControl) Dispatch(context.Context, browserctl.Command) (browserctl.Result, error) {
	return browserctl.Result{OK: true}, nil
}

// 机器人这一侧没有单独的开关：注入了控制面、不在安全模式就交出句柄。
func TestBrowserControlGateFollowsBridgeAndMode(t *testing.T) {
	runtime := &Runtime{}
	standard := BotConfig{AgentMode: AgentModeStandard}
	safe := BotConfig{AgentMode: AgentModeSafe}

	if runtime.browserControlFor(standard) != nil {
		t.Fatal("没有控制面时不该交出句柄")
	}
	runtime.SetBrowserControl(stubBrowserControl{})
	if runtime.browserControlFor(standard) == nil {
		t.Fatal("标准模式应交出句柄")
	}
	if runtime.browserControlFor(safe) != nil {
		t.Fatal("安全模式不该交出句柄")
	}
}

func TestAgentRegistryConfigCarriesBridgeInStandardMode(t *testing.T) {
	runtime := &Runtime{}
	runtime.SetBrowserControl(stubBrowserControl{})
	var _ agent.BrowserControlBridge = stubBrowserControl{}

	if runtime.agentRegistryConfig(BotConfig{AgentMode: AgentModeSafe}.WithDefaults(), MessageEvent{}, false).BrowserControl != nil {
		t.Fatal("安全模式下注册表配置里不该带控制面")
	}
	if runtime.agentRegistryConfig(BotConfig{AgentMode: AgentModeStandard}.WithDefaults(), MessageEvent{}, false).BrowserControl == nil {
		t.Fatal("标准模式下注册表配置里应带上控制面")
	}
}
