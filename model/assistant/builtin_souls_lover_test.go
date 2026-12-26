// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

// 女友、男友人设的恋人只能是主人账号；没配主人时谁都不是恋人，开头的身份仍要留着。
func TestLoverSoulsBindLoverToOwner(t *testing.T) {
	for _, id := range []string{"builtin:girlfriend", "builtin:boyfriend"} {
		var prompt string
		for _, persona := range BuiltinPersonas() {
			if persona.ID == id {
				prompt = persona.SystemPrompt
			}
		}
		cfg := DefaultBotConfig()
		cfg.Name = "小助手"
		cfg.SystemPrompt = prompt
		cfg.OwnerID = "100200001"
		if got := cfg.personaPrompt(); !strings.Contains(got, "100200001 是你的恋人") {
			t.Fatalf("%s: 恋人没有指向主人账号：%q", id, got)
		}
		cfg.OwnerID = ""
		if got := cfg.personaPrompt(); strings.Contains(got, "是你的恋人") || !strings.HasPrefix(got, "## 基本设定\n\n你是 小助手，") {
			t.Fatalf("%s: 没配主人时的开头不对：%q", id, got)
		}
	}
}
