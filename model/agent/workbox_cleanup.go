// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// 工作区容器的清理。所有脚本都以范围 uid 运行，碰不到别的范围。
//
// 包缓存（uv、pip、npm、rattler）落在范围目录里、计入磁盘上限，又只增不减：12-22 有个
// 会话就是被它顶满的，而超限后每条命令都先被拒绝，连删文件的命令也跑不了。所以拒绝之前
// 先清一次可以重新下载的缓存。装好的包、虚拟环境和项目目录不动。

// boxReclaimFuncs 是命令和写入脚本共用的函数。镜像里 UV_LINK_MODE=copy，虚拟环境不和
// uv 缓存共用文件，删缓存不影响装好的包。
//
// 有命令在跑时不清：uv run --with 的临时环境就在缓存里。判断看两处：/tmp/.run-* 里还活着
// 的命令，以及这个 uid 名下除文件工具以外的进程（命令留下的后台进程）。
//
// 锁挡住「刚判断完没有命令在跑，另一条命令就开始用缓存」：命令从检查占用到写下
// /tmp/.run-* 都持锁，清缓存也要持锁。用 flock，进程被杀时锁自动释放。
const boxReclaimFuncs = `box_used() { du -sxk "$1" 2>/dev/null | cut -f1; }
box_lock() {
  l="$1/` + boxOutputDir + `/.lock"
  ( : >> "$l" ) 2>/dev/null || return 1
  exec 9>> "$l"
  flock -w 30 9
}
box_busy() {
  for f in /tmp/.run-*; do
    [ -O "$f" ] && kill -0 "$(cat "$f" 2>/dev/null)" 2>/dev/null && return 0
  done
  ps -u "$(id -u)" -o comm= 2>/dev/null | grep -qvxE 'sh|ps|grep|id|du|cut|flock|sleep|cat|tar|find|head|tail|stat|wc|ls|mkdir|rm|mv|dirname|basename|realpath'
}
# 上级目录被换成软链接时不清：顺着它会删到项目里去。
box_drop_caches() {
  h="$1/` + boxHomeDir + `"
  [ -L "$h" ] && return 0
  for c in .cache/uv .cache/pip .cache/rattler .npm/_cacache; do
    [ -L "$h/${c%/*}" ] || rm -rf -- "$h/$c"
  done 2>/dev/null
}
# box_measure <范围目录> <还要写多少 KiB> <上限 KiB>：把占用写进 $used。超限、持有锁
# （$locked=1）且没有命令在跑时，先清包缓存再量一次。
box_measure() {
  used=$(box_used "$1")
  if [ $(( ${used:-0} + $2 )) -ge "$3" ] && [ "$locked" = 1 ] && ! box_busy; then
    box_drop_caches "$1"
    used=$(box_used "$1")
  fi
}
# box_measure_write 给写入用：没超限就不必等锁。
box_measure_write() {
  locked=0
  box_measure "$@"
  if [ $(( ${used:-0} + $2 )) -ge "$3" ] && box_lock "$1"; then
    locked=1
    box_measure "$@"
    exec 9>&-
  fi
}
`

// boxLargestScript 列出范围目录顶层占用最大的几项，每行「KiB<TAB>名字」。
const boxLargestScript = `cd "$1" || exit 1
du -sxk -- * .[!.]* 2>/dev/null | sort -rn | head -n 5`

// largest 给超限说明用；读不出来就不列，不影响说明本身。
func (b *WorkBox) largest(ctx context.Context) []string {
	res := b.host.call(ctx, boxControlTimeout, append(b.execArgs(false), "/bin/sh", "-c", boxLargestScript, "sh", b.Root())...)
	if res.code != 0 {
		return nil
	}
	return parseBoxLargest(string(res.stdout))
}

func parseBoxLargest(out string) []string {
	var items []string
	for _, line := range strings.Split(out, "\n") {
		size, name, ok := strings.Cut(line, "\t")
		kib, err := strconv.ParseInt(size, 10, 64)
		if !ok || err != nil || kib < 1024 {
			continue
		}
		switch name {
		case boxHomeDir:
			name += "（装好的包和缓存）"
		case WorkspaceTrashDir:
			name += "（回收站）"
		case WorkspaceKeepDir:
			name += "（长期区）"
		}
		items = append(items, name+" "+FormatBoxBytes(kib<<10))
	}
	return items
}

