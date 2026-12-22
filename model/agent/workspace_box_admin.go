// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 文件页对工作区容器的删除。操作的是管理员，和 TrashWorkspacePath 一样不套凭据名单和
// 「只能动本机器人长期区」。

// boxFixedDirs 是范围目录里的固定子目录（见 boxScopeSkeletonScript）：目录骨架只在容器
// 启动后建一次，挪走 .home 之后命令会没有 HOME。里面的东西可以单独删。
var boxFixedDirs = map[string]bool{boxHomeDir: true, boxOutputDir: true, boxTmpDir: true}

// TrashBoxPath 把范围目录里的一项挪进这个范围自己的回收站，返回它在回收站里的位置。
func TrashBoxPath(ctx context.Context, store FileStore, rel string, now time.Time) (string, error) {
	clean := path.Clean(filepath.ToSlash(strings.TrimSpace(rel)))
	if clean == "." || !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", fmt.Errorf("%w（%s）", ErrWorkspacePath, strings.TrimSpace(rel))
	}
	if isTrashPath(clean) {
		return "", errTrashPath(clean)
	}
	if boxFixedDirs[clean] || clean == WorkspaceKeepDir || path.Dir(clean) == WorkspaceKeepDir {
		if info, err := store.Lstat(ctx, clean); err == nil && info.IsDir() {
			return "", fmt.Errorf("%s 是工作区的固定目录，不能整个删除；里面的东西可以单独删", clean)
		}
	}
	trashRel, _, err := moveToTrash(ctx, store, clean, now)
	return trashRel, err
}

// ResetBoxScope 停掉一个会话范围的进程并永久清空它的目录，和那个会话里的 sh_reset 一样。
func ResetBoxScope(ctx context.Context, scope string) error {
	store, err := BoxScopeFileStore(scope)
	if err != nil {
		return err
	}
	box := store.(*boxFileStore).box
	defer box.use()()
	return box.Reset(ctx)
}

// boxEmptyTrashScript：$1 范围目录、$2 回收站目录名。输出删掉的文件数和腾出的 KiB。
// 先补上自己的读写权限，免得命令留下的 0000 目录删不掉。
const boxEmptyTrashScript = `t="$1/$2"
[ -d "$t" ] && [ ! -L "$t" ] || { echo "0 0"; exit 0; }
chmod -R u+rwX -- "$t" 2>/dev/null
files=$(find "$t" -type f -print0 | tr -dc '\0' | wc -c)
before=$(du -sxk -- "$t" | cut -f1)
find "$t" -mindepth 1 -delete || exit 1
after=$(du -sxk -- "$t" | cut -f1)
echo "$files $(( before - after ))"`

func (s *hostFileStore) EmptyTrash(context.Context) (int, int64, error) {
	return EmptyWorkspaceTrash(s.root)
}

func (s *boxFileStore) EmptyTrash(ctx context.Context) (int, int64, error) {
	defer s.box.use()()
	if err := s.box.Ensure(ctx); err != nil {
		return 0, 0, err
	}
	args := append(s.box.execArgs(false), "/bin/sh", "-c", boxEmptyTrashScript, "sh", s.box.Root(), WorkspaceTrashDir)
	res := s.box.host.docker(ctx, dockerCall{args: args, timeout: boxDirSizesTimeout})
	if res.code != 0 {
		return 0, 0, boxErrorf("工作区清空回收站失败：%s", strings.TrimSpace(res.stderr))
	}
	fields := strings.Fields(string(res.stdout))
	if len(fields) != 2 {
		return 0, 0, boxErrorf("工作区清空回收站的结果格式不对：%q", string(res.stdout))
	}
	files, _ := strconv.Atoi(fields[0])
	freed, _ := strconv.ParseInt(fields[1], 10, 64)
	return files, freed << 10, nil
}
