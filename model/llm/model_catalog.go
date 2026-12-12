// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package llm

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"log"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

// models.dev 的数据随版本打包，离线部署和测试都用这一份。更新快照跑 `make models-dev`
// （即 go generate），它拉取 https://models.dev/api.json，保留名称、模态、窗口、输出
// 上限、思考档位和单价，gzip 后写进仓库。运行时 RunRemoteRefresh 再定时拉最新的一份
// 换上去（见 models_dev_remote.go），拉不到就一直用打包的。
// 数据来自 sst/models.dev，MIT 许可。
//
//go:generate go run models_dev_gen.go
//go:embed models_dev_snapshot.json.gz
var modelsDevSnapshot []byte

// ModelsDevCatalog 给模型列表补上 /models 接口常常不给的模态和 token 上限，也是查价、
// 认思考档位和包月套餐的依据。数据先取随版本打包的快照，远程刷新成功后整份替换。
type ModelsDevCatalog struct {
	once sync.Once
	// source 是随版本打包的快照（gzip），第一次用到时解开。
	source  []byte
	current atomic.Pointer[modelsDevData]
	// bundledProviders 是打包快照里的服务商数，远程数据少于它一半就当作残缺不用。
	bundledProviders int
}

// modelsDevData 是某一份 models.dev 数据解析后的全部索引。远程刷新时整份替换，
// 读的一方拿到哪份就一直用哪份，不会读到新旧混在一起的状态。
type modelsDevData struct {
	// source 是这份数据的 gzip 原文，查价索引第一次用到时才从它解出来。
	source    []byte
	providers map[string]map[string]ModelInfo
	// apis 是 models.dev 给每个服务商登记的 API 地址，用来按配置里的地址认出服务商。
	apis                    map[string]string
	reasoningOnce           sync.Once
	reasoningIndex          map[string][]string
	canonicalReasoningIndex map[string][]string
	prices                  modelPriceIndex
}

// sharedModelsDevCatalog 是进程里唯一的一份，同步模型列表时用它补全模态和上限。
var sharedModelsDevCatalog = &ModelsDevCatalog{source: modelsDevSnapshot}

// SharedModelsDevCatalog 返回进程共用的 models.dev 目录。
func SharedModelsDevCatalog() *ModelsDevCatalog {
	return sharedModelsDevCatalog
}

// newModelsDevCatalogFromJSON 用一份 api.json 格式的数据建目录，测试用。
func newModelsDevCatalogFromJSON(body []byte) *ModelsDevCatalog {
	catalog := &ModelsDevCatalog{}
	catalog.once.Do(func() {})
	providers, apis, _ := decodeModelsDevCatalog(body)
	catalog.current.Store(&modelsDevData{providers: providers, apis: apis})
	return catalog
}

// load 返回当前生效的那份数据。第一次用到时解开打包快照；解不开只记一条日志，按
// 「目录里什么都没有」处理。远程数据已经换上的话不再碰打包快照。
func (c *ModelsDevCatalog) load() *modelsDevData {
	c.once.Do(func() {
		if len(c.source) == 0 {
			return
		}
		data, err := newModelsDevData(c.source)
		if err != nil {
			log.Printf("llm: bundled models.dev snapshot unreadable: %v", err)
			return
		}
		c.bundledProviders = len(data.providers)
		c.current.CompareAndSwap(nil, data)
	})
	if data := c.current.Load(); data != nil {
		return data
	}
	return &modelsDevData{}
}

func (c *ModelsDevCatalog) data() (map[string]map[string]ModelInfo, map[string]string) {
	data := c.load()
	return data.providers, data.apis
}

// newModelsDevData 解开一份 gzip 快照并建好索引。
func newModelsDevData(source []byte) (*modelsDevData, error) {
	reader, err := gzip.NewReader(bytes.NewReader(source))
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	providers, apis, err := decodeModelsDevCatalog(body)
	if err != nil {
		return nil, err
	}
	return &modelsDevData{source: source, providers: providers, apis: apis}, nil
}

// Enrich 给同步下来的模型列表补名称、模态和 token 上限；列表里已有的值不覆盖。
func (c *ModelsDevCatalog) Enrich(_ context.Context, cfg ProviderConfig, models []ModelInfo) []ModelInfo {
	if c == nil || len(models) == 0 {
		return append([]ModelInfo(nil), models...)
	}
	catalog, apis := c.data()
	providers := modelsDevProviderIDs(cfg, apis)
	if len(providers) == 0 {
		return append([]ModelInfo(nil), models...)
	}
	out := append([]ModelInfo(nil), models...)
	for index := range out {
		for _, provider := range providers {
			info, ok := catalog[provider][out[index].ID]
			if !ok {
				continue
			}
			if out[index].Name == "" {
				out[index].Name = info.Name
			}
			if len(out[index].InputModalities) == 0 {
				out[index].InputModalities = append([]string(nil), info.InputModalities...)
			}
			if len(out[index].OutputModalities) == 0 {
				out[index].OutputModalities = append([]string(nil), info.OutputModalities...)
			}
			if out[index].ContextWindowTokens == 0 {
				out[index].ContextWindowTokens = info.ContextWindowTokens
			}
			if out[index].MaxInputTokens == 0 {
				out[index].MaxInputTokens = info.MaxInputTokens
			}
			if out[index].MaxOutputTokens == 0 {
				out[index].MaxOutputTokens = info.MaxOutputTokens
			}
			break
		}
	}
	return out
}

