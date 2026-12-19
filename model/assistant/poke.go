// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/applog"
)

// 戳一戳（QQ 里也叫拍一拍）。以前机器人只会被戳后回一句「戳我干嘛」，自己从不戳人。
//
// 人用戳一戳是顺手的：被戳了戳回去、叫人没回再戳一下、开完玩笑戳一下、对方说累了
// 轻轻戳一下、说晚安时戳一下代替打字、提醒到点先戳一下。所以它不是一条指令，而是
// 回复时可以顺带做的动作，由模型按场景判断；程序只管三件事：只戳当前对话里能确认
// 身份的人、同一个人不连着戳、同一个会话里总量不刷屏。
const (
	dianaPokeToolName = "poke"
	// pokeSendPersonCooldown 是同一个会话里同一个人两次被戳的最小间隔。
	pokeSendPersonCooldown = 60 * time.Second
	// pokeSendSessionWindow 内同一个会话最多戳 pokeSendSessionLimit 次。
	pokeSendSessionWindow = 10 * time.Minute
	pokeSendSessionLimit  = 3
)

const (
	pokeSceneChat     = "chat"
	pokeSceneBack     = "poke_back"
	pokeSceneReminder = "reminder"
)

var errPokeRateLimited = fmt.Errorf("刚戳过这个人，或者这里最近戳得太多了，这次先不戳")

// sendPoke 戳一下 target。scene 只用于日志，方便统计各场景的触发率。
func (r *Runtime) sendPoke(ctx context.Context, event MessageEvent, target, scene string) (string, error) {
	target = strings.TrimSpace(target)
	action, err := r.sendPokeUnlogged(ctx, event, target)
	r.recordPokeSent(ctx, event, target, scene, action, err)
	if err == nil {
		r.rememberSentPoke(event, target)
	}
	return action, err
}

func (r *Runtime) sendPokeUnlogged(ctx context.Context, event MessageEvent, target string) (string, error) {
	if !IsOneBotPlatform(r.currentPlatform(event)) {
		return "", fmt.Errorf("当前平台不支持戳一戳")
	}
	if err := validatePlatformTargetID(target); err != nil {
		return "", err
	}
	cfg := r.effectiveConfigForEvent(event)
	if selfID := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount)); selfID != "" && target == selfID {
		return "", fmt.Errorf("不能戳机器人自己")
	}
	if !r.claimPokeSend(event, target, time.Now()) {
		return "", errPokeRateLimited
	}
	groupID := ""
	if event.Kind == EventKindGroup {
		groupID = strings.TrimSpace(event.GroupID)
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return r.dispatchPoke(callCtx, event, groupID, target)
}

// dispatchPoke 按 OneBot 实现的常见命名依次尝试：多数实现用 group_poke /
// friend_poke，部分实现只认 send_poke。
func (r *Runtime) dispatchPoke(ctx context.Context, event MessageEvent, groupID, target string) (string, error) {
	type attempt struct {
		action string
		params map[string]any
	}
	var attempts []attempt
	if groupID != "" {
		params := map[string]any{"group_id": oneBotIDParam(groupID), "user_id": oneBotIDParam(target)}
		attempts = []attempt{{"group_poke", params}, {"send_poke", params}}
	} else {
		params := map[string]any{"user_id": oneBotIDParam(target)}
		attempts = []attempt{{"friend_poke", params}, {"send_poke", params}}
	}
	var errs []string
	for _, candidate := range attempts {
		if _, err := r.callOneBotAPIForEvent(ctx, event, candidate.action, candidate.params); err == nil {
			return candidate.action, nil
		} else {
			errs = append(errs, candidate.action+": "+err.Error())
		}
		if ctx.Err() != nil {
			break
		}
	}
	return "", fmt.Errorf("%s", strings.Join(errs, "；"))
}

// claimPokeSend 同时检查单人冷却和会话总量，通过才占用额度。
func (r *Runtime) claimPokeSend(event MessageEvent, target string, now time.Time) bool {
	session := sessionKey(event)
	personKey := session + "|" + target
	r.pokeMu.Lock()
	defer r.pokeMu.Unlock()
	if r.pokeLastSent == nil {
		r.pokeLastSent = map[string]time.Time{}
	}
	if r.pokeSessionSent == nil {
		r.pokeSessionSent = map[string][]time.Time{}
	}
	if last, ok := r.pokeLastSent[personKey]; ok && now.Sub(last) < pokeSendPersonCooldown {
		return false
	}
	recent := r.pokeSessionSent[session][:0]
	for _, at := range r.pokeSessionSent[session] {
		if now.Sub(at) < pokeSendSessionWindow {
			recent = append(recent, at)
		}
	}
	if len(recent) >= pokeSendSessionLimit {
		r.pokeSessionSent[session] = recent
		return false
	}
	r.pokeLastSent[personKey] = now
	r.pokeSessionSent[session] = append(recent, now)
	for key, at := range r.pokeLastSent {
		if now.Sub(at) > time.Hour {
			delete(r.pokeLastSent, key)
		}
	}
	return true
}

