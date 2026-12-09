// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// 对话式交接：要人动手的步骤不去控制台，直接在该聊的地方办。
//
//   - 扫码登录：页面上自动勾「我已阅读并同意」，把二维码整块截下来私聊发给本人，
//     后台盯着页面，扫完自动接着做；码过期刷新就重截重发，不用人回话。
//   - 短信/邮箱验证码：私聊问本人要，本人的下一条回复里带着 4-8 位数字就当答案，
//     唤醒原来那轮把它填进页面。
//
// 挂起的东西放在 pendingBrowserAsks，按「机器人+发送者」索引——答案可能私聊回来，
// 也可能原会话里直接回，两边都接。进程一重启这些等待全没了：浏览器交接本来就不
// 落地，重启后照旧走控制台请主人。

// browserHandoffQRPattern 认「扫码登录」这一步；browserHandoffCodePattern 认「管
// 本人要验证码」这一步——光一个「验证码」不算，得说得清是发给手机/邮箱的那种，
// 否则还是按人机验证先自动点。
var (
	browserHandoffQRPattern   = regexp.MustCompile(`扫码|二维码|qr|scan`)
	browserHandoffCodePattern = regexp.MustCompile(`短信|邮箱|手机|verification.?code|输入.{0,4}验证码|填.{0,4}验证码|发.{0,4}验证码|收到的?验证码|动态码|otp`)
	// browserCodeAnswerPattern 是「像验证码的回复」：一句话里一串 4-8 位数字，
	// 前后可以带「验证码是」这类字样。人说闲话不匹配，不当答案吃掉。
	browserCodeAnswerPattern = regexp.MustCompile(`[0-9]{4,8}`)
)

func qrishBrowserHandoff(reason string) bool {
	return browserHandoffQRPattern.MatchString(strings.ToLower(reason))
}

func codeishBrowserHandoff(reason string) bool {
	return browserHandoffCodePattern.MatchString(strings.ToLower(reason))
}

// pendingBrowserAsk 是一条在等本人回话/动作的对话式交接。
type pendingBrowserAsk struct {
	kind      string // "qr" 或 "code"
	job       browserHandoffJob
	expiresAt time.Time
	cancel    context.CancelFunc // qr 的页面监听，交接结束或换代时停掉
	resends   int
}

// browserAskMaxResends 是二维码过期刷新最多重发几张：码能刷说明页面活着，
// 但一直没人扫就一直刷下去没意义。
const browserAskMaxResends = 5

func pendingBrowserAskKey(event MessageEvent) string {
	return strings.TrimSpace(event.ProfileID) + "|" + strings.TrimSpace(event.UserID)
}

func (r *Runtime) notePendingBrowserAsk(key string, ask *pendingBrowserAsk) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pendingBrowserAsks == nil {
		r.pendingBrowserAsks = map[string]*pendingBrowserAsk{}
	}
	if old := r.pendingBrowserAsks[key]; old != nil && old.cancel != nil {
		old.cancel()
	}
	r.pendingBrowserAsks[key] = ask
}

func (r *Runtime) dropPendingBrowserAsk(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pendingBrowserAsks, key)
}

// consumeBrowserAnswer 看这条刚到的消息是不是在等的那一口答案：是的话不当新消息
// 处理，直接带着它唤醒挂着的那轮。不像答案就放行，消息照常走队列。
func (r *Runtime) consumeBrowserAnswer(event MessageEvent, text string) bool {
	key := pendingBrowserAskKey(event)
	r.mu.Lock()
	ask := r.pendingBrowserAsks[key]
	switch {
	case ask == nil || ask.kind != "code":
		r.mu.Unlock()
		return false
	case time.Now().After(ask.expiresAt):
		delete(r.pendingBrowserAsks, key)
		r.mu.Unlock()
		return false
	case !browserCodeAnswerPattern.MatchString(text):
		r.mu.Unlock()
		return false
	}
	// 同一人的两条消息可能前后脚到：检查和删除收在同一把锁里，答案只吃一次。
	delete(r.pendingBrowserAsks, key)
	r.mu.Unlock()
	r.remember(event)
	ask.job.answer = strings.TrimSpace(text)
	// 唤醒是一整轮模型，别堵在入站路径上：和浏览器交接回调一样放后台跑。
	go func() {
		defer recoverGoroutinePanic("browser_handoff.resume_answer")
		r.resumeAfterBrowserHandoff(ask.job, browserHandoffDone)
	}()
	return true
}

