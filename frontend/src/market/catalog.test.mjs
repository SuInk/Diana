// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import test from "node:test";
import assert from "node:assert/strict";
import { unzipSync, strFromU8 } from "fflate";
import { filterMarket, market, matchesMarketSource, packageEntry, verifyListing } from "./catalog.ts";

test("市场条目使用唯一 ID，且只有一个可核对的安装来源", () => {
  assert.ok(market.length);
  assert.equal(new Set(market.map(e => e.id)).size, market.length);
  for (const entry of market) {
    for (const key of ["name", "author", "category", "description", "example"]) assert.ok(entry[key]?.trim(), entry.id + "." + key);
    assert.match(entry.id, /^(?!official\.)[a-z0-9][a-z0-9._-]*$/);
    assert.match(entry.version, /^\d+\.\d+\.\d+$/);
    assert.ok(entry.permissions.length && entry.permissions.every(id => /^[a-z0-9:_-]+$/.test(id)));
    assert.equal(new Set(entry.permissions).size, entry.permissions.length);
    assert.notEqual(!!entry.repository, !!entry.instructions);
    if (entry.repository) {
      assert.match(entry.repository, /^https:\/\/github\.com\/[\w.-]+\/[\w.-]+\/tree\/[0-9a-f]{40}$/);
    } else {
      assert.ok(entry.instructions.trim());
      assert.ok([...entry.instructions].length + [...entry.description].length + entry.id.length + 40 <= 12000);
    }
  }
});

test("按分类、作者、说明、权限和多个词共同搜索", () => {
  const entries = [
    { ...market[0], name: "双语字幕", author: "Alice", category: "语言" },
    { ...market[0], name: "会议助手", author: "Bob", category: "效率" }
  ];
  assert.deepEqual(filterMarket(entries, " ALICE  字幕 ", "语言"), [entries[0]]);
  assert.deepEqual(filterMarket(entries, "Alice", "效率"), []);
  assert.deepEqual(filterMarket(entries, entries[0].permissions[0], ""), entries);
  assert.deepEqual(filterMarket(entries, "", "效率"), [entries[1]]);
});

test("文字插件打包可复现，清单和 SKILL.md 满足安装器约定", async () => {
  for (const entry of market.filter(e => !e.repository)) {
    const archive = await packageEntry(entry);
    const bytes = new Uint8Array(await archive.arrayBuffer());
    assert.deepEqual(bytes, new Uint8Array(await (await packageEntry(entry)).arrayBuffer()));
    const files = unzipSync(bytes);
    assert.deepEqual(Object.keys(files).sort(), ["SKILL.md", "diana.plugin.json"]);
    const manifest = JSON.parse(strFromU8(files["diana.plugin.json"]));
    const skill = strFromU8(files["SKILL.md"]);
    assert.match(skill, /^---\nname: .+\ndescription: .+\n---\n/);
    assert.ok(skill.includes(entry.instructions));
    assert.equal(manifest.entry, "SKILL.md");
    assert.equal(manifest.description, entry.description);
    verifyListing(entry, { manifest });
  }
});

test("市场安装必须匹配预览的插件、版本、权限及固定提交", () => {
  const commit = "a".repeat(40);
  const entry = { ...market[0], instructions: undefined, repository: "https://github.com/author/plugin/tree/" + commit };
  const preview = { commit, manifest: { ...entry, permissions: [...entry.permissions].reverse() } };
  verifyListing(entry, preview);
  for (const patch of [{id:"other.id"}, {name:"另一个插件"}, {version:"99.0.0"}, {permissions:["process:execute"]}]) {
    assert.throws(() => verifyListing(entry, { ...preview, manifest: { ...preview.manifest, ...patch } }));
  }
  assert.throws(() => verifyListing(entry, { ...preview, commit: "b".repeat(40) }));
});

test("更新时区分市场版本、手动上传和同 ID 的其他仓库", () => {
  const entry = { ...market[0], id: "alice.test", repository: undefined };
  const source = { id: entry.id, version: "0.0.1", archive: "alice.test-0.0.1.zip" };
  assert.ok(matchesMarketSource(entry, source));
  assert.ok(!matchesMarketSource(entry, { ...source, archive: "manual.zip" }));
  const remote = { ...entry, repository: "https://github.com/alice/plugin/tree/" + "b".repeat(40) };
  const installed = { id: entry.id, owner: "alice", repo: "plugin", ref: "a".repeat(40), commit: "a".repeat(40) };
  assert.ok(matchesMarketSource(remote, installed));
  assert.ok(!matchesMarketSource(remote, { ...installed, owner: "bob" }));
  assert.ok(!matchesMarketSource(remote, { ...installed, ref: "main" }));
});
