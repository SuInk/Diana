// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build !darwin

package macmenubar

import "errors"

// Run 只在 macOS 上有菜单栏。
func Run(Options, func()) error { return errors.New("macmenubar: menu bar is only available on macOS") }

// SetConsoleLink 在其他平台上什么都不做。
func SetConsoleLink(func() string) {}

// SetStatus 在其他平台上什么都不做。
func SetStatus(string) {}

// OpenConsole 在其他平台上什么都不做。
func OpenConsole() {}

// Active 在其他平台上总是 false。
func Active() bool { return false }

// OpenURL 只在 macOS 上实现。
func OpenURL(string) error { return errors.New("macmenubar: only available on macOS") }
