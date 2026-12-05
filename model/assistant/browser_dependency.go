// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/SuInk/diana/internal/termux"
	"github.com/SuInk/diana/model/agent"
)

// 网页渲染需要 Chrome/Chromium，中文截图还需要字体。过去浏览器只在真正渲染时
// 才去找：插件在控制台上是「已启用」，机器上没装浏览器也照样是「已启用」，直到
// 有人在群里发了个链接，才收到一句「渲染失败」。这里把它做成和 yt-dlp / ffmpeg
// 完全一样的运行依赖：启用之前就能看出来齐不齐，缺了也能一键装。
var (
	browserDepsMu    sync.RWMutex
	browserDepsCache []ResolverDependency
	// browserDepsFlight 让缓存还空时同时到的几个请求（浏览器页一打开，来源状态和插件
	// 依赖两个接口就是同时到）共用一次探测：探测要真起两次 Chrome，生产上一次 5 秒。
	browserDepsFlight singleflight.Group
)

const browserDependencyName = "browser-renderer"

const relationFontDependencyName = "cjk-font"

// 依赖分组 ID 对外导出，WebUI 用它在浏览器页展示内置网页渲染的依赖。
const (
	ResolverPluginID            = resolverPluginID
	CallPluginID                = callPluginID
	RepositoryWatchPluginID     = repositoryWatchPluginID
	BrowserRendererDependencyID = "core.browser-renderer"
)

// BrowserDependencies 返回缓存的浏览器探测结果；缓存还空时探测一次，并发的调用共用这一次。
func BrowserDependencies() []ResolverDependency {
	browserDepsMu.RLock()
	if browserDepsCache != nil {
		out := cloneResolverDependencies(browserDepsCache)
		browserDepsMu.RUnlock()
		return out
	}
	browserDepsMu.RUnlock()
	deps, _, _ := browserDepsFlight.Do("probe", func() (any, error) {
		return RefreshBrowserDependencies(), nil
	})
	return cloneResolverDependencies(deps.([]ResolverDependency))
}

// WarmBrowserDependencies 在后台先探测一次，让第一次打开浏览器页或插件页时直接读缓存，
// 不用现场等 Chrome 起两回。已经有缓存时什么都不做。
func WarmBrowserDependencies() {
	go func() {
		defer recoverGoroutinePanic("browser_dependencies_warm")
		BrowserDependencies()
	}()
}

// RefreshBrowserDependencies 重新探测浏览器。用户装完浏览器之后不必重启，
// 在设置页点一下刷新就能看到最新状态。
func RefreshBrowserDependencies() []ResolverDependency {
	deps := browserDependencyProbe()
	browserDepsMu.Lock()
	browserDepsCache = cloneResolverDependencies(deps)
	browserDepsMu.Unlock()
	return deps
}

// browserDependencyProbe 只在测试里换成假的，免得真去起 Chrome。
var browserDependencyProbe = probeBrowserDependencies

func probeBrowserDependencies() []ResolverDependency {
	status := agent.ProbeRenderBrowserRendering(context.Background(), "")
	return append(browserDependenciesFromStatus(status, runtime.GOOS, lookResolverCommand), cjkFontDependency())
}

func browserDependenciesFromStatus(status agent.RenderBrowserStatus, goos string, lookPath func(string) (string, error)) []ResolverDependency {
	dep := ResolverDependency{
		Name:    browserDependencyName,
		Purpose: "网页渲染：使用系统 Chromium / Google Chrome",
	}
	if status.Available {
		dep.Available = true
		dep.Path = status.Path
		dep.Version = strings.TrimSpace(status.Version)
		return []ResolverDependency{dep}
	}
	dep.Detail = strings.TrimSpace(status.Detail)
	if plan, err := resolverDependencyInstallPlan(browserDependencyName, goos, lookPath); err == nil {
		dep.Installable = true
		dep.Installer = plan.installer
	} else if goos == "linux" && !runningOnMusl() && !termux.Detected() {
		// 没有系统包管理器的 Linux（极小容器）也可以一键装：install 会退到
		// Chrome for Testing 无 root 下载。musl（Alpine）上 CfT 二进制跑不起来，
		// 保持手动安装提示。
		dep.Installable = true
		dep.Installer = "Chrome for Testing"
		dep.Detail = strings.TrimSpace(dep.Detail + "。没有可用的系统包管理器，将改用 Chrome for Testing 无 root 下载")
	} else {
		dep.Detail = strings.TrimSpace(dep.Detail + "。没有可用的系统包管理器，请手动安装 Chromium / Google Chrome")
	}
	return []ResolverDependency{dep}
}

