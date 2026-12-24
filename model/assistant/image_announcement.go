// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"sync"
)

// 图片开场白（「开始生成图片，完成后我会把结果发出来」）在一轮里只能出现一次。
//
// 它当初是运行时在工具调用当场直接发出去的，为的是堵住模型改口说「我做不到」
// 「你没有权限」——任务其实已经在后台跑了，用户那边却只看到一句推脱。代价是：
// 模型随后的 final 回复照样会说一遍图片的事，用户连着收到两条几乎一样的话，
// 而用户消息本身如果只是「生成图片」，模型也没有别的内容可回。
//
// 改成先攒着：工具把开场白交给本轮回复，模型自己说了就用模型那句，模型什么都
// 没说才把它作为这一轮的回复发出去。任何一种情况下都恰好一条文字。
//
// 同一轮因为补充消息整轮重写时，几版共用一个 sink：上一版没发出去，它受理的任务和
// 攒下的开场白留给下一版。12-24 群里点了一张图，回复发出前又补了一张表情包，重写时
// 任务被取消、「已受理」的结果却带给了下一版，它只说「图在画了」，图永远没来。
//
// 拿不到 sink（不在回复轮次里，例如后台任务直接调工具）时退回原来的立即发送，
// 那些场景本来就没有 final 回复来兜底。
//
// 模型在这一轮中途已经说过话（群聊里工具调用旁边那句会当进展发出去，或者和工具
// 一起调了 send）时，那句就是这一轮的「在画了」：开场白作废，模型随后静默也算
// 交代过了，挂起的生图任务照常启动。
type imageAnnouncementSink struct {
	mu      sync.Mutex
	text    string
	spoke   bool
	pending []imageDeferredTask
}

type imageDeferredTask struct {
	start  func()
	cancel func()
}

type imageAnnouncementSinkKey struct{}

func withImageAnnouncementSink(ctx context.Context) (context.Context, *imageAnnouncementSink) {
	sink := &imageAnnouncementSink{}
	return context.WithValue(ctx, imageAnnouncementSinkKey{}, sink), sink
}

func imageAnnouncementSinkFrom(ctx context.Context) *imageAnnouncementSink {
	sink, _ := ctx.Value(imageAnnouncementSinkKey{}).(*imageAnnouncementSink)
	return sink
}

// offer 记下开场白。一轮里只留第一条：同一轮生成多张图时，用户要的是一句
// 「在画了」，不是每张一句。
func (s *imageAnnouncementSink) offer(text string) {
	if s == nil || text == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.text == "" && !s.spoke {
		s.text = text
	}
}

// noteSpoken 记下模型本轮已经中途发出过正文。之前攒下的开场白一并作废，之后的
// offer 也不再收：用户已经从模型那句里知道这一轮在干什么了。
func (s *imageAnnouncementSink) noteSpoken() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spoke = true
	s.text = ""
}

func (s *imageAnnouncementSink) spokeThisTurn() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.spoke
}

// drain 取走开场白并清空。
func (s *imageAnnouncementSink) drain() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	text := s.text
	s.text = ""
	return text
}

// hasPendingWork 报告这一轮还攒着必须交代的东西：一句还没发出去的图片开场白，
// 或者一个等主回复发送成功才启动的后台生图任务。两者都要求本轮必须说话——
// 模型这时候选择静默，用户那边就只剩一次凭空消失的请求。模型中途已经说过话的
// 不算：那句已经交代了，挂起的任务由静默收尾时启动。
func (s *imageAnnouncementSink) hasPendingWork() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text != "" || (len(s.pending) > 0 && !s.spoke)
}

func (s *imageAnnouncementSink) deferTask(start, cancel func()) {
	if s == nil || start == nil {
		return
	}
	s.mu.Lock()
	s.pending = append(s.pending, imageDeferredTask{start: start, cancel: cancel})
	s.mu.Unlock()
}

// deferTasksUntilReply 把预约好的后台任务押到这一轮回复发出去再启动；这一轮最后没有
// 回复就作废，onCancel 做额外的收尾。不在回复轮次里返回 false，由调用方自己启动。
//
// 押着的任务只活在内存里，顺手记进检查点：重启后续跑的那一轮要知道它们没了，
// 见 resumeTurnCheckpoint。
func (r *Runtime) deferTasksUntilReply(ctx context.Context, reservation pluginTaskReservation, onCancel func()) bool {
	sink := imageAnnouncementSinkFrom(ctx)
	if sink == nil {
		return false
	}
	checkpoint := turnCheckpointFromContext(ctx)
	checkpoint.noteDeferredTasks(reservation)
	sink.deferTask(
		func() {
			// 启动后就归后台任务自己的续跑和中断通知管，别让续跑的那一轮再调一次。
			checkpoint.forgetDeferredTasks(reservation)
			r.startPluginTaskReservation(reservation)
		},
		func() {
			r.cancelPluginTaskReservation(reservation)
			if onCancel != nil {
				onCancel()
			}
		},
	)
	return true
}

// startPending 只能在本轮主回复发送成功后调用。这样即使图片任务立即失败，失败通知
// 也一定排在“开始处理/在画了”之后。
func (s *imageAnnouncementSink) startPending() {
	if s == nil {
		return
	}
	s.mu.Lock()
	pending := s.pending
	s.pending = nil
	s.mu.Unlock()
	for _, task := range pending {
		task.start()
	}
}

func (s *imageAnnouncementSink) cancelPending() {
	if s == nil {
		return
	}
	s.mu.Lock()
	pending := s.pending
	s.pending = nil
	s.mu.Unlock()
	for _, task := range pending {
		if task.cancel != nil {
			task.cancel()
		}
	}
}
