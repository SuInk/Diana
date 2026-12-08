// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "testing"

func TestCollapseCJKLatinSpaces(t *testing.T) {
	cases := map[string]string{
		"散户玩 hft 真的不是找死吗":                          "散户玩hft真的不是找死吗",
		"而且 A 股 T+1 + 涨跌停，日内高频":                    "而且A股T+1 + 涨跌停，日内高频",
		"币圈是 7x24、T+0、API 开放":                      "币圈是7x24、T+0、API开放",
		"等 3 天再看":                                  "等3天再看",
		"I am on a roll 了":                         "I am on a roll了",
		"看这个 https://example.com 很好用":              "看这个 https://example.com 很好用",
		"去 www.example.com 下载":                     "去 www.example.com 下载",
		"@alice 你看看":                               "@alice 你看看",
		"发了 #rust 话题":                              "发了 #rust 话题",
		"用 `go test ./...` 跑 一下":                   "用 `go test ./...` 跑 一下",
		"代码：\n```\nfmt.Println(\"中 a\")\n```\n好 b": "代码：\n```\nfmt.Println(\"中 a\")\n```\n好b",
		"第一行 abc\n第二行":                             "第一行abc\n第二行",
		"中文，English 后面":                            "中文，English后面",
	}
	for input, want := range cases {
		if got := collapseCJKLatinSpaces(input); got != want {
			t.Errorf("collapseCJKLatinSpaces(%q) = %q, want %q", input, got, want)
		}
	}
}
