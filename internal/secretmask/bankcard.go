// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package secretmask

import "strings"

// ValidBankCard 判断给定字符串是否为合法银行卡号（支持常见卡组织 BIN、长度、分组与 Luhn 校验）。
//
// 只接受纯数字或全串使用同一种分隔符（空格或连字符）的常见展示分组：
//   - 连续 14–19 位数字
//   - 4-6-4（14 位 Diners Club）
//   - 4-6-5 / 4-4-4-3（15 位 American Express）
//   - 4-4-4-4（16 位）
//   - 4-4-4-4-1..3（17–19 位，覆盖银联 19 位 4-4-4-4-3）
func ValidBankCard(value string) bool {
	if value == "" {
		return false
	}
	digits, groupLens, ok := parseBankCardGroups(value)
	if !ok || !validBankCardGrouping(len(digits), groupLens) {
		return false
	}
	if !matchesBankCardBINAndLength(digits) {
		return false
	}
	return luhnChecksumValid(digits)
}

// FindBankCardSpans 从文本中找出所有合法银行卡号的起止字节区间。
//
// 相比单一宽泛正则，按卡组织 BIN 与合法长度校验可以显著降低普通长单号误报，同时完整
// 覆盖 Mastercard 2-Series（2221–2720）、AMEX 15 位（含 4-6-5）、Diners 14 位
// （含 4-6-4）、银联 81 段与 19 位 4-4-4-4-3 分组、Mir 及 Maestro。
//
// 当 4-4-4-4 后面紧跟空格和 1–3 位数字（如「6222 0210 0000 0005 12 元」）时，
// 先按 5 段检查完整卡号；未通过时自动回退校验前 4 段 16 位卡号，避免吞入金额导致漏判。
func FindBankCardSpans(text string) [][2]int {
	if text == "" {
		return nil
	}
	var spans [][2]int
	rightOK := func(end int) bool {
		return end >= len(text) || !isASCIIAlphaNum(text[end])
	}
	for i := 0; i < len(text); {
		if !isASCIIDigit(text[i]) {
			i++
			continue
		}
		if i > 0 && isASCIIAlphaNum(text[i-1]) {
			for i < len(text) && isASCIIDigit(text[i]) {
				i++
			}
			continue
		}
		start := i
		end1 := scanDigitsEnd(text, start)
		len1 := end1 - start

		if len1 >= 14 && len1 <= 19 {
			if rightOK(end1) && ValidBankCard(text[start:end1]) {
				spans = append(spans, [2]int{start, end1})
			}
			i = end1
			continue
		}

		if len1 == 4 && end1 < len(text) && (text[end1] == ' ' || text[end1] == '-') {
			sep := text[end1]
			groups := collectGroupedDigitSpans(text, start, end1, sep, 6)
			if len(groups) == 3 && spanLen(groups[1]) == 6 && (spanLen(groups[2]) == 4 || spanLen(groups[2]) == 5) {
				end := groups[2][1]
				if rightOK(end) && ValidBankCard(text[start:end]) {
					spans = append(spans, [2]int{start, end})
					i = end
					continue
				}
			}
			if len(groups) == 4 && spanLen(groups[1]) == 4 && spanLen(groups[2]) == 4 && (spanLen(groups[3]) == 3 || spanLen(groups[3]) == 4) {
				end := groups[3][1]
				if rightOK(end) && ValidBankCard(text[start:end]) {
					spans = append(spans, [2]int{start, end})
					i = end
					continue
				}
			}
			if len(groups) >= 5 && spanLen(groups[1]) == 4 && spanLen(groups[2]) == 4 && spanLen(groups[3]) == 4 {
				lastLen := spanLen(groups[4])
				if lastLen >= 1 && lastLen <= 3 {
					end5 := groups[4][1]
					if len(groups) == 5 && rightOK(end5) && ValidBankCard(text[start:end5]) {
						spans = append(spans, [2]int{start, end5})
						i = end5
						continue
					}
					end4 := groups[3][1]
					if ValidBankCard(text[start:end4]) {
						spans = append(spans, [2]int{start, end4})
						i = end4
						continue
					}
				} else {
					// 第 5 段达到 4 位及以上（如 20+ 位分段编码），不回退截断前 16 位。
					if sep == '-' || startsLikeBankCardPrefix(text[start:end1]) {
						i = groups[len(groups)-1][1]
						continue
					}
					i = end1
					continue
				}
			}
			if sep == '-' && len(groups) >= 5 {
				i = groups[len(groups)-1][1]
				continue
			}
		}

		i = end1
	}
	return spans
}

func scanDigitsEnd(text string, start int) int {
	end := start
	for end < len(text) && isASCIIDigit(text[end]) {
		end++
	}
	return end
}

