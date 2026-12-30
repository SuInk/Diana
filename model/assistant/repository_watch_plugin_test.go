// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type repositoryWatchTestGitHub struct {
	mu              sync.Mutex
	commits         []map[string]any
	pullRequests    []map[string]any
	pullFiles       map[int][]map[string]any
	releases        []map[string]any
	starCount       int
	events          []map[string]any
	token           string
	commitCalls     int
	pullCalls       int
	releaseCalls    int
	pullCommits     map[int][]map[string]any
	starCalls       int
	eventCalls      int
	diffCalls       int
	pullFileCalls   int
	failCommits     bool
	failReleases    bool
	issues          []map[string]any
	issueEvents     []map[string]any
	issueCalls      int
	pullCommitCalls int
	issueEventCal   int
	failIssueEvts   bool
	private         bool
}

func (s *repositoryWatchTestGitHub) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.token != "" && r.Header.Get("Authorization") != "Bearer "+s.token {
		http.Error(w, `{"message":"bad token"}`, http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if strings.HasSuffix(r.URL.Path, "/comments") {
		_, _ = w.Write([]byte("[]"))
		return
	}
	// PR 的 commits 必须排在仓库 commits 前面：两者路径都以 /commits 结尾。
	if strings.Contains(r.URL.Path, "/pulls/") && strings.HasSuffix(r.URL.Path, "/commits") {
		var number int
		_, _ = fmt.Sscanf(r.URL.Path, "/repos/acme/demo/pulls/%d/commits", &number)
		s.pullCommitCalls++
		_ = json.NewEncoder(w).Encode(s.pullCommits[number])
		return
	}
	if strings.HasSuffix(r.URL.Path, "/commits") {
		s.commitCalls++
		if s.failCommits {
			http.Error(w, `{"message":"commit endpoint unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(s.commits)
		return
	}
	if strings.Contains(r.URL.Path, "/compare/") {
		s.diffCalls++
		commits := slices.Clone(s.commits)
		slices.Reverse(commits)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":        "ahead",
			"total_commits": len(commits),
			"commits":       commits,
			"ahead_by":      1,
			"files": []map[string]any{{
				"filename": "model/assistant/runtime.go", "status": "modified",
				"additions": 4, "deletions": 1, "changes": 5,
				"patch": "@@ -1 +1 @@\n-old\n+new",
			}},
		})
		return
	}
	if strings.Contains(r.URL.Path, "/pulls/") && strings.HasSuffix(r.URL.Path, "/files") {
		s.pullFileCalls++
		var number int
		_, _ = fmt.Sscanf(r.URL.Path, "/repos/acme/demo/pulls/%d/files", &number)
		_ = json.NewEncoder(w).Encode(s.pullFiles[number])
		return
	}
	if strings.HasSuffix(r.URL.Path, "/pulls") {
		s.pullCalls++
		_ = json.NewEncoder(w).Encode(s.pullRequests)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/releases") {
		s.releaseCalls++
		if s.failReleases {
			http.Error(w, `{"message":"release endpoint unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(s.releases)
		return
	}
	// 仓库级 issue 事件要排在 star 的 /events 之前：两者路径都以 /events 结尾。
	if strings.HasSuffix(r.URL.Path, "/issues/events") {
		s.issueEventCal++
		if s.failIssueEvts {
			http.Error(w, `{"message":"issue events unavailable"}`, http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(s.issueEvents)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/events") {
		s.eventCalls++
		_ = json.NewEncoder(w).Encode(s.events)
		return
	}
	if strings.HasSuffix(r.URL.Path, "/issues") {
		s.issueCalls++
		_ = json.NewEncoder(w).Encode(s.issues)
		return
	}
	if r.URL.Path == "/repos/acme/demo" {
		s.starCalls++
		_ = json.NewEncoder(w).Encode(map[string]any{"stargazers_count": s.starCount, "html_url": "https://github.com/acme/demo", "description": "A repository used to test delivery behavior.", "private": s.private})
		return
	}
	http.NotFound(w, r)
}

func stargazerLogins(users []repositoryWatchStargazer) []string {
	out := make([]string, 0, len(users))
	for _, user := range users {
		out = append(out, user.Login)
	}
	return out
}

// repositoryWatchStarEventPayload 模拟 Events API 里的一条 WatchEvent。
func repositoryWatchStarEventPayload(id, login string, createdAt time.Time) map[string]any {
	return map[string]any{
		"id":         id,
		"type":       "WatchEvent",
		"created_at": createdAt.UTC().Format(time.RFC3339),
		"actor":      map[string]any{"login": login},
		"payload":    map[string]any{"action": "started"},
	}
}

// repositoryWatchStarEvents 按 GitHub 的顺序（新的在前）造一串 star 事件，
// 传入顺序是从旧到新。
func repositoryWatchStarEvents(logins ...string) []map[string]any {
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	out := make([]map[string]any, 0, len(logins))
	for index, login := range logins {
		out = append(out, repositoryWatchStarEventPayload("e"+login, login, base.Add(time.Duration(index)*time.Hour)))
	}
	slices.Reverse(out)
	return out
}

func repositoryWatchCommitPayload(sha, title string) map[string]any {
	return map[string]any{
		"sha": sha, "html_url": "https://github.com/acme/demo/commit/" + sha,
		"commit": map[string]any{
			"message": title + "\n\nbody",
			"author":  map[string]any{"name": "Diana", "date": "2026-08-13T00:00:00Z"},
		},
		"author": map[string]any{"login": "diana"},
	}
}

func repositoryWatchReleasePayload(tag, name string) map[string]any {
	id, published := 1, "2026-08-13T00:00:00Z"
	if tag == "v1.1.0" {
		id, published = 2, "2026-08-14T00:00:00Z"
	}
	return map[string]any{
		"id":       id,
		"tag_name": tag, "name": name, "body": "完整更新说明",
		"html_url":     "https://github.com/acme/demo/releases/tag/" + tag,
		"published_at": published, "draft": false,
	}
}

func repositoryWatchPullPayload(number int, title, state, mergeSHA, updatedAt string) map[string]any {
	var mergedAt any
	if state == "merged" {
		mergedAt = updatedAt
		state = "closed"
	}
	return map[string]any{
		"number": number, "title": title, "body": "PR 的设计说明", "state": state,
		"html_url":   "https://github.com/acme/demo/pull/" + fmt.Sprint(number),
		"created_at": "2026-08-13T00:00:00Z", "updated_at": updatedAt, "merged_at": mergedAt,
		"merge_commit_sha": mergeSHA, "user": map[string]any{"login": "diana"},
		"base": map[string]any{"ref": "main"}, "head": map[string]any{"ref": "feature"},
	}
}

func TestNormalizeGitHubRepository(t *testing.T) {
	for _, raw := range []string{"SuInk/Diana", "https://github.com/SuInk/Diana", "https://github.com/SuInk/Diana.git"} {
		got, err := normalizeGitHubRepository(raw)
		if err != nil || got != "SuInk/Diana" {
			t.Fatalf("normalize %q = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"", "github.com/a", "https://example.com/a/b", "a/b/c", "a/../b"} {
		if _, err := normalizeGitHubRepository(raw); err == nil {
			t.Fatalf("invalid repository %q was accepted", raw)
		}
	}
}

func TestDefaultPluginManagerIncludesRepositoryWatch(t *testing.T) {
	manager := NewDefaultPluginManager()
	state, ok := manager.Get(repositoryWatchPluginID)
	if !ok || !state.Installed || !state.Enabled || !state.Manifest.BuiltIn || !state.Manifest.Official {
		t.Fatalf("repository watch plugin state=%#v found=%v", state, ok)
	}
	plugin, settings, enabled := manager.PluginWithSettings(repositoryWatchPluginID, nil)
	if !enabled || plugin == nil || settings.Int(repositoryWatchSettingTimeout, 0) != repositoryWatchDefaultTimeoutSeconds {
		t.Fatalf("plugin=%T settings=%#v enabled=%v", plugin, settings, enabled)
	}
	if !manager.CanAskAgent(repositoryWatchPluginID, nil, nil) || !manager.CanAskAgent(resolverPluginID, map[string]bool{resolverPluginID: true}, nil) {
		t.Fatal("repository watch and resolver must opt into Agent replies")
	}
	if manager.CanAskAgent(messageHistoryPluginID, nil, nil) {
		t.Fatal("plugins without the capability must not expose Agent replies")
	}
	if _, err := manager.UpdateSettings(repositoryWatchPluginID, map[string]any{pluginSettingAskAgent: false}); err != nil {
		t.Fatal(err)
	}
	if manager.CanAskAgent(repositoryWatchPluginID, nil, nil) {
		t.Fatal("disabled repository Agent reply setting was ignored")
	}
}

func TestRepositoryWatchIntervalPolicyDependsOnToken(t *testing.T) {
	tests := []struct {
		name     string
		settings SettingValues
		want     time.Duration
	}{
		{name: "anonymous", want: time.Hour},
		{name: "authenticated", settings: SettingValues{repositoryWatchSettingToken: "secret"}, want: time.Minute},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			interval, err := parseRepositoryWatchInterval("", test.settings)
			if err != nil || interval != test.want {
				t.Fatalf("interval=%s err=%v", interval, err)
			}
			if interval, err := parseRepositoryWatchInterval("30s", test.settings); err != nil || interval != 30*time.Second {
				t.Fatalf("custom interval=%s err=%v", interval, err)
			}
		})
	}
	if _, err := parseRepositoryWatchInterval("8761h", nil); err == nil {
		t.Fatal("interval above 365 days was accepted")
	}
}

func TestRepositoryWatchPluginBuildsBaselineAndChanges(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		token:    "secret",
		commits:  []map[string]any{repositoryWatchCommitPayload("old-sha", "initial")},
		releases: []map[string]any{repositoryWatchReleasePayload("v1.0.0", "First")},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	settings := SettingValues{repositoryWatchSettingToken: "secret", repositoryWatchSettingTimeout: 5, repositoryWatchSettingLimit: 12}

	baseline, err := plugin.snapshot(context.Background(), "acme/demo", "main", true, true, settings)
	if err != nil || baseline.CommitSHA != "old-sha" || baseline.ReleaseTag != "v1.0.0" {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}

	github.mu.Lock()
	github.commits = []map[string]any{
		repositoryWatchCommitPayload("new-sha", "fix delivery"),
		repositoryWatchCommitPayload("old-sha", "initial"),
	}
	github.releases = []map[string]any{
		repositoryWatchReleasePayload("v1.1.0", "Second"),
		repositoryWatchReleasePayload("v1.0.0", "First"),
	}
	github.mu.Unlock()
	change, err := plugin.check(context.Background(), "acme/demo", "main", baseline.CommitSHA, baseline.ReleaseTag, true, true, settings)
	if err != nil {
		t.Fatal(err)
	}
	if change.Snapshot.CommitSHA != "new-sha" || change.Snapshot.ReleaseTag != "v1.1.0" || len(change.Commits) != 1 || len(change.Releases) != 1 {
		t.Fatalf("change=%#v", change)
	}
}

func TestRepositoryWatchPluginClassifiesPullRequestsStarsAndReadsDiffs(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits:      []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
		pullRequests: []map[string]any{repositoryWatchPullPayload(1, "initial PR", "open", "", "2026-08-13T00:00:00Z")},
		releases:     []map[string]any{repositoryWatchReleasePayload("v1.0.0", "First")},
		starCount:    10,
		events:       repositoryWatchStarEvents("u01", "u02"),
		pullFiles:    map[int][]map[string]any{},
		pullCommits:  map[int][]map[string]any{},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{Commits: true, PullRequests: true, Releases: true, Stars: true}

	baseline, err := plugin.snapshotSelected(context.Background(), "acme/demo", "main", selection, nil)
	if err != nil || baseline.CommitSHA != "base-sha" || baseline.PullRequestCursor == "" || baseline.ReleaseTag != "v1.0.0" || baseline.StarCount != 10 || !baseline.HasStarCount {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}
	// 建订阅时就要把事件游标记下来，否则第一轮会把仓库历史上的 star 全播一遍。
	if baseline.StarEventID != "eu02" {
		t.Fatalf("baseline star cursor=%q", baseline.StarEventID)
	}

	github.mu.Lock()
	github.commits = []map[string]any{
		repositoryWatchCommitPayload("direct-sha", "improve watcher"),
		repositoryWatchCommitPayload("merge-sha", "merge pull request"),
		repositoryWatchCommitPayload("base-sha", "initial"),
	}
	github.pullRequests = []map[string]any{
		repositoryWatchPullPayload(2, "add PR classification", "merged", "merge-sha", "2026-08-14T00:00:00Z"),
		repositoryWatchPullPayload(1, "initial PR", "open", "", "2026-08-13T00:00:00Z"),
	}
	github.releases = []map[string]any{
		repositoryWatchReleasePayload("v1.1.0", "Second"),
		repositoryWatchReleasePayload("v1.0.0", "First"),
	}
	github.starCount = 13
	github.events = repositoryWatchStarEvents("u01", "u02", "u11", "u12", "u13")
	github.mu.Unlock()

	change, err := plugin.checkSelected(context.Background(), "acme/demo", "main", baseline, selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(change.Commits) != 1 || change.Commits[0].SHA != "direct-sha" {
		t.Fatalf("commits were not classified: %#v", change.Commits)
	}
	if len(change.PullRequests) != 1 || change.PullRequests[0].Status != "merged" {
		t.Fatalf("pull requests=%#v", change.PullRequests)
	}
	// 这一轮没有人要读 diff（selection.Diff 未置位），就不该去拉：compare 和
	// PR files 都是白花的请求。
	github.mu.Lock()
	diffCalls, fileCalls := github.diffCalls, github.pullFileCalls
	github.mu.Unlock()
	if diffCalls != 0 || fileCalls != 0 {
		t.Fatalf("unused diff was fetched: compare=%d pull files=%d", diffCalls, fileCalls)
	}
	if change.Stars == nil || change.Stars.Previous != 10 || change.Stars.Current != 13 || change.Stars.Delta != 3 {
		t.Fatalf("stars=%#v", change.Stars)
	}
	if got := stargazerLogins(change.Stars.AddedUsers); !slices.Equal(got, []string{"u11", "u12", "u13"}) {
		t.Fatalf("added stargazers=%#v", got)
	}
	if change.Snapshot.StarCount != 13 || change.Snapshot.StarEventID != "eu13" || change.Snapshot.PullRequestCursor == baseline.PullRequestCursor {
		t.Fatalf("snapshot=%#v", change.Snapshot)
	}
	rendered := renderRepositoryWatchChanges(change)
	for _, want := range []string{"作者：diana", "PR #2（已合并）", "Release v1.1.0", "Star +3（10 → 13）", "@u11、@u12、@u13"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered changes missing %q: %s", want, rendered)
		}
	}
}

func TestRepositoryWatchCommitLimitOnlyMarksActualOverflow(t *testing.T) {
	github := &repositoryWatchTestGitHub{}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	settings := SettingValues{repositoryWatchSettingLimit: 12}

	commits := make([]map[string]any, 0, 14)
	for index := 12; index >= 1; index-- {
		sha := fmt.Sprintf("new-%02d", index)
		commits = append(commits, repositoryWatchCommitPayload(sha, sha))
	}
	commits = append(commits, repositoryWatchCommitPayload("cursor", "previous checkpoint"))
	github.commits = commits

	change, err := plugin.check(context.Background(), "acme/demo", "main", "cursor", "", true, false, settings)
	if err != nil {
		t.Fatal(err)
	}
	if len(change.Commits) != 12 || change.Truncated {
		t.Fatalf("exact-limit change=%#v", change)
	}

	github.mu.Lock()
	github.commits = append([]map[string]any{repositoryWatchCommitPayload("new-13", "new-13")}, commits...)
	github.mu.Unlock()
	change, err = plugin.check(context.Background(), "acme/demo", "main", "cursor", "", true, false, settings)
	if err != nil {
		t.Fatal(err)
	}
	if len(change.Commits) != 12 || !change.Truncated || change.Snapshot.CommitSHA != "new-13" {
		t.Fatalf("overflow change=%#v", change)
	}
}

func TestRepositoryWatchMissingCursorDoesNotMarkShortResultTruncated(t *testing.T) {
	github := &repositoryWatchTestGitHub{commits: []map[string]any{
		repositoryWatchCommitPayload("new-03", "third"),
		repositoryWatchCommitPayload("new-02", "second"),
		repositoryWatchCommitPayload("new-01", "first"),
	}}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)

	change, err := plugin.check(context.Background(), "acme/demo", "main", "rewritten-cursor", "", true, false, SettingValues{repositoryWatchSettingLimit: 12})
	if err != nil {
		t.Fatal(err)
	}
	if len(change.Commits) != 3 || change.Truncated || change.Snapshot.CommitSHA != "new-03" {
		t.Fatalf("missing-cursor short change=%#v", change)
	}
}

func TestRenderRepositoryWatchChangesAlwaysIncludesEveryFetchedCommit(t *testing.T) {
	change := repositoryWatchChange{
		Commits: []repositoryWatchCommit{
			{SHA: "1111111aaaa", Title: "first", URL: "https://example.test/1"},
			{SHA: "2222222bbbb", Title: "second", URL: "https://example.test/2"},
			{SHA: "3333333cccc", Title: "third", URL: "https://example.test/3"},
		},
		Releases:  []repositoryWatchRelease{{Tag: "v1.2.3", Name: "Stable", URL: "https://example.test/release"}},
		Truncated: true,
	}
	result := renderRepositoryWatchChanges(change)
	for _, want := range []string{"Commit 1111111\nfirst", "Commit 2222222\nsecond", "Commit 3333333\nthird", "Release v1.2.3", "Stable", "本次只展示了部分最新提交。"} {
		if !strings.Contains(result, want) {
			t.Fatalf("rendered changes missing %q: %s", want, result)
		}
	}
}

func TestRenderRepositoryWatchChangesUsesChatFriendlyIssueAndStarFormat(t *testing.T) {
	change := repositoryWatchChange{
		Issues: []repositoryWatchIssue{{
			Number: 128, Title: "修复通知格式", Author: "alice", Status: "opened",
			URL: "https://github.com/acme/demo/issues/128", CreatedAt: time.Date(2026, 8, 18, 0, 16, 29, 0, time.UTC),
		}},
		Stars: &repositoryWatchStarChange{
			Previous: 128, Current: 135, Delta: 7,
			AddedUsers: []repositoryWatchStargazer{
				{Login: "alice"}, {Login: "bob"}, {Login: "carol"}, {Login: "dave"}, {Login: "eve"}, {Login: "frank"}, {Login: "grace"},
			},
			DetectedAt: time.Date(2026, 8, 18, 0, 30, 0, 0, time.UTC), URL: "https://github.com/acme/demo",
		},
	}

	rendered := renderRepositoryWatchChanges(change)
	for _, want := range []string{"Issue #128（新建）", "作者：alice", "创建于 ", "Star +7（128 → 135）", "@alice、@bob、@carol、@dave、@eve 等 2 人"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("rendered changes missing %q: %s", want, rendered)
		}
	}
	for _, unwanted := range []string{"###", "**", "`"} {
		if strings.Contains(rendered, unwanted) {
			t.Fatalf("rendered changes contain markdown %q: %s", unwanted, rendered)
		}
	}
}

func TestLimitRepositoryWatchChangeKeepsNewestItemsUpToTheLimit(t *testing.T) {
	change := repositoryWatchChange{
		Commits: []repositoryWatchCommit{
			{SHA: "new-sha", Title: "newest", PushedAt: time.Date(2026, 8, 17, 12, 34, 56, 0, time.UTC)},
			{SHA: "mid-sha", Title: "middle"},
			{SHA: "old-sha", Title: "older"},
		},
		PullRequests: []repositoryWatchPullRequest{{Number: 2}, {Number: 1}},
		Releases:     []repositoryWatchRelease{{Tag: "v2.0.0"}, {Tag: "v1.0.0"}},
	}

	// 上限足够大时一条都不裁。
	full := limitRepositoryWatchChange(change, 10)
	if len(full.Commits) != 3 || full.Truncated || full.OmittedCommits != 0 {
		t.Fatalf("full commits=%#v truncated=%v omitted=%d", full.Commits, full.Truncated, full.OmittedCommits)
	}
	if rendered := renderRepositoryWatchChanges(full); !strings.Contains(rendered, "older") {
		t.Fatalf("oldest commit dropped without a limit: %s", rendered)
	}

	latest := limitRepositoryWatchChange(change, 1)
	if len(latest.Commits) != 1 || latest.Commits[0].SHA != "new-sha" || !latest.Truncated || latest.OmittedCommits != 2 {
		t.Fatalf("latest commits=%#v omitted=%d", latest.Commits, latest.OmittedCommits)
	}
	if len(latest.PullRequests) != 1 || latest.PullRequests[0].Number != 2 {
		t.Fatalf("latest pull requests=%#v", latest.PullRequests)
	}
	if len(latest.Releases) != 1 || latest.Releases[0].Tag != "v2.0.0" {
		t.Fatalf("latest releases=%#v", latest.Releases)
	}
	rendered := renderRepositoryWatchChanges(latest)
	if !strings.Contains(rendered, formatRepositoryWatchTime(latest.Commits[0].PushedAt)) {
		t.Fatalf("rendered timestamp missing: %s", rendered)
	}
	if !strings.Contains(rendered, "还有 2 个提交未列出。") {
		t.Fatalf("omitted-commit notice missing: %s", rendered)
	}
}

func TestRepositoryWatchPluginDetectsFirstReleaseAfterEmptyBaseline(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits: []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)

	baseline, err := plugin.snapshot(context.Background(), "acme/demo", "", true, true, nil)
	if err != nil || baseline.ReleaseTag != repositoryWatchNoReleaseCursor {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}
	github.mu.Lock()
	github.releases = []map[string]any{repositoryWatchReleasePayload("v1.0.0", "First")}
	github.mu.Unlock()
	change, err := plugin.check(context.Background(), "acme/demo", "", baseline.CommitSHA, baseline.ReleaseTag, false, true, nil)
	if err != nil || len(change.Releases) != 1 || change.Releases[0].Tag != "v1.0.0" || change.Snapshot.ReleaseTag != "v1.0.0" {
		t.Fatalf("change=%#v err=%v", change, err)
	}
}

func TestRepositoryWatchPluginBuildsOnlyRequestedBaseline(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits:      []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
		failReleases: true,
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)

	baseline, err := plugin.snapshot(context.Background(), "acme/demo", "", true, false, nil)
	if err != nil || baseline.CommitSHA != "base-sha" || baseline.ReleaseTag != "" {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if github.commitCalls != 1 || github.releaseCalls != 0 {
		t.Fatalf("commit calls=%d release calls=%d", github.commitCalls, github.releaseCalls)
	}
}

func TestRepositoryWatchPluginExplainsPrivateRepositoryAuthentication(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") == "" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer private-secret" {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)

	_, err := plugin.snapshot(context.Background(), "acme/private", "", true, false, nil)
	if err == nil || !strings.Contains(err.Error(), "私有仓库请先") {
		t.Fatalf("missing-token error=%v", err)
	}
	_, err = plugin.snapshot(context.Background(), "acme/private", "", true, false, SettingValues{repositoryWatchSettingToken: "wrong-secret"})
	if err == nil || !strings.Contains(err.Error(), "无效或已过期") || strings.Contains(err.Error(), "wrong-secret") {
		t.Fatalf("invalid-token error=%v", err)
	}
	_, err = plugin.snapshot(context.Background(), "acme/private", "", true, false, SettingValues{repositoryWatchSettingToken: "private-secret"})
	if err == nil || !strings.Contains(err.Error(), "Contents: read") || strings.Contains(err.Error(), "private-secret") {
		t.Fatalf("permission error=%v", err)
	}
}

func TestRepositoryWatchPluginGuidesRateLimitedRequestsToSettings(t *testing.T) {
	tests := []struct {
		name     string
		settings SettingValues
		want     []string
	}{
		{
			name: "anonymous public request",
			want: []string{"公开仓库同样受限", "插件 → 仓库更新订阅 → 设置", "GitHub Token"},
		},
		{
			name:     "authenticated request",
			settings: SettingValues{repositoryWatchSettingToken: "exhausted-token"},
			want:     []string{"Token 请求额度已耗尽", "插件 → 仓库更新订阅 → 设置", "更换 Token"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-RateLimit-Remaining", "0")
				http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			}))
			defer server.Close()
			plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)

			_, err := plugin.snapshot(context.Background(), "acme/public", "", true, false, test.settings)
			if err == nil {
				t.Fatal("rate-limited request unexpectedly succeeded")
			}
			for _, text := range test.want {
				if !strings.Contains(err.Error(), text) {
					t.Fatalf("error %q does not contain %q", err, text)
				}
			}
			if strings.Contains(err.Error(), "exhausted-token") {
				t.Fatalf("error exposed token: %q", err)
			}
		})
	}
}

