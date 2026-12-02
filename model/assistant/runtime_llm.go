// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

// SetLLMProviderConfigFactory 注入按 profile 配置创建 LLM provider 的工厂。
func (r *Runtime) SetLLMProviderConfigFactory(factory LLMProviderConfigFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.llmCfgFactory = factory
	r.llmReuseEpoch++
}

// SetLLMProviderRegistry enables the providerId/modelId architecture while
// leaving legacy profile routing available for bots that have not migrated.
func (r *Runtime) SetLLMProviderRegistry(registry *llm.ProviderRegistry) {
	r.mu.Lock()
	r.llmRegistry = registry
	r.llmReuseEpoch++
	r.mu.Unlock()
}

// SetMessageHistoryStore 注入持久消息历史存储，用于重启后恢复最近群聊上下文。
func (r *Runtime) SetMessageHistoryStore(store MessageHistoryStore) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messageStore = store
	for _, state := range r.groupPromptSessions {
		state.mu.Lock()
		state.invalidated = true
		state.mu.Unlock()
	}
	r.groupPromptSessions = nil
}

// SetLLMModelLister 注入运行时使用的模型列表读取器。
func (r *Runtime) SetLLMModelLister(lister LLMModelLister) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.modelLister = lister
}

// llmModelLister 返回当前模型列表读取器。没注入时用默认实现，凭据同样按配置档取。
func (r *Runtime) llmModelLister() LLMModelLister {
	r.mu.RLock()
	lister := r.modelLister
	r.mu.RUnlock()
	if lister != nil {
		return lister
	}
	return func(ctx context.Context, cfg llm.ProviderConfig) ([]llm.ModelInfo, error) {
		return defaultLLMModelLister(ctx, cfg)
	}
}

func quotedPromptItems(items []string) string {
	quoted := make([]string, 0, len(items))
	for _, item := range items {
		if item = strings.TrimSpace(item); item != "" {
			quoted = append(quoted, strconv.Quote(item))
		}
	}
	return strings.Join(quoted, "、")
}

// 意图识别的运行时约束。它们跟在（旧版）路由提示词后面，管理员改的是这几段的措辞；
// should_reply、category 这些字段名和取值由路由提示词里的输出格式定义，改动时要对得上。
const (
	routerAnswerabilityGuard    = `运行时强制约束：Intent Recognition（意图识别）只判断消息是否需要进入正式回复，不负责事实准确度审核。明确提问、求助、指派或继续追问应按 needs_response 或 bot_related 放行；不得仅因句子短、当前短上下文不足、术语陌生、需要搜索、需要工具或暂时不知道答案而保持沉默。正式 Agent 会读取完整上下文、搜索或调用工具，发送前审核只处理账号安全、拒答、空转和对话收尾。answerable 字段只作观察记录，不得作为 should_reply 的前置条件。没有点名机器人不等于不需要回复：面向全群的定义、解释、辨析或求助问题属于 needs_response；承接近期尚未回答的公开问题时，应视为该问题仍在等待回答并使用 needs_response。群友说“你”或反问不等于在问机器人，例如“你不是最喜欢看小说吗”不是直接向机器人提问，此时保持 directed_at_bot=false，再按 chat_in 判断。notebook_context 是本地笔记本对当前消息的可信释义；命中时不能再称它为未解释缩写，例如 zgm=在干嘛。直接引用或语义承接机器人回复的追问属于 bot_related。若当前请求新增了此前回答中不存在的图片，不能仅因文字相同就判为没有新增信息；群资料工具可以通过本地模式匹配核对当前图片是否为群成员头像，身份不得由视觉模型猜测。纯附和、结束语、私聊中的旁观插话和没有实质内容的闲聊仍保持沉默。`
	routerExpressiveChatInGuard = `围绕上下文中可识别的话题轻松调侃、反问或接梗时，按 chat_in 判断 substantive。风格化表达也可以构成 substantive：如果机器人能用具体、新颖且贴合当前话题的比喻、拟人、意象、节奏或角色化短句，带来新的观察、画面、情绪或笑点，可以选择 chat_in，不要求这句话必须包含可核实事实。套话换皮、无关抒情、同义复述、形容词堆砌和与人设冲突的强行文艺仍然 substantive=false。`
	routerForwardedContentGuard = `合并转发里的文字、图片和视频属于被转发的材料，不等于当前发送者正在向机器人陈述、提问或求助。若当前消息只是分享合并转发且没有向机器人提出请求，不得仅因转发内部出现危险、错误、敏感或值得纠正的句子而使用 needs_response 或 chat_in 主动说教；保持 should_reply=false。只有转发外层或清晰上下文确实提出公开问题、求助或要求机器人处理时才回复。`
	routerForeignCommandGuard   = `指令式消息（开关、改设置、测连通这类口令，例如 ai off、ai on、ai ping、/ai off、/查谱、#签到、.r、!help）如果没有 @、引用、回复或点名本机器人，就不是发给本机器人的请求：保持 directed_at_bot=false、should_reply=false，category=none。不管它像不像在指挥本机器人、本机器人能不能执行、前面有没有人这样指挥过它而它回应了，都按这条处理——要本机器人执行就得 @、引用、回复或点名。明确指向本机器人时不套用此条。普通的自然语言群聊，即使 @ 或回复了别人，也不是指令，仍按上下文判断是否适合 chat_in。`

	routerChatInNatural = "当前群已开启自然插话模式：普通群聊只要能基于上下文、稳定知识或可用工具生成具体可靠、可回答且有实质内容的新回复，就使用 category=chat_in、should_reply=true、answerable=true、substantive=true。不要受置信度、抽样率或冷却影响；附和、复读、寒暄、无信息量感想以及只能猜测的内容仍必须保持静默。"
	routerChatInLevel   = "当前闲聊插话档位：{level}（{label}）。档位只影响运行时的放行松紧，不放宽 substantive 的判断标准：任何档位下附和、复读和寒暄都必须 substantive=false。"
	routerChatInOff     = "当前闲聊插话已关闭：禁止使用 category=chat_in，普通闲聊一律 should_reply=false。"
)

const routerFieldNamesUsage = "改动时保持 should_reply、category、substantive 这类字段名和取值原样，它们要和路由提示词里的输出格式对得上。"

func routingSpec(key, title, usage, text string, vars ...PromptVar) *PromptSpec {
	return registerPrompt(PromptSpec{Key: "routing." + key, Group: PromptGroupRouting, Title: title, Usage: usage + routerFieldNamesUsage, Default: text, Vars: vars})
}

var (
	promptRouterAnswerabilitySpec    = routingSpec("guard.answerability", "意图识别：该不该放行", "旧版意图路由每次都附上：意图识别只判断要不要进正式回复，不因答不上来而沉默。", routerAnswerabilityGuard)
	promptRouterExpressiveChatInSpec = routingSpec("guard.expressive_chat_in", "意图识别：风格化接话", "旧版意图路由每次都附上：调侃、接梗什么时候算有实质内容。", routerExpressiveChatInGuard)
	promptRouterForwardedContentSpec = routingSpec("guard.forwarded_content", "意图识别：合并转发", "旧版意图路由每次都附上：只是分享合并转发时不主动说教。", routerForwardedContentGuard)
	promptRouterForeignCommandSpec   = routingSpec("guard.foreign_command", "意图识别：没点名的指令", "旧版意图路由每次都附上：没有 @、引用、回复或点名本机的指令式消息保持静默，普通群聊仍照常判断。", routerForeignCommandGuard)
	promptRouterChatInNaturalSpec    = routingSpec("chat_in.natural", "意图识别：自然插话模式", "旧版意图路由、群里开启了自然插话时附上。", routerChatInNatural)
	promptRouterChatInLevelSpec      = routingSpec("chat_in.level", "意图识别：闲聊插话档位", "旧版意图路由、开启了闲聊插话时附上，告诉判断模型当前档位。", routerChatInLevel, PromptVar{Name: "level", Description: "闲聊插话档位的取值，如 low"}, PromptVar{Name: "label", Description: "档位的中文名"})
	promptRouterChatInOffSpec        = routingSpec("chat_in.off", "意图识别：闲聊插话关闭", "旧版意图路由、关闭了闲聊插话时附上，封掉 chat_in 分类。", routerChatInOff)
)

func proactiveReplyRouterSystemPrompt(configured string, configs ...BotConfig) string {
	overrides := promptOverridesOf(configs)
	runtimeGuard := overrides.text(promptRouterAnswerabilitySpec) + "\n" + overrides.text(promptRouterExpressiveChatInSpec) + "\n" + overrides.text(promptRouterForwardedContentSpec) + "\n" + overrides.text(promptRouterForeignCommandSpec) + "\n" + overrides.text(promptMessageAddressingSpec)
	configured = strings.TrimSpace(configured)
	if configured == "" {
		return runtimeGuard
	}
	configured = strings.ReplaceAll(configured, "planner", "Intent Recognition")
	configured = strings.ReplaceAll(configured, "严格主动回复路由器", "Intent Recognition（意图识别）")
	return configured + "\n\n" + runtimeGuard
}

// proactiveReplyRouterPromptForChatIn 在关闭闲聊插话时直接封掉 chat_in 分类，避免路由
// 器反复给出一个运行时必然拒绝的结论。social 打开时再补一条社交性回应的放行规则。
//
// configs 传机器人配置时，运行时约束和档位说明读它的覆盖值；不传时用内置默认值。
func proactiveReplyRouterPromptForChatIn(configured, criteria string, chatIn chatInSettings, social bool, configs ...BotConfig) string {
	overrides := promptOverridesOf(configs)
	if chatIn.Participation != nil {
		// 评分档位和口径由 Participation 决定；管理员的补充判据只拼在尾部，评分契约
		// （两项、裸 JSON）不交给用户改。configured 是被取代的旧路由提示词，仍然不读。
		return appendRouterCriteria(chatIn.Participation.promptWith(overrides), criteria, overrides)
	}
	prompt := proactiveReplyRouterSystemPrompt(configured, configs...)
	if chatIn.SuperActive {
		if strings.TrimSpace(configured) == "" || strings.TrimSpace(configured) == defaultProactiveReplyRouterPrompt {
			return overrides.text(promptSuperActiveIntentSpec)
		}
		return prompt + "\n\n" + overrides.text(promptSuperActiveIntentSpec)
	}
	if social {
		prompt += "\n\n" + overrides.text(promptSocialReplyGuardSpec)
	}
	if chatIn.Assistant {
		return prompt + "\n\n" + overrides.text(promptAssistantIntentSpec)
	}
	if chatIn.Natural {
		return prompt + "\n\n" + overrides.text(promptRouterChatInNaturalSpec)
	}
	if chatIn.Enabled {
		return prompt + "\n\n" + overrides.render(promptRouterChatInLevelSpec, map[string]string{
			"level": string(chatIn.Level),
			"label": chatIn.Level.Label(),
		})
	}
	return prompt + "\n\n" + overrides.text(promptRouterChatInOffSpec)
}

func newRuntimeAgentLLMProvider(runtime *Runtime, ctx context.Context) *runtimeAgentLLMProvider {
	return &runtimeAgentLLMProvider{runtime: runtime, ctx: ctx, providers: map[string]LLMProvider{}}
}

func (p *runtimeAgentLLMProvider) providerForGroup(group string) (LLMProvider, error) {
	group = llm.NormalizeProfileGroup(group)
	p.mu.Lock()
	defer p.mu.Unlock()
	if provider := p.providers[group]; provider != nil {
		return provider, nil
	}
	var provider LLMProvider
	_, err := p.runtime.runRawLLMProviderForGroup(p.ctx, group, func(client LLMProvider) (string, error) {
		provider = client
		return "", nil
	})
	if err != nil {
		return nil, err
	}
	if provider == nil {
		return nil, fmt.Errorf("diana: no llm provider is configured for group %q", group)
	}
	p.providers[group] = provider
	return provider, nil
}

