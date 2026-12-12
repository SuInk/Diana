// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package scripts 把要随程序分发的脚本编进二进制。
package scripts

import _ "embed"

// UninstallPowerShell 是 Windows 卸载脚本。Windows 只发一个 exe，
// `diana uninstall` 从这里取出脚本再运行。
//
//go:embed uninstall.ps1
var UninstallPowerShell []byte

// UninstallShell 是 macOS、Linux 和 Termux 的卸载脚本。Linux 和 Termux 只发一个
// 程序，一键安装的 `diana uninstall` 从这里取出脚本、用 DIANA_INSTALL_DIR 告诉它
// 安装目录再运行；macOS 完整包里另附同一份，手动部署可以直接跑。
//
//go:embed uninstall.sh
var UninstallShell []byte
