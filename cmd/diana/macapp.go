// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/SuInk/diana/internal/macmenubar"
)

// menuBarQuitTimeout 是点了「退出 Diana」后等服务收尾的上限。服务正常退出用不了
// 这么久；卡住时也不能让菜单栏图标一直挂着、用户怎么点都退不掉。
const menuBarQuitTimeout = 20 * time.Second

// macAppFreshDataDir 记下这次是不是第一次双击 Diana.app（数据目录刚建好）：
// 第一次启动时自动打开控制台。
var macAppFreshDataDir bool

// macAppFirstLaunch 在 macAppFreshDataDir 之外还要求程序不在系统临时的隔离路径里：
// 只有这时才默认打开「登录时打开」。
var macAppFirstLaunch bool

// prepareMacAppLaunch 判断这次是不是从 Finder 双击 Diana.app，并把独立 Diana.app
// 的工作目录换到 ~/Library/Application Support/Diana。其他平台、命令行和一键安装
// 的服务都原样返回 LaunchServer。
func prepareMacAppLaunch() macmenubar.LaunchMode {
	env := macmenubar.CurrentEnvironment(runtime.GOOS)
	mode := macmenubar.DetectLaunch(env)
	if mode == macmenubar.LaunchInstalledConsole {
		openInstalledConsole(filepath.Dir(macmenubar.BundlePath(env.Executable)))
		os.Exit(0)
	}
	// 显式给了 --config 就照它来，相对路径也按原来的工作目录解释。
	if macmenubar.StandaloneBundle(env) && configPathFromArgs(os.Args[1:]) == "" {
		firstLaunch, err := enterMacAppDataDir()
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "diana: %v\n", err)
			os.Exit(1)
		}
		// 从「下载」里直接打开时系统把程序挪到一个临时的隔离路径运行，登录项登记
		// 的就是那个路径，下次开机找不到；这种情况等拖进「应用程序」后再说。
		macAppFreshDataDir = firstLaunch
		macAppFirstLaunch = firstLaunch && !strings.Contains(env.Executable, "/AppTranslocation/")
	}
	return mode
}

// enterMacAppDataDir 建好数据目录、第一次时写一份只监听本机的 config.yaml，再切进去。
// 之后配置、数据库、日志都按原来的相对路径落在这里。
// 返回值说明数据目录是不是这次新建的，也就是第一次启动。
func enterMacAppDataDir() (bool, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return false, fmt.Errorf("find home directory: %w", err)
	}
	dir := macmenubar.DataDir(home)
	firstLaunch := false
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		firstLaunch = true
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("create %s: %w", dir, err)
	}
	config := filepath.Join(dir, defaultConfigFileName)
	if _, err := os.Stat(config); os.IsNotExist(err) {
		if err := os.WriteFile(config, []byte(macmenubar.DefaultConfig), 0o600); err != nil {
			return false, fmt.Errorf("write %s: %w", config, err)
		}
	}
	return firstLaunch, os.Chdir(dir)
}

// openInstalledConsole 处理一键安装目录里的 Diana.app 被双击：服务由 launchd 托管着，
// 只打开控制台。
func openInstalledConsole(installDir string) {
	cfg, err := loadAppConfig(configPathNearExecutable(filepath.Join(installDir, "diana")))
	if err != nil {
		cfg = appConfig{}
	}
	if err := macmenubar.OpenURL(webuiAddress(cfg)); err != nil {
		log.Printf("open console: %v", err)
	}
}

// runWithMenuBar 在主线程上跑菜单栏，服务在后台照常跑。菜单栏起不来（极少见，
// 比如系统框架加载失败）就退回普通的服务方式，至少服务还在。
func runWithMenuBar() {
	err := macmenubar.Run(macmenubar.Options{
		Version: runtimeVersion,
		Quit:    requestMenuBarQuit,
		// 双击打开的 Diana 是常驻的机器人服务，默认跟着登录一起起来；用户可以在菜单里关掉。
		EnableLoginItem: macAppFirstLaunch,
	}, runServer)
	if err != nil {
		log.Printf("menu bar unavailable, running without it: %v", err)
		runServer()
	}
}

// requestMenuBarQuit 给自己发 SIGTERM，走和 Ctrl+C 一样的优雅退出；超时就强退。
func requestMenuBarQuit() {
	if process, err := os.FindProcess(os.Getpid()); err == nil {
		_ = process.Signal(syscall.SIGTERM)
	}
	time.Sleep(menuBarQuitTimeout)
	log.Printf("shutdown did not finish within %s; exiting", menuBarQuitTimeout)
	os.Exit(1)
}
