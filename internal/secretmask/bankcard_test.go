// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package secretmask

import (
	"strings"
	"testing"
)

// 以下卡号均按 BIN 与 Luhn 规则算法合成，不对应任何真实卡片。

func synthLuhnCard(prefix string, totalLen int) string {
	digits := make([]byte, totalLen)
	for i := 0; i < totalLen-1; i++ {
		if i < len(prefix) {
			digits[i] = prefix[i]
		} else {
			digits[i] = '0'
		}
	}
	for check := byte('0'); check <= '9'; check++ {
		digits[totalLen-1] = check
		if luhnChecksumValid(digits) {
			return string(digits)
		}
	}
	panic("unreachable: luhn check digit not found")
}

func groupCard(digits string, lens ...int) string {
	return groupCardWithSep(digits, " ", lens...)
}

func groupCardWithSep(digits, sep string, lens ...int) string {
	parts := make([]string, 0, len(lens))
	pos := 0
	for _, n := range lens {
		parts = append(parts, digits[pos:pos+n])
		pos += n
	}
	return strings.Join(parts, sep)
}

func extractBankCardTexts(text string) []string {
	spans := FindBankCardSpans(text)
	out := make([]string, 0, len(spans))
	for _, span := range spans {
		out = append(out, text[span[0]:span[1]])
	}
	return out
}

func TestValidBankCardNetworksAndLengths(t *testing.T) {
	valid := []string{
		// Visa (16, 19)
		synthLuhnCard("411111", 16),
		groupCard(synthLuhnCard("411111", 16), 4, 4, 4, 4),
		synthLuhnCard("411111", 19),
		groupCard(synthLuhnCard("411111", 19), 4, 4, 4, 4, 3),
		// Mastercard (51-55 & 2221-2720, 16)
		synthLuhnCard("510000", 16),
		synthLuhnCard("550000", 16),
		synthLuhnCard("222100", 16),
		groupCard(synthLuhnCard("272099", 16), 4, 4, 4, 4),
		// American Express (34 / 37, 15: continuous, 4-6-5, 4-4-4-3)
		synthLuhnCard("340000", 15),
		groupCard(synthLuhnCard("378282", 15), 4, 6, 5),
		groupCardWithSep(synthLuhnCard("378282", 15), "-", 4, 4, 4, 3),
		// China UnionPay (62, 8100-8171, 16-19)
		synthLuhnCard("622202", 16),
		groupCard(synthLuhnCard("622202", 19), 4, 4, 4, 4, 3),
		groupCardWithSep(synthLuhnCard("622202", 19), "-", 4, 4, 4, 4, 3),
		synthLuhnCard("810000", 16),
		groupCard(synthLuhnCard("817199", 19), 4, 4, 4, 4, 3),
		// Discover (6011, 644-649, 65)
		synthLuhnCard("601100", 16),
		synthLuhnCard("644000", 17),
		synthLuhnCard("650000", 19),
		// JCB (3528-3589)
		synthLuhnCard("352800", 16),
		synthLuhnCard("358900", 19),
		// Diners Club (300-305, 3095, 36, 38-39, 14 & 16)
		synthLuhnCard("300000", 14),
		groupCard(synthLuhnCard("360000", 14), 4, 6, 4),
		groupCardWithSep(synthLuhnCard("309500", 14), "-", 4, 6, 4),
		synthLuhnCard("380000", 16),
		// Mir (2200-2204)
		synthLuhnCard("220000", 16),
		synthLuhnCard("220400", 19),
		// Maestro (50, 56-58, 63, 67, 16-19)
		synthLuhnCard("501800", 16),
		synthLuhnCard("561000", 18),
		synthLuhnCard("630400", 19),
		synthLuhnCard("675900", 16),
	}
	for _, card := range valid {
		if !ValidBankCard(card) {
			t.Errorf("ValidBankCard(%q) = false, want true", card)
		}
	}

	invalid := []string{
		// Bad Luhn
		"6222021000000006",
		// Unsupported BINs even if Luhn passes
		synthLuhnCard("310000", 16),
		synthLuhnCard("352700", 16),
		synthLuhnCard("590000", 16),
		synthLuhnCard("610000", 16),
		synthLuhnCard("680000", 16),
		synthLuhnCard("817200", 16),
		synthLuhnCard("222000", 16),
		synthLuhnCard("272100", 16),
		synthLuhnCard("219900", 16),
		synthLuhnCard("955880", 19), // 老 9 字头不纳入
		// Invalid lengths for specific networks
		synthLuhnCard("411111", 13), // Visa 13 位老卡不纳入
		synthLuhnCard("411111", 17), // Visa 不支持 17 位
		synthLuhnCard("510000", 19), // Mastercard 仅 16 位
		synthLuhnCard("222100", 15), // Mastercard 仅 16 位
		synthLuhnCard("340000", 16), // Amex 仅 15 位
		synthLuhnCard("501800", 15), // Maestro 仅 16-19 位
		synthLuhnCard("360000", 15), // Diners 仅 14 或 16 位
		// Mixed or malformed separators
		"6222 0210-0000 0005",
		" 6222 0210 0000 0005",
		"6222  0210 0000 0005",
	}
	for _, card := range invalid {
		if ValidBankCard(card) {
			t.Errorf("ValidBankCard(%q) = true, want false", card)
		}
	}
}

func TestFindBankCardSpansEdgeCases(t *testing.T) {
	union19 := groupCard(synthLuhnCard("622202", 19), 4, 4, 4, 4, 3)
	amex := groupCard(synthLuhnCard("378282", 15), 4, 6, 5)
	mc2 := groupCard(synthLuhnCard("222100", 16), 4, 4, 4, 4)
	card16 := synthLuhnCard("622202", 16)
	grouped16Space := groupCard(card16, 4, 4, 4, 4)
	grouped16Dash := groupCardWithSep(card16, "-", 4, 4, 4, 4)

	cases := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "19-digit UnionPay grouped 4-4-4-4-3",
			text: "卡号 " + union19 + " 请核对",
			want: []string{union19},
		},
		{
			name: "16-digit card followed by amount does not swallow amount",
			text: "转入 " + grouped16Space + " 12 元",
			want: []string{grouped16Space},
		},
		{
			name: "16-digit dashed card followed by amount",
			text: "转入 " + grouped16Dash + " 12 元",
			want: []string{grouped16Dash},
		},
		{
			name: "year prefix before 16-digit card still finds card",
			text: "2026 " + grouped16Space,
			want: []string{grouped16Space},
		},
		{
			name: "20-digit dashed code is not truncated to 16 digits",
			text: "编码 " + grouped16Dash + "-1234",
			want: nil,
		},
		{
			name: "20-digit space-separated code starting with card BIN is not truncated",
			text: "编码 " + grouped16Space + " 1234",
			want: nil,
		},
		{
			name: "adjacent cards separated by comma and Chinese",
			text: "主卡:" + mc2 + ",副卡:" + amex,
			want: []string{mc2, amex},
		},
		{
			name: "embedded in alphanumeric identifier rejected",
			text: "ord" + card16 + " 和 " + card16 + "a",
			want: nil,
		},
		{
			name: "valid 16-digit card with trailing non-card token on 5th group falls back to 16",
			text: grouped16Space + " 123px",
			want: []string{grouped16Space},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := extractBankCardTexts(tc.text)
			if len(got) != len(tc.want) {
				t.Fatalf("FindBankCardSpans(%q) = %#v, want %#v", tc.text, got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Errorf("span[%d] = %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}