// BoxCleanTarget 是主人能单独清的部分。
type BoxCleanTarget string

const (
	BoxCleanCache BoxCleanTarget = "cache"
	BoxCleanTrash BoxCleanTarget = "trash"
)

const (
	boxCleanCacheScript = boxReclaimFuncs + `before=$(box_used "$1")
box_drop_caches "$1"
printf '%s %s' "${before:-0}" "$(box_used "$1")"`

	boxCleanTrashScript = boxReclaimFuncs + `before=$(box_used "$1")
t="$1/` + WorkspaceTrashDir + `"
[ -L "$t" ] || chmod -R u+rwX -- "$t" 2>/dev/null
rm -rf -- "$t" || exit 1
printf '%s %s' "${before:-0}" "$(box_used "$1")"`
)

// Clean 只清包缓存或回收站，返回腾出的字节数。清缓存会先停掉本会话的命令：正在跑的安装
// 或 uv run 还在用它。别的文件不动。
func (b *WorkBox) Clean(ctx context.Context, target BoxCleanTarget) (int64, error) {
	script := ""
	switch target {
	case BoxCleanCache:
		script = boxCleanCacheScript
	case BoxCleanTrash:
		script = boxCleanTrashScript
	default:
		return 0, boxErrorf("只能清 cache 或 trash")
	}
	defer b.use()()
	if err := b.Ensure(ctx); err != nil {
		return 0, err
	}
	if target == BoxCleanCache {
		_ = b.host.call(ctx, boxControlTimeout, b.boxScopeKillArgs()...)
	}
	res := b.host.call(ctx, 2*boxControlTimeout, append(b.execArgs(false), "/bin/sh", "-c", script, "sh", b.Root())...)
	freed, err := parseBoxFreed(res)
	if err != nil {
		return 0, boxErrorf("工作区清理失败：%v", err)
	}
	return freed, nil
}

// parseBoxFreed 读「清理前 KiB 清理后 KiB」。没有输出表示范围目录不存在。
func parseBoxFreed(res dockerResult) (int64, error) {
	out := strings.TrimSpace(string(res.stdout))
	if res.code != 0 {
		return 0, fmt.Errorf("退出码 %d %s", res.code, strings.TrimSpace(res.stderr))
	}
	if out == "" {
		return 0, nil
	}
	var before, after int64
	if _, err := fmt.Sscanf(out, "%d %d", &before, &after); err != nil {
		return 0, err
	}
	return max(before-after, 0) << 10, nil
}

