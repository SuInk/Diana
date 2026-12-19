// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// queueVisionProvider 按调用顺序执行 behave，并记录最大并发数。
type queueVisionProvider struct {
	mu        sync.Mutex
	calls     int
	running   int
	maxActive int
	behave    func(ctx context.Context, call int) error
}

func (p *queueVisionProvider) Generate(ctx context.Context, _ llm.GenerateRequest) (*llm.GenerateResponse, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.running++
	if p.running > p.maxActive {
		p.maxActive = p.running
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.running--
		p.mu.Unlock()
	}()
	if p.behave != nil {
		if err := p.behave(ctx, call); err != nil {
			return nil, err
		}
	}
	return &llm.GenerateResponse{Text: fmt.Sprintf("第 %d 次识图的描述", call)}, nil
}

func (p *queueVisionProvider) snapshot() (calls, maxActive int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls, p.maxActive
}

// newQueueTestRuntime 的 backoff 传负数表示失败后立即可重试。
func newQueueTestRuntime(t *testing.T, provider *queueVisionProvider, timeout, backoff time.Duration) (*Runtime, *recallImageTestStore) {
	t.Helper()
	store := newRecallImageTestStore()
	// 识图队列不再另设总期限，每次识图请求按单次模型请求上限计时。
	// 队列测试测的是后台描述本身，按「图片描述：总是」跑（默认按需时普通任务不入队）。
	runtime := NewRuntime(BotConfig{BotAccount: "bot", ModelRequestTimeout: timeout, AutoImageDescription: boolPointer(true)}, nilChannel{}, NewPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	runtime.historyImageDescBackoff = backoff
	return runtime, store
}

// multiImageEvent 模拟一条带封面和若干视频关键帧的消息；各帧内容哈希不同。
func multiImageEvent(t *testing.T, messageID string, frames int) (MessageEvent, []string) {
	t.Helper()
	imagePath, _ := writeRecallImageFixture(t)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-1", UserID: "user-1", MessageID: messageID, Time: time.Now().Unix()}
	var hashes []string
	for index := 0; index < frames; index++ {
		hash := fmt.Sprintf("%064x", index+1)
		data := map[string]string{"cached_file": imagePath, imageContentSHA256Key: hash}
		if index > 0 {
			data["source_type"] = "video_frame"
		}
		event.Segments = append(event.Segments, MessageSegment{Type: "image", Data: data})
		hashes = append(hashes, hash)
	}
	return event, hashes
}

func describedCount(store *recallImageTestStore, hashes []string) int {
	store.mu.Lock()
	defer store.mu.Unlock()
	count := 0
	for _, hash := range hashes {
		if store.descriptions[hash].Description != "" {
			count++
		}
	}
	return count
}

// 线上那次的主因：排队时间被算进了识图超时。前台忙得比超时还久，图也不该超时。
func TestHistoryImageDescriptionTimeoutExcludesQueueWait(t *testing.T) {
	// Check the timer's start directly instead of requiring a model call to
	// finish within 200ms under race instrumentation and machine contention.
	const timeout = time.Hour
	var releasedAt atomic.Int64
	provider := &queueVisionProvider{behave: func(ctx context.Context, _ int) error {
		deadline, ok := ctx.Deadline()
		released := releasedAt.Load()
		if !ok || released == 0 || deadline.Add(-timeout).Before(time.Unix(0, released)) {
			return fmt.Errorf("description timeout started before foreground work finished")
		}
		return nil
	}}
	runtime, store := newQueueTestRuntime(t, provider, timeout, time.Hour)
	event, hashes := multiImageEvent(t, "waits-long", 1)

	runtime.incActive(1)
	runtime.enqueueHistoryImageDescriptions(event)
	time.Sleep(600 * time.Millisecond)
	if calls, _ := provider.snapshot(); calls != 0 {
		t.Fatalf("background description ran while a reply was active: calls=%d", calls)
	}
	releasedAt.Store(time.Now().UnixNano())
	runtime.incActive(-1)
	waitForCondition(t, 5*time.Second, func() bool { return describedCount(store, hashes) == 1 })
}

// 一条消息的全部图（含每一帧）都要描述，而且一张一张来，不因为排在后面就超时。
// 不靠「单次耗时 < 超时 < 总耗时」的墙钟余量判定：那样在 -race 下偶尔一次调用被拖过
// 超时就进退避，测试随机挂。改为直接检查每次调用的超时起点——第 k 次的计时必须
// 晚于第 k-1 次返回；若排队时间被算进超时，各帧的起点都是入队时刻，这里必挂。
func TestHistoryImageDescriptionDescribesEveryFrameSerially(t *testing.T) {
	const timeout = time.Hour
	var (
		mu        sync.Mutex
		lastEnd   time.Time
		badTimers []string
	)
	provider := &queueVisionProvider{behave: func(ctx context.Context, call int) error {
		deadline, ok := ctx.Deadline()
		mu.Lock()
		if !ok {
			badTimers = append(badTimers, fmt.Sprintf("call %d has no deadline", call))
		} else if timerStart := deadline.Add(-timeout); timerStart.Before(lastEnd) {
			badTimers = append(badTimers, fmt.Sprintf("call %d timer started %s before previous call returned", call, lastEnd.Sub(timerStart)))
		}
		mu.Unlock()
		// 留一小段重叠窗口，若有并发执行 maxActive 能看出来。
		time.Sleep(5 * time.Millisecond)
		mu.Lock()
		lastEnd = time.Now()
		mu.Unlock()
		return nil
	}}
	runtime, store := newQueueTestRuntime(t, provider, timeout, time.Hour)
	event, hashes := multiImageEvent(t, "video-with-frames", 12)

	runtime.enqueueHistoryImageDescriptions(event)
	waitForCondition(t, 5*time.Second, func() bool { return describedCount(store, hashes) == len(hashes) })
	calls, maxActive := provider.snapshot()
	if calls != len(hashes) || maxActive != 1 {
		t.Fatalf("calls=%d maxActive=%d, want %d serial calls", calls, maxActive, len(hashes))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(badTimers) > 0 {
		t.Fatalf("description timeout counted queue wait: %s", strings.Join(badTimers, "; "))
	}
}

// 新消息打断正在跑的后台识图：放回队首重来，不算失败，也不进重试退避。
func TestHistoryImageDescriptionPreemptionIsNotFailure(t *testing.T) {
	started := make(chan struct{}, 4)
	provider := &queueVisionProvider{behave: func(ctx context.Context, call int) error {
		started <- struct{}{}
		if call == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	runtime, store := newQueueTestRuntime(t, provider, 5*time.Second, time.Hour)
	event, hashes := multiImageEvent(t, "preempted", 1)

	runtime.enqueueHistoryImageDescriptions(event)
	<-started
	runtime.beginHistoryImageDescriptionForeground()
	time.Sleep(100 * time.Millisecond)
	if describedCount(store, hashes) != 0 {
		t.Fatal("description finished while foreground was active")
	}
	runtime.endHistoryImageDescriptionForeground()
	waitForCondition(t, 2*time.Second, func() bool { return describedCount(store, hashes) == 1 })
	runtime.historyImageDescMu.Lock()
	failed := len(runtime.historyImageDescFailed)
	runtime.historyImageDescMu.Unlock()
	if failed != 0 {
		t.Fatalf("preemption was recorded as failure: %d", failed)
	}
}

// 连续失败 3 次后自动路径放弃；真被读取（explicit）时还会再试一次。
func TestHistoryImageDescriptionGivesUpAfterMaxFailures(t *testing.T) {
	provider := &queueVisionProvider{behave: func(context.Context, int) error { return errors.New("vision unavailable") }}
	runtime, _ := newQueueTestRuntime(t, provider, time.Second, -1)
	event, hashes := multiImageEvent(t, "always-fails", 1)

	failures := func() int {
		runtime.historyImageDescMu.Lock()
		defer runtime.historyImageDescMu.Unlock()
		return runtime.historyImageDescFailed[hashes[0]].count
	}
	for attempt := 1; attempt <= historyImageDescriptionMaxFailures+2; attempt++ {
		runtime.enqueueHistoryImageDescriptions(event)
		want := min(attempt, historyImageDescriptionMaxFailures)
		waitForCondition(t, 2*time.Second, func() bool { return failures() == want })
		time.Sleep(20 * time.Millisecond)
	}
	if calls, _ := provider.snapshot(); calls != historyImageDescriptionMaxFailures {
		t.Fatalf("automatic retries = %d, want %d", calls, historyImageDescriptionMaxFailures)
	}
	runtime.enqueueHistoryImageDescriptionsNow(event)
	waitForCondition(t, 2*time.Second, func() bool {
		calls, _ := provider.snapshot()
		return calls == historyImageDescriptionMaxFailures+1
	})
}

// 前台等的图加急：bot 正忙、前台还在处理，也照样开工，而且不会被新消息打断。
func TestAwaitHistoryImageDescriptionsRunsWhileForegroundBusy(t *testing.T) {
	release := make(chan struct{})
	provider := &queueVisionProvider{behave: func(ctx context.Context, _ int) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	runtime, store := newQueueTestRuntime(t, provider, 5*time.Second, time.Hour)
	event, hashes := multiImageEvent(t, "user-is-asking", 1)

	runtime.incActive(1)
	defer runtime.incActive(-1)
	runtime.beginHistoryImageDescriptionForeground()
	defer runtime.endHistoryImageDescriptionForeground()

	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		runtime.awaitHistoryImageDescriptions(ctx, event)
	}()
	waitForCondition(t, 2*time.Second, func() bool { calls, _ := provider.snapshot(); return calls == 1 })
	// 另一条消息进来，不能打断正在做的加急任务。
	runtime.beginHistoryImageDescriptionForeground()
	runtime.endHistoryImageDescriptionForeground()
	close(release)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("await did not return after the urgent description finished")
	}
	if describedCount(store, hashes) != 1 {
		t.Fatal("urgent description was not saved")
	}
	if calls, _ := provider.snapshot(); calls != 1 {
		t.Fatalf("urgent job was restarted: calls=%d", calls)
	}
}

// 前台要等的图正在后台排队：提到队首，不排在别的消息后面。
func TestAwaitHistoryImageDescriptionsJumpsTheQueue(t *testing.T) {
	var order []string
	var orderMu sync.Mutex
	provider := &queueVisionProvider{}
	runtime, store := newQueueTestRuntime(t, provider, 5*time.Second, time.Hour)
	backlog, backlogHashes := multiImageEvent(t, "backlog", 6)
	asked, askedHashes := multiImageEvent(t, "asked", 1)
	askedHashes[0] = fmt.Sprintf("%064x", 999)
	asked.Segments[0].Data[imageContentSHA256Key] = askedHashes[0]
	provider.behave = func(context.Context, int) error {
		store.mu.Lock()
		described := len(store.descriptions)
		store.mu.Unlock()
		orderMu.Lock()
		order = append(order, fmt.Sprint(described))
		orderMu.Unlock()
		return nil
	}

	runtime.incActive(1)
	runtime.enqueueHistoryImageDescriptions(backlog)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	runtime.awaitHistoryImageDescriptions(ctx, asked)
	if describedCount(store, askedHashes) != 1 || describedCount(store, backlogHashes) != 0 {
		t.Fatalf("asked image did not jump the busy backlog: asked=%d backlog=%d", describedCount(store, askedHashes), describedCount(store, backlogHashes))
	}
	runtime.incActive(-1)
	waitForCondition(t, 3*time.Second, func() bool { return describedCount(store, backlogHashes) == len(backlogHashes) })
}

// stickerTagQueueStore 在图片描述缓存之外还存表情包标签。
type stickerTagQueueStore struct {
	*recallImageTestStore
	tagMu sync.Mutex
	tags  map[string]StickerTagRecord
}

func (s *stickerTagQueueStore) SaveStickerTags(_ context.Context, record StickerTagRecord) error {
	s.tagMu.Lock()
	defer s.tagMu.Unlock()
	s.tags[record.ContentSHA256] = record
	return nil
}

func (s *stickerTagQueueStore) tagRecord(hash string) (StickerTagRecord, bool) {
	s.tagMu.Lock()
	defer s.tagMu.Unlock()
	record, ok := s.tags[hash]
	return record, ok
}

// promptRecordingVisionProvider 记下每次识图的系统提示词，按提示词回表情包标注或通用描述。
type promptRecordingVisionProvider struct {
	mu      sync.Mutex
	systems []string
}

func (p *promptRecordingVisionProvider) Generate(_ context.Context, request llm.GenerateRequest) (*llm.GenerateResponse, error) {
	system := request.Messages[0].Content
	p.mu.Lock()
	p.systems = append(p.systems, system)
	p.mu.Unlock()
	if strings.Contains(system, promptStickerSystemSpec.Default) {
		return &llm.GenerateResponse{Text: "摊手表示无所谓，带点阴阳怪气。\n标签：无所谓、摊手、阴阳怪气"}, nil
	}
	return &llm.GenerateResponse{Text: "一张白色背景的图片。"}, nil
}

func (p *promptRecordingVisionProvider) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.systems...)
}

func newStickerTagQueueRuntime(t *testing.T, plugins *PluginManager) (*Runtime, *stickerTagQueueStore, *promptRecordingVisionProvider) {
	t.Helper()
	provider := &promptRecordingVisionProvider{}
	store := &stickerTagQueueStore{recallImageTestStore: newRecallImageTestStore(), tags: map[string]StickerTagRecord{}}
	runtime := NewRuntime(BotConfig{BotAccount: "bot", AutoImageDescription: boolPointer(true)}, nilChannel{}, plugins, nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	runtime.SetMessageHistoryStore(store)
	runtime.historyImageDescBackoff = time.Hour
	return runtime, store, provider
}

func stickerQueueEvent(t *testing.T, messageID string, extra map[string]string) (MessageEvent, string) {
	t.Helper()
	imagePath, hash := writeRecallImageFixture(t)
	data := map[string]string{"cached_file": imagePath, imageContentSHA256Key: hash}
	for key, value := range extra {
		data[key] = value
	}
	return MessageEvent{
		Kind: EventKindGroup, ProfileID: "qq", GroupID: "12345", UserID: "23456", MessageID: messageID, Time: time.Now().Unix(),
		Segments: []MessageSegment{{Type: "image", Data: data}},
	}, hash
}

// 收到的表情包在后台识图时就用表情包提示词，描述和检索标签一次存好，
// 不用等 sticker 工具搜到它再识一遍。
func TestHistoryImageDescriptionTagsPlatformSticker(t *testing.T) {
	runtime, store, provider := newStickerTagQueueRuntime(t, NewDefaultPluginManager())
	event, hash := stickerQueueEvent(t, "sticker", map[string]string{"sub_type": "1", "summary": "[动画表情]"})

	runtime.enqueueHistoryImageDescriptions(event)
	waitForCondition(t, 2*time.Second, func() bool { return describedCount(store.recallImageTestStore, []string{hash}) == 1 })

	record, ok := store.tagRecord(hash)
	if !ok || strings.Join(record.Tags, "、") != "无所谓、摊手、阴阳怪气" || record.Version != stickerAnnotationVersion {
		t.Fatalf("sticker tags=%#v ok=%v", record, ok)
	}
	store.mu.Lock()
	description := store.descriptions[hash].Description
	store.mu.Unlock()
	if description != "摊手表示无所谓，带点阴阳怪气。" || record.Gist != description {
		t.Fatalf("description=%q gist=%q, want the annotation without the tag line", description, record.Gist)
	}
	if systems := provider.snapshot(); len(systems) != 1 || !strings.Contains(systems[0], promptStickerSystemSpec.Default) {
		t.Fatalf("vision calls=%q, want one sticker annotation", systems)
	}
}

// 普通图片要的是客观细节，仍走通用描述，不打标签；表情包插件关掉时表情包也照旧。
func TestHistoryImageDescriptionKeepsGenericPromptWithoutSticker(t *testing.T) {
	disabled := NewDefaultPluginManager()
	if _, err := disabled.SetEnabledForProfile(stickerPluginID, "qq", false); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		plugins *PluginManager
		extra   map[string]string
	}{
		{name: "ordinary image", plugins: NewDefaultPluginManager(), extra: map[string]string{"sub_type": "0", "summary": "[图片]"}},
		{name: "sticker plugin disabled", plugins: disabled, extra: map[string]string{"sub_type": "1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runtime, store, provider := newStickerTagQueueRuntime(t, tc.plugins)
			event, hash := stickerQueueEvent(t, "image", tc.extra)

			runtime.enqueueHistoryImageDescriptions(event)
			waitForCondition(t, 2*time.Second, func() bool { return describedCount(store.recallImageTestStore, []string{hash}) == 1 })

			if record, ok := store.tagRecord(hash); ok {
				t.Fatalf("tags saved: %#v", record)
			}
			if systems := provider.snapshot(); len(systems) != 1 || !strings.Contains(systems[0], promptRecallImageSystemSpec.Default) {
				t.Fatalf("vision calls=%q, want one generic description", systems)
			}
		})
	}
}

// 渲染历史不等识图：还没描述的图带占位先渲染，同时加急排进队列（群里正忙、普通
// 任务不开工时也照做）。条目一旦进 journal 就冻结，描述写好后不再原地重画——
// 那是窗口中间的前缀断点——而是收进断点后的「历史媒体补充描述」块。
func TestPromptHistoryQueuesUndescribedImagesWithoutWaiting(t *testing.T) {
	// 识图先卡住，等第一次渲染看完占位再放行：不然加急任务在 CI 上可能抢在第一次
	// 渲染之前就写好描述，占位断言随机失败。
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseVision := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseVision()
	provider := &queueVisionProvider{behave: func(ctx context.Context, _ int) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	runtime, _ := newQueueTestRuntime(t, provider, 5*time.Second, time.Hour)
	item, _ := multiImageEvent(t, "bot-edited-image", 1)
	current := MessageEvent{Kind: EventKindGroup, GroupID: item.GroupID, UserID: "user-2", MessageID: "ask-text", Time: item.Time + 38}

	runtime.incActive(1)
	defer runtime.incActive(-1)
	runtime.beginHistoryImageDescriptionForeground()
	defer runtime.endHistoryImageDescriptionForeground()

	render := func() (string, string) {
		stable, lateNotes := runtime.stableGroupHistory(context.Background(), current, runtime.effectiveConfigForEvent(current), []MessageEvent{item}, true, nil)
		var text strings.Builder
		for _, message := range stable {
			text.WriteString(message.Content)
		}
		return text.String(), lateNotes
	}
	first, firstNotes := render()
	if !strings.Contains(first, historyImageDescriptionPending) {
		t.Fatalf("history should render with a placeholder instead of waiting: %q", first)
	}
	if firstNotes != "" {
		t.Fatalf("描述还没补上时不该有补充描述块：%q", firstNotes)
	}
	releaseVision()
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runtime.awaitHistoryImageDescriptions(waitCtx, item)
	second, lateNotes := render()
	if !strings.Contains(second, historyImageDescriptionPending) {
		t.Fatalf("冻结的占位条目不该被迟到的描述原地重画：%q", second)
	}
	if !strings.Contains(lateNotes, "识图的描述") || !strings.Contains(lateNotes, "#"+item.MessageID) {
		t.Fatalf("描述写好后应进入补充描述块：%q", lateNotes)
	}
}

// 冻结占位只防窗口中间断前缀。窗口前端滑走时前缀本来就从第一条断，这时还挂着
// 占位的条目顺手按现有描述重画，补充描述块随之清空；只在尾部追加时照旧冻结。
func TestFrozenImagePlaceholderRedrawsOnceFrontDiverges(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseVision := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseVision()
	provider := &queueVisionProvider{behave: func(ctx context.Context, _ int) error {
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	runtime, _ := newQueueTestRuntime(t, provider, 5*time.Second, time.Hour)
	item, _ := multiImageEvent(t, "img-msg", 1)
	older := MessageEvent{Kind: EventKindGroup, GroupID: item.GroupID, UserID: "user-3", MessageID: "older-msg", Time: item.Time - 10,
		RawMessage: "早先一句", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "早先一句"}}}}
	newer := MessageEvent{Kind: EventKindGroup, GroupID: item.GroupID, UserID: "user-3", MessageID: "newer-msg", Time: item.Time + 10,
		RawMessage: "后来一句", Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": "后来一句"}}}}
	current := MessageEvent{Kind: EventKindGroup, GroupID: item.GroupID, UserID: "user-2", MessageID: "ask-text", Time: item.Time + 38}

	runtime.incActive(1)
	defer runtime.incActive(-1)
	runtime.beginHistoryImageDescriptionForeground()
	defer runtime.endHistoryImageDescriptionForeground()

	render := func(history ...MessageEvent) (string, string) {
		stable, lateNotes := runtime.stableGroupHistory(context.Background(), current, runtime.effectiveConfigForEvent(current), history, true, nil)
		var text strings.Builder
		for _, message := range stable {
			text.WriteString(message.Content)
		}
		return text.String(), lateNotes
	}
	if first, _ := render(older, item); !strings.Contains(first, historyImageDescriptionPending) {
		t.Fatalf("首次渲染应带占位：%q", first)
	}
	releaseVision()
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	runtime.awaitHistoryImageDescriptions(waitCtx, item)

	appended, appendedNotes := render(older, item, newer)
	if !strings.Contains(appended, historyImageDescriptionPending) || !strings.Contains(appendedNotes, "#"+item.MessageID) {
		t.Fatalf("只在尾部追加时占位条目应保持冻结、描述走补充块：%q / %q", appended, appendedNotes)
	}

	slid, slidNotes := render(item, newer)
	if strings.Contains(slid, historyImageDescriptionPending) || !strings.Contains(slid, "识图的描述") {
		t.Fatalf("窗口前端滑走后占位条目应按现有描述重画：%q", slid)
	}
	if slidNotes != "" {
		t.Fatalf("重画后补充描述块应清空：%q", slidNotes)
	}
	if again, againNotes := render(item, newer); again != slid || againNotes != "" {
		t.Fatalf("重画结果应写回 journal、下一轮逐字节不变：%q / %q", again, againNotes)
	}
}

// 生产 12-10 19:53：Kimi 并发名额被占满，三张图各被连打三四次后记成「放弃」。上游整体
// 不可用不算这张图的失败：不计次、整队暂停、图留在队里，恢复后照常做完。
func TestHistoryImageDescriptionUpstreamOutagePausesWithoutCounting(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	provider := &queueVisionProvider{behave: func(context.Context, int) error {
		if fail.Load() {
			return errors.New("503 Service Unavailable")
		}
		return nil
	}}
	runtime, store := newQueueTestRuntime(t, provider, time.Second, -1)
	event, hashes := multiImageEvent(t, "outage", 1)

	runtime.enqueueHistoryImageDescriptions(event)
	paused := func() bool {
		runtime.historyImageDescMu.Lock()
		defer runtime.historyImageDescMu.Unlock()
		return time.Now().Before(runtime.historyImageDescOutageUntil)
	}
	waitForCondition(t, 10*time.Second, paused)
	runtime.historyImageDescMu.Lock()
	count := runtime.historyImageDescFailed[hashes[0]].count
	_, queued := runtime.historyImageDescJobs[hashes[0]]
	runtime.historyImageDescMu.Unlock()
	if count != 0 || !queued {
		t.Fatalf("failure count=%d queued=%t, want 0 and still queued", count, queued)
	}
	calls, _ := provider.snapshot()
	time.Sleep(600 * time.Millisecond)
	if again, _ := provider.snapshot(); again != calls {
		t.Fatalf("queue kept calling during the pause: %d -> %d", calls, again)
	}

	// 上游恢复、暂停到期：同一张图的失败记录和队列暂停都过了期。
	fail.Store(false)
	runtime.imageDescribeMu.Lock()
	for _, flight := range runtime.imageDescribeFlights {
		flight.failedUntil = time.Time{}
	}
	runtime.imageDescribeMu.Unlock()
	runtime.historyImageDescMu.Lock()
	runtime.historyImageDescOutageUntil = time.Time{}
	runtime.historyImageDescMu.Unlock()
	runtime.wakeHistoryImageDescriptionWorker()
	waitForCondition(t, 5*time.Second, func() bool { return describedCount(store, hashes) == 1 })
}

// 暂停期间前台要的图照样入队，但不返回等待信号：做不成的识图不该拖住这一轮回复。
func TestAwaitHistoryImageDescriptionsDoesNotWaitDuringOutage(t *testing.T) {
	provider := &queueVisionProvider{}
	runtime, store := newQueueTestRuntime(t, provider, time.Second, -1)
	event, hashes := multiImageEvent(t, "outage-urgent", 1)
	runtime.historyImageDescMu.Lock()
	runtime.historyImageDescOutageUntil = time.Now().Add(time.Minute)
	runtime.historyImageDescMu.Unlock()

	if pending := runtime.enqueueHistoryImageDescriptionsWithPolicy(event, true, true); len(pending) != 0 {
		t.Fatalf("pending=%d, want foreground not to wait", len(pending))
	}
	runtime.historyImageDescMu.Lock()
	job := runtime.historyImageDescJobs[hashes[0]]
	runtime.historyImageDescMu.Unlock()
	if job == nil || job.urgent {
		t.Fatalf("job=%+v, want queued as a normal job", job)
	}
	time.Sleep(400 * time.Millisecond)
	if calls, _ := provider.snapshot(); calls != 0 {
		t.Fatalf("calls=%d during outage", calls)
	}
	// 恢复后照常做完，worker 随队列清空退出。
	runtime.historyImageDescMu.Lock()
	runtime.historyImageDescOutageUntil = time.Time{}
	runtime.historyImageDescMu.Unlock()
	runtime.wakeHistoryImageDescriptionWorker()
	waitForCondition(t, 5*time.Second, func() bool { return describedCount(store, hashes) == 1 })
}
