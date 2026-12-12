// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
)

// 历史图片描述队列。
//
// 以前是「每张图起一个 goroutine，各自先起 90 秒倒计时，再去抢容量 1 的信号量」。
// 线上一条 B 站视频分享带 8～21 张图（封面 + 关键帧），它们同时入队、同时开始倒计时，
// 单并发一张 9 秒左右，90 秒只够前七八张，后面的在同一秒一起超时；10 分钟后重试
// 又整批挤一遍，同一条消息能超时 37 次。再加上后台描述只在整个 bot 完全空闲时才跑，
// 群里有人说话它就一直排着，倒计时照样在走。
//
// 现在改成一条有序队列加一个 worker：
//   - 排队不计时，识图调用只受模型请求的单次上限约束；队列长度由 historyImageDescriptionQueueLimit 兜底。
//   - 任务按入队顺序一张一张做，一条消息的所有图（包括全部视频关键帧）排在一起。
//   - 普通任务仍然让路给前台：有回复在处理时不开工，新消息进来会打断正在跑的普通任务，
//     被打断的任务放回队首重新开始，不算失败，也不沿用旧的计时。
//   - 前台真正依赖的图（用户在问的那张）走加急：插到队首、不等空闲、不会被打断，
//     前台用 awaitHistoryImageDescriptions 有限时地等它做完。不加急的话前台一等，
//     后台就因为「前台忙」永远不开工，两边互相等死。
//   - 加急任务最多 historyImageDescriptionUrgentConcurrency 张同时做：用户一口气发了
//     三四张图再问，一张张排着做，后面那张要等前面全部做完，前台等的预算大半耗在
//     排队上。普通任务仍是单线、只在没有加急任务在跑时开工，规则不变。
//   - 失败 historyImageDescriptionMaxFailures 次后自动路径不再重试；模型或用户真的
//     读这张图时（explicit/加急）还会再试。
//   - 上游整体不可用（限流、并发超限、503）不算这张图的失败：整个队列暂停
//     imageDescribeOutageHold，图放回队尾等恢复后再做；暂停期间新来的加急请求也只排队、
//     不让前台干等。生产 12-10 19:53 Kimi 并发名额被占满时，三张图各被加急路径在半分钟
//     里连打三四次，全部记成「放弃」，之后再也不会自动补描述。

const (
	// historyImageDescriptionMaxFailures 之后自动路径放弃这张图。
	historyImageDescriptionMaxFailures = 3
	// historyImageDescriptionFailureLimit 限制失败记录的条数，放弃过的图不能无限攒。
	historyImageDescriptionFailureLimit = 4096
	// replyImageDescriptionWait 是前台为「用户正在问的图」等描述的上限。
	// 单张识图中位数 9 秒左右；等不完的继续在后台做，这一轮就按现有摘要回答。
	replyImageDescriptionWait = 45 * time.Second
	// replyImageDescriptionMaxImages 限制前台一次最多等几张，多的只入队不等。
	replyImageDescriptionMaxImages = 24
	// recentSenderImageWindow：同一个人先发图、隔一会儿再单独发文字来问，
	// 这段时间内他发的图算作这句话的依赖。
	recentSenderImageWindow = 3 * time.Minute
	// recentSenderImageMessages 最多回看这个人最近几条带图消息。
	recentSenderImageMessages = 2
	// historyImageDescriptionUrgentConcurrency 是加急识图同时进行的上限。
	historyImageDescriptionUrgentConcurrency = 3
)

type historyImageDescJob struct {
	hash       string
	source     string
	event      MessageEvent
	indexEvent MessageEvent
	explicit   bool
	urgent     bool
	// sticker 表示平台标成了表情包：识图改用表情包标注提示词，顺带存下检索标签。
	// 入队时削掉了片段元数据，只能在这里记住。
	sticker   bool
	done      chan struct{}
	cancel    context.CancelFunc
	preempted bool
	// running 表示任务已经取出在做；countedUrgent 表示它占着加急并发名额
	//（取出时是加急）。普通任务跑到一半被升成加急时不改名额，只是不再被打断。
	running       bool
	countedUrgent bool
}

