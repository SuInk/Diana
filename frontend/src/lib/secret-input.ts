/**
 * 非登录凭据输入框（API Key、Bot Token、Webhook 密钥等）的防自动填充属性与校验。
 *
 * 浏览器和密码管理器会无视 `<input type="password">` 上的 `autocomplete="off"`，
 * 在用户保存无关设置时悄悄把已存的密码或别的 API Key 填进留空的密钥框，提交后
 * 就会覆盖线上正常凭据。改用 `type="text"` 配合 CSS `-webkit-text-security: disc`
 * 遮蔽显示，再叠加上主流密码管理器的忽略属性，既保持掩码视觉又彻底避开自动填充。
 */
export const SECRET_INPUT_ATTRS = {
  autocomplete: "off",
  autocorrect: "off",
  autocapitalize: "off",
  spellcheck: false,
  "data-1p-ignore": "true",
  "data-lpignore": "true",
  "data-bwignore": "true",
  "data-form-type": "other",
} as const;

/**
 * 凭据框的占位文案：已配置时带上后端给的掩码预览（前几位…后几位），和 API Key 一样
 * 能认出存的是哪一份；点了「清除」后框仍可填写，填了新值就直接覆盖。
 */
export function secretPlaceholder(state: { configured?: boolean; preview?: string; clearing?: boolean }, empty = "尚未配置"): string {
  if (state.clearing) return "保存后将清除；也可直接填写新值";
  if (!state.configured) return empty;
  return state.preview ? `已配置 ${state.preview} — 留空沿用，填写则覆盖` : "已配置 — 留空沿用，填写则覆盖";
}

const TELEGRAM_BOT_TOKEN_PATTERN = /^\d+:[A-Za-z0-9_-]+$/;

/** 判断字符串是否符合 Telegram @BotFather 下发的「数字ID:密钥」格式。 */
export function isValidTelegramBotToken(token: string): boolean {
  return TELEGRAM_BOT_TOKEN_PATTERN.test(token.trim());
}

/**
 * 校验用户新输入的 Telegram Bot Token；空字符串视为「留空沿用已保存值」，返回空串。
 * 拒绝模型 API Key（如 `sk-...`）或其他非 Bot Token 格式，避免误填导致通道断开。
 */
export function telegramBotTokenError(token: string): string {
  const trimmed = token.trim();
  if (trimmed === "") return "";
  if (!TELEGRAM_BOT_TOKEN_PATTERN.test(trimmed)) {
    return "Telegram Bot Token 格式无效，应为 @BotFather 提供的「数字ID:密钥」格式（不要填写模型 API Key）";
  }
  return "";
}
