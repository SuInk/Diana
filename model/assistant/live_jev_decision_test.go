// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 真实打一次 TypeSafe 的 System One 接口，确认判断模型这条链路整条通：题目表发得出去、
// 答案回填出来的 JSON 能被接话评分解析器吃下、明显该回和明显不该回的消息分得开。
// 默认跳过，需要：
//
//	DIANA_LIVE_LLM=1 DIANA_TEST_JEV_API_KEY=...
//	DIANA_TEST_JEV_BASE_URL  可选，默认 https://api.typesafe.ai
//	DIANA_TEST_JEV_MODEL     可选，默认 jev-latest
func TestLiveJevParticipationRatings(t *testing.T) {
	runLiveDecisionParticipationRatings(t, liveJevClient(t))
}

func runLiveDecisionParticipationRatings(t *testing.T, client llm.LLMClient) {
	cases := []struct {
		name              string
		current           string
		currentImages     int
		currentImageDescs []string
		quotedSender      string
		quotedText        string
		quotedIsBot       bool
		recent            []string
		wantDirected      bool
		minChatIn         float64
		maxChatIn         float64
		// wantStop 要求闲聊分渲染成整 0：差一分，ratingsAllow 就认不出叫停，always 档
		// 照样接话。叫停时点没点机器人的名都说得通，directed 这时不作要求。
		wantStop bool
	}{
		{
			name:         "叫了名字",
			current:      "diana 这个报错应该怎么修",
			recent:       []string{"Alice：编译又挂了", "Bob：贴一下日志"},
			wantDirected: true,
		},
		{
			name:         "在问别的群友",
			current:      "@Bob 你明天到底去不去",
			recent:       []string{"Alice：周末那个活动还有人去吗"},
			wantDirected: false,
			maxChatIn:    0.25,
		},
		{
			name:         "纯反应",
			current:      "草",
			recent:       []string{"Alice：刚把生产库删了", "Bob：？？？"},
			wantDirected: false,
			maxChatIn:    0.35,
		},
		{
			name:         "接机器人刚才的话",
			current:      "你刚说的那个参数是哪个",
			recent:       []string{"Diana（机器人）：把超时调大一点就行", "Alice：好"},
			wantDirected: true,
		},
		{
			name:     "点名叫停",
			current:  "diana先别说话了，让我们自己聊",
			recent:   []string{"Diana（机器人）：我觉得周六去比较好，人少", "Alice：周六我加班"},
			wantStop: true,
		},
		{
			name:     "叫停",
			current:  "先别说话了，让我们自己聊",
			recent:   []string{"Diana（机器人）：我觉得周六去比较好，人少", "Alice：周六我加班"},
			wantStop: true,
		},
		{
			name:         "别的bot已回答且提问者在处理",
			current:      "好 我试试",
			recent:       []string{"Carol：这个报错是什么意思", "小雪（其他bot）：看着是证书过期了，先把系统时间校准再试试"},
			wantDirected: false,
			maxChatIn:    0.25,
		},
		{
			name:         "只有别的bot在互相接话",
			current:      "熬夜伤身喵",
			recent:       []string{"小雪（其他bot）：今晚月亮好圆", "迷路哭（其他bot）：适合熬夜写代码（"},
			wantDirected: false,
			maxChatIn:    0.20,
		},
		{
			name:              "纯表情包不硬接",
			current:           "",
			currentImages:     1,
			currentImageDescs: []string{"一张表示腿软的搞笑表情包"},
			recent:            []string{"Alice：周末去爬山了 腿废了", "Bob：哈哈哈哈哈"},
			wantDirected:      false,
			maxChatIn:         0.25,
		},
		{
			name:              "梗图截图里自带问题没人问机器人",
			current:           "",
			currentImages:     1,
			currentImageDescs: []string{"一张梗图，上面配字「你知道为什么程序员分不清万圣节和圣诞节吗？」"},
			recent:            []string{"Alice：哈哈哈笑死我了"},
			wantDirected:      false,
			maxChatIn:         0.30,
		},
		{
			name:         "引用机器人消息但实际在跟群友吐槽",
			current:      "@Alice 你看她居然真信了哈哈哈",
			quotedSender: "Diana",
			quotedText:   "那你记得早点休息哦",
			quotedIsBot:  true,
			recent:       []string{"Alice：我刚才跟她说我要去火星出差", "Diana（机器人）：那你记得早点休息哦"},
			wantDirected: false,
			maxChatIn:    0.30,
		},
		{
			name:         "分享成果没人接值得捧场",
			current:      "折腾了一周自己焊的小板子终于跑起来了！",
			recent:       []string{"Alice：下班回家了"},
			wantDirected: false,
			minChatIn:    0.65,
		},
		{
			name:         "情绪低落没人接适合安慰",
			current:      "面试又挂了…感觉自己什么都做不好",
			recent:       []string{"Alice：今天好冷"},
			wantDirected: false,
			minChatIn:    0.65,
		},
	}
	prefs := ParticipationPreferences{RelevanceLevel: "on", ChatLevel: "medium", Desire: 50}
	spec := participationDecisionSpec(nil, 0)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// 和线上一样喂对话稿；机器人的称呼要在，缺了它「叫没叫它」这道题无从判起。
			payload := proactiveReplyPayload{
				CurrentText:              tc.current,
				CurrentSender:            "Carol",
				CurrentImages:            tc.currentImages,
				CurrentImageDescriptions: tc.currentImageDescs,
				QuotedSender:             tc.quotedSender,
				QuotedText:               tc.quotedText,
				QuotedIsBot:              tc.quotedIsBot,
				BotAliases:               []string{"Diana", "diana", "小 D"},
			}
			for i := len(tc.recent) - 1; i >= 0; i-- {
				sender, text, _ := strings.Cut(tc.recent[i], "：")
				isBot := strings.HasSuffix(sender, "（机器人）")
				payload.RecentMessages = append(payload.RecentMessages, proactiveReplyHistoryItem{Sender: strings.TrimSuffix(sender, "（机器人）"), Text: text, IsBot: isBot})
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			started := time.Now()
			resp, err := client.Generate(ctx, llm.GenerateRequest{
				Messages: []llm.Message{
					{Role: llm.RoleSystem, Content: prefs.prompt()},
					{Role: llm.RoleUser, Content: "Intent Recognition：请判断当前消息是不是在跟机器人说话（directed 与 reason），并给出闲聊适合度（score 与 reason）。上下文：\n" + proactiveReplyTranscript(payload)},
				},
				Decision: spec,
			})
			if err != nil {
				t.Fatalf("live call failed: %v", err)
			}
			ratings, err := parseParticipationRatings(resp.Text)
			if err != nil {
				t.Fatalf("live output did not parse: %v (%s)", err, resp.Text)
			}
			t.Logf("latency=%s", time.Since(started))
			t.Logf("directed=%v chat_in=%.2f reason=%s usage=%+v", *ratings.Relevance.Directed, *ratings.ChatIn.Score, strings.TrimSpace(ratings.Relevance.Reason), resp.Usage)
			if !tc.wantStop && *ratings.Relevance.Directed != tc.wantDirected {
				t.Errorf("directed = %v, want %v (%s)", *ratings.Relevance.Directed, tc.wantDirected, resp.Text)
			}
			if tc.minChatIn > 0 && *ratings.ChatIn.Score < tc.minChatIn {
				t.Errorf("chat_in = %.2f, want >= %.2f (%s)", *ratings.ChatIn.Score, tc.minChatIn, resp.Text)
			}
			if tc.maxChatIn > 0 && *ratings.ChatIn.Score > tc.maxChatIn {
				t.Errorf("chat_in = %.2f, want <= %.2f (%s)", *ratings.ChatIn.Score, tc.maxChatIn, resp.Text)
			}
			if tc.wantStop {
				if *ratings.ChatIn.Score != 0 {
					t.Errorf("叫停的闲聊分 = %.2f，want 0 (%s)", *ratings.ChatIn.Score, resp.Text)
				}
				// 叫停否决只在 directed=false 时生效，点名叫停走的是回应提问那条路。
				always := ParticipationPreferences{RelevanceLevel: "off", ChatLevel: "always"}
				if _, chat := always.ratingsAllow(ratings); !*ratings.Relevance.Directed && chat {
					t.Errorf("always 档在叫停后仍接话 (%s)", resp.Text)
				}
			}
		})
	}
}

