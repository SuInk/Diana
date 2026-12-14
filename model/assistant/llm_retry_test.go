// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

type modelTimeoutTestProvider struct {
	run func(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error)
}

func (p modelTimeoutTestProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return p.run(ctx, req)
}

func (modelTimeoutTestProvider) ManagesAttemptTimeout() bool { return true }

func TestModelRequestTimeoutHardCap(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprint("committed=", committed), func(t *testing.T) {
			calls := 0
			provider := modelTimeoutTestProvider{run: func(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
				calls++
				<-ctx.Done()
				if committed {
					return nil, committedLLMError{cause: ctx.Err()}
				}
				return nil, ctx.Err()
			}}
			ctx := context.WithValue(context.Background(), modelRequestTimeoutKey{}, 20*time.Millisecond)
			_, err := generateWithTransientRetryPolicy(ctx, provider, llm.GenerateRequest{}, true, time.Second, 3, time.Second)
			if !errors.Is(err, errModelRequestTimeout) || calls != 1 || errors.Is(err, errLLMOutputCommitted) != committed {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			// 未提交的超时换下一个候选并按超时冷却；已提交的输出不能再换模型重发。
			if policy := llmErrorPolicy(err); policy.retry || policy.failover == committed || (!committed && policy.cooldown != llmCooldownTimeout) {
				t.Fatalf("policy=%+v", policy)
			}
		})
	}
}

func TestModelRequestTimeoutCommittedStopsFailover(t *testing.T) {
	calls := map[string]int{}
	profiles := []llm.Profile{{ID: "a", Config: llm.ProviderConfig{Model: "a"}}, {ID: "b", Config: llm.ProviderConfig{Model: "b"}}}
	provider, err := newProfileFailoverLLMProvider(profiles, func(cfg llm.ProviderConfig) (LLMProvider, error) {
		return modelTimeoutTestProvider{run: func(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
			calls[cfg.Model]++
			<-ctx.Done()
			return nil, committedLLMError{cause: ctx.Err()}
		}}, nil
	}, true, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	provider.cooldowns = &llmCooldownTable{}
	ctx := context.WithValue(context.Background(), modelRequestTimeoutKey{}, 20*time.Millisecond)
	_, err = provider.Generate(ctx, llm.GenerateRequest{})
	if !errors.Is(err, errLLMOutputCommitted) || !errors.Is(err, errModelRequestTimeout) || calls["a"] != 1 || calls["b"] != 0 {
		t.Fatalf("calls=%v err=%v", calls, err)
	}
	// 卡满单次上限照样计入这个候选的连续失败；没被调用的备用不受牵连。
	if health := provider.cooldowns.snapshot(profiles); health[0].failures != 1 || health[1].failures != 0 {
		t.Fatalf("health=%+v", health)
	}
}

func TestModelRequestTimeoutParentCancellationWins(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprint("deadline=", deadline), func(t *testing.T) {
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := context.Canceled
			if deadline {
				parent, cancel = context.WithTimeout(parent, 15*time.Millisecond)
				defer cancel()
				want = context.DeadlineExceeded
			}
			provider := modelTimeoutTestProvider{run: func(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
				if !deadline {
					cancel()
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}}
			ctx := context.WithValue(parent, modelRequestTimeoutKey{}, time.Second)
			_, err := generateWithTransientRetryPolicy(ctx, provider, llm.GenerateRequest{}, true, 0, 3, 0)
			if !errors.Is(err, want) || errors.Is(err, errModelRequestTimeout) {
				t.Fatalf("err=%v want=%v", err, want)
			}
		})
	}
}

func TestModelRequestTimeoutRenewsOnRetryAndShrink(t *testing.T) {
	for _, shrink := range []bool{false, true} {
		t.Run(fmt.Sprint("shrink=", shrink), func(t *testing.T) {
			calls := 0
			provider := modelTimeoutTestProvider{run: func(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
				calls++
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) < 150*time.Millisecond {
					t.Fatalf("attempt %d deadline=%v", calls, deadline)
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(110 * time.Millisecond):
				}
				if calls == 1 {
					if shrink {
						return nil, errors.New("maximum context length exceeded")
					}
					return nil, errors.New("502 bad gateway")
				}
				return &llm.GenerateResponse{Text: "ok"}, nil
			}}
			ctx := context.WithValue(context.Background(), modelRequestTimeoutKey{}, 200*time.Millisecond)
			resp, err := generateWithTransientRetryPolicy(ctx, provider, llm.GenerateRequest{MaxContextTokens: 65536}, true, 0, 1, 0)
			if err != nil || resp == nil || calls != 2 {
				t.Fatalf("calls=%d resp=%+v err=%v", calls, resp, err)
			}
		})
	}
}

