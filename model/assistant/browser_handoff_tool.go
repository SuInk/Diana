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
	"github.com/SuInk/diana/model/llm"
)

// browser_handoff：机器人做到一半，碰上只能主人亲手做的一步（登录、扫码、输验证码、
// 过人机验证），请主人在 WebUI 的内置浏览器里接手。
//
// 照 Cloudflare Browser Run 的 handoff 和 OpenAI Operator 的做法：说清楚要人做什么，
// 人做完点「完成」，机器人接着做。区别在于一轮对话最多跑几分钟、每次工具调用最多一
// 分钟，不能让工具一直等着人。所以这个工具只登记请求、把说明当作这一轮的回复发出去，
// 这一轮就结束；主人点了「完成」或「做不了」，再由 resumeAfterBrowserHandoff 在原来
// 的对话里跑一轮，带着原话、待办和结果接着做。
const (
	dianaBrowserHandoffToolName = "browser_handoff"
	// browserHandoffTaskMaxRunes 是待办的长度上限：醒来时只看得到它，要写完整，但不是
	// 用来抄整段对话的。
	browserHandoffTaskMaxRunes = 1500
	// browserHandoffReasonMaxRunes 是「请主人做什么」的长度上限，它要显示在浏览器页上。
	browserHandoffReasonMaxRunes = 60
	defaultBrowserHandoffMinutes = 15
	maxBrowserHandoffMinutes     = 30
)

// 交接的结果，和 model/browserbox 的 Handoff* 常量一一对应。
const (
	browserHandoffDone      = "done"
	browserHandoffFailed    = "failed"
	browserHandoffExpired   = "expired"
	browserHandoffCancelled = "cancelled"
)

// browserHandoffRequester 是内置浏览器可选实现的交接登记，由 model/browserbox.Bot 实现。
type browserHandoffRequester interface {
	RequestHandoff(reason string, timeout time.Duration, done func(outcome string)) (string, error)
}

type dianaBrowserHandoffTool struct {
	runtime *Runtime
	event   MessageEvent
	cfg     BotConfig
}

func newDianaBrowserHandoffTool(r *Runtime, event MessageEvent, cfg BotConfig) *dianaBrowserHandoffTool {
	return &dianaBrowserHandoffTool{runtime: r, event: event, cfg: cfg}
}

func (t *dianaBrowserHandoffTool) Name() string { return dianaBrowserHandoffToolName }

// 怎么去控制台点「开始处理」「完成」写在发给主人的通知里，模型不需要知道。
func (t *dianaBrowserHandoffTool) Description() string {
	return `请主人亲手做一步你做不了的操作，如登录、扫码、验证码、人机验证、确认付款。` +
		`先在内置浏览器打开那一页再调用；调用后本轮结束，主人处理完你会被叫醒，届时只看得到 task 和原消息。` +
		`自己能做完的别调；主人说过做不了的同一步别再请。人机验证会先自动试着过，过不了会让你自己截图操作，` +
		`再不行才请主人；扫码会把二维码私聊发给本人、扫完自动继续；短信邮箱验证码会私聊问本人要，回复到了自动填进去继续。`
}

func (t *dianaBrowserHandoffTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"reason", "task"}, map[string]any{
		"reason":       toolStringParam(fmt.Sprintf("请主人做什么的动宾短语，如「登录小红书」，≤%d 字", browserHandoffReasonMaxRunes)),
		"task":         toolStringParam("写给醒来的自己：主人要什么、做到哪、接下来怎么做、最后回复什么"),
		"wait_minutes": toolIntParam(fmt.Sprintf("最多等几分钟，默认 %d", defaultBrowserHandoffMinutes), 1, maxBrowserHandoffMinutes),
	})
}

type browserHandoffResult struct {
	OK      bool   `json:"ok"`
	Notice  string `json:"notice,omitempty"`
	Message string `json:"message"`
}

