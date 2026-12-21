export type MCPHTTPMode = '' | 'streamable_http' | 'sse';

export interface MCPKeyValueRow {
  key: string;
  value: string;
}

export interface ParsedMCPServerImport {
  name: string;
  mode: 'stdio' | 'http';
  httpMode: MCPHTTPMode;
  command: string;
  args: string[];
  cwd: string;
  url: string;
  headers: Record<string, string>;
  env: Record<string, string>;
  inherit_env?: boolean;
  enabled: boolean;
  startup_timeout_sec?: number;
  tool_timeout_sec?: number;
  enabled_tools: string[];
  disabled_tools: string[];
}

export function mcpTransportBadgeLabel(transport?: string): string {
  if (transport === 'stdio') return '本地进程';
  if (transport === 'sse') return 'SSE';
  return 'HTTP';
}

function unwrapJSONSnippet(raw: string): string {
  let text = raw.trim();
  const fenced = text.match(/^```(?:json|jsonc)?\s*([\s\S]*?)\s*```$/i);
  if (fenced) {
    text = fenced[1].trim();
  }
  text = text.replace(/,\s*$/, '');
  // 兼容从 README 的 mcpServers 中间只复制了 `"server-name": { ... }` 这一段。
  if (/^"[^"]+"\s*:\s*\{[\s\S]*\}$/.test(text)) {
    text = `{${text}}`;
  }
  return text;
}

function asStringMap(raw: unknown, label: string): Record<string, string> {
  if (raw === undefined || raw === null) return {};
  if (typeof raw !== 'object' || Array.isArray(raw)) {
    throw new Error(`${label} 必须是键值 JSON 对象`);
  }
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(raw as Record<string, unknown>)) {
    const key = k.trim();
    if (!key) continue;
    if (typeof v === 'string') {
      out[key] = v;
    } else if (typeof v === 'number' || typeof v === 'boolean') {
      out[key] = String(v);
    } else {
      throw new Error(`${label} 中的 "${key}" 必须是字符串`);
    }
  }
  return out;
}

function asStringArray(raw: unknown, label: string): string[] {
  if (raw === undefined || raw === null) return [];
  if (!Array.isArray(raw)) {
    throw new Error(`${label} 必须是字符串数组`);
  }
  return raw.map((item, idx) => {
    if (typeof item === 'string') return item;
    if (typeof item === 'number' || typeof item === 'boolean') return String(item);
    throw new Error(`${label}[${idx}] 必须是字符串`);
  });
}

function looksLikeServerObject(obj: Record<string, unknown>): boolean {
  return typeof obj.command === 'string' || typeof obj.url === 'string';
}

function normalizeImportedHTTPMode(rawTransport: unknown): MCPHTTPMode {
  if (typeof rawTransport !== 'string') return '';
  const cleaned = rawTransport.trim().toLowerCase().replace(/-/g, '_');
  if (!cleaned || cleaned === 'auto' || cleaned === 'stdio') return '';
  if (cleaned === 'sse') return 'sse';
  if (cleaned === 'http' || cleaned === 'streamable_http' || cleaned === 'streamablehttp') {
    return 'streamable_http';
  }
  throw new Error(`不支持的传输类型 "${rawTransport}"`);
}

function parseSingleServerObject(name: string, obj: Record<string, unknown>): ParsedMCPServerImport {
  let command = typeof obj.command === 'string' ? obj.command.trim() : '';
  let args = asStringArray(obj.args, 'args');
  const url = typeof obj.url === 'string' ? obj.url.trim() : '';
  if ((command !== '') === (url !== '')) {
    throw new Error(`${name ? `服务 "${name}" ` : ''}必须且只能填写 command 或 url 其中之一`);
  }
  if (command && args.length === 0) {
    const split = splitMCPCommandTokens(command);
    if (split) {
      command = split.command;
      args = split.args;
    }
  }
  const rawType = obj.transport ?? obj.type;
  const httpMode = url ? normalizeImportedHTTPMode(rawType) : '';
  const cwd =
    typeof obj.cwd === 'string'
      ? obj.cwd.trim()
      : typeof obj.working_directory === 'string'
        ? obj.working_directory.trim()
        : typeof obj.workingDirectory === 'string'
          ? obj.workingDirectory.trim()
          : '';
  let enabled = true;
  if (typeof obj.enabled === 'boolean') {
    enabled = obj.enabled;
  } else if (typeof obj.disabled === 'boolean') {
    enabled = !obj.disabled;
  }
  const result: ParsedMCPServerImport = {
    name: name.trim(),
    mode: command ? 'stdio' : 'http',
    httpMode,
    command,
    args,
    cwd,
    url,
    headers: asStringMap(obj.headers, 'headers'),
    env: asStringMap(obj.env, 'env'),
    enabled,
    enabled_tools: asStringArray(obj.enabled_tools, 'enabled_tools'),
    disabled_tools: asStringArray(obj.disabled_tools, 'disabled_tools'),
  };
  if (typeof obj.inherit_env === 'boolean') {
    result.inherit_env = obj.inherit_env;
  }
  if (typeof obj.startup_timeout_sec === 'number' && Number.isFinite(obj.startup_timeout_sec) && obj.startup_timeout_sec > 0) {
    result.startup_timeout_sec = Math.round(obj.startup_timeout_sec);
  }
  if (typeof obj.tool_timeout_sec === 'number' && Number.isFinite(obj.tool_timeout_sec) && obj.tool_timeout_sec > 0) {
    result.tool_timeout_sec = Math.round(obj.tool_timeout_sec);
  }
  return result;
}

