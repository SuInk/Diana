// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"

	"github.com/SuInk/diana/model/agent"
)

// memberFileStore 是群成员的 read 在宿主工作目录上看到的文件：只有本群存过、内容没变的
// 那些，和 send(files) 取文件同一套访问记录（见 toolFileSource）。工作区在容器里时本来就
// 只有本会话的目录，用不着它。
//
// 主人的文件也在这个目录里，所以没有访问记录的路径一律报同一个错，不透露文件在不在；
// 列目录整个关掉，找不到文件时的「同名候选」也就带不出别人的文件名。
type memberFileStore struct {
	agent.FileStore
	runtime *Runtime
	event   MessageEvent
}

func newMemberFileStore(r *Runtime, event MessageEvent) agent.FileStore {
	return memberFileStore{FileStore: agent.HostFileStore(r.agentWorkspaceConfig(event)), runtime: r, event: event}
}

func (s memberFileStore) grant(rel string) (string, error) {
	return s.runtime.workspaceGroupFileGrant(s.event, filepath.Clean(filepath.FromSlash(rel)))
}

func (s memberFileStore) Stat(ctx context.Context, rel string) (fs.FileInfo, error) {
	if _, err := s.grant(rel); err != nil {
		return nil, err
	}
	return s.FileStore.Stat(ctx, rel)
}

func (s memberFileStore) Lstat(ctx context.Context, rel string) (fs.FileInfo, error) {
	if _, err := s.grant(rel); err != nil {
		return nil, err
	}
	return s.FileStore.Lstat(ctx, rel)
}

// Open 整份读进内存核对内容，再交出同一份字节：访问记录绑定的是当初存下的内容，核对完
// 再去磁盘上读，中间可能已经被换掉。
func (s memberFileStore) Open(ctx context.Context, rel string) (io.ReadSeekCloser, error) {
	grant, err := s.grant(rel)
	if err != nil {
		return nil, err
	}
	file, err := s.FileStore.Open(ctx, rel)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	if workspaceAccessHash(data) != grant {
		return nil, fmt.Errorf("文件内容已改变，本群原有访问记录不再适用；请从本群原消息重新保存")
	}
	return memberFile{bytes.NewReader(data)}, nil
}

func (s memberFileStore) Head(ctx context.Context, rel string, n int) ([]byte, error) {
	file, err := s.Open(ctx, rel)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, int64(n)))
}

func (s memberFileStore) ReadDir(context.Context, string) ([]fs.FileInfo, error) {
	return nil, fs.ErrPermission
}

func (s memberFileStore) LocalTree(context.Context, string) (string, func(), error) {
	return "", func() {}, fs.ErrPermission
}

// WriteFile 只有 codemode 存放不下的完整输出时会用到，存完登记给本群，read 才读得回来。
func (s memberFileStore) WriteFile(ctx context.Context, rel string, data []byte, exclusive bool) error {
	if err := s.FileStore.WriteFile(ctx, rel, data, exclusive); err != nil {
		return err
	}
	return s.runtime.grantWorkspaceGroupFile(s.event, filepath.Clean(filepath.FromSlash(rel)), data)
}

type memberFile struct{ *bytes.Reader }

func (memberFile) Close() error { return nil }