// recordLLMUsage 每次调用成功就记一条，不管上游报没报用量、有没有挂在某条消息
// 名下。以前这两种情况直接跳过：中转没回 usage 的调用连调用次数都不算，后台建
// 表情包索引、定时任务这些没有消息 ID 的调用整条消失，统计出来的总量比账单少一截
// 还看不出来少在哪。
func (r *Runtime) recordLLMUsage(ctx context.Context, event MessageEvent, provider llm.Provider, model string, usage llm.Usage, purpose string, duration time.Duration, ttft time.Duration) {
	if usage.TotalTokens <= 0 && (usage.InputTokens > 0 || usage.OutputTokens > 0) {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	// 运行期合计先记：它给总览页读，不该因为没配日志写入器就停掉。
	r.recordLLMUsageTotals(usage, string(provider), model, purpose)
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	entry := applog.Entry{
		Kind:    applog.KindOperation,
		Level:   applog.LevelInfo,
		Action:  "llm_usage",
		Message: "LLM 调用用量已记录",
		Actor:   oneBotEventActor(event),
		Target:  event.MessageID,
		Metadata: map[string]any{
			"group_id":     event.GroupID,
			"platform":     r.currentPlatform(event),
			"session_kind": string(event.Kind),
			// profile_id 让同一个群里的两台机器人各算各的额度。
			"profile_id":          event.ProfileID,
			"user_id":             event.UserID,
			"message_id":          event.MessageID,
			"provider":            string(provider),
			"model":               model,
			"purpose":             strings.TrimSpace(purpose),
			"input_tokens":        usage.InputTokens,
			"output_tokens":       usage.OutputTokens,
			"total_tokens":        usage.TotalTokens,
			"cached_input_tokens": usage.CachedInputTokens,
			// duration_ms 是这一次调用的墙钟耗时，tokens_per_second 是它的输出速率。
			// 事件详情里的 duration_ms 说的是整条消息的处理耗时，两者不是一回事，
			// 所以聚合到事件上时那个字段叫 llm_duration_ms。
			"duration_ms":       duration.Milliseconds(),
			"tokens_per_second": TokensPerSecond(usage.OutputTokens, duration),
		},
	}
	// TTFT 只有流式跑通时才有。为 0 时整个键不写：写一个 0 进去，聚合那边分不清
	// 「没开流式」和「首 token 真的是 0 毫秒」。
	if ttft > 0 {
		entry.Metadata["ttft_ms"] = ttft.Milliseconds()
		// tokens_per_second 把排队和预填也算进分母，长上下文的调用会显得解码很慢；
		// 扣掉首 token 之前的时间才是模型真正吐字的速度。
		if decode := TokensPerSecond(usage.OutputTokens, duration-ttft); decode > 0 {
			entry.Metadata["decode_tokens_per_second"] = decode
		}
	}
	if usage.InputTokens == 0 && usage.OutputTokens == 0 && usage.TotalTokens == 0 {
		// 调用确实发生了，只是上游没报用量。标出来，免得被当成「这次没花钱」。
		entry.Metadata["usage_missing"] = true
	}
	// 调用方的 ctx 可能正好在这时到期或被取消（带超时的旁路调用很常见），用它写日志
	// 会把刚花掉的用量丢掉。
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = writer.AppendLog(logCtx, entry)
}

func (r *Runtime) runLLMProvider(ctx context.Context, run llmProviderRunFunc) (string, error) {
	return r.runLLMProviderForGroup(ctx, llm.GroupChat, run)
}

func (r *Runtime) runLLMProviderForGroup(ctx context.Context, group string, run llmProviderRunFunc) (string, error) {
	run = withEmojiSemanticsRun(run)
	run = withDecisionOnlyNoticeRun(ctx, run)
	run = withRouterReasoningFallbackRun(group, run)
	run = r.withLLMIdentityPrivacyRun(ctx, run)
	run = r.withLLMSecretPrivacyRun(ctx, run)
	run = withDianaMarkupRun(run)
	run = r.withContextBudgetCapRun(ctx, run)
	run = r.withImageBudgetRun(group, run)
	run = r.withDebugTraceRun(ctx, run)
	run = r.withPromptCacheProbeRun(ctx, run)
	run = withReplyRequestRecordRun(ctx, run)
	run = r.withLLMUsageAccountingRun(ctx, run)
	// Streaming must be the last wrapper added so it sits closest to the real
	// provider. The other decorators expose Generate only and would otherwise
	// hide the provider's Stream method.
	run = r.withLLMStreamingRun(ctx, run)
	return r.runRawLLMProviderForGroup(ctx, group, run)
}

func (r *Runtime) wrapLLMProviderForContext(ctx context.Context, provider LLMProvider) LLMProvider {
	var wrapped LLMProvider
	run := func(client LLMProvider) (string, error) {
		wrapped = client
		return "", nil
	}
	run = withEmojiSemanticsRun(run)
	run = withDecisionOnlyNoticeRun(ctx, run)
	group := ModelBindingGroupOf(llmUsagePurposeFromContext(ctx))
	if group == "" {
		group = llm.GroupChat
	}
	run = r.withLLMIdentityPrivacyRun(ctx, run)
	run = r.withLLMSecretPrivacyRun(ctx, run)
	run = withDianaMarkupRun(run)
	run = r.withContextBudgetCapRun(ctx, run)
	run = r.withImageBudgetRun(group, run)
	run = r.withDebugTraceRun(ctx, run)
	run = r.withPromptCacheProbeRun(ctx, run)
	run = withReplyRequestRecordRun(ctx, run)
	run = r.withLLMUsageAccountingRun(ctx, run)
	run = r.withLLMStreamingRun(ctx, run)
	_, _ = run(provider)
	if wrapped == nil {
		return provider
	}
	return wrapped
}

func (r *Runtime) runRawLLMProviderForGroup(ctx context.Context, group string, run llmProviderRunFunc) (string, error) {
	if timeout := r.configForContext(ctx).ModelRequestTimeout; timeout > 0 {
		next := run
		run = func(provider LLMProvider) (string, error) {
			return next(&modelRequestTimeoutLLMProvider{provider: provider, timeout: timeout})
		}
	}
	roles := r.modelRolesForContext(ctx)
	r.mu.RLock()
	cfgFactory := r.llmCfgFactory
	factory := r.llmFactory
	store := r.llmStore
	registry := r.llmRegistry
	r.mu.RUnlock()
	if registry == nil {
		if registryStore, ok := store.(LLMProviderRegistryStore); ok {
			registry, _ = registryStore.ProviderRegistry()
		}
	}
	if registry != nil && store != nil {
		set := store.Profiles().WithDefaults()
		var profiles []llm.Profile
		if profileID, ok := replyRuleLLMProfileID(ctx); ok {
			for _, profile := range set.Profiles {
				if strings.TrimSpace(profile.ID) == profileID {
					profiles = []llm.Profile{profile}
					break
				}
			}
			if len(profiles) == 0 {
				return "", fmt.Errorf("diana: reply rule llm profile %q not found", profileID)
			}
		} else {
			var roleErr error
			profiles, roleErr = r.scheduledRoleProfiles(ctx, llmRoutingPurposeFromContext(ctx), set, group, roles)
			if roleErr != nil {
				return "", roleErr
			}
			if len(profiles) == 0 {
				profiles = llmProfilesInGroup(set, llm.NormalizeProfileGroup(group))
			}
			if len(profiles) == 0 {
				profiles = fallbackProfilesForGroup(set, group)
			}
		}
		if len(profiles) > 0 {
			provider, err := newRegistryFailoverLLMProvider(registry, profiles, true, len(profiles) > 1)
			if err != nil {
				return "", err
			}
			provider.report = r.reportLLMEvent
			provider.cooldowns = &r.llmCooldowns
			provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, group)
			return run(provider)
		}
	}

	if cfgFactory != nil && store != nil {
		set := store.Profiles().WithDefaults()
		if profileID, ok := replyRuleLLMProfileID(ctx); ok {
			for _, profile := range set.Profiles {
				if strings.TrimSpace(profile.ID) == profileID {
					return r.runLLMProviderProfileAttempts(ctx, []llm.Profile{profile}, cfgFactory, true, run)
				}
			}
			return "", fmt.Errorf("diana: reply rule llm profile %q not found", profileID)
		}
		profiles, roleErr := r.scheduledRoleProfiles(ctx, llmRoutingPurposeFromContext(ctx), set, group, roles)
		if roleErr != nil {
			return "", roleErr
		}
		if len(profiles) > 0 {
			provider, err := newProfileFailoverLLMProvider(profiles, cfgFactory, true, nil, len(profiles) > 1)
			if err != nil {
				return "", err
			}
			provider.report = r.reportLLMEvent
			provider.cooldowns = &r.llmCooldowns
			provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, group)
			return run(provider)
		}
		// 没有角色绑定就按本次调用的分组取候选，组内顺序即降级顺序。
		//
		// 这里以前多绕一道：候选来自「激活配置所在的分组」，所以激活的是生图那套时
		// 聊天调用会拿到一串生图配置，得先用 activeProfileForGroup 做一次能力检查再
		// 退回本分组。分组直接由调用方给出之后，那类错配从源头就不成立了。
		groupKey := llm.NormalizeProfileGroup(group)
		if profiles := llmProfilesInGroup(set, groupKey); len(profiles) > 0 {
			logUnboundGroupFallback(roles, group, profiles[0].ID)
			provider, err := newProfileFailoverLLMProvider(profiles, cfgFactory, true, nil, len(profiles) > 1)
			if err != nil {
				return "", err
			}
			provider.report = r.reportLLMEvent
			provider.cooldowns = &r.llmCooldowns
			provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, group)
			return run(provider)
		}
		return r.runLLMProviderWithFailover(ctx, store, cfgFactory, run)
	}
	if factory == nil {
		return "", fmt.Errorf("diana: llm provider is not configured")
	}
	client, err := factory()
	if err != nil {
		return "", err
	}
	return run(withTransientLLMRetry(client, true))
}

func (r *Runtime) imageProviderConfigs(contexts ...context.Context) []llm.ProviderConfig {
	var ctx context.Context
	if len(contexts) > 0 {
		ctx = contexts[0]
	}
	return r.resolveImageProviderConfigs(ctx, false)
}

func (r *Runtime) resolveImageProviderConfigs(ctx context.Context, schedule bool) []llm.ProviderConfig {
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	roles := r.modelRolesForContext(ctx)
	if store == nil {
		return nil
	}
	set := store.Profiles().WithDefaults()
	role, explicitImageRole := roles["image"]
	if explicitImageRole {
		var profiles []llm.Profile
		var err error
		if schedule {
			profiles, err = r.scheduledRoleProfiles(ctx, "image", set, llm.GroupImage, roles)
		} else {
			profiles, err = r.roleBoundProfiles("image", set, llm.GroupImage, roles)
		}
		if err != nil {
			return nil
		}
		configs := make([]llm.ProviderConfig, 0, len(profiles))
		for _, profile := range profiles {
			cfg := profile.Config.WithDefaults()
			cfg.ImageModel = cfg.Model
			configs = append(configs, cfg)
		}
		return configs
	}
	role = roles["chat"]
	if role.ProviderID != "" && role.ModelID != "" {
		role.ProfileID = role.ProviderID
		role.Model = strings.TrimPrefix(role.ModelID, role.ProviderID+":")
	}
	var profiles []llm.Profile
	if role.Group != "" {
		profiles = set.GroupProfiles(role.Group)
	} else if role.ProfileID != "" {
		for _, profile := range set.Profiles {
			if profile.ID == role.ProfileID {
				profiles = []llm.Profile{profile}
				break
			}
		}
	}
	if len(profiles) == 0 {
		if current, ok := set.FirstProfile(); ok {
			profiles = []llm.Profile{current}
		}
	}
	configs := make([]llm.ProviderConfig, 0, len(profiles))
	for _, profile := range profiles {
		cfg := profile.Config.WithDefaults()
		configs = append(configs, cfg)
	}
	return configs
}

func appendLLMMessageText(message llm.Message, suffix string) llm.Message {
	suffix = strings.TrimSpace(suffix)
	if suffix == "" {
		return message
	}
	if strings.TrimSpace(message.Content) == "" {
		message.Content = suffix
	} else {
		message.Content = strings.TrimSpace(message.Content) + "\n\n" + suffix
	}
	for index := range message.Parts {
		if message.Parts[index].Type == llm.ContentPartText {
			message.Parts[index].Text = message.Content
			return message
		}
	}
	if len(message.Parts) > 0 {
		message.Parts = append([]llm.ContentPart{{Type: llm.ContentPartText, Text: message.Content}}, message.Parts...)
	}
	return message
}

func replyRuleLLMProfileID(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	value, _ := ctx.Value(replyRuleContextKey{}).(string)
	value = strings.TrimSpace(value)
	return value, value != ""
}

type llmRoutingPurposeContextKey struct{}

// withLLMRoutingPurpose changes model selection without changing the usage
// purpose recorded for accounting and diagnostics.
func withLLMRoutingPurpose(ctx context.Context, purpose string) context.Context {
	return context.WithValue(ctx, llmRoutingPurposeContextKey{}, strings.TrimSpace(purpose))
}

func llmRoutingPurposeFromContext(ctx context.Context) string {
	if ctx != nil {
		if purpose, ok := ctx.Value(llmRoutingPurposeContextKey{}).(string); ok {
			return purpose
		}
	}
	return llmUsagePurposeFromContext(ctx)
}

func (r *Runtime) runLLMRouterProvider(ctx context.Context, run llmProviderRunFunc) (string, error) {
	return r.runLLMRouterProviderWithRetry(ctx, true, run)
}

func (r *Runtime) runLLMRouterProviderOnce(ctx context.Context, run llmProviderRunFunc) (string, error) {
	return r.runLLMRouterProviderWithRetry(ctx, false, run)
}

// routerReasoningEffortFallback 给回复关键路径上的判定与辅助调用（intent / reply_assist）
// 兜底低思考强度：路由或提供商明确设了档位时仍按配置走，都没设时不再落到推理模型默认的
// 高思考档（线上 proactive_reply_router / reply_send_audit / direct_reply_topic 曾耗时 20～120 秒）。
const routerReasoningEffortFallback = "low"

