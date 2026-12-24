// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ModelDisclosure 决定谁能问出机器人背后挂的是哪个模型。群里随便一个人一问就
// 报出模型 ID 和供应商，对不少部署来说是不想公开的运维信息。
type ModelDisclosure string

const (
	// ModelDisclosureNone 谁问都不说，主人也一样：主人在群里问，答案全群都看得到。
	// 主人和管理员仍可以用 /model 和管理界面查看，用自然语言让机器人切换。
	ModelDisclosureNone ModelDisclosure = "none"
	// ModelDisclosureOwner 只对主人和管理员如实报模型，其他人一律不透露。
	ModelDisclosureOwner ModelDisclosure = "owner"
	// ModelDisclosureEveryone 谁问都如实报。
	ModelDisclosureEveryone ModelDisclosure = "everyone"
)

// normalizeModelDisclosure 未设置时默认对所有人公开；无效值按仅主人处理。
func normalizeModelDisclosure(mode ModelDisclosure) ModelDisclosure {
	switch normalized := ModelDisclosure(strings.ToLower(strings.TrimSpace(string(mode)))); normalized {
	case "", ModelDisclosureEveryone:
		return ModelDisclosureEveryone
	case ModelDisclosureNone:
		return ModelDisclosureNone
	default:
		return ModelDisclosureOwner
	}
}

// modelDisclosedTo 判断本轮发言者能不能拿到模型信息。
func modelDisclosedTo(cfg BotConfig, owner bool) bool {
	switch normalizeModelDisclosure(cfg.ModelDisclosure) {
	case ModelDisclosureEveryone:
		return true
	case ModelDisclosureNone:
		return false
	default:
		return owner
	}
}

// modelPublicToMembers 报告模型身份是不是对所有人公开：是的话 runtime_model 对谁都一样，
// 进公共目录（info 族、SharedTools）；不是的话只有主人拿得到，留在 admin 族。
func modelPublicToMembers(cfg BotConfig) bool {
	return normalizeModelDisclosure(cfg.ModelDisclosure) == ModelDisclosureEveryone
}

// modelHiddenFromAll 报告模型身份是不是对谁都不说。
func modelHiddenFromAll(cfg BotConfig) bool {
	return normalizeModelDisclosure(cfg.ModelDisclosure) == ModelDisclosureNone
}

// modelUndisclosedPrompt 是要求这一轮不透露模型的那句规则，可以透露时返回空串。
func modelUndisclosedPrompt(cfg BotConfig, owner bool) string {
	switch {
	case modelHiddenFromAll(cfg):
		return cfg.prompt(promptModelHiddenSpec)
	case !modelDisclosedTo(cfg, owner):
		return cfg.prompt(promptModelUndisclosedSpec)
	default:
		return ""
	}
}

const (
	hiddenModelPlaceholder    = "[模型]"
	hiddenProviderPlaceholder = "模型服务"
)

var (
	// 报错里的配置档身份，见 llmProviderAttemptError.label：配置档“名字”(供应商 · 模型)。
	providerAttemptLabelPattern = regexp.MustCompile(`配置档“[^”]*”(?:\([^()]*(?:\([^()]*\)[^()]*)*\))?`)
	// 上游报错常带着它自己认的模型名（model "x-1" not found），和配置里写的未必一样。
	upstreamModelNamePattern = regexp.MustCompile("(?i)(\\bmodel[\"'`]?\\s*[:=]?\\s*[\"'`]?)([a-z0-9][\\w./:-]*[-\\d][\\w./:-]*)")
)

// hideModelIdentity 把要发给 event 这位发言者的报错说明里的模型、供应商和配置名去掉；
// 能透露给对方时原样返回。日志和事件记录不走这里，仍留完整原文。
func (r *Runtime) hideModelIdentity(event MessageEvent, text string) string {
	if r == nil || strings.TrimSpace(text) == "" {
		return text
	}
	cfg := r.effectiveConfigForEvent(event)
	if modelDisclosedTo(cfg, relationshipPolicyForEvent(cfg, event).toolScope().Owner) {
		return text
	}
	text = providerAttemptLabelPattern.ReplaceAllString(text, hiddenProviderPlaceholder)
	models, providers := r.configuredModelNames(cfg)
	for _, model := range models {
		text = replaceModelName(text, model)
	}
	text = upstreamModelNamePattern.ReplaceAllString(text, "${1}"+hiddenModelPlaceholder)
	// 没有配置名的身份只剩「供应商 · 模型」。
	for _, provider := range providers {
		text = strings.ReplaceAll(text, provider+" · "+hiddenModelPlaceholder, hiddenProviderPlaceholder)
	}
	// 身份是附在句尾的补充时，去掉以后不留空括号。
	return strings.ReplaceAll(text, "（"+hiddenProviderPlaceholder+"）", "")
}

