// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 真实 GitHub 测试默认跳过：DIANA_LIVE_GITHUB=1 且本机 gh 已登录。只读公开仓库、只生成草稿，
// 不向 GitHub 写入任何东西。目标 PR 可用 DIANA_LIVE_GITHUB_REPO / DIANA_LIVE_GITHUB_PR 指定。
func liveGitHubPullRequestTarget(t *testing.T) (string, int) {
	t.Helper()
	if os.Getenv("DIANA_LIVE_GITHUB") != "1" {
		t.Skip("set DIANA_LIVE_GITHUB=1 (with gh logged in) to read a real pull request")
	}
	repository := strings.TrimSpace(os.Getenv("DIANA_LIVE_GITHUB_REPO"))
	if repository == "" {
		t.Skip("set DIANA_LIVE_GITHUB_REPO=owner/repo to pick the repository to read")
	}
	number, _ := strconv.Atoi(strings.TrimSpace(os.Getenv("DIANA_LIVE_GITHUB_PR")))
	if number <= 0 {
		number = 85
	}
	return repository, number
}

func liveGitHubSettings(repository string) SettingValues {
	return SettingValues{
		repositoryPublishSettingAuthMode:   repositoryPublishAuthGH,
		repositoryPublishSettingAllowlist:  repository,
		repositoryPublishSettingUserAccess: "owner = " + repository,
		repositoryPublishSettingTimeout:    30,
	}
}

// 真实接口：get 读到 PR 的分支和统计，pull_files 分页读全文件并带回 patch。
func TestLiveRepositoryPullRequestReadsRealGitHub(t *testing.T) {
	repository, number := liveGitHubPullRequestTarget(t)
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	tool := newDianaGitHubTool(runtime, MessageEvent{Kind: EventKindPrivate, UserID: "owner", RawMessage: "看 PR"},
		newRepositoryPublishPlugin(&http.Client{Timeout: 60 * time.Second}, "https://api.github.com"), liveGitHubSettings(repository))

	get := runRepositoryPublishToolOnce(t, tool, map[string]any{"operation": "get", "repository": repository, "number": number})
	if !get.OK || get.PullRequest == nil || get.PullRequest.HeadRef == "" || get.PullRequest.ChangedFiles == 0 {
		t.Fatalf("get=%#v", get)
	}
	t.Logf("get：%s；head=%s base=%s +%d -%d files=%d reviews=%d comments=%d", get.Message, get.PullRequest.HeadRef, get.PullRequest.BaseRef, get.PullRequest.Additions, get.PullRequest.Deletions, get.PullRequest.ChangedFiles, len(get.Reviews), len(get.Comments))

	files := runRepositoryPublishToolOnce(t, tool, map[string]any{"operation": "pull_files", "repository": repository, "number": number})
	if !files.OK || len(files.Files) != get.PullRequest.ChangedFiles {
		t.Fatalf("pull_files ok=%v files=%d want=%d msg=%q", files.OK, len(files.Files), get.PullRequest.ChangedFiles, files.Message)
	}
	withPatch := 0
	for _, file := range files.Files {
		if file.Patch != "" {
			withPatch++
		}
	}
	if withPatch == 0 {
		t.Fatal("没有任何文件带回 patch")
	}
	focus := files.Files[0].Path
	focused := runRepositoryPublishToolOnce(t, tool, map[string]any{"operation": "pull_files", "repository": repository, "number": number, "paths": []any{focus}})
	if !focused.OK || len(focused.Files) != 1 || focused.Files[0].Path != focus {
		t.Fatalf("focused=%#v", focused.Files)
	}
	t.Logf("pull_files：%d 个文件，%d 个带 patch；paths=%s 时 patch %d 字符", len(files.Files), withPatch, focus, len([]rune(focused.Files[0].Patch)))

	readable := ""
	for _, candidate := range files.Files {
		if candidate.Status != "removed" && candidate.Patch != "" {
			readable = candidate.Path
			break
		}
	}
	file := runRepositoryPublishToolOnce(t, tool, map[string]any{"operation": "read_file", "repository": repository, "number": number, "path": readable})
	if !file.OK || file.File == nil || file.File.Ref != get.PullRequest.HeadSHA || !strings.HasPrefix(file.File.Content, "1| ") {
		t.Fatalf("read_file=%#v msg=%q", file.File, file.Message)
	}
	t.Logf("read_file：%s", file.Message)

	issue := runRepositoryPublishToolOnce(t, tool, map[string]any{"operation": "review", "repository": repository, "number": number, "body": "live test draft"})
	if issue.Outcome != "draft_pending" {
		t.Fatalf("review 应只生成草稿：%#v", issue)
	}
}
