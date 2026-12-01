package assistant

import (
	"reflect"
	"strings"
	"testing"
)

func promptTeachesSegmentation(prompt string) bool {
	// 排版和发送协议由 replyBlankLineRule 统一说明，分条通过 send 的 messages 数组表达。
	for _, want := range []string{"messages", replyBlankLineRule} {
		if !strings.Contains(prompt, want) {
			return false
		}
	}
	return true
}

func TestReplyPromptTeachesExplicitLayoutProtocol(t *testing.T) {
	prompt := ReplyStyleAssistant.prompt(true, personaVoice{})
	if !promptTeachesSegmentation(prompt) {
		t.Fatalf("prompt does not teach explicit layout: %q", prompt)
	}
	if strings.Contains(prompt, "意群边界换行") || strings.Contains(prompt, "换行不会分条、只是") {
		t.Fatalf("prompt still teaches literal-newline semantics: %q", prompt)
	}
}

func TestExplicitReplyLayoutMarkers(t *testing.T) {
	reply := "先说结论" + notificationSplitMarker +
		"配置如下：" + notificationLineMarker + "1. 第一项" + notificationLineMarker + "2. 第二项" +
		notificationSplitMarker + "最后补充"
	want := []string{"先说结论", "配置如下：\n1. 第一项\n2. 第二项", "最后补充"}
	for name, split := range map[string]func(string, chatSplitLimits) []string{
		"chat": splitChatReply, "forward": splitForwardReply,
	} {
		if got := split(reply, chatSplitLimits{}); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s got %#v, want %#v", name, got, want)
		}
	}
}

// 真实换行留在同一条气泡里（纯文本收拢空行），不再被启发式规则拆条。
func TestLiteralNewlinesActAsLineMarkers(t *testing.T) {
	input := "第一段\r\n第二段\n\n1. 项目"
	want := []string{"第一段\n第二段\n1. 项目"}
	if got := splitChatReply(input, chatSplitLimits{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("literal newlines = %#v, want %#v", got, want)
	}
}

func TestNotificationUsesMessageMarkerAndKeepsProgrammaticLines(t *testing.T) {
	card := "标题\n明细" + notificationSplitMarker + "跟评"
	got := splitReply(card, notificationChunkSize)
	want := []string{"标题\n明细", "跟评"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notification split = %#v", got)
	}
}

func TestLengthFallbackCutsAtChinesePunctuation(t *testing.T) {
	long := strings.Repeat("这是一句用来占位的话，长度足够触发兜底切分。", 6)
	for _, chunk := range chunkTextByLength(long, 60) {
		runes := []rune(strings.TrimSpace(chunk))
		last := runes[len(runes)-1]
		if !isSentenceEnd(last) && !isClauseBreak(last) {
			t.Fatalf("length fallback cut mid-word: %q", chunk)
		}
	}
}

// 聊天消息不带句号（见 chat_periods.go），问号、感叹号和英文句点照留。
func TestChatReplyDropsPeriodsKeepsOtherPunctuation(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"知道了。", "知道了"},
		{"真的吗？", "真的吗？"},
		{"版本是 v1.0.", "版本是 v1.0."},
	} {
		if got := splitChatReply(tc.in, chatSplitLimits{}); len(got) != 1 || got[0] != tc.want {
			t.Fatalf("%q => %#v, want %q", tc.in, got, tc.want)
		}
	}
}

func TestLiteralNewlinesKeepCodeIndentation(t *testing.T) {
	got := normalizeExplicitReplyLayout("看这个：\n```go\nif ok {\n\treturn\n}\n\n```\n就这样")
	want := strings.Join([]string{"看这个：", "```go", "if ok {", "\treturn", "}", "", "```", "就这样"}, notificationLineMarker)
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// 默认不再按普通换行猜分条，换行一律保留在当前气泡内。
func TestRawProseNewlinesStayInSingleMessage(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"前面说得对\n这里只靠提示词不稳定", []string{"前面说得对\n这里只靠提示词不稳定"}},
		{"Check logs\n\nRestart service", []string{"Check logs\nRestart service"}},
		{"已经说完。\r\n继续下一句", []string{"已经说完\n继续下一句"}},
	} {
		if got := splitChatReply(tc.in, chatSplitLimits{}); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q => %#v, want %#v", tc.in, got, tc.want)
		}
	}
}

func TestForwardCardThresholdStillUsesExplicitMessages(t *testing.T) {
	chunks := splitChatReply(strings.Join([]string{"a", "b", "c", "d", "e"}, notificationSplitMarker), chatSplitLimits{})
	if !shouldUseForwardReply("abcde", chunks, 0, 4) {
		t.Fatal("five explicit messages should use a four-node forward threshold")
	}
}

func TestGroupNaturalSplitSettingStillReachesPromptMode(t *testing.T) {
	on := ReplyStyleAssistant.prompt(true, personaVoice{})
	off := ReplyStyleAssistant.prompt(false, personaVoice{})
	if !strings.Contains(on, "当前开启自然分条") || !strings.Contains(off, "默认只发送一条消息") {
		t.Fatalf("split setting did not select prompt mode: on=%q off=%q", on, off)
	}
	for _, prompt := range []string{on, off} {
		if !strings.Contains(prompt, "messages") {
			t.Fatalf("prompt missing messages array guidance: %q", prompt)
		}
	}
}