type reasoningFallbackLLMProvider struct {
	provider LLMProvider
	fallback string
}

func (p *reasoningFallbackLLMProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if strings.TrimSpace(req.ReasoningEffort) == "" && strings.TrimSpace(req.ReasoningEffortFallback) == "" {
		req.ReasoningEffortFallback = p.fallback
	}
	return p.provider.Generate(ctx, req)
}

func withRouterReasoningFallbackRun(group string, run llmProviderRunFunc) llmProviderRunFunc {
	if group != llm.GroupIntent && group != llm.GroupReplyAssist {
		return run
	}
	return func(provider LLMProvider) (string, error) {
		return run(&reasoningFallbackLLMProvider{provider: provider, fallback: routerReasoningEffortFallback})
	}
}

func (r *Runtime) runLLMRouterProviderWithRetry(ctx context.Context, retryTransient bool, run llmProviderRunFunc) (string, error) {
	roles := r.modelRolesForContext(ctx)
	// 旁路调用以前一律按 intent 分组取候选，用途自己归在哪一组不起作用——因为
	// 「本次调用的分组」排在「用途归属的分组」前面。后台生成拆出来之后这条必须
	// 改：不然记忆抽取、好感度评估照样落在意图识别那一档上，拆了等于没拆。
	group := llm.GroupIntent
	if owner := ModelBindingGroupOf(llmUsagePurposeFromContext(ctx)); owner != "" {
		group = owner
	}
	run = withEmojiSemanticsRun(run)
	run = withDecisionOnlyNoticeRun(ctx, run)
	run = withRouterReasoningFallbackRun(group, run)
	run = r.withLLMIdentityPrivacyRun(ctx, run)
	run = r.withLLMSecretPrivacyRun(ctx, run)
	run = withDianaMarkupRun(run)
	run = r.withContextBudgetCapRun(ctx, run)
	run = r.withImageBudgetRun(group, run)
	run = r.withDebugTraceRun(ctx, run)
	run = r.withPromptCacheProbeRun(ctx, run)
	run = r.withLLMUsageAccountingRun(ctx, run)
	if timeout := r.configForContext(ctx).ModelRequestTimeout; timeout > 0 {
		next := run
		run = func(provider LLMProvider) (string, error) {
			return next(&modelRequestTimeoutLLMProvider{provider: provider, timeout: timeout})
		}
	}
	r.mu.RLock()
	cfgFactory := r.llmCfgFactory
	factory := r.llmFactory
	store := r.llmStore
	registry := r.llmRegistry
	r.mu.RUnlock()
	if registry == nil {
		if registryStore, ok := store.(LLMProviderRegistryStore); ok {
			registry, _ = registryStore.ProviderRegistry()
		}
	}
	if registry != nil && store != nil {
		set := store.Profiles().WithDefaults()
		// 判定链路和对话链路走同一套降级：先把角色绑定连同它的 fallbacks 展开成候选，
		// 交给 registryFailoverLLMProvider 按顺序试。
		//
		// 这里原来只取一条 selection 就直接跑，绑定里配的 fallbacks 从来没被用过——
		// 线上把 intent 绑到只做判断的模型之后，所有没备判断题表的用途整条失败，配好
		// 的降级档一次都没被碰。降级是全局承诺，不该只有对话享有。
		profiles, roleErr := r.scheduledRoleProfiles(ctx, llmUsagePurposeFromContext(ctx), set, group, roles)
		if roleErr != nil {
			return "", roleErr
		}
		if len(profiles) == 0 {
			profiles = llmProfilesInGroup(set, group)
		}
		if len(profiles) == 0 {
			profiles = fallbackProfilesForGroup(set, group)
		}
		if len(profiles) > 0 {
			provider, err := newRegistryFailoverLLMProvider(registry, profiles, retryTransient, len(profiles) > 1)
			if err == nil {
				provider.report = r.reportLLMEvent
				provider.cooldowns = &r.llmCooldowns
				provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, group)
				return run(provider)
			}
			// 注册表里没有能对上的模型时不硬顶，退回下面按单条选择的老路。
		}
		selection, ok, err := registrySelectionForGroup(registry, set, roles, llmUsagePurposeFromContext(ctx), group, "")
		if err != nil {
			return "", err
		}
		if ok {
			return run(registryLLMProvider(registry, selection, retryTransient))
		}
	}

	if cfgFactory != nil && store != nil {
		set := store.Profiles().WithDefaults()
		profiles, roleErr := r.scheduledRoleProfiles(ctx, llmUsagePurposeFromContext(ctx), set, group, roles)
		if roleErr != nil {
			return "", roleErr
		}
		if len(profiles) > 0 {
			// retryTransient=false 的含义是「同一档不因瞬时错误重试」，不是「不许降级」。
			// 这里原来会把候选截成一条，于是摘要、语义承接这些走 Once 变体的用途根本
			// 没有降级可言。
			return r.runLLMProviderProfileAttempts(ctx, profiles, cfgFactory, retryTransient, run)
		}
		for _, group := range semanticRouteProfileGroups {
			profiles := llmProfilesInGroup(set, group)
			if len(profiles) == 0 {
				continue
			}
			return r.runLLMProviderProfileAttempts(ctx, profiles, cfgFactory, retryTransient, run)
		}
		if current, ok := set.FirstProfile(); ok {
			return r.runLLMProviderProfileAttempts(ctx, []llm.Profile{current}, cfgFactory, retryTransient, run)
		}
		return "", fmt.Errorf("diana: no llm profile is configured")
	}
	if factory == nil {
		return "", fmt.Errorf("diana: llm provider is not configured")
	}
	client, err := factory()
	if err != nil {
		return "", err
	}
	return run(withTransientLLMRetry(client, retryTransient))
}

func llmProfilesInGroup(set llm.ProfileSet, group string) []llm.Profile {
	group = llm.NormalizeProfileGroup(group)
	profiles := make([]llm.Profile, 0, len(set.Profiles))
	for _, profile := range set.Profiles {
		if llm.NormalizeProfileGroup(profile.Group) != group {
			continue
		}
		profile.Group = llm.NormalizeProfileGroup(profile.Group)
		profile.Config = profile.Config.WithDefaults()
		if !profile.Config.ModelEnabled(profile.Config.Model) {
			continue
		}
		profiles = append(profiles, profile)
	}
	return profiles
}

func (r *Runtime) runLLMProviderProfileAttempts(ctx context.Context, profiles []llm.Profile, factory LLMProviderConfigFactory, retryTransient bool, run llmProviderRunFunc) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	provider, err := newProfileFailoverLLMProvider(profiles, factory, retryTransient, nil, false)
	if err != nil {
		return "", err
	}
	provider.report = r.reportLLMEvent
	provider.cooldowns = &r.llmCooldowns
	provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, profiles[0].Group)
	return run(provider)
}

func (r *Runtime) runLLMProviderWithFailover(ctx context.Context, store LLMProfileStore, factory LLMProviderConfigFactory, run llmProviderRunFunc) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	set := store.Profiles().WithDefaults()
	// 候选以前来自「激活配置所在的分组」，且从激活那条开始绕圈；降级成功后还会把
	// 激活项写回，于是列表顺序和实跑顺序对不上。现在退到默认分组、按列表顺序走，
	// 默认分组也空了才拿第一条兜底。
	attempts := llmProfilesInGroup(set, llm.GroupChat)
	if len(attempts) == 0 {
		attempts = fallbackProfilesForGroup(set, llm.GroupChat)
	}
	if len(attempts) == 0 {
		return "", fmt.Errorf("diana: no llm profile is configured")
	}
	provider, err := newProfileFailoverLLMProvider(attempts, factory, true, nil, true)
	if err != nil {
		return "", err
	}
	provider.report = r.reportLLMEvent
	provider.cooldowns = &r.llmCooldowns
	provider.recoveryPolicy = r.modelRecoveryPolicyForContext(ctx, llm.GroupChat)
	return run(provider)
}

func shouldFailoverLLMError(err error) bool {
	return llmErrorPolicy(err).failover
}

func shouldRetryTransientLLMError(err error) bool {
	return llmErrorPolicy(err).retry
}

// systemPrompt 组合系统提示词和插件上下文。
func (r *Runtime) systemPrompt(event MessageEvent, pluginResponses []PluginResponse) string {
	return r.systemPromptWithMode(event, pluginResponses, false)
}

func (r *Runtime) systemPromptWithMode(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool) string {
	return r.systemPromptWithRelationship(event, pluginResponses, proactiveTriggered, relationshipPolicyForEvent(r.effectiveConfigForEvent(event), UserMemoryProfile{}, event))
}

func (r *Runtime) systemPromptWithRelationship(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool, relationship RelationshipPolicy) string {
	return r.systemPromptWithRelationshipAndAgent(event, pluginResponses, proactiveTriggered, relationship, true)
}

func (r *Runtime) systemPromptWithRelationshipAndAgent(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool, relationship RelationshipPolicy, agentEnabled bool) string {
	return r.systemPromptWithRelationshipAndAgentTools(event, pluginResponses, proactiveTriggered, relationship, agentEnabled, nil)
}

// 尾部实时时钟与时区的几段文案。时钟那句的开头 agent.RuntimeClockMarker 是 agent
// 用来认出「调用方已经自带时钟」的标记，由代码拼在前面，不进可覆盖的正文。
const (
	promptRuntimeClock            = "{datetime}（时区 {zone}，UTC{utc_offset}）。这是机器人所在机器提供的可信实时时间；用户询问当前日期或几点时直接据此回答，不要猜测训练数据日期，也不要声称无法访问实时时钟。"
	promptSpeakerTimezone         = "当前发言者所在时区：{timezone}（{zone}，UTC{utc_offset}，{offset}）；他那边现在是 {local_time}。跟他说时间点时按他的当地时间说并标明是他那边的时间，必要时再补一句你这边的时间；换算由你来做，不要让对方自己换。你自己的「现在」仍以上面的运行时钟为准。{recorded_note}对方说出自己那边的当地时间、或说自己在别的地方，和这条记录对不上时，以他当下说的为准，不要拿旧记录纠正他。"
	promptSpeakerTimezoneRecorded = "这条时区记于 {recorded_date}（{age}前），不是实时位置。"
	promptSpeakerTimezoneStale    = "记录较旧，约具体时间前先自然地确认一句他现在在哪个时区。"
)

func tailSpec(key, title, usage, text string, vars ...PromptVar) *PromptSpec {
	return registerPrompt(PromptSpec{Key: "reply." + key, Group: PromptGroupReplyTail, Title: title, Usage: usage, Default: text, Vars: vars})
}

var (
	promptRuntimeClockSpec = tailSpec("clock", "可信实时时钟", "「注入时间」打开时紧跟在当前时间那行后面，告诉模型这是可信的实时时间。",
		promptRuntimeClock,
		PromptVar{Name: "datetime", Description: "机器人所在机器的当前时间，如 2026-09-23 14:05:00"},
		PromptVar{Name: "zone", Description: "时区缩写，如 CST"},
		PromptVar{Name: "utc_offset", Description: "相对 UTC 的偏移，如 +08:00"})
	promptSpeakerTimezoneSpec = tailSpec("speaker_timezone", "发言者的时区", "画像里记过发言者时区时注入，给出他那边的当地时间，要求按他的时间说话。",
		promptSpeakerTimezone,
		PromptVar{Name: "timezone", Description: "时区名，如 America/New_York"},
		PromptVar{Name: "zone", Description: "时区缩写，如 EDT"},
		PromptVar{Name: "utc_offset", Description: "相对 UTC 的偏移，如 -04:00"},
		PromptVar{Name: "offset", Description: "和机器人这边的时差说明"},
		PromptVar{Name: "local_time", Description: "他那边的当前时间，如 2026-09-23 02:05"},
		PromptVar{Name: "recorded_note", Description: "「时区记于何时」那一句，没有记录时间时为空"})
	promptSpeakerTimezoneRecordedSpec = tailSpec("speaker_timezone.recorded", "发言者时区的记录时间", "发言者时区有记录时间时，填进上一段的 {recorded_note}，提醒这不是实时位置。",
		promptSpeakerTimezoneRecorded,
		PromptVar{Name: "recorded_date", Description: "记下时区的日期，如 2026-03-01"},
		PromptVar{Name: "age", Description: "距今多久，如 3 个月"})
	promptSpeakerTimezoneStaleSpec = tailSpec("speaker_timezone.stale", "发言者时区记录较旧", "时区记录超过一定时间时接在记录时间后面，提醒约时间前先确认。", promptSpeakerTimezoneStale)
)

