// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// CaptureResponse 用一次性浏览器打开 pageURL，等页面自己发出的某个请求回来，交出那个
// 响应的正文。给「数据不在 HTML 里、要靠页面 JS 去取」的站点用：x.com 主页对未登录
// 访客只下发前端空壳，时间线是页面加载后调 GraphQL 拿的。
//
// 和 Render 一样每次是全新的隔离 Profile，没有登录态；窗口按 cfg.Window，默认有头隐藏，
// 只有 Termux 凑不出屏幕时才退回无头。match 认请求地址，第一个正文非空的匹配响应就收尾
// （CORS 预检的响应也会被认出来，但它没有正文）。页面跳转照 Render 的规矩校验，不许跳
// 进内网。超时用 cfg.Timeout。
func (b *SandboxedBrowser) CaptureResponse(ctx context.Context, pageURL string, match func(requestURL string) bool) ([]byte, error) {
	if b == nil {
		return nil, errors.New("browser is not configured")
	}
	if match == nil {
		return nil, errors.New("没有指定要等的请求")
	}
	if err := validateSandboxedBrowserURL(ctx, pageURL); err != nil {
		return nil, err
	}
	executable, err := findChromeExecutable(b.cfg.Executable)
	if err != nil {
		return nil, err
	}
	release, err := disposableBrowsers.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()

	dirs, err := newBrowserSandboxDirs("diana-capture-browser-")
	if err != nil {
		return nil, err
	}
	defer dirs.remove()
	process, err := launchSandboxedChrome(ctx, executable, dirs.root, dirs.profile, dirs.cache, dirs.crash, b.cfg)
	if err != nil {
		return nil, err
	}
	defer process.stop()

	allocatorCtx, cancelAllocator := chromedp.NewRemoteAllocator(ctx, process.wsURL, chromedp.NoModifyURL)
	defer cancelAllocator()
	targetID, err := openBackgroundPage(ctx, process.wsURL, process.window)
	if err != nil {
		return nil, fmt.Errorf("有头浏览器开页面失败：%w: %s", err, compactBrowserError(process.diagnostics.String()))
	}
	browserCtx, cancelBrowser := chromedp.NewContext(allocatorCtx, chromedp.WithTargetID(target.ID(targetID)))
	defer cancelBrowser()
	return captureMatchingResponse(ctx, browserCtx, pageURL, match)
}

func captureMatchingResponse(ctx, browserCtx context.Context, pageURL string, match func(string) bool) ([]byte, error) {
	started := time.Now()
	tracker := newBrowserActivityTracker(pageURL, started)
	var mu sync.Mutex
	matched := map[network.RequestID]bool{}
	finished := make(chan network.RequestID, 16)
	chromedp.ListenTarget(browserCtx, func(event any) {
		switch value := event.(type) {
		case *fetch.EventRequestPaused:
			handlePausedBrowserDocument(browserCtx, tracker, value)
		case *network.EventResponseReceived:
			if value.Response != nil && match(value.Response.URL) {
				mu.Lock()
				matched[value.RequestID] = true
				mu.Unlock()
			}
		case *network.EventLoadingFinished:
			mu.Lock()
			ok := matched[value.RequestID]
			mu.Unlock()
			if ok {
				select {
				case finished <- value.RequestID:
				default:
				}
			}
		}
	})
	if err := chromedp.Run(browserCtx); err != nil {
		return nil, fmt.Errorf("connect to browser CDP: %w", err)
	}
	documents := &fetch.RequestPattern{URLPattern: "*", RequestStage: fetch.RequestStageRequest, ResourceType: network.ResourceTypeDocument}
	if err := chromedp.Run(browserCtx,
		network.Enable(),
		fetch.Enable().WithPatterns([]*fetch.RequestPattern{documents}),
		chromedp.ActionFunc(func(actionCtx context.Context) error {
			_, _, errorText, _, err := cdppage.Navigate(pageURL).Do(actionCtx)
			if err == nil && errorText != "" {
				err = errors.New(errorText)
			}
			return err
		}),
	); err != nil {
		if blocked := tracker.snapshot().BlockedError; blocked != nil {
			return nil, blocked
		}
		return nil, fmt.Errorf("打开 %s 失败：%w", pageURL, err)
	}
	for {
		select {
		case <-ctx.Done():
			if blocked := tracker.snapshot().BlockedError; blocked != nil {
				return nil, blocked
			}
			return nil, fmt.Errorf("等了 %s 页面也没有发出要等的请求", time.Since(started).Round(time.Second))
		case requestID := <-finished:
			var body []byte
			err := chromedp.Run(browserCtx, chromedp.ActionFunc(func(actionCtx context.Context) error {
				var err error
				body, err = network.GetResponseBody(requestID).Do(actionCtx)
				return err
			}))
			if err == nil && len(body) > 0 {
				return body, nil
			}
		}
	}
}