func TestModelRequestTimeoutRouterFailover(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprint("retry=", retry), func(t *testing.T) {
			calls := map[string]int{}
			set := llm.ProfileSet{Profiles: []llm.Profile{{ID: "first", Group: llm.GroupIntent, Config: llm.ProviderConfig{Model: "first"}}, {ID: "backup", Group: llm.GroupIntent, Config: llm.ProviderConfig{Model: "backup"}}}}
			r := NewRuntime(BotConfig{ModelRequestTimeout: 20 * time.Millisecond}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: set}, nil, nil, nil)
			r.SetLLMProviderConfigFactory(func(cfg llm.ProviderConfig) (LLMProvider, error) {
				return modelTimeoutTestProvider{run: func(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
					calls[cfg.Model]++
					if cfg.Model == "first" {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return &llm.GenerateResponse{Text: "ok"}, nil
				}}, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			text, err := r.runLLMRouterProviderWithRetry(ctx, retry, func(provider LLMProvider) (string, error) {
				resp, err := provider.Generate(ctx, llm.GenerateRequest{})
				if err != nil {
					return "", err
				}
				return resp.Text, nil
			})
			if err != nil || text != "ok" || calls["first"] != 1 || calls["backup"] != 1 {
				t.Fatalf("text=%s calls=%v err=%v", text, calls, err)
			}
			// 卡满单次上限的上游计入连续失败，攒够次数冷却，免得每次都先在它上面白等。
			health := r.llmCooldowns.snapshot(set.Profiles)
			if health[0].failures != 1 || health[1].failures != 0 {
				t.Fatalf("health=%+v", health)
			}
		})
	}
	// Once callers without a profile store still need a per-attempt boundary.
	r := NewRuntime(BotConfig{ModelRequestTimeout: 20 * time.Millisecond}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return modelTimeoutTestProvider{run: func(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := r.runLLMRouterProviderOnce(ctx, func(provider LLMProvider) (string, error) {
		_, err := provider.Generate(ctx, llm.GenerateRequest{})
		return "", err
	})
	if !errors.Is(err, errModelRequestTimeout) {
		t.Fatalf("one-shot factory bypassed cap: %v", err)
	}
}

// 0 不再表示不限：没配时每次请求也有统一的 5 分钟上限。
func TestModelRequestTimeoutZeroUsesDefault(t *testing.T) {
	provider := modelTimeoutTestProvider{run: func(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) <= 4*time.Minute || time.Until(deadline) > llmRequestTimeoutDefault {
			t.Fatalf("deadline=%v ok=%v", deadline, ok)
		}
		return &llm.GenerateResponse{Text: "ok"}, nil
	}}
	ctx := context.WithValue(context.Background(), modelRequestTimeoutKey{}, time.Duration(0))
	if _, err := generateWithTransientRetryPolicy(ctx, provider, llm.GenerateRequest{}, true, 0, 1, 0); err != nil {
		t.Fatal(err)
	}
}

type retryPreservationTool struct {
	calls int
}

type timeoutSequenceProvider struct {
	calls     int
	deadlines []time.Duration
	succeedAt int
}

type managedTimeoutProvider struct {
	timeoutSequenceProvider
}

func (*managedTimeoutProvider) ManagesAttemptTimeout() bool { return true }

type fixedRetryErrorProvider struct {
	calls int
	err   error
}

type retryRegistryAdapter struct {
	calls     int
	succeedAt int
	response  string
	err       error
}

type streamFailoverRegistryAdapter struct {
	streamCalls   int
	generateCalls int
	streamErr     error
	events        []llm.ChatEvent
}

func (a *streamFailoverRegistryAdapter) Generate(context.Context, llm.ModelDefinition, llm.ChatRequest) (llm.ChatResponse, error) {
	a.generateCalls++
	return llm.ChatResponse{}, fmt.Errorf("unexpected Generate call")
}

func (a *streamFailoverRegistryAdapter) Stream(context.Context, llm.ModelDefinition, llm.ChatRequest) (<-chan llm.ChatEvent, error) {
	a.streamCalls++
	if a.streamErr != nil {
		return nil, a.streamErr
	}
	ch := make(chan llm.ChatEvent, len(a.events))
	for _, event := range a.events {
		ch <- event
	}
	close(ch)
	return ch, nil
}

func (a *retryRegistryAdapter) Generate(context.Context, llm.ModelDefinition, llm.ChatRequest) (llm.ChatResponse, error) {
	a.calls++
	if a.err != nil {
		return llm.ChatResponse{}, a.err
	}
	if a.succeedAt > 0 && a.calls >= a.succeedAt {
		text := a.response
		if text == "" {
			text = "ok"
		}
		return llm.ChatResponse{Text: text}, nil
	}
	return llm.ChatResponse{}, fmt.Errorf("registry request failed: %w", context.DeadlineExceeded)
}

func (a *retryRegistryAdapter) Stream(context.Context, llm.ModelDefinition, llm.ChatRequest) (<-chan llm.ChatEvent, error) {
	return nil, fmt.Errorf("streaming is not supported")
}

func newRetryTestRegistry(t *testing.T, adapter llm.LLMAdapter) (*llm.ProviderRegistry, llm.ProfileSet) {
	t.Helper()
	registry := llm.NewProviderRegistry()
	if err := registry.RegisterProvider(llm.ProviderDefinition{
		ID: "registry-test", Name: "Registry Test", Protocol: llm.ProtocolOpenAIResponses, Enabled: true,
	}, adapter); err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterModel(llm.ModelDefinition{
		ID: "registry-test:model", ProviderID: "registry-test", ModelID: "model", Name: "model",
	}); err != nil {
		t.Fatal(err)
	}
	return registry, llm.ProfileSet{
		Profiles: []llm.Profile{{ID: "registry-test", Group: llm.GroupChat, Config: llm.ProviderConfig{Model: "model"}}},
	}
}

func (p *fixedRetryErrorProvider) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.calls++
	return nil, p.err
}

func (p *timeoutSequenceProvider) Generate(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.calls++
	if deadline, ok := ctx.Deadline(); ok {
		p.deadlines = append(p.deadlines, time.Until(deadline))
	}
	if p.succeedAt > 0 && p.calls >= p.succeedAt {
		return &llm.GenerateResponse{Text: "ok"}, nil
	}
	return nil, context.DeadlineExceeded
}

func TestTransientLLMTimeoutRetriesThreeTimesWithFullTimeout(t *testing.T) {
	provider := &timeoutSequenceProvider{succeedAt: 4}
	resp, err := generateWithTransientRetryPolicy(context.Background(), provider, llm.GenerateRequest{}, true, 8*time.Second, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	if resp == nil || resp.Text != "ok" || provider.calls != 4 {
		t.Fatalf("resp=%#v calls=%d", resp, provider.calls)
	}
	want := []time.Duration{8 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second}
	if len(provider.deadlines) != len(want) {
		t.Fatalf("deadlines=%v", provider.deadlines)
	}
	for i := range want {
		if delta := provider.deadlines[i] - want[i]; delta < -50*time.Millisecond || delta > 50*time.Millisecond {
			t.Fatalf("attempt %d timeout=%s want about %s", i+1, provider.deadlines[i], want[i])
		}
	}
}

func TestTransientLLMRetryStopsAfterThreeRetries(t *testing.T) {
	provider := &timeoutSequenceProvider{}
	_, err := generateWithTransientRetryPolicy(context.Background(), provider, llm.GenerateRequest{}, true, time.Second, 3, 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	if provider.calls != 4 {
		t.Fatalf("calls=%d, want initial request plus three retries", provider.calls)
	}
}

func TestDefaultTransientLLMRetryStopsAfterTwoRetries(t *testing.T) {
	provider := &timeoutSequenceProvider{}
	_, err := generateWithTransientRetryTimeout(context.Background(), provider, llm.GenerateRequest{}, true, time.Second)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	if provider.calls != 3 {
		t.Fatalf("calls=%d, want initial request plus two retries", provider.calls)
	}
}

func TestRegistryChatRetriesTransientFailure(t *testing.T) {
	adapter := &retryRegistryAdapter{succeedAt: 2}
	registry, profiles := newRetryTestRegistry(t, adapter)
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: profiles}, nil, nil, nil)
	runtime.SetLLMProviderRegistry(registry)

	result, err := runtime.runLLMProvider(context.Background(), func(provider LLMProvider) (string, error) {
		response, generateErr := provider.Generate(context.Background(), llm.GenerateRequest{})
		if generateErr != nil {
			return "", generateErr
		}
		return response.Text, nil
	})
	if err != nil || result != "ok" || adapter.calls != 2 {
		t.Fatalf("result=%q err=%v calls=%d, want successful retry on second call", result, err, adapter.calls)
	}
}

func TestRegistryModelRoleFallbacksCanCrossGroupsAndModels(t *testing.T) {
	primary := &retryRegistryAdapter{err: errors.New("503 service unavailable")}
	backup := &retryRegistryAdapter{succeedAt: 1, response: "backup ok"}
	registry := llm.NewProviderRegistry()
	for _, item := range []struct {
		id      string
		adapter llm.LLMAdapter
	}{
		{id: "primary", adapter: primary},
		{id: "backup", adapter: backup},
	} {
		if err := registry.RegisterProvider(llm.ProviderDefinition{ID: item.id, Name: item.id, Protocol: llm.ProtocolOpenAIResponses, Enabled: true}, item.adapter); err != nil {
			t.Fatal(err)
		}
		modelID := "primary-model"
		if item.id == "backup" {
			modelID = "backup-model"
		}
		if err := registry.RegisterModel(llm.ModelDefinition{ID: item.id + ":" + modelID, ProviderID: item.id, ModelID: modelID, Name: modelID}); err != nil {
			t.Fatal(err)
		}
	}
	profiles := llm.ProfileSet{Profiles: []llm.Profile{
		{ID: "primary", Group: "fast", Config: llm.ProviderConfig{Model: "old-primary", Models: []llm.ModelInfo{{ID: "primary-model"}}}},
		{ID: "backup", Group: "reliable", Config: llm.ProviderConfig{Model: "old-backup", Models: []llm.ModelInfo{{ID: "backup-model"}}}},
	}}
	runtime := NewRuntime(BotConfig{ModelRoles: map[string]ModelRole{
		"chat": {
			Group: "fast", Model: "primary-model",
			Fallbacks: []ModelRole{{Group: "reliable", Model: "backup-model"}},
		},
	}}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: profiles}, nil, nil, nil)
	runtime.SetLLMProviderRegistry(registry)

	result, err := runtime.runLLMProvider(context.Background(), func(provider LLMProvider) (string, error) {
		response, generateErr := provider.Generate(context.Background(), llm.GenerateRequest{})
		if generateErr != nil {
			return "", generateErr
		}
		return response.Text, nil
	})
	if err != nil || result != "backup ok" {
		t.Fatalf("result=%q err=%v", result, err)
	}
	if primary.calls != 3 || backup.calls != 1 {
		t.Fatalf("primary calls=%d backup calls=%d, want retries then failover", primary.calls, backup.calls)
	}
}

