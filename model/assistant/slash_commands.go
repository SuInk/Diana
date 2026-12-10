// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

type parsedSlashCommand struct {
	name string
	args string
}

var registeredSlashCommands = map[string]bool{
	"help":    true,
	"status":  true,
	"new":     true,
	"stop":    true,
	"compact": true,
	"box":     true,
	"task":    true,
	"model":   true,
	"recall":  true,
	"remove":  true,
	"bind":    true,
}

// parseSlashControlCommand 解析统一斜杠控制指令：
//   - 忽略编辑消息、机器人自身或其它机器人消息、带图片/文件等非纯文本消息；
//   - 私聊支持直接发 /cmd 或 /cmd@本机用户名；
//   - 群聊必须显式指向本机（/cmd@本机用户名、@本机用户名 /cmd、OneBot @本机 /cmd，或直接引用回复本机消息发 /cmd）；
//   - 群聊里无引用且未点名本机的单独 /cmd、引用他人消息发的单独 /cmd、/cmd@其它机器人 或 @其它账号 /cmd 一律静默忽略。
func (r *Runtime) parseSlashControlCommand(event MessageEvent, fallbackText string) (parsedSlashCommand, bool) {
	parsed, addressedSelf, isRegistered := r.inspectSlashControlCommand(event, fallbackText)
	if !isRegistered || !addressedSelf {
		return parsedSlashCommand{}, false
	}
	return parsed, true
}

// isSlashControlCommand 报告这条消息是不是发给本机的已注册斜杠指令（不含由 handleIdentityBind 提前处理的 /bind）。
func (r *Runtime) isSlashControlCommand(event MessageEvent, fallbackText string) bool {
	parsed, ok := r.parseSlashControlCommand(event, fallbackText)
	return ok && parsed.name != "bind"
}

// isIgnoredSlashCommand 报告这条消息是不是应当静默忽略的已注册斜杠指令（例如群聊里未点名本机的
// 单独 /new、/status，发给其它机器人的 /cmd@other_bot，或关掉「响应普通成员的指令」后普通成员
// 发的指令）：不执行、不回权限提示、不进上下文或主动接话。
func (r *Runtime) isIgnoredSlashCommand(event MessageEvent, fallbackText string) bool {
	if r == nil || event.Outbound || event.selfSent || r.isSelfMessage(event) {
		return false
	}
	if event.Kind != EventKindGroup && event.Kind != EventKindPrivate {
		return false
	}
	parsed, addressedSelf, isRegistered := r.inspectSlashControlCommand(event, fallbackText)
	if !isRegistered {
		rawEvent := event
		rawEvent.Edited = false
		rawEvent.SenderIsBot = false
		_, _, rawRegistered := r.inspectSlashControlCommand(rawEvent, fallbackText)
		return rawRegistered
	}
	if parsed.name == "bind" {
		return false
	}
	if !addressedSelf {
		return true
	}
	return r.ignoresMemberCommand(event)
}

// ignoresMemberCommand 报告这条指令是不是该当没看见：关掉「响应普通成员的指令」后，普通
// 成员发的斜杠指令、/bind、#diana 一律不理——回一句权限不足就等于承认自己是机器人。
func (r *Runtime) ignoresMemberCommand(event MessageEvent) bool {
	cfg := r.effectiveConfigForEvent(event)
	return !memberCommandsEnabled(cfg) && !cfg.IsManagerEvent(event)
}

