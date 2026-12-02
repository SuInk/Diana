// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
	"time"
)

func TestPortraitTimezoneOnlyAcceptsResolvableZones(t *testing.T) {
	now := time.Date(2026, 9, 16, 1, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		value string
		keep  bool
	}{
		{"Europe/Berlin", true},
		{"Asia/Shanghai", true},
		{"UTC", true},
		{"在德国", false},
		{"UTC+2", false},
		{"比机器人晚六小时", false},
	} {
		trait, ok := NormalizePortraitTrait(UserPortraitTrait{Field: PortraitFieldTimezone, Value: tc.value, Source: PortraitSourceStated, Confidence: 0.95}, now)
		if ok != tc.keep {
			t.Fatalf("value %q kept=%v, want %v", tc.value, ok, tc.keep)
		}
		if ok && trait.Label != "时区" {
			t.Fatalf("label = %q", trait.Label)
		}
	}
	if field, _ := NormalizePortraitField("tz"); field != PortraitFieldTimezone {
		t.Fatalf("alias tz = %q", field)
	}
}

func TestPortraitTimezoneLookupAndOffset(t *testing.T) {
	traits := []UserPortraitTrait{
		{Field: PortraitFieldResidence, Value: "柏林"},
		{Field: PortraitFieldTimezone, Value: "Europe/Berlin"},
	}
	location := PortraitTimezone(traits)
	if location == nil || location.String() != "Europe/Berlin" {
		t.Fatalf("location = %v", location)
	}
	if PortraitTimezone([]UserPortraitTrait{{Field: PortraitFieldResidence, Value: "柏林"}}) != nil {
		t.Fatal("residence alone must not produce a timezone")
	}
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip("tzdata unavailable")
	}
	now := time.Date(2026, 9, 16, 1, 30, 0, 0, time.UTC)
	if got := FormatTimezoneOffset(now, location, shanghai); got != "比你晚 6 小时" {
		t.Fatalf("berlin vs shanghai = %q", got)
	}
	if got := FormatTimezoneOffset(now, shanghai, shanghai); got != "和你所在时区相同" {
		t.Fatalf("same zone = %q", got)
	}
	kathmandu, err := time.LoadLocation("Asia/Kathmandu")
	if err == nil {
		if got := FormatTimezoneOffset(now, kathmandu, shanghai); got != "比你晚 2 小时 15 分" {
			t.Fatalf("kathmandu vs shanghai = %q", got)
		}
	}
}

func TestRuntimeClockPromptDoesNotInjectPortraitTimezone(t *testing.T) {
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skipf("时区库不可用：%v", err)
	}
	now := time.Date(2026, 9, 21, 2, 0, 0, 0, shanghai)
	runtime := NewRuntime(BotConfig{Timezone: "Asia/Shanghai", ReplyGate: &ReplyGate{Timezone: "Asia/Shanghai"}}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	runtime.now = func() time.Time { return now }

	event := MessageEvent{
		Kind:              EventKindPrivate,
		UserID:            "u1",
		userProfileLoaded: true,
		userProfile:       UserMemoryProfile{Portrait: []UserPortraitTrait{{Field: PortraitFieldTimezone, Value: "Europe/Berlin", UpdatedAt: now.Add(-24 * time.Hour)}}},
	}
	prompt := runtime.runtimeClockPrompt(event)
	if strings.Contains(prompt, "Europe/Berlin") || strings.Contains(prompt, "当前发言者所在时区") {
		t.Fatalf("runtimeClockPrompt must not inject portrait timezone: %s", prompt)
	}
}