func TestRegistryModelRoleGroupKeepsStreamingDuringFailover(t *testing.T) {
	checkStreamingFailover(t, errors.New("503 service unavailable"), 3)
}

func TestRegistryChatConcurrencyLimitUsesNextCandidate(t *testing.T) {
	checkStreamingFailover(t, errors.New("403 Forbidden: You've reached your concurrent request limit."), 1)
}

func checkStreamingFailover(t *testing.T, failure error, wantCalls int) {
	t.Helper()
	primary := &streamFailoverRegistryAdapter{streamErr: failure}
	backup := &streamFailoverRegistryAdapter{events: []llm.ChatEvent{
		{Type: llm.ChatEventTextDelta, Text: "backup "},
		{Type: llm.ChatEventTextDelta, Text: "stream"},
		{Type: llm.ChatEventDone},
	}}
	registry := llm.NewProviderRegistry()
	for _, item := range []struct {
		id      string
		adapter llm.LLMAdapter
	}{{"primary", primary}, {"backup", backup}} {
		if err := registry.RegisterProvider(llm.ProviderDefinition{ID: item.id, Name: item.id, Protocol: llm.ProtocolOpenAIResponses, Enabled: true}, item.adapter); err != nil {
			t.Fatal(err)
		}
		if err := registry.RegisterModel(llm.ModelDefinition{ID: item.id + ":shared-model", ProviderID: item.id, ModelID: "shared-model", Name: "shared-model"}); err != nil {
			t.Fatal(err)
		}
	}
	profiles := []llm.Profile{
		{ID: "primary", Group: "robot-chat", Config: llm.ProviderConfig{Model: "shared-model"}},
		{ID: "backup", Group: "robot-chat", Config: llm.ProviderConfig{Model: "shared-model"}},
	}
	provider, err := newRegistryFailoverLLMProvider(registry, profiles, true, true)
	if err != nil {
		t.Fatal(err)
	}
	provider.recoveryPolicy.retryDelay = 0
	ctx := withLLMUsagePurpose(context.Background(), PurposeReply)
	response, err := (&streamingLLMProvider{provider: provider}).Generate(ctx, llm.GenerateRequest{})
	if err != nil || response.Text != "backup stream" {
		t.Fatalf("response=%#v err=%v", response, err)
	}
	if primary.streamCalls != wantCalls || backup.streamCalls != 1 || primary.generateCalls != 0 || backup.generateCalls != 0 {
		t.Fatalf("primary stream/generate=%d/%d backup=%d/%d", primary.streamCalls, primary.generateCalls, backup.streamCalls, backup.generateCalls)
	}
}

func TestRegistryModelRolesKeepDifferentProvidersAcrossGroups(t *testing.T) {
	chat := &retryRegistryAdapter{succeedAt: 1, response: "chat provider"}
	intent := &retryRegistryAdapter{succeedAt: 1, response: "intent provider"}
	registry := llm.NewProviderRegistry()
	for _, item := range []struct {
		providerID string
		modelID    string
		adapter    llm.LLMAdapter
	}{
		{providerID: "chat-provider", modelID: "chat-model", adapter: chat},
		{providerID: "intent-provider", modelID: "intent-model", adapter: intent},
	} {
		if err := registry.RegisterProvider(llm.ProviderDefinition{ID: item.providerID, Name: item.providerID, Protocol: llm.ProtocolOpenAIResponses, Enabled: true}, item.adapter); err != nil {
			t.Fatal(err)
		}
		if err := registry.RegisterModel(llm.ModelDefinition{ID: item.providerID + ":" + item.modelID, ProviderID: item.providerID, ModelID: item.modelID, Name: item.modelID}); err != nil {
			t.Fatal(err)
		}
	}
	profiles := llm.ProfileSet{Profiles: []llm.Profile{
		{ID: "chat-provider", Group: "chat-route", Config: llm.ProviderConfig{Model: "chat-model", Models: []llm.ModelInfo{{ID: "chat-model"}}}},
		{ID: "intent-provider", Group: "intent-route", Config: llm.ProviderConfig{Model: "intent-model", Models: []llm.ModelInfo{{ID: "intent-model"}}}},
	}}
	runtime := NewRuntime(BotConfig{ModelRoles: map[string]ModelRole{
		"chat":   {Group: "chat-route", Model: "chat-model"},
		"intent": {Group: "intent-route", Model: "intent-model"},
	}}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: profiles}, nil, nil, nil)
	runtime.SetLLMProviderRegistry(registry)

	run := func(provider LLMProvider) (string, error) {
		response, err := provider.Generate(context.Background(), llm.GenerateRequest{})
		if err != nil {
			return "", err
		}
		return response.Text, nil
	}
	chatResult, err := runtime.runLLMProvider(context.Background(), run)
	if err != nil || chatResult != "chat provider" {
		t.Fatalf("chat result=%q err=%v", chatResult, err)
	}
	intentResult, err := runtime.runLLMRouterProviderOnce(context.Background(), run)
	if err != nil || intentResult != "intent provider" {
		t.Fatalf("intent result=%q err=%v", intentResult, err)
	}
	if chat.calls != 1 || intent.calls != 1 {
		t.Fatalf("chat calls=%d intent calls=%d", chat.calls, intent.calls)
	}
}

