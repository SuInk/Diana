// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package updater

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// macOS 的 Release 是签好名、公证过的 Diana.app，打成 zip 发（清单格式 app.zip）。
// 程序装在 .app 里时整个 bundle 一起换：签名封印的是整个 bundle，只换里面的程序
// 会让签名失效，公证也就白做了。程序不在 .app 里（自己解出来单独跑的）时只取出
// 里面的程序，和单个程序的更新一样换。

const formatAppZip = "app.zip"

// macOSBundleOf 返回可执行文件所在的 .app；不在 .app 里返回空。
// 和 enclosingMacOSAppBundle 一样，只是按传进来的系统判断，测试里也能用。
func macOSBundleOf(goos, executable string) string {
	if goos != "darwin" {
		return ""
	}
	macOS := filepath.Dir(executable)
	if !strings.EqualFold(filepath.Base(macOS), "MacOS") {
		return ""
	}
	contents := filepath.Dir(macOS)
	if !strings.EqualFold(filepath.Base(contents), "Contents") {
		return ""
	}
	bundle := filepath.Dir(contents)
	if !strings.EqualFold(filepath.Ext(bundle), ".app") {
		return ""
	}
	return bundle
}

// macOSTranslocated 说明程序是不是被系统挪到了临时的隔离路径：从「下载」里直接
// 双击、还没拖进「应用程序」的 App 就在这种只读的随机路径里跑，没法原地更新。
func macOSTranslocated(executable string) bool {
	return strings.Contains(executable, "/AppTranslocation/")
}

// appZipBundleName 从清单里程序的路径（Diana.app/Contents/MacOS/diana）取出 bundle 名。
func appZipBundleName(binary string) (string, error) {
	first, rest, ok := strings.Cut(filepath.ToSlash(strings.TrimSpace(binary)), "/")
	if !ok || !strings.EqualFold(filepath.Ext(first), ".app") || !strings.HasPrefix(rest, "Contents/MacOS/") {
		return "", fmt.Errorf("%w: app.zip binary must be <name>.app/Contents/MacOS/<program>, got %q", ErrInvalidReleaseArchive, binary)
	}
	return first, nil
}

// extractZip 解开 Release 的 zip。和 tar.gz 一样防路径穿越、限制大小和文件数；
// 不接受软链接——Diana.app 里没有，出现了就是包有问题。
func extractZip(archivePath, target string) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidReleaseArchive, err)
	}
	defer reader.Close()
	if len(reader.File) > maxExtractedPackageFiles {
		return fmt.Errorf("%w: too many files", ErrInvalidReleaseArchive)
	}
	var total int64
	for _, entry := range reader.File {
		destination, err := safeArchiveDestination(target, entry.Name)
		if err != nil {
			return err
		}
		mode := entry.Mode()
		switch {
		case mode.IsDir():
			if err := os.MkdirAll(destination, 0o755); err != nil {
				return err
			}
			continue
		case !mode.IsRegular():
			return fmt.Errorf("%w: archive entry %q has unsupported type", ErrInvalidReleaseArchive, entry.Name)
		}
		size := int64(entry.UncompressedSize64)
		if size < 0 || size > maxExtractedPackageBytes-total {
			return fmt.Errorf("%w: extracted content is too large", ErrInvalidReleaseArchive)
		}
		total += size
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return err
		}
		perm := mode.Perm() & 0o755
		if perm&0o400 == 0 {
			perm |= 0o600
		}
		if err := extractZipFile(entry, destination, perm, size); err != nil {
			return err
		}
	}
	return nil
}

func extractZipFile(entry *zip.File, destination string, perm os.FileMode, size int64) error {
	in, err := entry.Open()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidReleaseArchive, err)
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	// 多读一个字节：实际内容比目录里写的大，就是包被动过手脚。
	written, copyErr := io.CopyN(out, in, size+1)
	closeErr := out.Close()
	if copyErr != nil && copyErr != io.EOF {
		return fmt.Errorf("%w: %v", ErrInvalidReleaseArchive, copyErr)
	}
	if written != size {
		return fmt.Errorf("%w: %s has unexpected size", ErrInvalidReleaseArchive, entry.Name)
	}
	return closeErr
}

// macOSDeveloperSigned 说明一个 .app 是不是用开发者证书签的（签名里有 Team ID）。
// 这样的 bundle 不能再用 ad-hoc 重签：重签会把 Developer ID 签名和公证票据一起抹掉，
// Gatekeeper 下次就拦。CI 没有证书时发的是 ad-hoc 签名的 bundle，那种照旧重签成
// 固定 identifier，让系统授权跨版本认得它。
func macOSDeveloperSigned(path string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	codesign, err := exec.LookPath("codesign")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), macOSCodesignTimeout)
	defer cancel()
	if err := exec.CommandContext(ctx, codesign, "--verify", "--deep", "--strict", path).Run(); err != nil {
		return false
	}
	output, err := exec.CommandContext(ctx, codesign, "-dv", path).CombinedOutput()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(output), "\n") {
		if team, ok := strings.CutPrefix(strings.TrimSpace(line), "TeamIdentifier="); ok {
			return team != "" && team != "not set"
		}
	}
	return false
}

// stageBundleHelper 把整个 .app 复制到暂存目录，返回里面的程序，给更新助手用。
// 开发者签名的 App 由同一个 Team 的程序替换时系统直接放行；助手要是 ad-hoc 签名的
// 单个程序拷贝，macOS 13 起会按「App 管理」拦下或弹窗。ditto 原样复制，签名照样有效。
func stageBundleHelper(bundle, workRoot, executable string) (string, error) {
	ditto, err := exec.LookPath("ditto")
	if err != nil {
		return "", err
	}
	target := filepath.Join(workRoot, "helper", filepath.Base(bundle))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), macOSCodesignTimeout)
	defer cancel()
	if output, err := exec.CommandContext(ctx, ditto, bundle, target).CombinedOutput(); err != nil {
		return "", fmt.Errorf("ditto %s: %w: %s", filepath.Base(bundle), err, strings.TrimSpace(string(output)))
	}
	relative, err := filepath.Rel(bundle, executable)
	if err != nil {
		return "", err
	}
	return filepath.Join(target, relative), nil
}
