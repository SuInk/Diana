// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/SuInk/diana/model/callbridge"
	"github.com/SuInk/diana/model/llm"
)

// 生产里实际 OCR 到的群通话来电（群名被截断，后面还混进了一行乱码）。
const testGroupInviteOCR = "Autumn\n邀请您加入“Diana种子用户 (sls... “的语音通话\nUs\n"

var testCallGroups = []bridgeCallGroup{
	{ID: "20001", Name: "Diana交流群"},
	{ID: "20002", Name: "Diana种子用户 (sls测试)"},
}

func listTestCallGroups(context.Context) ([]bridgeCallGroup, error) { return testCallGroups, nil }

func TestBridgeCallInviteRulesTellPrivateFromGroup(t *testing.T) {
	invite := parseBridgeCallInviteRules(testGroupInviteOCR)
	if !invite.incoming || !invite.group || invite.caller != "Autumn" {
		t.Fatalf("group invite = %+v", invite)
	}
	if id, _ := matchBridgeCallGroup(invite.groupName, testCallGroups); id != "20002" {
		t.Fatalf("group name %q matched %q", invite.groupName, id)
	}
	private := parseBridgeCallInviteRules("主人\n邀请你语音通话\n")
	if !private.incoming || private.group || private.caller != "主人" {
		t.Fatalf("private invite = %+v", private)
	}
	if outgoing := parseBridgeCallInviteRules("主人\n正在等待对方接听\n"); outgoing.incoming {
		t.Fatalf("outgoing call taken as incoming: %+v", outgoing)
	}
	// 截得太短、几个群都像时不猜。
	if id, _ := matchBridgeCallGroup("Diana...", testCallGroups); id != "" {
		t.Fatalf("ambiguous prefix matched %q", id)
	}
}

func TestClassifyBridgeCallInviteAsksModelAndOnlyTrustsListedGroups(t *testing.T) {
	for _, tc := range []struct {
		reply, want string
	}{
		{`{"incoming":true,"kind":"group","caller":"Autumn","group_id":"20002"}`, "20002"},
		// 模型说的群号不在群列表里：当没认出来。
		{`{"incoming":true,"kind":"group","caller":"Autumn","group_id":"99999"}`, ""},
	} {
		provider := &capturingLLMProvider{reply: tc.reply}
		runtime := NewRuntime(BotConfig{ID: "bot", OwnerID: "10001"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
			return provider, nil
		})
		invite := runtime.classifyBridgeCallInvite(context.Background(), "bot", callbridge.Message{Name: "Autumn", Text: testGroupInviteOCR}, listTestCallGroups)
		if invite.how != "llm" || !invite.incoming || !invite.group || invite.groupID != tc.want {
			t.Fatalf("reply %s: invite = %+v", tc.reply, invite)
		}
		req := provider.requestSnapshot()
		if len(req.Messages) < 2 || !strings.Contains(req.Messages[1].Content, "Diana种子用户 (sls测试)") || !strings.Contains(req.Messages[1].Content, "邀请您加入") {
			t.Fatalf("model did not get the OCR text and group list: %#v", req.Messages)
		}
	}
}

func TestClassifyBridgeCallInviteFallsBackWithoutModel(t *testing.T) {
	runtime := NewRuntime(BotConfig{ID: "bot", OwnerID: "10001"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return nil, errors.New("没配模型")
	})
	invite := runtime.classifyBridgeCallInvite(context.Background(), "bot", callbridge.Message{Text: testGroupInviteOCR}, listTestCallGroups)
	if invite.how != "rules" || invite.groupID != "20002" {
		t.Fatalf("invite = %+v", invite)
	}
	// 旧版 agent 不带原文，只报私聊来电。
	legacy := runtime.classifyBridgeCallInvite(context.Background(), "bot", callbridge.Message{Name: "主人"}, nil)
	if !legacy.incoming || legacy.group || legacy.how != "legacy" {
		t.Fatalf("legacy = %+v", legacy)
	}
}

func TestClassifyBridgeCallInviteLooksAtScreenshotFirst(t *testing.T) {
	provider := &allRequestsLLMProvider{reply: `{"incoming":true,"kind":"group","caller":"Autumn","group_id":"20002"}`}
	runtime := NewRuntime(BotConfig{ID: "bot", OwnerID: "10001"}, &recordingChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	invite := runtime.classifyBridgeCallInvite(context.Background(), "bot", callbridge.Message{Text: testGroupInviteOCR, Image: "iVBORw0KGgo="}, listTestCallGroups)
	if invite.how != "vision" || invite.groupID != "20002" {
		t.Fatalf("invite = %+v", invite)
	}
	// 识图和文字模型同时跑，最后一次请求可能是文字那次，所以在全部请求里找识图请求。
	var sawVision bool
	for _, req := range provider.snapshot() {
		if len(req.Messages) == 0 || !strings.Contains(req.Messages[0].Content, "截图") {
			continue
		}
		for _, part := range req.Messages[len(req.Messages)-1].Parts {
			if part.Type == llm.ContentPartImageURL && strings.HasPrefix(part.ImageURL, "data:image/png;base64,") {
				sawVision = true
			}
		}
	}
	if !sawVision {
		t.Fatalf("screenshot was not sent to the vision model: %#v", provider.snapshot())
	}
}

// allRequestsLLMProvider 记下每一次请求，用于同时发出多路请求的场景。
type allRequestsLLMProvider struct {
	mu       sync.Mutex
	reply    string
	requests []llm.GenerateRequest
}

func (p *allRequestsLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	p.requests = append(p.requests, cloneGenerateRequestForTest(req))
	p.mu.Unlock()
	return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: p.reply}, nil
}

func (p *allRequestsLLMProvider) snapshot() []llm.GenerateRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]llm.GenerateRequest(nil), p.requests...)
}
