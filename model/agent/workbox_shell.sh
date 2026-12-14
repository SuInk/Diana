# 仅保护模型直接调用的 rm，不替换系统命令或改变安装脚本的行为。
readonly DIANA_ROOT="$(pwd -P)"
rm() {
  /usr/bin/python3 -I - "$DIANA_ROOT" "$@" <<'PY'
import datetime, getopt, os, pathlib, sys

root = pathlib.Path(sys.argv[1])
trash = root / ".trash"
try:
    opts, names = getopt.gnu_getopt(sys.argv[2:], "frRv", ["force", "recursive", "verbose"])
except getopt.GetoptError as exc:
    sys.exit(f"rm: {exc}")
flags = {opt for opt, _ in opts}
force = bool(flags & {"-f", "--force"})
recursive = bool(flags & {"-r", "-R", "--recursive"})
if not names and not force:
    sys.exit("rm: 缺少文件名")

def recycle(name):
    # 只解析父目录，删软链接时保留链接目标。
    leaf = os.path.basename(name.rstrip("/"))
    if leaf in ("", ".", ".."):
        raise ValueError("不能删除根目录、. 或 ..")
    raw = pathlib.Path(name)
    src = raw.parent.resolve(strict=True) / leaf
    rel = src.relative_to(root)
    if not rel.parts or rel.parts[0] == ".trash" or (rel.parts[0] == "keep" and len(rel.parts) <= 2 and src.is_dir()):
        raise ValueError("不能删除工作区根目录、回收站或长期区根目录")
    src.lstat()
    if name.endswith("/") and (src.is_symlink() or not src.is_dir()):
        raise ValueError("非目录或软链接请去掉末尾的 /")
    if not src.is_symlink() and src.is_dir() and not recursive:
        raise ValueError("删除目录需要 -r")
    trash.mkdir(exist_ok=True)
    if trash.is_symlink():
        raise ValueError("回收站不能是软链接")
    stamp = datetime.datetime.now().strftime("%Y%m%d-%H%M%S")
    for i in range(1, 1001):
        bucket = trash / (stamp if i == 1 else f"{stamp}-{i}")
        try:
            bucket.mkdir()
        except FileExistsError:
            continue
        target = bucket / rel
        target.parent.mkdir(parents=True, exist_ok=True)
        src.rename(target)
        print(f"已移入回收站 {str(target.relative_to(root))!r}", file=sys.stderr)
        return
    raise ValueError("回收站同名条目过多")

failed = False
for name in names:
    try:
        recycle(name)
    except (OSError, ValueError, RuntimeError) as exc:
        if force and isinstance(exc, FileNotFoundError):
            continue
        print(f"rm: {name!r}: {exc}", file=sys.stderr)
        failed = True
sys.exit(int(failed))
PY
}
