// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	goruntime "runtime"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

const (
	statusCommandPluginID        = "official.status-command"
	statusSlashCommand           = "status"
	statusCommandCooldownSetting = "cooldown_seconds"
	statusCommandAudienceSetting = "audience"
	statusCommandPhraseSetting   = "trigger"
	defaultStatusCommandCooldown = 5 * time.Second
	maximumStatusCommandCooldown = time.Hour
)

// statusCommandTrigger 是默认口令，插件设置「触发词」可以换成别的。要求整条消息就是它——群里聊天
// 提到「#diana 怎么样了」不该被当成查状态，那是给模型回答的。
const statusCommandTrigger = "#diana"

// StatusCommandPlugin 让群友发一句 #diana 就能看到机器人的运行状态，不经过模型。
//
// 这类「探活」需求本来也能问模型（它有 version 工具），但问一次要花一轮
// 生成，回答还每次都不一样。想确认机器人还活着的时候，要的是一张格式固定、
// 立刻就回的卡片。
//
// 默认开启，但同一会话有短冷却，避免多人同时探活时刷屏；不需要的机器人仍可在
// 插件页单独关闭。
type StatusCommandPlugin struct {
	mu        sync.Mutex
	lastReply map[string]time.Time
	now       func() time.Time
}

func NewStatusCommandPlugin() *StatusCommandPlugin {
	return &StatusCommandPlugin{lastReply: map[string]time.Time{}, now: time.Now}
}

func (p *StatusCommandPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:      statusCommandPluginID,
		Name:    "状态查询",
		Version: "0.1.3",
		Description: "查机器人状态的两条指令，都不经过模型、立刻返回。触发词（默认 " + statusCommandTrigger +
			"，可在设置里改）：群里或私聊发这一个词（@机器人 不算在内）就回一张运行状态卡片（版本、平台、已运行时长），" +
			"不用 @ 也能叫醒，用来确认机器人还活着，同一会话默认冷却 5 秒。" +
			"/status：再加上当前模型、缓存命中率和上下文占用，群里需 @机器人。" +
			"两条指令默认只有主人和管理员能用，可在设置里放开给所有人；群成员看到的 /status 是不含配置名和供应商的裁剪版。默认开启。",
		Official:    true,
		BuiltIn:     true,
		Permissions: []string{"message:read", "message:send"},
		Commands: []PluginCommandSpec{
			{
				Name:            statusCommandTrigger,
				Kind:            PluginCommandPhrase,
				Usage:           statusCommandTrigger,
				Description:     "回一张运行状态卡片（版本、平台、已运行时长），不用 @ 也能叫醒",
				AudienceSetting: statusCommandAudienceSetting,
				PhraseSetting:   statusCommandPhraseSetting,
			},
			{
				Name:            statusSlashCommand,
				Kind:            PluginCommandSlash,
				Usage:           "/status",
				Description:     "查看运行状态、当前模型、缓存命中率与上下文占用",
				AudienceSetting: statusCommandAudienceSetting,
			},
		},
		Settings: []PluginSettingSpec{{
			Key:         statusCommandAudienceSetting,
			Label:       "可用范围",
			Description: "谁能用触发词和 /status。选「所有人」后群成员也能查，看到的 /status 是不含配置名和供应商的裁剪版；仍受机器人设置里「响应普通成员的指令」开关约束。",
			Type:        PluginSettingTypeSelect,
			Default:     CommandAudienceManagers,
			Options: []PluginSettingOption{
				{Value: CommandAudienceManagers, Label: "仅主人和管理员（默认）"},
				{Value: CommandAudienceAll, Label: "所有人"},
			},
		}, {
			Key:         statusCommandPhraseSetting,
			Label:       "触发词",
			Description: "换掉 " + statusCommandTrigger + "，比如「#小D」。整条消息就是这个词才触发，不区分大小写；留空恢复 " + statusCommandTrigger + "。",
			Type:        PluginSettingTypeString,
			Default:     statusCommandTrigger,
		}, {
			Key:         statusCommandCooldownSetting,
			Label:       "冷却时间",
			Description: "同一群或私聊两次用触发词查状态之间的最短间隔；设为 0 可关闭冷却。/status 要 @机器人 才响应，不受冷却限制。",
			Type:        PluginSettingTypeNumber,
			Default:     int(defaultStatusCommandCooldown / time.Second),
			Min:         settingRange(0),
			Max:         settingRange(float64(maximumStatusCommandCooldown / time.Second)),
			Step:        1,
			Unit:        "秒",
		}},
	}
}