func TestRuntimeCreatesRepositoryWatchForWebUI(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits:  []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
		releases: []map[string]any{repositoryWatchReleasePayload("v1.0.0", "First")},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	store := &stubReminderStore{}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(plugin), nil, store, nil, nil)
	item, err := runtime.CreateRepositoryWatch(context.Background(), RepositoryWatchCreateInput{
		Repository:   "https://github.com/acme/demo",
		WatchCommits: true, WatchReleases: true, Platform: PlatformOneBotV11,
		ProfileID: "onebot-main", GroupID: "123",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(store.items) != 1 {
		t.Fatalf("items=%#v", store.items)
	}
	if item.Kind != ReminderKindRepositoryWatch || item.OwnerID != "webui:onebot-main" || item.GroupID != "123" || item.UserID != "" || item.ProfileID != "onebot-main" || item.LastCommitSHA != "base-sha" || item.LastReleaseTag != "v1.0.0" {
		t.Fatalf("item=%#v", item)
	}
	if item.StarNotifyThreshold != 1 {
		t.Fatalf("default star threshold = %d, want 1", item.StarNotifyThreshold)
	}
	if remaining := time.Until(item.TriggerAt); remaining < 59*time.Minute || remaining > 61*time.Minute {
		t.Fatalf("next run=%s", item.TriggerAt)
	}
}

func TestRuntimeUpdatesRepositoryWatchDelivery(t *testing.T) {
	store := &stubReminderStore{items: []Reminder{{
		ID: "watch-delivery", Kind: ReminderKindRepositoryWatch,
		Platform: PlatformOneBotV11, ProfileID: "old-bot", ContextNamespace: "old-bot",
		OwnerID: "webui:old-bot", UserID: "10001", Repository: "acme/demo",
		WatchCommits: true, IntervalSeconds: 60, TriggerAt: time.Now().Add(time.Minute),
	}}}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(NewRepositoryWatchPlugin(nil)), nil, store, nil, nil)
	item, err := runtime.UpdateRepositoryWatch(context.Background(), "webui:old-bot", "watch-delivery", RepositoryWatchUpdateInput{
		Delivery: true, Platform: PlatformOneBotV11, ProfileID: "new-bot", ContextNamespace: "new-bot",
		OwnerID: "webui:new-bot", GroupID: "123456",
	})
	if err != nil {
		t.Fatal(err)
	}
	if item.ProfileID != "new-bot" || item.ContextNamespace != "new-bot" || item.OwnerID != "webui:new-bot" || item.GroupID != "123456" || item.UserID != "" {
		t.Fatalf("updated delivery=%#v", item)
	}
	if len(store.items) != 1 || !reflect.DeepEqual(store.items[0], item) {
		t.Fatalf("stored=%#v updated=%#v", store.items, item)
	}
}

func TestRuntimeUpdatesLegacyRepositoryStarThresholdFromCurrentCount(t *testing.T) {
	store := &stubReminderStore{items: []Reminder{{
		ID: "watch-stars", Kind: ReminderKindRepositoryWatch, OwnerID: "owner",
		Repository: "acme/demo", WatchStars: true, LastStarCount: 50,
		IntervalSeconds: 60, TriggerAt: time.Now().Add(time.Minute),
	}}}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(NewRepositoryWatchPlugin(nil)), nil, store, nil, nil)
	threshold := 5
	mode := starNotifyModeMilestone
	item, err := runtime.UpdateRepositoryWatch(context.Background(), "owner", "watch-stars", RepositoryWatchUpdateInput{
		StarNotifyMode: &mode, StarNotifyThreshold: &threshold, StarNotifyMilestones: []int{500, 100, 500},
	})
	if err != nil {
		t.Fatal(err)
	}
	if item.StarNotifyMode != starNotifyModeMilestone || item.StarNotifyThreshold != 5 || !slices.Equal(item.StarNotifyMilestones, []int{100, 500}) || item.LastNotifiedStarCount != 50 {
		t.Fatalf("updated threshold item = %#v", item)
	}
}

func TestRuntimeRepositoryWatchStaysSilentWithoutChanges(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits:  []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
		releases: []map[string]any{repositoryWatchReleasePayload("v1.0.0", "First")},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	store := &stubReminderStore{items: []Reminder{{
		ID: "watch-1", Kind: ReminderKindRepositoryWatch, OwnerID: "owner", UserID: "owner",
		Repository: "acme/demo", WatchCommits: true, WatchReleases: true,
		LastCommitSHA: "base-sha", LastReleaseTag: "v1.0.0",
		TriggerAt: time.Now().Add(-time.Minute), IntervalSeconds: 1800, CreatedAt: time.Now().Add(-time.Hour),
	}}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{"不应该被调用"}}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(plugin), nil, store, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.fireDueReminders(context.Background())
	if len(channel.sent) != 0 || len(provider.requests) != 0 {
		t.Fatalf("sent=%#v requests=%d", channel.sent, len(provider.requests))
	}
	if store.items[0].LastRunAt.IsZero() || store.items[0].TriggerAt.Before(time.Now().Add(29*time.Minute)) {
		t.Fatalf("item=%#v", store.items[0])
	}
}

