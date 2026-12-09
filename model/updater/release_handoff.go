// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package updater

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// 交接期间的跨进程协调。
//
// 旧进程把安装交给助手后就退出，被 launchd/systemd 托管时管理器立刻用「还没
// 换的旧程序」把服务拉起来；助手这时还在备份数据库（几 GB 的库要一两分钟）。
// 新拉起的进程看不到待安装记录（交接时已删），又比最新版旧，于是重新下载同一
// 个版本——下载前清理暂存目录，把助手正在用的那份删掉，再起第二个助手。两个
// 助手一个装上、一个找不到程序后回滚，回滚还会把数据库换回旧快照，最后
// last-update.json 记成 rolled_back。
//
// 这里用两样东西挡住：
//   - 交接标记 handoff.json：旧进程起助手前写下，助手结束时删。新进程看到它
//     就知道有一次安装正在进行，不下载、不安装、不清暂存目录。
//   - 安装锁 apply.lock：助手全程持有的操作系统文件锁，进程一死自动释放。同一
//     时刻只有一个助手能真正动文件；标记还在但锁没人持有、又过了启动宽限期，
//     说明助手已经死了，标记作废。
const (
	releaseHandoffFile   = "handoff.json"
	releaseApplyLockFile = "apply.lock"
	// 旧进程写下标记到助手拿到锁之间的宽限期。助手是 detach 出去的新进程，
	// 机器很忙时启动也可能慢，宁可多等一会儿，也不能把正在启动的助手当成死了。
	releaseHandoffStartGrace = 2 * time.Minute
)

// 助手抢锁时的等待上限：新进程查状态时会短暂地试一下锁，撞上了稍等即可；
// 真有另一个助手在装，它会持有好几分钟，等不到就放弃。测试里会调短。
var releaseApplyLockWait = 5 * time.Second

// errReleaseApplyLocked 表示另一个进程正持有安装锁。
var errReleaseApplyLocked = errors.New("updater: another release update helper is running")

type releaseHandoff struct {
	Schema        int       `json:"schema"`
	TargetVersion string    `json:"target_version"`
	WorkRoot      string    `json:"work_root"`
	ParentPID     int       `json:"parent_pid"`
	At            time.Time `json:"at"`
}

func releaseHandoffPath(updatesRoot string) string {
	return filepath.Join(updatesRoot, releaseHandoffFile)
}

func readReleaseHandoff(updatesRoot string) (releaseHandoff, bool) {
	var handoff releaseHandoff
	file, err := os.Open(releaseHandoffPath(updatesRoot))
	if err != nil {
		return handoff, false
	}
	defer file.Close()
	if err := json.NewDecoder(io.LimitReader(file, maxChecksumBytes)).Decode(&handoff); err != nil || handoff.Schema != 1 {
		return releaseHandoff{}, false
	}
	return handoff, true
}

// activeReleaseHandoff 判断是否有一次安装交接正在进行。标记在、且助手持有锁
// 或者还在启动宽限期内，才算在进行；否则标记是死掉的助手留下的，顺手删掉。
// 标记文件读不懂时也按作废处理：不能让一个坏文件把自动更新永久卡住。
func activeReleaseHandoff(updatesRoot string, now time.Time) (releaseHandoff, bool) {
	path := releaseHandoffPath(updatesRoot)
	if _, err := os.Stat(path); err != nil {
		return releaseHandoff{}, false
	}
	handoff, ok := readReleaseHandoff(updatesRoot)
	if releaseApplyLockHeld(updatesRoot) {
		return handoff, true
	}
	if ok && now.Sub(handoff.At) < releaseHandoffStartGrace {
		return handoff, true
	}
	_ = os.Remove(path)
	return releaseHandoff{}, false
}

// releaseApplyLockHeld 试探安装锁是否被别的进程持有；试探拿到锁就立刻放掉。
func releaseApplyLockHeld(updatesRoot string) bool {
	lock, err := tryReleaseApplyLock(updatesRoot)
	if err != nil {
		return errors.Is(err, errReleaseApplyLocked)
	}
	lock.release()
	return false
}

type releaseApplyLock struct {
	file *os.File
}

func tryReleaseApplyLock(updatesRoot string) (*releaseApplyLock, error) {
	if err := os.MkdirAll(updatesRoot, 0o700); err != nil {
		return nil, err
	}
	// 锁文件只建不删：删了再建，两个进程会各锁一个 inode。
	file, err := os.OpenFile(filepath.Join(updatesRoot, releaseApplyLockFile), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockReleaseApplyFile(file); err != nil {
		_ = file.Close()
		return nil, err
	}
	return &releaseApplyLock{file: file}, nil
}

// acquireReleaseApplyLock 在 wait 之内反复尝试拿锁。
func acquireReleaseApplyLock(updatesRoot string, wait time.Duration) (*releaseApplyLock, error) {
	deadline := time.Now().Add(wait)
	for {
		lock, err := tryReleaseApplyLock(updatesRoot)
		if err == nil || !errors.Is(err, errReleaseApplyLocked) || !time.Now().Before(deadline) {
			return lock, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (l *releaseApplyLock) release() {
	if l == nil || l.file == nil {
		return
	}
	_ = unlockReleaseApplyFile(l.file)
	_ = l.file.Close()
	l.file = nil
}

// beginReleaseHandoff 在起助手之前写下交接标记。已有交接在进行时拒绝。
func beginReleaseHandoff(plan releaseApplyPlan, now time.Time) error {
	updatesRoot := plan.updatesDir()
	if _, active := activeReleaseHandoff(updatesRoot, now); active {
		return ErrUpdateInProgress
	}
	handoff := releaseHandoff{Schema: 1, TargetVersion: plan.TargetVersion, WorkRoot: plan.WorkRoot, ParentPID: plan.ParentPID, At: now}
	if err := writePrivateJSON(releaseHandoffPath(updatesRoot), handoff); err != nil {
		return fmt.Errorf("record update handoff: %w", err)
	}
	return nil
}

// finishReleaseHandoff 由助手在结束时调用，只删属于自己这次的标记。
func finishReleaseHandoff(plan releaseApplyPlan) {
	updatesRoot := plan.updatesDir()
	if handoff, ok := readReleaseHandoff(updatesRoot); ok && handoff.WorkRoot != plan.WorkRoot {
		return
	}
	_ = os.Remove(releaseHandoffPath(updatesRoot))
}
