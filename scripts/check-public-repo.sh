#!/usr/bin/env bash
# Copyright (c) 2025-now SuInk.
# Licensed under the Limited Redistribution License in the repository root.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# 默认扫全部已跟踪文件（CI 用）。--staged 只扫暂存区里新增或改动的文件，给 pre-commit 用。
staged=false
staged_files=""
grep_source=()
if [[ "${1:-}" == "--staged" ]]; then
	staged=true
	grep_source=(--cached)
	staged_files="$(git diff --cached --name-only --diff-filter=ACMR)"
	if [[ -z "$staged_files" ]]; then
		exit 0
	fi
fi

# only_staged 把 git grep 的「文件:行号:内容」输出收窄到本次暂存的文件。
only_staged() {
	if [[ "$staged" != "true" ]]; then
		cat
		return
	fi
	awk -F: 'NR == FNR { keep[$0] = 1; next } ($1 in keep)' <(printf '%s\n' "$staged_files") -
}

failed=false

# report_matches <label> <pattern> <allow-pattern> <pathspec...>
# allow-pattern 为空表示不做例外过滤；用于放行确实需要写死的公共路径。
report_matches() {
	local label="$1"
	local pattern="$2"
	local allow="$3"
	shift 3
	local matches
	matches="$(git grep ${grep_source[@]+"${grep_source[@]}"} -nI -E "$pattern" -- "$@" 2>/dev/null | only_staged || true)"
	if [[ -n "$matches" && -n "$allow" ]]; then
		matches="$(printf '%s\n' "$matches" | grep -vE "$allow" || true)"
	fi
	if [[ -n "$matches" ]]; then
		printf 'public-repo audit: %s\n%s\n' "$label" "$matches" >&2
		failed=true
	fi
}

# Linuxbrew 固定装在 /home/linuxbrew，是发行版级别的公共路径而不是某个人的家目录。
report_matches \
	"absolute user home path found" \
	'(/Users/[A-Za-z0-9._-]+|/home/[A-Za-z0-9._-]+|[A-Za-z]:\\Users\\[A-Za-z0-9._-]+)' \
	'/home/linuxbrew/\.linuxbrew' \
	. ':!scripts/check-public-repo.sh'

report_matches \
	"credential-like value found" \
	'(sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,}|gh[pousr]_[A-Za-z0-9]{20,}|-----BEGIN (RSA |EC |OPENSSH )?PRIVATE KEY-----|https?://[^/@[:space:]]+:[^/@[:space:]]+@)' \
	'://(user|USER):(pass|password|secret)@' \
	. ':!scripts/check-public-repo.sh'

# 100200xxx 是 demo 数据约定的演示号段，123456789/12345678/87654321 是顺序占位，
# 都不是真实账号，放行它们，规则继续盯真实长度的号码。
report_matches \
	"long QQ identity found; use synthetic five-digit fixture ranges" \
	'((SelfID|UserID|GroupID|OperatorID|OwnerID|BotQQ):[[:space:]]*"[0-9]{8,12}"|"(self_id|user_id|group_id|operator_id|owner_id|uin)"[[:space:]]*:[[:space:]]*"?[0-9]{8,12}|(CQ:at,qq=|QQBOT_QQ[^0-9]*)[0-9]{8,12})' \
	'"?(100200[0-9]{3}|12345678(90?)?|987654321?|87654321|700000001)"?' \
	'*.go' '*.js' '*.ts' '*.vue' '*.md' '*.yml' '*.yaml'

# 合成号约定：100200 开头的演示号段（含 Telegram 的 -100100200… 群号）、顺序或重复数字占位。
synthetic_ids='(100200[0-9]*|1002009[0-9]*|100100200[0-9]*|12345678(90?)?|123456789|987654321?|87654321|100123456|[0-9]*(0{5,}|1{6,}|9{6,})[0-9]*)'

# 字段名之外，测试里也常把账号直接写成引号里的参数（runTurn("…", "昵称")、GroupID 变量）。
# 只看同一行出现账号语境词的，消息 ID、歌曲 ID、时间戳这类长数字不在此列。
report_matches \
	"quoted long account id found in an account context; use synthetic 100200xxx ids" \
	'(([Uu]ser|[Gg]roup|[Ss]ender|[Oo]wner|[Ss]elf|[Oo]perator|[Cc]hat|[Aa]ccount|[Bb]ot|qq|QQ|uin|runTurn)[^"]{0,40}"-?[1-9][0-9]{8,12}"|"-?[1-9][0-9]{8,12}"[^"]{0,6}"[^"]*(昵称|群友|群名片))' \
	"\"-?${synthetic_ids}\"" \
	'*.go' '*.js' '*.mjs' '*.ts' '*.vue' '*.md'

# 按群号命名的本地目录（data/group-<群号>、导出文件名）和 Telegram 超级群号（-100 + 10 位）。
report_matches \
	"group directory or Telegram supergroup id found; use synthetic ids" \
	'(group-[1-9][0-9]{6,}|-100[1-9][0-9]{9}([^0-9]|$))' \
	"(group-|-)${synthetic_ids}([^0-9]|$)" \
	. ':!scripts/check-public-repo.sh' ':!resources'

# 真实群友昵称没法用规则认出来。维护者可以在本地放一份不入库的名单（每行一个昵称，
# # 开头为注释），默认路径 .public-repo-denylist.txt（已在 .gitignore），也可用
# DIANA_PUBLIC_REPO_DENYLIST 指到别处；文件不存在就跳过，CI 上不会有这份名单。
denylist="${DIANA_PUBLIC_REPO_DENYLIST:-$ROOT/.public-repo-denylist.txt}"
if [[ -f "$denylist" ]]; then
	denylist_patterns="$(grep -vE '^[[:space:]]*(#|$)' "$denylist" || true)"
	if [[ -n "$denylist_patterns" ]]; then
		denied="$(git grep ${grep_source[@]+"${grep_source[@]}"} -nI -F -f <(printf '%s\n' "$denylist_patterns") -- . ':!resources' 2>/dev/null | only_staged || true)"
		if [[ -n "$denied" ]]; then
			printf 'public-repo audit: name from local denylist found\n%s\n' "$denied" >&2
			failed=true
		fi
	fi
fi

if [[ "$staged" == "true" ]]; then
	candidate_files="$staged_files"
else
	candidate_files="$(git ls-files)"
fi
tracked_runtime_files="$(printf '%s\n' "$candidate_files" | grep -E '(^|/)(runtime\.env|\.env|.*\.(db|sqlite|sqlite3)(-(shm|wal))?|.*\.log|cookies[^/]*\.txt)$' | grep -vE '(^|/)\.env\.example$' || true)"
if [[ -n "$tracked_runtime_files" ]]; then
	printf 'public-repo audit: tracked runtime or credential files found\n%s\n' "$tracked_runtime_files" >&2
	failed=true
fi

if [[ "$failed" == "true" ]]; then
	exit 1
fi

echo "public-repo audit passed"