func (r *Runtime) inspectSlashControlCommand(event MessageEvent, fallbackText string) (parsed parsedSlashCommand, addressedSelf bool, isRegistered bool) {
	if r == nil || event.Edited || event.SenderIsBot || event.Outbound || event.selfSent || r.isSelfMessage(event) {
		return parsedSlashCommand{}, false, false
	}
	if event.Kind != EventKindGroup && event.Kind != EventKindPrivate {
		return parsedSlashCommand{}, false, false
	}
	cfg := r.effectiveConfigForEvent(event)
	botID := firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount))

	segments := event.Segments
	if len(segments) == 0 {
		raw := firstNonEmpty(event.RawMessage, fallbackText)
		if strings.Contains(raw, "[CQ:") {
			segments = CQToSegments(raw)
		}
	}

	var body string
	explicitSelfPrefix := false
	explicitOtherPrefix := false
	if len(segments) > 0 {
		expanded := make([]MessageSegment, 0, len(segments))
		for _, segment := range segments {
			if segment.Type == "text" && strings.Contains(segment.Data["text"], "[CQ:") {
				expanded = append(expanded, CQToSegments(segment.Data["text"])...)
			} else {
				expanded = append(expanded, segment)
			}
		}
		var sb strings.Builder
		startedText := false
		for _, segment := range expanded {
			switch segment.Type {
			case "reply":
				continue
			case "at":
				qq := strings.TrimSpace(segment.Data["qq"])
				if botID != "" && qq == botID {
					// 「/status @机器人」：@ 写在指令后面同样是点名本机，摘掉它，不算参数。
					explicitSelfPrefix = true
					sb.WriteByte(' ')
					continue
				}
				if !startedText {
					explicitOtherPrefix = true
					continue
				}
				sb.WriteString(" @")
				sb.WriteString(qq)
				sb.WriteByte(' ')
			case "text":
				chunk := segment.Data["text"]
				if strings.TrimSpace(chunk) != "" {
					startedText = true
				}
				sb.WriteString(chunk)
			default:
				return parsedSlashCommand{}, false, false
			}
		}
		body = strings.TrimSpace(sb.String())
	} else {
		body = strings.TrimSpace(firstNonEmpty(fallbackText, event.RawMessage))
	}
	if body == "" {
		return parsedSlashCommand{}, false, false
	}

	if stripped, matchedSelf, matchedAnyMention := stripLeadingUsernameMention(body, event); matchedAnyMention {
		body = stripped
		if matchedSelf {
			explicitSelfPrefix = true
		} else {
			explicitOtherPrefix = true
		}
	}
	if body == "" {
		return parsedSlashCommand{}, false, false
	}

	head, rest := splitFirstCommandToken(body)
	if !strings.HasPrefix(head, "/") {
		return parsedSlashCommand{}, false, false
	}
	if stripped, matchedSelf := stripTrailingSelfUsernameMention(rest, event); matchedSelf {
		rest = stripped
		explicitSelfPrefix = true
	}
	cmd, target, hasTarget := strings.Cut(strings.TrimPrefix(head, "/"), "@")
	name := strings.ToLower(strings.TrimSpace(cmd))
	if !registeredSlashCommands[name] {
		return parsedSlashCommand{}, false, false
	}
	parsed = parsedSlashCommand{name: name, args: rest}
	if explicitOtherPrefix {
		return parsed, false, true
	}
	if hasTarget {
		if target == "" || !matchesSlashBotTarget(event, botID, target) {
			return parsed, false, true
		}
		explicitSelfPrefix = true
	}
	if event.Kind == EventKindPrivate {
		return parsed, true, true
	}
	addressedSelf = explicitSelfPrefix || explicitlyRepliesToBot(event, cfg)
	return parsed, addressedSelf, true
}

func stripLeadingUsernameMention(body string, event MessageEvent) (rest string, matchedSelf bool, matchedMention bool) {
	head, tail := splitFirstCommandToken(body)
	if !strings.HasPrefix(head, "@") || tail == "" {
		return body, false, false
	}
	target := strings.TrimPrefix(head, "@")
	if target == "" {
		return body, false, false
	}
	return tail, usernameMentionsSelf(event, target), true
}

