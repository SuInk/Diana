// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package webui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/storage"
	"github.com/gin-gonic/gin"
)

// 工作区容器：能起容器的机器上，Agent 的文件、截图、命令产物都在共享容器的卷里，每个会话
// 范围（机器人 × 平台 × 群或私聊）一个目录 /work/<范围>，宿主工作目录里看不到。文件页
// 在分区卡片下面按范围列出来，点进去逐层浏览、预览、下载。
//
// 删除先进这个范围自己的 .trash/，容器里的回收站不自动清理，要腾空间得清空它；也可以
// 整个清空一个范围，等于那个会话里的 sh_reset。访问以范围自己的 uid 走 docker exec，和那个会话看到的一样，指到范围外的链接打不开。

// agentWorkspaceBoxBackend 是文件页要用的容器能力，测试里换掉免得真去起容器。
type agentWorkspaceBoxBackend struct {
	status func() (bool, string)
	scopes func() ([]agent.BoxScope, error)
	store  func(scope string) (agent.FileStore, error)
	sizes  func(ctx context.Context) (map[string]int64, error)
	reset  func(ctx context.Context, scope string) error
}

// agentWorkspaceNameStore 从本地库查群名和昵称，查不到的不放进结果。
type agentWorkspaceNameStore interface {
	GroupNamesByID(ctx context.Context, groupIDs []string) map[string]string
	ResolveUserDisplayNames(ctx context.Context, userIDs []string) (map[string]string, error)
}

// defaultAgentWorkspaceBox 读范围登记前先把登记表位置（工作目录的 .diana/）告诉 agent 包：
// 平时启动时维护协程已经设过，这里不依赖它先跑到。
func defaultAgentWorkspaceBox(root func() string) agentWorkspaceBoxBackend {
	locate := func() { agent.SetBoxStateDir(agent.DianaStateDir(root())) }
	return agentWorkspaceBoxBackend{
		status: agent.BoxStatus,
		scopes: func() ([]agent.BoxScope, error) {
			locate()
			return agent.BoxScopes()
		},
		store: func(scope string) (agent.FileStore, error) {
			locate()
			return agent.BoxScopeFileStore(scope)
		},
		sizes: agent.BoxScopeSizes,
		reset: func(ctx context.Context, scope string) error {
			locate()
			return agent.ResetBoxScope(ctx, scope)
		},
	}
}

// AgentWorkspaceBoxScope 是概览里的一个范围卡片。
type AgentWorkspaceBoxScope struct {
	Scope    string `json:"scope"`
	BotID    string `json:"bot_id,omitempty"`
	BotName  string `json:"bot_name,omitempty"`
	Platform string `json:"platform,omitempty"`
	// Session 是会话的原始写法（group:123、private:456），SessionLabel 是给人看的。
	Session      string `json:"session,omitempty"`
	SessionLabel string `json:"session_label,omitempty"`
	// SessionID 是群号或对方账号，SessionName 是群名或昵称（本地库里没有时为空）。
	SessionID   string `json:"session_id,omitempty"`
	SessionName string `json:"session_name,omitempty"`
}

type AgentWorkspaceBoxOverview struct {
	Available bool                     `json:"available"`
	Reason    string                   `json:"reason,omitempty"`
	Root      string                   `json:"root"`
	Scopes    []AgentWorkspaceBoxScope `json:"scopes"`
}

func (h *AgentWorkspaceHandler) boxOverview(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	available, reason := h.box.status()
	scopes, err := h.box.scopes()
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	names := h.profileNames()
	out := AgentWorkspaceBoxOverview{Available: available, Reason: reason, Root: agent.BoxWorkDir, Scopes: []AgentWorkspaceBoxScope{}}
	for _, scope := range scopes {
		out.Scopes = append(out.Scopes, describeBoxScope(scope, names))
	}
	h.fillSessionNames(c.Request.Context(), out.Scopes)
	sort.SliceStable(out.Scopes, func(i, j int) bool {
		a, b := out.Scopes[i], out.Scopes[j]
		// 认得出的排前面，按机器人、平台、会话；认不出的按范围名。
		if (a.Session == "") != (b.Session == "") {
			return a.Session != ""
		}
		if a.BotName != b.BotName {
			return a.BotName < b.BotName
		}
		if a.Platform != b.Platform {
			return a.Platform < b.Platform
		}
		return a.Session < b.Session
	})
	c.JSON(http.StatusOK, out)
}

