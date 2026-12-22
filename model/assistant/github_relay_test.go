// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SuInk/diana/model/agent"
)

func TestGitHubRelayRouteClassifiesWrites(t *testing.T) {
	cases := []struct {
		kind       agent.BoxRelayKind
		method     string
		url        string
		body       string
		repository string
		write      bool
		host       string
	}{
		{agent.BoxRelayGH, "GET", "http://api.github.com/repos/o/r/pulls", "", "o/r", false, "api.github.com"},
		{agent.BoxRelayGH, "POST", "http://api.github.com/repos/o/r/pulls", "{}", "o/r", true, "api.github.com"},
		{agent.BoxRelayGH, "POST", "http://api.github.com/graphql", `{"query":"query { viewer { login } }"}`, "", false, "api.github.com"},
		{agent.BoxRelayGH, "POST", "http://api.github.com/graphql", `{"query":"{ viewer { login } }"}`, "", false, "api.github.com"},
		{agent.BoxRelayGH, "POST", "http://api.github.com/graphql", `{"query":"mutation CreatePR { createPullRequest(input:{}) { pullRequest { url } } }"}`, "", true, "api.github.com"},
		{agent.BoxRelayGH, "POST", "http://api.github.com/graphql", `not json`, "", true, "api.github.com"},
		{agent.BoxRelayGit, "GET", "http://github.com/o/r.git/info/refs?service=git-upload-pack", "", "o/r", false, "github.com"},
		{agent.BoxRelayGit, "POST", "http://github.com/o/r.git/git-upload-pack", "x", "o/r", false, "github.com"},
		{agent.BoxRelayGit, "GET", "http://github.com/o/r.git/info/refs?service=git-receive-pack", "", "o/r", true, "github.com"},
		{agent.BoxRelayGit, "POST", "http://github.com/o/r/git-receive-pack", "x", "o/r", true, "github.com"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		target, ok := githubRelayRoute(tc.kind, req, []byte(tc.body))
		if !ok || target.repository != tc.repository || target.write != tc.write || target.upstream.Host != tc.host || target.upstream.Scheme != "https" {
			t.Fatalf("%s %s %s: %+v ok=%v", tc.kind, tc.method, tc.url, target, ok)
		}
	}
	for _, raw := range []string{"http://evil.example/repos/o/r", "http://127.0.0.1/repos/o/r"} {
		if _, ok := githubRelayRoute(agent.BoxRelayGH, httptest.NewRequest("GET", raw, nil), nil); ok {
			t.Fatalf("%s must not be relayed", raw)
		}
	}
	if _, ok := githubRelayRoute(agent.BoxRelayGit, httptest.NewRequest("GET", "http://github.com/onlyowner", nil), nil); ok {
		t.Fatal("a git path without a repository must not be relayed")
	}
}

func TestGitHubRelayAuthorizesBySpeaker(t *testing.T) {
	settings := SettingValues{
		repositoryPublishSettingToken:     "shared-token",
		repositoryPublishSettingAllowlist: "o/allowed",
	}
	relay := func(user string, owner bool) *githubRelay {
		return &githubRelay{
			tool:       &dianaGitHubTool{event: MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: user}, settings: settings},
			owner:      owner,
			visibility: map[string]string{"o/r": repositoryVisibilityPublic},
		}
	}
	ctx := context.Background()
	if token, denied := relay("10001", true).authorize(ctx, githubRelayTarget{repository: "o/r", write: true}); denied != "" || token != "shared-token" {
		t.Fatalf("owner write = %q %q", token, denied)
	}
	if token, denied := relay("10001", true).authorize(ctx, githubRelayTarget{write: true}); denied != "" || token != "shared-token" {
		t.Fatalf("owner graphql mutation = %q %q", token, denied)
	}
	member := relay("20002", false)
	if token, denied := member.authorize(ctx, githubRelayTarget{repository: "o/r", write: true}); denied == "" || token != "" {
		t.Fatalf("a member must not write without a grant: %q %q", token, denied)
	}
	if token, denied := member.authorize(ctx, githubRelayTarget{repository: "o/r"}); denied != "" || token != "shared-token" {
		t.Fatalf("a member reads public repositories: %q %q", token, denied)
	}
	// 看不出仓库的请求可能碰到主人的私库。
	for _, write := range []bool{false, true} {
		if token, denied := member.authorize(ctx, githubRelayTarget{write: write}); denied == "" || token != "" {
			t.Fatalf("a member's repository-less request (write=%v) = %q %q", write, token, denied)
		}
	}

	// 被拒的请求不往外发，直接回 403 和原因。
	req := httptest.NewRequest("POST", "http://api.github.com/repos/o/r/issues", strings.NewReader("{}"))
	req = req.WithContext(agent.WithBoxRelayKind(req.Context(), agent.BoxRelayGH))
	rec := httptest.NewRecorder()
	member.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Diana: ") {
		t.Fatalf("denied write = %d %s", rec.Code, rec.Body.String())
	}
}