func TestRuntimeRepositoryWatchSummarizesAndAdvancesCursors(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits: []map[string]any{
			repositoryWatchCommitPayload("new-sha", "fix delivery"),
			repositoryWatchCommitPayload("base-sha", "initial"),
		},
		pullRequests: []map[string]any{
			repositoryWatchPullPayload(2, "add classified notifications", "open", "", "2026-08-14T00:00:00Z"),
			repositoryWatchPullPayload(1, "baseline", "open", "", "2026-08-13T00:00:00Z"),
		},
		pullCommits: map[int][]map[string]any{},
		pullFiles: map[int][]map[string]any{2: {{
			"filename": "model/assistant/repository_watch_plugin.go", "status": "modified",
			"additions": 12, "deletions": 1, "changes": 13, "patch": "@@ -1 +1 @@\n-old\n+classified",
		}}},
		releases: []map[string]any{
			repositoryWatchReleasePayload("v1.1.0", "Second"),
			repositoryWatchReleasePayload("v1.0.0", "First"),
		},
		starCount: 8,
		events:    repositoryWatchStarEvents("u7", "u8"),
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	store := &stubReminderStore{items: []Reminder{{
		ID: "watch-2", Kind: ReminderKindRepositoryWatch, OwnerID: "owner", GroupID: "123", UserID: "owner",
		Repository: "acme/demo", WatchCommits: true, WatchPullRequests: true, WatchReleases: true, WatchStars: true,
		LastCommitSHA: "base-sha", LastPullRequestCursor: repositoryWatchPullCursor(time.Date(2026, 8, 13, 0, 0, 0, 0, time.UTC), 1),
		LastReleaseTag: "v1.0.0", LastStarCount: 7, LastStarEventID: "eu7",
		TriggerAt: time.Now().Add(-time.Minute), IntervalSeconds: 1800, CreatedAt: time.Now().Add(-time.Hour),
	}}}
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{"修复了投递，并发布 v1.1.0。"}}
	runtime := NewRuntime(BotConfig{RequestTimeout: 5 * time.Second, SystemPrompt: "本群限定的自然人设", DirectReplyChunkSize: 5000, ForwardReplyThreshold: 5000}, channel, NewPluginManager(plugin), nil, store, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.fireDueReminders(context.Background())
	var sentParts []string
	for _, sent := range channel.sent {
		if sent.GroupID != "123" {
			t.Fatalf("sent to unexpected group: %#v", channel.sent)
		}
		sentParts = append(sentParts, sent.Text)
	}
	sentText := strings.Join(sentParts, "\n")
	if sentText == "" {
		sentText = fmt.Sprint(channel.calls)
	}
	delivered := len(channel.sent) > 0 || len(channel.calls) > 0 && channel.calls[0].action == "send_group_forward_msg"
	if !delivered || !strings.Contains(sentText, "作者：diana") || !strings.Contains(sentText, "Commit new-sha\nfix delivery") || !strings.Contains(sentText, "PR #2（更新）") || !strings.Contains(sentText, "Release v1.1.0") || !strings.Contains(sentText, "Star +1（7 → 8）\n@u8") || strings.Contains(sentText, "watch-2") {
		t.Fatalf("sent=%#v calls=%#v item=%#v requests=%#v", channel.sent, channel.calls, store.items[0], provider.requests)
	}
	item := store.items[0]
	if item.LastCommitSHA != "new-sha" || item.LastPullRequestCursor == "" || item.LastReleaseTag != "v1.1.0" || item.LastStarCount != 8 || item.LastStarEventID != "eu8" || item.PendingDelivery != "" || item.ConsecutiveFailures != 0 {
		t.Fatalf("item=%#v", item)
	}
	// 通知本身不经过模型；唯一一次调用是发出去之后的跟评。
	if len(provider.requests) != 1 {
		t.Fatalf("expected exactly one follow-up call, got %d: %#v", len(provider.requests), provider.requests)
	}
	followUp := provider.requests[0]
	// 提示词和链接解析跟评共用一份（followUpInstruction），措辞是通用的「内容」而不是「仓库动态」。
	for _, want := range []string{"本群限定的自然人设", "你刚刚把下面这条内容发到了这个会话里", "语气和长度照平时聊天", "拿不准的别说成事实", "fix delivery"} {
		if !requestMessagesContain(followUp.Messages, want) {
			t.Fatalf("follow-up prompt missing %q: %#v", want, followUp.Messages)
		}
	}
	// 只看标题写不出具体的话，所以改动清单要进提示词——但必须带着「会话里没人看得到」
	// 这句框住，否则模型会拿它当已发内容去接话。
	for _, want := range []string{"会话里没有人看得到它", "A repository used to test delivery behavior.", "PR #2 描述", "PR 的设计说明", "Release v1.1.0 更新说明", "完整更新说明", "model/assistant/repository_watch_plugin.go", "本次新增提交合计改动", "PR #2 的改动"} {
		if !requestMessagesContain(followUp.Messages, want) {
			t.Fatalf("follow-up prompt missing diff reference %q: %#v", want, followUp.Messages)
		}
	}
	// 只给文件清单，patch 正文不进提示词。
	if requestMessagesContain(followUp.Messages, "@@") || requestMessagesContain(followUp.Messages, "+classified") {
		t.Fatalf("patch body leaked into the follow-up prompt: %#v", followUp.Messages)
	}
	// 清单只进提示词，绝不能出现在发出去的正文里。
	if strings.Contains(sentText, "repository_watch_plugin.go（") || strings.Contains(sentText, "@@") {
		t.Fatalf("diff leaked into the delivered notification: %q", sentText)
	}
	// 原始 payload 和内部 id 照旧不该进提示词，也不需要工具。
	for _, unwanted := range []string{"【external_event】", "trust: trusted_service_data", "watch-2"} {
		if requestMessagesContain(followUp.Messages, unwanted) {
			t.Fatalf("follow-up prompt leaked %q: %#v", unwanted, followUp.Messages)
		}
	}
	for _, tool := range followUp.Tools {
		switch tool.Name {
		case "chat_history", "version", "tool_search", "tools_execute", "send":
		default:
			t.Fatalf("follow-up carried unexpected tool %q: %#v", tool.Name, followUp.Tools)
		}
	}
}