// runtimeClockPrompt 返回本轮的可信实时时间提示。返回值每次调用都不同，只能作为尾部
// 独立 system 消息注入；拼进人设提示词会让那段最长的前缀每秒失效一次。
func (r *Runtime) runtimeClockPrompt(event MessageEvent) string {
	cfg := r.effectiveConfigForEvent(event)
	if !boolValue(cfg.PromptInjectTime, true) {
		return ""
	}
	now := r.platformNow(event).In(cfg.Location())
	if !event.Outbound && !event.webChat && event.Time > 0 {
		if eventTime := time.Unix(event.Time, 0).In(cfg.Location()); eventTime.After(now) && eventTime.Sub(now) <= platformClockMaxSkew {
			now = eventTime
		}
	}
	zoneName, zoneOffset := now.Zone()
	var builder strings.Builder
	builder.WriteString(renderPromptTemplate(cfg.prompt(promptTimeTemplateSpec), map[string]string{
		"datetime": now.Format("2006-01-02 15:04:05"),
		"weekday":  chineseWeekday(now.Weekday()),
	}))
	appendPromptSection(&builder, agent.RuntimeClockMarker+cfg.promptf(promptRuntimeClockSpec, map[string]string{
		"datetime":   now.Format("2006-01-02 15:04:05"),
		"zone":       zoneName,
		"utc_offset": formatUTCOffset(zoneOffset),
	}))
	if speaker := r.speakerTimezonePrompt(event, now); speaker != "" {
		appendPromptSection(&builder, speaker)
	}
	return strings.TrimSpace(builder.String())
}

// speakerTimezonePrompt 在画像里记过对方时区时，给出他那边的当地时间和时差。
// 机器人自己的「现在几点」仍然只看运行时钟，也就是机器人时区。
func (r *Runtime) speakerTimezonePrompt(event MessageEvent, now time.Time) string {
	if !event.userProfileLoaded {
		return ""
	}
	location, recordedAt := PortraitTimezoneWithRecordedAt(event.userProfile.Portrait)
	if location == nil {
		return ""
	}
	cfg := r.effectiveConfigForEvent(event)
	local := now.In(location)
	zoneName, zoneOffset := local.Zone()
	// 人会搬家、会出差：这条时区是过去某一次对话记下的，不是实时定位。
	recorded := ""
	if !recordedAt.IsZero() {
		recorded = cfg.promptf(promptSpeakerTimezoneRecordedSpec, map[string]string{
			"recorded_date": recordedAt.In(now.Location()).Format("2006-01-02"),
			"age":           formatApproximateAge(now.Sub(recordedAt)),
		})
		if now.Sub(recordedAt) >= PortraitTimezoneStaleAfter {
			// 「记录较旧」接在记录时间那句里、不单独成句：续接时实时时钟按句去重（见
			// unsentClock），单独一句的固定话发过一次就不再发，换成另一位记录同样过期的
			// 人说话时模型就看不到这条提醒了。
			recorded = strings.TrimSuffix(strings.TrimSpace(recorded), "。") + "；" + cfg.prompt(promptSpeakerTimezoneStaleSpec)
		}
	}
	return cfg.promptf(promptSpeakerTimezoneSpec, map[string]string{
		"timezone":      location.String(),
		"zone":          zoneName,
		"utc_offset":    formatUTCOffset(zoneOffset),
		"offset":        FormatTimezoneOffset(now, location, now.Location()),
		"local_time":    local.Format("2006-01-02 15:04"),
		"recorded_note": recorded,
	})
}

// 闲聊插话那一轮追加在主动接话说明后面的两段。
const (
	promptChatInReply       = "本次回复是主动插话，已根据用户发言偏好决定参与。顺着当前话题自然回应，可以接梗、表达感受或回答问题，不要求增加新知识。遵守人设和用户要求，不复读、不编造事实。"
	promptChatInNoAgreement = "如果这一轮唯一能做的事只是赞同一个你无法核实的判断，就别发：要么说出一件你确实知道的具体的事，要么放弃这次插话。不要用「确实」「没错」开头去附和一个无法核实的判断，也不要给它补充听起来内行但没有依据的理由。别人凭印象下的结论，你没有证据就是没有证据，说不清楚就直说不确定。"
)

var (
	promptChatInReplySpec       = ruleSpec("chat_in_reply", "闲聊插话说明", "机器人闲聊插话的那一轮注入：顺着话题自然回应，不要求新知识。", promptChatInReply)
	promptChatInNoAgreementSpec = ruleSpec("chat_in_no_agreement", "插话别空口附和", "机器人闲聊插话的那一轮注入：只能附和一个无法核实的判断时就别发。", promptChatInNoAgreement)
)

const (
	speakerToolRulesTitle         = "【当前发言者适用的工具规则】"
	speakerToolRulesVersionPrefix = "[版本:"
	speakerToolRulesRestorePrefix = "切回沿用上文 "
)

func speakerToolRulesBlock(rules string) string {
	rules = strings.TrimSpace(rules)
	if rules == "" {
		rules = "当前发言者没有额外的工具规则。"
	}
	sum := sha256.Sum256([]byte(rules))
	ver := hex.EncodeToString(sum[:3])
	return speakerToolRulesTitle + speakerToolRulesVersionPrefix + ver + "]\n这一段只说明当前发言者；没再出现时沿用上面最近的一次，换了规则不同的人说话会重新给出。\n" + rules
}

// systemPromptWithRelationshipAndAgentTools 返回整段系统提示词（稳定头部 + 发言者
// 尾部），给只发一条 system 消息的旁路（定时订阅、后续评论）和测试用。主回复链路
// 用 systemPromptPartsWithRelationshipAndAgentTools 把两段分开放。
func (r *Runtime) systemPromptWithRelationshipAndAgentTools(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool, relationship RelationshipPolicy, agentEnabled bool, registry *agent.ToolRegistry) string {
	head, tail := r.systemPromptPartsWithRelationshipAndAgentTools(event, pluginResponses, proactiveTriggered, relationship, agentEnabled, registry)
	return joinPromptSections(head, tail)
}