type historyImageDescFailure struct {
	count   int
	retryAt time.Time
}

// enqueueHistoryImageDescriptions fills the durable summary layer away from
// the visible reply path. Content hashes deduplicate identical images across
// messages and the bounded queue prevents image bursts from creating an
// unbounded background workload.
func (r *Runtime) enqueueHistoryImageDescriptions(event MessageEvent) {
	// 自动路径只补近期图片。重连回填会把很久以前的消息重放一遍，每条都排一次
	// 识图，等于拿单并发去补一整个库——按当前速度是几十小时起步，而这些老图
	// 绝大多数没人再提起。真被引用时会走 enqueueHistoryImageDescriptionsNow。
	if r == nil || !r.effectiveConfigForEvent(event).backgroundImageDescriptionEnabled() || !withinHistoryImageDescriptionWindow(event, time.Now()) {
		return
	}
	r.enqueueHistoryImageDescriptionsWithPolicy(event, false, false)
}

// historyImageDescriptionsGivenUp 报告这条消息里的图是否都已经失败到自动路径放弃。
func (r *Runtime) historyImageDescriptionsGivenUp(event MessageEvent) bool {
	r.historyImageDescMu.Lock()
	defer r.historyImageDescMu.Unlock()
	found := false
	for _, segment := range event.Segments {
		if !historyDescribableImageSegment(segment) {
			continue
		}
		hash, ok := imageSegmentContentSHA256(segment)
		if !ok {
			continue
		}
		found = true
		if r.historyImageDescFailed[hash].count < historyImageDescriptionMaxFailures {
			return false
		}
	}
	return found
}

// enqueueHistoryImageDescriptionsNow 不看时间，用于用户/模型真的在读这张图的路径。
func (r *Runtime) enqueueHistoryImageDescriptionsNow(event MessageEvent) {
	r.enqueueHistoryImageDescriptionsWithPolicy(event, true, false)
}

// awaitHistoryImageDescriptions 把前台依赖的图加急入队，并在 ctx 内等它们描述完。
// 返回时没做完的图继续留在队列里，之后的轮次能直接读到缓存。
func (r *Runtime) awaitHistoryImageDescriptions(ctx context.Context, events ...MessageEvent) {
	if r == nil || len(events) == 0 {
		return
	}
	var pending []chan struct{}
	for _, event := range events {
		pending = append(pending, r.enqueueHistoryImageDescriptionsWithPolicy(event, true, true)...)
		if len(pending) >= replyImageDescriptionMaxImages {
			pending = pending[:replyImageDescriptionMaxImages]
			break
		}
	}
	for _, done := range pending {
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
	}
}

// enqueueHistoryImageDescriptionsWithPolicy 返回本次入队（或已在队中）的任务的完成信号。
func (r *Runtime) enqueueHistoryImageDescriptionsWithPolicy(event MessageEvent, explicit, urgent bool) []chan struct{} {
	if r == nil || r.recallImageDescriptionStore() == nil {
		return nil
	}
	var pending []chan struct{}
	for _, sourceEvent := range historyImageDescriptionEvents(event) {
		for _, segment := range sourceEvent.Segments {
			if !historyDescribableImageSegment(segment) || strings.EqualFold(strings.TrimSpace(segment.Data[imageUnavailableKey]), "true") {
				continue
			}
			if strings.TrimSpace(segment.Data[recallImageDescriptionKey]) != "" {
				continue
			}
			hash, ok := imageSegmentContentSHA256(segment)
			if !ok {
				continue
			}
			// 排队的任务不能攥着图片本体：削成「哈希 + 本地路径」再入队（见 history_image_queue.go）。
			source, retained := queuedImageSourceRetained(segment)
			if !retained {
				continue
			}
			_, sticker := StickerSegmentLabel(segment)
			jobEvent := historyImageDescriptionQueueEvent(sourceEvent)
			jobEvent.Segments = []MessageSegment{stripImageSegmentForQueue(segment)}
			job := &historyImageDescJob{
				hash:       hash,
				source:     source,
				event:      jobEvent,
				indexEvent: historyImageDescriptionQueueEvent(sourceEvent),
				explicit:   explicit,
				urgent:     urgent,
				sticker:    sticker,
				done:       make(chan struct{}),
			}
			if done := r.pushHistoryImageDescriptionJob(job); done != nil {
				pending = append(pending, done)
			}
		}
	}
	return pending
}