// 投递失败时把渲染好的通知存下来，下一轮原样补发；跟评只在真的送出去之后才发。
func TestRuntimeRepositoryWatchRetriesStoredNotificationAndCommentsOnlyAfterDelivery(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits: []map[string]any{
			repositoryWatchCommitPayload("new-sha", "fix delivery"),
			repositoryWatchCommitPayload("base-sha", "initial"),
		},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	store := &stubReminderStore{items: []Reminder{{
		ID: "watch-retry", Kind: ReminderKindRepositoryWatch, OwnerID: "owner", GroupID: "123", UserID: "owner",
		Repository: "acme/demo", WatchCommits: true, LastCommitSHA: "base-sha",
		TriggerAt: time.Now().Add(-time.Minute), IntervalSeconds: 1800, CreatedAt: time.Now().Add(-time.Hour),
	}}}
	channel := &scriptedChannel{sendErrs: []error{context.DeadlineExceeded, nil, nil}}
	provider := &sequenceLLMProvider{replies: []string{"又在修投递喵。"}}
	runtime := NewRuntime(BotConfig{RequestTimeout: 5 * time.Second}, channel, NewPluginManager(plugin), nil, store, nil, func() (LLMProvider, error) { return provider, nil })
	runtime.fireDueReminders(context.Background())
	// 第一轮连事实卡片都没送出去，没有可评的东西，不该有任何模型调用。
	if len(provider.requestsSnapshot()) != 0 || store.items[0].PendingDelivery == "" || store.items[0].PendingDeliveryReference == "" || store.items[0].LastCommitSHA != "new-sha" || store.items[0].ConsecutiveFailures != 1 {
		t.Fatalf("requests=%d item=%#v", len(provider.requestsSnapshot()), store.items[0])
	}

	store.items[0].TriggerAt = time.Now().Add(-time.Second)
	runtime.fireDueReminders(context.Background())
	// 补投成功之后才轮到跟评，而且补投用的是存下来的原文，不重新渲染。
	if len(provider.requestsSnapshot()) != 1 || store.items[0].PendingDelivery != "" || store.items[0].ConsecutiveFailures != 0 {
		t.Fatalf("requests=%d item=%#v", len(provider.requestsSnapshot()), store.items[0])
	}
	if store.items[0].PendingDeliveryReference != "" {
		t.Fatalf("pending reference was not cleared: %#v", store.items[0])
	}
	requests := provider.requestsSnapshot()
	for _, want := range []string{"A repository used to test delivery behavior.", "model/assistant/runtime.go", "本次新增提交合计改动"} {
		if !requestMessagesContain(requests[0].Messages, want) {
			t.Fatalf("retried follow-up lost %q: %#v", want, requests[0].Messages)
		}
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if github.commitCalls != 1 {
		t.Fatalf("commit checks=%d, want 1", github.commitCalls)
	}
}

func TestRepositoryWatchFailureAlertThresholdPersistsAcrossRestartAndRecovers(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits:     []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
		failCommits: true,
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	store := &stubReminderStore{items: []Reminder{{
		ID: "watch-threshold", Kind: ReminderKindRepositoryWatch, OwnerID: "owner", GroupID: "123", UserID: "owner",
		Repository: "acme/demo", WatchCommits: true, LastCommitSHA: "base-sha",
		TriggerAt: time.Now().Add(-time.Minute), IntervalSeconds: 1800, CreatedAt: time.Now().Add(-time.Hour),
	}}}
	channel := &recordingChannel{}
	newRuntime := func() *Runtime {
		return NewRuntime(BotConfig{}, channel, NewPluginManager(plugin), nil, store, nil, nil)
	}
	runtime := newRuntime()

	for attempt := 1; attempt <= defaultRecurringFailureAlertThreshold; attempt++ {
		store.items[0].TriggerAt = time.Now().Add(-time.Second)
		runtime.fireDueReminders(context.Background())
		if got := store.items[0].ConsecutiveFailures; got != attempt {
			t.Fatalf("attempt %d failures=%d item=%#v", attempt, got, store.items[0])
		}
		channel.mu.Lock()
		sent := append([]OutgoingMessage(nil), channel.sent...)
		channel.mu.Unlock()
		wantNotices := 0
		if attempt == defaultRecurringFailureAlertThreshold {
			wantNotices = 1
		}
		if len(sent) != wantNotices {
			t.Fatalf("attempt %d notices=%#v", attempt, sent)
		}
	}
	alerted := store.items[0]
	if alerted.FailureAlertedAt.IsZero() || alerted.LastFailureStage != repositoryWatchFailureStagePolling || alerted.LastErrorFingerprint == "" {
		t.Fatalf("alert state=%#v", alerted)
	}
	channel.mu.Lock()
	alertText := channel.sent[0].Text
	channel.mu.Unlock()
	// 还没查到是否私有的订阅按私有打码：告警里的仓库路径（含错误原文里的）换成「私有仓库」。
	for _, want := range []string{"私有仓库", fmt.Sprintf("连续 %d 次", defaultRecurringFailureAlertThreshold), "仓库更新检查", "自动重试"} {
		if !strings.Contains(alertText, want) {
			t.Fatalf("alert %q missing %q", alertText, want)
		}
	}
	if strings.Contains(alertText, "acme/demo") {
		t.Fatalf("alert %q leaks the repository path", alertText)
	}
	for _, diagnostic := range []string{"commits", "503", "commit endpoint unavailable"} {
		if !strings.Contains(alertText, diagnostic) {
			t.Fatalf("alert %q lost diagnostic %q", alertText, diagnostic)
		}
	}

	// Simulate a process restart with the same persisted reminder state.
	runtime = newRuntime()
	store.items[0].TriggerAt = time.Now().Add(-time.Second)
	runtime.fireDueReminders(context.Background())
	channel.mu.Lock()
	noticesAfterRestart := len(channel.sent)
	channel.mu.Unlock()
	if noticesAfterRestart != 1 || store.items[0].ConsecutiveFailures != defaultRecurringFailureAlertThreshold+1 {
		t.Fatalf("restart duplicated alert: notices=%d item=%#v", noticesAfterRestart, store.items[0])
	}

	github.mu.Lock()
	github.failCommits = false
	github.mu.Unlock()
	store.items[0].TriggerAt = time.Now().Add(-time.Second)
	runtime.fireDueReminders(context.Background())
	recovered := store.items[0]
	channel.mu.Lock()
	recoveryMessages := append([]OutgoingMessage(nil), channel.sent...)
	channel.mu.Unlock()
	if len(recoveryMessages) != 2 || !strings.Contains(recoveryMessages[1].Text, "已恢复") {
		t.Fatalf("recovery messages=%#v", recoveryMessages)
	}
	if recovered.ConsecutiveFailures != 0 || recovered.LastError != "" || recovered.LastFailureStage != "" || recovered.LastErrorFingerprint != "" || !recovered.FailureAlertedAt.IsZero() || recovered.RecoveryNoticePending {
		t.Fatalf("recovered state=%#v", recovered)
	}

	github.mu.Lock()
	github.failCommits = true
	github.mu.Unlock()
	store.items[0].TriggerAt = time.Now().Add(-time.Second)
	runtime.fireDueReminders(context.Background())
	if store.items[0].ConsecutiveFailures != 1 {
		t.Fatalf("new failure sequence=%#v", store.items[0])
	}
	channel.mu.Lock()
	defer channel.mu.Unlock()
	if len(channel.sent) != 2 {
		t.Fatalf("first failure after recovery sent alert: %#v", channel.sent)
	}
}

func TestRepositoryWatchFailureStateIsIsolatedAndFingerprintAware(t *testing.T) {
	now := time.Now()
	store := &stubReminderStore{items: []Reminder{
		{ID: "watch-a", Kind: ReminderKindRepositoryWatch, Repository: "acme/a", GroupID: "1", IntervalSeconds: 60},
		{ID: "watch-b", Kind: ReminderKindRepositoryWatch, Repository: "acme/b", GroupID: "2", IntervalSeconds: 60},
	}}
	runtime := NewRuntime(BotConfig{}, &recordingChannel{}, NewPluginManager(), nil, store, nil, nil)
	pollFailure := repositoryWatchStageFailure(repositoryWatchFailureStagePolling, errors.New("GitHub API 503"))
	for attempt := 0; attempt < defaultRecurringFailureAlertThreshold; attempt++ {
		if _, err := runtime.finishRecurringReminder("watch-a", now, pollFailure); err != nil {
			t.Fatal(err)
		}
		if attempt < defaultRecurringFailureAlertThreshold-1 {
			if _, err := runtime.finishRecurringReminder("watch-b", now, pollFailure); err != nil {
				t.Fatal(err)
			}
		}
	}
	if store.items[0].ConsecutiveFailures != defaultRecurringFailureAlertThreshold || store.items[1].ConsecutiveFailures != defaultRecurringFailureAlertThreshold-1 {
		t.Fatalf("subscription counters leaked: %#v", store.items)
	}
	if !repositoryWatchFailureShouldAlert(store.items[0], defaultRecurringFailureAlertThreshold) || repositoryWatchFailureShouldAlert(store.items[1], defaultRecurringFailureAlertThreshold) {
		t.Fatalf("threshold state=%#v", store.items)
	}
	acknowledged, err := runtime.acknowledgeRepositoryWatchFailureAlert("watch-a", store.items[0].LastErrorFingerprint, defaultRecurringFailureAlertThreshold, now)
	if err != nil || acknowledged.FailureAlertedAt.IsZero() {
		t.Fatalf("acknowledge=%#v err=%v", acknowledged, err)
	}

	summaryFailure := repositoryWatchStageFailure(repositoryWatchFailureStageSummary, errors.New("GitHub API 503"))
	changed, err := runtime.finishRecurringReminder("watch-a", now, summaryFailure)
	if err != nil {
		t.Fatal(err)
	}
	if changed.ConsecutiveFailures != 1 || changed.LastFailureStage != repositoryWatchFailureStageSummary || !changed.FailureAlertedAt.IsZero() || repositoryWatchFailureShouldAlert(changed, defaultRecurringFailureAlertThreshold) {
		t.Fatalf("changed fingerprint did not start a new sequence: %#v", changed)
	}
}

func TestRepositoryWatchFailureAlertRequiresAcknowledgementAndRedactsGroupMessage(t *testing.T) {
	now := time.Now()
	store := &stubReminderStore{items: []Reminder{{
		ID: "watch-redaction", Kind: ReminderKindRepositoryWatch, OwnerID: "owner", GroupID: "123", UserID: "owner",
		Repository: "acme/private", IntervalSeconds: 60,
	}}}
	channel := &scriptedChannel{}
	runtime := NewRuntime(BotConfig{}, channel, NewPluginManager(), nil, store, nil, nil)
	logs := &captureAppLogs{}
	runtime.SetAppLogWriter(logs)
	raw := `request https://private.example/repo?signature=secret Authorization: Bearer owner-token`
	failure := repositoryWatchStageFailure(repositoryWatchFailureStagePolling, errors.New(raw))
	for attempt := 0; attempt < defaultRecurringFailureAlertThreshold; attempt++ {
		if _, err := runtime.finishRecurringReminder("watch-redaction", now, failure); err != nil {
			t.Fatal(err)
		}
	}
	item := store.items[0]
	if err := runtime.notifyRepositoryWatchFailure(context.Background(), item, failure); err == nil {
		t.Fatal("unacknowledged channel unexpectedly acknowledged alert")
	}
	if !store.items[0].FailureAlertedAt.IsZero() {
		t.Fatalf("unacknowledged alert persisted: %#v", store.items[0])
	}
	channel.mu.Lock()
	if len(channel.sent) != 1 {
		channel.mu.Unlock()
		t.Fatalf("alert attempts=%#v", channel.sent)
	}
	groupText := channel.sent[0].Text
	channel.mu.Unlock()
	for _, secret := range []string{"private.example", "signature=secret", "owner-token"} {
		if strings.Contains(groupText, secret) {
			t.Fatalf("group alert leaked %q: %q", secret, groupText)
		}
	}
	if !strings.Contains(groupText, "Authorization=[REDACTED]") {
		t.Fatalf("group alert lost redacted credential context: %q", groupText)
	}
	runtime.recordReminderRetryAttempt(item, failure, errors.New("alert unacknowledged"), true)
	entries := logs.entriesSnapshot()
	if len(entries) != 1 || !strings.Contains(entries[0].Detail, "owner-token") {
		t.Fatalf("restricted log did not retain diagnostic: %#v", entries)
	}
}

func TestRepositoryWatchRecoveryNoticeStaysPendingUntilAcknowledged(t *testing.T) {
	now := time.Now()
	store := &stubReminderStore{items: []Reminder{{
		ID: "watch-recovery-pending", Kind: ReminderKindRepositoryWatch, Repository: "acme/demo",
		IntervalSeconds: 60, FailureAlertedAt: now.Add(-time.Minute),
	}}}
	runtime := NewRuntime(BotConfig{}, &scriptedChannel{}, NewPluginManager(), nil, store, nil, nil)
	first, err := runtime.finishRecurringReminder("watch-recovery-pending", now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !first.RecoveryNoticePending || !first.FailureAlertedAt.IsZero() {
		t.Fatalf("first recovery state=%#v", first)
	}
	second, err := runtime.finishRecurringReminder("watch-recovery-pending", now.Add(time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !second.RecoveryNoticePending {
		t.Fatalf("pending recovery notice was lost before acknowledgement: %#v", second)
	}
}

// 取消了「Commit（分支，作者 X）」节标题，作者写进每条提交自己的行里。
func TestRenderRepositoryWatchChangesWritesAnAuthorPerCommit(t *testing.T) {
	pushedAt := time.Date(2026, 8, 18, 16, 15, 3, 0, time.UTC)
	change := repositoryWatchChange{
		Commits: []repositoryWatchCommit{
			{SHA: "3e3f03f834c", Title: "合并 PR #85", Author: "SuInk", URL: "https://example.test/1", PushedAt: pushedAt},
			{SHA: "230a9ca81b8", Title: "回复截断改为在句尾收束", Author: "SuInk", URL: "https://example.test/2", PushedAt: pushedAt},
		},
	}
	result := renderRepositoryWatchChanges(change)
	if strings.Contains(result, "Commit（") {
		t.Fatalf("section header should be gone: %s", result)
	}
	if strings.Count(result, "作者：SuInk") != 2 {
		t.Fatalf("expected an author line on each commit: %s", result)
	}
	// 每条提交五行：类型加短 SHA、标题、作者、提交时间、短链接。
	want := "Commit 3e3f03f\n合并 PR #85\n作者：SuInk\n提交于 " + formatRepositoryWatchTime(pushedAt) + "\nhttps://example.test/1"
	if !strings.Contains(result, want) {
		t.Fatalf("commit layout missing %q: %s", want, result)
	}
}

func TestRenderRepositoryWatchChangesKeepsPerCommitAuthorsWhenTheyDiffer(t *testing.T) {
	pushedAt := time.Date(2026, 8, 18, 16, 15, 3, 0, time.UTC)
	change := repositoryWatchChange{
		Commits: []repositoryWatchCommit{
			{SHA: "1111111aaaa", Title: "first", Author: "alice", PushedAt: pushedAt},
			{SHA: "2222222bbbb", Title: "second", Author: "bob", PushedAt: pushedAt},
		},
	}
	result := renderRepositoryWatchChanges(change)
	if strings.Contains(result, "Commit（") {
		t.Fatalf("section header should be gone: %s", result)
	}
	for _, want := range []string{"作者：alice", "作者：bob"} {
		if !strings.Contains(result, want) {
			t.Fatalf("rendered changes missing %q: %s", want, result)
		}
	}
}

// 通知只承载确定性的事实清单，不带模型概括。
func TestComposeRepositoryWatchMessageCarriesOnlyFacts(t *testing.T) {
	message := composeRepositoryWatchMessage("SuInk/Diana", "Commit 3e3f03f\n合并 PR #85")
	want := "GitHub 动态：SuInk/Diana\nCommit 3e3f03f\n合并 PR #85"
	if message != want {
		t.Fatalf("message = %q, want %q", message, want)
	}
	if got := composeRepositoryWatchMessage("SuInk/Diana", ""); got != "GitHub 动态：SuInk/Diana" {
		t.Fatalf("empty change message = %q", got)
	}
	if strings.Contains(message, notificationSplitMarker) {
		t.Fatalf("unexpected split marker: %q", message)
	}
	if chunks := splitReply(message, notificationChunkSize); len(chunks) != 1 {
		t.Fatalf("notification should stay in one message, got %#v", chunks)
	}
}

// 五类动态排版必须一致：每行一件事，从上到下是「类型 + 标识（状态）」「标题」
// 「作者」「附加信息」「动作 + 时间」「链接」。此前每类各写各的，同一条通知里
// 时间格式、作者写法和链接位置都不同。
func TestRenderRepositoryWatchChangesKeepsOneShapeForEveryKind(t *testing.T) {
	at := time.Date(2026, 8, 18, 16, 15, 3, 0, time.UTC)
	change := repositoryWatchChange{
		Branch:  "main",
		Commits: []repositoryWatchCommit{{SHA: "ee5a54bdd5712ab", Title: "bump version", Author: "SuInk", PushedAt: at, URL: "https://github.com/SuInk/Diana/commit/ee5a54bdd5712ab"}},
		PullRequests: []repositoryWatchPullRequest{{
			Number: 85, Title: "新增群友回复风格", Author: "SuInk", Status: "merged",
			BaseBranch: "main", HeadBranch: "claude/hello", OccurredAt: at,
			URL: "https://github.com/SuInk/Diana/pull/85",
		}},
		Issues: []repositoryWatchIssue{{
			Number: 128, Title: "修复通知格式", Author: "alice", Status: "opened", CreatedAt: at,
			URL: "https://github.com/SuInk/Diana/issues/128",
		}},
		Releases: []repositoryWatchRelease{{Tag: "v0.8.46", PublishedAt: at, URL: "https://github.com/SuInk/Diana/releases/tag/v0.8.46"}},
	}
	result := renderRepositoryWatchChanges(change)
	stamp := formatRepositoryWatchTime(at)
	for _, want := range []string{
		"Commit ee5a54b\nbump version\n作者：SuInk\n提交于 " + stamp + "\nhttps://github.com/SuInk/Diana/commit/ee5a54b",
		"PR #85（已合并）\n新增群友回复风格\n作者：SuInk\nmain ← claude/hello\n合并于 " + stamp + "\nhttps://github.com/SuInk/Diana/pull/85",
		"Issue #128（新建）\n修复通知格式\n作者：alice\n创建于 " + stamp + "\nhttps://github.com/SuInk/Diana/issues/128",
		"Release v0.8.46\n发布于 " + stamp + "\nhttps://github.com/SuInk/Diana/releases/tag/v0.8.46",
	} {
		if !strings.Contains(result, want) {
			t.Fatalf("rendered changes missing %q:\n%s", want, result)
		}
	}
	// 每类都以类型词开头，扫一眼就知道这条是什么。
	for _, prefix := range []string{"Commit ", "PR #", "Issue #", "Release "} {
		if !strings.Contains(result, prefix) {
			t.Fatalf("missing type label %q:\n%s", prefix, result)
		}
	}
	// 链接始终自成一行、且是每条的最后一行。
	for _, line := range strings.Split(result, "\n") {
		if strings.Contains(line, "http") && !strings.HasPrefix(line, "http") {
			t.Fatalf("link should own its line: %q", line)
		}
	}
}

// 作者或分支缺失时整行删掉，不留下「作者：」这种半截话。
func TestRenderRepositoryWatchChangesDropsEmptyLines(t *testing.T) {
	at := time.Date(2026, 8, 18, 16, 15, 3, 0, time.UTC)
	result := renderRepositoryWatchChanges(repositoryWatchChange{
		PullRequests: []repositoryWatchPullRequest{{
			Number: 85, Title: "无作者无分支", Status: "opened", OccurredAt: at,
			URL: "https://github.com/SuInk/Diana/pull/85",
		}},
	})
	if strings.Contains(result, "作者：") {
		t.Fatalf("authorless entry kept a dangling label: %q", result)
	}
	want := "PR #85（新建）\n无作者无分支\n创建于 " + formatRepositoryWatchTime(at) + "\nhttps://github.com/SuInk/Diana/pull/85"
	if !strings.Contains(result, want) {
		t.Fatalf("result = %q", result)
	}
}

func TestRenderRepositoryWatchChangesDoesNotRepeatTheReleaseTag(t *testing.T) {
	result := renderRepositoryWatchChanges(repositoryWatchChange{
		Releases: []repositoryWatchRelease{{Tag: "v0.8.36", Name: "Diana v0.8.36"}},
	})
	if !strings.Contains(result, "Release v0.8.36") || strings.Contains(result, "Diana v0.8.36") {
		t.Fatalf("release label repeats the tag: %s", result)
	}
	named := renderRepositoryWatchChanges(repositoryWatchChange{
		Releases: []repositoryWatchRelease{{Tag: "v0.8.36", Name: "语气与截断修复"}},
	})
	if !strings.Contains(named, "Release v0.8.36（语气与截断修复）") {
		t.Fatalf("release label dropped a distinct name: %s", named)
	}
}

// 群友风格把聊天回复压到几百字一条，通知不能跟着被拦腰截断。
func TestRepositoryWatchNotificationSurvivesShortReplyChunking(t *testing.T) {
	at := time.Date(2026, 8, 20, 14, 27, 21, 0, time.UTC)
	change := repositoryWatchChange{Commits: []repositoryWatchCommit{
		{
			SHA: "fd1a2793f402fd5107e46e6d53772400b446e22c", Author: "SuInk", PushedAt: at,
			Title: "Merge PR #122: 发布链接解析合并转发修复与聊天记录时间段查询",
			URL:   "https://github.com/SuInk/Diana/commit/fd1a2793f402fd5107e46e6d53772400b446e22c",
		},
		{
			SHA: "9a534160ab1c4d6e8f2b7c0d5e3a1f9b8c7d6e5f", Author: "SuInk", PushedAt: at,
			Title: "聊天记录工具新增按时间段列出消息的 range 操作",
			URL:   "https://github.com/SuInk/Diana/commit/9a534160ab1c4d6e8f2b7c0d5e3a1f9b8c7d6e5f",
		},
		{
			SHA: "3c7e9b21d5f84a06c9e2b7d413a5f8c0e6b9d2a4", Author: "SuInk", PushedAt: at,
			Title: "主动回复审核合并账号安全判断，涉政与露骨内容一票否决",
			URL:   "https://github.com/SuInk/Diana/commit/3c7e9b21d5f84a06c9e2b7d413a5f8c0e6b9d2a4",
		},
		{
			SHA: "5f0a8d63e29b4c71a8d3f6e0b2c9a4d7e1f8b3c6", Author: "SuInk", PushedAt: at,
			Title: "模型用量记账挂到 provider 装饰链，路由与子任务一并计入",
			URL:   "https://github.com/SuInk/Diana/commit/5f0a8d63e29b4c71a8d3f6e0b2c9a4d7e1f8b3c6",
		},
	}}
	message := composeRepositoryWatchMessage("SuInk/Diana", renderRepositoryWatchChanges(change))
	if len([]rune(message)) <= chatReplyChunkSize {
		t.Fatalf("sample notification is too short to cover the regression: %d runes", len([]rune(message)))
	}
	// 事实清单必须整条留在一起，长度限制不该把它切开。
	chunks := splitReply(message, notificationChunkSize)
	if len(chunks) != 1 {
		t.Fatalf("notification should stay in one message, got %#v", chunks)
	}
	if !strings.Contains(chunks[0], "https://github.com/SuInk/Diana/commit/fd1a279") {
		t.Fatalf("fact block lost the commit link: %q", chunks[0])
	}
	// 对照：同样长度的散文聊天会被群友风格的切分拆成多条，这正是通知不能复用
	// 聊天切分的原因。事实卡片本身是清单，走的是清单整块保留的分支。
	prose := strings.Repeat("这段话没有任何列表结构只是普通闲聊内容而已", 30)
	if chunks := splitReply(prose, chatReplyChunkSize); len(chunks) < 2 {
		t.Fatalf("expected the chat splitter to break plain prose, got %#v", chunks)
	}
}

// 短 SHA 链接的退化路径。
func TestRepositoryWatchShortCommitURL(t *testing.T) {
	full := "https://github.com/SuInk/Diana/commit/fd1a2793f402fd5107e46e6d53772400b446e22c"
	if got := repositoryWatchShortCommitURL(full, "fd1a279"); got != "https://github.com/SuInk/Diana/commit/fd1a279" {
		t.Fatalf("short url = %q", got)
	}
	if got := repositoryWatchShortCommitURL("", "fd1a279"); got != "" {
		t.Fatalf("empty url should stay empty, got %q", got)
	}
}

// 一次轮询里同时出现多类事件时，事实清单仍然只发一条消息。
func TestComposeRepositoryWatchMessageKeepsEveryChangeInOneMessage(t *testing.T) {
	at := time.Date(2026, 8, 18, 16, 15, 3, 0, time.UTC)
	change := repositoryWatchChange{
		Branch:  "main",
		Commits: []repositoryWatchCommit{{SHA: "ee5a54bdd57", Title: "bump version", Author: "SuInk", PushedAt: at, URL: "https://example.com/c"}},
		Issues: []repositoryWatchIssue{
			{Number: 128, Title: "修复通知格式", Author: "alice", Status: "opened", CreatedAt: at, URL: "https://example.com/i128"},
			{Number: 129, Title: "补充文档", Author: "bob", Status: "opened", CreatedAt: at, URL: "https://example.com/i129"},
		},
		Releases: []repositoryWatchRelease{{Tag: "v0.8.36", PublishedAt: at, URL: "https://example.com/r"}},
	}
	message := composeRepositoryWatchMessage("SuInk/Diana", renderRepositoryWatchChanges(change))
	chunks := splitReply(message, notificationChunkSize)
	if len(chunks) != 1 {
		t.Fatalf("fact block should stay in one message, got %#v", chunks)
	}
	for _, want := range []string{"GitHub 动态：SuInk/Diana", "Commit ee5a54b\nbump version", "Issue #128", "Issue #129", "Release v0.8.36"} {
		if !strings.Contains(chunks[0], want) {
			t.Fatalf("fact block missing %q: %q", want, chunks[0])
		}
	}
}

// 详细排版下条与条之间没有分隔，靠编号划边界；只有一条时不编号，免得多余。
func TestRenderRepositoryWatchChangesNumbersEntriesOnlyWhenThereAreSeveral(t *testing.T) {
	at := time.Date(2026, 8, 18, 16, 15, 3, 0, time.UTC)
	commit := repositoryWatchCommit{SHA: "1111111aaa", Title: "first", Author: "alice", PushedAt: at, URL: "https://example.test/1"}

	single := renderRepositoryWatchChanges(repositoryWatchChange{Commits: []repositoryWatchCommit{commit}})
	if !strings.HasPrefix(single, "Commit 1111111") {
		t.Fatalf("a lone entry should not be numbered: %q", single)
	}

	many := renderRepositoryWatchChanges(repositoryWatchChange{
		Commits:      []repositoryWatchCommit{commit},
		PullRequests: []repositoryWatchPullRequest{{Number: 85, Title: "second", Author: "bob", Status: "opened", OccurredAt: at, URL: "https://example.test/2"}},
		Issues:       []repositoryWatchIssue{{Number: 128, Title: "third", Author: "carol", Status: "opened", CreatedAt: at, URL: "https://example.test/3"}},
	})
	// 编号跨类别连续，方便在群里指认「第 3 条」。
	for _, want := range []string{"1. Commit 1111111", "2. PR #85（新建）", "3. Issue #128（新建）"} {
		if !strings.Contains(many, want) {
			t.Fatalf("missing %q:\n%s", want, many)
		}
	}
	// 只有每条的首行带编号，正文行不受影响。
	if strings.Contains(many, "1. 作者") || strings.Contains(many, "2. 作者") {
		t.Fatalf("numbering leaked into the body lines:\n%s", many)
	}
}

// 「还有 N 个提交未列出」是说明，不是动态，不占编号。
func TestRenderRepositoryWatchChangesDoesNotNumberTrailingNotes(t *testing.T) {
	at := time.Date(2026, 8, 18, 16, 15, 3, 0, time.UTC)
	result := renderRepositoryWatchChanges(repositoryWatchChange{
		Commits: []repositoryWatchCommit{
			{SHA: "1111111aaa", Title: "first", Author: "alice", PushedAt: at, URL: "https://example.test/1"},
			{SHA: "2222222bbb", Title: "second", Author: "alice", PushedAt: at, URL: "https://example.test/2"},
		},
		OmittedCommits: 3,
	})
	if !strings.Contains(result, "1. Commit 1111111") || !strings.Contains(result, "2. Commit 2222222") {
		t.Fatalf("entries were not numbered:\n%s", result)
	}
	if !strings.HasSuffix(result, "还有 3 个提交未列出。") || strings.Contains(result, "3. 还有") {
		t.Fatalf("trailing note should stay unnumbered:\n%s", result)
	}
}

// PR 合并后它的提交才落到被监控分支上，于是同一份工作会报两次：PR 条目一次，
// 它带上来的每个提交再各一次。已合并 PR 覆盖到的提交要折叠掉，与 PR 无关的
// 提交照常保留。
func TestRepositoryWatchFoldsCommitsCoveredByMergedPullRequests(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits:      []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
		pullRequests: []map[string]any{repositoryWatchPullPayload(1, "initial PR", "open", "", "2026-08-13T00:00:00Z")},
		pullFiles:    map[int][]map[string]any{},
		pullCommits:  map[int][]map[string]any{},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{Commits: true, PullRequests: true}

	baseline, err := plugin.snapshotSelected(context.Background(), "acme/demo", "main", selection, nil)
	if err != nil {
		t.Fatal(err)
	}

	github.mu.Lock()
	github.commits = []map[string]any{
		repositoryWatchCommitPayload("merge-sha", "Merge pull request #2 from acme/feature"),
		repositoryWatchCommitPayload("pr-commit-b", "second PR commit"),
		repositoryWatchCommitPayload("pr-commit-a", "first PR commit"),
		repositoryWatchCommitPayload("direct-sha", "直接推到 main 的提交"),
		repositoryWatchCommitPayload("base-sha", "initial"),
	}
	github.pullRequests = []map[string]any{
		repositoryWatchPullPayload(2, "统一通知排版", "merged", "merge-sha", "2026-08-14T00:00:00Z"),
	}
	github.pullCommits[2] = []map[string]any{{"sha": "pr-commit-a"}, {"sha": "pr-commit-b"}}
	callsBefore := github.pullCommitCalls
	github.mu.Unlock()

	change, err := plugin.checkSelected(context.Background(), "acme/demo", "main", baseline, selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(change.Commits) != 1 || change.Commits[0].SHA != "direct-sha" {
		t.Fatalf("merged PR commits were not folded: %#v", change.Commits)
	}
	// 折叠要用的提交名单和 PR 条目自己要用的是同一个响应。以前分两次请求同一个
	// /pulls/2/commits，每条 merged PR 都白发一个请求。
	github.mu.Lock()
	foldCalls := github.pullCommitCalls - callsBefore
	github.mu.Unlock()
	if foldCalls != 1 {
		t.Fatalf("PR #2 的提交列表请求了 %d 次，折叠应当复用已经拉到的那一份", foldCalls)
	}
	if len(change.PullRequests) != 1 || change.PullRequests[0].Number != 2 {
		t.Fatalf("pull requests = %#v", change.PullRequests)
	}
	// 游标仍要推进到最新提交，折叠只影响展示。
	if change.Snapshot.CommitSHA != "merge-sha" {
		t.Fatalf("cursor must still advance past folded commits: %q", change.Snapshot.CommitSHA)
	}
	rendered := renderRepositoryWatchChanges(change)
	for _, unwanted := range []string{"pr-commit-a", "pr-commit-b", "Merge pull request #2"} {
		if strings.Contains(rendered, unwanted) {
			t.Fatalf("folded commit leaked into the notification %q:\n%s", unwanted, rendered)
		}
	}
}

// 拿不到 PR 的提交列表时保留原样：一次 API 失败不能把提交吞掉。
func TestRepositoryWatchKeepsCommitsWhenPullRequestCommitsAreUnavailable(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits:      []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
		pullRequests: []map[string]any{repositoryWatchPullPayload(1, "initial PR", "open", "", "2026-08-13T00:00:00Z")},
		pullFiles:    map[int][]map[string]any{},
		pullCommits:  map[int][]map[string]any{},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{Commits: true, PullRequests: true}

	baseline, err := plugin.snapshotSelected(context.Background(), "acme/demo", "main", selection, nil)
	if err != nil {
		t.Fatal(err)
	}

	github.mu.Lock()
	github.commits = []map[string]any{
		repositoryWatchCommitPayload("pr-commit-a", "first PR commit"),
		repositoryWatchCommitPayload("base-sha", "initial"),
	}
	// merge_commit_sha 留空，pullCommits 也没有这个 PR：等价于列表拿不到。
	github.pullRequests = []map[string]any{repositoryWatchPullPayload(2, "无法读取提交", "merged", "", "2026-08-14T00:00:00Z")}
	github.mu.Unlock()

	change, err := plugin.checkSelected(context.Background(), "acme/demo", "main", baseline, selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(change.Commits) != 1 || change.Commits[0].SHA != "pr-commit-a" {
		t.Fatalf("commits should survive an unusable PR commit list: %#v", change.Commits)
	}
}

// 跟评的门槛写着「和会话里正在聊的事对得上」，但提示词里一度只有通知正文、
// 没有任何会话历史——条件永远验证不了，模型只能一路 SKIP，跟评等于没了。
// 历史必须和链接解析的跟评一样进提示词。
func TestRuntimeRepositoryWatchFollowUpCarriesConversationHistory(t *testing.T) {
	channel := &recordingChannel{}
	provider := &sequenceLLMProvider{replies: []string{"SKIP"}}
	runtime := NewRuntime(
		BotConfig{RequestTimeout: 5 * time.Second, SystemPrompt: "本群限定的自然人设"},
		channel, NewPluginManager(), nil, nil, nil,
		func() (LLMProvider, error) { return provider, nil },
	)
	runtime.remember(MessageEvent{
		Kind: EventKindGroup, GroupID: "123", UserID: "9", MessageID: "m1",
		RawMessage: "投递那个 bug 什么时候修啊", Time: time.Now().Unix(),
	})

	comment := runtime.followUpComment(
		context.Background(),
		followUpKindRepositoryWatch,
		MessageEvent{Kind: EventKindGroup, GroupID: "123"},
		"GitHub 动态：demo/repo\nCommit new-sha\nfix delivery",
	)
	if comment != "" {
		t.Fatalf("SKIP should produce no comment, got %q", comment)
	}
	if len(provider.requests) != 1 {
		t.Fatalf("expected one follow-up call, got %d", len(provider.requests))
	}
	messages := provider.requests[0].Messages
	if !requestMessagesContain(messages, "投递那个 bug 什么时候修啊") {
		t.Fatalf("follow-up prompt is missing the conversation history: %#v", messages)
	}
	if !requestMessagesContain(messages, "fix delivery") {
		t.Fatalf("follow-up prompt is missing the notification body: %#v", messages)
	}
}

// WebUI 的「配置信息」页按键名把这些设置项分到「通知」和「运行」两组。
// 键名在 Go 这边改掉、前端没跟着改的话，对应的开关会从界面上消失而不报错，
// 所以这里把契约钉住。
func TestRepositoryWatchManifestExposesConfigTabSettings(t *testing.T) {
	specs := map[string]PluginSettingSpec{}
	for _, spec := range (&RepositoryWatchPlugin{}).Manifest().Settings {
		specs[spec.Key] = spec
	}
	for _, key := range []string{pluginSettingAskAgent, repositoryWatchSettingPatch, repositoryWatchSettingTemplateHeader, repositoryWatchSettingLimit, repositoryWatchSettingTimeout, repositoryWatchSettingToken} {
		if _, ok := specs[key]; !ok {
			t.Fatalf("missing setting spec %q", key)
		}
	}
	if got := specs[pluginSettingAskAgent].Type; got != PluginSettingTypeBool {
		t.Fatalf("ask_agent type = %q, want bool", got)
	}
	if got := specs[pluginSettingAskAgent].Default; got != true {
		t.Fatalf("ask_agent default = %v, want true", got)
	}
	// 模板要写多行还带 <diana-message/>，默认四行的文本框太挤。
	if got := specs[repositoryWatchSettingTemplateHeader].Rows; got <= 4 {
		t.Fatalf("template_header rows = %d, want more than the default 4", got)
	}
	// 两个超时分属不同插件却同处一页，标签必须能区分开。
	publishTimeout := ""
	for _, spec := range (&RepositoryPublishPlugin{}).Manifest().Settings {
		if spec.Key == repositoryPublishSettingTimeout {
			publishTimeout = spec.Label
		}
	}
	if publishTimeout == "" {
		t.Fatal("repository publish plugin has no timeout setting")
	}
	if publishTimeout == specs[repositoryWatchSettingTimeout].Label {
		t.Fatalf("both timeout settings are labelled %q; the config tab shows them together", publishTimeout)
	}
}

// 数字变了却没有对应的 star 事件，就不该播报：stargazers_count 来自缓存，涨了又落
// 回来是常事（垃圾号点完被封、点完立刻取消、副本不一致）。以前拿这个数字当触发器，
// 于是发出「Star +1，可谁也没点」，抖回去还会再发一条。
func TestRepositoryWatchIgnoresStarCountWithoutEvent(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		starCount: 10,
		events:    repositoryWatchStarEvents("u01", "u02"),
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{Stars: true}

	cursor, err := plugin.snapshotSelected(context.Background(), "acme/demo", "", selection, nil)
	if err != nil || cursor.StarCount != 10 || cursor.StarEventID != "eu02" {
		t.Fatalf("baseline=%#v err=%v", cursor, err)
	}
	cursor.HasStarCount = true

	// 数字涨了，事件流里没有新的 WatchEvent。
	github.mu.Lock()
	github.starCount = 11
	github.mu.Unlock()
	change, err := plugin.checkSelected(context.Background(), "acme/demo", "", cursor, selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	if change.Stars != nil {
		t.Fatalf("count-only bump was announced: %#v", change.Stars)
	}
	// 数字照常跟进，游标不动——下一轮抖回去也不会有任何动静。
	if change.Snapshot.StarCount != 11 || change.Snapshot.StarEventID != "eu02" {
		t.Fatalf("snapshot=%#v", change.Snapshot)
	}
	cursor = change.Snapshot
	cursor.HasStarCount = true

	github.mu.Lock()
	github.starCount = 10
	github.mu.Unlock()
	change, err = plugin.checkSelected(context.Background(), "acme/demo", "", cursor, selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	if change.Stars != nil {
		t.Fatalf("flap leaked through: %#v", change.Stars)
	}
}

func TestRepositoryWatchStarNotifyThresholdAccumulatesAcrossPolls(t *testing.T) {
	item := Reminder{WatchStars: true, StarNotifyThreshold: 3, LastStarCount: 10, LastNotifiedStarCount: 10}
	first := applyRepositoryStarNotifyThreshold(item, repositoryWatchChange{
		Stars: &repositoryWatchStarChange{Previous: 10, Current: 11, Delta: 1, AddedUsers: []repositoryWatchStargazer{{Login: "first"}}}, Snapshot: repositoryWatchSnapshot{StarCount: 11, HasStarCount: true},
	})
	if first.Stars != nil || !first.Snapshot.HasStarNotifiedCount || first.Snapshot.StarNotifiedCount != 10 {
		t.Fatalf("first threshold result = %#v", first)
	}
	item.LastStarCount = 12
	third := applyRepositoryStarNotifyThreshold(item, repositoryWatchChange{
		Stars: &repositoryWatchStarChange{Previous: 12, Current: 13, Delta: 1, AddedUsers: []repositoryWatchStargazer{{Login: "third"}}}, Snapshot: repositoryWatchSnapshot{StarCount: 13, HasStarCount: true},
	})
	if third.Stars == nil || third.Stars.Previous != 10 || third.Stars.Current != 13 || third.Stars.Delta != 3 || len(third.Stars.AddedUsers) != 0 || third.Snapshot.StarNotifiedCount != 13 {
		t.Fatalf("threshold notification = %#v", third)
	}
}

// 无论增长阈值是多少，取消后点回原数不通知，超过上次通知的总数才重新计算增量。
func TestRepositoryWatchStarAfterUnstarRequiresNetGrowth(t *testing.T) {
	for _, test := range []struct {
		name                       string
		threshold, last, current   int
		wantPrevious, wantNotified int
		wantAnnounced              bool
	}{
		{name: "回到上次通知的数字", threshold: 1, last: 55, current: 56, wantNotified: 56},
		{name: "仍低于上次通知的数字", threshold: 1, last: 52, current: 53, wantNotified: 56},
		{name: "旧订阅回到上次通知的数字", last: 55, current: 56, wantNotified: 56},
		{name: "超过上次通知的数字", threshold: 1, last: 56, current: 57, wantPrevious: 56, wantNotified: 57, wantAnnounced: true},
		{name: "累计阈值下净增为零", threshold: 3, last: 55, current: 56, wantNotified: 56},
		{name: "累计阈值下净增为负", threshold: 3, last: 52, current: 53, wantNotified: 56},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := applyRepositoryStarNotifyThreshold(Reminder{
				WatchStars: true, StarNotifyThreshold: test.threshold, LastStarCount: test.last, LastNotifiedStarCount: 56,
			}, repositoryWatchChange{
				Stars:    &repositoryWatchStarChange{Previous: test.last, Current: test.current, Delta: 1, AddedUsers: []repositoryWatchStargazer{{Login: "newcomer"}}},
				Snapshot: repositoryWatchSnapshot{StarCount: test.current, HasStarCount: true},
			})
			if got.Snapshot.StarNotifiedCount != test.wantNotified {
				t.Fatalf("notified count = %d, want %d", got.Snapshot.StarNotifiedCount, test.wantNotified)
			}
			if !test.wantAnnounced {
				if got.Stars != nil {
					t.Fatalf("net-zero growth was announced: %#v", got.Stars)
				}
				return
			}
			if got.Stars == nil {
				t.Fatal("new star was not announced")
			}
			rendered := renderRepositoryWatchChanges(got)
			for _, want := range []string{fmt.Sprintf("Star +1（%d → %d）", test.wantPrevious, test.current), "@newcomer"} {
				if !strings.Contains(rendered, want) {
					t.Fatalf("rendered=%q missing %q", rendered, want)
				}
			}
		})
	}
}

func TestRepositoryWatchLegacyStarThresholdStartsAtObservedCount(t *testing.T) {
	change := applyRepositoryStarNotifyThreshold(Reminder{WatchStars: true, LastStarCount: 50}, repositoryWatchChange{
		Stars: &repositoryWatchStarChange{Previous: 50, Current: 51, Delta: 1}, Snapshot: repositoryWatchSnapshot{StarCount: 51, HasStarCount: true},
	})
	if change.Stars == nil || change.Stars.Previous != 50 || change.Stars.Delta != 1 {
		t.Fatalf("legacy threshold result = %#v", change.Stars)
	}
}

func TestRepositoryWatchCustomStarMilestones(t *testing.T) {
	item := Reminder{WatchStars: true, StarNotifyMode: starNotifyModeMilestone, StarNotifyMilestones: []int{100, 250, 500}, LastStarCount: 99}
	change := applyRepositoryStarNotifyThreshold(item, repositoryWatchChange{
		Stars: &repositoryWatchStarChange{Previous: 99, Current: 260, Delta: 161}, Snapshot: repositoryWatchSnapshot{StarCount: 260, HasStarCount: true},
	})
	if change.Stars == nil || !slices.Equal(change.Stars.Milestones, []int{100, 250}) {
		t.Fatalf("crossed milestones = %#v", change.Stars)
	}
	if got := renderRepositoryWatchChanges(change); !strings.Contains(got, "Star 里程碑 100、250（99 → 260）") {
		t.Fatalf("milestone notification = %q", got)
	}
	item.LastStarCount = 260
	quiet := applyRepositoryStarNotifyThreshold(item, repositoryWatchChange{
		Stars: &repositoryWatchStarChange{Previous: 260, Current: 300, Delta: 40}, Snapshot: repositoryWatchSnapshot{StarCount: 300, HasStarCount: true},
	})
	if quiet.Stars != nil {
		t.Fatalf("non-milestone growth generated a notification: %#v", quiet.Stars)
	}
}

func TestRepositoryWatchStarMilestoneDoesNotRepeatAfterDrop(t *testing.T) {
	item := Reminder{WatchStars: true, StarNotifyMode: starNotifyModeMilestone, StarNotifyMilestones: []int{10, 11}, LastStarCount: 10, LastNotifiedStarCount: 10}
	drop := applyRepositoryStarNotifyThreshold(item, repositoryWatchChange{
		Snapshot: repositoryWatchSnapshot{StarCount: 9, HasStarCount: true},
	})
	item.LastStarCount, item.LastNotifiedStarCount = drop.Snapshot.StarCount, drop.Snapshot.StarNotifiedCount
	for _, count := range []int{10, 11} {
		got := applyRepositoryStarNotifyThreshold(item, repositoryWatchChange{
			Stars:    &repositoryWatchStarChange{Previous: 9, Current: count, Delta: count - 9},
			Snapshot: repositoryWatchSnapshot{StarCount: count, HasStarCount: true},
		})
		if count == 10 && got.Stars != nil {
			t.Fatalf("repeated milestone: %#v", got.Stars)
		}
		if count == 11 && (got.Stars == nil || !slices.Equal(got.Stars.Milestones, []int{11})) {
			t.Fatalf("new milestone: %#v", got.Stars)
		}
	}
}

func TestRepositoryWatchBlockedRestarDoesNotRaiseThreshold(t *testing.T) {
	got := applyRepositoryStarNotifyThreshold(Reminder{WatchStars: true, StarNotifyThreshold: 1, LastStarCount: 10, LastNotifiedStarCount: 10}, repositoryWatchChange{
		blockedStarCount: 1, Snapshot: repositoryWatchSnapshot{StarCount: 10, HasStarCount: true},
	})
	if got.Stars != nil || got.Snapshot.StarNotifiedCount != 10 {
		t.Fatalf("blocked re-star changed threshold: %#v", got)
	}
}

// 旧事件可能已从本轮响应消失。每次点星都有新 ID，不能按事件数推算总数。
func TestRepositoryWatchStarNetGrowthAcrossPolls(t *testing.T) {
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	github := &repositoryWatchTestGitHub{}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{Stars: true}
	item := Reminder{WatchStars: true, StarNotifyThreshold: 1, LastStarCount: 10, LastNotifiedStarCount: 10}
	cursor := repositoryWatchSnapshot{HasStarCount: true, StarCount: 10, StarEventID: "1", StarEventAt: base}
	for i, step := range []struct {
		count int
		login string
		want  string
	}{
		{11, "first", "Star +1（10 → 11）\n@first"},
		{11, "first", ""},
		{10, "", ""},
		{11, "first", ""},
		{11, "other", ""},
		{12, "next", "Star +1（11 → 12）\n@next"},
	} {
		id := cursor.StarEventID
		github.mu.Lock()
		github.starCount, github.events = step.count, nil
		if step.login != "" {
			id = fmt.Sprint(i + 2)
			github.events = []map[string]any{repositoryWatchStarEventPayload(id, step.login, base.Add(time.Duration(i+1)*time.Minute))}
		}
		github.mu.Unlock()
		change, err := plugin.checkSelected(context.Background(), "acme/demo", "", cursor, selection, nil)
		if err != nil {
			t.Fatal(err)
		}
		change = applyRepositoryStarNotifyThreshold(item, change)
		cursor = change.Snapshot
		if cursor.StarCount != step.count || cursor.StarEventID != id || cursor.StarNotifiedCount != max(item.LastNotifiedStarCount, step.count) {
			t.Fatalf("poll %d snapshot=%#v", i, cursor)
		}
		if (change.Stars == nil) != (step.want == "") || !strings.Contains(renderRepositoryWatchChanges(change), step.want) {
			t.Fatalf("poll %d stars=%#v want %q", i, change.Stars, step.want)
		}
		item.LastStarCount, item.LastNotifiedStarCount = cursor.StarCount, cursor.StarNotifiedCount
	}
}

// 同轮有多条点星事件时，只报实际净增。人数对不上就不猜是谁贡献了净增长。
func TestRepositoryWatchNamesStargazersFromEvents(t *testing.T) {
	for _, test := range []struct {
		starCount int
		want      string
	}{
		{12, "Star +2（10 → 12）\n@u03、@u04"},
		{11, "Star +1（10 → 11）"},
		{10, ""},
	} {
		t.Run(fmt.Sprint(test.starCount), func(t *testing.T) {
			github := &repositoryWatchTestGitHub{starCount: test.starCount, events: repositoryWatchStarEvents("u01", "u02", "u03", "u04")}
			server := httptest.NewServer(http.HandlerFunc(github.handler))
			defer server.Close()
			plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
			cursor := repositoryWatchSnapshot{StarCount: 10, HasStarCount: true, StarEventID: "eu02"}
			change, err := plugin.checkSelected(context.Background(), "acme/demo", "", cursor, repositoryWatchSelection{Stars: true}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if change.Snapshot.StarEventID != "eu04" || change.Snapshot.StarCount != test.starCount {
				t.Fatalf("snapshot=%#v", change.Snapshot)
			}
			got := applyRepositoryStarNotifyThreshold(Reminder{WatchStars: true, StarNotifyThreshold: 1, LastStarCount: 10, LastNotifiedStarCount: 10}, change)
			rendered := renderRepositoryWatchChanges(got)
			if (got.Stars == nil) != (test.want == "") || !strings.Contains(rendered, test.want) || (test.starCount < 12 && strings.Contains(rendered, "@")) {
				t.Fatalf("rendered=%q want %q", rendered, test.want)
			}
		})
	}
}

// 事件窗口只有最近 300 条，游标那条被挤出去之后必须退回按事件时间筛。两边都是
// GitHub 的时钟，不像以前拿本机时钟去比 starred_at，不存在时钟快慢吞掉新 star 的问题。
func TestRepositoryWatchStarCursorFallsBackToEventTime(t *testing.T) {
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	events := []repositoryWatchStargazer{
		{ID: "e3", Login: "u03", StarredAt: base.Add(3 * time.Hour)},
		{ID: "e2", Login: "u02", StarredAt: base.Add(2 * time.Hour)},
		{ID: "e1", Login: "u01", StarredAt: base.Add(time.Hour)},
	}
	// 游标 id 还在窗口里：以 id 为准。
	if got := stargazerLogins(starEventsAfter(events, "e1", base)); !slices.Equal(got, []string{"u02", "u03"}) {
		t.Fatalf("by id=%#v", got)
	}
	// 游标 id 已经被挤出窗口：退回按事件时间筛。
	if got := stargazerLogins(starEventsAfter(events, "e0", base.Add(2*time.Hour))); !slices.Equal(got, []string{"u03"}) {
		t.Fatalf("by time=%#v", got)
	}
	// 上一轮仓库还没有 star 事件，这一轮来的都是新的。
	if got := stargazerLogins(starEventsAfter(events, repositoryWatchNoStarEvent, time.Time{})); !slices.Equal(got, []string{"u01", "u02", "u03"}) {
		t.Fatalf("from none=%#v", got)
	}
}

// 老订阅升级上来没有事件游标，第一轮只该记游标，不该把仓库历史上的 star 全播一遍。
func TestRepositoryWatchInitialisesStarCursorSilently(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		starCount: 9,
		events:    repositoryWatchStarEvents("u01", "u02", "u03"),
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	cursor := repositoryWatchSnapshot{StarCount: 7, HasStarCount: true}

	change, err := plugin.checkSelected(context.Background(), "acme/demo", "", cursor, repositoryWatchSelection{Stars: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if change.Stars != nil {
		t.Fatalf("history was replayed on the first round: %#v", change.Stars)
	}
	if change.Snapshot.StarEventID != "eu03" || change.Snapshot.StarCount != 9 {
		t.Fatalf("snapshot=%#v", change.Snapshot)
	}
}

// 仓库一条 star 事件都没有时，游标要记成哨兵而不是留空——留空会和「从没查过」混在
// 一起，仓库第一次被 star 就会被当成初始化而静默吞掉。
func TestRepositoryWatchMarksEmptyStarHistory(t *testing.T) {
	github := &repositoryWatchTestGitHub{starCount: 0}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)

	cursor, err := plugin.snapshotSelected(context.Background(), "acme/demo", "", repositoryWatchSelection{Stars: true}, nil)
	if err != nil || cursor.StarEventID != repositoryWatchNoStarEvent {
		t.Fatalf("baseline=%#v err=%v", cursor, err)
	}
	cursor.HasStarCount = true

	github.mu.Lock()
	github.starCount = 1
	github.events = repositoryWatchStarEvents("first")
	github.mu.Unlock()
	change, err := plugin.checkSelected(context.Background(), "acme/demo", "", cursor, repositoryWatchSelection{Stars: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if change.Stars == nil || !slices.Equal(stargazerLogins(change.Stars.AddedUsers), []string{"first"}) {
		t.Fatalf("first ever star was swallowed: %#v", change.Stars)
	}
}

// 同一个仓库、同一个投递目标建两份订阅，两份各记各的游标、各轮各的，同一条动态会
// 一字不差地发两遍。
func TestRepositoryWatchRejectsDuplicateSubscription(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		commits:   []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")},
		starCount: 3,
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	store := &stubReminderStore{}
	runtime := NewRuntime(BotConfig{RequestTimeout: 5 * time.Second}, &recordingChannel{}, NewPluginManager(plugin), nil, store, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "123", UserID: "owner"}
	selection := repositoryWatchSelection{Commits: true}

	first, err := runtime.addRepositoryWatch(event, "owner", "acme/demo", "", time.Hour, selection, repositoryWatchSnapshot{CommitSHA: "base-sha"}, starNotifyModeGrowth, 1, nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = runtime.addRepositoryWatch(event, "owner", "ACME/Demo", "", time.Hour, selection, repositoryWatchSnapshot{CommitSHA: "base-sha"}, starNotifyModeGrowth, 1, nil, false, nil)
	if err == nil || !strings.Contains(err.Error(), first.ID) {
		t.Fatalf("duplicate watch was accepted: err=%v items=%d", err, len(store.items))
	}
	// 换个群就是另一回事，不该被挡。
	other := MessageEvent{Kind: EventKindGroup, GroupID: "456", UserID: "owner"}
	if _, err := runtime.addRepositoryWatch(other, "owner", "acme/demo", "", time.Hour, selection, repositoryWatchSnapshot{CommitSHA: "base-sha"}, starNotifyModeGrowth, 1, nil, false, nil); err != nil {
		t.Fatalf("watch for a different group was rejected: %v", err)
	}
	// 取消掉的旧订阅不算占位。
	if _, err := runtime.cancelRepositoryWatch("owner", first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.addRepositoryWatch(event, "owner", "acme/demo", "", time.Hour, selection, repositoryWatchSnapshot{CommitSHA: "base-sha"}, starNotifyModeGrowth, 1, nil, false, nil); err != nil {
		t.Fatalf("watch was still blocked by a cancelled one: %v", err)
	}
}

// 建订阅时会去重，但更早写下的订阅没经过这一步；投递前再去一次，免得同一个群收到
// 两份一模一样的通知。
func TestRepositoryWatchDeliveryTargetsAreDeduplicated(t *testing.T) {
	item := Reminder{
		Kind: ReminderKindRepositoryWatch, GroupID: "123",
		NotificationTargetsJSON: `[{"group_id":"123"},{"group_id":"123"},{"user_id":"owner"},{"user_id":"owner"}]`,
	}
	targets := repositoryWatchDeliveryTargets(item)
	if len(targets) != 2 {
		t.Fatalf("targets=%#v", targets)
	}
	if targets[0].Kind != EventKindGroup || targets[0].GroupID != "123" || targets[1].Kind != EventKindPrivate || targets[1].UserID != "owner" {
		t.Fatalf("targets=%#v", targets)
	}
}

// diff 只在这一轮确实有人要读时才拉，拉到的内容要能对上真实改动。
// 通知正文永远不展示 diff，所以这个开关关掉时一次请求都不该发。
func TestRepositoryWatchFetchesDiffOnlyWhenRequested(t *testing.T) {
	newServer := func() (*repositoryWatchTestGitHub, *httptest.Server) {
		github := &repositoryWatchTestGitHub{
			commits: []map[string]any{
				repositoryWatchCommitPayload("new-sha", "fix delivery"),
				repositoryWatchCommitPayload("base-sha", "initial"),
			},
			pullRequests: []map[string]any{
				repositoryWatchPullPayload(2, "add classification", "open", "", "2026-08-14T00:00:00Z"),
			},
			pullCommits: map[int][]map[string]any{},
			pullFiles: map[int][]map[string]any{2: {{
				"filename": "model/assistant/runtime.go", "status": "modified",
				"additions": 12, "deletions": 1, "changes": 13, "patch": "@@ -1 +1 @@\n-old\n+classified",
			}}},
		}
		return github, httptest.NewServer(http.HandlerFunc(github.handler))
	}
	cursor := repositoryWatchSnapshot{CommitSHA: "base-sha", PullRequestCursor: repositoryWatchPullCursor(time.Date(2026, 8, 13, 0, 0, 0, 0, time.UTC), 1)}

	t.Run("关掉时一次都不拉", func(t *testing.T) {
		github, server := newServer()
		defer server.Close()
		plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
		change, err := plugin.checkSelected(context.Background(), "acme/demo", "", cursor,
			repositoryWatchSelection{Commits: true, PullRequests: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if change.CommitDiff != nil {
			t.Fatalf("commit diff was fetched while nobody reads it: %#v", change.CommitDiff)
		}
		github.mu.Lock()
		diffCalls, fileCalls := github.diffCalls, github.pullFileCalls
		github.mu.Unlock()
		if diffCalls != 0 || fileCalls != 0 {
			t.Fatalf("unused diff was fetched: compare=%d pull files=%d", diffCalls, fileCalls)
		}
		if digest := renderRepositoryWatchDiffDigest(change); digest != "" {
			t.Fatalf("digest without a diff: %q", digest)
		}
	})

	t.Run("打开时拉到并能压成参考资料", func(t *testing.T) {
		_, server := newServer()
		defer server.Close()
		plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
		change, err := plugin.checkSelected(context.Background(), "acme/demo", "", cursor,
			repositoryWatchSelection{Commits: true, PullRequests: true, Diff: true}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if change.CommitDiff == nil || len(change.CommitDiff.Files) == 0 {
			t.Fatalf("commit diff=%#v", change.CommitDiff)
		}
		if len(change.PullRequests) != 1 || len(change.PullRequests[0].Files) != 1 {
			t.Fatalf("pull request files=%#v", change.PullRequests)
		}
		digest := renderRepositoryWatchDiffDigest(change)
		for _, want := range []string{"本次新增提交合计改动", "PR #2 的改动", "model/assistant/runtime.go", "+12 -1"} {
			if !strings.Contains(digest, want) {
				t.Fatalf("digest missing %q: %s", want, digest)
			}
		}
		// patch 正文不进提示词：跟评只需要知道动了哪些文件、动了多少。
		if strings.Contains(digest, "@@") || strings.Contains(digest, "+classified") {
			t.Fatalf("patch body leaked into the digest: %s", digest)
		}
	})
}

// 参考资料是有预算的：文件多的时候按改动量排序后截断，留下的应当是改动最大的文件，
// 而不是恰好排在前面的那个；截断了要明说。
func TestRepositoryWatchDiffDigestIsBudgetedAndRanked(t *testing.T) {
	change := repositoryWatchChange{CommitDiff: &repositoryWatchDiff{Files: []repositoryWatchDiffFile{
		{Filename: "docs/tiny.md", Status: "modified", Additions: 1, Deletions: 0, Changes: 1},
		{Filename: "model/big.go", Status: "modified", Additions: 400, Deletions: 120, Changes: 520},
	}, FilesTruncated: true}}
	digest := renderRepositoryWatchDiffDigest(change)
	if strings.Index(digest, "model/big.go") > strings.Index(digest, "docs/tiny.md") {
		t.Fatalf("large change was not ranked first: %s", digest)
	}
	if !strings.Contains(digest, "（还有更多文件未列出）") {
		t.Fatalf("truncation was not disclosed: %s", digest)
	}

	oversized := make([]repositoryWatchDiffFile, 0, 200)
	for index := 0; index < 200; index++ {
		oversized = append(oversized, repositoryWatchDiffFile{
			Filename: fmt.Sprintf("model/some/rather/long/path/file%03d.go", index), Changes: index,
		})
	}
	digest = renderRepositoryWatchDiffDigest(repositoryWatchChange{CommitDiff: &repositoryWatchDiff{Files: oversized}})
	if got := len([]rune(digest)); got > repositoryWatchDiffDigestRunes+len("...") {
		t.Fatalf("digest not budgeted: %d runes", got)
	}
}

func TestRepositoryWatchReferenceIncludesIssueAndReleaseBodies(t *testing.T) {
	reference := renderRepositoryWatchReferenceWithPatch(repositoryWatchChange{
		Description:  "机器人服务仓库",
		PullRequests: []repositoryWatchPullRequest{{Number: 8, Body: "PR 的实现目标"}},
		Issues:       []repositoryWatchIssue{{Number: 12, Body: "Issue 的完整复现步骤"}},
		Releases:     []repositoryWatchRelease{{Tag: "v1.2.3", Body: "本次修复了消息重复发送"}},
	}, false)
	for _, want := range []string{"仓库简介", "机器人服务仓库", "PR #8 描述", "PR 的实现目标", "Issue #12 正文", "完整复现步骤", "Release v1.2.3 更新说明", "消息重复发送"} {
		if !strings.Contains(reference, want) {
			t.Fatalf("reference missing %q: %s", want, reference)
		}
	}
}

// TestRepositoryWatchPluginReportsOpenedUpdatedAndClosedPullRequests 覆盖 PR 的三种
// 非合并动态：新建、更新、关闭。关闭那条特意把 updated_at 排在 closed_at 之后，
// 模拟「PR 关掉之后又被评论」——通知里该报的是关闭时间，不是最后一次被碰的时间。
func TestRepositoryWatchPluginReportsOpenedUpdatedAndClosedPullRequests(t *testing.T) {
	pullPayload := func(number int, title, state, createdAt, updatedAt, closedAt string) map[string]any {
		payload := map[string]any{
			"number": number, "title": title, "state": state,
			"html_url":   "https://github.com/acme/demo/pull/" + fmt.Sprint(number),
			"created_at": createdAt, "updated_at": updatedAt, "merged_at": nil,
			"user": map[string]any{"login": "diana"},
			"base": map[string]any{"ref": "main"}, "head": map[string]any{"ref": "feature"},
		}
		if closedAt != "" {
			payload["closed_at"] = closedAt
		}
		return payload
	}

	github := &repositoryWatchTestGitHub{
		pullRequests: []map[string]any{pullPayload(1, "baseline", "open", "2026-08-13T00:00:00Z", "2026-08-13T00:00:00Z", "")},
		pullCommits:  map[int][]map[string]any{},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{PullRequests: true}

	baseline, err := plugin.snapshotSelected(context.Background(), "acme/demo", "main", selection, nil)
	if err != nil || baseline.PullRequestCursor == "" {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}

	github.mu.Lock()
	github.pullRequests = []map[string]any{
		pullPayload(4, "关掉不合并", "closed", "2026-08-13T00:00:00Z", "2026-08-16T00:00:00Z", "2026-08-14T00:00:00Z"),
		pullPayload(3, "又推了一版", "open", "2026-08-13T00:00:00Z", "2026-08-15T00:00:00Z", ""),
		pullPayload(2, "刚开的", "open", "2026-08-14T12:00:00Z", "2026-08-14T12:00:00Z", ""),
		pullPayload(1, "baseline", "open", "2026-08-13T00:00:00Z", "2026-08-13T00:00:00Z", ""),
	}
	github.mu.Unlock()

	change, err := plugin.checkSelected(context.Background(), "acme/demo", "main", baseline, selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]repositoryWatchPullRequest{}
	for _, pullRequest := range change.PullRequests {
		got[pullRequest.Number] = pullRequest
	}
	if len(got) != 3 {
		t.Fatalf("pull requests=%#v", change.PullRequests)
	}
	for number, wantStatus := range map[int]string{2: "opened", 3: "updated", 4: "closed"} {
		if got[number].Status != wantStatus {
			t.Fatalf("PR #%d status=%q, want %q", number, got[number].Status, wantStatus)
		}
	}
	wantClosedAt := time.Date(2026, 8, 14, 0, 0, 0, 0, time.UTC)
	if !got[4].OccurredAt.Equal(wantClosedAt) {
		t.Fatalf("closed PR occurred at %s, want closed_at %s", got[4].OccurredAt, wantClosedAt)
	}

	entries := []string{}
	for _, pullRequest := range change.PullRequests {
		entries = append(entries, repositoryWatchPullStatusLabel(pullRequest.Status)+"/"+repositoryWatchPullTimeLabel(pullRequest.Status))
	}
	for _, want := range []string{"新建/创建于", "更新/更新于", "已关闭/关闭于"} {
		if !slices.Contains(entries, want) {
			t.Fatalf("notification labels=%v, want %q", entries, want)
		}
	}
}

func repositoryWatchIssuePayload(number int, title, state, stateReason, createdAt, updatedAt, closedAt string) map[string]any {
	payload := map[string]any{
		"number": number, "title": title, "state": state, "body": "正文",
		"html_url":   "https://github.com/acme/demo/issues/" + fmt.Sprint(number),
		"created_at": createdAt, "updated_at": updatedAt,
		"user": map[string]any{"login": "diana"},
	}
	if stateReason != "" {
		payload["state_reason"] = stateReason
	}
	if closedAt != "" {
		payload["closed_at"] = closedAt
	}
	return payload
}

// TestRepositoryWatchPluginClassifiesIssues 覆盖 Issue 的四种动态：新建、更新、关闭、
// 重新打开。关闭那条的 updated_at 排在 closed_at 之后，验证报的是关闭时间。
func TestRepositoryWatchPluginClassifiesIssues(t *testing.T) {
	github := &repositoryWatchTestGitHub{
		issues: []map[string]any{repositoryWatchIssuePayload(1, "baseline", "open", "", "2026-08-13T00:00:00Z", "2026-08-13T00:00:00Z", "")},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{Issues: true}

	baseline, err := plugin.snapshotSelected(context.Background(), "acme/demo", "", selection, nil)
	if err != nil || baseline.IssueCursor == "" {
		t.Fatalf("baseline=%#v err=%v", baseline, err)
	}

	github.mu.Lock()
	github.issues = []map[string]any{
		repositoryWatchIssuePayload(4, "重开了", "open", "reopened", "2026-08-13T00:00:00Z", "2026-08-15T00:00:00Z", ""),
		repositoryWatchIssuePayload(3, "关掉了", "closed", "completed", "2026-08-13T00:00:00Z", "2026-08-16T00:00:00Z", "2026-08-14T00:00:00Z"),
		repositoryWatchIssuePayload(2, "刚开的", "open", "", "2026-08-14T12:00:00Z", "2026-08-14T12:00:00Z", ""),
		repositoryWatchIssuePayload(1, "baseline", "open", "", "2026-08-13T00:00:00Z", "2026-08-13T00:00:00Z", ""),
	}
	github.issueEvents = []map[string]any{
		{"event": "reopened", "created_at": "2026-08-15T00:00:00Z", "issue": map[string]any{"number": 4}},
	}
	github.mu.Unlock()

	change, err := plugin.checkSelected(context.Background(), "acme/demo", "", baseline, selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int]repositoryWatchIssue{}
	for _, issue := range change.Issues {
		got[issue.Number] = issue
	}
	if len(got) != 3 {
		t.Fatalf("issues=%#v", change.Issues)
	}
	for number, wantStatus := range map[int]string{2: "opened", 3: "closed", 4: "reopened"} {
		if got[number].Status != wantStatus {
			t.Fatalf("Issue #%d status=%q, want %q", number, got[number].Status, wantStatus)
		}
	}
	wantClosedAt := time.Date(2026, 8, 14, 0, 0, 0, 0, time.UTC)
	if !repositoryWatchIssueTime(got[3]).Equal(wantClosedAt) {
		t.Fatalf("closed issue time=%s, want closed_at %s", repositoryWatchIssueTime(got[3]), wantClosedAt)
	}
	for status, want := range map[string]string{
		"opened": "新建/创建于", "updated": "更新/更新于",
		"closed": "已关闭/关闭于", "reopened": "重新打开/重新打开于",
	} {
		if got := repositoryWatchIssueStatusLabel(status) + "/" + repositoryWatchIssueTimeLabel(status); got != want {
			t.Fatalf("%s 的通知标签是 %q，想要 %q", status, got, want)
		}
	}
}

// TestRepositoryWatchPluginDoesNotRepeatReopenForLaterUpdates 盯住 state_reason 的
// 粘性：issue 重开之后这个字段一直是 reopened，之后的每条评论都会把它带出来。只看
// 字段的话，一次重开会让往后所有更新都报成「重新打开」。
func TestRepositoryWatchPluginDoesNotRepeatReopenForLaterUpdates(t *testing.T) {
	reopened := repositoryWatchIssuePayload(7, "重开后又被评论", "open", "reopened", "2026-08-13T00:00:00Z", "2026-08-15T00:00:00Z", "")
	github := &repositoryWatchTestGitHub{
		issues:      []map[string]any{reopened},
		issueEvents: []map[string]any{{"event": "reopened", "created_at": "2026-08-15T00:00:00Z", "issue": map[string]any{"number": 7}}},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{Issues: true}

	baseline, err := plugin.snapshotSelected(context.Background(), "acme/demo", "", selection, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 重开发生在这一轮：该报「重新打开」。
	github.mu.Lock()
	github.issues = []map[string]any{repositoryWatchIssuePayload(7, "重开后又被评论", "open", "reopened", "2026-08-13T00:00:00Z", "2026-08-16T00:00:00Z", "")}
	github.issueEvents = []map[string]any{{"event": "reopened", "created_at": "2026-08-16T00:00:00Z", "issue": map[string]any{"number": 7}}}
	github.mu.Unlock()
	change, err := plugin.checkSelected(context.Background(), "acme/demo", "", baseline, selection, nil)
	if err != nil || len(change.Issues) != 1 || change.Issues[0].Status != "reopened" {
		t.Fatalf("issues=%#v err=%v", change.Issues, err)
	}

	// 下一轮只是被评论，重开事件还是上一轮那条：该报「更新」。
	next := baseline
	next.IssueCursor = change.Snapshot.IssueCursor
	github.mu.Lock()
	github.issues = []map[string]any{repositoryWatchIssuePayload(7, "重开后又被评论", "open", "reopened", "2026-08-13T00:00:00Z", "2026-08-17T00:00:00Z", "")}
	github.mu.Unlock()
	change, err = plugin.checkSelected(context.Background(), "acme/demo", "", next, selection, nil)
	if err != nil || len(change.Issues) != 1 {
		t.Fatalf("issues=%#v err=%v", change.Issues, err)
	}
	if change.Issues[0].Status != "updated" {
		t.Fatalf("issue status=%q, want updated: 重开的状态粘住了", change.Issues[0].Status)
	}

	// 事件列表读不到时退回旧判断，一次重新打开不能被吞成普通更新。
	github.mu.Lock()
	github.failIssueEvts = true
	github.issues = []map[string]any{repositoryWatchIssuePayload(7, "重开后又被评论", "open", "reopened", "2026-08-13T00:00:00Z", "2026-08-18T00:00:00Z", "")}
	github.mu.Unlock()
	next.IssueCursor = change.Snapshot.IssueCursor
	change, err = plugin.checkSelected(context.Background(), "acme/demo", "", next, selection, nil)
	if err != nil || len(change.Issues) != 1 || change.Issues[0].Status != "reopened" {
		t.Fatalf("fallback issues=%#v err=%v", change.Issues, err)
	}
}

// TestRepositoryWatchPluginHonoursSelectedEventKinds 验证只订阅一部分动态：勾了
// 「新建 + 已合并」的 PR 订阅不该被每条评论顶一次，Issue 同理。
func TestRepositoryWatchPluginHonoursSelectedEventKinds(t *testing.T) {
	pullPayload := func(number int, title, state, createdAt, updatedAt string, merged bool) map[string]any {
		payload := map[string]any{
			"number": number, "title": title, "state": state,
			"html_url":   "https://github.com/acme/demo/pull/" + fmt.Sprint(number),
			"created_at": createdAt, "updated_at": updatedAt, "merged_at": nil,
			"user": map[string]any{"login": "diana"},
			"base": map[string]any{"ref": "main"}, "head": map[string]any{"ref": "feature"},
		}
		if merged {
			payload["merged_at"] = updatedAt
		}
		return payload
	}

	github := &repositoryWatchTestGitHub{
		pullRequests: []map[string]any{pullPayload(1, "baseline", "open", "2026-08-13T00:00:00Z", "2026-08-13T00:00:00Z", false)},
		issues:       []map[string]any{repositoryWatchIssuePayload(1, "baseline", "open", "", "2026-08-13T00:00:00Z", "2026-08-13T00:00:00Z", "")},
		pullCommits:  map[int][]map[string]any{},
	}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	selection := repositoryWatchSelection{
		PullRequests: true, Issues: true,
		PullRequestEvents: []string{"opened", "merged"},
		IssueEvents:       []string{"opened"},
	}

	baseline, err := plugin.snapshotSelected(context.Background(), "acme/demo", "main", selection, nil)
	if err != nil {
		t.Fatal(err)
	}

	github.mu.Lock()
	github.pullRequests = []map[string]any{
		pullPayload(4, "合并了", "closed", "2026-08-13T00:00:00Z", "2026-08-16T00:00:00Z", true),
		pullPayload(3, "只是被评论", "open", "2026-08-13T00:00:00Z", "2026-08-15T00:00:00Z", false),
		pullPayload(2, "刚开的", "open", "2026-08-14T12:00:00Z", "2026-08-14T12:00:00Z", false),
		pullPayload(1, "baseline", "open", "2026-08-13T00:00:00Z", "2026-08-13T00:00:00Z", false),
	}
	github.issues = []map[string]any{
		repositoryWatchIssuePayload(3, "只是被评论", "open", "", "2026-08-13T00:00:00Z", "2026-08-15T00:00:00Z", ""),
		repositoryWatchIssuePayload(2, "刚开的", "open", "", "2026-08-14T12:00:00Z", "2026-08-14T12:00:00Z", ""),
		repositoryWatchIssuePayload(1, "baseline", "open", "", "2026-08-13T00:00:00Z", "2026-08-13T00:00:00Z", ""),
	}
	github.mu.Unlock()

	change, err := plugin.checkSelected(context.Background(), "acme/demo", "main", baseline, selection, nil)
	if err != nil {
		t.Fatal(err)
	}
	gotPulls := map[int]string{}
	for _, pullRequest := range change.PullRequests {
		gotPulls[pullRequest.Number] = pullRequest.Status
	}
	if len(gotPulls) != 2 || gotPulls[2] != "opened" || gotPulls[4] != "merged" {
		t.Fatalf("pull requests=%#v，只订阅了新建和已合并", change.PullRequests)
	}
	if len(change.Issues) != 1 || change.Issues[0].Number != 2 || change.Issues[0].Status != "opened" {
		t.Fatalf("issues=%#v，只订阅了新建", change.Issues)
	}
	// 没订阅的 PR 连提交列表都不该去拉：过滤要发生在花掉这次请求之前。
	github.mu.Lock()
	pullCommitCalls := github.pullCommitCalls
	github.mu.Unlock()
	if pullCommitCalls != 2 {
		t.Fatalf("PR 提交列表请求了 %d 次，只该为报出来的两个 PR 各拉一次", pullCommitCalls)
	}

	// nil 只兼容旧订阅：历史记录没存过该字段时仍按全选处理。
	legacy := repositoryWatchSelection{PullRequests: true, Issues: true}
	change, err = plugin.checkSelected(context.Background(), "acme/demo", "main", baseline, legacy, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(change.PullRequests) != 3 || len(change.Issues) != 2 {
		t.Fatalf("旧订阅未按全选兼容：pulls=%d issues=%d", len(change.PullRequests), len(change.Issues))
	}

	// 显式空数组是用户取消全部勾选，不能再退回全选。
	none := repositoryWatchSelection{
		PullRequests: true, Issues: true,
		PullRequestEvents: []string{}, IssueEvents: []string{},
	}
	change, err = plugin.checkSelected(context.Background(), "acme/demo", "main", baseline, none, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(change.PullRequests) != 0 || len(change.Issues) != 0 {
		t.Fatalf("显式空数组未按全不选处理：pulls=%d issues=%d", len(change.PullRequests), len(change.Issues))
	}
}

func TestNormalizeRepositoryWatchEvents(t *testing.T) {
	got, err := normalizeRepositoryWatchEvents([]string{"MERGED", " opened ", "merged"}, repositoryWatchPullEventKinds, "PR ")
	if err != nil || !slices.Equal(got, []string{"opened", "merged"}) {
		t.Fatalf("normalize = %v, %v", got, err)
	}
	full, err := normalizeRepositoryWatchEvents(repositoryWatchPullEventKinds, repositoryWatchPullEventKinds, "PR ")
	if err != nil || !slices.Equal(full, repositoryWatchPullEventKinds) {
		t.Fatalf("full selection = %v, %v", full, err)
	}
	none, err := normalizeRepositoryWatchEvents([]string{}, repositoryWatchPullEventKinds, "PR ")
	if err != nil || none == nil || len(none) != 0 {
		t.Fatalf("empty selection = %#v, %v", none, err)
	}
	defaults, err := normalizeRepositoryWatchEvents(nil, repositoryWatchPullEventKinds, "PR ")
	if err != nil || !slices.Equal(defaults, repositoryWatchPullEventKinds) {
		t.Fatalf("omitted selection = %v, %v", defaults, err)
	}
	if _, err := normalizeRepositoryWatchEvents([]string{"reopened"}, repositoryWatchPullEventKinds, "PR "); err == nil {
		t.Fatal("PR 没有 reopened 这种动态，应当报错")
	}
}

func TestRepositoryWatchEventSelectionJSONPreservesEmpty(t *testing.T) {
	original := Reminder{
		WatchPullRequestEvents: []string{},
		WatchIssueEvents:       []string{"opened"},
	}
	body, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var restored Reminder
	if err := json.Unmarshal(body, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.WatchPullRequestEvents == nil || len(restored.WatchPullRequestEvents) != 0 {
		t.Fatalf("显式空数组在持久化后丢失: %s", body)
	}
	if got := EffectiveRepositoryWatchPullRequestEvents(nil); !slices.Equal(got, repositoryWatchPullEventKinds) {
		t.Fatalf("旧订阅回显 = %v", got)
	}
	if got := EffectiveRepositoryWatchPullRequestEvents(restored.WatchPullRequestEvents); got == nil || len(got) != 0 {
		t.Fatalf("显式全不选回显 = %#v", got)
	}
}

// newTestRepositoryWatchPlugin 建一个不节流的插件：真实间隔（repositoryWatchRequestSpacing）
// 乘上整包测试的桩请求数是好几分钟。节流本身由
// TestRepositoryWatchSpreadsRequestsOverTime 单独盯着。
func newTestRepositoryWatchPlugin(client *http.Client, baseURL string) *RepositoryWatchPlugin {
	plugin := newRepositoryWatchPlugin(client, baseURL)
	plugin.requestSpacing = 0
	return plugin
}

// 一轮检查要连打好几个接口。原来是背靠背发的，链路抖一下就整轮一起失败——
// 生产上 2026-09-21 一天 62 次轮次失败就是这么来的。拉开之后，同一个抖动窗口
// 最多打掉其中一个请求。
func TestRepositoryWatchSpreadsRequestsOverTime(t *testing.T) {
	var mu sync.Mutex
	var arrivals []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()

	const spacing = 40 * time.Millisecond
	plugin := newRepositoryWatchPlugin(server.Client(), server.URL)
	plugin.requestSpacing = spacing

	started := time.Now()
	for i := 0; i < 4; i++ {
		var payload []struct{}
		if err := plugin.getJSON(context.Background(), "/repos/acme/demo/commits", SettingValues{}, &payload); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(arrivals) != 4 {
		t.Fatalf("arrivals = %d", len(arrivals))
	}
	// 第一个请求不等：节流是拉开间隔，不是给每轮加一个固定的起步延迟。
	if first := arrivals[0].Sub(started); first > spacing {
		t.Fatalf("first request waited %s, spacing should not delay the opening request", first)
	}
	for i := 1; i < len(arrivals); i++ {
		if gap := arrivals[i].Sub(arrivals[i-1]); gap < spacing/2 {
			t.Fatalf("request %d came %s after the previous one, want >= %s", i, gap, spacing)
		}
	}
}

// 节流的等待不能吃掉单请求自己的超时预算：等待发生在 WithTimeout 之前。
// 否则把间隔调大就等于把超时调小，两个设置互相拆台。
func TestRepositoryWatchSpacingDoesNotConsumeRequestTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 比 timeout_seconds 短、但比「timeout 减去节流间隔」长：
		// 如果等待算进了预算，这次请求就会超时。
		time.Sleep(700 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()

	plugin := newRepositoryWatchPlugin(server.Client(), server.URL)
	plugin.requestSpacing = 600 * time.Millisecond
	settings := SettingValues{repositoryWatchSettingTimeout: 1}

	var payload []struct{}
	// 先走一次把节流水位抬起来，第二次才会真的等。
	if err := plugin.getJSON(context.Background(), "/repos/acme/demo/commits", settings, &payload); err != nil {
		t.Fatalf("first request: %v", err)
	}
	if err := plugin.getJSON(context.Background(), "/repos/acme/demo/commits", settings, &payload); err != nil {
		t.Fatalf("spacing ate into the request timeout: %v", err)
	}
}

// 整轮预算按轮询间隔走，并且两头都钳住：一分钟一轮的订阅也要跑得完一次正常检查，
// 而再长的间隔也不该让一轮卡着不放。
func TestRepositoryWatchRoundBudgetFollowsInterval(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval time.Duration
		want     time.Duration
	}{
		{name: "短间隔抬到下限", interval: time.Minute, want: 5 * time.Minute},
		{name: "按间隔来", interval: 15 * time.Minute, want: 15 * time.Minute},
		{name: "长间隔压到上限", interval: 6 * time.Hour, want: 30 * time.Minute},
		{name: "没设间隔也有下限", interval: 0, want: 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := Reminder{IntervalSeconds: int64(tc.interval / time.Second)}
			if got := repositoryWatchRoundBudget(item); got != tc.want {
				t.Fatalf("budget = %s, want %s", got, tc.want)
			}
		})
	}
}

// 有 Token 时 PR 列表走 GraphQL：REST 的 /pulls 每条附带 head 和 base 两份完整仓库
// 对象，占响应的六成，而这里只用得上两个分支名。GraphQL 失败要能退回 REST。
func TestRepositoryWatchPullRequestsPreferGraphQL(t *testing.T) {
	var mu sync.Mutex
	var graphQLCalls, restCalls int
	failGraphQL := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/graphql") {
			graphQLCalls++
			if failGraphQL {
				http.Error(w, `{"message":"graphql down"}`, http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequests":{"nodes":[
				{"number":7,"title":"GraphQL 来的 PR","body":"正文","state":"MERGED","url":"https://example.invalid/pull/7",
				 "createdAt":"2026-09-01T00:00:00Z","updatedAt":"2026-09-02T00:00:00Z","closedAt":"2026-09-02T00:00:00Z",
				 "mergedAt":"2026-09-02T00:00:00Z","mergeCommit":{"oid":"merge-oid"},"author":{"login":"suink"},
				 "baseRefName":"main","headRefName":"feature"}]}}}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/pulls") {
			restCalls++
			_, _ = w.Write([]byte(`[{"number":9,"title":"REST 来的 PR","state":"open","html_url":"https://example.invalid/pull/9",
				"created_at":"2026-09-01T00:00:00Z","updated_at":"2026-09-03T00:00:00Z",
				"user":{"login":"suink"},"base":{"ref":"main"},"head":{"ref":"feature"}}]`))
			return
		}
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()

	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	settings := SettingValues{repositoryWatchSettingToken: "secret"}

	records, err := plugin.collectPullRecords(context.Background(), "acme/demo", "main", settings)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	gq, rest := graphQLCalls, restCalls
	mu.Unlock()
	if gq != 1 || rest != 0 {
		t.Fatalf("有 Token 时应当只走 GraphQL：graphql=%d rest=%d", gq, rest)
	}
	if len(records) != 1 || records[0].Number != 7 {
		t.Fatalf("records = %#v", records)
	}
	// MERGED 要折成 REST 那套 closed + merged_at，下游先看 MergedAt 再看 state。
	if records[0].State != "closed" || records[0].MergedAt == nil {
		t.Fatalf("merged 状态没有对齐 REST：%#v", records[0])
	}
	for _, want := range []struct {
		name, got string
	}{
		{"merge commit", records[0].MergeCommitSHA},
		{"author", records[0].User.Login},
		{"base", records[0].Base.Ref},
		{"head", records[0].Head.Ref},
	} {
		if strings.TrimSpace(want.got) == "" {
			t.Fatalf("%s 没有映射过来：%#v", want.name, records[0])
		}
	}

	// GraphQL 挂了要退回 REST，而不是让整轮失败。
	mu.Lock()
	failGraphQL = true
	mu.Unlock()
	records, err = plugin.collectPullRecords(context.Background(), "acme/demo", "main", settings)
	if err != nil {
		t.Fatalf("GraphQL 失败后没有退回 REST: %v", err)
	}
	if len(records) != 1 || records[0].Number != 9 {
		t.Fatalf("fallback records = %#v", records)
	}
}

// 没有 Token 就只能走 REST，不该白打一次 GraphQL。
func TestRepositoryWatchPullRequestsUseRESTWithoutToken(t *testing.T) {
	var mu sync.Mutex
	var graphQLCalls, restCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/graphql") {
			graphQLCalls++
		} else {
			restCalls++
		}
		_, _ = w.Write([]byte("[]"))
	}))
	defer server.Close()

	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	if _, err := plugin.collectPullRecords(context.Background(), "acme/demo", "main", SettingValues{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if graphQLCalls != 0 || restCalls != 1 {
		t.Fatalf("没有 Token 时应当直接走 REST：graphql=%d rest=%d", graphQLCalls, restCalls)
	}
}

// 「今天也没人 star」不是异常，不该每分钟记一行——线上两个仓库各 547 行/天，日志 18 MB。
func TestStarCursorStalledOnlyOnRealAnomaly(t *testing.T) {
	events := []repositoryWatchStargazer{{ID: "200"}, {ID: "100"}}
	if starCursorStalled(nil, "100", "100") {
		t.Fatal("事件流里没有 star 事件是常态，不该记")
	}
	if starCursorStalled(events, "200", "200") {
		t.Fatal("最新一条就是游标本身，说明没有新 star，不该记")
	}
	if starCursorStalled(events, "", "") || starCursorStalled(events, repositoryWatchNoStarEvent, repositoryWatchNoStarEvent) {
		t.Fatal("还没有游标时无从谈起「没往前走」")
	}
	if !starCursorStalled(events, "100", "100") {
		t.Fatal("拿到了比游标新的事件、游标却没动，这才是该记的异常")
	}
}

// 五类动态都不选也能建：只拿仓库做 Issue 管理、不要推送。这时检查一次 GitHub 都不该请求。
func TestRuntimeCreatesRepositoryWatchWithNoUpdateTypes(t *testing.T) {
	github := &repositoryWatchTestGitHub{commits: []map[string]any{repositoryWatchCommitPayload("base-sha", "initial")}}
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		github.handler(w, r)
	}))
	defer server.Close()
	plugin := newTestRepositoryWatchPlugin(server.Client(), server.URL)
	store := &stubReminderStore{}
	runtime := NewRuntime(BotConfig{}, nilChannel{}, NewPluginManager(plugin), nil, store, nil, nil)
	item, err := runtime.CreateRepositoryWatch(context.Background(), RepositoryWatchCreateInput{
		Repository: "acme/demo", Platform: PlatformOneBotV11, ProfileID: "onebot-main", GroupID: "123",
	})
	if err != nil {
		t.Fatalf("都不选应当允许：%v", err)
	}
	if len(store.items) != 1 || item.WatchCommits || item.WatchPullRequests || item.WatchIssues || item.WatchReleases || item.WatchStars {
		t.Fatalf("item=%#v", item)
	}
	if _, err := plugin.checkSelected(context.Background(), "acme/demo", "main", repositoryWatchSnapshot{}, repositoryWatchSelection{}, nil); err != nil {
		t.Fatalf("都不选时检查不该报错：%v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("都不选时不该请求 GitHub，实际 %d 次", hits.Load())
	}
}
