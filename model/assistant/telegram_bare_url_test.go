// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"reflect"
	"testing"
)

func TestTelegramOutgoingBoundsCJKAdjacentURLs(t *testing.T) {
	tests := []struct {
		name, source string
		urls         []string
	}{
		{
			"bare domain inside Chinese",
			"打开直接看「Google Service Framework ID」那行——有值就直接拿去google.com/android/uncertified注册白名单；是空的就真是checkin没跑完",
			[]string{"google.com/android/uncertified"},
		},
		{"scheme URL followed by Chinese", "详情见https://example.com/a?b=1，然后重启", []string{"https://example.com/a?b=1"}},
		{"trailing punctuation and emoji", "去github.com/tdlib/td.😀", []string{"github.com/tdlib/td"}},
		{"unbalanced paren", "（见example.org/x)里面", []string{"example.org/x"}},
		{"inside bold", "**看google.com说明**", []string{"google.com"}},
		{"spaced URL left to Telegram", "see google.com/x for details", nil},
		{"file names are not URLs", "改main.go里和config.yaml中的设置", nil},
		{"email is not a URL", "发到foo@example.com邮箱", nil},
		{"inline code untouched", "用`google.com`里的", nil},
		{"markdown link untouched", "点[这里](https://example.com)看", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, entities := renderTelegramOutgoingText(tt.source, nil, nil)
			var got []string
			for _, entity := range entities {
				if entity.Type == "url" {
					got = append(got, entityAt(t, text, entity))
					if entity.URL != "" {
						t.Fatalf("url 实体不该带地址：%+v", entity)
					}
				}
			}
			if !reflect.DeepEqual(got, tt.urls) {
				t.Fatalf("url 实体 = %q，期望 %q（正文 %q）", got, tt.urls, text)
			}
		})
	}
}

func TestTelegramOutgoingBareURLKeepsText(t *testing.T) {
	source := "拿去google.com/android/uncertified注册"
	text, _ := renderTelegramOutgoingText(source, nil, nil)
	if text != source {
		t.Fatalf("正文被改动：%q", text)
	}
}
