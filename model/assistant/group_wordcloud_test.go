// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"image/png"
	"os"
	"strings"
	"testing"
	"time"
)

func TestWordCloudCounterHeuristic(t *testing.T) {
	counter := &WordCloudCounter{counts: map[string]int{}}
	for _, text := range []string{
		"哈哈哈哈哈", "哈哈哈", "下班了吗", "下班", "我觉得 OK", "@某人 下班[图片]", "草", "草",
		"1234 5678", "cool cool cool",
	} {
		counter.Add(text)
	}
	got := map[string]int{}
	for _, word := range counter.Top(0) {
		got[word.Text] = word.Count
	}
	if got["哈哈哈"] != 2 {
		t.Fatalf("叠字没收拢：%v", got)
	}
	if got["下班"] != 3 {
		t.Fatalf("下班 = %d, want 3：%v", got["下班"], got)
	}
	if got["草"] != 2 {
		t.Fatalf("整句单字回复应保留：%v", got)
	}
	for _, unwanted := range []string{"我", "觉得", "ok", "图片", "1234", "某人"} {
		if _, ok := got[unwanted]; ok {
			t.Fatalf("%q 不该进词云：%v", unwanted, got)
		}
	}
	if _, ok := got["cool"]; ok {
		t.Fatalf("只出现在一条消息里的词不该算多次：%v", got)
	}
}

func TestIsWordCloudCommand(t *testing.T) {
	for _, text := range []string{"/reply", "/status @Diana", "#diana", "＃diana", "[CQ:reply,id=1]/reply 好", "<diana-quote id=\"100200\"/>#diana"} {
		if !IsWordCloudCommand(text) {
			t.Errorf("%q 是指令，应整条不进词云", text)
		}
	}
	for _, text := range []string{"火锅", "# 标题", "/ 分隔一下", "#", "/", "吃了吗 /reply"} {
		if IsWordCloudCommand(text) {
			t.Errorf("%q 不是指令，应照常统计", text)
		}
	}
}

func TestWordCloudCounterDictionary(t *testing.T) {
	if !awaitCJKSegmenter() {
		t.Skip("词典加载失败")
	}
	counter := &WordCloudCounter{counts: map[string]int{}, dict: true}
	counter.Add("今天的虎皮凤爪很好吃")
	counter.Add("虎皮凤爪又涨价了")
	top := counter.Top(0)
	if len(top) == 0 {
		t.Fatal("词典分词没切出词")
	}
	for _, word := range top {
		if word.Text == "爪很" {
			t.Fatalf("词典分词切出了跨词碎片：%v", top)
		}
	}
}

func TestRenderGroupWordCloudPNG(t *testing.T) {
	if _, _, err := LoadCJKFont(); err != nil {
		t.Skipf("这台机器上没有能画中文的字体：%v", err)
	}
	cloud := GroupWordCloud{GroupID: "55501", Messages: 320, Speakers: 12}
	// 词频按长尾分布给，接近真实群聊：头几个词很大，后面一长串小词填缝。
	texts := strings.Fields(`哈哈哈 下班 火锅 周末 摸鱼 老板 奶茶 加班 草 Switch 显卡 番剧 消息 什么 知道 没有 香港
		泡泡 应该 就是 时候 谷歌 圣诞 群友 路费 手机 报销 思考 安装 可能 不到 突然 天际 中毒 星号 螺丝 炒作
		低成本 服务 福田 口岸 柚子 邮箱 玩来 灵儿 冬眠 来得及 全体成员 其他 那个 东西 今天 明天 上班 干嘛
		北京 上海 深圳 火车 飞机 回家 朋友 版本 问题 作用 支持 原来 准备 期待 估计 不好 首先 然后 所以
		还有 有没有 差不多 太远 下来 通行证 赛博 牙签 烤肠 椰汁 药效 能来 可惜 听到 一人 两眼 睡觉 不神
		活动 有些 更多 旁边 难怪 发烧 吃饭 区里 观察 视频 短片 适配 后续 赶上 先生 日料 回复 公主 兄弟`)
	for index, text := range texts {
		cloud.Words = append(cloud.Words, GroupWordCloudWord{Text: text, Count: 2 + 400/(index+2)})
	}
	encoded, err := RenderGroupWordCloudPNG(cloud)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	if bounds := img.Bounds(); bounds.Dx() != wordCloudImageWidth || bounds.Dy() != wordCloudImageHeight {
		t.Fatalf("尺寸 = %v", bounds)
	}
	if path := os.Getenv("DIANA_WORDCLOUD_PNG"); path != "" {
		_ = os.WriteFile(path, encoded, 0o644)
	}
}

