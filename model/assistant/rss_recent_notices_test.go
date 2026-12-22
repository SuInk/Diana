// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// rssRecentProvider 按条目链接回复，并记下每次判断看到的用户消息。
type rssRecentProvider struct{ prompts []string }

func (p *rssRecentProvider) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	prompt := req.Messages[len(req.Messages)-1].Content
	p.prompts = append(p.prompts, prompt)
	id := "a1"
	if strings.Contains(prompt, "status/b1") {
		id = "b1"
	}
	return &llm.GenerateResponse{Text: fmt.Sprintf(`{"notify":true,"reply_mode":"processed","reply":"概括%s https://x.com/tibo/status/%s"}`, id, id)}, nil
}

// 同一轮里后面的来源、以及下一轮，都要看得到这条订阅刚推过的内容。
func TestRSSJudgeSeesNoticesFromOtherSources(t *testing.T) {
	next := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimPrefix(req.URL.Path, "/")
		items := []string{rssTestItem(name+"1", "News "+name, "body", ""), rssTestItem(name+"0", "Old", "old", "")}
		if next && name == "a" {
			items = append([]string{rssTestItem("a2", "News again", "body", "")}, items...)
		}
		fmt.Fprint(w, rssTestBody(items...))
	}))
	defer server.Close()

	provider := &rssRecentProvider{}
	watch := Reminder{
		ID: "r1", Kind: ReminderKindRSSWatch, IntervalSeconds: 3600, FeedURL: server.URL + "/a",
		OwnerID: "10001", UserID: "10001", GroupID: "20001", FeedRuleMode: "llm", FeedJudgePrompt: "推过的不再推，命中时概括",
		FeedSourcesJSON: encodeReminderFeedSources([]ReminderFeedSource{
			{FeedURL: server.URL + "/a", LastItemID: "a0"}, {FeedURL: server.URL + "/b", LastItemID: "b0"},
		}),
	}
	// 每轮换一个插件实例，绕开 30 秒的抓取缓存；订阅状态只从存储里带过去。
	store := &stubReminderStore{items: []Reminder{watch}}
	run := func() {
		t.Helper()
		r := rssMediaRuntime(t, NewRSSWatchPlugin(server.Client()), provider)
		r.reminders = store
		item := store.Reminders()[0]
		item.PendingDelivery = ""
		if _, err := r.runClaimedRSSWatch(context.Background(), item); err != nil {
			t.Fatal(err)
		}
	}
	run()
	if len(provider.prompts) != 2 {
		t.Fatalf("judge calls = %d", len(provider.prompts))
	}
	if strings.Contains(provider.prompts[0], "最近已推送") {
		t.Fatalf("first judgment has history: %s", provider.prompts[0])
	}
	if !strings.Contains(provider.prompts[1], "最近已推送") || !strings.Contains(provider.prompts[1], "概括a1") {
		t.Fatalf("second source cannot see the first notice: %s", provider.prompts[1])
	}
	next = true
	run()
	if len(provider.prompts) != 3 || !strings.Contains(provider.prompts[2], "概括a1") || !strings.Contains(provider.prompts[2], "概括b1") {
		t.Fatalf("next round lost the history: %v", provider.prompts[2:])
	}
}

func TestRSSRecentNoticesPruneAndClean(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	item := Reminder{FeedRuleMode: "llm", FeedJudgePrompt: "x"}
	rememberRSSNotice(&item, "过期", now.Add(-rssRecentNoticeTTL-time.Hour))
	for index := 0; index < rssRecentNoticeMaxItems+5; index++ {
		rememberRSSNotice(&item, fmt.Sprintf("RSS 来源\n第%d条[CQ:image,file=https://example.com/a.jpg]", index), now)
	}
	notices := rssRecentNotices(item, now)
	if len(notices) != rssRecentNoticeMaxItems || !strings.Contains(notices[0].Text, "第5条") {
		t.Fatalf("notices = %+v", notices)
	}
	if strings.Contains(notices[0].Text, "CQ:") || strings.Contains(notices[0].Text, "\n") {
		t.Fatalf("notice not cleaned: %q", notices[0].Text)
	}
	regex := Reminder{FeedRuleMode: "regex", FeedJudgePrompt: "x"}
	rememberRSSNotice(&regex, "内容", now)
	if regex.FeedRecentNoticesJSON != "" {
		t.Fatal("regex subscription stored notices")
	}
}