// deliverHandoffPrivately 把要说的话（和可选的一张图）发到说话人的私聊：群里的
// 登录二维码、验证码都不该落在群里。发不出去（不是好友、临时会话也被挡）就报错，
// 调用方回退到控制台交接。
func (r *Runtime) deliverHandoffPrivately(ctx context.Context, source MessageEvent, text, imageDataURL string) (MessageEvent, error) {
	event := source
	if source.Kind != EventKindPrivate {
		event = crossSessionPrivateEvent(source, strings.TrimSpace(source.UserID), r.clock())
		if !privateAdmissionAllowsConfig(r.effectiveConfigForEvent(event), event) {
			return event, fmt.Errorf("私聊准入没放行这个人，发不出去")
		}
	}
	resolved, _ := r.resolvePrivateDelivery(ctx, source, event)
	sendCtx := withContinuousOutboundDelivery(ctx)
	if imageDataURL == "" {
		if err := r.sendOutgoing(sendCtx, resolved, routeOutgoingToEvent(resolved, OutgoingMessage{Text: text, LiteralText: true})); err != nil {
			return resolved, err
		}
		return resolved, nil
	}
	shared, paths, err := r.shareAgentImages(ctx, resolved.Platform, []string{imageDataURL})
	if err != nil {
		return resolved, err
	}
	defer func() {
		for _, path := range paths {
			cleanupLocalMediaFile(path)
		}
	}()
	if err := r.sendOutgoing(sendCtx, resolved, routeOutgoingToEvent(resolved, OutgoingMessage{ImageURLs: shared})); err != nil {
		return resolved, fmt.Errorf("二维码图片没发出去：%w", err)
	}
	if err := r.sendOutgoing(sendCtx, resolved, routeOutgoingToEvent(resolved, OutgoingMessage{Text: text, LiteralText: true})); err != nil {
		return resolved, fmt.Errorf("图片发出去了，说明没发出去：%w", err)
	}
	return resolved, nil
}

// tryConversationalHandoff 是 browser_handoff 在请主人之前先走的两条对话路径。
// handled=true 表示这一轮已经有了定论（自动过了、或者东西已经递到本人手里），
// output 是工具的返回；handled=false 就照旧登记控制台交接。
func (t *dianaBrowserHandoffTool) tryConversationalHandoff(ctx context.Context, requester browserHandoffRequester, reason, task, original string, minutes int) (output string, handled bool) {
	bridge, isBridge := requester.(agent.BuiltinBrowserBridge)
	if !isBridge {
		return "", false
	}
	timeout := time.Duration(t.cfg.AgentBrowserTimeoutMS) * time.Millisecond
	session := browserSessionKey(t.cfg, t.event)
	wait := time.Duration(minutes) * time.Minute

	// 扫码：把码抠出来私发，后台盯着扫。
	if qrishBrowserHandoff(reason) {
		if qr := agent.TryBuiltinBrowserQR(ctx, bridge, session, timeout); qr != nil {
			if out, err := t.startBrowserQRHandoff(ctx, bridge, session, reason, task, original, wait, qr); err == nil {
				return out, true
			}
		}
	}
	// 人机验证：先自己点，点掉了这一轮直接往下跑；点不掉就让模型自己截图
	// 看图操作，它也过不去才请人。
	if captchaishBrowserHandoff(reason) {
		if solved := agent.TryBuiltinBrowserCaptcha(ctx, bridge, session, timeout); solved != nil {
			body, err := json.Marshal(browserHandoffResult{OK: true, Message: "人机验证已经自动过了，不用主人动手，接着往下做"})
			if err != nil {
				return "", false
			}
			return string(body), true
		}
		if out, ok := t.llmBrowserSolveGuidance(reason); ok {
			return out, true
		}
	}
	// 验证码：私聊问本人要，回复到了再续跑。
	if codeishBrowserHandoff(reason) {
		if out, err := t.startBrowserCodeHandoff(ctx, reason, task, original, wait); err == nil {
			return out, true
		}
	}
	return "", false
}

