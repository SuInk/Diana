// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 前缀缓存仿真：合成一条群消息流，逐轮走完整的 buildReplyContext，
// 度量相邻两轮完整 prompt 的最长公共前缀——断在稳定区里就是一次前缀缓存报废。
// 覆盖三类中段改写源：图片描述迟到回填、bot 回复落地（原地重渲染）、实体索引变化。
// 识图用永不返回的桩，描述落地由仿真直接写 store，时序完全确定。
func TestPromptPrefixCacheStabilitySimulation(t *testing.T) {
	provider := &queueVisionProvider{behave: func(ctx context.Context, _ int) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	runtime, store := newQueueTestRuntime(t, provider, 5*time.Second, time.Hour)
	registry := agent.NewToolRegistry()
	defer registry.Close()
	ctx := context.Background()

	type pendingDesc struct {
		at   int
		hash string
	}
	var pending []pendingDesc
	imageTurns := map[int]bool{12: true, 30: true, 48: true}
	replyTurns := map[int]bool{6: true, 15: true, 23: true, 35: true, 44: true, 55: true}
	entityIndex := "【实体索引】甲 10001；乙 10002"
	senders := []struct{ id, name string }{
		{"10001", "甲"}, {"10002", "乙"}, {"10003", "丙"}, {"10004", "丁"},
	}
	texts := []string{
		"今天那个视频笑死我了", "你们看新版了没", "我觉得还行吧", "晚上吃啥",
		"刚打完一把", "这图哪来的", "别发了别发了", "有人玩吗", "明天再说", "行吧就这样",
	}

	var history []MessageEvent
	var prevPrompt string
	prevAllowed := -1 // 上一轮稳定区最后一条历史行的起始偏移：断在它之前才算真断
	pureAppend, midBreaks := 0, 0
	reusableSum, worstReuse := 0.0, 1.0
	var breakAt []int

	for i := 0; i < 60; i++ {
		now := 1790000000 + int64(i)*20
		sender := senders[i%len(senders)]
		ev := MessageEvent{
			Kind: EventKindGroup, GroupID: "20001", UserID: sender.id, SenderName: sender.name,
			MessageID: fmt.Sprintf("sim-%03d", i), Time: now,
			RawMessage: texts[i%len(texts)] + strings.Repeat("，补充", i%4),
		}
		if imageTurns[i] {
			img, hashes := multiImageEvent(t, ev.MessageID, 1)
			img.GroupID, img.UserID, img.SenderName, img.Time = ev.GroupID, ev.UserID, ev.SenderName, now
			ev = img
			pending = append(pending, pendingDesc{at: i + 4, hash: hashes[0]})
		}
		history = append(history, ev)

		// bot 回复落地：触发消息被原地标记，下一轮重渲染成 user+assistant 工具对。
		if replyTurns[i] {
			for k := len(history) - 1; k >= 0; k-- {
				if history[k].botReply == "" && len(history[k].Segments) == 0 {
					history[k].botReply = "嗯嗯" + texts[i%len(texts)]
					break
				}
			}
		}
		// 实体索引随窗口滑动偶尔多一行。
		if i == 20 || i == 40 {
			entityIndex += fmt.Sprintf("；新实体%d %d", i, 20000+i)
		}
		// 迟到的图片描述落地。
		var keep []pendingDesc
		for _, p := range pending {
			if p.at <= i {
				store.mu.Lock()
				store.descriptions[p.hash] = ImageDescriptionRecord{ContentSHA256: p.hash, Description: "一只猫坐在键盘上", Source: "vision", Version: recallImageDescriptionVersion}
				store.mu.Unlock()
				continue
			}
			keep = append(keep, p)
		}
		pending = keep

		cfg := runtime.effectiveConfigForEvent(ev)
		out, err := runtime.buildReplyContext(ctx, ev, &replyContextInput{
			cfg: cfg, text: ev.RawMessage, registry: registry,
			history: history, chatHistory: history,
			preload: &promptContextPreload{memoryEntityIndex: entityIndex},
		})
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		var sb strings.Builder
		for _, m := range out.messages {
			sb.WriteString(string(m.Role))
			sb.WriteByte(0)
			sb.WriteString(promptCacheCanonicalMessage(m))
			sb.WriteByte(1)
		}
		cur := sb.String()
		// 稳定区里最后一条历史行的起始偏移：之后的追加/改写都不算断前缀。
		allowed := -1
		off := 0
		for _, m := range out.messages {
			// 候选图和当前消息只属于本轮。
			if m.SourceKey != "" && m.ContextGroup != transcriptImageGroup && m.Priority != llm.MessagePriorityCurrent {
				allowed = off
			}
			off += len(m.Role) + 1 + len(promptCacheCanonicalMessage(m)) + 1
		}
		if dir := os.Getenv("DIANA_SIM_DUMP"); dir != "" {
			var detail strings.Builder
			for j, m := range out.messages {
				fmt.Fprintf(&detail, "=== msg %d role=%s bp=%v transient=%v ===\n%s\n", j, m.Role, m.CacheBreakpoint, m.Transient, promptCacheCanonicalMessage(m))
			}
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("turn-%02d.txt", i)), []byte(detail.String()), 0o644)
		}
		if prevPrompt != "" {
			lcp := 0
			for lcp < len(prevPrompt) && lcp < len(cur) && prevPrompt[lcp] == cur[lcp] {
				lcp++
			}
			reusable := float64(lcp) / float64(len(prevPrompt))
			reusableSum += reusable
			if lcp == len(prevPrompt) {
				pureAppend++
				t.Logf("turn %02d: 纯追加，上轮 %dB 全复用", i, len(prevPrompt))
			} else {
				// 定位断点落在哪条消息上。
				off, idx := 0, -1
				for j, m := range out.messages {
					end := off + len(m.Role) + 1 + len(promptCacheCanonicalMessage(m)) + 1
					if lcp < end {
						idx = j
						break
					}
					off = end
				}
				what := "?"
				if idx >= 0 {
					what = string(out.messages[idx].Role) + ":" + simTruncate(promptCacheCanonicalMessage(out.messages[idx]), 24)
				}
				midBreaks++
				breakAt = append(breakAt, i)
				worstReuse = min(worstReuse, reusable)
				t.Logf("turn %02d: 断在 %d/%dB (复用 %.0f%%)，消息 #%d %s", i, lcp, len(prevPrompt), reusable*100, idx, what)
				if prevAllowed >= 0 && lcp < prevAllowed {
					t.Errorf("turn %02d: 断在稳定区里（%d < %dB）：消息 #%d %s", i, lcp, prevAllowed, idx, what)
				}
			}
		}
		prevPrompt = cur
		prevAllowed = allowed
	}

	t.Logf("== 汇总：59 轮对比中纯追加 %d 次，追加点断裂 %d 次（轮次 %v）；平均复用率 %.1f%%，最差 %.1f%%",
		pureAppend, midBreaks, breakAt, reusableSum/59*100, worstReuse*100)
}

func simTruncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