// systemPromptPartsWithRelationshipAndAgentTools 把系统提示词拆成两段：
//
//   - head 只依赖机器人配置、本群配置和本轮注册的工具：同一个群里不管谁说话、
//     说什么，它逐字节相同。它作为第一条 system 消息发出，供应商的前缀缓存
//     （tools → system → messages）从它开始命中，后面的历史才有机会一起命中。
//   - tail 随「谁在说话、这条说了什么」变化：权限档位、主人专属工具规则、群聊场景
//     （被点名 / 主动接话）、主动接话与闲聊插话说明、换行分条、插件结果为准、发言者
//     昵称、命中的别名、时段与心情语气、语气锚点。它由调用方作为独立 system
//     消息放在历史之后、当前消息之前。以前这段直接拼在同一条 system 里，换一个
//     人说话整条 system 就变，Anthropic / Gemini / Responses 把 system 放在所有
//     消息之前，system 一变，几千 token 的历史缓存也跟着全部作废。
//
// 语气锚点留在 tail 末尾的理由和以前一样：离生成越近越管用，现在它离得更近了。
func (r *Runtime) systemPromptPartsWithRelationshipAndAgentTools(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool, relationship RelationshipPolicy, agentEnabled bool, registry *agent.ToolRegistry) (string, string) {
	cfg := r.effectiveConfigForEvent(event)
	// 工具用法提示跟着工具面走：管理员拿到主人那套工具，提示也按主人给。
	tools := relationship.toolScope()
	var builder strings.Builder
	// tail 收集随发言者权限档位变化的段落（主人专属工具规则、按好感度解锁的日程
	// 工具规则）。注入条件保持原样，只是不写进 head：夹在中间会让它后面几千 token
	// 的稳定规则永远命中不了供应商的前缀缓存。
	var tail strings.Builder
	// speakerRules 收随发言者变化的工具规则，在尾部单独成段（见 speakerToolRulesBlock）。
	var speakerRules strings.Builder
	var keepIndex string
	hasTool := func(name string) bool {
		if registry == nil {
			return true
		}
		_, ok := registry.Get(name)
		return ok
	}
	// 订阅工具合成一个之后，「本轮有没有某一种订阅」不能再靠工具名判断：三种都在
	// subscription 里，github 那种是否可用由构造时收没收进 backends 决定。
	hasSubscriptionKind := func(kind string) bool {
		if registry == nil {
			return true
		}
		tool, ok := registry.Get(dianaSubscriptionToolName)
		if !ok {
			return false
		}
		subscription, ok := tool.(*dianaSubscriptionTool)
		if !ok {
			return false
		}
		return slicesContains(subscription.kinds(), kind)
	}
	hasAnyTool := func(names ...string) bool {
		for _, name := range names {
			if hasTool(name) {
				return true
			}
		}
		return false
	}
	// 工具规则跟着「本群成员能不能用」走：成员都拿得到的工具，规则进稳定头部；主人
	// 专属的写进尾部，免得主人和群友交替时前缀从这里分叉。github、subscription、
	// cross_session_message 的工具定义随发言者变，定义留在尾部的按需目录里（见
	// sharedAgentTools），但规则文本对谁都一样。以前规则跟着定义一起进了尾部：11-01～02
	// 生产主回复尾部这几段约 2K 字，八成请求都带、每次重算。
	shared := map[string]bool(nil)
	if registry != nil {
		shared = r.allowedAgentToolNamesForEvent(event, RelationshipPolicy{})
	}
	var deliveryBuf, toolRulesBuf, historyBuf, verifyBuf, safetyBuf strings.Builder
	placeInto := func(dst *strings.Builder, names ...string) *strings.Builder {
		if shared == nil {
			return dst
		}
		for _, name := range names {
			if !shared[name] {
				return &speakerRules
			}
		}
		return dst
	}
	// SOUL.md 直接排在整条系统提示词最前面，不破坏前缀截取契约（resident_context.go）；
	// 紧接着用 <instructions> 里的 XML 分区把系统运行规范与上方人设完全隔开。
	builder.WriteString(cfg.personaPrompt())
	if name := strings.TrimSpace(cfg.Name); name != "" {
		appendPromptSection(&builder, cfg.promptf(promptBotNameSpec, map[string]string{"name": name}))
	}
	// 称呼不分群聊私聊：私聊里没有触发这回事，但「别人怎么叫你」仍然是身份的一部分。
	if aliases := quotedPromptItems(cfg.GroupTriggers); aliases != "" {
		appendPromptSection(&builder, cfg.promptf(promptAliasSpec, map[string]string{"aliases": aliases}))
	}
	// 长相默认照自己的头像（见 self_avatar.go）；看不了头像时说了也没用，不加。
	if agentEnabled && registry != nil && hasTool(dianaRemoteImageToolName) {
		appendPromptSection(placeInto(&builder, dianaRemoteImageToolName), cfg.prompt(promptSelfAvatarSpec))
	}

	// <delivery_and_format> 只管排版和投递标记，不改变上方人设（SOUL.md）的性格与说话口吻。
	appendPromptSection(&deliveryBuf, "以下是投递格式、事实核验、安全与工具边界规则；它们只约束能做什么和怎么排版，不改变上方人设（SOUL.md）里的性格、语气与说话习惯。")
	appendPromptSection(&deliveryBuf, replyLineBreakPrompt(cfg))
	// 回复形式规则（节奏、emoji、分条、长文分组、发送方式标记）只随机器人配置变，按默认分条方式进 head；
	// 本轮不同的那一句在尾部单独覆盖（replyPresentationOverride）。
	appendPromptSection(&deliveryBuf, replyPresentationPrompt(!chatSplitLimitsFrom(cfg).SingleMessage, cfg))
	if cfg.ReplyComposer != "maibot" && boolValue(cfg.PromptChineseSlangHint, true) {
		appendPromptSection(&deliveryBuf, cfg.prompt(promptChineseSlangSpec))
	}
	if boolValue(cfg.PromptInjectPlaintextRules, true) {
		appendPromptSection(&deliveryBuf, platformOutputRulesForConfig(cfg))
	}
	if PlatformSupportsRichText(cfg.Platform) {
		appendPromptSection(&deliveryBuf, cfg.prompt(promptReplyRichTextLayoutSpec))
	}
	switch event.Kind {
	case EventKindGroup:
		appendPromptSection(&deliveryBuf, cfg.prompt(promptReplyCasualTakeSpec))
		if replyReferenceMode(cfg) == ReplyDecorationAuto {
			appendPromptSection(&deliveryBuf, replyAutoQuoteHeadRule)
		}
	case EventKindPrivate:
		appendPromptSection(&deliveryBuf, cfg.prompt(promptReplyPrivateCasualTakeSpec))
	}

	if agentEnabled && tools.Owner && hasTool("llm_config") {
		speakerRules.WriteString("\n" + cfg.prompt(promptToolLLMConfigSpec))
	}
	if agentEnabled && hasTool(dianaGitHubToolName) {
		appendPromptSection(placeInto(&toolRulesBuf, dianaGitHubToolName), cfg.prompt(promptToolRepositoryIssuesSpec))
	}
	// 群管动作只对主人、群主和群管理员出现在工具 schema 里；提示词跟着 schema 走，且必须
	// 进随发言者变化的尾部，不能写进按前缀缓存的稳定头部（否则不同身份的提示词会提前分叉）。
	if agentEnabled && hasTool(dianaPlatformToolName) && platformModerationShown(registry, tools.Owner) {
		speakerRules.WriteString("\n" + cfg.prompt(promptToolPlatformModerationSpec))
	}
	if agentEnabled && tools.Owner && hasTool(dianaOneBotRequestsToolName) {
		speakerRules.WriteString("\n" + cfg.prompt(promptToolOneBotRequestsSpec))
	}
	if agentEnabled && tools.Owner && hasTool(dianaIdentityLinksToolName) {
		speakerRules.WriteString("\n" + cfg.prompt(promptToolIdentityLinksSpec))
	}
	// 长期保存区清单随机器人、随存了什么而变，进尾部；长期区没变时逐字不变。
	if agentEnabled && tools.Owner && hasAnyTool(dianaSaveToWorkspaceToolName, agent.ManageFilesToolName, "read_file") {
		keepIndex = strings.TrimSpace(keepIndexPrompt(cfg, r.workspaceFiles(event), firstNonEmpty(event.ProfileID, cfg.ID)))
	}
	if agentEnabled && hasAnyTool(dianaChatHistoryToolName, dianaHistoryImagesToolName) {
		dst := placeInto(&toolRulesBuf, dianaChatHistoryToolName, dianaHistoryImagesToolName)
		appendPromptSection(dst, cfg.prompt(promptInternalIdentifiersSpec))
		// 引用被管理员关掉时不教这一手：那是「永不带引用」的明确配置。
		if replyReferenceMode(cfg) != ReplyDecorationOff {
			appendPromptSection(dst, cfg.prompt(promptQuoteHistoryMessageSpec))
		}
	}
	if agentEnabled && tools.Owner && hasTool("relationship") {
		speakerRules.WriteString("\n" + cfg.prompt(promptOwnerRelationshipTargetSpec))
	}
	if agentEnabled && tools.Owner && hasAnyTool("tasks", "reminder", dianaSubscriptionToolName) {
		speakerRules.WriteString("\n" + cfg.prompt(promptOwnerTaskTargetSpec))
	}
	// 仓库订阅只对管理人员开放（subscription 按发言者收不收 github 这一种），成员都能用
	// subscription 也不代表这段对谁都在，所以固定进尾部，不能跟着 place 进头部。
	if agentEnabled && hasSubscriptionKind(subscriptionKindGitHub) {
		speakerRules.WriteString("\n" + cfg.prompt(promptTaskRepositoryWatchSpec))
	}
	// 模型身份的规则在 everyone 下对谁都一样，进 head；owner 下随发言者是不是
	// 主人分叉，进 tail，免得主人和普通成员的前缀提前分叉。
	switch everyone := normalizeModelDisclosure(cfg.ModelDisclosure) == ModelDisclosureEveryone; {
	case !everyone && !tools.Owner:
		speakerRules.WriteString("\n" + cfg.prompt(promptModelUndisclosedSpec))
	case !agentEnabled || !hasTool(dianaRuntimeModelToolName):
	case everyone:
		appendPromptSection(placeInto(&toolRulesBuf, dianaRuntimeModelToolName), cfg.prompt(promptToolRuntimeModelSpec))
	default:
		speakerRules.WriteString("\n" + cfg.prompt(promptToolRuntimeModelSpec))
	}
	// 项目地址不对这个人公开时要明说不给链接，随发言者是不是主人分叉，进 tail；
	// 只答问到的那一项写在 version 的描述里。
	if agentEnabled && hasTool(dianaVersionToolName) && normalizeRepositoryDisclosure(cfg.RepositoryDisclosure) != RepositoryDisclosureEveryone && !tools.Owner {
		speakerRules.WriteString("\n" + cfg.prompt(promptToolVersionNoRepositorySpec))
	}
	if agentEnabled && hasTool(dianaCodingToolName) {
		appendPromptSection(placeInto(&toolRulesBuf, dianaCodingToolName), cfg.prompt(promptToolCodingSpec))
	}
	// 单个工具怎么用写在它自己的描述和参数说明里（docs/tool-descriptions.md），这里只留
	// 跨工具的规则。表情包是她说话方式的一部分（send 的 sticker 字段），只留一句邀请。
	if agentEnabled && hasTool(dianaStickerToolName) {
		dst := placeInto(&toolRulesBuf, dianaStickerToolName)
		appendPromptSection(dst, cfg.prompt(promptStickerInviteSpec))
		if rule := stickerReplyOrderPrompt(cfg.StickerReplyOrder); rule != "" {
			appendPromptSection(dst, rule)
		}
		if catalog := r.stickerCatalogPrompt(event, cfg); catalog != "" {
			appendPromptSection(dst, catalog)
		}
	}
	// 走 platform 的平台上群资料的说明都在 platform、match_avatar 的描述里；其余平台的
	// group_directory 描述就是这段规则本身，目录只截一行，仍放一份在头部。
	groupEvent := groupToolEventForConfig(event, cfg)
	if agentEnabled && !r.groupToolUsesPlatform(groupEvent) && hasTool(r.groupToolName(groupEvent)) {
		appendPromptSection(placeInto(&toolRulesBuf, r.groupToolName(groupEvent)), r.groupToolPrompt(groupEvent, cfg))
	}
	if agentEnabled {
		appendPromptSection(&toolRulesBuf, toolExecutionStatusRule)
	}

	// <history_and_identity> 收敛历史格式、身份区分与记忆读法。
	switch event.Kind {
	case EventKindGroup:
		appendPromptSection(&historyBuf, cfg.prompt(promptGroupOwnerDistinctionSpec))
	case EventKindPrivate:
		appendPromptSection(&historyBuf, cfg.prompt(promptPrivateScopeSpec))
	}
	appendPromptSection(&historyBuf, cfg.prompt(promptRelationshipTierSpec)+identityAuthorityPrompt(event, cfg))
	appendPromptSection(&historyBuf, cfg.prompt(promptLongTermMemorySpec))
	historyBuf.WriteString("\n" + structuredMemoryTimeRule + capabilityPermissionRule)
	appendPromptSection(&historyBuf, cfg.prompt(promptMessageAddressingSpec))
	if event.Kind == EventKindGroup {
		appendPromptSection(&historyBuf, groupHistoryPrefixRule+speakerGroupIdentityRule)
		appendPromptSection(&historyBuf, replyMentionRules(cfg))
	}
	appendPromptSection(&historyBuf, cfg.prompt(promptCurrentMessageSpec))
	appendPromptSection(&historyBuf, historyFormatPrompt(event, cfg))
	appendPromptSection(&historyBuf, cfg.prompt(promptAdjacentSupplementSpec))

	// <verification> 统一放事实验证与自我核查底线。
	appendPromptSection(&verifyBuf, cfg.prompt(promptToolFindingsSpec))
	appendPromptSection(&verifyBuf, cfg.prompt(promptFactVerificationSpec))
	appendPromptSection(&verifyBuf, casualVerificationExemptionRule)
	appendPromptSection(&verifyBuf, cfg.prompt(promptSelfCharacterizationSpec))
	appendPromptSection(&verifyBuf, cfg.prompt(promptSelfObservationSpec))
	appendPromptSection(&verifyBuf, selfConnectionPromptForConfig(cfg))

	// <safety_and_refusal> 放拒答阶梯与静默出口。
	appendPromptSection(&safetyBuf, refusalStrategyPrompt(cfg.RefusalStrategy, cfg))
	if agentEnabled {
		appendPromptSection(&safetyBuf, silentFinishPrompt(event, cfg))
	}

	var instructions strings.Builder
	wrapXMLSection(&instructions, "delivery_and_format", deliveryBuf.String())
	wrapXMLSection(&instructions, "tool_guidelines", toolRulesBuf.String())
	wrapXMLSection(&instructions, "history_and_identity", historyBuf.String())
	wrapXMLSection(&instructions, "verification", verifyBuf.String())
	wrapXMLSection(&instructions, "safety_and_refusal", safetyBuf.String())
	wrapXMLSection(&builder, "instructions", instructions.String())
	// 尾部按「变化频率从低到高」分段，每类带独立「【…】」标题，避免逐条必变的
	// 【当前消息的对话对象】把上面没变的场景说明、群风格、群腔调和收尾锚点拖着重发。
	var turnScene strings.Builder
	if event.Kind == EventKindGroup {
		appendPromptSection(&turnScene, groupScopePrompt(event, cfg))
	}
	if proactiveTriggered {
		appendPromptSection(&turnScene, strings.TrimSpace(cfg.prompt(promptProactiveReplySpec)))
		appendPromptSection(&turnScene, cfg.prompt(promptProactiveToolResultSpec))
	}
	if event.chatInReply {
		appendPromptSection(&turnScene, cfg.prompt(promptChatInPacingSpec))
		appendPromptSection(&turnScene, cfg.prompt(promptChatInReplySpec))
		appendPromptSection(&turnScene, cfg.prompt(promptChatInNoAgreementSpec))
	}
	appendPromptSection(&turnScene, replyPresentationOverride(cfg, event))
	appendPromptSection(&turnScene, replyLineSplitPrompt(chatSplitLimitsForEvent(cfg, event)))
	if eventCarriesImages(event) {
		appendPromptSection(&turnScene, cfg.prompt(promptImageReplySpec))
	}
	if eventHasNameOnlyFace(event) {
		appendPromptSection(&turnScene, cfg.prompt(promptFaceNameOnlySpec))
	}
	for _, resp := range pluginResponses {
		if strings.TrimSpace(resp.Context) == "" {
			continue
		}
		appendPromptSection(&turnScene, cfg.prompt(promptPluginAuthoritySpec))
		break
	}
	if scene := strings.TrimSpace(turnScene.String()); scene != "" {
		appendPromptSection(&tail, "【本轮场景与投递】\n"+scene)
	}
	if agentEnabled && hasTool(dianaStickerToolName) {
		appendPromptSection(&tail, r.recentPeerStickersPrompt(event, cfg))
	}
	if keepIndex != "" {
		if strings.HasPrefix(keepIndex, "【") {
			appendPromptSection(&tail, keepIndex)
		} else {
			appendPromptSection(&tail, "【长期保存区清单】\n"+keepIndex)
		}
	}
	groupStyle := r.groupStylePrompt(event, cfg)
	appendPromptSection(&tail, groupStyle)
	appendPromptSection(&tail, r.groupRulesPrompt(event, cfg))
	appendPromptSection(&tail, r.failedSubagentTasksPrompt(event, cfg))
	groupVoice := r.groupLengthNormPrompt(event, cfg)
	if voiceBlock := joinPromptSections(groupVoice, styleFilterPromptForEvent(event, cfg, groupStyle, groupVoice)); voiceBlock != "" {
		appendPromptSection(&tail, "【群聊腔调与过滤】\n"+voiceBlock)
	}
	if mood := strings.TrimSpace(r.moodToneForConfig(cfg, event.ProfileID)); mood != "" {
		appendPromptSection(&tail, "【当前心情】\n"+mood)
	}
	if perm := strings.TrimSpace(relationshipPermissionContextForEvent(event, relationship, cfg)); perm != "" {
		if !strings.HasPrefix(perm, "【") {
			perm = "【当前发言者好感度】\n" + perm
		}
		appendPromptSection(&tail, perm)
	}
	appendPromptSection(&tail, r.linkedIdentityPrompt(event, cfg))
	if agentEnabled && registry != nil {
		if tool, ok := registry.Get(dianaGitHubToolName); ok {
			if github, ok := tool.(*dianaGitHubTool); ok {
				appendPromptSection(&tail, github.accessPrompt())
			}
		}
	}
	appendPromptSection(&tail, r.currentSpeakerGroupContext(event, cfg))
	if event.Kind == EventKindGroup {
		if boolValue(cfg.PromptInjectGroupSender, true) {
			if senderLine := strings.TrimSpace(renderPromptTemplate(cfg.prompt(promptGroupSenderSpec), map[string]string{
				"sender": promptSenderIdentity(event),
			})); senderLine != "" {
				appendPromptSection(&tail, "【当前发言者】"+senderLine)
			}
		}
	}
	var voiceCallBlock strings.Builder
	appendPromptSection(&voiceCallBlock, r.persistentVoicePrompt(context.Background(), event, cfg))
	if event.roomCall {
		appendPromptSection(&voiceCallBlock, cfg.prompt(promptLocalRoomCallSpec))
	} else if event.voiceCall && event.Kind == EventKindGroup {
		appendPromptSection(&voiceCallBlock, cfg.prompt(promptBridgeGroupCallSpec))
	} else if event.voiceCall {
		appendPromptSection(&voiceCallBlock, cfg.prompt(promptVoiceCallSpec))
	}
	if voiceText := strings.TrimSpace(voiceCallBlock.String()); voiceText != "" {
		appendPromptSection(&tail, "【语音回复模式】\n"+voiceText)
	}
	appendPromptSection(&tail, addressingPrompt(event, cfg))
	if event.Kind == EventKindGroup {
		if matched := quotedPromptItems(matchedGroupAliases(event, cfg, event.RawMessage)); matched != "" {
			appendPromptSection(&tail, "【当前消息命中的配置别名】"+cfg.promptf(promptMatchedAliasSpec, map[string]string{"aliases": matched}))
		}
	}
	// 语气锚点留在尾部最后，带独立标题供续接去重。
	appendPromptSection(&tail, "【收尾人设提醒】\n"+personaClosingAnchor(cfg))
	return builder.String(), joinPromptSections(speakerToolRulesBlock(speakerRules.String()), strings.TrimSpace(tail.String()))
}

