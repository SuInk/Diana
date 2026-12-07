package assistant

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

func TestDirectAppendExperimentBurstAndPayloads(t *testing.T) {
	r := topicTestRuntime(nil)
	root := directedGroupMessage("root", "u", "原问题")
	ctx, finish := r.beginDirectReply(context.Background(), root)
	defer finish()
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e := directedGroupMessage(fmt.Sprint(i), "u", fmt.Sprintf("补充%d", i))
			if !appendUnsentTurnExperiment(r, e) {
				t.Error("lost message")
			}
		}(i)
	}
	wg.Wait()
	if got := len(r.directReplySupplements(ctx)); got != 100 {
		t.Fatalf("supplements=%d", got)
	}
	quoted := quotedPowerEvent("quoted", "80")
	quoted.UserID = root.UserID
	quoted.GroupID = root.GroupID
	quoted.Segments = append(quoted.Segments, MessageSegment{Type: "image", Data: map[string]string{"file": "test-image"}})
	if !appendUnsentTurnExperiment(r, quoted) {
		t.Fatal("quote rejected")
	}
	got := r.directReplySupplements(ctx)[100].Event
	if got.Quoted == nil || got.Quoted.RawMessage != "按80W算吧" || !hasImageSegment(got.Segments) {
		t.Fatal("quote/media lost")
	}
	r.sealDirectReply(ctx)
	if appendUnsentTurnExperiment(r, directedGroupMessage("sealed", "u", "新消息")) {
		t.Fatal("accepted sealed turn")
	}
}