// stripTrailingSelfUsernameMention 处理纯文本里写在指令后面的「@本机用户名」（Telegram 这类
// 平台的 @ 是正文的一部分，没有单独的 at 段）。只摘末尾那个、而且只认本机：后置 @ 指向别人时
// 原样留在参数里，群聊照旧判为没点名本机，多机器人群里单独 /cmd 不抢答的规则不变。
func stripTrailingSelfUsernameMention(args string, event MessageEvent) (string, bool) {
	args = strings.TrimSpace(args)
	idx := strings.LastIndexFunc(args, unicode.IsSpace)
	last := args[idx+1:]
	if !strings.HasPrefix(last, "@") {
		return args, false
	}
	target := strings.TrimPrefix(last, "@")
	if target == "" || !usernameMentionsSelf(event, target) {
		return args, false
	}
	return strings.TrimSpace(args[:idx+1]), true
}

func usernameMentionsSelf(event MessageEvent, target string) bool {
	if selfUsername := strings.TrimPrefix(strings.TrimSpace(event.SelfUsername), "@"); selfUsername != "" && strings.EqualFold(selfUsername, target) {
		return true
	}
	for _, mention := range event.MentionTargets {
		if mention.Target == "self" && strings.TrimSpace(mention.Username) != "" &&
			strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(mention.Username), "@"), target) {
			return true
		}
	}
	return false
}

func splitFirstCommandToken(text string) (string, string) {
	text = strings.TrimSpace(text)
	for idx, r := range text {
		if unicode.IsSpace(r) {
			return text[:idx], strings.TrimSpace(text[idx:])
		}
	}
	return text, ""
}

func matchesSlashBotTarget(event MessageEvent, botID string, target string) bool {
	target = strings.TrimPrefix(strings.TrimSpace(target), "@")
	if target == "" {
		return false
	}
	for _, mention := range event.MentionTargets {
		username := strings.TrimPrefix(strings.TrimSpace(mention.Username), "@")
		if username == "" || !strings.EqualFold(username, target) {
			continue
		}
		if mention.Target == "self" {
			return true
		}
		if mention.Target == "other" {
			return false
		}
	}
	if selfUsername := strings.TrimPrefix(strings.TrimSpace(event.SelfUsername), "@"); selfUsername != "" {
		return strings.EqualFold(selfUsername, target)
	}
	if botID != "" && strings.EqualFold(botID, target) {
		return true
	}
	return false
}

func mayContainRegisteredSlashCommand(event MessageEvent) bool {
	raw := strings.ToLower(firstNonEmpty(PlainText(event.Segments), event.RawMessage))
	if !strings.Contains(raw, "/") {
		return false
	}
	for name := range registeredSlashCommands {
		if strings.Contains(raw, "/"+name) {
			return true
		}
	}
	return false
}

func slashManagerDeniedReply(cfg BotConfig) string {
	if len(cfg.AdminIDs) == 0 {
		return "权限不足：此操作仅限主人。"
	}
	return "权限不足：此操作仅限主人或管理员。"
}

func requireSlashManager(cfg BotConfig, event MessageEvent) (string, bool) {
	if cfg.IsManagerEvent(event) {
		return "", true
	}
	return slashManagerDeniedReply(cfg), false
}

// handleInboundSlashCommand 在进入持久入站队列前拦截并执行统一斜杠指令，确保不被本会话
// 在途长任务阻塞，且控制指令与控制回执均不写入上下文历史。
func (r *Runtime) handleInboundSlashCommand(ctx context.Context, event MessageEvent) (bool, error) {
	if event.Quoted == nil && len(replyReferenceIDs(event.Segments)) > 0 && mayContainRegisteredSlashCommand(event) {
		event = r.enrichReplyReference(ctx, event)
	}
	if r.isIgnoredSlashCommand(event, "") {
		return true, nil
	}
	parsed, ok := r.parseSlashControlCommand(event, "")
	if !ok || parsed.name == "bind" {
		return false, nil
	}
	cfg := r.effectiveConfigForEvent(event)
	if event.Kind == EventKindGroup && !r.admitsGroupScope(cfg, event) {
		return false, nil
	}
	session := sessionKey(event)
	if !r.claimControlMessageID(session, event.MessageID) {
		return true, nil
	}
	_, muted := r.botMutedForReply(event)
	if muted && parsed.name != "recall" && !cfg.IsManagerEvent(event) {
		return true, nil
	}
	execCtx, execCancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer execCancel()
	reply := r.executeSlashControlCommand(execCtx, event, parsed)
	record := r.decisionEventRecord(event, "/"+parsed.name, "replied")
	record.Reason = "会话控制命令 /" + parsed.name
	record.Reply = reply
	r.record(record)
	if muted || reply == "" {
		return true, nil
	}
	sendCtx, sendCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer sendCancel()
	sendCtx = withoutOutboundContextRemember(withoutReplyTriggerGate(sendCtx))
	if err := r.ReplyPlainText(sendCtx, event, reply); err != nil {
		return true, err
	}
	return true, nil
}

