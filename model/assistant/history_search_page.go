// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/SuInk/diana/model/agent"
)

type historySearchCursor struct {
	Version     int    `json:"v"`
	Scope       string `json:"s"`
	From        int64  `json:"f"`
	Through     int64  `json:"t"`
	Offset      int    `json:"o"`
	OtherOffset int    `json:"g,omitempty"`
}

func historySearchScope(session, query, scope, order string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{session, query, scope, order}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func decodeHistorySearchCursor(token string) (historySearchCursor, error) {
	var page historySearchCursor
	if len(token) > 1024 {
		return page, fmt.Errorf("cursor too long")
	}
	body, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return page, err
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return page, err
	}
	if page.Version != 1 || len(page.Scope) != 64 || page.Offset < 0 || page.OtherOffset < 0 || page.OtherOffset > page.Offset || page.From < 0 || page.Through < page.From {
		return page, fmt.Errorf("invalid cursor")
	}
	return page, nil
}

func (page historySearchCursor) encode() string {
	body, _ := json.Marshal(page)
	return base64.RawURLEncoding.EncodeToString(body)
}

// marshalHistoryResultPage 照 Pi 的做法把结果装进单次上限：条目一律给原文，不缩短
// 正文、不删图片描述、不抽样；装不下的整条留给下一页（search/range 走 next_cursor，
// 其余操作列进 unreturned_message_ids），并在 message 里写明本页覆盖哪段、还剩多少、
// 怎么接着读。
//
// 以前按 7600 字预算先砍前后文、再缩短图片描述和正文，最后从尾部丢条目，丢掉的只记
// 在 clipped_count 里。生产 2026-11-14：模型要 50 条，只拿到 23:53～23:59 的 18 条，
// 它没翻页，按自己猜的范围改查 23 点以前，正好跳过 23:39 那条要找的预测，回答「没看到」。
func marshalHistoryResultPage(ctx context.Context, result dianaChatHistoryResult) (string, error) {
	budget := agent.ToolOutputBudget(ctx)
	if budget <= 0 {
		budget = agent.ToolOutputMaxChars
	}
	all := result.Items
	anchor := -1
	for i := range all {
		if result.AnchorMessageID != "" && all[i].MessageID == result.AnchorMessageID {
			anchor = i
			break
		}
	}
	marshal := func(low, high int) (string, bool, error) {
		body, err := json.Marshal(historyResultPage(result, all, low, high, budget))
		return string(body), utf8.RuneCount(body) <= budget, err
	}
	// 分页结果从尾部收：二分找装得下的最多条数。以前一条条减、每次整页重新序列化，
	// limit 给到上千条时要序列化成千上万次。
	if anchor < 0 {
		body, fits, err := marshal(0, len(all))
		if err != nil || fits || len(all) <= 1 {
			return body, err
		}
		lo, hi := 1, len(all)-1 // lo 一定要给（至少一条），hi 之后的都装不下
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if _, fits, err := marshal(0, mid); err != nil {
				return "", err
			} else if fits {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		body, _, err = marshal(0, lo)
		return body, err
	}
	// [low, high) 是本次装下的条目。around 从离锚点远的一侧收。
	low, high := 0, len(all)
	for {
		page := historyResultPage(result, all, low, high, budget)
		body, err := json.Marshal(page)
		if err != nil {
			return "", err
		}
		if utf8.RuneCount(body) <= budget || high-low <= 1 {
			return string(body), nil
		}
		if anchor-low > high-1-anchor {
			low++
		} else {
			high--
		}
	}
}

// chatHistoryCodeModeThreshold 是直调 chat_history 剩余未读条数达到该值时，建议改走
// codemode 批量分页并精简字段的门槛。
const chatHistoryCodeModeThreshold = 100

// compactHistoryPageItems 去掉分页序列化时每条高度重复的默认字段，让单页预算能装下更多原文，
// 同时不改动调用方持有的原始切片或 chatHistoryItem() 的完整结构。
func compactHistoryPageItems(items []dianaChatHistoryItem, result dianaChatHistoryResult) []dianaChatHistoryItem {
	if len(items) == 0 {
		return items
	}
	dropGroupID := result.Scope != chatHistoryScopeAll && strings.TrimSpace(result.GroupID) != ""
	out := make([]dianaChatHistoryItem, len(items))
	for i, item := range items {
		if dropGroupID && item.GroupID == result.GroupID {
			item.GroupID = ""
		}
		if len(item.ContentTypes) == 1 && item.ContentTypes[0] == "text" {
			item.ContentTypes = nil
		}
		if item.LocalTime != "" && item.TimeSemantics == "" && item.OriginalTime == 0 {
			item.Time = 0
		}
		if item.SenderRole == "user" {
			item.SenderRole = ""
		}
		if item.QuotedSenderRole == "user" {
			item.QuotedSenderRole = ""
		}
		out[i] = item
	}
	return out
}

// historyResultPage 填好只装 all[low:high] 时的分页字段和续读说明。
func historyResultPage(result dianaChatHistoryResult, all []dianaChatHistoryItem, low, high, budget int) dianaChatHistoryResult {
	slice := all[low:high]
	result.ReturnedCount = len(slice)
	cut := len(all) - len(slice)
	if result.searchPage != nil {
		page := *result.searchPage
		result.TotalIsExact = true
		result.Offset = page.Offset
		result.RemainingCount = max(0, result.Total-page.Offset-len(slice))
		result.HasMore = result.RemainingCount > 0
		result.SearchComplete = !result.HasMore
		result.Limited = result.Limited || result.HasMore
		if result.HasMore && len(slice) > 0 {
			if result.Scope == chatHistoryScopeMixed {
				for _, item := range slice {
					if item.GroupID != "" && item.GroupID != result.currentGroupID {
						page.OtherOffset++
					}
				}
			}
			page.Offset += len(slice)
			result.NextCursor = page.encode()
			if result.Action == "range" {
				last := slice[len(slice)-1].Time
				if page.Offset < len(result.rangeTimes) && result.rangeTimes[page.Offset] > last {
					result.NextFromTime = last + 1
				}
			}
		}
	} else {
		result.TotalIsExact = result.Action != "search"
		for _, item := range append(append([]dianaChatHistoryItem(nil), all[:low]...), all[high:]...) {
			result.UnreturnedIDs = append(result.UnreturnedIDs, item.MessageID)
		}
		result.RemainingCount = max(len(result.UnreturnedIDs), result.Total-len(slice))
		result.HasMore = result.Limited || result.RemainingCount > 0
	}
	if result.HasMore && len(slice) > 0 && result.Scope != chatHistoryScopeMixed {
		first, last := slice[0].LocalTime, slice[len(slice)-1].LocalTime
		if first != "" && last != "" {
			result.PageWindow = first + " ~ " + last
		}
	}
	if result.Action == "recalls" {
		result.Items = compactHistoryPageItems(slice, result)
	} else {
		result.Items = nil
		result.Messages = chatHistoryLines(slice, result)
	}
	if result.HasMore && result.RemainingCount > 0 {
		next := "传 cursor=next_cursor、其他参数不变接着读"
		if result.searchPage == nil {
			next = "把 unreturned_message_ids 分批传给 ids 读原文"
		}
		windowLabel := ""
		if result.PageWindow != "" {
			windowLabel = "（" + result.PageWindow + "）"
		}
		if cut > 0 {
			result.Message = strings.TrimSpace(result.Message + fmt.Sprintf(" 单次结果上限 %d 字，本页装下 %d 条%s，另有 %d 条没装下，%s；未读完前不得当成完整时段总结，也不得断言没有其他记录。", budget, len(slice), windowLabel, cut, next))
		} else {
			result.Message = strings.TrimSpace(result.Message + fmt.Sprintf(" 本页仅返回 %d / %d 条%s，还剩 %d 条未读，%s；未读完前不得当成完整时段总结，也不得断言没有其他记录。", len(slice), result.Total, windowLabel, result.RemainingCount, next))
		}
		if result.searchPage != nil && result.RemainingCount >= chatHistoryCodeModeThreshold && budget <= agent.ToolOutputMaxChars {
			result.PageNote = fmt.Sprintf("<unfinished_page>本页仅覆盖 %d / %d 条%s，还有 %d 条未读，未读完不能当成完整时段总结。剩余较多，请用 codemode 按 cursor=next_cursor 循环（limit:500）或按时段 Promise.all 并行调 tools.chat_history，把各页的 messages 按顺序拼起来返回（跳过上下文已有的近期时段）；若仍未读完，回复里必须说明只覆盖了哪段时间。</unfinished_page>",
				len(slice), result.Total, windowLabel, result.RemainingCount)
		} else if result.searchPage != nil {
			result.PageNote = fmt.Sprintf("<unfinished_page>本页仅覆盖 %d / %d 条%s，还有 %d 条未读，%s；未读完前不得当成完整时段总结，也不得断言没有其他记录。</unfinished_page>",
				len(slice), result.Total, windowLabel, result.RemainingCount, next)
		} else {
			result.PageNote = fmt.Sprintf("<unfinished_page>本页仅返回 %d / %d 条%s，还有 %d 条未读，%s；未读完前不得当成完整总结。</unfinished_page>",
				len(slice), result.Total, windowLabel, result.RemainingCount, next)
		}
	}
	return result
}
