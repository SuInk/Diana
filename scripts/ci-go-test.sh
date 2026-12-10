#!/usr/bin/env bash
# CI 专用的全仓库 Go 测试入口（本地请用 scripts/test-serial.sh，它负责全机排队）。
#
# go test 包内用例默认串行，model/assistant 五千多条用例单包就要五分钟左右，
# 比其余所有包加起来还长，整个 Go Test 任务都在等它。它的用例大多在等计时器和
# 子进程，CPU 只用到四分之一，所以这里把它编成一个测试二进制，按用例名轮流分成
# 几份，各起一个进程同时跑；其余包照常 go test，和这几份并行。
#
# 每个进程各走一遍 TestMain（各自的临时工作目录、数据库路径），进程之间不共享
# 包级状态，和 go test 跑单包时的隔离一致。分片数用 DIANA_ASSISTANT_SHARDS 调。
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

shards="${DIANA_ASSISTANT_SHARDS:-4}"
sharded_pkg="github.com/SuInk/diana/model/assistant"
sharded_dir="model/assistant"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

others=()
while IFS= read -r pkg; do
	[ "$pkg" != "$sharded_pkg" ] && others+=("$pkg")
done < <(go list ./...)

# 先把要分片的包编好，再和其余包一起开跑，免得两边抢着编译把分片的起跑拖后。
go test -c -o "$work/sharded.test" "./$sharded_dir"

go test "${others[@]}" >"$work/others.log" 2>&1 &
others_pid=$!

# go test 在包目录下运行测试二进制，用例里的 testdata 相对路径依赖这一点。
# -test.list 列出顶层的 Test/Fuzz/Example/Benchmark；Benchmark 本来就不跑，滤掉。
(cd "$sharded_dir" && "$work/sharded.test" -test.list '.*') | grep -E '^(Test|Fuzz|Example)' >"$work/names"
total="$(wc -l <"$work/names" | tr -d ' ')"
if [ "$total" -eq 0 ]; then
	echo "没有列出 $sharded_pkg 的用例，-test.list 可能失败了" >&2
	exit 1
fi

pids=()
for ((i = 0; i < shards; i++)); do
	awk -v n="$shards" -v i="$i" 'NR % n == i' "$work/names" >"$work/shard-$i"
	pattern="^($(paste -sd'|' "$work/shard-$i"))\$"
	(
		cd "$sharded_dir"
		started=$SECONDS
		code=0
		"$work/sharded.test" -test.run "$pattern" -test.timeout 20m || code=$?
		echo "用时 $((SECONDS - started))s"
		exit "$code"
	) >"$work/shard-$i.log" 2>&1 &
	pids+=($!)
done

status=0
for ((i = 0; i < shards; i++)); do
	title="$sharded_pkg 分片 $((i + 1))/$shards（$(wc -l <"$work/shard-$i" | tr -d ' ') 个用例）"
	if wait "${pids[$i]}"; then
		# 通过的分片折叠起来；失败的直接摊开，不用再点开找。
		echo "::group::ok $title"
		cat "$work/shard-$i.log"
		echo "::endgroup::"
	else
		status=1
		echo "FAIL $title"
		cat "$work/shard-$i.log"
	fi
done

if wait "$others_pid"; then :; else status=1; fi
cat "$work/others.log"

if [ "$status" -ne 0 ]; then
	echo "Go 测试失败，见上面各分片和其余包的输出" >&2
fi
exit "$status"
