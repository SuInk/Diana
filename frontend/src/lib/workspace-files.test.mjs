import assert from "node:assert/strict";
import test from "node:test";
import {
  workspaceBoxItems,
  workspaceBoxScopesFor,
  workspaceCanDelete,
  workspaceInTrash,
  workspacePreviewKind,
  workspaceProtectedLabel
} from "./workspace-files.ts";

test("回收站里不给单条删除", () => {
  assert.equal(workspaceInTrash(".trash"), true);
  assert.equal(workspaceInTrash(".trash/20260901-000000/a.txt"), true);
  assert.equal(workspaceInTrash(".trashy/a.txt"), false);
  assert.equal(workspaceCanDelete({ path: ".trash/20260901-000000/a.txt", kind: "file" }), false);
});

test("能删：普通文件、子目录、链接和 .diana/ 里的文件；不能删：分区根、机器人长期区目录", () => {
  assert.equal(workspaceCanDelete({ path: "downloads/a.png", kind: "file" }), true);
  assert.equal(workspaceCanDelete({ path: "downloads/batch", kind: "dir" }), true);
  assert.equal(workspaceCanDelete({ path: "keep/bot-a/poster.png", kind: "file" }), true);
  assert.equal(workspaceCanDelete({ path: "notes", kind: "dir" }), true);
  assert.equal(workspaceCanDelete({ path: "broken", kind: "link" }), true);
  assert.equal(workspaceCanDelete({ path: "outside", kind: "dir", external: true }), true);
  assert.equal(workspaceCanDelete({ path: ".diana/keep-index/bot-a.json", kind: "file" }), true);
  assert.equal(workspaceCanDelete({ path: ".mcp.json", kind: "file" }), true);
  for (const path of ["downloads", "keep", ".trash", "coding", ".agent-browser", ".diana"]) {
    assert.equal(workspaceCanDelete({ path, kind: "dir" }), false, path);
  }
  assert.equal(workspaceCanDelete({ path: "keep/bot-a", kind: "dir" }), false);
});

test("经外部链接进到工作区外面的目录里，什么都不给删", () => {
  assert.equal(workspaceCanDelete({ path: "host-logs/diana.log", kind: "file" }, true), false);
  assert.equal(workspaceCanDelete({ path: "host-logs/diana.log", kind: "file" }, false), true);
});

test("受保护条目的标记：.diana/ 和老位置的扩展开关是运行时文件，其余是凭据", () => {
  assert.equal(workspaceProtectedLabel({ path: "notes.md" }), "");
  assert.equal(workspaceProtectedLabel({ path: ".diana", protected: true }), "运行时文件");
  assert.equal(workspaceProtectedLabel({ path: ".diana/keep-index/bot-a.json", protected: true }), "运行时文件");
  assert.equal(workspaceProtectedLabel({ path: ".extension-overrides.json", protected: true }), "运行时文件");
  assert.equal(workspaceProtectedLabel({ path: ".mcp.json", protected: true }), "凭据");
  assert.equal(workspaceProtectedLabel({ path: "coding-runtime/auth", protected: true }), "凭据");
});

test("预览方式按扩展名认，认不出的先当文本", () => {
  assert.equal(workspacePreviewKind("a.PNG"), "image");
  assert.equal(workspacePreviewKind("clip.mov"), "video");
  assert.equal(workspacePreviewKind("song.flac"), "audio");
  assert.equal(workspacePreviewKind("doc.pdf"), "pdf");
  assert.equal(workspacePreviewKind("notes.md"), "text");
  assert.equal(workspacePreviewKind(".env"), "text");
  assert.equal(workspacePreviewKind("README"), "text");
});

test("容器范围跟左上角的机器人走：选了机器人只留它的，认不出的旧范围只在全部下出现", () => {
  const scopes = [{ scope: "s-1", bot_id: "b1", session: "group:1" }, { scope: "s-2", bot_id: "b2", session: "group:2" }, { scope: "s-3" }];
  assert.deepEqual(workspaceBoxScopesFor(scopes, "").map((s) => s.scope), ["s-1", "s-2", "s-3"]);
  assert.deepEqual(workspaceBoxScopesFor(scopes, "b2").map((s) => s.scope), ["s-2"]);
  assert.deepEqual(workspaceBoxScopesFor(null, "b1"), []);
});

test("会话条目按机器人分组，组内群聊在前，认不出的垫底", () => {
  const items = workspaceBoxItems([
    { scope: "s-3" },
    { scope: "s-1", bot_id: "b1", bot_name: "阿一", platform: "qq", session: "private:7", session_label: "私聊 7", session_id: "7" },
    { scope: "s-4", bot_id: "b2", session: "telegram:group:-4" },
    { scope: "s-2", bot_id: "b1", bot_name: "阿一", platform: "qq", session: "group:2", session_label: "群 2", session_id: "2", session_name: "测试群" }
  ]);
  assert.deepEqual(items, [
    { scope: "s-2", kind: "群聊", title: "测试群", id: "2", bot: "阿一 · qq" },
    { scope: "s-1", kind: "私聊", title: "私聊 7", id: "", bot: "阿一 · qq" },
    { scope: "s-4", kind: "群聊", title: "telegram:group:-4", id: "", bot: "b2" },
    { scope: "s-3", kind: "其他", title: "s-3", id: "", bot: "未认出的会话" }
  ]);
});

test("容器里的 .home 不给整个删，里面的缓存能删", () => {
  assert.equal(workspaceCanDelete({ path: ".home", kind: "dir" }), false);
  assert.equal(workspaceCanDelete({ path: ".home/.cache", kind: "dir" }), true);
});