// pushHistoryImageDescriptionJob 把任务放进队列；同一张图已在队中时合并，
// 需要加急就把已有任务提到前面。返回 nil 表示这张图不需要再做。
func (r *Runtime) pushHistoryImageDescriptionJob(job *historyImageDescJob) chan struct{} {
	now := time.Now()
	r.historyImageDescMu.Lock()
	if r.historyImageDescJobs == nil {
		r.historyImageDescJobs = map[string]*historyImageDescJob{}
	}
	if r.historyImageDescReady == nil {
		r.historyImageDescReady = map[string]struct{}{}
	}
	if r.historyImageDescFailed == nil {
		r.historyImageDescFailed = map[string]historyImageDescFailure{}
	}
	if _, ready := r.historyImageDescReady[job.hash]; ready {
		r.historyImageDescMu.Unlock()
		return nil
	}
	// 上游不可用期间加急也做不成：照常排队等恢复，但不让前台等它。
	// 返回 nil 告诉调用方别等；任务本身仍留在队里。
	demoted := job.urgent && now.Before(r.historyImageDescOutageUntil)
	if demoted {
		job.urgent = false
		job.explicit = true
	}
	if existing := r.historyImageDescJobs[job.hash]; existing != nil {
		var preempt context.CancelFunc
		existing.sticker = existing.sticker || job.sticker
		if job.urgent && !existing.urgent {
			existing.urgent = true
			existing.explicit = true
			if !existing.running {
				r.removeQueuedHistoryImageDescriptionJobLocked(existing)
				r.insertHistoryImageDescriptionJobLocked(existing)
			}
		} else if job.explicit {
			existing.explicit = true
		}
		if job.urgent {
			preempt = r.preemptRunningHistoryImageDescriptionLocked()
		}
		done := existing.done
		r.historyImageDescMu.Unlock()
		if preempt != nil {
			preempt()
		}
		r.wakeHistoryImageDescriptionWorker()
		if demoted {
			return nil
		}
		return done
	}
	if failure, failed := r.historyImageDescFailed[job.hash]; failed && !job.urgent && !demoted {
		if failure.retryAt.After(now) || (failure.count >= historyImageDescriptionMaxFailures && !job.explicit) {
			r.historyImageDescMu.Unlock()
			return nil
		}
	}
	if !job.urgent && len(r.historyImageDescJobs) >= historyImageDescriptionQueueLimit {
		r.historyImageDescMu.Unlock()
		return nil
	}
	r.historyImageDescJobs[job.hash] = job
	r.insertHistoryImageDescriptionJobLocked(job)
	var preempt context.CancelFunc
	if job.urgent {
		preempt = r.preemptRunningHistoryImageDescriptionLocked()
	}
	start := !r.historyImageDescWorker
	r.historyImageDescWorker = true
	r.historyImageDescMu.Unlock()
	if preempt != nil {
		preempt()
	}
	if start {
		go func() {
			defer recoverGoroutinePanic("recallImageContext.historyImageDescriptionWorker")
			r.historyImageDescriptionWorker()
		}()
	} else {
		r.wakeHistoryImageDescriptionWorker()
	}
	if demoted {
		return nil
	}
	return job.done
}

// insertHistoryImageDescriptionJobLocked 加急任务排在已有加急任务之后、普通任务之前，
// 普通任务排在末尾。
func (r *Runtime) insertHistoryImageDescriptionJobLocked(job *historyImageDescJob) {
	if !job.urgent {
		r.historyImageDescQueue = append(r.historyImageDescQueue, job)
		return
	}
	position := 0
	for position < len(r.historyImageDescQueue) && r.historyImageDescQueue[position].urgent {
		position++
	}
	r.historyImageDescQueue = append(r.historyImageDescQueue, nil)
	copy(r.historyImageDescQueue[position+1:], r.historyImageDescQueue[position:])
	r.historyImageDescQueue[position] = job
}

