// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 故意连越界的结果也返回，验证调用方除了限定查询还会核对返回的账号、会话和时间。
type forwardedOpinionStore struct {
	visibilityHistoryStore
	local, shared []MessageEvent
	queries       []MessageHistorySearchQuery
	resetAt       time.Time
	resetSession  string
}

func (s *forwardedOpinionStore) SearchMessageEvents(_ context.Context, q MessageHistorySearchQuery) ([]MessageEvent, int, error) {
	s.queries = append(s.queries, q)
	if q.CrossSession {
		return s.shared, len(s.shared), nil
	}
	return s.local, len(s.local), nil
}

func (s *forwardedOpinionStore) ContextResetAt(_ context.Context, session string) (time.Time, error) {
	s.resetSession = session
	return s.resetAt, nil
}

const opinionStatement = "我最中意青瓷杯的釉色"

func forwardedOpinionFixture(enabled, member bool) (*Runtime, *forwardedOpinionStore, MessageEvent, []MessageEvent) {
	channel := &crossGroupMembershipChannel{allowed: map[string]bool{"50002|10001": member}}
	r := NewRuntime(BotConfig{Platform: PlatformOneBotV11, BotAccount: "90001", OwnerID: "90002", CrossGroupMemoryEnabled: boolPointer(enabled)}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, Platform: PlatformOneBotV11, SelfID: "90001", GroupID: "50001", UserID: "10001", SenderName: "Mira", MessageID: "current", Time: 1900000000, RawMessage: "反正他喜欢那种淡青色的"}
	other := event
	other.UserID, other.SenderName, other.MessageID, other.Time, other.RawMessage = "10002", "mIRA", "other", event.Time-10, "换个颜色吧"
	forward := event
	forward.MessageID, forward.Time, forward.RawMessage = "post", event.Time-3600, ""
	forward.Segments = []MessageSegment{
		{Type: "forward", Data: map[string]string{"id": "abc", "expanded": "true"}},
		{Type: "text", Data: map[string]string{"source_type": "forward", "text": "\n\n【合并转发 abc】\n旧名片（10002）: " + opinionStatement}},
	}
	original := other
	original.GroupID, original.SenderName, original.MessageID, original.Time, original.RawMessage = "50002", "外群名片", "source-id", forward.Time-30, opinionStatement
	store := &forwardedOpinionStore{local: []MessageEvent{forward}, shared: []MessageEvent{original}}
	store.speakerSessions = map[string][]string{event.UserID: {sessionKey(event), sessionKey(original), "group:50003"}}
	r.SetMessageHistoryStore(store)
	return r, store, event, []MessageEvent{other}
}

func TestForwardedOpinionUsesLocalForwardAndChecksOnlyVisibleGroups(t *testing.T) {
	for _, tc := range []struct {
		name            string
		enabled, member bool
	}{
		{"local only", false, true},
		{"no shared membership", true, false},
		{"verified", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, store, event, history := forwardedOpinionFixture(tc.enabled, tc.member)
			neighbor := store.shared[0]
			neighbor.MessageID, neighbor.RawMessage = "neighbor", "不相关的旁白"
			store.shared = append(store.shared, neighbor)
			got := r.forwardedOpinionContext(context.Background(), event, event.RawMessage, history)
			if !strings.Contains(got, "mIRA（10002）") || strings.Count(got, opinionStatement) != 1 || len(store.queries) == 0 {
				t.Fatalf("本群转发应按账号关联近期发言者：%q", got)
			}
			for _, hidden := range []string{"外群名片", "旧名片", "50002", "source-id", neighbor.RawMessage} {
				if strings.Contains(got, hidden) {
					t.Fatalf("带出了额外信息 %q：%q", hidden, got)
				}
			}
			q := store.queries[0]
			if q.CrossSession || q.Session != sessionKey(event) || !slices.Equal(q.SenderUserIDs, []string{event.UserID}) || q.ThroughTime >= event.Time {
				t.Fatalf("本群查询越界：%+v", q)
			}
			if !tc.enabled || !tc.member {
				if len(store.queries) != 1 || !strings.Contains(got, "未经核实") {
					t.Fatalf("无权跨群核实时只应保留本群未核实的转发：%q %+v", got, store.queries)
				}
				return
			}
			if len(store.queries) != 2 || !strings.Contains(got, "核对到原文") {
				t.Fatalf("共同群里的原话未核实：%q %+v", got, store.queries)
			}
			q = store.queries[1]
			if !q.CrossSession || q.SessionPrefix != groupHistorySessionPrefix(event) || q.ExcludeSession != sessionKey(event) || len(q.ExtraSessionPrefixes) != 0 ||
				!slices.Equal(q.Sessions, []string{"group:50002"}) || !slices.Equal(q.SenderUserIDs, []string{"10002"}) || q.Text != opinionStatement || q.ThroughTime != store.local[0].Time {
				t.Fatalf("只能核对共同群里同一账号在转发前说的原话：%+v", q)
			}
		})
	}
}

