// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

// errChannelNotConnected 标记「连接还没建立或刚断开」这一类发送失败。WebSocket 通道
// 没有活连接时直接返回它，不去碰网络。和对端回了错误的发送失败不同，这一类只要连接
// 回来就能发出去。
var errChannelNotConnected = errors.New("diana: channel is not connected")

type channelNotConnectedError struct {
	message string
}

// newChannelNotConnectedError 保留各通道原来的报错原文，只额外挂上 errChannelNotConnected，
// 让上层能用 errors.Is 认出来。
func newChannelNotConnectedError(message string) error {
	return &channelNotConnectedError{message: message}
}

func (e *channelNotConnectedError) Error() string { return e.message }

func (e *channelNotConnectedError) Is(target error) bool { return target == errChannelNotConnected }

const (
	// scheduledDeliveryReadyWait 是一次定时投递最多等连接就绪多久。等不到就把这次
	// 认领放掉，下一秒的调度会重新认领、接着等：连接迟迟不回来时，停用机器人、取消
	// 提醒这些改动仍然能在下一轮认领时生效，不会被一直占着的认领挡住。
	scheduledDeliveryReadyWait = 10 * time.Minute
	// scheduledDeliveryPollInterval 是等连接时查一次状态的间隔。状态在内存里，间隔短
	// 一点，接入端连上之后消息几乎是跟着就到。
	scheduledDeliveryPollInterval = time.Second
)

// scheduledDeliveryWaitTiming 是 Runtime 上等连接的节奏，零值走默认；只给测试调快。
type scheduledDeliveryWaitTiming struct {
	limit time.Duration
	poll  time.Duration
}

func (r *Runtime) scheduledDeliveryTiming() scheduledDeliveryWaitTiming {
	r.mu.RLock()
	timing := r.scheduledDeliveryWait
	r.mu.RUnlock()
	if timing.limit <= 0 {
		timing.limit = scheduledDeliveryReadyWait
	}
	if timing.poll <= 0 {
		timing.poll = scheduledDeliveryPollInterval
	}
	return timing
}

type scheduledDeliveryContextKey struct{}

// withScheduledDelivery 标记这次投递来自提醒和订阅调度：连接没就绪时，发送要等连接
// 回来再发，不能直接判失败。聊天回复不走这条路，它有入站队列的离线回补。
func withScheduledDelivery(ctx context.Context) context.Context {
	return context.WithValue(ctx, scheduledDeliveryContextKey{}, true)
}

func scheduledDelivery(ctx context.Context) bool {
	marked, _ := ctx.Value(scheduledDeliveryContextKey{}).(bool)
	return marked
}

type generatedNoticeContextKey struct{}

// withGeneratedNotice 标记这条通知的正文是模型按人设写的发言（周期查询、一次性
// 提醒），不是程序拼的事实卡片或系统告警。它按聊天回复的分条发：模型写换行就是要
// 分开说，和群里平时说话一个样子。
//
// 2e6ee121 把提醒、周期查询、RSS 一起从聊天分条挪到通知分条，防的是「本次发送失败，
// 将在 X 自动重试」这类系统文字被逗号拆开；模型写的提醒正文也被一并划了过去，于是
// 只在模型碰巧写了 <diana-message/> 时才分条，写换行就整段挤在一条里（生产上同一个
// 每晚哄睡任务，一天两条、一天一条带换行）。
func withGeneratedNotice(ctx context.Context) context.Context {
	return context.WithValue(ctx, generatedNoticeContextKey{}, true)
}

func generatedNotice(ctx context.Context) bool {
	marked, _ := ctx.Value(generatedNoticeContextKey{}).(bool)
	return marked
}

// noticeChunks 给一条通知分条：模型写的发言走聊天分条，其余按通知只认显式标记。
func (r *Runtime) noticeChunks(ctx context.Context, event MessageEvent, cfg BotConfig, text string) []string {
	if !generatedNotice(ctx) {
		return splitReply(text, notificationChunkSize)
	}
	if platform, err := r.outboundPlatformForEvent(event); err == nil {
		event.Platform = platform
	}
	reply, event := prepareReplyDelivery(text, event)
	return splitEventChatReply(reply, cfg, event)
}

// deliveryNotReady 判断这次失败是不是只因为连接还没就绪：WebSocket 没有活连接，或者
// 群发送闸门看到连接离线、账号异常直接拒发。扇出投递合并的多个错误要全部属于这一类
// 才算；只要有一个目标是真的发失败，就交给原来的失败重试和告警。
func deliveryNotReady(err error) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !deliveryNotReady(child) {
				return false
			}
		}
		return true
	}
	if err == errChannelNotConnected || err == errOutboundChannelOffline {
		return true
	}
	if matcher, ok := err.(interface{ Is(error) bool }); ok && (matcher.Is(errChannelNotConnected) || matcher.Is(errOutboundChannelOffline)) {
		return true
	}
	return deliveryNotReady(errors.Unwrap(err))
}

