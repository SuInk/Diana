// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"regexp"
	"strings"
	"unicode"
)

// 同一个群里有两个账号昵称只差大小写或全半角（比如「Alice」和「aLiCe」），
// 模型会把一个人说过的话安到另一个人头上：会话便签只写了昵称，回复那一轮窗口很短、
// 原话不在里面，当前发言者的昵称和便签对上，就把别人的自述当成了当前发言者的。
//
// 历史行本来就带账号，规则也让模型按账号认人，可便签、摘要和记忆里只写昵称的那些
// 内容没法按账号核对。所以当前发言者跟名录里别的账号撞名时，在尾部明说这是几个人。
// 只看当前发言者：这才是会把别人的事安到「你」头上的那种错，也不会每轮列一长串。
const promptSpeakerLookalike = "【同名提醒】当前发言者 {speaker} 和这些账号的昵称几乎一样，但不是同一个人：{others}。历史、便签、摘要和记忆里只写了昵称的内容，先按账号核对是谁说的；对不上就别安到当前发言者头上。"

var promptSpeakerLookalikeSpec = tailSpec("speaker_lookalike", "发言者撞名提醒", "当前发言者和本会话发言人名录里别的账号昵称只差大小写、全半角或空格时放在尾部，写明是不同的人，避免把别人的话安到当前发言者头上。",
	promptSpeakerLookalike,
	PromptVar{Name: "speaker", Description: "当前发言者，如「Alice（12345）」"},
	PromptVar{Name: "others", Description: "撞名的其他账号，如「aLiCe（67890）」"})

// maximumLookalikeSpeakers 封顶一次列出的撞名账号数。
const maximumLookalikeSpeakers = 3

// speakerLookalikePrompt 返回尾部的撞名提醒，没有撞名时为空。写进去的账号由隐私代理
// 按【同名提醒】这一行识别并换成别名，见 discoverPromptNoteIDs。
func (r *Runtime) speakerLookalikePrompt(ctx context.Context, cfg BotConfig, event MessageEvent) string {
	if event.Kind != EventKindGroup {
		return ""
	}
	userID := strings.TrimSpace(event.UserID)
	if userID == "" {
		return ""
	}
	speakers := r.sessionSpeakers(ctx, event, speakerDirectoryRecallLimit)
	if len(speakers) == 0 {
		return ""
	}
	own := map[string]bool{}
	if key := lookalikeNameKey(event.SenderName); key != "" {
		own[key] = true
	}
	for _, speaker := range speakers {
		if speaker.UserID != userID {
			continue
		}
		for _, name := range speaker.Names {
			if key := lookalikeNameKey(name); key != "" {
				own[key] = true
			}
		}
	}
	if len(own) == 0 {
		return ""
	}
	var others []string
	for _, speaker := range speakers {
		if speaker.UserID == userID || strings.TrimSpace(speaker.UserID) == "" {
			continue
		}
		for _, name := range speaker.Names {
			if !own[lookalikeNameKey(name)] {
				continue
			}
			others = append(others, formatPromptIdentity(name, speaker.UserID))
			break
		}
		if len(others) == maximumLookalikeSpeakers {
			break
		}
	}
	if len(others) == 0 {
		return ""
	}
	return cfg.promptf(promptSpeakerLookalikeSpec, map[string]string{
		"speaker": promptSenderIdentity(event),
		"others":  strings.Join(others, "、"),
	})
}

// lookalikeNameKey 把昵称折成比较用的键：忽略大小写、全角 ASCII 和空白、零宽这类
// 看不出来的字符。只有一个字的昵称不比，太容易误撞。
func lookalikeNameKey(name string) string {
	var builder strings.Builder
	count := 0
	for _, char := range strings.TrimSpace(name) {
		if char >= 0xFF01 && char <= 0xFF5E {
			char -= 0xFEE0
		}
		if unicode.IsSpace(char) || unicode.Is(unicode.Cf, char) {
			continue
		}
		builder.WriteRune(unicode.ToLower(char))
		count++
	}
	if count < 2 {
		return ""
	}
	return builder.String()
}

// promptNoteIdentityPattern 认出「称呼（账号）」的括号部分，见 discoverPromptNoteIDs。
var promptNoteIdentityPattern = regexp.MustCompile(`[^\s（(]（([0-9A-Za-z_+\-]{5,64})）`)

// promptNoteIDMarkers 是按「称呼（账号）」写人的那几段的开头：会话便签（后台模型按这个
// 格式写）和尾部的撞名提醒（代码按这个格式写）。
var promptNoteIDMarkers = []string{strings.TrimSpace(sessionThreadPromptPrefix), "【同名提醒】"}

// discoverPromptNoteIDs 在隐私代理保护正文时，把上面那几段里写出的账号登记进去。
//
// 代理只替换它认得的号码：本轮事件和历史窗口里结构化出现的，加上进程内存里见过的。
// 便签和撞名提醒里提到的人常常不在这一轮窗口里；续接时上几轮的便签和尾部原样留在
// 前缀里，进程一重启内存名单又是空的——那一轮账号会以真号发出去，上一轮同一处还是
// 别名，前缀缓存从那里断开，真号也漏给了上游。别名由落库的盐和账号算出来、在哪都
// 一样，缺的只是「认出来」，所以在保护时按文字本身识别：不管这段是哪一轮拼的、
// 重启前还是重启后重组，同一段文字得到同一个别名。
//
// 只看标记开头的那一段（便签取到正文结尾，撞名提醒取那一行），只收确定是平台账号的
// 形态（5～14 位号码、长不透明 ID、手机号），「（主人）」这类括号里的普通词不当账号。
func (s *identityPrivacyScope) discoverPromptNoteIDs(text string) {
	if !strings.Contains(text, "（") {
		return
	}
	for _, marker := range promptNoteIDMarkers {
		rest := text
		for {
			index := strings.Index(rest, marker)
			if index < 0 {
				break
			}
			rest = rest[index:]
			section := rest
			if marker != promptNoteIDMarkers[0] {
				if end := strings.IndexByte(section, '\n'); end >= 0 {
					section = section[:end]
				}
			}
			for _, match := range promptNoteIdentityPattern.FindAllStringSubmatch(section, -1) {
				id := match[1]
				if remember, _ := isRememberableIdentityID(id); remember || isLikelyChatIdentifier(id) {
					s.register(id, "user")
				}
			}
			rest = rest[len(marker):]
		}
	}
}
