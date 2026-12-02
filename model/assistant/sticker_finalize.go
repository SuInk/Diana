// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// 让模型收尾时顺手填几个关键词，比让它先 tools_load sticker、再 search、再 send
// 容易得多：线上回放里，只改说明和提示词，模型在适合发表情包的场合一次都没去加载
// 工具（gpt-6-sol 0/180）。sticker 工具保留给「明确要表情包」这种场合。
const (
	stickerFinalizeFieldName = "sticker"
	// stickerOrderFieldName 只在 auto 配置下让模型决定表情包和文字谁先发。
	stickerOrderFieldName = "sticker_order"
	stickerOrderBefore    = "before"
	stickerOrderAfter     = "after"
)

// StickerReplyOrder 固定自动配图的发送顺序；auto 才采纳模型的 sticker_order。
type StickerReplyOrder string

const (
	StickerReplyOrderBefore StickerReplyOrder = "before"
	StickerReplyOrderAfter  StickerReplyOrder = "after"
	StickerReplyOrderAuto   StickerReplyOrder = "auto"
)

func normalizeStickerReplyOrder(order StickerReplyOrder) StickerReplyOrder {
	switch order {
	case StickerReplyOrderBefore, StickerReplyOrderAfter, StickerReplyOrderAuto:
		return order
	default:
		return StickerReplyOrderBefore
	}
}

func stickerReplyBefore(order StickerReplyOrder, modelBefore bool) bool {
	switch normalizeStickerReplyOrder(order) {
	case StickerReplyOrderAuto:
		return modelBefore
	case StickerReplyOrderAfter:
		return false
	default:
		return true
	}
}

// promptStickerInvite 是表情包规则里唯一留在人设后面的一句：用不用、怎么填写在 send 的
// sticker 字段说明里。
const promptStickerInvite = "表情包：你可以像平时聊天一样自然地用表情包说话，send 时在 sticker 里填贴纸短 ID 或关键词就能配图；别人只甩来表情包时不必每张都硬回，想接时用 reaction 贴表情或回一张表情包就行。"

var promptStickerInviteSpec = toolPromptSpec("sticker", "表情包", "表情包工具可用时注入：可以自然地用表情包说话。怎么填、发完别解释写在 send 的 sticker 字段说明里；先后顺序只在 auto 配置下另行注入。", promptStickerInvite)

// stickerReplyOrderPrompt 只在 auto 时教模型选先后；固定顺序由发送端直接执行，
// 不必让模型知道，也不给它 sticker_order 字段。
func stickerReplyOrderPrompt(order StickerReplyOrder) string {
	if normalizeStickerReplyOrder(order) != StickerReplyOrderAuto {
		return ""
	}
	return "表情包和文字的先后由你在 sticker_order 里选：图是你对别人这句话的反应（笑死、震惊、无语、委屈、被夸得意）就 before，先甩图再补话；图是给你自己这段话收尾点题（晚安、说完一段后叉腰）才 after，别习惯性都放后面。"
}

// stickerFinalizeFields 是收尾时给模型的表情包字段；sticker_order 只在 auto 时提供。
func stickerFinalizeFields(order StickerReplyOrder) []agent.FinalizeField {
	fields := []agent.FinalizeField{stickerFinalizeField()}
	if normalizeStickerReplyOrder(order) == StickerReplyOrderAuto {
		fields = append(fields, stickerOrderField())
	}
	return fields
}

func stickerFinalizeField() agent.FinalizeField {
	return agent.FinalizeField{
		Name: stickerFinalizeFieldName,
		// 只回一张表情包时 text 留空：静默收尾时运行时照样把它发出去，见 replyTo。
		Delivers: true,
		// 「配不配由你判断」「挑不到就不发」是回放里触发率和误发的平衡点，别删。
		// 以前「像群友一样用」「只甩表情包就回一张」「发完不解释」写在系统提示词 promptToolSticker 里。
		Description: "像群友一样自然配表情包：上方【可用贴纸目录】或【近期群友贴纸】里有完全贴合本轮语气与立场的图时填短 ID（如 st_a22a6d3c），目录无贴切项就填 2～6 个空格分隔的短关键词搜全库（如「得意 叉腰」），切勿拿目录里立场或轻重不符的图硬凑；对方只甩来表情包或纯情绪起哄时可只发贴纸（text 留空）。自己最近刚发过的同一张不再连发。挑不到就不发，配不配由你按聊天判断。发完不解释，正文不写[狗头]这类文字表情。",
	}
}

func stickerOrderField() agent.FinalizeField {
	return agent.FinalizeField{
		Name:        stickerOrderFieldName,
		Description: "before 先甩图（对别人这句话的反应），after 后甩图（给自己这段话收尾点题）",
		// 以前写的是「after 或留空先说完再甩图」，模型大多直接不填，线上一天 94 张
		// 只有 1 张先发。两个值写成对等的选项，不给留空一个现成的默认。
		// 改成枚举后 9/29–10/1 是 13/78 先发：接梗的「哈哈哈救命」「草」也选 after，
		// 所以 before 写成「对别人的反应」、after 收窄到「给自己这段话收尾」。
		Enum: []string{stickerOrderBefore, stickerOrderAfter},
	}
}

type finalizeStickerKey struct{}

