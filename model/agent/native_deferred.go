// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// 主聊天的按需工具。
//
// 主聊天每步都带全部工具的完整定义。2026-12-24 查生产：一次主回复 52 个工具、约 8 万字符，
// 占整个请求八成多，其中约四成属于两周里几乎没人用过的工具。Config.DeferredTools 列出的
// 工具换成系统提示词目录里的一行，用 tools_execute 调；没列进去的（常用工具、插件、MCP）
// 照旧直接声明。
//
// 和 CoreTools 方向相反：CoreTools 是「列进去的常驻，其余按需」，漏列一个常用工具，模型就
// 可能只答应「稍等翻翻」而不去查（12-12 主聊天因此改回全量定义）。这里漏列只是多占一点输入。
//
// 分派、权限和参数校验仍走 nativeAction，不记加载状态。

// minDeferredDefinitionChars 是换成目录至少要省下的定义字数。目录加上 tool_search、
// tools_execute 两个定义自己也占地方，只有一两个小工具可换时反而更大。
const minDeferredDefinitionChars = 4000

const (
	// nativeDeferredSignatureRunes 是目录里内联参数签名的上限，放不下的不写，先 tool_search。
	nativeDeferredSignatureRunes = 90
	// 用途的上限：单个工具和工具族的定位、工具族里每个动作。动作一个不少，只截说明。
	nativeDeferredPurposeRunes = 80
	nativeDeferredActionRunes  = 36
)

// nativeCatalogHeader 是主聊天目录开头的用法。放不下的签名整个省掉，不逐行重复同一句话。
const nativeCatalogHeader = "按需工具不在工具列表里，用 " + ToolsExecuteToolName + " 调用：name 填目录名，input 按括号签名填（? 可省）；没写括号的先 " + ToolsLoadToolName + " 取定义。互不依赖的调用放同一步发，有依赖的分步发。"

// browserActionPurposes 只给名字看不出用途的浏览器动作写说明，click、scroll 这类只列名字。
var browserActionPurposes = map[string]string{
	"open": "打开网页", "text": "读当前页", "eval": "执行 JavaScript", "captcha": "自动过人机验证",
	"handoff": "请主人亲手登录、扫码、过验证或付款",
}

// newRunToolLoader 按配置建这一轮的按需加载器：CoreTools 优先，其次 DeferredTools，
// 都没有时返回 nil，全部工具直接声明。
func newRunToolLoader(registry *ToolRegistry, cfg Config) *deferredToolLoader {
	if len(cfg.CoreTools) != 0 {
		return newDeferredToolLoader(registry, cfg.CoreTools, cfg.SharedTools, cfg.FeaturedTools)
	}
	if registry == nil || len(cfg.DeferredTools) == 0 {
		return nil
	}
	listed := make(map[string]bool, len(cfg.DeferredTools))
	for _, name := range cfg.DeferredTools {
		listed[strings.TrimSpace(name)] = true
	}
	// 只收这一轮开头就有的：目录写在系统提示词里，中途不重写。运行中才注册的工具（刚装好的
	// Skill 带来的脚本入口）目录里没有，照旧直接声明，下一轮再进目录。
	deferred := map[string]bool{}
	resident := map[string]llm.ToolDefinition{}
	chars := 0
	definitions := registry.Definitions()
	// 清理漏进正文的调用文本时要认得按需工具的参数名，它们不在每步的定义里。
	rememberParameterNames(definitions)
	for _, definition := range definitions {
		if !listed[definition.Name] || definition.Name == finalizeToolName {
			continue
		}
		saved := definitionChars(definition)
		if kept, ok := registry.residentDefinition(definition.Name); ok {
			// 可用的动作全是常用的，没有东西可收。
			if len(definitionActions(kept)) == len(definitionActions(definition)) {
				continue
			}
			resident[definition.Name] = kept
			saved -= definitionChars(kept)
		}
		deferred[definition.Name] = true
		chars += saved
	}
	if chars < minDeferredDefinitionChars {
		return nil
	}
	return &deferredToolLoader{registry: registry, deferred: deferred, resident: resident, loaded: map[string]map[string]any{}}
}

// definitionChars 是一份定义的字数。参数表来自工具自己的 JSON Schema，写不出来就只按描述算。
func definitionChars(definition llm.ToolDefinition) int {
	raw, _ := json.Marshal(definition.Parameters)
	return len([]rune(definition.Description)) + len([]rune(string(raw)))
}

// definitionActions 取工具族定义里的动作名，不是工具族时为空。
func definitionActions(definition llm.ToolDefinition) []string {
	properties, _ := definition.Parameters["properties"].(map[string]any)
	action, _ := properties[toolFamilyActionField].(map[string]any)
	names, _ := schemaEnumStrings(action["enum"])
	return names
}

// residentDefinition 是工具族只带 ResidentActions 的那份定义：读网页这种天天用的动作照旧
// 直接声明，点击、登录这类留在目录。2026-12-24 查生产，browser 的 34 次调用全是 read，
// 定义却带着 23 个动作的参数。只影响声明，按原名调用其余动作照样执行。有统一声明时取
// 统一的那份，同一个群里对谁都一样。
func (r *ToolRegistry) residentDefinition(name string) (llm.ToolDefinition, bool) {
	r.mu.RLock()
	unified := len(r.declared) != 0
	declared, ok := r.declaredResident[name]
	r.mu.RUnlock()
	if unified {
		return declared, ok
	}
	family, ok := r.familyByName(name)
	if !ok || len(family.ResidentActions) == 0 {
		return llm.ToolDefinition{}, false
	}
	tool, _ := r.familyTool(name)
	full, ok := tool.(*toolFamilyTool)
	if !ok {
		return llm.ToolDefinition{}, false
	}
	kept := &toolFamilyTool{family: full.family, paramAliases: full.paramAliases}
	for _, member := range full.members {
		if slices.Contains(family.ResidentActions, member.action) {
			kept.members = append(kept.members, member)
		}
	}
	if len(kept.members) == 0 {
		return llm.ToolDefinition{}, false
	}
	definition := ToolDefinitionFor(kept)
	if len(kept.members) < len(full.members) {
		definition.Description += "\n其余动作见 <tools_catalog> 里的 " + name + "，用 " + ToolsExecuteToolName + " 调用。"
	}
	return definition, true
}

