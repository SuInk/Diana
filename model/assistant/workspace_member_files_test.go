// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
)

func memberRegistryForTest(t *testing.T, r *Runtime, event MessageEvent) *agent.ToolRegistry {
	t.Helper()
	reg, err := r.newAgentRegistry(context.Background(), r.effectiveConfigForEvent(event), event, RelationshipPolicy{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	return reg
}

func memberReadForTest(t *testing.T, r *Runtime, event MessageEvent) agent.Tool {
	t.Helper()
	read, ok := memberRegistryForTest(t, r, event).Get("read")
	if !ok {
		t.Fatal("群成员应有 read")
	}
	return read
}

// 工作区在宿主上时，群成员的 read 只读得到本群存过、内容没变的文件；主人的文件、别的群的
// 文件都读不到，报错也不透露文件在不在。
func TestMemberReadIsLimitedToGroupFiles(t *testing.T) {
	r, event := groupWorkspaceTestRuntime(t)
	ctx := context.Background()
	picture := workspaceTestPNG(t, 8, 6)
	saved, err := r.saveWorkspacePayload(event, workspaceMediaPayload{data: picture, name: "avatar.png"}, "downloads/groups/a/", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	note, err := r.saveWorkspacePayload(event, workspaceMediaPayload{data: []byte("第一行\n第二行\n"), name: "note.txt"}, "downloads/groups/a/", false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(AgentWorkspaceDir(), "downloads", "owner-note.txt")
	if err := os.WriteFile(private, []byte("主人的内容"), 0o600); err != nil {
		t.Fatal(err)
	}

	read := memberReadForTest(t, r, event)
	if _, err := read.Run(ctx, map[string]any{"path": saved.Path}); err != nil {
		t.Fatalf("本群的图片应能看: %v", err)
	}
	if parts := read.(agent.ToolResultPartsTool).ToolResultParts(""); len(parts) != 1 || !strings.HasPrefix(parts[0].ImageURL, "data:image/png;base64,") {
		t.Fatalf("应附上真实画面: %+v", parts)
	}
	if out, err := read.Run(ctx, map[string]any{"path": note.Path, "offset": 2}); err != nil || !strings.Contains(out, "第二行") {
		t.Fatalf("本群的文本应能按行读: %q %v", out, err)
	}

	_, existing := read.Run(ctx, map[string]any{"path": "downloads/owner-note.txt"})
	_, missing := read.Run(ctx, map[string]any{"path": "downloads/no-such-file.txt"})
	if existing == nil || missing == nil || existing.Error() != missing.Error() || strings.Contains(existing.Error(), "主人的内容") {
		t.Fatalf("没有访问记录的路径应统一拒绝: existing=%v missing=%v", existing, missing)
	}
	if _, err := read.Run(ctx, map[string]any{"path": private}); err == nil {
		t.Fatal("写绝对路径也不该读到主人的文件")
	}

	other := event
	other.GroupID = "group-b"
	if _, err := memberReadForTest(t, r, other).Run(ctx, map[string]any{"path": note.Path}); err == nil {
		t.Fatal("别的群不该读到本群的文件")
	}

	if err := os.WriteFile(filepath.Join(AgentWorkspaceDir(), filepath.FromSlash(note.Path)), []byte("换过的内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := read.Run(ctx, map[string]any{"path": note.Path}); err == nil || !strings.Contains(err.Error(), "内容已改变") {
		t.Fatalf("内容换过以后不该再放行: %q %v", out, err)
	}

	// 本群的文件被清理后，同名候选不能带出目录里别的文件名。
	if err := os.Remove(filepath.Join(AgentWorkspaceDir(), filepath.FromSlash(saved.Path))); err != nil {
		t.Fatal(err)
	}
	neighbour := strings.TrimSuffix(filepath.Join(AgentWorkspaceDir(), filepath.FromSlash(saved.Path)), ".png") + ".secret"
	if err := os.WriteFile(neighbour, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := read.Run(ctx, map[string]any{"path": saved.Path}); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("找不到时不该列出别的文件: %v", err)
	}
}

// 生产 2026-12-25：群成员问自己头像上是什么，头像存得下来，read 却没有权限，最后编了句
// 「看不清字」。现在群成员能用 read 直接看头像，也能看 download 存下的那份。
func TestMemberReadsAvatar(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "diana.db"))
	picture := workspaceTestPNG(t, 8, 6)
	api := newFakeTelegramAPI(t, map[string]any{
		"getChat":               map[string]any{"id": 22222, "photo": map[string]any{"big_file_id": "big"}},
		"getFile":               map[string]any{"file_path": "photos/a.png"},
		"download:photos/a.png": picture,
	})
	cfg := BotConfig{ID: "bot-a", Platform: PlatformTelegram, BotAccount: "10000", OwnerID: "10001", AgentEnabled: true, AgentMode: AgentModeStandard}.WithDefaults()
	r := NewRuntime(cfg, api.channel(), NewPluginManager(), nil, nil, nil, nil)
	t.Cleanup(r.closeAgentRegistryCache)
	event := MessageEvent{ProfileID: "bot-a", Platform: PlatformTelegram, Kind: EventKindGroup, GroupID: "-30001", UserID: "22222"}
	reg, err := r.newReplyAgentRegistry(context.Background(), cfg, event, RelationshipPolicy{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Close() })
	download, ok := reg.Get(dianaSaveToWorkspaceToolName)
	if !ok {
		t.Fatal("群成员应有 download")
	}
	read, ok := reg.Get("read")
	if !ok {
		t.Fatal("群成员应有 read")
	}
	properties, _ := read.(agent.ToolInputSchema).InputSchema()["properties"].(map[string]any)
	param, _ := properties["avatar"].(map[string]any)
	if description, _ := param["description"].(string); !strings.Contains(description, avatarSourceParamValues) {
		t.Fatalf("read 应写明头像来源怎么填: %v", param)
	}
	checkPicture := func(source string) {
		t.Helper()
		parts := read.(agent.ToolResultPartsTool).ToolResultParts("")
		if len(parts) != 1 {
			t.Fatalf("%s 没有附上画面", source)
		}
		if got, err := imageDataURLBytes(parts[0].ImageURL); err != nil || !bytes.Equal(got, picture) {
			t.Fatalf("%s 附上的不是这张头像: %v", source, err)
		}
	}
	for _, source := range []string{avatarSourceSender, avatarSourceMemberPrefix + "22222"} {
		result, err := read.Run(context.Background(), map[string]any{"avatar": source})
		if err != nil || !strings.Contains(result, source) {
			t.Fatalf("直接看头像: %q %v", result, err)
		}
		checkPicture(source)
		out, err := download.Run(context.Background(), map[string]any{"avatar": source})
		if err != nil {
			t.Fatal(err)
		}
		var saved saveToWorkspaceResult
		if err := json.Unmarshal([]byte(out), &saved); err != nil {
			t.Fatal(err)
		}
		if _, err := read.Run(context.Background(), map[string]any{"path": saved.Path}); err != nil {
			t.Fatalf("%s 存下的头像应能看: %v", source, err)
		}
		checkPicture(source)
	}

	if _, err := read.Run(context.Background(), map[string]any{"avatar": avatarSourceSender, "path": "a.png"}); err == nil || !strings.Contains(err.Error(), "只能填一个") {
		t.Fatalf("path 和 avatar 同时填应报错: %v", err)
	}
	if _, err := read.Run(context.Background(), map[string]any{"avatar": avatarSourceGroupPrefix + "-30002"}); err == nil || !strings.Contains(err.Error(), "取不到这个头像") {
		t.Fatalf("取不到头像应说明原因: %v", err)
	}
	if parts := read.(agent.ToolResultPartsTool).ToolResultParts(""); len(parts) != 0 {
		t.Fatal("失败时不能带着上一张画面")
	}
}

// 头像取不到或下载失败要说出原因，但不能把头像地址带进工具结果。
func TestWorkspaceAvatarReportsReason(t *testing.T) {
	r := NewRuntime(BotConfig{Platform: PlatformOneBotV11, BotAccount: "10000"}, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Platform: PlatformOneBotV11, Kind: EventKindGroup, GroupID: "30001", UserID: "22222"}
	if _, err := r.workspaceAvatar(context.Background(), event, avatarSourceGroupPrefix+"30002"); err == nil || !strings.Contains(err.Error(), "取不到这个头像") {
		t.Fatalf("别的群的头像: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.workspaceAvatar(ctx, event, avatarSourceSender)
	if err == nil || !strings.Contains(err.Error(), "头像下载失败：") || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("下载失败应带原因: %v", err)
	}
	if strings.Contains(err.Error(), "http") || strings.Contains(err.Error(), "22222") {
		t.Fatalf("报错带出了头像地址: %v", err)
	}
}

// read 只跟着群走：私聊里的非主人没有，其他本地文件工具在群里也不放开；主人不受影响。
func TestMemberReadDoesNotOpenOtherFileTools(t *testing.T) {
	r, event := groupWorkspaceTestRuntime(t)
	group := memberRegistryForTest(t, r, event)
	for _, name := range []string{"list_files", "grep", "find_files", "write", "edit", "extract_archive", agent.ManageFilesToolName, "bash"} {
		if _, ok := group.Get(name); ok {
			t.Errorf("群成员不该有 %s", name)
		}
	}
	private := event
	private.Kind, private.GroupID = EventKindPrivate, ""
	if _, ok := memberRegistryForTest(t, r, private).Get("read"); ok {
		t.Error("私聊里的非主人不该有 read")
	}

	if err := os.MkdirAll(filepath.Join(AgentWorkspaceDir(), "downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(AgentWorkspaceDir(), "downloads", "owner-note.txt"), []byte("主人的内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner := event
	owner.UserID = "owner"
	reg, err := r.newAgentRegistry(context.Background(), r.effectiveConfigForEvent(owner), owner, RelationshipPolicy{Owner: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	read, ok := reg.Get("read")
	if !ok {
		t.Fatal("主人应有 read")
	}
	if out, err := read.Run(context.Background(), map[string]any{"path": "downloads/owner-note.txt"}); err != nil || !strings.Contains(out, "主人的内容") {
		t.Fatalf("主人仍应读得到整个工作目录: %q %v", out, err)
	}
}

// 工作区在容器里时 read 读的是本会话的范围目录，同群成员共用，别的群看不到。
func TestMemberReadUsesSessionScopeInBox(t *testing.T) {
	r, event := groupWorkspaceTestRuntime(t)
	forceBoxStore(t, t.TempDir())
	ctx := context.Background()
	if err := r.boxWorkspaceStore(event).WriteFile(ctx, "downloads/note.txt", []byte("本群的内容"), true); err != nil {
		t.Fatal(err)
	}
	event.UserID = "bob"
	if out, err := memberReadForTest(t, r, event).Run(ctx, map[string]any{"path": "downloads/note.txt"}); err != nil || !strings.Contains(out, "本群的内容") {
		t.Fatalf("同群成员应能读: %q %v", out, err)
	}
	other := event
	other.GroupID = "group-b"
	if _, err := memberReadForTest(t, r, other).Run(ctx, map[string]any{"path": "downloads/note.txt"}); err == nil {
		t.Fatal("别的群不该读到")
	}
}
