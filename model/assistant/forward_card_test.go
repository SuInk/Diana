package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

const multimsgCardJSON = `{"app":"com.tencent.multimsg","prompt":"[聊天记录]","meta":{"detail":{"news":[{"text":"Alice: 内层"}],"resid":"card-inner","source":"群聊的聊天记录","summary":"查看2条转发消息"}}}`

func cardNode(name string, card map[string]any) map[string]any {
	return map[string]any{
		"type": "node",
		"data": map[string]any{"name": name, "content": []any{card}},
	}
}

// 生产上套娃的内层是「聊天记录」json 卡片而不是 forward 段，resid 只在卡片里。
func TestRuntimeExpandsNestedForwardGivenAsCards(t *testing.T) {
	var objectCard map[string]any
	if err := json.Unmarshal([]byte(multimsgCardJSON), &objectCard); err != nil {
		t.Fatal(err)
	}
	objectCard["meta"].(map[string]any)["detail"].(map[string]any)["resid"] = "card-object"
	channel := &forwardChannel{responses: map[string]map[string]any{
		"forward-outer": {"messages": []any{
			cardNode("阿洋", map[string]any{"type": "json", "data": map[string]any{"data": multimsgCardJSON}}),
			cardNode("阿洋", map[string]any{"type": "json", "data": map[string]any{"data": objectCard}}),
			cardNode("阿洋", map[string]any{"type": "xml", "data": map[string]any{"data": `<?xml version="1.0"?><msg serviceID="35" m_resid="card-xml" brief="[聊天记录]"></msg>`}}),
		}},
		"card-inner":  {"messages": []any{textNode("Alice", "字符串卡片内容")}},
		"card-object": {"messages": []any{textNode("Bob", "对象卡片内容")}},
		"card-xml":    {"messages": []any{textNode("Carol", "xml 卡片内容")}},
	}}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)

	event := runtime.enrichForwardMessages(context.Background(), MessageEvent{
		Kind: EventKindGroup, GroupID: "123", UserID: "10001", MessageID: "new",
		Segments: []MessageSegment{{Type: "forward", Data: map[string]string{"id": "forward-outer"}}},
	})

	text := PlainText(event.Segments)
	for _, want := range []string{"Alice: 字符串卡片内容", "Bob: 对象卡片内容", "Carol: xml 卡片内容", "（嵌套在 forward-outer 内）"} {
		if !strings.Contains(text, want) {
			t.Fatalf("展开结果缺少 %q：%s", want, text)
		}
	}
}

// 顶层直接收到聊天记录卡片（含被引用的）也要展开，并且重跑不重复取。
func TestRuntimeExpandsTopLevelForwardCard(t *testing.T) {
	channel := &forwardChannel{responses: map[string]map[string]any{
		"card-inner": {"messages": []any{textNode("Alice", "顶层卡片内容")}},
	}}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, nil, nil, nil)
	event := runtime.enrichForwardMessages(context.Background(), MessageEvent{
		Kind: EventKindGroup, GroupID: "123", UserID: "10001", MessageID: "new",
		Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "总结下"}}},
		Quoted: &QuotedMessage{
			MessageID: "quoted", UserID: "20002",
			Segments: []MessageSegment{{Type: "json", Data: map[string]string{"data": multimsgCardJSON}}},
		},
	})
	if event.Quoted == nil || !strings.Contains(PlainText(event.Quoted.Segments), "Alice: 顶层卡片内容") {
		t.Fatalf("被引用的聊天记录卡片没有展开")
	}
	runtime.enrichForwardMessages(context.Background(), event)
	if got := channel.requestedIDs(); len(got) != 1 {
		t.Fatalf("重跑又取了一次：%#v", got)
	}
}

func TestCardForwardIDIgnoresOrdinaryCards(t *testing.T) {
	share := `{"app":"com.tencent.structmsg","meta":{"news":{"title":"标题","jumpUrl":"https://example.com"}}}`
	if id := cardForwardID("json", share); id != "" {
		t.Fatalf("普通分享卡片被当成转发：%q", id)
	}
	if id := cardForwardID("xml", `<msg serviceID="1" brief="[分享]"></msg>`); id != "" {
		t.Fatalf("普通 xml 卡片被当成转发：%q", id)
	}
}

// 展开失败时，卡片自带的预览原文也要给模型看，不能只剩「[卡片] [聊天记录]」。
func TestForwardCardShowsPreviewText(t *testing.T) {
	got := PlainText([]MessageSegment{{Type: "json", Data: map[string]string{"data": multimsgCardJSON}}})
	for _, want := range []string{"[聊天记录·群聊的聊天记录]", "Alice: 内层", "查看2条转发消息"} {
		if !strings.Contains(got, want) {
			t.Fatalf("预览缺少 %q：%s", want, got)
		}
	}
}

// 生产原样：合并转发里套的老式 xml 聊天记录卡片，m_resid 为空，只能靠预览行。
func TestXMLForwardCardShowsPreviewText(t *testing.T) {
	raw := `<?xml version='1.0' encoding='UTF-8' standalone="yes"?> <msg serviceID="35" templateID="1" action="viewMultiMsg" brief="[聊天记录]" m_fileName="6621fb3d" m_resid="" tSum="139" flag="3"><item layout="1"> <title color="#000000" size="34">群聊的聊天记录</title><title color="#777777" size="26">深淵のチャー: [聊天记录]</title><title color="#777777" size="26">深淵のチャー: 来看野狗兄弟们</title> <hr></hr> <summary color="#808080">查看8条转发消息</summary></item> <source name="群聊的聊天记录"></source> </msg>`
	segment := MessageSegment{Type: "xml", Data: map[string]string{"data": raw}}
	got := PlainText([]MessageSegment{segment})
	want := "[聊天记录·群聊的聊天记录] 深淵のチャー: [聊天记录]；深淵のチャー: 来看野狗兄弟们（查看8条转发消息）"
	if got != want {
		t.Fatalf("got %q", got)
	}
	if id := segmentForwardID(segment); id != "" {
		t.Fatalf("空 m_resid 不该当成可展开的转发：%q", id)
	}
}