func TestGroupWordCloudToolWithoutStoreOrGroup(t *testing.T) {
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	for _, event := range []MessageEvent{
		{Kind: EventKindPrivate, UserID: "10001"},
		{Kind: EventKindGroup, GroupID: "55501", UserID: "10001"},
	} {
		output, err := newDianaGroupWordCloudTool(runtime, event, SettingValues{}).Run(context.Background(), map[string]any{})
		if err != nil || !strings.Contains(output, `"ok":false`) {
			t.Fatalf("output = %s, err = %v", output, err)
		}
	}
}

type fakeWordCloudStore struct {
	cloud GroupWordCloud
}

func (s *fakeWordCloudStore) AppendMessageEvent(context.Context, string, MessageEvent) error {
	return nil
}
func (s *fakeWordCloudStore) ListRecentMessageEvents(context.Context, string, int) ([]MessageEvent, error) {
	return nil, nil
}
func (s *fakeWordCloudStore) GroupWordCloudFor(context.Context, string, string, time.Time, string) (GroupWordCloud, error) {
	return s.cloud, nil
}

// 词频不再只给前 5 个：limit 不设上限，按整条分页；续读（offset>0）只给词频，不重发图。
func TestGroupWordCloudToolPagesWordsWithoutResending(t *testing.T) {
	store := &fakeWordCloudStore{cloud: GroupWordCloud{GroupID: "55501", Messages: 300}}
	for index := 0; index < 40; index++ {
		store.cloud.Words = append(store.cloud.Words, GroupWordCloudWord{Text: "词" + itoa(index), Count: 100 - index})
	}
	channel := &recordingChannel{}
	runtime := NewRuntime(BotConfig{BotAccount: "42"}, channel, NewPluginManager(), nil, nil, nil, nil)
	runtime.SetMessageHistoryStore(store)
	tool := newDianaGroupWordCloudTool(runtime, MessageEvent{Kind: EventKindGroup, GroupID: "55501", UserID: "10001"}, SettingValues{})
	output, err := tool.Run(context.Background(), map[string]any{"offset": 5, "limit": 1000})
	if err != nil {
		t.Fatal(err)
	}
	var result dianaGroupWordCloudResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("decode %s: %v", output, err)
	}
	if !result.OK || result.Page == nil || result.Page.Total != 40 || result.Page.HasMore || len(result.TopWords) != 35 || result.TopWords[0].Text != "词5" || result.TopWords[0].Count != 95 {
		t.Fatalf("续读结果 = %s", output)
	}
	if len(channel.sent) != 0 {
		t.Fatalf("续读不该再发图：sent=%d", len(channel.sent))
	}
	partial, err := tool.Run(context.Background(), map[string]any{"offset": 1, "limit": 10})
	if err != nil {
		t.Fatal(err)
	}
	result = dianaGroupWordCloudResult{}
	if err := json.Unmarshal([]byte(partial), &result); err != nil {
		t.Fatal(err)
	}
	if result.Page == nil || !result.Page.HasMore || result.Page.NextOffset != 11 || result.Page.RemainingCount != 29 || len(result.TopWords) != 10 {
		t.Fatalf("分页 = %s", partial)
	}
}

func TestWordCloudRangeParsing(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cases := map[string]string{"": "7d", "7d": "7d", "24h": "24h", "1d": "24h", "30d": "30d", "ALL": "all"}
	for input, want := range cases {
		if got := normalizeWordCloudRange(input); got != want {
			t.Fatalf("normalizeWordCloudRange(%q) = %q, want %q", input, got, want)
		}
	}
	if _, ok := wordCloudRangeSince("nonsense", now); ok {
		t.Fatal("非法区间应当被拒绝")
	}
	// all 表示不设起点，扫全部历史。
	since, ok := wordCloudRangeSince("all", now)
	if !ok || !since.IsZero() {
		t.Fatalf("all = %v / %v", since, ok)
	}
	if since, ok := wordCloudRangeSince("24h", now); !ok || now.Sub(since) != 24*time.Hour {
		t.Fatalf("24h = %v / %v", since, ok)
	}
}
