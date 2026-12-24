// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "testing"

func TestStripLeakedControlMarkers(t *testing.T) {
	cases := map[string]string{
		"[reply:...] 念旧说的应该是我那句回得慢":                            "念旧说的应该是我那句回得慢",
		"嗯，那就好[DIANA_REPLY_SINGLE]":                            "嗯，那就好",
		"好[[DIANA_SOMETHING_NEW]]吧":                            "好吧",
		"【quote：12345】看这条":                                     "看这条",
		"先 @ 一下 <at>12345</at> 再说":                             "先 @ 一下 <at>12345</at> 再说",
		"[CQ:face,id=1]好":                                      "[CQ:face,id=1]好",
		"[Note: 记得带伞] 明天下雨":                                    "[Note: 记得带伞] 明天下雨",
		"看 [文档](https://x.test) 第 [1] 条":                       "看 [文档](https://x.test) 第 [1] 条",
		"写法是 `[reply:123]`，别照抄":                                "写法是 `[reply:123]`，别照抄",
		"[https://x.test/p/1](https://x.test/p/1) 去重了":         "[https://x.test/p/1](https://x.test/p/1) 去重了",
		"见 [https://x.test/a] 这页":                              "见 [https://x.test/a] 这页",
		"[agent_finalize:竹荪是种菌菇]":                              "竹荪是种菌菇",
		"[agent_finalize:竹荪是种菌菇，煮汤脆脆的":                         "竹荪是种菌菇，煮汤脆脆的",
		"[合并转发:abc] 看这个":                                       "[合并转发:abc] 看这个",
		"执行失败：Post \"[REDACTED_URL]\": lookup [REDACTED_HOST]": "执行失败：Post \"[REDACTED_URL]\": lookup [REDACTED_HOST]",
		"更正[[/DIANA_REPLY_SINGLE]]":                            "更正",
		"[DAIAN_REPLY_SINGLE]你问得挺快":                            "你问得挺快",
		"已根据『一个fufu [MSG_ID:113244033]』生成":                     "已根据『一个fufu』生成",
		"[reply_target: 540036259] 我看岔了":                       "我看岔了",
		"[dianda-at:37941] 你好":                                 "你好",
		"括号照发（":                                                "括号照发（",
		"```\n<diana-auto/>\n```\n好":                           "```\n<diana-auto/>\n```\n好",
		"那只小狗是官方角色\n\n顺便收回上一条，不是配角[12-19 20:59:53 #100200722] 对应的回复已完成。": "那只小狗是官方角色\n\n顺便收回上一条，不是配角",
		"不是配角[12-19 20:59:53 #m_1234567] 对应的回复已完成。\n下一行照发":               "不是配角\n下一行照发",
		"[12-19 20:59:53 #100200722] 是官方角色":                              "是官方角色",
		"[2026-12-19 20:59:53（UTC+08:00） 星期六 #m_1234567] 是官方角色":          "是官方角色",
		"好的 [12-19 20:59:53]":          "好的",
		"日志是 `[12-19 20:59:53 #1]` 这样": "日志是 `[12-19 20:59:53 #1]` 这样",
		"比分 [12-19] 和 [1] 条":           "比分 [12-19] 和 [1] 条",
		"[12-23 10:02:20 #14] Diana（10000）[you] 回复 晴天（50001）#12: 在的": "在的",
		"Diana（10000）[you] 回复 小雨: 晴（50001）#12: 在的\n\n你说":             "在的\n\n你说",
		"[12-23 10:02:20 #14] Diana（10000）[you]: 第一句\n比例是 1:2":       "第一句\n比例是 1:2",
		"写成 `Diana（10000）[you]: 在的` 这样":                              "写成 `Diana（10000）[you]: 在的` 这样",
		"晴天（50001）#-12345: 排了五分钟还写着一分钟":                              "排了五分钟还写着一分钟",
		"晴天（50001）#12: 原话\n\n那是安慰剂（）":                                "原话\n\n那是安慰剂（）",
		"回复晴天⭐🐈‍⬛🪼（表情名称：水母 / jellyfish）（50001）#12: 根因：原话":            "根因：原话",
		"晴 天（bot）（u_1234567）#m_7654321：原话":                           "原话",
		"晴天（50001） 回复 小雨（50002）#12: 原话":                              "原话",
		"[12-24 22:29:38 #14] 晴天（50001）: 原话":                         "原话",
		"[12-24 22:29:38 #14] 晴天（50001）[bot] 回复 小雨（50002）#12: 原话":    "原话",
		"晴天（50001）: 原话":                                              "晴天（50001）: 原话",
		"第一（#1）和第二：都行":                                               "第一（#1）和第二：都行",
		"写成 `晴天（50001）#12: 原话` 这样":                                   "写成 `晴天（50001）#12: 原话` 这样",
		"见晴天（50001）#12 那条":                                           "见晴天（50001）#12 那条",
		"标了 [you] 的是我自己发的：对":                                         "标了 [you] 的是我自己发的：对",
	}
	for in, want := range cases {
		if got := stripLeakedControlMarkers(in); got != want {
			t.Errorf("stripLeakedControlMarkers(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRuntimeBlockBoundaries(t *testing.T) {
	for input, want := range map[string]string{
		"甲<TOOL_STATUS>状态\n{}\n</tool_status>乙":                                           "甲乙",
		"甲<interjections>\n<image_descriptions>图</image_descriptions>\n</interjections>乙": "甲乙",
		"甲<tool_status>未闭合":                                                               "甲",
		"甲</tool_status>乙<research_guidance/>丙":                                           "甲乙丙",
		"甲<research_guidance>来源</research_guidance>乙":                                     "甲乙",
		"用 `<tool_status>示例</tool_status>`":                                               "用 `<tool_status>示例</tool_status>`",
		"~~~xml\n<interjections>示例</interjections>\n~~~":                                  "~~~xml\n<interjections>示例</interjections>\n~~~",
		"<div>List<T></div>":                                                              "<div>List<T></div>",
	} {
		if got := stripRuntimeBlocks(input); got != want {
			t.Errorf("%q -> %q, want %q", input, got, want)
		}
	}
}
