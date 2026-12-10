package assistant

import (
	"strings"
	"testing"
)

func TestParticipationLevelRulesReplaceDimensions(t *testing.T) {
	rules := map[ChatInLevel]string{
		ChatInLevelLow: "闲聊档位：low", ChatInLevelMedium: "闲聊档位：medium",
		ChatInLevelHigh: "闲聊档位：high", ChatInLevelMax: "闲聊档位：always",
	}
	for level, want := range rules {
		prompt := (BotConfig{ChatInLevel: level}).participationPreferences().prompt()
		if !strings.Contains(prompt, want) || strings.Contains(prompt, "should_reply") {
			t.Fatalf("level=%s rule missing", level)
		}
		for _, banned := range []string{"主动参与=", "闲聊接话=", "算术平均"} {
			if strings.Contains(prompt, banned) {
				t.Fatalf("level=%s still requests %q", level, banned)
			}
		}
	}
}
