// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package voiceengine

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/SuInk/diana/model/netproxy"
)

const (
	downloadStallTimeout = 45 * time.Second
	maxArchiveFileBytes  = 4 << 30
)

type progressCallback func(downloaded, total int64)

// downloadFileWithFallback 依次尝试候选地址流式下载文件，任一地址超时卡死或非 200 自动切下一个。
// 下载先写同目录临时文件，完整落盘后再原子替换目标文件。
func downloadFileWithFallback(ctx context.Context, client *http.Client, urls []string, destPath string, approxTotal int64, onProgress progressCallback) error {
	if len(urls) == 0 {
		return errors.New("没有可用的下载地址")
	}
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: netproxy.ForDefault}}
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	var errs []error
	for _, rawURL := range urls {
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := streamSingleURL(ctx, client, rawURL, destPath, approxTotal, onProgress); err == nil {
			return nil
		} else {
			errs = append(errs, fmt.Errorf("%s: %w", redactURLHost(rawURL), err))
		}
	}
	return fmt.Errorf("所有下载线路均失败：%w", errors.Join(errs...))
}

func redactURLHost(rawURL string) string {
	if idx := strings.Index(rawURL, "://"); idx >= 0 {
		rest := rawURL[idx+3:]
		if slash := strings.IndexByte(rest, '/'); slash > 0 {
			return rawURL[:idx+3] + rest[:slash]
		}
	}
	return rawURL
}

func streamSingleURL(ctx context.Context, client *http.Client, rawURL, destPath string, approxTotal int64, onProgress progressCallback) error {
	attemptCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Diana-VoiceEngine/1.0")

	stall := time.AfterFunc(downloadStallTimeout, cancel)
	defer stall.Stop()

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	total := resp.ContentLength
	if total <= 0 {
		total = approxTotal
	}
	if onProgress != nil {
		onProgress(0, total)
	}

	tmp, err := os.CreateTemp(filepath.Dir(destPath), ".dl-*.part")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	buf := make([]byte, 256<<10)
	var written int64
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			stall.Reset(downloadStallTimeout)
			if _, writeErr := tmp.Write(buf[:n]); writeErr != nil {
				_ = tmp.Close()
				return writeErr
			}
			written += int64(n)
			if written > maxArchiveFileBytes {
				_ = tmp.Close()
				return errors.New("下载文件超过安全大小上限")
			}
			if onProgress != nil {
				effectiveTotal := total
				if effectiveTotal > 0 && written > effectiveTotal {
					effectiveTotal = written
				}
				onProgress(written, effectiveTotal)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			_ = tmp.Close()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return readErr
		}
	}
	if written == 0 {
		_ = tmp.Close()
		return errors.New("响应体为空")
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, destPath)
}

// candidateModelURLs 按镜像策略排 HuggingFace 与国内镜像候选顺序。
func candidateModelURLs(mode MirrorMode, hfPath, msPath string) []string {
	hfURL := "https://huggingface.co/" + strings.TrimLeft(hfPath, "/")
	mirrorHFURL := "https://hf-mirror.com/" + strings.TrimLeft(hfPath, "/")
	var msURL string
	if strings.TrimSpace(msPath) != "" {
		msURL = "https://www.modelscope.cn/models/" + strings.TrimLeft(msPath, "/")
	}
	switch mode {
	case MirrorHuggingFace:
		return []string{hfURL}
	case MirrorCN:
		out := []string{mirrorHFURL}
		if msURL != "" {
			out = append([]string{msURL}, out...)
		}
		out = append(out, hfURL)
		return out
	default:
		// Auto：同时覆盖海外与国内，先直连 HuggingFace（若卡顿或被拒自动回落国内镜像）。
		out := []string{hfURL, mirrorHFURL}
		if msURL != "" {
			out = append(out, msURL)
		}
		return out
	}
}

func candidateGitHubURLs(mode MirrorMode, rawURL string, mirrorRewrite func(context.Context, string) string, ctx context.Context) []string {
	var rewritten string
	if mirrorRewrite != nil {
		rewritten = strings.TrimSpace(mirrorRewrite(ctx, rawURL))
	}
	switch mode {
	case MirrorHuggingFace:
		return []string{rawURL}
	case MirrorCN:
		var out []string
		if rewritten != "" && rewritten != rawURL {
			out = append(out, rewritten)
		}
		out = append(out, "https://ghfast.top/"+rawURL, "https://gh-proxy.com/"+rawURL, rawURL)
		return out
	default:
		var out []string
		if rewritten != "" && rewritten != rawURL {
			out = append(out, rewritten)
		}
		out = append(out, rawURL, "https://ghfast.top/"+rawURL, "https://gh-proxy.com/"+rawURL)
		return out
	}
}

