// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build ignore

// 生成随版本打包的 models.dev 快照：go generate ./model/llm（或 make models-dev）。
//
// 只留 Diana 用得到的字段（服务商 API 地址、模型名称、模态、窗口、输出上限、思考档位和单价），
// 键按字母序、gzip 头不带时间，同样的数据生成的文件逐字节相同，不会凭空出 diff。
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

const source = "https://models.dev/api.json"

type limit struct {
	Context int64 `json:"context,omitempty"`
	Input   int64 `json:"input,omitempty"`
	Output  int64 `json:"output,omitempty"`
}

type modalities struct {
	Input  []string `json:"input,omitempty"`
	Output []string `json:"output,omitempty"`
}

// cost 是每百万 token 的美元单价，费用页按它把用量折算成钱。context_over_200k 是
// 输入超过 20 万 token 时整次调用改用的那一档。
type cost struct {
	Input           float64   `json:"input,omitempty"`
	Output          float64   `json:"output,omitempty"`
	CacheRead       float64   `json:"cache_read,omitempty"`
	CacheWrite      float64   `json:"cache_write,omitempty"`
	ContextOver200K *costTier `json:"context_over_200k,omitempty"`
}

type costTier struct {
	Input      float64 `json:"input,omitempty"`
	Output     float64 `json:"output,omitempty"`
	CacheRead  float64 `json:"cache_read,omitempty"`
	CacheWrite float64 `json:"cache_write,omitempty"`
}

type model struct {
	CanonicalModelID string          `json:"canonical_model_id,omitempty"`
	Name             string          `json:"name,omitempty"`
	ReasoningOptions json.RawMessage `json:"reasoning_options,omitempty"`
	Modalities       modalities      `json:"modalities,omitzero"`
	Limit            limit           `json:"limit,omitzero"`
	Cost             *cost           `json:"cost,omitempty"`
}

type provider struct {
	API    string           `json:"api,omitempty"`
	Models map[string]model `json:"models"`
}

func main() {
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(source)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Fatalf("GET %s: %s", source, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		log.Fatal(err)
	}
	var catalog map[string]provider
	if err := json.Unmarshal(body, &catalog); err != nil {
		log.Fatal(err)
	}
	if len(catalog) == 0 {
		log.Fatal("models.dev returned an empty catalog")
	}
	trimmed, err := json.Marshal(catalog)
	if err != nil {
		log.Fatal(err)
	}
	var out bytes.Buffer
	writer, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := writer.Write(trimmed); err != nil {
		log.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		log.Fatal(err)
	}
	// Replace atomically: failed downloads or writes must leave the offline
	// fallback intact, including when builds refresh this snapshot automatically.
	if err := writeSnapshot(out.Bytes()); err != nil {
		log.Fatal(err)
	}
	models := 0
	for _, item := range catalog {
		models += len(item.Models)
	}
	fmt.Printf("models.dev snapshot: %d providers, %d models, %d bytes\n", len(catalog), models, out.Len())
}

func writeSnapshot(body []byte) error {
	file, err := os.CreateTemp(".", ".models-dev-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(body); err != nil {
		file.Close()
		return err
	}
	if err := file.Chmod(0o644); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), "models_dev_snapshot.json.gz")
}