// installBrowserDependency 装 Chromium / Chrome 并验证真实截图。先试系统包管理器；
// 走不通（容器里没权限、系统没有包管理器）时退回 Chrome for Testing 无 root 下载——
// slim 镜像的 diana 用户写不了系统目录，但 data 目录可写。
func installBrowserDependency(ctx context.Context) (ResolverDependencyInstallResult, error) {
	deps := RefreshBrowserDependencies()
	if dep, ok := resolverDependencyByName(deps, browserDependencyName); ok && dep.Available {
		return ResolverDependencyInstallResult{Dependency: dep, Plugins: browserDependencyGroup(deps)}, nil
	}

	plan, planErr := resolverDependencyInstallPlan(browserDependencyName, runtime.GOOS, lookResolverCommand)
	var installErr error
	if planErr == nil {
		installErr = runDependencyInstallPlan(ctx, plan, browserDependencyName)
		if installErr == nil {
			return verifiedBrowserInstallResult(plan.installer)
		}
	}

	// 系统包管理器这条路没走通。Linux 上还有一条不依赖 root 的路：把
	// Chrome for Testing 下载进 data 目录，浏览器查找逻辑认得那里。
	// 只限 glibc：CfT 二进制在 musl（Alpine）和安卓 Termux（bionic）上都无法执行。
	if runtime.GOOS == "linux" && !runningOnMusl() && !termux.Detected() {
		path, err := downloadChromeForTesting(ctx)
		if err == nil {
			status := agent.ProbeRenderBrowserRendering(ctx, path)
			if status.Available {
				return verifiedBrowserInstallResult("Chrome for Testing")
			}
			return ResolverDependencyInstallResult{}, fmt.Errorf("Chrome for Testing 下载完成但网页渲染探测失败：%s", status.Detail)
		}
		if planErr == nil {
			installErr = fmt.Errorf("%w；Chrome for Testing 下载也不可用：%v", installErr, err)
		} else {
			planErr = fmt.Errorf("%w；Chrome for Testing 下载也不可用：%v", planErr, err)
		}
	}
	if planErr != nil {
		return ResolverDependencyInstallResult{}, planErr
	}
	return ResolverDependencyInstallResult{}, installErr
}

// verifiedBrowserInstallResult 安装动作完成后重新探测，把最新状态带回给设置页。
func verifiedBrowserInstallResult(installer string) (ResolverDependencyInstallResult, error) {
	deps := RefreshBrowserDependencies()
	dep, ok := resolverDependencyByName(deps, browserDependencyName)
	if !ok || !dep.Available {
		detail := ""
		if ok && strings.TrimSpace(dep.Detail) != "" {
			detail = "：" + dep.Detail
		}
		return ResolverDependencyInstallResult{}, fmt.Errorf("已执行浏览器安装，但网页渲染仍然不可用%s", detail)
	}
	return ResolverDependencyInstallResult{Dependency: dep, Plugins: browserDependencyGroup(deps), Installer: installer}, nil
}

func browserDependencyGroup(deps []ResolverDependency) map[string][]ResolverDependency {
	return map[string][]ResolverDependency{BrowserRendererDependencyID: deps, GroupRelationsPluginID: RelationRenderDependencies(deps)}
}

// RelationRenderDependencies 展示中文字体与备用浏览器。复杂文字走浏览器排版，
// 缺少的字体在首次出图时按需下载。
func RelationRenderDependencies(browser []ResolverDependency) []ResolverDependency {
	fontDep := cjkFontDependency()
	result := []ResolverDependency{fontDep}
	if dep, ok := resolverDependencyByName(browser, browserDependencyName); ok {
		dep.Purpose = "浏览器渲染：用真实有头浏览器截图生成 PNG"
		result = append(result, dep)
	}
	return result
}
