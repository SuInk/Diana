// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 一轮转到后台之后，后面拿到回复权的那一轮在尾部看得到它还在做什么；跑完就不再列，
// 别的会话也看不到。
func TestDetachedTurnVisibleToNextTurnUntilItFinishes(t *testing.T) {
	r := &Runtime{sessionTurnDetachAfter: 10 * time.Millisecond}
	cfg := BotConfig{}
	first := gateTestEvent("37097168", "3083158904")
	first.RawMessage = "嘉然你找找5月份的可能 截图一下"
	ctx, releaseFirst, err := r.acquireSessionTurn(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseFirst()
	stop := r.detachLongTurn(ctx, first)

	_, releaseNext, err := r.acquireSessionTurn(context.Background(), gateTestEvent("37097200", "3083158904"))
	if err != nil {
		t.Fatal(err)
	}
	next := gateTestEvent("37097200", "3083158904")
	tail := r.detachedTurnsPrompt(next, cfg)
	for _, want := range []string{"后台还在跑的回复", "message_id=37097168", "嘉然你找找5月份的可能 截图一下", "3083158904"} {
		if !strings.Contains(tail, want) {
			t.Fatalf("tail missing %q:\n%s", want, tail)
		}
	}
	other := next
	other.GroupID = "999"
	if got := r.detachedTurnsPrompt(other, cfg); got != "" {
		t.Fatalf("other session should not see it: %s", got)
	}
	if got := r.detachedTurnsPrompt(first, cfg); got != "" {
		t.Fatalf("the detached turn itself should not be listed to itself: %s", got)
	}
	if !stop() {
		t.Fatal("turn should have been detached")
	}
	if got := r.detachedTurnsPrompt(next, cfg); got != "" {
		t.Fatalf("finished turn should drop off the tail: %s", got)
	}
	releaseNext()
}