// native 报告是不是主聊天那种：只有 deferred 里的按需，其余直接声明。
func (l *deferredToolLoader) native() bool { return l != nil && l.deferred != nil }

// isCore 判断工具是不是每步都带完整定义。
func (l *deferredToolLoader) isCore(name string) bool {
	if l.native() {
		return !l.deferred[name]
	}
	return l.core[name]
}

// nativeCatalog 按对外声明列出按需工具。群里的声明对所有人是同一份（见 DeclareFrom），
// 目录跟着它走，才不会随发言者变；用不了的人调到时由 nativeAction 回「没有权限」。
func (l *deferredToolLoader) nativeCatalog() string {
	var lines []string
	for _, definition := range l.registry.Definitions() {
		if !l.deferred[definition.Name] {
			continue
		}
		signature := schemaSignatureLimit(definition.Parameters, nativeDeferredSignatureRunes)
		if signature == "("+catalogSignatureOverflow+")" {
			signature = ""
		}
		lines = append(lines, "- "+definition.Name+signature+": "+l.nativeCatalogPurpose(definition))
	}
	return strings.Join(lines, "\n")
}

// nativeCatalogPurpose 把工具描述压成目录里的一行。工具族的描述后半段是动作清单，照样列全。
// 已经直接声明的动作不重复列；浏览器的动作看名字就懂，只给少数几个写说明。
func (l *deferredToolLoader) nativeCatalogPurpose(definition llm.ToolDefinition) string {
	head, actions, family := strings.Cut(definition.Description, familyActionListHeader)
	purpose := compactCatalogPurpose(head, nativeDeferredPurposeRunes)
	if !family {
		return purpose
	}
	browser := definition.Name == BrowserToolFamilyName || definition.Name == sandboxBrowserToolName
	resident := definitionActions(l.resident[definition.Name])
	var items []string
	for _, item := range strings.Split(strings.Trim(actions, "\n"), "\n") {
		action, summary, _ := strings.Cut(strings.TrimPrefix(item, "- "), "：")
		name, _, _ := strings.Cut(action, "（")
		if slices.Contains(resident, name) {
			continue
		}
		if browser {
			action, summary = name, browserActionPurposes[name]
		}
		if summary = compactCatalogPurpose(summary, nativeDeferredActionRunes); summary != "" {
			action += "：" + summary
		}
		items = append(items, action)
	}
	return purpose + "。" + toolFamilyActionField + "：" + strings.Join(items, "；")
}

// filterNative 去掉按需工具的定义，拆开声明的工具族换成只带常用动作的那份，补上取定义和
// 执行两个入口。
func (l *deferredToolLoader) filterNative(definitions []llm.ToolDefinition) []llm.ToolDefinition {
	out := make([]llm.ToolDefinition, 0, len(definitions)+2)
	for _, definition := range definitions {
		if !l.deferred[definition.Name] {
			out = append(out, definition)
		} else if kept, ok := l.resident[definition.Name]; ok {
			out = append(out, kept)
		}
	}
	return append(out, l.entryDefinitions()...)
}

// dispatchNative 分派主聊天的一次调用。按需工具参数不对时把完整定义一起交回，下一步改好
// 直接重调，不用再单独 tool_search。
func (l *deferredToolLoader) dispatchNative(action llmAction) (llmAction, error) {
	if action.Tool == ToolsLoadToolName {
		action.Input = coerceToolInputArrays(l.InputSchema(), action.Input)
		return action, validateToolInput(l.InputSchema(), action.Input)
	}
	action, err := l.registry.nativeAction(action)
	var invalid *toolInputError
	if !errors.As(err, &invalid) || !l.deferred[action.Tool] {
		return action, err
	}
	tool, ok := l.registry.Get(action.Tool)
	if !ok {
		return action, err
	}
	schema, schemaErr := snapshotToolSchema(tool)
	if schemaErr != nil {
		return action, err
	}
	return action, fmt.Errorf("%w。这次没有执行；完整定义如下，改好参数后重新调用：%s", err, renderCompactToolContract(action.Tool, tool.Description(), schema, nil))
}

// toolInputError 是参数不符合定义，和没权限、没有这个工具分开。
type toolInputError struct {
	tool string
	err  error
}

func (e *toolInputError) Error() string {
	return fmt.Sprintf("工具 %q 参数不对：%v", e.tool, e.err)
}
func (e *toolInputError) Unwrap() error { return e.err }

// DeferredExceptResident 从按需名单里去掉用户自己列进常驻名单的工具。列的是工具族里的某个
// 成员时整族都留下：对外声明以族为单位。
func (r *ToolRegistry) DeferredExceptResident(names []string, overrides map[string]bool) []string {
	listed, ok := ResidencyList(overrides)
	if r == nil || !ok {
		return names
	}
	resident := map[string]bool{}
	for _, id := range listed {
		name, isTool := strings.CutPrefix(id, toolResidentPrefix)
		if !isTool {
			continue
		}
		resident[name] = true
		if family, _, ok := r.familyOfMember(name); ok {
			resident[family.Name] = true
		}
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		if !resident[name] {
			out = append(out, name)
		}
	}
	return out
}
