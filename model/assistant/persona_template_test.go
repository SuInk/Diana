// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func TestPersonaTemplateUsesConfiguredNameWithoutMutatingSource(t *testing.T) {
	const source = "# {{name}}\n{{name}}喜欢星空，{{other}}保持原样。"
	cfg := BotConfig{Name: "星河", GroupTriggers: []string{"小助手"}, SystemPrompt: source}
	if got := cfg.personaPrompt(); got != "星河喜欢星空，{{other}}保持原样。" {
		t.Fatal(got)
	}
	oldKey := stickerPersonaKey(cfg)
	cfg.Name = "月光"
	if got := cfg.personaPrompt(); !strings.HasPrefix(got, "月光喜欢星空") {
		t.Fatal(got)
	}
	if stickerPersonaKey(cfg) == oldKey {
		t.Fatal("rename must invalidate the resolved persona cache")
	}
	if cfg.SystemPrompt != source {
		t.Fatal("stored template changed")
	}
	cfg.Name = "{{name}}的朋友"
	if got := cfg.personaPrompt(); !strings.HasPrefix(got, "{{name}}的朋友喜欢星空") {
		t.Fatal(got)
	}
	cfg.Name = " "
	if got := cfg.personaPrompt(); !strings.HasPrefix(got, DefaultProfileName+"喜欢星空") {
		t.Fatal(got)
	}
	cfg.SystemPrompt = "固定名字"
	if cfg.personaPrompt() != cfg.SystemPrompt {
		t.Fatal("plain persona changed")
	}
}

func TestStripLeadingPersonaTitle(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "strips builtin h1 and blank lines",
			in:   "# 内置默认\n\n## 基本设定\n\n你是 Diana。",
			want: "## 基本设定\n\n你是 Diana。",
		},
		{
			name: "handles crlf and leading blanks",
			in:   "\r\n# 猫娘\r\n   \r\n## 基本设定\r\n正文",
			want: "## 基本设定\r\n正文",
		},
		{
			name: "keeps h2 heading untouched",
			in:   "## 基本设定\n\n你是 Diana。",
			want: "## 基本设定\n\n你是 Diana。",
		},
		{
			name: "keeps hashtag without space untouched",
			in:   "#标签\n正文",
			want: "#标签\n正文",
		},
		{
			name: "keeps single title line when no body exists",
			in:   "# 只有标题\n   \n",
			want: "# 只有标题\n   \n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripLeadingPersonaTitle(tc.in); got != tc.want {
				t.Fatalf("stripLeadingPersonaTitle(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPersonaTemplateRuntimeAndResidentPreviewFollowRename(t *testing.T) {
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, name := range []string{"星河", "月光"} {
		r.SetProfiles(ProfileSet{Profiles: []BotConfig{{ID: "bot-a", Name: name, Platform: PlatformOneBotV11, BotAccount: "42", GroupTriggers: []string{"小助手"}, SystemPrompt: "# {{name}}\n{{name}}喜欢星空。"}}})
		prompt := r.systemPrompt(MessageEvent{ProfileID: "bot-a", Kind: EventKindGroup, GroupID: "123"}, nil)
		if !strings.HasPrefix(prompt, name+"喜欢星空。") || strings.Contains(prompt, "{{name}}") || strings.HasPrefix(prompt, "# ") {
			t.Fatalf("unresolved runtime persona: %.200s", prompt)
		}
		snapshot := r.ResidentContextForGroup(context.Background(), "bot-a", "123")
		persona := residentBlock(snapshot, ResidentBlockPersona)
		if persona.Content != name+"喜欢星空。" {
			t.Fatal(persona.Content)
		}
		if strings.Contains(residentBlock(snapshot, ResidentBlockPromptRules).Content, "喜欢星空") {
			t.Fatal("persona counted twice")
		}
	}
}

func TestLivePersonaNameTemplate(t *testing.T) {
	client := liveLLMClient(t)
	r := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, name := range []string{"星河", "月光"} {
		r.SetProfiles(ProfileSet{Profiles: []BotConfig{{ID: "bot-a", Name: name, Platform: PlatformOneBotV11, BotAccount: "42", GroupTriggers: []string{"小助手"}, SystemPrompt: "# {{name}}\n{{name}}喜欢星空，说话简短。"}}})
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		resp, err := client.Generate(ctx, llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: r.systemPrompt(MessageEvent{ProfileID: "bot-a", Kind: EventKindPrivate}, nil)},
			{Role: llm.RoleUser, Content: "你叫什么名字？只说自己的名字。"},
		}})
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(resp.Text, name) || strings.Contains(resp.Text, "{{name}}") || strings.Contains(resp.Text, "小助手") {
			t.Fatalf("name=%s reply=%s", name, resp.Text)
		}
		t.Logf("name=%s reply=%s", name, resp.Text)
	}
}

