package assistant

import (
	"strings"
	"testing"
)

// 12-07 生产：群友转发了自己用另一个昵称发的聊天记录，展开后每行只有昵称，
// 模型把同一个人当成两个人。转发里的每行要和群聊历史行一样写成「昵称（账号）」，
// 账号再由 ID 代理换成别名，不以真号发给上游。
func TestForwardLinesCarrySenderAccountAndGetMasked(t *testing.T) {
	data := map[string]any{"messages": []any{
		map[string]any{
			"user_id": 20031,
			"sender":  map[string]any{"nickname": "Alice", "user_id": 20031},
			"message": []any{map[string]any{"type": "text", "data": map[string]any{"text": "我白忙了两年"}}},
		},
		map[string]any{
			"sender":  map[string]any{"nickname": "Bob", "user_id": "10007"},
			"message": "只有 sender 里带账号",
		},
	}}
	text := forwardMessageTextFromOneBotData(data)
	for _, want := range []string{"Alice（20031）: 我白忙了两年", "Bob（10007）: 只有 sender 里带账号"} {
		if !strings.Contains(text, want) {
			t.Fatalf("forward line missing %q: %q", want, text)
		}
	}

	scope := newIdentityPrivacyScope()
	protected := scope.protectText("【合并转发 abc】\n" + text + "\n正文里的订单（12345678）照常保留")
	if strings.Contains(protected, "20031") || strings.Contains(protected, "10007") {
		t.Fatalf("forward sender accounts not masked: %q", protected)
	}
	if !strings.Contains(protected, "Alice（"+identityAlias("user")) {
		t.Fatalf("forward sender should carry a user alias: %q", protected)
	}
	if !strings.Contains(protected, "（12345678）") {
		t.Fatalf("numbers outside forward line heads should stay: %q", protected)
	}
}
