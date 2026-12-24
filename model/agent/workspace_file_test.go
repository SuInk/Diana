package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReadStoreFileBoundaries(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "ok.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	_, data, err := ReadStoreFile(context.Background(), HostFileStore(Config{WorkDir: root}), "ok.txt", 5)
	if err != nil || string(data) != "hello" {
		t.Fatalf("data=%q error=%v", data, err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"../secret", filepath.Join(outside, "secret"), "escape/secret", "."} {
		if _, _, err := ReadStoreFile(context.Background(), HostFileStore(Config{WorkDir: root}), path, 32); err == nil {
			t.Fatalf("accepted %s", path)
		}
	}
	if _, _, err := ReadStoreFile(context.Background(), HostFileStore(Config{WorkDir: root}), "ok.txt", 4); err == nil {
		t.Fatal("size limit ignored")
	}
	// 0 表示不限，和文件大小设置的写法一致。
	if _, data, err := ReadStoreFile(context.Background(), HostFileStore(Config{WorkDir: root}), "ok.txt", 0); err != nil || string(data) != "hello" {
		t.Fatalf("unlimited read: data=%q error=%v", data, err)
	}
}
