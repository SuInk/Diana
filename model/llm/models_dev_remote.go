// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 远程刷新 models.dev 目录。打包快照只在发版时更新，中转站新上的模型要等下个版本
// 才认得出窗口、模态和单价；这里定时拉最新的一份换上去，做法同 opencode、Crush：
// 带 ETag 条件请求，落盘缓存，拉不到或数据不对就继续用手上那份。
const (
	ModelsDevAPIURL = "https://models.dev/api.json"
	// models.dev 一天更新若干次，6 小时足够跟上，全量约 7 MB，命中 ETag 时只回 304。
	modelsDevRefreshInterval   = 6 * time.Hour
	modelsDevRefreshStartDelay = 15 * time.Second
	modelsDevRefreshTimeout    = time.Minute
	modelsDevResponseLimit     = 64 << 20
	modelsDevCacheFile         = "models-dev.json.gz"
	modelsDevCacheMetaFile     = "models-dev.meta.json"
)

// ModelsDevRefreshOptions 配置远程刷新。CacheDir 为空时不落盘，每次启动从打包快照起步。
type ModelsDevRefreshOptions struct {
	URL        string
	CacheDir   string
	AppVersion string
	Interval   time.Duration
	Client     *http.Client
}

func (opts ModelsDevRefreshOptions) withDefaults() ModelsDevRefreshOptions {
	if opts.URL == "" {
		opts.URL = ModelsDevAPIURL
	}
	if opts.Interval <= 0 {
		opts.Interval = modelsDevRefreshInterval
	}
	if opts.Client == nil {
		opts.Client = http.DefaultClient
	}
	return opts
}

// modelsDevCacheMeta 记着落盘那份数据的来历。AppVersion 对不上就不用：新版本打包的
// 快照比旧缓存新，先用快照，等远程拉到再说（同 opencode 换版本即弃缓存）。
type modelsDevCacheMeta struct {
	ETag       string    `json:"etag,omitempty"`
	AppVersion string    `json:"app_version,omitempty"`
	FetchedAt  time.Time `json:"fetched_at"`
}

// RunRemoteRefresh 先装上版本对得上的落盘缓存，再定时拉取远程目录，直到 ctx 结束。
func (c *ModelsDevCatalog) RunRemoteRefresh(ctx context.Context, opts ModelsDevRefreshOptions) {
	opts = opts.withDefaults()
	meta := c.loadRemoteCache(opts)
	timer := time.NewTimer(modelsDevRefreshStartDelay)
	defer timer.Stop()
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		updated, err := c.refreshRemote(ctx, opts, &meta)
		switch {
		case err != nil && ctx.Err() == nil:
			// 离线部署每次都会失败，只在连续失败的第一次记日志。
			if !failing {
				log.Printf("llm: models.dev refresh failed, keeping current catalog: %v", err)
			}
			failing = true
		case err == nil:
			if failing || updated {
				log.Printf("llm: models.dev catalog refreshed (%d providers)", len(c.load().providers))
			}
			failing = false
		}
		timer.Reset(opts.Interval)
	}
}

// loadRemoteCache 装上落盘缓存，返回它的元数据；缓存不可用时返回空元数据，下次请求
// 不带 ETag，拿全量。
func (c *ModelsDevCatalog) loadRemoteCache(opts ModelsDevRefreshOptions) modelsDevCacheMeta {
	if opts.CacheDir == "" {
		return modelsDevCacheMeta{}
	}
	var meta modelsDevCacheMeta
	raw, err := os.ReadFile(filepath.Join(opts.CacheDir, modelsDevCacheMetaFile))
	if err != nil || json.Unmarshal(raw, &meta) != nil || meta.AppVersion != opts.AppVersion {
		return modelsDevCacheMeta{}
	}
	source, err := os.ReadFile(filepath.Join(opts.CacheDir, modelsDevCacheFile))
	if err != nil {
		return modelsDevCacheMeta{}
	}
	data, err := newModelsDevData(source)
	if err == nil {
		err = c.install(data)
	}
	if err != nil {
		log.Printf("llm: models.dev cache unusable, using bundled snapshot: %v", err)
		return modelsDevCacheMeta{}
	}
	return meta
}