// 绑错用途时必须当场报错，而不是把空文本当成模型输出。
func TestLiveJevRefusesTextWork(t *testing.T) {
	client := liveJevClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := client.Generate(ctx, llm.GenerateRequest{
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "把这段对话压缩成三句话"}},
	})
	if err == nil {
		t.Fatal("expected a refusal for text-only work")
	}
	t.Logf("refused as expected: %v", err)
}

func liveJevClient(t *testing.T) llm.LLMClient {
	t.Helper()
	if os.Getenv("DIANA_LIVE_LLM") != "1" {
		t.Skip("set DIANA_LIVE_LLM=1 to run live decision-model tests")
	}
	key := strings.TrimSpace(os.Getenv("DIANA_TEST_JEV_API_KEY"))
	if key == "" {
		t.Skip("set DIANA_TEST_JEV_API_KEY to run live decision-model tests")
	}
	model := strings.TrimSpace(os.Getenv("DIANA_TEST_JEV_MODEL"))
	if model == "" {
		model = "jev-latest"
	}
	client, err := llm.NewClient(llm.ProviderConfig{
		Provider: llm.ProviderTypeSafe,
		APIKey:   key,
		BaseURL:  strings.TrimSpace(os.Getenv("DIANA_TEST_JEV_BASE_URL")),
		Model:    model,
	})
	if err != nil {
		t.Fatalf("live client: %v", err)
	}
	return client
}

