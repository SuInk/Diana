// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBoxDirSizesScript(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"big", ".hidden", "with space", "line\nbreak"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	data := make([]byte, 256<<10)
	for i := range data {
		data[i] = byte(i*7 + i>>8)
	}
	if err := os.WriteFile(filepath.Join(root, "big", "a"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	// 硬链接是同一份数据，只算一次。
	if err := os.Link(filepath.Join(root, "big", "a"), filepath.Join(root, "big", "b")); err != nil {
		t.Skip("文件系统不支持硬链接")
	}
	if err := os.Symlink(filepath.Join(root, "big"), filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "file"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("没有 sh")
	}
	out, err := exec.Command(sh, "-c", "p=$1\n"+boxDirSizesBody, "sh", root).Output()
	if err != nil {
		t.Fatal(err)
	}
	sizes := parseBoxDirSizes(string(out))
	if len(sizes) != 4 {
		t.Fatalf("sizes = %v", sizes)
	}
	for name := range maps.Keys(sizes) {
		if name == "linked" || name == "file" {
			t.Fatalf("不该统计 %q", name)
		}
	}
	if big := sizes["big"]; big < 256<<10 || big >= 512<<10 {
		t.Fatalf("big = %d，硬链接应只算一次", big)
	}
	if _, ok := sizes["line\nbreak"]; !ok {
		t.Fatalf("带换行的目录名丢了：%v", sizes)
	}
}

func TestBoxEmptyTrashScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("没有 sh")
	}
	root, outside := t.TempDir(), t.TempDir()
	run := func() []string {
		t.Helper()
		out, err := exec.Command(sh, "-c", boxEmptyTrashScript, "sh", root, WorkspaceTrashDir).Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(out))
	}
	if got := run(); len(got) != 2 || got[0] != "0" {
		t.Fatalf("没有回收站时 = %v", got)
	}
	bucket := filepath.Join(root, WorkspaceTrashDir, "20261222-100000")
	if err := os.MkdirAll(bucket, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{filepath.Join(bucket, "a b"), filepath.Join(bucket, "c\nd"), filepath.Join(root, "live"), filepath.Join(outside, "safe")} {
		if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 回收站里指到外面的链接只删链接本身。
	if err := os.Symlink(outside, filepath.Join(bucket, "link")); err != nil {
		t.Fatal(err)
	}
	if got := run(); len(got) != 2 || got[0] != "2" {
		t.Fatalf("清空 = %v，应为 2 个文件", got)
	}
	if left, _ := os.ReadDir(filepath.Join(root, WorkspaceTrashDir)); len(left) != 0 {
		t.Fatalf("没清空：%v", left)
	}
	for _, file := range []string{filepath.Join(root, "live"), filepath.Join(outside, "safe")} {
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("误删 %s", file)
		}
	}
}
