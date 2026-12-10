// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// 同一张图的识图去重。
//
// 识图有三条路径各自发起：后台历史识图队列、翻历史时补描述（describeMissingRecallImages）、
// 超出输入预算时改用文字描述（budgetImageDescription）。它们各查各的缓存，谁都不知道
// 别人正在识别同一张图，也不知道它刚失败过。生产 12-10 19:53：Kimi 并发名额被占满，
// 一张图先被补描述路径识别失败，22 秒后文字描述路径又发一次，再被后台队列连发三次，
// 每次还带两次原地重试；三张图两分钟里打出约 40 个请求，自己把名额占得更久。
//
// 这里按「用途 + 提示词 + 图片数据」合成一个键：
//   - 同一时刻只发一次，后来的等它的结果；
//   - 上游整体不可用（限流、并发超限、503）失败后，imageDescribeOutageHold 内的同一张图
//     直接拿这次的错误，不再打上游。图片或请求本身的错误不留，下一次照常试。
// 不同的图照旧并发识别，但所有路径合起来最多 imageDescribeMaxConcurrent 张同时在跑：
// 各路径原本各管各的（队列加急 3 张、补描述 3 张、文字描述不限），叠起来同一时刻
// 能有七八个识图请求，和聊天抢同一个 Key 的并发名额。

// imageDescribeOutageHold 是上游不可用后同一张图暂不重发的时长。取 Kimi 并发超限的
// 典型恢复时间（生产上一半在 8 秒内、四分之三在半分钟内）。
const imageDescribeOutageHold = 30 * time.Second

// imageDescribeMaxConcurrent 是所有识图路径合起来的并发上限，取原先单条路径的上限。
const imageDescribeMaxConcurrent = 3

type imageDescribeFlight struct {
	done        chan struct{}
	description string
	err         error
	// failedUntil 非零表示这是一次上游不可用的失败，在这之前复用 err。
	failedUntil time.Time
	// abandoned 表示领头那次是被它自己的调用方取消的，结果不算数。
	abandoned bool
}

func imageDescribeKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// describeImageOnce 对同一个键合并识图调用，见文件头。
func (r *Runtime) describeImageOnce(ctx context.Context, raw string, call func() (string, error)) (string, error) {
	key := imageDescribeKey(raw)
	for {
		r.imageDescribeMu.Lock()
		if r.imageDescribeFlights == nil {
			r.imageDescribeFlights = map[string]*imageDescribeFlight{}
		}
		if r.imageDescribeSlots == nil {
			r.imageDescribeSlots = make(chan struct{}, imageDescribeMaxConcurrent)
		}
		flight, ok := r.imageDescribeFlights[key]
		if !ok {
			break
		}
		select {
		case <-flight.done:
			if time.Now().Before(flight.failedUntil) {
				r.imageDescribeMu.Unlock()
				return "", flight.err
			}
			delete(r.imageDescribeFlights, key)
			r.imageDescribeMu.Unlock()
			continue
		default:
		}
		r.imageDescribeMu.Unlock()
		select {
		case <-flight.done:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		// 领头那次是被它自己的调用方取消的（后台任务让路给前台就会这样），
		// 结果不算数，自己重来。
		if flight.abandoned {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			continue
		}
		return flight.description, flight.err
	}
	// 顺手清掉过期的失败记录，不让它们一直占着。
	now := time.Now()
	for k, f := range r.imageDescribeFlights {
		select {
		case <-f.done:
			if !now.Before(f.failedUntil) {
				delete(r.imageDescribeFlights, k)
			}
		default:
		}
	}
	flight := &imageDescribeFlight{done: make(chan struct{})}
	r.imageDescribeFlights[key] = flight
	slots := r.imageDescribeSlots
	r.imageDescribeMu.Unlock()

	var description string
	var err error
	select {
	case slots <- struct{}{}:
		description, err = call()
		<-slots
	case <-ctx.Done():
		err = ctx.Err()
	}

	r.imageDescribeMu.Lock()
	flight.description, flight.err = description, err
	flight.abandoned = err != nil && ctx.Err() != nil
	// 调用方取消、图片本身的错误都不该连累别人，只有上游整体不可用才留一会儿。
	if err != nil && ctx.Err() == nil && isLLMUpstreamOutage(err) {
		flight.failedUntil = time.Now().Add(imageDescribeOutageHold)
	} else if r.imageDescribeFlights[key] == flight {
		delete(r.imageDescribeFlights, key)
	}
	close(flight.done)
	r.imageDescribeMu.Unlock()
	return description, err
}
