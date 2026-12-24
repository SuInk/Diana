// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package secretmask

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// 隐私代理把密钥和个人信息换成 pv_<类别>_<12 位十六进制> 交给模型，执行工具前再换回
// 原值（model/assistant/llm_secret_privacy.go）。格式定在这里，是因为 Agent 执行层
// 也要认它：还原得了的在执行前都已换回，入参里还剩着的就是还原不了的。

// PlaceholderPrefix 是占位符的共同前缀。
const PlaceholderPrefix = "pv_"

// PlaceholderKinds 是占位符里会出现的全部类别。
var PlaceholderKinds = append([]string{"api_key", "private_key", "secret", "id_card", "bank_card", "phone", "email"}, credentialLabels()...)

// jwtLabel 是 JWT 的占位符类别。
const jwtLabel = "jwt"

// credentialPrefixLabels 按开头认凭据的具体类型，长的前缀排在前面。只收写法专属于
// 一家的；光一个 sk- 好几家都在用，仍叫 api_key。
var credentialPrefixLabels = []struct{ prefix, label string }{
	{"sk-proj-", "openai_api_key"},
	{"sk-ant-", "anthropic_api_key"},
	{"sk-or-", "openrouter_api_key"},
	{"AIza", "google_api_key"},
	{"github_pat_", "github_token"},
	{"ghp_", "github_token"},
	{"gho_", "github_token"},
	{"ghu_", "github_token"},
	{"ghs_", "github_token"},
	{"ghr_", "github_token"},
	{"AKIA", "aws_access_key"},
	{"ASIA", "aws_access_key"},
	{"xox", "slack_token"},
	{"npm_", "npm_token"},
	{"-----BEGIN OPENSSH PRIVATE KEY", "openssh_private_key"},
	{"-----BEGIN RSA PRIVATE KEY", "rsa_private_key"},
	{"-----BEGIN EC PRIVATE KEY", "ec_private_key"},
}

func credentialLabels() []string {
	labels := []string{jwtLabel}
	seen := map[string]bool{}
	for _, item := range credentialPrefixLabels {
		if !seen[item.label] {
			seen[item.label] = true
			labels = append(labels, item.label)
		}
	}
	return labels
}

// PlaceholderKind 给出占位符里写的类别：凭据看得出具体类型的写具体类型，其余沿用 kind。
//
// 模型看不到原文，类别是它判断「这是什么」的唯一依据。以前 JWT 也写成 api_key，群友
// 问能不能解密，模型照着占位符答「那串一个点都没有，不是 JWT」。类别按值本身定，不按
// 命中了哪条规则定：被截短的 JWT 只有 Bearer 规则认得出来，也得写成 jwt。
func PlaceholderKind(kind, value string) string {
	switch kind {
	case "api_key", "private_key", "secret":
	default:
		return kind
	}
	if looksLikeJWT(value) {
		return jwtLabel
	}
	for _, item := range credentialPrefixLabels {
		if strings.HasPrefix(value, item.prefix) {
			return item.label
		}
	}
	return kind
}

// looksLikeJWT 核对第一段解出来是不是 JWT 头，后面几段截没截断都行。带 enc 的是
// JWE，内容加了密，不能叫模型当成能直接解开的 JWT。
func looksLikeJWT(value string) bool {
	head, _, ok := strings.Cut(value, ".")
	if !ok || !strings.HasPrefix(head, "eyJ") {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(head)
	if err != nil {
		return false
	}
	var header map[string]any
	if json.Unmarshal(raw, &header) != nil {
		return false
	}
	_, signed := header["alg"].(string)
	_, encrypted := header["enc"]
	return signed && !encrypted
}

var placeholderKindAlternation = strings.Join(PlaceholderKinds, "|")

// PlaceholderPattern 认出一个完整的占位符。后面紧跟字母数字的不算：多抄了几位的
// 占位符是另一个值，不能当成前 12 位那个还原。
var PlaceholderPattern = regexp.MustCompile(`\b` + PlaceholderPrefix + `(?:` + placeholderKindAlternation + `)_[0-9a-f]{12}\b`)

// leftoverPlaceholderPattern 认出长得像占位符的残片，抄短、抄长、大小写写错的都算。
var leftoverPlaceholderPattern = regexp.MustCompile(`(?i)\b` + PlaceholderPrefix + `(?:` + placeholderKindAlternation + `)_[0-9a-z]*`)

// UnresolvedPlaceholderError 在工具入参里找还剩着的占位符。
//
// 能还原的占位符在模型返回时就已换回原值，到这里还剩下的只可能是模型抄错或编出来
// 的。放它过去，命令会拿着一串错的值去请求：以前模型重抄密钥时漏了一个字符，接口
// 回 401，模型就告诉用户「密钥可能被撤销了」。这里直接拦下，让模型照原样再抄一遍。
func UnresolvedPlaceholderError(input map[string]any) error {
	var found string
	var walk func(value any)
	walk = func(value any) {
		if found != "" {
			return
		}
		switch typed := value.(type) {
		case string:
			found = leftoverPlaceholderPattern.FindString(typed)
		case map[string]any:
			for _, item := range typed {
				walk(item)
			}
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case []string:
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(input)
	if found == "" {
		return nil
	}
	return fmt.Errorf("参数里的占位符 %s 还原不出原值，没有执行：占位符必须从上下文里逐字照抄，不能改写、截断或自己拼", found)
}