// profileNames 是机器人 ID → 名字。
func (h *AgentWorkspaceHandler) profileNames() map[string]string {
	names := map[string]string{}
	if h.runtime == nil {
		return names
	}
	for _, profile := range h.runtime.ProfileConfigs() {
		names[profile.ID] = firstNonEmptyString(profile.Name, profile.ID)
	}
	return names
}

// describeBoxScope 把登记的会话 key（["机器人 ID","平台","group:123"]）拆成卡片上的字段。
func describeBoxScope(scope agent.BoxScope, names map[string]string) AgentWorkspaceBoxScope {
	out := AgentWorkspaceBoxScope{Scope: scope.Scope}
	var parts []string
	if scope.Key == "" || json.Unmarshal([]byte(scope.Key), &parts) != nil || len(parts) != 3 {
		return out
	}
	out.BotID, out.Platform, out.Session = parts[0], parts[1], parts[2]
	out.BotName = names[out.BotID]
	out.SessionLabel = boxSessionLabel(out.Session, out.BotID)
	_, out.SessionID = boxSessionTarget(out.Session)
	return out
}

// boxSessionLabel 把 sessionKey 的写法变成「群 123」「私聊 456」；带命名空间前缀的保留前缀。
// 多机器人时命名空间就是机器人 ID，卡片副标题已经写了是哪台机器人，这时前缀不再重复。
func boxSessionLabel(session, botID string) string {
	prefix := ""
	rest := session
	for _, kind := range []string{"group:", "private:"} {
		if i := strings.LastIndex(session, kind); i >= 0 {
			prefix, rest = strings.TrimSuffix(session[:i], ":"), session[i:]
			break
		}
	}
	label := rest
	if id, ok := strings.CutPrefix(rest, "group:"); ok {
		label = "群 " + id
	} else if id, ok := strings.CutPrefix(rest, "private:"); ok {
		label = "私聊 " + id
	}
	if prefix != "" && prefix != botID {
		label = prefix + " · " + label
	}
	return label
}

func (h *AgentWorkspaceHandler) boxStore(c *gin.Context, scope string) (agent.FileStore, bool) {
	store, err := h.box.store(scope)
	if err != nil {
		writeWorkspaceError(c, err)
		return nil, false
	}
	return store, true
}

func (h *AgentWorkspaceHandler) boxList(c *gin.Context, scope, rel string) {
	store, ok := h.boxStore(c, scope)
	if !ok {
		return
	}
	listing, err := listBoxWorkspace(c, store, scope, rel)
	if err != nil {
		writeWorkspaceError(c, err)
		return
	}
	c.JSON(http.StatusOK, listing)
}

func listBoxWorkspace(c *gin.Context, store agent.FileStore, scope, rel string) (AgentWorkspaceListing, error) {
	ctx := c.Request.Context()
	relSlash := filepath.ToSlash(rel)
	listing := AgentWorkspaceListing{Root: agent.BoxWorkDir + "/" + scope, Path: relSlash, Exists: true, Entries: []AgentWorkspaceEntry{}}
	if rel == "." {
		listing.Path = ""
	}
	infos, err := store.ReadDir(ctx, relSlash)
	if err != nil {
		return listing, err
	}
	for _, info := range infos {
		child := path.Join(relSlash, info.Name())
		entry := AgentWorkspaceEntry{Name: info.Name(), Path: child, Kind: "file", Modified: info.ModTime()}
		if info.Mode()&fs.ModeSymlink != 0 {
			entry.Symlink = true
			// Stat 跟着链接走，落到范围外或目标不在了都算失效：以范围 uid 本来就打不开。
			resolved, err := store.Stat(ctx, child)
			if err != nil {
				entry.Kind = "link"
				listing.Entries = append(listing.Entries, entry)
				continue
			}
			info = resolved
			entry.Modified = info.ModTime()
		}
		switch {
		case info.IsDir():
			entry.Kind = "dir"
		case info.Mode().IsRegular():
			entry.Size = info.Size()
		default:
			continue
		}
		listing.Entries = append(listing.Entries, entry)
	}
	sortWorkspaceEntries(listing.Entries)
	if len(listing.Entries) > agentWorkspaceListLimit {
		listing.Entries = listing.Entries[:agentWorkspaceListLimit]
		listing.Truncated = true
	}
	return listing, nil
}

