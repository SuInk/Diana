// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// 回复过滤是主人兜底用的：提示词管不住的口癖（行尾「（接一段话」不闭合这类）
// 和漏进正文的标记，写一条正则在发送前处理掉。默认是删掉命中的内容；规则带了
// 「替换为」就换成那段文字，可以用 $1 这类写法引用捕获组。
const (
	maxReplyFilterRules     = 50
	maxReplyFilterRuleRunes = 200
)

// ReplyFilterRule 是一条回复过滤规则。Replace 为空时删掉命中内容。
// JSON 里不带替换的规则仍写成纯字符串，和旧配置、旧版本读写兼容；带替换的写成对象。
type ReplyFilterRule struct {
	Pattern string `json:"pattern"`
	Replace string `json:"replace,omitempty"`
}

func (r ReplyFilterRule) MarshalJSON() ([]byte, error) {
	if r.Replace == "" {
		return json.Marshal(r.Pattern)
	}
	type plain ReplyFilterRule
	return json.Marshal(plain(r))
}

func (r *ReplyFilterRule) UnmarshalJSON(data []byte) error {
	var pattern string
	if err := json.Unmarshal(data, &pattern); err == nil {
		*r = ReplyFilterRule{Pattern: pattern}
		return nil
	}
	type plain ReplyFilterRule
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = ReplyFilterRule(decoded)
	return nil
}

// 默认规则按标记格式拆开，方便主人编辑；复杂变体由发送层内置清理兜底。
func defaultReplyFilterRules() []ReplyFilterRule {
	return []ReplyFilterRule{
		{Pattern: `</?diana-[^<>\n]*>`},
		{Pattern: `\[\[?/?[A-Z]+_(REPLY|LINES|REFUSE)_[A-Z]+\]\]?`},
		// 模型偶尔把 <sticker>st_xxx</sticker> 这种表情包标记原样写进正文，整段删掉。
		{Pattern: `<sticker>[^<>\n]*</sticker>`},
	}
}

// cloneRuleList 保留 nil 和空列表的区别：空列表是主人清空了默认规则。
func cloneRuleList[T any](rules []T) []T {
	if rules == nil {
		return nil
	}
	return append([]T{}, rules...)
}

// cleanReplyFilterRules 去掉正则两头的空白、空规则和完全重复的规则。替换文字原样保留，
// 里面的空格可能是主人特意写的。
func cleanReplyFilterRules(rules []ReplyFilterRule) []ReplyFilterRule {
	out := make([]ReplyFilterRule, 0, len(rules))
	seen := map[ReplyFilterRule]struct{}{}
	for _, rule := range rules {
		rule.Pattern = strings.TrimSpace(rule.Pattern)
		if rule.Pattern == "" {
			continue
		}
		if _, ok := seen[rule]; ok {
			continue
		}
		seen[rule] = struct{}{}
		out = append(out, rule)
	}
	return out
}

var replyFilterCache sync.Map // pattern -> *regexp.Regexp

func compileReplyFilterRule(rule string) (*regexp.Regexp, error) {
	if cached, ok := replyFilterCache.Load(rule); ok {
		return cached.(*regexp.Regexp), nil
	}
	compiled, err := regexp.Compile(rule)
	if err != nil {
		return nil, err
	}
	replyFilterCache.Store(rule, compiled)
	return compiled, nil
}

func validateReplyFilterRules(rules []ReplyFilterRule) error {
	if len(rules) > maxReplyFilterRules {
		return fmt.Errorf("回复过滤规则最多 %d 条", maxReplyFilterRules)
	}
	for _, rule := range rules {
		if len([]rune(rule.Pattern)) > maxReplyFilterRuleRunes {
			return fmt.Errorf("单条回复过滤规则不能超过 %d 字", maxReplyFilterRuleRunes)
		}
		if len([]rune(rule.Replace)) > maxReplyFilterRuleRunes {
			return fmt.Errorf("回复过滤规则的替换文字不能超过 %d 字", maxReplyFilterRuleRunes)
		}
		compiled, err := compileReplyFilterRule(rule.Pattern)
		if err != nil {
			return fmt.Errorf("回复过滤规则 %q 不是合法的正则：%v", rule.Pattern, err)
		}
		// 能匹配空串的规则（比如 `x*`）会在每个字符之间命中，删不掉东西、替换又会到处插字，多半是写错了。
		if compiled.MatchString("") {
			return fmt.Errorf("回复过滤规则 %q 会匹配空文本，请检查是否漏写了内容", rule.Pattern)
		}
	}
	return nil
}

type compiledReplyFilter struct {
	re      *regexp.Regexp
	replace string
}

// applyReplyFilters 把每条规则的匹配内容从回复里删掉或换成替换文字。多条消息用换行分开，
// `$` 这类锚点要对每一行都起作用，所以统一按多行模式匹配。没被命中的地方一个字符都不动，
// Markdown 的加粗、列表、链接和行尾硬换行空格都原样保留。
func applyReplyFilters(rules []ReplyFilterRule, text string) string {
	if len(rules) == 0 || text == "" {
		return text
	}
	compiled := make([]compiledReplyFilter, 0, len(rules))
	for _, rule := range rules {
		if re, err := compileReplyFilterRule("(?m)" + rule.Pattern); err == nil {
			compiled = append(compiled, compiledReplyFilter{re: re, replace: rule.Replace})
		}
	}
	return runReplyFilters(compiled, text, nil)
}