// finalizeSticker 把收尾时填的关键词从 generateReply 带到发送阶段。只有主回复路径会
// 在 ctx 里放它；其他调用 generateReply 的路径（事件触发、后台任务）拿不到就不配图。
type finalizeSticker struct {
	mu     sync.Mutex
	query  string
	before bool
}

func withFinalizeSticker(ctx context.Context) (context.Context, *finalizeSticker) {
	holder := &finalizeSticker{}
	return context.WithValue(ctx, finalizeStickerKey{}, holder), holder
}

func finalizeStickerFromContext(ctx context.Context) *finalizeSticker {
	holder, _ := ctx.Value(finalizeStickerKey{}).(*finalizeSticker)
	return holder
}

func (f *finalizeSticker) set(query, order string) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.query = strings.TrimSpace(query)
	f.before = strings.EqualFold(strings.TrimSpace(order), stickerOrderBefore)
	f.mu.Unlock()
}

// take 取出关键词和「是否先于文字发」并清空，同一轮只配一次。
func (f *finalizeSticker) take() (string, bool) {
	if f == nil {
		return "", false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	query, before := f.query, f.before
	f.query, f.before = "", false
	return query, before
}

const (
	stickerBeforeReplyTimeout = 10 * time.Second
	stickerReplySendReserve   = 5 * time.Second
)

type stickerPreparationResult struct {
	candidate *stickerCandidate
	err       error
}

type preparedFinalizeSticker struct {
	event      MessageEvent
	tool       *dianaStickerTool
	prepareCtx context.Context
	cancel     context.CancelFunc
	ready      <-chan stickerPreparationResult
}

func stickerSelectUserSummary(text, imageGrounding string) string {
	text = strings.TrimSpace(text)
	imageGrounding = strings.TrimSpace(imageGrounding)
	switch {
	case text != "" && imageGrounding != "":
		return text + "\n（对方消息附图：" + truncateRunes(imageGrounding, 160) + "）"
	case imageGrounding != "":
		return "（对方发来图片/表情包：" + truncateRunes(imageGrounding, 200) + "）"
	default:
		return text
	}
}

// startFinalizeSticker 提前启动候选检索与视觉挑图，供主回复与审核/润色并行重叠；
// 真正发送仍由持有出站门锁的调用方调 deliver。
func (r *Runtime) startFinalizeSticker(ctx context.Context, event MessageEvent, query string, chatCtx stickerSelectContext) *preparedFinalizeSticker {
	if ctx.Err() != nil || strings.TrimSpace(query) == "" {
		return nil
	}
	prepareCtx := ctx
	var cancel context.CancelFunc
	if chatCtx.Before {
		deadline := time.Now().Add(stickerBeforeReplyTimeout)
		if parentDeadline, ok := ctx.Deadline(); ok {
			latest := parentDeadline.Add(-stickerReplySendReserve)
			if !latest.After(time.Now()) {
				return nil
			}
			if latest.Before(deadline) {
				deadline = latest
			}
		}
		prepareCtx, cancel = context.WithDeadline(ctx, deadline)
	} else {
		prepareCtx, cancel = context.WithCancel(ctx)
	}
	_, settings, enabled := r.pluginWithSettingsForEvent(stickerPluginID, event)
	if !enabled {
		cancel()
		return nil
	}
	tool := newDianaStickerTool(r, event, settings)
	// 准备放进 goroutine：选图和审核里有模型调用，不一定及时响应取消。
	ready := make(chan stickerPreparationResult, 1)
	go func() {
		defer close(ready)
		defer recoverGoroutinePanic("sticker.prepare")
		candidate, err := tool.prepareBestMatchWithContext(prepareCtx, query, chatCtx)
		ready <- stickerPreparationResult{candidate: candidate, err: err}
	}()
	return &preparedFinalizeSticker{
		event:      event,
		tool:       tool,
		prepareCtx: prepareCtx,
		cancel:     cancel,
		ready:      ready,
	}
}

func (p *preparedFinalizeSticker) stop() {
	if p != nil && p.cancel != nil {
		p.cancel()
	}
}

func (p *preparedFinalizeSticker) deliver(ctx context.Context) {
	if p == nil || ctx.Err() != nil {
		return
	}
	select {
	case <-p.prepareCtx.Done():
		return
	case <-ctx.Done():
		return
	case result, ok := <-p.ready:
		if !ok || p.prepareCtx.Err() != nil || ctx.Err() != nil {
			return
		}
		if result.err != nil {
			log.Printf("diana finalize sticker prepare failed: message_id=%s err=%v", p.event.MessageID, result.err)
			return
		}
		if result.candidate == nil {
			return
		}
		// 只有持有发送门锁的调用方可以发送；超时后 worker 的结果只能丢弃。
		// 投递沿用父上下文与平台确认语义，准备 deadline 不撤回已经开始的发送。
		if _, err := p.tool.deliver(ctx, *result.candidate); err != nil {
			log.Printf("diana finalize sticker failed: message_id=%s err=%v", p.event.MessageID, err)
		}
	}
}

func (r *Runtime) sendFinalizeStickerWithContext(ctx context.Context, event MessageEvent, query string, chatCtx stickerSelectContext) {
	prepared := r.startFinalizeSticker(ctx, event, query, chatCtx)
	if prepared == nil {
		return
	}
	defer prepared.stop()
	prepared.deliver(ctx)
}