func TestRegistryRouterRetryPolicyHonorsCallerMode(t *testing.T) {
	t.Run("retry", func(t *testing.T) {
		adapter := &retryRegistryAdapter{succeedAt: 2}
		registry, profiles := newRetryTestRegistry(t, adapter)
		profiles.Profiles[0].Group = llm.GroupIntent
		runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: profiles}, nil, nil, nil)
		runtime.SetLLMProviderRegistry(registry)

		result, err := runtime.runLLMRouterProvider(context.Background(), func(provider LLMProvider) (string, error) {
			response, generateErr := provider.Generate(context.Background(), llm.GenerateRequest{})
			if generateErr != nil {
				return "", generateErr
			}
			return response.Text, nil
		})
		if err != nil || result != "ok" || adapter.calls != 2 {
			t.Fatalf("result=%q err=%v calls=%d", result, err, adapter.calls)
		}
	})

	t.Run("once", func(t *testing.T) {
		adapter := &retryRegistryAdapter{succeedAt: 2}
		registry, profiles := newRetryTestRegistry(t, adapter)
		profiles.Profiles[0].Group = llm.GroupIntent
		runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), &stubLLMProfileStore{set: profiles}, nil, nil, nil)
		runtime.SetLLMProviderRegistry(registry)

		_, err := runtime.runLLMRouterProviderOnce(context.Background(), func(provider LLMProvider) (string, error) {
			_, generateErr := provider.Generate(context.Background(), llm.GenerateRequest{})
			return "", generateErr
		})
		if !errors.Is(err, context.DeadlineExceeded) || adapter.calls != 1 {
			t.Fatalf("err=%v calls=%d, want one attempt", err, adapter.calls)
		}
	})
}

func TestEmptyLLMOutputRetriesOnce(t *testing.T) {
	provider := &fixedRetryErrorProvider{err: fmt.Errorf(
		"llm: openai-compatible chat completions output is empty: %w",
		llm.ErrCompletionEmpty,
	)}
	_, err := generateWithTransientRetryTimeout(context.Background(), provider, llm.GenerateRequest{}, true, time.Second)
	if err == nil || !strings.Contains(err.Error(), "output is empty") {
		t.Fatalf("err=%v", err)
	}
	if provider.calls != 3 {
		t.Fatalf("calls=%d, want initial request plus two retries", provider.calls)
	}
}

func TestClassifiedNoTextErrorsSkipSameProfileRetry(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "truncated", err: fmt.Errorf("model result: %w", llm.ErrCompletionTruncatedNoText)},
		{name: "terminal", err: fmt.Errorf("model result: %w", llm.ErrCompletionHasNoText)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &fixedRetryErrorProvider{err: tt.err}
			_, err := generateWithTransientRetryTimeout(context.Background(), provider, llm.GenerateRequest{}, true, time.Second)
			if !errors.Is(err, tt.err) {
				t.Fatalf("err=%v, want %v", err, tt.err)
			}
			if provider.calls != 1 {
				t.Fatalf("calls=%d, want one attempt", provider.calls)
			}
		})
	}
}

func TestRoutingEmptyOutputRetriesThenFailsOverWithinGroup(t *testing.T) {
	store := &stubLLMProfileStore{set: llm.ProfileSet{
		Profiles: []llm.Profile{
			{ID: "main", Group: "default", Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "main-model"}},
			{ID: "routing-a", Group: "routing", Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "routing-a"}},
			{ID: "routing-b", Group: "routing", Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "routing-b"}},
		},
	}}
	primary := &fixedRetryErrorProvider{err: fmt.Errorf(
		"llm: openai-compatible chat completions output is empty: %w",
		llm.ErrCompletionEmpty,
	)}
	secondary := &capturingLLMProvider{reply: `{"reply":true}`}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), store, nil, nil, nil)
	var configuredModels []string
	runtime.SetLLMProviderConfigFactory(func(cfg llm.ProviderConfig) (LLMProvider, error) {
		configuredModels = append(configuredModels, cfg.Model)
		switch cfg.Model {
		case "routing-a":
			return primary, nil
		case "routing-b":
			return secondary, nil
		default:
			return nil, fmt.Errorf("unexpected model %q", cfg.Model)
		}
	})

	reply, err := runtime.runLLMRouterProvider(context.Background(), func(client LLMProvider) (string, error) {
		resp, generateErr := client.Generate(context.Background(), llm.GenerateRequest{})
		if generateErr != nil {
			return "", generateErr
		}
		return resp.Text, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply != `{"reply":true}` {
		t.Fatalf("reply=%q", reply)
	}
	if primary.calls != 3 {
		t.Fatalf("primary calls=%d, want initial request plus two retries", primary.calls)
	}
	if got, want := strings.Join(configuredModels, ","), "routing-a,routing-b"; got != want {
		t.Fatalf("configured models=%q, want %q", got, want)
	}
}

func TestContentPolicyRejectionKeepsOriginalErrorAndStopsRetry(t *testing.T) {
	raw := "Request was rejected because it was considered high risk by the content policy"
	provider := &fixedRetryErrorProvider{err: errors.New(raw)}
	_, err := generateWithTransientRetryPolicy(context.Background(), provider, llm.GenerateRequest{}, true, time.Second, 3, 0)
	if err == nil || err.Error() != raw {
		t.Fatalf("err=%v, want original error %q", err, raw)
	}
	if !errors.Is(err, errContentPolicyRejection) {
		t.Fatalf("err=%v is not classified as a content policy rejection", err)
	}
	if provider.calls != 1 {
		t.Fatalf("calls=%d, want one request without retry", provider.calls)
	}
	if shouldFailoverLLMError(err) {
		t.Fatal("content policy rejection must not try another provider")
	}
}

func TestContentPolicyRejectionStopsProfileFailover(t *testing.T) {
	first := &fixedRetryErrorProvider{err: errors.New("content_policy_violation: blocked")}
	second := &capturingLLMProvider{reply: "备用模型回复"}
	secondFactoryCalls := 0
	provider, err := newProfileFailoverLLMProvider([]llm.Profile{
		{ID: "first", Group: "default", Config: llm.ProviderConfig{Model: "model-a"}},
		{ID: "second", Group: "default", Config: llm.ProviderConfig{Model: "model-a"}},
	}, func(cfg llm.ProviderConfig) (LLMProvider, error) {
		if cfg.Model == "model-a" && first.calls == 0 {
			return first, nil
		}
		secondFactoryCalls++
		return second, nil
	}, true, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.Generate(context.Background(), llm.GenerateRequest{})
	if !errors.Is(err, errContentPolicyRejection) || response != nil {
		t.Fatalf("response=%+v err=%v", response, err)
	}
	if first.calls != 1 || secondFactoryCalls != 0 {
		t.Fatalf("first calls=%d second factory calls=%d", first.calls, secondFactoryCalls)
	}
}

func TestManagedAttemptTimeoutDoesNotReceiveWholeRequestDeadline(t *testing.T) {
	provider := &managedTimeoutProvider{}
	_, err := generateWithTransientRetryPolicy(context.Background(), provider, llm.GenerateRequest{}, false, 8*time.Second, 3, 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	// 自管计时的客户端不再套 8 秒的单次尝试期限，只剩统一的单次请求上限。
	if provider.calls != 1 || len(provider.deadlines) != 1 || provider.deadlines[0] < 4*time.Minute {
		t.Fatalf("calls=%d deadlines=%v, want one attempt under only the request cap", provider.calls, provider.deadlines)
	}
}

func TestKnownHeaderAndIdleTimeoutsSkipSameProfileRetry(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "response header", err: fmt.Errorf("llm: response header timeout after 60s: %w", context.DeadlineExceeded)},
		{name: "stream idle", err: fmt.Errorf("llm: stream idle timeout after 60s: %w", context.DeadlineExceeded)},
		{name: "json body idle", err: fmt.Errorf("llm: response body idle timeout after 60s: %w", context.DeadlineExceeded)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &fixedRetryErrorProvider{err: tt.err}
			_, err := generateWithTransientRetryPolicy(context.Background(), provider, llm.GenerateRequest{}, true, time.Second, 3, 0)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err=%v", err)
			}
			if provider.calls != 1 {
				t.Fatalf("calls=%d, want direct failover after one attempt", provider.calls)
			}
		})
	}
}