// refreshRemote 拉一次远程目录。304 只续期，200 校验通过才替换并落盘。
func (c *ModelsDevCatalog) refreshRemote(ctx context.Context, opts ModelsDevRefreshOptions, meta *modelsDevCacheMeta) (bool, error) {
	opts = opts.withDefaults()
	ctx, cancel := context.WithTimeout(ctx, modelsDevRefreshTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, opts.URL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", DefaultOpenAICompatibleUserAgent)
	if meta.ETag != "" {
		req.Header.Set("If-None-Match", meta.ETag)
	}
	resp, err := opts.Client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	now := time.Now().UTC()
	if resp.StatusCode == http.StatusNotModified {
		meta.FetchedAt = now
		c.saveRemoteMeta(opts, *meta)
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("GET %s: %s", opts.URL, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsDevResponseLimit+1))
	if err != nil {
		return false, err
	}
	if len(body) > modelsDevResponseLimit {
		return false, fmt.Errorf("GET %s: response exceeds %d bytes", opts.URL, modelsDevResponseLimit)
	}
	source, _, _, err := BuildModelsDevSnapshot(body)
	if err != nil {
		return false, err
	}
	data, err := newModelsDevData(source)
	if err != nil {
		return false, err
	}
	if err := c.install(data); err != nil {
		return false, err
	}
	*meta = modelsDevCacheMeta{ETag: resp.Header.Get("ETag"), AppVersion: opts.AppVersion, FetchedAt: now}
	if opts.CacheDir != "" {
		if err := writeFileAtomic(filepath.Join(opts.CacheDir, modelsDevCacheFile), source); err != nil {
			log.Printf("llm: models.dev cache not saved: %v", err)
		} else {
			c.saveRemoteMeta(opts, *meta)
		}
	}
	return true, nil
}

// install 换上一份新数据。服务商数不到打包快照的一半，多半是上游出错返回了残缺
// 数据，拒收；打包快照解不开时（bundledProviders 为 0）只要求不是空的。
func (c *ModelsDevCatalog) install(data *modelsDevData) error {
	c.load()
	if len(data.providers) == 0 || len(data.providers) < c.bundledProviders/2 {
		return fmt.Errorf("models.dev catalog has %d providers, bundled snapshot has %d", len(data.providers), c.bundledProviders)
	}
	c.current.Store(data)
	return nil
}

func (c *ModelsDevCatalog) saveRemoteMeta(opts ModelsDevRefreshOptions, meta modelsDevCacheMeta) {
	if opts.CacheDir == "" {
		return
	}
	raw, err := json.Marshal(meta)
	if err == nil {
		err = writeFileAtomic(filepath.Join(opts.CacheDir, modelsDevCacheMetaFile), raw)
	}
	if err != nil {
		log.Printf("llm: models.dev cache meta not saved: %v", err)
	}
}

func writeFileAtomic(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(body); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// BuildModelsDevSnapshot 把 models.dev 的 api.json 裁成 Diana 用得到的字段（服务商
// API 地址、模型名称、模态、窗口、输出上限、思考档位和单价）并 gzip。键按字母序、
// gzip 头不带时间，同样的数据产出逐字节相同。打包快照的生成器和远程刷新共用它。
func BuildModelsDevSnapshot(body []byte) (snapshot []byte, providers, models int, err error) {
	var catalog map[string]modelsDevSnapshotProvider
	if err := json.Unmarshal(body, &catalog); err != nil {
		return nil, 0, 0, fmt.Errorf("decode models.dev catalog: %w", err)
	}
	if len(catalog) == 0 {
		return nil, 0, 0, errors.New("models.dev returned an empty catalog")
	}
	trimmed, err := json.Marshal(catalog)
	if err != nil {
		return nil, 0, 0, err
	}
	var out bytes.Buffer
	writer, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, 0, 0, err
	}
	if _, err := writer.Write(trimmed); err != nil {
		return nil, 0, 0, err
	}
	if err := writer.Close(); err != nil {
		return nil, 0, 0, err
	}
	for _, item := range catalog {
		models += len(item.Models)
	}
	return out.Bytes(), len(catalog), models, nil
}

type modelsDevSnapshotLimit struct {
	Context int64 `json:"context,omitempty"`
	Input   int64 `json:"input,omitempty"`
	Output  int64 `json:"output,omitempty"`
}

type modelsDevSnapshotModalities struct {
	Input  []string `json:"input,omitempty"`
	Output []string `json:"output,omitempty"`
}

// modelsDevSnapshotCost 是每百万 token 的美元单价，费用页按它把用量折算成钱。
// context_over_200k 是输入超过 20 万 token 时整次调用改用的那一档。
type modelsDevSnapshotCost struct {
	Input           float64                    `json:"input,omitempty"`
	Output          float64                    `json:"output,omitempty"`
	CacheRead       float64                    `json:"cache_read,omitempty"`
	CacheWrite      float64                    `json:"cache_write,omitempty"`
	ContextOver200K *modelsDevSnapshotCostTier `json:"context_over_200k,omitempty"`
}

type modelsDevSnapshotCostTier struct {
	Input      float64 `json:"input,omitempty"`
	Output     float64 `json:"output,omitempty"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

type modelsDevSnapshotModel struct {
	CanonicalModelID string                      `json:"canonical_model_id,omitempty"`
	Name             string                      `json:"name,omitempty"`
	ReasoningOptions json.RawMessage             `json:"reasoning_options,omitempty"`
	Modalities       modelsDevSnapshotModalities `json:"modalities,omitzero"`
	Limit            modelsDevSnapshotLimit      `json:"limit,omitzero"`
	Cost             *modelsDevSnapshotCost      `json:"cost,omitempty"`
}

type modelsDevSnapshotProvider struct {
	API    string                            `json:"api,omitempty"`
	Models map[string]modelsDevSnapshotModel `json:"models"`
}

// ModelsDevCacheDir 返回远程目录在数据目录下的缓存位置；数据目录为空时不落盘。
func ModelsDevCacheDir(dataDir string) string {
	if strings.TrimSpace(dataDir) == "" {
		return ""
	}
	return filepath.Join(dataDir, "cache", "models-dev")
}
