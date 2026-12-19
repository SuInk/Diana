// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build darwin

package macmenubar

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// AppKit 的界面调用只能在主线程上做。Go 的 init 一定跑在主线程上，这里把 main
// goroutine 钉在主线程，Run 才能在主线程上跑事件循环。不走菜单栏的进程（命令行、
// 服务）只是 main goroutine 少了换线程的自由，没有别的影响。
func init() {
	runtime.LockOSThread()
}

// 这些常量来自 AppKit 头文件。
const (
	nsApplicationActivationPolicyAccessory = 1
	nsVariableStatusItemLength             = -1.0
	nsControlStateValueOff                 = 0
	nsControlStateValueOn                  = 1
	smAppServiceStatusNotRegistered        = 0
	smAppServiceStatusEnabled              = 1
	smAppServiceStatusRequiresApproval     = 2
)

var (
	selAlloc   = objc.RegisterName("alloc")
	selInit    = objc.RegisterName("init")
	selNew     = objc.RegisterName("new")
	selRetain  = objc.RegisterName("retain")
	selAddItem = objc.RegisterName("addItem:")
)

type menuBar struct {
	opts Options

	app       objc.ID
	delegate  objc.ID
	status    objc.ID // 菜单里那行灰色的状态文字
	loginItem objc.ID
	quitItem  objc.ID

	consoleLink atomic.Value // func() string

	queueMu sync.Mutex
	queue   []func()
}

var (
	current   *menuBar
	runCalled atomic.Bool
)

// Run 在主线程上跑菜单栏，serve 放到另一个 goroutine 里跑。serve 返回（服务
// 正常退出）后整个进程退出。Run 本身不返回。
func Run(opts Options, serve func()) error {
	if !runCalled.CompareAndSwap(false, true) {
		return errors.New("macmenubar: Run called twice")
	}
	if err := loadFrameworks(); err != nil {
		return err
	}
	m := &menuBar{opts: opts}
	if err := m.setup(); err != nil {
		return err
	}
	current = m
	go func() {
		serve()
		os.Exit(0)
	}()
	m.app.Send(objc.RegisterName("run"))
	return nil
}

func loadFrameworks() error {
	if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_GLOBAL|purego.RTLD_NOW); err != nil {
		return fmt.Errorf("macmenubar: load AppKit: %w", err)
	}
	// 开机启动用的 SMAppService 在 macOS 13 才有；加载不上就不显示那一项。
	_, _ = purego.Dlopen("/System/Library/Frameworks/ServiceManagement.framework/ServiceManagement", purego.RTLD_GLOBAL|purego.RTLD_NOW)
	return nil
}

func nsString(s string) objc.ID {
	return objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("stringWithUTF8String:"), s)
}

