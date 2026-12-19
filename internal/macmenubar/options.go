// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package macmenubar

// Options 配置菜单栏。
type Options struct {
	// Version 显示在菜单第一行。
	Version string
	// Quit 在用户点「退出 Diana」时调用，应该让服务优雅退出；服务退出后进程结束。
	Quit func()
	// EnableLoginItem 让 Diana 登录时自动打开。只在第一次启动时传 true：用户之后
	// 在菜单里关掉了，就不该再被打开。
	EnableLoginItem bool
}