// browserLLMSolveWindow 里同一个 reason 只放一次「你自己看图操作」：模型操作完
// 回来再调 browser_handoff 就是它也过不去，直接请人，免得指引→重调→指引转圈。
// 一轮对话最多几分钟，窗口盖过一轮就够了；隔得久的新任务照样先让模型试。
const browserLLMSolveWindow = 10 * time.Minute

func (r *Runtime) browserLLMSolveRecentlyTried(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	triedAt, ok := r.browserLLMSolveTried[key]
	return ok && time.Since(triedAt) < browserLLMSolveWindow
}

func (r *Runtime) noteBrowserLLMSolve(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.browserLLMSolveTried == nil {
		r.browserLLMSolveTried = map[string]time.Time{}
	}
	// 顺手清掉出窗口的，表不会只涨不跌。
	for k, at := range r.browserLLMSolveTried {
		if time.Since(at) >= browserLLMSolveWindow {
			delete(r.browserLLMSolveTried, k)
		}
	}
	r.browserLLMSolveTried[key] = time.Now()
}

// llmBrowserSolveGuidance 把自动点不掉的人机验证交回模型自己操作：截图看画面、
// 按坐标点，过了直接接着干——浏览器用的 browser_use 那一套，不走 LLM 就没有
// 兜底办法认图片点选这类挑战。只在窗口内放一次；扫码、要验证码这类模型自己办
// 不了的步骤不放。
func (t *dianaBrowserHandoffTool) llmBrowserSolveGuidance(reason string) (string, bool) {
	if qrishBrowserHandoff(reason) || codeishBrowserHandoff(reason) {
		return "", false
	}
	key := pendingBrowserAskKey(t.event) + "|" + strings.ToLower(reason)
	if t.runtime.browserLLMSolveRecentlyTried(key) {
		return "", false
	}
	t.runtime.noteBrowserLLMSolve(key)
	message := "自动点没有把这个验证过掉，页面上多半是要看图判断的那种（图片点选、复杂滑块等）。现在由你亲自操作：" +
		"① browser_screenshot 截图，看清验证要做什么、控件在哪里；" +
		"② 按截图上的坐标用 browser_click 的 x/y 去点（勾选框、每张目标图、确认/验证按钮，一次点不完就分几次点）；" +
		"③ 每操作一步再 screenshot 确认有没有进展；确认验证过了就直接接着做原任务，不用再调 browser_handoff；" +
		"④ 确实过不了的再调 browser_handoff，reason 写清真实原因（要手机/邮箱验证码就写要验证码、要扫码就写扫码）；滑块拖不动、截图内容你看不到、或反复两三步没有进展，都属于过不了，别死磕。"
	body, err := json.Marshal(browserHandoffResult{OK: true, Message: message})
	if err != nil {
		return "", false
	}
	return string(body), true
}

// startBrowserQRHandoff 把二维码私发给本人并挂上页面监听。发不出去返回错误，
// 由调用方回退到控制台交接。
func (t *dianaBrowserHandoffTool) startBrowserQRHandoff(ctx context.Context, bridge agent.BuiltinBrowserBridge, session, reason, task, original string, wait time.Duration, qr *agent.BrowserQRCode) (string, error) {
	minutes := int(wait / time.Minute)
	text := fmt.Sprintf("“%s”这步要你扫一下：用对应的 App 扫上面这个码，扫完确认后我这边自动接着做（%d 分钟内有效，码过期了我会重发新的）", reason, minutes)
	if qr.ConsentClicked > 0 {
		text = fmt.Sprintf("“%s”这步要你扫一下：协议我替你勾了，用对应的 App 扫上面这个码，扫完确认后我这边自动接着做（%d 分钟内有效，码过期了我会重发新的）", reason, minutes)
	}
	if _, err := t.runtime.deliverHandoffPrivately(ctx, t.event, text, qr.Image); err != nil {
		return "", err
	}
	job := browserHandoffJob{event: t.event, reason: reason, task: task, original: original, wait: wait}
	key := pendingBrowserAskKey(t.event)
	watchCtx, cancel := context.WithTimeout(context.Background(), wait+time.Minute)
	t.runtime.notePendingBrowserAsk(key, &pendingBrowserAsk{
		kind: "qr", job: job, cancel: cancel, expiresAt: time.Now().Add(wait),
	})
	runtime := t.runtime
	go func() {
		defer recoverGoroutinePanic("browser_handoff.watch_qr")
		runtime.watchBrowserHandoffQR(watchCtx, key, bridge, session, job, reason, minutes)
	}()
	notice := fmt.Sprintf("%s这一步要扫码：二维码已经私聊发给你了，用手机扫一下；扫完我自动接着做，不用回来点（%d 分钟内有效）", reason, minutes)
	body, err := json.Marshal(browserHandoffResult{OK: true, Notice: notice, Message: "二维码已私聊发给本人，后台监听页面等扫码"})
	return string(body), err
}

