// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "context"

type promptOverridesContextKey struct{}

// withPromptOverrides 把机器人的提示词覆盖挂到后台任务的上下文上。后台任务
// 跑在 PluginTask 里，手上只有 ctx 和 services，拿不到 Runtime 和配置。
func withPromptOverrides(ctx context.Context, overrides PromptOverrides) context.Context {
	if ctx == nil || len(overrides) == 0 {
		return ctx
	}
	return context.WithValue(ctx, promptOverridesContextKey{}, overrides)
}

// promptOverridesFromContext 取出 withPromptOverrides 挂上的覆盖；没挂过就是 nil，
// 全部走内置默认值。
func promptOverridesFromContext(ctx context.Context) PromptOverrides {
	if ctx == nil {
		return nil
	}
	overrides, _ := ctx.Value(promptOverridesContextKey{}).(PromptOverrides)
	return overrides
}
