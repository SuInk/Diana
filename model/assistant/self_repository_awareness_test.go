// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

const testRepositoryURL = "https://github.com/SuInk/Diana"

// 主聊天 head 不再有 <identity> 段：名字和触发词并进 <rules>，项目仓库地址不写，
// 要的时候用 version 查。单独一段身份事实会让模型把自己往开源程序上想，和人设抢
// 自我认知。head 仍对同群所有发言者一字不差。
func TestChatGatewayHeadHasNameRuleWithoutRepository(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Name = "Diana"
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetBuildInfo(BuildInfo{Version: "v1.0.0", RepositoryURL: testRepositoryURL})

	member := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001"}
	owner := MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2002"}
	headMember, _ := rt.chatGatewaySystemPromptParts(member, nil, cfg, RelationshipPolicy{})
	headOwner, _ := rt.chatGatewaySystemPromptParts(owner, nil, cfg, RelationshipPolicy{Owner: true})
	if headMember != headOwner {
		t.Fatalf("head 随发言者变化，前缀缓存会失效:\nA=%q\nB=%q", headMember, headOwner)
	}
	if strings.Contains(headMember, "<identity>") || strings.Contains(headMember, testRepositoryURL) {
		t.Fatalf("head 不该再有 <identity> 或项目地址: %q", headMember)
	}
	start := strings.Index(headMember, "<rules>")
	end := strings.Index(headMember, "</rules>")
	if start < 0 || end < start || !strings.Contains(headMember[start:end], `你叫 "Diana"`) {
		t.Fatalf("<rules> 没带上名字: %q", headMember)
	}
	for _, hint := range []string{`info(action="version")`, "返回的公开仓库", "别把默认值当成当前配置", "127.0.0.1 指向容器自己"} {
		if !strings.Contains(headMember[start:end], hint) {
			t.Errorf("自查规则缺少 %q", hint)
		}
	}
}

// 收进 info 族后模型只看得到族描述这一行，得在这里说明 version 能查项目地址。
func TestInfoFamilyAdvertisesRepositoryOnlyWhenDisclosed(t *testing.T) {
	for _, modelPublic := range []bool{false, true} {
		disclosed := infoToolFamily(modelPublic, true)
		if !strings.Contains(disclosed.Description, "项目开源地址") {
			t.Fatalf("modelPublic=%v 公开时族描述没提项目地址: %q", modelPublic, disclosed.Description)
		}
		withheld := infoToolFamily(modelPublic, false)
		if strings.Contains(withheld.Description, "开源地址") {
			t.Fatalf("modelPublic=%v 不公开时族描述仍宣称能查项目地址: %q", modelPublic, withheld.Description)
		}
		// 主聊天不注入 version_no_repository 尾部规则，「不公开」得写在目录这一行里。
		if !strings.Contains(withheld.Description, "不对外公开") {
			t.Fatalf("modelPublic=%v 不公开时目录没说明不公开: %q", modelPublic, withheld.Description)
		}
		for _, member := range withheld.Members {
			if strings.Contains(member.Summary, "开源地址") {
				t.Fatalf("不公开时成员 %q 仍宣称能查项目地址", member.Action)
			}
		}
	}
}

// github 描述开头那句是目录里唯一的一行（截到第一个分号、最多 40 字）。「允许 GitHub
// Star」开着时点 Star 要在里面；关着时不提，免得模型去点了才发现没开。
func TestGitHubToolCatalogLineFollowsStarSetting(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		tool := &dianaGitHubTool{settings: SettingValues{repositoryPublishSettingStarEnabled: enabled}}
		first, _, _ := strings.Cut(tool.Description(), "；")
		if got := strings.Contains(first, "点 Star"); got != enabled {
			t.Fatalf("starEnabled=%v 目录那句提没提点 Star = %v: %q", enabled, got, first)
		}
		if n := len([]rune(first)); n > 40 {
			t.Fatalf("目录那句 %d 字，会被截断: %q", n, first)
		}
	}
}

// 主人那份说明：开着时教怎么点，关着时告诉主人去哪开。
func TestGitHubToolOwnerStarGuidanceFollowsSetting(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.OwnerID = "10001"
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindPrivate, UserID: "10001"}

	off := (&dianaGitHubTool{runtime: rt, event: event, settings: SettingValues{}}).Description()
	if !strings.Contains(off, "允许 GitHub Star") || strings.Contains(off, "operation=star") {
		t.Fatalf("关着时应提示去哪开、不教怎么点: %q", off)
	}
	on := (&dianaGitHubTool{runtime: rt, event: event, settings: SettingValues{repositoryPublishSettingStarEnabled: true}}).Description()
	if !strings.Contains(on, "operation=star") {
		t.Fatalf("开着时应说明怎么点: %q", on)
	}
}