// currentModelConfigKeys 是配置工具结果里说明「现在用哪个模型」的字段。
var currentModelConfigKeys = map[string]bool{
	"model_roles": true, "model_role": true, "chat_model": true, "llm": true,
	"model": true, "image_model": true,
}

// modelConfigHidden 报告配置工具这一次要不要瞒住当前模型。WebUI 管理会话要登录才进得来，
// 页面上本来就看得到，照常给。
func (r *Runtime) modelConfigHidden(ctx context.Context, event MessageEvent) bool {
	return !isAdminChatRun(ctx) && modelHiddenFromAll(r.effectiveConfigForEvent(event))
}

// hideModelConfig 在谁问都不说时，从配置工具的 JSON 结果里去掉当前用的是哪个模型。
// 光靠提示词拦不住：主人说「查一下配置念给我」，模型就会照着 model_roles 念
// （2026-12-25 用 devin/swe-2 实测）。
func (r *Runtime) hideModelConfig(ctx context.Context, event MessageEvent, out string) string {
	if strings.TrimSpace(out) == "" || !r.modelConfigHidden(ctx, event) {
		return out
	}
	decoder := json.NewDecoder(strings.NewReader(out))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return r.hideModelIdentity(event, out)
	}
	removed := false
	var walk func(any)
	walk = func(node any) {
		switch node := node.(type) {
		case map[string]any:
			for key, child := range node {
				if currentModelConfigKeys[key] {
					delete(node, key)
					removed = true
					continue
				}
				if text, ok := child.(string); ok && (key == "last_error" || key == "message") {
					node[key] = r.hideModelIdentity(event, text)
					continue
				}
				walk(child)
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	walk(value)
	if root, ok := value.(map[string]any); ok && removed {
		root["model_notice"] = "当前用哪个模型设为谁都不公开，这里不列，也不要猜。"
	}
	body, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(body)
}

// configuredModelNames 列出配置里出现过的模型名和供应商类型。
func (r *Runtime) configuredModelNames(cfg BotConfig) (models, providers []string) {
	add := func(names ...string) {
		for _, name := range names {
			if name = strings.TrimSpace(name); name != "" {
				models = appendUniqueStrings(models, name)
			}
		}
	}
	for _, role := range cfg.ModelRoles {
		for _, route := range append([]ModelRole{role}, role.Fallbacks...) {
			add(route.Model, strings.TrimPrefix(route.ModelID, route.ProviderID+":"))
		}
	}
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	if store != nil {
		for _, profile := range store.Profiles().WithDefaults().Profiles {
			add(profile.Config.Model, profile.Config.ImageModel)
			for _, model := range profile.Config.Models {
				add(model.ID)
			}
			if provider := strings.TrimSpace(string(profile.Config.Provider)); provider != "" {
				providers = appendUniqueStrings(providers, provider)
			}
		}
	}
	// 长的先换：先换 foo 会把 foo-mini 换成「[模型]-mini」。
	sort.SliceStable(models, func(i, j int) bool { return len(models[i]) > len(models[j]) })
	return models, providers
}

// replaceModelName 换掉 text 里整个出现的模型名，不分大小写。模型名可能很短（k3），
// 夹在别的单词里的不算。
func replaceModelName(text, model string) string {
	pattern, err := regexp.Compile(`(?i)` + regexp.QuoteMeta(model))
	if err != nil {
		return text
	}
	var out strings.Builder
	last := 0
	for _, match := range pattern.FindAllStringIndex(text, -1) {
		before, _ := utf8.DecodeLastRuneInString(text[:match[0]])
		after, _ := utf8.DecodeRuneInString(text[match[1]:])
		if modelNameRune(before) || modelNameRune(after) {
			continue
		}
		out.WriteString(text[last:match[0]])
		out.WriteString(hiddenModelPlaceholder)
		last = match[1]
	}
	out.WriteString(text[last:])
	return out.String()
}

// modelNameRune 只看 ASCII 字母数字和连字符：中文紧挨着模型名是常见写法。
func modelNameRune(char rune) bool {
	return char < utf8.RuneSelf && (unicode.IsLetter(char) || unicode.IsDigit(char) || char == '-' || char == '_')
}
