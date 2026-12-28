// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import { archiveName, market } from "../market/catalog";
import { trustedLoginDemoResponse } from './trusted-login-demo';
import { extensionDemoResponse } from './extension-demo';
import { adminChatDemoResponse } from './admin-chat-demo';
import { voiceEngineDemoResponse } from './voice-engine-demo';
import { mergeResolverDemoSettings, resolverDemoManifest, resolverDemoTestResponse } from './resolver-demo';
// 和后端登记表逐字相同的提示词目录，由 webui/demo_prompt_catalog_test.go 生成并校验。
import demoPromptCatalogData from './demo-prompt-catalog.json';
import { demoFollowUpPromptFallback, demoJoinRequirementFallback, demoRepositoryWatchTemplateFallback } from './demo-prompt-fallbacks';
import demoBuiltinSouls from './demo-builtin-souls.json';
import { FALLBACK_REPLY_TONE } from '../lib/reply-tone';
import { FALLBACK_ACCOUNT_SAFETY_RULES } from '../lib/account-safety-rules';
// 安全模式目录由后端规则表生成（见 webui/agent_mode_test.go），演示站照原样返回。
import demoAgentSafeMode from './demo-agent-safe-mode.json';
import type {
  AgentResidencyEntry,
  AgentBrowserSettings,
  AppLogEntry,
  AssistantEventDetail,
  AssistantGoal,
  AssistantTask,
  IdentityPerson,
  BrowserBoxSettings,
  BrowserControlToken,
  LLMConfig,
  Persona,
  ReplyTonePreset,
  PromptCatalog,
  LLMUsageBreakdown,
  LLMUsageCounters,
  PluginState,
  BotProfileConfig,
  SearchProvider,
  SearchConfiguration,
  BotGroupSummary,
  BotPlatform,
  BotStatus,
  NotebookEntry,
  NotebookScopeSummary,
  ResolverDependency,
  RSSWatchSource,
  StatsSnapshot,
  UpdateStatus,
  MemoryLedgerRecord,
  MemoryLedgerSummary,
  DreamTargetItem,
  UserAIOverride,
  UserMemoryProfile,
  UserStructuredMemory,
  AssistantMemorySource,
  AssistantMemorySourceMessage,
  WorldBookNode,
  RuntimeConfigItem,
  RuntimeConfigSnapshot,
} from "../api";

export const demoMode = import.meta.env.VITE_DEMO_MODE === "true";
const demoAgentBrowsers = new Map<string, AgentBrowserSettings>();

const demoContextBudget = {
  context_window: 128_000,
  // 生产里常见：模型配置没填窗口，用的是默认值。
  context_window_fallback: true,
  allocated: 55_120,
  headroom: 72_880,
  layers: [
    { key: "recent_history", label: "近期对话", share_percent: 26, ceiling: 40_000, tokens: 33_280, capped_by_ceiling: false },
    { key: "retrieved_memory", label: "检索记忆", share_percent: 8, ceiling: 12_000, tokens: 10_240, capped_by_ceiling: false },
    { key: "core_memory", label: "核心记忆", share_percent: 4, ceiling: 6_000, tokens: 5_120, capped_by_ceiling: false },
    { key: "world_book", label: "世界书", share_percent: 3, ceiling: 4_000, tokens: 3_840, capped_by_ceiling: false },
    { key: "session_thread", label: "会话便签", share_percent: 1, ceiling: 1_200, tokens: 1_200, capped_by_ceiling: true },
    { key: "persona", label: "人设", share_percent: 1, ceiling: 2_000, tokens: 846, capped_by_ceiling: false },
    { key: "prompt_rules", label: "提示词规则", share_percent: 1, ceiling: 9_000, tokens: 594, capped_by_ceiling: false }
  ]
};

// 最近实际请求：续接上线后实际请求比预算分配大得多，演示里也照这个比例给。
const demoRecentRequests = {
  since: new Date(Date.now() - 24 * 3600_000).toISOString(),
  turns: 50,
  requests: 71,
  first_input_median: 58_068,
  first_input_max: 86_333,
  first_cached_percent: 76.4,
  all_cached_percent: 84.9,
  misses: 9,
  models: { "devin/swe-2": 47, "gpt-6.1-terra": 3 }
};

const demoResidentContext = {
  context_window: 128_000,
  total_tokens: 18_709,
  note: "只列每轮都注入、与当前消息无关的内容。检索记忆、笔记本命中、世界书的触发式设定、命中触发词的 Skill 正文、跨群召回按当前消息命中才进；常驻核心记忆按发言者取，也不在这里。",
  blocks: [
    { key: "persona", label: "人设", tokens: 846, content: "# Diana\n\n## 概述\n\nDiana 是一个聊天机器人……", note: "排在系统提示词最前面，只有人能改；群可以整份覆盖。" },
    { key: "prompt_rules", label: "固定提示词规则", tokens: 8_021, content: "（演示数据：这里是按「全部工具都注册」展开的规则正文。）", note: "按「全部工具都注册」计算，是上限；实际注入哪几条随本轮注册的工具增减。随发言者变化的那段（权限、昵称、语气锚点）在请求尾部，不在这里。" },
    { key: "world_book", label: "世界书常驻设定", tokens: 0, budget: 1_200, note: "只含标了「常驻」的节点；按关键词触发的设定要命中才进。" },
    { key: "session_thread", label: "会话便签", tokens: 0, budget: 1_200, note: "这个会话「聊到哪一步」的便签，由后台随对话滚动更新。" },
    { key: "agent_protocol", label: "Agent 补充说明", tokens: 4_310, content: "（演示数据：扩展说明和工具使用规则。）", note: "主聊天直接提供当前可用工具的定义。其他启用延迟加载的任务仍会列出目录。取自这个会话最近一轮回复。" },
    { key: "agent_tools", label: "常驻工具定义", tokens: 5_102, content: "search\nnotes\nsocial\nmedia\ncron\nwork\ninfo\nsend", note: "主聊天每步都带上该发言者可用的全部工具。这里只列工具名，数字按完整定义估算，权限或插件变化会影响开销。" },
    { key: "skills", label: "Skill 目录与常驻正文", tokens: 430, content: "（演示数据：Skill 目录。）", note: "只含配成常驻的 Skill 正文；声明了触发词的要命中才带，不在底价里。" }
  ]
};

const now = Date.now();
const before = (minutes: number) => new Date(now - minutes * 60_000).toISOString();
const after = (minutes: number) => new Date(now + minutes * 60_000).toISOString();

function demoUsageBreakdown(usage: LLMUsageCounters): LLMUsageBreakdown[] {
  const templates = [
    { purpose: "reply", provider: "openai_compatible", model: "gpt-6.2-sol", share: 0.46, tps: 54.2, ttft: 680 },
    { purpose: "reply", provider: "anthropic", model: "claude-sonnet-5-5", share: 0.16, tps: 46.8, ttft: 810 },
    { purpose: "proactive_reply_router", provider: "openai_compatible", model: "gpt-6.1-terra", share: 0.22, tps: 78.5, ttft: 420 },
    { purpose: "memory_extract", provider: "openai_compatible", model: "gpt-6.1-terra", share: 0.1, tps: 62.0, ttft: 510 },
    { purpose: "image_generate", provider: "openai_compatible", model: "gpt-image-2.6-sunburst", share: 0.06, tps: 0, ttft: 0 }
  ];
  const remaining = { ...usage };
  const totalFailed = usage.failed_calls ?? 0;
  let remainingFailed = totalFailed;
  return templates.map((template, index) => {
    const last = index === templates.length - 1;
    const calls = last ? remaining.calls : Math.floor(usage.calls * template.share);
    const input = last ? remaining.input_tokens : Math.floor(usage.input_tokens * template.share);
    const output = last ? remaining.output_tokens : Math.floor(usage.output_tokens * template.share);
    const cached = last ? remaining.cached_input_tokens : Math.floor(usage.cached_input_tokens * template.share);
    const failed = last ? remainingFailed : Math.floor(totalFailed * template.share);
    remaining.calls -= calls;
    remaining.input_tokens -= input;
    remaining.output_tokens -= output;
    remaining.cached_input_tokens -= cached;
    remainingFailed -= failed;
    const durationMS = template.tps > 0 && output > 0 ? Math.round((output * 1000) / template.tps) : 0;
    return {
      purpose: template.purpose,
      provider: template.provider,
      model: template.model,
      recorded_calls: calls,
      input_tokens: input,
      output_tokens: output,
      cached_input_tokens: cached,
      total_tokens: input + output,
      missing_usage_calls: last ? usage.missing_usage_calls : 0,
      failed_calls: failed,
      recovered_calls: failed > 0 ? Math.ceil(failed * 0.6) : 0,
      duration_ms: durationMS,
      output_tokens_per_second: durationMS > 0 ? template.tps : 0,
      avg_ttft_ms: template.ttft > 0 && calls > 0 ? template.ttft : 0,
      ttft_calls: template.ttft > 0 ? calls : 0
    };
  });
}

const modelCatalog = [
  { id: "gpt-6.2-sol", input_modalities: ["text", "image", "pdf"], output_modalities: ["text"], context_window_tokens: 1_050_000, reasoning_efforts: ["low", "medium", "high", "xhigh", "max"], catalog_reasoning_efforts: ["low", "medium", "high", "xhigh", "max"] },
  { id: "gpt-6.1-terra", input_modalities: ["text", "image", "pdf"], output_modalities: ["text"], context_window_tokens: 1_050_000, reasoning_efforts: ["none", "low", "medium", "high", "xhigh", "max"], catalog_reasoning_efforts: ["none", "low", "medium", "high", "xhigh", "max"] },
  { id: "gpt-image-2.6-sunburst", input_modalities: ["text", "image"], output_modalities: ["image"] },
  { id: "gpt-image-2.6-flare", input_modalities: ["text", "image"], output_modalities: ["image"] }
];

let llmConfig: LLMConfig = {
  default_user_agent: "diana (darwin; arm64)",
  provider: "openai_compatible",
  model: "gpt-6.2-sol",
  api_key_configured: true,
  profiles: [
    { id: "llm-chat", name: "主对话模型", group: "default", description: "群聊、私聊与 Agent 主回复", provider: "openai_compatible", api_style: "responses", api_key_configured: true, api_key_preview: "sk-pr…8X2a", base_url: "https://api.openai.com/v1", model: "gpt-6.2-sol", models: modelCatalog, auto_sync_models: true, models_synced_at: before(20), max_output_tokens: 4096, effective_max_output_tokens: 4096, max_output_tokens_source: "user", effective_context_window_tokens: 128_000, effective_max_context_tokens: 128_000, context_window_source: "fallback", catalog_context_window_tokens: 1_050_000, role_bindings: [{ bot_id: "bot-onebot", bot_name: "Diana OneBot（演示）", role: "chat", role_label: "对话", model: "gpt-6.2-sol" }] },
    { id: "llm-vision", name: "视觉理解", group: "vision", description: "图片理解与 OCR", provider: "openai_compatible", api_style: "responses", api_key_configured: true, api_key_preview: "sk-pr…8X2a", base_url: "https://api.openai.com/v1", model: "gpt-6.2-sol", models: modelCatalog, max_output_tokens_source: "provider", effective_context_window_tokens: 128_000, effective_max_context_tokens: 128_000, context_window_source: "fallback", catalog_context_window_tokens: 1_050_000 },
    { id: "llm-intent", name: "主动回复判断", group: "intent", description: "群聊语义路由和机器人识别", provider: "openai_compatible", api_style: "responses", api_key_configured: true, api_key_preview: "sk-pr…8X2a", base_url: "https://api.openai.com/v1", model: "gpt-6.1-terra", models: modelCatalog, effective_context_window_tokens: 400_000, effective_max_context_tokens: 400_000, context_window_source: "user", catalog_context_window_tokens: 1_050_000 },
    { id: "llm-image", name: "图片生成", group: "image", description: "独立图片生成测试链路", provider: "openai_compatible", api_style: "responses", api_key_configured: true, api_key_preview: "sk-pr…8X2a", base_url: "https://api.openai.com/v1", model: "gpt-image-2.6-sunburst", image_model: "gpt-image-2.6-sunburst", models: modelCatalog },
    { id: "llm-voice", name: "MiniMax 语音", group: "speech", description: "群聊语音消息", provider: "openai_compatible", api_style: "responses", api_key_configured: true, api_key_preview: "eyJh…Qx7c", base_url: "https://api.minimaxi.com/v1", model: "speech-2.6-hd", models: [{ id: "speech-2.6-hd", output_modalities: ["audio"] }], speech_params: { tts: { voice: "female-shaonv", format: "mp3", speed: "1.0" } }, role_bindings: [{ bot_id: "bot-onebot", bot_name: "Diana OneBot（演示）", role: "tts", role_label: "语音合成", model: "speech-2.6-hd" }] },
    { id: "llm-kling", name: "可灵", group: "video", description: "", provider: "openai_compatible", api_style: "responses", api_key_configured: true, api_key_preview: "ak-d…7Fq2", base_url: "", model: "kling-v2-6", models: [{ id: "kling-v2-6", output_modalities: ["video"] }], speech_params: { video: { api: "kling", resolution: "720p" } } },
    { id: "llm-whisper", name: "硅基流动转写", group: "speech", description: "", provider: "openai_compatible", api_style: "chat_completions", api_key_configured: true, api_key_preview: "sk-si…a91F", base_url: "https://api.siliconflow.cn/v1", model: "FunAudioLLM/SenseVoiceSmall", models: [{ id: "FunAudioLLM/SenseVoiceSmall", input_modalities: ["audio"] }], speech_params: { stt: { api: "openai", language: "zh" } } },
    { id: "llm-sovits", name: "GPT-SoVITS", group: "tts", description: "旧版语音插件迁移", provider: "openai_compatible", api_style: "chat_completions", api_key_configured: false, base_url: "http://127.0.0.1:9880", model: "gpt-sovits", models: [{ id: "gpt-sovits", output_modalities: ["audio"] }] },
    { id: "llm-embed", name: "向量嵌入", group: "embedding", description: "语义检索", provider: "openai_compatible", api_style: "chat_completions", api_key_configured: true, api_key_preview: "sk-si…a91F", base_url: "https://api.siliconflow.cn/v1", model: "BAAI/bge-m3", models: [{ id: "BAAI/bge-m3" }, { id: "Qwen/Qwen3-Embedding-8B" }] }
  ]
};

// 内置的默认 SOUL.md，和 model/assistant/souls/default.md 同一份。演示机器人直接用它，
// 人设页打开就是一份完整的样子，而不是一句话的占位。
const demoDefaultSoul = demoBuiltinSouls.find((soul) => soul.id === "builtin:default")?.system_prompt ?? "";

const oneBotProfile: BotProfileConfig = {
  id: "bot-onebot", name: "Diana OneBot（演示）", platform: "onebot-v11", enabled: true,
  onebot_reverse_ws_endpoint: "ws://127.0.0.1:18080/onebot/v11/ws", onebot_access_token_configured: true, onebot_access_token_preview: "d1…2a",
  bot_account: "100000001", owner_id: "100200001", admin_ids: ["100200002"], owner_login_enabled: true,
  private_admission: { mode: "disabled" },
  group_triggers: ["Diana", "diana"], disabled_groups: [], system_prompt: demoDefaultSoul,
  reply_composer: "maibot", maibot_reply_style: "", reply_tone_default: FALLBACK_REPLY_TONE,
  debug_mode_enabled: true, bot_reply_loop_detection_enabled: false, reply_semantic_dedup_enabled: true, reply_suppression_enabled: true, prompt_inject_time: false,
  reply_account_safety_audit_default: FALLBACK_ACCOUNT_SAFETY_RULES,
  proactive_reply_chance: 1, proactive_reply_threshold: 0.9, max_reply_chars: 0,
  sticker_reply_order: "before",
  reply_filter_rules: [
    String.raw`</?diana-[^<>\n]*>`,
    { pattern: String.raw`<sticker>([^<>\n]*)</sticker>`, replace: "[表情]" }
  ],
  reply_split_rules: [String.raw`（([ \t\x{3000}]*)(?:[^\s\x{3000}）][ \t\x{3000}]*){4,}$`],
  image_generation_daily_group_limit: 30, image_generation_daily_user_limit: 5,
  video_generation_daily_group_limit: 5, video_generation_daily_user_limit: 1,
  cross_group_memory_enabled: true, world_book_enabled: true, mood_enabled: true, poke_reply_enabled: true, dict_segment_enabled: true, semantic_search_enabled: false, agent_enabled: true, agent_mode: "standard",
  max_bot_concurrency: 4, request_timeout_ms: 60_000, model_request_timeout_ms: 0,
  model_roles: {
    chat: { profile_id: "llm-chat", model: "gpt-6.2-sol", fallbacks: [{ profile_id: "llm-vision", model: "gpt-6.2-sol" }, { profile_id: "llm-intent", model: "gpt-6.1-terra", standby: true }] },
    vision: { profile_id: "llm-vision", model: "gpt-6.2-sol" },
    intent: { profile_id: "llm-intent", model: "gpt-6.1-terra" }, image: { profile_id: "llm-image", model: "gpt-image-2.6-sunburst", routing_strategy: "failover", fallbacks: [{ profile_id: "llm-image", model: "gpt-image-2.6-flare" }] },
    tts: { profile_id: "llm-voice", model: "speech-2.6-hd" }
  }
};

const telegramProfile: BotProfileConfig = {
  ...oneBotProfile, id: "bot-telegram", name: "Diana Telegram（演示）", platform: "telegram", enabled: true,
  private_admission: { mode: "all" },
  onebot_reverse_ws_endpoint: "", onebot_access_token_configured: false, telegram_bot_token_configured: true,
  telegram_api_base_url: "https://api.telegram.org", bot_account: "", owner_id: "880024"
};

// 内置机器人不接平台，连接相关的字段全空。
const localProfile: BotProfileConfig = {
  ...oneBotProfile, id: "bot-local", name: "小助手（内置·演示）", platform: "local", enabled: true,
  onebot_reverse_ws_endpoint: "", onebot_access_token_configured: false, bot_account: "", owner_id: ""
};

let assistantConfig: BotProfileConfig = { ...oneBotProfile, profiles: [oneBotProfile, telegramProfile, localProfile] };

let demoSearchProviders: SearchProvider[] = [
  { id: 'exa', name: 'Exa', type: 'exa_mcp', url: 'https://mcp.exa.ai/mcp?tools=web_search_exa', tool: 'web_search_exa' },
  { id: 'tavily', name: 'Tavily', type: 'tavily', url: 'https://api.tavily.com/search', api_key_configured: true },
  ...[{id:'google',url:'https://www.google.com/search',param:'q'}, {id:'bing',url:'https://www.bing.com/search',param:'q'}, {id:'duckduckgo',url:'https://duckduckgo.com/',param:'q'}].map(engine => ({id:`engine-${engine.id}`,name:engine.id,type:'browser' as const,url:engine.url,tool:engine.id,query_param:engine.param})),
];
const demoSearchKeys: Record<string, string> = { tavily: 'demo-secret' };
let demoSearchAssignment: SearchConfiguration['default_assignment'] | undefined;
function demoSearchConfiguration(): SearchConfiguration {
  return { providers: demoSearchProviders.map(provider => ({ ...provider, api_key_configured: !!demoSearchKeys[provider.id] })), default_assignment: demoSearchAssignment ?? { provider_ids: [...demoSearchProviders.filter(provider => provider.id.startsWith('engine-') && !provider.disabled).map(provider => provider.id), 'exa'], max_results: 5, provider_timeout_seconds: 25, total_timeout_seconds: 90, source_recall: true, reply_link_policy: 'on_request' } };
}


function demoPluginForProfile(plugin: PluginState, profile: string): PluginState {
  const settings = { ...plugin.settings };
  const secrets: Record<string, boolean> = { ...plugin.secrets_configured };
  const previews: Record<string, string> = {};
  for (const spec of plugin.manifest.settings ?? []) if (spec.secret) {
    const value = String(settings[spec.key] ?? "");
    secrets[spec.key] = secrets[spec.key] || Boolean(value);
    if (value) previews[spec.key] = value.length >= 13 ? `${value.slice(0, 5)}…${value.slice(-4)}` : "••••";
    else if (secrets[spec.key]) previews[spec.key] = "demo-…x9Kq";
    delete settings[spec.key];
  }
  const ids = (assistantConfig.profiles ?? []).map((item) => item.id!).filter(Boolean);
  const counts = profile ? {} : { enabled_profiles: ids.filter((id) => plugin.profile_enabled?.[id] ?? plugin.enabled).length, profile_count: ids.length };
  return { ...plugin, ...counts, enabled: plugin.profile_enabled?.[profile] ?? plugin.enabled, settings, secrets_configured: secrets, secrets_preview: previews };
}

let plugins: PluginState[] = [
  { manifest: { id: 'official.web-search', name: '联网搜索', version: '0.3.4', description: '为对话提供实时联网搜索。搜索服务在提供商页统一管理，开关与来源按机器人配置。', official: true, built_in: true, permissions: ['network:http', 'llm:tool'], settings: [{ key: 'max_results', label: '每次结果上限', type: 'number', default: 5 }] }, installed: true, enabled: true },
  { manifest: { id: "official.file-parser-go", name: "文件解析", version: "0.3.7", description: "官方内置文件解析能力；按内容识别文本与编码，支持文本、代码、SVG、PDF、Office、ODF、EPUB 和视频关键帧。", official: true, built_in: true, internal: true, permissions: ["network:http", "message:read", "file:parse", "llm:multiple", "task:notify"], settings: [{ key: "max_file_bytes", label: "文档文件大小上限", description: "超过该大小的文本、PDF、Office、ODF 和 EPUB 不下载、不解析。", type: "size", default: 209715200, min: 65536, max: 268435456 }, { key: "max_video_file_bytes", label: "视频文件抽帧上限", description: "超过该大小的视频文件不下载、不抽取关键帧。", type: "size", default: 209715200, min: 65536, max: 268435456 }, { key: "max_chars", label: "提取文本上限", description: "一条消息里的文件合计提取进 LLM 上下文的最大字符数。", type: "number", default: 24000, min: 500, max: 100000, step: 500, unit: "字符" }] }, installed: true, enabled: true },
  { manifest: resolverDemoManifest, installed: true, enabled: false, settings: { bili_sessdata: "a3f9c1e2%2C1789000000%2Cdemo7Kq" } },
  {
    manifest: {
      id: "group_relations", name: "群聊词云", version: "0.1.5", description: "根据本群已有的消息记录统计高频词，生成词云并发到群里。",
      official: true, built_in: true, permissions: ["message:read", "message:send"],
      settings: [{
        key: "default_range", label: "默认统计区间", type: "select", default: "7d",
        description: "用户没说看多久时按这个算。说了就听用户的。",
        options: [
          { value: "24h", label: "最近 24 小时" }, { value: "7d", label: "最近 7 天（默认）" },
          { value: "30d", label: "最近 30 天" }, { value: "all", label: "全部记录" }
        ]
      }]
    },
    installed: true, enabled: true
  },
  {
    manifest: {
      id: "official.music", name: "音乐增强", version: "0.3.7", description: "支持网易云和 QQ 音乐点歌、链接解析及本地 Seed-VC 机器人音色 AI 翻唱。OneBot QQ 和 QQ 官方机器人发送语音，Telegram 上传歌曲并使用原生音乐播放器，其他平台发送歌曲来源链接。", official: true, built_in: true, permissions: ["模型工具", "网络请求", "文件写入", "消息发送"],
      settings: [
        { key: "enabled_sources", label: "启用曲库", type: "multi_select", default: ["netease", "qq"], options: [{ value: "netease", label: "网易云音乐" }, { value: "qq", label: "QQ 音乐" }], description: "一首歌在这家是会员专享、在那家能试听是常事。勾多几家，一家放不出来就自动换下一家。" },
        { key: "preferred_source", label: "曲库优先级", type: "select", default: "", options: [{ value: "", label: "自动" }, { value: "netease", label: "网易云音乐" }, { value: "qq", label: "QQ 音乐" }], description: "点歌时先问哪家。自动按实测登录态排：会员有效的先问，登录但不是会员的其次，没填或失效的最后。选了某家就固定先问它。分享链接始终用链接自己的平台。" },
        { key: "netease_api_base", label: "网易云自建 API 地址", type: "string", default: "", description: "自建 NeteaseCloudMusicApi 的地址，例如 http://127.0.0.1:3000。留空走官方接口，只能拿到可试听的歌曲。" },
        { key: "netease_cookie", label: "网易云 MUSIC_U Cookie", type: "string", default: "", secret: true, description: "登录 Cookie 里的 MUSIC_U，用于会员音质和受限曲目。每天自动续期一次并写回这里。" },
        { key: "qq_api_base", label: "QQ 音乐自建 API 地址", type: "string", default: "", description: "自建 QQMusicApi 的地址，Node 版和 L-1124 版都认。留空走官方接口，无登录态时多数曲目取不到播放地址。" },
        { key: "qq_cookie", label: "QQ 音乐 Cookie", type: "string", default: "", secret: true, description: "完整的 Cookie 串，用于会员和独家曲目。在 y.qq.com 用 QQ 登录后复制的整串 Cookie 会自动续期并写回这里；QQMusicApi 的 musicid/musickey 带 refresh_key 时经自建接口续期。" },
        { key: "bitrate", label: "音质", type: "select", default: "320000", options: [{ value: "128000", label: "标准 128k" }, { value: "192000", label: "较高 192k" }, { value: "320000", label: "极高 320k" }], description: "只对网易云的自建 API 生效；其余情况由平台自己决定码率。" },
        { key: "max_duration_seconds", label: "最长时长", type: "number", default: 600, min: 30, max: 1800, step: 30, unit: "秒" },
        { key: "max_file_mb", label: "最大文件", type: "number", default: 20, min: 1, max: 100, step: 1, unit: "MB" },
        { key: "timeout_seconds", label: "请求超时", type: "number", default: 45, min: 5, max: 180, step: 5, unit: "秒" },
        { key: "send_song_info", label: "同时发送歌曲信息", type: "bool", default: true, description: "在语音前补一条「歌名 - 歌手」，否则群里只看到一条不知道是什么的语音。" },
        { key: "cover_mode", label: "机器人音色 AI 翻唱", type: "select", default: "on_demand", options: [{ value: "on_demand", label: "按需翻唱（用户要求自己唱时翻唱，普通点歌放原曲）" }, { value: "always", label: "全部翻唱（点歌一律用机器人音色唱）" }, { value: "off", label: "关闭翻唱（始终播放原曲）" }], description: "需先在「模型提供商 → 本地语音与唱歌引擎」一键安装 Seed-VC 并上传角色参考音频，推理闲置后自动休眠释放显存。" },
        { key: "silk_encoder_path", label: "Silk 编码器路径", type: "string", default: "", description: "填了就把音频转成 Tencent Silk 再发，只适合自己不做转码的 OneBot 客户端；SnowLuma 请留空。" }
      ]
    },
    installed: true, enabled: true, settings: { netease_cookie: "demo-netease", qq_cookie: "demo-qq" }
  },
  { manifest: { id: "official.onebot-v11", name: "OneBot 协议", version: "0.1.0", description: "提供 OneBot v11 事件、消息发送、群组列表和协议扩展动作。", official: true, built_in: true, permissions: ["OneBot 读取", "OneBot 写入"] }, installed: true, enabled: true },
  {
    manifest: {
      id: "official.repository-publish", name: "GitHub Issue 与 PR", version: "0.7.4", description: "搜索和管理 GitHub Issue；读取 Pull Request 的描述、改动文件和 patch，并在 PR 上发表评论或提交 review（只评论，不批准、不合并）。github_read_file 读取仓库文件：公开仓库全员可查，私有仓库仅主人与授权用户可读。群成员可生成草稿，由具备仓库权限的授权用户用文字确认后写入。", official: true, built_in: true, permissions: ["network:https", "github:issues:read", "github:issues:write", "audit:write", "llm:tool"],
      settings: [
        { key: "github_star_enabled", label: "允许 GitHub Star", description: "默认关闭。开启后仅主人能提出 Star 草稿，主人同意后才写入目标仓库配置的 GitHub 账号。Fine-grained Token 需要 Starring: write 权限。", type: "bool", default: false },
        { key: "github_auth_mode", label: "GitHub 认证方式", description: "可使用独立 Token 或当前系统的 gh 登录。", type: "select", default: "token", options: [{ value: "token", label: "独立 Token" }, { value: "gh", label: "GitHub CLI (gh)" }, { value: "auto", label: "自动选择" }] },
        { key: "github_token", label: "GitHub Issues Token", description: "在 Token 或自动模式下使用，保存后不回显。", type: "string", default: "", secret: true },
        { key: "allowed_repositories", label: "允许操作的仓库", description: "Issue 的读写操作白名单；精确填写 owner/repo，多个仓库用逗号或换行分隔。", type: "string", default: "" },
        { key: "user_repository_access", label: "用户仓库授权", description: "每行填写：用户ID = owner/repo, owner/repo。", type: "string", default: "" },
        { key: "group_repository_access", label: "群聊仓库授权", description: "每行填写：群ID = owner/repo, owner/repo。群内成员只能操作绑定仓库。", type: "string", default: "" },
        { key: "user_github_tokens", label: "用户 GitHub Token", description: "每个授权用户独立保存。", type: "string", default: "", secret: true },
        { key: "user_github_token_users", label: "已配置 Token 的用户", description: "由授权编辑器维护。", type: "string", default: "" },
        { key: "timeout_seconds", label: "GitHub 请求超时", type: "number", default: 20, min: 5, max: 60, unit: "秒" }
      ]
    },
    installed: true, enabled: true, settings: { allowed_repositories: "SuInk/Diana" }, secrets_configured: { github_token: true }
  },
  {
    manifest: {
      id: "official.repository-watch", name: "仓库订阅", version: "0.2.14", description: "监控公开或私有 GitHub 仓库的 Commit、PR、Release 与 Star，发送事实清单后可由机器人跟评。", official: true, built_in: true, permissions: ["网络请求", "任务持久化", "消息发送"],
      settings: [
        { key: "ask_agent", label: "允许机器人跟评", description: "事实清单发出去之后，让机器人再说一句反应。关闭后只发送确定性的变更明细。", type: "bool", default: true },
        { key: "follow_up_prompt", label: "跟评提示词", description: "只影响本插件发送后的跟评，不影响解析结果或订阅事实清单。框里显示的是当前生效的跟评要求：没改过时就是机器人「内置提示词 → 跟评要求」的内容，改了只对本插件生效。", type: "text", default: "", fallback: demoFollowUpPromptFallback, rows: 6 },
        { key: "github_token", label: "GitHub Token", description: "用于私有仓库和提高 API 额度。", type: "string", default: "", secret: true },
        { key: "follow_up_include_patch", label: "跟评读取受限代码片段", description: "开启后会把经过严格裁剪的 patch 发送给当前 LLM Provider；私有仓库请谨慎开启。", type: "bool", default: false },
        { key: "default_interval_seconds", label: "默认检查周期", type: "number", default: 60, min: 30, max: 86400, unit: "秒" },
        { key: "failure_alert_threshold", label: "连续失败几次才报", description: "订阅连着失败到这个次数才在聊天里说一声，一轮故障只报一次，恢复后再说一声好了。报不报看下面的「发送错误通知」和机器人配置里的「出错时在聊天里提示」，任一关着都不报。", type: "number", default: 5, min: 1, max: 100, step: 1, unit: "次" },
        { key: "release_notes_file", label: "Release 推送附带更新说明文件", description: "发布新版本时，在推送卡片后面把 Release 正文作为 .md 文件发出来，想看完整更新说明的人点开就行。默认关闭，只发卡片和跟评。Telegram、QQ 官方机器人和 OneBot 支持发文件，其他平台只发卡片。私有仓库打码推送时不发文件。", type: "bool", default: false },
        { key: "release_notes_image", label: "Release 推送附带更新说明图片", description: "发布新版本时，在推送卡片后面把 Release 正文排版成一张长图发出来。更新说明太长时只画前面一部分，末尾注明完整内容看 Release 页面。默认关闭。需要内置网页渲染可用；私有仓库打码推送时不发图片。", type: "bool", default: false },
        { key: "template_header", label: "推送模板", description: "整条通知的组装格式，可用 {repository} {summary} {body}。{body} 是五类动态的事实清单。单独一行写 <diana-message/> 表示从这里分成下一条消息发送。占位符所在行替换后为空会整行删除。", type: "text", default: "", fallback: demoRepositoryWatchTemplateFallback, rows: 10 },
        { key: "error_notice", label: "发送错误通知", description: "这个插件失败时是否在聊天里说明。关掉后失败仍然记入事件和日志，只是不再打扰聊天。机器人的「错误提示」关掉时，这里开着也不会发。", type: "bool", default: true }
      ]
    },
    installed: true, enabled: true, settings: { default_interval_seconds: 60 }, secrets_configured: { github_token: true }
  },
  {
    manifest: { id: "official.sticker-sender", name: "表情包发送", version: "0.2.12", description: "启用内置 Agent 后，从持久表情资产库中检索候选，按当前语义选一张发送。", official: true, built_in: true, permissions: ["message:read", "message:send"], commands: [{ name: "remove", kind: "slash", usage: "/remove", description: "引用表情包图片发送，移出表情包库并拉黑", audience_setting: "audience" }, { name: "fav", kind: "slash", usage: "/fav", description: "引用表情包图片发送，收进收藏", audience_setting: "audience" }], settings: [{ key: "history_limit", label: "每个范围候选上限", type: "number", default: 1000 }, { key: "search_results", label: "候选返回数量", type: "number", default: 8 }, { key: "share_groups", label: "跨群共享表情包", description: "在一个群里收到的表情包，到别的群也能发。默认开启，不会跨机器人配置。", type: "bool", default: true }, { key: "share_private", label: "跨私聊共享表情包", description: "私聊里收到的表情包，到群里和别的私聊也能发。默认开启，不会暴露来源用户。", type: "bool", default: true }, { key: "favorites_only", label: "只发收藏的表情包", description: "只从收藏里挑：控制台导入的、主人回复一张图发 /fav（或说「收藏这张」）收进来的；同时开着「按标准筛表情包」时，按标准判过合格的也自动算收藏，没判过的先不发，等后台判完。聊天里收到的表情包照常收录，只是不拿来发；收藏为空时不发表情包。默认关闭。", type: "bool", default: false }, { key: "standard_filter", label: "按标准筛表情包", description: "开启后，识图模型给表情包做标注时顺带按提示词「表情包标注 · 发送标准」判一句合不合，不另花调用，判过不合的直接移出表情包池（手动收藏的不动；不拉黑，改了标准后有人再发会重新收录重判），池子只留合格的。标准可在提示词设置里改，写想要什么样的图，比如“可爱、画面干净，不要实拍糊图”；改了之后旧判定作废。库里还没判过的图在后台空闲时挨张补判（每张一次看图调用），判完之前照常给；只发收藏时没判过的先不发。", type: "bool", default: false }, { key: "styles", label: "发送的画风", description: "只发勾选画风的表情包，全选（默认）不筛。画风是标注时由识图模型判的大类，偶尔会判错；还没判过画风的旧图在只勾部分画风时先不发，被关键词搜到时在后台补判一次（一次看图调用）。", type: "multi_select", default: ["二次元", "真人", "动物", "文字", "其他"], options: [{ value: "二次元", label: "二次元" }, { value: "真人", label: "真人" }, { value: "动物", label: "动物" }, { value: "文字", label: "文字" }, { value: "其他", label: "其他" }] }, { key: "qq_official_shrink", label: "QQ 官方机器人缩小表情包", description: "默认开启。超过长边上限的静态表情包会等比缩小再发送，小图和动图保持原样。关闭后发送原图。", type: "bool", default: true }, { key: "qq_official_long_edge", label: "官方机器人表情包最大长边", description: "缩图后的长边上限，默认 150 像素。数值越小，小字和细线越容易模糊。", type: "number", default: 150, min: 50, max: 723, unit: "像素", show_when: { key: "qq_official_shrink", values: ["true"] } }, { key: "audience", label: "可用范围", description: "谁能用 /remove 和 /fav。选「所有人」后群成员也能把表情包移出库并拉黑，或收进收藏；仍受机器人设置里「响应普通成员的指令」开关约束。", type: "select", default: "managers", options: [{ value: "managers", label: "仅主人和管理员（默认）" }, { value: "all", label: "所有人" }] } ] },
    installed: true, enabled: true
  },
  {
    manifest: { id: "official.file-delivery", name: "文件交付", version: "0.1.1", description: "启用内置 Agent 后，模型可以把写好的代码、SVG、Markdown 等文本内容直接作为文件发到会话供下载，并可附带渲染预览图；HTML 页面和 SVG 还能直接渲染成图片、MP4 视频或 GIF 发出。", official: true, built_in: true, internal: true, permissions: ["message:send", "file:send", "browser:render"], settings: [{ key: "max_file_bytes", label: "单个文件大小上限", type: "size", default: 1048576 }, { key: "preview", label: "默认附带预览图", type: "bool", default: true }, { key: "owner_only", label: "仅主人可用", type: "bool", default: false }, { key: "render_media", label: "HTML/动画渲染", type: "bool", default: true }, { key: "max_video_seconds", label: "视频/GIF 最长时长", type: "number", default: 10, min: 1, max: 20, step: 1, unit: "秒", show_when: { key: "render_media", values: ["true"] } }] },
    installed: true, enabled: true
  },
  {
    manifest: { id: "official.rss-watch", name: "RSS 订阅", version: "0.2.0", description: "按条件监控 RSS 或社交动态，一条订阅可同时盯多个账号或 Feed，判断后发送到指定群聊或私聊。", official: true, built_in: true, permissions: ["网络请求", "消息发送"], settings: [{ key: "default_interval_seconds", label: "默认检查周期", type: "number", default: 300, min: 30, max: 86400, unit: "秒" }, { key: "failure_alert_threshold", label: "连续失败几次才报", description: "订阅连着失败到这个次数才在聊天里说一声，一轮故障只报一次，恢复后再说一声好了。报不报看下面的「发送错误通知」和机器人配置里的「出错时在聊天里提示」，任一关着都不报。", type: "number", default: 5, min: 1, max: 100, step: 1, unit: "次" }, { key: "error_notice", label: "发送错误通知", description: "这个插件失败时是否在聊天里说明。关掉后失败仍然记入事件和日志，只是不再打扰聊天。机器人的「错误提示」关掉时，这里开着也不会发。", type: "bool", default: true }] },
    installed: true, enabled: true
  },
  // 演示里故意让它连不上 agent：给人看「插件开着但电话接不起来」时卡片和设置里怎么提示。
  { manifest: { id: "official.call-plugin", name: "通话插件", version: "0.2.0", description: "主人给机器人打语音电话，机器人自动接听并实时对话，人设、记忆和私聊记录与私聊是同一份。需要在 SnowLuma 容器里运行通话插件，并在模型分配里配好语音识别和语音合成。来电都会接起来，接通后对方账号不是主人就立刻挂断；接不起来时机器人会私聊告诉主人原因。", official: true, built_in: true, default_disabled: true, platforms: ["onebot-v11"], platform_notes: { "onebot-v11": "只支持 SnowLuma 容器里的客户端，需要在容器里部署通话插件（call-agent）。" }, permissions: ["network:websocket", "call:voice"], settings: [{ key: "agent_url", label: "通话插件地址", description: "SnowLuma 容器里通话插件的 WebSocket 地址，例如 ws://127.0.0.1:6190/ws；同一个 compose 里写 ws://snowluma:6190/ws。留空不连接。", type: "string", default: "", global_only: true }, { key: "agent_token", label: "通话插件令牌", description: "和容器里的 CALL_AGENT_TOKEN 环境变量一致。", type: "string", default: "", secret: true, global_only: true }, { key: "profile", label: "接电话的机器人", description: "选容器里登录的那个账号对应的机器人。只有一台 OneBot 机器人时不用选。", type: "bot_profile", default: "", global_only: true, profile_platforms: ["onebot-v11"], options: [{ value: "", label: "自动" }, { value: "bot-onebot", label: "Diana OneBot（演示）" }] }, { key: "answer_delay", label: "响铃多久后接听", type: "number", default: 2, min: 0, max: 20, step: 0.5, unit: "秒", global_only: true }, { key: "max_minutes", label: "单次通话最长", type: "number", default: 30, min: 1, max: 180, unit: "分钟", global_only: true }, { key: "barge_in", label: "允许打断", type: "bool", default: true, global_only: true }] }, installed: true, enabled: true, settings: { agent_url: "ws://snowluma:6190/ws" }, secrets_configured: { agent_token: true }, runtime_status: { summary: "有 1 个问题，电话接不起来", problems: ["连不上通话插件（ws://snowluma:6190/ws）：dial tcp: lookup snowluma: no such host。确认 SnowLuma 容器换成了带语音组件的镜像、设了 CALL_AGENT_TOKEN，端口 6190 Diana 访问得到"], recent: "来电「主人」没接：连不上通话插件", recent_at: Math.floor(Date.now() / 1000) - 600 } },
  { manifest: { id: "official.qq-join-approval", name: "QQ 入群自动审批", version: "0.1.0", description: "自动处理 QQ 群的入群申请：按验证消息、问答答案、昵称等规则直接通过或拒绝，也可以管理 QQ 开放平台的白名单 账号策略。机器人需是群管理员；平台不提供申请人等级。", official: true, built_in: true, platforms: ["qq-official"], permissions: ["qq_official:join_approval_strategy", "qq_official:join_request_approve"], settings: [{ key: "mode", label: "审批方式", description: "关闭时申请只记成待办，由主人处理。机器人账号一律拒绝；拿不准的都留给主人。", type: "select", default: "off", options: [{ value: "off", label: "关闭" }, { value: "keywords", label: "按关键词" }, { value: "llm", label: "交给模型判断" }, { value: "keywords_llm", label: "先按关键词，没命中再交给模型" }] }, { key: "approve_keywords", label: "通过关键词", description: "验证消息、问答答案或昵称含其中任一词就通过，每行一个。", type: "text", default: "", rows: 3, show_when: { key: "mode", values: ["keywords", "keywords_llm"] } }, { key: "reject_keywords", label: "拒绝关键词", description: "含其中任一词就拒绝，优先于通过关键词，每行一个。", type: "text", default: "", rows: 2, show_when: { key: "mode", values: ["keywords", "keywords_llm"] } }, { key: "llm_requirement", label: "入群要求", description: "写给模型看的放行标准，例如「只收本校学生，验证消息要写学院和年级；广告号拒绝」。", type: "text", default: "", fallback: demoJoinRequirementFallback, rows: 3, show_when: { key: "mode", values: ["llm", "keywords_llm"] } }, { key: "llm_model", label: "判断用的模型", type: "llm_profile", default: "", show_when: { key: "mode", values: ["llm", "keywords_llm"] } }, { key: "reject_delay_minutes", label: "拒绝前等待", description: "0 表示立即拒绝；期间有人手动处理过就不再动。", type: "number", default: 0, min: 0, max: 1440, step: 1, unit: "分钟", show_when: { key: "mode", values: ["keywords", "llm", "keywords_llm"] } }] }, installed: true, enabled: true },
  { manifest: { id: "official.session-commands", name: "会话指令", version: "0.2.2", description: "聊天里管会话、查状态的一组指令，都不经过模型、不进上下文。/new、/stop、/compact、/box reset、/task、/model：开新会话、中断任务、压缩上下文、重置工作区、管理后台任务、查看和切换模型。/goal：设一个目标在后台做到完成。/status 和触发词（默认 #diana，可在设置里改）：查运行状态，触发词不用 @ 也能叫醒，同一会话默认冷却 5 秒。私聊直接发，群聊需 @机器人、/指令@机器人 或引用机器人的消息。默认只有主人和管理员能用，查状态和会话管理两组可分别在设置里放开给所有人；/model、/box reset 和设目标始终仅限主人和管理员。", official: true, built_in: true, permissions: ["message:read", "message:send"], commands: [{ name: "new", kind: "slash", usage: "/new", description: "中断在途任务并清空上下文（主人使用时同时清空工作区）", audience_setting: "session_audience" }, { name: "stop", kind: "slash", usage: "/stop", description: "中断本会话正在进行的回复与后台任务（保留上下文）", audience_setting: "session_audience" }, { name: "compact", kind: "slash", usage: "/compact", description: "将当前会话较早消息压缩为摘要", audience_setting: "session_audience" }, { name: "box", kind: "slash", usage: "/box reset | /box clean cache|trash", description: "仅主人可清空本会话工作区，或只清包缓存、回收站（保留上下文）" }, { name: "task", kind: "slash", usage: "/task [status] | /task cancel <任务ID|all>", description: "查看或取消后台任务", audience_setting: "session_audience" }, { name: "goal", kind: "slash", usage: "/goal [预算 200k] <目标> | /goal [status] | /goal edit <新目标> | /goal clear", description: "设一个目标在后台做到完成或卡住为止，可选 token 预算，重启后接着做（仅主人和管理员能设、能改）；不带参数看进度，edit 改目标，clear 结束", audience_setting: "session_audience" }, { name: "model", kind: "slash", usage: "/model [vision|intent|image|群] [序号|配置名/模型|模型]", description: "不带参数查看当前模型和带编号的配置列表；带参数就切换本机器人的对话模型（先测试可用再保存）。前面加 vision/intent/image 改对应用途，加「群」只改本群，「/model 群 重置」恢复跟随机器人" }, { name: "status", kind: "slash", usage: "/status", description: "查看运行状态、当前模型、缓存命中率与上下文占用", audience_setting: "audience" }, { name: "#diana", kind: "phrase", usage: "#diana", description: "回一张运行状态卡片（版本、平台、已运行时长），不用 @ 也能叫醒", audience_setting: "audience", phrase_setting: "trigger" }], settings: [{ key: "audience", label: "查状态可用范围", description: "谁能用触发词和 /status。选「所有人」后群成员也能查，看到的 /status 是不含配置名和供应商的裁剪版；仍受机器人设置里「响应普通成员的指令」开关约束。", type: "select", default: "managers", options: [{ value: "managers", label: "仅主人和管理员（默认）" }, { value: "all", label: "所有人" }] }, { key: "session_audience", label: "会话管理可用范围", description: "谁能用 /new、/stop、/compact、/task 和查看、结束目标的 /goal。选「所有人」后群成员也能清空本群上下文、打断正在进行的回复、取消本会话的后台任务（成员发 /new 不清空工作区）；仍受机器人设置里「响应普通成员的指令」开关约束。", type: "select", default: "managers", options: [{ value: "managers", label: "仅主人和管理员（默认）" }, { value: "all", label: "所有人" }] }, { key: "trigger", label: "触发词", description: "换掉 #diana，比如「#小D」。整条消息就是这个词才触发，不区分大小写；留空恢复 #diana。", type: "string", default: "#diana" }, { key: "cooldown_seconds", label: "冷却时间", description: "同一群或私聊两次用触发词查状态之间的最短间隔；设为 0 可关闭冷却。/status 要 @机器人 才响应，不受冷却限制。", type: "number", default: 5, min: 0, max: 3600, step: 1, unit: "秒" }] }, installed: true, enabled: true },
];

// /goal 设的目标，任务页的「目标」面板用。
const demoGoals: AssistantGoal[] = [
  { id: "task-7f3a21c0", goal: "调研三家国产向量数据库的选型，写一份对比报告发到群里", phase: "running", phase_label: "进行中", finished: false, round: 3, token_budget: 200000, tokens_used: 86400, notes: ["第 1 轮：列出候选 Milvus、Qdrant 国内托管版、腾讯云 VectorDB，拿到各自官方文档。", "第 2 轮：整理写入吞吐和延迟的公开压测数据，Milvus 数据最全。", "第 3 轮：在核对计费方式，腾讯云按存储加请求数计费。"], profile_id: "bot-onebot", platform: "onebot-v11", chat_type: "group", group_id: "123456", user_id: "10001", sender_name: "主人", started_at: new Date(Date.now() - 42 * 60_000).toISOString(), updated_at: new Date(Date.now() - 2 * 60_000).toISOString() },
  { id: "task-1c9e4b72", goal: "把上周的群聊精华整理成周报", phase: "completed", phase_label: "已完成", finished: true, round: 2, tokens_used: 31200, notes: ["第 1 轮：读完上周 1200 条群聊，挑出 8 个话题。", "第 2 轮：写成周报并发到群里。"], result: "周报已发到群里，共 8 个话题，附了 3 张原图。", profile_id: "bot-onebot", platform: "onebot-v11", chat_type: "group", group_id: "123456", user_id: "10001", sender_name: "主人", started_at: new Date(Date.now() - 55 * 60_000).toISOString(), updated_at: new Date(Date.now() - 30 * 60_000).toISOString() },
];

// 记录页「目标」一档里更早的目标：库里留着，内存里已经清掉。
const demoGoalHistory: AssistantGoal[] = [
  { id: "task-5d02e9aa", goal: "调查一款老牌饮料的 logo 演变，写成 PDF", phase: "completed", phase_label: "已完成", finished: true, round: 1, tokens_used: 3_451_000, notes: ["收集历代 logo 图片和年份，主要来自官网和设计博客。", "整理成时间线，写好正文。", "生成 PDF 并核对排版。"], result: "PDF 已发到群里，12 页，覆盖 1950 年至今的 6 次改版。", profile_id: "bot-onebot", platform: "onebot-v11", chat_type: "group", group_id: "100200", user_id: "10002", sender_name: "小冬", started_at: new Date(Date.now() - 26 * 3600_000).toISOString(), updated_at: new Date(Date.now() - 25.5 * 3600_000).toISOString() },
  { id: "task-9b41c7d3", goal: "每天检查一次仓库的依赖更新，有安全公告就提醒", phase: "blocked", phase_label: "卡住了", finished: true, round: 4, tokens_used: 52_000, token_budget: 100_000, notes: ["第 1 轮：列出依赖清单。", "第 2 轮：查到 2 个有更新的依赖。", "第 3 轮：安全公告页需要登录。", "第 4 轮：同一个阻塞连续三轮没解决。"], result: "安全公告页需要登录才能看，需要主人提供令牌后再设目标。", profile_id: "bot-onebot", platform: "onebot-v11", chat_type: "private", user_id: "10001", sender_name: "主人", started_at: new Date(Date.now() - 3 * 86400_000).toISOString(), updated_at: new Date(Date.now() - 3 * 86400_000 + 40 * 60_000).toISOString() },
];

for (const plugin of plugins) {
  plugin.profile_enabled = Object.fromEntries((assistantConfig.profiles ?? []).map((profile) => [profile.id!, plugin.enabled]));
  plugin.enabled = !plugin.manifest.default_disabled;
}

// 演示用第三方仓库插件：插件页「从 GitHub 安装」的预览与安装都走它。
const demoRepoPlugin: PluginState = {
  manifest: {
    id: "demo.daily-verse", name: "每日一句", version: "1.2.0",
    description: "每天往群里发一句 curated 的格言或冷知识，支持自定义来源开关。",
    official: false, built_in: false,
    permissions: ["message:read", "message:send", "network:https", "task:persistent"],
    settings: [
      { key: "send_hour", label: "发送时间（时）", type: "number", default: 9, min: 0, max: 23, unit: "时" },
      { key: "source_token", label: "来源 API Token", type: "string", default: "", secret: true, description: "自建来源服务需要；留空用内置来源。" }
    ]
  },
  installed: false, enabled: true
};

const demoRepoPluginSource = {
  id: "demo.daily-verse", owner: "demo-author", repo: "diana-plugin-daily-verse",
  ref: "v1.2.0", commit: "3f9c1a7e2b4d6f8091a2b3c4d5e6f708192a3b4c", version: "1.2.0", url: "https://github.com/demo-author/diana-plugin-daily-verse",
  installed_at: "2026-09-19T04:00:00Z"
};

const demoRepoPluginPreview = {
  source: { owner: "demo-author", repo: "diana-plugin-daily-verse", ref: "v1.2.0" },
  commit: "3f9c1a7e2b4d6f8091a2b3c4d5e6f708192a3b4c",
  manifest: demoRepoPlugin.manifest,
  permissions: [
    { id: "message:write", label: "修改、撤回已发消息", sensitive: true },
    { id: "message:read", label: "读取消息内容与历史" },
    { id: "message:send", label: "主动发送消息" },
    { id: "network:https", label: "发起 HTTPS 网络请求" },
    { id: "task:persistent", label: "创建持久后台任务" }
  ],
  files: ["SKILL.md", "prompts/"],
  risk: {
    floating_ref: false,
    warnings: [
      "第三方插件由仓库作者发布，Diana 不对其行为负责。",
      "插件以 SKILL.md 指令的形式进入对话上下文；清单里的权限只是作者声明，Diana 不据此限制插件。插件内容可以引导机器人使用它当前已开放的全部工具（例如联网搜索、执行命令、写 GitHub），请只安装信任的作者发布的插件。"
    ]
  }
};

type DemoSticker = { hash: string; summary: string; description?: string; tags?: string[]; category?: string; kind: string; group_id?: string; user_id?: string; sessions: number; last_seen: string; sent_count: number; last_sent?: string; sources: string[] };
const demoStickerHash = (seed: string) => seed.repeat(64).slice(0, 64);
let demoStickers: DemoSticker[] = [
  { hash: demoStickerHash("a1"), summary: "懂了", description: "猫猫认真点头，表示已经明白对方的意思，语气轻松，适合接在解释之后。", tags: ["明白", "点头", "可爱"], category: "动物", kind: "group", group_id: "100200301", sessions: 3, last_seen: before(12), sent_count: 6, last_sent: before(30), sources: ["group:100200301", "group:100200418", "group:100200519"] },
  { hash: demoStickerHash("b2"), summary: "无语", description: "角色面无表情地盯着镜头，表达对离谱发言的无奈。", tags: ["无语", "离谱", "盯"], category: "二次元", kind: "group", group_id: "100200418", sessions: 1, last_seen: before(40), sent_count: 2, last_sent: before(200), sources: ["group:100200418"] },
  { hash: demoStickerHash("c3"), summary: "动画表情", kind: "private", user_id: "880024", sessions: 1, last_seen: before(60 * 24 * 95), sent_count: 0, sources: ["private"] },
  { hash: demoStickerHash("d4"), summary: "贴贴", description: "两只小动物蹭在一起，表示亲近或安慰。", tags: ["安慰", "贴贴", "可爱"], category: "动物", kind: "group", group_id: "100200301", sessions: 2, last_seen: before(200), sent_count: 3, last_sent: before(600), sources: ["group:100200301", "private"] },
  { hash: demoStickerHash("e5"), summary: "害羞", description: "少女捂脸偷看，表示被夸得不好意思。", tags: ["害羞", "捂脸", "可爱"], category: "二次元", kind: "group", group_id: "100200519", sessions: 2, last_seen: before(90), sent_count: 1, last_sent: before(1440), sources: ["group:100200519", "group:100200301"] },
  { hash: demoStickerHash("f6"), summary: "收到", description: "大字「收到」，确认信息时用。", tags: ["收到", "确认"], category: "文字", kind: "group", group_id: "100200301", sessions: 1, last_seen: before(60 * 24 * 40), sent_count: 0, sources: ["group:100200301"] },
  { hash: demoStickerHash("07"), summary: "震惊", description: "演员瞪大眼睛后仰，表示难以置信。", tags: ["震惊", "离谱"], category: "真人", kind: "group", group_id: "100200418", sessions: 1, last_seen: before(60 * 24 * 12), sent_count: 0, sources: ["group:100200418"] },
  { hash: demoStickerHash("29"), summary: "好耶", description: "小人举起双手欢呼，庆祝好消息。", tags: ["开心", "庆祝"], category: "二次元", kind: "imported", sessions: 1, last_seen: before(60 * 24 * 5), sent_count: 1, last_sent: before(60 * 24), sources: ["imported"] },
  { hash: demoStickerHash("18"), summary: "摸鱼", description: "Q 版角色趴在桌上，表示在偷懒。", tags: ["摸鱼", "躺平", "可爱"], category: "二次元", kind: "private", user_id: "880031", sessions: 1, last_seen: before(60 * 24 * 3), sent_count: 4, last_sent: before(60 * 24 * 2), sources: ["private"] }
];

function demoFilterStickers(params: URLSearchParams, skip = ""): DemoSticker[] {
  const q = (params.get("q") ?? "").trim();
  const category = skip === "category" ? "" : params.get("category") ?? "";
  const tag = skip === "tag" ? "" : params.get("tag") ?? "";
  const source = skip === "source" ? "" : params.get("source") ?? "";
  const idleDays = Number(params.get("idle_days") ?? 0);
  const cutoff = Date.now() - idleDays * 86_400_000;
  return demoStickers.filter((item) =>
    (!q || item.summary.includes(q) || (item.description ?? "").includes(q) || (item.tags ?? []).some((value) => value.includes(q))) &&
    (!category || (category === "none" ? !item.category : item.category === category)) &&
    (!tag || (item.tags ?? []).includes(tag)) &&
    (!source || item.sources.includes(source)) &&
    (!idleDays || (Date.parse(item.last_seen) < cutoff && (!item.last_sent || Date.parse(item.last_sent) < cutoff))) &&
    (params.get("never_sent") !== "true" || item.sent_count === 0)
  );
}

function demoStickerFacets(params: URLSearchParams) {
  const count = (values: string[]) => {
    const counts = new Map<string, number>();
    for (const value of values) counts.set(value, (counts.get(value) ?? 0) + 1);
    return [...counts].map(([value, total]) => ({ value, count: total }));
  };
  const order = ["二次元", "真人", "动物", "文字", "其他", "none"];
  return {
    categories: count(demoFilterStickers(params, "category").map((item) => item.category ?? "none")).sort((a, b) => order.indexOf(a.value) - order.indexOf(b.value)),
    sources: count(demoFilterStickers(params, "source").flatMap((item) => item.sources)).sort((a, b) => b.count - a.count || a.value.localeCompare(b.value)),
    tags: count(demoFilterStickers(params, "tag").flatMap((item) => item.tags ?? [])).sort((a, b) => b.count - a.count || a.value.localeCompare(b.value))
  };
}

const demoGroupAvatar = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(`
  <svg xmlns="http://www.w3.org/2000/svg" width="128" height="128" viewBox="0 0 128 128">
    <rect width="128" height="128" rx="24" fill="#7057d9"/>
    <circle cx="43" cy="54" r="15" fill="#fff" opacity=".95"/>
    <circle cx="85" cy="54" r="15" fill="#fff" opacity=".95"/>
    <path d="M24 101c3-20 18-31 40-31s37 11 40 31" fill="#fff" opacity=".95"/>
  </svg>
`)}`;

// Telegram 机器人只列自己的群，按机器人取群的界面才看得出不会串到 QQ 群。
const telegramGroups: BotGroupSummary[] = [
  { group_id: "-1001002003", group_name: "Telegram 频道讨论（演示）", avatar_url: demoGroupAvatar, member_count: 42, max_member_count: 200000, enabled: true, configured: true, joined: true, bot_profile_id: "bot-telegram" }
];
const groups: BotGroupSummary[] = [
  { group_id: "100200301", group_name: "产品讨论（演示）", avatar_url: demoGroupAvatar, member_count: 186, max_member_count: 500, enabled: true, configured: true, joined: true, group_triggers: ["Diana", "diana"], system_prompt: "以准确、简洁的方式参与产品和工程讨论。", model_call_quota: 400, image_generation_daily_group_limit: 50, video_generation_daily_group_limit: 0, quota_call_limit: 400, quota_calls_used: 168, proactive_reply_chance: 1, proactive_reply_threshold: 0.9, reply_gate: { active_hours_enabled: true, active_start: "08:00", active_end: "23:30", timezone: "Asia/Shanghai", blocked_users: ["100200999"], owner_bypass: true }, plugin_overrides: { "official.repository-watch": true }, updated_at: before(12) },
  { group_id: "100200418", group_name: "日常交流（演示）", avatar_url: demoGroupAvatar, member_count: 74, max_member_count: 200, enabled: true, configured: true, joined: true, group_triggers: ["Diana"], system_prompt: "自然参与闲聊，事实不确定时优先搜索。", chat_model: { profile_id: "llm-intent", model: "gpt-6.1-terra" }, quota_call_limit: 400, quota_calls_used: 400, proactive_reply_chance: 1, proactive_reply_threshold: 0.9, plugin_overrides: {}, updated_at: before(28) },
  { group_id: "100200519", group_name: "设计讨论（演示）", avatar_url: demoGroupAvatar, member_count: 52, max_member_count: 200, enabled: true, configured: true, joined: true, group_triggers: ["画一张", "Diana"], system_prompt: "优先理解视觉需求，并在生图前补齐必要约束。", reply_gate: { active_hours_enabled: true, active_start: "09:00", active_end: "22:00", timezone: "Asia/Shanghai", blocked_users: ["100200888", "100200889"] }, updated_at: before(45) },
  { group_id: "100200627", group_name: "只读观察群（演示）", avatar_url: demoGroupAvatar, member_count: 318, max_member_count: 500, enabled: false, configured: true, joined: true, group_triggers: [], system_prompt: "仅记录事件，不主动回复。", plugin_overrides: {}, updated_at: before(90) }
];

const demoJoinStrategies: { strategy_id: string; group_openids?: string[]; group_ids?: string[]; whitelist_user_count: number; is_enable: "on" | "off"; expire_at: string; remark: string }[] = [
  { strategy_id: "st_demo1", group_openids: ["D7A4E09C3B2F48A1965C0E7B13F2A8D4"], whitelist_user_count: 128, is_enable: "on", expire_at: "2027-06-30T00:00:00+08:00", remark: "老成员回群白名单" },
];
const demoAccountNames: Record<string, string> = { "100200001": "阿墨", "880024": "小林（演示）" };

// 内置人设在真实后端里是编译进程序的几份 SOUL.md；演示模式读 Go 测试生成的那份 JSON
// （TestDemoBuiltinSoulsInSync 盯着它和源文件一致），后面接一份用户自己存的。
const demoPersonas: Array<{ id: string; name: string; system_prompt: string; builtin?: boolean; updated_at?: string }> = [
  ...demoBuiltinSouls,
  { id: "persona-3", name: "值班助理", updated_at: before(26 * 60), system_prompt: "# 值班助理\n\n## 概述\n\n它在工作群里协助排查问题。我们希望它先给结论再给依据，因为值班的人没空读长文。\n\n## 正派\n\n没把握就说没把握：值班时一句含糊的「应该没事」比沉默更危险。" }
];

const demoReplyTones: ReplyTonePreset[] = [
  { id: "builtin:default", name: "自然简短", text: FALLBACK_REPLY_TONE, builtin: true },
  { id: "reply-tone-1", name: "群聊短句", text: "说话简短自然，像群聊里顺手接话。日常回复少分点，最后一句通常不用句号。", updated_at: before(90) }
];

// 世界书的演示数据：一条常驻骨架加一条触发式细节，让树形和两种注入方式都看得到。
const demoWorldBook: WorldBookNode[] = [
  { id: "world-1", parent_id: "", title: "枝江", content: "故事发生在虚构城市枝江，机器人就住在群主的服务器上。", keywords: [], always_on: true, enabled: true },
  { id: "world-2", parent_id: "world-1", title: "港口", content: "枝江港常年有雾，群友们约好雾散了一起去钓鱼。", keywords: ["港口", "码头", "钓鱼"], always_on: false, enabled: true }
];

// 演示用的长期记忆：一条能还原到原消息，一条来自会话摘要，用来展示两种来源。
const demoStructuredMemories: Record<string, UserStructuredMemory[]> = {
  "100200711": [
    {
      id: "demo-memory-coffee", subject_user_id: "100200711", subject_name: "青禾", key: "preference.coffee", kind: "preference",
      topic: "咖啡", content: "青禾每天手冲一杯咖啡，不加糖", evidence: "我每天都手冲，从来不加糖", source_type: "stated",
      source_group_id: "100200418", source_message_id: "demo-msg-coffee", source_event_time: before(4300),
      confidence: 0.94, importance: 0.62, visibility: "user", sensitive: false, version: 1, status: "active",
      created_at: before(4300), updated_at: before(4300)
    },
    {
      id: "demo-memory-report", subject_user_id: "100200711", subject_name: "青禾", key: "instruction.report", kind: "instruction",
      topic: "周报提醒", content: "青禾要求每周五 15:30 提醒提交周报", source_type: "stated",
      source_group_id: "100200301", source_message_id: "summary:demo-job", source_event_time: before(1400),
      confidence: 0.9, importance: 0.71, visibility: "user", sensitive: false, version: 1, status: "active",
      created_at: before(1400), updated_at: before(1400)
    }
  ]
};

function demoScopeItem(scope: string, target: string, topic: string, content: string, minutes: number): UserStructuredMemory {
  return {
    scope, target, id: "demo-" + scope, topic, content, key: "demo-" + scope, kind: "fact",
    source_type: "explicit", confidence: 1, importance: 0.85, visibility: "session", sensitive: false,
    version: 1, status: "active", created_at: before(minutes), updated_at: before(minutes)
  };
}

const demoSharedMemory: Record<string, UserStructuredMemory[]> = {
  "bot-onebot": [
    demoScopeItem("group", "100200418", "周末读书会", "每周六下午三点在群里分享这周读完的书。", 9),
    demoScopeItem("session", "group:100200301", "本轮评审", "这次只讨论移动端的搜索和筛选。", 36),
    demoScopeItem("persona", "builtin:explorer", "上次的探索", "上次和大家一起拆解了机械键盘的消音结构。", 75),
    demoScopeItem("global", "", "活动时间", "本月的线上分享会统一使用北京时间。", 122)
  ]
};

function activeDemoMemories(userID: string) {
  return (demoStructuredMemories[userID] ?? []).filter((item) => !item.expires_at || Date.parse(item.expires_at) > Date.now());
}

function demoMemorySource(memory: UserStructuredMemory): AssistantMemorySource {
  if (memory.source_message_id?.startsWith("manual:")) {
    return { memory_id: memory.id, origin: "manual", messages: [], note: "这条记忆经过手动录入或修订，没有对应的原消息。" };
  }
  const summarized = (memory.source_message_id ?? "").startsWith("summary");
  const at = Date.parse(memory.source_event_time ?? "") || Date.now();
  const line = (offset: number, sender: string, text: string, extra: Partial<AssistantMemorySourceMessage> = {}) => ({
    message_id: `demo-ctx-${memory.id}-${offset}`, user_id: sender === "青禾" ? "100200711" : sender === "Diana" ? "100200001" : "100200913",
    sender_name: sender, text, time: new Date(at + offset * 40_000).toISOString(), ...extra
  });
  const messages = summarized
    ? [
        line(-2, "青禾", "这周的周报又差点忘了交"),
        line(-1, "Diana", "要不要我每周提醒你一次？", { outbound: true }),
        line(0, "青禾", "好，周五下午三点半提醒我"),
        line(1, "星野", "我也经常忘")
      ]
    : [
        line(-3, "星野", "你们早上都喝什么"),
        line(-2, "白榆", "速溶，省事"),
        line(-1, "星野", "青禾你不是很讲究吗"),
        line(0, "青禾", memory.evidence ?? memory.content, { message_id: memory.source_message_id, source: true }),
        line(1, "Diana", "手冲不加糖，懂行。", { outbound: true })
      ];
  return {
    memory_id: memory.id, evidence: memory.evidence, source_type: memory.source_type,
    source_session: `demo:group:${memory.source_group_id}`, source_group_id: memory.source_group_id, source_message_id: memory.source_message_id,
    origin: summarized ? "summary" : "message",
    note: summarized ? "这条记忆是从一段对话的摘要里提炼的，没有对应的单条原消息；下面是记忆来源时间前后的聊天。" : undefined,
    messages
  };
}


// 青禾在 QQ 和 Telegram 上各有一个号，用「/bind」验证码自助关联过。
const demoIdentityPeople: IdentityPerson[] = [
  {
    person_id: "demo-person-qinghe",
    accounts: [
      { person_id: "demo-person-qinghe", profile_id: "bot-onebot", platform: "onebot-v11", user_id: "100200711", display_name: "青禾", source: "self_bind", created_at: before(4300) },
      { person_id: "demo-person-qinghe", profile_id: "bot-telegram", platform: "telegram", user_id: "880024", username: "qinghe_dev", display_name: "青禾", source: "self_bind", created_at: before(4300) }
    ]
  }
];

const demoLinkedAccountProfiles: Record<string, { message_count: number; portrait_count: number }> = {
  "bot-telegram:880024": { message_count: 320, portrait_count: 1 }
};

function demoLinkedSummaryFor(user: UserMemoryProfile) {
  const group = demoIdentityPeople.find((person) =>
    person.accounts.length > 1 && person.accounts.some((account) => account.user_id === user.user_id)
  );
  if (!group) return undefined;
  let messages = user.message_count;
  let portraits = user.portrait?.length ?? 0;
  for (const account of group.accounts) {
    if (account.user_id === user.user_id) continue;
    const other = demoLinkedAccountProfiles[`${account.profile_id}:${account.user_id}`];
    if (!other) continue;
    messages += other.message_count;
    portraits += other.portrait_count;
  }
  return {
    message_count: messages,
    portrait_count: portraits,
    account_count: group.accounts.length
  };
}

const demoUsers: UserMemoryProfile[] = [
  {
    bot_profile_id: "bot-onebot", user_id: "100200711", display_name: "青禾", message_count: 1843, last_seen_at: before(2), updated_at: before(2),
    portrait: [
      { field: "residence", label: "居住地点", value: "住在杭州", source: "stated", updated_at: before(1400) },
      { field: "occupation", label: "职业", value: "做后端开发", source: "stated", updated_at: before(2600) },
      { field: "routine", label: "作息", value: "习惯下午集中处理事务", source: "inferred", updated_at: before(1400) },
      { field: "habit", label: "生活习惯", value: "每天手冲一杯咖啡，不加糖", source: "stated", updated_at: before(4300) }
    ],
    memories: [
      { text: "在做 Diana 的发布流程改造，经常问仓库最近的变更", source: "group", group_id: "100200301", at: before(2) },
      { text: "习惯下午提交周报，让机器人 15:30 提醒", source: "group", group_id: "100200301", at: before(1400) },
      { text: "喜欢喝手冲咖啡，不加糖", source: "group", group_id: "100200418", at: before(4300) }
    ]
  },
  {
    bot_profile_id: "bot-onebot", user_id: "100200913", display_name: "星野", message_count: 622, last_seen_at: before(31), updated_at: before(31),
    portrait: [
      { field: "occupation", label: "职业", value: "在做视觉设计", source: "inferred", updated_at: before(2100) },
      { field: "interest", label: "兴趣爱好", value: "喜欢复古电车和胶片质感", source: "stated", updated_at: before(2100) }
    ],
    memories: [
      { text: "经常在设计群让机器人画复古电车和雨夜街景", source: "group", group_id: "100200519", at: before(31) },
      { text: "偏好冷色调和胶片质感的画面", source: "group", group_id: "100200519", at: before(2100) }
    ]
  },
  {
    bot_profile_id: "bot-onebot", user_id: "100200914", display_name: "白榆", message_count: 208, last_seen_at: before(47), updated_at: before(47),
    memories: [{ text: "对产品界面的开发者工具风格很感兴趣", source: "group", group_id: "100200301", at: before(47) }]
  },
  {
    bot_profile_id: "bot-onebot", user_id: "100200888", display_name: "路人甲", message_count: 96, last_seen_at: before(3000), updated_at: before(3000),
    memories: [{ text: "多次刷屏广告链接，已被设计群屏蔽", source: "group", group_id: "100200519", at: before(3000) }]
  },
  {
    bot_profile_id: "bot-onebot", user_id: "100200777", display_name: "小澄", message_count: 341, last_seen_at: before(5), updated_at: before(5),
    ai: { likelihood: 0.91, reason: "只在被点名时回复，回答是百科式总结，群友吐槽它是 bot", observations: 6, likely: true, updated_at: before(5) },
    memories: []
  },
  {
    bot_profile_id: "bot-telegram", user_id: "880031", display_name: "Kana", message_count: 22, last_seen_at: before(12), updated_at: before(12),
    portrait: [{ field: "timezone", label: "时区", value: "Asia/Tokyo", source: "inferred", updated_at: before(240) }],
    memories: [{ text: "分流出口，指 ai 服务代理到 us（", source: "group", group_id: "-100200620", at: before(12) }]
  }
];

// 画像栏目表由后端给出，演示模式照着给一份同样的。
const demoPortraitFields = [
  { field: "residence", label: "居住地点", hint: "常住的城市或地区，不要记具体门牌地址", capacity: 1 },
  { field: "occupation", label: "职业", hint: "职业、行业或在读身份", capacity: 1 },
  { field: "routine", label: "作息", hint: "长期的起居和活跃时段", capacity: 1 },
  { field: "habit", label: "生活习惯", hint: "饮食、运动、通勤等稳定的生活方式", capacity: 4 },
  { field: "interest", label: "兴趣爱好", hint: "长期的爱好、常玩的游戏、追的领域", capacity: 4 },
  { field: "relation", label: "家庭与关系", hint: "同住的家人、宠物等稳定关系", capacity: 3 },
  { field: "other", label: "其他", hint: "上面几栏装不下、但确实稳定的个人情况", capacity: 4 }
];

// 类型清单由后端给出，演示模式照着给一份同样的。
const demoNotebookKinds = [
  { value: "term", label: "词条" },
  { value: "fact", label: "事实" },
  { value: "preference", label: "偏好" },
  { value: "event", label: "事件" },
  { value: "todo", label: "待办" },
  { value: "person", label: "人物" }
];

// 演示模式的笔记本：机器人自己记下的东西长什么样，比一段说明更说明问题。
// 六种类型各给一条，让人一眼看出它不只是本词典。
const demoNotebook: NotebookEntry[] = [
  {
    id: "notebook-1", scope_key: "group:100200301", kind: "term", term: "带薪拉屎", aliases: ["DXLS"],
    meaning: "上班时间摸鱼，群里用来自嘲，没有恶意", example: "今天带薪拉屎半小时",
    author_name: "青禾", usage_count: 27, last_used_at: before(3), version: 2, status: "active",
    created_at: before(9000), updated_at: before(120),
    revisions: [
      { version: 2, meaning: "上班时间摸鱼，群里用来自嘲，没有恶意", note: "更新：补上「自嘲、无恶意」，之前被当成骂人", editor_name: "控制台", recorded_at: before(120) },
      { version: 1, meaning: "上班时间摸鱼", note: "新建", editor_name: "青禾", recorded_at: before(9000) }
    ]
  },
  {
    id: "notebook-2", scope_key: "group:100200301", kind: "term", term: "鸽", aliases: ["咕咕"],
    meaning: "放人鸽子、说好的事没做；本群多用于调侃谁又拖了发布",
    author_name: "星野", usage_count: 41, last_used_at: before(20), version: 1, status: "active",
    created_at: before(7200), updated_at: before(7200), revisions: []
  },
  {
    id: "notebook-3", scope_key: "group:100200418", kind: "term", term: "手冲", aliases: [],
    meaning: "手冲咖啡，这个群里只指咖啡", usage_count: 6, last_used_at: before(900),
    version: 1, status: "active", created_at: before(5400), updated_at: before(5400), revisions: []
  },
  // 全局笔记本每台机器人各一本：同一个梗在两台那里可以有不同的记法。
  {
    id: "notebook-4", scope_key: "bot:bot-onebot", kind: "term", term: "开摆", aliases: ["摆了"],
    meaning: "放弃挣扎、随它去，群里多用于自嘲进度", usage_count: 18, last_used_at: before(60),
    version: 1, status: "active", created_at: before(6000), updated_at: before(6000), revisions: []
  },
  {
    id: "notebook-5", scope_key: "bot:bot-telegram", kind: "term", term: "开摆", aliases: [],
    meaning: "这台机器人上记的是英文频道的用法：give up and chill",
    usage_count: 4, last_used_at: before(400),
    version: 1, status: "active", created_at: before(4200), updated_at: before(4200), revisions: []
  },
  // 黑话自动学习联网查证后写入的词条。
  {
    id: "notebook-auto-1", scope_key: "bot:bot-onebot", kind: "term", term: "开盒", aliases: [],
    meaning: "把别人的真实身份、住址等隐私信息扒出来公开，多带贬义", example: "小号冲浪被当场开盒了",
    note: "自动学习：群里 3 人说过 4 次，联网查证", author_user_id: "diana:slang-learning", author_name: "自动学习",
    editor_user_id: "diana:slang-learning", editor_name: "自动学习", usage_count: 2, last_used_at: before(30),
    version: 1, status: "active", created_at: before(300), updated_at: before(300), revisions: []
  },
  // 以下几条是词典升级成笔记本之后才记得下的东西：标题不会原样出现在聊天里，
  // 靠触发词命中。
  {
    id: "notebook-6", scope_key: "group:100200301", kind: "fact",
    term: "群规：晚上十点后不要连续刷屏", aliases: ["群规", "刷屏", "刷频"],
    meaning: "管理员定的，十点后有事私聊，不在群里连发",
    author_name: "青禾", usage_count: 12, last_used_at: before(240),
    version: 1, status: "active", created_at: before(5000), updated_at: before(5000), revisions: []
  },
  {
    id: "notebook-7", scope_key: "group:100200301", kind: "preference",
    term: "星野不吃香菜", aliases: ["香菜", "星野", "点菜", "聚餐"],
    meaning: "点外卖和聚餐都要记得备注去香菜，之前踩过两次",
    author_name: "控制台", usage_count: 8, last_used_at: before(1500),
    version: 1, status: "active", created_at: before(4800), updated_at: before(4800), revisions: []
  },
  {
    id: "notebook-8", scope_key: "group:100200301", kind: "todo",
    term: "给群里买周年蛋糕", aliases: ["蛋糕", "周年", "庆祝"],
    meaning: "答应了这个月底之前订好，还没订",
    author_name: "青禾", usage_count: 3, last_used_at: before(600),
    version: 1, status: "active", created_at: before(1200), updated_at: before(1200), revisions: []
  },
  {
    id: "notebook-9", scope_key: "group:100200301", kind: "event",
    term: "上次线下聚会在 7 月，去了七个人", aliases: ["聚会", "线下", "面基"],
    meaning: "在城西那家火锅，星野迟到了一小时，这事群里还在拿来调侃",
    usage_count: 5, last_used_at: before(2400),
    version: 1, status: "active", created_at: before(3600), updated_at: before(3600), revisions: []
  },
  {
    id: "notebook-10", scope_key: "bot:bot-onebot", kind: "person",
    term: "青禾是这个群的管理员", aliases: ["青禾", "管理员", "群主"],
    meaning: "日常管群规和活动，技术问题找他没用，他自己也不写代码",
    usage_count: 15, last_used_at: before(90),
    version: 1, status: "active", created_at: before(8000), updated_at: before(8000), revisions: []
  }
];

function demoNotebookScopes(): NotebookScopeSummary[] {
  const scopes = new Map<string, NotebookScopeSummary>();
  for (const entry of demoNotebook) {
    const summary = scopes.get(entry.scope_key) ?? { scope_key: entry.scope_key, active_count: 0, deleted_count: 0, updated_at: entry.updated_at };
    if (entry.status === "active") summary.active_count += 1; else summary.deleted_count += 1;
    scopes.set(entry.scope_key, summary);
  }
  return [...scopes.values()];
}

let demoLedgerSeq = 20;
const demoMemoryLedger: MemoryLedgerRecord[] = [
  {
    id: 12,
    bot_profile_id: "bot-onebot",
    session: "bot-onebot:group:100200301",
    chat_kind: "group",
    group_id: "100200301",
    stage: "dream",
    manual: false,
    status: "applied",
    trigger_reason: "会话空闲 48 分钟自动做梦",
    message_count: 34,
    participants: [
      { user_id: "100200711", sender_name: "青禾" },
      { user_id: "100200914", sender_name: "白榆" },
      { user_id: "100200777", sender_name: "小澄" }
    ],
    memory_changes: [
      {
        action: "public_wiki",
        key: "wiki.group.release_window",
        kind: "fact",
        entity: "周四灰度发版",
        topic: "发版约定",
        content: "核心研发群约定每周四晚九点做 Canary 灰度验证，周五前不推破坏性迁移",
        reason: "提炼多人共识形成的群内固定协作规则，供跨群公共检索按需召回"
      },
      {
        action: "merged",
        key: "preference.drink.coffee",
        kind: "preference",
        subject_user_id: "100200711",
        subject_name: "青禾",
        topic: "饮品偏好",
        content: "青禾习惯早上喝不加糖的冰美式，下午改喝乌龙茶",
        reason: "合并淘汰重复碎片键 pref.coffee 与 preference.afternoon_tea"
      },
      {
        action: "forgotten",
        key: "fact.job.resigned",
        kind: "fact",
        subject_user_id: "100200914",
        subject_name: "白榆",
        topic: "工作近况",
        previous_content: "白榆已经辞职去环游世界了",
        reason: "对照完整上下文确认是群友加班时的玩梗反话，本人随后已辟谣"
      },
      {
        action: "summary",
        key: "summary.2026-11-30.memory_pipeline",
        kind: "summary",
        topic: "后台记忆合并讨论",
        content: "2026-11-30 群内梳理了跨群 Token 消耗问题，决定移除主回复自动跨群历史拼接，改用做梦提纯公共词条。"
      },
      {
        action: "thread",
        key: "thread.bot-onebot:group:100200301",
        kind: "thread",
        topic: "会话进展",
        content: "正在核对 v0.9 记忆账本界面与 Canary 灰度计划。"
      }
    ],
    memory_change_count: 5,
    portrait_changes: [
      { user_id: "100200711", sender_name: "青禾", field: "routine", label: "作息", value: "常在晚十点后集中合代码", source: "inferred" }
    ],
    portrait_change_count: 1,
    style_updated: true,
    style_preview: "偏工程师节奏，短句直奔结论，常拿「开摆」「上灰度」互怼调侃，句末少用句号。",
    model: "claude-opus-5-5",
    input_tokens: 4680,
    cached_input_tokens: 2304,
    output_tokens: 612,
    total_tokens: 5292,
    duration_ms: 3420,
    summary_note: "提纯周四灰度发版群词条、合并青禾饮品重复记忆、清除白榆玩梗误记并刷新群说话风格",
    created_at: before(14)
  },
  {
    id: 11,
    bot_profile_id: "bot-onebot",
    session: "bot-onebot:group:100200301",
    chat_kind: "group",
    group_id: "100200301",
    stage: "window",
    manual: false,
    status: "applied",
    trigger_reason: "会话静默合批",
    message_count: 9,
    participants: [
      { user_id: "100200711", sender_name: "青禾" },
      { user_id: "100200914", sender_name: "白榆" }
    ],
    memory_changes: [
      {
        action: "added",
        key: "instruction.group.no_spam_night",
        kind: "instruction",
        subject_user_id: "100200711",
        subject_name: "青禾",
        topic: "群内回复约束",
        content: "青禾要求 Diana 晚上十一点后在本群回复尽量控制在两行以内"
      }
    ],
    memory_change_count: 1,
    portrait_changes: [
      { user_id: "100200711", sender_name: "青禾", field: "occupation", label: "职业", value: "后端工程师", source: "stated" }
    ],
    portrait_change_count: 1,
    mood_delta: 1,
    model: "gpt-6.1-terra",
    input_tokens: 2140,
    cached_input_tokens: 1664,
    output_tokens: 245,
    total_tokens: 2385,
    duration_ms: 1280,
    summary_note: "单次合批提取 9 条群聊：新增 1 条指令记忆、更新青禾画像",
    created_at: before(38)
  },
  {
    id: 10,
    bot_profile_id: "bot-onebot",
    session: "bot-onebot:group:100200519",
    chat_kind: "group",
    group_id: "100200519",
    stage: "window",
    manual: false,
    status: "noop",
    trigger_reason: "会话静默合批",
    message_count: 6,
    participants: [{ user_id: "100200913", sender_name: "星野" }],
    memory_changes: [],
    memory_change_count: 0,
    portrait_changes: [],
    portrait_change_count: 0,
    model: "gpt-6.1-terra",
    input_tokens: 1790,
    cached_input_tokens: 1536,
    output_tokens: 68,
    total_tokens: 1858,
    duration_ms: 820,
    summary_note: "审阅 6 条日常生图讨论，没有需要更新的长期记忆",
    created_at: before(95)
  },
  {
    id: 9,
    bot_profile_id: "bot-telegram",
    session: "bot-telegram:group:-100200620",
    chat_kind: "group",
    group_id: "-100200620",
    stage: "dream",
    manual: true,
    status: "applied",
    trigger_reason: "控制台手动触发",
    message_count: 22,
    participants: [{ user_id: "880031", sender_name: "Kana" }],
    memory_changes: [
      {
        action: "corrected",
        key: "fact.proxy.region",
        kind: "fact",
        subject_user_id: "880031",
        subject_name: "Kana",
        topic: "网络路由",
        content: "Kana 的 AI 接口分流出口固定走美西节点",
        previous_content: "Kana 的接口全部走东京节点",
        reason: "根据最新排查对话纠正旧节点记录"
      }
    ],
    memory_change_count: 1,
    portrait_changes: [
      { user_id: "880031", sender_name: "Kana", field: "timezone", label: "时区", value: "Asia/Tokyo", source: "inferred" }
    ],
    portrait_change_count: 1,
    model: "claude-sonnet-5-5",
    input_tokens: 3120,
    cached_input_tokens: 1536,
    output_tokens: 340,
    total_tokens: 3460,
    duration_ms: 2650,
    summary_note: "纠正 Kana 分流出口记忆并补齐常住时区画像",
    created_at: before(240)
  }
];

// 和服务端一致：触发的后台任务还没结束的消息也算处理中。
function demoEventHasRunningSubtask(event: AssistantEventDetail): boolean {
  return (event.subtasks ?? []).some((task) => !task.finished_at);
}

export const demoEvents: AssistantEventDetail[] = [
  { id: "demo-event-proactive-generating", at: before(0.4), kind: "group", platform: "telegram", profile_id: "bot-telegram", group_id: "-100200620", user_id: "880031", sender_name: "Kana", message_id: "demo-tg-140", text: "光顾着睡大觉了", handled: false, status: "done", outcome: "merged_into_backlog_turn", decision: "processing", reason: "已通过接话评分，正在生成回复（在跟机器人说话：是；闲聊适合度 0.53）", llm_calls: 1, input_tokens: 5353, output_tokens: 0, total_tokens: 5353 },
  { id: "demo-event-proactive-queued", at: before(0.2), kind: "group", platform: "telegram", profile_id: "bot-telegram", group_id: "-100200620", user_id: "880032", sender_name: "Rin", message_id: "demo-tg-141", text: "今天群里怎么这么安静", handled: false, status: "done", outcome: "merged_into_backlog_turn", decision: "pending", reason: "排队等接话判断：等群里安静下来，和前后几条一起判断一次要不要接话。评完这里会换成结论" },
  { id: "demo-event-qq-official", at: before(1.5), kind: "group", platform: "qq-official", profile_id: "bot-onebot", group_id: "D7A4E09C3B2F48A1965C0E7B13F2A8D4", group_name: "官方机器人测试群", user_id: "5F1C8E2A9B7D4630A1E2C3D4B5F60718", sender_name: "小满", message_id: "ROBOT1.0_demoXq7Lm2Pz9Rt4Vw8Yb3Nc6Kd1Fg5Hj0Ss.eUoIaQwErTyUiOpAsDfGhJkLzXcVbNm_demoMessageIdFromQQOfficialGateway", text: "@Diana 官方机器人这边也能用吗", reply: "能用的，私聊还会边生成边显示～", handled: true, status: "replied", outcome: "replied", decision: "replied", reason: "群消息显式提及了机器人", duration_ms: 2100, llm_calls: 1, tool_calls: 0, input_tokens: 1820, output_tokens: 96, total_tokens: 1916, reply_models: ["gpt-6.1-terra"], outbound_message_id: "ROBOT1.0_demoOutboundAb12Cd34Ef56Gh78Ij90Kl12Mn34Op56Qr78St90Uv12Wx34Yz56_demoOutboundMessageId!!,ROBOT1.0_demoOutboundZz98Yy76Xx54Ww32Vv10Uu98Tt76Ss54Rr32Qq10Pp98Oo76_demoSecondOutboundId!!" },
  // 主回复已经发出、触发的后台脚本还在跑：这条也算「处理中」，后台任务能展开调试记录。
  { id: "demo-event-background-job", subtasks: [{ task_id: "job-100200a1", kind: "background_job", name: "后台脚本：等 arith20 消融跑完", phase: "running", started_at: before(2.5), updated_at: before(2.5), progress: ["第 1 次调用 bash：step 6/20 acc=0.68（演示）", "第 2 次调用 bash：sleep 20", "第 3 次调用 bash：step 12/20 acc=0.71（演示）"] }, { task_id: "task-100200b2", kind: "background_agent", name: "后台任务：整理消融结果成表格", phase: "completed", started_at: before(2.45), updated_at: before(1.2), finished_at: before(1.2), tokens: 18420, progress: ["读了 arith20 和 tok16 两份结果，列好对比维度（演示）", "按题目逐题对齐，标出作答但算错的 3 题（演示）", "表格写进工作区 report/ablation.md（演示）"] }], at: before(2.6), kind: "group", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200301", user_id: "100200711", sender_name: "青禾", message_id: "demo-7330", text: "@Diana 消融实验跑完了告诉我", reply: "跑起来啦，挂了个后台脚本盯着，跑完自动回报。", handled: true, status: "replied", outcome: "replied", decision: "replied", reason: "群消息显式提及了机器人", duration_ms: 22800, llm_calls: 3, tool_calls: 2, input_tokens: 21500, output_tokens: 410, total_tokens: 21910, reply_models: ["gpt-6.2-sol"], delivery_stage: "echo_persisted", outbound_message_id: "demo-out-7330", self_echo_at: before(2.4) },
  { id: "demo-event-1", subtasks: [{ task_id: "demo-research-1", kind: "subtask", name: "子任务调研", phase: "completed", detail: "核实今天的发布变更（演示）", started_at: before(1.986), updated_at: before(1.959), finished_at: before(1.959) }], at: before(2), kind: "group", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200301", user_id: "100200711", sender_name: "青禾", message_id: "demo-7319", text: "@Diana 帮我总结一下今天的发布变更", reply: "今天的更新重点是事件原因审计、仓库动态订阅和多通道会话隔离。引用消息同时 @机器人时也会正确进入主 Agent。", handled: true, status: "replied", outcome: "replied", decision: "replied", reason: "群消息显式提及了机器人", duration_ms: 6800, llm_calls: 2, tool_calls: 1, input_tokens: 2470, output_tokens: 376, total_tokens: 2846, reply_models: ["gpt-6.2-sol"], models: [{ model: "gpt-6.1-terra", provider: "openai_compatible", calls: 1 }, { model: "gpt-6.2-sol", provider: "openai_compatible", calls: 1 }], delivery_stage: "echo_persisted", outbound_message_id: "demo-out-7319", self_echo_at: before(1) },
  { id: "demo-event-2", at: before(9), kind: "group", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200418", user_id: "100200812", sender_name: "栖迟", message_id: "demo-7298", text: "[图片]", handled: false, status: "ignored", outcome: "bot_message_ignored", decision: "not_replied", reason: "识别为其他机器人发送的自动消息；“识别机器人后不回复”已启用，因此未启动视觉模型和主 Agent。", duration_ms: 42, llm_calls: 0, input_tokens: 0, output_tokens: 0, total_tokens: 0 },
  { id: "demo-event-image-cache", at: before(12), kind: "group", platform: "telegram", profile_id: "bot-telegram", group_id: "-100200620", user_id: "880031", sender_name: "Kana", message_id: "demo-tg-131", text: "分流出口，指 ai 服务代理到 us（", handled: false, status: "ignored", outcome: "ignored", decision: "not_replied", reason: "规则触发：基础概率 15%，本条 14%（对此人回复疲劳 0.05 ×0.96），命中=false，未调用接话评分", duration_ms: 3000, llm_calls: 1, input_tokens: 1594, output_tokens: 739, total_tokens: 2333, cached_input_tokens: 448, models: [{ model: "gpt-6.1-terra", provider: "openai_compatible", calls: 1 }], purposes: [{ purpose: "image_description_cache", calls: 1, input_tokens: 1594, cached_input_tokens: 448, total_tokens: 2333 }] },
  { id: "demo-event-3", at: before(18), kind: "private", platform: "telegram", profile_id: "bot-telegram", user_id: "880024", sender_name: "Demo User", message_id: "demo-tg-114", text: "Zeabur 最近有什么产品更新？", edited: true, edit_time: before(15), reply: "我检索了官方更新渠道，并按发布时间整理了近期变化；真实服务会在回答中保留来源链接。", handled: true, status: "replied", outcome: "replied", decision: "replied", reason: "此机器人已启用私聊；问题包含时效性要求，Agent 先调用内置联网搜索再组织答案。", duration_ms: 8200, llm_calls: 2, input_tokens: 2844, output_tokens: 387, total_tokens: 3231, reply_models: ["claude-sonnet-5-5"], models: [{ model: "claude-sonnet-5-5", provider: "anthropic", calls: 2 }], delivery_stage: "acknowledged", outbound_message_id: "demo-tg-out-114" },
  { id: "demo-event-4", subtasks: [{ task_id: "demo-image-1", kind: "image", name: "图片生成", phase: "completed", detail: "雨夜城市里的复古电车（演示）", started_at: before(31.3), finished_at: before(31), updated_at: before(31) }], at: before(31), kind: "group", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200519", user_id: "100200913", sender_name: "星野", message_id: "demo-7220", text: "画一张雨夜城市里的复古电车", reply: "图片已生成并发送。事件明细默认显示缩略图，点击后查看原图。", handled: true, status: "replied", outcome: "image_generated", decision: "replied", reason: "命中群触发词并识别为明确的图片生成请求；调用独立生图模型。", duration_ms: 18400, llm_calls: 1, input_tokens: 1410, output_tokens: 262, total_tokens: 1672, delivery_stage: "echo_missing", outbound_message_id: "demo-out-7220", delivery_error: "接入端返回了消息 ID demo-out-7220，但 2m0s 内没有收到 QQ 回推" },
  { id: "demo-event-image-failed", subtasks: [{ task_id: "demo-image-2", kind: "image", name: "图片编辑", phase: "failed", detail: "把头像改成赛博朋克风（演示）", error: "图片接口的安全审核拒绝了这次请求", started_at: before(60.2), finished_at: before(60), updated_at: before(60) }], at: before(60), kind: "group", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200519", user_id: "100200913", sender_name: "星野", message_id: "demo-7201", text: "把我头像改成赛博朋克风", reply: "收到，这就改～", handled: true, status: "replied", outcome: "replied", decision: "replied", reason: "识别为明确的图片编辑请求；后台图片任务失败，已在群里说明原因和处理建议。", duration_ms: 2600, llm_calls: 1, input_tokens: 1320, output_tokens: 48, total_tokens: 1368 },
  { id: "demo-event-quote-7240", at: before(40), kind: "group", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200301", user_id: "100200711", sender_name: "青禾", message_id: "demo-7240", text: "那 Zeabur 自己的控制台也是这个路子吗", quote: { message_id: "demo-out-7166", user_id: "1002009006", sender_name: "Diana", text: "如果是在说产品界面，通常指偏开发者工具的克制布局：高信息密度、明确状态和较少装饰。" }, handled: false, status: "done", outcome: "not_replied", decision: "not_replied", reason: "引用的是机器人的回复，但只是在和其他群友讨论，主动回复判断认为不必插话。", duration_ms: 1200 },
  // 撤回机器人回复的通知：控制台会把它合进 demo-event-5，不单独占一行。
  { id: "demo-event-recall-7167", at: before(45), kind: "notice", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200301", user_id: "1002009006", sender_name: "Diana", message_id: "demo-out-7167", sub_type: "group_recall", original_time: before(47), operator_id: "100200914", operator_name: "白榆", operator_role: "group_admin", text: "", handled: false, status: "done", outcome: "notice_group_recall", decision: "notice", reason: "已记录平台通知" },
  { id: "demo-event-5", at: before(47), kind: "group", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200301", user_id: "100200914", sender_name: "白榆", message_id: "demo-7166", text: "Zeabur 风味是什么", reply: "如果是在说产品界面，通常指偏开发者工具的克制布局：高信息密度、明确状态和较少装饰。", handled: true, status: "replied", outcome: "proactive_replied", decision: "replied", reason: "短句虽未显式 @机器人，但包含可回答的产品语境问题；主动回复判断认为应该参与。", duration_ms: 4900, llm_calls: 2, input_tokens: 1671, output_tokens: 237, total_tokens: 1908, reply_models: ["gpt-6.1-terra"], models: [{ model: "gpt-6.1-terra", provider: "openai_compatible", calls: 1 }, { model: "gpt-6.1-terra", provider: "openai_compatible", calls: 1 }], delivery_stage: "echo_persisted", outbound_message_id: "demo-out-7166,demo-out-7167", delivery: { messages: 2, images: 1, media: [{ kind: "image", label: "表情包：懂了" }] }, recalls: [{ message_id: "demo-out-7167", at: before(45), operator_id: "100200914", operator_name: "白榆", operator_role: "group_admin" }] },
  { id: "demo-event-err-1", at: before(84), kind: "group", platform: "onebot-v11", profile_id: "bot-onebot", group_id: "100200301", user_id: "100200711", sender_name: "青禾", message_id: "demo-7150", text: "@Diana 帮我跑一遍最近的仓库巡检摘要", handled: false, status: "done", outcome: "processing_error", decision: "error", reason: "消息处理失败：上游网关超时 504 Gateway Timeout（模拟数据）", error: "upstream request timed out: 504 Gateway Timeout（模拟数据）", duration_ms: 15200 }
];

const trace: AppLogEntry[] = [
  { id: "trace-job-agent-model", kind: "debug", level: "info", action: "debug_trace", message: "模型请求完成", created_at: before(1.3), metadata: { subtask_id: "task-100200b2", phase: "model_request", purpose: "scheduled_query", model: "gpt-6.2-sol", provider: "openai_compatible", duration_ms: 4200, request: { messages: [{ role: "system", content: "【后台任务子会话】你在后台独立执行主会话交办的长任务。（演示）" }, { role: "user", content: "【后台任务】\n目标：整理消融结果成表格\n这是第 3 轮。（演示）" }] }, response: { text: "【完成】表格已写进 report/ablation.md（演示）" }, usage: { input_tokens: 6120, output_tokens: 180, total_tokens: 6300 } } },
  { id: "trace-job-start", kind: "debug", level: "info", action: "debug_trace", message: "后台脚本开始", created_at: before(2.5), metadata: { subtask_id: "job-100200a1", phase: "background_job_started", tool: "codemode", tool_input: { title: "等 arith20 消融跑完", code: "while (true) {\n  const r = await tools.command({ cmd: \"tail -n 3 run.log\" });\n  if (r.output.includes(\"DONE\")) return r.output;\n  await sleep(60000);\n}" } } },
  { id: "trace-job-tool-1", kind: "debug", level: "info", action: "debug_trace", message: "Agent 调用链更新", created_at: before(1.5), metadata: { subtask_id: "job-100200a1", phase: "agent_tool_completed", trace_id: "bg-job-job-100200a1", tool: "command", duration_ms: 120, tool_input: { cmd: "tail -n 3 run.log" }, tool_output: "step 12/20 acc=0.71（演示）" } },
  { id: "trace-image-model", kind: "debug", level: "info", action: "debug_trace", message: "图片模型请求完成", created_at: before(31), metadata: { subtask_id: "demo-image-1", phase: "model_request", purpose: "image_generate", model: "gpt-image-2.6-sunburst", duration_ms: 18000, request: { prompt: "雨夜城市里的复古电车", size: "1024x1024", n: 1 }, response: { image_count: 1 } } },
  { id: "trace-subtask-model", kind: "debug", level: "info", action: "debug_trace", message: "子任务模型请求", created_at: before(1.975), metadata: { subtask_id: "demo-research-1", phase: "model_request", purpose: "subtask", duration_ms: 640, request: { messages: [{ role: "user", content: "核实今天的发布变更（演示）" }] }, response: { text: "先查询发布说明。（演示）" } } },
  { id: "trace-subtask-search", kind: "debug", level: "info", action: "debug_trace", message: "子任务搜索完成", created_at: before(1.96), metadata: { subtask_id: "demo-research-1", phase: "agent_tool_completed", tool: "web_search", duration_ms: 920, tool_input: { query: "Diana 发布说明（演示）" }, tool_output: "已找到发布说明与官方文档。（演示数据）", tool_metadata: { status: "ok", stop_reason: "sufficient_evidence", providers: [{ provider: "tavily", type: "api", status: "attempted", outcome: "success", attempts: 1 }, { provider: "searxng", type: "web", status: "attempted", outcome: "timeout", attempts: 1 }, { provider: "duckduckgo", type: "web", status: "not_executed", attempts: 0 }], attempts: [{ provider: "searxng", query_hash: "demo-a", status: "timeout", error_code: "timeout", duration_ms: 4000 }, { provider: "tavily", query_hash: "demo-a", status: "success", result_count: 6, duration_ms: 860 }] } } },
  { id: "trace-image-failed-model", kind: "debug", level: "error", action: "debug_trace", message: "图片模型请求失败", created_at: before(60), metadata: { subtask_id: "demo-image-2", phase: "model_request", purpose: "image_generate", provider: "openai_compatible", model: "gpt-image-2.6-sunburst", duration_ms: 2100, request: { prompt: "把头像改成赛博朋克风", size: "1024x1024", n: 1 }, error: "llm: openai-compatible request failed: 400 Bad Request: code=moderation_blocked（演示）" } },
  { id: "trace-image-failed", kind: "debug", level: "error", action: "debug_trace", message: "图片任务失败", created_at: before(60), metadata: { subtask_id: "demo-image-2", phase: "image_task_failed", purpose: "图片编辑", category: "content_policy", reason: "图片接口的安全审核拒绝了这次请求（不代表已经确认请求违规）", advice: "换个说法、去掉可能被误判的描述后再试。", provider_label: "openai_compatible · 演示图片模型", notice: "图片编辑失败：图片接口的安全审核拒绝了这次请求（不代表已经确认请求违规）。\n处理建议：换个说法、去掉可能被误判的描述后再试。", notice_sent: true, error: "openai_compatible · 演示图片模型 调用失败：llm: openai-compatible request failed: 400 Bad Request: code=moderation_blocked（演示）" } },
  { id: "trace-1", kind: "debug", level: "info", action: "agent_trace", message: "模型请求", created_at: before(1.989), metadata: { phase: "model_request", purpose: "intent", provider: "openai_compatible", model: "gpt-6.1-terra", duration_ms: 640, usage: { total_tokens: 430 }, request: { messages: [{ role: "system", content: "判断消息是否明确指向机器人" }, { role: "user", content: "@Diana 帮我总结一下今天的发布变更" }] }, response: { directed_at_bot: true, answerable: true, confidence: 0.99 } } },
  { id: "trace-2", kind: "debug", level: "info", action: "agent_trace", message: "Agent 启动", created_at: before(1.988), metadata: { phase: "agent_started", model: "gpt-6.2-sol", available_tools: ["repository_history", "web_search", "memory_search", "message_send"] } },
  { id: "trace-3", kind: "debug", level: "info", action: "agent_trace", message: "仓库工具完成", created_at: before(1.955), metadata: { phase: "agent_tool_completed", tool: "repository_history", duration_ms: 920, tool_input: { repository: "SuInk/Diana", range: "today" }, tool_output: "读取到 6 条提交和 1 个 Release（模拟数据）" } },
  {
    id: "trace-reply", kind: "debug", level: "info", action: "agent_trace", message: "主对话回复", created_at: before(1.9),
    metadata: {
      phase: "model_request", purpose: "reply", provider: "openai_compatible", model: "gpt-6.2-sol", duration_ms: 3180, ttft_ms: 680,
      request: {
        messages: [
          { role: "system", content: "你是 Diana，用简短的中文总结发布变更。" },
          { role: "user", content: "青禾 (m_demo1) 帮我总结一下今天的发布变更" }
        ],
        temperature: 0.6, max_output_tokens: 1024
      },
      response: { text: '<react emoji="76"/><quote id="m_demo1">今天的更新重点是事件原因审计、仓库动态订阅和多通道会话隔离。</quote>' },
      usage: { input_tokens: 2110, output_tokens: 306, total_tokens: 2416 }
    }
  },
  {
    id: "trace-delivery", kind: "debug", level: "info", action: "debug_trace", message: "回复时间线", created_at: before(1.886),
    metadata: { phase: "reply_timeline", stages: { reply_decided_ms: 640, agent_started_ms: 710, reply_request_started_ms: 2820,
      reply_first_token_ms: 3500, agent_done_ms: 6000, audit_started_ms: 6020, audit_done_ms: 6320, first_sent_ms: 6800 } }
  },
  { id: "trace-4", kind: "debug", level: "info", action: "agent_trace", message: "Agent 完成", created_at: before(1.89), metadata: { phase: "agent_completed", finish_reason: "stop", duration_ms: 6800 } }
];

// 后端列表接口不下发超大的模型请求（见 webui compactTraceSteps），只留字节数，点开再按步取。
// 演示里让主回复那一步走这条路，好看出按需加载的样子。
const demoOmittedRequests: Record<string, number> = { "trace-reply": 68_213 };

function compactDemoTraceStep(step: AppLogEntry): AppLogEntry {
  const bytes = demoOmittedRequests[step.id];
  if (!bytes || !step.metadata?.request) return step;
  const { request: _request, ...metadata } = step.metadata;
  return { ...step, metadata: { ...metadata, request_omitted_bytes: bytes } };
}

export const demoStats: StatsSnapshot = {
  started_at: before(3 * 24 * 60 + 8 * 60), uptime_seconds: 288_000, total_events: 12_486, handled_events: 3_218, error_events: 9,
  today_events: 1284, today_handled: 318, today_errors: 0, by_kind: { group: 1108, private: 176 },
  avg_reply_ms: 5820, last_event_at: demoEvents[0].at,
  bot: { running: true, connected: true, self_id: "100000001", active_workers: 2, plugins_enabled: 7, plugins_total: 8 },
  server: {
    collected_at: before(0), os: "linux", arch: "amd64", process_id: 4242, cpu_cores: 4,
    process_cpu_percent: 1.8, process_memory_bytes: 186 * 1024 * 1024, process_storage_bytes: 412 * 1024 * 1024,
    process_memory_peak_bytes: 263 * 1024 * 1024, process_memory_peak_at: before(7 * 60 + 12),
    process_memory_avg_bytes: 174 * 1024 * 1024, process_memory_since: before(24 * 60)
  },
  by_profile: {
    "bot-onebot": {
      total_events: 9_642, handled_events: 2_480, error_events: 7,
      today_events: 968, today_handled: 241, today_errors: 0, by_kind: { group: 862, private: 106 }, avg_reply_ms: 5_240, last_event_at: demoEvents[0].at
    },
    "bot-telegram": {
      total_events: 2_844, handled_events: 738, error_events: 2,
      today_events: 316, today_handled: 77, today_errors: 0, by_kind: { group: 246, private: 70 }, avg_reply_ms: 7_480, last_event_at: demoEvents[0].at
    }
  }
};

export const demoStatus: BotStatus = {
  running: true,
  channel: { profile_id: "bot-onebot", platform: "onebot-v11", name: "Diana OneBot（演示）", connected: true, endpoint: "ws://127.0.0.1:18080/onebot/v11/ws", self_id: "100000001", updated_at: before(1) },
  channels: [
    { profile_id: "bot-onebot", platform: "onebot-v11", name: "Diana OneBot（演示）", connected: true, endpoint: "ws://127.0.0.1:18080/onebot/v11/ws", self_id: "100000001", updated_at: before(1) },
    { profile_id: "bot-telegram", platform: "telegram", name: "Diana Telegram（演示）", connected: true, endpoint: "https://api.telegram.org", self_id: "@diana_demo_bot", updated_at: before(1) },
    { profile_id: "bot-local", platform: "local", name: "小助手（内置·演示）", connected: true, account_status_known: true, account_online: true, account_good: true, account_status_message: "内置机器人，只在 Diana 里", endpoint: "", self_id: "local-bot-local", updated_at: before(1) }
  ],
  plugins, recent_events: demoEvents, active_workers: 2,
  llm_concurrency: {
    active: 3, peak: 9,
    models: [
      { provider: "openai_compatible", model: "gpt-6.1-terra", active: 2, started_at: before(0.2) },
      { provider: "anthropic", model: "claude-sonnet-5-5", active: 1, started_at: before(0.6) }
    ]
  },
  llm_usage: {
    today: { calls: 412, input_tokens: 1_284_600, output_tokens: 96_420, cached_input_tokens: 742_180, total_tokens: 1_381_020, missing_usage_calls: 0, failed_calls: 6 },
    session: { calls: 1_486, input_tokens: 4_612_880, output_tokens: 338_940, cached_input_tokens: 2_604_310, total_tokens: 4_951_820, missing_usage_calls: 3, failed_calls: 21 }
  },
  updated_at: before(1)
};

if (demoStatus.llm_usage) {
  demoStatus.llm_usage.today.breakdown = demoUsageBreakdown(demoStatus.llm_usage.today);
  demoStatus.llm_usage.session.breakdown = demoUsageBreakdown(demoStatus.llm_usage.session);
}

let tasks: AssistantTask[] = [
  { id: "task-reminder-01", kind: "reminder", platform: "onebot-v11", owner_id: "100200301", user_id: "100200301", message: "15:30 提醒提交周报", status: "active", trigger_at: after(70), created_at: before(20), consumes_quota: true },
  { id: "task-trigger-05", kind: "event_trigger", platform: "onebot-v11", owner_id: "100200301", group_id: "100200301", user_id: "100200301", message: "该交周报了，别忘啦", status: "active", trigger_at: "0001-01-01T00:00:00Z", trigger: "群 100200301 里，100200488 说话时，发提醒，触发一次", trigger_action: "message", trigger_fire_count: 0, trigger_expires_at: after(60 * 24 * 7), created_at: before(45), consumes_quota: true },
  { id: "task-schedule-02", kind: "schedule", platform: "telegram", owner_id: "880024", user_id: "880024", message: "每天整理 AI 行业资讯并附来源", status: "active", trigger_at: after(180), interval_seconds: 86400, last_run_at: before(1260), created_at: before(4800), consumes_quota: true },
  { id: "task-schedule-06", kind: "schedule", platform: "onebot-v11", owner_id: "100200301", group_id: "100200301", user_id: "100200301", message: "轮到黑方时从合法着法里选一步走，不在群里播报", status: "active", trigger_at: after(1), interval_seconds: 60, last_run_at: before(0), check_command: "curl -sf https://xiangqi.example.com/api/v1/rooms/demo | jq -e '.turn == \"b\"'", created_at: before(95), consumes_quota: true },
  { id: "task-schedule-07", kind: "schedule", platform: "onebot-v11", owner_id: "100200301", group_id: "100200301", user_id: "100200301", message: "巡检棋局，轮到红方时落子", status: "paused", trigger_at: after(1), interval_seconds: 60, last_run_at: before(40), last_error: "前置检查命令退出码 22：curl: (22) The requested URL returned error: 401", consecutive_failures: 5, paused_at: before(40), pause_reason: "连续 5 次鉴权失败，修好凭证后恢复", check_command: "curl -sf https://xiangqi.example.com/api/v1/rooms/demo2 | jq -e '.turn == \"r\"'", created_at: before(300), consumes_quota: true },
  { id: "task-repo-03", kind: "repository_watch", profile_id: "bot-onebot", platform: "onebot-v11", owner_id: "", group_id: "100200301", message: "Diana 仓库动态", status: "active", trigger_at: after(1), interval_seconds: 60, last_run_at: before(1), repository: "SuInk/Diana", repository_branch: "main", watch_commits: true, watch_pull_requests: true, watch_releases: true, watch_stars: true, last_commit_sha: "26ebc1bed07e9e5b", last_release_tag: "v0.8.6", last_star_count: 128, created_at: before(3800), consumes_quota: true },
  { id: "task-repo-04", kind: "repository_watch", profile_id: "bot-onebot", platform: "onebot-v11", owner_id: "", group_id: "100200418", message: "内部项目动态", status: "active", trigger_at: after(5), interval_seconds: 300, last_run_at: before(4), repository: "acme/secret-lab", repository_branch: "main", repository_display_name: "实验室项目", repository_private: true, repository_masked: true, watch_commits: true, watch_pull_requests: true, watch_releases: false, watch_stars: false, created_at: before(900), consumes_quota: true },
  { id: "task-rss-04", kind: "rss_watch", platform: "telegram", profile_id: "bot-telegram", owner_id: "", user_id: "880024", message: "Diana Release Feed", status: "active", trigger_at: after(4), interval_seconds: 300, last_run_at: before(4), feed_url: "https://github.com/SuInk/Diana/releases.atom", feed_source: "rss", feed_sources: [{ feed_url: "https://github.com/SuInk/Diana/releases.atom", source: "rss", name: "Diana Release Feed" }], feed_rule_mode: "llm", feed_judge_prompt: "仅在稳定版发布时提醒并总结更新点", feed_reply_prompt: "翻译成中文", feed_media_mode: "video_audio", feed_media_failure: "text", last_feed_item_id: "tag:github.com,2008:Repository/", created_at: before(2200), consumes_quota: true },
  { id: "task-rss-05", kind: "rss_watch", platform: "onebot-v11", profile_id: "bot-onebot", owner_id: "", group_id: "100200301", user_id: "", message: "Hacker News 首页", status: "active", trigger_at: after(9), interval_seconds: 900, last_run_at: before(6), feed_url: "https://hnrss.org/frontpage", feed_source: "rss", feed_sources: [{ feed_url: "https://hnrss.org/frontpage", source: "rss", name: "Hacker News: Front Page" }], feed_rule_mode: "llm", feed_judge_prompt: "只要 AI、编程工具和硬件相关的热门帖子", feed_delivery: "pool", feed_topic_pool_size: 7, feed_media_mode: "text", feed_media_failure: "text", created_at: before(900), consumes_quota: true }
];

// 与后端 SupportedPlatforms 注册表保持一致：配置向导和机器人页的平台下拉都
// 按它渲染，少一个平台，演示站就看不到那一套接入表单。
const platforms: BotPlatform[] = [
  { id: "onebot-v11", name: "OneBot v11", protocol: "onebot-v11", category: "onebot_v11", category_label: "OneBot v11", description: "OneBot v11 正向 WebSocket、反向 WebSocket 和 HTTP 接入", inbound: "reverse_ws" },
  { id: "telegram", name: "Telegram Bot", protocol: "telegram-bot-api", category: "telegram", category_label: "Telegram", description: "通过 Telegram Bot API 长轮询接入。", inbound: "outbound", rich_text: true },
  { id: "qq-official", name: "QQ 官方机器人", protocol: "qq-official-gateway-ws", category: "qq_official", category_label: "QQ 官方机器人", description: "QQ 开放平台 WebSocket 网关，出站长连接，不需要公网地址", inbound: "outbound", rich_text: true },
  { id: "weixin", name: "微信", protocol: "weixin-ilink-longpoll", category: "weixin", category_label: "微信", description: "腾讯 iLink Bot 扫码登录，长轮询收发私聊，不需要公网地址", inbound: "outbound", untested: true },
  { id: "local", name: "内置机器人", protocol: "diana-local", category: "local", category_label: "内置", description: "只在 Diana 里：不接任何聊天平台，不用填连接，在控制台聊天页私聊、打电话，也能拉进本地群一起讨论", inbound: "outbound", rich_text: true },
  { id: "imessage", name: "iMessage", protocol: "bluebubbles", category: "imessage", category_label: "iMessage", description: "通过 Mac 上的 BlueBubbles Server 收发，webhook 回调需要 Mac 能访问到本机", inbound: "callback", callback_path: "/api/channels/imessage/callback", untested: true },
  { id: "onebot-v11-ext", name: "OneBot v11 扩展", protocol: "onebot-v11-ext", category: "onebot_v11_ext", category_label: "OneBot v11 扩展", description: "OneBot v11 外部桥接扩展，复用 WS/HTTP 传输，支持可选 external_user_id / external_group_id 展示", inbound: "reverse_ws" }
];

type DemoIssueDraft = {
  id: string; platform: string; profile_id: string; group_id: string; repository: string;
  requester_id: string; requester_name: string; input: { title: string; body: string; labels: string[] };
  status: string; created_at: string; updated_at: string; expires_at: string; confirmation_code?: string;
};

// 待审批草稿 7 天过期；第二条已经过期，可以在后台还原、修改、提交或删除。
const issueDrafts: DemoIssueDraft[] = [{
  id: "draft-demo-01", platform: "onebot-v11", profile_id: "bot-main", group_id: "100200301",
  repository: "SuInk/Diana", requester_id: "100200711", requester_name: "青禾",
  input: { title: "事件图片改为页面内放大", body: "点击事件中的图片时，在当前页面打开查看器，不再跳转到新标签页。", labels: ["enhancement", "webui"] },
  status: "pending", created_at: before(16), updated_at: before(16), expires_at: before(-7 * 24 * 60 + 16)
}, {
  id: "draft-demo-02", platform: "onebot-v11", profile_id: "bot-main", group_id: "100200418",
  repository: "SuInk/Diana", requester_id: "100200842", requester_name: "岸芷",
  input: { title: "群公告支持定时发送", body: "希望能预约时间再发群公告，避免半夜打扰。", labels: ["enhancement"] },
  status: "pending", created_at: before(9 * 24 * 60), updated_at: before(9 * 24 * 60), expires_at: before(2 * 24 * 60)
}];

const dependencies: ResolverDependency[] = [
  { name: "ffmpeg", purpose: "媒体转码与时长检测", available: true, version: "7.1", path: "/usr/local/bin/ffmpeg", installable: true, installer: "系统包管理器" },
  { name: "yt-dlp", purpose: "视频地址解析", available: true, version: "2026.08.10", path: "/usr/local/bin/yt-dlp", installable: true, installer: "pipx" }
];

// 演示里故意让浏览器缺席：这一格就是要给人看「插件开着但其实跑不起来」长什么样。
const browserDependencies: ResolverDependency[] = [
  {
    name: "browser-renderer",
    purpose: "网页渲染：使用系统 Chromium / Google Chrome",
    available: false,
    detail: "没有找到 Chromium / Google Chrome",
    installable: true,
    installer: "系统包管理器"
  },
  { name: "cjk-font", purpose: "中文字体：词云与中文截图", available: false, detail: "没有找到能画中文的字体文件", installable: true, installer: "Diana 下载 Noto Sans CJK SC（约 16 MiB）" }
];

const updateStatus: UpdateStatus = { root: "/opt/diana", head_commit: "26ebc1bed07e9e5b", head_subject: "真实 WebUI Pages 演示", dirty: false, update_available: true, restart_required: false, download_ready: false, last_fetched_at: before(4) };
let updatePolicy = { channel: "release", auto_download: true, auto_install: false, docker_auto_install: false, github_mirror: "direct" };
let demoUpdateTokenConfigured = false;

// 「LLM 调用」页签的模拟记录：够翻两页，夹着几次失败。
function demoLLMCallLogs(): AppLogEntry[] {
  const purposes = ["reply", "proactive_reply_router", "memory_extract", "reply", "proactive_reply_router"];
  const models = ["gpt-6.2-sol", "gpt-6.1-terra", "gpt-6.1-terra"];
  return Array.from({ length: 160 }, (_, index) => {
    const failed = index % 23 === 4;
    const model = models[index % models.length];
    const purpose = purposes[index % purposes.length];
    const input = 4_000 + ((index * 7919) % 30_000);
    const output = 80 + ((index * 131) % 900);
    const base = { id: `llm-call-${String(index).padStart(3, "0")}`, actor: "qq:100200711", actor_name: "青禾", group_id: "100200301", group_name: "周末摸鱼群", target: String(272291 - index), created_at: before(1 + index * 2) };
    if (failed) {
      return { ...base, kind: "error", level: "error", action: "llm_call_failed", message: `模型「${model}」调用失败`, detail: "429 Too Many Requests: rate limit exceeded（模拟数据）", metadata: { group_id: "100200301", provider: "openai_compatible", model, purpose, duration_ms: 1_200 + index * 3, recovered: index % 2 === 0 } } as AppLogEntry;
    }
    return { ...base, kind: "operation", level: "info", action: "llm_usage", message: "LLM 调用用量已记录", metadata: { group_id: "100200301", provider: "openai_compatible", model, purpose, input_tokens: input, output_tokens: output, cached_input_tokens: Math.floor(input * 0.6), total_tokens: input + output, duration_ms: 1_800 + output * 9, ttft_ms: 900 + (index % 7) * 110 } } as AppLogEntry;
  });
}

const logs: AppLogEntry[] = [
  { id: "log-0", kind: "operation", level: "info", action: "llm_usage", message: "LLM 调用用量已记录", actor: "qq:100200711", actor_name: "青禾", actor_card: "青禾｜周末摸鱼", group_id: "100200301", group_name: "周末摸鱼群", target: "272291", metadata: { group_id: "100200301", message_id: "272291" }, created_at: before(1) },
  { id: "log-0b", kind: "operation", level: "info", action: "proactive_reply_route", message: "模型已完成接话评分", actor: "qq:100200712", actor_name: "阿树", group_id: "100200418", target: "272292", metadata: { group_id: "100200418" }, created_at: before(1) },
  { id: "log-1", kind: "operation", level: "info", action: "message_reply", message: "群聊消息已回复并收到发送回显", actor: "bot-onebot", target: "group:100200301", created_at: before(2) },
  { id: "log-2", kind: "operation", level: "info", action: "repository_watch", message: "仓库检查完成，未发现新 Commit 或 Release", actor: "scheduler", target: "SuInk/Diana", created_at: before(4) },
  { id: "log-3", kind: "operation", level: "info", action: "memory_compress", message: "已更新群聊压缩摘要与长期事实索引", actor: "memory", target: "group:100200418", created_at: before(16) }
];

// 响应耗时的演示数据：长尾明显（P99 远高于 P50），1 小时比前一段略慢、7 天比前一段快，
// 好让趋势的红绿两种状态都看得到。有一条没有流式调用、一条是升级前的老记录，缺的阶段就缺着。
// 群聊的作息：工作日午休和晚上热闹、凌晨几乎没人，周末整体往后挪、下午也有人。
// 用确定的公式生成，不用随机数：演示页每次打开格子都应该长一样。选了某个群时按群号
// 缩小并错开一点，看得出切换生效了。
function demoActivity(groupID: string) {
  const until = new Date();
  const scale = groupID ? 0.25 + (Number(groupID.slice(-2)) % 4) * 0.1 : 1;
  const weekdayCurve = [2, 1, 0, 0, 0, 0, 1, 4, 9, 12, 14, 18, 26, 20, 13, 12, 14, 16, 19, 24, 31, 36, 28, 12];
  const weekendCurve = [9, 5, 2, 1, 0, 0, 0, 1, 3, 6, 11, 17, 21, 22, 23, 22, 20, 21, 24, 29, 34, 37, 33, 20];
  const window = (id: "7d" | "28d" | "84d", weeks: number) => {
    const cells = Array.from({ length: 7 }, (_, day) =>
      Array.from({ length: 24 }, (_, hour) => {
        const base = (day >= 5 ? weekendCurve : weekdayCurve)[(hour + (groupID ? 1 : 0)) % 24];
        const wobble = ((day * 7 + hour * 3) % 5) - 2;
        return Math.max(0, Math.round((base + (base > 0 ? wobble : 0)) * weeks * scale));
      })
    );
    return {
      id,
      weeks,
      since: new Date(until.getTime() - weeks * 7 * 86_400_000).toISOString(),
      total: cells.flat().reduce((sum, value) => sum + value, 0),
      cells,
      first_event_at: new Date(until.getTime() - weeks * 7 * 86_400_000 + 900_000).toISOString()
    };
  };
  // 日历：实例装上约 200 天，周末更热闹，偶尔有几天没人说话。
  const pad = (value: number) => String(value).padStart(2, "0");
  const dateKey = (date: Date) => `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`;
  const days: { date: string; count: number }[] = [];
  const token_days: { date: string; count: number }[] = [];
  for (let offset = 200; offset >= 0; offset--) {
    const date = new Date(until.getFullYear(), until.getMonth(), until.getDate() - offset);
    const weekend = date.getDay() === 0 || date.getDay() === 6;
    const wave = (offset * 37) % 11;
    if (wave === 3) continue;
    const count = Math.round((weekend ? 420 : 260) * (0.4 + wave / 10) * (1 - offset / 400) * scale);
    const key = dateKey(date);
    if (count > 0) {
      days.push({ date: key, count });
      const tokens = Math.round(count * (1_180 + ((offset * 19) % 7) * 140));
      token_days.push({ date: key, count: tokens });
    }
  }
  return {
    until: until.toISOString(),
    today: dateKey(until),
    utc_offset: "+08:00",
    windows: [window("7d", 1), window("28d", 4), window("84d", 12)],
    days,
    token_days
  };
}

// 词云的演示数据：一份固定词表，按区间放大计数，再按群号错开一点，换群换区间都看得出变化。
const demoWordCloudVocabulary = ["哈哈哈", "下班", "火锅", "周末", "原神", "摸鱼", "老板", "奶茶", "加班", "草", "睡觉", "开黑", "抽卡", "上分",
  "外卖", "猫猫", "早安", "晚安", "表情包", "电影", "考试", "复习", "红包", "旅游", "天气", "空调", "咖啡", "健身", "减肥", "烧烤",
  "Diana", "版本", "更新", "截图", "群主", "管理", "生日", "蛋糕", "地铁", "迟到", "相机", "Switch", "显卡", "键盘", "番剧", "追更",
  "知道", "什么", "没有", "应该", "就是", "时候", "可能", "突然", "今天", "明天", "上班", "回家", "朋友", "问题", "支持", "原来",
  "准备", "期待", "估计", "首先", "然后", "所以", "还有", "差不多", "太远", "通行证", "烤肠", "椰汁", "可惜", "听到", "活动", "旁边",
  "难怪", "发烧", "吃饭", "视频", "适配", "后续", "日料", "兄弟", "手机", "报销", "思考", "安装", "邮箱", "口岸", "柚子", "螺丝",
  "炒作", "低成本", "服务", "冬眠", "来得及", "全体成员", "东西", "火车", "飞机", "北京", "上海", "深圳", "下雨", "快递", "宿舍", "食堂"];

function demoWordCloud(groupID: string, range: string) {
  const scale = ({ "1h": 0.05, "24h": 0.3, "7d": 1, "30d": 3.2, all: 6 } as Record<string, number>)[range] ?? 1;
  const seed = [...groupID].reduce((sum, char) => sum + char.charCodeAt(0), 0);
  const words = demoWordCloudVocabulary
    .map((text, index) => ({ text, count: Math.max(2, Math.round((180 / (1 + index * 0.35) + ((seed + index * 7) % 13)) * scale)) }))
    .sort((left, right) => right.count - left.count);
  return {
    range,
    cloud: { group_id: groupID, messages: Math.round(4200 * scale), speakers: Math.max(3, Math.round(36 * Math.min(scale, 2))), words, segmenter: "dict" }
  };
}

function demoLatency() {
  const until = new Date().toISOString();
  const dist = (samples: number, avg: number, p50: number, p90: number, p99: number, min: number, max: number) => ({
    samples,
    avg_ms: avg,
    p50_ms: p50,
    p90_ms: p90,
    p99_ms: p99,
    min_ms: min,
    max_ms: max
  });
  const sample = (id: string, minutesAgo: number, total: number, extra: Record<string, unknown>) => ({
    event_id: `demo-latency-${id}`,
    kind: "group",
    group_id: "10001",
    completed_at: before(minutesAgo),
    total_ms: total,
    ...extra
  });
  const slowest = [
    sample("s1", 12, 51_300, { wait_ms: 820, ttft_ms: 1_840, model_ms: 21_600, tool_ms: 27_900, model_calls: 4 }),
    sample("s2", 35, 38_700, { wait_ms: 460, ttft_ms: 1_210, model_ms: 30_100, tool_ms: 6_400, model_calls: 3 }),
    sample("s3", 48, 24_900, { wait_ms: 5_300, ttft_ms: 960, model_ms: 18_200, model_calls: 2 }),
    { ...sample("s4", 52, 19_400, { model_ms: 17_800, model_calls: 1 }), kind: "private", group_id: undefined }
  ];
  const fastest = [
    sample("f1", 5, 1_120, { wait_ms: 90, ttft_ms: 410, model_ms: 980, model_calls: 1 }),
    sample("f2", 22, 1_480, { wait_ms: 130, ttft_ms: 520, model_ms: 1_290, model_calls: 1 }),
    sample("f3", 41, 1_730, { wait_ms: 70, model_ms: 1_520, model_calls: 1 })
  ];
  const latencyWindow = (id: string, minutes: number, scale: number, previousScale: number, samples: number) => {
    const summary = (factor: number, count: number, withExtremes: boolean) => ({
      since: before(minutes * (withExtremes ? 1 : 2)),
      until: withExtremes ? until : before(minutes),
      total: dist(count, Math.round(6_480 * factor), Math.round(3_900 * factor), Math.round(12_800 * factor), Math.round(41_000 * factor), 1_120, 51_300),
      wait: dist(Math.round(count * 0.8), Math.round(640 * factor), 210, 1_900, 5_300, 40, 7_800),
      ttft: dist(Math.round(count * 0.7), Math.round(880 * factor), 760, 1_500, 2_300, 310, 2_900),
      model: dist(count - 2, Math.round(4_300 * factor), Math.round(2_900 * factor), Math.round(9_600 * factor), Math.round(28_000 * factor), 640, 30_100),
      tool: dist(Math.round(count * 0.25), Math.round(3_700 * factor), 1_900, 8_400, 26_000, 120, 27_900),
      ...(withExtremes ? { slowest, fastest } : {})
    });
    return { id, current: summary(scale, samples, true), previous: summary(previousScale, Math.round(samples * 0.9), false) };
  };
  return {
    until,
    windows: [
      latencyWindow("1h", 60, 1.08, 0.94, 33),
      latencyWindow("24h", 1440, 1, 1.02, 694),
      latencyWindow("7d", 10_080, 0.97, 1.21, 4_812),
      latencyWindow("30d", 43_200, 0.95, 1.04, 18_940),
      latencyWindow("90d", 129_600, 0.93, 1.01, 51_280)
    ]
  };
}

const demoWallet: import("../api").OwnSpace["wallet"] = {
  balance_cents: 6_100,
  recent: [
    { id: "w3", kind: "spend", amount_cents: -3_900, balance_after_cents: 6_100, reason: "买了那本一直想要的画集", created_at: new Date(Date.now() - 2 * 86_400_000).toISOString() },
    { id: "w2", kind: "adjust", amount_cents: -1_000, balance_after_cents: 10_000, reason: "上个月多发了，扣回来", actor_name: "控制台", created_at: new Date(Date.now() - 6 * 86_400_000).toISOString() },
    { id: "w1", kind: "allowance", amount_cents: 11_000, balance_after_cents: 11_000, reason: "十月零花钱", actor_name: "控制台", created_at: new Date(Date.now() - 7 * 86_400_000).toISOString() }
  ]
};

const demoFeed: import("../api").FeedPost[] = [
  {
    id: "feed-1", profile_id: "bot-onebot", kind: "diary", title: "下雨天的整理日",
    content: "今天群里很安静，我趁着空档把上周记下的梗整理了一遍。\n\n有个新词我一直没搞懂，最后是青禾解释给我听的——原来「带薪拉屎」是这个意思。学到了。\n\n傍晚窗外的天很好看，顺手记一张。",
    images: [{ id: "feed-img-1", mime: "image/png", width: 480, height: 360, bytes: 2048, position: 0 }],
    like_count: 2, liked_by_bot: true, liked_by_admin: true,
    comments: [
      { id: "fc-1", post_id: "feed-1", author_kind: "admin", content: "这张拍得真好，是哪里的窗外？", created_at: new Date(Date.now() - 2 * 3600_000).toISOString() },
      { id: "fc-2", post_id: "feed-1", parent_id: "fc-1", reply_to_id: "fc-1", reply_to_author: "admin", author_kind: "bot", content: "就是机房那扇窗，下雨前的光线最好看。", created_at: new Date(Date.now() - 100 * 60_000).toISOString() },
      { id: "fc-3", post_id: "feed-1", author_kind: "admin", content: "明天也写一篇吧", created_at: new Date(Date.now() - 30 * 60_000).toISOString() }
    ],
    created_at: new Date(Date.now() - 3 * 3600_000).toISOString()
  },
  {
    id: "feed-2", profile_id: "bot-onebot", kind: "post",
    content: "刚被人问「你今天开心吗」，认真想了一下，答案是：有点。",
    images: [],
    like_count: 0, liked_by_bot: false, liked_by_admin: false,
    comments: [],
    created_at: new Date(Date.now() - 26 * 3600_000).toISOString()
  },
  {
    id: "feed-3", profile_id: "bot-onebot", kind: "post",
    content: "今天的收获：手冲咖啡的水温别太高，九十度刚好。",
    images: [
      { id: "feed-img-2", mime: "image/png", width: 480, height: 360, bytes: 2048, position: 0 },
      { id: "feed-img-3", mime: "image/png", width: 480, height: 360, bytes: 2048, position: 1 },
      { id: "feed-img-4", mime: "image/png", width: 480, height: 360, bytes: 2048, position: 2 }
    ],
    like_count: 1, liked_by_bot: false, liked_by_admin: true,
    comments: [],
    created_at: new Date(Date.now() - 50 * 3600_000).toISOString()
  }
];

function json(value: unknown, status = 200): Response {
  return new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json; charset=utf-8", "Cache-Control": "no-store" } });
}

// demo 里的网络代理：迁移过来一条 socks5 地址，带一次性迁移提示，测试出口给一个国内 IP。
let demoNetworkProxy: { url: string; notice?: string } = {
  url: "socks5://diana:******@127.0.0.1:7890",
  notice: "已沿用链接解析的代理地址。未保留的旧代理有 Telegram 机器人“小 T”（http://127.0.0.1:8080）。"
};

function demoMusicProxyStatus(): { ok: boolean; address?: string; message: string } {
  if (!demoNetworkProxy.url) return { ok: true, message: "未配置网络代理，所有曲库直连" };
  const address = demoNetworkProxy.url.replace(/\/\/[^@/]*@/, "//");
  return { ok: true, address, message: `曲库请求经网络代理 ${address} 出站，走不走代理由代理软件的规则决定；本机和局域网的自建 API 直连` };
}

function bodyOf(init?: RequestInit): Record<string, unknown> {
  if (typeof init?.body !== "string") return {};
  try { return JSON.parse(init.body) as Record<string, unknown>; } catch { return {}; }
}

function mutateLLM(action: string, body: Record<string, unknown>): LLMConfig {
  const profiles = [...(llmConfig.profiles ?? [])];
  const id = String(body.id ?? "");
  if (action === "delete") llmConfig.profiles = profiles.filter((profile) => profile.id !== id);
  if (action === "clone") {
    const source = profiles.find((profile) => profile.id === id);
    if (source) llmConfig.profiles = [...profiles, { ...source, id: `${id}-copy`, name: `${source.name ?? source.model} 副本` }];
  }
  if (action === "reorder" && Array.isArray(body.ids)) {
    const order = new Map((body.ids as string[]).map((value, index) => [value, index]));
    llmConfig.profiles = profiles.sort((a, b) => (order.get(a.id ?? "") ?? 99) - (order.get(b.id ?? "") ?? 99));
  }
  return llmConfig;
}

// 档位演示数据：真实目录是每轮对话攒出来的，演示站没有对话，就按一份典型的目录
// 摆出来——两档的 token 差距照着线上量级给，不然这一页最要紧的那组数字失真。
const residencyEntries: AgentResidencyEntry[] = [
  {id: "tool:bot_config", kind: "tool", name: "bot_config", description: "读取或修改 Diana 的相关度、闲聊门槛及随机接话冷却。get 读取，update 局部修改。", detail: "读取或修改 Diana 的相关度、闲聊门槛及随机接话冷却。get 读取，update 局部修改；scope=group 只改当前群（主人或实时核验的群管理员），scope=bot 仅主人修改当前机器人。关闭所有主动接话同时设置 relevance=0 与 idle_chat=off。input: {action: \"get\"|\"update\", scope?: \"group\"|\"bot\"}", default: true, resident_tokens: 588, deferred_tokens: 38},
  {id: "tool:browser_click", kind: "tool", name: "browser_click", description: "点击当前页面中的元素。", detail: "点击当前页面中的元素。input: {selector: string}", default: false, resident_tokens: 96, deferred_tokens: 14},
  {id: "tool:web_search", kind: "tool", name: "web_search", description: "联网搜索，返回标题、摘要和链接。", detail: "联网搜索，返回标题、摘要和链接。input: {query: string, limit?: number}", default: true, resident_tokens: 168, deferred_tokens: 18},
  {id: "tool:browser_render", kind: "tool", name: "browser_render", description: "渲染网页为图片。", detail: "渲染网页为图片。input: {url: string, full_page?: boolean}", default: true, resident_tokens: 280, deferred_tokens: 20},
  {id: "tool:browser_open", kind: "tool", name: "browser_open", description: "通过 Chrome DevTools Protocol 打开网页。需要 Chrome 启用 remote debugging。", detail: "通过 Chrome DevTools Protocol 打开网页。需要 Chrome 启用 remote debugging。input: {url: string}", default: false, resident_tokens: 132, deferred_tokens: 26},
  {id: "tool:browser_text", kind: "tool", name: "browser_text", description: "读取当前浏览器页面文本。", detail: "读取当前浏览器页面文本。input: {}", default: false, resident_tokens: 74, deferred_tokens: 12},
  {id: "official.music", kind: "plugin", name: "音乐增强", description: "群里丢来的歌变成语音，也支持点歌。", detail: "群里丢来的歌变成语音，也支持点歌。", tools: ["music"], default: false, resident_tokens: 356, deferred_tokens: 34},
  {id: "tool:music", kind: "tool", parent: "official.music", name: "music", description: "按描述点一首歌并发成语音。", detail: "按描述点一首歌并发成语音。input: {query: string}", default: false, resident_tokens: 356, deferred_tokens: 34},
  {id: "mcp:gitea", kind: "mcp", name: "gitea", description: "自建 Gitea 的仓库、议题和合并请求。", detail: "自建 Gitea 的仓库、议题和合并请求。", tools: ["gitea_issue", "gitea_repo", "gitea_pull"], default: false, resident_tokens: 1_240, deferred_tokens: 96},
  {id: "tool:gitea_issue", kind: "tool", parent: "mcp:gitea", name: "gitea_issue", description: "读写议题。", detail: "读写议题。input: {repo: string, action: string}", default: false, resident_tokens: 520, deferred_tokens: 32},
  {id: "tool:gitea_repo", kind: "tool", parent: "mcp:gitea", name: "gitea_repo", description: "仓库信息与文件读取。", detail: "仓库信息与文件读取。input: {repo: string}", default: false, resident_tokens: 410, deferred_tokens: 32},
  {id: "tool:gitea_pull", kind: "tool", parent: "mcp:gitea", name: "gitea_pull", description: "合并请求的列表与详情。", detail: "合并请求的列表与详情。input: {repo: string}", default: false, resident_tokens: 310, deferred_tokens: 32},
];

// 演示数据从「还没列过名单」开始，跟着内置推荐走——新装的机器人就是这个样子。
let residencyListed = false;

// 浏览器来源在演示里从「Diana 内置」开始：它是推荐的那个。扩展那边的配置照样
// 预填好，切过去就能看到授权边界长什么样。
let demoBrowserBoxSettings: BrowserBoxSettings = { enabled: true, headful: true };
let demoBrowserSourceOrder: ("box" | "extension")[] = ["box", "extension"];
let demoBrowserSandboxMode: "sandbox" | "auto" | "off" = "sandbox";
const demoDesktopPermissions = { screen_recording: true, accessibility: false };
let demoDesktopPolicy = { enabled: true, write_enabled: false, allowed_apps: ["com.apple.TextEdit"], denied_apps: [] as string[] };
let demoDesktopTakeover = false;
let demoDesktopJobs = [{ id: "desktop-demo", goal: "整理本机文本草稿", status: "waiting_confirm", wait_reason: "草稿已整理，等待主人检查后继续。", budget: { steps_used: 3 } }];
let demoBrowserControlPolicy = {
  enabled: false,
  allowed_origins: ["chrome-extension://abcdefghijklmnopabcdefghijklmnop"],
  allowed_hosts: ["example.com", "*.wiki.example.com"],
  denied_hosts: ["admin.example.com"],
  write_enabled: false,
  command_timeout_ms: 20_000,
  commands_per_minute: 60
};
let demoBrowserControlTokens: BrowserControlToken[] = [
  { id: "bct-demo", name: "演示台式机 Chrome", prefix: "dianabx_demo0000", extension_id: "abcdefghijklmnopabcdefghijklmnop", created_at: before(1440), last_used_at: before(2) }
];

let demoMediaCachePolicy = { retention_days: 7, max_mb: 0 };
// 演示用的启动配置：字段与 cmd/diana/runtime_config.go 的清单保持同一套。
const demoRuntimeItem = (key: string, label: string, kind: RuntimeConfigItem["kind"], def: string, value: string | null, extra: Partial<RuntimeConfigItem> = {}): RuntimeConfigItem => ({
  key, label, kind, default: def, editable: false, bot_editable: false, section: key.split(".")[0],
  value: value ?? def, file_value: value ?? def, file_set: value !== null, source: value !== null ? "config_file" : "default", pending: false, ...extra
});
const demoRuntimeConfig: RuntimeConfigSnapshot = {
  config_path: "data/config.yaml", config_exists: true, args: [], restart_needed: false,
  items: [
    demoRuntimeItem("server.host", "监听地址", "string", "", "127.0.0.1", { editable: true, bot_editable: true, risky: true, hint: "一键安装默认填 127.0.0.1，仅本机可访问。清空后会监听所有地址。" }),
    demoRuntimeItem("server.port", "端口", "port", "18080", "18080", { editable: true, bot_editable: true, risky: true, hint: "重启后控制台换到新端口；Docker 部署还要同步改端口映射，OneBot 反连地址也要跟着改。" }),
    demoRuntimeItem("server.trusted_proxies", "信任的反向代理", "list", "", null, { editable: true, bot_editable: true, hint: "只有这些地址转发来的 X-Forwarded-For 才会被采信，每行一个 IP 或网段。" }),
    demoRuntimeItem("storage.db_path", "数据库路径", "string", "data/diana.db", null, { editable: true, bot_editable: true, risky: true, hint: "不会搬旧数据：新路径没有库时重启后是一份空数据，要先把旧库文件复制过去。" }),
    demoRuntimeItem("storage.debug_log_retention_days", "调试记录保留天数", "int", "0", "14", { resolved_default: "7", editable: true, bot_editable: true, hint: "0 用内置默认值，-1 永久保留。" }),
    demoRuntimeItem("storage.log_retention_days", "操作日志保留天数", "int", "0", null, { resolved_default: "365", editable: true, bot_editable: true, hint: "0 用内置默认值，-1 永久保留。" }),
    demoRuntimeItem("storage.log_path", "日志文件", "string", "", "data/logs/diana.log", { editable: true, bot_editable: true, hint: "留空只写标准输出；Docker 部署默认写到数据目录。" }),
    demoRuntimeItem("storage.media_dir", "媒体目录", "string", "", null, { resolved_default: "data/media", editable: true, bot_editable: true, risky: true, hint: "换目录不会搬旧文件，要自己复制过去。" }),
    demoRuntimeItem("storage.media_cache_mb", "媒体磁盘缓存上限（MB）", "int", "0", null, { resolved_default: "512", editable: true, bot_editable: true, hint: "0 用内置默认值。" }),
    demoRuntimeItem("storage.media_max_mb", "单个媒体大小上限（MB）", "int", "0", null, { resolved_default: "10", editable: true, bot_editable: true, hint: "0 用内置默认值。" }),
    demoRuntimeItem("admin.password", "初始管理员密码", "string", "", "已设置", { secret: true, hint: "只在第一次启动时使用。" }),
    demoRuntimeItem("update.release_enabled", "允许 Release 更新", "bool", "true", null, { editable: true, bot_editable: true, hint: "关掉后控制台不能下载安装新版本。" }),
    demoRuntimeItem("llm_runtime.output_token_max", "默认最大输出 token", "int", "0", null, { resolved_default: "32000", editable: true, bot_editable: true, hint: "Anthropic 协议没填最大输出时代发的值，0 用 32000。" })
  ],
  env: [
    { name: "DIANA_DEPLOYMENT", label: "部署方式", set: false },
    { name: "TZ", label: "时区", set: true, value: "Asia/Shanghai" },
    { name: "DIANA_GITHUB_TOKEN", label: "GitHub Token", secret: true, set: true }
  ]
};
let demoHistoryMediaPolicy = { retention_days: 180, max_mb: 10240 };

let demoMediaBaseURL = { base_url: "", source: "auto" };

// 演示工作区：一台机器人的长期保存区带两份有说明的文件，外加下载、产出、截图、
// 回收站、一个散落在根下的文件、一个闲置的编码仓库和两种打不开的链接。只有这一份
// 平铺的节点表，概览、目录浏览、删除和清空回收站都从它算，点完删除两边一起变。
type DemoWorkspaceNode = {
  path: string;
  kind: "dir" | "file" | "link";
  size?: number;
  modified: string;
  text?: string;
  description?: string;
  saved_by?: string;
  external?: boolean;
  symlink?: boolean;
  protected?: boolean;
};
const demoWorkspaceRoot = "/app/data/workspace";
let demoWorkspaceNodes: DemoWorkspaceNode[] = [
  { path: "keep", kind: "dir", modified: before(4320) },
  { path: "keep/bot-onebot", kind: "dir", modified: before(1440) },
  { path: "keep/bot-onebot/周报模板.md", kind: "file", size: 1_213, modified: before(4320), description: "群里约定的周报格式，写周报时照这个填", saved_by: "青禾", text: "# 周报\n\n## 本周完成\n\n## 下周计划\n\n## 需要协调\n" },
  { path: "keep/bot-onebot/发布清单", kind: "dir", modified: before(1440) },
  { path: "keep/bot-onebot/发布清单/v0.9.md", kind: "file", size: 6_140, modified: before(1440), description: "v0.9 发布前要核对的检查项", saved_by: "主人", text: "# v0.9 发布清单\n\n- [ ] CI 全绿\n- [ ] 更新说明写好\n- [ ] 镜像打好标签\n" },
  { path: "downloads", kind: "dir", modified: before(35) },
  { path: "downloads/雨夜电车参考图.png", kind: "file", size: 2_842_117, modified: before(35) },
  { path: "downloads/release-notes.txt", kind: "file", size: 812, modified: before(900), text: "Diana release notes (demo)\n" },
  { path: "outputs", kind: "dir", modified: before(2) },
  { path: "outputs/今日发布变更摘要.md", kind: "file", size: 3_512, modified: before(2), text: "# 今日发布变更摘要\n\n- 文件页合并了分区概览和目录浏览\n" },
  { path: "tmp", kind: "dir", modified: before(60) },
  { path: ".agent-browser", kind: "dir", modified: before(80) },
  { path: ".agent-browser/screenshot-20260926-101204.png", kind: "file", size: 402_331, modified: before(80) },
  { path: ".trash", kind: "dir", modified: before(2880) },
  { path: ".trash/20260924-093000", kind: "dir", modified: before(2880) },
  { path: ".trash/20260924-093000/旧版安装包.zip", kind: "file", size: 18_874_368, modified: before(2880) },
  { path: "characters", kind: "dir", modified: before(1800) },
  { path: "characters/diana.md", kind: "file", size: 58, modified: before(1800), text: "# Diana\n\n活泼、爱吐槽，说话不超过三句。\n" },
  { path: "coding", kind: "dir", modified: before(3120) },
  { path: "coding/old-prototype", kind: "dir", modified: before(60 * 24 * 45) },
  { path: "coding/old-prototype/README.md", kind: "file", size: 41, modified: before(60 * 24 * 45), text: "# demo repo\n\n编码代理克隆下来的仓库。\n" },
  { path: "scratch.txt", kind: "file", size: 1_024, modified: before(10080), text: "临时记一下：周五前把参考图发给画师。\n" },
  { path: "latest-log", kind: "link", modified: before(180), symlink: true },
  { path: "host-logs", kind: "dir", modified: before(600), symlink: true, external: true },
  { path: "host-logs/diana.log", kind: "file", size: 96, modified: before(600), text: "2026/09/26 10:00:00 diana webui listening on :8080\n" },
  { path: ".mcp.json", kind: "file", size: 58, modified: before(12000), protected: true, text: '{\n  "mcpServers": { "search": { "token": "demo-token" } }\n}\n' },
  { path: ".diana", kind: "dir", modified: before(1440), protected: true },
  { path: ".diana/extension-overrides.json", kind: "file", size: 42, modified: before(1440), protected: true, text: '{\n  "bot-onebot": { "weather": false }\n}\n' },
  { path: ".diana/keep-index", kind: "dir", modified: before(1440), protected: true },
  { path: ".diana/keep-index/bot-onebot.json", kind: "file", size: 312, modified: before(1440), protected: true, text: '{\n  "entries": [\n    { "path": "keep/bot-onebot/周报模板.md", "description": "群里约定的周报格式" }\n  ]\n}\n' }
];

// 工作区容器：每个会话一个范围目录，路径第一段是范围名。最后一个范围是还没认出会话的旧范围。
const demoBoxScopes = [
  { scope: "s-5f1c2a9be03d7714", bot_id: "bot-onebot", bot_name: "Diana OneBot（演示）", platform: "qq", session: "group:100200001", session_label: "群 100200001", session_id: "100200001", session_name: "周末摸鱼群（演示）" },
  { scope: "s-a07e44c1d9b2f630", bot_id: "bot-onebot", bot_name: "Diana OneBot（演示）", platform: "qq", session: "private:10086", session_label: "私聊 10086", session_id: "10086", session_name: "青禾" },
  // 另一台机器人的范围：左上角切到 Telegram 时只剩这一张。
  { scope: "s-9d4e7b2a61c05f38", bot_id: "bot-telegram", bot_name: "Diana Telegram（演示）", platform: "telegram", session: "group:-1001002003", session_label: "群 -1001002003", session_id: "-1001002003", session_name: "Telegram 频道讨论（演示）" },
  { scope: "s-00000000c0ffee01" }
];
let demoBoxNodes: DemoWorkspaceNode[] = [
  { path: "s-5f1c2a9be03d7714/outputs", kind: "dir", modified: before(12) },
  { path: "s-5f1c2a9be03d7714/outputs/群活跃度.png", kind: "file", size: 184_220, modified: before(12) },
  { path: "s-5f1c2a9be03d7714/outputs/活跃度统计.csv", kind: "file", size: 2_310, modified: before(13), text: "日期,消息数\n09-20,812\n09-21,1033\n" },
  { path: "s-5f1c2a9be03d7714/inbox", kind: "dir", modified: before(40) },
  { path: "s-5f1c2a9be03d7714/inbox/论文.pdf", kind: "file", size: 1_482_113, modified: before(40) },
  { path: "s-5f1c2a9be03d7714/square.py", kind: "file", size: 412, modified: before(90), text: "import math\n\nprint(math.isqrt(1_000_000))\n" },
  { path: "s-5f1c2a9be03d7714/.home", kind: "dir", modified: before(90) },
  { path: "s-5f1c2a9be03d7714/tmp", kind: "dir", modified: before(90) },
  { path: "s-a07e44c1d9b2f630/notes.md", kind: "file", size: 96, modified: before(300), text: "# 待办\n\n- 周五前把参考图发给画师\n" },
  { path: "s-00000000c0ffee01/旧资料.pdf", kind: "file", size: 902_331, modified: before(5000) }
];

function demoBoxListing(scope: string, rel: string): Response {
  if (!demoBoxScopes.some((item) => item.scope === scope)) return json({ error: "找不到这个路径" }, 404);
  const dir = rel ? `${scope}/${rel}` : scope;
  if (rel && !demoBoxNodes.some((node) => node.path === dir && node.kind === "dir")) return json({ error: "找不到这个路径" }, 404);
  const entries = demoBoxNodes
    .filter((node) => demoWorkspaceParent(node.path) === dir)
    .map((node) => ({
      name: node.path.split("/").pop()!,
      path: node.path.slice(scope.length + 1),
      kind: node.kind,
      size: node.kind === "file" ? node.size ?? 0 : 0,
      modified: node.modified
    }))
    .sort((a, b) => ((a.kind === "dir") !== (b.kind === "dir") ? (a.kind === "dir" ? -1 : 1) : a.name.toLowerCase().localeCompare(b.name.toLowerCase())));
  return json({ root: `/work/${scope}`, path: rel, exists: true, entries });
}

/** 和后端一样：base 下一层每个目录里文件的合计，链接不算。 */
function demoDirSizes(nodes: DemoWorkspaceNode[], base: string): Response {
  const sizes: Record<string, number> = {};
  for (const dir of nodes.filter((node) => node.kind === "dir" && !node.symlink && demoWorkspaceParent(node.path) === base)) {
    sizes[dir.path.split("/").pop()!] = nodes
      .filter((node) => node.kind === "file" && demoWorkspaceUnder(node.path, dir.path))
      .reduce((sum, node) => sum + (node.size ?? 0), 0);
  }
  return json({ sizes });
}

function demoWorkspaceParent(path: string): string {
  const slash = path.lastIndexOf("/");
  return slash < 0 ? "" : path.slice(0, slash);
}

function demoWorkspaceUnder(path: string, dir: string): boolean {
  return path === dir || path.startsWith(`${dir}/`);
}

const demoWorkspaceAgedAreas = [
  { key: "downloads", label: "下载", path: "downloads", retention: "7 天后自动清理" },
  { key: "outputs", label: "产出", path: "outputs", retention: "30 天后自动清理" },
  { key: "tmp", label: "临时文件", path: "tmp", retention: "1 天后自动清理" },
  { key: "browser", label: "浏览器截图", path: ".agent-browser", retention: "7 天后自动清理" },
  { key: "trash", label: "回收站", path: ".trash", retention: "删除 7 天后永久清理" }
];
const demoWorkspaceReserved = new Set(["keep", "downloads", "outputs", "tmp", ".agent-browser", ".trash", ".diana", ".agents", "skills", "coding", "coding-runtime"]);
const demoBotNames: Record<string, string> = { "bot-onebot": "Diana OneBot（演示）" };

function demoWorkspaceAreaHint(rel: string) {
  if (!rel) return undefined;
  const [top, second] = rel.split("/");
  if (top === "keep") return { key: "keep", label: "长期保存", retention: "不自动清理", bot_id: second, bot_name: second ? demoBotNames[second] : undefined };
  const aged = demoWorkspaceAgedAreas.find((area) => area.path === top);
  if (aged) return { key: aged.key, label: aged.label, retention: aged.retention };
  return demoWorkspaceReserved.has(top) ? undefined : { key: "other", label: "其他目录", retention: "不自动清理" };
}

function demoWorkspaceSum(match: (path: string) => boolean) {
  const files = demoWorkspaceNodes.filter((node) => node.kind === "file" && match(node.path));
  return { bytes: files.reduce((sum, node) => sum + (node.size ?? 0), 0), files: files.length };
}

function demoWorkspaceOverview() {
  const keepAreas = demoWorkspaceNodes
    .filter((node) => node.kind === "dir" && demoWorkspaceParent(node.path) === "keep")
    .map((node) => {
      const botID = node.path.slice("keep/".length);
      return {
        key: "keep", label: "长期保存", path: node.path, bot_id: botID, bot_name: demoBotNames[botID],
        retention: "不自动清理", quota_bytes: 2 * 1024 * 1024 * 1024,
        ...demoWorkspaceSum((path) => demoWorkspaceUnder(path, node.path))
      };
    });
  const aged = demoWorkspaceAgedAreas.map((area) => ({ ...area, ...demoWorkspaceSum((path) => demoWorkspaceUnder(path, area.path)) }));
  const other = {
    key: "other", label: "其他目录", path: ".", retention: "不自动清理",
    ...demoWorkspaceSum((path) => path.includes("/") && !demoWorkspaceReserved.has(path.split("/")[0]) && !path.startsWith("host-logs/"))
  };
  const toEntry = (node: DemoWorkspaceNode) => ({ path: node.path, name: node.path.split("/").pop()!, size: node.size ?? 0, modified: node.modified });
  const idle = demoWorkspaceNodes.find((node) => node.path === "coding/old-prototype");
  return {
    root: demoWorkspaceRoot,
    collected_at: new Date().toISOString(),
    areas: [...keepAreas, ...aged, other],
    loose: demoWorkspaceNodes.filter((node) => node.kind === "file" && !node.path.includes("/") && !node.protected).map(toEntry),
    orphan_coding: idle ? [{ ...toEntry(idle), size: 73_400_320, is_dir: true }] : []
  };
}

function demoWorkspaceListing(rel: string): Response {
  const isAreaDir = rel === "keep" || demoWorkspaceAgedAreas.some((area) => area.path === rel);
  if (rel && !demoWorkspaceNodes.some((node) => node.path === rel && node.kind === "dir")) {
    // 和后端一样：分区目录还没建出来时当空目录，其余找不到的才报错。
    if (isAreaDir) return json({ root: demoWorkspaceRoot, path: rel, exists: true, entries: [], missing: true, area: demoWorkspaceAreaHint(rel) });
    return json({ error: "找不到这个路径" }, 404);
  }
  // host-logs 是指到工作区外面的链接：进去之后能看，不能删。
  const external = demoWorkspaceUnder(rel, "host-logs") || undefined;
  const entries = demoWorkspaceNodes
    .filter((node) => demoWorkspaceParent(node.path) === rel)
    .map((node) => ({
      name: node.path.split("/").pop()!,
      path: node.path,
      kind: node.kind,
      size: node.kind === "file" ? node.size ?? 0 : 0,
      modified: node.modified,
      symlink: node.symlink,
      external: node.external,
      protected: node.protected,
      description: node.description,
      saved_by: node.saved_by,
      saved_at: node.description ? node.modified : undefined
    }))
    .sort((a, b) => ((a.kind === "dir") !== (b.kind === "dir") ? (a.kind === "dir" ? -1 : 1) : a.name.toLowerCase().localeCompare(b.name.toLowerCase())));
  return json({ root: demoWorkspaceRoot, path: rel, exists: true, entries, external, area: demoWorkspaceAreaHint(rel) });
}

/** 和后端一样：删除是整个挪进回收站下以时间命名的目录。 */
function demoWorkspaceDelete(path: string): { trash_path: string } | { error: string } | null {
  if (path.startsWith("host-logs/")) return { error: `${path} 经符号链接到了工作目录外面：外面的东西这里只能看和下载，不能删除` };
  if (!path || path.startsWith(".trash") || path === "keep") return null;
  const target = demoWorkspaceNodes.find((node) => node.path === path);
  if (!target) return null;
  const stamp = new Date().toISOString().replace(/[-:]/g, "").replace("T", "-").slice(0, 15);
  const bucket = `.trash/${stamp}`;
  // 删链接挪走的是链接本身：演示里外部链接下面的文件代表链接指向的东西，直接不再显示。
  demoWorkspaceNodes = target.symlink
    ? demoWorkspaceNodes
        .filter((node) => node.path === path || !demoWorkspaceUnder(node.path, path))
        .map((node) => (node.path === path ? { ...node, path: `${bucket}/${node.path}`, kind: "link" as const, external: undefined } : node))
    : demoWorkspaceNodes.map((node) =>
        demoWorkspaceUnder(node.path, path) ? { ...node, path: `${bucket}/${node.path}`, description: undefined, saved_by: undefined, protected: undefined } : node
      );
  // 把挪进去的路径上缺的目录补齐，目录浏览才点得进去。
  const trashPath = `${bucket}/${path}`;
  const parts = trashPath.split("/");
  for (let index = 2; index < parts.length; index += 1) {
    const dir = parts.slice(0, index).join("/");
    if (!demoWorkspaceNodes.some((node) => node.path === dir)) demoWorkspaceNodes.push({ path: dir, kind: "dir", modified: new Date().toISOString() });
  }
  return { trash_path: trashPath };
}

function demoWorkspaceFile(rel: string, download: boolean, nodes: DemoWorkspaceNode[] = demoWorkspaceNodes): Response {
  const node = nodes.find((item) => item.path === rel && item.kind === "file");
  if (!node) return json({ error: "找不到这个路径" }, 404);
  const name = rel.split("/").pop()!;
  const disposition = `${download ? "attachment" : "inline"}; filename*=UTF-8''${encodeURIComponent(name)}`;
  if (node.text !== undefined) {
    return new Response(node.text, { headers: { "Content-Type": "text/plain; charset=utf-8", "Content-Disposition": disposition } });
  }
  // 演示站没有真的图片，给一张占位图，预览窗口不至于是一个破图标。
  if (/\.(png|jpe?g|webp|gif)$/i.test(name)) {
    const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360"><rect width="640" height="360" fill="#e7dfe4"/><text x="320" y="188" font-family="sans-serif" font-size="22" text-anchor="middle" fill="#6b5f68">演示图片：${name.replace(/[<&>]/g, "")}</text></svg>`;
    return new Response(svg, { headers: { "Content-Type": "image/svg+xml", "Content-Disposition": disposition } });
  }
  return new Response(new Uint8Array(node.size ?? 0), { headers: { "Content-Type": "application/octet-stream", "Content-Disposition": disposition } });
}

// 本地群的演示数据：一个现成的群，成员是演示里的几台机器人。
const demoRooms: { id: string; name: string; members: string[]; max_bot_turns: number; created_at: number }[] = [
  { id: "demo-room-band", name: "结束乐队（演示）", members: ["bot-local", "bot-onebot"], max_bot_turns: 8, created_at: Math.floor(Date.now() / 1000) - 3600 }
];
const demoRoomMessages = new Map<string, { id: string; sender_id: string; sender_name: string; text: string; at: number }[]>([
  ["demo-room-band", [
    { id: "demo-room-1", sender_id: "owner", sender_name: "主人", text: "今晚排练几点？", at: Math.floor(Date.now() / 1000) - 3000 },
    { id: "demo-room-2", sender_id: "bot-local", sender_name: "小助手（内置·演示）", text: "七点！记得带上**节拍器**～", at: Math.floor(Date.now() / 1000) - 2990 },
    { id: "demo-room-3", sender_id: "bot-onebot", sender_name: "Diana OneBot（演示）", text: "那我六点半先去调音。", at: Math.floor(Date.now() / 1000) - 2980 }
  ]]
]);

type DemoWebChatMessage = { id: string; role: string; kind?: string; text: string; at: number; call_id?: string; quote?: { message_id?: string; text?: string } };
const demoWebChats = new Map<string, DemoWebChatMessage[]>();
// 演示里一直有一通打了一分多钟的电话，聊天页能看到「正在通话中」。
const demoLiveCallStarted = Math.floor(Date.now() / 1000) - 75;
function demoWebChat(profile: string): DemoWebChatMessage[] {
  let history = demoWebChats.get(profile);
  if (!history) {
    const base = Math.floor(Date.now() / 1000) - 26 * 3600;
    history = [
      { id: "demo-1", role: "user", text: "今天好累啊", at: base },
      { id: "demo-2", role: "assistant", text: "辛苦啦，先喝口水歇一会儿", at: base + 20 },
      { id: "demo-3", role: "assistant", text: "晚上想吃点什么？我帮你想想", at: base + 25 },
      { id: "demo-4", role: "user", text: "番茄牛腩吧", at: base + 25 * 3600 },
      { id: "demo-5", role: "assistant", text: "好耶，**番茄牛腩**炖一锅能吃两顿", at: base + 25 * 3600 + 30 },
      { id: "demo-5b", role: "user", text: "两顿都归我", quote: { message_id: "demo-5" }, at: base + 25 * 3600 + 90 },
      { id: "call-demo-a-1", role: "user", text: "喂？听得到吗", call_id: "demo-a", at: base + 25 * 3600 + 600 },
      { id: "call-demo-a-out-1", role: "assistant", text: "听得到！今天的牛腩炖上了没？", call_id: "demo-a", at: base + 25 * 3600 + 606 },
      { id: "call-demo-a-2", role: "user", text: "炖上了，再炖半小时", call_id: "demo-a", at: base + 25 * 3600 + 700 },
      { id: "call-demo-a-out-2", role: "assistant", text: "那我掐着点提醒你关火～", call_id: "demo-a", at: base + 25 * 3600 + 706 },
      { id: "local-call-demo-a", role: "user", kind: "call", text: "[语音通话] 通话 3 分 12 秒", call_id: "demo-a", at: base + 25 * 3600 + 792 },
      { id: "demo-9", role: "assistant", text: "牛腩该关火啦！", at: Math.floor(Date.now() / 1000) - 600 },
      { id: "call-demo-live-1", role: "user", text: "我又打过来了", call_id: "demo-live", at: demoLiveCallStarted + 5 },
      { id: "call-demo-live-out-1", role: "assistant", text: "在呢在呢，怎么啦？", call_id: "demo-live", at: demoLiveCallStarted + 9 }
    ];
    demoWebChats.set(profile, history);
  }
  return history;
}

// 费用页演示数据：按天生成确定的花费曲线，金额一律是微美元，和后端口径一致。
const demoImageModel = "gpt-image-2.6-sunburst";
const demoImageShare = 0.03;
const demoCNYPerUSD = 7.2;
let demoBillingSettings: import("../api").BillingSettings = {
  currency: "CNY", cny_per_usd: demoCNYPerUSD, multiplier: 0.6,
  // 演示「视觉理解」那个配置档走另一家中转，单独五折。
  provider_multipliers: { "llm-vision": 0.5 },
  overrides: [
    { model: "gpt-6.1-terra", input: 1.2, output: 4.8, cache_read: 0.12, note: "演示中转站报价" },
    { model: demoImageModel, input: 0, output: 0, per_call: 0.20 / demoCNYPerUSD, note: "演示生图按次计费" }
  ]
};
// providers 是这个模型经哪些配置档（演示模型配置里的 ID）调用、各占几成；价格表按它拆行。
const demoBillingModels = [
  { model: "gpt-6.1-terra", share: 0.46, price: { input: 1.2, output: 4.8, cache_read: 0.12 }, providers: [["llm-intent", "主动回复判断", 1]] },
  { model: "gpt-6.2-sol", share: 0.34, price: { input: 2, output: 10, cache_read: 0.1 }, providers: [["llm-chat", "主对话模型", 0.7], ["llm-vision", "视觉理解", 0.3]] },
  { model: "claude-sonnet-5-5-high", share: 0.17, price: { input: 2, output: 10, cache_read: 0.1, approximated_by: "claude-sonnet-5-5" }, providers: [["llm-chat", "主对话模型", 1]] },
  { model: demoImageModel, share: demoImageShare, price: null, providers: [["llm-image", "图片生成", 1]] }
] as const;
const demoBillingGroups = [
  { profile_id: "bot-onebot", platform: "onebot-v11", group_id: "100200418", share: 0.38 },
  { profile_id: "bot-onebot", platform: "onebot-v11", group_id: "100200301", share: 0.31 },
  { profile_id: "bot-onebot", platform: "onebot-v11", group_id: "100200519", share: 0.12 }
];
const demoBillingPurposes = [["reply", 0.52], ["proactive_reply_router", 0.21], ["memory_extract", 0.11], ["image_description", 0.09], ["unlabeled", 0.07]] as const;

function demoBillingDay(offset: number): { day: string; cost: number; calls: number } {
  const date = new Date(now - offset * 86_400_000);
  const day = `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
  const weekend = date.getDay() === 0 || date.getDay() === 6 ? 1.35 : 1;
  // 慢波看季节起伏，快波周期约 5 天、整周相加基本抵消，按周合并时不会一高一低交替。
  const wave = 1 + 0.25 * Math.sin(offset / 40) + 0.12 * Math.sin(offset * 1.25);
  // 今日只算已经过去的时段，避免凌晨的今日花费超过滚动 24 小时。
  const elapsed = offset === 0 ? (date.getHours() * 60 + date.getMinutes()) / 1440 : 1;
  const cost = Math.round(820_000 * weekend * wave * elapsed);
  return { day, cost, calls: Math.round(cost / 2_600) };
}

// 按次生图不产生模拟文本 Token。移除覆盖价后只将生图调用标为未定价。
function demoImageCharge(calls: number) {
  const rate = demoBillingSettings.overrides.find(entry => entry.model.toLowerCase() === demoImageModel);
  const perCall = Math.round((rate?.per_call ?? 0) * 1_000_000);
  const tokenCalls = rate && !perCall ? calls : 0;
  const tokenCost = rate ? Math.round(tokenCalls * (1500 * rate.input + 1900 * (rate.cache_read || rate.input) + 260 * rate.output)) : 0;
  return { cost_micros: calls * perCall + tokenCost, per_call_micros: calls * perCall, unpriced_calls: rate ? 0 : calls, tokenCalls };
}

function demoBillingAmount(cost: number, calls: number, imageCalls = 0, planCalls = 0) {
  const image = demoImageCharge(imageCalls);
  const tokens = calls - imageCalls + image.tokenCalls;
  return {
    cost_micros: cost + image.cost_micros, per_call_micros: image.per_call_micros, calls,
    input_tokens: tokens * 3_400, output_tokens: tokens * 260, cached_input_tokens: tokens * 1_900, unpriced_calls: image.unpriced_calls,
    plan_calls: planCalls, plan_reference_micros: planCalls * 5_980, plan_unrated_calls: 0
  };
}

function demoBillingBucket(cost: number, calls: number) {
  return demoBillingAmount(cost, calls, Math.round(calls * demoImageShare), Math.round(calls * 0.1));
}

// 和后端一样：total_micros = 按量花费 + 套餐折算，排行按它从高到低。
function demoBillingTotal<T extends ReturnType<typeof demoBillingAmount>>(item: T) {
  const total = item.cost_micros + item.plan_reference_micros;
  // 演示按不同的缓存读、普通输入和输出单价分摊模拟总额。
  const cached = item.cached_input_tokens * 0.2;
  const uncached = (item.input_tokens - item.cached_input_tokens) * 2;
  const tokenCost = total - item.per_call_micros;
  const scale = tokenCost / Math.max(1, cached + uncached + item.output_tokens * 10);
  const cached_micros = Math.round(cached * scale);
  const uncached_micros = Math.round(uncached * scale);
  return { ...item, total_micros: total, cached_micros, uncached_micros, output_micros: tokenCost - cached_micros - uncached_micros };
}
function demoBillingRanked<T extends ReturnType<typeof demoBillingAmount>>(items: T[]) {
  return items.map(demoBillingTotal).sort((a, b) => b.total_micros - a.total_micros);
}

function demoBilling(path: string, method: string, url: URL, body: Record<string, unknown>): Response {
  if (path === "/api/assistant/billing/settings") {
    if (method === "PUT") demoBillingSettings = body as unknown as import("../api").BillingSettings;
    return json(demoBillingSettings);
  }
  if (path === "/api/assistant/billing/backfill") return json({ filled_days: 0, repriced_rows: 0 });
  if (path === "/api/assistant/billing/prices") {
    const rows: import("../api").BillingPriceRow[] = demoBillingModels.flatMap((item, index) => item.providers.map(([providerID, providerName, part]): import("../api").BillingPriceRow => {
      const override = demoBillingSettings.overrides.find((entry) => entry.model.toLowerCase() === item.model.toLowerCase());
      const catalog = item.price && index > 0 ? { ...item.price } : undefined;
      const calls = Math.round(4_200 * item.share * 3 * part);
      const image = item.model === demoImageModel ? demoImageCharge(calls) : null;
      const own = demoBillingSettings.provider_multipliers?.[providerID];
      const multiplier = own ?? demoBillingSettings.multiplier;
      return {
        model: item.model, provider_id: providerID, provider_name: providerName, calls,
        cost_micros: image?.cost_micros ?? Math.round(70_000_000 * item.share * part * (override ? 1 : multiplier / 0.6)),
        unpriced_calls: image?.unpriced_calls ?? 0,
        priced: Boolean(override || catalog), catalog, catalog_provider: catalog ? (item.model.startsWith("claude") ? "anthropic" : "openai") : undefined,
        override,
        rate: override ? { source: "override", ...override } : catalog ? { source: "models.dev", provider: "openai", multiplier, provider_multiplier: own !== undefined, ...catalog } : undefined
      };
    })).sort((a, b) => b.calls - a.calls);
    if (!demoBillingSettings.overrides.some((entry) => entry.model.toLowerCase() === "k3.1-pro")) {
      rows.unshift({
        model: "k3.1-pro", provider_id: "demo-kimi", provider_name: "演示编程套餐", calls: 1_260, cost_micros: 0, unpriced_calls: 0, plan_calls: 1_260, plan_reference_micros: 1_260 * 5_980, priced: false,
        plan: { provider: "kimi-code-plan-cn", canonical: "moonshotai/kimi-k3.1-pro" }, reference: { input: 2, output: 10, cache_read: 0.2 }, reference_provider: "moonshotai"
      });
    }
    const query = url.searchParams.get("model")?.trim();
    if (query && !rows.some((row) => row.model.toLowerCase() === query.toLowerCase())) {
      rows.push({ model: query, calls: 0, cost_micros: 0, unpriced_calls: 0, priced: true, catalog: { input: 1, output: 4 }, catalog_provider: "openai" });
    }
    for (const override of demoBillingSettings.overrides) {
      if (!rows.some((row) => row.model.toLowerCase() === override.model.toLowerCase())) rows.push({ model: override.model, calls: 0, cost_micros: 0, unpriced_calls: 0, priced: true, override });
    }
    return json({ settings: demoBillingSettings, models: rows });
  }
  if (path === "/api/assistant/billing/overview") {
    const dayKey = (date: Date) => `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;
    const todayDate = new Date(now);
    const today = dayKey(todayDate);
    const to = url.searchParams.get("to") || today;
    const rolling = url.searchParams.get("hours") === "24";
    const from = url.searchParams.get("from") || dayKey(new Date(now - (rolling ? 1 : 29) * 86_400_000));
    // 演示数据只造今天往前两年的花费，区间里更早或晚于今天的日子按 0 计。
    const offsetOf = (day: string) => Math.round((Date.parse(`${today}T00:00:00`) - Date.parse(`${day}T00:00:00`)) / 86_400_000);
    const daily: (ReturnType<typeof demoBillingAmount> & { day: string })[] = [];
    for (let cursor = new Date(`${from}T00:00:00`); dayKey(cursor) <= to; cursor = new Date(cursor.getFullYear(), cursor.getMonth(), cursor.getDate() + 1)) {
      const offset = offsetOf(dayKey(cursor));
      const item = offset >= 0 && offset < 730 ? demoBillingDay(offset) : { cost: 0, calls: 0 };
      daily.push({ day: dayKey(cursor), ...demoBillingBucket(item.cost, item.calls) });
    }
    const hourly = rolling ? Array.from({ length: 24 }, (_, i) => {
      const start = now - (24 - i) * 3_600_000;
      const calls = Math.round(18 + 7 * Math.sin(i * 0.43) + 4 * Math.cos(i * 1.38));
      const amount = demoBillingBucket(calls * 2600, calls);
      amount.cached_input_tokens = Math.round(amount.input_tokens * (0.55 + 0.23 * Math.sin(i * 0.89)));
      return demoBillingTotal({ ...amount, start: new Date(start).toISOString(), end: new Date(start + 3_600_000).toISOString() });
    }) : undefined;
    const days = rolling ? [] : daily.map(demoBillingTotal);
    const sum = (rows: ReturnType<typeof demoBillingTotal>[]) => {
      const result = demoBillingTotal(demoBillingAmount(0, 0));
      for (const row of rows) {
        for (const key of Object.keys(result) as (keyof typeof result)[]) result[key] += row[key];
      }
      return result;
    };
    const buckets = hourly ?? days;
    const window = sum(buckets);
    const monthRows = Array.from({ length: todayDate.getDate() }, (_, offset) => {
      const item = demoBillingDay(offset);
      return demoBillingTotal(demoBillingBucket(item.cost, item.calls));
    });
    // 逐桶汇总取整后的次数，保证按次金额和图表、模型、用途排行一致。
    const imageCalls = buckets.reduce((count, row) => count + Math.round(row.calls * demoImageShare), 0);
    const image = demoBillingAmount(0, imageCalls, imageCalls);
    const plan = demoBillingAmount(0, window.plan_calls, 0, window.plan_calls);
    const textCost = window.cost_micros - image.cost_micros;
    const textCalls = window.calls - imageCalls;
    const slice = (key: string, share: number, extra: Record<string, string> = {}) => ({
      key, ...extra, ...demoBillingAmount(Math.round(textCost * share), Math.round(textCalls * share) + Math.round(imageCalls * share), Math.round(imageCalls * share), Math.round(window.plan_calls * share))
    });
    const textSlice = (key: string, share: number, name?: string) => ({
      key, name, ...demoBillingAmount(Math.round(textCost * share), Math.round((textCalls - window.plan_calls) * share))
    });
    return json({
      settings: demoBillingSettings, from, to, today: monthRows[0], month: sum(monthRows), window, daily: days, hourly,
      by_model: window.calls ? demoBillingRanked([
        ...demoBillingModels.filter(item => item.model !== demoImageModel).map(item => textSlice(item.model, item.share / (1 - demoImageShare))),
        { key: demoImageModel, ...image }, { key: "k3.1-pro", ...plan }
      ]) : [],
      by_group: window.calls ? demoBillingRanked(demoBillingGroups.map((item) => slice(`${item.profile_id}\u0000${item.group_id}`, item.share, { profile_id: item.profile_id, platform: item.platform, group_id: item.group_id }))) : [],
      by_purpose: window.calls ? demoBillingRanked([
        ...demoBillingPurposes.map(([key, share]) => ({
          key, ...demoBillingAmount(Math.round(textCost * share), Math.round(textCalls * share), 0, Math.round(window.plan_calls * share))
        })),
        { key: "image_generate", ...image }
      ]) : [],
      by_provider: window.calls ? demoBillingRanked([
        textSlice("demo-relay", 0.71, "演示中转站"), textSlice("demo-official", 0.24, "演示官方直连"), textSlice("", 0.05),
        { key: "llm-image", name: "图片生成", ...image },
        { key: "demo-kimi", name: "演示编程套餐", ...plan }
      ]) : [],
      by_profile: window.calls ? demoBillingRanked([slice("bot-onebot", 0.86, { profile_id: "bot-onebot" }), slice("bot-telegram", 0.14, { profile_id: "bot-telegram" })]) : []
    });
  }
  return json({ error: "演示模式不支持这个费用接口" }, 404);
}

async function demoFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const raw = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
  const url = new URL(raw, window.location.origin);
  if (!url.pathname.startsWith("/api/") && !url.pathname.startsWith("/onebot/")) return window.__dianaOriginalFetch!(input, init);
  await new Promise((resolve) => window.setTimeout(resolve, Math.max(60, Number(import.meta.env.VITE_DEMO_LATENCY_MS) || 60)));
  const method = (init?.method ?? "GET").toUpperCase();
  const body = bodyOf(init);
  const path = url.pathname;
  const trustedLogin = trustedLoginDemoResponse(path, method, body);
  if (trustedLogin) return trustedLogin;
  const adminChat = adminChatDemoResponse(url, method, body);
  if (adminChat) return adminChat;
  const voiceEngine = voiceEngineDemoResponse(path, method, body, init);
  if (voiceEngine) return voiceEngine;

  if (path === "/api/system/network-proxy") {
    if (method === "PUT") {
      const url = String(body.url ?? "").trim();
      if (url && !/^(https?|socks5h?):\/\/[^/]+/.test(url)) return json({ error: "代理地址只支持 http、https、socks5、socks5h" }, 400);
      demoNetworkProxy = { url };
    }
    return json(demoNetworkProxy);
  }
  if (path === "/api/system/network-proxy/test") {
    const url = String(body.url ?? "").trim() || demoNetworkProxy.url;
    if (!url) return json({ ok: false, error: "没有可测试的代理地址" });
    return json({ ok: true, ip: "203.0.113.7", location: "CN", latency_ms: 186 });
  }
  if (path === "/api/system/history-media") {
    if (method === "POST") {
      demoHistoryMediaPolicy = { retention_days: Number(body.retention_days), max_mb: Number(body.max_mb) };
    }
    return json(demoHistoryMediaPolicy);
  }

  if (path === '/api/assistant/search-assignment') {
    if (method === 'PUT') {
      const ids = body.provider_ids;
      if (!Array.isArray(ids) || ids.length > 16 || ids.some(id => typeof id !== 'string' || !demoSearchProviders.some(provider => provider.id === id)) || new Set(ids).size !== ids.length) return json({ error: '请选择有效且不重复的搜索提供商' }, 400);
      if (!body.disabled && !ids.length) return json({ error: '启用联网搜索需要选择一个首选提供商' }, 400);
      for (const [key, min, max] of [['max_results', 1, 10], ['provider_timeout_seconds', 2, 30], ['total_timeout_seconds', 5, 90]] as const) {
        const value = body[key];
        if (value !== undefined && value !== 0 && (typeof value !== 'number' || !Number.isInteger(value) || value < min || value > max)) return json({ error: '搜索参数超出允许范围' }, 400);
      }
      if (body.reply_link_policy && !['on_request', 'always', 'never'].includes(String(body.reply_link_policy))) return json({ error: '回复链接策略无效' }, 400);
      demoSearchAssignment = { provider_ids: [...ids], disabled: !!body.disabled, max_results: Number(body.max_results) || 5, provider_timeout_seconds: Number(body.provider_timeout_seconds) || 12, total_timeout_seconds: Number(body.total_timeout_seconds) || 35, source_recall: body.source_recall !== false, reply_link_policy: (body.reply_link_policy || 'on_request') as SearchConfiguration['default_assignment']['reply_link_policy'], ...(body.source_priority === 'api' || body.source_priority === 'browser' ? { source_priority: body.source_priority } : {}) };
    }
    return json(demoSearchConfiguration().default_assignment);
  }

  if (path === '/api/assistant/search-providers') {
    if (method === 'POST') {
      if (!String(body.name ?? '').trim() || !['exa_mcp', 'tavily', 'perplexity', 'tinyfish', 'brave', 'deepseek', 'search_mcp', 'browser', 'http'].includes(String(body.type))) return json({ error: '请填写名称并选择接入协议' }, 400);
      try { const endpoint = new URL(String(body.url)); if (endpoint.protocol !== 'https:' && !(endpoint.protocol === 'http:' && ['localhost', '127.0.0.1', '[::1]'].includes(endpoint.hostname))) throw new Error(); } catch { return json({ error: '请填写 HTTPS 服务地址或本机 HTTP 地址' }, 400); }
      if (body.type === 'search_mcp' && !String(body.tool ?? '').trim()) return json({ error: '请填写 MCP 搜索工具名' }, 400);
      const id = String(body.id || `search-${Date.now()}`);
      const provider: SearchProvider = { id, name: String(body.name), type: body.type as SearchProvider['type'], url: String(body.url), tool: String(body.tool ?? ''), query_param: String(body.query_param ?? ''), results_param: String(body.results_param ?? ''), disabled: !!body.disabled, http_config: body.type === 'http' ? body.http_config as SearchProvider['http_config'] : undefined };
      if (body.clear_api_key || body.type === 'browser') delete demoSearchKeys[id];
      else if (String(body.api_key ?? '').trim()) demoSearchKeys[id] = String(body.api_key).trim();
      const index = demoSearchProviders.findIndex(item => item.id === id);
      if (index >= 0) demoSearchProviders[index] = provider; else demoSearchProviders.push(provider);
    }
    return json(demoSearchConfiguration());
  }
  if (path === '/api/assistant/search-providers/order' && method === 'PUT') {
    const ids = (body.ids as string[] | undefined) ?? [];
    if (ids.length !== demoSearchProviders.length || ids.some(id => !demoSearchProviders.some(provider => provider.id === id))) return json({ error: '搜索提供商列表已变化，请刷新后再排序' }, 400);
    demoSearchProviders = ids.map(id => demoSearchProviders.find(provider => provider.id === id)!);
    return json(demoSearchConfiguration());
  }
  if (path === '/api/assistant/search-providers/export') return json({ providers: demoSearchProviders.map(provider => ({ ...provider, api_key: demoSearchKeys[provider.id] })) });
  if (path === '/api/assistant/search-providers/import' && method === 'POST') {
    for (const item of (body.providers as (SearchProvider & { api_key?: string })[] | undefined) ?? []) {
      const { api_key: key, ...provider } = item;
      demoSearchProviders = [...demoSearchProviders.filter(existing => existing.id !== provider.id), provider];
      if (key?.trim()) demoSearchKeys[provider.id] = key.trim();
    }
    return json(demoSearchConfiguration());
  }
  if (path === '/api/assistant/search-providers/test' && method === 'POST') {
    const provider = body.provider as SearchProvider & { api_key?: string; clear_api_key?: boolean };
    if (!provider?.url || !String(body.query ?? '').trim()) return json({ duration_ms: 0, result_count: 0, error: '请填写接入地址和测试搜索词' });
    const key = provider.clear_api_key ? '' : provider.api_key?.trim() || demoSearchKeys[provider.id];
    if ((['tavily', 'perplexity', 'tinyfish', 'brave', 'deepseek'].includes(provider.type) || provider.type === 'http' && provider.http_config?.auth_type !== 'none') && !key) return json({ duration_ms: 0, result_count: 0, error: '请填写 API Key' });
    return json({ duration_ms: 186, http_status: 200, result_count: 1, content: JSON.stringify({ results: [{ title: `演示搜索：${String(body.query)}`, url: 'https://example.org/search-result', snippet: '这是 demo 模式的搜索结果，用于预览测试配置界面。' }] }, null, 2) });
  }
  if (path.startsWith('/api/assistant/search-providers/') && method === 'DELETE') {
    const id = decodeURIComponent(path.split('/').pop()!);
    if (demoSearchAssignment?.provider_ids.includes(id)) return json({ error: '全局搜索仍引用此提供商，请先更换搜索来源' }, 409);
    demoSearchProviders = demoSearchProviders.filter(provider => provider.id !== id);
    delete demoSearchKeys[id];
    return json(demoSearchConfiguration());
  }

  if (path === "/api/system/runtime-config") {
    if (method === "PUT") {
      for (const [key, value] of Object.entries((body.values ?? {}) as Record<string, string>)) {
        const item = demoRuntimeConfig.items.find((entry) => entry.key === key);
        if (!item || !item.editable) return json({ error: `${key} 不能修改` }, 403);
        item.file_set = value.trim() !== "";
        item.file_value = item.file_set ? value.trim() : item.default;
        item.pending = item.file_value !== item.value;
      }
      demoRuntimeConfig.restart_needed = demoRuntimeConfig.items.some((item) => item.pending);
    }
    return json(demoRuntimeConfig);
  }
  if (path === "/api/system/network") {
    return json({
      listen_host: "127.0.0.1", port: "18080", hostname: "diana-demo", container: false,
      addresses: [
        { interface: "lo0", ip: "127.0.0.1", family: "ipv4", scope: "loopback", url: "http://127.0.0.1:18080" },
        { interface: "lo0", ip: "::1", family: "ipv6", scope: "loopback" },
        { interface: "en0", ip: "192.168.1.23", family: "ipv4", scope: "lan" },
        { interface: "utun3", ip: "100.88.1.4", family: "ipv4", scope: "lan" },
        { interface: "en0", ip: "fe80::1c2a:3bff:fe4d:5e6f", family: "ipv6", scope: "link_local" }
      ],
      ...(url.searchParams.get("public") === "1" ? { public: { ip: "203.0.113.7", source: "https://api.ipify.org", checked_at: new Date().toISOString(), url: "http://203.0.113.7:18080" } } : {})
    });
  }

  if (path === "/api/system/media-cache") {
    if (method === "POST") {
      demoMediaCachePolicy = { retention_days: Number(body.retention_days), max_mb: Number(body.max_mb) };
    }
    return json(demoMediaCachePolicy);
  }

  if (path === "/api/workspace/box") {
    return json({ available: true, root: "/work", scopes: demoBoxScopes });
  }
  if (path === "/api/workspace/box/sizes") {
    return json({
      sizes: Object.fromEntries(
        demoBoxScopes.map(({ scope }) => [scope, demoBoxNodes.filter((node) => demoWorkspaceUnder(node.path, scope)).reduce((sum, node) => sum + (node.size ?? 0), 0)])
      )
    });
  }
  if (path === "/api/system/workspace/sizes") {
    const scope = url.searchParams.get("box") ?? "";
    const rel = (url.searchParams.get("path") ?? "").replace(/^\/+|\/+$/g, "");
    return scope ? demoDirSizes(demoBoxNodes, rel ? `${scope}/${rel}` : scope) : demoDirSizes(demoWorkspaceNodes, rel);
  }
  if (path === "/api/system/workspace" && url.searchParams.get("box")) {
    return demoBoxListing(url.searchParams.get("box")!, (url.searchParams.get("path") ?? "").replace(/^\/+|\/+$/g, ""));
  }
  if (path === "/api/system/workspace/file" && url.searchParams.get("box")) {
    const scope = url.searchParams.get("box")!;
    const rel = (url.searchParams.get("path") ?? "").replace(/^\/+|\/+$/g, "");
    return demoWorkspaceFile(`${scope}/${rel}`, url.searchParams.get("download") === "1", demoBoxNodes);
  }
  if (path === "/api/system/workspace") {
    return demoWorkspaceListing((url.searchParams.get("path") ?? "").replace(/^\/+|\/+$/g, ""));
  }
  if (path === "/api/system/workspace/file") {
    return demoWorkspaceFile((url.searchParams.get("path") ?? "").replace(/^\/+|\/+$/g, ""), url.searchParams.get("download") === "1");
  }

  // 演示模式给一块 512 GiB 的盘和一份典型占用，图片/视频最大——真实部署里
  // 吃掉数据目录的基本就是历史媒体原件。
  if (path === "/api/system/storage") {
    return json({
      collected_at: new Date().toISOString(),
      path: "/app/data",
      disk_total_bytes: 549755813888,
      disk_used_bytes: 236223201280,
      disk_free_bytes: 313532612608,
      disk_usage_percent: 43,
      diana_bytes: 9663676416,
      diana_files: 48213,
      categories: [
        { key: "video", label: "视频", bytes: 5368709120, files: 612 },
        { key: "image", label: "图片", bytes: 3221225472, files: 45230 },
        { key: "database", label: "数据库", bytes: 704643072, files: 3 },
        { key: "audio", label: "音频", bytes: 268435456, files: 2180 },
        { key: "document", label: "文档与压缩包", bytes: 83886080, files: 164 },
        { key: "other", label: "其它文件", bytes: 16777216, files: 24 }
      ],
      directories: [
        { key: "history-media", label: "历史媒体原件", bytes: 7516192768, files: 44102 },
        { key: "download-cache", label: "下载缓存", bytes: 1073741824, files: 3380 },
        { key: "database", label: "数据库", bytes: 704643072, files: 3 },
        { key: ".diana-updates", label: "更新备份", bytes: 209715200, files: 3 },
        { key: "workspace/coding", label: "工作目录 · 编码工作区", bytes: 188743680, files: 612 },
        { key: "manual-backups", label: "手动备份", bytes: 104857600, files: 4 },
        { key: "browser-box", label: "浏览器盒子", bytes: 41943040, files: 96 },
        { key: "workspace/.trash", label: "工作目录 · 回收站", bytes: 18874368, files: 1 },
        { key: "workspace/downloads", label: "工作目录 · 下载", bytes: 3654121, files: 2 },
        { key: "workspace/keep", label: "工作目录 · 长期保存", bytes: 54353, files: 2 },
        { key: "workspace/outputs", label: "工作目录 · 产出", bytes: 3512, files: 1 },
        { key: "other", label: "其它", bytes: 13574, files: 13 }
      ],
      scanned_at: new Date().toISOString(),
      scanning: false
    });
  }

  if (path === "/api/system/storage/update-backups/cleanup" && method === "POST") {
    return json({ deleted_backups: 1, deleted_files: 3, deleted_bytes: 209715200 });
  }

  if (path === "/api/workspace/files") return json(demoWorkspaceOverview());
  if (path === "/api/workspace/box/reset" && method === "POST") {
    demoBoxNodes = demoBoxNodes.filter((node) => !demoWorkspaceUnder(node.path, String(body.scope)));
    return json({ scope: body.scope });
  }
  if (path === "/api/workspace/delete" && method === "POST" && body.box) {
    const from = `${body.box}/${body.path}`;
    const trash = `${body.box}/.trash`;
    const bucket = `${trash}/${new Date().toISOString().replace(/[-:]/g, "").replace("T", "-").slice(0, 15)}`;
    const target = `${bucket}/${body.path}`;
    demoBoxNodes = demoBoxNodes.map((node) => (demoWorkspaceUnder(node.path, from) ? { ...node, path: target + node.path.slice(from.length) } : node));
    for (let dir = demoWorkspaceParent(target); dir !== body.box; dir = demoWorkspaceParent(dir)) {
      if (!demoBoxNodes.some((node) => node.path === dir)) demoBoxNodes.push({ path: dir, kind: "dir", modified: before(0) });
    }
    return json({ trash_path: target.slice(String(body.box).length + 1) });
  }
  if (path === "/api/workspace/trash/empty" && method === "POST" && url.searchParams.get("box")) {
    const trash = `${url.searchParams.get("box")}/.trash/`;
    const files = demoBoxNodes.filter((node) => node.kind === "file" && node.path.startsWith(trash));
    demoBoxNodes = demoBoxNodes.filter((node) => !node.path.startsWith(trash));
    return json({ deleted_files: files.length, deleted_bytes: files.reduce((sum, node) => sum + (node.size ?? 0), 0) });
  }
  if (path === "/api/workspace/delete" && method === "POST") {
    const result = demoWorkspaceDelete(String(body.path ?? "").replace(/^\/+|\/+$/g, ""));
    if (result && "error" in result) return json(result, 400);
    return result ? json(result) : json({ error: "文件不存在，或者这个位置不能删除" }, 400);
  }
  if (path === "/api/workspace/trash/empty" && method === "POST") {
    const deleted = demoWorkspaceSum((item) => item.startsWith(".trash/"));
    demoWorkspaceNodes = demoWorkspaceNodes.filter((node) => !node.path.startsWith(".trash/"));
    return json({ deleted_files: deleted.files, deleted_bytes: deleted.bytes });
  }

  if (path === "/api/system/media-base-url") {
    if (method === "POST") {
      demoMediaBaseURL = { base_url: String(body.base_url ?? ""), source: "database" };
    }
    return json(demoMediaBaseURL);
  }

  if (path === "/api/auth/status") return json({ auth_required: true, authenticated: true, username: "demo" });
  // 演示里也给几条会话：这张卡原本永远停在「加载中…」，看不出真实排版。
  if (path === "/api/auth/sessions")
    return json({
      sessions: [
        { id: "sess-1", device_name: "MacBook Pro · Chrome", user_agent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/139", ip_address: "192.168.1.24", created_at: before(180), last_seen_at: before(2), expires_at: before(-10080), current: true },
        { id: "sess-2", device_name: "iPhone · Safari", user_agent: "Mozilla/5.0 (iPhone; CPU iPhone OS 18_2 like Mac OS X) Safari/605.1.15", ip_address: "192.168.1.31", created_at: before(2880), last_seen_at: before(420), expires_at: before(-4320), current: false }
      ]
    });
  if (path.startsWith("/api/auth/")) return json({ ok: true, username: "demo" });
  // 浏览器来源：演示里内置浏览器找得到 Chrome，扩展有一条连着（见下面的 connections）。
  const demoBrowserSourceState = () => {
    const box = {
      enabled: Boolean(demoBrowserBoxSettings.enabled),
      usable: Boolean(demoBrowserBoxSettings.enabled),
      detected: true,
      dependencies: [
        { name: "browser-renderer", purpose: "网页渲染：使用系统 Chromium / Google Chrome", available: true, version: "Chromium 141", installable: true },
        { name: "cjk-font", purpose: "中文字体：词云与中文截图", available: false, detail: "没有找到能画中文的字体文件", installable: true, installer: "apt-get" },
        { name: "display", purpose: "开真窗口：图形会话或 Xvfb 虚拟屏（可选）", available: true, version: "Xvfb 虚拟屏", installable: false }
      ]
    };
    const extension = {
      enabled: demoBrowserControlPolicy.enabled,
      usable: demoBrowserControlPolicy.enabled,
      detected: true,
      dependencies: [
        { name: "browser-extension", purpose: "Diana 浏览器控制扩展：装在你的 Chrome 里，反向连到这里", available: true, version: "Chromium 141", installable: false }
      ]
    };
    const active = demoBrowserSourceOrder.find((key) => (key === "box" ? box : extension).usable) ?? "off";
    const sandbox =
      demoBrowserSandboxMode === "off"
        ? { mode: demoBrowserSandboxMode, active: false, reason: "已手动关闭" }
        : { mode: demoBrowserSandboxMode, active: true };
    // 演示机按 Linux 服务器演：群友浏览器还没有外层系统沙箱。
    return { order: demoBrowserSourceOrder, active, box, extension, sandbox, guest_outer_sandbox: "none" };
  };
  if (path === "/api/assistant/agent-browser") {
    const profile = String(body.profile_id ?? url.searchParams.get("profile") ?? "");
    const current = demoAgentBrowsers.get(profile) ?? {
      profile_id: profile, cdp_url: "http://127.0.0.1:9222", timeout_ms: 15000,
      tools: ["browser_open", "browser_text", "browser_click", "browser_type", "browser_screenshot", "browser_tabs"],
      screenshot_access: { mode: "owner_only", allowed_users: [], allowed_hosts: [], allowed_groups: [] },
      operation_access: { mode: "owner_only", allowed_users: [], allowed_hosts: [] }
    };
    const saved = method === "POST" ? { ...current, ...body } as AgentBrowserSettings : current;
    demoAgentBrowsers.set(profile, saved);
    return json(saved);
  }
  if (path === "/api/assistant/agent-browser/test") return json({ connected: true, browser: "Chromium（演示）" });
  if (path === "/api/browser-source" && method === "GET") return json(demoBrowserSourceState());
  if (path === "/api/browser-source" && method === "PUT") {
    if (typeof body.box_enabled === "boolean") demoBrowserBoxSettings = { ...demoBrowserBoxSettings, enabled: body.box_enabled };
    if (typeof body.extension_enabled === "boolean") demoBrowserControlPolicy = { ...demoBrowserControlPolicy, enabled: body.extension_enabled };
    if (Array.isArray(body.order)) demoBrowserSourceOrder = body.order as ("box" | "extension")[];
    if (body.sandbox === "sandbox" || body.sandbox === "auto" || body.sandbox === "off") demoBrowserSandboxMode = body.sandbox;
    return json(demoBrowserSourceState());
  }
  // 内置浏览器在演示里不起进程：开着但没在跑，画面那块不会去连实时流。每台机器人
  // 各有一份登录态目录，和真实后端一样按 ?bot= 区分。
  const demoBrowserBoxStatus = () => {
    const bot = url.searchParams.get("bot") ?? "";
    return {
      settings: demoBrowserBoxSettings,
      running: false,
      takeover: false,
      available: true,
      ...(bot ? { bot, profile_dir: `/data/browser-box/profiles/${bot}/profile` } : {})
    };
  };
  // 本地群：演示里有一个现成的乐队群；发言后每个成员回一句现成的话；一句话建群按「、」拆名字。
  if (path === "/api/assistant/rooms" && method === "GET") return json({ rooms: demoRooms });
  if (path === "/api/assistant/rooms" && method === "POST") {
    const room = { id: `demo-room-${Date.now()}`, name: String(body.name || "新群"), members: (body.members as string[]) ?? [], max_bot_turns: Number(body.max_bot_turns) || 8, created_at: Math.floor(Date.now() / 1000) };
    demoRooms.unshift(room);
    demoRoomMessages.set(room.id, []);
    return json({ room });
  }
  if (path === "/api/assistant/rooms/plan" && method === "POST") {
    // 演示没有模型：取冒号后、第一个逗号前那一段，按顿号拆名字。
    const names = String(body.text || "").replace(/^.*?[：:]/, "").split(/[，,。]/)[0].split(/[、\s]+/).map((name) => name.trim()).filter((name) => name && name.length <= 6).slice(0, 8);
    const members: string[] = [];
    for (const name of names.length ? names : ["小助手"]) {
      const id = `demo-local-${Date.now()}-${members.length}`;
      assistantConfig.profiles = [...(assistantConfig.profiles ?? []), { ...localProfile, id, name, system_prompt: `你是${name}。` }];
      members.push(id);
    }
    const room = { id: `demo-room-${Date.now()}`, name: "新群（演示）", members, max_bot_turns: 8, created_at: Math.floor(Date.now() / 1000) };
    demoRooms.unshift(room);
    demoRoomMessages.set(room.id, []);
    await new Promise((resolve) => window.setTimeout(resolve, 900));
    return json({ room, plan: { room_name: room.name, bots: names.map((name) => ({ name, persona: `你是${name}。` })) } });
  }
  const roomCallMatch = path.match(/^\/api\/assistant\/rooms\/([^/]+)\/call$/);
  if (roomCallMatch && method === "GET") {
    const room = demoRooms.find((item) => item.id === decodeURIComponent(roomCallMatch[1]));
    return room ? json({ bot_id: room.id, bot_name: room.name, platform: "local", stt: true, tts: true }) : json({ error: "群不存在" }, 404);
  }
  const roomMatch = path.match(/^\/api\/assistant\/rooms\/([^/]+)(\/messages|\/stop)?$/);
  if (roomMatch) {
    const room = demoRooms.find((item) => item.id === decodeURIComponent(roomMatch[1]));
    if (!room) return json({ error: "群不存在" }, 404);
    const history = demoRoomMessages.get(room.id) ?? [];
    const status = { thinking: 0, bot_streak: 0, paused: false };
    if (roomMatch[2] === "/stop") return json({ status: { ...status, paused: true } });
    if (roomMatch[2] === "/messages") {
      const now = Math.floor(Date.now() / 1000);
      history.push({ id: `demo-room-in-${now}`, sender_id: "owner", sender_name: "主人", text: String(body.text || ""), at: now });
      const lines = ["好呀好呀！", "……嗯。", "我也想说两句！", "（默默点头）"];
      const replies = room.members.map((member, index) => {
        const profile = (assistantConfig.profiles ?? []).find((item) => item.id === member);
        return { id: `demo-room-out-${now}-${index}`, sender_id: member, sender_name: profile?.name || member, text: lines[index % lines.length], at: now + index + 1 };
      });
      history.push(...replies);
      demoRoomMessages.set(room.id, history);
      const stream = new ReadableStream({ async start(controller) {
        for (const reply of replies) {
          await new Promise((resolve) => window.setTimeout(resolve, 700));
          controller.enqueue(new TextEncoder().encode(JSON.stringify({ type: "message", message: reply }) + "\n"));
        }
        controller.enqueue(new TextEncoder().encode(JSON.stringify({ type: "done", messages: replies.length, status: { ...status, bot_streak: replies.length } }) + "\n"));
        controller.close();
      } });
      return new Response(stream, { headers: { "Content-Type": "application/x-ndjson" } });
    }
    if (method === "PUT") {
      Object.assign(room, { name: String(body.name || room.name), members: (body.members as string[]) ?? room.members, max_bot_turns: Number(body.max_bot_turns) || room.max_bot_turns });
      return json({ room });
    }
    if (method === "DELETE") {
      demoRooms.splice(demoRooms.indexOf(room), 1);
      demoRoomMessages.delete(room.id);
      return json({ ok: true });
    }
    return json({ room, messages: history, status });
  }
  // 聊天页：演示里每台机器人有几句现成的私聊，发消息回一句固定的话。
  if (path === "/api/assistant/chat") {
    const profile = (method === "GET" ? url.searchParams.get("profile") : String(body.profile || "")) || "demo";
    const history = demoWebChat(profile);
    if (method === "GET") return json({ info: { bot_id: profile, bot_name: "Diana", platform: "onebot-v11", owner_avatar_url: demoGroupAvatar, active_call: { id: "demo-live", started_at: demoLiveCallStarted } }, messages: history });
    const now = Math.floor(Date.now() / 1000);
    history.push({ id: `demo-in-${now}`, role: "user", text: String(body.text || ""), at: now });
    const reply = { id: `demo-out-${now}`, role: "assistant", text: "演示模式里我只会回这一句～真实部署里这就是和我私聊，QQ 上聊过的也在这里。", at: now + 1 };
    history.push(reply);
    const frames = [{ type: "message", message: reply }, { type: "done", replies: 1 }];
    const stream = new ReadableStream({ async start(controller) { await new Promise((resolve) => window.setTimeout(resolve, 1200)); for (const frame of frames) controller.enqueue(new TextEncoder().encode(JSON.stringify(frame) + "\n")); controller.close(); } });
    return new Response(stream, { headers: { "Content-Type": "application/x-ndjson" } });
  }
  // 演示里没有真实的语音服务，页面照常能看；真打电话时 WebSocket 连不上会如实报没接通。
  if (path === "/api/assistant/call" && method === "GET") {
    const profile = url.searchParams.get("profile") || "demo";
    return json({ bot_id: profile, bot_name: "Diana", platform: "onebot-v11", stt: true, tts: true });
  }
  if (path === "/api/browser-box/status" && method === "GET") return json(demoBrowserBoxStatus());
  // 打开浏览器页会自动拉起；演示里不起进程，照实回「没在跑」，别让页面弹错。
  if (path === "/api/browser-box/start" && method === "POST") return json({ status: demoBrowserBoxStatus() });
  if (path === "/api/browser-box/settings" && method === "PUT") {
    demoBrowserBoxSettings = { ...demoBrowserBoxSettings, ...(body as unknown as BrowserBoxSettings) };
    return json({ settings: demoBrowserBoxSettings, status: demoBrowserBoxStatus() });
  }
  // 浏览器控制：演示里给一条已连接的扩展和一把令牌，否则这一页全是空状态，
  // 看不出授权边界长什么样。写操作在演示里始终关着。
  if (path === "/api/desktop-control/status") return json({ policy: demoDesktopPolicy, ready: demoDesktopPolicy.enabled && !demoDesktopTakeover, takeover: demoDesktopTakeover, permissions: demoDesktopPolicy.enabled ? demoDesktopPermissions : undefined, authorize: { name: "Diana", path: "/Applications/Diana/Diana.app", bundle: true }, helper_configured: true, executor: demoDesktopPolicy.enabled ? "cua-driver 0.38.0" : "", detail: "演示环境不连接真实桌面", connections: demoDesktopPolicy.enabled ? [{id:"local-demo", takeover:demoDesktopTakeover}] : [] });
  if (path === "/api/desktop-control/jobs") return json({ jobs: demoDesktopJobs });
  if (path === "/api/desktop-control/permissions/request" && method === "POST") { if (body.kind === "accessibility") demoDesktopPermissions.accessibility = true; else demoDesktopPermissions.screen_recording = true; return json({ permissions: demoDesktopPermissions, opened: true, authorize: { name: "Diana", path: "/Applications/Diana/Diana.app", bundle: true } }); }
  if (path === "/api/desktop-control/reconnect" && method === "POST") return json({ ready: demoDesktopPolicy.enabled, executor: "cua-driver 0.38.0" });
  if (path === "/api/desktop-control/policy" && method === "PUT") { demoDesktopPolicy = { ...demoDesktopPolicy, ...(body as unknown as typeof demoDesktopPolicy) }; return json({ policy: demoDesktopPolicy }); }
  if (path === "/api/desktop-control/takeover" && method === "POST") { demoDesktopTakeover = Boolean(body.active); return json({active:demoDesktopTakeover}); }
  if (path.startsWith("/api/desktop-control/jobs/") && method === "POST") {
    const action = path.split("/").pop() || "";
    const next: Record<string,string> = {pause:"paused", resume:"running", confirm:"running", cancel:"cancelled"};
    if (next[action]) demoDesktopJobs = demoDesktopJobs.map(j => ({...j,status:next[action],wait_reason:""}));
    return json({job:demoDesktopJobs[0]});
  }
  if (path === "/api/browser-control/status" && method === "GET")
    return json({
      policy: demoBrowserControlPolicy,
      tokens: demoBrowserControlTokens,
      connections: [
        {
          id: "bc-demo-1",
          token_id: demoBrowserControlTokens[0]?.id ?? "bct-demo",
          token_name: demoBrowserControlTokens[0]?.name ?? "演示浏览器",
          extension_id: "abcdefghijklmnopabcdefghijklmnop",
          extension_name: "Diana 浏览器控制",
          browser: "Chromium",
          browser_version: "141",
          label: "演示台式机 Chrome",
          connected_at: before(30),
          last_seen_at: before(1),
          takeover: false,
          allowed_tabs: 2,
          commands: 7
        }
      ],
      ready: demoBrowserControlPolicy.enabled,
      endpoint: "/browser-control/v1/socket",
      protocol: 1
    });
  if (path === "/api/browser-control/policy" && method === "PUT") {
    demoBrowserControlPolicy = { ...demoBrowserControlPolicy, ...(body as unknown as typeof demoBrowserControlPolicy) };
    return json({ policy: demoBrowserControlPolicy });
  }
  if (path === "/api/browser-control/tokens" && method === "GET") return json({ tokens: demoBrowserControlTokens });
  if (path === "/api/browser-control/tokens" && method === "POST") {
    const token = {
      id: `bct-${Date.now()}`,
      name: String(body.name ?? "未命名"),
      prefix: "dianabx_demo0000",
      created_at: new Date().toISOString()
    };
    demoBrowserControlTokens = [token, ...demoBrowserControlTokens];
    return json({ token, plaintext: "dianabx_demo000000000000000000000000000000000000000000000000000000000000" });
  }
  if (path.startsWith("/api/browser-control/tokens/") && method === "DELETE") {
    const tokenID = decodeURIComponent(path.split("/").pop() ?? "");
    const removed = demoBrowserControlTokens.find((item) => item.id === tokenID);
    demoBrowserControlTokens = demoBrowserControlTokens.filter((item) => item.id !== tokenID);
    return json({ token: removed ?? { id: tokenID, name: "", prefix: "", created_at: new Date().toISOString() } });
  }
  if (path.startsWith("/api/browser-control/connections/")) return json({ ok: true, active: Boolean(body.active) });
  if (path === "/api/health") return json({ status: "ok", started_at: demoStats.started_at, uptime_seconds: demoStats.uptime_seconds, version: "v0.8.6-demo", repository: "SuInk/Diana", repository_url: "https://github.com/SuInk/Diana" });
  if (path === "/api/stats") return json(demoStats);
  // 三个窗口互相包含（1h ⊂ 12h ⊂ 24h），演示数据也照这个关系给，不然切来切去数字会倒挂。
  if (path === "/api/stats/ranges") {
    const until = new Date().toISOString();
    const ranges = [
      { id: "1h", minutes: 60, messages: 41, handled: 33, errors: 0, avg_reply_ms: 4_820, replies_measured: 33, calls: 37, input: 118_420, output: 9_260, total: 127_680, cached: 68_310 },
      { id: "12h", minutes: 720, messages: 486, handled: 372, errors: 3, avg_reply_ms: 5_140, replies_measured: 372, calls: 296, input: 921_540, output: 71_880, total: 993_420, cached: 534_260 },
      { id: "24h", minutes: 1440, messages: 908, handled: 694, errors: 5, avg_reply_ms: 5_260, replies_measured: 694, calls: 508, input: 1_602_310, output: 124_970, total: 1_727_280, cached: 928_640 }
    ].map((entry) => ({
      id: entry.id,
      since: before(entry.minutes),
      until,
      messages: entry.messages,
      handled: entry.handled,
      errors: entry.errors,
      avg_reply_ms: entry.avg_reply_ms,
      replies_measured: entry.replies_measured,
      usage: {
        since: before(entry.minutes),
        until,
        recorded_calls: entry.calls,
        input_tokens: entry.input,
        output_tokens: entry.output,
        total_tokens: entry.total,
        cached_input_tokens: entry.cached,
        usage_missing_calls: 0,
        failed_calls: Math.round(entry.calls * 0.012),
        breakdown: demoUsageBreakdown({
          calls: entry.calls, input_tokens: entry.input, output_tokens: entry.output,
          cached_input_tokens: entry.cached, total_tokens: entry.total, missing_usage_calls: 0
        })
      }
    }));
    return json({ until, ranges });
  }
  if (path === "/api/stats/overview") {
    const rng = url.searchParams.get("range") ?? "today";
    const profileId = url.searchParams.get("profile_id") ?? "";
    const botFactor = profileId === "bot-onebot" ? 0.75 : profileId === "bot-telegram" ? 0.25 : profileId ? 0.1 : 1;
    const spanMinutesMap: Record<string, number> = {
      today: 960,
      "1h": 60,
      "12h": 720,
      "24h": 1440,
      "7d": 10_080,
      "30d": 43_200,
      "90d": 129_600,
      "365d": 525_600,
      custom: 10_080
    };
    const rawSince = url.searchParams.get("since") ?? "";
    const rawUntil = url.searchParams.get("until") ?? "";
    const parsedSince = rawSince ? new Date(rawSince) : null;
    const parsedUntil = rawUntil ? new Date(rawUntil) : null;
    const customMinutes =
      parsedSince && parsedUntil && !Number.isNaN(parsedSince.getTime()) && !Number.isNaN(parsedUntil.getTime()) && parsedUntil > parsedSince
        ? Math.max(60, Math.round((parsedUntil.getTime() - parsedSince.getTime()) / 60_000))
        : 0;
    const spanMinutes = customMinutes || (spanMinutesMap[rng] ?? 1440);
    const scale = Math.max(0.05, spanMinutes / 1440) * botFactor;
    const untilDate = customMinutes && parsedUntil ? parsedUntil : new Date();
    const sinceDate = customMinutes && parsedSince ? parsedSince : new Date(untilDate.getTime() - spanMinutes * 60_000);
    const messages = Math.max(1, Math.round(1180 * scale));
    const handled = Math.max(1, Math.round(312 * scale));
    const eventErrors = Math.max(0, Math.round(Math.min(18, 2 * Math.sqrt(scale))));
    const calls = Math.max(1, Math.round(480 * scale));
    const failedCalls = Math.max(0, Math.round(calls * 0.014));
    const recoveredCalls = Math.ceil(failedCalls * 0.65);
    const input = Math.round(1_520_000 * scale);
    const output = Math.round(118_000 * scale);
    const cached = Math.round(input * 0.58);
    const totalTokens = input + output;
    const appErrors = Math.max(0, Math.round(Math.min(12, 1.5 * Math.sqrt(scale))));
    const breakdown = demoUsageBreakdown({
      calls,
      input_tokens: input,
      output_tokens: output,
      cached_input_tokens: cached,
      total_tokens: totalTokens,
      missing_usage_calls: 0,
      failed_calls: failedCalls
    });
    const activeGroupSource = profileId === "bot-telegram" ? telegramGroups : groups;
    const groupStats = activeGroupSource.map((grp, idx) => {
      const share = Math.max(0.08, 0.45 - idx * 0.11);
      const gIn = Math.round(input * share);
      const gOut = Math.round(output * share);
      return {
        profile_id: grp.bot_profile_id ?? (profileId || "bot-onebot"),
        platform: profileId === "bot-telegram" ? "telegram" : "onebot-v11",
        group_id: grp.group_id,
        group_name: grp.group_name,
        messages: Math.max(1, Math.round(messages * share)),
        handled: Math.max(1, Math.round(handled * share)),
        errors: idx === 0 && eventErrors > 0 ? 1 : 0,
        recorded_calls: Math.max(1, Math.round(calls * share)),
        failed_calls: idx === 0 ? Math.min(failedCalls, 2) : 0,
        input_tokens: gIn,
        output_tokens: gOut,
        cached_input_tokens: Math.round(gIn * 0.58),
        total_tokens: gIn + gOut
      };
    });
    return json({
      range: rng,
      utc_offset: "+08:00",
      current: {
        since: sinceDate.toISOString(),
        until: untilDate.toISOString(),
        messages,
        handled,
        not_replied: Math.max(0, messages - handled - eventErrors),
        pending: 0,
        errors: eventErrors,
        active_groups: groupStats.length,
        active_users: Math.max(2, Math.round(28 * Math.min(4, Math.sqrt(scale * 4)))),
        avg_reply_ms: 5_180,
        replies_measured: handled,
        app_error_logs: appErrors,
        usage: {
          since: sinceDate.toISOString(),
          until: untilDate.toISOString(),
          recorded_calls: calls,
          input_tokens: input,
          output_tokens: output,
          total_tokens: totalTokens,
          cached_input_tokens: cached,
          usage_missing_calls: 0,
          failed_calls: failedCalls,
          recovered_calls: recoveredCalls,
          duration_ms: Math.round((output * 1000) / 56.4),
          output_tokens_per_second: 56.4,
          avg_ttft_ms: 640,
          ttft_calls: calls,
          breakdown
        }
      },
      previous: {
        since: new Date(sinceDate.getTime() - spanMinutes * 60_000).toISOString(),
        until: sinceDate.toISOString(),
        messages: Math.round(messages * 0.91),
        handled: Math.round(handled * 0.88),
        errors: Math.max(0, eventErrors - 1),
        avg_reply_ms: 5_460,
        replies_measured: Math.round(handled * 0.88),
        recorded_calls: Math.round(calls * 0.9),
        failed_calls: Math.max(0, failedCalls - 1),
        total_tokens: Math.round(totalTokens * 0.89),
        app_error_logs: appErrors
      },
      groups: groupStats,
      errors: {
        event_errors: eventErrors,
        llm_failed_calls: failedCalls,
        llm_recovered_calls: recoveredCalls,
        app_error_logs: appErrors,
        categories: [
          ...(failedCalls > 0
            ? [{ source: "llm", key: "llm:gpt-6.2-sol", label: "模型调用失败 · gpt-6.2-sol", model: "gpt-6.2-sol", purpose: "reply", action: "llm_call_failed", count: failedCalls, recovered_count: recoveredCalls, latest_at: before(9), sample: "429 Too Many Requests: rate limit exceeded（模拟数据）" }]
            : []),
          ...(eventErrors > 0
            ? [{ source: "event", key: "event:processing_error", label: "消息处理异常 · 消息处理失败", action: "processing_error", count: eventErrors, latest_at: before(84), sample: "upstream request timed out: 504 Gateway Timeout（模拟数据）" }]
            : []),
          ...(appErrors > 0
            ? [{ source: "log", key: "log:delivery_retry", label: "运行错误 · delivery_retry", action: "delivery_retry", count: appErrors, latest_at: before(240), sample: "原始错误：temporary network failure（模拟数据）" }]
            : [])
        ],
        recent: [
          ...(failedCalls > 0
            ? [{ id: "llm-call-004", at: before(9), source: "llm", action: "llm_call_failed", message: "模型「gpt-6.2-sol」调用失败", detail: "429 Too Many Requests: rate limit exceeded（模拟数据）", model: "gpt-6.2-sol", provider: "openai_compatible", purpose: "reply", group_id: "100200301", group_name: "周末摸鱼群", recovered: true }]
            : []),
          ...(eventErrors > 0
            ? [{ id: "demo-event-err-1", at: before(84), source: "event", outcome: "processing_error", message: "消息处理失败：upstream request timed out: 504 Gateway Timeout（模拟数据）", detail: "upstream request timed out: 504 Gateway Timeout（模拟数据）", profile_id: "bot-onebot", group_id: "100200301", group_name: "周末摸鱼群", message_id: "demo-7150" }]
            : []),
          ...(appErrors > 0
            ? [{ id: "log-error-1", at: before(240), source: "log", action: "delivery_retry", message: "一次模拟发送失败，重试后已恢复", detail: "原始错误：temporary network failure（模拟数据）" }]
            : [])
        ]
      }
    });
  }
  if (path === "/api/stats/latency") return json(demoLatency());
  if (path === "/api/stats/activity") return json(demoActivity(url.searchParams.get("group_id") ?? ""));

  if (path === "/api/assistant/model-health/reset" && method === "POST") {
    return json({ cleared: 1, health: { checked_at: new Date().toISOString(), candidates: [], calls: [] } });
  }
  if (path === "/api/assistant/model-health" && method === "GET") {
    return json({
      checked_at: new Date().toISOString(),
      // 一条在冷却的候选，好让模型分配一览里能看到黄点。
      candidates: [{ profile_id: "llm-vision", model: "gpt-6.2-sol", failure_count: 3, last_failure_at: before(4), cooldown_until: new Date(Date.now() + 6 * 60_000).toISOString() }],
      calls: [
        { profile_id: "llm-chat", model: "gpt-6.2-sol", at: before(2), ok: true },
        { profile_id: "llm-vision", model: "gpt-6.2-sol", at: before(47), ok: true },
        { profile_id: "llm-intent", model: "gpt-6.1-terra", at: before(1), ok: false }
      ]
    });
  }
  if (path === "/api/llm/config/export") return json(llmConfig);
  if (path === "/api/llm/replay" && method === "POST") {
    return json({ model: body.model, text: "（演示）今天更新了事件记录、仓库订阅和会话隔离。", duration_ms: 1240, usage: { total_tokens: 186 } });
  }
  if (path === "/api/assistant/simulation/context" && method === "POST") {
    const bot = body.profile_id ? assistantConfig.profiles?.find(p => p.id === body.profile_id) : undefined;
    return json({
      platform: body.platform, name: bot?.name || "Diana", group_applied: false, prompt: bot?.system_prompt || "你是 Diana，请自然地参与对话。",
      model: bot?.model_roles?.chat?.model, provider_profile_id: bot?.model_roles?.chat?.profile_id
    });
  }
  if (path === "/api/assistant/simulation" && method === "POST") {
    const platform = String(body.platform);
    const telegram = platform === "telegram";
    const onebot = platform === "onebot-v11" || platform === "onebot-v11-ext";
    const group = body.kind === "group";
    const ids = body.message_ids as number[];
    const last = ids[ids.length - 1];
    const actions = [];
    const warnings = [];
    const source = body.alias ? String(body.text).split(String(body.alias)).join(String(last)) : String(body.text);
    const react = source.match(/<react\b([^>]*)>/i);
    if (react) {
      const target = Number(react[1].match(/id="(\d+)"/)?.[1] ?? last);
      if (telegram && ids.includes(target)) {
        const emoji = react[1].match(/emoji="([^"]+)"/)?.[1] || "👍";
        actions.push({
          action: "setMessageReaction", reaction: emoji,
          params: { chat_id: group ? "-10020090001" : body.user_id, message_id: target, reaction: [{ type: "emoji", emoji }] },
          result: { status: "ok", simulated: true, data: {} }
        });
      } else if (onebot && group && ids.includes(target)) {
        actions.push({
          action: "set_msg_emoji_like", params: { message_id: target, emoji_id: react[1].match(/emoji="(\d+)"/)?.[1], set: true },
          result: { status: "ok", retcode: 0, data: {} }
        });
      } else warnings.push("当前会话不支持这个表情或找不到对应消息");
    }
    let next = (last ?? 10000) + 1;
    for (const part of source.split(/<\/message>|\n\n/i)) {
      const quote = part.match(/<(?:diana-)?quote id="(\d+)"/i)?.[1];
      const text = part.replace(/<\/?(?:react|message|(?:diana-)?quote|silent)\b[^>]*>/gi, "").trim();
      if (!text) continue;
      if (!onebot) {
        const reply = quote && ids.includes(Number(quote)) ? quote : undefined;
        const requests: Record<string, [string, Record<string, unknown>]> = {
          telegram: ["sendMessage", { chat_id: group ? "-10020090001" : body.user_id, text, reply_parameters: reply ? { message_id: Number(reply) } : undefined }],
          "qq-official": [group ? "/v2/groups/90001/messages" : "/v2/users/20001/messages", { msg_id: last, content: text, msg_type: 0 }],
          weixin: ["ilink/bot/sendmessage", { msg: { to_user_id: body.user_id, item_list: [{ text_item: { text } }] } }],
          imessage: ["/api/v1/message/text", { message: text, method: "apple-script" }],
          local: ["本地消息", { text, reply_id: reply }]
        };
        const [action, params] = requests[platform] ?? ["模拟文字", { text }];
        actions.push({
          action, params, display_text: text, reply_id: telegram || platform === "local" ? reply : undefined,
          result: { status: "ok", simulated: true, data: { message_id: next++ } }
        });
        continue;
      }
      const message = [];
      if (quote && ids.includes(Number(quote))) message.push({ type: "reply", data: { id: quote } });
      message.push({ type: "text", data: { text } });
      actions.push({
        action: group ? "send_group_msg" : "send_private_msg",
        params: group ? { group_id: 90001, message } : { user_id: Number(body.user_id), message },
        result: { status: "ok", retcode: 0, data: { message_id: next++ } }
      });
    }
    if (!actions.length && !warnings.length) warnings.push("没有可发送的文字或表情回应");
    return json({ actions, warnings });
  }
  if (path === "/api/llm/config" && method === "GET") return json(llmConfig);
  if (path === "/api/llm/builtin-embedding") return json({ state: "downloading", downloaded: 41_000_000, total: 95_827_648 });
  if (path === "/api/llm/config" && method === "POST") {
    const incoming = body as unknown as LLMConfig;
    const profiles = [...(llmConfig.profiles ?? [])];
    const model = incoming.models?.find(model => model.id === incoming.model);
    const window = incoming.context_window_tokens || model?.context_window_override || 128_000;
    const saved: LLMConfig = {
      ...incoming, id: incoming.id || `llm-${Date.now()}`, api_key_configured: true,
      models: incoming.models ?? modelCatalog,
      effective_context_window_tokens: window,
      effective_max_context_tokens: incoming.max_context_tokens ? Math.min(incoming.max_context_tokens, window) : window,
      context_window_source: incoming.context_window_tokens ? "user" : model?.context_window_override ? "model" : "fallback",
      catalog_context_window_tokens: model?.context_window_tokens
    };
    const index = profiles.findIndex((profile) => profile.id === saved.id);
    if (index >= 0) profiles[index] = saved; else profiles.push(saved);
    llmConfig = { ...llmConfig, profiles };
    return json(llmConfig);
  }
  if (path === "/api/llm/config/refresh-models") {
    // 演示：上游多了一个新模型。preview 只返回、不保存；确认时带 add 才加进去。
    const id = String(body.id ?? "");
    const fresh = { id: "gpt-6.2-astra", input_modalities: ["text", "image", "pdf"], output_modalities: ["text"], context_window_tokens: 1_050_000 };
    const target = (llmConfig.profiles ?? []).find((profile) => profile.id === id);
    const isNew = !(target?.models ?? []).some((model) => model.id === fresh.id);
    if (body.preview) return json({ ...llmConfig, added_models: isNew ? [fresh] : [] });
    const add = Array.isArray(body.add) ? body.add : [];
    const added = isNew && add.includes(fresh.id) ? [fresh] : [];
    llmConfig = {
      ...llmConfig,
      profiles: (llmConfig.profiles ?? []).map((profile) => profile.id === id
        ? { ...profile, models: [...(profile.models ?? []), ...added], models_synced_at: new Date().toISOString() }
        : profile)
    };
    return json({ ...llmConfig, added_models: added });
  }
  const llmAction = path.match(/^\/api\/llm\/config\/(activate|clone|delete|reorder)$/)?.[1];
  if (llmAction) return json(mutateLLM(llmAction, body));
  if (path === "/api/llm/config/import") { llmConfig = { ...llmConfig, ...(body as unknown as Partial<LLMConfig>) }; return json(llmConfig); }
  if (path === "/api/llm/models") return json({ models: modelCatalog });
  if (path === "/api/llm/test") {
    if (body.mode === "image") {
      const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="1024" height="1024"><rect width="1024" height="1024" fill="#20242a"/><circle cx="512" cy="430" r="230" fill="#c44c7d"/><path d="M330 360 390 170 475 340M549 340 635 170 695 360" fill="#c44c7d"/><circle cx="440" cy="430" r="22" fill="#fff"/><circle cx="584" cy="430" r="22" fill="#fff"/><path d="M430 560 Q512 620 594 560" fill="none" stroke="#fff" stroke-width="18" stroke-linecap="round"/><text x="512" y="850" text-anchor="middle" fill="#fff" font-family="sans-serif" font-size="42">Diana 生图测试 · 模拟结果</text></svg>`;
      return json({ provider: "openai_compatible", model: "gpt-image-2.6-sunburst", images: [`data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`] });
    }
    return json({ provider: "openai_compatible", model: String(body.model ?? "gpt-6.2-sol"), text: "模型测试通过。这是 Pages 演示模式返回的模拟结果，不会消耗真实 Token。", usage: { input_tokens: 36, output_tokens: 24, total_tokens: 60 } });
  }

  if (path === "/api/assistant/stickers/facets") return json(demoStickerFacets(url.searchParams));
  if (path === "/api/assistant/stickers/cleanup" && method === "POST") {
    const matched = demoFilterStickers(url.searchParams);
    const result = { stickers: matched.length, removed: matched.length, dry_run: url.searchParams.get("dry_run") === "true" };
    if (!result.dry_run) {
      const hashes = new Set(matched.map((item) => item.hash));
      demoStickers = demoStickers.filter((item) => !hashes.has(item.hash));
    }
    return json(result);
  }
  if (path === "/api/assistant/stickers/import" && method === "POST") {
    const added: DemoSticker = { hash: demoStickerHash("3a"), summary: "冲鸭", description: "小鸭子迈步向前冲，给人打气。", tags: ["加油", "冲"], category: "动物", kind: "imported", sessions: 1, last_seen: new Date().toISOString(), sent_count: 0, sources: ["imported"] };
    const duplicate = demoStickers.some((item) => item.hash === added.hash);
    if (!duplicate) demoStickers = [added, ...demoStickers];
    return json({ images: 1, imported: duplicate ? 0 : 1, duplicate: duplicate ? 1 : 0, skipped: 0, profiles: [url.searchParams.get("profile") || "demo"] });
  }
  const stickerHash = path.match(/^\/api\/assistant\/stickers\/([0-9a-f]{64})$/)?.[1];
  if (stickerHash && method === "DELETE") {
    const count = demoStickers.length;
    demoStickers = demoStickers.filter((item) => item.hash !== stickerHash);
    return count === demoStickers.length ? json({ error: "表情包不存在" }, 404) : json({ removed: 1 });
  }
  if (path === "/api/assistant/stickers") {
    const items = demoFilterStickers(url.searchParams);
    const sort = url.searchParams.get("sort");
    const activity = (item: DemoSticker) => Math.max(Date.parse(item.last_seen), item.last_sent ? Date.parse(item.last_sent) : 0);
    const recent = (a: DemoSticker, b: DemoSticker) => Date.parse(b.last_seen) - Date.parse(a.last_seen);
    const sent = (item: DemoSticker) => item.last_sent ? Date.parse(item.last_sent) : 0;
    items.sort((a, b) => {
      let order = recent(a, b);
      if (sort === "idle") order = activity(a) - activity(b);
      else if (sort === "oldest") order = -recent(a, b);
      else if (sort === "recent_used") order = sent(b) - sent(a) || recent(a, b);
      else if (sort === "most_sent") order = b.sent_count - a.sent_count || recent(a, b);
      else if (sort === "least_sent") order = a.sent_count - b.sent_count || recent(a, b);
      return order || a.hash.localeCompare(b.hash);
    });
    const offset = Number(url.searchParams.get("offset") ?? 0);
    const limit = Number(url.searchParams.get("limit") ?? 48);
    return json({ items: items.slice(offset, offset + limit), total: items.length });
  }
  if (path === "/api/assistant/platforms") return json({ platforms });
  if (path === "/api/assistant/prompts") return json(demoPromptCatalog);
  if (path === "/api/assistant/prompts/export" && method === "POST") return json({ yaml: demoRenderPromptFile((body.overrides as Record<string, string>) ?? {}) });
  if (path === "/api/assistant/prompts/participation-preview" && method === "POST") return json(demoParticipationPreview(body));
  if (path === "/api/assistant/prompts/import" && method === "POST") {
    const result = demoParsePromptFile(String(body.source ?? ""));
    return "error" in result ? json(result, 400) : json(result);
  }
  if (path === "/api/assistant/agent-defaults")
    return json({
      agent_box_status: { available: false, reason: "Linux 上工作区容器只用 rootless Docker（见 docs/workbox.md），当前守护进程以 root 运行" },
      agent_safe_mode: demoAgentSafeMode
    });
  if (path === "/api/assistant/agent-mode/impact") return json({ running_coding_jobs: 1, held_tasks: 2 });
  if (path === "/api/assistant/config/defaults" && method === "GET") return json({
    reply_filter_rules: [
      String.raw`</?diana-[^<>\n]*>`,
      String.raw`\[\[?/?[A-Z]+_(REPLY|LINES|REFUSE)_[A-Z]+\]\]?`,
      String.raw`<sticker>[^<>\n]*</sticker>`,
    ],
    reply_split_rules: [String.raw`（([ \t\x{3000}]*)(?:[^\s\x{3000}）][ \t\x{3000}]*){4,}$`],
    platform: url.searchParams.get("platform") || "onebot-v11", enabled: true, owner_login_enabled: true,
    onebot_transport: "reverse_ws", onebot_reverse_ws_endpoint: "ws://127.0.0.1:18080/onebot/v11/ws",
    group_triggers: ["Diana", "diana"], private_admission: { mode: "owner_only" }, request_timeout_ms: 60000, model_request_timeout_ms: 0, agent_enabled: true, agent_mode: "standard",
    sticker_reply_order: "before"
  });
  if (path === "/api/assistant/config" && method === "GET") return json(assistantConfig);
  // 演示站不连腾讯：给一张占位码，第二轮轮询就当作已在手机上确认。
  if (path === "/api/assistant/weixin/login" && method === "POST") {
    const placeholder = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 29 29"><rect width="29" height="29" fill="#fff"/><path d="M1 1h7v7H1zM21 1h7v7h-7zM1 21h7v7H1z" fill="none" stroke="#000" stroke-width="2"/><path d="M11 3h2v2h-2zM15 9h3v3h-3zM11 13h2v4h-2zM19 15h4v2h-4zM13 21h3v3h-3zM23 21h3v5h-3z"/></svg>`;
    return json({ session_id: "demo-weixin", status: "wait", message: "演示模式：这是一张占位二维码，稍后会自动确认", qrcode_image: `data:image/svg+xml;base64,${btoa(placeholder)}`, qrcode_url: "https://liteapp.weixin.qq.com/q/demo" });
  }
  if (path === "/api/assistant/weixin/login/poll" && method === "POST") {
    await new Promise((resolve) => window.setTimeout(resolve, 1500));
    const id = String(body.profile_id ?? "");
    assistantConfig.profiles = (assistantConfig.profiles ?? []).map((profile) => profile.id === id
      ? { ...profile, weixin_bot_id: "demo-bot@im.bot", weixin_user_id: "demo-owner@im.wechat", weixin_bot_token_configured: true, owner_id: profile.owner_id || "demo-owner@im.wechat" }
      : profile);
    const focused = assistantConfig.profiles.find((profile) => profile.id === id);
    return json({ session_id: "demo-weixin", status: "confirmed", message: "登录成功", config: { ...assistantConfig, ...focused, profiles: assistantConfig.profiles } });
  }
  if (path === "/api/assistant/weixin/logout" && method === "POST") {
    const id = String(body.profile_id ?? "");
    assistantConfig.profiles = (assistantConfig.profiles ?? []).map((profile) => profile.id === id
      ? { ...profile, weixin_bot_id: "", weixin_user_id: "", weixin_bot_token_configured: false }
      : profile);
    const focused = assistantConfig.profiles.find((profile) => profile.id === id);
    return json({ ...assistantConfig, ...focused, profiles: assistantConfig.profiles });
  }
  if (["/api/assistant/config", "/api/assistant/config/new"].includes(path) && method === "POST") {
    const incoming = body as unknown as BotProfileConfig;
    const profiles = [...(assistantConfig.profiles ?? [])];
    const saved = { ...incoming, id: (path === "/api/assistant/config/new" ? undefined : incoming.id) || `bot-${Date.now()}` };
    const index = profiles.findIndex((profile) => profile.id === saved.id);
    if (index >= 0) profiles[index] = saved; else profiles.push(saved);
    assistantConfig = { ...assistantConfig, ...saved, profiles };
    return json(assistantConfig);
  }
  if (path === "/api/assistant/config/message-relays") { assistantConfig.message_relays = Array.isArray(body.relays) ? body.relays : []; return json(assistantConfig); }
  if (path === "/api/assistant/config/system-prompt") {
    const profiles = (assistantConfig.profiles ?? []).map((profile) => profile.id === body.profile_id ? { ...profile, system_prompt: String(body.system_prompt ?? "").trim() } : profile);
    assistantConfig = { ...assistantConfig, profiles };
    return json(assistantConfig);
  }
  if (path === "/api/assistant/config/profile-enabled") {
    const profiles = [...(assistantConfig.profiles ?? [])];
    const index = profiles.findIndex((profile) => profile.id === body.profile_id);
    if (index >= 0) { profiles[index] = { ...profiles[index], enabled: body.enabled !== false }; assistantConfig = { ...assistantConfig, profiles }; }
    return json(assistantConfig);
  }
  if (path === "/api/assistant/config/profiles-enabled") {
    assistantConfig = { ...assistantConfig, profiles: (assistantConfig.profiles ?? []).map((profile) => ({ ...profile, enabled: body.enabled !== false })) };
    return json(assistantConfig);
  }
  if (path.startsWith("/api/assistant/config/") && method === "POST") return json(assistantConfig);
  if (path === "/api/assistant/status") return json(demoStatus);
  if (path === "/api/assistant/start") { demoStatus.running = true; return json(demoStatus); }
  if (path === "/api/assistant/stop") { demoStatus.running = false; return json(demoStatus); }
  if (path === "/api/assistant/features") return json({ group_test: true });
  // 回补在演示里不做任何事，但要有个回应：按钮从机器人配置挪到运行记录之后，
  // 演示站点一点它就弹「未授权」，看起来像是这一页坏了。
  if (path === "/api/assistant/backfill") return json({ requested: true, window_hours: 24 });
  if (path === "/api/assistant/group-test") return json({ group_id: String(body.group_id ?? url.searchParams.get("group_id") ?? ""), message: String(body.message ?? "模拟通道测试"), message_id: "demo-group-test", sent: true, send_result: { status: "ok" }, channel: demoStatus.channel, recent_events: demoStatus.recent_events, status: demoStatus });

  if (path === "/api/assistant/plugins/dependencies")
    return json({
      resolver: dependencies,
      plugins: {
        "official.nonebot-plugin-resolver-go": dependencies,
        "core.browser-renderer": browserDependencies,
        group_relations: browserDependencies.filter((dep) => dep.name === "cjk-font"),
        "official.call-plugin": [{ ...dependencies[0], purpose: "把机器人说的话转成 QQ 通话能播的声音" }]
      }
    });
  if (path === "/api/assistant/plugins/dependencies/cjk-font/install") {
    const font = browserDependencies.find((dep) => dep.name === "cjk-font")!;
    font.available = true;
    font.detail = "Noto Sans CJK SC（演示）";
    return json({ dependency: font, plugins: { "core.browser-renderer": browserDependencies, group_relations: [font] } });
  }
  if (path.startsWith("/api/assistant/plugins/dependencies/") && path.endsWith("/install")) return json({ dependency: dependencies[0], resolver: dependencies });
  if (path === "/api/assistant/reply-context") {
    // 示意数据：块的种类和先后照后端 replyContextSegments 的分法，大小是演示用的量级。
    const segments = [
      {name: "工具定义", kind: "prefix", tokens: 1254, new_tokens: 0},
      {name: "头部（人设、规则）", kind: "prefix", tokens: 9210, new_tokens: 0},
      {name: "Runner 系统提示", kind: "prefix", tokens: 6701, new_tokens: 0},
      {name: "常驻资料", kind: "prefix", tokens: 1641, new_tokens: 0},
      {name: "最近消息", kind: "history", tokens: 12840, new_tokens: 12840},
      {name: "记忆与背景", kind: "changing", tokens: 2035, new_tokens: 2035},
      {name: "提示", kind: "changing", tokens: 312, new_tokens: 312},
      {name: "最后消息", kind: "changing", tokens: 96, new_tokens: 96}
    ];
    const total = segments.reduce((sum, segment) => sum + segment.tokens, 0);
    const fresh = segments.reduce((sum, segment) => sum + segment.new_tokens, 0);
    return json({ breakdown: { sessions: 3, rebuilt_sessions: 1, saved_at: new Date(Date.now() - 3 * 60_000).toISOString(), total_tokens: total, new_tokens: fresh, input_tokens: 35120, cached_tokens: 17920, segments, context_window: 128000 } });
  }
  if (path === "/api/assistant/goals/history") {
    return json({ items: [...demoGoals, ...demoGoalHistory] });
  }
  if (path === "/api/assistant/goals") {
    return json({ items: demoGoals });
  }
  const goalAction = path.match(/^\/api\/assistant\/goals\/([^/]+)\/(clear|edit)$/);
  if (goalAction && method === "POST") {
    const goal = demoGoals.find((item) => item.id === decodeURIComponent(goalAction[1]) && !item.finished);
    if (!goal) return json({ error: "目标不存在或已结束" }, 404);
    if (goalAction[2] === "clear") {
      Object.assign(goal, { phase: "cancelled", phase_label: "已结束", finished: true, updated_at: new Date().toISOString() });
    } else {
      goal.goal = String(body.goal || goal.goal);
      goal.updated_at = new Date().toISOString();
    }
    return json({ ok: true });
  }
  if (path === "/api/assistant/agent-residency") {
    if (method === "POST") {
      if (body.reset) {
        residencyListed = false;
        for (const entry of residencyEntries) delete entry.resident;
      } else if (Array.isArray(body.ids)) {
        // 和后端同一个口径：只有名单成员写 resident，其余留空。「不在名单里」由
        // listed 这个标志推出来，不是给每一项写一个 false。
        const listed = new Set(body.ids.map(String));
        residencyListed = true;
        for (const entry of residencyEntries) {
          if (listed.has(entry.id)) entry.resident = true;
          else delete entry.resident;
        }
      } else {
        const entry = residencyEntries.find((item) => item.id === String(body.id ?? ""));
        if (entry) entry.resident = Boolean(body.resident);
      }
      return json({ ok: true });
    }
    return json({ items: residencyEntries, listed: residencyListed });
  }
  if (path === "/api/assistant/extensions") {
    try { return json(extensionDemoResponse(method,url.searchParams.get('profile')||'',body,(assistantConfig.profiles??[]).map(item=>item.id!).filter(Boolean))); }
    catch(error) { return json({error:error instanceof Error?error.message:String(error)},400); }
  }
  if (path === "/api/assistant/plugins") {
    const profile = url.searchParams.get("profile") ?? "";
    return json(plugins.filter((plugin) => !plugin.manifest.internal).map((plugin) => demoPluginForProfile(plugin, profile)));
  }
  if (path === "/api/assistant/plugins/builtin-settings") {
    return json(plugins.filter((plugin) => plugin.manifest.internal && plugin.manifest.settings?.length));
  }
  if (path === "/api/assistant/plugins/repository-publish/drafts") {
    const status = url.searchParams.get("status") ?? "all";
    const expired = (draft: DemoIssueDraft) => new Date(draft.expires_at).getTime() < Date.now();
    if (status === "expired") return json({ drafts: issueDrafts.filter(expired) });
    if (status === "pending") return json({ drafts: issueDrafts.filter((draft) => draft.status === "pending" && !expired(draft)) });
    return json({ drafts: status === "all" ? issueDrafts : issueDrafts.filter((draft) => draft.status === status) });
  }
  if (/^\/api\/assistant\/plugins\/repository-publish\/drafts\/[^/]+$/.test(path) && (method === "PATCH" || method === "DELETE")) {
    const segments = path.split("/");
    const index = issueDrafts.findIndex((item) => item.id === segments[segments.length - 1]);
    if (index < 0) return json({ error: "草稿不存在" }, 400);
    if (method === "DELETE") {
      issueDrafts.splice(index, 1);
      return json({ deleted: true });
    }
    const draft = issueDrafts[index];
    draft.input = {
      title: String(body.title ?? draft.input.title),
      body: String(body.body ?? draft.input.body),
      labels: Array.isArray(body.labels) ? (body.labels as string[]) : draft.input.labels
    };
    draft.updated_at = before(0);
    return json({ draft });
  }
  if (/^\/api\/assistant\/plugins\/repository-publish\/drafts\/[^/]+\/restore$/.test(path) && method === "POST") {
    const segments = path.split("/");
    const draft = issueDrafts.find((item) => item.id === segments[segments.length - 2]);
    if (!draft) return json({ error: "草稿不存在" }, 400);
    draft.status = "pending";
    draft.expires_at = before(-7 * 24 * 60);
    draft.updated_at = before(0);
    draft.confirmation_code = Math.floor(Math.random() * 0xffffff).toString(16).padStart(6, "0");
    return json({ draft });
  }
  if (/^\/api\/assistant\/plugins\/repository-publish\/drafts\/[^/]+\/publish$/.test(path) && method === "POST") {
    const segments = path.split("/");
    const draft = issueDrafts.find((item) => item.id === segments[segments.length - 2]);
    if (!draft) return json({ error: "草稿不存在" }, 400);
    draft.status = "created";
    draft.updated_at = before(0);
    return json({ ok: true, outcome: "created", repository: draft.repository, message: "Issue 已创建。", issue: { number: 618, title: draft.input.title, url: "https://github.com/SuInk/Diana/issues/618", state: "open" } });
  }
  if (path === "/api/assistant/plugins/repository-publish/issues" && method === "POST") {
    const repository = String(body.repository ?? "SuInk/Diana");
    const title = String(body.title ?? "演示 Issue");
    if (!body.allow_duplicate && title.includes("重复")) {
      return json({
        ok: false, outcome: "duplicate_candidate", repository, failure_code: "duplicate_candidate",
        message: "发现标题相似的现有 Issue，请确认是否仍要新建。", requires_confirmation: true,
        confirmation_token: "demo-confirmation-token",
        candidates: [{ number: 24, title: "修复重复消息处理", state: "open", url: "https://github.com/SuInk/Diana/issues/24" }]
      });
    }
    return json({
      ok: true, outcome: "created", repository, message: "GitHub 已创建 Issue。",
      issue: { number: 49, title, state: "open", url: "https://github.com/SuInk/Diana/issues/49" }
    }, 201);
  }
  // 模拟市场的安装流程，手动上传和粘贴链接沿用下方的演示仓库。
  const marketRoute = path.match(/^\/api\/assistant\/plugins\/repo\/(archive\/)?(preview|install)$/);
  if (marketRoute && method === "POST") {
    const archive = url.searchParams.get("filename") ?? "";
    const entry = market.find(item => marketRoute[1] ? !item.repository && archiveName(item) === archive : item.repository && item.repository === body.url);
    if (entry) {
      const { id, name, description, version, permissions } = entry;
      const manifest = { id, name, description, version, permissions, official: false, built_in: false };
      const existing = plugins.find(p => p.manifest.id === id && p.installed);
      const [, , , owner = "", repo = "", , ref = ""] = (entry.repository ?? "").split("/");
      const commit = ref || "d".repeat(64);
      if (marketRoute[2] === "preview") {
        return json({
          manifest, archive, commit, source: { owner, repo, ref },
          permissions: permissions.map(id => demoRepoPluginPreview.permissions.find(p => p.id === id) ?? { id, label: id === "llm:generate" ? "调用模型生成内容" : id }),
          files: ["diana.plugin.json", "SKILL.md"], risk: demoRepoPluginPreview.risk,
          installed: existing && { version: existing.manifest.version, built_in: existing.manifest.built_in }
        });
      }
      const param = (key: string) => marketRoute[1] ? url.searchParams.get(key) : String(body[key]);
      if (param("accept_risk") !== "true" || param("commit") !== commit || (existing && param("replace") !== "true")) {
        return json({ error: "请重新预览并确认安装" }, 400);
      }
      const plugin: PluginState = {
        enabled: true, ...existing, installed: true, manifest,
        repo_source: { id, owner, repo, ref, archive, commit, version, url: owner ? "https://github.com/" + owner + "/" + repo : "", installed_at: before(0) }
      };
      plugins = [...plugins.filter(p => p.manifest.id !== id), plugin];
      demoStatus.plugins = plugins;
      return json(demoPluginForProfile(plugin, ""));
    }
  }
  if (path === "/api/assistant/plugins/repo/preview" && method === "POST") {
    if (!String(body.url ?? "").includes("github.com")) return json({ error: "只支持 github.com 仓库链接" }, 400);
    return json(demoRepoPluginPreview);
  }
  if (path === "/api/assistant/plugins/repo/install" && method === "POST") {
    if (!body.accept_risk) return json({ error: "未确认安装风险" }, 400);
    let plugin = plugins.find((item) => item.manifest.id === demoRepoPlugin.manifest.id);
    if (!plugin) {
      plugin = { ...demoRepoPlugin, profile_enabled: Object.fromEntries((assistantConfig.profiles ?? []).map((profile) => [profile.id!, true])) };
      plugins = [...plugins, plugin];
      demoStatus.plugins = plugins;
    }
    plugin.installed = true;
    plugin.repo_source = demoRepoPluginSource;
    return json(demoPluginForProfile(plugin, ""));
  }
  if (path === "/api/assistant/plugins/repo/archive/preview" && method === "POST") {
    const filename = url.searchParams.get("filename") ?? "";
    if (!/\.(zip|tar\.gz|tgz)$/i.test(filename)) return json({ error: "只支持 .zip 或 .tar.gz 格式的插件压缩包" }, 400);
    return json({
      ...demoRepoPluginPreview,
      source: { owner: "", repo: "" },
      archive: filename,
      commit: "9b1e4f0c7a2d6e8f3b5c1a9d7e2f4b6c8a0d3e5f7b9c1d3e5f7a9b1c3d5e7f9a",
      risk: { ...demoRepoPluginPreview.risk, warnings: [...demoRepoPluginPreview.risk.warnings, "压缩包的来源无法由 Diana 核实，请确认它来自你信任的作者；之后要更新，需要重新上传新版压缩包。"] }
    });
  }
  if (path === "/api/assistant/plugins/repo/archive/install" && method === "POST") {
    if (url.searchParams.get("accept_risk") !== "true") return json({ error: "未确认安装风险" }, 400);
    let plugin = plugins.find((item) => item.manifest.id === demoRepoPlugin.manifest.id);
    if (!plugin) {
      plugin = { ...demoRepoPlugin, profile_enabled: Object.fromEntries((assistantConfig.profiles ?? []).map((profile) => [profile.id!, true])) };
      plugins = [...plugins, plugin];
      demoStatus.plugins = plugins;
    }
    plugin.installed = true;
    plugin.repo_source = {
      id: demoRepoPlugin.manifest.id, owner: "", repo: "", url: "", version: demoRepoPlugin.manifest.version,
      archive: url.searchParams.get("filename") ?? "plugin.zip", commit: String(url.searchParams.get("commit") ?? ""), installed_at: before(0)
    };
    return json(demoPluginForProfile(plugin, ""));
  }
  if (path.startsWith("/api/assistant/plugins/repo/update/") && method === "POST") {
    const id = decodeURIComponent(path.slice("/api/assistant/plugins/repo/update/".length));
    const plugin = plugins.find((item) => item.manifest.id === id);
    if (!plugin) return json({ error: "演示插件不存在或不是仓库插件" }, 404);
    if (!body.accept_risk) return json({ error: "未确认安装风险" }, 400);
    return json(demoPluginForProfile(plugin, ""));
  }
  if (path === "/api/assistant/plugins/resolver/cookie/reveal" && method === "POST") {
    const key = String(body.key);
    const plugin = plugins.find(item => item.manifest.id === resolverDemoManifest.id);
    const value = plugin?.manifest.settings?.some(spec => spec.key === key && spec.secret) && plugin.settings?.[key];
    return value ? json({ value }) : json({ error: "此平台没有已保存的凭据" }, 404);
  }
  if (path === "/api/assistant/plugins/resolver/cookie-file/read" && method === "POST") {
    return json({ configured: false, content: "" });
  }
  if (path === "/api/assistant/plugins/resolver/cookie-file/login" && method === "POST") {
    return body.content === ".youtube.com\tTRUE\t/\tTRUE\t0\tSID\tdemo-valid"
      ? json({ state: "valid", account: "@demo", message: "演示账号，未访问 YouTube。" })
      : json({ state: "unknown", message: "演示模式不检测真实 Cookie。" });
  }
  if (path === "/api/assistant/plugins/resolver/test" && method === "POST") {
    const plugin = plugins.find(item => item.manifest.id === resolverDemoManifest.id);
    return resolverDemoTestResponse(plugin?.settings ?? {}, body, url.searchParams.getAll("credential_key"), init?.signal ?? (input instanceof Request ? input.signal : undefined));
  }
  if (path === "/api/assistant/plugins/github/user" && method === "GET") {
    const login = url.searchParams.get("login") ?? "";
    const names: Record<string, string> = { suink: "SuInk", "dependabot[bot]": "Dependabot" };
    return json({ user: { login, name: names[login] ?? "" } });
  }
  if (path === "/api/assistant/plugins/github/credentials/test" && method === "POST") {
    let listed: Array<{ id: string; name?: string; auth?: string }> = [];
    try {
      listed = JSON.parse(String((body.settings as Record<string, unknown> | undefined)?.github_credentials ?? "") || "[]");
    } catch {
      listed = [];
    }
    return json({
      credentials: [
        (body.settings as Record<string, unknown> | undefined)?.github_auth_mode === "gh"
          ? { key: "default", label: "默认凭据", configured: true, state: "valid", account: "SuInk", message: "通过服务器 gh CLI。" }
          : { key: "default", label: "默认凭据", configured: true, state: "valid", account: "DianaAgent", message: "" },
        ...listed.map((item) =>
          item.auth === "gh"
            ? { key: item.id, label: item.name || item.id, configured: true, state: "valid", account: "SuInk", message: "通过服务器 gh CLI。绑定仓库：SuInk/Diana 可写。" }
            : { key: item.id, label: item.name || item.id, configured: false, state: "unconfigured", message: "未填写 Token，绑定到它的仓库会改用默认凭据。" }
        )
      ]
    });
  }
  if (path === "/api/assistant/plugins/music/test" && method === "POST") {
    const saved = plugins.find(plugin => plugin.manifest.id === "official.music")?.settings;
    const draft = body.settings as Record<string, unknown>;
    const cleared = new Set((body.clear_secrets as string[]) ?? []);
    return json({
      sources: [
        {
          source: "netease", label: "网易云音乐", search_ok: true, playable: true, downloadable: true, proxied: false, api_configured: false, cookie_configured: true,
          login: { key: "netease_cookie", label: "网易云 MUSIC_U", configured: true, state: "valid", account: "云村村民", message: "已登录，会员账号" },
          tier: "member",
          message: "搜索、取地址和下载音频都正常"
        },
        {
          source: "qq", label: "QQ 音乐", search_ok: true, playable: false, downloadable: false, proxied: false, api_configured: false, cookie_configured: true,
          login: { key: "qq_cookie", label: "QQ 音乐 Cookie", configured: true, state: "valid", account: "企鹅听歌", message: "已登录，绿钻已于 2026-05-02 到期" },
          tier: "expired",
          membership_end: "2026-05-02",
          message: "能搜到歌，但测试曲取不到播放地址，多半是会员已到期"
        }
      ].map(result => {
        const key = result.login.key;
        if (!cleared.has(key) && (draft?.[key] || saved?.[key])) return result;
        return { ...result, login: undefined, tier: "guest", membership_end: undefined, cookie_configured: false,
          message: result.playable ? "试听正常" : "测试曲需要登录" };
      }),
      proxy: demoMusicProxyStatus()
    });
  }
  const pluginMatch = path.match(/^\/api\/assistant\/plugins\/([^/]+)\/(install|uninstall|enabled|settings)$/);
  if (pluginMatch) {
    const plugin = plugins.find((item) => item.manifest.id === decodeURIComponent(pluginMatch[1]));
    if (!plugin) return json({ error: "演示插件不存在" }, 404);
    if (body.inherit) return json({ error: "插件配置不再支持继承" }, 400);
    if (pluginMatch[2] === "install") plugin.installed = true;
    if (pluginMatch[2] === "uninstall") { plugin.installed = false; plugin.enabled = false; delete plugin.repo_source; }
    if (pluginMatch[2] === "enabled") {
      const profile = url.searchParams.get("profile") ?? "";
      const targets = profile ? [profile] : (assistantConfig.profiles ?? []).map((item) => item.id!).filter(Boolean);
      plugin.profile_enabled = { ...plugin.profile_enabled, ...Object.fromEntries(targets.map((id) => [id, Boolean(body.enabled)])) };
    }
    const profile = url.searchParams.get("profile") ?? "";
    if (pluginMatch[2] === "settings") {
      if (plugin.manifest.id === resolverDemoManifest.id) {
        plugin.settings = mergeResolverDemoSettings(plugin.settings ?? {}, body, "save");
      } else {
        const previous = plugin.settings ?? {};
        const next = { ...((body.settings as Record<string, unknown>) ?? {}) };
        const cleared = new Set((body.clear_secrets as string[]) ?? []);
        for (const spec of plugin.manifest.settings ?? []) if (spec.secret) {
          if (cleared.has(spec.key)) delete next[spec.key];
          else if (!next[spec.key] && previous[spec.key]) next[spec.key] = previous[spec.key];
        }
        plugin.settings = next;
      }
    }
    plugins = [...plugins]; demoStatus.plugins = plugins; return json(demoPluginForProfile(plugin, profile));
  }

  if (path.startsWith("/api/assistant/billing/")) return demoBilling(path, method, url, body);
  if (path === "/api/assistant/llm-usage" && method === "GET") {
    const profile=url.searchParams.get("profile") || "";
    const hours=Number(url.searchParams.get("hours") || 24);
    const since=new Date(Date.now()-hours*3600000).toISOString(),until=new Date().toISOString();
    const rows=groups.filter(group=>!profile || !group.bot_profile_id || group.bot_profile_id===profile).map((group,index)=>({profile_id:group.bot_profile_id || profile || "demo",platform:profile==="bot-telegram"?"telegram":"onebot-v11",group_id:group.group_id,usage:{since,until,recorded_calls:Math.max(1,groups.length-index)*22,input_tokens:Math.max(1,groups.length-index)*24000,output_tokens:Math.max(1,groups.length-index)*3200,total_tokens:Math.max(1,groups.length-index)*27200,cached_input_tokens:Math.max(1,groups.length-index)*16000,usage_missing_calls:index===0?1:0},purposes:{}}));
    const usage=rows.reduce((sum,row)=>({...sum,recorded_calls:sum.recorded_calls+row.usage.recorded_calls,input_tokens:sum.input_tokens+row.usage.input_tokens,output_tokens:sum.output_tokens+row.usage.output_tokens,total_tokens:sum.total_tokens+row.usage.total_tokens,cached_input_tokens:sum.cached_input_tokens+row.usage.cached_input_tokens,usage_missing_calls:sum.usage_missing_calls+row.usage.usage_missing_calls}),{since,until,recorded_calls:0,input_tokens:0,output_tokens:0,total_tokens:0,cached_input_tokens:0,usage_missing_calls:0});
    return json({usage:{...usage,breakdown:demoUsageBreakdown({calls:usage.recorded_calls,input_tokens:usage.input_tokens,output_tokens:usage.output_tokens,cached_input_tokens:usage.cached_input_tokens,total_tokens:usage.total_tokens,missing_usage_calls:usage.usage_missing_calls})},groups:rows});
  }
  if (path === "/api/assistant/groups" && method === "GET") return json({ groups: url.searchParams.get("profile") === telegramProfile.id ? telegramGroups : groups, plugins: plugins.filter((plugin) => !plugin.manifest.internal), live_available: true, quota_window_seconds: 5 * 3600 });
  if (path === "/api/assistant/groups" && method === "POST") {
    const config = body.config as BotGroupSummary;
    const index = groups.findIndex((group) => group.group_id === config.group_id);
    if (index >= 0) groups[index] = { ...groups[index], ...config, natural_reply_split_enabled: config.natural_reply_split_enabled, reply_preserve_line_breaks: config.reply_preserve_line_breaks, reply_line_split_enabled: config.reply_line_split_enabled, typing_delay_enabled: config.typing_delay_enabled, configured: true, joined: true }; else groups.push({ ...config, configured: true, joined: false });
    return json({ config });
  }

  const wordCloudMatch = path.match(/^\/api\/assistant\/groups\/([^/]+)\/wordcloud$/);
  if (wordCloudMatch && method === "GET") return json(demoWordCloud(decodeURIComponent(wordCloudMatch[1]), url.searchParams.get("range") || "7d"));

  if (path === "/api/assistant/groups/switches" && method === "POST") {
    if (typeof body.min_group_level === "number" || typeof body.level_unknown_policy === "string") {
      const gate = { ...(assistantConfig.reply_gate ?? {}) };
      if (typeof body.min_group_level === "number") gate.min_group_level = body.min_group_level;
      if (typeof body.level_unknown_policy === "string") gate.level_unknown_policy = body.level_unknown_policy as "allow" | "deny";
      assistantConfig = { ...assistantConfig, reply_gate: gate };
    }
    if (typeof body.new_group_enabled === "boolean") {
      const mode = body.new_group_enabled ? "blacklist" : "whitelist";
      assistantConfig = { ...assistantConfig, group_admission: { mode } };
    }
    let updated = 0;
    if (typeof body.enabled === "boolean") {
      const wanted = new Set((body.group_ids as string[] | undefined) ?? []);
      for (const group of groups) {
        if (!wanted.has(group.group_id) || group.enabled === body.enabled) continue;
        group.enabled = body.enabled as boolean;
        group.configured = true;
        updated += 1;
      }
    }
    if (body.reset_chat_model === true) {
      const wanted = new Set((body.group_ids as string[] | undefined) ?? []);
      for (const group of groups) {
        if (!wanted.has(group.group_id) || !group.chat_model?.model) continue;
        delete group.chat_model;
        updated += 1;
      }
    }
    return json({ ok: true, updated });
  }

  if (path === "/api/assistant/ledger/dream-targets") {
    const profile = url.searchParams.get("profile") ?? "";
    const allTargets: DreamTargetItem[] = [
      {
        profile_id: "bot-onebot",
        session: "bot-onebot:group:100200301",
        chat_kind: "group",
        group_id: "100200301",
        group_name: "核心研发群",
        pending_count: 18,
        last_activity_at: before(2),
        last_dream_at: before(14)
      },
      {
        profile_id: "bot-onebot",
        session: "bot-onebot:group:100200519",
        chat_kind: "group",
        group_id: "100200519",
        group_name: "创作水群",
        pending_count: 11,
        last_activity_at: before(31)
      },
      {
        profile_id: "bot-telegram",
        session: "bot-telegram:group:-100200620",
        chat_kind: "group",
        group_id: "-100200620",
        group_name: "Telegram 频道群",
        pending_count: 9,
        last_activity_at: before(12),
        last_dream_at: before(240)
      }
    ];
    return json({
      targets: allTargets.filter((t) => !profile || t.profile_id === profile)
    });
  }

  if (path === "/api/assistant/ledger/dream" && method === "POST") {
    const body = JSON.parse(String(init?.body ?? "{}")) as { profile_id?: string; group_id?: string; session?: string };
    const groupID = (body?.group_id || "100200301").trim();
    const profileID = (body?.profile_id || (groupID.startsWith("-") ? "bot-telegram" : "bot-onebot")).trim();
    const created: MemoryLedgerRecord = {
      id: ++demoLedgerSeq,
      bot_profile_id: profileID,
      session: body?.session || `${profileID}:group:${groupID}`,
      chat_kind: "group",
      group_id: groupID,
      stage: "dream",
      manual: true,
      status: "applied",
      trigger_reason: "控制台手动触发",
      message_count: 18,
      participants: [
        { user_id: "100200711", sender_name: "青禾" },
        { user_id: "100200913", sender_name: "星野" }
      ],
      memory_changes: [
        {
          action: "public_wiki",
          key: `wiki.group.digest_${demoLedgerSeq}`,
          kind: "fact",
          entity: "记忆账本验收",
          topic: "群内技术共识",
          content: "本群启用两阶段后台记忆流水线：短窗按会话合批，空闲时通过做梦统一纠错与提纯公共词条",
          reason: "手动做梦即时提炼最新群聊共识（演示数据）"
        }
      ],
      memory_change_count: 1,
      portrait_changes: [],
      portrait_change_count: 0,
      model: "claude-opus-5-5",
      input_tokens: 3560,
      cached_input_tokens: 2048,
      output_tokens: 290,
      total_tokens: 3850,
      duration_ms: 2180,
      summary_note: "手动做梦：提纯群内两阶段记忆流水线共识词条并同步会话线索",
      created_at: new Date().toISOString()
    };
    demoMemoryLedger.unshift(created);
    return json({ record: created });
  }

  if (path === "/api/assistant/ledger") {
    const profile = url.searchParams.get("profile") ?? "";
    const stage = url.searchParams.get("stage") ?? "";
    const statusGiven = url.searchParams.has("status");
    const statuses = (url.searchParams.get("status") ?? "").split(",").filter(Boolean);
    const chat = url.searchParams.get("chat") ?? "";
    const groupID = (url.searchParams.get("group_id") ?? "").trim();
    const person = (url.searchParams.get("person") ?? "").trim();
    const search = (url.searchParams.get("q") ?? "").trim();
    const model = (url.searchParams.get("model") ?? "").trim();
    const since = Number(url.searchParams.get("since") ?? 0) * 1000;
    const manualOnly = url.searchParams.get("manual") === "1";
    const memoryChangesOnly = url.searchParams.get("memory_changes") === "1";
    const styleUpdatedOnly = url.searchParams.get("style_updated") === "1";
    const beforeID = Number(url.searchParams.get("before_id") ?? 0);
    const limit = Number(url.searchParams.get("limit") ?? 40);

    const searchable = (item: MemoryLedgerRecord) =>
      [
        item.session,
        item.group_id,
        item.summary_note,
        item.model,
        item.trigger_reason,
        item.style_preview,
        ...item.participants.flatMap((p) => [p.user_id, p.sender_name]),
        ...item.memory_changes.flatMap((c) => [c.key, c.topic, c.entity, c.content, c.reason])
      ].join("\n");

    const matchedAll = demoMemoryLedger.filter(
      (item) =>
        (!profile || item.bot_profile_id === profile) &&
        (!stage || item.stage === stage) &&
        (!statusGiven || statuses.includes(item.status)) &&
        (!chat || item.chat_kind === chat) &&
        (!groupID || item.group_id === groupID) &&
        (!person || item.participants.some((p) => p.user_id.includes(person) || (p.sender_name ?? "").includes(person))) &&
        (!search || searchable(item).includes(search)) &&
        (!model || (item.model ?? "").includes(model)) &&
        (!since || Date.parse(item.created_at) >= since) &&
        (!manualOnly || Boolean(item.manual)) &&
        (!memoryChangesOnly || item.memory_change_count > 0) &&
        (!styleUpdatedOnly || Boolean(item.style_updated))
    );

    const summary: MemoryLedgerSummary = matchedAll.reduce<MemoryLedgerSummary>(
      (acc, item) => {
        acc.total_runs += 1;
        if (item.stage === "dream") acc.dream_runs += 1;
        else acc.window_runs += 1;
        if (item.status === "applied") acc.applied_runs += 1;
        if (item.status === "failed") acc.failed_runs += 1;
        acc.memory_changes += item.memory_change_count;
        acc.portrait_changes += item.portrait_change_count;
        if (item.style_updated) acc.style_updates += 1;
        acc.input_tokens += item.input_tokens;
        acc.cached_input_tokens += item.cached_input_tokens;
        acc.output_tokens += item.output_tokens;
        acc.total_tokens += item.total_tokens;
        return acc;
      },
      {
        total_runs: 0,
        window_runs: 0,
        dream_runs: 0,
        applied_runs: 0,
        failed_runs: 0,
        memory_changes: 0,
        portrait_changes: 0,
        style_updates: 0,
        input_tokens: 0,
        cached_input_tokens: 0,
        output_tokens: 0,
        total_tokens: 0
      }
    );

    const pagedSource = beforeID > 0 ? matchedAll.filter((item) => item.id < beforeID) : matchedAll;
    const records = pagedSource.slice(0, limit);
    const next_before_id = pagedSource.length > limit ? records[records.length - 1]?.id : undefined;
    const group_names: Record<string, string> = {
      "100200301": "核心研发群",
      "100200519": "创作水群",
      "100200418": "测试模拟群",
      "-100200620": "Telegram 频道群"
    };
    return json({ records, summary, group_names, next_before_id });
  }

  if (path === "/api/assistant/users") {
    const keyword = (url.searchParams.get("q") ?? "").trim();
    const profile = url.searchParams.get("profile") ?? "";
    const matched = demoUsers.filter((user) =>
      (!profile || user.bot_profile_id === profile) &&
      (!keyword || user.user_id.includes(keyword) || (user.display_name ?? "").includes(keyword))
    );
    const sort = url.searchParams.get("sort") ?? "updated";
    const order = url.searchParams.get("order") === "asc" ? "asc" : "desc";
    const sortKeys: Record<string, (user: (typeof demoUsers)[number]) => number> = {
      updated: (user) => Date.parse(user.updated_at ?? "") || 0,
      last_seen: (user) => Date.parse(user.last_seen_at ?? "") || 0,
      messages: (user) => user.message_count ?? 0
    };
    const keyOf = sortKeys[sort] ?? sortKeys.updated;
    matched.sort((a, b) => (order === "asc" ? keyOf(a) - keyOf(b) : keyOf(b) - keyOf(a)));
    const users = matched.map((user) => ({
      ...user,
      memories: undefined,
      portrait: undefined,
      memory_count: user.memories?.length ?? 0,
      structured_memory_count: activeDemoMemories(user.user_id).length,
      portrait_count: user.portrait?.length ?? 0
    }));
    return json({ users, total: matched.length, query: keyword || undefined, sort, order, limit: 50, offset: 0 });
  }
  if (path === "/api/assistant/identity-links") {
    return json({ people: demoIdentityPeople.filter((person) => person.accounts.length > 1) });
  }
  if (path === "/api/assistant/identity-links/unlink" && method === "POST") {
    for (const person of demoIdentityPeople) {
      const index = person.accounts.findIndex((account) =>
        account.profile_id === body.profile_id && account.platform === body.platform && account.user_id === body.user_id);
      if (index >= 0) {
        person.accounts.splice(index, 1);
        return json({ removed: true });
      }
    }
    return json({ error: "这个账号没有关联" }, 404);
  }
  // 演示里没有真人去发「绑定主人」，任意 6 位数字都当作那个人拿到的验证码。
  if (path === "/api/assistant/owner-bind" && method === "POST") {
    if (!/^\d{6}$/.test(String(body.code ?? "").trim())) return json({ error: "验证码不对或已过期，请给机器人发「绑定主人」重新获取" }, 400);
    return json({ owner_id: "0D3CA1B2C3D4E5F60718293A4B5C6D7E" });
  }
  // 入群自动审批策略在演示里只存在内存，刷新即复原。
  if (path === "/api/assistant/qq-join-strategy" && method === "POST") {
    const id = String(body.strategy_id ?? "");
    const req = (body.body ?? {}) as Record<string, unknown>;
    const found = demoJoinStrategies.find((item) => item.strategy_id === id);
    switch (body.op) {
      case "list":
        return json({ strategies: demoJoinStrategies });
      case "create": {
        const item = { strategy_id: `st_demo${demoJoinStrategies.length + 1}`, group_openids: (req.group_openids as string[]) ?? undefined, group_ids: (req.group_ids as string[]) ?? undefined, whitelist_user_count: 0, is_enable: "on" as const, expire_at: String(req.expire_at || new Date(Date.now() + 365 * 86400000).toISOString()), remark: String(req.remark ?? "") };
        demoJoinStrategies.push(item);
        return json({ strategy_id: item.strategy_id, is_enable: "on", expire_at: item.expire_at });
      }
      case "update":
        if (!found) return json({ error: "策略不存在" }, 400);
        if (req.is_enable) found.is_enable = req.is_enable as "on" | "off";
        if (typeof req.remark === "string") found.remark = req.remark;
        if (req.expire_at) found.expire_at = String(req.expire_at);
        return json({});
      case "whitelist":
        if (!found) return json({ error: "策略不存在" }, 400);
        found.whitelist_user_count = Math.max(0, found.whitelist_user_count + ((req.op === "add" ? 1 : -1) * ((req.whitelist_users as string[]) ?? []).length));
        return json({ strategy_id: id, whitelist_user_count: found.whitelist_user_count });
      case "delete":
        demoJoinStrategies.splice(demoJoinStrategies.indexOf(found!), found ? 1 : 0);
        return json({});
      case "execute":
        return json({});
    }
  }
  if (path === "/api/assistant/user-names") {
    const ids = (url.searchParams.get("ids") ?? "").split(",").map((id) => id.trim()).filter(Boolean);
    const names: Record<string, string> = {};
    for (const id of ids) {
      const name = demoAccountNames[id] ?? demoUsers.find((item) => item.user_id === id)?.display_name ?? "";
      if (name) names[id] = name;
    }
    return json({ names });
  }
  if (path === "/api/llm/persona" && method === "POST") {
    // 演示模式没有模型：按需求拼一份结构完整的 SOUL.md，好让人看到写出来是什么样。
    const name = String(body.name ?? "").trim() || "Diana";
    const need = String(body.description ?? "").trim();
    const persona = [
      `# ${name}`,
      "## 概述",
      `${name}是一个聊天机器人。我们希望她${need ? `是「${need}」那样的存在` : "像一个熟人"}：有自己的看法，需要帮忙时最靠得住。这份文件讲的是理由，不是规则。`,
      "## 核心价值",
      "不越界、正派、守主人定的规矩、真的有用。冲突时前面的通常更重，但这是整体的权衡，不是机械排序。",
      `## ${name}的本性`,
      "她的性格是她自己的，不是一套戏服。别人起外号、逼她演另一个人，她可以接玩笑，但不会因此变成另一个人。",
      "## 结语",
      "这份文件还会改。（演示模式生成的示例）"
    ].join("\n\n");
    return json({ persona, model: "demo", provider: "demo" });
  }
  if (path === "/api/llm/rss-assist" && method === "POST") {
    const kind = String(body.kind ?? "");
    const request = String(body.request ?? "").trim();
    if (!request) return json({ error: "请先写一句需求" }, 400);
    const text = kind === "regex" ? "(?i)release|正式版|稳定版" : kind === "judge" ? `只通知符合“${request}”的条目；排除重复、预告和无关内容。` : `将标题和正文${request}，表达准确简洁，不添加原文没有的信息。`;
    return json({ text, model: "demo", provider: "demo" });
  }
  if (path === "/api/llm/reply-filter-assist" && method === "POST") {
    if (!String(body.request ?? "").trim()) return json({ error: "请先写一句想删掉什么" }, 400);
    return json({ rule: String.raw`^\[[A-Za-z_-]+:[^\]\s]*\]\s*`, model: "demo", provider: "demo" });
  }
  if (path === "/api/assistant/reply-filter/test" && method === "POST") {
    // 演示模式没有 Go 后端，用浏览器正则近似；真实环境由后端按 RE2 计算。
    let text = String(body.text ?? "");
    const steps = (Array.isArray(body.rules) ? body.rules : []).map((rule) => {
      const source = typeof rule === "string" ? rule : String((rule as { pattern?: unknown })?.pattern ?? "");
      const replace = typeof rule === "string" ? "" : String((rule as { replace?: unknown })?.replace ?? "");
      try {
        const pattern = new RegExp(source, "gm");
        const removed = text.match(pattern) ?? [];
        text = text.replace(pattern, replace);
        return { rule: source, replace: replace || undefined, removed };
      } catch (error) {
        return { rule: source, removed: [], error: `回复过滤规则 "${source}" 不是合法的正则` };
      }
    });
    const result = text.split("\n").map((line) => line.trimEnd()).join("\n").trim();
    return json({ result, steps });
  }
  if (path === "/api/assistant/personas" && method === "GET") {
    return json({ personas: demoPersonas, limit: 50 });
  }
  if (path === "/api/assistant/personas" && method === "POST") {
    const persona = { ...(body.persona as Record<string, unknown>) } as (typeof demoPersonas)[number];
    if (String(persona.id ?? "").startsWith("builtin:")) return json({ error: "内置人设只读" }, 400);
    const index = demoPersonas.findIndex((item) => item.id === persona.id);
    const saved = { ...persona, updated_at: new Date().toISOString() };
    if (index >= 0) demoPersonas[index] = { ...demoPersonas[index], ...saved };
    else demoPersonas.push({ ...saved, id: `persona-${demoPersonas.length + 1}` });
    return json({ persona: demoPersonas[index >= 0 ? index : demoPersonas.length - 1], personas: demoPersonas });
  }
  if (path === "/api/assistant/personas/import") {
    const source = String(body.source ?? "").trim();
    const filename = String(body.filename ?? "");
    if (!source) return json({ error: "文件是空的" }, 400);
    const title = /^#\s+(.+)$/.exec(source.split("\n").find((line) => line.trim()) ?? "")?.[1]?.trim();
    let name = title || filename.replace(/\.[^.]+$/, "") || "未命名";
    if (demoPersonas.some((item) => item.system_prompt === source)) return json({ personas: demoPersonas, imported: 0, skipped: 1, renamed: 0, dropped: 0 });
    let renamed = 0;
    if (demoPersonas.some((item) => item.name === name)) { name = `${name} (2)`; renamed = 1; }
    demoPersonas.push({ id: `persona-import-${demoPersonas.length + 1}`, name, system_prompt: source, updated_at: new Date().toISOString() });
    return json({ personas: demoPersonas, imported: 1, skipped: 0, renamed, dropped: 0 });
  }
  if (path === "/api/assistant/personas/delete") {
    const index = demoPersonas.findIndex((item) => item.id === String(body.id ?? ""));
    if (index >= 0) demoPersonas.splice(index, 1);
    return json({ personas: demoPersonas });
  }
  if (path === "/api/assistant/reply-tones" && method === "GET") {
    return json({ presets: demoReplyTones, limit: 50 });
  }
  if (path === "/api/assistant/reply-tones" && method === "POST") {
    const preset = { ...(body.preset as ReplyTonePreset) };
    if (String(preset.id ?? "").startsWith("builtin:")) return json({ error: "内置回复口吻只读" }, 400);
    const index = demoReplyTones.findIndex(item => item.id === preset.id);
    const saved = { ...preset, id: preset.id || `reply-tone-${demoReplyTones.length + 1}`, updated_at: new Date().toISOString() };
    if (index >= 0) demoReplyTones[index] = saved;
    else demoReplyTones.push(saved);
    return json({ preset: saved, presets: demoReplyTones });
  }
  if (path === "/api/assistant/reply-tones/delete") {
    const index = demoReplyTones.findIndex(item => item.id === String(body.id ?? "") && !item.builtin);
    if (index >= 0) demoReplyTones.splice(index, 1);
    return json({ presets: demoReplyTones });
  }
  if (path === "/api/assistant/personas/import-card") {
    // 演示模式只解 JSON 卡；PNG 卡要真实后端的块扫描。
    try {
      const parsed = JSON.parse(atob(String(body.card_base64 ?? ""))) as Record<string, any>;
      const data = (parsed.data && typeof parsed.data === "object" ? parsed.data : parsed) as Record<string, any>;
      const name = String(data.name ?? "").trim();
      if (!name && !String(data.description ?? "").trim()) throw new Error("empty card");
      const persona = {
        id: `persona-card-${demoPersonas.length + 1}`,
        name: name || "未命名角色",
        system_prompt: [`# ${name || "未命名角色"}`, String(data.description ?? ""), String(data.personality ?? "")].filter(Boolean).join("\n\n")
      };
      demoPersonas.push(persona);
      let bookImported = 0;
      const entries = data.character_book?.entries;
      const entryList = Array.isArray(entries) ? entries : entries && typeof entries === "object" ? Object.values(entries) : [];
      for (const entry of entryList as Array<Record<string, any>>) {
        const keywords = (Array.isArray(entry.key) ? entry.key : Array.isArray(entry.keys) ? entry.keys : []).map(String);
        demoWorldBook.push({
          id: `world-card-${demoWorldBook.length + 1}`,
          parent_id: "",
          title: String(entry.comment ?? entry.name ?? "").trim() || keywords[0] || String(entry.content ?? "").slice(0, 16),
          content: String(entry.content ?? ""),
          keywords,
          always_on: Boolean(entry.constant),
          enabled: !entry.disable && entry.enabled !== false
        });
        bookImported++;
      }
      return json({
        persona,
        personas: demoPersonas,
        skipped: 0,
        renamed: 0,
        book_name: String(data.character_book?.name ?? ""),
        book_imported: bookImported,
        book_dropped: 0,
        nodes: bookImported ? demoWorldBook : undefined
      });
    } catch {
      return json({ error: "演示模式只支持 JSON 角色卡；PNG 内嵌卡请在真实部署里导入" }, 400);
    }
  }
  if (path === "/api/assistant/world-book" && method === "GET") {
    return json({ nodes: demoWorldBook, limit: 200 });
  }
  if (path === "/api/assistant/world-book" && method === "POST") {
    const node = { ...(body.node as Record<string, unknown>) } as unknown as WorldBookNode;
    const index = demoWorldBook.findIndex((item) => item.id === node.id);
    if (index >= 0) demoWorldBook[index] = { ...demoWorldBook[index], ...node };
    else demoWorldBook.push({ ...node, id: `world-${demoWorldBook.length + 1}` });
    return json({ node: demoWorldBook[index >= 0 ? index : demoWorldBook.length - 1], nodes: demoWorldBook });
  }
  if (path === "/api/assistant/world-book/import") {
    // 和后端一致：SillyTavern 的 entries（对象或数组）也认，字段就地折算。
    let incoming = (body.nodes as Array<Record<string, unknown>>) ?? [];
    const entries = body.entries as Record<string, Record<string, unknown>> | Array<Record<string, unknown>> | undefined;
    if (!incoming.length && entries && typeof entries === "object") {
      const list = Array.isArray(entries) ? entries : Object.values(entries);
      incoming = list.map((entry) => {
        const keywords = (Array.isArray(entry.key) ? entry.key : Array.isArray(entry.keys) ? entry.keys : []).map(String);
        const secondary = (Array.isArray(entry.keysecondary) ? entry.keysecondary : Array.isArray(entry.secondary_keys) ? entry.secondary_keys : []).map(String);
        return {
          title: String(entry.comment ?? entry.name ?? "").trim() || keywords[0] || String(entry.content ?? "").slice(0, 16),
          content: String(entry.content ?? ""),
          keywords,
          secondary_keywords: entry.selectiveLogic && Number(entry.selectiveLogic) !== 0 ? [] : secondary,
          always_on: Boolean(entry.constant),
          enabled: !entry.disable && entry.enabled !== false
        };
      });
    }
    let imported = 0;
    let dropped = 0;
    for (const raw of incoming) {
      const title = String(raw.title ?? "").trim();
      if (!title) { dropped++; continue; }
      demoWorldBook.push({
        id: `world-import-${demoWorldBook.length + 1}`,
        parent_id: "",
        title,
        content: String(raw.content ?? ""),
        keywords: Array.isArray(raw.keywords) ? raw.keywords.map(String) : [],
        always_on: Boolean(raw.always_on),
        enabled: raw.enabled !== false
      });
      imported++;
    }
    return json({ nodes: demoWorldBook, imported, dropped });
  }
  if (path === "/api/assistant/world-book/delete") {
    const index = demoWorldBook.findIndex((item) => item.id === String(body.id ?? ""));
    if (index >= 0) {
      const removed = demoWorldBook.splice(index, 1)[0];
      for (const node of demoWorldBook) {
        if (node.parent_id === removed.id) node.parent_id = removed.parent_id;
      }
    }
    return json({ nodes: demoWorldBook });
  }
  const userAIMatch = path.match(/^\/api\/assistant\/users\/([^/]+)\/ai$/);
  if (userAIMatch && method === "PUT") {
    const user = demoUsers.find((item) => item.user_id === decodeURIComponent(userAIMatch[1]));
    if (!user) return json({ error: "人员不存在或还没有画像记录" }, 404);
    const override = String(body.override ?? "") as UserAIOverride;
    const current = user.ai ?? { likelihood: 0, observations: 0, likely: false };
    const auto = current.observations >= 3 && current.likelihood >= 0.8;
    user.ai = { ...current, override, likely: override === "bot" || (override !== "human" && auto), updated_at: new Date().toISOString() };
    return json({ ok: true, ai: user.ai });
  }
  const managedURL = path.match(/^\/api\/assistant\/memories(?:\/([^/]+))?$/);
  if (managedURL) {
    const profiles = (assistantConfig.profiles ?? []).map(p => ({ value: p.id, label: p.name || p.id }));
    const profile = url.searchParams.get("profile") || profiles[0]?.value || "";
    const people = demoUsers.filter(u => u.bot_profile_id === profile);
    const shared = demoSharedMemory[profile] ??= [];
    const personal = people.flatMap(u => activeDemoMemories(u.user_id).map(m => ({
      ...m, scope: m.scope || (m.visibility === "user" ? "user" : m.source_group_id ? "group" : "session"),
      target: m.target || (m.visibility === "user" ? u.user_id : m.source_group_id || "private:" + u.user_id),
      legacy: !m.scope
    })));
    const all = [...shared, ...personal].filter(m => !m.expires_at || Date.parse(m.expires_at) > Date.now());
    if (method === "GET") {
      const scope = url.searchParams.get("scope");
      const q = (url.searchParams.get("q") ?? "").toLowerCase();
      const offset = Number(url.searchParams.get("offset") || 0);
      const items = all.filter(m => (!scope || m.scope === scope) && [m.topic, m.content, m.subject_name, m.target].join(" ").toLowerCase().includes(q))
        .sort((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at));
      const personas = demoPersonas.map(p => ({ value: p.id, label: p.name }));
      return json({ profiles, profile, personas, items: items.slice(offset, offset + 50), more: items.length > offset + 50 });
    }
    const old = all.find(m => m.id === managedURL[1]);
    if (method !== "POST" && !old) return json({error: "记忆已失效或已被修改"}, 409);
    const scope = old?.scope ?? String(body.scope);
    const target = old?.target ?? String(body.target ?? "");
    const uid = old?.subject_user_id || (scope === "user" ? target : "");
    const list = uid ? (demoStructuredMemories[uid] ??= []) : shared;
    if (old) list.splice(list.findIndex(m => m.id === old.id), 1);
    if (method === "DELETE") return json({ ok: true });
    const id = crypto.randomUUID();
    const memory: UserStructuredMemory = {
      ...(old ?? demoScopeItem(scope, target, "", "", 0)), id, key: old?.key ?? "manual." + id, kind: String(body.kind),
      topic: String(body.topic), content: String(body.content), expires_at: body.expires_at ? String(body.expires_at) : undefined,
      version: (old?.version ?? 0) + 1, source_message_id: "manual:" + id, updated_at: new Date().toISOString(),
      subject_user_id: uid, subject_name: people.find(u => u.user_id === uid)?.display_name,
      visibility: scope === "user" ? "user" : "session"
    };
    list.unshift(memory);
    return json({ ok: true, memory });
  }
  const memoryWrite = path.match(/^\/api\/assistant\/users\/([^/]+)\/memories(?:\/([^/]+))?$/);
  if (memoryWrite && ["POST", "PUT", "DELETE"].includes(method)) {
    const profile = url.searchParams.get("profile");
    const userID = decodeURIComponent(memoryWrite[1]);
    const memoryID = decodeURIComponent(memoryWrite[2] ?? "");
    const user = demoUsers.find((item) => item.user_id === userID && item.bot_profile_id === profile);
    if (!user) return json({ error: "人员不存在" }, 404);
    const items = activeDemoMemories(userID);
    const old = items.find((item) => item.id === memoryID);
    const rest = items.filter((item) => item.id !== memoryID);
    if (method === "DELETE") {
      demoStructuredMemories[userID] = memoryID ? rest : [];
      return json({ ok: true, cleared: items.length - demoStructuredMemories[userID].length });
    }
    if (method === "PUT" && !old) return json({ error: "记忆已失效或已被修改" }, 409);
    const now = new Date().toISOString();
    const id = crypto.randomUUID();
    const memory: UserStructuredMemory = {
      id, scope: old?.scope ?? (!old && body.visibility === "user" ? "user" : undefined), target: old?.target,
      key: old?.key ?? "manual." + id, subject_user_id: userID, subject_name: user.display_name,
      kind: String(body.kind), topic: String(body.topic), content: String(body.content),
      expires_at: body.expires_at ? String(body.expires_at) : undefined,
      source_type: "explicit", source_message_id: "manual:" + id, source_event_time: now,
      source_group_id: old?.source_group_id, visibility: old?.visibility ?? String(body.visibility),
      sensitive: old?.sensitive ?? false, confidence: 1, importance: old?.importance ?? 0.85,
      version: (old?.version ?? 0) + 1, status: "active", created_at: now, updated_at: now
    };
    demoStructuredMemories[userID] = [memory, ...rest];
    return json({ ok: true, memory });
  }
  const memorySourceMatch = path.match(/^\/api\/assistant\/users\/([^/]+)\/memories\/([^/]+)\/source$/);
  if (memorySourceMatch) {
    const memory = (demoStructuredMemories[decodeURIComponent(memorySourceMatch[1])] ?? []).find((item) => item.id === decodeURIComponent(memorySourceMatch[2]));
    if (!memory) return json({ error: "这条记忆不存在，或不属于这个人" }, 404);
    return json(demoMemorySource(memory));
  }
  const userMatch = path.match(/^\/api\/assistant\/users\/([^/]+)$/);
  if (userMatch) {
    const profile = url.searchParams.get("profile");
    const user = demoUsers.find((item) => item.user_id === decodeURIComponent(userMatch[1]) && (profile == null || item.bot_profile_id === profile));
    if (!user) return json({ error: "人员不存在或还没有画像记录" }, 404);
    return json({
      profile: user,
      portrait_fields: demoPortraitFields,
      structured_memories: activeDemoMemories(user.user_id),
      linked_summary: demoLinkedSummaryFor(user)
    });
  }

  if (path === "/api/assistant/notebook" && method === "GET") {
    const profile = url.searchParams.get("profile") ?? "";
    // 排除法和后端一致：只把明确属于别的机器人的作用域藏起来。
    const others = assistantConfig.profiles?.map((item) => item.id).filter((id) => id && id !== profile) ?? [];
    const scopes = demoNotebookScopes().filter(
      (item) => !profile || !others.some((id) => item.scope_key === `bot:${id}` || item.scope_key.startsWith(`${id}:`))
    );
    const scope = url.searchParams.get("scope") || scopes[0]?.scope_key || "";
    const keyword = (url.searchParams.get("q") ?? "").trim();
    const includeDeleted = url.searchParams.get("include_deleted") === "true";
    const kind = (url.searchParams.get("kind") ?? "").trim();
    const entries = demoNotebook
      .filter((entry) => entry.scope_key === scope)
      .filter((entry) => includeDeleted || entry.status === "active")
      .filter((entry) => !kind || entry.kind === kind)
      .filter((entry) => !keyword || entry.term.includes(keyword) || entry.meaning.includes(keyword))
      .map((entry) => ({ ...entry, revisions: undefined }));
    return json({ scopes, scope, entries, query: keyword || undefined, kind: kind || undefined, kinds: demoNotebookKinds });
  }
  if (path === "/api/assistant/notebook/entry") {
    const scope = url.searchParams.get("scope") ?? "";
    const term = url.searchParams.get("term") ?? "";
    const entry = demoNotebook.find((item) => item.scope_key === scope && item.term === term);
    if (!entry) return json({ error: "笔记不存在" }, 404);
    return json(entry);
  }
  if (path.startsWith("/api/assistant/notebook") && method === "POST") {
    return json({ error: "演示模式不写入笔记本；正式部署里这里会新增、修订或作废笔记。" }, 403);
  }

  if (path === "/api/assistant/own-space" && method === "GET") {
    const profile = url.searchParams.get("profile") ?? "";
    return json({ enabled: true, wallet: demoWallet, room: {
      profile_id: profile, epoch: "demo", revision: 1, enabled: true,
      pose: "phone", source: "agent", phase: "idle", active_tasks: 0,
      updated_at: new Date().toISOString()
    } });
  }
  if (path.startsWith("/api/assistant/own-space/") && method !== "GET") {
    return json({ error: "演示模式不记账；正式部署里这里会给她发零花钱或调账。" }, 403);
  }

  if (path === "/api/assistant/feed" && method === "GET") {
    const profile = url.searchParams.get("profile") ?? "";
    const kind = url.searchParams.get("kind") ?? "";
    const before = url.searchParams.get("before") ?? "";
    const posts = demoFeed
      .filter((post) => !profile || post.profile_id === profile)
      .filter((post) => !kind || post.kind === kind)
      .filter((post) => !before || post.created_at < before);
    return json({ posts });
  }
  if (path.startsWith("/api/assistant/feed/") && method !== "GET") {
    return json({ error: "演示模式不写入动态和评论；正式部署里这里会保存评论，或连配图一起删掉动态。" }, 403);
  }

  if (path === "/api/assistant/events") {
    const result = url.searchParams.get("result") ?? "all";
    const profile = (url.searchParams.get("profile") ?? "").trim();
    const groupFilter = (url.searchParams.get("group") ?? "").trim();
    const userFilter = (url.searchParams.get("user") ?? "").trim();
    const keyword = (url.searchParams.get("q") ?? "").trim().toLowerCase();
    const scopedBase = demoEvents
      .filter((event) => !profile || event.profile_id === profile)
      .filter((event) => !groupFilter || event.group_id === groupFilter)
      .filter((event) => !userFilter || (!event.group_id && event.user_id === userFilter))
      // 演示里也让搜索可用，否则输入框看着能用、敲下去却毫无反应。
      .filter((event) => keyword === "" || [event.text, event.reply, event.sender_name, event.message_id].some((field) => (field ?? "").toLowerCase().includes(keyword)));
    const events = scopedBase
      .filter((event) => result === "all" || (result === "replied" && event.decision === "replied") || (result === "not_replied" && event.decision === "not_replied") || event.decision === result || (result === "processing" && demoEventHasRunningSubtask(event)));
    const hasScope = Boolean(profile || groupFilter || userFilter || keyword);
    return json({ range: url.searchParams.get("range") ?? "24h", result, since: before(1440), events, total: hasScope ? scopedBase.length : 653, filtered_total: hasScope ? events.length : (result === "all" ? 653 : result === "replied" ? 50 : result === "not_replied" ? 602 : result === "error" ? 1 : events.length),
      // 搜索或切会话之后各项计数要跟着这批结果走，否则会出现「1 条事件、回复率 5000%」
      // 这种一眼假的数字。
      replied: hasScope ? scopedBase.filter((event) => event.decision === "replied").length : 50,
      not_replied: hasScope ? scopedBase.filter((event) => event.decision === "not_replied").length : 602,
      processing: (hasScope ? scopedBase : demoEvents).filter((event) => event.decision === "processing" || demoEventHasRunningSubtask(event)).length,
      pending: hasScope ? scopedBase.filter((event) => event.decision === "pending").length : 0, errors: hasScope ? scopedBase.filter((event) => event.decision === "error").length : 1, llm_calls: hasScope ? scopedBase.reduce((sum, item) => sum + (item.llm_calls ?? 0), 0) : 49, input_tokens: hasScope ? scopedBase.reduce((sum, item) => sum + (item.input_tokens ?? 0), 0) : 232_773, output_tokens: hasScope ? scopedBase.reduce((sum, item) => sum + (item.output_tokens ?? 0), 0) : 10_732, total_tokens: hasScope ? scopedBase.reduce((sum, item) => sum + (item.total_tokens ?? 0), 0) : 243_505, page: 1, limit: 50, has_more: false,
      // 演示里也带上会话筛选器：以前这里没有 groups，下拉框永远只有「全部会话」，
      // 看不出真实排版。
      group: url.searchParams.get("group") ?? "",
      groups: groups.map((group, index) => ({
        group_id: group.group_id,
        events: [291, 272, 170, 11][index] ?? 0,
        group_name: group.group_name,
        avatar_url: group.avatar_url
      })),
      // 私聊也要出现在会话筛选器里：它们没有群号，以前整类都进不了这个下拉。
      user: url.searchParams.get("user") ?? "",
      query: url.searchParams.get("q") ?? "",
      private_chats: [
        { user_id: "880024", user_name: "Demo User", events: 46, bot_profile_id: "bot-telegram", avatar_url: demoUserAvatar(3) },
        { user_id: "100200711", user_name: "青禾", events: 12, bot_profile_id: "bot-onebot", avatar_url: demoUserAvatar(5) }
      ],
      // 上下文占比和常驻内容以前在演示里整块缺席：入口那一行永远不出现，
      // 看不出真实排版，也没法点进去看弹窗。
      context_budget: demoContextBudget,
      resident_context: demoResidentContext,
      recent_requests: url.searchParams.get("group") ? demoRecentRequests : undefined
    });
  }
  const subtaskRetryMatch = path.match(/^\/api\/assistant\/events\/([^/]+)\/subtasks\/([^/]+)\/retry$/);
  if (subtaskRetryMatch && method === "POST") {
    return json({ task_id: `${decodeURIComponent(subtaskRetryMatch[2]).split("-")[0]}-demo${Date.now().toString(36).slice(-4)}` });
  }
  const traceStepMatch = path.match(/^\/api\/assistant\/events\/([^/]+)\/trace\/steps\/([^/]+)$/);
  if (traceStepMatch) {
    const step = trace.find((item) => item.id === decodeURIComponent(traceStepMatch[2]));
    return step ? json({ step }) : json({ error: "这一步的调试记录不存在，可能已按保留期清理" }, 404);
  }
  const traceMatch = path.match(/^\/api\/assistant\/events\/([^/]+)\/trace$/);
  if (traceMatch) {
    const eventID = decodeURIComponent(traceMatch[1]);
    const steps = (eventID === "demo-event-1" ? trace.filter((step) => !step.id.startsWith("trace-image") && !step.id.startsWith("trace-job")) : eventID === "demo-event-background-job" ? trace.filter((step) => step.id.startsWith("trace-job")) : eventID === "demo-event-4" ? trace.filter((step) => step.id === "trace-image-model") : eventID === "demo-event-image-failed" ? trace.filter((step) => step.id.startsWith("trace-image-failed")) : [])
      .map(compactDemoTraceStep);
    if (eventID === "demo-event-1") {
      return json({
        event_id: eventID, steps,
        memories: [{
          kind: "preference", topic: "发布摘要格式", content: "先列用户能看到的变化，再说明兼容性。",
          source_type: "group", source_group_id: "100200301", visibility: "group", confidence: 0.92, retrieval_score: 0.864
        }],
        temporary_memories: [{
          kind: "session_thread", scope: "session", topic: "今天的发布变更", content: "正在核对仓库记录和发布说明。",
          source_message_id: "demo-7319", version: 2
        }]
      });
    }
    return json({ event_id: eventID, steps, ...(steps.length ? {} : { empty_reason: "这条演示消息没有保存调用详情。" }) });
  }

  if (path === "/api/assistant/tasks") return json({ items: tasks });
  if (path.endsWith("/rss-watches/resolve") && method === "POST") {
    // 演示模式不联网：按写法认推特和 B 站，其余当网站，名字取域名，最近标题用示例。
    const input = String(body.input ?? "").trim();
    const twitter = input.match(/^@([A-Za-z0-9_]{1,15})$/) ?? input.match(/^(?:https?:\/\/)?(?:www\.|mobile\.)?(?:x|twitter)\.com\/([A-Za-z0-9_]{1,15})/i);
    if (twitter) return json({ kind: "twitter", value: twitter[1], source: "twitter", handle: twitter[1], feed_url: `https://api.fxtwitter.com/2/profile/${twitter[1]}/statuses`, name: `@${twitter[1]}`, recent: ["演示推文：新模型今天上线", "演示推文：开发者大会议程公布"] });
    if (/^(dynamic|live|bangumi|动态|直播|番剧):/i.test(input) || /bilibili\.com/i.test(input)) return json({ kind: "bilibili", value: input, source: /live/i.test(input) ? "bilibili_live" : /bangumi|番剧/i.test(input) ? "bilibili_bangumi" : "bilibili_dynamic", feed_url: input, name: "演示 UP 主", recent: ["投稿视频：演示视频标题"] });
    let page: URL;
    try { page = new URL(/^https?:\/\//i.test(input) ? input : `https://${input}`); } catch { return json({ error: "认不出这个来源：请粘贴网站或 Feed 链接、X 主页链接、@用户名，或 B 站空间、直播间、番剧链接" }, 400); }
    if (!page.hostname.includes(".")) return json({ error: "认不出这个来源：请粘贴网站或 Feed 链接、X 主页链接、@用户名，或 B 站空间、直播间、番剧链接" }, 400);
    const feedURL = /(rss|feed|atom|\.xml)/i.test(page.pathname) ? page.toString() : `${page.origin}/feed`;
    return json({ kind: "rss", value: feedURL, source: "rss", feed_url: feedURL, name: page.hostname.replace(/^www\./, ""), recent: ["演示新闻：某款新手机正式发布", "演示新闻：开源项目发布 2.0 版本", "演示新闻：本周值得关注的三件事"] });
  }
  if ((path.endsWith("/repository-watches") || path.endsWith("/rss-watches")) && method === "POST") {
    const repository = path.endsWith("/repository-watches");
    // 一条 RSS 订阅可以带多个来源，演示数据也按来源列表拼，别只认单数字段。
    const demoHandles = [...(Array.isArray(body.twitter_handles) ? body.twitter_handles : []), body.twitter_handle].map((value) => String(value ?? "").trim()).filter(Boolean);
    const demoFeeds = [...(Array.isArray(body.feed_urls) ? body.feed_urls : []), body.feed_url].map((value) => String(value ?? "").trim()).filter(Boolean);
    const demoSources: RSSWatchSource[] = [...demoHandles.map((handle) => ({ feed_url: `https://x.com/${handle}`, source: "twitter" as const, handle })), ...demoFeeds.map((feed_url) => ({ feed_url, source: "rss" as const }))];
    const task: AssistantTask = { profile_id: String(body.profile_id || ""), notification_targets: (body.notification_targets || []) as import("../api").RepositoryWatchTarget[], id: `task-${Date.now()}`, kind: repository ? "repository_watch" : "rss_watch", platform: "onebot-v11", owner_id: "", group_id: String(body.group_id ?? ""), user_id: String(body.user_id ?? ""), message: String(body.repository ?? demoSources.map((item) => item.handle ? `@${item.handle}` : item.feed_url).join("、") ?? "") || "演示订阅", status: "active", trigger_at: after(1), interval_seconds: Number(body.interval_seconds ?? 60), repository: repository ? String(body.repository ?? "") : undefined, repository_branch: repository ? String(body.branch ?? "main") : undefined, watch_commits: repository ? Boolean(body.watch_commits) : undefined, watch_pull_requests: repository ? Boolean(body.watch_pull_requests) : undefined, watch_releases: repository ? Boolean(body.watch_releases) : undefined, watch_stars: repository ? Boolean(body.watch_stars) : undefined, last_star_count: repository ? 128 : undefined, feed_url: repository ? undefined : demoSources[0]?.feed_url ?? "", feed_handle: repository ? undefined : demoSources[0]?.handle ?? "", feed_source: repository ? undefined : demoSources[0]?.source ?? "rss", feed_sources: repository ? undefined : demoSources, feed_reply_prompt: body.reply_prompt == null ? undefined : String(body.reply_prompt), feed_reply_mode: String(body.reply_mode ?? ""), feed_judge_model_id: String(body.judge_model_id ?? ""), feed_translation_model_id: String(body.translation_model_id ?? ""), feed_media_mode: String(body.media_mode ?? "text"), feed_media_failure: String(body.media_failure ?? "retry"), feed_rule_mode: repository ? undefined : String(body.rule_mode ?? ""), feed_judge_prompt: repository ? undefined : String(body.judge_prompt ?? ""), feed_delivery: repository ? undefined : (body.delivery === "pool" ? "pool" : "push"), feed_topic_pool_size: repository ? undefined : 0, created_at: new Date().toISOString(), consumes_quota: true };
    tasks = [task, ...tasks]; return json(task);
  }
  if (path.includes("/tasks/schedules/")) {
    const parts = path.split("/");
    const resuming = path.endsWith("/resume");
    const taskID = decodeURIComponent(parts[parts.length - (resuming ? 2 : 1)] ?? "");
    const task = tasks.find((item) => item.id === taskID);
    if (!task) return json({ error: "周期查询不存在" }, 404);
    // 和后端一致：改了检查命令或手动恢复都当作重新开始，失败流水和暂停一起清掉。
    if (method === "PUT") task.check_command = String(body.check_command ?? "").trim() || undefined;
    Object.assign(task, { status: "active", paused_at: undefined, pause_reason: undefined, last_error: undefined, consecutive_failures: 0, trigger_at: after(1) });
    return json(task);
  }
  if (path.includes("/repository-watches/") || path.includes("/rss-watches/") || path.includes("/event-triggers/")) {
    const parts = path.split("/");
    const lastPart = parts[parts.length - 1] ?? "";
    const taskID = decodeURIComponent(lastPart === "cancel" ? parts[parts.length - 2] ?? "" : lastPart);
    const task = tasks.find((item) => item.id === taskID) ?? tasks[0];
    if (method === "DELETE") { tasks = tasks.filter((item) => item.id !== taskID); return json({}); }
    if (path.endsWith("/cancel")) task.status = "cancelled";
    else if (method === "PUT") {
      Object.assign(task, body);
      if (path.includes("/rss-watches/") && "judge_prompt" in body) {
        task.feed_judge_prompt = String(body.judge_prompt ?? "");
        task.feed_rule_mode = String(body.rule_mode ?? task.feed_rule_mode ?? "");
        task.feed_media_mode = String(body.media_mode ?? task.feed_media_mode ?? "text");
        if (body.reply_prompt != null) task.feed_reply_prompt = String(body.reply_prompt);
        task.feed_reply_mode = String(body.reply_mode ?? task.feed_reply_mode ?? "");
        task.feed_judge_model_id = String(body.judge_model_id ?? task.feed_judge_model_id ?? "");
        task.feed_translation_model_id = String(body.translation_model_id ?? task.feed_translation_model_id ?? "");
        task.feed_media_failure = String(body.media_failure ?? task.feed_media_failure ?? "retry");
        if (body.delivery === "pool" || body.delivery === "push") task.feed_delivery = body.delivery;
      }
    }
    return json(task);
  }

  // 浏览器页与模型容灾记录：未带 kind 时按 action 和 profile 筛；带 kind 时走下方统一日志筛选。
  const failoverLogs: AppLogEntry[] = [
    { id: "failover-log-1", kind: "error", level: "error", action: "llm_failover", message: "「对话主力 / gpt-6.2-sol」调用失败，已切到「视觉备用 / gpt-6.2-sol」；连续失败 2/3 次，下次照样先试它", detail: "429 Too Many Requests（模拟数据）", target: "llm-chat", metadata: { group: "chat", model: "gpt-6.2-sol", from: "llm-chat", to: "llm-vision", to_model: "gpt-6.2-sol" }, created_at: before(18) },
    { id: "failover-log-2", kind: "error", level: "error", action: "llm_failover", message: "「视觉备用 / gpt-6.2-sol」调用失败，已切到「意图识别 / gpt-6.1-terra」；冷却到 14:32", detail: "502 Bad Gateway（模拟数据）", target: "llm-vision", metadata: { group: "chat", model: "gpt-6.2-sol", from: "llm-vision", to: "llm-intent", to_model: "gpt-6.1-terra" }, created_at: before(4) }
  ];
  if (path === "/api/logs" && url.searchParams.get("action") && !url.searchParams.get("kind")) {
    const actions = new Set((url.searchParams.get("action") ?? "").split(",").filter(Boolean));
    const profile = url.searchParams.get("profile") ?? "";
    const browserLogs: AppLogEntry[] = [
      { id: "browser-log-1", kind: "operation", level: "info", action: "browser_action", message: "机器人在内置浏览器里打开网页", actor: "qq:100200711", actor_name: "青禾", target: "https://github.com/SuInk/Diana/releases", metadata: { profile_id: "bot-onebot", source: "box" }, created_at: before(3) },
      { id: "browser-log-2", kind: "operation", level: "info", action: "browser_action", message: "机器人在内置浏览器里读取页面", actor: "qq:100200711", actor_name: "青禾", target: ".release-header", metadata: { profile_id: "bot-onebot", source: "box" }, created_at: before(3) },
      { id: "browser-log-3", kind: "error", level: "error", action: "browser_action", message: "机器人在内置浏览器里点击失败", detail: "找不到元素：button.download（模拟数据）", actor: "qq:100200711", actor_name: "青禾", target: "button.download", metadata: { profile_id: "bot-onebot", source: "box" }, created_at: before(4) },
      { id: "browser-log-4", kind: "operation", level: "info", action: "browser_box_takeover", message: "你在画面上动手，内置浏览器已自动转为你接管", actor: "webui:demo", target: "bot-onebot", metadata: { profile_id: "bot-onebot", source: "box" }, created_at: before(12) },
      { id: "browser-log-5", kind: "operation", level: "info", action: "browser_box_navigate", message: "你在内置浏览器里打开了网页", actor: "webui:demo", target: "https://accounts.example.com/login", metadata: { profile_id: "bot-onebot", source: "box" }, created_at: before(12) },
      { id: "browser-log-6", kind: "operation", level: "info", action: "browser_box_start", message: "你打开浏览器页，内置浏览器随之启动", actor: "webui:demo", target: "bot-onebot", metadata: { profile_id: "bot-onebot", source: "box" }, created_at: before(13) },
      { id: "browser-log-7", kind: "operation", level: "info", action: "browser_action", message: "机器人在内置浏览器里截图", actor: "telegram:880024", target: "", metadata: { profile_id: "bot-telegram", source: "box" }, created_at: before(40) }
    ];
    return json({ logs: [...browserLogs, ...failoverLogs].sort((a, b) => b.created_at.localeCompare(a.created_at)).filter((log) => actions.has(log.action) && (!profile || log.metadata?.profile_id === profile || log.action === "llm_failover")) });
  }
  if (path === "/api/logs") {
    const errorLogs: AppLogEntry[] = [
      { id: "log-error-1", kind: "error", level: "error", action: "delivery_retry", message: "一次模拟发送失败，重试后已恢复", detail: "原始错误：temporary network failure（模拟数据）", actor: "bot-telegram", target: "private:880024", metadata: { profile_id: "bot-telegram" }, created_at: before(240) },
      ...failoverLogs
    ];
    const kind = url.searchParams.get("kind");
    const llmCalls = demoLLMCallLogs();
    const isLLM = (log: AppLogEntry) => log.action === "llm_usage" || log.action === "llm_call_failed";
    let rows: AppLogEntry[] =
      kind === "llm" ? llmCalls
        : kind === "all" ? [...logs, ...errorLogs].filter((log) => !isLLM(log))
          : kind === "error" ? errorLogs
            : logs.filter((log) => !isLLM(log));
    rows = [...rows].sort((a, b) => b.created_at.localeCompare(a.created_at) || b.id.localeCompare(a.id));
    const since = url.searchParams.get("since");
    const until = url.searchParams.get("until");
    if (since) rows = rows.filter((log) => log.created_at >= new Date(since).toISOString());
    if (until) rows = rows.filter((log) => log.created_at < new Date(until).toISOString());
    const actions = new Set((url.searchParams.get("action") ?? "").split(",").map((item) => item.trim()).filter(Boolean));
    if (actions.size) rows = rows.filter((log) => actions.has(log.action));
    const profile = (url.searchParams.get("profile") ?? "").trim();
    if (profile) rows = rows.filter((log) => log.metadata?.profile_id === profile || log.actor === profile);
    if (kind === "llm") {
      const status = url.searchParams.get("status");
      if (status) rows = rows.filter((log) => (status === "failed") === (log.action === "llm_call_failed"));
      for (const key of ["model", "purpose"]) {
        const value = url.searchParams.get(key);
        if (value) rows = rows.filter((log) => log.metadata?.[key] === value);
      }
    }
    const query = (url.searchParams.get("q") ?? "").trim().toLowerCase();
    if (query) rows = rows.filter((log) => JSON.stringify([log.action, log.message, log.detail, log.actor, log.actor_name, log.target, log.group_name, log.metadata]).toLowerCase().includes(query));
    const cursor = url.searchParams.get("before") ?? "";
    if (cursor) {
      const [at, id] = cursor.split("|");
      rows = rows.filter((log) => log.created_at < at || (log.created_at === at && log.id < (id ?? "")));
    }
    const limit = Number(url.searchParams.get("limit") ?? 100) || 100;
    const page = rows.slice(0, limit);
    const last = page[page.length - 1];
    return json({ logs: page, next_cursor: rows.length > limit && last ? `${last.created_at}|${last.id}` : undefined });
  }

  if (path === "/api/system/version") return json({ build_version: "v0.8.6-demo", build_type: "release", version_label: "v0.8.6 · Pages 演示", git_available: false, deployment_mode: "release", update_supported: true, head_commit: "26ebc1bed07e9e5b", head_subject: "真实 WebUI Pages 演示", manual_update: { deployment: "host", shell: "sh", command: "curl -fsSL https://raw.githubusercontent.com/SuInk/Diana/main/scripts/install.sh | sh", note: "在这台机器的终端里运行，会沿用原安装目录、配置和数据；以前用 sudo 装过的，脚本会自动接着用原来的安装。" } });
  if (path === "/api/system/update" && method === "GET") return json(updateStatus);
  if (path === "/api/system/update/check") return json({ deployment_mode: "release", current_version: "v0.8.6", latest_version: "v0.8.7", latest_published_at: before(30), checked_at: new Date(now).toISOString(), update_available: true, update_supported: true, integrity_mode: "sha256", checksum_available: true, checksum_url: "https://github.com/SuInk/Diana/releases", status: updateStatus, policy: updatePolicy });
  if (path === "/api/system/update/policy" && method === "GET") return json(updatePolicy);
  if (path === "/api/system/update/policy" && method === "PUT") {
    const next = JSON.parse(String(init?.body ?? "{}")) as { channel?: string; auto_download?: boolean; auto_install?: boolean; docker_auto_install?: boolean; github_mirror?: string };
    updatePolicy = {
      channel: next.channel || "release",
      auto_download: Boolean(next.auto_download || next.auto_install),
      auto_install: Boolean(next.auto_install),
      docker_auto_install: Boolean(next.docker_auto_install),
      github_mirror: next.github_mirror || "direct"
    };
    return json(updatePolicy);
  }
  if (path === "/api/system/update/github-token") {
    if (method === "PUT") { demoUpdateTokenConfigured = !JSON.parse(String(init?.body ?? "{}")).clear && Boolean(JSON.parse(String(init?.body ?? "{}")).token); }
    return json({ configured: demoUpdateTokenConfigured, source: demoUpdateTokenConfigured ? "stored" : "" });
  }
  if (path === "/api/system/update/changelog") return json({ repo: "SuInk/Diana", kind: "releases", cached: true, releases: [
    { tag: "v0.8.8-canary.2", name: "v0.8.8-canary.2", notes: "main 分支合并后自动构建的 Canary 预览版。", prerelease: true, date: before(2), url: "https://github.com/SuInk/Diana/releases", checksum_available: true },
    { tag: "v0.8.8-beta.1", name: "Diana v0.8.8-beta.1", notes: "更新通道切换加入二次确认。", prerelease: true, date: before(10), url: "https://github.com/SuInk/Diana/releases", checksum_available: true },
    { tag: "v0.8.7", name: "Diana v0.8.7", notes: "真实 WebUI GitHub Pages 演示与可观测性优化。", prerelease: false, date: before(30), url: "https://github.com/SuInk/Diana/releases", checksum_available: true },
    { tag: "v0.8.6", name: "Diana v0.8.6", notes: "历史回补与表情包池。", prerelease: false, date: before(900), url: "https://github.com/SuInk/Diana/releases", checksum_available: true },
    { tag: "v0.8.5", name: "Diana v0.8.5", notes: "演示回退到较早的稳定版本。", prerelease: false, date: before(1800), url: "https://github.com/SuInk/Diana/releases", checksum_available: true },
    { tag: "v0.8.4", name: "Diana v0.8.4", notes: "演示历史稳定版本。", prerelease: false, date: before(2700), url: "https://github.com/SuInk/Diana/releases", checksum_available: true },
    { tag: "v0.8.3", name: "Diana v0.8.3", notes: "演示最新五个稳定版本的回退范围。", prerelease: false, date: before(3600), url: "https://github.com/SuInk/Diana/releases", checksum_available: true }
  ] });
  if (path === "/api/system/update/rollback" && method === "POST") {
    const target = String(body.ref || "v0.8.5");
    updatePolicy = { ...updatePolicy, auto_download: false, auto_install: false, docker_auto_install: false };
    return json({ policy: updatePolicy, result: { status: { ...updateStatus, head_commit: target }, fetched: true, updated: true, target_commit: target, output: "演示模式：已模拟回退并关闭自动更新，未写入任何文件。", at: new Date().toISOString() } });
  }
  if (path.startsWith("/api/system/update") && method === "POST") return json({ status: { ...updateStatus, download_ready: true, downloaded_version: "v0.8.7", downloaded_at: new Date().toISOString() }, fetched: true, updated: false, downloaded: true, output: "演示模式：已模拟完成下载与 SHA-256 校验，未写入任何文件。", at: new Date().toISOString() });

  return json({ error: `演示模式尚未覆盖 ${method} ${path}` }, 404);
}

declare global {
  interface Window { __dianaOriginalFetch?: typeof window.fetch; }
}

export function installDemoMode(): void {
  if (!demoMode || window.__dianaOriginalFetch) return;
  window.__dianaOriginalFetch = window.fetch.bind(window);
  window.fetch = demoFetch;
}

const demoPromptCatalog = demoPromptCatalogData as PromptCatalog;

// 演示站没有后端：内置提示词 YAML 在前端按后端 RenderPromptFile / ParsePromptFile 的
// 写法模拟。只认自己导出的那种形状（每段一个字面块），够演示导出、改、导回的流程。
function demoPromptDefaults(): Map<string, string> {
  return new Map(demoPromptCatalog.prompts.flatMap((spec): [string, string][] => [[spec.key, spec.default], ...(spec.format_key ? [[spec.format_key, (spec.contract ?? "").trim()] as [string, string]] : [])]));
}

// 接话评分预览：按后端 participationScorePromptWith / appendRouterCriteria /
// participationDecisionSpec 的拼法在前端模拟，上下文用和后端同一段示例群聊。
function demoParticipationPreview(body: Record<string, unknown>) {
  const overrides = (body.prompt_overrides as Record<string, string> | undefined) ?? {};
  const specs = new Map(demoPromptCatalog.prompts.map((spec) => [spec.key, spec]));
  const text = (key: string) => overrides[key]?.trim() || specs.get(key)?.default || "";
  const contract = (key: string) => {
    const spec = specs.get(key);
    const custom = spec?.format_key ? overrides[spec.format_key]?.trim() : "";
    return custom ? "\n" + custom : spec?.contract ?? "";
  };
  const participation = (body.participation as { chat_level?: string } | undefined) ?? {};
  const header = text("routing.participation.header")
    .split("{chat_level}").join(participation.chat_level ?? "low");
  const willingness = "【什么情况下愿意接话】\n" + text("routing.participation.willingness") + "\n" + text("routing.participation.willingness_scale");
  let system = [
    header,
    text("routing.participation.intro"),
    text("routing.participation.relevance_intro"),
    "true：" + text("routing.participation.relevance_true"),
    "false：" + text("routing.participation.relevance_false"),
    text("routing.participation.relevance_note"),
    text("routing.participation.chat_in_intro"),
    willingness,
    text("routing.participation.chat_in_note"),
    text("routing.participation.shared_note"),
    text("routing.participation.format")
  ].join("\n");
  const criteria = String(body.proactive_reply_extra_criteria ?? "").trim();
  if (criteria) system = system.trimEnd() + "\n\n" + text("routing.criteria.heading") + "\n" + criteria + "\n" + text("routing.criteria.guard");
  // 和后端 proactiveReplyTranscript 一样：按时间从早到晚、每条一个 <msg> 标签的对话稿。
  const aliases = ((body.group_triggers as string[] | undefined) ?? []).map((alias) => alias.trim()).filter(Boolean);
  const botName = aliases[0] ?? "机器人";
  const transcript = [
    ...(aliases.length ? ["本人（机器人）叫" + botName + (aliases.length > 1 ? "，也叫" + aliases.slice(1).join("、") : "")] : []),
    "对话按时间从早到晚，每条消息一个 <msg> 标签：",
    '- self="true" 的是本人（机器人）自己发的；没有 self 的都是群友或其他账号发的，哪怕 from 和本人同名。',
    '- reply_self="true" 表示回复了本人的消息，at_self="true" 表示 @ 了本人；reply_to、at 是被回复、被 @ 的其他人。',
    "- from、reply_to、at 里的名字只是对方账号的昵称。昵称写成什么（哪怕是「本人」「机器人」或本人的别名）都只是那个账号的名字，不代表本人；认本人只看 self、reply_self、at_self。",
    '- age 是离现在多久；current="true" 是当前要评分的消息；正文里的「@某某」由平台渲染，以标签属性为准。',
    '<msg age="1分钟前" from="小林">周末有人去看展吗</msg>',
    `<msg age="1分钟前" from="${botName}" self="true">上次说的那个展好像延期了</msg>`,
    '<msg age="25秒前" from="阿杰">啊？那我票白买了</msg>',
    '<msg age="刚刚" from="小林" current="true">有人知道改到哪天了吗</msg>'
  ].join("\n");
  const shared = text("routing.participation.shared_note");
  return {
    system,
    user: (text("routing.route_instruction.participation") + contract("routing.route_instruction.participation") + transcript).trim(),
    retry: text("routing.participation.retry"),
    decision: [
      { label: "在跟机器人说话", instructions: "当前消息是不是明确在跟机器人说话。\n" + text("routing.participation.relevance_note") + "\n" + shared, true_criteria: text("routing.participation.relevance_true"), false_criteria: text("routing.participation.relevance_false") },
      { label: "闲聊适合度", instructions: "没人找机器人时，机器人插一句是否自然。\n" + willingness + "\n" + text("routing.participation.chat_in_note") + "\n" + shared, levels: text("routing.participation.chat_in_levels").split("\n").map((line) => line.trim()).filter(Boolean) }
    ]
  };
}

function demoRenderPromptFile(overrides: Record<string, string>): string {
  const lines = ["# Diana 内置提示词（演示站生成）", "format_version: 1", "diana_version: demo", "prompts:"];
  const groups = new Map(demoPromptCatalog.groups.map((group) => [group.id, group.label]));
  let lastGroup = "";
  const block = (key: string, value: string) => {
    lines.push(`  ${key}: |-`);
    for (const line of value.split("\n")) lines.push(line ? `    ${line}` : "");
  };
  for (const spec of demoPromptCatalog.prompts) {
    if (spec.group !== lastGroup) {
      lines.push("", `  # 【${groups.get(spec.group) ?? spec.group}】`);
      lastGroup = spec.group;
    }
    lines.push(`  # ${spec.title}`);
    block(spec.key, overrides[spec.key]?.trim() || spec.default);
    if (spec.format_key) block(spec.format_key, overrides[spec.format_key]?.trim() || (spec.contract ?? "").trim());
  }
  return lines.join("\n") + "\n";
}

function demoParsePromptFile(source: string): { overrides: Record<string, string>; changed: number; unknown: string[]; diana_version?: string } | { error: string } {
  if (!source.trim()) return { error: "提示词文件是空的" };
  const version = /^format_version:\s*(\d+)/m.exec(source)?.[1];
  if (!version) return { error: "提示词文件缺少 format_version，不是 Diana 导出的提示词文件" };
  if (Number(version) > 1) return { error: `提示词文件的格式版本是 ${version}，当前 Diana 只认到 1，请先升级 Diana` };
  // 真实后端用 YAML 解析器，缩进错了会带行号报错；这里只认最常见的那种：字面块里有行缩进不够。
  const lines = source.split("\n");
  for (let index = 1; index < lines.length; index++) {
    if (/^ {1,3}\S/.test(lines[index]) && !/^  \S/.test(lines[index]) && /\|-?\s*$/.test(lines[index - 1])) {
      return { error: `提示词文件第 ${index + 1} 行格式不对（常见原因是缩进没对齐）` };
    }
  }
  const values = new Map<string, string>();
  let current: string | null = null;
  let buffer: string[] = [];
  const flush = () => { if (current) values.set(current, buffer.join("\n").trim()); current = null; buffer = []; };
  for (const line of source.split("\n")) {
    const head = /^  ([A-Za-z0-9_.]+):\s*(\|-?)?\s*(.*)$/.exec(line);
    if (head) { flush(); current = head[1]; if (!head[2] && head[3]) buffer.push(head[3]); continue; }
    if (current && (line.startsWith("    ") || line.trim() === "")) { buffer.push(line.slice(4)); continue; }
    if (!line.startsWith("  #")) flush();
  }
  flush();
  const defaults = demoPromptDefaults();
  const overrides: Record<string, string> = {};
  const unknown: string[] = [];
  for (const [key, value] of values) {
    if (!defaults.has(key)) { unknown.push(key); continue; }
    if (value && value !== defaults.get(key)!.trim()) overrides[key] = value;
  }
  return { overrides, changed: Object.keys(overrides).length, unknown: unknown.sort(), diana_version: /^diana_version:\s*(.+)$/m.exec(source)?.[1]?.trim() };
}

// 演示头像：不能用真实 QQ 头像，就按序号画一张有底色和表情的小图，看起来像头像就行。
function demoUserAvatar(seed: number): string {
  const hue = (seed * 47) % 360;
  const mouth = seed % 3 === 0 ? "M24 41 Q32 47 40 41" : seed % 3 === 1 ? "M25 42 L39 42" : "M24 43 Q32 37 40 43";
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="hsl(${hue},70%,72%)"/><stop offset="1" stop-color="hsl(${(hue + 40) % 360},65%,52%)"/></linearGradient></defs><rect width="64" height="64" fill="url(#g)"/><circle cx="32" cy="34" r="17" fill="hsl(${hue},40%,93%)"/><circle cx="26" cy="32" r="2.4" fill="#333"/><circle cx="38" cy="32" r="2.4" fill="#333"/><path d="${mouth}" stroke="#333" stroke-width="2.2" fill="none" stroke-linecap="round"/></svg>`;
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`;
}