func TestPersonaTemplateGroupOverrideAndLibraryPreserveToken(t *testing.T) {
	const source = "# {{name}}\n{{name}}喜欢星空。"
	r := NewRuntime(BotConfig{Name: "星河", SystemPrompt: "机器人默认人设"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	r.SetGroupConfigStore(&stubGroupConfigStore{configs: map[string]GroupConfig{"123": {GroupID: "123", SystemPrompt: source}}})
	if prompt := r.systemPrompt(MessageEvent{Kind: EventKindGroup, GroupID: "123"}, nil); !strings.HasPrefix(prompt, "星河喜欢星空。") || strings.HasPrefix(prompt, "# ") {
		t.Fatalf("group override unresolved: %.200s", prompt)
	}
	_, result := (PersonaSet{}).Import([]Persona{{Name: "星空人设", SystemPrompt: source}}, time.Now())
	if len(result.Imported) != 1 || result.Imported[0].SystemPrompt != source {
		t.Fatalf("library changed template: %+v", result)
	}
}

func TestDefaultPersonaUsesNameThroughout(t *testing.T) {
	cfg := BotConfig{Name: "星河", SystemPrompt: defaultSystemPrompt}
	if strings.HasPrefix(defaultSystemPrompt, "# ") || !strings.HasPrefix(defaultSystemPrompt, "## 基本设定") || !strings.Contains(defaultSystemPrompt, "你是 {{name}}") {
		t.Fatalf("default persona should start from H2 and retain name tokens: %.80q", defaultSystemPrompt)
	}
	prompt := cfg.personaPrompt()
	if strings.Contains(prompt, "# 内置默认") || !strings.HasPrefix(prompt, "## 基本设定") {
		t.Fatalf("default persona should start from H2 without H1 title: %.80q", prompt)
	}
	if !strings.Contains(prompt, "你是 星河") || strings.Contains(prompt, "Diana") || strings.Contains(prompt, "{{name}}") {
		t.Fatal("default persona should follow the configured identity")
	}
}

func TestEveryBuiltinPersonaUsesNameVariable(t *testing.T) {
	wantNames := []string{"Diana", "真人感", "猫娘", "鲸鱼娘", "助手", "女友", "男友"}
	personas := BuiltinPersonas()
	if len(personas) != len(wantNames) {
		t.Fatal("unexpected builtin catalog size")
	}
	for i, persona := range personas {
		if persona.Name != wantNames[i] {
			t.Fatalf("unexpected label: %q", persona.Name)
		}
		if strings.HasPrefix(persona.SystemPrompt, "# ") || !strings.HasPrefix(persona.SystemPrompt, "## 基本设定\n") || !strings.Contains(persona.SystemPrompt, "你是 {{name}}") {
			t.Fatalf("%s should start with H2 and retain name token: %.80q", persona.Name, persona.SystemPrompt)
		}
		cfg := BotConfig{Name: "星河", SystemPrompt: persona.SystemPrompt}
		resolved := cfg.personaPrompt()
		if strings.HasPrefix(resolved, "# ") || !strings.HasPrefix(resolved, "## ") || !strings.Contains(resolved, "你是 星河") {
			t.Fatalf("%s did not resolve configured name cleanly: %.80q", persona.Name, resolved)
		}
	}
}
