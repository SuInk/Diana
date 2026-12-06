import assert from "node:assert/strict";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "node:test";
import { isValidTelegramBotToken, SECRET_INPUT_ATTRS, telegramBotTokenError } from "./secret-input.ts";

const srcRoot = fileURLToPath(new URL("..", import.meta.url));

function collectVueFiles(dir) {
  const out = [];
  for (const entry of readdirSync(dir)) {
    const full = join(dir, entry);
    if (statSync(full).isDirectory()) {
      out.push(...collectVueFiles(full));
    } else if (entry.endsWith(".vue")) {
      out.push(full);
    }
  }
  return out;
}

test("SECRET_INPUT_ATTRS disables browser and password-manager autofill", () => {
  assert.equal(SECRET_INPUT_ATTRS.autocomplete, "off");
  assert.equal(SECRET_INPUT_ATTRS["data-1p-ignore"], "true");
  assert.equal(SECRET_INPUT_ATTRS["data-lpignore"], "true");
  assert.equal(SECRET_INPUT_ATTRS["data-bwignore"], "true");
  assert.equal(SECRET_INPUT_ATTRS["data-form-type"], "other");
});

test("telegramBotTokenError accepts blank or valid BotFather tokens and rejects API keys", () => {
  assert.equal(telegramBotTokenError(""), "");
  assert.equal(telegramBotTokenError("   "), "");
  assert.equal(isValidTelegramBotToken("123:abc"), true);
  assert.equal(isValidTelegramBotToken("1002009001:AAH_Example-Token_0123"), true);
  assert.equal(telegramBotTokenError("1002009001:AAH_Example-Token_0123"), "");

  for (const bad of ["sk-example-api-key", "not-a-token", "123:", ":abc", "abc:123", "123:a b", "123:a:b"]) {
    assert.equal(isValidTelegramBotToken(bad), false, `expected invalid: ${bad}`);
    assert.match(telegramBotTokenError(bad), /格式无效/, `expected error message for: ${bad}`);
  }
});

// 只有控制台登录密码和修改管理密码两个真实密码框允许使用 type="password"；
// 其余 API Key、Bot Token、Webhook 密钥一律用 type="text" + .input-secret-masked，
// 防止浏览器自动填充静默覆盖线上凭据。
test("non-login secret inputs never use type=password", () => {
  const allowedPasswordFiles = new Set([
    "views/LoginView.vue",
    "views/SettingsView.vue"
  ]);
  const passwordInputPattern = /type=["']password["']|:type="[^"]*['"]password['"]|:type='[^']*["']password["']/;
  for (const file of collectVueFiles(srcRoot)) {
    const rel = relative(srcRoot, file).replace(/\\/g, "/");
    const content = readFileSync(file, "utf8");
    const matches = content.split("\n").filter((line) => passwordInputPattern.test(line));
    if (!allowedPasswordFiles.has(rel)) {
      assert.deepEqual(matches, [], `${rel} should not use type="password" for non-login secrets`);
    } else if (rel === "views/SettingsView.vue") {
      // SettingsView 里只能有修改管理密码 (#sec-new) 一处 password 框，GitHub Token 不能用。
      assert.equal(matches.length, 1, `SettingsView.vue should only have 1 password input (admin password), got: ${matches.join(" | ")}`);
    }
  }
});