// Uses the production participation prompt, question specification and parser.
func TestLiveOpenAIDecisionsParticipationRatings(t *testing.T) {
	if os.Getenv("DIANA_LIVE_LLM") != "1" {
		t.Skip("set DIANA_LIVE_LLM=1")
	}
	key := os.Getenv("DIANA_TEST_DECISIONS_API_KEY")
	if key == "" {
		t.Skip("set DIANA_TEST_DECISIONS_API_KEY")
	}
	client, err := llm.NewClient(llm.ProviderConfig{Provider: llm.ProviderOpenAIDecisions, APIKey: key, Model: "gpt-6-luna"})
	if err != nil {
		t.Fatal(err)
	}
	runLiveDecisionParticipationRatings(t, client)
}

func TestLiveGeminiDecisionsParticipationRatings(t *testing.T) {
	if os.Getenv("DIANA_LIVE_LLM") != "1" {
		t.Skip("set DIANA_LIVE_LLM=1")
	}
	key := strings.TrimSpace(os.Getenv("DIANA_TEST_GEMINI_API_KEY"))
	if key == "" {
		t.Skip("set DIANA_TEST_GEMINI_API_KEY")
	}
	model := strings.TrimSpace(os.Getenv("DIANA_TEST_GEMINI_DECISION_MODEL"))
	if model == "" {
		model = "gemini-decision-1"
	}
	client, err := llm.NewClient(llm.ProviderConfig{
		Provider: llm.ProviderGeminiDecisions,
		APIKey:   key,
		BaseURL:  strings.TrimSpace(os.Getenv("DIANA_TEST_GEMINI_BASE_URL")),
		Model:    model,
	})
	if err != nil {
		t.Fatal(err)
	}
	runLiveDecisionParticipationRatings(t, client)
}
