// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	routingResponsesBody = `{"id":"resp_test","object":"response","created_at":1,"model":"gpt-test","output":[{"type":"message","id":"msg_test","status":"completed","role":"assistant","content":[{"type":"output_text","text":"{\"relevance\":{\"directed\":false}}","annotations":[]}]}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7},"status":"completed"}`
	routingDecisionsBody = `{"model":"gpt-6-luna","answers":[{"name":"chat_in","type":"score","score":1,"confidence":0.7},{"name":"relevance","type":"predicate","probability":0.91}]}`
)

// routingServer 记下每次请求打到的路径；decisions 为 nil 时 /v1/decisions 正常作答。
type routingServer struct {
	mu        sync.Mutex
	paths     []string
	decisions func(http.ResponseWriter)
}

func (s *routingServer) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		switch r.URL.Path {
		case "/v1/decisions":
			if s.decisions != nil {
				s.decisions(w)
				return
			}
			io.WriteString(w, routingDecisionsBody)
		case "/v1/responses":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, routingResponsesBody)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

func (s *routingServer) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	paths := s.paths
	s.paths = nil
	return paths
}

func decisionRequest(model string) GenerateRequest {
	return GenerateRequest{Model: model, Decision: typeSafeTestSpec(), Messages: []Message{{Role: RoleUser, Content: "diana 在吗"}}}
}

func TestOpenAIChannelRoutesDecisionRequestsByModel(t *testing.T) {
	upstream := &routingServer{}
	server := httptest.NewServer(upstream.handler(t))
	defer server.Close()
	client, err := NewClient(ProviderConfig{Provider: ProviderOpenAIResponses, APIKey: "key", BaseURL: server.URL + "/v1", Model: "gpt-6-luna"}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// gpt-6-luna 本身能聊天：不带判断题的请求照常走 Responses。
	if _, err := client.Generate(ctx, GenerateRequest{Model: "gpt-6-luna", Messages: []Message{{Role: RoleUser, Content: "hello"}}}); err != nil {
		t.Fatal(err)
	}
	if got := upstream.take(); strings.Join(got, ",") != "/v1/responses" {
		t.Fatalf("text request paths = %v", got)
	}

	resp, err := client.Generate(ctx, decisionRequest("gpt-6-luna"))
	if err != nil {
		t.Fatal(err)
	}
	if got := upstream.take(); strings.Join(got, ",") != "/v1/decisions" || !strings.Contains(resp.Text, `"directed":true`) || resp.Provider != ProviderOpenAIResponses {
		t.Fatalf("decision request paths = %v resp = %+v", got, resp)
	}

	// 聚合网关常带命名空间，去掉后按完整模型名比。
	if _, err := client.Generate(ctx, decisionRequest("openai/gpt-6-luna")); err != nil {
		t.Fatal(err)
	}
	if got := upstream.take(); strings.Join(got, ",") != "/v1/decisions" {
		t.Fatalf("namespaced model paths = %v", got)
	}

	// 同族但不支持 Decisions 的模型，判断题照旧写进提示词走 Responses。
	for _, model := range []string{"gpt-6-luna-healthcare", "gpt-5.6-luna"} {
		if _, err := client.Generate(ctx, decisionRequest(model)); err != nil {
			t.Fatal(err)
		}
		if got := upstream.take(); strings.Join(got, ",") != "/v1/responses" {
			t.Fatalf("%s paths = %v", model, got)
		}
	}

	streamable := client.(interface {
		Stream(context.Context, GenerateRequest) (<-chan ChatEvent, error)
	})
	events, err := streamable.Stream(ctx, decisionRequest("gpt-6-luna"))
	if err != nil {
		t.Fatal(err)
	}
	var done bool
	for event := range events {
		if event.Type == ChatEventDone && event.Response != nil && strings.Contains(event.Response.Text, `"directed":true`) {
			done = true
		}
	}
	if got := upstream.take(); !done || strings.Join(got, ",") != "/v1/decisions" {
		t.Fatalf("stream done=%v paths=%v", done, got)
	}
}

func TestOpenAIDecisionFallsBackWhenProxyLacksEndpoint(t *testing.T) {
	for name, reply := range map[string]func(http.ResponseWriter){
		"404": func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":"not found"}`)
		},
		"405": func(w http.ResponseWriter) { w.WriteHeader(http.StatusMethodNotAllowed) },
		"html": func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, `<!doctype html><title>gateway</title>`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := &routingServer{decisions: reply}
			server := httptest.NewServer(upstream.handler(t))
			defer server.Close()
			client, err := NewClient(ProviderConfig{Provider: ProviderOpenAIResponses, APIKey: "key", BaseURL: server.URL + "/v1", Model: "gpt-6-luna"}, WithHTTPClient(server.Client()))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.Generate(context.Background(), decisionRequest("gpt-6-luna")); err != nil {
				t.Fatal(err)
			}
			if got := upstream.take(); strings.Join(got, ",") != "/v1/decisions,/v1/responses" {
				t.Fatalf("first call paths = %v", got)
			}
			// 记住这个地址没有 Decisions，下一次直接走文字判断。
			if _, err := client.Generate(context.Background(), decisionRequest("gpt-6-luna")); err != nil {
				t.Fatal(err)
			}
			if got := upstream.take(); strings.Join(got, ",") != "/v1/responses" {
				t.Fatalf("second call paths = %v", got)
			}
		})
	}
}