func TestTransientLLMRetryDisabledUsesOneFullAttempt(t *testing.T) {
	provider := &timeoutSequenceProvider{}
	_, err := generateWithTransientRetryPolicy(context.Background(), provider, llm.GenerateRequest{}, false, 8*time.Second, 3, 0)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err=%v", err)
	}
	if provider.calls != 1 || len(provider.deadlines) != 1 {
		t.Fatalf("calls=%d deadlines=%v", provider.calls, provider.deadlines)
	}
	if delta := provider.deadlines[0] - 8*time.Second; delta < -50*time.Millisecond || delta > 50*time.Millisecond {
		t.Fatalf("timeout=%s want about 8s", provider.deadlines[0])
	}
}

func TestTransientLLMRetrySharesAndDoesNotResetParentDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	parentDeadline, _ := ctx.Deadline()
	provider := &timeoutSequenceProvider{succeedAt: 4}
	if _, err := generateWithTransientRetryPolicy(ctx, provider, llm.GenerateRequest{}, true, 8*time.Second, 3, 0); err != nil {
		t.Fatal(err)
	}
	for i, remaining := range provider.deadlines {
		attemptDeadline := time.Now().Add(remaining)
		if attemptDeadline.After(parentDeadline.Add(50 * time.Millisecond)) {
			t.Fatalf("attempt %d reset parent deadline: attempt=%s parent=%s", i+1, attemptDeadline, parentDeadline)
		}
	}
}

func TestTransientLLMRetryDoesNotExtendCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	before, _ := ctx.Deadline()
	provider := &timeoutSequenceProvider{succeedAt: 2}
	if _, err := generateWithTransientRetryPolicy(ctx, provider, llm.GenerateRequest{}, true, 8*time.Second, 1, 0); err != nil {
		t.Fatal(err)
	}
	after, _ := ctx.Deadline()
	if after != before {
		t.Fatalf("caller deadline changed from %s to %s", before, after)
	}
}

func (t *retryPreservationTool) Name() string { return "test.lookup" }

func (t *retryPreservationTool) Description() string {
	return `测试检索工具。input: {}`
}

func (t *retryPreservationTool) Run(context.Context, map[string]any) (string, error) {
	t.calls++
	return "已经取得的工具证据", nil
}

type retryPreservationProvider struct {
	calls       int
	sawEvidence bool
}

func (p *retryPreservationProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.calls++
	switch p.calls {
	case 1:
		return &llm.GenerateResponse{Text: `{"action":"tool","tool":"test.lookup","input":{}}`}, nil
	case 2:
		return nil, fmt.Errorf("request failed: %w", context.DeadlineExceeded)
	case 3:
		for _, message := range req.Messages {
			if strings.Contains(message.Content, "已经取得的工具证据") {
				p.sawEvidence = true
				break
			}
		}
		return &llm.GenerateResponse{Text: `{"action":"final","content":"根据已取得的证据完成回答"}`}, nil
	default:
		return nil, fmt.Errorf("unexpected Generate call %d", p.calls)
	}
}

func (p *retryPreservationProvider) Stream(ctx context.Context, req llm.GenerateRequest) (<-chan llm.ChatEvent, error) {
	response, err := p.Generate(ctx, req)
	events := make(chan llm.ChatEvent, 2)
	if err != nil {
		events <- llm.ChatEvent{Type: llm.ChatEventError, Error: err.Error(), ErrorCause: err}
	} else {
		events <- textDelta(response.Text)
		events <- llm.ChatEvent{Type: llm.ChatEventDone}
	}
	close(events)
	return events, nil
}

func TestAgentStreamingRetryPreservesCompletedToolResults(t *testing.T) {
	provider := &retryPreservationProvider{}
	client := &transientRetryLLMProvider{provider: &streamingLLMProvider{provider: provider}}
	tool := &retryPreservationTool{}
	runner, err := agent.NewRunner(client, agent.Config{WorkDir: t.TempDir(), MaxSteps: 3}, agent.NewToolRegistry(tool))
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()
	response, err := runner.Run(context.Background(), agent.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "请检索后回答"}}})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "根据已取得的证据完成回答" || tool.calls != 1 || provider.calls != 3 || !provider.sawEvidence {
		t.Fatalf("response=%+v toolCalls=%d provider=%+v", response, tool.calls, provider)
	}
}

