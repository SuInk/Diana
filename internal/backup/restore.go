// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package backup

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/SuInk/diana/model/storage"
)

// ErrDeferred means the original data is intact. Keep serving it so that the
// administrator can cancel the pending restore or correct the deployment.
var ErrDeferred = errors.New("恢复未执行，仍使用原数据")

type Preview struct {
	Summary
	ID string `json:"id"`
}

func (s Store) Pending() (*Preview, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(s.Dir(), "pending", "preview.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p Preview
	if err = json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s Store) Prepare(ctx context.Context, r io.Reader) (Preview, error) {
	var p Preview
	if err := s.check(); err != nil {
		return p, err
	}
	if pending, err := s.Pending(); err != nil {
		return p, err
	} else if pending != nil {
		return p, errors.New("已有待恢复的备份，请先取消")
	}
	if err := s.checkTarget(); err != nil {
		return p, err
	}
	stage := filepath.Join(s.Dir(), "upload")
	if err := os.Mkdir(stage, 0700); err != nil {
		return p, err
	}
	defer os.RemoveAll(stage)
	data := filepath.Join(stage, "data")
	if err := os.Mkdir(data, 0700); err != nil {
		return p, err
	}
	m, err := unpack(ctx, r, data)
	if err != nil {
		return p, err
	}
	roots := make(map[string]string)
	for _, key := range []string{"history-media", "media", "workspace"} {
		old := strings.ReplaceAll(m.Roots[key], "\\", "/")
		if old == "" || roots[old] != "" {
			return p, errors.New("备份中的媒体目录无效")
		}
		roots[old] = filepath.Join(filepath.Dir(s.DB), key)
	}
	path := filepath.Join(data, database)
	count, err := inspectDatabase(ctx, path, roots)
	if err != nil {
		return p, err
	}
	if count != m.Messages {
		return p, errors.New("备份聊天记录数与清单不一致")
	}
	// Exercise the same migrations that startup will use before touching live data.
	store, err := storage.NewSQLiteStore(path)
	if err != nil {
		return p, fmt.Errorf("无法加载备份数据库：%w", err)
	}
	if err = store.Close(); err != nil {
		return p, err
	}
	p = Preview{Summary: m.Summary, ID: rand.Text()}
	body, err := json.Marshal(p)
	if err != nil {
		return p, err
	}
	if err = os.WriteFile(filepath.Join(stage, "preview.json"), body, 0600); err != nil {
		return p, err
	}
	if err = os.Rename(stage, filepath.Join(s.Dir(), "preview")); err != nil {
		return p, err
	}
	return p, nil
}

func (s Store) checkTarget() error {
	for _, name := range []string{"history-media", "media"} {
		dir, err := filepath.Abs(s.source(name))
		if err != nil {
			return err
		}
		if dir != filepath.Join(filepath.Dir(s.DB), name) {
			return fmt.Errorf("恢复前请将 %s 设为数据库旁的默认目录，避免替换外部文件", name)
		}
	}
	return nil
}

func (s Store) Confirm(id string) error {
	from := filepath.Join(s.Dir(), "preview")
	body, err := os.ReadFile(filepath.Join(from, "preview.json"))
	if err != nil {
		return err
	}
	var p Preview
	if json.Unmarshal(body, &p) != nil || id == "" || p.ID != id {
		return errors.New("备份预览已失效，请重新选择文件")
	}
	return os.Rename(from, filepath.Join(s.Dir(), "pending"))
}

func (s Store) Cancel() error {
	from := filepath.Join(s.Dir(), "pending")
	trash := filepath.Join(s.Dir(), "discard")
	if err := os.Rename(from, trash); err != nil {
		return err
	}
	return os.RemoveAll(trash)
}

// Clear only transient data. Confirmed restores and pre-restore copies survive.
func (s Store) Cleanup() error {
	if err := s.check(); err != nil {
		return err
	}
	for _, name := range []string{"upload", "preview", "discard", "download.tar.gz", "snapshot"} {
		if err := os.RemoveAll(filepath.Join(s.Dir(), name)); err != nil {
			return err
		}
	}
	return nil
}

// Apply runs under the instance lock, before opening SQLite. Move all originals
// aside first. The marker distinguishes that phase from installing the new data,
// including when the process was killed between renames.
func (s Store) Apply() (string, error) {
	if s.DB == "" {
		return "", nil
	}
	if _, err := os.Lstat(s.Dir()); os.IsNotExist(err) {
		return "", nil
	}
	if err := s.Cleanup(); err != nil {
		return "", err
	}
	pending, err := s.Pending()
	if err != nil || pending == nil {
		return "", err
	}
	dir := filepath.Join(s.Dir(), "pending")
	previous := filepath.Join(dir, "previous")
	data := filepath.Join(dir, "data")
	marker := filepath.Join(dir, "installing")
	base := filepath.Base(s.DB)
	names := append(slices.Concat(directories, files), base, base+"-wal", base+"-shm", base+"-journal", "local-media-shares")
	live := filepath.Dir(s.DB)
	source := func(name string) string {
		if name == base {
			return filepath.Join(data, database)
		}
		return filepath.Join(data, name)
	}
	rollback := func() error {
		if _, err := os.Stat(marker); err == nil {
			for _, name := range names {
				if err = moveIfPresent(filepath.Join(live, name), source(name)); err != nil {
					return err
				}
			}
			if err = os.Remove(marker); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		for _, name := range names {
			if err := moveIfPresent(filepath.Join(previous, name), filepath.Join(live, name)); err != nil {
				return err
			}
		}
		return os.Remove(previous)
	}
	if _, err = os.Stat(previous); err == nil {
		if err = rollback(); err != nil {
			return "", fmt.Errorf("恢复上次切换前的数据失败：%w", err)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err = s.checkTarget(); err != nil {
		return "", errors.Join(ErrDeferred, err)
	}
	if fi, err := os.Lstat(source(base)); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%w：待恢复的数据库丢失", ErrDeferred)
	}
	if err = os.Mkdir(previous, 0700); err != nil {
		return "", errors.Join(ErrDeferred, err)
	}
	dest := filepath.Join(s.Dir(), "before-"+rand.Text())
	install := func() error {
		for _, name := range names {
			if err := moveIfPresent(filepath.Join(live, name), filepath.Join(previous, name)); err != nil {
				return err
			}
		}
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			return err
		}
		for _, name := range names {
			if err := moveIfPresent(source(name), filepath.Join(live, name)); err != nil {
				return err
			}
		}
		return os.Rename(dir, dest)
	}
	if err = install(); err != nil {
		if undoErr := rollback(); undoErr != nil {
			return "", errors.Join(err, fmt.Errorf("回滚失败：%w", undoErr))
		}
		return "", fmt.Errorf("%w，已回滚：%v", ErrDeferred, err)
	}
	return filepath.Join(dest, "previous"), nil
}

func moveIfPresent(from, to string) error {
	if _, err := os.Lstat(from); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return os.Rename(from, to)
}
