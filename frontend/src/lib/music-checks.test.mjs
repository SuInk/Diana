import assert from "node:assert/strict";
import test from "node:test";
import { reactive } from "vue";
import { createMusicChecks, musicStatus } from "./music-checks.ts";

function result(source, account) {
  return { source, login: { state: "valid", account }, tier: "member", search_ok: true, playable: true, downloadable: true };
}

test("music checks keep valid nicknames separate from membership and playback failures", () => {
  const checked = result("qq", " 企鹅听歌 ");
  const status = overrides => musicStatus({ result: { ...checked, ...overrides } });
  assert.deepEqual(status({}), { account: "企鹅听歌", label: "会员有效", color: "ok" });
  assert.equal(status({ tier: "expired", playable: false }).account, "企鹅听歌");
  assert.deepEqual(status({ downloadable: false }), { account: "企鹅听歌", label: "下载失败", color: "err" });
  assert.equal(status({ search_ok: false }).label, "搜索失败");
  assert.equal(status({ login: { state: "invalid", account: "过期账号" }, tier: "invalid" }).account, undefined);
  assert.equal(status({ login: undefined, tier: "guest" }).account, undefined);
});

test("single music check overrides saved sources and does not submit another platform's draft", async () => {
  const form = reactive({ netease_cookie: "draft", qq_cookie: "", qq_api_base: "", enabled_sources: ["netease"] });
  const clears = reactive(["netease_cookie", "qq_cookie"]);
  const music = createMusicChecks(() => form, () => clears, async (settings, clear) => {
    assert.deepEqual(settings.enabled_sources, ["qq"]);
    assert.equal(settings.qq_api_base, "");
    assert.equal("netease_cookie" in settings, false);
    assert.deepEqual(clear, ["qq_cookie"]);
    return { sources: [result("netease", "云村村民"), result("qq", "企鹅听歌")] };
  });
  await music.test(["qq"]);
  assert.equal(musicStatus(music.checks.qq).account, "企鹅听歌");
  assert.equal(music.checks.netease, undefined);
  assert.deepEqual(form.enabled_sources, ["netease"]);
  clears.pop();
  assert.equal(music.checks.qq, undefined);
});

test("edits and closing discard late results without disturbing other platforms", async () => {
  const form = reactive({ qq_cookie: "first" });
  const requests = [];
  const music = createMusicChecks(() => form, () => [], () => new Promise(resolve => requests.push(resolve)));
  const all = music.test(["netease", "qq"]);
  form.qq_cookie = "second";
  const qq = music.test(["qq"]);
  requests[1]({ sources: [result("qq", "新账号")] });
  await qq;
  assert.equal(music.testing.value, true);
  requests[0]({ sources: [result("netease", "云村村民"), result("qq", "旧账号")] });
  await all;
  assert.equal(musicStatus(music.checks.qq).account, "新账号");
  assert.equal(musicStatus(music.checks.netease).account, "云村村民");
  assert.equal(music.testing.value, false);
  form.qq_api_base = "https://example.test";
  assert.equal(music.checks.qq, undefined);
  const late = music.test(["qq"]);
  music.reset();
  requests[2]({ sources: [result("qq", "旧账号")], proxy: { ok: true } });
  await late;
  assert.equal(music.checks.qq, undefined);
  assert.equal(music.proxy.value, null);
});
