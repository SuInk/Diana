// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"slices"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

// 工具声明和执行权限分开管。
//
// 工具定义排在请求最前面，主人和群友各发各的一套时，两个人一交替，整段前缀连同后面的
// 历史都命中不了缓存。DeclareFrom 让注册表按另一份更全的清单对外声明，所有人看到的名字、
// 说明和参数逐字相同；取工具（Get）、校验参数和执行仍然只看这份注册表自己有什么，
// 一个工具都不会多给。调到自己用不了的，回「没有权限」。

// DeclareFrom 按 full 的工具清单对外声明，并把 full 里有、这里取不到的名字登记成没权限。
// 只拷贝声明，不引用 full 里的工具实例，调用方随后可以关掉 full。
func (r *ToolRegistry) DeclareFrom(full *ToolRegistry) {
	if r == nil || full == nil {
		return
	}
	definitions := full.Definitions()
	resident := map[string]llm.ToolDefinition{}
	for _, family := range full.toolFamilies() {
		if definition, ok := full.residentDefinition(family.Name); ok {
			resident[family.Name] = definition
		}
	}
	var missing []string
	for _, name := range append(full.Names(), full.PresentedNames()...) {
		if _, ok := r.Get(name); !ok {
			missing = append(missing, name)
		}
	}
	r.DenyTools(missing...)
	r.mu.Lock()
	r.declared = definitions
	r.declaredResident = resident
	r.mu.Unlock()
}

// withDeclared 用统一声明换下同名的本地声明。统一声明里没有的本地工具照样列出来。
func (r *ToolRegistry) withDeclared(own []llm.ToolDefinition) []llm.ToolDefinition {
	r.mu.RLock()
	declared := r.declared
	r.mu.RUnlock()
	if len(declared) == 0 {
		return own
	}
	out := slices.Clone(declared)
	for _, definition := range own {
		if !slices.ContainsFunc(declared, func(d llm.ToolDefinition) bool { return d.Name == definition.Name }) {
			out = append(out, definition)
		}
	}
	slices.SortFunc(out, func(a, b llm.ToolDefinition) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// familyActionDenied 判断对工具族的这次调用是不是动作存在、只是当前发言者没权限。
// 只回「没有这个动作」的话，和模型看到的声明对不上，它会换着动作名重试。
func (r *ToolRegistry) familyActionDenied(name string, input map[string]any) error {
	family, ok := r.familyByName(name)
	if !ok {
		return nil
	}
	action, _ := input[toolFamilyActionField].(string)
	action = strings.TrimSpace(action)
	// 没有统一声明时，模型看到的就是自己能用的动作，照旧回「当前可选」。
	if !r.declaresAction(name, action) {
		return nil
	}
	for _, member := range family.Members {
		if member.Action != action {
			continue
		}
		if target, ok := r.getRegistered(member.Tool); ok {
			if familyMemberAvailable(member, memberSchema(target)) {
				return nil
			}
			// 工具在手，但这份身份的参数里没有这个子动作。
			return deniedToolError(name + " 的 " + action)
		} else if r.PolicyDenied(member.Tool) {
			return r.denialError(member.Tool)
		}
	}
	return nil
}

// declaresAction 报告统一声明里的这个工具族有没有列出某个动作。
func (r *ToolRegistry) declaresAction(name, action string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, definition := range r.declared {
		if definition.Name != name {
			continue
		}
		properties, _ := definition.Parameters["properties"].(map[string]any)
		field, _ := properties[toolFamilyActionField].(map[string]any)
		return field["enum"] != nil && schemaEnumAllows(field["enum"], action)
	}
	return false
}
