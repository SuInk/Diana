// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

const testRepositoryURL = "https://github.com/SuInk/Diana"

// 生产 2026-12-10：被叫去「给 Diana 点 star」回「我哪来的 repo」，发出链接后下一轮
// 又改口说链接是编的、自己是闭源的。项目地址对所有人公开时直接写进 <identity>，
// 不同发言者看到的 head 仍一字不差。
func TestChatGatewayIdentityCarriesRepositoryURL(t *testing.T) {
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
	start := strings.Index(headMember, "<identity>")
	end := strings.Index(headMember, "</identity>")
	if start < 0 || end < start {
		t.Fatalf("head 缺 <identity>: %q", headMember)
	}
	identity := headMember[start:end]
	if !strings.Contains(identity, `名字："Diana"`) || !strings.Contains(identity, testRepositoryURL) {
		t.Fatalf("<identity> 没带上名字和项目地址: %q", identity)
	}
}

// 仅主人可见时 head 里不放地址（head 对群里所有人相同），主人照样能用 version 查。
func TestChatGatewayIdentityOmitsRepositoryURLWhenOwnerOnly(t *testing.T) {
	cfg := DefaultBotConfig()
	cfg.Name = "Diana"
	cfg.RepositoryDisclosure = RepositoryDisclosureOwner
	rt := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	rt.SetBuildInfo(BuildInfo{Version: "v1.0.0", RepositoryURL: testRepositoryURL})

	for _, relationship := range []RelationshipPolicy{{}, {Owner: true}} {
		head, _ := rt.chatGatewaySystemPromptParts(MessageEvent{Kind: EventKindGroup, GroupID: "1001", UserID: "2001"}, nil, cfg, relationship)
		if strings.Contains(head, testRepositoryURL) {
			t.Fatalf("仅主人可见时 head 泄露了项目地址: %q", head)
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
		for _, member := range withheld.Members {
			if strings.Contains(member.Summary, "开源地址") {
				t.Fatalf("不公开时成员 %q 仍宣称能查项目地址", member.Action)
			}
		}
	}
}

// github 描述开头那句是目录里唯一的一行（截到第一个分号、最多 40 字），点 Star 要在里面。
func TestGitHubToolCatalogLineMentionsStar(t *testing.T) {
	description := (&dianaGitHubTool{}).Description()
	first, _, _ := strings.Cut(description, "；")
	if !strings.Contains(first, "点 Star") {
		t.Fatalf("目录那句没提点 Star: %q", first)
	}
	if n := len([]rune(first)); n > 40 {
		t.Fatalf("目录那句 %d 字，会被截断: %q", n, first)
	}
}
