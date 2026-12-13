import assert from "node:assert/strict";
import test from "node:test";
import { runtimeChanged, runtimeDraft, runtimePlaceholder, runtimeValue } from "./runtime-config.ts";

const item = { key: "server.port", kind: "port", editable: true, file_set: false, file_value: "18080", default: "18080", value: "18080" };

test("未配置时预填实际值，不把默认值或空白写回文件", () => {
  for (const field of [item, { ...item, key: "update.release_enabled", kind: "bool", default: "true" },
    { ...item, key: "storage.db_path", kind: "string", default: "data/diana.db" }]) {
    assert.equal(runtimeDraft(field), field.default);
    assert.equal(runtimeChanged(field, runtimeDraft(field)), false);
    assert.equal(runtimeChanged(field, ""), false);
  }
  assert.equal(runtimeChanged(item, "19000"), true);
  assert.equal(runtimeChanged({ ...item, editable: false }, "19000"), false);
});

test("0 或省略使用内置值，显式配置与运行值分开，清空可恢复默认", () => {
  const media = { ...item, key: "storage.media_max_mb", kind: "int", default: "0", resolved_default: "10", value: "0" };
  for (const file_set of [true, false]) {
    const field = { ...media, file_set, file_value: "0" };
    assert.equal(runtimeDraft(field), "10");
    assert.equal(runtimeChanged(field, "10"), false);
    assert.equal(runtimeChanged(field, "0"), false);
    assert.equal(runtimeChanged(field, "20"), true);
    assert.equal(runtimeChanged(field, ""), file_set);
  }
  const pending = { ...media, file_set: true, file_value: "25", pending: true };
  assert.equal(runtimeDraft(pending), "25");
  assert.equal(runtimeValue(pending, pending.value), "10");
  assert.equal(runtimeChanged(pending, "25"), false);
  assert.equal(runtimeChanged(pending, ""), true);
  assert.equal(runtimeChanged(pending, "0"), true);
  assert.equal(runtimeDraft({ ...pending, file_value: "-1" }), "-1");
});

test("一键安装的本机地址直接显示，未配置的监听地址只提示通配含义", () => {
  const host = { ...item, kind: "string", key: "server.host", default: "", file_value: "", value: "" };
  assert.equal(runtimeDraft(host), "");
  assert.match(runtimePlaceholder(host), /所有地址/);
  const local = { ...host, file_set: true, file_value: "127.0.0.1" };
  assert.equal(runtimeDraft(local), "127.0.0.1");
  assert.equal(runtimeChanged(local, ""), true);
  assert.equal(runtimeChanged(local, "127.0.0.1"), false);
});

test("空路径使用内置目录，动态推断的地址保留空值", () => {
  const path = { ...item, key: "storage.media_dir", kind: "string", file_set: true, file_value: "", default: "", resolved_default: "data/media" };
  assert.equal(runtimeDraft(path), "data/media");
  assert.equal(runtimeChanged(path, "data/media"), false);
  const url = { ...path, key: "storage.local_media_base_url", resolved_default: undefined };
  assert.equal(runtimeDraft(url), "");
  assert.match(runtimePlaceholder(url), /自动推断/);
});
