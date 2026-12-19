#!/usr/bin/env bash
# 把 macOS 签名和公证要用的凭据写进 GitHub 仓库的 Secrets，CI 发版时用它们给
# Diana.app 签 Developer ID、提交公证。凭据只在本机终端里流转：证书密码用不回显的
# 输入读，文件内容直接交给 gh secret set，不打印、不落临时文件。
#
# 先在 Apple 那边准备两样东西：
#   1. Developer ID Application 证书：developer.apple.com → Certificates → + →
#      Developer ID Application。装进钥匙串后，在「钥匙串访问」里右键这张证书（连同
#      私钥）→ 导出为 .p12，设一个导出密码。
#   2. App Store Connect API Key：App Store Connect → 用户和访问 → 集成 →
#      App Store Connect API → 生成，权限选 Developer。下载 .p8（只能下一次），
#      记下 Key ID 和页面顶上的 Issuer ID。
#
# 用法：
#   scripts/setup-macos-signing.sh --p12 ~/Desktop/DeveloperID.p12 \
#     --p8 ~/Downloads/AuthKey_XXXXXXXXXX.p8 --key-id XXXXXXXXXX --issuer-id <uuid>
# 可选 --repo owner/name（默认取当前目录的 GitHub 仓库）。只换证书或只换 Key 时
# 只传那一组即可。
set -euo pipefail

usage() {
	sed -n '2,20p' "$0" | sed 's/^# \{0,1\}//'
	exit "${1:-0}"
}

p12="" p8="" key_id="" issuer_id="" repo=""
while [[ $# -gt 0 ]]; do
	case "$1" in
	--p12) p12=${2:?}; shift 2 ;;
	--p8) p8=${2:?}; shift 2 ;;
	--key-id) key_id=${2:?}; shift 2 ;;
	--issuer-id) issuer_id=${2:?}; shift 2 ;;
	--repo) repo=${2:?}; shift 2 ;;
	-h | --help) usage 0 ;;
	*) echo "unknown option: $1" >&2; usage 2 ;;
	esac
done
[[ -n "$p12" || -n "$p8" ]] || usage 2

command -v gh >/dev/null || { echo "需要 GitHub CLI（gh）并已登录：gh auth login" >&2; exit 1; }
if [[ -z "$repo" ]]; then
	repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
fi
echo "写入仓库：$repo"

if [[ -n "$p12" ]]; then
	[[ -f "$p12" ]] || { echo "找不到 $p12" >&2; exit 1; }
	command -v openssl >/dev/null || { echo "需要 openssl 来检查证书" >&2; exit 1; }
	read -r -s -p "导出 .p12 时设的密码：" p12_password
	echo
	# 先确认密码对、里面确实是 Developer ID Application，再写进 Secrets。
	# -legacy 兼容「钥匙串访问」导出的旧加密算法；LibreSSL 不认这个参数就去掉重试。
	subject=$(P12_PASSWORD="$p12_password" openssl pkcs12 -legacy -in "$p12" -passin env:P12_PASSWORD -nokeys -clcerts 2>/dev/null |
		openssl x509 -noout -subject 2>/dev/null ||
		P12_PASSWORD="$p12_password" openssl pkcs12 -in "$p12" -passin env:P12_PASSWORD -nokeys -clcerts 2>/dev/null |
		openssl x509 -noout -subject 2>/dev/null || true)
	if [[ -z "$subject" ]]; then
		echo "打不开 $p12：密码不对，或者不是 .p12 文件" >&2
		exit 1
	fi
	if [[ "$subject" != *"Developer ID Application"* ]]; then
		echo "这张证书不是 Developer ID Application（$subject）。Apple Development 证书签出来的程序别人打开时照样会被拦。" >&2
		exit 1
	fi
	echo "证书：${subject#subject=}"
	base64 <"$p12" | tr -d '\n' | gh secret set MACOS_CERT_P12 --repo "$repo"
	printf '%s' "$p12_password" | gh secret set MACOS_CERT_PASSWORD --repo "$repo"
	unset p12_password
fi

if [[ -n "$p8" ]]; then
	[[ -f "$p8" ]] || { echo "找不到 $p8" >&2; exit 1; }
	grep -q 'BEGIN PRIVATE KEY' "$p8" || { echo "$p8 不像 App Store Connect 下载的 .p8" >&2; exit 1; }
	[[ -n "$key_id" ]] || read -r -p "Key ID：" key_id
	[[ -n "$issuer_id" ]] || read -r -p "Issuer ID：" issuer_id
	[[ "$key_id" =~ ^[A-Z0-9]{10}$ ]] || { echo "Key ID 应该是 10 位大写字母和数字：$key_id" >&2; exit 1; }
	[[ "$issuer_id" =~ ^[0-9a-fA-F-]{36}$ ]] || { echo "Issuer ID 应该是 UUID：$issuer_id" >&2; exit 1; }
	gh secret set APPLE_API_KEY_P8 --repo "$repo" <"$p8"
	gh secret set APPLE_API_KEY_ID --repo "$repo" --body "$key_id"
	gh secret set APPLE_API_ISSUER_ID --repo "$repo" --body "$issuer_id"
fi

echo
gh secret list --repo "$repo" | grep -E '^(MACOS_CERT_P12|MACOS_CERT_PASSWORD|APPLE_API_KEY_P8|APPLE_API_KEY_ID|APPLE_API_ISSUER_ID)\b' || true
echo "已写入。下一次 Canary 或正式发版时，CI 会用它们签名并公证 Diana.app。"