// handleSlashControlCommand 供直接调用 replyTo / WebChat 等不经过 HandleEvent 的入口复用。
func (r *Runtime) handleSlashControlCommand(ctx context.Context, event MessageEvent, text string) (string, bool) {
	if event.Quoted == nil && len(replyReferenceIDs(event.Segments)) > 0 && mayContainRegisteredSlashCommand(event) {
		event = r.enrichReplyReference(ctx, event)
	}
	parsed, ok := r.parseSlashControlCommand(event, text)
	if !ok || parsed.name == "bind" {
		return "", false
	}
	if r.ignoresMemberCommand(event) {
		return "", true
	}
	if !r.claimControlMessageID(sessionKey(event), event.MessageID) {
		return "", true
	}
	return r.executeSlashControlCommand(ctx, event, parsed), true
}

func (r *Runtime) executeSlashControlCommand(ctx context.Context, event MessageEvent, parsed parsedSlashCommand) string {
	cfg := r.effectiveConfigForEvent(event)
	switch parsed.name {
	case "help":
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		if parsed.args != "" {
			return "用法：/help"
		}
		return renderSlashHelp()
	case "status":
		// 普通成员也能用，看裁剪版；关掉成员指令时根本走不到这里（见 isIgnoredSlashCommand）。
		manager := cfg.IsManagerEvent(event)
		if parsed.args != "" {
			return "用法：/status"
		}
		return r.renderSlashStatus(ctx, event, manager)
	case "new":
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		if parsed.args != "" {
			return "用法：/new"
		}
		code, err := r.resetSession(event, true)
		if err != nil {
			log.Printf("diana /new session reset failed (code=%s): %v", code, err)
			switch code {
			case "busy":
				return "正在重置会话，请稍候。"
			case "stopping":
				return "服务正在停止，无法开启新会话。"
			default:
				return "开启新会话失败，请稍后重试。"
			}
		}
		return "已开启新会话，当前上下文已清空。"
	case "stop":
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		if parsed.args != "" {
			return "用法：/stop"
		}
		return r.runSlashStop(event)
	case "compact":
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		if parsed.args != "" {
			return "用法：/compact"
		}
		return r.runSlashCompact(event)
	case "box":
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		if !strings.EqualFold(parsed.args, "reset") {
			return "用法：/box reset"
		}
		if err := r.resetSessionBox(event); err != nil {
			log.Printf("diana /box reset failed: %v", err)
			return "重置工作区容器失败，请稍后重试。"
		}
		return "已重置当前会话的工作区容器，聊天上下文保留。"
	case "task":
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		return r.runSlashTask(ctx, event, parsed.args)
	case "model":
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		if parsed.args != "" {
			return "用法：/model"
		}
		return r.renderLLMProfiles()
	case "remove":
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		if parsed.args != "" {
			return "用法：/remove（请引用要移除的表情包图片发送）"
		}
		return runOwnerStickerRemove(ctx, r, event)
	case "recall":
		if parsed.args != "" {
			return "用法：/recall（群聊中引用要撤回的消息发送）"
		}
		return r.executeRecallSlashCommand(ctx, event)
	default:
		return ""
	}
}