func TestAgentTransientRetryPreservesCompletedToolResults(t *testing.T) {
	store := &stubLLMProfileStore{set: llm.ProfileSet{
		Profiles: []llm.Profile{{
			ID:     "main",
			Group:  "default",
			Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "main"},
		}},
	}}
	provider := &retryPreservationProvider{}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(), store, nil, nil, nil)
	runtime.SetLLMProviderConfigFactory(func(llm.ProviderConfig) (LLMProvider, error) {
		return provider, nil
	})
	tool := &retryPreservationTool{}
	runCalls := 0
	reply, err := runtime.runLLMProvider(context.Background(), func(client LLMProvider) (string, error) {
		runCalls++
		runner, err := agent.NewRunner(client, agent.Config{WorkDir: t.TempDir(), MaxSteps: 3}, agent.NewToolRegistry(tool))
		if err != nil {
			return "", err
		}
		defer runner.Close()
		response, err := runner.Run(context.Background(), agent.Request{Messages: []llm.Message{{Role: llm.RoleUser, Content: "请检索后回答"}}})
		if err != nil {
			return "", err
		}
		return response.Text, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply != "根据已取得的证据完成回答" {
		t.Fatalf("reply = %q", reply)
	}
	if runCalls != 1 || tool.calls != 1 || provider.calls != 3 || !provider.sawEvidence {
		t.Fatalf("runCalls=%d toolCalls=%d providerCalls=%d sawEvidence=%v", runCalls, tool.calls, provider.calls, provider.sawEvidence)
	}
}

// 窗口按模型名推断有可能偏大；被供应商判为超限时必须收缩重试，而不是让这一轮
// 回复直接失败。
type contextOverflowProvider struct {
	limit    int64
	requests []llm.GenerateRequest
}

func (p *contextOverflowProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.requests = append(p.requests, req)
	budget := req.MaxContextTokens
	if budget <= 0 {
		budget = llm.DefaultMaxContextTokens
	}
	if budget > p.limit {
		return nil, fmt.Errorf("this model's maximum context length is %d tokens", p.limit)
	}
	return &llm.GenerateResponse{Text: "ok"}, nil
}

func TestContextOverflowShrinksBudgetAndRetries(t *testing.T) {
	provider := &contextOverflowProvider{limit: 32000}
	resp, err := generateWithTransientRetryPolicy(context.Background(), provider,
		llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "在吗"}}},
		true, 0, 0, 0)
	if err != nil {
		t.Fatalf("overflow was not recovered: %v", err)
	}
	if resp == nil || resp.Text != "ok" {
		t.Fatalf("resp = %#v", resp)
	}
	if len(provider.requests) < 2 {
		t.Fatalf("expected at least one retry, got %d attempts", len(provider.requests))
	}
	if first := provider.requests[0].MaxContextTokens; first != 0 {
		t.Fatalf("first attempt must use the profile budget, got %d", first)
	}
	last := provider.requests[len(provider.requests)-1].MaxContextTokens
	if last <= 0 || last > provider.limit {
		t.Fatalf("final attempt budget = %d, want a positive value within %d", last, provider.limit)
	}
}

func TestContextOverflowStopsAtTheFloorInsteadOfLooping(t *testing.T) {
	// 供应商窗口小到收缩也救不回来时，如实报错而不是无限重试。
	provider := &contextOverflowProvider{limit: 512}
	_, err := generateWithTransientRetryPolicy(context.Background(), provider,
		llm.GenerateRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "在吗"}}},
		true, 0, 0, 0)
	if err == nil {
		t.Fatal("expected the unrecoverable overflow to surface")
	}
	if !llm.IsContextOverflowError(err) {
		t.Fatalf("error lost its context-overflow identity: %v", err)
	}
	if len(provider.requests) > maxContextShrinkRetries+1 {
		t.Fatalf("shrink retries were not bounded: %d attempts", len(provider.requests))
	}
}

func TestShrinkContextForRetryHalvesDownToTheFloor(t *testing.T) {
	req := llm.GenerateRequest{}
	seen := []int64{}
	for {
		next, ok := shrinkContextForRetry(req, nil)
		if !ok {
			break
		}
		req = next
		seen = append(seen, req.MaxContextTokens)
		if len(seen) > 10 {
			t.Fatalf("shrink did not terminate: %v", seen)
		}
	}
	if len(seen) == 0 {
		t.Fatal("shrink never produced a smaller budget")
	}
	for index := 1; index < len(seen); index++ {
		if seen[index] >= seen[index-1] {
			t.Fatalf("budget did not shrink monotonically: %v", seen)
		}
	}
	if last := seen[len(seen)-1]; last != contextOverflowFloorTokens {
		t.Fatalf("final budget = %d, want the floor %d", last, contextOverflowFloorTokens)
	}
}

// 「llm: provider request failed: ... 403 Forbidden」不说明是哪个配置档在拒绝，
// 配了好几个的时候看不出该去改哪一个。上游调用失败要带上配置档、provider 和模型。
func TestProviderFailureNamesTheProfileAndModel(t *testing.T) {
	failing := &fixedRetryErrorProvider{err: errors.New(`llm: provider request failed: POST "https://gateway.test/v1": 403 Forbidden`)}
	provider, err := newProfileFailoverLLMProvider([]llm.Profile{{
		ID:     "first",
		Name:   "主力中转",
		Group:  "default",
		Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "gpt-5.6-terra"},
	}}, func(llm.ProviderConfig) (LLMProvider, error) {
		return failing, nil
	}, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	_, err = provider.Generate(context.Background(), llm.GenerateRequest{})
	if err == nil {
		t.Fatal("want the provider failure to surface")
	}
	for _, want := range []string{"主力中转", string(llm.ProviderOpenAICompatible), "gpt-5.6-terra", "403 Forbidden"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("err=%q must mention %q", err.Error(), want)
		}
	}
	// 标注只是包了一层给人看的身份，原始错误的判定不能因此改变。
	if !shouldFailoverLLMError(err) {
		t.Fatal("a 403 must still be treated as a failover-worthy provider error")
	}
}

