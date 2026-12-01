// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCollectStorageUsageBreaksDownByFileType(t *testing.T) {
	dir := t.TempDir()
	writeStorageSample(t, filepath.Join(dir, "diana.db"), 2048)
	writeStorageSample(t, filepath.Join(dir, "history-media", "group_1", "media.jpg"), 1024)
	writeStorageSample(t, filepath.Join(dir, "history-media", "group_1", "media.PNG"), 512)
	writeStorageSample(t, filepath.Join(dir, "history-media", "group_1", "media.mp4"), 4096)
	writeStorageSample(t, filepath.Join(dir, "history-media", "download-cache", "blob"), 256)

	usage := waitForStorageScan(t, dir)
	if usage.Scanning {
		t.Fatalf("scan still running after waiting")
	}
	if usage.DianaBytes != 2048+1024+512+4096+256 {
		t.Fatalf("unexpected total %d", usage.DianaBytes)
	}
	if usage.DianaFiles != 5 {
		t.Fatalf("unexpected file count %d", usage.DianaFiles)
	}
	byKey := map[string]StorageUsageCategory{}
	for _, category := range usage.Categories {
		byKey[category.Key] = category
	}
	// 大小写不同的扩展名要归到同一类，没有扩展名的落到「其它文件」。
	if got := byKey["image"]; got.Bytes != 1536 || got.Files != 2 {
		t.Fatalf("unexpected image category %+v", got)
	}
	if got := byKey["video"]; got.Bytes != 4096 || got.Files != 1 {
		t.Fatalf("unexpected video category %+v", got)
	}
	if got := byKey["database"]; got.Bytes != 2048 {
		t.Fatalf("unexpected database category %+v", got)
	}
	if got := byKey["other"]; got.Bytes != 256 {
		t.Fatalf("unexpected other category %+v", got)
	}
	if _, ok := byKey["audio"]; ok {
		t.Fatalf("empty categories must be omitted: %+v", usage.Categories)
	}
	// 饼图按扇区从大到小画，图例颜色才跟得上。
	for i := 1; i < len(usage.Categories); i++ {
		if usage.Categories[i-1].Bytes < usage.Categories[i].Bytes {
			t.Fatalf("categories not sorted by size: %+v", usage.Categories)
		}
	}
	if usage.DiskUnavailable == "" && usage.DiskTotalBytes == 0 {
		t.Fatalf("disk total missing without an unavailable reason")
	}
	if usage.DiskTotalBytes > 0 && usage.DiskUsedBytes+usage.DiskFreeBytes > usage.DiskTotalBytes {
		t.Fatalf("used %d + free %d exceeds total %d", usage.DiskUsedBytes, usage.DiskFreeBytes, usage.DiskTotalBytes)
	}
}

// 首次调用只触发后台遍历、返回 scanning=true，前端据此重试；这里替它等。
func TestCollectStorageUsageFirstCallReportsScanning(t *testing.T) {
	dir := t.TempDir()
	writeStorageSample(t, filepath.Join(dir, "diana.db"), 16)
	usage := collectStorageUsage(dir, time.Time{})
	if !usage.Scanning {
		t.Fatalf("first call should report scanning")
	}
	if usage.ScannedAt != nil {
		t.Fatalf("first call should not report a scan time")
	}
	waitForStorageScan(t, dir)
}

func waitForStorageScan(t *testing.T, dir string) StorageUsageResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		usage := collectStorageUsage(dir, time.Now())
		if !usage.Scanning && usage.ScannedAt != nil {
			return usage
		}
		if time.Now().After(deadline) {
			t.Fatalf("directory scan did not finish in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func writeStorageSample(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestStorageDirectoryKeys(t *testing.T) {
	for rel, want := range map[string]string{
		"diana.db":                         "database",
		"config.yaml":                      "files",
		"history-media/g1/a.jpg":           "history-media",
		"workspace/keep/bot-a/a.png":       "workspace/keep",
		"workspace/.trash/2026/x":          "workspace/.trash",
		"workspace/.agents/skills/x.md":    "workspace/skills",
		"workspace/random/x":               "workspace/other",
		"workspace/loose.txt":              "workspace/other",
		"workspace/.diana/keep-index/a.js": "workspace/.diana",
	} {
		category := storageCategoryKey(rel)
		if got := storageDirectoryKey(rel, category); got != want {
			t.Fatalf("storageDirectoryKey(%q) = %q, want %q", rel, got, want)
		}
	}
	measured := walkDirectoryBreakdown(func() string {
		dir := t.TempDir()
		writeStorageSample(t, filepath.Join(dir, "workspace", "downloads", "a.png"), 5)
		writeStorageSample(t, filepath.Join(dir, "history-media", "b.jpg"), 3)
		return dir
	}())
	if measured.dirBytes["workspace/downloads"] != 5 || measured.dirBytes["history-media"] != 3 {
		t.Fatalf("按目录统计 = %+v", measured.dirBytes)
	}
}

func TestStorageBackupDatabasesDoNotInflateDatabaseCategoryAndCanCleanup(t *testing.T) {
	dir := t.TempDir()
	writeStorageSample(t, filepath.Join(dir, "diana.db"), 1000)
	writeStorageSample(t, filepath.Join(dir, ".diana-updates", "last-run-version"), 12)
	writeStorageSample(t, filepath.Join(dir, ".diana-updates", "backups", "20261130T182506Z-v0.9.15", "database", "diana.db"), 4000)

	measured := walkDirectoryBreakdown(dir)
	if got := measured.bytesByKey["database"]; got != 1000 {
		t.Fatalf("database category bytes = %d, want 1000 (excluding update backup db)", got)
	}
	if got := measured.dirBytes[".diana-updates"]; got != 4012 {
		t.Fatalf(".diana-updates dir bytes = %d, want 4012", got)
	}

	cleaned, err := cleanupUpdateBackupsDirectory(dir)
	if err != nil {
		t.Fatalf("cleanupUpdateBackupsDirectory: %v", err)
	}
	if cleaned.DeletedBackups != 1 || cleaned.DeletedFiles != 1 || cleaned.DeletedBytes != 4000 {
		t.Fatalf("unexpected cleanup result: %+v", cleaned)
	}
	if _, err := os.Stat(filepath.Join(dir, ".diana-updates", "last-run-version")); err != nil {
		t.Fatalf("last-run-version marker must remain intact: %v", err)
	}
}
