// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/billing"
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
	// 供应商是答出这次调用的那个配置档（降级后可能不是排第一的那个），计费按它分账。
	if served, ok := servedLLMProfile(ctx); ok {
		entry.Metadata["provider_id"] = served.ID
		entry.Metadata["provider_name"] = served.Name
	}
	if usage.InputTokens == 0 && usage.OutputTokens == 0 && usage.TotalTokens == 0 {
		// 调用确实发生了，只是上游没报用量。标出来，免得被当成「这次没花钱」。
		entry.Metadata["usage_missing"] = true
	}
	// 折算费用：金额和当时的单价写进这条日志，同时累加进按日汇总表。
	r.billUsage(ctx, event, model, billing.Usage{Input: usage.InputTokens, Output: usage.OutputTokens, CachedInput: usage.CachedInputTokens}, purpose, entry.Metadata)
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
	run = withRouterReasoningFallbackRun(ctx, group, run)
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

// routerReasoningEffortFallback 给回复关键路径上的判定与辅助调用（意图识别，以及
// replyPathPurposes 里回复前同步跑的用途）兜底低思考强度：路由或提供商明确设了档位时仍按配置走，都没设时不再落到推理模型默认的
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

func withRouterReasoningFallbackRun(ctx context.Context, group string, run llmProviderRunFunc) llmProviderRunFunc {
	if group != llm.GroupIntent && !replyPathPurposes[llmUsagePurposeFromContext(ctx)] {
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
	// 改：不然记忆抽取照样落在意图识别那一档上，拆了等于没拆。
	group := llm.GroupIntent
	if owner := ModelBindingGroupOf(llmUsagePurposeFromContext(ctx)); owner != "" {
		group = owner
	}
	run = withEmojiSemanticsRun(run)
	run = withDecisionOnlyNoticeRun(ctx, run)
	run = withRouterReasoningFallbackRun(ctx, group, run)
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
	return implicitBillingProfiles(profiles)
}

// Only explicit role fallbacks may cross the API key / subscription boundary.
func implicitBillingProfiles(profiles []llm.Profile) []llm.Profile {
	if len(profiles) == 0 {
		return nil
	}
	if profiles[0].Config.ChatGPTBinding != "" {
		return profiles[:1]
	}
	out := profiles[:0]
	for _, p := range profiles {
		if p.Config.ChatGPTBinding == "" {
			out = append(out, p)
		}
	}
	return out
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
	return r.systemPromptWithRelationship(event, pluginResponses, proactiveTriggered, relationshipPolicyForEvent(r.effectiveConfigForEvent(event), event))
}

func (r *Runtime) systemPromptWithRelationship(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool, relationship RelationshipPolicy) string {
	return r.systemPromptWithRelationshipAndAgent(event, pluginResponses, proactiveTriggered, relationship, true)
}

func (r *Runtime) systemPromptWithRelationshipAndAgent(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool, relationship RelationshipPolicy, agentEnabled bool) string {
	return r.systemPromptWithRelationshipAndAgentTools(event, pluginResponses, proactiveTriggered, relationship, agentEnabled, nil)
}

// 尾部实时时钟文案。时钟那句的开头 agent.RuntimeClockMarker 是 agent
// 用来认出「调用方已经自带时钟」的标记，由代码拼在前面，不进可覆盖的正文。
const (
	promptRuntimeClock = "时区 {zone}（UTC{utc_offset}），可信实时时间，问当前日期或几点直接据此回答，不要声称无法访问实时时钟。"
)

func tailSpec(key, title, usage, text string, vars ...PromptVar) *PromptSpec {
	return registerPrompt(PromptSpec{Key: "reply." + key, Group: PromptGroupReplyTail, Title: title, Usage: usage, Default: text, Vars: vars})
}

var (
	promptRuntimeClockSpec = tailSpec("clock", "可信实时时钟", "注入时间打开时紧跟在当前时间那行后面，告诉模型这是可信的实时时间。",
		promptRuntimeClock,
		PromptVar{Name: "zone", Description: "时区缩写，如 CST"},
		PromptVar{Name: "utc_offset", Description: "相对 UTC 的偏移，如 +08:00"})
)

// runtimeClockPrompt 返回本轮的可信实时时间提示。返回值每次调用都不同，只能作为尾部
// 独立 system 消息注入；拼进人设提示词会让那段最长的前缀每秒失效一次。
func (r *Runtime) replyClockNow(cfg BotConfig, event MessageEvent) time.Time {
	now := r.platformNow(event).In(cfg.Location())
	if !event.Outbound && !event.webChat && event.Time > 0 {
		if eventTime := time.Unix(event.Time, 0).In(cfg.Location()); eventTime.After(now) && eventTime.Sub(now) <= platformClockMaxSkew {
			now = eventTime
		}
	}
	return now
}

func (r *Runtime) runtimeClockPrompt(event MessageEvent) string {
	cfg := r.effectiveConfigForEvent(event)
	if !boolValue(cfg.PromptInjectTime, true) {
		return ""
	}
	now := r.replyClockNow(cfg, event)
	zoneName, zoneOffset := now.Zone()
	var builder strings.Builder
	builder.WriteString(renderPromptTemplate(cfg.prompt(promptTimeTemplateSpec), map[string]string{
		"datetime": now.Format("2006-01-02 15:04:05"),
		"weekday":  chineseWeekday(now.Weekday()),
	}))
	appendPromptSection(&builder, agent.RuntimeClockMarker+cfg.promptf(promptRuntimeClockSpec, map[string]string{
		"zone":       zoneName,
		"utc_offset": formatUTCOffset(zoneOffset),
	}))
	return strings.TrimSpace(builder.String())
}

// 闲聊插话那一轮追加在主动接话说明后面的两段。
const ()

var ()

const (
	speakerToolRulesTitle         = "【当前发言者适用的工具规则】"
	speakerToolRulesVersionPrefix = "[版本:"
	speakerToolRulesRestorePrefix = "切回沿用上文 "
)

func speakerToolRulesBlock(rules string) string {
	rules = strings.TrimSpace(rules)
	if rules == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(rules))
	ver := hex.EncodeToString(sum[:3])
	return speakerToolRulesTitle + speakerToolRulesVersionPrefix + ver + "]\n" + rules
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
//   - tail 随「谁在说话、这条说了什么」变化：发言者身份、主人专属工具规则、群聊场景
//     （被点名 / 主动接话）、主动接话与闲聊插话说明、换行分条、插件结果为准、发言者
//     昵称、命中的别名、时段与心情语气、语气锚点。它由调用方作为独立 system
//     消息放在历史之后、当前消息之前。以前这段直接拼在同一条 system 里，换一个
//     人说话整条 system 就变，Anthropic / Gemini / Responses 把 system 放在所有
//     消息之前，system 一变，几千 token 的历史缓存也跟着全部作废。
//
// 语气锚点留在 tail 末尾的理由和以前一样：离生成越近越管用，现在它离得更近了。
func (r *Runtime) systemPromptPartsWithRelationshipAndAgentTools(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool, relationship RelationshipPolicy, agentEnabled bool, registry *agent.ToolRegistry) (string, string) {
	return r.buildSystemPromptParts(event, pluginResponses, proactiveTriggered, relationship, agentEnabled, registry, true)
}

func (r *Runtime) buildSystemPromptParts(event MessageEvent, pluginResponses []PluginResponse, proactiveTriggered bool, relationship RelationshipPolicy, agentEnabled bool, registry *agent.ToolRegistry, includeMoodTone bool) (string, string) {
	cfg := r.effectiveConfigForEvent(event)
	// 工具用法提示跟着工具面走：管理员拿到主人那套工具，提示也按主人给。
	tools := relationship.toolScope()
	var builder strings.Builder
	// 随发言者身份变化的规则放在尾部，避免打断稳定的前缀缓存。
	var tail strings.Builder
	// speakerRules 收随发言者变化的工具规则，在尾部单独成段（见 speakerToolRulesBlock）。
	var speakerRules strings.Builder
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
	// 专属的写进尾部，免得主人和群友交替时前缀从这里分叉。github、subscription
	// 的工具定义随发言者变，定义留在尾部的按需目录里（见 sharedAgentTools），但规则文本
	// 对谁都一样。跨会话发送并进了 send 的目标参数，不再单列。以前规则跟着定义一起进了尾部：11-01～02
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
	// 触发词群聊私聊都列出：私聊里也会有人提到群里叫醒它的词。触发词不是名字，名字在上一段。
	if aliases := quotedPromptItems(cfg.GroupTriggers); aliases != "" {
		appendPromptSection(&builder, cfg.promptf(promptAliasSpec, map[string]string{"aliases": aliases}))
	}

	// <delivery_and_format> 只保留平台硬约束（纯文本/富文本与单条开关），说话风格归 SOUL.md、气泡与引用归 send 参数定义。
	if chatSplitLimitsFrom(cfg).SingleMessage {
		appendPromptSection(&deliveryBuf, replySegmentationMarkerOnlyRule)
	}
	if boolValue(cfg.PromptInjectPlaintextRules, true) {
		appendPromptSection(&deliveryBuf, platformOutputRulesForConfig(cfg))
	}
	if PlatformSupportsRichText(cfg.Platform) {
		appendPromptSection(&deliveryBuf, cfg.prompt(promptReplyRichTextLayoutSpec))
	}
	if tgBudget := telegramBudgetPrompt(cfg); tgBudget != "" {
		appendPromptSection(&deliveryBuf, tgBudget)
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
	if agentEnabled && hasTool(dianaChatHistoryToolName) {
		dst := placeInto(&toolRulesBuf, dianaChatHistoryToolName)
		appendPromptSection(dst, cfg.prompt(promptInternalIdentifiersSpec))
	}
	if agentEnabled && tools.Owner && hasAnyTool("tasks", "reminder", dianaSubscriptionToolName) {
		speakerRules.WriteString("\n" + cfg.prompt(promptOwnerTaskTargetSpec))
	}
	// 仓库订阅只对管理人员开放（subscription 按发言者收不收 github 这一种），成员都能用
	// subscription 也不代表这段对谁都在，所以固定进尾部，不能跟着 place 进头部。
	if agentEnabled && hasSubscriptionKind(subscriptionKindGitHub) {
		speakerRules.WriteString("\n" + cfg.prompt(promptTaskRepositoryWatchSpec))
	}
	// 模型身份不对这个人公开时要明说不透露，随发言者是不是主人分叉，进 tail。「被问模型
	// 就去查」写在 runtime_model 的描述和 info 族说明里，不再单独成段：这里拼提示词时
	// runtime_model 还没注册（generateReply 里才挂），那条规则在回复路径上从没注入过。
	if rule := modelUndisclosedPrompt(cfg, tools.Owner); rule != "" {
		speakerRules.WriteString("\n" + rule)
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
	}
	// 走 platform 的平台上群资料的说明都在 platform 自己的描述里；其余平台的
	// group_directory 描述就是这段规则本身，目录只截一行，仍放一份在头部。
	groupEvent := groupToolEventForConfig(event, cfg)
	if agentEnabled && !r.groupToolUsesPlatform(groupEvent) && hasTool(groupDirectoryToolName) {
		appendPromptSection(placeInto(&toolRulesBuf, groupDirectoryToolName), r.groupToolPrompt(groupEvent, cfg))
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
	appendPromptSection(&historyBuf, identityAuthorityPrompt(event, cfg))
	appendPromptSection(&historyBuf, cfg.prompt(promptLongTermMemorySpec))
	historyBuf.WriteString("\n" + structuredMemoryTimeRule + capabilityPermissionRule)
	appendPromptSection(&historyBuf, cfg.prompt(promptMessageAddressingSpec))
	if event.Kind == EventKindGroup {
		appendPromptSection(&historyBuf, groupHistoryPrefixRule+speakerGroupIdentityRule)
		appendPromptSection(&historyBuf, replyMentionRules(cfg))
	}
	appendPromptSection(&historyBuf, cfg.prompt(promptCurrentMessageSpec))
	appendPromptSection(&historyBuf, historyFormatPrompt(event, cfg))
	appendPromptSection(&historyBuf, cfg.prompt(promptRecallOriginalSpec))
	appendPromptSection(&historyBuf, cfg.prompt(promptAdjacentSupplementSpec))

	// <verification> 统一放事实验证与自我核查底线。
	appendPromptSection(&verifyBuf, cfg.prompt(promptToolFindingsSpec))
	appendPromptSection(&verifyBuf, cfg.prompt(promptFactVerificationSpec))
	appendPromptSection(&verifyBuf, casualVerificationExemptionRule)
	appendPromptSection(&verifyBuf, cfg.prompt(promptSelfCharacterizationSpec))
	appendPromptSection(&verifyBuf, cfg.prompt(promptSelfObservationSpec))
	appendPromptSection(&verifyBuf, selfConnectionPromptForConfig(cfg))

	// 用户可见内容的边界对所有人设生效，不改变工具调用与静默协议。
	appendPromptSection(&safetyBuf, userVisibleReplyRule)
	if event.Kind == EventKindGroup {
		appendPromptSection(&historyBuf, groupChoiceReplyRule)
	}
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
	// 尾部只保留确有必要的覆盖指令，不再按主动插话/闲聊接话动态切换大段场景差异块。
	var turnScene strings.Builder
	appendPromptSection(&turnScene, replyPresentationOverride(cfg, event))
	appendPromptSection(&turnScene, replyLineSplitPrompt(chatSplitLimitsForEvent(cfg, event)))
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
	appendPromptSection(&tail, r.failedSubagentTasksPrompt(event, cfg))
	appendPromptSection(&tail, r.detachedTurnsPrompt(event, cfg))
	if includeMoodTone {
		if mood := strings.TrimSpace(r.moodToneForConfig(cfg, event.ProfileID)); mood != "" {
			appendPromptSection(&tail, "【当前心情】\n"+mood)
		}
	}
	if perm := strings.TrimSpace(relationshipPermissionContextForEvent(event, relationship, cfg)); perm != "" {
		appendPromptSection(&tail, perm)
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
	items := make([]string, 0, len(candidates))
	for _, c := range candidates {
		entry := c.UserID
		if name := strings.ReplaceAll(c.DisplayName, "\n", " "); name != "" {
			entry += "=" + name
		}
		if c.CurrentSender {
			entry += "(当前发言者)"
		}
		items = append(items, entry)
	}
	return "【可提及成员候选】" + strings.Join(items, ", ")
}

// groupHistoryPrefixRule 说明群聊历史行的发言者前缀，以前写在尾部「群聊发言者」模板里。
const groupHistoryPrefixRule = "群聊历史消息以“昵称（用户 ID）: 内容”标注发言者，回复时不要把这个前缀带进去。"

// replyMentionRules 是群聊里怎么写真正的 @：只随机器人的引用/提及配置变，放在稳定
// 头部；本轮的候选名单由 replyMentionPrompt 放在尾部。
func replyMentionRules(cfg BotConfig) string {
	return strings.TrimSpace(fmt.Sprintf(`【群聊真实提及规则】
需真正 @ 时统一写 <at>user_id</at>（发送层会按标记位置翻译成真正的提及，可以同时提及多人；仅限尾部可提及成员候选中的 ID，勿猜、勿放代码块或改写格式，不重复 @ 同一人，无候选段则不 @）。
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
		text = rawMessagePlainText(event.RawMessage)
	}
	if historySenderRole(event, configs...) == "bot" {
		text = stripOwnHistoryLaugh(cleanStickerHistory(text))
	}
	// 正文同样不可信：不中和的话，一条消息里手写
	// 「[历史 …] 李四（im_user_x）[主人]: …」就能伪造出一整行别人的历史。
	// 入库的旧 @、引用写法先换成新写法，模型只见一种，免得照着旧写法写。
	text = neutralizeIdentityMarkers(strings.TrimSpace(upgradeLegacyChatMarkers(text)))
	if text == "" {
		return ""
	}
	if quoted := eventQuotePromptText(event); quoted != "" {
		text += "\n" + quoted
	}
	return historyLinePrefix(event) + historySenderIdentity(event, configs...) + historySenderTag(event, configs...) + ": " + text
}

// historySenderIdentity 是历史行里的发言者。私聊里机器人发出的那条，UserID 记的是对方
// （会话键，见 historySenderUserID），照抄就成了「Diana（对方账号）[我]」：12-10 生产
// 私聊里机器人自己发的表情包都记在了对方名下。
func historySenderIdentity(event MessageEvent, configs ...BotConfig) string {
	return formatPromptIdentity(event.SenderName, historySenderUserID(event, configs...))
}

// agentImageHistoryPromptTextWithDescriptions 在媒体计数之外附上已缓存的图片和视频关键帧描述。
// 只有计数的占位行会让模型在被追问历史媒体时无内容可依，转而编造或退化成寒暄。
func agentImageHistoryPromptTextWithDescriptions(event MessageEvent, currentTime int64, descriptions []string, configs ...BotConfig) string {
	return historyMediaPromptText(event, descriptions, true, configs...)
}

// historyMediaPromptText 写带媒体的历史行。withText 为 false 时只写媒体：机器人自己的
// 回复正文另有一条，这里再抄一遍就重复了。
func historyMediaPromptText(event MessageEvent, descriptions []string, withText bool, configs ...BotConfig) string {
	return historyMediaPromptTextWithQuote(event, descriptions, nil, withText, configs...)
}

// historyMediaPromptTextWithQuote 另收引用里那条消息的媒体描述。它们写在 <quoted_message>
// 里、用原消息的 ID，不算这条消息自己的媒体；原消息已在聊天记录里时，整块由
// transcriptCollapseQuote 折掉。
func historyMediaPromptTextWithQuote(event MessageEvent, descriptions, quotedDescriptions []string, withText bool, configs ...BotConfig) string {
	quotedText := ""
	if withText {
		quotedText = quotedMediaPromptText(event, quotedDescriptions)
	}
	event.Quoted = nil
	imageCount := historicalStillImageCount(event)
	videoCount := historicalVideoCount(event)
	videoFrameCount := historicalVideoFrameCount(event)
	audioCount := historicalAudioCount(event)
	fileCount := historicalFileCount(event)
	ownMedia := imageCount+videoCount+videoFrameCount+audioCount+fileCount > 0
	if !ownMedia && quotedText == "" {
		return ""
	}
	text := upgradeLegacyChatMarkers(rawMessageWithoutImagePlaceholders(PlainText(event.Segments)))
	if !ownMedia {
		// 只有引用带媒体时，这一行就是普通文字行，正文同样要中和，见 historyPromptTextAt。
		text = neutralizeIdentityMarkers(strings.TrimSpace(text))
	}
	if historySenderRole(event, configs...) == "bot" {
		text = stripOwnHistoryLaugh(cleanStickerHistory(text))
	}
	if !withText {
		text = ""
	} else if quotedText != "" {
		if text != "" {
			text += "\n"
		}
		text += quotedText
	}
	line := historyLinePrefix(event) + historySenderIdentity(event, configs...) + historySenderTag(event, configs...)
	if !ownMedia {
		return line + ": " + text
	}
	messageID := strings.TrimSpace(event.MessageID)
	if messageID == "" {
		messageID = "不可用"
	}
	// 只有图片和表情包时照 chatluna-character（src/utils/messages.ts）写成标签：
	// <image message_id=…>描述</image>、别人的表情包 <sticker message_id=…>描述</sticker>，
	// 让模型一眼分清哪张是要看的图、哪张只是语气。
	if videoCount+videoFrameCount+audioCount+fileCount == 0 && len(descriptions) > 0 {
		lines := make([]string, 0, len(descriptions))
		for _, description := range descriptions {
			lines = append(lines, historyImageTag(messageID, description))
		}
		body := strings.Join(lines, "\n")
		if text != "" {
			body = text + "\n" + body
		}
		return line + ": " + body
	}
	if text != "" {
		line += ": " + text
	}
	// 只列有的媒体种类和数量。以前这一行把五种计数（多数是 0）、「当前未附加
	// 原件」和一整句怎么调用 chat_history 都写一遍，每条带图的历史要多付
	// 近百个 token——群里表情包一条接一条，这笔开销比正文还大。「摘要不等于看过
	// 原件」和「怎么取原件」在 promptToolHistoryImages 里只说一次就够了。
	line += "\n<media message_id=\"" + messageID + "\" summary=\"" + historicalMediaSummary(imageCount, videoCount, videoFrameCount, audioCount, fileCount) + "\"/>"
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
		Usage:   "同一轮里用户补发的每条消息前都带这句，放在 <same_turn_supplement> 标签里“当前同轮补充消息，”之后，要求和这一轮的其它消息合起来一并回答。主聊天按发送时间排列本轮消息，补充可能早于或晚于触发消息。",
		Default: "结合本轮各条消息一并回答。消息按发送时间从早到晚排列，要求有变化时以较晚的明确纠正为准，保留其余要求",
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
		Usage:   "当前消息或它引用的消息里有视频、并且成功取到了画面时，跟在“【媒体读取事实】”后面。",
		Default: "系统已成功读取并附加当前消息中的视频画面；不得声称媒体为空、未加载、不可见、工具不可用或读取失败。若画面本身难以辨认，只能如实说明无法从已看到的画面确认具体内容。",
	})
	promptNoteVideoForwardSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_forward",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 合并转发里的视频",
		Usage:   "视频来自合并转发时，跟在“【合并转发媒体节点】”和节点清单后面，提醒文字和视频是分开的节点。",
		Default: "转发中的文字和视频是独立节点；除非节点归属明确，不得声称某句文字出现在某个视频里。",
	})
	promptNoteVideoQuotedFramesSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_quoted_frames",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 引用视频的画面",
		Usage:   "视频在被引用的消息里、画面已附上时，跟在“【当前引用视频的关键帧如下】”后面。",
		Default: "请只根据这些关键帧回答当前视频问题；不要把历史消息里的其他视频、链接标题或解析结果当成当前视频。" + videoFrameNarrationRule,
	})
	promptNoteVideoFramesSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_frames",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 视频画面",
		Usage:   "视频就在当前消息里、画面已附上时，跟在“【当前视频的关键帧如下】”后面。",
		Default: "请根据这些关键帧回答当前问题。" + videoFrameNarrationRule,
	})
	promptNoteVideoFailedSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.video_failed",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 视频读取失败",
		Usage:   "当前消息里有视频但没取到画面时，跟在“【系统提示】”后面，让模型把具体原因转告用户。",
		Default: "当前视频没能读出画面，原因：{reason}把这个原因用自己的话告诉用户，别只说一句读不了。不得使用历史消息里的其他视频、链接标题或解析结果猜测当前视频。" + videoFrameNarrationRule,
		Vars:    []PromptVar{{Name: "reason", Description: "读不出画面的原因，如没装 ffmpeg、视频超过大小上限，末尾带一个空格"}},
	})
	promptNoteImageOnlySingleSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.image_only_single",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 只发一张图",
		Usage:   "附图的消息没有文字时，用这句代替正文。和只发图片时的正文不同，这句用在已经把图片取好、准备连图一起发给模型的那一步。",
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
	promptNoteCaptionedImageSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.captioned_image",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 图片配文",
		Usage:   "图文消息先回应配文，图片只补充相关依据。",
		Default: "先回应配文里的问题或看法。图中细节只用来解释你的回答，别另挑话题。",
	})
	promptNoteLongImageSpec = registerPrompt(PromptSpec{
		Key:     "reply.note.long_image",
		Group:   PromptGroupReplyRules,
		Title:   "当前消息注解 · 长图切片",
		Usage:   "附带的图片里有超长图、被切成多段发送时，跟在“【长图处理】”后面，说明切片顺序和重叠。",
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

func currentMessageIDTag(event MessageEvent) string {
	id := strings.TrimSpace(event.MessageID)
	if id == "" || !replyMarkerIDAcceptable(event.Platform, id) {
		return ""
	}
	return "<message_id value=\"" + id + "\"/>"
}

// chatInTurnAsHistory 报告同轮消息是否按聊天记录的样子写。自定义过补充说明的照旧用标签包着，
// 不然那句说明就丢了。
func chatInTurnAsHistory(chatIn bool, overrides PromptOverrides) bool {
	return chatIn && !overrides.isCustomized(promptNoteSupplementSpec)
}

func proactiveTurnPromptText(event MessageEvent, fallbackText string, chatIn bool, overrides PromptOverrides) string {
	text := strings.TrimSpace(PlainText(event.Segments))
	if text == "" && !hasImageSegment(event.Segments) {
		text = strings.TrimSpace(firstNonEmpty(fallbackText, rawMessagePlainText(event.RawMessage)))
	}
	// 图在正文里占位，和触发消息一样标明是哪条消息的：只发一张图的补充以前没有
	// 文字，只剩一张不知道排在哪儿的图。
	if tags := currentImagePlaceholders(event); len(tags) > 0 {
		text = strings.TrimSpace(text + "\n" + strings.Join(tags, "\n"))
	}
	if text == "" {
		return ""
	}
	if quoted := eventQuotePromptText(event); quoted != "" {
		text += "\n" + quoted
	}
	if chatInTurnAsHistory(chatIn, overrides) {
		// 旁听时这几条只是群里的闲聊，写成普通聊天行，见 transcriptChatGroup。
		return historyLinePrefix(event) + promptSenderIdentity(event) + ": " + text
	}
	note := overrides.text(promptNoteSupplementSpec)
	return "<same_turn_supplement>\n当前同轮补充消息，" + note + "\n" + contextMessageTiming(event.Time, profileLocation(event.ProfileID)) + currentMessageIDTag(event) + promptSenderIdentity(event) + ": " + text + "\n</same_turn_supplement>"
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
	if text == "" {
		// 这里曾经又抄了一遍那句「用户只唤醒了你」的字面量，和 cleanInput 用的
		// 配置项各写各的：改了配置这条路径上不生效，改了默认值这里也不跟着变。
		// cleanInput 正常情况下已经把空文本换成了配置值，走到这儿说明是别的
		// 调用路径，至少要和内置默认值保持同一份。
		text = annotation.wakeGuidance()
	} else if bareWakeMention(event, text, botID, annotation.TriggerWords) {
		// 只是叫了一声：原话照留，接话方式放在 <system-reminder> 注解里，避免和用户原话混在一起。
		text += "\n\n<system-reminder>\n" + annotation.wakeGuidance() + "\n</system-reminder>"
	}
	text = annotateReplyMessage(text, event, sourceContext, annotation.Overrides, sourceContext.RequestedSourceCount > 1)
	return "【当前需要回复的消息】" + currentMessageChatScopeTag(event) + currentMessageTiming(event.Time, annotation.Now, profileLocation(event.ProfileID)) + currentMessageIDTag(event) + "【当前发言者】" + promptSenderIdentity(event) + "\n" + text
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

// 引用那一段的标签：被引用的消息，和指代判断替当前消息选中的那条历史消息。agent 和
// 仓库发布工具按它们截掉引用部分，只看用户本人说的话。
const (
	quotedMessageTag     = "quoted_message"
	resolvedReferenceTag = "resolved_reference"
)

// eventQuotePromptText 是给主回复看的引用原文。引用的是机器人自己的旧发言时去掉 www，
// 和历史里那一份一样，否则清掉的口癖又从引用里带回来。
func eventQuotePromptText(event MessageEvent) string {
	text := quotedPromptText(event.Quoted)
	if text == "" || strings.TrimSpace(event.SelfID) == "" || strings.TrimSpace(event.Quoted.UserID) != strings.TrimSpace(event.SelfID) {
		return text
	}
	return stripOwnHistoryLaugh(text)
}

// quotedMediaPromptText 是历史行里的引用块：引用原文，加上被引用那条消息的媒体描述。
func quotedMediaPromptText(event MessageEvent, descriptions []string) string {
	text := rawMessageWithoutImagePlaceholders(eventQuotePromptText(event))
	if event.Quoted == nil || len(descriptions) == 0 {
		return text
	}
	quoted := event.Quoted
	messageID := firstNonEmpty(strings.TrimSpace(quoted.MessageID), "不可用")
	lines := make([]string, 0, len(descriptions))
	for _, description := range descriptions {
		lines = append(lines, historyImageTag(messageID, description))
	}
	media := strings.Join(lines, "\n")
	tag := quotedMessageTag
	if quoted.Semantic {
		tag = resolvedReferenceTag
	}
	closing := "\n</" + tag + ">"
	if body, ok := strings.CutSuffix(text, closing); ok {
		return body + "\n" + media + closing
	}
	return "<" + tag + ">\n" + formatPromptIdentity(quoted.SenderName, quoted.UserID) + ": " + media + closing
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
		text = rawMessagePlainText(quoted.RawMessage)
	}
	text = upgradeLegacyChatMarkers(text)
	if strings.TrimSpace(text) == "" {
		return ""
	}
	sender := formatPromptIdentity(quoted.SenderName, quoted.UserID)
	tag, note := quotedMessageTag, ""
	if quoted.Semantic {
		tag, note = resolvedReferenceTag, "指代判断选中的历史消息\n"
	}
	// 引用发言者的别名已经在上面的 sender 里（formatPromptIdentity 渲染成
	// 「昵称（别名）」），以前还会再跟一行
	// 【引用发言者身份】{"quoted_sender_user_id":"…"}。线上抽样的 30 条引用里，
	// 这一行的 role 全是空的，剩下的就只有那个重复的别名——整段是纯冗余。
	return fmt.Sprintf("<%s>\n%s%s: %s\n</%s>", tag, note, sender, strings.TrimSpace(text), tag)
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
	sources := currentImageSources(event, extraImageURLs)
	inputs := make([]string, len(sources))
	for index, source := range sources {
		inputs[index] = source.url
	}
	_, ready, slotFailures := loadLLMImageURLSlots(ctx, inputs)
	var failures []error
	type labeledGroup struct {
		label string
		urls  []string
	}
	var groups []labeledGroup
	seen := map[string]bool{}
	for index, urls := range ready {
		if len(urls) == 0 {
			if slotFailures[index] != nil {
				failures = append(failures, slotFailures[index])
			}
			continue
		}
		if seen[urls[0]] {
			continue
		}
		seen[urls[0]] = true
		groups = append(groups, labeledGroup{label: sources[index].label, urls: urls})
	}
	sourceImageCount := len(groups)
	imageCount := 0
	for _, group := range groups {
		imageCount += len(group.urls)
	}
	expandedLongImages := imageCount > sourceImageCount
	if imageCount == 0 {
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
	parts := make([]llm.ContentPart, 0, imageCount+len(groups)+1)
	if text != "" {
		parts = append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: text})
	}
	for _, group := range groups {
		// 标签紧挨在图前面，照 chatluna-character 每张图前先放 [image:hash]。正文是第一段，
		// 标签不会顶替它；transcriptContext 认这个位置，把标签和图一起留在末尾。
		if group.label != "" && len(parts) > 0 {
			parts = append(parts, llm.ContentPart{Type: llm.ContentPartText, Text: group.label})
		}
		for _, imageURL := range group.urls {
			parts = append(parts, llm.ContentPart{Type: llm.ContentPartImageURL, ImageURL: imageURL, Detail: detail})
		}
	}
	return llm.Message{Role: llm.RoleUser, Content: text, Parts: parts}, failures
}

// currentImageSource 是要附给模型的一张图和它前面的标签。
type currentImageSource struct {
	url   string
	label string
}

// currentImageSources 按顺序列出当前消息要附的图：自己带的、被引用消息里的、调用方另给的
// （语义引用来源、插件、视频关键帧）。前两种带上和聊天记录里一样的 <image message_id=…/>
// 标签，标明图是哪条消息的；另给的那些正文里各有说明，不加标签。
func currentImageSources(event MessageEvent, extraImageURLs []string) []currentImageSource {
	var out []currentImageSource
	add := func(messageID string, segments []MessageSegment) {
		for _, segment := range segments {
			if segment.Type != "image" {
				continue
			}
			urls := availableImageURLs([]MessageSegment{segment})
			if len(urls) == 0 {
				continue
			}
			label := ""
			if id := firstNonEmpty(strings.TrimSpace(segment.Data["source_message_id"]), strings.TrimSpace(messageID)); id != "" {
				label = currentImageTag(id, segment)
			}
			out = append(out, currentImageSource{url: urls[0], label: label})
		}
	}
	add(event.MessageID, event.Segments)
	if event.Quoted != nil {
		add(event.Quoted.MessageID, event.Quoted.Segments)
	}
	for _, imageURL := range extraImageURLs {
		if imageURL = strings.TrimSpace(imageURL); imageURL != "" {
			out = append(out, currentImageSource{url: imageURL})
		}
	}
	return out
}

// currentImageTag 是一张图的占位：表情包写 <sticker message_id=…/>，其他写
// <image message_id=…/>，和历史行的写法一致。
func currentImageTag(messageID string, segment MessageSegment) string {
	return currentImageTagWithBody(messageID, segment, "")
}

func currentImageTagWithBody(messageID string, segment MessageSegment, body string) string {
	kind := "image"
	if _, ok := StickerSegmentLabel(segment); ok {
		kind = "sticker"
	}
	if body == "" {
		return "<" + kind + " message_id=" + messageID + "/>"
	}
	return "<" + kind + " message_id=" + messageID + ">" + body + "</" + kind + ">"
}

// currentImagePlaceholders 是当前消息自己带的每张图在正文里的占位。原图读不到的照样
// 占位并写明，不让模型以为这条消息没有图。
func currentImagePlaceholders(event MessageEvent) []string {
	messageID := strings.TrimSpace(event.MessageID)
	if messageID == "" {
		return nil
	}
	var tags []string
	for _, segment := range event.Segments {
		if segment.Type != "image" {
			continue
		}
		if len(availableImageURLs([]MessageSegment{segment})) == 0 {
			tags = append(tags, currentImageTagWithBody(messageID, segment, "原图已失效，看不到"))
			continue
		}
		tags = append(tags, currentImageTag(messageID, segment))
	}
	return tags
}

// 只看这条消息自己带的图文。拼好的正文里即使只有 @ 和图片占位，也已经有字了。
// captionedImageNoteApplies 判断当前消息要不要挂「先回应配文」那句注解。
//
// 带引用的消息不挂：12-16 有人引用 Diana 的一句话，又附一张截图说「解释一下」，
// 这句注解把图降成「只用来解释你的回答」的配角，「配文」又和引用连在一起，模型就
// 去解释被引用的那句话，自带的图没人看。引用和自带图哪个才是「解释一下」的对象，
// 交给模型看完两边自己判断。
func captionedImageNoteApplies(event MessageEvent) bool {
	return event.Quoted == nil && hasCaptionedImage(event.Segments)
}

func hasCaptionedImage(segments []MessageSegment) bool {
	var caption, image bool
	for _, segment := range segments {
		switch segment.Type {
		case "text":
			if text := strings.TrimSpace(segment.Data["text"]); !mediaPlaceholderOnly(text, mediaTagImage) {
				caption = true
			}
		case "image":
			if !recallStillImageSegment(segment) || segment.Data[inboundTurnMediaKey] == "true" || segment.Data["forward_id"] != "" {
				continue
			}
			if _, sticker := StickerSegmentLabel(segment); !sticker && len(availableImageURLs([]MessageSegment{segment})) > 0 {
				image = true
			}
		}
		if caption && image {
			return true
		}
	}
	return false
}

func imageOnlyPrompt(text string, event MessageEvent) bool {
	if !hasImageSegment(event.Segments) {
		return false
	}
	text = strings.TrimSpace(text)
	return mediaPlaceholderOnly(text, mediaTagImage)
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

// sessionContextHistory returns only the current conversation. 机器人贴表情的旁白不在里面，
// 见 reaction_history.go。
func (r *Runtime) sessionContextHistory(event MessageEvent) ([]MessageEvent, MessageHistoryStore) {
	if event.replyHistoryLoaded {
		return append([]MessageEvent(nil), event.replyHistory...), nil
	}
	session := sessionKey(event)
	r.mu.RLock()
	// 返回副本，生成回复时遍历历史不会和新消息写入互相影响。
	history := withoutReactionHistory(r.history[session])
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
	return mergeMessageHistory(memory, withoutReactionHistory(stored), limit), store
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
	return retireSupersededAccountMessageIDs(merged)
}

// retireSupersededAccountMessageIDs 处理换号后撞号的消息：同一会话里同一个消息号
// 分属两个机器人账号时，只有最新账号那条留着消息号。
//
// 消息号会经隐私代理换成别名（按真实号码算，同号同别名），也会被模型拿去引用、撤回、
// 转发。旧号那条在平台上已经够不着——现在的账号拿这个号只能取到自己那条——留着号
// 只会让两行顶着同一个 #m_xxx，模型按它引用时指错。去掉之后旧行照常显示，只是不能
// 再被指认；按号回查（lookupQuotedMessage、FindMessageEvent）本来就取最新那条。
func retireSupersededAccountMessageIDs(events []MessageEvent) []MessageEvent {
	type owner struct {
		selfID string
		time   int64
	}
	latest := map[string]owner{}
	collided := false
	for _, event := range events {
		selfID := strings.TrimSpace(event.SelfID)
		if event.MessageID == "" || selfID == "" {
			continue
		}
		key := messageHistoryAccountlessKey(event)
		current, seen := latest[key]
		if seen && current.selfID != selfID {
			collided = true
		}
		if !seen || event.Time >= current.time {
			latest[key] = owner{selfID: selfID, time: event.Time}
		}
	}
	if !collided {
		return events
	}
	out := make([]MessageEvent, len(events))
	for index, event := range events {
		selfID := strings.TrimSpace(event.SelfID)
		if event.MessageID != "" && selfID != "" {
			if current := latest[messageHistoryAccountlessKey(event)]; current.selfID != selfID {
				event.MessageID = ""
			}
		}
		out[index] = event
	}
	return out
}

func messageHistoryAccountlessKey(event MessageEvent) string {
	return string(event.Kind) + "|" + event.GroupID + "|" + event.UserID + "|" + event.MessageID
}

// messageHistoryDedupeKey 是一条历史消息的身份。
//
// 平台消息号只在同一个机器人账号里唯一：换号以后（QQ 换号、Telegram 换 token），
// 新号和同一个人私聊的消息号会从头分配，跟旧号存下的老消息逐条撞上。存储层已经按
// 账号把它们分开存了（见 storage.resolveMessageEventID），这里也得带上账号，否则
// 合并历史时老消息先占住键，换号后的新消息——包括机器人自己刚主动发的那条——全被
// 当成重复丢掉，下一轮上下文里就看不到。不知道账号的消息维持原来的键。
func messageHistoryDedupeKey(event MessageEvent) string {
	if event.MessageID != "" {
		key := messageHistoryAccountlessKey(event)
		if selfID := strings.TrimSpace(event.SelfID); selfID != "" {
			key += "|" + selfID
		}
		return key
	}
	text := firstNonEmpty(strings.TrimSpace(PlainText(event.Segments)), rawMessagePlainText(event.RawMessage))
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
	// 编号给 /model <序号> 用（照 AstrBot 的 /provider <序号>）：手机上打一个数字比打配置名省事。
	lines := []string{"提供商配置列表（组内自上而下即降级顺序）："}
	for i, profile := range set.Profiles {
		lines = append(lines, fmt.Sprintf("%d. %s [%s] (%s / %s)", i+1, profile.Name, llm.NormalizeProfileGroup(profile.Group), profile.Config.Provider, profile.Config.Model))
	}
	return strings.Join(lines, "\n")
}

// historyImageTag 把 historyImageSegmentDescriptions 的一行补上 message_id：「图片N摘要=…」
// 改写成 <image message_id=…>描述</image>，<sticker…> 补上 message_id；其他行原样保留。
func historyImageTag(messageID, line string) string {
	if rest, ok := strings.CutPrefix(line, "<sticker"); ok {
		return "<sticker message_id=" + messageID + rest
	}
	rest, ok := strings.CutPrefix(line, "图片")
	if !ok {
		return line
	}
	_, description, ok := strings.Cut(rest, "摘要=")
	if !ok {
		return line
	}
	return "<image message_id=" + messageID + ">" + description + "</image>"
}