func (r *Runtime) recordPokeSent(ctx context.Context, event MessageEvent, target, scene, action string, err error) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	entry := applog.Entry{
		Kind:    applog.KindOperation,
		Level:   applog.LevelInfo,
		Action:  "poke_sent",
		Message: "机器人戳了一下对方",
		Actor:   oneBotEventActor(event),
		Target:  target,
		Metadata: map[string]any{
			"group_id": event.GroupID,
			"user_id":  target,
			"scene":    scene,
			"action":   action,
		},
		CreatedAt: time.Now(),
	}
	if err != nil {
		entry.Message = "戳一戳没有发出"
		entry.Detail = err.Error()
		entry.Metadata["skipped"] = err == errPokeRateLimited
		if err != errPokeRateLimited {
			entry.Kind = applog.KindError
			entry.Level = applog.LevelError
		}
	}
	_ = writer.AppendLog(ctx, entry)
}

// dianaPokeTool 让回复时可以顺手戳一下对话里的人。
type dianaPokeTool struct {
	runtime *Runtime
	event   MessageEvent
}

func newDianaPokeTool(runtime *Runtime, event MessageEvent) agent.Tool {
	tool := &dianaPokeTool{runtime: runtime, event: event}
	if isPokeHistoryEvent(event) {
		return &pokeBackTool{tool}
	}
	return tool
}

// 只在被戳这轮，成功戳回就已经回应完了。普通聊天中顺手戳人仍可继续回答。
type pokeBackTool struct{ *dianaPokeTool }

func (*pokeBackTool) Description() string {
	return "戳一戳。user_id 默认为当前发送者。成功后本轮结束，失败不重试。"
}

func (*pokeBackTool) TerminalResult(string) (string, bool) { return "", true }

func (t *dianaPokeTool) Name() string { return dianaPokeToolName }

func (t *dianaPokeTool) CatalogDescription() string {
	return "戳一戳，user_id 默认为当前发送者。"
}

func (t *dianaPokeTool) Description() string {
	return chatLunaPokeAction + "\nid 对应 user_id，默认当前发送者。超频会被拒，拒了别重试。"
}

func (t *dianaPokeTool) InputSchema() map[string]any {
	return withOwnerTargetParams(toolObjectSchema(nil, map[string]any{
		"user_id": toolStringParam("发送者、被引用或被 @ 者的账号，默认发送者"),
	}))
}

func (t *dianaPokeTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("戳一戳：运行时不可用")
	}
	scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input)
	if err != nil {
		return "", err
	}
	if moved {
		scoped := *t
		scoped.event = scopedEvent
		t = &scoped
	}
	target := strings.TrimSpace(configToolString(input, "user_id"))
	if target == "" {
		target = strings.TrimSpace(t.event.UserID)
	}
	// 主人指定别的群时没有「当前消息」可对照，戳谁由主人点名。
	if !moved && !pokeTargetInEvent(t.event, target) {
		return "", fmt.Errorf("只能戳当前消息的发送者、被引用的人或被 @ 的人")
	}
	scene := pokeSceneChat
	if isPokeHistoryEvent(t.event) {
		scene = pokeSceneBack
	}
	action, err := t.runtime.sendPoke(ctx, t.event, target, scene)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`{"ok":true,"user_id":%q,"action":%q,"message":"已经戳了对方一下，正文里不要再说我戳了你。"}`, target, action), nil
}

// pokeTargetInEvent 核对目标确实出现在当前这条消息里。
func pokeTargetInEvent(event MessageEvent, target string) bool {
	target = strings.TrimSpace(target)
	if target == "" {
		return false
	}
	if target == strings.TrimSpace(event.UserID) {
		return true
	}
	if event.Quoted != nil && target == strings.TrimSpace(event.Quoted.UserID) {
		return true
	}
	for _, mentioned := range mentionedUserIDs(event.Segments) {
		if target == strings.TrimSpace(mentioned) {
			return true
		}
	}
	return false
}
