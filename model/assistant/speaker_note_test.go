package assistant

import (
	"strings"
	"testing"
	"time"
)

func newSpeakerNoteTestRuntime(t *testing.T) (*Runtime, *memoryUserMemoryStore) {
	t.Helper()
	runtime := NewRuntime(BotConfig{ID: "bot-main", BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	store := newMemoryUserMemoryStore()
	runtime.SetUserMemoryStore(store)
	return runtime, store
}

func TestPortraitNoteKeepsLongerSentence(t *testing.T) {
	note := strings.Repeat("在波兰读博", 20) // 100 字，超过普通画像栏的 60 字
	trait, ok := NormalizePortraitTrait(UserPortraitTrait{Field: PortraitFieldNote, Value: note}, time.Now())
	if !ok || trait.Value != note || trait.Label != "一句话印象" {
		t.Fatalf("note trait = %+v ok=%v", trait, ok)
	}
	if got := PortraitNote([]UserPortraitTrait{trait}); got != note {
		t.Fatalf("PortraitNote = %q", got)
	}
}

func TestApplyDreamSpeakerNotesOnlyWritesBatchParticipants(t *testing.T) {
	runtime, store := newSpeakerNoteTestRuntime(t)
	store.profiles["100201"] = UserMemoryProfile{UserID: "100201", BotProfileID: "bot-main", MessageCount: 7}
	sample := MessageEvent{ProfileID: "bot-main", Kind: EventKindGroup, GroupID: "100200"}
	participants := map[string]string{"100201": "小鱼"}

	changes := runtime.applyDreamSpeakerNotes(sample, []dreamSpeakerNote{
		{UserID: "100201", Note: "在波兰读博，比这边慢 7 小时，爱吃辣"},
		{UserID: "100299", Note: "本批没发言，不该写"},
	}, participants)

	if len(changes) != 1 || changes[0].UserID != "100201" || changes[0].Field != string(PortraitFieldNote) {
		t.Fatalf("changes = %+v", changes)
	}
	profile := store.profiles["100201"]
	if got := PortraitNote(profile.Portrait); got != "在波兰读博，比这边慢 7 小时，爱吃辣" {
		t.Fatalf("note = %q", got)
	}
	if profile.MessageCount != 7 {
		t.Fatalf("做梦补写不该算一次互动，message_count = %d", profile.MessageCount)
	}
	if _, ok := store.profiles["100299"]; ok {
		t.Fatal("没在本批发言的人不该被写入")
	}

	// 内容没变时不重写，也不进账本。
	again := runtime.applyDreamSpeakerNotes(sample, []dreamSpeakerNote{{UserID: "100201", Note: "在波兰读博，比这边慢 7 小时，爱吃辣"}}, participants)
	if len(again) != 0 {
		t.Fatalf("unchanged note should be skipped, got %+v", again)
	}
}

func TestSpeakerNotePromptOnlyForCurrentSpeakerWithNote(t *testing.T) {
	runtime, store := newSpeakerNoteTestRuntime(t)
	store.profiles["100201"] = UserMemoryProfile{UserID: "100201", BotProfileID: "bot-main",
		Portrait: []UserPortraitTrait{{Field: PortraitFieldNote, Label: "一句话印象", Value: "在波兰读博，比这边慢 7 小时"}}}
	store.profiles["100202"] = UserMemoryProfile{UserID: "100202", BotProfileID: "bot-main",
		Portrait: []UserPortraitTrait{{Field: PortraitFieldOccupation, Label: "职业", Value: "学生"}}}

	got := runtime.speakerNotePrompt(MessageEvent{ProfileID: "bot-main", UserID: "100201"})
	if got != "<speaker_note>在波兰读博，比这边慢 7 小时</speaker_note>" {
		t.Fatalf("prompt = %q", got)
	}
	if got := runtime.speakerNotePrompt(MessageEvent{ProfileID: "bot-main", UserID: "100202"}); got != "" {
		t.Fatalf("没有一句话印象时不该注入，got %q", got)
	}
}

func TestDreamBotTimezoneLabel(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Skip(err)
	}
	if got := dreamBotTimezoneLabel(loc, time.Date(2026, 12, 21, 1, 35, 0, 0, loc)); got != "Asia/Shanghai（UTC+08:00）" {
		t.Fatalf("label = %q", got)
	}
}
