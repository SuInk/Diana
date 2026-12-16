// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

// 主人发本地文件按平台自己的上限走，不再统一卡 32 MB。
func TestOutboundFileLimitFollowsPlatform(t *testing.T) {
	cases := map[string]int64{
		PlatformTelegram:   50 << 20,
		PlatformQQOfficial: 100 << 20,
		PlatformOneBotV11:  200 << 20,
	}
	for platform, want := range cases {
		if got := outboundFileMaxBytes(platform); got != want {
			t.Fatalf("%s 上限 = %d MB，想要 %d MB", platform, got>>20, want>>20)
		}
	}

	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	root := AgentWorkspaceDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "big.zip")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// 40 MB：超过旧的 32 MB，但在 QQ 官方 100 MB 以内。
	if err := os.Truncate(path, 40<<20); err != nil {
		t.Fatal(err)
	}
	r := NewRuntime(BotConfig{Platform: PlatformQQOfficial}, newQQFakeAPI(t).channel(), NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformQQOfficial, Kind: EventKindPrivate, UserID: "U"}
	if _, err := r.prepareFinalizeFiles(context.Background(), event, true, []agent.FinalizeFile{{Path: "big.zip", As: "document"}}); err != nil {
		t.Fatalf("40 MB 文件应能发到 QQ 官方：%v", err)
	}
}