// 请求自带的模型优先于配置档默认模型：报出来的要是这次真正调用的那个。
func TestProviderFailureNamesTheRequestedModel(t *testing.T) {
	failing := &fixedRetryErrorProvider{err: errors.New("llm: provider request failed: 500 Internal Server Error")}
	provider, err := newProfileFailoverLLMProvider([]llm.Profile{{
		ID:     "first",
		Name:   "主力中转",
		Group:  "default",
		Config: llm.ProviderConfig{Provider: llm.ProviderAnthropic, Model: "profile-default"},
	}}, func(llm.ProviderConfig) (LLMProvider, error) {
		return failing, nil
	}, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	_, err = provider.Generate(context.Background(), llm.GenerateRequest{Model: "claude-sonnet-4-5"})
	if err == nil || !strings.Contains(err.Error(), "claude-sonnet-4-5") {
		t.Fatalf("err=%v must name the model the request actually asked for", err)
	}
	if strings.Contains(err.Error(), "profile-default") {
		t.Fatalf("err=%v must not name the unused profile default model", err)
	}
}

// 内容安全拒绝不是「上游坏了」，标上配置档只会让人以为是配置问题。
func TestContentPolicyRejectionIsNotLabelledAsAProviderFault(t *testing.T) {
	failing := &fixedRetryErrorProvider{err: errors.New("content_policy_violation: blocked")}
	provider, err := newProfileFailoverLLMProvider([]llm.Profile{{
		ID:     "first",
		Name:   "主力中转",
		Group:  "default",
		Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "gpt-5.6-terra"},
	}}, func(llm.ProviderConfig) (LLMProvider, error) {
		return failing, nil
	}, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	_, err = provider.Generate(context.Background(), llm.GenerateRequest{})
	if !errors.Is(err, errContentPolicyRejection) {
		t.Fatalf("err=%v, want content policy rejection", err)
	}
	if strings.Contains(err.Error(), "配置档") {
		t.Fatalf("err=%q must not be labelled with a profile", err.Error())
	}
}

// 超时提示改写过正文，身份要单独补回去，否则又只剩「上游超时了」。
func TestTimeoutNoticeStillNamesTheProfile(t *testing.T) {
	failing := &fixedRetryErrorProvider{err: fmt.Errorf("llm: response header timeout after 60s: %w", context.DeadlineExceeded)}
	provider, err := newProfileFailoverLLMProvider([]llm.Profile{{
		ID:     "first",
		Name:   "主力中转",
		Group:  "default",
		Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, Model: "gpt-5-mini"},
	}}, func(llm.ProviderConfig) (LLMProvider, error) {
		return failing, nil
	}, false, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	_, err = provider.Generate(context.Background(), llm.GenerateRequest{})
	notice := publicChatErrorMessage(err)
	if !strings.HasPrefix(notice, "上游模型服务请求超时") {
		t.Fatalf("notice=%q, want the rewritten timeout message", notice)
	}
	for _, want := range []string{"主力中转", "gpt-5-mini"} {
		if !strings.Contains(notice, want) {
			t.Fatalf("notice=%q must mention %q", notice, want)
		}
	}
}

// 报错里写明了真实窗口（智谱 glm-4v-flash 的 16384）就一次缩到位，不再从 128K 减半
// 四次、每次都白吃一个 400。
func TestShrinkContextForRetryJumpsToReportedWindow(t *testing.T) {
	err := errors.New("400 Bad Request: Input validation error: `inputs` tokens + `max_new_tokens` must be <= 16384. Given: 20017 `inputs` tokens and 1024 `max_new_tokens`")
	next, ok := shrinkContextForRetry(llm.GenerateRequest{MaxContextTokens: 128000}, err)
	if !ok || next.MaxContextTokens != 16384 {
		t.Fatalf("shrunk = %d, %t; want 16384", next.MaxContextTokens, ok)
	}
	// 已经按报错的窗口发过还超限（估算偏小），就退回减半。
	again, ok := shrinkContextForRetry(next, err)
	if !ok || again.MaxContextTokens != 8192 {
		t.Fatalf("second shrink = %d, %t; want 8192", again.MaxContextTokens, ok)
	}
}

func TestUnifiedLLMFailurePolicy(t *testing.T) {
	for _, tc := range []struct {
		text            string
		retry, failover bool
		cooldown        time.Duration
	}{
		{"HTTP 500", true, true, llmCooldownTransient}, {"HTTP 529", true, true, llmCooldownTransient},
		{"HTTP 504", true, true, llmCooldownTransient}, {"HTTP 401", false, true, llmCooldownDefault},
		{"HTTP 520", true, true, llmCooldownTransient}, {"HTTP 522", true, true, llmCooldownTransient},
		{"HTTP 524", true, true, llmCooldownTransient}, {"HTTP 530", true, true, llmCooldownTransient},
		{"HTTP 501", true, true, llmCooldownTransient}, {"HTTP 599", true, true, llmCooldownTransient},
		{"HTTP 408", true, true, llmCooldownTransient},
		{`HTTP 400: {"error":{"message":"Failed to read request body"}}`, true, true, llmCooldownTransient},
		{"HTTP 404", false, false, 0}, {"HTTP 413", false, false, 0},
		{"HTTP 403", false, true, llmCooldownDefault}, {"HTTP 429", true, true, llmCooldownDefault},
		{`HTTP 403: {"error":{"message":"concurrency limit exceeded"}}`, true, true, llmCooldownDefault},
		{"HTTP 403: rate limit reached, please retry later", true, true, llmCooldownDefault},
		{"HTTP 403: 请求过于频繁", true, true, llmCooldownDefault},
		{"HTTP 403: You've reached your concurrent request limit. Please wait for your ongoing requests to finish and try again.", true, true, llmCooldownDefault},
		{"HTTP 403: Forbidden, invalid api key", false, true, llmCooldownDefault},
		{"HTTP 402: insufficient credits", false, true, llmCooldownDefault},
		{"HTTP 402: Payment Required", false, true, llmCooldownDefault},
		{"HTTP 400: invalid credit parameter", false, false, 0},
		{"request id abc500529429", false, false, 0}, {"model-503", false, false, 0},
		{"HTTP 400: bad parameter, request id 503", false, false, 0},
		{"context canceled", false, false, 0}, {"content_policy_violation HTTP 403", false, false, 0},
		{"diana: llm stream failed: local error: tls: bad record MAC", true, true, llmCooldownTransient},
		{`Post "https://example.test/v1/responses": local error: tls: bad record MAC`, true, true, llmCooldownTransient},
		{"diana: llm stream failed: stream error: stream ID 15; INTERNAL_ERROR; received from peer", true, true, llmCooldownTransient},
		{"stream error: stream ID 3; REFUSED_STREAM; received from peer", true, true, llmCooldownTransient},
	} {
		t.Run(tc.text, func(t *testing.T) {
			err := errors.New(tc.text)
			if shouldRetryTransientLLMError(err) != tc.retry || shouldFailoverLLMError(err) != tc.failover || llmCooldownDuration(err) != tc.cooldown {
				t.Fatalf("policy=%+v", llmErrorPolicy(err))
			}
		})
	}
}

// 网关把并发超限报成 403 时是一阵子的状态，要攒够连续失败才冷却；真的 403 鉴权失败一次就冷却。
func TestLLMFailurePolicy403ConcurrencyIsNotAuth(t *testing.T) {
	if llmErrorPolicy(errors.New(`HTTP 403: {"error":{"message":"concurrency limit exceeded"}}`)).immediate {
		t.Fatal("403 concurrency limit must not cool down immediately")
	}
	if !llmErrorPolicy(errors.New("HTTP 403 Forbidden")).immediate {
		t.Fatal("plain 403 must still cool down immediately")
	}
}

// 连接层故障按类型认，不靠报错文字：没见过的 TLS/连接错误也要重试、换候选。
func TestLLMTransportErrorPolicyByType(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"unseen tls local error", &streamingFailedError{reason: "local error: tls: mystery", cause: &net.OpError{Op: "local error", Err: errors.New("tls: mystery")}}, true},
		{"post reset", &url.Error{Op: "Post", URL: "https://example.test/v1/responses", Err: &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}}, true},
		{"record header", fmt.Errorf("stream: %w", tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}), true},
		{"certificate", &url.Error{Op: "Post", URL: "https://example.test", Err: &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := llmErrorPolicy(tc.err)
			if policy.retry != tc.retry || policy.failover != tc.retry {
				t.Fatalf("policy=%+v", policy)
			}
		})
	}
}