// boxAgedCleanupScript：$1 范围目录，$2–$5 是 tmp、downloads、outputs、回收站的 find
// -cmin 条件。看 ctime 不看 mtime：解压和 git 会保留或改写 mtime，刚解开的旧归档按 mtime
// 会被当成过期。回收站每次删除是一个目录，它的 ctime 就是删除时间。keep/ 和其他目录不碰，
// 分区被换成软链接时也不跟进去。
//
// 删了找不回来，两种情况宁可不删：
//   - 会话里还有别的进程（命令、留在后台的服务）：整个会话这一轮跳过，不去猜它在用哪些
//     文件。每次 docker exec 自成一个 session，不在本 session 的就是别人。拿着命令开始前
//     也要拿的锁，查完之后新命令不会插进来。
//   - 分区下的某一项里有项目标志（.git、package.json、pyproject.toml 等）：整项跳过，
//     只删其中的旧文件会把项目弄坏。标志直接放在分区根上时整个分区跳过。
const boxAgedCleanupScript = boxReclaimFuncs + `cd "$1" 2>/dev/null || exit 0
box_lock "$1" || exit 0
me=$(ps -o sid= -p $$ | tr -d ' ')
[ -n "$me" ] || exit 0
box_busy && exit 0
ps -u "$(id -u)" -o sid= | tr -d ' ' | grep -qvxF "$me" && exit 0
before=$(box_used "$1")
is_project() {
  d=$1; shift
  [ -n "$(find "$d" "$@" \( -name .git -o -name .hg -o -name .svn -o -name package.json -o -name pyproject.toml \
    -o -name requirements.txt -o -name setup.py -o -name pyvenv.cfg -o -name go.mod -o -name Cargo.toml -o -name pom.xml \
    -o -name 'build.gradle*' -o -name composer.json -o -name Gemfile -o -name CMakeLists.txt -o -name Makefile \
    -o -name Dockerfile -o -name '*.sln' -o -name '*.csproj' \) -print 2>/dev/null | head -n 1)" ]
}
prune() {
  [ -d "$1" ] && [ ! -L "$1" ] || return 0
  is_project "$1" -mindepth 1 -maxdepth 1 && return 0
  for e in "$1"/* "$1"/.[!.]* "$1"/..?*; do
    [ -e "$e" ] || [ -L "$e" ] || continue
    if [ -d "$e" ] && [ ! -L "$e" ]; then
      is_project "$e" && continue
    fi
    find "$e" ! -type d -cmin "$2" -delete
    find "$e" -depth -type d -empty -cmin "$2" -delete
  done
}
{
  prune ` + WorkspaceTmpDir + ` "$2"
  prune ` + WorkspaceDownloadsDir + ` "$3"
  prune ` + WorkspaceOutputsDir + ` "$4"
  if [ -d ` + WorkspaceTrashDir + ` ] && [ ! -L ` + WorkspaceTrashDir + ` ]; then
    find ` + WorkspaceTrashDir + ` -mindepth 1 -maxdepth 1 -cmin "$5" -exec rm -rf -- {} +
  fi
} 2>/dev/null
printf '%s %s' "${before:-0}" "$(box_used "$1")"`

// BoxCleanupReport 是一次容器工作区定期清理的结果。
type BoxCleanupReport struct {
	// Scopes 是真的腾出空间的会话数。
	Scopes     int   `json:"scopes"`
	FreedBytes int64 `json:"freed_bytes"`
}

// CleanupBoxScopes 按宿主工作目录同一套保留时长，清所有会话在容器里的 tmp、downloads、
// outputs 和回收站。Docker 不可用、还没有会话用过工作区时什么也不做。
func CleanupBoxScopes(ctx context.Context, policy WorkspaceCleanupPolicy) (BoxCleanupReport, error) {
	docker, reason := boxRuntime()
	if reason != "" {
		return BoxCleanupReport{}, nil
	}
	scopes, err := BoxScopes()
	if err != nil || len(scopes) == 0 {
		return BoxCleanupReport{}, err
	}
	return sharedBoxContainer(docker).cleanupScopes(ctx, scopes, policy.withDefaults())
}

func (b *boxContainer) cleanupScopes(ctx context.Context, scopes []BoxScope, policy WorkspaceCleanupPolicy) (BoxCleanupReport, error) {
	var report BoxCleanupReport
	b.running.Add(1)
	b.lastUsed.Store(time.Now().UnixNano())
	defer func() {
		b.lastUsed.Store(time.Now().UnixNano())
		b.running.Add(-1)
	}()
	if ready, err := b.startExisting(ctx); err != nil || !ready {
		return report, err
	}
	older := func(age time.Duration) string { return "+" + strconv.Itoa(int(age/time.Minute)) }
	var errs []error
	for _, scope := range scopes {
		if ctx.Err() != nil {
			return report, errors.Join(append(errs, ctx.Err())...)
		}
		user := strconv.Itoa(scope.UID)
		res := b.call(ctx, 5*boxControlTimeout, "exec", "--user", user+":"+user, b.container, "/bin/sh", "-c", boxAgedCleanupScript, "sh",
			BoxWorkDir+"/"+scope.Scope, older(policy.TmpMaxAge), older(policy.DownloadsMaxAge), older(policy.OutputsMaxAge), older(policy.TrashMaxAge))
		freed, err := parseBoxFreed(res)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", scope.Scope, err))
			continue
		}
		if freed > 0 {
			report.Scopes++
			report.FreedBytes += freed
		}
	}
	return report, errors.Join(errs...)
}
