// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/agent"
)

// githubRelay 处理工作区命令里 gh 和 git 发往 GitHub 的请求，见 agent/workbox_relay.go。
//
// 授权口径和 github 工具一致，都按这条命令的发言者核对：
//   - 写（REST 的非 GET、git push、GraphQL mutation）要过 validateWriteAccess，凭据用
//     repositoryPublishCredential 为这个仓库选的那份；不走草稿和确认码，bash 里本来就是
//     发言者自己写的命令；
//   - 读公开仓库照常放行；私有仓库要过 validatePrivateReadAccess；
//   - 路径里看不出仓库的请求（GraphQL、/user 之类）可能碰到任何仓库，只给主人，
//     或者用发言者自己配的 Token。
type githubRelay struct {
	tool   *dianaGitHubTool
	owner  bool
	client *http.Client

	mu         sync.Mutex
	visibility map[string]string
}

const githubRelayMaxBody = 64 << 20

func (r *Runtime) githubRelayForEvent(event MessageEvent, owner bool) http.Handler {
	pluginValue, settings, enabled := r.pluginWithSettingsForEvent(repositoryPublishPluginID, event)
	if !enabled {
		return nil
	}
	plugin, ok := pluginValue.(*RepositoryPublishPlugin)
	if !ok {
		return nil
	}
	return &githubRelay{
		tool:       newDianaGitHubTool(r, event, plugin, settings),
		owner:      owner,
		client:     githubRelayClient(),
		visibility: map[string]string{},
	}
}

// githubRelayClient 不跟随跳转：gh 和 git 自己会处理，跟随了反而可能把令牌带到别的主机。
func githubRelayClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// githubRelayTarget 是一次请求要发往哪里、碰哪个仓库、算不算写。
type githubRelayTarget struct {
	upstream   *url.URL
	repository string
	write      bool
	git        bool
}

func (g *githubRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	// 处理器里 panic 时 net/http 不会替这条连接回话，gh 会一直等到命令超时。
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Printf("github relay: panic: %v", recovered)
			githubRelayError(w, http.StatusBadGateway, "中继内部错误")
		}
	}()
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(req.Body, githubRelayMaxBody+1))
		if err != nil {
			githubRelayError(w, http.StatusBadRequest, "读取请求失败")
			return
		}
		if len(body) > githubRelayMaxBody {
			githubRelayError(w, http.StatusRequestEntityTooLarge, "请求太大")
			return
		}
	}
	target, ok := githubRelayRoute(agent.BoxRelayKindFrom(req.Context()), req, body)
	if !ok {
		githubRelayError(w, http.StatusForbidden, "Diana 的 GitHub 中继只转发 github.com、api.github.com 和 uploads.github.com")
		return
	}
	token, denied := g.authorize(req.Context(), target)
	if denied != "" {
		githubRelayError(w, http.StatusForbidden, denied)
		return
	}
	out, err := http.NewRequestWithContext(req.Context(), req.Method, target.upstream.String(), bytes.NewReader(body))
	if err != nil {
		githubRelayError(w, http.StatusBadRequest, "请求无效")
		return
	}
	for key, values := range req.Header {
		switch http.CanonicalHeaderKey(key) {
		case "Authorization", "Cookie", "Proxy-Authorization", "Connection", "Keep-Alive", "Transfer-Encoding", "Upgrade":
			continue
		}
		out.Header[key] = values
	}
	out.ContentLength = int64(len(body))
	if token != "" {
		if target.git {
			out.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token)))
		} else {
			out.Header.Set("Authorization", "token "+token)
		}
	}
	resp, err := g.client.Do(out)
	if err != nil {
		githubRelayError(w, http.StatusBadGateway, "连接 GitHub 失败")
		return
	}
	defer resp.Body.Close()
	if target.write {
		log.Printf("github relay: user=%s repo=%s %s %s -> %d", g.tool.event.UserID, firstNonEmpty(target.repository, "-"), req.Method, target.upstream.Path, resp.StatusCode)
	}
	for key, values := range resp.Header {
		w.Header()[key] = values
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// githubRelayRoute 认出请求的去处。gh 发来的是完整的 api.github.com 请求；git 那一路
// 已经去掉了密钥前缀，路径是 /owner/repo(.git)/...。
func githubRelayRoute(kind agent.BoxRelayKind, req *http.Request, body []byte) (githubRelayTarget, bool) {
	host := strings.ToLower(req.Host)
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	path := req.URL.EscapedPath()
	upstream := &url.URL{Scheme: "https", Path: req.URL.Path, RawPath: req.URL.RawPath, RawQuery: req.URL.RawQuery}
	read := req.Method == http.MethodGet || req.Method == http.MethodHead || req.Method == http.MethodOptions
	switch kind {
	case agent.BoxRelayGit:
		upstream.Host = "github.com"
		parts := strings.SplitN(strings.TrimPrefix(path, "/"), "/", 3)
		if len(parts) < 3 || parts[0] == "" || parts[1] == "" {
			return githubRelayTarget{}, false
		}
		repository := parts[0] + "/" + strings.TrimSuffix(parts[1], ".git")
		push := strings.HasSuffix(path, "/git-receive-pack") || req.URL.Query().Get("service") == "git-receive-pack"
		// git 只有这两种服务：拉取（upload-pack）是读，推送是写。别的写请求一律当写处理。
		return githubRelayTarget{upstream: upstream, repository: repository, write: push || !read && !strings.HasSuffix(path, "/git-upload-pack"), git: true}, true
	case agent.BoxRelayGH:
		switch host {
		case "api.github.com", "uploads.github.com":
		default:
			return githubRelayTarget{}, false
		}
		upstream.Host = host
		// gh 对 github.com 发的请求路径带 /api/v3 前缀时也是 GitHub Enterprise 才用，这里不认。
		target := githubRelayTarget{upstream: upstream, write: !read}
		if path == "/graphql" {
			target.write = githubGraphQLMutation(body)
			return target, true
		}
		if rest, ok := strings.CutPrefix(path, "/repos/"); ok {
			parts := strings.SplitN(rest, "/", 3)
			if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
				target.repository = parts[0] + "/" + parts[1]
			}
		}
		return target, true
	}
	return githubRelayTarget{}, false
}

