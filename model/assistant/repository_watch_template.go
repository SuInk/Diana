// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"regexp"
	"strings"
)

// 仓库订阅只开放一个模板：整条通知怎么组装。五类动态的条目排版已经统一成同一个
// 形状，再给每类各开一个模板，只会让设置页排出五个大文本框、还容易被改回互不一致
// 的样子——那正是这次要修掉的问题。条目排版和聚合行为（共同作者去重、截断、Star
// 名单）都留在代码里。
const repositoryWatchSettingTemplateHeader = "template_header"

// 默认模板：五类动态统一成同一个形状——每行一件事，从上到下是「类型 + 标识（状态）」
// 「标题」「作者」「附加信息」「动作 + 时间」「链接」。没有的字段整行删掉。
//
// 排版本身也可以压成两行（标识标题一行、署名链接一行），更省屏；这里选详细版是
// 因为它每行只承载一件事，扫读时不用在一行里找分隔符。代价是一次推送里提交多时
// 会比较长——需要时用「每类动态展示条数」压条数。
const (
	repositoryWatchDefaultHeaderTemplate  = "GitHub 动态：{repository}\n{body}"
	repositoryWatchDefaultCommitTemplate  = "Commit {sha}\n{title}\n作者：{author}\n提交于 {time}\n{short_url}"
	repositoryWatchDefaultPullTemplate    = "PR #{number}（{status}）\n{title}\n作者：{author}\n{branches}\n{commits}\n{comments}\n{time_label} {time}\n{url}"
	repositoryWatchDefaultIssueTemplate   = "Issue #{number}（{status}）\n{title}\n作者：{author}\n{comments}\n{time_label} {time}\n{url}"
	repositoryWatchDefaultReleaseTemplate = "Release {label}{prerelease}\n发布于 {time}\n{url}"
)

// renderRepositoryWatchTemplate 逐行替换占位符。某一行里出现过占位符、而全部占位
// 符都替换成了空串时，这一行连同它的静态前缀一起删除——作者缺失时不能留下一行
// 光秃秃的「作者：」。没有占位符的静态行原样保留。
func renderRepositoryWatchTemplate(template string, values map[string]string) string {
	lines := strings.Split(template, "\n")
	rendered := make([]string, 0, len(lines))
	for _, line := range lines {
		replaced := line
		sawPlaceholder := false
		sawValue := false
		for key, value := range values {
			placeholder := "{" + key + "}"
			if !strings.Contains(replaced, placeholder) {
				continue
			}
			sawPlaceholder = true
			if strings.TrimSpace(value) != "" {
				sawValue = true
			}
			replaced = strings.ReplaceAll(replaced, placeholder, value)
		}
		if sawPlaceholder && !sawValue {
			continue
		}
		// 一行里只有部分占位符为空时，静态分隔符会裸露在行首行尾——「{byline} ·
		// {short_url}」缺链接就会留下一个孤零零的「·」。把两端的分隔符连同空白一起
		// 剪掉。
		if sawPlaceholder {
			// 中间的占位符为空时会留下两个挨着的分隔符（「A ·  · B」），并回一个。
			for strings.Contains(replaced, " ·  · ") {
				replaced = strings.ReplaceAll(replaced, " ·  · ", " · ")
			}
			replaced = strings.Trim(replaced, " \t·|-—、,，")
		}
		if replaced = strings.TrimSpace(replaced); replaced == "" && sawPlaceholder {
			continue
		}
		rendered = append(rendered, replaced)
	}
	return strings.Join(rendered, "\n")
}

// repositoryWatchTemplates 收集生效的模板集合；设置缺失或留空时逐项回落默认值。
type repositoryWatchTemplates struct {
	Header  string
	Commit  string
	Pull    string
	Issue   string
	Release string
	// ReleaseNotes 为 true 时 Release 条目在链接下面附上更新说明；ReleaseNotesLimit
	// 大于 0 时按字数截断，0 表示完整显示。
	ReleaseNotes      bool
	ReleaseNotesLimit int
}

func repositoryWatchTemplatesFromSettings(settings SettingValues) repositoryWatchTemplates {
	header := strings.TrimSpace(settings.String(repositoryWatchSettingTemplateHeader, ""))
	if header == "" {
		header = repositoryWatchDefaultHeaderTemplate
	}
	return repositoryWatchTemplates{
		Header:            header,
		Commit:            repositoryWatchDefaultCommitTemplate,
		Pull:              repositoryWatchDefaultPullTemplate,
		Issue:             repositoryWatchDefaultIssueTemplate,
		Release:           repositoryWatchDefaultReleaseTemplate,
		ReleaseNotes:      settings.Bool(repositoryWatchSettingReleaseNotes, true),
		ReleaseNotesLimit: max(0, settings.Int(repositoryWatchSettingReleaseNotesLimit, 0)),
	}
}

func defaultRepositoryWatchTemplates() repositoryWatchTemplates {
	return repositoryWatchTemplatesFromSettings(nil)
}

var repositoryWatchHTMLCommentPattern = regexp.MustCompile(`(?s)<!--.*?-->`)

// renderRepositoryWatchReleaseNotes 把 Release 正文整理成聊天里读得顺的纯文本。
//
// GitHub 的更新说明是 Markdown，而推送是纯文本事实清单：标题井号、加粗星号到了
// QQ、微信只会原样露出来。这里沿用聊天回复的降级规则（markdownToPlain）：标题去
// 井号、列表编号、链接写成「文字 (地址)」，段落和列表的换行都保留。空行一律去掉——
// 推送正文里空行不是排版（见 renderRepositoryWatchChangesWithTemplates），过长时由
// 通知发送的分条（splitReply）按平台长度拆成几条。
//
// limit 大于 0 时在不超过 limit 字的最后一个整行处截断，并注明完整内容去哪里看。
func renderRepositoryWatchReleaseNotes(body string, limit int) string {
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	body = repositoryWatchHTMLCommentPattern.ReplaceAllString(body, "")
	body = collapseBlankLines(markdownToPlain(strings.TrimSpace(body)))
	if body == "" {
		return ""
	}
	runes := []rune(body)
	if limit <= 0 || len(runes) <= limit {
		return body
	}
	cut := string(runes[:limit])
	if index := strings.LastIndex(cut, "\n"); index > 0 {
		cut = cut[:index]
	}
	return strings.TrimSpace(cut) + "\n……（更新说明较长，完整内容见 Release 页面）"
}
