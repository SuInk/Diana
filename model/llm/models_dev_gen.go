// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

//go:build ignore

// 生成随版本打包的 models.dev 快照：go generate ./model/llm（或 make models-dev）。
//
// 裁剪规则见 llm.BuildModelsDevSnapshot：只留 Diana 用得到的字段，同样的数据生成的
// 文件逐字节相同，不会凭空出 diff。
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/SuInk/diana/model/llm"
)

func main() {
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(llm.ModelsDevAPIURL)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Fatalf("GET %s: %s", llm.ModelsDevAPIURL, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		log.Fatal(err)
	}
	// 裁剪和压缩与运行时的远程刷新共用一套，打包快照和远程数据格式一致。
	snapshot, providers, models, err := llm.BuildModelsDevSnapshot(body)
	if err != nil {
		log.Fatal(err)
	}
	// Replace atomically: failed downloads or writes must leave the offline
	// fallback intact, including when builds refresh this snapshot automatically.
	if err := writeSnapshot(snapshot); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("models.dev snapshot: %d providers, %d models, %d bytes\n", providers, models, len(snapshot))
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
