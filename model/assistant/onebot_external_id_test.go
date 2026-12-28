// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOneBotExternalIDExtensionParsing(t *testing.T) {
	raw := `{
		"post_type": "message",
		"message_type": "group",
		"self_id": 100200,
		"user_id": 100201,
		"group_id": 100202,
		"external_user_id": "demo_user_handle",
		"external_group_id": "10020@chatroom",
		"raw_message": "你好",
		"sender": {"user_id": 100201, "nickname": "小李", "card": ""}
	}`
	var envelope oneBotEnvelope
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	event := messageEventFromEnvelope(envelope)
	if event.UserID != "100201" || event.GroupID != "100202" {
		t.Fatalf("internal IDs changed: user=%q group=%q", event.UserID, event.GroupID)
	}
	if event.ExternalUserID != "demo_user_handle" {
		t.Fatalf("ExternalUserID = %q, want demo_user_handle", event.ExternalUserID)
	}
	if event.ExternalGroupID != "10020@chatroom" {
		t.Fatalf("ExternalGroupID = %q, want 10020@chatroom", event.ExternalGroupID)
	}
	if event.SenderUsername != "" {
		t.Fatalf("SenderUsername should stay empty for display-only external_user_id, got %q", event.SenderUsername)
	}
}

func TestOneBotExternalIDExtensionOmittedOrDuplicate(t *testing.T) {
	event := messageEventFromEnvelope(oneBotEnvelope{
		PostType:          "message",
		MessageType:       "private",
		UserID:            100201,
		RawMessage:        "hello",
		oneBotExternalIDs: oneBotExternalIDs{ExternalUserID: "100201"},
	})
	if event.ExternalUserID != "" {
		t.Fatalf("duplicate external_user_id should collapse to empty, got %q", event.ExternalUserID)
	}
	plain := messageEventFromEnvelope(oneBotEnvelope{
		PostType:    "message",
		MessageType: "private",
		UserID:      100201,
		RawMessage:  "hello",
	})
	if plain.ExternalUserID != "" || plain.ExternalGroupID != "" {
		t.Fatalf("missing external IDs should remain empty: %#v", plain)
	}
}

func TestOneBotExternalIDExtensionFromAPIData(t *testing.T) {
	group := oneBotGroupInfoFromData("100202", map[string]any{
		"group_id":          100202,
		"group_name":        "示例群",
		"external_group_id": "10020@chatroom",
	})
	if group.ExternalGroupID != "10020@chatroom" {
		t.Fatalf("group.ExternalGroupID = %q, want 10020@chatroom", group.ExternalGroupID)
	}
	member := oneBotGroupMemberInfoFromData("100202", map[string]any{
		"user_id":          100201,
		"nickname":         "小李",
		"external_user_id": "demo_user_handle",
	})
	if member.ExternalUserID != "demo_user_handle" {
		t.Fatalf("member.ExternalUserID = %q, want demo_user_handle", member.ExternalUserID)
	}
}

func TestIdentityPrivacyMasksExternalIDs(t *testing.T) {
	scope := newIdentityPrivacyScopeWithSalt("external-id-test-salt")
	scope.registerEvent(MessageEvent{
		Kind:            EventKindGroup,
		UserID:          "100201",
		ExternalUserID:  "demo_user_handle",
		GroupID:         "100202",
		ExternalGroupID: "10020@chatroom",
	})
	protected := scope.protectText(`{"external_user_id":"demo_user_handle","external_group_id":"10020@chatroom"}`)
	if strings.Contains(protected, "demo_user_handle") || strings.Contains(protected, "10020@chatroom") {
		t.Fatalf("external IDs leaked through privacy proxy: %s", protected)
	}
}

func TestOneBotV11ExtPlatformRegistration(t *testing.T) {
	if got := NormalizePlatformID("onebot-v11-ext"); got != PlatformOneBotV11Ext {
		t.Fatalf("NormalizePlatformID = %q, want %q", got, PlatformOneBotV11Ext)
	}
	if err := ValidatePlatform(PlatformOneBotV11Ext); err != nil {
		t.Fatalf("ValidatePlatform(%q) failed: %v", PlatformOneBotV11Ext, err)
	}
	if !IsOneBotPlatform(PlatformOneBotV11Ext) {
		t.Fatalf("expected IsOneBotPlatform(%q) = true", PlatformOneBotV11Ext)
	}
	if IsQQOneBotPlatform(PlatformOneBotV11Ext) {
		t.Fatalf("expected IsQQOneBotPlatform(%q) = false", PlatformOneBotV11Ext)
	}
	if !IsQQOneBotPlatform(PlatformOneBotV11) {
		t.Fatalf("expected IsQQOneBotPlatform(%q) = true", PlatformOneBotV11)
	}
	ch := NewChannelForConfig(BotConfig{
		Platform:         PlatformOneBotV11Ext,
		OneBotTransport:  OneBotTransportForwardWS,
		OneBotWSEndpoint: "ws://127.0.0.1:6700",
	})
	if _, ok := ch.(*OneBotChannel); !ok {
		t.Fatalf("expected *OneBotChannel for forward_ws, got %T", ch)
	}
}
