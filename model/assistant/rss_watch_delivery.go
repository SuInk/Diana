package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Persist successful targets so a retry after one platform fails does not
// resend the same update to all the other subscribers.
func (r *Runtime) sendRSSWatchTargets(ctx context.Context, item Reminder, message string) error {
	completed := make(map[string]bool, len(item.PendingDeliveredTargets))
	for _, key := range item.PendingDeliveredTargets {
		completed[key] = true
	}
	var failures []error
	ctx = withSubscriptionPush(ctx, subscriptionPushRSSWatch)
	for _, target := range repositoryWatchDeliveryTargets(item) {
		key := messageEventDeliveryKey(target)
		if completed[key] {
			continue
		}
		if err := r.sendSubscriberNotice(withDeliveryProgress(ctx, r.rssWatchDeliveryProgress(item, key)), target, message); err != nil {
			if errors.Is(err, ErrDeliveryTargetDisabled) {
				// 机器人停用是长期状态，重试不会好。跳过这个目标，别让它把整条
				// 订阅拖成「连续失败」——重新启用之后下一轮自然会投。
				continue
			}
			if !outboundDeliveryOutcomeUnconfirmed(err) {
				failures = append(failures, err)
				continue
			}
		}
		completed[key] = true
		if r.reminders == nil {
			continue
		}
		_, err := r.mutateRSSWatch(item.OwnerID, item.ID, func(saved *Reminder) error {
			saved.PendingDeliveredTargets = append(saved.PendingDeliveredTargets, key)
			return nil
		})
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
	}
	return errors.Join(failures...)
}

// rssWatchDeliveryProgress 让这个目标的补投跳过上一轮已经送达的分段。分段进度和
// 目标进度存在同一个列表里，写成「目标键#分段键」；新内容入库时整表清空。
func (r *Runtime) rssWatchDeliveryProgress(item Reminder, targetKey string) *deliveryProgress {
	prefix := targetKey + "#"
	var done []string
	for _, key := range item.PendingDeliveredTargets {
		if step, ok := strings.CutPrefix(key, prefix); ok {
			done = append(done, step)
		}
	}
	return newDeliveryProgress(done, func(step string) error {
		if r.reminders == nil {
			return nil
		}
		_, err := r.mutateRSSWatch(item.OwnerID, item.ID, func(saved *Reminder) error {
			saved.PendingDeliveredTargets = append(saved.PendingDeliveredTargets, prefix+step)
			return nil
		})
		return err
	})
}

// rssWatchMaxDeliveryAttempts 是同一份推送最多投几次。三次都发不出去多半是内容本身
// 被平台拒收，再补投只会卡住这条订阅：有待投内容时不会去抓新条目。
const rssWatchMaxDeliveryAttempts = 3

// dropRSSWatchPendingAfterMaxAttempts 在一轮失败后给待投内容记一次失败，到上限就丢弃，
// 下一轮照常抓新条目。游标在内容入库时已经推进过，丢弃不会让同一条再被抓出来。
// 连续失败次数和错误照留，失败告警照常按阈值报。
func dropRSSWatchPendingAfterMaxAttempts(item *Reminder) {
	if !reminderIsRSSWatch(*item) || strings.TrimSpace(item.PendingDelivery) == "" {
		return
	}
	item.PendingDeliveryAttempts++
	if item.PendingDeliveryAttempts < rssWatchMaxDeliveryAttempts {
		return
	}
	log.Printf("diana rss_watch %s pending delivery dropped after %d failed attempts: %s", item.ID, item.PendingDeliveryAttempts, item.LastError)
	item.LastError = fmt.Sprintf("推送连续 %d 次发送失败，已放弃这一条：%s", item.PendingDeliveryAttempts, item.LastError)
	item.PendingDelivery = ""
	item.PendingDeliveredTargets = nil
	item.PendingDeliveryAttempts = 0
	item.PendingSince = time.Time{}
}

// rssWatchSeenItemLimit 是每个来源记住的已处理条目数，远大于单轮能抓到的条数。
const rssWatchSeenItemLimit = 100

// unseenRSSWatchItems 去掉已经处理过的条目。
func unseenRSSWatchItems(items []rssWatchItem, seen []string) []rssWatchItem {
	if len(seen) == 0 || len(items) == 0 {
		return items
	}
	known := make(map[string]bool, len(seen))
	for _, id := range seen {
		known[id] = true
	}
	out := make([]rssWatchItem, 0, len(items))
	for _, item := range items {
		if item.ID == "" || !known[item.ID] {
			out = append(out, item)
		}
	}
	return out
}

// rememberRSSWatchItems 把这轮看过的条目（含游标那条）记进已处理列表，超出上限丢最旧的。
func rememberRSSWatchItems(seen []string, items []rssWatchItem, snapshotID string) []string {
	out := slices.Clone(seen)
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" || slices.Contains(out, id) {
			return
		}
		out = append(out, id)
	}
	for _, item := range items {
		add(item.ID)
	}
	add(snapshotID)
	if len(out) > rssWatchSeenItemLimit {
		out = out[len(out)-rssWatchSeenItemLimit:]
	}
	return out
}

// latestRSSPublishedAt 取这批条目里最晚的发布时间。排第一的不一定最晚：FxTwitter 的转推
// 排在前面，时间却是原帖的。
func latestRSSPublishedAt(items []rssWatchItem) time.Time {
	var latest time.Time
	for _, item := range items {
		if item.PublishedAt.After(latest) {
			latest = item.PublishedAt
		}
	}
	return latest
}

// rssWatchProgressTime 是这个来源已经处理到的时间。游标那条不在时间线里时，靠它分新旧，
// 所以只进不退：2026-12-23 生产里一条转推带着原帖 2012 年的时间把它拖了回去，下一次换成
// 不含转推的来源，两周前的旧帖全被当成新的推了出来。
//
// 已经被拖回去的 X 订阅按处理过的推文 ID 找回来（ID 里带发布时间）。源站写错的未来时间
// 按现在算，免得之后的新内容都被当成旧的。
func rssWatchProgressTime(source ReminderFeedSource, now time.Time) time.Time {
	progress := source.LastPublishedAt
	if defaultTwitterFeedHandle(source.FeedURL) != "" {
		for _, id := range append(slices.Clone(source.SeenItemIDs), source.LastItemID) {
			if posted := xSnowflakeTime(id); posted.After(progress) {
				progress = posted
			}
		}
	}
	if progress.After(now) {
		return now.UTC()
	}
	return progress
}

// xSnowflakeTime 取推文 ID 里的发布时间，认不出返回零值。
func xSnowflakeTime(id string) time.Time {
	value, err := strconv.ParseInt(strings.TrimSpace(id), 10, 64)
	// 2010-11 之前的 ID 是顺序号，不带时间。
	if err != nil || value < 1<<40 {
		return time.Time{}
	}
	return time.UnixMilli(value>>22 + 1288834974657).UTC()
}
