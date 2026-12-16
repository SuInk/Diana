// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// download 存进工作目录的文件不再受 32 MB 发送上限约束：群文件、安装包常常更大，
// 存下来不一定要发出去。
func TestWorkspaceStoresFilesLargerThanSendLimit(t *testing.T) {
	root := t.TempDir()
	data := make([]byte, MCPMediaMaxBytes+8<<20)
	rel, err := WriteStoreBytes(context.Background(), HostFileStore(Config{WorkDir: root}), "downloads/big.bin", data, WorkspaceWriteOptions{})
	if err != nil {
		t.Fatalf("40 MB 的文件应能存进工作目录：%v", err)
	}
	info, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil || info.Size() != int64(len(data)) {
		t.Fatalf("落盘大小不对：%v %v", info, err)
	}
}
