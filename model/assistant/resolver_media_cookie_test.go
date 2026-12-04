// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestPrepareYTDLPResolverArgsWritesTempNetscapeCookieFile(t *testing.T) {
	ctx := withResolverCredentials(context.Background(), resolverCredentials{
		BiliSessdata: "test-sessdata-value",
	})
	args, cleanup := prepareYTDLPResolverArgs(ctx, nil, "https://www.bilibili.com/video/BV1xx411c7mD")

	var cookiePath string
	for i := 0; i < len(args); i++ {
		if args[i] == "--add-header" && i+1 < len(args) && strings.HasPrefix(strings.ToLower(args[i+1]), "cookie:") {
			t.Fatalf("deprecated Cookie header still passed to yt-dlp: %v", args)
		}
		if args[i] == "--cookies" && i+1 < len(args) {
			cookiePath = args[i+1]
		}
	}
	if cookiePath == "" {
		t.Fatalf("expected --cookies temp file in args, got: %v", args)
	}
	raw, err := os.ReadFile(cookiePath)
	if err != nil {
		t.Fatalf("read temp cookie file: %v", err)
	}
	content := string(raw)
	if !strings.HasPrefix(content, "# Netscape HTTP Cookie File\n") {
		t.Fatalf("missing Netscape header: %q", content)
	}
	if !strings.Contains(content, ".bilibili.com\tTRUE\t/\tTRUE\t0\tSESSDATA\ttest-sessdata-value\n") {
		t.Fatalf("unexpected cookie file content: %q", content)
	}
	cleanup()
	if _, err := os.Stat(cookiePath); !os.IsNotExist(err) {
		t.Fatalf("temp cookie file not cleaned up: %v", err)
	}
}
