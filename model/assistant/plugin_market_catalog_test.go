// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"
)

// 市场目录里的文字插件由控制台打包（frontend/src/market/catalog.ts 的 packageEntry），
// 前端测试只看得到包里有什么。这里按同样的内容打包，确认安装器真的收得下、重启后读得回。
func TestPluginMarketCatalogInstalls(t *testing.T) {
	raw, err := os.ReadFile("../../frontend/src/market/catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		ID, Name, Version, Description, Instructions, Repository string
		Permissions                                              []string
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("市场目录是空的")
	}
	for _, entry := range entries {
		if entry.Repository != "" {
			continue
		}
		t.Run(entry.ID, func(t *testing.T) {
			manifest, err := json.Marshal(map[string]any{
				"id": entry.ID, "name": entry.Name, "version": entry.Version,
				"description": entry.Description, "permissions": entry.Permissions, "entry": "SKILL.md",
			})
			if err != nil {
				t.Fatal(err)
			}
			description, err := json.Marshal(entry.Description)
			if err != nil {
				t.Fatal(err)
			}
			archive := entry.ID + "-" + entry.Version + ".zip"
			data := uploadTestZip(t, "", map[string]string{
				"diana.plugin.json": string(manifest),
				"SKILL.md":          fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s\n", entry.ID, description, entry.Instructions),
			})
			dataDir := t.TempDir()
			installer := NewRepoPluginInstaller(dataDir, nil)
			preview, err := installer.PreviewArchive(archive, data)
			if err != nil {
				t.Fatal(err)
			}
			got := preview.Manifest
			if got.ID != entry.ID || got.Name != entry.Name || got.Version != entry.Version || !slices.Equal(got.Permissions, entry.Permissions) {
				t.Fatalf("清单和市场记录不一致：%+v", got)
			}
			_, source, err := installer.InstallArchiveGuarded(archive, data, preview.Commit, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := LoadRepoPlugin(dataDir, source); err != nil {
				t.Fatalf("重启后读不回来：%v", err)
			}
		})
	}
}
