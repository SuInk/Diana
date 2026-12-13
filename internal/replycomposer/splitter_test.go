// SPDX-License-Identifier: GPL-3.0-only
package replycomposer

import (
	"strings"
	"testing"
)

func TestSplitSentencesNamePunctuation(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"我在听 MyGO!!!!!的这首新歌", "我在听 MyGO!!!!!的这首新歌"},
		{"我在听mygo！！！的《潜在表明》", "我在听mygo！！！的《潜在表明》"},
		{"你听过 MyGO!!!!! 的新歌吗？我很喜欢", "你听过 MyGO!!!!! 的新歌吗？|我很喜欢"},
		{"我在用 Yahoo! 的邮箱", "我在用 Yahoo! 的邮箱"},
		{"我喜欢 MyGO!!!!!你听过吗", "我喜欢 MyGO!!!!!|你听过吗"},
		{"你确定吗！！的确有点奇怪", "你确定吗！！|的确有点奇怪"},
	} {
		if got := strings.Join(SplitSentences(tc.text, 3, false), "|"); got != tc.want {
			t.Errorf("%q => %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestSplitSentencesEllipsis(t *testing.T) {
	const left = "今天我去图书馆还书的时候，发现门口贴了张纸……"
	const right = "原来这周都不开门啊"
	if got := strings.Join(SplitSentences(left+right, 3, false), "|"); got != left+"|"+right {
		t.Errorf("expected a pause after the ellipsis, got %q", got)
	}
	for _, dots := range []string{"…", "……", "...", "......"} {
		left, right := "活动时间"+dots, "我去看看最新公告"
		if got := strings.Join(SplitSentences(left+" "+right, 3, false), "|"); got != left+"|"+right {
			t.Errorf("unexpected split: %q", got)
		}
		short := "嗯" + dots + "我去看看"
		if got := strings.Join(SplitSentences(short, 3, false), "|"); got != "嗯"+dots+"|我去看看" {
			t.Errorf("expected a separate interjection, got %q", got)
		}
		for _, s := range []string{
			dots + right, "嗯" + dots + "好吧", left + "  好吧",
			"他说「" + left + right + "」", "先查一下活动时间" + dots,
		} {
			if got := SplitSentences(s, 3, false); len(got) != 1 || got[0] != s {
				t.Errorf("should keep %q together: %q", s, got)
			}
		}
	}
	for _, tc := range []struct{ text, want string }{
		{"活动时间……我去查查", "活动时间……|我去查查"},
		{"嗯…… 我去看看最新公告", "嗯……|我去看看最新公告"},
		{"你确定吗？我去看看", "你确定吗？我去看看"},
		{"我想再确认一下……你等我一下", "我想再确认一下……|你等我一下"},
		{"我想再确认一下？...你等我一下", "我想再确认一下？...|你等我一下"},
		{"你用的是什么？.NET 可以吗", "你用的是什么？|.NET 可以吗"},
		{"我想再确认一下……？你等我一下", "我想再确认一下……？|你等我一下"},
		{"版本号是 1.2.3 还没有更新", "版本号是 1.2.3 还没有更新"},
		{"你说的是 example.com 吗", "你说的是 example.com 吗"},
		{"请保留这个..中间的两个点", "请保留这个..中间的两个点"},
	} {
		if got := strings.Join(SplitSentences(tc.text, 3, false), "|"); got != tc.want {
			t.Errorf("%q => %q, want %q", tc.text, got, tc.want)
		}
	}
}