// deliverNotice 把一条通知分条发出去。定时投递碰上连接没就绪时，等目标机器人的连接
// 就绪再发，最多等 scheduledDeliveryReadyWait；等到头还没连上，就原样返回「未就绪」，
// 由调度那边放掉认领，下一轮再来。
//
// 只有「连接没就绪」这一种会等：连接就绪后发送失败的，照旧返回错误，走原来的持久化
// 重试和告警。「没就绪」是在碰网络之前被拦下的，启动期那一次整条都没发出去，等完
// 重发不会重复。一条长通知发到一半连接断了，重发会把前面几段再发一遍——原来的
// 失败重试也是整条重发，这点没有变。
func (r *Runtime) deliverNotice(ctx context.Context, event MessageEvent, text string) ([]string, error) {
	return r.deliverNoticeWithReply(ctx, event, text, "")
}

// noticeTextHasExplicitMention 判断通知正文是否已经显式写了 @（例如周期任务里用
// <at>ID</at> 点名了群里真正要提醒的对象）。有了就不再在开头硬补建任务的人，
// 避免「A 设任务让机器人提醒 B 睡觉」发出时既 @A 又喊 B。
// 存量任务正文里可能还是旧写法 <diana-at id/>，也算。
func noticeTextHasExplicitMention(text string) bool {
	for _, match := range atTagPattern.FindAllStringSubmatch(upgradeLegacyChatMarkers(text), -1) {
		if match[3] != "" {
			return true
		}
	}
	return strings.Contains(text, "[CQ:at,")
}

// outboundDeliveryOutcomeUnconfirmed 判断发送是否已经交给接入端、只是回执超时未确认。
// 这类投递和入站回复同一规矩：不能当失败重发，否则已在群里送达的通知会再发第二遍。
func outboundDeliveryOutcomeUnconfirmed(err error) bool {
	return err != nil && (errors.Is(err, errOutboundOutcomeUnconfirmed) || errors.Is(err, ErrOutboundOutcomeUnknown))
}

func (r *Runtime) deliverNoticeWithReply(ctx context.Context, event MessageEvent, text, replyID string) ([]string, error) {
	mentionUserID := strings.TrimSpace(event.UserID)
	if event.Kind == EventKindGroup && (subscriptionPushKindFromContext(ctx) != "" || noticeTextHasExplicitMention(text)) {
		// 订阅推送是发给全群看的内容，不点名建订阅的人：每条都 @ 会被当成骚扰，
		// 而且 WebUI 建的、多目标的订阅本来就没记订阅人，同一功能 @ 不 @ 全看入口。
		// 提醒、定时查询、失败告警这类找具体某个人的通知仍然 @。
		mentionUserID = ""
	}
	send := func() ([]string, error) {
		cfg := r.effectiveConfigForEvent(event)
		chunks := r.noticeChunks(ctx, event, cfg, text)
		ids, err := r.deliverChunks(ctx, event, chunks, cfg, outboundDecoration{
			MentionUserID:  mentionUserID,
			MentionAlways:  mentionUserID != "",
			ReplyMessageID: replyID,
		})
		// 群通知里的订阅者已退群、UIN 无法解析或旧锚点失效导致永久拒收时，去掉 @ 与引用
		// 按纯文本退回发一次，避免整条订阅卡死在无限重试里。
		if err != nil && len(ids) == 0 && event.Kind == EventKindGroup && isPermanentSendRejection(err) && (mentionUserID != "" || replyID != "") {
			return r.deliverChunks(ctx, event, chunks, cfg, outboundDecoration{LiteralText: true})
		}
		return ids, err
	}
	messageIDs, err := send()
	if err == nil || !scheduledDelivery(ctx) || !deliveryNotReady(err) {
		return messageIDs, err
	}
	timing := r.scheduledDeliveryTiming()
	deadline := time.Now().Add(timing.limit)
	log.Printf("diana scheduled delivery to profile %q waits for its connection: %v", strings.TrimSpace(event.ProfileID), err)
	for {
		ready, waitErr := r.waitScheduledDeliveryReady(ctx, event.ProfileID, deadline, timing.poll)
		if waitErr != nil {
			return nil, waitErr
		}
		if !ready {
			return nil, err
		}
		messageIDs, err = send()
		if err == nil || !deliveryNotReady(err) {
			return messageIDs, err
		}
	}
}

// waitScheduledDeliveryReady 等目标机器人的连接可以发消息：连接在、账号也正常。至少
// 先等一个轮询间隔，状态说已就绪、发送却仍报未连接时不会原地空转。ctx 结束或机器人
// 被停用返回错误；到了 deadline 仍未就绪返回 false。
func (r *Runtime) waitScheduledDeliveryReady(ctx context.Context, profileID string, deadline time.Time, poll time.Duration) (bool, error) {
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-ticker.C:
		}
		if r.profileDisabled(profileID) {
			return false, fmt.Errorf("%w: %s", ErrDeliveryTargetDisabled, strings.TrimSpace(profileID))
		}
		if status, known := r.deliveryConnectionStatus(profileID); !known || channelEffectivelyOnline(status) {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}

// deferNotReadyReminder 处理「等了一整段连接仍没就绪」的那次运行：不计连败、不发
// 失败告警、不推迟下次触发，原样留着让下一轮调度重新认领接着等。周期订阅要发的内容
// 已经存进 PendingDelivery，下一轮只补投这一份，不会重新抓取或重新生成。
func (r *Runtime) deferNotReadyReminder(item Reminder, err error) bool {
	if !deliveryNotReady(err) {
		return false
	}
	log.Printf("diana reminder %s delivery deferred until its connection is ready: %v", item.ID, err)
	return true
}