// githubGraphQLMutation 判断 GraphQL 请求里有没有 mutation。看不懂的请求按写处理。
func githubGraphQLMutation(body []byte) bool {
	var payload struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return true
	}
	query := strings.TrimSpace(payload.Query)
	for strings.HasPrefix(query, "#") {
		_, query, _ = strings.Cut(query, "\n")
		query = strings.TrimSpace(query)
	}
	return !(strings.HasPrefix(query, "{") || strings.HasPrefix(query, "query"))
}

// authorize 返回这次请求用的令牌；被拒时返回原因。
func (g *githubRelay) authorize(ctx context.Context, target githubRelayTarget) (string, string) {
	t := g.tool
	if target.repository == "" {
		if g.owner {
			token, apiErr := t.repositoryPublishCredential(ctx, "")
			if apiErr != nil {
				return "", t.failureMessage(apiErr.Code)
			}
			return token, ""
		}
		tokens, _ := repositoryPublishUserTokens(t.settings.String(repositoryPublishSettingUserTokens, ""))
		if token := strings.TrimSpace(tokens[strings.TrimSpace(t.event.UserID)]); token != "" {
			return token, ""
		}
		return "", "这个请求看不出是哪个仓库（GraphQL、/user 之类），只有主人或配了自己 GitHub Token 的用户能用。可以改用 gh api repos/<owner>/<repo>/... 的 REST 接口。"
	}
	if target.write {
		if code, message := t.validateWriteAccess(target.repository, g.owner); code != "" {
			return "", firstNonEmpty(message, t.failureMessage(code))
		}
		token, apiErr := t.repositoryPublishCredential(ctx, target.repository)
		if apiErr != nil {
			return "", t.failureMessage(apiErr.Code)
		}
		return token, ""
	}
	if !g.owner {
		if code, message := t.validateReadCredential(target.repository); code != "" {
			return "", firstNonEmpty(message, t.failureMessage(code))
		}
		if g.repositoryVisibility(ctx, target.repository) != repositoryVisibilityPublic {
			if code, message := t.validatePrivateReadAccess(ctx, target.repository); code != "" {
				return "", firstNonEmpty(message, t.failureMessage(code))
			}
		}
	}
	// 公开仓库的 git 拉取不带令牌：限定了仓库范围的令牌拿去拉别人的公开仓库，GitHub
	// 反而回 403。REST 照常带上，免得吃匿名的限流。
	if target.git && g.repositoryVisibility(ctx, target.repository) == repositoryVisibilityPublic {
		return "", ""
	}
	token, apiErr := t.repositoryPublishCredential(ctx, target.repository)
	if apiErr != nil {
		// 公开仓库没有凭据也读得了。
		if g.repositoryVisibility(ctx, target.repository) == repositoryVisibilityPublic {
			return "", ""
		}
		return "", t.failureMessage(apiErr.Code)
	}
	return token, ""
}

func (g *githubRelay) repositoryVisibility(ctx context.Context, repository string) string {
	key := strings.ToLower(repository)
	g.mu.Lock()
	visibility, ok := g.visibility[key]
	g.mu.Unlock()
	if ok {
		return visibility
	}
	visibility, apiErr := g.tool.repositoryVisibility(ctx, repository)
	if apiErr != nil {
		visibility = "not_found"
	}
	g.mu.Lock()
	g.visibility[key] = visibility
	g.mu.Unlock()
	return visibility
}

func githubRelayError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "Diana: " + message})
}
