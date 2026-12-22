package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

type stubImageNameTool struct{}

func (*stubImageNameTool) Name() string        { return "image" }
func (*stubImageNameTool) Description() string { return "画图" }
func (*stubImageNameTool) Run(context.Context, map[string]any) (string, error) {
	return "", nil
}

func TestStripLeakedChatTags(t *testing.T) {
	agent.NewToolRegistry(&stubImageNameTool{})
	acceptable := func(id string) bool { return id == "100200301" }
	cases := map[string]string{
		// 标准标记照旧放行，后面的发送步骤要用。
		mentionMarkerFor("100200301") + " 好":    mentionMarkerFor("100200301") + " 好",
		replyMarkerFor("m_1") + "好":             replyMarkerFor("m_1") + "好",
		"上半句" + notificationSplitMarker + "下半句": "上半句" + notificationSplitMarker + "下半句",
		// 认不出的 @ 留下文字；只剩账号的整块去掉。
		"<at>小红～</at> 已被禁言 600 秒":    "小红～ 已被禁言 600 秒",
		"<at name='小红'>u_xx</at> 你好": "你好",
		"<at>100200999</at> 在吗":      "在吗",
		"喊 <at id='小红'/> 来":          "喊 来",
		"<at>半截 没闭合":                 "半截 没闭合",
		// 包着正文的标签只拆标签。
		"<message>第一句</message><message>第二句</message>": "第一句第二句",
		"<quote>原话</quote> 我同意":                        "原话 我同意",
		// 思考、状态、上下文块连内容删。
		"<think>先想想</think>好的":                               "好的",
		"好的\n<status>\n心情：开心\n</status>":                     "好的",
		"<notebook_hits>- Ciallo：打招呼</notebook_hits>Ciallo～": "Ciallo～",
		"<owner>当前发言者就是你的主人。</owner>收到":                      "收到",
		"<silent/>": "",
		"<tool_call>{\"name\":\"mute\"}</tool_call>禁好了": "禁好了",
		// 写成标签的工具调用连内容删，send 只拆包装。
		`<image>operation=edit prompt="改一下" aspect=square</image>`: "",
		"好嘞<image>operation=edit</image>":                          "好嘞",
		"<send>收到</send>":                                          "收到",
		// 代码块和普通 HTML 不动。
		"写法是 `<at>ID</at>` 和 ```\n<think>x</think>\n```": "写法是 `<at>ID</at>` 和 ```\n<think>x</think>\n```",
		"换行用 <br>，加粗用 <b>粗</b>，容器 <div>":                 "换行用 <br>，加粗用 <b>粗</b>，容器 <div>",
		"List<String> 和 a < b > c":                       "List<String> 和 a < b > c",
		"没有标签的话":                                         "没有标签的话",
		// 不认识的尖括号多半是正常内容，一个字都不能少。
		"来源 <https://example.com/a/b>": "来源 <https://example.com/a/b>",
		"#include <stdio.h>":           "#include <stdio.h>",
		"看 /proc/<pid>/smaps 和 <用户名>":  "看 /proc/<pid>/smaps 和 <用户名>",
		"<reply_to>m_1</reply_to>好":    "好",
	}
	for input, want := range cases {
		if got := stripLeakedChatTags(input, acceptable); got != want {
			t.Errorf("stripLeakedChatTags(%q) = %q, want %q", input, got, want)
		}
	}
}

// 出站最后一步兜底：不管前面怎么漏，标签不外发。
func TestNormalizeOutgoingMentionsNeverLeaksChatTags(t *testing.T) {
	r := &Runtime{}
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "100200900", UserID: "100200302"}
	for _, raw := range []string{
		"<at>不认识～</at> 已被禁言",
		"<at name='不认识'>u_moq7t</at> 已被禁言",
		"<speaker_identity>主人</speaker_identity>已被禁言",
		"<quoted_message>前文</quoted_message>已被禁言",
	} {
		got := r.normalizeOutgoingMentions(event, OutgoingMessage{Text: raw}).Text
		for _, bad := range []string{"<at", "</at>", "speaker_identity", "quoted_message"} {
			if strings.Contains(got, bad) {
				t.Fatalf("normalizeOutgoingMentions(%q) = %q, leaked %q", raw, got, bad)
			}
		}
	}
}

// send 的附加字段写成标签、又被拆成多条气泡时，开闭标签各在一条里也要拆掉，正文保留。
func TestStripLeakedChatTagsUnwrapsFinalizeFieldTags(t *testing.T) {
	if _, err := agent.NewRunner(stubLLMForFieldTags{}, agent.Config{FinalizeFields: []agent.FinalizeField{{Name: "rich"}}}, agent.NewToolRegistry()); err != nil {
		t.Fatal(err)
	}
	accept := func(string) bool { return false }
	for in, want := range map[string]string{
		"<rich>\n拆开说就三步：": "拆开说就三步：",
		"一号一套环境\n</rich>": "一号一套环境",
		"`<rich>` 是字段名":   "`<rich>` 是字段名",
	} {
		if got := stripLeakedChatTags(in, accept); got != want {
			t.Fatalf("stripLeakedChatTags(%q) = %q, want %q", in, got, want)
		}
	}
}

type stubLLMForFieldTags struct{}

func (stubLLMForFieldTags) Generate(context.Context, llm.GenerateRequest) (*llm.GenerateResponse, error) {
	return &llm.GenerateResponse{}, nil
}