func decodeModelsDevCatalog(body []byte) (map[string]map[string]ModelInfo, map[string]string, error) {
	var payload map[string]struct {
		API    string `json:"api"`
		Models map[string]struct {
			CanonicalModelID string `json:"canonical_model_id"`
			Name             string `json:"name"`
			ReasoningOptions []struct {
				Type   string   `json:"type"`
				Values []string `json:"values"`
			} `json:"reasoning_options"`
			Modalities struct {
				Input  []string `json:"input"`
				Output []string `json:"output"`
			} `json:"modalities"`
			Limit struct {
				Context int64 `json:"context"`
				Input   int64 `json:"input"`
				Output  int64 `json:"output"`
			} `json:"limit"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, nil, err
	}
	out := make(map[string]map[string]ModelInfo, len(payload))
	apis := make(map[string]string, len(payload))
	for providerID, provider := range payload {
		if api := strings.TrimSpace(provider.API); api != "" {
			apis[providerID] = api
		}
		models := make(map[string]ModelInfo, len(provider.Models))
		for modelID, model := range provider.Models {
			var efforts []string
			for _, option := range model.ReasoningOptions {
				if option.Type == "effort" {
					efforts = append(efforts, option.Values...)
				}
			}
			models[modelID] = ModelInfo{
				CanonicalModelID:    model.CanonicalModelID,
				ReasoningEfforts:    knownReasoningEfforts(efforts),
				ID:                  modelID,
				Name:                model.Name,
				InputModalities:     normalizeModalities(model.Modalities.Input),
				OutputModalities:    normalizeModalities(model.Modalities.Output),
				ContextWindowTokens: model.Limit.Context,
				MaxInputTokens:      model.Limit.Input,
				MaxOutputTokens:     model.Limit.Output,
			}
		}
		out[providerID] = models
	}
	return out, apis, nil
}

// modelsDevProviderIDs 认出这套配置对应 models.dev 里的哪家服务商：先看内置的几家
// 官方地址，再拿配置的 API 地址去比 models.dev 给每家登记的 api（主机名相同即算，
// 路径也对得上的排前面，区分智谱的普通和编程套餐这类同主机的两家）。
func modelsDevProviderIDs(cfg ProviderConfig, apis map[string]string) []string {
	ids := modelsDevProviderCandidates(cfg)
	if !cfg.Provider.IsOpenAICompatible() && cfg.Provider != ProviderAnthropic || strings.TrimSpace(cfg.BaseURL) == "" {
		return ids
	}
	base, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
	if err != nil || base.Hostname() == "" {
		return ids
	}
	host := strings.ToLower(base.Hostname())
	path := strings.TrimRight(strings.ToLower(base.Path), "/")
	var exact, sameHost []string
	for id, api := range apis {
		parsed, err := url.Parse(api)
		if err != nil || strings.ToLower(parsed.Hostname()) != host || slices.Contains(ids, id) {
			continue
		}
		apiPath := strings.TrimRight(strings.ToLower(parsed.Path), "/")
		if apiPath != "" && strings.HasPrefix(path, apiPath) {
			exact = append(exact, id)
		} else {
			sameHost = append(sameHost, id)
		}
	}
	slices.Sort(exact)
	slices.Sort(sameHost)
	return append(append(ids, exact...), sameHost...)
}

func modelsDevProviderCandidates(cfg ProviderConfig) []string {
	switch cfg.Provider {
	case ProviderGemini:
		return []string{"google"}
	case ProviderAnthropic:
		return []string{"anthropic"}
	case ProviderOpenAIChat, ProviderOpenAIResponses, ProviderOpenAICompatible:
		if strings.TrimSpace(cfg.BaseURL) == "" {
			return []string{"openai"}
		}
		parsed, err := url.Parse(strings.TrimSpace(cfg.BaseURL))
		if err != nil {
			return nil
		}
		host := strings.ToLower(parsed.Hostname())
		path := strings.ToLower(parsed.Path)
		switch {
		case host == "opencode.ai" && strings.Contains(path, "/go/"):
			return []string{"opencode-go", "opencode"}
		case host == "opencode.ai":
			return []string{"opencode"}
		case host == "api.openai.com":
			return []string{"openai"}
		case host == "api.deepseek.com":
			return []string{"deepseek"}
		case host == "generativelanguage.googleapis.com":
			return []string{"google"}
		case host == "openrouter.ai":
			return []string{"openrouter"}
		}
	}
	return nil
}