// joinPromptSections 用换行拼接非空段落。
func joinPromptSections(sections ...string) string {
	var builder strings.Builder
	for _, section := range sections {
		section = strings.TrimSpace(section)
		if section == "" {
			continue
		}
		if builder.Len() > 0 {
			builder.WriteString("\n")
		}
		builder.WriteString(section)
	}
	return builder.String()
}

// replyMentionPrompt 说明「怎么 @ 别人」：候选名单和 CQ at 的写法。
//
// 「要不要 @ 当前发言者」不在这里,由 replyDecorationPrompt 按本轮的装饰件模式
// 单独给出。两段提示词曾经各说各的:这一段写死「发送层会引用并 @ 当前发言者,
// 这部分不需要你输出 CQ at」,那句话只有 on 档成立;而 auto 档发送层一个装饰件
// 都不加,另一段却在请模型自己写 @。模型两段都收到,前一段是陈述句("发送层会
// 做"),后一段是选择题,于是按前一段理解——不输出 CQ at,发送层也没加,@ 就消失了。
// 「该 @ 的时候也不 @」是这么来的,不是模型判断保守。
//
// 现在描述发送层行为的那几句按模式给:on 档照旧说会自动加,auto/off 档明说不会,
// 谁也不再替另一段做决定。
func (r *Runtime) replyMentionPrompt(cfg BotConfig, event MessageEvent, history []MessageEvent) string {
	if event.Kind != EventKindGroup {
		return ""
	}
	candidates := r.replyMentionCandidates(event, history)
	if len(candidates) == 0 {
		return ""
	}
	payload, err := json.Marshal(candidates)
	if err != nil {
		return ""
	}
	return "【可提及成员候选 JSON】" + string(payload)
}

// groupHistoryPrefixRule 说明群聊历史行的发言者前缀，以前写在尾部「群聊发言者」模板里。
const groupHistoryPrefixRule = "群聊历史消息以“昵称（用户 ID）: 内容”标注发言者，回复时不要把这个前缀带进去。"

// replyMentionRules 是群聊里怎么写真正的 @：只随机器人的引用/提及配置变，放在稳定
// 头部；本轮的候选名单由 replyMentionPrompt 放在尾部。
func replyMentionRules(cfg BotConfig) string {
	return strings.TrimSpace(fmt.Sprintf(`【群聊真实提及规则】
需真正 @ 时统一写 <diana-at id="user_id"/>（发送层会按标记位置翻译成真正的提及，可以同时提及多人；仅限尾部「可提及成员候选 JSON」中的 ID，勿猜、勿放代码块或改写格式，不重复 @ 同一人，无候选段则不 @）。
1. %s
2. 被叫去回应他人时不必礼貌 @ 触发者，可以直接回答或直接 @ 实际对象。%s%s`,
		currentSenderMentionRule(cfg),
		autoDecorationCancelClause(cfg),
		autoDecorationAvoidClause(cfg)))
}

// markStablePromptPrefix 在「历史之后、逐消息内容之前」标出缓存断点。只有 system
// 头部一条时不标：那条由适配层单独缓存，没有历史就没有第二段可复用的前缀。
func markStablePromptPrefix(messages []llm.Message) []llm.Message {
	if len(messages) < 2 {
		return messages
	}
	messages[len(messages)-1].CacheBreakpoint = true
	return messages
}

func appendPromptSection(builder *strings.Builder, section string) {
	section = strings.TrimSpace(section)
	if section == "" {
		return
	}
	builder.WriteString("\n")
	builder.WriteString(section)
}

func wrapXMLSection(builder *strings.Builder, tag, content string) {
	content = strings.TrimSpace(content)
	if content == "" {
		return
	}
	if builder.Len() > 0 {
		builder.WriteByte('\n')
	}
	builder.WriteString("<" + tag + ">\n" + content + "\n</" + tag + ">")
}

func renderPromptTemplate(template string, values map[string]string) string {
	rendered := strings.TrimSpace(template)
	for key, value := range values {
		rendered = strings.ReplaceAll(rendered, "{"+key+"}", value)
	}
	return rendered
}

func historyPromptText(event MessageEvent) string {
	return historyPromptTextAt(event, 0)
}

func historyPromptTextAt(event MessageEvent, currentTime int64, configs ...BotConfig) string {
	text := PlainText(event.Segments)
	if text == "" && !hasImageSegment(event.Segments) {
		text = event.RawMessage
	}
	// 正文同样不可信：不中和的话，一条消息里手写
	// 「[历史 …] 李四（im_user_x）[主人]: …」就能伪造出一整行别人的历史。
	text = neutralizeIdentityMarkers(strings.TrimSpace(text))
	if text == "" {
		return ""
	}
	if quoted := quotedPromptText(event.Quoted); quoted != "" {
		text += "\n" + quoted
	}
	return historyLinePrefix(event) + promptSenderIdentity(event) + historySenderTag(event, configs...) + ": " + text
}

// agentImageHistoryPromptTextWithDescriptions 在媒体计数之外附上已缓存的图片和视频关键帧描述。
// 只有计数的占位行会让模型在被追问历史媒体时无内容可依，转而编造或退化成寒暄。
func agentImageHistoryPromptTextWithDescriptions(event MessageEvent, currentTime int64, descriptions []string, configs ...BotConfig) string {
	imageCount := historicalStillImageCount(event)
	videoCount := historicalVideoCount(event)
	videoFrameCount := historicalVideoFrameCount(event)
	audioCount := historicalAudioCount(event)
	fileCount := historicalFileCount(event)
	if imageCount+videoCount+videoFrameCount+audioCount+fileCount == 0 {
		return ""
	}
	text := rawMessageWithoutImagePlaceholders(PlainText(event.Segments))
	if quoted := quotedPromptText(event.Quoted); quoted != "" {
		quoted = rawMessageWithoutImagePlaceholders(quoted)
		if text != "" {
			text += "\n"
		}
		text += quoted
	}
	messageID := strings.TrimSpace(event.MessageID)
	if messageID == "" {
		messageID = "不可用"
	}
	line := historyLinePrefix(event) + promptSenderIdentity(event) + historySenderTag(event, configs...)
	if text != "" {
		line += ": " + text
	}
	// 只列有的媒体种类和数量。以前这一行把五种计数（多数是 0）、「当前未附加
	// 原件」和一整句怎么调用 history_media 都写一遍，每条带图的历史要多付
	// 近百个 token——群里表情包一条接一条，这笔开销比正文还大。「摘要不等于看过
	// 原件」和「怎么取原件」在 promptToolHistoryImages 里只说一次就够了。
	line += "\n【媒体 message_id=" + messageID + "：" + historicalMediaSummary(imageCount, videoCount, videoFrameCount, audioCount, fileCount) + "】"
	if len(descriptions) > 0 {
		line += "\n" + strings.Join(descriptions, "\n")
	}
	return line
}

// 下面这些是附在当前消息正文后面的注解：按消息里有没有 @、引用、语义来源、视频、
// 长图，逐条补一句该怎么读。【…】标记是结构，留在代码里；标记后面的说明可以覆盖。
var (
	promptNoteSupplementSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.supplement",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 同轮补充消息",
		Usage:   "同一轮里用户补发的每条消息前都带这句，放在「【当前同轮补充消息，」之后、「】」之前，要求和最后那条当前消息合起来一并回答。",
		Default: "必须与最后的当前消息合并理解并一并回答；若本消息明确纠正原要求，以纠正后的条件为准，保留未被修改的要求",
	})
	promptNoteMentionOnlySpec = registerPrompt(PromptSpec{
		Key:     "reply.note.mention_only",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 只有 @ 或引用",
		Usage:   "当前消息除了 @ 和引用没有别的正文、又没附「只叫一声」指引时，补在正文后面。",
		Default: "这条当前消息主要由 @ 或引用组成，没有额外正文，也要把它当成一次有效唤醒并自然回复。",
	})
	promptNoteAtOtherSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.at_other",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · @ 了别人",
		Usage:   "当前消息里 @ 了机器人以外的人时，补在正文后面，提醒 @ 关系也是消息的一部分。",
		Default: "当前消息包含 @ 标记，@ 是当前消息的一部分，不要忽略。",
	})
	promptNoteAtSelfSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.at_self",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · @ 了机器人",
		Usage:   "当前消息里的 @ 只指向机器人自己时，补在正文后面。",
		Default: "正文里那个 @ 指的就是你，等于有人直接叫了你一声。",
	})
	// promptNoteGroupBrevitySpec 钉在群聊当前消息的最后。篇幅和语气的要求在人设、
	// 聊天节奏、闲聊意图和尾部「群聊里尽量简短」里都写过，gemini 照样一回近两百字、
	// 分四条，或者对群友的大话讲道理劝休息；同一句话挪到当前消息末尾，taueval 的
	// persona 用例才明显变短。离生成越近越管用。
	//
	// 正因为离生成最近，它也最能把回复压成附和。原来写的是「闲聊、问你看法时随口一两句，
	// 不讲道理」，看法和闲聊被一起压掉：10-27 群主连着讲 termcp 的架构设想，gpt-6.1-sol
	// 几乎每轮都是把他的话换个说法复述一遍，没有一句自己的判断。看法单独拎出来：有
	// 不同意见、看到没提的风险就直说，带一句理由；不说教只管闲聊。
	//
	// 群友顺口猜一句「X 了？」，模型会当成待核实的说法，用「图里看不出是谁弄的，不能确定是
	// 安检人员砸的」这种辟谣句收尾。10-29 的样本删掉整段系统提示、send 描述、视觉答案里的
	// 推测和历史都还是 5/6 以上带这句，是模型自己的倾向，只有在这里点名才压得住（8/8 → 0/8）。
	// 只管顺口的猜测；正经问「是真的吗」照样先去查，回放里召回传闻 4/4 仍然先搜。
	promptNoteGroupBrevitySpec = registerPrompt(PromptSpec{
		Key:     "reply.note.group_brevity",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 群聊篇幅",
		Usage:   "群聊里每条当前消息都补在最后，紧挨生成：闲聊压篇幅、不说教；讲方案、问看法时说自己的判断，不复述附和；顺口的猜测按常理接，不辟谣；正事照常答全。",
		Default: "群聊接话：先接准对方话里的重点和真实意图——随口抛梗就干脆接梗；问可不可行、来不来得及、求评价或聊具体事时，结合上下文把你的判断、理由或实在建议说透（一两句或拆两三条短消息都自然），别用一句没信息量的抖机灵敷衍，也别拿第一句复述对方刚说的剧情凑工整对仗、别算精确到分钟的监控时间差；不说教，不空劝休息。问技术、要办法时照常答全；单问无上下文的裸缩写或多义词时，简练点出几个主流领域的常见意思再问是哪块。有人讲方案、问看法时直说你的判断和理由；群友顺口猜「X 了？」「是不是 Y」时按常理直接接，别拿「图里看不出」「没有证据说明」这类辟谣句收尾。",
	})
	promptNoteReplySpec = registerPrompt(PromptSpec{
		Key:     "reply.note.reply",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 带引用",
		Usage:   "当前消息引用或回复了某条消息时，补在正文后面。",
		Default: "当前消息包含引用/回复标记，引用关系是当前消息的一部分；如果引用内容能从历史参考中看出，可以结合它回复。",
	})
	promptNoteSourcesTextImagesSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.sources_text_images",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 多条指代来源（文字和图片）",
		Usage:   "指代判断为当前消息找到多条历史来源、其中既有文字又附上了图片时，补在正文后面。",
		Default: "语义指代已定位到 {sources} 条历史来源，其中有 {text_sources} 条文字来源、实际附加 {images} 张可读取图片；必须逐条核对文字并逐张查看图片后综合回答。",
		Vars:    promptNoteSourceVars("sources", "text_sources", "images"),
	})
	promptNoteSourcesImagesSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.sources_images",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 多条指代来源（只有图片）",
		Usage:   "指代判断为当前消息找到多条历史来源、附上了图片但没有文字来源时，补在正文后面。",
		Default: "语义指代已定位到 {sources} 条历史来源，实际附加 {images} 张可读取图片；图片按原消息从旧到新排列，必须逐张查看并综合回答。",
		Vars:    promptNoteSourceVars("sources", "images"),
	})
	promptNoteSourcesTextSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.sources_text",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 多条指代来源（只有文字）",
		Usage:   "指代判断为当前消息找到多条历史来源、只有文字来源没有图片时，补在正文后面。",
		Default: "语义指代已定位到 {sources} 条历史来源，其中 {text_sources} 条包含文字；完整来源已按顺序列出，必须逐条核对并综合回答。",
		Vars:    promptNoteSourceVars("sources", "text_sources"),
	})
	promptNoteSourcesRecordsSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.sources_records",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 多条指代来源（无文字无图）",
		Usage:   "指代判断为当前消息找到多条历史来源、但既没有文字来源也没附上图片时，补在正文后面。",
		Default: "语义指代已定位到 {sources} 条历史来源；必须按已提供的来源记录逐条核对，不要假定存在未附加的图片。",
		Vars:    promptNoteSourceVars("sources"),
	})
	promptNoteSourcesMissingSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.sources_missing",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 指代来源缺失",
		Usage:   "多条指代来源里有的没能从历史记录里找回时，紧接在上一句来源说明后面（不换行）。",
		Default: "其中 {missing} 条来源未能从持久化历史解析，必须明确说明缺失范围，不要编造其内容。",
		Vars:    promptNoteSourceVars("missing"),
	})
	promptNoteVideoReadSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_read",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 视频已读取",
		Usage:   "当前消息或它引用的消息里有视频、并且成功取到了画面时，跟在「【媒体读取事实】」后面。",
		Default: "系统已成功读取并附加当前消息中的视频画面；不得声称媒体为空、未加载、不可见、工具不可用或读取失败。若画面本身难以辨认，只能如实说明无法从已看到的画面确认具体内容。",
	})
	promptNoteVideoForwardSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_forward",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 合并转发里的视频",
		Usage:   "视频来自合并转发时，跟在「【合并转发媒体节点】」和节点清单后面，提醒文字和视频是分开的节点。",
		Default: "转发中的文字和视频是独立节点；除非节点归属明确，不得声称某句文字出现在某个视频里。",
	})
	promptNoteVideoQuotedFramesSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_quoted_frames",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 引用视频的画面",
		Usage:   "视频在被引用的消息里、画面已附上时，跟在「【当前引用视频的关键帧如下】」后面。",
		Default: "请只根据这些关键帧回答当前视频问题；不要把历史消息里的其他视频、链接标题或解析结果当成当前视频。" + videoFrameNarrationRule,
	})
	promptNoteVideoFramesSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_frames",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 视频画面",
		Usage:   "视频就在当前消息里、画面已附上时，跟在「【当前视频的关键帧如下】」后面。",
		Default: "请根据这些关键帧回答当前问题。" + videoFrameNarrationRule,
	})
	promptNoteVideoFailedSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_failed",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 视频读取失败",
		Usage:   "当前消息里有视频但没取到画面时，跟在「【系统提示】」后面，让模型把具体原因转告用户。",
		Default: "当前视频没能读出画面，原因：{reason}把这个原因用自己的话告诉用户，别只说一句读不了。不得使用历史消息里的其他视频、链接标题或解析结果猜测当前视频。" + videoFrameNarrationRule,
		Vars:    []PromptVar{{Name: "reason", Description: "读不出画面的原因，如没装 ffmpeg、视频超过大小上限，末尾带一个空格"}},
	})
	promptNoteImageOnlySingleSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.image_only_single",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 只发一张图",
		Usage:   "附图的消息没有文字时，用这句代替正文。和「只发图片时的正文」不同，这句用在已经把图片取好、准备连图一起发给模型的那一步。",
		Default: "对方只发了这一张图，没配文字。",
	})
	promptNoteImageOnlyMultiSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.image_only_multi",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 只发多张图",
		Usage:   "附了多张图、没有文字的消息，用这句代替正文。",
		Default: "用户发送了 {images} 张图片，请逐张查看并综合回答。",
		Vars:    promptNoteSourceVars("images"),
	})
	promptNoteLongImageSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.long_image",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 长图切片",
		Usage:   "附带的图片里有超长图、被切成多段发送时，跟在「【长图处理】」后面，说明切片顺序和重叠。",
		Default: "部分超长图片已按“完整总览 → 沿长边顺序切片”展开；相邻切片有重叠，请按收到顺序阅读并合并重复内容。",
	})
)