// watchBrowserHandoffQR 在后台盯扫码页：扫完走 done 唤醒续跑，超时走 expired 说一
// 声，码刷新就重截重发。浏览器停掉或新一轮交接顶上来时安静收摊。
func (r *Runtime) watchBrowserHandoffQR(ctx context.Context, key string, bridge agent.BuiltinBrowserBridge, session string, job browserHandoffJob, reason string, minutes int) {
	refresh := func(image string) bool {
		r.mu.Lock()
		ask := r.pendingBrowserAsks[key]
		if ask == nil || ask.resends >= browserAskMaxResends {
			r.mu.Unlock()
			return false
		}
		ask.resends++
		r.mu.Unlock()
		_, err := r.deliverHandoffPrivately(ctx, job.event, "码刷新了，扫这张新的", image)
		return err == nil
	}
	outcome := agent.WatchBuiltinBrowserQR(ctx, bridge, session, job.wait, refresh)
	r.dropPendingBrowserAsk(key)
	switch outcome {
	case "done":
		r.resumeAfterBrowserHandoff(job, browserHandoffDone)
	case "cancelled":
		// 浏览器没了或新一轮顶上来：不打扰，让人重新说一遍。
	default:
		_ = browserHandoffSend(r, context.Background(), job.event, fmt.Sprintf("“%s”那张二维码等了 %d 分钟也没扫上，先搁着了，需要的话再叫我", reason, minutes))
	}
}

// startBrowserCodeHandoff 私聊问本人要验证码，回复到达时由 consumeBrowserAnswer
// 带着答案唤醒。
func (t *dianaBrowserHandoffTool) startBrowserCodeHandoff(ctx context.Context, reason, task, original string, wait time.Duration) (string, error) {
	minutes := int(wait / time.Minute)
	text := fmt.Sprintf("“%s”需要验证码：收到后直接回给我（就是那一串数字），我填进去接着做；%d 分钟内有效", reason, minutes)
	if _, err := t.runtime.deliverHandoffPrivately(ctx, t.event, text, ""); err != nil {
		return "", err
	}
	job := browserHandoffJob{event: t.event, reason: reason, task: task, original: original, wait: wait}
	key := pendingBrowserAskKey(t.event)
	t.runtime.notePendingBrowserAsk(key, &pendingBrowserAsk{
		kind: "code", job: job, expiresAt: time.Now().Add(wait),
	})
	// 到期没人回就说一声，别无声无息地挂着——和控制台交接的 expired 一个道理。
	runtime := t.runtime
	time.AfterFunc(wait, func() {
		runtime.mu.Lock()
		ask := runtime.pendingBrowserAsks[key]
		still := ask != nil && ask.kind == "code" && time.Now().After(ask.expiresAt)
		if still {
			delete(runtime.pendingBrowserAsks, key)
		}
		runtime.mu.Unlock()
		if still {
			runtime.resumeAfterBrowserHandoff(job, browserHandoffExpired)
		}
	})
	notice := fmt.Sprintf("%s：验证码的事私聊问你了，收到直接回我就行（%d 分钟内有效）", reason, minutes)
	body, err := json.Marshal(browserHandoffResult{OK: true, Notice: notice, Message: "验证码请求已私聊发给本人，等回复"})
	return string(body), err
}
