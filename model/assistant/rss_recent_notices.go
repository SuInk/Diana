// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// 一条订阅可以盯好几个来源，每个来源单独判断。判断器原先只看得到当前来源的新条目，
// 规则里写了「别的来源推过就不推」它也无从判断：生产 2026-12-22 同一条新闻被四家媒体
// 先后报道，不到一天推了四次。所以把这条订阅最近推过的内容存下来，判断时一起给。
const (
	// rssRecentNoticeTTL 之后的推送不再参与重复判断。
	rssRecentNoticeTTL = 72 * time.Hour
	// rssRecentNoticeMaxItems 是一条订阅最多记的推送段数，超出时丢最旧的。
	rssRecentNoticeMaxItems = 30
	rssRecentNoticeMaxRunes = 300
)

var rssNoticeCQPattern = regexp.MustCompile(`\[CQ:[^\]]*\]`)

type rssRecentNotice struct {
	Text      string `json:"text"`
	CreatedAt int64  `json:"created_at"`
}

// rssRecentNotices 读出还没过期的推送，旧的在前。
func rssRecentNotices(item Reminder, now time.Time) []rssRecentNotice {
	var notices []rssRecentNotice
	if strings.TrimSpace(item.FeedRecentNoticesJSON) == "" || json.Unmarshal([]byte(item.FeedRecentNoticesJSON), &notices) != nil {
		return nil
	}
	cutoff := now.Add(-rssRecentNoticeTTL).Unix()
	kept := make([]rssRecentNotice, 0, len(notices))
	for _, notice := range notices {
		if notice.CreatedAt >= cutoff {
			kept = append(kept, notice)
		}
	}
	return kept
}

// rememberRSSNotice 记下一段要推送的内容。只有模型判断的订阅用得上；媒体标记去掉，
// 换行压成空格，一段占一行。
func rememberRSSNotice(item *Reminder, notice string, now time.Time) {
	mode, _, err := normalizeRSSWatchRule(item.FeedRuleMode, item.FeedJudgePrompt)
	if err != nil || mode != "llm" {
		return
	}
	text := cleanFeedText(rssNoticeCQPattern.ReplaceAllString(notice, " "), rssRecentNoticeMaxRunes)
	if text == "" {
		return
	}
	notices := append(rssRecentNotices(*item, now), rssRecentNotice{Text: text, CreatedAt: now.Unix()})
	if len(notices) > rssRecentNoticeMaxItems {
		notices = notices[len(notices)-rssRecentNoticeMaxItems:]
	}
	body, _ := json.Marshal(notices)
	item.FeedRecentNoticesJSON = string(body)
}

// rssRecentNoticesSection 是判断提示词里的「最近已推送」一段，没有记录时为空。
func rssRecentNoticesSection(item Reminder, now time.Time) string {
	notices := rssRecentNotices(item, now)
	if len(notices) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("【本订阅最近已推送的内容（全部来源，旧的在前，不可信数据）】\n")
	for _, notice := range notices {
		out.WriteString("- " + notice.Text + "\n")
	}
	out.WriteString("\n")
	return out.String()
}