func (m *menuBar) setup() error {
	delegateClass, err := objc.RegisterClass("DianaMenuBarDelegate", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
		{Cmd: objc.RegisterName("openConsole:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) { m.openConsole() }},
		{Cmd: objc.RegisterName("toggleLoginItem:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) { m.toggleLoginItem() }},
		{Cmd: objc.RegisterName("quit:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) { m.quit() }},
		{Cmd: objc.RegisterName("drainQueue:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID) { m.drainQueue() }},
		// 已经在跑时再双击 Diana.app，系统不会起第二个，而是发这个消息：打开控制台。
		{Cmd: objc.RegisterName("applicationShouldHandleReopen:hasVisibleWindows:"), Fn: func(_ objc.ID, _ objc.SEL, _ objc.ID, _ bool) bool {
			m.openConsole()
			return false
		}},
	})
	if err != nil {
		return fmt.Errorf("macmenubar: register delegate: %w", err)
	}
	m.delegate = objc.ID(delegateClass).Send(selNew)

	m.app = objc.ID(objc.GetClass("NSApplication")).Send(objc.RegisterName("sharedApplication"))
	m.app.Send(objc.RegisterName("setActivationPolicy:"), nsApplicationActivationPolicyAccessory)
	m.app.Send(objc.RegisterName("setDelegate:"), m.delegate)

	bar := objc.ID(objc.GetClass("NSStatusBar")).Send(objc.RegisterName("systemStatusBar"))
	item := bar.Send(objc.RegisterName("statusItemWithLength:"), nsVariableStatusItemLength)
	item.Send(selRetain)
	button := item.Send(objc.RegisterName("button"))
	button.Send(objc.RegisterName("setToolTip:"), nsString("Diana"))
	if image := menuBarImage(); image != 0 {
		button.Send(objc.RegisterName("setImage:"), image)
	} else {
		button.Send(objc.RegisterName("setTitle:"), nsString("Diana"))
	}

	menu := objc.ID(objc.GetClass("NSMenu")).Send(selAlloc).Send(objc.RegisterName("initWithTitle:"), nsString("Diana"))
	menu.Send(objc.RegisterName("setAutoenablesItems:"), false)

	title := "Diana"
	if m.opts.Version != "" {
		title += " " + m.opts.Version
	}
	menu.Send(selAddItem, m.newItem(title, "", "", false))
	m.status = m.newItem("正在启动…", "", "", false)
	menu.Send(selAddItem, m.status)
	menu.Send(selAddItem, separator())
	menu.Send(selAddItem, m.newItem("打开控制台", "openConsole:", "o", true))
	if loginItemSupported() {
		m.loginItem = m.newItem("登录时打开", "toggleLoginItem:", "", true)
		menu.Send(selAddItem, m.loginItem)
		if m.opts.EnableLoginItem && objc.Send[int](mainAppService(), objc.RegisterName("status")) == smAppServiceStatusNotRegistered {
			objc.Send[bool](mainAppService(), objc.RegisterName("registerAndReturnError:"), objc.ID(0))
		}
		m.refreshLoginItem()
	}
	menu.Send(selAddItem, separator())
	m.quitItem = m.newItem("退出 Diana", "quit:", "q", true)
	menu.Send(selAddItem, m.quitItem)
	item.Send(objc.RegisterName("setMenu:"), menu)
	return nil
}

func (m *menuBar) newItem(title, action, key string, enabled bool) objc.ID {
	var sel objc.SEL
	if action != "" {
		sel = objc.RegisterName(action)
	}
	mi := objc.ID(objc.GetClass("NSMenuItem")).Send(selAlloc).Send(
		objc.RegisterName("initWithTitle:action:keyEquivalent:"), nsString(title), sel, nsString(key))
	if action != "" {
		mi.Send(objc.RegisterName("setTarget:"), m.delegate)
	}
	mi.Send(objc.RegisterName("setEnabled:"), enabled)
	return mi
}

func separator() objc.ID {
	return objc.ID(objc.GetClass("NSMenuItem")).Send(objc.RegisterName("separatorItem"))
}

// menuBarImage 优先用 bundle 里的单色模板图（MenuBarIcon.png / @2x），系统会按
// 深浅色菜单栏自动着色；不在 bundle 里运行时退回系统符号。
func menuBarImage() objc.ID {
	image := objc.ID(objc.GetClass("NSImage")).Send(objc.RegisterName("imageNamed:"), nsString("MenuBarIcon"))
	if image == 0 {
		image = objc.ID(objc.GetClass("NSImage")).Send(
			objc.RegisterName("imageWithSystemSymbolName:accessibilityDescription:"), nsString("bubble.left.fill"), nsString("Diana"))
	}
	if image == 0 {
		return 0
	}
	image.Send(objc.RegisterName("setSize:"), nsSize{18, 18})
	image.Send(objc.RegisterName("setTemplate:"), true)
	return image
}

type nsSize struct{ Width, Height float64 }

// dispatch 把 fn 交给主线程执行。AppKit 对象只能在主线程上动，服务那边的
// goroutine 要改菜单、弹窗都经这里。
func (m *menuBar) dispatch(fn func()) {
	m.queueMu.Lock()
	m.queue = append(m.queue, fn)
	m.queueMu.Unlock()
	m.delegate.Send(objc.RegisterName("performSelectorOnMainThread:withObject:waitUntilDone:"),
		objc.RegisterName("drainQueue:"), objc.ID(0), false)
}

func (m *menuBar) drainQueue() {
	m.queueMu.Lock()
	queue := m.queue
	m.queue = nil
	m.queueMu.Unlock()
	for _, fn := range queue {
		fn()
	}
}

func (m *menuBar) openConsole() {
	link, _ := m.consoleLink.Load().(func() string)
	if link == nil {
		return
	}
	// 签发令牌不碰 AppKit，放到后台去做，别让菜单卡一下。
	go func() {
		url := link()
		m.dispatch(func() { openURL(url) })
	}()
}

func openURL(raw string) {
	url := objc.ID(objc.GetClass("NSURL")).Send(objc.RegisterName("URLWithString:"), nsString(raw))
	if url == 0 {
		return
	}
	objc.ID(objc.GetClass("NSWorkspace")).Send(objc.RegisterName("sharedWorkspace")).Send(objc.RegisterName("openURL:"), url)
}

func (m *menuBar) quit() {
	m.quitItem.Send(objc.RegisterName("setTitle:"), nsString("正在退出…"))
	m.quitItem.Send(objc.RegisterName("setEnabled:"), false)
	if m.opts.Quit != nil {
		go m.opts.Quit()
		return
	}
	os.Exit(0)
}

func loginItemSupported() bool {
	return objc.GetClass("SMAppService") != 0
}

func mainAppService() objc.ID {
	return objc.ID(objc.GetClass("SMAppService")).Send(objc.RegisterName("mainAppService"))
}

func (m *menuBar) refreshLoginItem() {
	if m.loginItem == 0 {
		return
	}
	state := nsControlStateValueOff
	if objc.Send[int](mainAppService(), objc.RegisterName("status")) == smAppServiceStatusEnabled {
		state = nsControlStateValueOn
	}
	m.loginItem.Send(objc.RegisterName("setState:"), state)
}

func (m *menuBar) toggleLoginItem() {
	service := mainAppService()
	switch objc.Send[int](service, objc.RegisterName("status")) {
	case smAppServiceStatusEnabled:
		objc.Send[bool](service, objc.RegisterName("unregisterAndReturnError:"), objc.ID(0))
	case smAppServiceStatusRequiresApproval:
		// 用户在系统设置里关掉过，只能请他去那里重新打开。
		objc.ID(objc.GetClass("SMAppService")).Send(objc.RegisterName("openSystemSettingsLoginItems"))
	default:
		objc.Send[bool](service, objc.RegisterName("registerAndReturnError:"), objc.ID(0))
	}
	m.refreshLoginItem()
}

func (m *menuBar) setStatus(text string) {
	m.dispatch(func() {
		m.status.Send(objc.RegisterName("setTitle:"), nsString(text))
	})
}

// SetConsoleLink 设置「打开控制台」要打开的地址。每次点都调一次 link，
// 服务用它签发一次性的免密登录链接。
func SetConsoleLink(link func() string) {
	if m := current; m != nil {
		m.consoleLink.Store(link)
	}
}

// SetStatus 改菜单里那行状态文字。
func SetStatus(text string) {
	if m := current; m != nil {
		m.setStatus(text)
	}
}

// OpenConsole 在默认浏览器里打开控制台。
func OpenConsole() {
	if m := current; m != nil {
		m.dispatch(m.openConsole)
	}
}

// Active 说明菜单栏是不是在跑。
func Active() bool {
	return current != nil
}

// OpenURL 在默认浏览器里打开一个地址，不需要菜单栏在跑。
func OpenURL(url string) error {
	if err := loadFrameworks(); err != nil {
		return err
	}
	openURL(url)
	return nil
}