func TestOpenAIDecisionKeepsRealUpstreamErrors(t *testing.T) {
	upstream := &routingServer{decisions: func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusTooManyRequests)
		io.WriteString(w, `{"error":"rate limited"}`)
	}}
	server := httptest.NewServer(upstream.handler(t))
	defer server.Close()
	client, err := NewClient(ProviderConfig{Provider: ProviderOpenAIResponses, APIKey: "key", BaseURL: server.URL + "/v1", Model: "gpt-6-luna"}, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Generate(context.Background(), decisionRequest("gpt-6-luna")); err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("err = %v", err)
	}
	if got := upstream.take(); strings.Join(got, ",") != "/v1/decisions" {
		t.Fatalf("paths = %v", got)
	}
}

func TestTryDecisionFallbackRules(t *testing.T) {
	endpoint := "https://decisions.example/v1/decisions-" + t.Name()
	called := 0
	call := func(err error) func() (*GenerateResponse, error) {
		return func() (*GenerateResponse, error) {
			called++
			return nil, err
		}
	}
	if _, handled, err := tryDecision(endpoint, "m", false, call(errDecisionInputUnsupported)); handled || err != nil {
		t.Fatalf("unsupported input should fall back: handled=%v err=%v", handled, err)
	}
	// 输入不支持不代表上游没有接口，下一次仍会先试 Decisions。
	if _, handled, _ := tryDecision(endpoint, "m", false, call(errors.New("boom"))); !handled || called != 2 {
		t.Fatalf("handled=%v called=%d", handled, called)
	}
	// 只会做判断的模型没有文字接口可退，接口缺失照实报错，也不记进缓存。
	if _, handled, err := tryDecision(endpoint, "only", true, call(errDecisionEndpointMissing)); !handled || !errors.Is(err, errDecisionEndpointMissing) {
		t.Fatalf("decision-only: handled=%v err=%v", handled, err)
	}
	if missingDecisionEndpoints.missing(endpoint, "only") {
		t.Fatal("decision-only failure must not be remembered")
	}
}

func TestDecisionEndpointMemoryExpires(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	memory := decisionEndpointMemory{until: map[string]time.Time{}, now: func() time.Time { return now }}
	memory.remember("https://proxy.example/v1/decisions", "gpt-6-luna")
	if !memory.missing("https://proxy.example/v1/decisions", "openai/gpt-6-luna") {
		t.Fatal("namespaced model should share the remembered entry")
	}
	now = now.Add(missingDecisionEndpointTTL + time.Second)
	if memory.missing("https://proxy.example/v1/decisions", "gpt-6-luna") {
		t.Fatal("entry should expire so the proxy is probed again")
	}
}

func TestGeminiDecisionSupportPrefersDeclaredMethods(t *testing.T) {
	cfg := ProviderConfig{Provider: ProviderGemini, Models: []ModelInfo{
		{ID: "gemini-judge-2", SupportedGenerationMethods: []string{"createDecision"}},
		{ID: "gemini-4-hydrogen", SupportedGenerationMethods: []string{"generateContent", "countTokens", "createDecision"}},
		{ID: "gemini-3-flash", SupportedGenerationMethods: []string{"generateContent", "countTokens"}},
		{ID: "gemini-decision-9", SupportedGenerationMethods: []string{"generateContent"}},
	}}
	for model, want := range map[string][2]bool{
		"gemini-judge-2":    {true, true},   // 名字不带 decision，靠声明认出来
		"gemini-4-hydrogen": {true, false},  // 两样都支持：只有判断请求走 Decisions
		"gemini-3-flash":    {false, false}, // 没声明 createDecision
		"gemini-decision-9": {false, false}, // 声明优先于名字
		"gemini-decision-1": {true, true},   // 没同步过声明，退回按名字认
	} {
		supported, only := geminiDecisionSupport(cfg, model)
		if supported != want[0] || only != want[1] {
			t.Errorf("%s: supported=%v only=%v, want %v", model, supported, only, want)
		}
	}
}

func TestGeminiDecisionOnlyModelReportsMissingEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/decisions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `404 page not found`)
	}))
	defer server.Close()
	cfg := ProviderConfig{Provider: ProviderGemini, APIKey: "key", BaseURL: server.URL, Model: "gemini-judge-2", Models: []ModelInfo{{ID: "gemini-judge-2", SupportedGenerationMethods: []string{"createDecision"}}}}
	client, err := NewClient(cfg, WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Generate(context.Background(), decisionRequest("gemini-judge-2")); !errors.Is(err, errDecisionEndpointMissing) {
		t.Fatalf("err = %v", err)
	}
}

func TestGeminiModelListKeepsDeclaredMethods(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"models":[{"name":"models/gemini-decision-1","outputTokenLimit":1,"supportedGenerationMethods":["createDecision"]},{"name":"models/gemini-3-flash","supportedGenerationMethods":["generateContent","countTokens"]}]}`)
	}))
	defer server.Close()
	models, err := ListModels(context.Background(), ProviderConfig{Provider: ProviderGemini, APIKey: "key", BaseURL: server.URL}, WithHTTPClient(server.Client()))
	if err != nil || len(models) != 2 {
		t.Fatalf("models=%+v err=%v", models, err)
	}
	if strings.Join(models[0].SupportedGenerationMethods, ",") != "createDecision" || strings.Join(models[1].SupportedGenerationMethods, ",") != "generateContent,countTokens" {
		t.Fatalf("methods lost: %+v", models)
	}
}
