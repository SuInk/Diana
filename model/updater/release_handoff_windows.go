// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build windows

package updater

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func lockReleaseApplyFile(file *os.File) error {
	overlapped := windows.Overlapped{}
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errReleaseApplyLocked
	}
	return err
}

func unlockReleaseApplyFile(file *os.File) error {
	overlapped := windows.Overlapped{}
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, &overlapped)
}
