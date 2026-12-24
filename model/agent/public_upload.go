// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"regexp"
	"strings"
)

// 工作区命令往公共托管站传文件的识别。2026-12-24 生产案例：群友发图问「这是哪」，识图
// 超时，模型想拿图去以图搜图，用 curl 依次试了五个匿名托管站，把原图传成了谁都能打开的
// 链接。这里只认命令本身的写法：先用 write 存脚本再运行、或者传到没列出来的站，认不出来。

// publicFileHost 是一个不用登录就能上传、拿到链接就能看的托管站。
type publicFileHost struct {
	domain string
	// name 是人平时怎么叫它，用来判断发消息的人有没有点名；留空时只认完整域名。
	name string
	// needsScheme 用于和常见文件名、标识符撞名的域名（temp.sh、file.io）：前面有 :// 才算。
	needsScheme bool
	pattern     *regexp.Regexp
}

var publicFileHosts = func() []publicFileHost {
	hosts := []publicFileHost{
		{domain: "catbox.moe", name: "catbox"},
		{domain: "0x0.st"},
		{domain: "uguu.se", name: "uguu"},
		{domain: "tmpfiles.org", name: "tmpfiles"},
		{domain: "gofile.io", name: "gofile"},
		{domain: "pixeldrain.com", name: "pixeldrain"},
		{domain: "bashupload.com", name: "bashupload"},
		{domain: "filebin.net", name: "filebin"},
		{domain: "imgur.com", name: "imgur"},
		{domain: "imgbb.com", name: "imgbb"},
		{domain: "freeimage.host", name: "freeimage"},
		{domain: "postimages.org", name: "postimage"},
		{domain: "sm.ms"},
		{domain: "x0.at"},
		{domain: "envs.sh", needsScheme: true},
		{domain: "oshi.at"},
		{domain: "qu.ax"},
		{domain: "file.io", needsScheme: true},
		{domain: "temp.sh", needsScheme: true},
		{domain: "transfer.sh", needsScheme: true},
	}
	for i, host := range hosts {
		prefix := `(?:^|[^a-z0-9-])`
		if host.needsScheme {
			prefix = `://(?:[a-z0-9-]+\.)*`
		}
		hosts[i].pattern = regexp.MustCompile(`(?i)` + prefix + regexp.QuoteMeta(host.domain) + `(?:[^a-z0-9.-]|$)`)
	}
	return hosts
}()

var (
	shellSegmentBreak = regexp.MustCompile(`&&|\|\||[;|\n]`)
	shellUpload       = regexp.MustCompile(`\bcurl\b.*\s(?:-[A-Za-z]*[FTd]|--form|--upload-file|--data|--json|(?:-X\s*|--request[\s=]+)["']?(?:POST|PUT)\b)|` +
		`\bwget\b.*\s--(?:post|body)-(?:file|data)`)
	codeUpload = regexp.MustCompile(`(?i)\.(?:post|put)\s*\(|\bmethod["']?\s*[:=]\s*["'](?:post|put)\b|\brequest\(\s*["'](?:post|put)\b|\brequest\([^\n]*\bdata\s*=`)
)

// PublicUploadHost 返回命令要往哪个公共托管站传文件，没有时返回空串。named 是发消息的人
// 写的话，里面点了名的站不算。只下载、不上传的命令不算。
func PublicUploadHost(command, named string) string {
	command = strings.ReplaceAll(command, "\\\n", " ")
	named = strings.ToLower(named)
	if codeUpload.MatchString(command) {
		if host := unnamedPublicHost(command, named); host != "" {
			return host
		}
	}
	for _, segment := range shellSegmentBreak.Split(command, -1) {
		if !shellUpload.MatchString(segment) {
			continue
		}
		// 这一段自己写了网址就只看这一段，免得「从托管站下载，再传到别处」被误拦；
		// 网址放在变量里时看整条命令。
		scope := segment
		if !strings.Contains(segment, "://") {
			scope = command
		}
		if host := unnamedPublicHost(scope, named); host != "" {
			return host
		}
	}
	return ""
}

func unnamedPublicHost(text, named string) string {
	for _, host := range publicFileHosts {
		if !host.pattern.MatchString(text) {
			continue
		}
		if strings.Contains(named, host.domain) || (host.name != "" && strings.Contains(named, host.name)) {
			continue
		}
		return host.domain
	}
	return ""
}