func renderSlashHelp() string {
	return strings.Join([]string{
		"可用指令（私聊直接发；群聊需 @我、/指令@机器人 或引用我的消息）：",
		"- /help：查看指令列表",
		"- /status：查看运行状态、当前模型、缓存命中率与上下文占用（群成员可用）",
		"- /new：中断在途任务并开启新会话（清空上下文与工作区容器）",
		"- /stop：中断本会话正在进行的回复与后台任务（保留上下文）",
		"- /compact：将当前会话较早消息压缩为摘要",
		"- /box reset：仅重置本会话工作区容器（保留上下文）",
		"- /task [status] | /task cancel <任务ID|all>：查看或取消后台任务",
		"- /model：查看当前模型配置列表",
		"- /remove：引用表情包图片发送，移出表情包库并拉黑",
		"- /recall：群聊引用消息发送，撤回该消息（群成员可用）",
		"- /bind [8位验证码]：私聊跨平台关联账号",
	}, "\n")
}

// memberCommandsEnabled 报告理不理普通成员发的指令；未配置时默认开启。
func memberCommandsEnabled(cfg BotConfig) bool {
	return boolValue(cfg.MemberCommandsEnabled, true)
}

// configuredChatModelLabel 返回「配置名 / 模型 ID」，给主人和管理员看。
func (r *Runtime) configuredChatModelLabel(cfg BotConfig) string {
	name, model := r.configuredChatModel(cfg)
	switch {
	case name != "" && model != "":
		return name + " / " + model
	case model != "":
		return model
	default:
		return name
	}
}

// configuredChatModel 返回聊天主模型的配置名和模型 ID。
func (r *Runtime) configuredChatModel(cfg BotConfig) (name string, model string) {
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	if store == nil {
		return "", ""
	}
	set := store.Profiles().WithDefaults()
	var profiles []llm.Profile
	if len(cfg.ModelRoles) > 0 {
		profiles, _ = r.roleBoundProfiles(PurposeReply, set, llm.GroupChat, cfg.ModelRoles)
	}
	if len(profiles) == 0 {
		profiles, _ = r.roleBoundProfiles(PurposeReply, set, llm.GroupChat)
	}
	if len(profiles) == 0 {
		profiles = llmProfilesInGroup(set, llm.GroupChat)
	}
	if len(profiles) == 0 {
		if first, ok := set.FirstProfile(); ok {
			profiles = []llm.Profile{first}
		}
	}
	if len(profiles) == 0 {
		return "", ""
	}
	primary := profiles[0]
	return strings.TrimSpace(primary.Name), strings.TrimSpace(primary.Config.Model)
}