// Handle 不参与普通回复链路：口令由核心在进入模型之前派发给 RunChatCommand。
func (p *StatusCommandPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

// RunChatCommand 执行 /status 和 #diana。#diana 冷却中返回空串，核心静默消费这条口令，
// 不让它继续进入普通回复链路。
func (p *StatusCommandPlugin) RunChatCommand(ctx context.Context, req ChatCommandRequest) string {
	if ctx.Err() != nil {
		return ""
	}
	if req.Command.Name == statusSlashCommand {
		if req.runtime == nil {
			return ""
		}
		if req.Args != "" {
			return "用法：/status"
		}
		// 普通成员看裁剪版；可用范围是仅主人或关掉成员指令时，普通成员根本走不到这里。
		return req.runtime.renderSlashStatus(ctx, req.Event, req.Manager)
	}
	now := time.Now()
	if p.now != nil {
		now = p.now()
	}
	cooldown := time.Duration(req.Settings.Int(statusCommandCooldownSetting, int(defaultStatusCommandCooldown/time.Second))) * time.Second
	if !p.takeCooldown(req.Event, now, cooldown) {
		return ""
	}
	return statusCardText(req.BuildInfo, now)
}

func (p *StatusCommandPlugin) takeCooldown(event MessageEvent, now time.Time, cooldown time.Duration) bool {
	if cooldown <= 0 {
		return true
	}
	if cooldown > maximumStatusCommandCooldown {
		cooldown = maximumStatusCommandCooldown
	}
	key := statusCommandCooldownKey(event)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lastReply == nil {
		p.lastReply = map[string]time.Time{}
	}
	if last, ok := p.lastReply[key]; ok && now.Sub(last) < cooldown {
		return false
	}
	p.lastReply[key] = now
	// 状态查询可能活很久，顺手清掉已经不可能参与任何合法冷却的会话。
	for scope, last := range p.lastReply {
		if now.Sub(last) > maximumStatusCommandCooldown {
			delete(p.lastReply, scope)
		}
	}
	return true
}

func statusCommandCooldownKey(event MessageEvent) string {
	if event.Kind == EventKindGroup && strings.TrimSpace(event.GroupID) != "" {
		// 同进程多个机器人同处一群时，一条 #diana 探活共享同一冷却窗口，避免各吐一张一模一样的进程状态卡。
		return strings.Join([]string{
			strings.TrimSpace(event.Platform),
			"group",
			strings.TrimSpace(event.GroupID),
		}, "\x00")
	}
	return strings.Join([]string{
		strings.TrimSpace(event.Platform),
		firstNonEmpty(strings.TrimSpace(event.ProfileID), strings.TrimSpace(event.SelfID)),
		sessionKey(event),
	}, "\x00")
}

// statusCardText 拼出状态卡片。字段拿不到时写「未知」，不猜也不省略——少一行会让
// 人以为是自己看漏了。
func statusCardText(info BuildInfo, now time.Time) string {
	version := trimVersionPrefix(info.Version)
	if version == "" {
		version = "未知"
	}
	startedAt := info.StartedAt
	if startedAt.IsZero() {
		// 没注入 BuildInfo 时用进程自己的启动时刻：已经跑了多久跟版本号无关，
		// 这一项照样答得出来。
		startedAt = processStartedAt
	}
	return strings.Join([]string{
		"Diana 状态",
		"版本: " + version,
		"平台: " + goruntime.GOOS + "-" + goruntime.GOARCH,
		"运行时长: " + formatStatusUptime(now.Sub(startedAt)),
	}, "\n")
}

// trimVersionPrefix 去掉版本号的 v 前缀：卡片上只写数字。
//
// 只在 v 后面直接跟数字时才去——那才是 vX.Y.Z 的写法。像 dev 这种非语义化的
// 版本串原样留着，砍掉首字母只会把它变成看不懂的东西。
func trimVersionPrefix(version string) string {
	version = strings.TrimSpace(version)
	if len(version) < 2 || (version[0] != 'v' && version[0] != 'V') {
		return version
	}
	if version[1] < '0' || version[1] > '9' {
		return version
	}
	return version[1:]
}

// formatStatusUptime 把时长写成「3天 11小时 51分钟」。
//
// 和 humanizeChineseDuration 不一样：那个是说给模型和人听的自然语言，只留两级
// 单位。这里是一张固定格式的卡片，从最大的非零单位一路写到分钟，中间的零也照写
// ——每次回复的行长差不多，扫一眼就知道哪个数字变了。
func formatStatusUptime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return "不到1分钟"
	}
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	minutes := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%d天 %d小时 %d分钟", days, hours, minutes)
	case hours > 0:
		return fmt.Sprintf("%d小时 %d分钟", hours, minutes)
	default:
		return fmt.Sprintf("%d分钟", minutes)
	}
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
