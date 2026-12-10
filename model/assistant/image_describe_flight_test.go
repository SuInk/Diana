// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var kimiConcurrencyErr = errors.New(`403 Forbidden {"message":"You've reached your concurrent request limit. Please wait for your ongoing requests to finish and try again."}`)

// 同一张图同时被几条路径识别时只打一次上游，大家拿同一份结果。
func TestDescribeImageOnceMergesConcurrentCalls(t *testing.T) {
	r := &Runtime{}
	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{})
	call := func() (string, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return "一只小猪", nil
	}
	var wg sync.WaitGroup
	results := make([]string, 3)
	wg.Add(1)
	go func() { defer wg.Done(); results[0], _ = r.describeImageOnce(context.Background(), "img", call) }()
	<-started
	for i := 1; i < 3; i++ {
		wg.Add(1)
		go func(i int) { defer wg.Done(); results[i], _ = r.describeImageOnce(context.Background(), "img", call) }(i)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1", calls.Load())
	}
	for i, got := range results {
		if got != "一只小猪" {
			t.Fatalf("result[%d]=%q", i, got)
		}
	}
	// 成功不留记录：下一次照常查缓存、照常调用。
	if _, err := r.describeImageOnce(context.Background(), "img", call); err != nil || calls.Load() != 2 {
		t.Fatalf("after success calls=%d err=%v", calls.Load(), err)
	}
}

// 生产 12-10 19:53：并发超限后同一张图又被别的路径连打几次。上游不可用的失败要留一会儿，
// 期间同一张图直接拿这次的错误；别的图不受影响，过了时限照常重试。
func TestDescribeImageOnceHoldsUpstreamOutage(t *testing.T) {
	r := &Runtime{}
	var calls atomic.Int32
	fail := func() (string, error) { calls.Add(1); return "", kimiConcurrencyErr }
	for range 3 {
		if _, err := r.describeImageOnce(context.Background(), "img", fail); !errors.Is(err, kimiConcurrencyErr) {
			t.Fatalf("err=%v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d, want 1 within the hold", calls.Load())
	}
	if _, err := r.describeImageOnce(context.Background(), "other", fail); err == nil || calls.Load() != 2 {
		t.Fatalf("other image should still call upstream: calls=%d", calls.Load())
	}
	r.imageDescribeMu.Lock()
	r.imageDescribeFlights[imageDescribeKey("img")].failedUntil = time.Now().Add(-time.Second)
	r.imageDescribeMu.Unlock()
	if desc, err := r.describeImageOnce(context.Background(), "img", func() (string, error) { calls.Add(1); return "好了", nil }); err != nil || desc != "好了" {
		t.Fatalf("after hold desc=%q err=%v", desc, err)
	}
}

// 图片本身的错误不留：下一次照常重试。
func TestDescribeImageOnceDoesNotHoldRequestErrors(t *testing.T) {
	r := &Runtime{}
	var calls atomic.Int32
	fail := func() (string, error) {
		calls.Add(1)
		return "", errors.New("vision model returned an empty description")
	}
	_, _ = r.describeImageOnce(context.Background(), "img", fail)
	_, _ = r.describeImageOnce(context.Background(), "img", fail)
	if calls.Load() != 2 {
		t.Fatalf("calls=%d, want 2", calls.Load())
	}
}

// 领头的调用被自己的调用方取消（后台任务让路给前台）时，等着的那个自己重来，不吃这个取消。
func TestDescribeImageOnceWaiterRetriesWhenLeaderCanceled(t *testing.T) {
	r := &Runtime{}
	leaderCtx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _ = r.describeImageOnce(leaderCtx, "img", func() (string, error) {
			close(started)
			<-leaderCtx.Done()
			return "", leaderCtx.Err()
		})
	}()
	<-started
	result := make(chan string, 1)
	go func() {
		desc, _ := r.describeImageOnce(context.Background(), "img", func() (string, error) { return "前台识别的", nil })
		result <- desc
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	<-leaderDone
	select {
	case got := <-result:
		if got != "前台识别的" {
			t.Fatalf("waiter got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not retry after leader was canceled")
	}
}

// 各识图路径合起来最多 imageDescribeMaxConcurrent 张同时在跑。
func TestDescribeImageOnceCapsConcurrencyAcrossImages(t *testing.T) {
	r := &Runtime{}
	var running, peak atomic.Int32
	var wg sync.WaitGroup
	for i := range imageDescribeMaxConcurrent * 3 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = r.describeImageOnce(context.Background(), fmt.Sprintf("img-%d", i), func() (string, error) {
				now := running.Add(1)
				for {
					old := peak.Load()
					if now <= old || peak.CompareAndSwap(old, now) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				running.Add(-1)
				return "ok", nil
			})
		}(i)
	}
	wg.Wait()
	if got := peak.Load(); got > imageDescribeMaxConcurrent || got < 2 {
		t.Fatalf("peak concurrency=%d, want 2..%d", got, imageDescribeMaxConcurrent)
	}
}
