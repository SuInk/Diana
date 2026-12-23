// 一段文本的撤销 / 重做记录。
//
// 浏览器给输入框自带的撤销只认键盘输入：正文被程序整份换掉（套用人设、AI 改写）之后
// 就断了。这里把打字和整份替换记在同一条线上，按钮和快捷键走的都是它。

/** 连续打字隔多久算新的一步。 */
export const TYPING_MERGE_MS = 800;
const MAX_STEPS = 200;

export interface TextHistory {
  current: string;
  past: string[];
  future: string[];
  /** 上一次打字的时间；null 表示下一次输入另起一步。 */
  typedAt: number | null;
}

export function createTextHistory(text: string): TextHistory {
  return { current: text, past: [], future: [], typedAt: null };
}

/** 记下一版正文。typedAt 给了时间就按打字算，间隔短的并进上一步；不给就是整份替换，单独一步。 */
export function recordText(history: TextHistory, text: string, typedAt: number | null = null): void {
  if (text === history.current) return;
  const merge = typedAt !== null && history.typedAt !== null && typedAt - history.typedAt < TYPING_MERGE_MS;
  if (!merge) {
    history.past.push(history.current);
    if (history.past.length > MAX_STEPS) history.past.shift();
  }
  history.current = text;
  history.future = [];
  history.typedAt = typedAt;
}

/** 退一步，返回退回后的正文；没得退返回 null。 */
export function undoText(history: TextHistory): string | null {
  const text = history.past.pop();
  if (text === undefined) return null;
  history.future.push(history.current);
  history.current = text;
  history.typedAt = null;
  return text;
}

/** 把撤销掉的一步做回来；没有返回 null。 */
export function redoText(history: TextHistory): string | null {
  const text = history.future.pop();
  if (text === undefined) return null;
  history.past.push(history.current);
  history.current = text;
  history.typedAt = null;
  return text;
}

/** 两版正文改动处在新版里的结尾，撤销后光标放这里，不跳到文末。 */
export function changeEnd(before: string, after: string): number {
  const shorter = Math.min(before.length, after.length);
  let prefix = 0;
  while (prefix < shorter && before[prefix] === after[prefix]) prefix++;
  let suffix = 0;
  while (suffix < shorter - prefix && before[before.length - 1 - suffix] === after[after.length - 1 - suffix]) suffix++;
  return after.length - suffix;
}