// promptNoteSourceVars 按名字挑出来源注解用到的占位符说明。
func promptNoteSourceVars(names ...string) []PromptVar {
	descriptions := map[string]string{
		"sources":      "指代判断选中的历史来源条数",
		"text_sources": "其中带文字的来源条数",
		"images":       "实际附上、模型能看到的图片张数",
		"missing":      "没能从历史记录里找回的来源条数",
	}
	vars := make([]PromptVar, 0, len(names))
	for _, name := range names {
		vars = append(vars, PromptVar{Name: name, Description: descriptions[name]})
	}
	return vars
}

func proactiveTurnPromptTextAt(event MessageEvent, fallbackText string, currentTime int64, overrides PromptOverrides) string {
	text := strings.TrimSpace(PlainText(event.Segments))
	if text == "" && !hasImageSegment(event.Segments) {
		text = strings.TrimSpace(firstNonEmpty(fallbackText, event.RawMessage))
	}
	if text == "" {
		return ""
	}
	if quoted := quotedPromptText(event.Quoted); quoted != "" {
		text += "\n" + quoted
	}
	return "【当前同轮补充消息，" + overrides.text(promptNoteSupplementSpec) + "】" + contextMessageTiming(event.Time, profileLocation(event.ProfileID)) + promptSenderIdentity(event) + ": " + text
}

func currentPromptText(event MessageEvent, text string) string {
	return currentPromptTextWithSemanticContext(event, text, semanticReferenceContext{
		RequestedSourceCount: len(eventSemanticSourceMessageIDs(event)),
	}, promptAnnotation{})
}

// currentPromptTextWithSemanticContext 组装交给模型的当前消息。
//
// annotation.WakeGuidance 是配置里的「只被唤醒」提示词。它是注解，不是正文替身：
// 正文永远是用户的原话，这句只在「这条消息除了叫一声什么都没有」时附在后面，
// 告诉模型该怎么接。
func currentPromptTextWithSemanticContext(event MessageEvent, text string, sourceContext semanticReferenceContext, annotation promptAnnotation) string {
	text = strings.TrimSpace(text)
	botID := annotation.botID(event)
	wakeGuidanceAttached := false
	mentionsSelf := mentionsBotSelfFor(event, botID)
	mentionsOther := mentionsSomeoneElseFor(event, botID)
	hasReplySegment := eventHasSegmentType(event, "reply")
	if text == "" {
		// 这里曾经又抄了一遍那句「用户只唤醒了你」的字面量，和 cleanInput 用的
		// 配置项各写各的：改了配置这条路径上不生效，改了默认值这里也不跟着变。
		// cleanInput 正常情况下已经把空文本换成了配置值，走到这儿说明是别的
		// 调用路径，至少要和内置默认值保持同一份。
		text = annotation.wakeGuidance()
		wakeGuidanceAttached = true
	} else if bareWakeMention(event, text, botID, annotation.TriggerWords) {
		// 只是叫了一声：原话照留，接话方式放在 <system-reminder> 注解里，避免和用户原话混在一起。
		text += "\n\n<system-reminder>\n" + annotation.wakeGuidance() + "\n</system-reminder>"
		wakeGuidanceAttached = true
	}
	if currentMessageOnlyMentionsOrReplies(event, text) && !wakeGuidanceAttached {
		// 唤醒指引已经把「这是一次有效唤醒、该怎么接」说全了，不再补这句泛泛的。
		text += "\n\n" + annotation.Overrides.text(promptNoteMentionOnlySpec)
	}
	// 同时 @ 自己和别人时两条注解都要附：以前互斥导致 @自己 的那句被吞掉，模型误判成只叫了别人。
	if mentionsSelf {
		text += "\n\n" + annotation.Overrides.text(promptNoteAtSelfSpec)
	}
	if mentionsOther {
		text += "\n\n" + annotation.Overrides.text(promptNoteAtOtherSpec)
	}
	if hasReplySegment {
		text += "\n\n" + annotation.Overrides.text(promptNoteReplySpec)
	}
	if sourceContext.RequestedSourceCount > 1 {
		overrides := annotation.Overrides
		counts := map[string]string{
			"sources":      itoa(sourceContext.RequestedSourceCount),
			"text_sources": itoa(sourceContext.TextSourceCount),
			"images":       itoa(sourceContext.AttachedImageCount),
			"missing":      itoa(sourceContext.MissingSourceCount),
		}
		switch {
		case sourceContext.TextSourceCount > 0 && sourceContext.AttachedImageCount > 0:
			text += "\n\n" + overrides.render(promptNoteSourcesTextImagesSpec, counts)
		case sourceContext.AttachedImageCount > 0:
			text += "\n\n" + overrides.render(promptNoteSourcesImagesSpec, counts)
		case sourceContext.TextSourceCount > 0:
			text += "\n\n" + overrides.render(promptNoteSourcesTextSpec, counts)
		default:
			text += "\n\n" + overrides.render(promptNoteSourcesRecordsSpec, counts)
		}
		if sourceContext.MissingSourceCount > 0 {
			text += overrides.render(promptNoteSourcesMissingSpec, counts)
		}
	}
	if notice := strings.TrimSpace(event.imageContextNotice); notice != "" {
		text += "\n\n【媒体状态】" + notice
	}
	quotedCoveredBySemanticBlock := event.Quoted != nil && event.Quoted.Semantic && len(eventSemanticSourceMessageIDs(event)) > 0
	if quoted := quotedPromptText(event.Quoted); quoted != "" && !quotedCoveredBySemanticBlock {
		text += "\n\n" + quoted
	}
	if reference := recentTextReferencePrompt(event.recentTextReference); reference != "" {
		text += "\n\n" + reference
	}
	if event.Kind == EventKindGroup {
		if note := annotation.Overrides.text(promptNoteGroupBrevitySpec); note != "" {
			text += "\n\n" + note
		}
	}
	return "【当前需要回复的消息】" + currentMessageChatScopeTag(event) + contextMessageTiming(event.Time, profileLocation(event.ProfileID)) + "【当前发言者】" + promptSenderIdentity(event) + "\n" + text
}

func currentMessageChatScopeTag(event MessageEvent) string {
	switch event.Kind {
	case EventKindPrivate:
		return "【私聊】"
	case EventKindGroup:
		return "【群聊】"
	default:
		return ""
	}
}

func quotedPromptText(quoted *QuotedMessage) string {
	if quoted == nil {
		return ""
	}
	text := PlainText(quoted.Segments)
	if hasImageSegment(quoted.Segments) {
		text = rawMessageWithoutImagePlaceholders(text)
	}
	if strings.TrimSpace(text) == "" && !hasImageSegment(quoted.Segments) {
		text = strings.TrimSpace(quoted.RawMessage)
	}
	if strings.TrimSpace(text) == "" {
		return ""
	}
	sender := formatPromptIdentity(quoted.SenderName, quoted.UserID)
	label := "被引用的消息"
	if quoted.Semantic {
		label = "指代判断选中的历史消息"
	}
	// 引用发言者的别名已经在上面的 sender 里（formatPromptIdentity 渲染成
	// 「昵称（别名）」），以前还会再跟一行
	// 【引用发言者身份】{"quoted_sender_user_id":"…"}。线上抽样的 30 条引用里，
	// 这一行的 role 全是空的，剩下的就只有那个重复的别名——整段是纯冗余。
	return fmt.Sprintf("【%s】%s: %s", label, sender, strings.TrimSpace(text))
}

func llmMessageFromEventWithVideoFrames(ctx context.Context, event MessageEvent, text string, extraImageURLs []string) llm.Message {
	message, _ := llmMessageFromEventWithVideoFramesDetailed(ctx, event, text, extraImageURLs)
	return message
}

func llmMessageFromEventWithVideoFramesDetailed(ctx context.Context, event MessageEvent, text string, extraImageURLs []string) (llm.Message, bool) {
	message, failures := llmMessageFromEventWithVideoFramesDiagnostics(ctx, event, text, extraImageURLs)
	return message, len(failures) == 0
}