// captchaishBrowserHandoff 判断这次交接是不是「过人机验证」那一步：是的话先自动试
// 着过，过了就不用叫醒主人。识别宽一点没事——页面上没认出验证码组件时照旧交接，
// 只是多花一两秒扫一遍。
var browserHandoffCaptchaPattern = regexp.MustCompile(`验证码|人机|滑块|验证|captcha|verif|robot|turnstile|recaptcha|hcaptcha|challenge`)

func captchaishBrowserHandoff(reason string) bool {
	return browserHandoffCaptchaPattern.MatchString(strings.ToLower(reason))
}

// browserHandoffJob 是交接有了结果之后接着做要用的东西。只存在内存里：Diana 重启之后
// 等着的交接就没了，主人点「完成」也叫不醒机器人，得重新说一遍。
// answer 是本人直接在聊天里给的东西（验证码那类）：非空时唤醒语用它代替
// 「主人点完了」的说法。
type browserHandoffJob struct {
	event    MessageEvent
	reason   string
	task     string
	original string
	wait     time.Duration
	answer   string
}

func (t *dianaBrowserHandoffTool) Run(ctx context.Context, input map[string]any) (string, error) {
	reason := strings.Trim(strings.TrimSpace(inputString(input, "reason")), "。.")
	task := strings.TrimSpace(inputString(input, "task"))
	if reason == "" || task == "" {
		return "", fmt.Errorf("reason 和 task 都要写：reason 是请主人做什么，task 是交接之后你要接着做完的事")
	}
	if n := len([]rune(reason)); n > browserHandoffReasonMaxRunes {
		return "", fmt.Errorf("reason 有 %d 字，超过 %d 字；只写请主人做的那一步，别的写进 task", n, browserHandoffReasonMaxRunes)
	}
	if n := len([]rune(task)); n > browserHandoffTaskMaxRunes {
		return "", fmt.Errorf("task 有 %d 字，超过 %d 字；写要点就够了", n, browserHandoffTaskMaxRunes)
	}
	minutes := min(chatHistoryCount(input, "wait_minutes", defaultBrowserHandoffMinutes), maxBrowserHandoffMinutes)
	requester, ok := t.runtime.browserBoxFor(t.cfg).(browserHandoffRequester)
	if !ok {
		return "", fmt.Errorf("内置浏览器没有打开，没法请主人在里面操作；可以直接在对话里告诉主人要他做什么")
	}
	original := firstNonEmpty(strings.TrimSpace(PlainText(t.event.Segments)), strings.TrimSpace(t.event.RawMessage))
	// 能在对话里办的先办：扫码私发码、验证码私聊问、人机验证先自己点，都成了就
	// 不用去控制台请人。详见 browser_handoff_conversation.go。
	if output, handled := t.tryConversationalHandoff(ctx, requester, reason, task, original, minutes); handled {
		return output, nil
	}
	job := browserHandoffJob{
		event:    t.event,
		reason:   reason,
		task:     task,
		original: original,
		wait:     time.Duration(minutes) * time.Minute,
	}
	runtime := t.runtime
	if _, err := requester.RequestHandoff(reason, job.wait, func(outcome string) {
		runtime.resumeAfterBrowserHandoff(job, outcome)
	}); err != nil {
		return "", err
	}
	notice := fmt.Sprintf("%s这一步得你亲手来：打开控制台的「浏览器」页点「开始处理」，弄好了点「完成」，我接着往下做（%d 分钟内有效）",
		reason, minutes)
	body, err := json.Marshal(browserHandoffResult{OK: true, Notice: notice, Message: "已经请主人接手，这一轮到此结束"})
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// TerminalResult 让这一轮以交接说明收尾：说明是固定的一段话，保证主人一定看得到去哪、
// 点什么；模型再补一句只会重复。
func (t *dianaBrowserHandoffTool) TerminalResult(output string) (string, bool) {
	var result browserHandoffResult
	if err := json.Unmarshal([]byte(output), &result); err != nil || !result.OK || strings.TrimSpace(result.Notice) == "" {
		return "", false
	}
	return result.Notice, true
}

var _ agent.TerminalResultTool = (*dianaBrowserHandoffTool)(nil)

// 发消息和跑一轮回复，测试里替换掉。
var (
	browserHandoffSend = func(r *Runtime, ctx context.Context, event MessageEvent, text string) error {
		return r.send(ctx, event, text)
	}
	browserHandoffReply = func(r *Runtime, ctx context.Context, cfg BotConfig, event MessageEvent, relationship RelationshipPolicy, messages []llm.Message, tools ...agent.Tool) (string, error) {
		return r.generateReply(ctx, cfg, event, relationship, messages, nil, tools...)
	}
)

// resumeAfterBrowserHandoff 在交接有了结果之后，回到原来的对话接着做。
func (r *Runtime) resumeAfterBrowserHandoff(job browserHandoffJob, outcome string) {
	ctx := context.Background()
	switch outcome {
	case browserHandoffCancelled:
		// 被新的交接顶掉，或者浏览器停了：机器人已经换了做法，不用再叫醒它。
		return
	case browserHandoffExpired:
		// 没人处理不值得再跑一轮模型，说一声就好。
		_ = browserHandoffSend(r, ctx, job.event, fmt.Sprintf("「%s」那一步等了 %d 分钟没人处理，先搁着了，需要的话再叫我",
			job.reason, int(job.wait/time.Minute)))
		return
	case browserHandoffDone, browserHandoffFailed:
	default:
		return
	}
	cfg := r.effectiveConfigForEvent(job.event)
	runCtx := ctx
	relationship := r.relationshipPolicy(runCtx, job.event)
	// 工具只挂给主人；这里再核一遍，配置在这期间改过也不会让别人借到这一轮。
	if !relationship.Owner {
		return
	}
	result := fmt.Sprintf("主人已经在内置浏览器里做完了「%s」，浏览器交还给你了。先确认页面确实到了该到的状态（比如已经登录），再接着把待办做完，最后把结果告诉主人。", job.reason)
	if job.answer != "" {
		result = fmt.Sprintf("「%s」要的东西主人已经直接在聊天里发来了：%s。用 browser 的 type 把它填进页面对应的输入框，确认进入下一步，再接着把待办做完，最后把结果告诉主人。", job.reason, job.answer)
	}
	if outcome == browserHandoffFailed {
		result = fmt.Sprintf("主人表示「%s」这一步做不了。不要再为同一步请主人接手；能换个办法就换，换不了就简短告诉主人现在卡在哪。", job.reason)
	}
	messages := []llm.Message{
		{
			Role: llm.RoleSystem,
			Content: r.systemPromptWithRelationship(job.event, nil, false, relationship) +
				"\n本次是浏览器交接之后接着做：你之前做到一半，请主人在内置浏览器里亲手做了一步，现在有了结果。" +
				"按待办接着把事情做完，最终只返回要发给主人的内容，保持当前人设和自然语气。",
		},
		{
			Role: llm.RoleUser,
			Content: fmt.Sprintf("【当前需要回复的消息】\n接着做之前的事。当前时间：%s。\n主人原来那条消息：%s\n交接前你记下的待办：%s\n交接结果：%s",
				formatZonedTime(time.Now().In(profileLocation(job.event.ProfileID)), "2006-01-02 15:04:05"), firstNonEmpty(job.original, "（没有文字）"), job.task, result),
		},
	}
	reply, err := browserHandoffReply(r, runCtx, cfg, job.event, relationship, messages, newDianaBrowserHandoffTool(r, job.event, cfg))
	if err != nil || strings.TrimSpace(reply) == "" {
		detail := "没有生成结果"
		if err != nil {
			detail = err.Error()
			if runes := []rune(detail); len(runes) > 120 {
				detail = string(runes[:120]) + "…"
			}
		}
		_ = browserHandoffSend(r, ctx, job.event, "浏览器那一步收到了，但接着做的时候出错了："+detail)
		return
	}
	_ = browserHandoffSend(r, ctx, job.event, reply)
}
