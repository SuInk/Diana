// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 文件页给目录显示的大小。宿主机上是普通文件的字节数之和；容器里用 du，和会话磁盘上限
// 同一个算法，硬链接（包缓存与环境之间）不重复算。都不跟软链接。和列目录分开算，
// 编码仓库、包缓存这类目录要遍历上万个文件，不能让人等它算完才看到列表。

// boxDirSizesTimeout 是容器里算一次大小的上限；几 GB 的包缓存冷启动时要几十秒。
const boxDirSizesTimeout = 2 * time.Minute

// boxDirSizesBody 对 $p 下一层的每个真目录输出「字节\t名字」，以 NUL 结尾（名字里可能有
// 换行，du 会跟着输出成几行，只取第一行的数字）。经软链接指过去的目录不算。
const boxDirSizesBody = `for d in "$p"/* "$p"/.[!.]* "$p"/..?*; do
  [ -d "$d" ] && [ ! -L "$d" ] || continue
  size=$(du -sxk -- "$d" 2>/dev/null | head -n 1 | cut -f1)
  printf '%s\t%s\0' "$(( ${size:-0} * 1024 ))" "${d##*/}"
done`

const boxDirSizesScript = boxResolveScript + `[ -d "$p" ] || exit 5
` + boxDirSizesBody

func parseBoxDirSizes(out string) map[string]int64 {
	sizes := map[string]int64{}
	for _, record := range strings.Split(out, "\x00") {
		value, name, ok := strings.Cut(record, "\t")
		if !ok {
			continue
		}
		if size, err := strconv.ParseInt(value, 10, 64); err == nil {
			sizes[name] = size
		}
	}
	return sizes
}

func (s *hostFileStore) DirSizes(ctx context.Context, rel string) (map[string]int64, error) {
	base := filepath.Join(s.root, filepath.FromSlash(rel))
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		var total int64
		err := filepath.WalkDir(filepath.Join(base, entry.Name()), func(_ string, item fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil || !item.Type().IsRegular() {
				return nil
			}
			if info, err := item.Info(); err == nil {
				total += info.Size()
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		sizes[entry.Name()] = total
	}
	return sizes, nil
}

func (s *boxFileStore) DirSizes(ctx context.Context, rel string) (map[string]int64, error) {
	defer s.box.use()()
	if err := s.box.Ensure(ctx); err != nil {
		return nil, err
	}
	args := append(s.box.execArgs(false), "/bin/sh", "-c", boxDirSizesScript, "sh", s.abs(rel), s.box.Root())
	res := s.box.host.docker(ctx, dockerCall{args: args, timeout: boxDirSizesTimeout})
	if res.code != 0 {
		return nil, boxStoreError("统计大小", rel, res)
	}
	return parseBoxDirSizes(string(res.stdout)), nil
}

// BoxScopeSizes 返回每个会话范围目录占的字节数，按范围名索引。
func BoxScopeSizes(ctx context.Context) (map[string]int64, error) {
	docker, reason := boxRuntime()
	if reason != "" {
		return nil, boxErrorf("工作区容器不可用：%s", reason)
	}
	return sharedBoxContainer(docker).scopeSizes(ctx)
}

// scopeSizes 以 root 一次看完所有范围：范围目录是 0700、各归各的 uid，逐个以范围 uid 去看
// 要逐个 docker exec。脚本只读，不执行范围里的任何东西。
func (b *boxContainer) scopeSizes(ctx context.Context) (map[string]int64, error) {
	b.running.Add(1)
	b.lastUsed.Store(time.Now().UnixNano())
	defer func() {
		b.lastUsed.Store(time.Now().UnixNano())
		b.running.Add(-1)
	}()
	if ready, err := b.startExisting(ctx); err != nil || !ready {
		return map[string]int64{}, err
	}
	res := b.call(ctx, boxDirSizesTimeout, "exec", "--user", "0:0", b.container, "/bin/sh", "-c", "p=$1\n"+boxDirSizesBody, "sh", BoxWorkDir)
	if res.code != 0 {
		return nil, boxErrorf("工作区统计大小失败：%s", strings.TrimSpace(res.stderr))
	}
	return parseBoxDirSizes(string(res.stdout)), nil
}

// startExisting 让容器跑起来。已经在跑的直接用，不按配置核对重建：里面可能有重启前留下、
// 等着续跑接上的命令。停着时只有镜像和卷都在才拉起来，不为看一眼或清理去构建镜像。
func (b *boxContainer) startExisting(ctx context.Context) (bool, error) {
	b.lifecycle.Lock()
	defer b.lifecycle.Unlock()
	if b.inspect(ctx).running {
		return true, nil
	}
	if b.call(ctx, boxControlTimeout, "volume", "inspect", b.volume).code != 0 ||
		b.call(ctx, boxControlTimeout, "image", "inspect", "--format", "{{.Id}}", b.cfg.Image).code != 0 {
		return false, nil
	}
	return true, b.start(ctx)
}
