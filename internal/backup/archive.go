// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

// Package backup backs up Diana's managed data, never the installation or arbitrary DB siblings.
package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/SuInk/diana/model/hostinfo"
	"github.com/SuInk/diana/model/updater"
)

const (
	MaxUpload   = 256 << 30
	maxContents = 250 << 30
	maxFiles    = 2_000_000
	database    = "database.sqlite"
	manifest    = "diana-backup.json"
)

// Only replace explicitly managed roots. The database may be in the installation
// directory, beside config.yaml, the binary or even unrelated databases.
var directories = []string{"history-media", "media", "workspace", "plugin-sources", "imessage", "weixin", "browser-box", "user-browsers", "debug-traces"}
var files = []string{"trusted-login.json", "ytb_cookies.txt", "call-agent-token"}

type Store struct {
	DB       string
	Version  string
	MediaDir string
}

type Summary struct {
	Version  string    `json:"version"`
	Created  time.Time `json:"created_at"`
	Files    int       `json:"files"`
	Bytes    int64     `json:"bytes"`
	Media    int       `json:"media"`
	Messages int64     `json:"messages"`
}

type metadata struct {
	Summary
	Format string
	Roots  map[string]string
	Digest string
}

func (s Store) Dir() string {
	return filepath.Join(filepath.Dir(s.DB), ".diana-backup", filepath.Base(s.DB))
}

func (s Store) Init() error {
	if err := s.check(); err != nil {
		return err
	}
	return os.MkdirAll(s.Dir(), 0700)
}

func (s Store) source(name string) string {
	if name == "history-media" {
		if p := strings.TrimSpace(os.Getenv("DIANA_HISTORY_MEDIA_DIR")); p != "" {
			return p
		}
	}
	if name == "media" && s.MediaDir != "" {
		return s.MediaDir
	}
	return filepath.Join(filepath.Dir(s.DB), name)
}

func (s Store) check() error {
	if !filepath.IsAbs(s.DB) {
		return errors.New("备份需要本地 SQLite 文件")
	}
	dir := filepath.Dir(s.DB)
	home, _ := os.UserHomeDir()
	if filepath.Dir(dir) == dir || dir == home {
		return errors.New("请将数据库放在独立的数据目录下")
	}
	base := filepath.Base(s.DB)
	for _, name := range append(slices.Concat(directories, files), ".diana-backup", "local-media-shares") {
		if strings.EqualFold(base, name) {
			return errors.New("数据库文件名与数据目录冲突")
		}
	}
	for _, dir := range []string{filepath.Dir(s.Dir()), s.Dir()} {
		if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
			return errors.New("备份目录不可用")
		} else if err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func allowed(name string) bool {
	if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:\x00") || !filepath.IsLocal(filepath.FromSlash(name)) {
		return false
	}
	root, _, nested := strings.Cut(name, "/")
	if !nested {
		return name == database || slices.Contains(files, name)
	}
	return slices.Contains(directories, root)
}

func (m *metadata) add(name string, size int64) error {
	if !allowed(name) || size < 0 || size > maxContents-m.Bytes || m.Files >= maxFiles {
		return fmt.Errorf("不支持的文件路径或超出备份上限：%q", name)
	}
	m.Files++
	m.Bytes += size
	if (strings.HasPrefix(name, "history-media/") || strings.HasPrefix(name, "media/")) && !strings.Contains(name, "/.sources/") {
		m.Media++
	}
	return nil
}

