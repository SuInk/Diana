// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"strings"
	"testing"
)

func TestRelationshipPolicySeparatesCapabilitiesFromOwnerAdministration(t *testing.T) {
	initial := RelationshipPolicyFor("owner", "user")
	if !initial.allowedAgentToolNames()["web_search"] || !initial.allowedAgentToolNames()["browser_render"] || !initial.allowedAgentToolNames()[dianaChatHistoryToolName] || !initial.allowedAgentToolNames()[dianaHistoryImagesToolName] || !initial.allowedAgentToolNames()["relationship"] || !initial.allowedAgentToolNames()["tts"] || !initial.allowedAgentToolNames()[dianaPlatformToolName] || !initial.allowedAgentToolNames()[dianaImageToolName] || !initial.allowedAgentToolNames()["reminder"] || !initial.AllowImageGeneration || !initial.AllowImageEditing || initial.allowedAgentToolNames()["bash"] {
		t.Fatalf("initial tools = %#v", initial.allowedAgentToolNames())
	}
	if initial.allowedAgentToolNames()[dianaGitHubToolName] {
		t.Fatal("non-owner relationship unexpectedly received GitHub Issue write access")
	}
	owner := RelationshipPolicyFor("owner", "owner")
	if !owner.Owner || owner.allowedAgentToolNames() != nil {
		t.Fatalf("owner policy = %#v", owner)
	}
}

func TestPersonalScheduleLimitsByRole(t *testing.T) {
	member := RelationshipPolicyFor("owner", "user")
	admin := RelationshipPolicy{Admin: true}
	owner := RelationshipPolicyFor("owner", "owner")
	if member.personalScheduleLimit() != 10 || admin.personalScheduleLimit() != 10 || owner.personalScheduleLimit() != 50 {
		t.Fatalf("schedule limits: member=%d admin=%d owner=%d", member.personalScheduleLimit(), admin.personalScheduleLimit(), owner.personalScheduleLimit())
	}
	if !admin.toolScope().Owner || admin.Owner || member.Manages() {
		t.Fatalf("unexpected authority: member=%#v admin=%#v", member, admin)
	}
	if text := relationshipPermissionContext(member); text != "" {
		t.Fatalf("ordinary member should not emit dynamic identity context: %q", text)
	}
}

// 提示词不能再把人人都有的基础能力摆成「授权能力」清单——那正是回复里冒出
// 一长串「当前权限：…」的来源。
func TestRelationshipContextDoesNotListBaselineAsGrants(t *testing.T) {
	profile := UserMemoryProfile{UserID: "10005", DisplayName: "小林", MessageCount: 1128}
	policy := RelationshipPolicyFor("owner", "user")

	// 模型看到的是「稳定头部的固定规则 + 尾部的本人身份」两段合起来。
	permissionContext := promptIdentityAuthorityRules + "\n" + relationshipPermissionContext(policy)
	if strings.Contains(permissionContext, "当前授权能力：") {
		t.Fatalf("baseline capabilities are still presented as a grant list:\n%s", permissionContext)
	}
	// 额度也不再提前预告：撞上限时创建工具会当场说明还能建几个。
	for _, unwanted := range []string{"当前提醒与订阅额度", "冷淡 1 个", "最多 20 个"} {
		if strings.Contains(permissionContext, unwanted) {
			t.Fatalf("context still advertises the quota (%q):\n%s", unwanted, permissionContext)
		}
	}
	if !strings.Contains(relationshipPermissionContext(RelationshipPolicyFor("owner", "owner")), "<speaker_identity>主人") {
		t.Fatal("owner context lost its current identity")
	}

	// 长期记忆上下文是第二个曾经复述能力清单的地方。
	memoryContext := formatUserMemoryContext(profile)
	if strings.Contains(memoryContext, "已授权能力") {
		t.Fatalf("memory context still lists capabilities:\n%s", memoryContext)
	}
	if strings.Contains(memoryContext, "好感度：") || strings.Contains(memoryContext, "互动次数：") {
		t.Fatalf("记忆段不该再带每轮变化的计数:\n%s", memoryContext)
	}
	// 语气要求只在系统尾部出现一次，记忆块里不再重复同一段话。
	if strings.Contains(memoryContext, "语气要求：") || strings.Contains(memoryContext, policy.Tone) {
		t.Fatalf("memory context duplicates the tone already carried by the system tail:\n%s", memoryContext)
	}
}
