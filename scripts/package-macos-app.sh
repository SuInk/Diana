#!/usr/bin/env bash
# Copyright (c) 2025-now SuInk.
# Licensed under the Limited Redistribution License in the repository root.
#
# 把编好的 macOS diana 装进 Diana.app、签名，有凭据时再公证，最后打成 zip。
# CI 在 Linux 上跑它（用 rcodesign），本机 macOS 上也能跑（没有 rcodesign 时用 codesign 做 ad-hoc）。
#
# 用法：scripts/package-macos-app.sh <diana 程序> <版本号，如 v0.9.20> <输出的 .zip>
#
# 可选环境变量：
#   RCODESIGN                 rcodesign 的路径；不给时找 PATH，再没有就用本机 codesign 做 ad-hoc
#   MACOS_CERT_P12_FILE       Developer ID Application 证书（.p12）
#   MACOS_CERT_PASSWORD_FILE  上面那个 .p12 的密码，写在文件里
#   APPLE_API_KEY_JSON_FILE   rcodesign encode-app-store-connect-api-key 生成的 JSON，有它才公证
#
# 没有证书时签成 ad-hoc：程序照样能跑，但第一次打开要右键「打开」。

set -euo pipefail

if [[ $# -ne 3 ]]; then
	echo "usage: $0 <diana binary> <version> <output.zip>" >&2
	exit 2
fi
binary=$1
version=$2
output=$3
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
identifier=com.suink.diana

# CFBundleShortVersionString 只认点分数字：v0.9.20-canary.3 写成 0.9.20。
bundle_version=${version#v}
bundle_version=${bundle_version%%[-+]*}
[[ "$bundle_version" =~ ^[0-9]+(\.[0-9]+){0,2}$ ]] || bundle_version=0.0.0

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
app="$work/Diana.app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
sed "s/__VERSION__/${bundle_version}/g" "$root/packaging/macos/Info.plist" >"$app/Contents/Info.plist"
cp "$binary" "$app/Contents/MacOS/diana"
chmod 755 "$app/Contents/MacOS/diana"
cp "$root/packaging/macos/Diana.icns" "$root/packaging/macos/MenuBarIcon.png" "$root/packaging/macos/MenuBarIcon@2x.png" "$app/Contents/Resources/"

rcodesign=${RCODESIGN:-$(command -v rcodesign || true)}
if [[ -n "${MACOS_CERT_P12_FILE:-}" ]]; then
	[[ -n "$rcodesign" ]] || { echo "signing with a certificate needs rcodesign" >&2; exit 1; }
	# --for-notarization 打开 hardened runtime、加时间戳，公证要求这两样。
	"$rcodesign" sign \
		--p12-file "$MACOS_CERT_P12_FILE" \
		--p12-password-file "$MACOS_CERT_PASSWORD_FILE" \
		--for-notarization \
		"$app"
	if [[ -n "${APPLE_API_KEY_JSON_FILE:-}" ]]; then
		# --staple 等公证结果出来，把票据钉进 .app：用户离线打开也能通过 Gatekeeper。
		"$rcodesign" notary-submit --api-key-file "$APPLE_API_KEY_JSON_FILE" --staple "$app"
	else
		echo "warning: signed without notarization; Gatekeeper will still block the first open" >&2
	fi
elif [[ -n "$rcodesign" ]]; then
	"$rcodesign" sign "$app"
elif command -v codesign >/dev/null 2>&1; then
	codesign --force --deep --sign - --identifier "$identifier" \
		--requirements "=designated => identifier \"$identifier\"" "$app"
else
	echo "no signing tool: install rcodesign or run on macOS" >&2
	exit 1
fi

mkdir -p "$(dirname "$output")"
output=$(cd "$(dirname "$output")" && pwd)/$(basename "$output")
rm -f "$output"
# -y 原样存软链接（现在没有，以后带框架时用得上）；zip 会保留执行位。
(cd "$work" && zip -qry "$output" Diana.app)
echo "packaged $output (Diana.app $bundle_version)"
