package assistant

import (
	"encoding/json"
	"testing"
)

func TestReplyMergeThresholdConfigRoundTrip(t *testing.T) {
	if DefaultBotConfig().ReplyMergeConfidencePercent != 75 || (BotConfig{}).WithDefaults().ReplyMergeConfidencePercent != 75 {
		t.Fatal("default merge threshold must be 75 percent")
	}
	cfg := BotConfig{ReplyMergeConfidencePercent: 82}.WithDefaults()
	raw, err := json.Marshal(PayloadFromConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	var payload ConfigPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if got := ConfigFromPayload(payload, BotConfig{}).WithDefaults().ReplyMergeConfidencePercent; got != 82 {
		t.Fatalf("round trip threshold=%d", got)
	}
	for _, tc := range []struct{ input, want int }{{-1, 75}, {0, 75}, {1, 1}, {100, 100}, {101, 100}} {
		if got := (BotConfig{ReplyMergeConfidencePercent: tc.input}).WithDefaults().ReplyMergeConfidencePercent; got != tc.want {
			t.Fatalf("input=%d threshold=%d want=%d", tc.input, got, tc.want)
		}
	}
	if got := DefaultGroupConfig("g", cfg).ReplyMergeConfidencePercent; got != 0 {
		t.Fatalf("new group must inherit dynamically, got %d", got)
	}
}
