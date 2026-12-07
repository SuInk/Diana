package assistant

import (
	"context"
	"sync"
	"testing"
	"time"
)

// Test-only prototype: atomically append without a topic-model call. Production
// routing is unchanged until this experiment's boundaries have been verified.
func appendUnsentTurnExperiment(r *Runtime, event MessageEvent) bool {
	r.replyInterruptMu.Lock()
	defer r.replyInterruptMu.Unlock()
	a := r.activeDirectReplies[directReplyMergeKey(event)]
	if a == nil || !a.accepting || a.root.MessageID == event.MessageID {
		return false
	}
	for _, s := range a.supplements {
		if s.Event.MessageID == event.MessageID {
			return true
		}
	}
	a.generation++
	a.supplements = append(a.supplements, proactiveReplyCandidate{Event: event, Text: event.RawMessage, QueuedAt: time.Now(), Generation: a.generation})
	return true
}

func TestDirectAppendExperimentBoundaries(t *testing.T) {
	r := topicTestRuntime(nil)
	root := directedGroupMessage("root", "u", "名字")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	follow := directedGroupMessage("follow", "u", "实际需求")
	other := follow
	other.UserID = "other"
	if appendUnsentTurnExperiment(r, other) {
		t.Fatal("cross-user merge")
	}
	other = follow
	other.GroupID = "other"
	if appendUnsentTurnExperiment(r, other) {
		t.Fatal("cross-session merge")
	}
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); appendUnsentTurnExperiment(r, follow) }()
	}
	wg.Wait()
	if len(r.directReplySupplements(ctx)) != 1 || !r.directReplyHasNewSupplements(ctx) {
		t.Fatal("lost or duplicated supplement")
	}
	finish()
	if appendUnsentTurnExperiment(r, follow) {
		t.Fatal("merged after completion")
	}
}