export function parseMCPImportJSON(raw: string): ParsedMCPServerImport[] {
  const unwrapped = unwrapJSONSnippet(raw);
  if (!unwrapped) {
    throw new Error('请粘贴 MCP JSON 配置');
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(unwrapped);
  } catch (err) {
    throw new Error(`JSON 解析失败：${err instanceof Error ? err.message : String(err)}`);
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error('MCP 配置必须是 JSON 对象');
  }
  const root = parsed as Record<string, unknown>;
  if (looksLikeServerObject(root)) {
    const inlineName = typeof root.name === 'string' ? root.name : '';
    return [parseSingleServerObject(inlineName, root)];
  }
  const container =
    (root.mcpServers && typeof root.mcpServers === 'object' && !Array.isArray(root.mcpServers) ? (root.mcpServers as Record<string, unknown>) : null) ||
    (root.mcp_servers && typeof root.mcp_servers === 'object' && !Array.isArray(root.mcp_servers) ? (root.mcp_servers as Record<string, unknown>) : null) ||
    (root.servers && typeof root.servers === 'object' && !Array.isArray(root.servers) ? (root.servers as Record<string, unknown>) : null) ||
    root;

  const entries = Object.entries(container);
  if (!entries.length) {
    throw new Error('JSON 中没有找到任何 MCP 服务配置');
  }
  const servers: ParsedMCPServerImport[] = [];
  for (const [name, value] of entries) {
    if (!value || typeof value !== 'object' || Array.isArray(value)) {
      throw new Error(`服务 "${name}" 的配置必须是 JSON 对象`);
    }
    servers.push(parseSingleServerObject(name, value as Record<string, unknown>));
  }
  return servers;
}

export function splitMCPCommandTokens(command: string): { command: string; args: string[] } | null {
  const trimmed = command.trim();
  if (!trimmed || !/[\s]/.test(trimmed)) return null;
  const tokens: string[] = [];
  let current = '';
  let inToken = false;
  let quote = '';
  for (let i = 0; i < trimmed.length; i++) {
    const ch = trimmed[i];
    if (quote) {
      if (ch === '\\' && quote === '"' && i + 1 < trimmed.length && (trimmed[i + 1] === '"' || trimmed[i + 1] === '\\')) {
        i++;
        current += trimmed[i];
        continue;
      }
      if (ch === quote) {
        quote = '';
        continue;
      }
      current += ch;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      inToken = true;
      continue;
    }
    if (/\s/.test(ch)) {
      if (inToken) {
        tokens.push(current);
        current = '';
        inToken = false;
      }
      continue;
    }
    current += ch;
    inToken = true;
  }
  if (quote) return null;
  if (inToken) tokens.push(current);
  if (tokens.length <= 1) return null;
  // 首段带路径分隔符时可能是带空格的本地路径（如 C:\Program Files\...），前端不擅自拆，交给后端结合磁盘实情判断。
  if (tokens[0].includes('/') || tokens[0].includes('\\')) return null;
  return { command: tokens[0], args: tokens.slice(1) };
}

export function entriesFromSecretJSON(raw: string): MCPKeyValueRow[] {
  const parsed = JSON.parse(raw || '{}');
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
    throw new Error('凭据必须是字符串键值 JSON 对象');
  }
  return Object.entries(parsed as Record<string, unknown>).map(([key, value]) => {
    if (typeof value !== 'string') {
      throw new Error('凭据必须是字符串键值 JSON 对象');
    }
    return { key, value };
  });
}

export function secretJSONFromEntries(rows: MCPKeyValueRow[]): string {
  const obj: Record<string, string> = {};
  for (const row of rows) {
    const key = row.key.trim();
    if (!key) continue;
    obj[key] = row.value;
  }
  return JSON.stringify(obj, null, 2);
}
