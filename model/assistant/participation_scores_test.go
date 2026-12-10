package assistant

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParticipationThresholdConfigurationRoundTrip(t *testing.T) {
	for _, raw := range []string{
		`{"desire":75}`,
		`{"desire":75,"relevance_threshold":0,"substance_threshold":90}`,
		`{"desire":75,"relevance_threshold":80,"substance_threshold":40}`,
	} {
		var original ParticipationPreferences
		if err := json.Unmarshal([]byte(raw), &original); err != nil {
			t.Fatal(err)
		}
		cfg := BotConfig{Participation: &original}.WithDefaults()
		data, err := json.Marshal(PayloadFromConfig(cfg))
		if err != nil {
			t.Fatal(err)
		}
		var payload ConfigPayload
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatal(err)
		}
		restored := ConfigFromPayload(payload, BotConfig{}).participationPreferences()
		if restored.relevanceThreshold() != original.relevanceThreshold() || restored.substanceThreshold() != original.substanceThreshold() {
			t.Fatal("score thresholds changed during config round trip")
		}
		if original.RelevanceThreshold != nil {
			*cfg.Participation.RelevanceThreshold = 50
			if *original.RelevanceThreshold == 50 {
				t.Fatal("threshold pointer aliases input")
			}
		}
	}
	if (ParticipationPreferences{}).substanceThreshold() != 60 {
		t.Fatal("old config lost default")
	}
	low, high := -10, 110
	normalized := copyParticipation(&ParticipationPreferences{RelevanceThreshold: &low, SubstanceThreshold: &high})
	if *normalized.RelevanceThreshold != 0 || *normalized.SubstanceThreshold != 100 {
		t.Fatal("thresholds not clamped")
	}
}

func TestParticipationThresholdGroupOverridesAndPrompt(t *testing.T) {
	r90, s80, r40, s60 := 90, 80, 40, 60
	base := BotConfig{Participation: &ParticipationPreferences{Desire: 75, RelevanceThreshold: &r90, SubstanceThreshold: &s80}}
	r := NewRuntime(base, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{
		"custom":  {GroupID: "custom", Participation: &ParticipationPreferences{Desire: 75, RelevanceThreshold: &r40, SubstanceThreshold: &s60}},
		"inherit": {GroupID: "inherit"},
	}})
	for _, group := range []string{"custom", "inherit"} {
		cfg := r.effectiveConfigForEvent(MessageEvent{Kind: EventKindGroup, GroupID: group})
		prefs := cfg.participationPreferences()
		wantR, wantS := 90, 80
		if group == "custom" {
			wantR, wantS = 40, 60
		}
		if prefs.relevanceThreshold() != wantR || prefs.substanceThreshold() != wantS {
			t.Fatal("group thresholds not applied")
		}
		for _, want := range []string{"本轮回应提问", "闲聊档位"} {
			if !strings.Contains(prefs.prompt(), want) {
				t.Fatalf("prompt missing %s", want)
			}
		}
	}
}
