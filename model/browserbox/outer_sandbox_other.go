// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build !linux

package browserbox

import "github.com/SuInk/diana/internal/browseruser"

const outerSandboxUnavailableMessage = "系统沙箱不可用（找不到 sandbox-exec），不启动群友浏览器"

// wrapBubblewrap 只在 Linux 上有；wrap 按平台分派，这里走不到。
func (o *outerSandbox) wrapBubblewrap(string, []string, string, *browseruser.Account) (boxedLaunch, error) {
	return boxedLaunch{}, errOuterSandboxUnavailable
}

// outerLaunchError 在 macOS 上不用另外解释：sandbox-exec 起不来时 Chrome 自己的输出就够看。
func outerLaunchError(diagnostics string) string { return "" }
