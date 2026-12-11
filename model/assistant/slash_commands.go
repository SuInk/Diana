// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"strings"
	"time"
	"unicode"
)

type parsedSlashCommand struct {
	name string
	args string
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
	if !r.slashCommandRegistered(event, name) {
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

// mayContainRegisteredSlashCommand 粗筛消息里可能有斜杠指令，不看开关：只用来决定要不要
// 先补全引用，真正认指令还是 inspectSlashControlCommand。
func (r *Runtime) mayContainRegisteredSlashCommand(event MessageEvent) bool {
	raw := strings.ToLower(firstNonEmpty(PlainText(event.Segments), event.RawMessage))
	if !strings.Contains(raw, "/") {
		return false
	}
	var plugins *PluginManager
	if r != nil {
		plugins = r.plugins
	}
	for _, name := range plugins.slashCommandNames() {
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
	if event.Quoted == nil && len(replyReferenceIDs(event.Segments)) > 0 && r.mayContainRegisteredSlashCommand(event) {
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
	binding, _ := r.slashCommand(event, parsed.name)
	if muted && !binding.spec.RunsWhileMuted && !cfg.IsManagerEvent(event) {
		return true, nil
	}
	timeout := defaultChatCommandTimeout
	if binding.plugin != nil {
		timeout = binding.spec.timeout()
	}
	execCtx, execCancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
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
	if event.Quoted == nil && len(replyReferenceIDs(event.Segments)) > 0 && r.mayContainRegisteredSlashCommand(event) {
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

// executeSlashControlCommand 执行一条已认出的斜杠指令：/help 在核心生成，其余交给提供它的插件。
func (r *Runtime) executeSlashControlCommand(ctx context.Context, event MessageEvent, parsed parsedSlashCommand) string {
	cfg := r.effectiveConfigForEvent(event)
	if parsed.name == "help" {
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
		if parsed.args != "" {
			return "用法：/help"
		}
		return r.renderSlashHelp(event)
	}
	binding, ok := r.slashCommand(event, parsed.name)
	if !ok {
		return ""
	}
	if !r.commandMemberAllowed(event, binding) {
		if denied, ok := requireSlashManager(cfg, event); !ok {
			return denied
		}
	}
	return r.runChatCommand(ctx, event, binding, parsed.args)
}

// renderSlashHelp 按这个会话已启用的插件列出指令：关掉的插件，它的指令也不出现。
func (r *Runtime) renderSlashHelp(event MessageEvent) string {
	lines := []string{
		"可用指令（私聊直接发；群聊需 @我、/指令@机器人 或引用我的消息）：",
		"- /help：查看指令列表",
	}
	for _, binding := range r.enabledChatCommands(event) {
		usage := binding.spec.Usage
		if binding.spec.Kind == PluginCommandPhrase {
			usage = r.commandPhrase(event, binding)
		}
		line := "- " + usage + "：" + binding.spec.Description
		if r.commandMemberAllowed(event, binding) {
			line += "（群成员可用）"
		}
		lines = append(lines, line)
	}
	lines = append(lines, "- /bind [8位验证码]：私聊跨平台关联账号")
	return strings.Join(lines, "\n")
}

// memberCommandsEnabled 报告理不理普通成员发的指令；未配置时默认开启。
func memberCommandsEnabled(cfg BotConfig) bool {
	return boolValue(cfg.MemberCommandsEnabled, true)
}