func collectGroupedDigitSpans(text string, start, end1 int, sep byte, maxGroups int) [][2]int {
	groups := make([][2]int, 1, maxGroups)
	groups[0] = [2]int{start, end1}
	pos := end1
	for len(groups) < maxGroups && pos+1 < len(text) && text[pos] == sep && isASCIIDigit(text[pos+1]) {
		gStart := pos + 1
		gEnd := scanDigitsEnd(text, gStart)
		groups = append(groups, [2]int{gStart, gEnd})
		pos = gEnd
	}
	return groups
}

func spanLen(span [2]int) int {
	return span[1] - span[0]
}

func isASCIIDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func isASCIIAlphaNum(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func parseBankCardGroups(value string) (digits []byte, groupLens []int, ok bool) {
	digits = make([]byte, 0, len(value))
	var sep byte
	curLen := 0
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case isASCIIDigit(c):
			digits = append(digits, c)
			curLen++
		case c == ' ' || c == '-':
			if curLen == 0 {
				return nil, nil, false
			}
			if sep == 0 {
				sep = c
			} else if sep != c {
				return nil, nil, false
			}
			groupLens = append(groupLens, curLen)
			curLen = 0
		default:
			return nil, nil, false
		}
	}
	if curLen == 0 {
		return nil, nil, false
	}
	groupLens = append(groupLens, curLen)
	return digits, groupLens, true
}

func validBankCardGrouping(digitCount int, groupLens []int) bool {
	switch len(groupLens) {
	case 1:
		return digitCount >= 14 && digitCount <= 19
	case 3:
		return groupLens[0] == 4 && groupLens[1] == 6 && (groupLens[2] == 4 || groupLens[2] == 5)
	case 4:
		return groupLens[0] == 4 && groupLens[1] == 4 && groupLens[2] == 4 && (groupLens[3] == 3 || groupLens[3] == 4)
	case 5:
		return groupLens[0] == 4 && groupLens[1] == 4 && groupLens[2] == 4 && groupLens[3] == 4 && groupLens[4] >= 1 && groupLens[4] <= 3
	default:
		return false
	}
}

func parseFourPrefixDigits(digits []byte) (d1, d2, d3, d4 int) {
	d1 = int(digits[0] - '0')
	d2 = d1*10 + int(digits[1]-'0')
	d3 = d2*10 + int(digits[2]-'0')
	d4 = d3*10 + int(digits[3]-'0')
	return d1, d2, d3, d4
}

func matchesBankCardPrefixAndLen(d1, d2, d3, d4, n int) bool {
	switch {
	case d1 == 4:
		// Visa
		return n == 16 || n == 19
	case (d2 >= 51 && d2 <= 55) || (d4 >= 2221 && d4 <= 2720):
		// Mastercard (Classic 51–55 + 2-Series 2221–2720)
		return n == 16
	case d2 == 34 || d2 == 37:
		// American Express
		return n == 15
	case d2 == 62 || (d4 >= 8100 && d4 <= 8171):
		// China UnionPay (62 + 8100–8171; 覆盖 Discover 622126–622925)
		return n >= 16 && n <= 19
	case d4 == 6011 || (d3 >= 644 && d3 <= 649) || d2 == 65:
		// Discover
		return n >= 16 && n <= 19
	case d4 >= 3528 && d4 <= 3589:
		// JCB
		return n >= 16 && n <= 19
	case (d3 >= 300 && d3 <= 305) || d4 == 3095 || d2 == 36 || d2 == 38 || d2 == 39:
		// Diners Club
		return n == 14 || n == 16
	case d4 >= 2200 && d4 <= 2204:
		// Mir
		return n >= 16 && n <= 19
	case d2 == 50 || (d2 >= 56 && d2 <= 58) || d2 == 63 || d2 == 67:
		// Maestro
		return n >= 16 && n <= 19
	default:
		return false
	}
}

func matchesBankCardBINAndLength(digits []byte) bool {
	n := len(digits)
	if n < 14 || n > 19 {
		return false
	}
	d1, d2, d3, d4 := parseFourPrefixDigits(digits)
	return matchesBankCardPrefixAndLen(d1, d2, d3, d4, n)
}

func startsLikeBankCardPrefix(firstGroup string) bool {
	if len(firstGroup) != 4 || strings.Trim(firstGroup, "0123456789") != "" {
		return false
	}
	d1, d2, d3, d4 := parseFourPrefixDigits([]byte(firstGroup))
	for n := 14; n <= 19; n++ {
		if matchesBankCardPrefixAndLen(d1, d2, d3, d4, n) {
			return true
		}
	}
	return false
}
