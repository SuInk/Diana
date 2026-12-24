// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package secretmask

import (
	"encoding/base64"
	"strings"
	"testing"
)

// 以下证件号和卡号都是按校验规则合成的，不对应真人。

func TestValidIDCardChecksAndDate(t *testing.T) {
	cases := map[string]bool{
		"110105199003071239": true,
		"44030420011129456X": false, // 校验位不对
		"440304200111294567": true,
		"110105199002301234": false, // 2 月 30 日
		"11010519900307123":  false, // 少一位
	}
	for value, want := range cases {
		if got := ValidIDCard(value); got != want {
			t.Errorf("ValidIDCard(%q) = %v, want %v", value, got, want)
		}
	}
}

func TestValidLuhnAcceptsGroupedDigits(t *testing.T) {
	if !ValidLuhn("6222021000000005") || !ValidLuhn("6222 0210 0000 0005") {
		t.Fatal("valid card number rejected")
	}
	if ValidLuhn("6222021000000006") {
		t.Fatal("bad check digit accepted")
	}
	if ValidLuhn("622202100000") {
		t.Fatal("too short accepted")
	}
}

func TestUnresolvedPlaceholderErrorFindsNestedLeftovers(t *testing.T) {
	full := PlaceholderPrefix + "api_key_0123456789ab"
	if !PlaceholderPattern.MatchString(full) {
		t.Fatalf("pattern should match %q", full)
	}
	if PlaceholderPattern.MatchString(full + "c") {
		t.Fatal("a placeholder with extra characters is another value")
	}
	for _, input := range []map[string]any{
		{"args": []any{"-H", "Authorization: Bearer " + full}},
		{"args": []string{"-c", "k='" + full[:len(full)-1] + "'"}}, // 抄短了一位
		{"input": map[string]any{"text": strings.ToUpper(full)}},
	} {
		err := UnresolvedPlaceholderError(input)
		if err == nil || !strings.Contains(err.Error(), "还原不出原值") {
			t.Fatalf("leftover placeholder not caught in %v: %v", input, err)
		}
	}
	if err := UnresolvedPlaceholderError(map[string]any{"text": "pv_count_total 是个普通变量"}); err != nil {
		t.Fatalf("ordinary identifier rejected: %v", err)
	}
}

func TestPlaceholderKindNamesCredentialType(t *testing.T) {
	segment := func(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }
	jwt := segment(`{"alg":"HS256","typ":"JWT"}`) + "." + segment(`{"sub":"demo"}`) + "." + strings.Repeat("s", 43)
	jwe := segment(`{"alg":"RSA-OAEP","enc":"A256GCM"}`) + "." + strings.Repeat("k", 20) + "." + strings.Repeat("i", 16)
	tail := strings.Repeat("a1B2", 10)
	cases := []struct{ name, kind, value, want string }{
		{"JWT", "api_key", jwt, "jwt"},
		{"截短的 JWT 只命中 Bearer 规则", "secret", jwt[:len(jwt)-50], "jwt"},
		{"JWE 不是 JWT", "api_key", jwe, "api_key"},
		{"像 JWT 但头解不开", "api_key", fakeJWT, "api_key"},
		{"没有点", "secret", segment(`{"alg":"HS256"}`), "secret"},
		{"OpenAI", "api_key", "sk-" + "proj-" + tail, "openai_api_key"},
		{"Anthropic", "api_key", "sk-" + "ant-" + tail, "anthropic_api_key"},
		{"OpenRouter", "api_key", "sk-" + "or-v1-" + tail, "openrouter_api_key"},
		{"分不清哪家的 sk-", "api_key", fakeOpenAIKey, "api_key"},
		{"Google", "api_key", "AIza" + tail, "google_api_key"},
		{"GitHub", "api_key", fakeGitHubToken, "github_token"},
		{"GitHub 细粒度", "api_key", "github" + "_pat_" + tail, "github_token"},
		{"AWS", "api_key", fakeAWSKey, "aws_access_key"},
		{"Slack", "api_key", "xox" + "b-" + tail, "slack_token"},
		{"npm", "api_key", "npm" + "_" + tail, "npm_token"},
		{"OpenSSH 私钥", "private_key", "-----BEGIN OPENSSH " + "PRIVATE KEY-----\nx", "openssh_private_key"},
		{"通用私钥", "private_key", "-----BEGIN " + "PRIVATE KEY-----\nx", "private_key"},
		{"密码", "secret", "Hunter2pass", "secret"},
		{"个人信息不看长相", "email", "npm_a@mail.test.cn", "email"},
	}
	for _, item := range cases {
		got := PlaceholderKind(item.kind, item.value)
		if got != item.want {
			t.Errorf("%s：得到 %q，期望 %q", item.name, got, item.want)
		}
		// 每个类别都要能被还原和残片检查认出来，否则工具会拿着占位符去执行。
		full := PlaceholderPrefix + got + "_0123456789ab"
		if PlaceholderPattern.FindString(full) != full {
			t.Errorf("%s：%q 不能整段匹配", item.name, full)
		}
		if UnresolvedPlaceholderError(map[string]any{"text": full[:len(full)-1]}) == nil {
			t.Errorf("%s：抄短的占位符没拦下", item.name)
		}
	}
}
