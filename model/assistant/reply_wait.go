// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/applog"
)

// 回复刚发出去，同一个人又补了半句，两条各回一遍（12-14～21 线上 3908 条回复里有 134 条
// 在发出后 10 秒内撞上这种情况）。要不要等由模型定：它照常写好回复，觉得对方没说完就在
// 末尾附 <wait seconds="N"/>。这条先压住，对方补了话就作废，走同轮补充那条路重写；
// 没补就照发，不再调一次模型。没写标记的回复不受影响。
//
// 重写的那一版可以再等，但从第一次压住算起合计不超过 replyWaitTotal。
const replyWaitTotal = 60 * time.Second

var (
	replyWaitTagPattern     = regexp.MustCompile(chatGatewayCodePattern + `(?is)</?wait\b[^>]*>`)
	replyWaitSecondsPattern = regexp.MustCompile(`(?i)\bseconds\s*=\s*["']?\s*(\d+(?:\.\d+)?)`)
)

// takeReplyWait 从正文里摘出等待标记，返回要等多久；没写或秒数认不出时为 0。
// 代码里的字面示例不动。
func takeReplyWait(text string) (string, time.Duration) {
	if !strings.Contains(strings.ToLower(text), "wait") {
		return text, 0
	}
	var wait time.Duration
	cleaned := replyWaitTagPattern.ReplaceAllStringFunc(text, func(token string) string {
		if isMentionCodeSpan(token) {
			return token
		}
		if match := replyWaitSecondsPattern.FindStringSubmatch(token); match != nil {
			if seconds, err := strconv.ParseFloat(match[1], 64); err == nil {
				seconds = math.Min(seconds, replyWaitTotal.Seconds())
				wait = max(wait, time.Duration(seconds*float64(time.Second)))
			}
		}
		return ""
	})
	if cleaned == text {
		return text, 0
	}
	return strings.TrimSpace(cleaned), wait
}

// offersReplyWait 报告这一轮能不能压住回复。通话和网页聊天要当场出声；流式预览开着时
// 正文已经边写边显示出去，再压住没有意义。
func offersReplyWait(cfg BotConfig, event MessageEvent) bool {
	if event.webChat || event.voiceCall || event.roomCall || isPokeHistoryEvent(event) {
		return false
	}
	if event.Kind == EventKindGroup {
		return true
	}
	if event.Kind != EventKindPrivate {
		return false
	}
	platform := NormalizePlatformID(firstNonEmpty(event.Platform, cfg.Platform))
	return !boolValue(cfg.LLMStreamingEnabled, true) || (platform != PlatformTelegram && platform != PlatformQQOfficial)
}

const replyWaitRule = `对方像是话没说完、还会接着发时，照常写好回复，最后附 <wait seconds="N"/>：这条先压住 N 秒（多数时候几秒就够，最多 60），补了话就连起来重答，没补就照发。话已说完就不写`

type replyWaitStateKey struct{}

// replyWaitState 跟着整轮走，重写的几版共用一个截止时间。同一轮的几版先后跑，不用加锁。
type replyWaitState struct{ deadline time.Time }

func withReplyWaitState(ctx context.Context) context.Context {
	return context.WithValue(ctx, replyWaitStateKey{}, &replyWaitState{})
}

// holdReplyForMore 按模型写的秒数压住这条回复。返回 true 表示等到了还没覆盖的补充，
// 这一版该作废重写。不再接补充（已经发过东西、最后一版）时不等。
func (r *Runtime) holdReplyForMore(ctx context.Context, event MessageEvent, wait time.Duration) bool {
	state, _ := ctx.Value(replyWaitStateKey{}).(*replyWaitState)
	run, ok := ctx.Value(directReplyRunContextKey{}).(directReplyRunContext)
	if wait <= 0 || state == nil || !ok || hasExternalSideEffect(ctx) {
		return false
	}
	now := time.Now()
	if state.deadline.IsZero() {
		state.deadline = now.Add(replyWaitTotal)
	}
	wait = min(wait, state.deadline.Sub(now))
	if wait <= 0 {
		return false
	}
	active := run.active
	r.replyInterruptMu.Lock()
	if active == nil || active.token != run.token || !active.accepting {
		r.replyInterruptMu.Unlock()
		return false
	}
	if active.generation > run.coveredGenerationLocked() {
		r.replyInterruptMu.Unlock()
		return true
	}
	if !r.replyWaitRoomLocked(event) {
		r.replyInterruptMu.Unlock()
		return false
	}
	arrived := make(chan struct{})
	active.waiting = arrived
	r.replyInterruptMu.Unlock()

	typingIndicatorFromContext(ctx).pause()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-arrived:
	case <-timer.C:
	case <-ctx.Done():
	}

	r.replyInterruptMu.Lock()
	if active.waiting == arrived {
		active.waiting = nil
	}
	supplemented := active.generation > run.coveredGenerationLocked()
	r.replyInterruptMu.Unlock()
	if supplemented {
		typingIndicatorFromContext(ctx).resume()
	}
	r.recordReplyWait(ctx, event, wait, time.Since(now), supplemented)
	return supplemented
}

// replyWaitRoomLocked 报告这个会话还能不能再压一条。压着的回复占着入站处理位，全占满时
// 对方补的话根本进不来，只会白等到点，所以至少留一个位。调用方持有 replyInterruptMu。
func (r *Runtime) replyWaitRoomLocked(event MessageEvent) bool {
	limits := r.inboundConcurrency()
	limit := limits.Private
	if event.Kind == EventKindGroup {
		limit = limits.Group
	}
	key, held := sessionTurnKey(event), 0
	for _, active := range r.activeDirectReplies {
		if active != nil && active.waiting != nil && sessionTurnKey(active.root) == key {
			held++
		}
	}
	return held+1 < limit
}

// wakeWaitingLocked 叫醒正压着的那条回复；调用方持有 replyInterruptMu。
func (active *activeDirectReply) wakeWaitingLocked() {
	if active.waiting != nil {
		close(active.waiting)
		active.waiting = nil
	}
}

// expiredLocked 报告这一轮是不是久到不该再接补充。正压着等人说完时不算过期：生成慢的
// 一轮加上等待会超过 directReplyMergeRetention，等的却正是这句。
func (active *activeDirectReply) expiredLocked() bool {
	return active.waiting == nil && time.Since(active.startedAt) > directReplyMergeRetention
}

func (r *Runtime) recordReplyWait(ctx context.Context, event MessageEvent, planned, waited time.Duration, supplemented bool) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	message := "模型觉得对方没说完，等过之后没有补充，照发"
	if supplemented {
		message = "模型觉得对方没说完，等到了补充，重写"
	}
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, applog.Entry{
		Kind: applog.KindOperation, Level: applog.LevelInfo,
		Action: "reply_wait", Message: message,
		Actor: oneBotEventActor(event), Target: event.MessageID,
		Metadata: map[string]any{
			"planned_ms": planned.Milliseconds(), "waited_ms": waited.Milliseconds(), "supplemented": supplemented,
		},
	})
}