type flakyStreamProvider struct{ calls int }

func (p *flakyStreamProvider) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return nil, errors.New("unexpected non-streaming call")
}

func (p *flakyStreamProvider) Stream(context.Context, llm.GenerateRequest) (<-chan llm.ChatEvent, error) {
	p.calls++
	out := make(chan llm.ChatEvent, 3)
	if p.calls == 1 {
		cause := &net.OpError{Op: "local error", Err: errors.New("tls: bad record MAC")}
		out <- llm.ChatEvent{Type: llm.ChatEventTextDelta, Text: "半句"}
		out <- llm.ChatEvent{Type: llm.ChatEventError, Error: cause.Error(), ErrorCause: cause}
	} else {
		out <- llm.ChatEvent{Type: llm.ChatEventTextDelta, Text: "完整回复"}
		out <- llm.ChatEvent{Type: llm.ChatEventDone}
	}
	close(out)
	return out, nil
}

// 流到一半连接被打断、还没往外发任何内容时，原地重发一次就拿到完整回复，用户无感。
func TestStreamTransportErrorRetriesTransparently(t *testing.T) {
	inner := &flakyStreamProvider{}
	resp, err := generateWithTransientRetryPolicy(context.Background(), &streamingLLMProvider{provider: inner}, llm.GenerateRequest{}, true, 0, 2, 0)
	if err != nil || resp == nil || resp.Text != "完整回复" || inner.calls != 2 {
		t.Fatalf("calls=%d resp=%+v err=%v", inner.calls, resp, err)
	}
}

type succeedAfterErrorsProvider struct {
	calls     int
	succeedAt int
	err       error
}

func (p *succeedAfterErrorsProvider) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.calls++
	if p.calls >= p.succeedAt {
		return &llm.GenerateResponse{Text: "ok"}, nil
	}
	return nil, p.err
}

// 生产 12-10：Kimi 回 403「concurrent request limit」，默认两次重试只等了两秒多就放弃，
// 聊天模型又没有可切的候选，私聊里一条表情包就没了回复。并发超限要多等几轮。
func TestConcurrencyLimitRetriesLongerThanDefault(t *testing.T) {
	kimiErr := errors.New(`配置档“kimi”(openai_responses · k3) 调用失败：diana: llm stream failed: POST "https://api.kimi.com/coding/v1/responses": 403 Forbidden {"message":"You've reached your concurrent request limit. Please wait for your ongoing requests to finish and try again.","type":"access_terminated_error"}`)
	provider := &succeedAfterErrorsProvider{succeedAt: 5, err: kimiErr}
	resp, err := generateWithTransientRetryPolicy(context.Background(), provider, llm.GenerateRequest{}, true, 0, llmTransientMaxRetries, 0)
	if err != nil || resp == nil || resp.Text != "ok" {
		t.Fatalf("resp=%v err=%v, want success after concurrency limit clears", resp, err)
	}

	always := &fixedRetryErrorProvider{err: kimiErr}
	if _, err := generateWithTransientRetryPolicy(context.Background(), always, llm.GenerateRequest{}, true, 0, llmTransientMaxRetries, 0); err == nil {
		t.Fatal("want error when the limit never clears")
	}
	if always.calls != llmConcurrencyLimitMaxRetries+1 {
		t.Fatalf("calls=%d, want %d", always.calls, llmConcurrencyLimitMaxRetries+1)
	}
}

// 按频率限流（429）和关掉重试的调用方不受影响。
func TestConcurrencyLimitRetryLeavesOtherErrorsAlone(t *testing.T) {
	rateLimited := &fixedRetryErrorProvider{err: errors.New("HTTP 429 Too Many Requests")}
	_, _ = generateWithTransientRetryPolicy(context.Background(), rateLimited, llm.GenerateRequest{}, true, 0, llmTransientMaxRetries, 0)
	if rateLimited.calls != llmTransientMaxRetries+1 {
		t.Fatalf("429 calls=%d, want %d", rateLimited.calls, llmTransientMaxRetries+1)
	}
	disabled := &fixedRetryErrorProvider{err: errors.New("HTTP 403: You've reached your concurrent request limit.")}
	_, _ = generateWithTransientRetryPolicy(context.Background(), disabled, llm.GenerateRequest{}, false, 0, llmTransientMaxRetries, 0)
	if disabled.calls != 1 {
		t.Fatalf("retry disabled calls=%d, want 1", disabled.calls)
	}
}

func TestKimiConcurrencyLimitCountsAsUpstreamOutage(t *testing.T) {
	if !isLLMUpstreamOutage(errors.New(`403 Forbidden {"message":"You've reached your concurrent request limit. Please wait for your ongoing requests to finish and try again."}`)) {
		t.Fatal("Kimi concurrency limit should defer memory jobs like other upstream outages")
	}
}

func TestProfileChatConcurrencyLimitUsesNextCandidate(t *testing.T) {
	for _, purpose := range []string{PurposeReply, PurposeMemoryExtract} {
		t.Run(purpose, func(t *testing.T) {
			busy := errors.New("403 Forbidden: You've reached your concurrent request limit.")
			first := &fixedRetryErrorProvider{err: busy}
			last := &succeedAfterErrorsProvider{succeedAt: 5, err: busy}
			provider, err := newProfileFailoverLLMProvider([]llm.Profile{
				{ID: "a", Config: llm.ProviderConfig{Model: "a"}},
				{ID: "b", Config: llm.ProviderConfig{Model: "b"}},
			}, func(cfg llm.ProviderConfig) (LLMProvider, error) {
				if cfg.Model == "a" {
					return first, nil
				}
				return last, nil
			}, true, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			provider.recoveryPolicy.retryDelay = 0
			ctx := withLLMUsagePurpose(context.Background(), purpose)
			response, err := provider.Generate(ctx, llm.GenerateRequest{})
			want := llmConcurrencyLimitMaxRetries + 1
			if purpose == PurposeReply {
				want = 1
			}
			if err != nil || response == nil || response.Text != "ok" || first.calls != want || last.calls != 5 {
				t.Fatalf("first=%d last=%d response=%v err=%v", first.calls, last.calls, response, err)
			}
		})
	}
}