// renderSlashStatus 拼 /status 的回复。full 给主人和管理员：带模型配置名、供应商和全进程
// 的活跃回复数。普通成员看到的是裁剪版：只有本会话自己的数据和模型 ID，不露配置名
// （常带着账号或用途备注）、供应商和其它会话的运行情况。
func (r *Runtime) renderSlashStatus(ctx context.Context, event MessageEvent, full bool) string {
	now := r.clock()
	cfg := r.effectiveConfigForEvent(event)
	card := statusCardText(r.currentBuildInfo(), now)
	session := sessionKey(event)
	contextCount := len(r.contextHistory(event))
	subagents := len(r.sessionSubagentStatuses(session))

	replyRec, hasReplyRec := r.replyContexts.sessionRecord(replySessionKey(event), now)

	var configuredModel string
	if full {
		configuredModel = r.configuredChatModelLabel(cfg)
	} else {
		_, configuredModel = r.configuredChatModel(cfg)
	}
	lastModel := ""
	lastProvider := ""
	if hasReplyRec && replyRec.model != "" {
		lastModel = replyRec.model
		if full {
			lastProvider = replyRec.provider
		}
	}

	modelLine := "未配置"
	switch {
	case lastModel != "" && configuredModel != "":
		if configuredModel == lastModel || strings.HasSuffix(configuredModel, "/ "+lastModel) {
			modelLine = configuredModel
		} else {
			modelLine = fmt.Sprintf("%s（配置：%s）", lastModel, configuredModel)
		}
	case lastModel != "" && lastProvider != "":
		modelLine = lastProvider + " / " + lastModel
	case lastModel != "":
		modelLine = lastModel
	case configuredModel != "":
		modelLine = configuredModel + "（本会话尚无请求）"
	}

	var estTotalTokens, estNewTokens int64
	if hasReplyRec {
		for _, seg := range replyRec.segments {
			estTotalTokens += seg.Tokens
			estNewTokens += seg.NewTokens
		}
	}

	cacheLine, cumulative := r.sessionCacheLine(ctx, event, now)
	if !cumulative {
		cacheLine = "暂无本会话调用记录"
	}
	if !cumulative && hasReplyRec {
		switch {
		case replyRec.inputTokens > 0:
			cached := replyRec.cachedTokens
			if cached > replyRec.inputTokens {
				cached = replyRec.inputTokens
			}
			hitPct := float64(cached) * 100 / float64(replyRec.inputTokens)
			cacheLine = fmt.Sprintf("%.1f%%（%d / %d tokens）", hitPct, cached, replyRec.inputTokens)
		case estTotalTokens > 0:
			reused := estTotalTokens - estNewTokens
			if reused < 0 {
				reused = 0
			}
			estPct := float64(reused) * 100 / float64(estTotalTokens)
			cacheLine = fmt.Sprintf("供应商未上报（前缀复用估算 %.1f%%）", estPct)
		}
	}

	window := int64(0)
	if hasReplyRec && replyRec.window > 0 {
		window = replyRec.window
	}
	if window <= 0 {
		window = r.promptContextWindowTokens(event, cfg)
	}
	usedTokens := int64(0)
	if hasReplyRec && replyRec.inputTokens > 0 {
		usedTokens = replyRec.inputTokens
	} else if estTotalTokens > 0 {
		usedTokens = estTotalTokens
	}
	summaryTag := ""
	if strings.TrimSpace(r.contextSummary(event)) != "" {
		summaryTag = "（含压缩摘要）"
	}
	contextLine := fmt.Sprintf("窗口上限 %d tokens%s", window, summaryTag)
	if usedTokens > 0 && window > 0 {
		usedPct := float64(usedTokens) * 100 / float64(window)
		contextLine = fmt.Sprintf("%d / %d tokens（%.1f%%）%s", usedTokens, window, usedPct, summaryTag)
	} else if window > 0 {
		contextLine = fmt.Sprintf("0 / %d tokens（尚无本会话请求）%s", window, summaryTag)
	}

	lines := []string{
		card,
		"当前模型：" + modelLine,
		"缓存命中率：" + cacheLine,
		"上下文占用：" + contextLine,
	}
	if full {
		lines = append(lines, fmt.Sprintf("活跃回复协程：%d", r.activeCount()))
	}
	lines = append(lines,
		fmt.Sprintf("本会话上下文消息：%d 条", contextCount),
		fmt.Sprintf("本会话后台子代理：%d 个", subagents),
	)
	return strings.Join(lines, "\n")
}

// contextResetTimeReader 读会话最近一次 /new 的时刻，存储层的 SQLiteStore 满足它。
type contextResetTimeReader interface {
	ContextResetAt(ctx context.Context, session string) (time.Time, error)
}

