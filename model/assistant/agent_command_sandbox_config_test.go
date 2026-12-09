// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "testing"

// 联网开关要真的从机器人配置走到 agent.Config；沙盒模式不再可配，留空按 auto。
func TestAgentRegistryConfigCarriesTheSandboxNetworkSwitch(t *testing.T) {
	runtime := &Runtime{}
	cfg := BotConfig{AgentCommandSandboxAllowNetwork: true}.WithDefaults()
	if !runtime.agentRegistryConfig(cfg, MessageEvent{}, false).CommandSandboxAllowNetwork {
		t.Fatal("CommandSandboxAllowNetwork did not reach the agent config")
	}
}

// 配置往返不能把联网开关丢掉：控制台改完保存一次就复原，等于开关是坏的。
func TestConfigPayloadRoundTripKeepsTheSandboxNetworkSwitch(t *testing.T) {
	cfg := BotConfig{AgentCommandSandboxAllowNetwork: true}.WithDefaults()
	if !ConfigFromPayload(PayloadFromConfig(cfg), BotConfig{}).AgentCommandSandboxAllowNetwork {
		t.Fatal("round trip lost the sandbox network switch")
	}
}