func TestForwardedOpinionRejectsMismatchedSource(t *testing.T) {
	for name, change := range map[string]func(*MessageEvent){
		"same name different account": func(e *MessageEvent) { e.UserID = "10003" },
		"hidden group":                func(e *MessageEvent) { e.GroupID = "50003" },
		"private":                     func(e *MessageEvent) { e.Kind, e.GroupID = EventKindPrivate, "" },
		"partial match":               func(e *MessageEvent) { e.RawMessage += "，但那只是玩笑" },
		"after forward":               func(e *MessageEvent) { e.Time += 60 },
	} {
		t.Run(name, func(t *testing.T) {
			r, store, event, history := forwardedOpinionFixture(true, true)
			change(&store.shared[0])
			if got := r.forwardedOpinionContext(context.Background(), event, event.RawMessage, history); !strings.Contains(got, "未经核实") {
				t.Fatalf("错误核实了转发：%q", got)
			}
		})
	}
}

func TestForwardedOpinionSkipsAmbiguousOrUntrustedContext(t *testing.T) {
	for _, scenario := range []string{"typed", "unexpanded", "multiple authors", "wrong author", "wrong forwarder", "different group", "conflicting forwards", "ambiguous speaker", "different mention", "named bystander", "ordinary notice", "reset"} {
		t.Run(scenario, func(t *testing.T) {
			r, store, event, history := forwardedOpinionFixture(true, true)
			f := &store.local[0]
			data := f.Segments[1].Data
			switch scenario {
			case "typed":
				f.Segments = []MessageSegment{{Type: "text", Data: map[string]string{"text": data["text"]}}}
			case "unexpanded":
				delete(f.Segments[0].Data, "expanded")
			case "multiple authors":
				data["text"] += "\n其他人（10003）: 我也是"
			case "wrong author":
				data["text"] = "【合并转发 abc】\nmIRA（10003）: " + opinionStatement
			case "wrong forwarder":
				f.UserID = "10003"
			case "different group":
				f.GroupID = "50002"
			case "conflicting forwards":
				second := *f
				second.MessageID = "second"
				second.Segments = []MessageSegment{f.Segments[0], {Type: "text", Data: map[string]string{"source_type": "forward", "text": "【合并转发 abc】\n旧名片（10002）: 我更爱白瓷"}}}
				store.local = append(store.local, second)
			case "ambiguous speaker":
				third := history[0]
				third.UserID, third.MessageID = "10003", "third"
				history = append(history, third)
			case "different mention":
				event.MentionTargets = []MessageMention{{UserID: "10003"}}
			case "named bystander":
				store.names = map[string]string{"10003": "小橘"}
				store.speakerSessions["10003"] = []string{sessionKey(event)}
				event.RawMessage = "小橘说他喜欢青色"
			case "ordinary notice":
				data["text"] = "【合并转发 abc】\n旧名片（10002）: 明天早上六点到车站集合"
			case "reset":
				store.resetAt = time.Unix(f.Time, 0)
			}
			got := r.forwardedOpinionContext(context.Background(), event, event.RawMessage, history)
			if got != "" || len(store.queries) > 1 {
				t.Fatalf("不应引入偏好或查其他群：%q %+v", got, store.queries)
			}
			if scenario == "reset" && (store.resetSession != sessionKey(event) || len(store.queries) != 1 || store.queries[0].FromTime <= f.Time) {
				t.Fatalf("/new 前的转发不该进入检索范围：%+v", store.queries)
			}
		})
	}
}

// 和普通历史不同，核对过的转述既要对模型隐藏账号，又不能留给下一位发言者。
func TestForwardedOpinionIsMaskedAndOnlySentOnce(t *testing.T) {
	withFastSendTiming(t)
	_, store, event, history := forwardedOpinionFixture(true, true)
	provider := &chatGatewayScriptProvider{handler: func(_ context.Context, _ int, _ string, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
		return &llm.GenerateResponse{Text: "那我选青色", Model: "test-chat"}, nil
	}}
	cfg := BotConfig{Platform: event.Platform, BotAccount: event.SelfID, OwnerID: "90002", CrossGroupMemoryEnabled: boolPointer(true), LLMIdentityMaskingEnabled: boolPointer(true)}
	channel := &crossGroupMembershipChannel{allowed: map[string]bool{"50002|10001": true}}
	r := NewRuntime(cfg, channel, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) { return provider, nil })
	r.SetMessageHistoryStore(store)
	r.remember(history[0])
	event.ToMe = true
	event.Quoted = &QuotedMessage{UserID: event.SelfID, MessageID: "previous", RawMessage: "那换个颜色？"}
	for round := 0; round < 2; round++ {
		if round == 1 {
			event.UserID, event.MessageID, event.RawMessage = "10003", "next", "换什么颜色？"
			event.Time++
			event.Quoted = nil
		}
		ctx, _ := withTranscriptUndo(context.Background())
		before := len(provider.calls)
		if _, err := r.replyTo(ctx, event, event.RawMessage); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, call := range provider.calls[before:] {
			for _, m := range call.req.Messages {
				if !strings.Contains(m.Content, opinionStatement) {
					continue
				}
				if !m.Transient || strings.Contains(m.Content, "10002") || !strings.Contains(m.Content, "核对到原文") {
					t.Fatalf("核对线索缺失或未隔离：%q", m.Content)
				}
				found = true
			}
		}
		if found != (round == 0) {
			t.Fatalf("第 %d 轮转发线索出现 = %v, 调用次数 = %d", round+1, found, len(provider.calls)-before)
		}
	}
}
