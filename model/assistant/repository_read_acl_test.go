// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// repositoryReadACLTestGitHub 是 #565 读权限矩阵的夹具：按仓库名区分公开/私有/
// 不存在，记录请求供「拒绝时什么都没发出去」一类断言使用。
type repositoryReadACLTestGitHub struct {
	mu       sync.Mutex
	requests []string
}

func (s *repositoryReadACLTestGitHub) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	switch r.URL.Path {
	case "/repos/acme/public-repo":
		_ = json.NewEncoder(w).Encode(map[string]any{"private": false, "full_name": "acme/public-repo"})
	case "/repos/acme/private-repo":
		_ = json.NewEncoder(w).Encode(map[string]any{"private": true, "full_name": "acme/private-repo"})
	case "/repos/acme/public-repo/contents/README.md", "/repos/acme/private-repo/contents/README.md":
		content := base64.StdEncoding.EncodeToString([]byte("package main\n\nfunc main() {}\n"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type": "file", "path": "README.md", "encoding": "base64", "content": content,
		})
	default:
		http.NotFound(w, r)
	}
}

func (s *repositoryReadACLTestGitHub) count(pred func(string) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, req := range s.requests {
		if pred(req) {
			n++
		}
	}
	return n
}

func repositoryReadACLTool(server *httptest.Server, userID string, settings SettingValues) *dianaGitHubTool {
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	return newDianaGitHubTool(
		runtime,
		MessageEvent{Kind: EventKindPrivate, UserID: userID, RawMessage: "读一下代码"},
		newRepositoryPublishPlugin(server.Client(), server.URL),
		settings,
	)
}

func runRepositoryReadACL(t *testing.T, tool *dianaGitHubTool, repository string) repositoryIssueResult {
	t.Helper()
	return runGitHubReadFile(t, tool, map[string]any{"repository": repository, "path": "README.md"})
}

