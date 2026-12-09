// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Telegram 收到消息后会自己在正文里找网址，但它把汉字和全角标点都当成合法的
// 域名、路径字符（tdlib MessageEntity.cpp 的 is_url_unicode_symbol 只排除空白）。
// 中文里网址两边通常不留空格，「拿去google.com/android/uncertified注册白名单」
// 就会被整段识别成一个链接，往前吞到上一个空格，往后吞到下一个空格。
//
// 显式传入的 text_link 优先于平台自动识别的：重叠的自动链接会被整条丢弃。所以
// 这里用 ASCII 规则把网址本身框出来，挂一条地址就是这段原文的 text_link，正文
// 一个字不改，也不替它补协议头（裸域名由 Telegram 自己补 http://，和它自动识别时
// 一样）。不能用 url 类型：Bot API 会忽略传入的 url 实体，照样按自己的规则识别。
// 只处理紧贴非 ASCII 文字的网址；两边是空白或英文标点的，平台自己识别就是对的。

var telegramBareURLPattern = regexp.MustCompile(`(?i)(https?://)?(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+([a-z]{2,24})(?::[0-9]{1,5})?(?:[/?#][!-~]*)?`)

// 不带协议头时只认常见的网站顶级域，免得「main.go里」「config.yaml中」这类
// 文件名被当成网址。
var telegramBareURLTLDs = map[string]bool{
	"com": true, "net": true, "org": true, "edu": true, "gov": true, "io": true,
	"dev": true, "app": true, "ai": true, "me": true, "co": true, "cn": true,
	"hk": true, "tw": true, "jp": true, "kr": true, "uk": true, "us": true,
	"de": true, "fr": true, "ru": true, "info": true, "xyz": true, "top": true,
	"tv": true, "gg": true, "im": true, "ly": true, "site": true, "tech": true,
	"cloud": true, "page": true, "link": true, "wiki": true,
}

// appendTelegramBareURLEntities 给紧贴中文等非 ASCII 文字的网址补 text_link 实体。
// 与已有 entity 部分交叉，或落在代码、链接、提及里的网址不处理。
func appendTelegramBareURLEntities(text string, entities []telegramEntitySpec) []telegramEntitySpec {
	for _, bounds := range telegramBareURLPattern.FindAllStringSubmatchIndex(text, -1) {
		start, end := bounds[0], telegramTrimURLEnd(text, bounds[0], bounds[1])
		hasScheme := bounds[2] >= 0
		if !hasScheme && !telegramBareURLTLDs[strings.ToLower(text[bounds[4]:bounds[5]])] {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(text[:start])
		if start > 0 && before < utf8.RuneSelf && (isASCIIWordByte(byte(before)) || strings.ContainsRune(".-@/:", before)) {
			continue
		}
		after, _ := utf8.DecodeRuneInString(text[end:])
		if !telegramURLNeighbor(before, start > 0) && !telegramURLNeighbor(after, end < len(text)) {
			continue
		}
		offset := utf16Length(text[:start])
		length := utf16Length(text[start:end])
		if telegramURLBlocked(entities, offset, length) {
			continue
		}
		entities = append(entities, telegramEntitySpec{Type: "text_link", Offset: offset, Length: length, URL: text[start:end]})
	}
	return entities
}

// telegramTrimURLEnd 按 Telegram 的习惯去掉网址末尾的句读，以及没有配对的右括号。
func telegramTrimURLEnd(text string, start, end int) int {
	for end > start {
		last := text[end-1]
		if strings.IndexByte(".:;,('?!`\"", last) >= 0 {
			end--
			continue
		}
		if last == ')' && strings.Count(text[start:end], "(") < strings.Count(text[start:end], ")") {
			end--
			continue
		}
		break
	}
	return end
}

// telegramURLNeighbor 判断网址边上的字符会不会被 Telegram 当成网址的一部分吞进去。
func telegramURLNeighbor(char rune, present bool) bool {
	return present && char >= utf8.RuneSelf && char != utf8.RuneError && !unicode.IsSpace(char)
}

func telegramURLBlocked(entities []telegramEntitySpec, offset, length int) bool {
	end := offset + length
	for _, entity := range entities {
		entityEnd := entity.Offset + entity.Length
		if entityEnd <= offset || entity.Offset >= end {
			continue
		}
		switch entity.Type {
		case "code", "pre", "text_link", "text_mention", "mention":
			return true
		}
		if !(entity.Offset <= offset && entityEnd >= end) && !(offset <= entity.Offset && end >= entityEnd) {
			return true
		}
	}
	return false
}
