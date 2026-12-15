// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"
)

type deliveryStageRecord struct {
	stage     OutboundDeliveryStage
	messageID string
	detail    string
}

// deliveryStageStore 记下运行时推进的每个投递阶段。
type deliveryStageStore struct {
	*memoryInboundEventStore
	mu     sync.Mutex
	stages []deliveryStageRecord
}

func newDeliveryStageStore() *deliveryStageStore {
	return &deliveryStageStore{memoryInboundEventStore: newMemoryInboundEventStore()}
}

func (s *deliveryStageStore) RecordInboundEventDelivery(_ context.Context, _ MessageEvent, stage OutboundDeliveryStage, messageID, detail string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stages = append(s.stages, deliveryStageRecord{stage: stage, messageID: messageID, detail: detail})
	return nil
}

func (s *deliveryStageStore) RecordInboundEventSelfEcho(context.Context, MessageEvent, time.Time) error {
	return nil
}

func (s *deliveryStageStore) echoMissing() []deliveryStageRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var missing []deliveryStageRecord
	for _, record := range s.stages {
		if record.stage == OutboundDeliveryEchoMissing {
			missing = append(missing, record)
		}
	}
	return missing
}

// waitEchoMissing 等后台判定落库；后台的等待窗口在测试里只有几十毫秒。
func (s *deliveryStageStore) waitEchoMissing(t *testing.T, within time.Duration) []deliveryStageRecord {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if missing := s.echoMissing(); len(missing) > 0 {
			return missing
		}
		time.Sleep(5 * time.Millisecond)
	}
	return s.echoMissing()
}

func echoMissingRuntime(t *testing.T, channel *ambiguousOutboundChannel) (*Runtime, *deliveryStageStore, MessageEvent) {
	t.Helper()
	runtime := newAmbiguousOutcomeRuntime(t, channel)
	store := newDeliveryStageStore()
	runtime.SetInboundEventStore(store)
	event := groupOutcomeEvent()
	event.SelfID = outcomeTestSelfID
	return runtime, store, event
}

// 接入端回了 message_id，QQ 却一直没把这条推回来（生产上一条约一千字的群回复
// 就是这样被吞掉的）：投递阶段不能停在「已确认接收」。
func TestAckWithoutEchoIsMarkedEchoMissing(t *testing.T) {
	channel := &ambiguousOutboundChannel{}
	runtime, store, event := echoMissingRuntime(t, channel)
	// 这个账号之前的消息都正常回推过。
	runtime.observeOutboundEcho(MessageEvent{Kind: EventKindGroup, GroupID: outcomeTestGroupID, SelfID: outcomeTestSelfID, MessageID: "59999"})

	result, err := runtime.sendOutgoingWithResult(context.Background(), event, OutgoingMessage{Text: "很长的一条回复"})
	if err != nil {
		t.Fatal(err)
	}
	missing := store.waitEchoMissing(t, 2*time.Second)
	if len(missing) != 1 {
		t.Fatalf("echo_missing records = %+v, want one", missing)
	}
	if want := "接入端返回了消息 ID " + apiMessageID(result); len(missing[0].detail) < len(want) || missing[0].detail[:len(want)] != want {
		t.Fatalf("detail = %q, want prefix %q", missing[0].detail, want)
	}
}

// 回推在回执之后才到（等待窗口内）也算送达。
func TestEchoAfterAckIsNotMarkedMissing(t *testing.T) {
	channel := &ambiguousOutboundChannel{}
	runtime, store, event := echoMissingRuntime(t, channel)
	runtime.outboundEchoes.echoWait = 300 * time.Millisecond
	runtime.observeOutboundEcho(MessageEvent{Kind: EventKindGroup, GroupID: outcomeTestGroupID, SelfID: outcomeTestSelfID, MessageID: "59999"})

	result, err := runtime.sendOutgoingWithResult(context.Background(), event, OutgoingMessage{Text: "晚到的回推"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	runtime.observeOutboundEcho(MessageEvent{Kind: EventKindGroup, GroupID: outcomeTestGroupID, SelfID: outcomeTestSelfID, MessageID: apiMessageID(result)})
	if missing := store.waitEchoMissing(t, 500*time.Millisecond); len(missing) != 0 {
		t.Fatalf("late echo still marked missing: %+v", missing)
	}
}

// 本次运行里从没回推过的账号（接入端可能没开自身消息上报）、Telegram 这类没有
// 回推的平台，等不到回推什么也说明不了。
func TestNoEchoEvidenceDoesNotMarkMissing(t *testing.T) {
	t.Run("account never echoed", func(t *testing.T) {
		channel := &ambiguousOutboundChannel{}
		runtime, store, event := echoMissingRuntime(t, channel)
		if _, err := runtime.sendOutgoingWithResult(context.Background(), event, OutgoingMessage{Text: "没开上报"}); err != nil {
			t.Fatal(err)
		}
		if missing := store.waitEchoMissing(t, 200*time.Millisecond); len(missing) != 0 {
			t.Fatalf("marked missing without echo evidence: %+v", missing)
		}
	})
	t.Run("telegram", func(t *testing.T) {
		channel := &ambiguousOutboundChannel{}
		runtime, store, event := echoMissingRuntime(t, channel)
		event.Platform = PlatformTelegram
		runtime.observeOutboundEcho(MessageEvent{Kind: EventKindGroup, GroupID: outcomeTestGroupID, SelfID: outcomeTestSelfID, MessageID: "59999"})
		if _, err := runtime.sendOutgoingWithResult(context.Background(), event, OutgoingMessage{Text: "电报"}); err != nil {
			t.Fatal(err)
		}
		if missing := store.waitEchoMissing(t, 200*time.Millisecond); len(missing) != 0 {
			t.Fatalf("telegram marked missing: %+v", missing)
		}
	})
}

// 账号回推过，但之后连着好几条都没回推：多半是接入端关了上报，不再逐条判丢。
func TestSilencedEchoAccountDoesNotMarkMissing(t *testing.T) {
	var tracker outboundEchoTracker
	event := groupOutcomeEvent()
	event.SelfID = outcomeTestSelfID
	tracker.observe(MessageEvent{Kind: EventKindGroup, GroupID: outcomeTestGroupID, SelfID: outcomeTestSelfID, MessageID: "59999"})
	if !tracker.reportsEchoes(event) {
		t.Fatal("account with an echo is not reporting")
	}
	for index := 0; index < outboundEchoSilentAfter; index++ {
		tracker.claim(event, strconv.Itoa(61000+index))
	}
	if tracker.reportsEchoes(event) {
		t.Fatal("silenced account still treated as reporting echoes")
	}
}
