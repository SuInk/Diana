#!/usr/bin/env bash
# Copyright (c) 2025-now SuInk.
# Licensed under the Limited Redistribution License in the repository root.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="${DIANA_UPDATE_ROOT:-$(cd "$SCRIPT_DIR/.." && pwd)}"
TARGET_COMMIT="${DIANA_UPDATE_TARGET_COMMIT:-$(git -C "$ROOT" rev-parse HEAD)}"
BUILD_VERSION="${DIANA_BUILD_VERSION:-}"
RUNNING_EXECUTABLE="${DIANA_RUNNING_EXECUTABLE:-}"
GO_BIN="${GO:-go}"
NPM_BIN="${NPM:-npm}"

if ! git -C "$ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
	echo "Update root is not a Git checkout: $ROOT" >&2
	exit 1
fi
if [[ ! -f "$ROOT/frontend/package-lock.json" ]]; then
	echo "frontend-next lockfile is missing from update root." >&2
	exit 1
fi
if [[ -z "$BUILD_VERSION" ]]; then
	BUILD_VERSION="$(git -C "$ROOT" describe --tags --exact-match "$TARGET_COMMIT" 2>/dev/null || true)"
fi
if [[ -z "$BUILD_VERSION" ]]; then
	BUILD_VERSION="dev"
fi
if [[ "$BUILD_VERSION" != "dev" && ! "$BUILD_VERSION" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([+-][0-9A-Za-z.-]+)?$ ]]; then
	echo "DIANA_BUILD_VERSION must be dev or a semantic version such as v0.8.7: $BUILD_VERSION" >&2
	exit 1
fi

TARGET_APP=""
TARGET_EXECUTABLE="${DIANA_APP_EXECUTABLE:-$RUNNING_EXECUTABLE}"
if [[ "$TARGET_EXECUTABLE" == */Contents/MacOS/diana ]]; then
	TARGET_APP="${TARGET_EXECUTABLE%/Contents/MacOS/diana}"
elif [[ "$TARGET_EXECUTABLE" == */Contents/MacOS/diana-webui ]]; then
	TARGET_APP="${TARGET_EXECUTABLE%/Contents/MacOS/diana-webui}"
fi
if [[ -z "$TARGET_EXECUTABLE" || "$TARGET_EXECUTABLE" == *"/go-build"* ]]; then
	TARGET_EXECUTABLE="$ROOT/dist/diana"
	TARGET_APP=""
fi

STAGED_APP=""
STAGED_EXECUTABLE=""

cleanup() {
	[[ -z "$STAGED_APP" || ! -e "$STAGED_APP" ]] || rm -rf "$STAGED_APP"
	[[ -z "$STAGED_EXECUTABLE" || ! -e "$STAGED_EXECUTABLE" ]] || rm -f "$STAGED_EXECUTABLE"
}
trap cleanup EXIT

# 前端编进程序：先构建到 frontend/dist，下面的构建步骤把它复制进 cmd/diana/webdist。
echo "Installing frontend-next dependencies..."
(
	cd "$ROOT/frontend"
	"$NPM_BIN" ci
	./node_modules/.bin/vue-tsc -b
	./node_modules/.bin/vite build --outDir "$ROOT/frontend/dist" --emptyOutDir
)

echo "Building Diana at $TARGET_COMMIT (version $BUILD_VERSION)..."
if [[ -n "$TARGET_APP" ]]; then
	APP_PARENT="$(dirname "$TARGET_APP")"
	APP_NAME="$(basename "$TARGET_APP")"
	mkdir -p "$APP_PARENT"
	STAGED_APP="$APP_PARENT/.${APP_NAME%.app}.update.$$.app"
	DIANA_BUILD_VERSION="$BUILD_VERSION" GO="$GO_BIN" \
		"$ROOT/scripts/build-local-mac.sh" "$STAGED_APP"
else
	EXECUTABLE_PARENT="$(dirname "$TARGET_EXECUTABLE")"
	mkdir -p "$EXECUTABLE_PARENT"
	STAGED_EXECUTABLE="$EXECUTABLE_PARENT/.$(basename "$TARGET_EXECUTABLE").update.$$"
	if [[ "$(uname -s)" == "Darwin" ]]; then
		DIANA_BUILD_VERSION="$BUILD_VERSION" GO="$GO_BIN" \
			"$ROOT/scripts/build-local-mac.sh" "$STAGED_EXECUTABLE"
	else
		(
			cd "$ROOT"
			sh "$SCRIPT_DIR/embed-frontend.sh" "$ROOT"
			"$GO_BIN" build -trimpath -ldflags "-X main.buildVersion=$BUILD_VERSION" -o "$STAGED_EXECUTABLE" ./cmd/diana
		)
	fi
fi

APP_BACKUP=""
EXECUTABLE_BACKUP=""
app_swapped=false
executable_swapped=false

rollback() {
	status=$?
	trap - ERR
	set +e
	if [[ "$app_swapped" == "true" ]]; then
		rm -rf "$TARGET_APP"
		[[ -z "$APP_BACKUP" || ! -e "$APP_BACKUP" ]] || mv "$APP_BACKUP" "$TARGET_APP"
	fi
	if [[ "$executable_swapped" == "true" ]]; then
		rm -f "$TARGET_EXECUTABLE"
		[[ -z "$EXECUTABLE_BACKUP" || ! -e "$EXECUTABLE_BACKUP" ]] || mv "$EXECUTABLE_BACKUP" "$TARGET_EXECUTABLE"
	fi
	exit "$status"
}
trap rollback ERR

if [[ -n "$TARGET_APP" ]]; then
	APP_BACKUP="$TARGET_APP.backup"
	rm -rf "$APP_BACKUP"
	if [[ -e "$TARGET_APP" ]]; then
		mv "$TARGET_APP" "$APP_BACKUP"
	fi
	app_swapped=true
	mv "$STAGED_APP" "$TARGET_APP"
	STAGED_APP=""
else
	EXECUTABLE_BACKUP="$TARGET_EXECUTABLE.backup"
	rm -f "$EXECUTABLE_BACKUP"
	if [[ -e "$TARGET_EXECUTABLE" ]]; then
		mv "$TARGET_EXECUTABLE" "$EXECUTABLE_BACKUP"
	fi
	executable_swapped=true
	mv "$STAGED_EXECUTABLE" "$TARGET_EXECUTABLE"
	STAGED_EXECUTABLE=""
fi

trap - ERR
# File replacement has completed. Cleanup errors must not trigger a rollback
# after part of the backup set has already been removed.
for backup in "$APP_BACKUP" "$EXECUTABLE_BACKUP"; do
	[[ -n "$backup" ]] || continue
	if ! rm -rf -- "$backup"; then
		echo "Warning: update applied, but backup cleanup failed: $backup" >&2
	fi
done
trap - EXIT
echo "Update applied at commit $TARGET_COMMIT. Restart Diana to run the new version."