// sessionCacheLine 照雨夹雪（mizorewww/pi-extension-telegram-agent 的
// src/observability/status.ts）按会话累计缓存命中率：从调用记录里把本会话今天 0 点起
// （今天 /new 过就从 /new 起）所有模型调用的输入和命中加起来算。只看上一轮第一步请求
// 时，主模型限流切到兜底模型的那一步必然冷启动，卡片上就是 0%，可同一轮后面几步和
// 之前的回复其实都在命中。读不到调用记录时 ok 为 false，交给调用方退回单次请求的口径。
func (r *Runtime) sessionCacheLine(ctx context.Context, event MessageEvent, now time.Time) (string, bool) {
	reader, ok := r.appLogWriter().(applog.SessionCacheUsageReader)
	if !ok {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	from := "今天 0 点起"
	r.mu.RLock()
	resets, _ := r.messageStore.(contextResetTimeReader)
	r.mu.RUnlock()
	if resets != nil {
		if at, err := resets.ContextResetAt(ctx, sessionKey(event)); err == nil && at.After(since) && at.Before(now) {
			since, from = at, "本会话 /new 后"
		}
	}
	query := applog.SessionCacheQuery{
		ProfileID: event.ProfileID,
		Platform:  r.currentPlatform(event),
		GroupID:   event.GroupID,
		Since:     since,
		Until:     now,
	}
	if query.GroupID == "" {
		query.UserID = event.UserID
	}
	usage, err := reader.SessionCacheUsage(ctx, query)
	switch {
	case err != nil:
		return "", false
	case usage.Calls == 0:
		return from + "暂无调用记录", true
	case usage.InputTokens <= 0:
		return fmt.Sprintf("供应商未上报（%s累计 %d 次调用）", from, usage.Calls), true
	}
	cached := min(usage.CachedInputTokens, usage.InputTokens)
	hitPct := float64(cached) * 100 / float64(usage.InputTokens)
	return fmt.Sprintf("%.1f%%（%s累计 %d 次调用，%d / %d tokens）", hitPct, from, usage.Calls, cached, usage.InputTokens), true
}

func (r *Runtime) runSlashStop(event MessageEvent) string {
	session := sessionKey(event)
	aborted := r.abortSessionRuns(session)
	subagents := r.cancelAllSessionSubagentTasks(session)
	pending := r.clearSessionPendingTurns(session)
	if aborted == 0 && subagents == 0 && pending == 0 {
		return "当前会话没有正在执行的回复或后台任务。"
	}
	return "已中断当前会话正在执行的任务，已有上下文保留。"
}

func (r *Runtime) runSlashCompact(event MessageEvent) string {
	events := r.contextHistory(event)
	if len(events) < 2 {
		return "当前会话上下文较短，无需压缩。"
	}
	keepCount := min(4, len(events)/2)
	if keepCount < 1 {
		keepCount = 1
	}
	compressCount := len(events) - keepCount
	compressed := append([]MessageEvent(nil), events[:compressCount]...)
	kept := append([]MessageEvent(nil), events[compressCount:]...)
	anchor := messageHistoryDedupeKey(kept[0])
	session := sessionKey(event)

	r.mu.Lock()
	if r.contextSummaries == nil {
		r.contextSummaries = map[string]string{}
	}
	if r.contextSummaryMarks == nil {
		r.contextSummaryMarks = map[string]int64{}
	}
	if r.historyWindowAnchors == nil {
		r.historyWindowAnchors = map[string]string{}
	}
	r.contextSummaries[session] = mergeContextSummary(r.contextSummaries[session], compressed)
	for _, item := range compressed {
		if item.Time > r.contextSummaryMarks[session] {
			r.contextSummaryMarks[session] = item.Time
		}
	}
	r.history[session] = kept
	if anchor != "" {
		r.historyWindowAnchors[session] = anchor
	} else {
		delete(r.historyWindowAnchors, session)
	}
	for key, buffer := range r.groupPromptHistory {
		if buffer.Session == session {
			buffer.Events = append([]MessageEvent(nil), kept...)
			r.groupPromptHistory[key] = buffer
		}
	}
	for key, state := range r.groupPromptSessions {
		if state.session == session {
			if anchor != "" {
				r.historyWindowAnchors[key] = anchor
			} else {
				delete(r.historyWindowAnchors, key)
			}
			state.mu.Lock()
			state.invalidated = true
			state.mu.Unlock()
			delete(r.groupPromptSessions, key)
		}
	}
	r.mu.Unlock()
	return fmt.Sprintf("已压缩当前会话上下文：归并 %d 条较早消息，保留最近 %d 条。", compressCount, len(kept))
}

func (r *Runtime) runSlashTask(ctx context.Context, event MessageEvent, args string) string {
	session := sessionKey(event)
	head, rest := splitFirstCommandToken(args)
	switch strings.ToLower(head) {
	case "", "status":
		if rest != "" {
			return "用法：/task [status] 或 /task cancel <任务ID|all>"
		}
		subagents := r.sessionSubagentStatuses(session)
		var runningCoding []CodingJob
		for _, job := range listCodingJobs() {
			if r.codingJobVisibleTo(job, event) && !job.finished() {
				runningCoding = append(runningCoding, job)
			}
		}
		if len(subagents) == 0 && len(runningCoding) == 0 {
			return "当前没有正在运行或排队的后台任务。"
		}
		now := r.clock()
		lines := []string{"当前后台任务："}
		for _, st := range subagents {
			elapsed := now.Sub(st.StartedAt).Round(time.Second)
			if elapsed < 0 || st.StartedAt.IsZero() {
				elapsed = 0
			}
			phase := firstNonEmpty(strings.TrimSpace(st.Phase), "running")
			summary := strings.TrimSpace(firstNonEmpty(st.Name, st.Kind))
			if summary != "" {
				lines = append(lines, fmt.Sprintf("- [子代理] %s | %s | %s | %s", st.ID, phase, elapsed, truncateRunes(summary, 60)))
			} else {
				lines = append(lines, fmt.Sprintf("- [子代理] %s | %s | %s", st.ID, phase, elapsed))
			}
		}
		sort.Slice(runningCoding, func(i, j int) bool { return runningCoding[i].StartedAt.Before(runningCoding[j].StartedAt) })
		for _, job := range runningCoding {
			elapsed := now.Sub(job.StartedAt).Round(time.Second)
			if elapsed < 0 || job.StartedAt.IsZero() {
				elapsed = 0
			}
			lines = append(lines, fmt.Sprintf("- [编码] %s | %s | %s | %s", job.ID, job.Agent, elapsed, truncateRunes(strings.TrimSpace(job.Instruction), 60)))
		}
		return strings.Join(lines, "\n")
	case "cancel":
		target, extra := splitFirstCommandToken(rest)
		if target == "" || extra != "" {
			return "用法：/task [status] 或 /task cancel <任务ID|all>"
		}
		if strings.EqualFold(target, "all") {
			total := r.cancelAllSessionSubagentTasks(session)
			for _, job := range listCodingJobs() {
				if r.codingJobVisibleTo(job, event) && !job.finished() {
					if _, err := r.cancelCodingJob(ctx, job.ID); err == nil {
						total++
					}
				}
			}
			if total == 0 {
				return "当前没有可取消的后台任务。"
			}
			return fmt.Sprintf("已取消 %d 个后台任务。", total)
		}
		if r.cancelSessionSubagentTask(event, target) {
			return fmt.Sprintf("已取消后台子代理任务 %s。", target)
		}
		if job, err := loadCodingJob(target); err == nil && r.codingJobVisibleTo(job, event) {
			if job.finished() {
				return fmt.Sprintf("编码任务 %s 已结束。", target)
			}
			if _, err := r.cancelCodingJob(ctx, target); err != nil {
				log.Printf("diana /task cancel coding job %s failed: %v", target, err)
				return fmt.Sprintf("终止编码任务 %s 失败：%v", target, err)
			}
			return fmt.Sprintf("已终止编码任务 %s。", target)
		}
		return fmt.Sprintf("未找到运行中的后台任务 %s。", target)
	default:
		return "用法：/task [status] 或 /task cancel <任务ID|all>"
	}
}