func llmMessageFromEventWithVideoFramesDiagnostics(ctx context.Context, event MessageEvent, text string, extraImageURLs []string) (llm.Message, []error) {
	groups := [][]MessageSegment{event.Segments}
	if event.Quoted != nil {
		groups = append(groups, event.Quoted.Segments)
	}
	ctx = withVideoMediaIdentities(ctx, event.Platform, groups...)
	videoURLs := videoSourceCandidates(event.Segments)
	cachedFrames := cachedVideoFrameURLs(event.Segments)
	quotedVideo := false
	if event.Quoted != nil {
		quotedURLs := videoSourceCandidates(event.Quoted.Segments)
		quotedVideo = hasVideoSegment(event.Quoted.Segments)
		videoURLs = append(videoURLs, quotedURLs...)
		cachedFrames = append(cachedFrames, cachedVideoFrameURLs(event.Quoted.Segments)...)
	}
	frames := cachedFrames
	cleanupFrames := false
	videoFailure := ""
	if len(frames) == 0 {
		frames, videoFailure = extractVideoContextFramesDetailed(ctx, videoURLs, 0)
		cleanupFrames = true
	}
	if cleanupFrames {
		defer cleanupVideoContextFrames(frames)
	}
	if len(videoURLs) > 0 || len(cachedFrames) > 0 {
		overrides := promptOverridesFromContext(ctx)
		if len(frames) > 0 {
			text += "\n\n【媒体读取事实】" + overrides.text(promptNoteVideoReadSpec)
			if manifest := forwardVideoFrameManifest(event); manifest != "" {
				text += "\n【合并转发媒体节点】" + manifest + overrides.text(promptNoteVideoForwardSpec)
			}
			if quotedVideo {
				text += "\n\n【当前引用视频的关键帧如下】" + overrides.text(promptNoteVideoQuotedFramesSpec)
			} else {
				text += "\n\n【当前视频的关键帧如下】" + overrides.text(promptNoteVideoFramesSpec)
			}
			if transcript := videoAudioTranscripts(event); transcript != "" {
				text += "\n\n【当前视频音轨转写】\n" + transcript + "\n（以上是视频音轨的语音转写，可结合画面自然回应；纯音乐或未转出的部分不要臆测。）"
			}
		} else {
			// 原因照实说出来。以前这里只写「读取或抽帧失败」，模型只能照着复述，
			// 用户得到一句「我暂时读不了这个视频」——既不知道是这台机器没装
			// ffmpeg、还是视频超了大小上限，也就不知道该找谁修。
			text += "\n\n【系统提示】" + overrides.render(promptNoteVideoFailedSpec, map[string]string{"reason": videoFailureReason(videoFailure)})
		}
	}
	// 只给描述时关键帧合成一次看：逐帧各识一次，16 帧要排好几批，还看不出先后动作。
	// 描述拿不到时原帧直接附给对话模型，不再退回逐帧识图。
	var rawFrames []string
	if mode := imageTextModeFromContext(ctx); mode != nil && len(frames) > 0 {
		if description := mode.framesDescription(ctx, frames); description != "" {
			text += "\n" + description
		} else {
			rawFrames = frames
		}
		frames = nil
	}
	extraImageURLs = append(extraImageURLs, frames...)
	message, failures := llmMessageFromEventWithImagesForContextDiagnostics(ctx, event, text, extraImageURLs)
	if len(rawFrames) > 0 {
		var frameFailures []error
		message, frameFailures = appendLLMImageURLs(ctx, message, rawFrames)
		failures = append(failures, frameFailures...)
	}
	return message, failures
}

// appendLLMImageURLs 把一组图按原样加进消息末尾。消息原来只有 Content 时先补成
// 文本段，否则适配器只发段会丢正文。
func appendLLMImageURLs(ctx context.Context, message llm.Message, imageURLs []string) (llm.Message, []error) {
	groups, failures := loadLLMImageURLGroupsDetailed(ctx, imageURLs)
	ready := flattenLLMImageGroups(dedupeLLMImageGroups(groups))
	if len(ready) == 0 {
		return message, failures
	}
	if len(message.Parts) == 0 && strings.TrimSpace(message.Content) != "" {
		message.Parts = []llm.ContentPart{{Type: llm.ContentPartText, Text: message.Content}}
	}
	for _, imageURL := range ready {
		message.Parts = append(message.Parts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: imageURL, Detail: "high"})
	}
	return message, failures
}

func llmMessageFromEventWithImages(event MessageEvent, text string, extraImageURLs []string) llm.Message {
	return llmMessageFromEventWithImagesForContext(context.Background(), event, text, extraImageURLs)
}

func llmMessageFromEventWithImagesForContext(ctx context.Context, event MessageEvent, text string, extraImageURLs []string) llm.Message {
	message, _ := llmMessageFromEventWithImagesForContextDetailed(ctx, event, text, extraImageURLs)
	return message
}

func llmMessageFromEventWithImagesForContextDetailed(ctx context.Context, event MessageEvent, text string, extraImageURLs []string) (llm.Message, bool) {
	message, failures := llmMessageFromEventWithImagesForContextDiagnostics(ctx, event, text, extraImageURLs)
	return message, len(failures) == 0
}

func llmMessageFromEventWithImagesForContextDiagnostics(ctx context.Context, event MessageEvent, text string, extraImageURLs []string) (llm.Message, []error) {
	return llmMessageFromEventWithImageDetail(ctx, event, text, extraImageURLs, "high")
}

// llmMessageFromEventWithImageDetail 和上面一样拼图文消息，只是图片清晰度由调用方定。
// 正式回复要看清图里的字和细节，一直用 high；只做是非判断的路由用 low 就够——
// 它要知道「这是张什么图」，不用逐字读，high 档一张图的 token 往往比整段上下文还多。
func llmMessageFromEventWithImageDetail(ctx context.Context, event MessageEvent, text string, extraImageURLs []string, detail string) (llm.Message, []error) {
	if mode := imageTextModeFromContext(ctx); mode != nil {
		return mode.message(ctx, event, text, extraImageURLs, detail)
	}
	text = strings.TrimSpace(text)
	imageURLs := availableImageURLs(event.Segments)
	if event.Quoted != nil {
		imageURLs = append(imageURLs, availableImageURLs(event.Quoted.Segments)...)
	}
	imageURLs = append(imageURLs, extraImageURLs...)
	imageGroups, failures := loadLLMImageURLGroupsDetailed(ctx, imageURLs)
	imageGroups = dedupeLLMImageGroups(imageGroups)
	sourceImageCount := len(imageGroups)
	imageURLs = flattenLLMImageGroups(imageGroups)
	expandedLongImages := len(imageURLs) > sourceImageCount
	if len(imageURLs) == 0 {
		return llm.Message{Role: llm.RoleUser, Content: text}, failures
	}
	// 覆盖从 ctx 上取：这条函数的调用方很多，只有正式回复那一路挂了机器人的覆盖，
	// 其余路径（路由、审核）拿到 nil，照旧用内置默认值。
	overrides := promptOverridesFromContext(ctx)
	if imageOnlyPrompt(text, event) {
		if sourceImageCount == 1 {
			text = overrides.text(promptNoteImageOnlySingleSpec)
		} else {
			text = overrides.render(promptNoteImageOnlyMultiSpec, map[string]string{"images": itoa(sourceImageCount)})
		}
	}
	if expandedLongImages {
		text += "\n\n【长图处理】" + overrides.text(promptNoteLongImageSpec)
	}
	parts := make([]llm.ContentPart, 0, len(imageURLs)+1)
	if text != "" {
		parts = append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: text})
	}
	for _, imageURL := range imageURLs {
		parts = append(parts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: imageURL, Detail: detail})
	}
	return llm.Message{Role: llm.RoleUser, Content: text, Parts: parts}, failures
}

func imageOnlyPrompt(text string, event MessageEvent) bool {
	if !hasImageSegment(event.Segments) {
		return false
	}
	text = strings.TrimSpace(text)
	return text == "" || text == "[图片]"
}

func runtimeLLMMessageEmpty(msg llm.Message) bool {
	if strings.TrimSpace(msg.Content) != "" {
		return false
	}
	return len(msg.Parts) == 0
}

// contextHistory 返回当前会话历史副本。
func (r *Runtime) contextHistory(event MessageEvent) []MessageEvent {
	current, _ := r.sessionContextHistory(event)
	return current
}

// sessionHistory 返回当前会话历史副本。
func (r *Runtime) sessionHistory(event MessageEvent) []MessageEvent {
	current, _ := r.sessionContextHistory(event)
	return current
}

// sessionContextHistory returns only the current conversation.
func (r *Runtime) sessionContextHistory(event MessageEvent) ([]MessageEvent, MessageHistoryStore) {
	if event.replyHistoryLoaded {
		return append([]MessageEvent(nil), event.replyHistory...), nil
	}
	session := sessionKey(event)
	r.mu.RLock()
	// 返回副本，生成回复时遍历历史不会和新消息写入互相影响。
	history := r.history[session]
	limit := sideHistoryLookback
	if len(history) > limit {
		history = history[len(history)-limit:]
	}
	memory := append([]MessageEvent(nil), history...)
	store := r.messageStore
	r.mu.RUnlock()
	if store == nil {
		return memory, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stored, err := listContextMessageEvents(ctx, store, session, limit)
	if err != nil {
		log.Printf("diana message history load failed: %v", err)
		return memory, store
	}
	return mergeMessageHistory(memory, stored, limit), store
}

func mergeMessageHistory(memory []MessageEvent, stored []MessageEvent, limit int) []MessageEvent {
	if limit <= 0 {
		limit = 20
	}
	merged := make([]MessageEvent, 0, len(stored)+len(memory))
	seen := map[string]bool{}
	appendOne := func(event MessageEvent) {
		key := messageHistoryDedupeKey(event)
		if key != "" && seen[key] {
			return
		}
		if key != "" {
			seen[key] = true
		}
		merged = append(merged, event)
	}
	for _, event := range stored {
		appendOne(event)
	}
	for _, event := range memory {
		appendOne(event)
	}
	// Persisted recent history and the in-memory window can overlap in different
	// positions. Sort the deduplicated union before trimming so old memory-only
	// entries cannot displace newer persisted events at the tail of the slice.
	sort.SliceStable(merged, func(left, right int) bool {
		return merged[left].Time < merged[right].Time
	})
	if len(merged) > limit {
		merged = merged[len(merged)-limit:]
	}
	return merged
}

func messageHistoryDedupeKey(event MessageEvent) string {
	if event.MessageID != "" {
		return string(event.Kind) + "|" + event.GroupID + "|" + event.UserID + "|" + event.MessageID
	}
	text := firstNonEmpty(strings.TrimSpace(PlainText(event.Segments)), strings.TrimSpace(event.RawMessage))
	if text == "" {
		return ""
	}
	return string(event.Kind) + "|" + event.GroupID + "|" + event.UserID + "|" + strconv.FormatInt(event.Time, 10) + "|" + text
}

// renderLLMProfiles 渲染提供商配置档列表。
func (r *Runtime) renderLLMProfiles() string {
	if r.llmStore == nil {
		return "当前未接入提供商配置集。"
	}
	set := r.llmStore.Profiles()
	if len(set.Profiles) == 0 {
		return "当前没有可用的提供商配置。"
	}
	// 按列表原顺序输出，不再按名字排序：组内顺序就是降级顺序，排过序的列表会把
	// 这个含义抹掉。以前用 * 标出激活项，那个概念已经没有了。
	lines := []string{"提供商配置列表（组内自上而下即降级顺序）："}
	for _, profile := range set.Profiles {
		lines = append(lines, fmt.Sprintf("- %s [%s] (%s / %s)", profile.Name, llm.NormalizeProfileGroup(profile.Group), profile.Config.Provider, profile.Config.Model))
	}
	return strings.Join(lines, "\n")
}

// turnStatusBlock 生成贴近当前消息的极短即时状态块，从既有历史时间戳与触发方式
// 直接派生（不改 system 前缀，不额外调用模型）。
func (r *Runtime) turnStatusBlock(event MessageEvent, cfg BotConfig, history []MessageEvent, proactive bool) string {
	now := event.Time
	if now <= 0 {
		now = r.clock().Unix()
	}
	atmosphere := "刚安静了一阵"
	if event.Kind == EventKindPrivate {
		atmosphere = "私聊说话"
	} else {
		recent2m := 0
		recent10m := 0
		for _, item := range history {
			if item.Time <= 0 || item.Time > now {
				continue
			}
			age := now - item.Time
			if age <= 120 {
				recent2m++
			}
			if age <= 600 {
				recent10m++
			}
		}
		switch {
		case recent2m >= 5 || recent10m >= 12:
			atmosphere = "群里正刷得热闹"
		case recent10m >= 2:
			atmosphere = "刚有人在聊"
		}
	}
	action := "顺手看了一眼消息"
	switch {
	case event.Kind == EventKindNotice && event.SubType == "poke":
		action = "被人戳了一下"
	case event.Kind == EventKindNotice && event.SubType == "welcome":
		action = "看到有新人进群"
	case event.SubType == "proactive_initiative":
		action = "群里安静了一阵，考虑要不要冒个泡"
	case event.chatInReply || proactive:
		action = "路过顺口插一嘴"
	case strings.Contains(event.RawMessage, "<diana-quote") || event.Quoted != nil:
		action = "顺着引用看上一句"
	case bareWakeMention(event, readableEventText(event, event.RawMessage), firstNonEmpty(strings.TrimSpace(event.SelfID), strings.TrimSpace(cfg.BotAccount)), cfg.GroupTriggers):
		if hasRecentSameSenderMessage(history, event.UserID, now, 120) {
			action = "被叫到接着对方刚才的话"
		} else {
			action = "只被叫了一声，对方还没说啥事"
		}
	case event.Kind == EventKindGroup:
		action = "被叫到凑过来看消息"
	}
	lines := []string{"<status>"}
	if boolValue(cfg.MoodEnabled, false) {
		if r.moodScore(event.ProfileID, r.clock()) >= moodHappyThreshold {
			lines = append(lines, "心情：不错")
		} else {
			lines = append(lines, "心情：平稳")
		}
	}
	lines = append(lines, "气氛："+atmosphere, "动作："+action, "</status>")
	return strings.Join(lines, "\n")
}

func hasRecentSameSenderMessage(history []MessageEvent, userID string, now, windowSec int64) bool {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return false
	}
	for i := len(history) - 1; i >= 0; i-- {
		item := history[i]
		if item.Outbound || strings.TrimSpace(item.UserID) != userID {
			continue
		}
		if item.Time > 0 && now > 0 && now-item.Time <= windowSec && now-item.Time >= 0 {
			return true
		}
	}
	return false
}