func (r *Runtime) removeQueuedHistoryImageDescriptionJobLocked(job *historyImageDescJob) {
	for index, queued := range r.historyImageDescQueue {
		if queued == job {
			r.historyImageDescQueue = append(r.historyImageDescQueue[:index], r.historyImageDescQueue[index+1:]...)
			return
		}
	}
}

// preemptRunningHistoryImageDescriptionLocked 标记正在跑的普通任务为被打断，
// 返回它的取消函数，由调用方在锁外调用。
func (r *Runtime) preemptRunningHistoryImageDescriptionLocked() context.CancelFunc {
	running := r.historyImageDescRunning
	if running == nil || running.urgent {
		return nil
	}
	// 刚取出、还没拿到取消函数的任务也要标记，runHistoryImageDescriptionJob 开工前会看这个标记。
	running.preempted = true
	if running.cancel == nil {
		return nil
	}
	cancel := running.cancel
	running.cancel = nil
	return cancel
}

func (r *Runtime) wakeHistoryImageDescriptionWorker() {
	r.historyImageDescMu.Lock()
	wake := r.historyImageDescWake
	if wake == nil {
		wake = make(chan struct{}, 1)
		r.historyImageDescWake = wake
	}
	r.historyImageDescMu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (r *Runtime) historyImageDescriptionBaseContext() context.Context {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.runCtx != nil {
		return r.runCtx
	}
	return context.Background()
}

// historyImageDescriptionBackoffValue 为负时表示不退避（测试用）。
func (r *Runtime) historyImageDescriptionBackoffValue() time.Duration {
	switch {
	case r.historyImageDescBackoff > 0:
		return r.historyImageDescBackoff
	case r.historyImageDescBackoff < 0:
		return 0
	}
	return historyImageDescriptionRetryBackoff
}

func (r *Runtime) historyImageDescriptionWorker() {
	for {
		job := r.nextHistoryImageDescriptionJob()
		if job == nil {
			return
		}
		if job.countedUrgent {
			// 加急任务各起一个 goroutine，worker 接着去取下一个，凑满并发上限。
			go func() {
				defer recoverGoroutinePanic("recallImageContext.historyImageDescriptionUrgentJob")
				r.runHistoryImageDescriptionJob(job)
			}()
			continue
		}
		r.runHistoryImageDescriptionJob(job)
	}
}

// nextHistoryImageDescriptionJob 取下一个可以开工的任务。加急任务不等空闲，名额满了
// 就等其中一个做完；普通任务要等前台、加急任务和其他普通任务都空下来。队列空了
// worker 退出，下次入队再起。
func (r *Runtime) nextHistoryImageDescriptionJob() *historyImageDescJob {
	base := r.historyImageDescriptionBaseContext()
	ticker := time.NewTicker(historyImageDescriptionIdlePoll)
	defer ticker.Stop()
	for {
		r.historyImageDescMu.Lock()
		if r.historyImageDescWake == nil {
			r.historyImageDescWake = make(chan struct{}, 1)
		}
		wake := r.historyImageDescWake
		if len(r.historyImageDescQueue) == 0 || base.Err() != nil {
			r.historyImageDescWorker = false
			r.historyImageDescMu.Unlock()
			return nil
		}
		head := r.historyImageDescQueue[0]
		if time.Now().Before(r.historyImageDescOutageUntil) {
			// 上游不可用：谁都不开工，空闲轮询到点再看。
			head = nil
		}
		if head != nil && head.urgent && r.historyImageDescUrgentRunning < historyImageDescriptionUrgentConcurrency {
			r.historyImageDescQueue = r.historyImageDescQueue[1:]
			r.historyImageDescUrgentRunning++
			head.running, head.countedUrgent = true, true
			r.historyImageDescMu.Unlock()
			return head
		}
		if head != nil && !head.urgent && r.historyImageDescRunning == nil && r.historyImageDescUrgentRunning == 0 &&
			r.historyImageDescFront == 0 && r.activeCount() == 0 {
			r.historyImageDescQueue = r.historyImageDescQueue[1:]
			r.historyImageDescRunning = head
			head.running = true
			r.historyImageDescMu.Unlock()
			return head
		}
		r.historyImageDescMu.Unlock()
		select {
		case <-base.Done():
		case <-wake:
		case <-ticker.C:
		}
	}
}

func (r *Runtime) runHistoryImageDescriptionJob(job *historyImageDescJob) {
	base := r.historyImageDescriptionBaseContext()
	// 不另设期限：识图本身受模型请求的单次上限约束，cancel 只用于被前台抢占。
	ctx, cancel := context.WithCancel(base)
	r.historyImageDescMu.Lock()
	job.cancel = cancel
	preempted := job.preempted
	r.historyImageDescMu.Unlock()
	var err error
	if preempted {
		err = context.Canceled
	} else {
		err = r.describeHistoryImageJob(ctx, job)
	}
	cancel()

	r.historyImageDescMu.Lock()
	if job.countedUrgent {
		r.historyImageDescUrgentRunning--
	} else if r.historyImageDescRunning == job {
		r.historyImageDescRunning = nil
	}
	job.running, job.countedUrgent = false, false
	job.cancel = nil
	// 名额空出来了：叫醒 worker 去取排着的下一个。
	defer r.wakeHistoryImageDescriptionWorker()
	if job.preempted && base.Err() == nil {
		// 被新消息打断：放回同类任务的最前面，下次从头开始，不算失败。
		job.preempted = false
		if job.urgent {
			r.insertHistoryImageDescriptionJobLocked(job)
		} else {
			position := 0
			for position < len(r.historyImageDescQueue) && r.historyImageDescQueue[position].urgent {
				position++
			}
			r.historyImageDescQueue = append(r.historyImageDescQueue, nil)
			copy(r.historyImageDescQueue[position+1:], r.historyImageDescQueue[position:])
			r.historyImageDescQueue[position] = job
		}
		r.historyImageDescMu.Unlock()
		return
	}
	if err != nil && base.Err() == nil && isLLMUpstreamOutage(err) {
		// 上游整体不可用不是这张图的问题：不计次，整队暂停一会儿，图放回队尾。
		// 加急的降成普通任务，等它的前台照常按自己的期限收手。
		pauseUntil := time.Now().Add(imageDescribeOutageHold)
		if pauseUntil.After(r.historyImageDescOutageUntil) {
			r.historyImageDescOutageUntil = pauseUntil
		}
		retry := &historyImageDescJob{
			hash: job.hash, source: job.source, event: job.event, indexEvent: job.indexEvent,
			explicit: job.explicit || job.urgent, sticker: job.sticker, done: make(chan struct{}),
		}
		r.historyImageDescJobs[job.hash] = retry
		r.insertHistoryImageDescriptionJobLocked(retry)
		close(job.done)
		r.historyImageDescMu.Unlock()
		log.Printf("diana history image description paused, upstream unavailable: message_id=%s resume_after=%s err=%v", job.event.MessageID, imageDescribeOutageHold, err)
		return
	}
	delete(r.historyImageDescJobs, job.hash)
	failures := 0
	if err != nil && base.Err() == nil {
		failure := r.historyImageDescFailed[job.hash]
		failure.count++
		failure.retryAt = time.Now().Add(r.historyImageDescriptionBackoffValue())
		if len(r.historyImageDescFailed) >= historyImageDescriptionFailureLimit {
			for existing := range r.historyImageDescFailed {
				delete(r.historyImageDescFailed, existing)
				break
			}
		}
		r.historyImageDescFailed[job.hash] = failure
		failures = failure.count
	} else if err == nil {
		delete(r.historyImageDescFailed, job.hash)
	}
	close(job.done)
	r.historyImageDescMu.Unlock()

	if failures > 0 {
		if failures >= historyImageDescriptionMaxFailures {
			log.Printf("diana history image description failed %d times, giving up until explicitly read: message_id=%s err=%v", failures, job.event.MessageID, err)
		} else {
			log.Printf("diana history image description failed: message_id=%s attempt=%d err=%v", job.event.MessageID, failures, err)
		}
	}
}

func (r *Runtime) describeHistoryImageJob(ctx context.Context, job *historyImageDescJob) error {
	cfg := r.effectiveConfigForEvent(job.event)
	if !job.explicit && !cfg.backgroundImageDescriptionEnabled() {
		return nil
	}
	store := r.recallImageDescriptionStore()
	if store == nil {
		return fmt.Errorf("image description store is not configured")
	}
	record, found, err := loadImageDescription(ctx, store, job.hash, func() bool { return imageSourceIsGIF(job.source) })
	if err != nil {
		return err
	}
	tagSticker := r.historyImageJobTagsSticker(job)
	if found && strings.TrimSpace(record.Description) != "" {
		// 表情包早有通用描述却没标注过（开插件之前收的，或先当普通图识过）：补一次
		// 表情包标注，聊天记录里才写得出简介，不再搬两三百字的画面描述。通用描述不动。
		if tagSticker && r.stickerGist(ctx, job.hash) == "" {
			annotation, err := r.describeStickerImage(ctx, job.event, job.source, job.hash)
			if err != nil {
				return err
			}
			gist, tags, category := parseStickerAnnotation(annotation)
			r.saveStickerTags(job.hash, compactRecallImageDescription(gist), tags, category)
		}
		r.markHistoryImageDescriptionReady(job.hash)
		// 描述早就生成过（同一张表情包、或升级前留下的记录），但这条消息的
		// 检索文本可能还是空的：顺手补上，老历史才搜得到。
		r.refreshMessageImageSearchText(ctx, job.indexEvent)
		return nil
	}
	var description string
	var tags []string
	var category string
	if tagSticker {
		var annotation string
		annotation, err = r.describeStickerImage(ctx, job.event, job.source, job.hash)
		description, tags, category = parseStickerAnnotation(annotation)
	} else {
		description, err = r.describeRecallImage(ctx, job.event, job.source)
	}
	if err != nil {
		return err
	}
	if err := store.SaveImageDescription(ctx, ImageDescriptionRecord{
		ContentSHA256:   job.hash,
		Description:     compactRecallImageDescription(description),
		SourceSession:   sessionKey(job.event),
		SourceMessageID: job.event.MessageID,
		Source:          "vision",
		Version:         recallImageDescriptionVersion,
	}); err != nil {
		return err
	}
	if tagSticker {
		r.saveStickerTags(job.hash, compactRecallImageDescription(description), tags, category)
	}
	r.markHistoryImageDescriptionReady(job.hash)
	r.refreshMessageImageSearchText(ctx, job.indexEvent)
	return nil
}

// historyImageJobTagsSticker 决定这张图按表情包标注：平台标成表情包、存得下标签、
// 这个会话开着表情包插件。普通图片仍走通用描述，要的是客观细节而不是检索词。
func (r *Runtime) historyImageJobTagsSticker(job *historyImageDescJob) bool {
	r.historyImageDescMu.Lock()
	sticker := job.sticker
	r.historyImageDescMu.Unlock()
	if !sticker || r.stickerTagStore() == nil {
		return false
	}
	_, _, enabled := r.pluginWithSettingsForEvent(stickerPluginID, job.event)
	return enabled
}

// beginHistoryImageDescriptionForeground 让普通描述任务让路给可见回复；加急任务
// 正是这次回复在等的，不打断。
func (r *Runtime) beginHistoryImageDescriptionForeground() {
	if r == nil {
		return
	}
	r.historyImageDescMu.Lock()
	r.historyImageDescFront++
	preempt := r.preemptRunningHistoryImageDescriptionLocked()
	r.historyImageDescMu.Unlock()
	if preempt != nil {
		preempt()
	}
}

func (r *Runtime) endHistoryImageDescriptionForeground() {
	if r == nil {
		return
	}
	r.historyImageDescMu.Lock()
	if r.historyImageDescFront > 0 {
		r.historyImageDescFront--
	}
	r.historyImageDescMu.Unlock()
	r.wakeHistoryImageDescriptionWorker()
}
