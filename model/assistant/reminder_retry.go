// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log"
	"strings"
	"time"

	"github.com/SuInk/diana/model/applog"
)

const (
	reminderQueryRetryInitialDelay    = 5 * time.Minute
	reminderDeliveryRetryInitialDelay = 30 * time.Minute
	reminderRetryMaximumDelay         = 6 * time.Hour
	// 断网、DNS 超时这类故障说好就好，重试本身也便宜，不值得退到 6 小时：
	// 网络恢复后碰上一次抖动，就会按之前攒下的失败次数再等一整轮。
	reminderConnectionRetryMaximumDelay = 30 * time.Minute
	// 网络恢复后被提前的任务错开几秒，不同时打出去。
	reminderRecoveryStagger = 3 * time.Second
)

var reminderConnectionFailureMarkers = []string{
	": eof", "unexpected eof", "host resolution failed", "no such host", "i/o timeout",
	"connection refused", "connection reset", "broken pipe", "network is unreachable",
	"no route to host", "tls handshake timeout", "context deadline exceeded",
	"client.timeout exceeded", "timeout awaiting response headers",
}

// reminderConnectionFailure 判断一条失败是不是连接层面的（断网、DNS、超时）。
// 按错误文本判：落库的只有 LastError 这段文字，网络恢复时要拿它认出还在退避的任务，
// 排退避和认任务得是同一个口径。
func reminderConnectionFailure(message string) bool {
	lower := strings.ToLower(strings.TrimSpace(message))
	if lower == "eof" {
		return true
	}
	for _, marker := range reminderConnectionFailureMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

var reminderPermanentTargetFailureMarkers = []string{
	"http 404", "http 410", "status 404", "status 410",
	"code 404", "code 410", "404 not found", "410 gone",
}

func reminderPermanentTargetFailure(message string) bool {
	lower := strings.ToLower(strings.TrimSpace(message))
	for _, marker := range reminderPermanentTargetFailureMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// reminderAuthFailureMarkers 认鉴权失败：凭证过期、被吊销、填错。这类故障不会过一个
// 周期自己好，只能等人换凭证。数字状态码要带上下文，免得把正文里碰巧出现的 401、403
// 当成状态码。定时查询的 LastError 常是模型写的静默理由（「接口返回 bad_token…」），
// 所以按文本认，不靠错误类型。
var reminderAuthFailureMarkers = []string{
	"bad_token", "bad token", "invalid_token", "invalid token", "token expired", "expired token",
	"unauthorized", "unauthenticated",
	"http 401", "status 401", "code 401", "error: 401", "401 unauthorized",
	"http 403", "status 403", "code 403", "error: 403", "403 forbidden",
	"鉴权失败", "认证失败",
}

// reminderAuthFailure 判断一条失败是不是鉴权失败。
func reminderAuthFailure(message string) bool {
	lower := strings.ToLower(strings.TrimSpace(message))
	for _, marker := range reminderAuthFailureMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// reminderModelSilentNoOp 报告到点执行的任务这轮是不是模型主动静默结束、而且不是凭证
// 失效。「没有进展就静默结束」本来就是巡检类任务写明的要求：模型照做却被记成失败，
// 一分钟一轮的任务就会显示「重试中 / 连续失败 43 次」，到阈值还往群里发失败告警，
// 和「全程静默」正好相反。所以静默按这轮正常做完处理。
//
// 例外是静默原因里写着鉴权失败：模型拿 bad_token、401 回去「看一眼没进展」也会静默，
// 那其实是凭证坏了，要照失败走，才能退避、告警并自动暂停，见 reportRecurringReminderFailure。
func reminderModelSilentNoOp(err error) bool {
	return errors.Is(err, errModelSilentFinish) && !reminderAuthFailure(err.Error())
}

// reminderRetryCeiling 是这次失败最长等多久再试：连接类故障 30 分钟，其余 6 小时；
// 周期任务再压到自己的周期以内，出了错不该比平时查得还稀。按月的周期远超上限，不参与；
// 已判定消息或目标无效的永久拒收、目标 404/410 以及鉴权失败均允许突破短轮询周期做指数
// 退避：这几类等一个周期也不会好，按周期重试只是空撞平台、死源刷屏，定时查询还要每次
// 白叫一次模型。
func reminderRetryCeiling(item Reminder, cause error) time.Duration {
	ceiling := reminderRetryMaximumDelay
	if cause != nil && reminderConnectionFailure(cause.Error()) && !outboundDeliveryOutcomeUnconfirmed(cause) {
		ceiling = reminderConnectionRetryMaximumDelay
	}
	if cause != nil && (reminderPermanentTargetFailure(cause.Error()) || reminderAuthFailure(cause.Error())) {
		return ceiling
	}
	if !isPermanentSendRejection(cause) {
		if interval := reminderScheduleInterval(item).Fixed; interval > 0 && interval < ceiling {
			ceiling = interval
		}
	}
	return ceiling
}

func durableReminderRetryDelay(item Reminder, cause error, failures int) time.Duration {
	ceiling := reminderRetryCeiling(item, cause)
	delay := reminderQueryRetryInitialDelay
	if errors.Is(cause, errOutboundSend) {
		delay = reminderDeliveryRetryInitialDelay
	}
	if delay > ceiling {
		delay = ceiling
	}
	if failures < 1 {
		failures = 1
	}
	for attempt := 1; attempt < failures && delay < ceiling; attempt++ {
		delay *= 2
		if delay > ceiling {
			delay = ceiling
		}
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(item.ID))
	_, _ = hash.Write([]byte(fmt.Sprintf("\x00%d", failures)))
	permille := int64(1000 + hash.Sum32()%201)
	jittered := time.Duration(int64(delay) * permille / 1000)
	if jittered > ceiling {
		return ceiling
	}
	return jittered
}

// advanceConnectionRetries 在一个任务从连接类故障里恢复时调用：网络通了，其余因同类
// 故障还在退避的任务提前到现在跑一次，不必各自等完定时器。只认 recoveredAt 之前失败的
// 任务——之后才失败的说明它那头还没好，留给自己的退避。调用方持有 reminderMu。
func advanceConnectionRetries(items []Reminder, recoveredID string, recoveredAt, now time.Time) int {
	advanced := 0
	for index := range items {
		item := &items[index]
		if item.ID == recoveredID || !item.CancelledAt.IsZero() || item.ConsecutiveFailures < 1 {
			continue
		}
		if !reminderConnectionFailure(item.LastError) || !item.LastRunAt.Before(recoveredAt) {
			continue
		}
		at := now.Add(time.Duration(advanced+1) * reminderRecoveryStagger)
		if !item.TriggerAt.After(at) {
			continue
		}
		item.TriggerAt = at
		advanced++
	}
	return advanced
}

// storeReminderPending 把任务执行出的结果存下来，发送失败重试时直接补发，不再重跑。
// 定时订阅和到点执行的一次性提醒共用。
func (r *Runtime) storeReminderPending(id, message string) error {
	message = strings.TrimSpace(message)
	if message == "" {
		return fmt.Errorf("任务 %s 没有可持久化的发送结果", id)
	}
	r.reminderMu.Lock()
	defer r.reminderMu.Unlock()
	items := r.reminders.Reminders()
	for index := range items {
		item := &items[index]
		if item.ID != id || (!reminderIsRecurring(*item) && !item.RunQuery) {
			continue
		}
		if !item.CancelledAt.IsZero() {
			return fmt.Errorf("任务 %s 已取消", id)
		}
		item.PendingDelivery = message
		item.PendingSince = time.Now()
		if err := r.reminders.SaveReminders(items); err != nil {
			return fmt.Errorf("保存任务待发送结果: %w", err)
		}
		return nil
	}
	return fmt.Errorf("没有找到任务 %s", id)
}

func (r *Runtime) rescheduleOneTimeReminder(id string, cause error) (Reminder, error) {
	r.reminderMu.Lock()
	items := r.reminders.Reminders()
	var updated Reminder
	found := false
	for index := range items {
		item := &items[index]
		if item.ID != id || reminderIsRecurring(*item) {
			continue
		}
		found = true
		item.LastError = cause.Error()
		item.ConsecutiveFailures++
		if item.OriginalTriggerAt.IsZero() {
			item.OriginalTriggerAt = item.TriggerAt
		}
		item.TriggerAt = time.Now().Add(durableReminderRetryDelay(*item, cause, item.ConsecutiveFailures))
		updated = *item
		break
	}
	var saveErr error
	if found {
		saveErr = r.reminders.SaveReminders(items)
	}
	r.reminderMu.Unlock()
	if !found {
		return Reminder{}, fmt.Errorf("没有找到一次性提醒 %s", id)
	}
	if saveErr != nil {
		return updated, fmt.Errorf("保存提醒重试状态: %w", saveErr)
	}
	return updated, nil
}

// reminderPrivateFallbackTarget 把提醒目标降级成私聊，但保留 Platform、ProfileID
// 和 ContextNamespace。这些字段决定消息发往哪个机器人：MultiChannel 只有在单
// binding 时才会兜底，多 profile 下裸造事件会让「提醒失败」的兜底通知自己也发
// 不出去，故障就此静默。
func reminderPrivateFallbackTarget(item Reminder) MessageEvent {
	target := reminderSourceEvent(item)
	target.Kind = EventKindPrivate
	target.GroupID = ""
	target.UserID = strings.TrimSpace(item.UserID)
	return target
}

func (r *Runtime) notifyReminderFailure(ctx context.Context, item Reminder, cause error) error {
	return r.sendReminderFailureNotice(ctx, item, cause, reminderFailureNotice(item, cause))
}

// sendReminderFailureNotice 把失败通知发到任务所在会话；群里发不出去时退到订阅者私聊。
func (r *Runtime) sendReminderFailureNotice(ctx context.Context, item Reminder, cause error, notice string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	target := r.sourceEventForReminder(item)
	if target.Kind == EventKindGroup && errors.Is(cause, errOutboundSend) {
		target = reminderPrivateFallbackTarget(item)
	}
	if strings.TrimSpace(target.UserID) == "" && target.Kind == EventKindPrivate {
		return fmt.Errorf("提醒失败通知缺少订阅者账号")
	}
	if err := r.sendDiagnosticNotice(ctx, target, reminderDiagnosticPluginID(item), notice); err == nil {
		return nil
	} else if target.Kind != EventKindGroup || strings.TrimSpace(item.UserID) == "" {
		return err
	} else {
		privateTarget := reminderPrivateFallbackTarget(item)
		if privateErr := r.sendDiagnosticNotice(ctx, privateTarget, reminderDiagnosticPluginID(item), notice); privateErr != nil {
			return errors.Join(err, privateErr)
		}
		return nil
	}
}

func reminderFailureNotice(item Reminder, cause error) string {
	nextAttempt := reminderLocalTime(item, item.TriggerAt).Format("2006-01-02 15:04:05")
	if reminderIsRecurring(item) {
		// 周期订阅攒够连续失败次数才会走到这里，措辞照实说「连续 N 次」，
		// 不然「本次执行失败」会让人以为刚坏，其实已经坏了几个周期。
		label := recurringSubscriptionKindLabel(item)
		if strings.TrimSpace(item.PendingDelivery) != "" {
			return fmt.Sprintf("%s结果连续 %d 次发送失败，结果已保留。将在 %s 自动重试发送。", label, item.ConsecutiveFailures, nextAttempt)
		}
		return fmt.Sprintf("%s连续 %d 次执行失败：%s 将在 %s 自动重试。", label, item.ConsecutiveFailures, publicTaskErrorMessage(cause), nextAttempt)
	}
	if item.RunQuery && strings.TrimSpace(item.PendingDelivery) == "" {
		// 还没跑出结果就失败了，不是发不出去。
		return fmt.Sprintf("提醒 %s 到点执行失败：%s 将在 %s 自动重试（连续失败 %d 次）。", item.ID, publicTaskErrorMessage(cause), nextAttempt, item.ConsecutiveFailures)
	}
	return fmt.Sprintf("提醒 %s 本次发送失败，将在 %s 自动重试（连续失败 %d 次）。", item.ID, nextAttempt, item.ConsecutiveFailures)
}

func (r *Runtime) recordReminderRetry(item Reminder, cause error, noticeErr error) {
	r.recordReminderRetryAttempt(item, cause, noticeErr, true)
}

func (r *Runtime) recordReminderRetryAttempt(item Reminder, cause error, noticeErr error, noticeAttempted bool) {
	detail := cause.Error()
	if noticeErr != nil {
		detail += "\n失败通知发送失败：" + noticeErr.Error()
		log.Printf("diana reminder failure notice could not be delivered: id=%s: %v", item.ID, noticeErr)
	}
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	target := firstNonEmpty(strings.TrimSpace(item.GroupID), strings.TrimSpace(item.UserID))
	logCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, applog.Entry{
		Kind:    applog.KindError,
		Level:   applog.LevelError,
		Action:  "reminder_retry_scheduled",
		Message: "提醒或订阅执行失败，已安排自动重试",
		Detail:  detail,
		Actor:   item.OwnerID,
		Target:  target,
		Metadata: map[string]any{
			"reminder_id":          item.ID,
			"reminder_kind":        item.Kind,
			"group_id":             item.GroupID,
			"user_id":              item.UserID,
			"next_retry_at":        item.TriggerAt,
			"consecutive_failures": item.ConsecutiveFailures,
			"pending_delivery":     strings.TrimSpace(item.PendingDelivery) != "",
			"notice_attempted":     noticeAttempted,
			"notice_delivered":     noticeAttempted && noticeErr == nil,
			"failure_stage":        item.LastFailureStage,
			"error_fingerprint":    item.LastErrorFingerprint,
		},
	})
}

// missedReminderGrace 是一次性提醒晚到多久算「错过」：超过它就不再当成准点提醒发，
// 改成注明原定时间的「错过的提醒」。12 小时足够盖住短暂的断线和几轮发送重试，又能
// 挡住「今早的闹钟到晚上才响」和停机几天后成批补发。
const missedReminderGrace = 12 * time.Hour

// missedReminderLateness 返回一次性提醒的原定时间和到 now 为止晚了多久。
func missedReminderLateness(item Reminder, now time.Time) (time.Time, time.Duration) {
	due := item.OriginalTriggerAt
	if due.IsZero() {
		due = item.TriggerAt
	}
	return due, now.Sub(due)
}

// formatReminderLateness 把迟到时长写成「约 13 小时」「约 3 天」。
func formatReminderLateness(late time.Duration) string {
	if late < 48*time.Hour {
		return fmt.Sprintf("约 %d 小时", int(late.Hours()))
	}
	return fmt.Sprintf("约 %d 天", int(late.Hours()/24))
}