// uvReleaseAsset 返回当前平台对应的 Astral uv 官方独立二进制包名。
func uvReleaseAsset(goos, goarch string) (asset string, isZip bool, binaryName string, err error) {
	switch goos {
	case "darwin":
		switch goarch {
		case "arm64":
			return "uv-aarch64-apple-darwin.tar.gz", false, "uv", nil
		case "amd64":
			return "uv-x86_64-apple-darwin.tar.gz", false, "uv", nil
		}
	case "linux", "android":
		switch goarch {
		case "arm64":
			return "uv-aarch64-unknown-linux-musl.tar.gz", false, "uv", nil
		case "amd64":
			return "uv-x86_64-unknown-linux-musl.tar.gz", false, "uv", nil
		}
	case "windows":
		switch goarch {
		case "amd64":
			return "uv-x86_64-pc-windows-msvc.zip", true, "uv.exe", nil
		case "arm64":
			return "uv-aarch64-pc-windows-msvc.zip", true, "uv.exe", nil
		}
	}
	return "", false, "", fmt.Errorf("当前平台 %s/%s 暂不支持自动下载独立 uv，请先在系统中安装 uv", goos, goarch)
}

func (m *Manager) ensureUVBinary(ctx context.Context, mode MirrorMode, onProgress progressCallback) (string, error) {
	binName := "uv"
	if runtime.GOOS == "windows" {
		binName = "uv.exe"
	}
	managed := filepath.Join(m.binDir(), binName)
	if info, err := os.Stat(managed); err == nil && !info.IsDir() {
		return managed, nil
	}
	if systemUV, err := exec.LookPath(binName); err == nil && systemUV != "" {
		return systemUV, nil
	}
	asset, isZip, targetBin, err := uvReleaseAsset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	rawURL := "https://github.com/astral-sh/uv/releases/latest/download/" + asset
	urls := candidateGitHubURLs(mode, rawURL, m.ghMirror, ctx)

	if err := os.MkdirAll(m.binDir(), 0o755); err != nil {
		return "", err
	}
	archivePath := filepath.Join(m.binDir(), ".uv-archive-"+asset)
	defer func() { _ = os.Remove(archivePath) }()

	if err := downloadFileWithFallback(ctx, m.httpClient, urls, archivePath, 20<<20, onProgress); err != nil {
		return "", fmt.Errorf("下载 uv 运行时管理器失败：%w", err)
	}
	if isZip {
		if err := extractSingleBinaryFromZip(archivePath, targetBin, managed); err != nil {
			return "", err
		}
	} else {
		if err := extractSingleBinaryFromTarGz(archivePath, targetBin, managed); err != nil {
			return "", err
		}
	}
	return managed, nil
}

func extractSingleBinaryFromTarGz(archivePath, wantBase, destPath string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg || filepath.Base(hdr.Name) != wantBase {
			continue
		}
		return writeExecutableAtomic(tr, destPath)
	}
	return fmt.Errorf("归档中未找到可执行文件 %s", wantBase)
}

func extractSingleBinaryFromZip(archivePath, wantBase, destPath string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	for _, entry := range zr.File {
		if entry.FileInfo().IsDir() || !strings.EqualFold(filepath.Base(entry.Name), wantBase) {
			continue
		}
		rc, err := entry.Open()
		if err != nil {
			return err
		}
		writeErr := writeExecutableAtomic(rc, destPath)
		_ = rc.Close()
		return writeErr
	}
	return fmt.Errorf("压缩包中未找到可执行文件 %s", wantBase)
}

func writeExecutableAtomic(src io.Reader, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(destPath), ".bin-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, io.LimitReader(src, maxArchiveFileBytes)); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o755); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, destPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// extractTarGzStripTop 解压 GitHub 源码归档（去掉顶层 repo-branch 目录）到 destDir。
func extractTarGzStripTop(archivePath, destDir string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer func() { _ = gz.Close() }()

	staging := destDir + ".extracting"
	_ = os.RemoveAll(staging)
	if err := os.MkdirAll(staging, 0o755); err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staging) }()

	cleanStaging := filepath.Clean(staging) + string(os.PathSeparator)
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		normalized := strings.TrimLeft(filepath.ToSlash(hdr.Name), "/")
		_, rel, hasSlash := strings.Cut(normalized, "/")
		if !hasSlash || rel == "" {
			continue
		}
		target := filepath.Join(staging, filepath.FromSlash(rel))
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanStaging) && filepath.Clean(target) != filepath.Clean(staging) {
			return fmt.Errorf("归档包含越界路径: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, io.LimitReader(tr, maxArchiveFileBytes))
			closeErr := out.Close()
			if copyErr != nil || closeErr != nil {
				return errors.Join(copyErr, closeErr)
			}
		}
	}
	_ = os.RemoveAll(destDir)
	return os.Rename(staging, destDir)
}

func extractZipFlatExecutables(archivePath, destDir string) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	for _, entry := range zr.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(entry.Name)
		ext := strings.ToLower(filepath.Ext(base))
		if ext != ".exe" && ext != ".dll" {
			continue
		}
		rc, err := entry.Open()
		if err != nil {
			return err
		}
		err = writeExecutableAtomic(rc, filepath.Join(destDir, base))
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