// replyFilterProtected 是过滤规则不能碰的片段：代码块、行内代码，以及发送层要认的
// 分条、换行、引用、@ 标记和 CQ 码。规则匹配跨过它们时，它们的原字节照样留下。
// 漏进正文的其它 diana 标签和旧方括号控制标记不在其中。
var replyFilterProtected = regexp.MustCompile("(?s:```.*?(?:```|$))|(?s:~~~.*?(?:~~~|$))|`[^`\n]+`|\\[CQ:[^\\]\\n]+\\]|<diana-(?:message|br|quote id=\"[^\"\\n]+\"|at id=\"[^\"\\n]+\")/>" +
	`|\[[ \t]*@?[ \t]*` + dianaMentionVariantCore + `[ \t]*\]|\[[ \t]*` + dianaReplyVariantCore + `[ \t]*\]`)

var replyFilterMessageBreak = regexp.MustCompile(`<diana-(?:message|br)/>`)

// runReplyFilters 按顺序跑规则；removed 不为空时报告每条规则命中后被删掉或换掉的片段。
// 分条标记两边是两条消息，`$` 要在标记前停住，不然一条里没闭合的括号会把下一条也删掉。
func runReplyFilters(rules []compiledReplyFilter, text string, removed func(rule int, fragment string)) string {
	var out strings.Builder
	changed, cursor := false, 0
	for _, marker := range append(replyFilterMessageBreak.FindAllStringIndex(text, -1), []int{len(text), len(text)}) {
		segment := text[cursor:marker[0]]
		for i, rule := range rules {
			next := replaceReplyFilterMatches(segment, rule, func(fragment string) {
				if removed != nil {
					removed(i, fragment)
				}
			})
			changed = changed || next != segment
			segment = next
		}
		out.WriteString(segment)
		out.WriteString(text[marker[0]:marker[1]])
		cursor = marker[1]
	}
	if !changed {
		return text
	}
	return strings.TrimSpace(out.String())
}

// replaceReplyFilterMatches 把命中的普通文字换成规则的替换文字（为空就是删掉）。
// 命中范围里受保护的片段原样留下，替换文字放在命中开头。
func replaceReplyFilterMatches(text string, rule compiledReplyFilter, removed func(fragment string)) string {
	matches := rule.re.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return text
	}
	protected := replyFilterProtected.FindAllStringIndex(text, -1)
	var out strings.Builder
	cursor, p := 0, 0
	for _, match := range matches {
		out.WriteString(text[cursor:match[0]])
		replacement := ""
		if rule.replace != "" {
			replacement = string(rule.re.ExpandString(nil, rule.replace, text, match))
			out.WriteString(replacement)
		}
		for p < len(protected) && protected[p][1] <= match[0] {
			p++
		}
		kept, from := false, match[0]
		for i := p; i < len(protected) && protected[i][0] < match[1]; i++ {
			start, end := max(match[0], protected[i][0]), min(match[1], protected[i][1])
			if from < start {
				removed(text[from:start])
			}
			out.WriteString(text[start:end])
			kept, from = true, end
		}
		if from < match[1] {
			removed(text[from:match[1]])
		}
		// 删到行尾时把删除点前面的空白一起收掉，别留下「先重启 」这种尾巴。
		if !kept && replacement == "" && (match[1] == len(text) || text[match[1]] == '\n') {
			trimmed := strings.TrimRight(out.String(), " \t")
			out.Reset()
			out.WriteString(trimmed)
		}
		cursor = match[1]
	}
	out.WriteString(text[cursor:])
	return out.String()
}

// ValidateReplyFilterRules 给 WebUI 的帮写和测试用，规则同保存时的校验。
func ValidateReplyFilterRules(rules []ReplyFilterRule) error {
	return validateReplyFilterRules(rules)
}

// ReplyFilterStep 是测试面板里一条规则的效果：命中了哪些片段（删掉或换成 Replace），
// 或者规则本身不合法。
type ReplyFilterStep struct {
	Rule    string   `json:"rule"`
	Replace string   `json:"replace,omitempty"`
	Removed []string `json:"removed"`
	Error   string   `json:"error,omitempty"`
}

// PreviewReplyFilters 按发送时的顺序逐条跑规则，返回最终文本和每条命中的内容。
// 不合法的规则和发送时一样跳过，只在结果里标出原因。
func PreviewReplyFilters(rules []ReplyFilterRule, text string) (string, []ReplyFilterStep) {
	steps := make([]ReplyFilterStep, 0, len(rules))
	compiled := make([]compiledReplyFilter, 0, len(rules))
	stepOf := make([]int, 0, len(rules))
	for _, rule := range rules {
		step := ReplyFilterStep{Rule: rule.Pattern, Replace: rule.Replace, Removed: []string{}}
		if err := validateReplyFilterRules([]ReplyFilterRule{rule}); err != nil {
			step.Error = err.Error()
		} else {
			re, _ := compileReplyFilterRule("(?m)" + rule.Pattern)
			compiled = append(compiled, compiledReplyFilter{re: re, replace: rule.Replace})
			stepOf = append(stepOf, len(steps))
		}
		steps = append(steps, step)
	}
	result := runReplyFilters(compiled, text, func(rule int, fragment string) {
		step := &steps[stepOf[rule]]
		step.Removed = append(step.Removed, fragment)
	})
	return result, steps
}