func runGitHubReadFile(t *testing.T, tool *dianaGitHubTool, input map[string]any) repositoryIssueResult {
	t.Helper()
	reader := &dianaGitHubReadFileTool{github: tool}
	raw, err := reader.Run(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	var result repositoryIssueResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestGitHubReadFileRequiresRepositoryAndPath(t *testing.T) {
	reader := &dianaGitHubReadFileTool{}
	schema := reader.InputSchema()
	if required, _ := schema["required"].([]string); !slices.Equal(required, []string{"repository", "path"}) {
		t.Fatalf("required = %v", required)
	}
	if _, ok := schema["properties"].(map[string]any)["operation"]; ok {
		t.Fatal("读文件工具不能让模型选择写操作")
	}
	props := (&dianaGitHubTool{}).InputSchema()["properties"].(map[string]any)
	if slices.Contains(props["operation"].(map[string]any)["enum"].([]string), "read_file") {
		t.Fatal("通用工具不应再提供缺少必填路径的 read_file 选项")
	}

	github := &repositoryReadACLTestGitHub{}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	tool := repositoryReadACLTool(server, "stranger", SettingValues{
		repositoryPublishSettingToken:   repositoryPublishTestToken,
		repositoryPublishSettingTimeout: 5,
	})
	missing := runGitHubReadFile(t, tool, map[string]any{"repository": "acme/public-repo"})
	if missing.FailureCode != "invalid_input" || !strings.Contains(missing.Message, "path") {
		t.Fatalf("missing path = %#v", missing)
	}
	legacy := runRepositoryPublishToolOnce(t, tool, map[string]any{"operation": "read_file", "repository": "acme/public-repo"})
	if legacy.FailureCode != "invalid_input" || !strings.Contains(legacy.Message, reader.Name()) || legacy.RelayHint == repositoryIssueFailureRelayHint {
		t.Fatalf("旧调用缺 path 时应引导模型自行补全：%+v", legacy)
	}
	if github.count(func(string) bool { return true }) != 0 {
		t.Fatal("路径缺失时不应请求 GitHub")
	}
	result := runGitHubReadFile(t, tool, map[string]any{
		"repository": "acme/public-repo", "path": "README.md", "operation": "create",
		"ref": "release", "start_line": 3, "end_line": 3,
	})
	if !result.OK || result.Operation != "read_file" || result.File == nil || result.File.Ref != "release" || result.File.Content != "3| func main() {}\n" {
		t.Fatalf("file = %+v, message = %s", result.File, result.Message)
	}
}

func TestRepositoryReadPublicRepoOpenToEveryone(t *testing.T) {
	github := &repositoryReadACLTestGitHub{}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()

	// 无全局白名单、无任何逐用户授权，普通用户也要能读公开仓库。
	tool := repositoryReadACLTool(server, "stranger", SettingValues{
		repositoryPublishSettingToken:   repositoryPublishTestToken,
		repositoryPublishSettingTimeout: 5,
	})
	result := runRepositoryReadACL(t, tool, "acme/public-repo")
	if !result.OK {
		t.Fatalf("公开仓库全员可读未生效：%#v", result)
	}
	if !strings.Contains(result.File.Content, "func main") {
		t.Fatalf("读到的内容不对：%+v", result.File)
	}
}

func TestRepositoryReadPrivateRepoRejectsUnauthorizedUser(t *testing.T) {
	github := &repositoryReadACLTestGitHub{}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()

	tool := repositoryReadACLTool(server, "stranger", SettingValues{
		repositoryPublishSettingToken:     repositoryPublishTestToken,
		repositoryPublishSettingAllowlist: "acme/private-repo",
		repositoryPublishSettingTimeout:   5,
	})
	result := runRepositoryReadACL(t, tool, "acme/private-repo")
	if result.OK || result.FailureCode != "permission_denied" {
		t.Fatalf("私有仓库未授权用户应被拒：%#v", result)
	}
	if !strings.Contains(result.Message, "私有仓库") || strings.Contains(result.Message, "func main") {
		t.Fatalf("拒绝提示不该泄露仓库内容：%q", result.Message)
	}
	if got := github.count(func(req string) bool { return strings.Contains(req, "/contents/") }); got != 0 {
		t.Fatalf("被拒后不应再请求文件内容：%v", github.requests)
	}
}

func TestRepositoryReadPrivateRepoAllowsOwnerAndAuthorizedUsers(t *testing.T) {
	cases := []struct {
		name     string
		userID   string
		settings SettingValues
	}{
		{"主人", "owner", SettingValues{
			repositoryPublishSettingToken: repositoryPublishTestToken, repositoryPublishSettingTimeout: 5,
		}},
		{"源码读取授权用户", "reader", SettingValues{
			repositoryPublishSettingToken: repositoryPublishTestToken, repositoryPublishSettingTimeout: 5,
			repositoryPublishSettingCodeUsers: "reader = acme/private-repo",
		}},
		{"Issue 管理人员", "manager", SettingValues{
			repositoryPublishSettingToken: repositoryPublishTestToken, repositoryPublishSettingTimeout: 5,
			repositoryPublishSettingManagerUsers: "manager = acme/private-repo",
			// 已按用户授权的用户读操作也要归因到本人：不配个人 Token 时必须显式
			// 声明沿用全局凭据，否则会先收到 user_token_required。
			repositoryPublishSettingUserAuth: `{"manager":"inherit"}`,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			github := &repositoryReadACLTestGitHub{}
			server := httptest.NewServer(http.HandlerFunc(github.handler))
			defer server.Close()
			tool := repositoryReadACLTool(server, tc.userID, tc.settings)
			result := runRepositoryReadACL(t, tool, "acme/private-repo")
			if !result.OK {
				t.Fatalf("%s 读私有仓库应放行：%#v", tc.name, result)
			}
			if !strings.Contains(result.File.Content, "func main") {
				t.Fatalf("读到的内容不对：%+v", result.File)
			}
		})
	}
}

func TestRepositoryReadMissingRepoIsNotFound(t *testing.T) {
	github := &repositoryReadACLTestGitHub{}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()

	tool := repositoryReadACLTool(server, "owner", SettingValues{
		repositoryPublishSettingToken: repositoryPublishTestToken, repositoryPublishSettingTimeout: 5,
	})
	result := runRepositoryReadACL(t, tool, "acme/ghost")
	if result.OK || result.FailureCode != "not_found" {
		t.Fatalf("不存在/不可见的仓库应报 not_found：%#v", result)
	}
}

// 读操作放宽不等于写操作放宽：公开仓库上无授权用户发起写操作仍应被拦在草稿之外。
func TestRepositoryReadLooseningDoesNotAffectWrites(t *testing.T) {
	github := &repositoryReadACLTestGitHub{}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()

	tool := repositoryReadACLTool(server, "stranger", SettingValues{
		repositoryPublishSettingToken:     repositoryPublishTestToken,
		repositoryPublishSettingAllowlist: "acme/public-repo",
		repositoryPublishSettingTimeout:   5,
	})
	result := runRepositoryPublishToolOnce(t, tool, map[string]any{
		"operation":  "create",
		"repository": "acme/public-repo",
		"title":      "should not be created",
	})
	if result.OK || result.FailureCode != "permission_denied" {
		t.Fatalf("公开仓库的写操作权限不应随读操作放宽：%#v", result)
	}
	if got := github.count(func(req string) bool { return strings.HasPrefix(req, "POST /repos/acme/public-repo/issues") }); got != 0 {
		t.Fatalf("被拒后不应发起写入请求：%v", github.requests)
	}
}

// 「按用户授权只在私聊生效」之后，同一个人在群里就是普通成员：读公开仓库不该再被
// 「请先配置你自己的 GitHub Token」挡下——那是给已授权用户做归因用的，普通成员走
// 公共凭据。漏改这一处会把一次本来人人都能做的公开仓库读取变成报错。
func TestRepositoryReadPublicRepoInGroupNeedsNoPersonalToken(t *testing.T) {
	github := &repositoryReadACLTestGitHub{}
	server := httptest.NewServer(http.HandlerFunc(github.handler))
	defer server.Close()
	settings := SettingValues{
		repositoryPublishSettingToken: repositoryPublishTestToken,
		// 这个人在私聊里是管理员，但没有配自己的 Token。
		repositoryPublishSettingManagerUsers: "manager = acme/public-repo",
		repositoryPublishSettingTimeout:      5,
	}
	runtime := NewRuntime(BotConfig{OwnerID: "owner"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	inGroup := newDianaGitHubTool(runtime, MessageEvent{
		Kind: EventKindGroup, GroupID: "group-1", UserID: "manager", RawMessage: "看看这个仓库",
	}, newRepositoryPublishPlugin(server.Client(), server.URL), settings)

	result := runRepositoryPublishToolOnce(t, inGroup, map[string]any{
		"operation": "read_file", "repository": "acme/public-repo", "path": "README.md",
	})
	if !result.OK || result.File == nil || !strings.Contains(result.File.Content, "func main") {
		t.Fatalf("群里读公开仓库被挡下：%#v", result)
	}

	// 同一个人在私聊里仍然按已授权用户处理：没有个人 Token 就要求先配。
	inPrivate := newDianaGitHubTool(runtime, MessageEvent{
		Kind: EventKindPrivate, UserID: "manager", RawMessage: "看看这个仓库",
	}, newRepositoryPublishPlugin(server.Client(), server.URL), settings)
	denied := runRepositoryPublishToolOnce(t, inPrivate, map[string]any{
		"operation": "read_file", "repository": "acme/public-repo", "path": "README.md",
	})
	if denied.OK || denied.FailureCode != "user_token_required" {
		t.Fatalf("私聊里的已授权用户应按本人 Token 归因：%#v", denied)
	}
}

func TestRepositoryReadPrivateRepoGroupManagers(t *testing.T) {
	cases := []struct {
		name     string
		settings SettingValues
		role     GroupRole
		failure  string
	}{
		{"personal manager", SettingValues{repositoryPublishSettingManagerUsers: "reader = acme/private-repo", repositoryPublishSettingUserAuth: `{"reader":"inherit"}`}, "", ""},
		{"legacy manager", SettingValues{repositoryPublishSettingUserAccess: "reader = acme/private-repo", repositoryPublishSettingUserAuth: `{"reader":"inherit"}`}, "", ""},
		{"missing personal token", SettingValues{repositoryPublishSettingManagerUsers: "reader = acme/private-repo"}, "", "user_token_required"},
		{"group manager", SettingValues{repositoryPublishSettingManagerGroups: "group-1 = acme/private-repo"}, "", ""},
		{"group role allowed", SettingValues{repositoryPublishSettingManagerGroups: "group-1 = acme/private-repo#group_admin"}, GroupRoleAdmin, ""},
		{"group role denied", SettingValues{repositoryPublishSettingManagerGroups: "group-1 = acme/private-repo#group_admin"}, GroupRoleMember, "permission_denied"},
		{"group role unknown", SettingValues{repositoryPublishSettingManagerGroups: "group-1 = acme/private-repo#group_admin"}, "", "permission_denied"},
		{"unrelated repository", SettingValues{repositoryPublishSettingManagerUsers: "reader = acme/other"}, GroupRoleAdmin, "permission_denied"},
		{"unrelated group", SettingValues{repositoryPublishSettingManagerGroups: "group-2 = acme/private-repo"}, GroupRoleAdmin, "permission_denied"},
		{"platform admin only", SettingValues{}, GroupRoleAdmin, "permission_denied"},
		{"code reader only", SettingValues{repositoryPublishSettingCodeUsers: "reader = acme/private-repo"}, "", "permission_denied"},
		{"drafter only", SettingValues{repositoryPublishSettingDraftUsers: "reader = acme/private-repo"}, "", "permission_denied"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			github := &repositoryReadACLTestGitHub{}
			server := httptest.NewServer(http.HandlerFunc(github.handler))
			defer server.Close()
			tc.settings[repositoryPublishSettingToken] = repositoryPublishTestToken
			tc.settings[repositoryPublishSettingTimeout] = 5
			tool := repositoryReadACLTool(server, "reader", tc.settings)
			tool.event.Kind = EventKindGroup
			tool.event.GroupID = "group-1"
			tool.event.SenderRole = string(tc.role)
			result := runRepositoryReadACL(t, tool, "acme/private-repo")
			if result.FailureCode != tc.failure || result.OK != (tc.failure == "") {
				t.Fatalf("unexpected group read result: %#v", result)
			}
			if tc.failure != "" && github.count(func(req string) bool { return strings.Contains(req, "/contents/") }) != 0 {
				t.Fatal("denied read requested private contents")
			}
		})
	}
}

// Every repository-scoped read must pass the same ACL before fetching its resource.
func TestRepositoryPrivateGroupReadOperationMatrix(t *testing.T) {
	for _, operation := range []string{"repo", "search", "get", "pull_files", "read_file"} {
		for _, authorized := range []bool{false, true} {
			name := operation + "/denied"
			if authorized {
				name = operation + "/allowed"
			}
			t.Run(name, func(t *testing.T) {
				var requestCount atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requestCount.Add(1)
					if r.URL.Path == "/repos/acme/private-repo" {
						_ = json.NewEncoder(w).Encode(map[string]any{"private": true, "full_name": "acme/private-repo", "html_url": "https://github.com/acme/private-repo"})
						return
					}
					// A distinct downstream failure proves the read passed the ACL;
					// resource parsing is exercised by each operation's existing tests.
					http.NotFound(w, r)
				}))
				defer server.Close()
				settings := SettingValues{repositoryPublishSettingToken: repositoryPublishTestToken, repositoryPublishSettingTimeout: 5}
				if authorized {
					settings[repositoryPublishSettingManagerUsers] = "reader = acme/private-repo"
					settings[repositoryPublishSettingUserAuth] = `{"reader":"inherit"}`
				}
				tool := repositoryReadACLTool(server, "reader", settings)
				tool.event.Kind, tool.event.GroupID = EventKindGroup, "group-1"
				result := runRepositoryPublishToolOnce(t, tool, map[string]any{
					"operation": operation, "repository": "acme/private-repo", "query": "bug", "number": 1, "path": "README.md",
				})
				requests := requestCount.Load()
				if authorized {
					if requests < 2 || result.FailureCode == "permission_denied" || result.FailureCode == "user_token_required" {
						t.Fatalf("authorized read did not reach resource: requests=%d result=%#v", requests, result)
					}
				} else if requests != 1 || result.FailureCode != "permission_denied" {
					t.Fatalf("unauthorized read escaped ACL: requests=%d result=%#v", requests, result)
				}
			})
		}
	}
}

func TestRepositoryReadOnlyOperationClassification(t *testing.T) {
	for _, op := range []string{"repo", "repo_search", "search", "get", "pull_files", "read_file"} {
		if !repositoryIssueReadOnlyOperation(op) {
			t.Errorf("read %q classified as mutation", op)
		}
	}
	for _, op := range []string{"create", "update", "comment", "review", "close", "reopen", "approve", "cancel_draft"} {
		if repositoryIssueReadOnlyOperation(op) {
			t.Errorf("mutation %q classified as read", op)
		}
	}
}
