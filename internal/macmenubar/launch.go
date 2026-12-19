// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package macmenubar 让在 Finder 里双击打开的 Diana.app 有个落脚处：右上角菜单栏
// 一个图标，能打开控制台、设开机启动、退出。服务本身照常在同一个进程里跑。
//
// 菜单栏用 purego 直接调 AppKit，不开 cgo，所以 macOS 版照样能在 Linux 上交叉编译，
// CI 不需要 macOS 机器。
package macmenubar

import (
	"os"
	"path/filepath"
	"strings"
)

// LaunchMode 说明这个进程该怎么跑。
type LaunchMode int

const (
	// LaunchServer 是原来的样子：命令行、一键安装的 launchd 服务、Docker、源码运行。
	LaunchServer LaunchMode = iota
	// LaunchMenuBar 是从 Finder 双击的独立 Diana.app：带菜单栏图标，数据放在
	// ~/Library/Application Support/Diana。
	LaunchMenuBar
	// LaunchInstalledConsole 是一键安装目录里的 Diana.app 被双击了：服务已经由
	// launchd 托管，再起一个只会抢端口，打开控制台就够了。
	LaunchInstalledConsole
)

// InstalledMarker 是一键安装脚本写在安装目录里的版本标记，和 Diana.app 放在一起。
const InstalledMarker = ".installed-version"

// Environment 是判定启动方式要看的外部状态，单独拎出来方便测试。
type Environment struct {
	GOOS       string
	Executable string
	Args       []string
	Getenv     func(string) string
	Exists     func(string) bool
}

// CurrentEnvironment 读当前进程的真实状态。
func CurrentEnvironment(goos string) Environment {
	executable, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	return Environment{
		GOOS:       goos,
		Executable: executable,
		Args:       os.Args[1:],
		Getenv:     os.Getenv,
		Exists: func(path string) bool {
			_, err := os.Stat(path)
			return err == nil
		},
	}
}

// DetectLaunch 判断这次启动是不是 Finder 双击 Diana.app。
//
// 只看三件事：程序在 .app 里、没有被 launchd/systemd 托管、命令行上除了
// LaunchServices 自己加的 -psn_ 参数外什么都没有。命令行带了任何参数（子命令、
// --config）都是有人在终端里用它，照原来的服务方式跑。
func DetectLaunch(env Environment) LaunchMode {
	if env.GOOS != "darwin" {
		return LaunchServer
	}
	bundle := BundlePath(env.Executable)
	if bundle == "" {
		return LaunchServer
	}
	if env.Getenv != nil && strings.TrimSpace(env.Getenv("DIANA_SERVICE_MANAGER")) != "" {
		return LaunchServer
	}
	for _, arg := range env.Args {
		if !strings.HasPrefix(arg, "-psn_") {
			return LaunchServer
		}
	}
	if env.Exists != nil && env.Exists(filepath.Join(filepath.Dir(bundle), InstalledMarker)) {
		return LaunchInstalledConsole
	}
	return LaunchMenuBar
}

// StandaloneBundle 说明程序是不是装在独立的 Diana.app 里（不是一键安装目录里那份）。
// 这种情况下哪怕从终端调用子命令（diana passwd 之类），也该用双击时的那份数据。
func StandaloneBundle(env Environment) bool {
	if env.GOOS != "darwin" {
		return false
	}
	bundle := BundlePath(env.Executable)
	if bundle == "" {
		return false
	}
	if env.Getenv != nil && strings.TrimSpace(env.Getenv("DIANA_SERVICE_MANAGER")) != "" {
		return false
	}
	return env.Exists == nil || !env.Exists(filepath.Join(filepath.Dir(bundle), InstalledMarker))
}

// BundlePath 返回可执行文件所在的 .app；不在 .app 里返回空。
// 期望结构：<name>.app/Contents/MacOS/<executable>。
func BundlePath(executable string) string {
	executable = strings.TrimSpace(executable)
	if executable == "" {
		return ""
	}
	macOS := filepath.Dir(executable)
	if !strings.EqualFold(filepath.Base(macOS), "MacOS") {
		return ""
	}
	contents := filepath.Dir(macOS)
	if !strings.EqualFold(filepath.Base(contents), "Contents") {
		return ""
	}
	bundle := filepath.Dir(contents)
	if !strings.EqualFold(filepath.Ext(bundle), ".app") {
		return ""
	}
	return bundle
}

// DataDir 是独立 Diana.app 的数据目录：~/Library/Application Support/Diana。
// 数据不能放在 .app 里面：更新会整个替换 bundle，签名也不允许往里写东西。
func DataDir(home string) string {
	return filepath.Join(home, "Library", "Application Support", "Diana")
}

// DefaultConfig 是第一次双击时写进数据目录的 config.yaml。只监听本机：
// 桌面上双击跑起来的程序不该一上来就对局域网开放，也免得系统防火墙弹窗。
const DefaultConfig = `# Diana.app 第一次启动时生成。改完从菜单栏退出 Diana 再打开生效。
# 要让局域网里的其他设备连进来，把 host 改成 "0.0.0.0"。
server:
  host: "127.0.0.1"
  port: "18080"
`