// Export builds a complete download before announcing success to the browser.
func (s Store) Export(ctx context.Context, out io.Writer) (Summary, error) {
	var m metadata
	if err := s.check(); err != nil {
		return m.Summary, err
	}
	temp := filepath.Join(s.Dir(), "snapshot")
	if err := os.Mkdir(temp, 0700); err != nil {
		return m.Summary, err
	}
	var err error
	defer os.RemoveAll(temp)
	snapshot := filepath.Join(temp, database)
	m.Format = "diana/1"
	m.Created = time.Now().UTC()
	m.Version = s.Version
	m.Roots = map[string]string{}
	if err := updater.SnapshotDatabase(ctx, s.DB, snapshot); err != nil {
		return m.Summary, err
	}
	if m.Messages, err = inspectDatabase(ctx, snapshot, nil); err != nil {
		return m.Summary, err
	}
	zip, _ := gzip.NewWriterLevel(contextWriter{ctx, out}, gzip.BestSpeed)
	tw := tar.NewWriter(zip)
	digest := sha256.New()
	add := func(name string, f *os.File) error {
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("文件已改变：%s", name)
		}
		if err = m.add(name, info.Size()); err != nil {
			return err
		}
		if err = tw.WriteHeader(&tar.Header{Name: name, Size: info.Size(), Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}); err != nil {
			return err
		}
		fmt.Fprintf(digest, "%s\x00%d\x00", name, info.Size())
		_, err = io.CopyN(io.MultiWriter(tw, digest), f, info.Size())
		return err
	}
	db, err := os.Open(snapshot)
	if err != nil {
		return m.Summary, err
	}
	if err = add(database, db); err != nil {
		return m.Summary, err
	}
	for _, name := range slices.Concat(directories, files) {
		src, err := filepath.Abs(s.source(name))
		if err != nil {
			return m.Summary, err
		}
		if name == "history-media" || name == "media" || name == "workspace" {
			for _, root := range m.Roots {
				if inside(root, src) || inside(src, root) {
					return m.Summary, errors.New("媒体目录和工作目录不能重叠")
				}
			}
			m.Roots[name] = src
		}
		info, err := os.Lstat(src)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return m.Summary, err
		}
		if !slices.Contains(directories, name) {
			if !info.Mode().IsRegular() {
				return m.Summary, fmt.Errorf("不是普通文件：%s", src)
			}
			f, err := os.Open(src)
			if err != nil {
				return m.Summary, err
			}
			if err = add(name, f); err != nil {
				return m.Summary, err
			}
			continue
		}
		if !info.IsDir() || inside(src, s.Dir()) || inside(s.Dir(), src) {
			return m.Summary, fmt.Errorf("不能备份该目录：%s", src)
		}
		root, err := os.OpenRoot(src)
		if err != nil {
			return m.Summary, err
		}
		err = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !d.Type().IsRegular() {
				return nil
			}
			f, err := root.Open(filepath.FromSlash(rel))
			if err != nil {
				return err
			}
			return add(name+"/"+rel, f)
		})
		root.Close()
		if err != nil {
			return m.Summary, err
		}
	}
	m.Digest = hex.EncodeToString(digest.Sum(nil))
	body, err := json.Marshal(m)
	if err != nil {
		return m.Summary, err
	}
	if err = tw.WriteHeader(&tar.Header{Name: manifest, Size: int64(len(body)), Mode: 0600}); err != nil {
		return m.Summary, err
	}
	if _, err = tw.Write(body); err != nil {
		return m.Summary, err
	}
	if err = tw.Close(); err != nil {
		return m.Summary, err
	}
	return m.Summary, zip.Close()
}

type contextWriter struct {
	ctx context.Context
	io.Writer
}

func (w contextWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.Writer.Write(b)
}

func inside(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}

func unpack(ctx context.Context, src io.Reader, dir string) (metadata, error) {
	var m metadata
	zip, err := gzip.NewReader(src)
	if err != nil {
		return m, errors.New("请选择 Diana 导出的 .tar.gz 备份")
	}
	defer zip.Close()
	tr := tar.NewReader(io.LimitReader(zip, MaxUpload+1))
	digest := sha256.New()
	_, _, free, err := hostinfo.StorageUsage(dir)
	if err != nil {
		return m, err
	}
	for {
		if ctx.Err() != nil {
			return m, ctx.Err()
		}
		hdr, err := tr.Next()
		if err != nil {
			return m, fmt.Errorf("备份不完整：%w", err)
		}
		if hdr.Typeflag != tar.TypeReg || hdr.Linkname != "" {
			return m, errors.New("备份含链接或特殊文件")
		}
		if hdr.Name == manifest {
			if hdr.Size > 64<<10 {
				return m, errors.New("备份清单过大")
			}
			body, err := io.ReadAll(tr)
			if err != nil {
				return m, err
			}
			var meta metadata
			if json.Unmarshal(body, &meta) != nil || meta.Format != "diana/1" || meta.Files != m.Files || meta.Bytes != m.Bytes || meta.Media != m.Media || meta.Digest != hex.EncodeToString(digest.Sum(nil)) || meta.Created.IsZero() {
				return m, errors.New("备份清单或校验值不匹配")
			}
			if _, err = tr.Next(); err != io.EOF {
				return m, errors.New("备份尾部异常")
			}
			// tar EOF precedes the gzip checksum. Consume it, including truncation errors.
			if n, err := io.CopyN(io.Discard, zip, 1); n != 0 || err != io.EOF {
				return m, errors.New("备份压缩校验失败")
			}
			return meta, nil
		}
		if m.Files == 0 && hdr.Name != database {
			return m, errors.New("缺少 Diana 数据库")
		}
		if err = m.add(hdr.Name, hdr.Size); err != nil {
			return m, err
		}
		if uint64(m.Bytes)+(64<<20) > free {
			return m, errors.New("剩余空间不足，无法解压备份")
		}
		path := filepath.Join(dir, filepath.FromSlash(hdr.Name))
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return m, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|hdr.FileInfo().Mode()&0100)
		if err != nil {
			return m, err
		}
		fmt.Fprintf(digest, "%s\x00%d\x00", hdr.Name, hdr.Size)
		_, err = io.Copy(io.MultiWriter(f, digest), tr)
		if err = errors.Join(err, f.Close()); err != nil {
			return m, err
		}
		if err = os.Chtimes(path, time.Now(), hdr.ModTime); err != nil {
			return m, err
		}
	}
}