func (h *AgentWorkspaceHandler) boxFile(c *gin.Context, scope, rel string) {
	store, ok := h.boxStore(c, scope)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	relSlash := filepath.ToSlash(rel)
	info, err := store.Stat(ctx, relSlash)
	if err != nil {
		writeWorkspaceError(c, err)
		return
	}
	if !info.Mode().IsRegular() {
		writeError(c, http.StatusBadRequest, errors.New("只能打开普通文件"))
		return
	}
	if info.Size() > agent.BoxCopyOutMaxBytes {
		writeError(c, http.StatusRequestEntityTooLarge, errors.New("容器里的文件超过 100 MB，页面取不出来"))
		return
	}
	file, err := store.Open(ctx, relSlash)
	if err != nil {
		writeWorkspaceError(c, err)
		return
	}
	defer file.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(file, head)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		writeWorkspaceError(c, err)
		return
	}
	name := path.Base(relSlash)
	contentType, inline := workspaceContentType(name, head[:n])
	disposition := "attachment"
	if inline && c.Query("download") != "1" {
		disposition = "inline"
	}
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	writeWorkspaceFileSecurityHeaders(c, contentType)
	http.ServeContent(c.Writer, c.Request, name, info.ModTime(), file)
}

// boxSizes 是「全部会话」里每个范围目录的大小：工作区满了要看得出是哪个会话占的。
func (h *AgentWorkspaceHandler) boxSizes(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	sizes, err := h.box.sizes(c.Request.Context())
	if err != nil {
		writeError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, AgentWorkspaceSizes{Sizes: sizes})
}

// boxSessionTarget 从会话键里取出类型（group、private）和号码；认不出的两个都是空串。
func boxSessionTarget(session string) (kind, id string) {
	for _, kind := range []string{"group", "private"} {
		if i := strings.LastIndex(session, kind+":"); i == 0 || i > 0 && session[i-1] == ':' {
			return kind, session[i+len(kind)+1:]
		}
	}
	return "", ""
}

// fillSessionNames 给会话补上群名和昵称：满屏号码认不出是哪个群。
func (h *AgentWorkspaceHandler) fillSessionNames(ctx context.Context, scopes []AgentWorkspaceBoxScope) {
	if h.names == nil {
		return
	}
	ids := map[string][]string{}
	for _, scope := range scopes {
		if kind, id := boxSessionTarget(scope.Session); id != "" {
			ids[kind] = append(ids[kind], id)
		}
	}
	names := map[string]map[string]string{"group": h.names.GroupNamesByID(ctx, ids["group"])}
	if users, err := h.names.ResolveUserDisplayNames(ctx, ids["private"]); err == nil {
		names["private"] = users
	}
	for i := range scopes {
		kind, id := boxSessionTarget(scopes[i].Session)
		scopes[i].SessionName = names[kind][id]
	}
}

// boxReset 永久清空一个会话的工作区。
func (h *AgentWorkspaceHandler) boxReset(c *gin.Context) {
	var request struct {
		Scope string `json:"scope"`
	}
	if err := c.ShouldBindJSON(&request); err != nil || strings.TrimSpace(request.Scope) == "" {
		writeError(c, http.StatusBadRequest, errors.New("缺少 scope"))
		return
	}
	scope := strings.TrimSpace(request.Scope)
	if err := h.box.reset(c.Request.Context(), scope); err != nil {
		writeWorkspaceError(c, err)
		return
	}
	recordAppLog(c.Request.Context(), h.logs, storage.AppLogEntry{
		Kind:    storage.LogKindOperation,
		Level:   storage.LogLevelInfo,
		Action:  "workspace_box_reset",
		Message: "清空会话工作区：" + scope,
		Actor:   requestActor(c),
		Target:  scope,
	})
	c.JSON(http.StatusOK, gin.H{"scope": scope})
}
