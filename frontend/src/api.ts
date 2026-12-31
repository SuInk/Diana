import type { RandomRepeatConfig } from "./lib/random-repeat";
// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

import { trackScopeRequest } from "./lib/scope-transition";
import { configurationKindForMutation, notifyConfigurationChanged } from "./lib/configuration-sync";
import { describeServerFailure } from "./lib/gateway-error";
import type { BillingRange } from "./lib/billing";
import type { SendRetrySettings } from "./lib/send-retry-settings";
import type { AgentSafeModeCategory } from "./lib/agent-mode";

export type Provider = "openai_responses" | "openai_chat" | "openai_compatible" | "gemini" | "anthropic" | "typesafe";

export interface LLMRoleBinding {
  bot_id?: string;
  bot_name?: string;
  role: "chat" | "vision" | "media_parse" | "intent" | "image" | "reply_tone" | "scheduled_query" | "background" | "expert" | "tts" | "stt" | "video";
  role_label: string;
  model: string;
}

export interface LLMConfig {
  chatgpt_plan?: boolean;
  speech_params?: Partial<Record<"tts" | "stt" | "video", Record<string, string>>>;
  id?: string;
  name?: string;
  group?: string;
  description?: string;
  updated_at?: string;
  profiles?: LLMConfig[];
  provider: Provider;
  api_style?: "responses" | "chat_completions";
  api_key?: string;
  api_key_configured?: boolean;
  api_key_preview?: string;
  base_url?: string;
  models?: LLMModelInfo[];
  /** 后台定时按上游清单刷新模型列表，保留手动添加、停用和改过设置的模型。 */
  auto_sync_models?: boolean;
  /** 只读：最近一次后台自动同步成功的时间。 */
  models_synced_at?: string;
  model: string;
  image_model?: string;
  user_agent?: string;
  headers?: Record<string, string>;
  temperature?: number | null;
  /** 提供商统一覆盖值；0 或缺省表示使用单个模型的手动窗口或兜底值。 */
  context_window_tokens?: number;
  max_context_tokens?: number;
  /** 只读：本机内置的 User-Agent，新建配置时预填。只在配置集顶层返回。 */
  default_user_agent?: string;
  /** 只读回显：机器人模型分配里指向这套配置的用途，用来说明改它会影响谁。 */
  role_bindings?: LLMRoleBinding[];
  /** 只读回显：当前模型实际生效的窗口与请求上限，以及窗口的来源。 */
  effective_context_window_tokens?: number;
  effective_max_context_tokens?: number;
  context_window_source?: "user" | "model" | "fallback";
  /** 只读回显：模型清单里记的窗口，只作参考值，不参与计算。 */
  catalog_context_window_tokens?: number;
  /** 用户手填的输出上限；0 或缺省表示按模型上限。 */
  max_output_tokens?: number | null;
  /** 只读回显：默认模型没被调用方覆盖时实际发出的输出上限及来源；0 表示不发。 */
  effective_max_output_tokens?: number;
  max_output_tokens_source?: "user" | "default" | "provider";
  timeout_ms?: number;
  max_concurrency?: number;
  max_rps?: number;
}

export interface GenerateResponse {
  provider: Provider;
  model?: string;
  text: string;
  usage?: {
    input_tokens?: number;
    output_tokens?: number;
    total_tokens?: number;
  };
}

export interface ModelCandidateHealth {
  profile_id: string;
  model: string;
  failure_count: number;
  last_failure_at: string;
  cooldown_until?: string;
}

// 候选最近一次调用的时间和结果，只在服务端进程内保留，重启后清空。
export interface ModelCandidateCall {
  profile_id: string;
  model: string;
  at: string;
  ok: boolean;
}

export interface ModelHealthSnapshot {
  checked_at: string;
  candidates: ModelCandidateHealth[];
  calls?: ModelCandidateCall[];
}

export interface ModelRecoveryPolicy {
  transient_retries: number;
  retry_delay_milliseconds: number;
  transient_cooldown_seconds: number;
  status_cooldown_seconds: number;
  max_cooldown_seconds: number;
  respect_retry_after: boolean;
  failures_before_cooldown?: number;
}

export interface ImageGenerateResponse {
  provider: Provider;
  model?: string;
  images: string[];
}

export interface LLMModelInfo {
  reasoning_efforts?: string[];
  /** 只读：不看手动设置时 models.dev 或上游清单给的档位。 */
  catalog_reasoning_efforts?: string[];
  disabled?: boolean;
  id: string;
  name?: string;
  object?: string;
  owned_by?: string;
  created?: number;
  input_modalities?: string[];
  output_modalities?: string[];
  context_window_tokens?: number;
  max_input_tokens?: number;
  max_output_tokens?: number;
  /** 本地补充的模型 ID，同步时保留。 */
  custom?: boolean;
  /** 用户针对这个模型设置的窗口；上游目录的窗口仍只作参考。 */
  context_window_override?: number;
  capabilities_override?: {
    input_modalities: string[];
    output_modalities: string[];
  };
  /** 单个模型的最大输入：只收紧这一个模型单次请求里输入能占的预算。 */
  max_input_tokens_override?: number;
  /** 单个模型的最大输出，优先于提供商统一设置。 */
  max_output_tokens_override?: number;
  /** 这个模型可选的思考档位，从低到高；设了就只认这些。 */
  reasoning_efforts_override?: string[];
  /** 思考参数怎么发；空表示按协议和模型名自动折算。 */
  reasoning_mode?: string;
  /** 每档合并进请求体的自定义 JSON 对象，null 值表示删掉这个键。 */
  reasoning_params?: Record<string, Record<string, unknown>>;
}

export interface LLMModelsResponse {
  models: LLMModelInfo[];
}

/** 拒答话术：决定机器人不正面回答时说什么。见后端 RefusalStrategy。 */
export type RefusalStrategy = "smart" | "rewrite" | "explain" | "vague" | "permissive";

/** 对话模型怎么看图：自动（能看图的对话模型直接看原图，否则描述 + 按需问视觉理解）、仅文字描述。见后端 ImageInputMode。 */
export type ImageInputMode = "auto" | "text";

export type MessageRelayKind = "group" | "private";

/** 互通链路的一端：某台机器人上的某个群聊或某个人。 */
export interface MessageRelayEndpoint {
  profile_id: string;
  platform?: string;
  kind: MessageRelayKind;
  target_id: string;
}

/** 一条互通链路恒为两端，两端之间双向转发。 */
export interface MessageRelayPair {
  id: string;
  name?: string;
  enabled: boolean;
  endpoints: MessageRelayEndpoint[];
}

/** 群退避与入站重跑参数见 SendRetrySettings；机器人级 0 或留空按默认值。 */
export interface BotProfileConfig extends SendRetrySettings {
  connection_profile_id?: string;
  connection_reply_prefix?: boolean;
  marked_bot_ids?: string[];
  participation?: import("./lib/participation").ParticipationPreferences;
  id?: string;
  name?: string;
  platform?: string;
  avatar_url?: string;
  profiles?: BotProfileConfig[];
  /** 跨机器人的消息互通链路，一条链路连两个会话。 */
  message_relays?: MessageRelayPair[];
  enabled: boolean;
  onebot_transport?: "reverse_ws" | "forward_ws" | "http";
  onebot_ws_endpoint?: string;
  onebot_http_url?: string;
  onebot_http_secret?: string;
  onebot_http_secret_configured?: boolean;
  onebot_reverse_ws_endpoint: string;
  onebot_access_token?: string;
  onebot_access_token_configured?: boolean;
  /** 已保存 token 的掩码预览（前几位…后几位），仅用于展示。 */
  onebot_access_token_preview?: string;
  /** Telegram 走官方 Bot API 长轮询，凭据与 OneBot 完全不同。 */
  telegram_bot_token?: string;
  telegram_bot_token_configured?: boolean;
  telegram_api_base_url?: string;
  /** 默认抑制其他 Bot 的群消息；语义判断提到本机器人时放行。 */
  telegram_suppress_bot_messages?: boolean;
  telegram_rich_messages?: boolean;
  /** OneBot 私聊准备回复时显示「对方正在输入」，默认开启。 */
  qq_typing_enabled?: boolean;
  /** QQ 开放平台机器人，出站 WebSocket 网关。 */
  qq_app_id?: string;
  qq_app_secret?: string;
  qq_app_secret_configured?: boolean;
  qq_sandbox?: boolean;
  /** 微信 iLink：凭据只能扫码写入，这里只读。 */
  weixin_bot_id?: string;
  weixin_user_id?: string;
  weixin_bot_token?: string;
  weixin_bot_token_configured?: boolean;
  /** iMessage：Mac 上的 BlueBubbles Server，webhook 回调进来。 */
  imessage_server_url?: string;
  imessage_password?: string;
  imessage_password_configured?: boolean;
  imessage_webhook_token?: string;
  imessage_webhook_token_configured?: boolean;
  imessage_poll_seconds?: number;
  /** 回调型平台要填到对方后台的路径，只读。 */
  callback_path?: string;
  bot_account?: string;
  owner_id?: string;
  /** 主人指定的管理员账号：全部管理权限，但不是主人。 */
  admin_ids?: string[];
  owner_login_enabled?: boolean;
  owner_llm_config_enabled?: boolean;
  group_triggers?: string[];
  /** 拒答话术；不设等同 smart（由模型按语境判断说不说原因）。 */
  refusal_strategy?: RefusalStrategy;
  /** 语气跟随一天的时间变化（深夜话少、清早迷糊、晚上松弛）；不设等同关闭。 */
  /** 流式调用模型，用于统计首 token 时间；回复仍是攒齐了再发。不设等同关闭。 */
  llm_streaming_enabled?: boolean;
  /** 会话标识隐私代理：发给模型前把账号、群号和消息 ID 换成别名；不设等同开启。 */
  llm_identity_masking_enabled?: boolean;
  /** 隐私代理开着时，正文里直接写的本群成员账号也换成别名；不设等同开启。 */
  llm_identity_body_account_mapping_enabled?: boolean;
  /** 密钥和凭据隐私代理：发给模型前把密钥、令牌、私钥和密码换成占位符；不设等同开启。 */
  llm_secret_masking_enabled?: boolean;
  /** 个人号码和邮箱隐私代理总开关：未设时继承 llm_secret_masking_enabled（全空等同开启）。 */
  llm_personal_info_masking_enabled?: boolean;
  /** 个人号码与邮箱代理开着时，分别控制身份证号、银行卡号、手机号、邮箱；不设等同开启。 */
  llm_id_card_masking_enabled?: boolean;
  llm_bank_card_masking_enabled?: boolean;
  llm_phone_masking_enabled?: boolean;
  llm_email_masking_enabled?: boolean;
  disabled_groups?: string[];
  /** 新加入的群默认工不工作；逐群开关在群管理里，一个群一份。 */
  group_admission?: GroupAdmission;
  /** 私聊准入；不设默认仅主人。 */
  private_admission?: PrivateAdmission;
  /** 全局回复门槛（等级/时段/用户名单）；不设表示无门槛。 */
  reply_gate?: ReplyGate | null;
  welcome_enabled?: boolean;
  welcome_message?: string;
  /** 欢迎词模式：fixed 固定文本 / template 模板池随机 / llm 按人设实时生成；不设等同 fixed。 */
  welcome_mode?: "fixed" | "template" | "llm";
  /** 口吻模板池，每条一行，可用 {user_id}{nickname}{group}{group_id} 占位；template/llm 回落时使用。 */
  welcome_templates?: string[];
  /** LLM 欢迎词每群冷却秒数；不设用默认值 300。 */
  welcome_llm_cooldown_seconds?: number;
  /** 试验性的主动开口：群里冷场、主人好久没来时自己先说一句；不设就是没开。 */
  proactive_messaging?: ProactiveMessaging | null;
  /** 这台机器人的 SOUL.md：她是谁、在乎什么、怎么说话。整份原样放在系统提示词最前面。 */
  system_prompt?: string;
  /** 是否在内容与工具处理完成后单独整理最终回复口吻。 */
  reply_composer?: "maibot";
  /** 可选回复口吻；留空使用内置默认。 */
  maibot_reply_style?: string;
  /** 后端当前实际使用的内置回复口吻，只读，供编辑器展示和恢复。 */
  reply_tone_default?: string;
  /** 回复过滤正则，每条命中的内容在发送前从回复里删掉，带 replace 的换成那段文字。 */
  reply_filter_rules?: ReplyFilterRule[];
  reply_split_rules?: string[];
  response_mode?: "quiet" | "assistant" | "standard" | "active" | "super_active" | "custom";
  /** 记录完整模型上下文、工具参数和调用结果；默认关闭。 */
  debug_mode_enabled?: boolean;
  /** 回复行为个性化：on 每条都带、off 从不带、auto 交给模型自己判断；缺省等价于 on。 */
  reply_reference_mode?: "on" | "off" | "auto";
  /** 谁能问出机器人所用的模型：owner 仅主人、everyone 所有人（默认）。主人始终能看和改。 */
  model_disclosure?: "none" | "owner" | "everyone";
  /** 谁能问出项目开源地址：owner 仅主人、everyone 所有人（默认）。 */
  repository_disclosure?: "owner" | "everyone";
  mention_user_mode?: "on" | "off" | "auto";
  /** 自动配图发送顺序：before 先发表情（默认）、after 后发表情、auto 由模型决定；不改变是否配图。 */
  sticker_reply_order?: "before" | "after" | "auto";
  markdown_to_plain?: boolean;
  /** QQ 官方机器人单聊准备回复时显示「对方正在输入」；缺省关闭。 */
  qq_official_input_notify?: boolean;
  /** QQ 官方机器人的按钮模板 ID，模型没填按钮时挂它；留空不挂。 */
  qq_official_keyboard_template?: string;
  error_notify_enabled?: boolean;
  /** 机器人在群里被禁言时暂停回复（只记上下文）；缺省开启。 */
  muted_reply_pause_enabled?: boolean;
  /** 暂停回复期间语音是否照常转文字；缺省开启。 */
  muted_voice_transcription_enabled?: boolean;
  /** 暂停回复期间图片是否照常识别成文字；缺省开启。 */
  muted_image_description_enabled?: boolean;
  /** 暂停回复期间是否照常做回复判断（只记录结果，不生成不发送）；缺省关闭。 */
  muted_reply_judgment_enabled?: boolean;
  error_persona_reply_enabled?: boolean;
  error_reply_prefix?: string;
  send_retry_attempts?: number;
  /** 周期订阅（RSS、定时查询、仓库订阅）连续失败几次才报一次警。留空按 5 次，0 表示出错不通知。 */
  send_chunk_interval_ms?: number;
  private_closing_grace?: number;
  inbound_group_concurrency?: number;
  inbound_private_concurrency?: number;
  /** 按用途分配模型：chat/vision/intent/image/tts/stt/video → 渠道（或渠道分组）+模型。 */
  auto_image_description?: boolean;
  auto_video_preprocess?: boolean;
  image_input_mode?: ImageInputMode;
  web_search?: WebSearchAssignment;
  /** 这台机器人的搜索开关、来源顺序与参数；未保存过时沿用升级前的全局值。 */
  web_search_override?: WebSearchAssignment;
  model_roles?: Record<string, {
	 follow_chat?: boolean;
    /** 候选表里「跟随对话」那一行，可以和独立模型混排；整档跟随仍用 follow_chat。 */
    follow_chat_route?: boolean;
    profile_id?: string;
    group?: string;
    model: string;
    provider_id?: string;
    model_id?: string;
    routing_strategy?: "smart" | "failover" | "round_robin" | "weighted";
    weight?: number;
    disabled?: boolean;
    standby?: boolean;
    fallbacks?: Array<{ follow_chat_route?: boolean; profile_id?: string; group?: string; model: string; provider_id?: string; model_id?: string; weight?: number; disabled?: boolean; standby?: boolean; reasoning_effort?: string }>;
    /** 音视频插槽（tts/stt/video）的参数：音色、格式、语速、语言、分辨率等。 */
    params?: Record<string, string>;
    /** 这条模型路由的思考强度；空表示不发，交给模型默认。 */
    reasoning_effort?: string;
  }>;
  model_recovery_policy?: ModelRecoveryPolicy;
  /** 空转检测开关；累计空转达到阈值后是否暂停由临时响应屏蔽决定；默认开启。 */
  bot_reply_loop_detection_enabled?: boolean;
  /** 仅兼容旧配置；运行时不再执行发送前语义去重。 */
  reply_semantic_dedup_enabled?: boolean;
  /** 临时响应屏蔽总开关：空转、反复拒答、私聊叫停都靠它暂停响应账号；默认开。 */
  reply_suppression_enabled?: boolean;
  /** 每次屏蔽时长的随机范围（分钟）；0 或缺省用默认 10–30。 */
  reply_suppression_min_minutes?: number;
  reply_suppression_max_minutes?: number;
  /** 30 分钟内判中几次空转就屏蔽；0 或缺省用默认 3。 */
  bot_reply_loop_threshold?: number;
  /** 30 分钟内拒答几次就屏蔽；0 或缺省用默认 4。 */
  reply_refusal_threshold?: number;
  /** 机器人级账号安全审核总开关；开启后主动和直接回复都审核，关闭后都不审核。 */
  reply_account_safety_audit_master_enabled?: boolean;
  /** 私聊回复是否也审核账号安全；默认不审。 */
  reply_account_safety_audit_private_enabled?: boolean;
  /** 机器人发出的图片先过识图模型的账号安全审核；没过的图换成说明，文字照发。默认关。 */
  reply_image_audit_enabled?: boolean;
  /** 自定义账号风险范围；留空使用内置规则。 */
  reply_account_safety_audit_prompt?: string;
  /** 后端当前实际使用的内置账号风险范围，只读，供编辑器展示。 */
  reply_account_safety_audit_default?: string;
  /** 笔记本是否跨群共用一本；默认按会话隔离。 */
  notebook_shared_scope_enabled?: boolean;
  /** 群内说法自动学习；缺省为开，明确解释直接记，未知词联网查证。 */
  slang_learning_enabled?: boolean;
  /** 提示词增强开关；缺省等价于开启。 */
  prompt_inject_time?: boolean;
  prompt_inject_plaintext_rules?: boolean;
  prompt_inject_group_sender?: boolean;
  prompt_chinese_slang_hint?: boolean;
  /** 接话评分的补充判据：本群的称呼、黑话和禁区，拼在内置评分提示词尾部，最多 1000 字。 */
  proactive_reply_extra_criteria?: string;
  /** 改过的内置提示词正文，按提示词键存；没出现的键用内置默认值。见「提示词」页。 */
  prompt_overrides?: Record<string, string>;
  /** 主动回复路由放行后的确定性采样率，范围 0~1。 */
  proactive_reply_chance?: number;
  /** 主动回复最低置信度，范围 0~1，默认 0.9。 */
  proactive_reply_threshold?: number;
  /** 闲聊插话总开关。 */
  random_repeat?: RandomRepeatConfig;
  chat_in_enabled?: boolean;
  /** 回复欲望档位。 */
  chat_in_level?: "off" | "low" | "medium" | "high" | "max";
  chat_in_threshold?: number;
  chat_in_chance?: number;
  chat_in_cooldown_seconds?: number;
  /** @deprecated 仅兼容历史配置，读取时迁移为极高回复欲望。 */
  natural_interjection_enabled?: boolean;
  max_input_chars?: number;
  max_reply_chars?: number;
  /** 自然分条：模型用 <diana-message/> 开始下一条、<diana-br/> 在当前消息内换行；真实换行不参与布局。 */
  natural_reply_split_enabled?: boolean;
  /** 连续消息合并置信度百分比，1–100；未设置时默认 75。 */
  reply_merge_confidence_percent?: number;
  reply_preserve_line_breaks?: boolean;
  /** 换行分条：消息内每次换行另发一条，列表、表格和代码块整块不拆；需允许多条发送。 */
  reply_line_split_enabled?: boolean;
  /** 模拟打字延时：连发时按下一条的字数等待，不低于分段发送间隔，最长 6 秒。 */
  typing_delay_enabled?: boolean;
  /** 模拟打字每字毫秒数，1–1000；留空按 100。 */
  typing_delay_per_char_ms?: number;
  social_reply_enabled?: boolean;
  /** @deprecated 仅兼容历史配置，不再限制聊天分条。 */
  reply_max_bubbles?: number;
  /** @deprecated 仅兼容历史配置，不再限制聊天长度。 */
  direct_reply_chunk_size?: number;
  /** 合并转发卡片总开关；关闭时两个阈值都不生效。 */
  forward_reply_enabled?: boolean;
  /** 正文超过多少字改用合并转发卡片；未设置或 0 表示不按字数触发。 */
  forward_reply_threshold?: number;
  /** 切出超过多少块改用合并转发卡片；未设置或 0 表示不按块数触发。 */
  forward_reply_chunk_threshold?: number;
  recall_reply_auto_delete_enabled?: boolean;
  recall_reply_auto_delete_delay_seconds?: number;
  /** 是否理会普通成员发的指令（斜杠指令、/bind、#diana）；关闭后一律当没看见。主人和管理员不受影响。默认开启。 */
  member_commands_enabled?: boolean;
  max_context_tokens?: number;
  /** 每次回复带几条最近聊天记录（含触发这一轮的那条），5–200；不设按 80 条。群里留空跟随机器人。 */
  recent_message_limit?: number;
  /** 滚动 5 小时窗口里的模型调用次数上限；留空或 0 表示不限。 */
  image_generation_cooldown_seconds?: number;
  video_generation_cooldown_seconds?: number;
  model_call_quota?: number;
  /** 每个群每天能成功生图（含改图）的次数；群配置可覆盖。留空或 0 表示不限，主人不受限。 */
  image_generation_daily_group_limit?: number;
  /** 每个人每天能成功生图的次数，跨群和私聊合计；留空或 0 表示不限，主人不受限。 */
  image_generation_daily_user_limit?: number;
  /** 每个群每天能生成视频的次数（任务受理后失败也算）；群配置可覆盖。留空或 0 表示不限，主人不受限。 */
  video_generation_daily_group_limit?: number;
  /** 每个人每天能生成视频的次数，跨群和私聊合计；留空或 0 表示不限，主人不受限。 */
  video_generation_daily_user_limit?: number;
  /** 每日次数在哪个时区的零点重置（IANA 名）；留空跟随机器人时区。 */
  daily_limit_timezone?: string;
  /** 机器人时区（IANA 名）：当前时间、回复时段、每日次数、提醒换算都按它；留空读 TZ，再用本机时区，本机是 UTC 时按 Asia/Shanghai。 */
  timezone?: string;
  /** 断线或重启后，每个会话最多补处理最近多少条消息；默认 3，最大 100。 */
  history_backfill_message_limit?: number;
  /** 持久化提取稳定事实、偏好和会话摘要；缺省等价于开启。 */
  /** 允许在同一机器人下检索其他群的非敏感记忆和聊天历史；缺省关闭。 */
  cross_group_memory_enabled?: boolean;
  cross_platform_memory_enabled?: boolean;
  /** 这台机器人要不要带上世界书（世界观设定库）；缺省开启，树为空时开着也不注入。 */
  world_book_enabled?: boolean;
  /** 小窝：零花钱钱包、愿望单和房间，全是虚拟账本；缺省关闭。 */
  own_space_enabled?: boolean;
  /** 免确认码额度（分）：不超过它的购买提议主人回「同意」即可；缺省 0 表示每次都要确认码。 */
  wallet_quick_approve_cents?: number;
  wallet_auto_approve_cents?: number;
  feed_auto_reply_enabled?: boolean;
  /** 情绪系统：随相处涨落、随时间回落的心情，只影响语气；缺省关闭。 */
  mood_enabled?: boolean;
  /** 被戳一戳时回一句（OneBot）；缺省关闭。 */
  poke_reply_enabled?: boolean;
  dict_segment_enabled?: boolean;
  semantic_search_enabled?: boolean;
  max_bot_concurrency?: number;
  request_timeout_ms?: number;
  /** 单次模型请求（含流式接收）的硬上限；0 或缺省用默认的 5 分钟。每个候选各自计时，没有整条调用的总期限。 */
  model_request_timeout_ms?: number;
  /** 旧的「启用 Agent」开关，后端迁移后恒为 true，只为兼容保留。 */
  agent_enabled?: boolean;
  /** standard 标准模式（全部能力）/ safe 安全模式（关掉高风险能力，主人也一样）。新建默认 standard，safe 只在主人选择时开启。 */
  agent_mode?: string;
  agent_command_timeout_ms?: number;
  agent_command_sandbox_allow_network?: boolean;
  /** 工作区容器里的 bash / sh_reset：off / owner（仅主人，默认）/ all。 */
  agent_box_access?: string;
  /** 每个会话工作区容器 /work 的大小上限（MB），默认 5120。 */
  agent_box_disk_limit_mb?: number;
  agent_browser_cdp_url?: string;
  agent_browser_timeout_ms?: number;
  agent_browser_screenshot_access?: BrowserScreenshotAccess;
  agent_browser_operation_access?: BrowserOperationAccess;
  /** 登录态浏览器：owner（默认）/ off。旧版 all 由加载时拆分。 */
  agent_browser_access?: string;
  /** 沙箱浏览器：off（默认）/ owner / all。 */
  agent_sandbox_browser_access?: string;
}

export interface PluginSettingOption {
  value: string;
  label: string;
}

export interface WebSearchAssignment {
  provider_ids: string[];
  disabled?: boolean;
  max_results?: number;
  provider_timeout_seconds?: number;
  total_timeout_seconds?: number;
  source_recall?: boolean;
  reply_link_policy?: "on_request" | "always" | "never";
  source_priority?: "api" | "browser";
  /** 列表里暂时关掉的来源，搜索时跳过。 */
  disabled_provider_ids?: string[];
}

export interface HTTPSearchConfig {
  method?: "GET" | "POST";
  auth_type?: "none" | "bearer" | "header";
  auth_header?: string;
  params?: Record<string, unknown>;
  results_path?: string;
  url_path?: string;
  title_path?: string;
  snippet_path?: string;
}

export interface SearchProvider {
  id: string;
  name: string;
  type: "exa_mcp" | "tavily" | "perplexity" | "tinyfish" | "brave" | "deepseek" | "search_mcp" | "browser" | "http";
  url: string;
  tool?: string;
  query_param?: string;
  results_param?: string;
  disabled?: boolean;
  api_key_configured?: boolean;
  http_config?: HTTPSearchConfig;
}

export interface SearchProviderTestResult {
  content?: string;
  duration_ms: number;
  http_status?: number;
  result_count: number;
  error?: string;
}

export interface SearchConfiguration {
  providers: SearchProvider[];
  default_assignment: WebSearchAssignment;
}

export function getSearchProviders(): Promise<SearchConfiguration> {
  return requestJSON<SearchConfiguration>("/api/assistant/search-providers");
}

export function getSearchAssignment(): Promise<WebSearchAssignment> {
  return requestJSON<WebSearchAssignment>("/api/assistant/search-assignment");
}

export function saveSearchAssignment(assignment: WebSearchAssignment): Promise<WebSearchAssignment> {
  return requestJSON<WebSearchAssignment>("/api/assistant/search-assignment", { method: "PUT", body: JSON.stringify(assignment) });
}

export function saveSearchProvider(provider: SearchProvider & { api_key?: string; clear_api_key?: boolean }): Promise<SearchConfiguration> {
  return requestJSON<SearchConfiguration>("/api/assistant/search-providers", { method: "POST", body: JSON.stringify(provider) });
}

export function deleteSearchProvider(id: string): Promise<SearchConfiguration> {
  return requestJSON<SearchConfiguration>(`/api/assistant/search-providers/${encodeURIComponent(id)}`, { method: "DELETE" });
}

// reorderSearchProviders 提交整个目录的新顺序，ids 必须包含全部提供商。
export function reorderSearchProviders(ids: string[]): Promise<SearchConfiguration> {
  return requestJSON<SearchConfiguration>("/api/assistant/search-providers/order", { method: "PUT", body: JSON.stringify({ ids }) });
}

export type SearchProviderWithKey = SearchProvider & { api_key?: string };

export function exportSearchProviders(): Promise<{ providers: SearchProviderWithKey[] }> {
  return requestJSON<{ providers: SearchProviderWithKey[] }>("/api/assistant/search-providers/export");
}

export function importSearchProviders(providers: SearchProviderWithKey[]): Promise<SearchConfiguration> {
  return requestJSON<SearchConfiguration>("/api/assistant/search-providers/import", { method: "POST", body: JSON.stringify({ providers }) });
}

export function testSearchProvider(provider: SearchProvider & { api_key?: string; clear_api_key?: boolean }, query: string): Promise<SearchProviderTestResult> {
  return requestJSON<SearchProviderTestResult>("/api/assistant/search-providers/test", { method: "POST", body: JSON.stringify({ provider, query }) });
}

export interface PluginSettingSpec {
  key: string;
  label: string;
  description?: string;
  type: "bool" | "number" | "string" | "select" | "multi_select" | "text" | "size" | "platform_level_rules" | "coding_agents" | "llm_profile" | "bot_profile";
  /** 只在另一个设置取这些值时显示。 */
  show_when?: { key: string; values: string[] };
  default: unknown;
  min?: number;
  max?: number;
  step?: number;
  unit?: string;
  options?: PluginSettingOption[];
  /** 多行文本框的建议行高；模板类设置比默认四行更高。 */
  rows?: number;
  /** 值为空时运行时实际用的内容（默认提示词、模板、清单）；界面直接显示在框里，和它一样就存空串。 */
  fallback?: string;
  /** 默认内容随另一个设置变：按 key 的当前值查 values，查不到用 fallback。 */
  fallback_by?: { key: string; values: Record<string, string> };
  /** 凭据类设置；读接口不返回明文，提交空串表示保持原值。 */
  secret?: boolean;
  // 只能全局设置、不能按群覆盖（端口、连接这类进程里只有一份的资源）。
  global_only?: boolean;
  /** 可覆盖的作用域：bot、group、user。缺省兼容旧插件的 bot/group 行为。 */
  scopes?: Array<"bot" | "group" | "user">;
  /** 可修改此设置的角色：owner、group_admin、member。 */
  configure_by?: Array<"owner" | "group_admin" | "member">;
  /** bot_profile 类型只列这些平台的机器人；候选项由列表接口现填进 options。 */
  profile_platforms?: string[];
}

/** 插件此刻跑得怎么样；只有会报状态的插件、并且开着时才有。 */
export interface PluginRuntimeStatus {
  summary: string;
  /** 要处理的问题，每条带怎么修；空表示一切正常。 */
  problems?: string[];
  recent?: string;
  /** recent 的 Unix 秒。 */
  recent_at?: number;
}

export interface PluginManifest {
  id: string;
  name: string;
  version: string;
  description: string;
  official: boolean;
  built_in: boolean;
  /** 已内化为基础能力：始终启用、不在插件页显示，可调参数（如有）在机器人页。 */
  internal?: boolean;
  default_disabled?: boolean;
  permissions?: string[];
  platforms?: string[];
  platform_notes?: Record<string, string>;
  settings?: PluginSettingSpec[];
  /** 插件提供的聊天指令；插件关着时这些指令不存在。 */
  commands?: PluginCommandSpec[];
}

export interface PluginCommandSpec {
  /** slash 是不带斜杠的指令名，phrase 是整条口令。 */
  name: string;
  kind: "slash" | "phrase";
  usage: string;
  description: string;
  /** 为 false 时只有主人和管理员能用。 */
  member_allowed?: boolean;
  /** 设了就由这个插件设置决定谁能用：值为 all 时群成员可用，此时不看 member_allowed。 */
  audience_setting?: string;
  /** 口令指令可自定义时指向的插件设置，非空值代替 name 当口令。 */
  phrase_setting?: string;
}

export interface PluginState {
  shared_config_source?: string;
  profile_enabled?: Record<string, boolean>;
  /** 只在「全部机器人」视图里出现：几台机器人开着、一共几台。 */
  enabled_profiles?: number;
  profile_count?: number;
  manifest: PluginManifest;
  installed: boolean;
  enabled: boolean;
  /** 用户显式覆盖的设置值，默认值以 manifest.settings 声明为准。 */
  settings?: Record<string, unknown>;
  /** 凭据是否已配置；明文永远不会下发。 */
  secrets_configured?: Record<string, boolean>;
  /** 已配置凭据的掩码预览（前几位…后几位），不含明文。 */
  secrets_preview?: Record<string, string>;
  /** 第三方仓库插件的安装来源；有它才显示更新入口。 */
  repo_source?: RepoPluginSource;
  runtime_status?: PluginRuntimeStatus;
}

export interface RepositoryIssueSummary {
  number: number;
  title: string;
  state: string;
  url: string;
  labels?: string[];
  updated_at?: string;
}

export interface RepositoryIssueCreateResult {
  ok: boolean;
  outcome?: string;
  repository?: string;
  failure_code?: string;
  message: string;
  issue?: RepositoryIssueSummary;
  candidates?: RepositoryIssueSummary[];
  requires_confirmation?: boolean;
  confirmation_token?: string;
  idempotent?: boolean;
  reconciled?: boolean;
  redactions?: number;
}

export interface RepositoryIssueDraft {
  id: string;
  platform?: string;
  profile_id?: string;
  group_id: string;
  repository: string;
  requester_id: string;
  requester_name?: string;
  input: { title?: string; body?: string; labels?: string[] };
  status: "pending" | "created" | "cancelled";
  /** 待审批草稿的失效时刻，过期后群里的确认码不再可用，可在后台还原。 */
  expires_at?: string;
  /** 当前确认码；后台还原过期草稿会换成新的。历史草稿没有这个字段，按草稿 ID 前六位取。 */
  confirmation_code?: string;
  issue_number?: number;
  issue_url?: string;
  resolved_by?: string;
  created_at: string;
  updated_at: string;
}

export interface ResolverDependency {
  name: string;
  purpose: string;
  available: boolean;
  path?: string;
  version?: string;
  /** 不可用时说明卡在哪一步；没法一键安装的依赖只靠「需手动安装」说不清原因。 */
  detail?: string;
  installable: boolean;
  installer?: string;
}

export interface PluginDependencyResponse {
  /** 按插件 ID 分组，界面据此决定在哪张卡片上显示。 */
  plugins: Record<string, ResolverDependency[]>;
}

export interface ResolverDependencyInstallResponse {
  dependency: ResolverDependency;
  /** 按插件 ID 分组，只包含这次受影响的那一组。 */
  plugins: Record<string, ResolverDependency[]>;
  installer?: string;
}

/** 分群的 SendRetrySettings 留空跟随机器人。 */
/** 群规则防御。所有开关默认关闭，数值留空时后端用默认值。 */
export interface GroupGovernance {
  anti_spam_enabled?: boolean;
  spam_window_seconds?: number;
  spam_max_messages?: number;
  spam_max_repeats?: number;
  spam_recall_enabled?: boolean;
  keyword_filter_enabled?: boolean;
  /** 每条一行；re: 开头按正则，其余按不区分大小写的子串。 */
  keyword_rules?: string[];
  /** 第 2、3… 次违规的禁言秒数；第一次只警告。 */
  penalty_ladder_seconds?: number[];
  strike_reset_minutes?: number;
  warning_message?: string;
  member_leave_audit_enabled?: boolean;
  /** 成员编辑已发消息时把改前改后私聊发给主人；目前只有 Telegram 推送编辑。 */
  message_edit_audit_enabled?: boolean;
}

export interface BotGroupConfig extends SendRetrySettings {
  chat_model?: { profile_id: string; model: string; /** 后端整条路由覆盖，前端只用来判断是否单独设过。 */ route?: unknown };
  marked_bot_ids?: string[];
  participation?: import("./lib/participation").ParticipationPreferences;
  bot_profile_id?: string;
  group_id: string;
  enabled: boolean;
  enabled_set?: boolean;
  /** 本群停用后怎么处理，覆盖机器人的「群停用后」；空或不设跟随机器人。 */
  disabled_mode?: GroupDisabledMode;
  group_triggers?: string[];
  /** 本群的 SOUL.md，整份替换机器人的；留空沿用机器人的。 */
  system_prompt?: string;
  /** 兼容旧版回复模式；新界面统一映射为回复欲望。 */
  response_mode?: "" | "quiet" | "assistant" | "standard" | "active" | "super_active" | "custom";
  welcome_enabled?: boolean;
  welcome_message?: string;
  /** 欢迎词模式：fixed 固定文本 / template 模板池随机 / llm 按人设实时生成；不设等同 fixed。 */
  welcome_mode?: "" | "fixed" | "template" | "llm";
  /** 口吻模板池，每条一行，可用 {user_id}{nickname}{group}{group_id} 占位；留空跟随机器人。 */
  welcome_templates?: string[];
  /** LLM 欢迎词每群冷却秒数；不设跟随机器人。 */
  welcome_llm_cooldown_seconds?: number;
  max_context_tokens?: number;
  /** 每次回复带几条最近聊天记录（含触发这一轮的那条），5–200；不设按 80 条。群里留空跟随机器人。 */
  recent_message_limit?: number;
  /** 滚动 5 小时窗口里的模型调用次数上限；留空或 0 表示不限。 */
  model_call_quota?: number;
  /** 这个群每天能成功生图的次数：不带跟随机器人，0 本群不限，正数是本群上限。 */
  image_generation_daily_group_limit?: number | null;
  /** 这个群每天能生成视频的次数：不带跟随机器人，0 本群不限，正数是本群上限。 */
  video_generation_daily_group_limit?: number | null;
  max_reply_chars?: number;
  /** 本群的自然分条开关；不设表示跟随机器人。 */
  natural_reply_split_enabled?: boolean;
  /** 本群连续消息合并置信度百分比；未设置时跟随机器人。 */
  reply_merge_confidence_percent?: number;
  reply_preserve_line_breaks?: boolean;
  /** 本群的换行分条开关；不设表示跟随机器人。 */
  reply_line_split_enabled?: boolean;
  /** 本群的模拟打字延时开关；不设表示跟随机器人。 */
  typing_delay_enabled?: boolean;
  /** @deprecated 仅兼容历史配置，不再限制聊天分条。 */
  reply_max_bubbles?: number;
  /** @deprecated 仅兼容历史配置，不再限制聊天长度。 */
  direct_reply_chunk_size?: number;
  /** 已按「留空跟随机器人」保存过；新版界面保存时总是带上，免得后端把填的值当旧快照清掉。 */
  inheritance_migrated?: boolean;
  /** 本群合并转发：不设跟随机器人，false 本群关闭，true 本群单独设置。 */
  forward_reply_enabled?: boolean;
  /** 本群单独设置时正文超过多少字改用合并转发卡片；不设跟随机器人。 */
  forward_reply_threshold?: number;
  /** 本群单独设置时切出超过多少块改用合并转发卡片；不设跟随机器人。 */
  forward_reply_chunk_threshold?: number;
  proactive_reply_chance?: number;
  proactive_reply_threshold?: number;
  /** 本群闲聊插话总开关；不设表示跟随机器人。 */
  random_repeat?: RandomRepeatConfig;
  chat_in_enabled?: boolean;
  /** 本群回复欲望；不设表示跟随机器人。 */
  chat_in_level?: "off" | "low" | "medium" | "high" | "max";
  chat_in_threshold?: number;
  chat_in_chance?: number;
  chat_in_cooldown_seconds?: number;
  /** @deprecated 仅兼容历史配置，读取时迁移为极高回复欲望。 */
  natural_interjection_enabled?: boolean;
  /** 本群是否开启社交性回应；不设表示跟随机器人。 */
  social_reply_enabled?: boolean;
  minimum_reply_member_level?: number;
  /** 查看撤回消息后的回复是否自动撤回。 */
  recall_reply_auto_delete_enabled?: boolean;
  /** 自动撤回前的保留时间，单位为秒。 */
  recall_reply_auto_delete_delay_seconds?: number;
  /** 本群是否理会普通成员发的指令；不设表示跟随机器人。 */
  member_commands_enabled?: boolean;
  /** 本群账号安全审核；不设表示跟随机器人，false 会同时关闭主动与直接回复审核。 */
  reply_account_safety_audit_enabled?: boolean;
  /** 本群自定义账号安全规则；留空跟随机器人。 */
  reply_account_safety_audit_prompt?: string;
  /** 本群主动开口：不设跟随机器人，false 本群不主动说话，true 机器人没开也让本群开。 */
  proactive_messaging_enabled?: boolean;
  /** 本群被禁言时是否暂停回复；不设表示跟随机器人。 */
  muted_reply_pause_enabled?: boolean;
  /** 本群暂停回复期间是否转写语音、识别图片、做回复判断；不设表示跟随机器人。 */
  muted_voice_transcription_enabled?: boolean;
  muted_image_description_enabled?: boolean;
  muted_reply_judgment_enabled?: boolean;
  /** 本群接话评分的补充判据；留空跟随机器人，最多 1000 字。 */
  proactive_reply_extra_criteria?: string;
  /** 本群对 MCP / Skill 的覆盖：档位（off/owner/admins/members，留空跟随机器人）加白名单、黑名单。
   *  判定顺序是停用 > 黑名单 > 白名单 > 档位。 */
  extension_access?: Record<string, { tier?: string; allow?: string[]; deny?: string[] }>;
  plugin_overrides?: Record<string, boolean>;
  /** 按插件、按字段保存的群级非密钥设置覆盖；缺失字段沿用全局。 */
  plugin_setting_overrides?: Record<string, Record<string, unknown>>;
  /** 本群专属回复时间、屏蔽账号与准入门槛；不设表示跟随全局。 */
  reply_gate?: ReplyGate | null;
  /** 本群规则防御（刷屏、违规词、退群审计），只有群级；不设等于全部关闭。 */
  governance?: GroupGovernance | null;
  updated_at?: string;
}

export interface BotGroupSummary extends BotGroupConfig {
  external_group_id?: string;
  group_name?: string;
  avatar_url?: string;
  member_count?: number;
  max_member_count?: number;
  configured: boolean;
  joined: boolean;
  /** 复用同一条连接、在这个群也开着的其它机器人：这个群会收到多份回复。 */
  shared_with?: BotGroupSharedBot[];
  /** 额度窗口内已用的调用次数，以及算过继承后真正生效的上限。 */
  quota_calls_used?: number;
  quota_call_limit?: number;
}

export interface BotGroupSharedBot {
  bot_profile_id: string;
  name?: string;
}

/**
 * 新群默认：blacklist 表示新加入的群默认工作，whitelist 表示默认不工作。
 * 逐群开关在群管理里，一个群一份，见 saveBotGroupSwitches。
 */
export type GroupAdmissionMode = "blacklist" | "whitelist";

/** 停用的群怎么处理：空或 dormant 彻底关闭，不跑后台模型；observe 静默旁观，仍提取记忆。 */
export type GroupDisabledMode = "" | "dormant" | "observe";

export interface GroupAdmission {
  mode?: GroupAdmissionMode;
  /** 这台机器人所有停用的群共用的档位，在群管理顶部改。 */
  disabled_mode?: GroupDisabledMode;
  /** @deprecated 已迁进群配置的逐群开关，后端不再写这份名单。 */
  allowed_groups?: string[];
}

/** 私聊准入模式：owner_only 默认仅主人，all 不限制，disabled 关闭，whitelist 只响应主人与白名单。 */
export type PrivateAdmissionMode = "disabled" | "all" | "owner_only" | "whitelist";

export interface PrivateAdmission {
  mode?: PrivateAdmissionMode;
  /** 仅 whitelist 模式生效；启用私聊后主人不受白名单限制。 */
  allowed_users?: string[];
}

/** 主动开口（试验）设置，默认值见 lib/proactive-messaging.ts。 */
export interface ProactiveMessaging {
  enabled?: boolean;
  /** 旧版（v0.9.8）的群名单：非空时只有名单里的群跟随机器人，清空后所有群都开。 */
  group_ids?: string[];
  /** 群里开口前先联网搜最近的新闻当话题；不设按开启。 */
  search_news?: boolean;
  /** 群里安静多少分钟后考虑开口，默认 120。 */
  group_idle_minutes?: number | string;
  /** 主人私聊安静够久时主动找主人。 */
  owner_enabled?: boolean;
  /** 主人私聊安静多少小时后考虑开口，默认 8。 */
  owner_idle_hours?: number | string;
  /** 每个会话每天最多主动开口几次，默认 2。 */
  daily_limit?: number | string;
  /** 免打扰时段 HH:MM，按机器人时区，可跨夜；两个相同表示不设。默认 23:00–08:00。 */
  quiet_start?: string;
  quiet_end?: string;
}

export interface ReplyGate {
  /** 群等级门槛，0 表示不限。 */
  min_group_level?: number;
  /** 等级拿不到时的策略，默认 allow（放行）。 */
  level_unknown_policy?: "allow" | "deny";
  exempt_users?: string[];
  blocked_users?: string[];
  /** 人员准入模式；whitelist 表示只回 allowed_users 里的人，缺省等同 blacklist。 */
  user_admission?: "blacklist" | "whitelist";
  /** 仅 whitelist 模式生效。 */
  allowed_users?: string[];
  active_hours_enabled?: boolean;
  /** HH:MM；结束早于开始表示跨夜。 */
  active_start?: string;
  active_end?: string;
  /** IANA 时区名，留空跟随机器人时区。 */
  timezone?: string;
  /** 静默期主人是否仍可用，默认 true。 */
  owner_bypass?: boolean | null;
  /** 静默期提示语，留空表示完全不出声。 */
  quiet_reply?: string;
}

export interface UpdateStatus {
  root: string;
  branch?: string;
  remote_name?: string;
  remote_url?: string;
  head_commit?: string;
  head_subject?: string;
  dirty: boolean;
  ahead?: number;
  behind?: number;
  upstream?: string;
	updating?: boolean;
	last_fetched_at?: string;
  last_update_at?: string;
  last_update_text?: string;
	last_update_status?: "downloaded" | "healthy" | "rolled_back" | "failed" | string;
	last_update_version?: string;
	last_update_error?: string;
	update_available?: boolean;
	restart_required?: boolean;
	download_ready?: boolean;
	downloaded_version?: string;
	downloaded_at?: string;
	update_phase?: "preparing" | "checksum" | "downloading" | "extracting" | "ready";
	download_percent?: number;
	downloaded_bytes?: number;
	download_total?: number;
}

export interface UpdateResult {
  status: UpdateStatus;
  fetched: boolean;
  updated: boolean;
  forced?: boolean;
  applied?: boolean;
  restart_required?: boolean;
	downloaded?: boolean;
  previous_commit?: string;
  target_commit?: string;
  output?: string;
  at: string;
}

export type AppLogKind = "operation" | "error" | "debug";
export type AppLogLevel = "info" | "error";

export interface AppLogEntry {
  id: string;
  kind: AppLogKind;
  level: AppLogLevel;
  action: string;
  message: string;
  detail?: string;
  actor?: string;
  /** actor 对应的昵称；形如 qq:123456 的 actor 才查得到，查不到时缺省。 */
  actor_name?: string;
  /** actor 在这条日志所在群里的群名片；私聊、后台任务或查不到时缺省。 */
  actor_card?: string;
  /** 日志 metadata 里的群号，和 group_name 一起给日志行显示「在哪个群」。 */
  group_id?: string;
  group_name?: string;
  target?: string;
  metadata?: Record<string, unknown>;
  created_at: string;
}

export interface AppLogsResponse {
  logs: AppLogEntry[];
  /** 非空表示还有更早的记录，原样传给下一次请求的 before。旧版后端没有这一项。 */
  next_cursor?: string;
}

/** 日志页的页签。llm 是每次模型调用的记录（成功的用量和失败的请求），不混进其余几档。 */
export type AppLogTab = "all" | "operation" | "error" | "llm";

export interface BotEvent {
  at: string;
  kind: string;
  platform?: string;
  profile_id?: string;
  user_id?: string;
  sender_name?: string;
  group_id?: string;
  group_name?: string;
  message_id?: string;
  text?: string;
  reply?: string;
  error?: string;
  handled: boolean;
  outcome?: string;
  decision?: "replied" | "not_replied" | "pending" | "error" | string;
  reason?: string;
  duration_ms?: number;
}

export interface BotChannelStatus {
  profile_id?: string;
  platform?: string;
  name?: string;
  connected: boolean;
  account_status_known?: boolean;
  account_online?: boolean;
  account_good?: boolean;
  account_status_message?: string;
  endpoint: string;
  self_id?: string;
  last_error?: string;
  connection_epoch?: number;
  connection_owner?: string;
  duplicate_connections?: number;
  last_rejected_client?: string;
  last_connection_event?: string;
  last_connection_event_time?: string;
  updated_at: string;
}

export interface RoomState {
  profile_id: string;
  epoch: string;
  revision: number;
  enabled: boolean;
  pose: "rest" | "phone" | "desk";
  source: "idle" | "runtime" | "agent";
  phase: "idle" | "thinking" | "tool" | "completed" | "cancelled" | "error" | "expired" | "disabled";
  active_tasks: number;
  task_id?: string;
  expires_at?: string;
  updated_at: string;
}

export interface BotStatus {
  rooms?: RoomState[];
  running: boolean;
  channel: BotChannelStatus;
  channels?: BotChannelStatus[];
  plugins: PluginState[];
  recent_events?: BotEvent[];
  active_workers: number;
  /** 正在飞的模型调用。和 active_workers 不是一个量级：一个 worker 一轮会打好几次模型。 */
  llm_concurrency?: LLMConcurrency;
  /** 这些调用花掉的 token。两个桶都只从本次启动算起，重启清零。 */
  llm_usage?: LLMUsageTotals;
  /** 正在跑的后台子任务（生成图片、文档 OCR 等）。 */
  subagent_tasks?: SubagentTask[];
  active_subagent_tasks?: number;
  /** 入站队列积压。排查「机器人怎么不理我」最直接的指标。 */
  pending_events?: number;
  last_error?: string;
  updated_at: string;
}

/** 模型调用并发：此刻有多少次请求发出去还没回来。 */
export interface LLMConcurrency {
  active: number;
  /** 本次运行以来的最高并发。瞬时值落回低谷时用它判断峰值有多高。 */
  peak: number;
  models?: LLMConcurrencyModel[];
}

/** 单个模型上的在飞调用。 */
export interface LLMConcurrencyModel {
  provider?: string;
  model: string;
  active: number;
  /** 这一组里最早发出、还没回来的那次调用的起点。 */
  started_at: string;
}

/** 模型调用的 token 用量。today 跨日清零，session 从本次启动算起。 */
export interface LLMUsageTotals {
  today: LLMUsageCounters;
  session: LLMUsageCounters;
}

export interface LLMUsageCounters {
  calls: number;
  input_tokens: number;
  output_tokens: number;
  cached_input_tokens: number;
  total_tokens: number;
  /** 上游没报用量的调用数；不为 0 时 token 合计只会偏少。 */
  missing_usage_calls: number;
  /** 失败的模型请求数，不算在 calls 里；旧版后端没有这一项。 */
  failed_calls?: number;
  breakdown?: LLMUsageBreakdown[];
}

/** 按调用用途、提供商和实际模型保存的用量，可按任一维度汇总或交叉筛选。 */
export interface LLMUsageBreakdown {
  purpose: string;
  provider: string;
  model: string;
  recorded_calls: number;
  input_tokens: number;
  output_tokens: number;
  cached_input_tokens: number;
  total_tokens: number;
  missing_usage_calls: number;
  failed_calls?: number;
  recovered_calls?: number;
  duration_ms?: number;
  output_tokens_per_second?: number;
  avg_ttft_ms?: number;
  ttft_calls?: number;
}

/** 运行中的后台子任务。跑完即从状态里消失，历史记录见事件详情的 subtasks。 */
export interface SubagentTask {
  id: string;
  kind: string;
  name: string;
  phase: string;
  completed?: number;
  total?: number;
  started_at: string;
  updated_at: string;
}

export interface BotPlatform {
  id: string;
  name: string;
  protocol: string;
  /** 聊天平台本身，用于分组；同一分类下通常只是不同协议实现。 */
  category: string;
  category_label: string;
  description?: string;
  /** 消息入站方式：反连、出站长连接，或平台回调。 */
  inbound?: "reverse_ws" | "outbound" | "callback";
  /** inbound 为 callback 时，要填到对方后台的回调路径。 */
  callback_path?: string;
  /** 出站适配器能不能把 Markdown 渲染出来；决定「发送 Markdown」的默认值。 */
  rich_text?: boolean;
  /** 适配器还没在真实账号上跑通收发，WebUI 标「未测试」。 */
  untested?: boolean;
}

const inflightRequests = new Map<string, Promise<unknown>>();
const responseCache = new Map<string, { at: number; data: unknown }>();
let cacheGeneration = 0;

function requestPath(url: string): string {
  const [path] = url.split("?");
  return path || url;
}

function requestSearch(url: string): string {
  return url.includes("?") ? url.slice(url.indexOf("?") + 1) : "";
}

function isCacheableRead(method: string, path: string): boolean {
  return method === "GET" || path === "/api/llm/models";
}

function isMutatingRequest(method: string, path: string): boolean {
  return method !== "GET" && method !== "HEAD" && path !== "/api/llm/models";
}

function cacheTTL(method: string, url: string): number {
  const path = requestPath(url);
  const search = requestSearch(url);
  if (search.includes("refresh=1") || search.includes("include_secrets=true")) return 0;
  if (method === "POST" && path === "/api/llm/models") return 30_000;
  if (method !== "GET") return 0;
  switch (path) {
    case "/api/auth/status":
    case "/api/health":
      return 5_000;
    case "/api/system/version":
    case "/api/assistant/platforms":
    case "/api/assistant/features":
    case "/api/assistant/prompts":
      return 60_000;
    case "/api/llm/config":
    case "/api/assistant/config":
    case "/api/assistant/plugins":
      return 30_000;
    case "/api/assistant/plugins/dependencies":
      return 5 * 60_000;
    case "/api/assistant/groups":
      return 20_000;
    // 昵称基本不变，缓存久一点，编辑器里几行私聊对象就不用各打一次请求了。
    case "/api/assistant/user-names":
      return 60_000;
    case "/api/assistant/tasks":
      return 15_000;
    case "/api/assistant/status":
    case "/api/stats":
      return 2_000;
    default:
      return 0;
  }
}

function requestCacheKey(method: string, url: string, body?: BodyInit | null): string {
  return `${method} ${url} ${typeof body === "string" ? body : ""}`;
}

function invalidateAPICache(): void {
  cacheGeneration++;
  responseCache.clear();
  inflightRequests.clear();
  dropStartupPrefetch();
}

// ApiError 把「后端根本没答话」和「后端答了但不同意」分开。两者混在一起时，
// 后端挂掉会被登录页当成密码错误报出来——用户拿着对的密码被告知密码不对。
export type ApiErrorKind = "offline" | "server" | "auth" | "request";

export class ApiError extends Error {
  readonly kind: ApiErrorKind;
  readonly status: number;
  readonly responseBody: string;

  constructor(message: string, kind: ApiErrorKind, status = 0, responseBody = "") {
    super(message);
    this.name = "ApiError";
    this.kind = kind;
    this.status = status;
    this.responseBody = responseBody;
  }

  // unreachable 表示这次请求压根没拿到后端的判断：网络层没通，或者网关替它回了话。
  // 密码对不对，这种时候没有任何人验证过。
  get unreachable(): boolean {
    return this.kind === "offline" || this.kind === "server";
  }
}

export function isBackendUnreachable(err: unknown): boolean {
  return err instanceof ApiError && err.unreachable;
}

function apiErrorForStatus(status: number, message: string, responseBody = ""): ApiError {
  if (status >= 500) {
    return new ApiError(message || describeServerFailure(status, responseBody), "server", status, responseBody);
  }
  if (status === 401 || status === 403) {
    return new ApiError(message || `HTTP ${status}`, "auth", status, responseBody);
  }
  return new ApiError(message || `HTTP ${status}`, "request", status, responseBody);
}

// index.html 里随 JS 包一起发出的首屏请求。页面刚打开的这段时间里，同一接口的
// 调用方（bootApp 和总览都要 /api/llm/config）共用这一份；过了这个窗口才第一次用到
// 的数据已经旧了，任何写操作之后也作废，都改为重新请求。
const startupPrefetch = (window as { __dianaStartup?: Record<string, Promise<Response | null>> }).__dianaStartup ?? {};
const startupPrefetchParsed = new Map<string, Promise<unknown>>();
const STARTUP_PREFETCH_MAX_AGE_MS = 15_000;

function dropStartupPrefetch(): void {
  for (const url of Object.keys(startupPrefetch)) delete startupPrefetch[url];
  startupPrefetchParsed.clear();
}

async function takeStartupPrefetch<T>(url: string, init?: RequestInit): Promise<T | undefined> {
  if (init?.method && init.method.toUpperCase() !== "GET") return undefined;
  if (!startupPrefetchParsed.has(url) && !startupPrefetch[url]) return undefined;
  if (performance.now() > STARTUP_PREFETCH_MAX_AGE_MS) {
    dropStartupPrefetch();
    return undefined;
  }
  let parsed = startupPrefetchParsed.get(url);
  if (!parsed) {
    const pending = startupPrefetch[url];
    if (!pending) return undefined;
    parsed = pending.then((response) => (response?.ok ? response.json() : undefined)).catch(() => undefined);
    startupPrefetchParsed.set(url, parsed);
  }
  return (await parsed) as T | undefined;
}

async function requestJSON<T>(url: string, init?: RequestInit): Promise<T> {
  const finish = trackScopeRequest();
  try {
    const prefetched = await takeStartupPrefetch<T>(url, init);
    if (prefetched !== undefined) return prefetched;
    return await performRequestJSON<T>(url, init);
  } finally {
    finish();
  }
}

async function performRequestJSON<T>(url: string, init?: RequestInit): Promise<T> {
  const method = (init?.method ?? "GET").toUpperCase();
  const path = requestPath(url);
  const key = requestCacheKey(method, url, init?.body);
  const ttl = cacheTTL(method, url);
  if (isCacheableRead(method, path) && !init?.signal) {
    const cached = responseCache.get(key);
    if (cached && ttl > 0 && Date.now() - cached.at < ttl) {
      return cached.data as T;
    }
    const pending = inflightRequests.get(key);
    if (pending) {
      return pending as Promise<T>;
    }
  }

  const generation = cacheGeneration;
  const pending = (async () => {
    let response: Response;
    try {
      const isFormData = typeof FormData !== "undefined" && init?.body instanceof FormData;
      response = await fetch(url, {
        ...init,
        headers: {
          ...(isFormData ? {} : { "Content-Type": "application/json" }),
          ...(init?.headers ?? {})
        }
      });
    } catch {
      // fetch 只在网络层失败时抛：服务没起、端口不通、被拦下来了。
      throw new ApiError("连不上 Diana 后端服务", "offline");
    }
    const responseText = await response.text();
    let data = {} as T & { error?: string; message?: string; auth_required?: boolean };
    if (responseText) {
      try {
        data = JSON.parse(responseText) as T & { error?: string; message?: string; auth_required?: boolean };
      } catch {
        // 反向代理常用纯文本或 HTML 返回 5xx。HTML 不直接展示，避免把整页错误模板塞进 toast。
        if (!responseText.trimStart().startsWith("<")) {
          data = { error: responseText.trim() } as T & { error?: string; message?: string; auth_required?: boolean };
        }
      }
    }
    if (!response.ok) {
      // 会话过期或未登录：广播事件让 App 切到登录界面，而不是每个视图各自报错。
      if (response.status === 401 && data.auth_required && !url.startsWith("/api/auth/")) {
        window.dispatchEvent(new CustomEvent("diana:unauthorized"));
      }
      throw apiErrorForStatus(response.status, data.error ?? data.message ?? "", responseText.trim());
    }
    if (isMutatingRequest(method, path)) {
      invalidateAPICache();
      const kind = configurationKindForMutation(path);
      if (kind) notifyConfigurationChanged(kind);
    } else if (isCacheableRead(method, path) && generation !== cacheGeneration) {
      // A save completed while this read was in flight. Join a fresh request
      // instead of returning/caching the pre-save snapshot.
      return performRequestJSON<T>(url, init);
    } else if (ttl > 0) {
      responseCache.set(key, { at: Date.now(), data });
    }
    return data;
  })();

  if (isCacheableRead(method, path) && !init?.signal) {
    inflightRequests.set(key, pending);
  }
  try {
    return (await pending) as T;
  } finally {
    if (inflightRequests.get(key) === pending) inflightRequests.delete(key);
  }
}

export interface AuthStatus {
  auth_required: boolean;
  authenticated: boolean;
  username?: string;
}

async function startupRequestJSON<T>(url: string, timeoutMs: number): Promise<T> {
  if (!timeoutMs) return requestJSON<T>(url);
  const controller = new AbortController();
  const timer = window.setTimeout(() => controller.abort(), timeoutMs);
  try {
    return await requestJSON<T>(url, { signal: controller.signal });
  } catch (error) {
    if (controller.signal.aborted) throw new ApiError("连接 Diana 后端超时，请稍后重试", "offline");
    throw error;
  } finally {
    window.clearTimeout(timer);
  }
}

export function getAuthStatus(): Promise<AuthStatus> {
  return startupRequestJSON<AuthStatus>("/api/auth/status", 10_000);
}

export function login(username: string, password: string): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>("/api/auth/login", {
    method: "POST",
    body: JSON.stringify({ username, password })
  });
}

export function logout(): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>("/api/auth/logout", { method: "POST" });
}

export function changeCredentials(newUsername: string, newPassword: string): Promise<{ ok: boolean; username: string }> {
  return requestJSON<{ ok: boolean; username: string }>("/api/auth/password", {
    method: "POST",
    body: JSON.stringify({ new_username: newUsername, new_password: newPassword })
  });
}

export interface AuthSession {
  id: string;
  device_name: string;
  user_agent?: string;
  ip_address?: string;
  created_at: string;
  last_seen_at: string;
  expires_at: string;
  current: boolean;
}

export function listAuthSessions(): Promise<{ sessions: AuthSession[] }> {
  return requestJSON<{ sessions: AuthSession[] }>("/api/auth/sessions");
}

export function revokeAuthSession(id: string): Promise<{ revoked: boolean; current: boolean }> {
  return requestJSON<{ revoked: boolean; current: boolean }>(`/api/auth/sessions/${encodeURIComponent(id)}`, {
    method: "DELETE"
  });
}

export function revokeOtherAuthSessions(): Promise<{ revoked: number }> {
  return requestJSON<{ revoked: number }>("/api/auth/sessions/revoke-others", { method: "POST" });
}

export interface BrowserControlPolicy {
  enabled: boolean;
  allowed_origins?: string[];
  allowed_hosts?: string[];
  denied_hosts?: string[];
  write_enabled: boolean;
  command_timeout_ms?: number;
  commands_per_minute?: number;
}

export interface BrowserControlToken {
  id: string;
  name: string;
  prefix: string;
  extension_id?: string;
  created_at: string;
  last_used_at?: string;
}

export interface BrowserControlConnection {
  id: string;
  token_id: string;
  token_name?: string;
  extension_id: string;
  extension_name?: string;
  browser?: string;
  browser_version?: string;
  label?: string;
  connected_at: string;
  last_seen_at: string;
  takeover: boolean;
  takeover_reason?: string;
  allowed_tabs: number;
  commands: number;
}

export interface BrowserControlStatus {
  policy: BrowserControlPolicy;
  tokens: BrowserControlToken[];
  connections: BrowserControlConnection[];
  ready: boolean;
  endpoint: string;
  protocol: number;
  /** 这个部署里带没带扩展源码；带了才显示下载入口。 */
  extension_download?: boolean;
}

export function getBrowserControlStatus(): Promise<BrowserControlStatus> {
  return requestJSON<BrowserControlStatus>("/api/browser-control/status");
}

export function saveBrowserControlPolicy(policy: BrowserControlPolicy): Promise<{ policy: BrowserControlPolicy }> {
  return requestJSON<{ policy: BrowserControlPolicy }>("/api/browser-control/policy", {
    method: "PUT",
    body: JSON.stringify(policy)
  });
}

/** 返回值里的 plaintext 是唯一一次能拿到的令牌明文，之后任何接口都查不到。 */
export function createBrowserControlToken(name: string): Promise<{ token: BrowserControlToken; plaintext: string }> {
  return requestJSON<{ token: BrowserControlToken; plaintext: string }>("/api/browser-control/tokens", {
    method: "POST",
    body: JSON.stringify({ name })
  });
}

export function revokeBrowserControlToken(id: string): Promise<{ token: BrowserControlToken }> {
  return requestJSON<{ token: BrowserControlToken }>(`/api/browser-control/tokens/${encodeURIComponent(id)}`, {
    method: "DELETE"
  });
}

export function setBrowserControlTakeover(id: string, active: boolean, reason = ""): Promise<{ ok: boolean; active: boolean }> {
  return requestJSON<{ ok: boolean; active: boolean }>(
    `/api/browser-control/connections/${encodeURIComponent(id)}/takeover`,
    { method: "POST", body: JSON.stringify({ active, reason }) }
  );
}

export function disconnectBrowserControl(id: string): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>(`/api/browser-control/connections/${encodeURIComponent(id)}`, {
    method: "DELETE"
  });
}

export interface OwnerLoginStatus {
  available: boolean;
}

export function getOwnerLoginStatus(): Promise<OwnerLoginStatus> {
  return requestJSON<OwnerLoginStatus>("/api/auth/owner/status");
}

export interface OwnerLoginPairing {
  ok: boolean;
  code: string;
  poll_token: string;
  expires_in_seconds: number;
}

export interface OwnerLoginPairingStatus {
  approved: boolean;
  expired?: boolean;
  expires_in_seconds?: number;
}

export function createOwnerLoginPairing(): Promise<OwnerLoginPairing> {
  return requestJSON<OwnerLoginPairing>("/api/auth/owner/pair", { method: "POST" });
}

export function claimOwnerLoginPairing(code: string): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>("/api/auth/owner/pair/claim", {
    method: "POST",
    body: JSON.stringify({ code })
  });
}

export function pollOwnerLoginPairing(pollToken: string): Promise<OwnerLoginPairingStatus> {
  return requestJSON<OwnerLoginPairingStatus>("/api/auth/owner/pair/status", {
    method: "POST",
    body: JSON.stringify({ poll_token: pollToken })
  });
}

export function configureChatGPTBots(enable: boolean, model: string, primary: boolean): Promise<void> {
  return requestJSON<void>("/api/assistant/admin-chat/chatgpt/" + (enable ? "enable" : "disable"), {
    method: "POST", body: JSON.stringify({ model, default: primary })
  });
}

export function getConfig(includeSecrets = false): Promise<LLMConfig> {
  const suffix = includeSecrets ? "?include_secrets=true" : "";
  return requestJSON<LLMConfig>(`/api/llm/config${suffix}`);
}

// 内置向量模型（bge-small-zh）的下载状态。只读，不会触发下载。
export interface BuiltinEmbeddingStatus {
  state: "idle" | "downloading" | "loading" | "ready" | "failed";
  downloaded: number;
  total: number;
  error?: string;
}

export function getBuiltinEmbeddingStatus(): Promise<BuiltinEmbeddingStatus> {
  return requestJSON<BuiltinEmbeddingStatus>("/api/llm/builtin-embedding");
}

export type VoiceEngineID = "whisper" | "cosyvoice" | "seedvc";
export type VoiceEngineMirrorMode = "auto" | "mirror" | "huggingface";
export type VoiceEngineState = "not_installed" | "installing" | "sleeping" | "ready" | "starting" | "running" | "failed";

export interface WhisperTierStatus {
  id: string;
  label: string;
  file_name: string;
  approx_bytes: number;
  description: string;
  installed: boolean;
  size_bytes?: number;
  active: boolean;
}

export interface VoiceEngineSettings {
  mirror_mode: VoiceEngineMirrorMode;
  idle_timeout_minutes: number;
  whisper_tier: string;
  active_voice_id?: string;
}

export interface VoicePackItem {
  id: string;
  name: string;
  prompt_text?: string;
  duration_seconds?: number;
  size_bytes: number;
  created_at: string;
}

export interface VoiceEngineStatus {
  id: VoiceEngineID;
  name: string;
  role: "stt" | "tts" | "sing";
  summary: string;
  vram_hint: string;
  state: VoiceEngineState;
  installed: boolean;
  daemon_managed: boolean;
  stage?: string;
  downloaded_bytes?: number;
  total_bytes?: number;
  percent?: number;
  device?: string;
  endpoint?: string;
  pid?: number;
  active_requests?: number;
  last_used_at?: string;
  idle_sleep_at?: string;
  disk_bytes?: number;
  binary_ready?: boolean;
  binary_source?: string;
  selected_tier?: string;
  tiers?: WhisperTierStatus[];
  error?: string;
}

export interface VoiceSlotBindingSummary {
  bot_id: string;
  bot_name: string;
  tts_profile?: string;
  stt_profile?: string;
}

export interface VoiceEngineSnapshot {
  root_dir: string;
  platform: string;
  settings: VoiceEngineSettings;
  engines: VoiceEngineStatus[];
  voices: VoicePackItem[];
  slot_bindings: VoiceSlotBindingSummary[];
}

export function getVoiceEngines(): Promise<VoiceEngineSnapshot> {
  return requestJSON<VoiceEngineSnapshot>("/api/llm/voice-engines");
}

export function saveVoiceEngineSettings(settings: VoiceEngineSettings): Promise<VoiceEngineSnapshot> {
  return requestJSON<VoiceEngineSnapshot>("/api/llm/voice-engines/settings", {
    method: "POST",
    body: JSON.stringify(settings)
  });
}

export function runVoiceEngineAction(payload: {
  engine: VoiceEngineID;
  action: "install" | "cancel" | "uninstall" | "wakeup" | "sleep";
  tier?: string;
}): Promise<VoiceEngineSnapshot> {
  return requestJSON<VoiceEngineSnapshot>("/api/llm/voice-engines/action", {
    method: "POST",
    body: JSON.stringify(payload)
  });
}

export function uploadVoiceEnginePack(formData: FormData): Promise<VoiceEngineSnapshot> {
  return requestJSON<VoiceEngineSnapshot>("/api/llm/voice-engines/voices", {
    method: "POST",
    body: formData
  });
}

export function deleteVoiceEnginePack(id: string): Promise<VoiceEngineSnapshot> {
  return requestJSON<VoiceEngineSnapshot>("/api/llm/voice-engines/voices/delete", {
    method: "POST",
    body: JSON.stringify({ id })
  });
}

export function applyVoiceEngineSlot(payload: {
  engine: VoiceEngineID;
  bot_id?: string;
  overwrite?: boolean;
}): Promise<VoiceEngineSnapshot> {
  return requestJSON<VoiceEngineSnapshot>("/api/llm/voice-engines/apply-slot", {
    method: "POST",
    body: JSON.stringify(payload)
  });
}

export function voiceEngineAudioURL(id: string): string {
  return `/api/llm/voice-engines/voices/${encodeURIComponent(id)}/audio`;
}

export interface VoiceEngineTestResult {
  engine: VoiceEngineID;
  ok: boolean;
  duration_ms: number;
  device?: string;
  detail?: string;
  transcript?: string;
  audio_base64?: string;
  media_type?: string;
}

export function testVoiceEngine(payload: {
  engine: VoiceEngineID;
  text?: string;
  instruct?: string;
  file?: File | null;
}): Promise<VoiceEngineTestResult> {
  if (payload.file) {
    const fd = new FormData();
    fd.append("engine", payload.engine);
    if (payload.text) fd.append("text", payload.text);
    if (payload.instruct) fd.append("instruct", payload.instruct);
    fd.append("file", payload.file);
    return requestJSON<VoiceEngineTestResult>("/api/llm/voice-engines/test", {
      method: "POST",
      body: fd
    });
  }
  return requestJSON<VoiceEngineTestResult>("/api/llm/voice-engines/test", {
    method: "POST",
    body: JSON.stringify({ engine: payload.engine, text: payload.text, instruct: payload.instruct })
  });
}

export function exportConfig(): Promise<LLMConfig> {
  return requestJSON<LLMConfig>("/api/llm/config/export");
}

export function saveConfig(config: LLMConfig): Promise<LLMConfig> {
  return requestJSON<LLMConfig>("/api/llm/config", {
    method: "POST",
    body: JSON.stringify(config)
  });
}

export function reorderConfigProfiles(ids: string[]): Promise<LLMConfig> {
  return requestJSON<LLMConfig>("/api/llm/config/reorder", {
    method: "POST",
    body: JSON.stringify({ ids })
  });
}

export function cloneConfigProfile(id: string): Promise<LLMConfig> {
  return requestJSON<LLMConfig>("/api/llm/config/clone", {
    method: "POST",
    body: JSON.stringify({ id })
  });
}

/**
 * 按已保存的配置从上游拉一次模型清单，只加不删。分两步：preview 只返回会新加的模型、
 * 不保存；确认后传 add（要加的模型 ID）才保存，且只加这些。
 */
export function refreshConfigProfileModels(id: string, step: { preview: true } | { add: string[] }): Promise<LLMConfig & { added_models: LLMModelInfo[] }> {
  return requestJSON<LLMConfig & { added_models: LLMModelInfo[] }>("/api/llm/config/refresh-models", {
    method: "POST",
    body: JSON.stringify({ id, ...step })
  });
}

export function deleteConfigProfile(id: string): Promise<LLMConfig> {
  return requestJSON<LLMConfig>("/api/llm/config/delete", {
    method: "POST",
    body: JSON.stringify({ id })
  });
}

export function importConfigProfiles(payload: Pick<LLMConfig, "profiles">): Promise<LLMConfig> {
  return requestJSON<LLMConfig>("/api/llm/config/import", {
    method: "POST",
    body: JSON.stringify(payload)
  });
}

/** mode 为 vision 时后端会附一张测试图（白底红圆），用来确认图片真的进了模型。 */
export function testLLM(message: string, config?: LLMConfig, mode: "text" | "vision" = "text"): Promise<GenerateResponse> {
  return requestJSON<GenerateResponse>("/api/llm/test", {
    method: "POST",
    body: JSON.stringify({ ...(config || {}), message, ...(mode === "vision" ? { mode } : {}) })
  });
}

export interface PersonaGenerateResponse {
  /** 生成的 SOUL.md 全文。 */
  persona: string;
  model?: string;
  provider?: string;
}

/** 用当前已配置的模型写一份 SOUL.md；带上 current 时是改写而不是重写。 */
export function generatePersona(
  description: string,
  name?: string,
  current?: string,
  options?: { response_mode?: string; profile_id?: string; group?: string; model?: string }
): Promise<PersonaGenerateResponse> {
  return requestJSON<PersonaGenerateResponse>("/api/llm/persona", {
    method: "POST",
    body: JSON.stringify({ description, name, current, ...(options ?? {}) })
  });
}

export interface ReplyFilterAssistResponse {
  rule: string;
  model?: string;
  provider?: string;
}

/** 用对话模型把一句需求写成一条回复过滤正则，后端已校验能用，不保存。 */
export function assistReplyFilterRule(
  request: string,
  sample?: string,
  options?: { profile_id?: string; group?: string; model?: string }
): Promise<ReplyFilterAssistResponse> {
  return requestJSON<ReplyFilterAssistResponse>("/api/llm/reply-filter-assist", {
    method: "POST",
    body: JSON.stringify({ request, sample, ...(options ?? {}) })
  });
}

/** 一条回复过滤规则：纯字符串是只删除的正则；带替换时是对象，replace 里可用 $1 引用捕获组。 */
export type ReplyFilterRule = string | { pattern: string; replace?: string };

export interface ReplyFilterTestStep {
  rule: string;
  replace?: string;
  removed: string[];
  error?: string;
}

export interface ReplyFilterTestResponse {
  result: string;
  steps: ReplyFilterTestStep[];
}

/** 用发送时同一套 Go 正则跑一遍样例，不保存规则。 */
export function testReplyFilters(rules: ReplyFilterRule[], text: string): Promise<ReplyFilterTestResponse> {
  return requestJSON<ReplyFilterTestResponse>("/api/assistant/reply-filter/test", {
    method: "POST",
    body: JSON.stringify({ rules, text })
  });
}

export interface RSSAssistResponse {
  text: string;
  model?: string;
  provider?: string;
}

/** 用指定机器人的对话模型整理 RSS 正则、判断规则或回复格式，不保存订阅。 */
export function assistRSSRule(
  kind: "regex" | "judge" | "reply",
  request: string,
  options?: { profile_id?: string; group?: string; model?: string }
): Promise<RSSAssistResponse> {
  return requestJSON<RSSAssistResponse>("/api/llm/rss-assist", {
    method: "POST",
    body: JSON.stringify({ kind, request, ...(options ?? {}) })
  });
}

export function testLLMImage(prompt: string, config?: LLMConfig): Promise<ImageGenerateResponse> {
  return requestJSON<ImageGenerateResponse>("/api/llm/test", {
    method: "POST",
    body: JSON.stringify({ ...(config || {}), message: prompt, mode: "image" })
  });
}

export function listLLMModels(config: LLMConfig): Promise<LLMModelsResponse> {
  const controller = new AbortController();
  const timer = window.setTimeout(() => controller.abort(), 8_000);
  return requestJSON<LLMModelsResponse>("/api/llm/models", {
    method: "POST",
    body: JSON.stringify(config),
    signal: controller.signal
  }).finally(() => window.clearTimeout(timer));
}

// includeSecrets 只在配置页显式点「查看」时才带上：常规拉取不需要把 token
// 一起搬到前端，但主人本来就有权改这些凭据，要看时得能看到。
export function getBotProfileConfig(includeSecrets = false, timeoutMs = 0): Promise<BotProfileConfig> {
  const suffix = includeSecrets ? "?include_secrets=true" : "";
  return startupRequestJSON<BotProfileConfig>(`/api/assistant/config${suffix}`, timeoutMs);
}

/** 这台机器人现在能不能语音通话、缺什么。通话本身走 WebSocket，见 lib/voice-call.ts。 */
export function getVoiceCallInfo(profileID: string): Promise<import("./lib/voice-call").CallInfo> {
  const query = profileID ? `?profile=${encodeURIComponent(profileID)}` : "";
  return requestJSON<import("./lib/voice-call").CallInfo>(`/api/assistant/call${query}`);
}

export function getModelHealth(): Promise<ModelHealthSnapshot> {
  return requestJSON<ModelHealthSnapshot>("/api/assistant/model-health");
}

export function resetModelHealth(profileIDs: string[], model: string): Promise<{ cleared: number; health: ModelHealthSnapshot }> {
  return requestJSON<{ cleared: number; health: ModelHealthSnapshot }>("/api/assistant/model-health/reset", {
    method: "POST",
    body: JSON.stringify({ profile_ids: profileIDs, model })
  });
}

export function getBotPlatforms(): Promise<{ platforms: BotPlatform[] }> {
  return requestJSON<{ platforms: BotPlatform[] }>("/api/assistant/platforms");
}

export function getNewBotProfileDefaults(platform: string): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>(`/api/assistant/config/defaults?platform=${encodeURIComponent(platform)}`);
}

export function createBotProfileConfig(config: BotProfileConfig): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>("/api/assistant/config/new", { method: "POST", body: JSON.stringify(config) });
}

/** 微信扫码登录的一步结果。status 取值见后端 WeixinLogin* 常量。 */
export interface WeixinLoginStatus {
  session_id: string;
  status: "wait" | "scaned" | "need_verifycode" | "confirmed" | "binded_redirect" | "expired" | "failed";
  message?: string;
  /** PNG data URL，只在新生成或刷新二维码时带上。 */
  qrcode_image?: string;
  qrcode_url?: string;
  expires_at?: string;
  /** 登录成功并落库后带回的最新配置。 */
  config?: BotProfileConfig;
}

export function startWeixinLogin(profileID: string): Promise<WeixinLoginStatus> {
  return requestJSON<WeixinLoginStatus>("/api/assistant/weixin/login", { method: "POST", body: JSON.stringify({ profile_id: profileID }) });
}

// 后端会代发一轮最长约 25 秒的长轮询，调用方拿到结果后直接发下一轮即可。
export function pollWeixinLogin(profileID: string, sessionID: string, verifyCode = "", signal?: AbortSignal): Promise<WeixinLoginStatus> {
  return requestJSON<WeixinLoginStatus>("/api/assistant/weixin/login/poll", {
    method: "POST",
    body: JSON.stringify({ profile_id: profileID, session_id: sessionID, verify_code: verifyCode || undefined }),
    signal
  });
}

export function logoutWeixin(profileID: string): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>("/api/assistant/weixin/logout", { method: "POST", body: JSON.stringify({ profile_id: profileID }) });
}

export interface PromptGroupInfo {
  id: string;
  label: string;
  description: string;
}

export interface PromptVar {
  name: string;
  description: string;
}

/** 一段可以覆盖的内置提示词。contract 是锁定的输出格式，运行时拼在正文之后，不能改。 */
export interface PromptSpec {
  key: string;
  group: string;
  title: string;
  usage: string;
  default: string;
  vars?: PromptVar[];
  /** 输出格式，拼在正文之后。可以改，但改坏了程序解析不了模型的回答。 */
  contract?: string;
  /** 覆盖输出格式时用的键（<key>.format），只有带 contract 的条目才有。 */
  format_key?: string;
}

export interface PromptCatalog {
  groups: PromptGroupInfo[];
  prompts: PromptSpec[];
  max_runes: number;
}

export function getPromptCatalog(): Promise<PromptCatalog> {
  return requestJSON<PromptCatalog>("/api/assistant/prompts");
}

/** 接话评分发给模型的内容：对话模型收系统提示词和用户消息，只做判断的模型收题目。 */
export interface ParticipationPromptPreview {
  system: string;
  /** 开头的任务说明按配置拼，后面的上下文是一段示例群聊。 */
  user: string;
  /** 评分解析失败、重问一次时插在最前面的系统消息。 */
  retry: string;
  decision: { label: string; instructions: string; true_criteria?: string; false_criteria?: string; levels?: string[] }[];
}

/** 按编辑器里眼前这份配置（可能还没保存）拼出接话评分发给模型的内容。 */
export function previewParticipationPrompt(config: BotProfileConfig): Promise<ParticipationPromptPreview> {
  return requestJSON<ParticipationPromptPreview>("/api/assistant/prompts/participation-preview", {
    method: "POST",
    body: JSON.stringify(config)
  });
}

/** 把编辑器里当前的覆盖表导出成一份完整的内置提示词 YAML（每一段都列出来）。 */
export async function exportPromptFile(overrides?: Record<string, string>): Promise<string> {
  const response = await requestJSON<{ yaml: string }>("/api/assistant/prompts/export", {
    method: "POST",
    body: JSON.stringify({ overrides: overrides ?? {} })
  });
  return response.yaml;
}

export interface PromptFileImport {
  /** 只含和默认值不同的段落。 */
  overrides?: Record<string, string>;
  changed: number;
  /** 文件里有、这一版登记表里没有的键：拼错了，或者是旧版本删掉的提示词。 */
  unknown?: string[];
  diana_version?: string;
}

/** 读回一份内置提示词 YAML。只解析不保存，结果填回编辑器，保存配置时才生效。 */
export function importPromptFile(source: string): Promise<PromptFileImport> {
  return requestJSON<PromptFileImport>("/api/assistant/prompts/import", {
    method: "POST",
    body: JSON.stringify({ source })
  });
}

export function saveBotProfileConfig(config: BotProfileConfig): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>("/api/assistant/config", {
    method: "POST",
    body: JSON.stringify(config)
  });
}

export function deleteBotProfile(id: string): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>("/api/assistant/config/delete", {
    method: "POST",
    body: JSON.stringify({ id })
  });
}

export function saveMessageRelays(relays: MessageRelayPair[]): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>("/api/assistant/config/message-relays", {
    method: "POST",
    body: JSON.stringify({ relays })
  });
}

/** 只保存人设正文，其他配置不动。 */
export function saveProfileSystemPrompt(profileID: string, systemPrompt: string): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>("/api/assistant/config/system-prompt", {
    method: "POST",
    body: JSON.stringify({ profile_id: profileID, system_prompt: systemPrompt })
  });
}

export function saveProfileEnabled(profileID: string, enabled: boolean): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>("/api/assistant/config/profile-enabled", {
    method: "POST",
    body: JSON.stringify({ profile_id: profileID, enabled })
  });
}

export function saveAllProfilesEnabled(enabled: boolean): Promise<BotProfileConfig> {
  return requestJSON<BotProfileConfig>("/api/assistant/config/profiles-enabled", {
    method: "POST",
    body: JSON.stringify({ enabled })
  });
}

export function getBotStatus(): Promise<BotStatus> {
  return requestJSON<BotStatus>("/api/assistant/status");
}

export function startBot(): Promise<BotStatus> {
  return requestJSON<BotStatus>("/api/assistant/start", { method: "POST" });
}

export function stopBot(): Promise<BotStatus> {
  return requestJSON<BotStatus>("/api/assistant/stop", { method: "POST" });
}

export function requestBotBackfill(hours?: number): Promise<{ requested: boolean; window_hours: number }> {
  return requestJSON<{ requested: boolean; window_hours: number }>("/api/assistant/backfill", {
    method: "POST",
    body: JSON.stringify(hours && hours > 0 ? { hours } : {})
  });
}

/** 把一条处理失败的消息放回队列重跑；上次已送达的分片不会重发。 */
export function retryAssistantEvent(eventID: string): Promise<{ requeued: number }> {
  return requestJSON<{ requeued: number }>(`/api/assistant/events/${encodeURIComponent(eventID)}/retry`, { method: "POST" });
}

/** 把事件页上一个已结束的后台任务按原来的目标或代码再跑一遍，返回新任务号。 */
export function retryAssistantBackgroundTask(eventID: string, taskID: string): Promise<{ task_id: string }> {
  return requestJSON<{ task_id: string }>(`/api/assistant/events/${encodeURIComponent(eventID)}/subtasks/${encodeURIComponent(taskID)}/retry`, { method: "POST" });
}

/** 把最近 24 小时处理失败的消息放回队列重跑，每个会话最多「回补 / 重试条数」条。profile 为空时不按机器人过滤。 */
export function retryFailedAssistantEvents(profile = ""): Promise<{ requeued: number }> {
  return requestJSON<{ requeued: number }>(`/api/assistant/events/retry-failed?profile=${encodeURIComponent(profile)}`, { method: "POST" });
}

export function listPlugins(profile = ""): Promise<PluginState[]> {
  return requestJSON<PluginState[]>(`/api/assistant/plugins?profile=${encodeURIComponent(profile)}`);
}

export interface ManagedExtension { kind: "skill" | "mcp"; id: string; name: string; description?: string; source?: string; managed?: boolean; enabled: boolean; enabled_profiles?: number; profile_count?: number; available?: boolean; members_enabled?: boolean; member_audience?: {min_role?: string; users?: string[]; groups?: string[]}; bundled?: boolean; transport?: string; tools?: string[]; resident?: boolean; keywords?: string[]; error?: string }
export function listManagedExtensions(profile = ""): Promise<{items: ManagedExtension[]}> {
  return requestJSON(`/api/assistant/extensions?profile=${encodeURIComponent(profile)}`);
}
/** 内置的 MCP 接入模板：界面照着字段渲染表单，拼配置在服务端做。 */
export interface MCPPresetField { key: string; label: string; placeholder?: string; hint?: string; required?: boolean; secret?: boolean }
export interface MCPPresetTransport { id: string; label: string; hint?: string; fields: MCPPresetField[]; verifiable?: boolean }
export interface MCPPreset { id: string; name: string; title: string; summary: string; docs_url?: string; transports: MCPPresetTransport[] }
export function listMCPPresets(): Promise<{items: {preset: MCPPreset; installed: boolean; hidden?: boolean}[]}> {
  return requestJSON("/api/assistant/extensions", {method: "POST", body: JSON.stringify({operation: "presets", kind: "mcp"})});
}
export function manageExtension<T = {ok: boolean}>(input: Record<string, unknown>): Promise<T> {
  return requestJSON<T>("/api/assistant/extensions", {method:"POST", body:JSON.stringify(input)});
}

/** 交互式浏览器接入：模型通过 CDP 操作一个真实浏览器，用的是那个浏览器已有的登录态。 */
export interface BrowserScreenshotAccess {
  mode: "disabled" | "owner_only" | "whitelist";
  allowed_users?: string[];
  allowed_hosts?: string[];
  allowed_groups?: string[];
}
export type BrowserOperationAccess = Omit<BrowserScreenshotAccess, "allowed_groups">;
export interface AgentBrowserSettings { profile_id?: string; cdp_url?: string; timeout_ms?: number; tools: string[]; screenshot_access?: BrowserScreenshotAccess; operation_access?: BrowserOperationAccess }
export function getAgentBrowser(profile = ""): Promise<AgentBrowserSettings> {
  return requestJSON(`/api/assistant/agent-browser?profile=${encodeURIComponent(profile)}`);
}
export function saveAgentBrowser(profile: string, cdpURL: string, timeoutMS: number, screenshotAccess?: BrowserScreenshotAccess, operationAccess?: BrowserOperationAccess): Promise<AgentBrowserSettings> {
  return requestJSON("/api/assistant/agent-browser", {method: "POST", body: JSON.stringify({profile_id: profile, cdp_url: cdpURL, timeout_ms: timeoutMS, screenshot_access: screenshotAccess, operation_access: operationAccess})});
}
export type IMessageProbeResult = {
  connected: boolean;
  error?: string;
  server_version?: string;
  os_version?: string;
  private_api?: boolean;
  helper_connected?: boolean;
  detected_imessage?: string;
};

/** 用表单里的地址和密码请求一次 BlueBubbles server/info；密码留空时后端沿用已保存的。 */
export function testIMessageServer(profile: string, serverURL: string, password: string): Promise<IMessageProbeResult> {
  return requestJSON("/api/assistant/imessage/test", {method: "POST", body: JSON.stringify({profile_id: profile, server_url: serverURL, password})});
}

export function testAgentBrowser(profile: string, cdpURL: string): Promise<{connected: boolean; browser?: string; error?: string}> {
  return requestJSON("/api/assistant/agent-browser/test", {method: "POST", body: JSON.stringify({profile_id: profile, cdp_url: cdpURL})});
}

/** 常驻档位的一行：一个内置工具，或者一条 MCP 服务。resident 不带表示跟随默认档。 */
export interface AgentResidencyEntry { id: string; kind: "tool" | "mcp" | "plugin"; name: string; description?: string; detail?: string; tools?: string[]; default: boolean; resident?: boolean; resident_tokens?: number; deferred_tokens?: number; parent?: string; stale?: boolean }
export function listAgentResidency(profile = ""): Promise<{items: AgentResidencyEntry[]; listed?: boolean}> {
  return requestJSON(`/api/assistant/agent-residency?profile=${encodeURIComponent(profile)}`);
}
/** 整份写下常驻名单；ids 传 null 表示退回内置推荐名单，往后跟着版本走。 */
export function saveAgentResidencyList(profile: string, ids: string[] | null): Promise<{ok: boolean}> {
  const body: Record<string, unknown> = ids === null ? {profile_id: profile, reset: true} : {profile_id: profile, ids};
  return requestJSON("/api/assistant/agent-residency", {method: "POST", body: JSON.stringify(body)});
}

// 机器人设置「每轮带什么」的柱形图：各会话上一轮主回复第一步实际请求平均成一次的构成。
export interface ReplyContextSegment { name: string; kind: "prefix" | "history" | "changing"; tokens: number; /** 这一轮新发的部分：和同一会话上一轮请求开头相同的不算。 */ new_tokens: number }
export interface ReplyContextBreakdown { sessions: number; /** 上一轮开头就变了、整份重发的会话数，不计入 new_tokens 的平均。 */ rebuilt_sessions?: number; saved_at?: string; total_tokens: number; new_tokens: number; input_tokens?: number; cached_tokens?: number; segments: ReplyContextSegment[]; context_window: number }

export function getReplyContext(profile: string): Promise<{breakdown?: ReplyContextBreakdown}> {
  return requestJSON(`/api/assistant/reply-context?${new URLSearchParams({profile}).toString()}`);
}

export function installPlugin(id: string): Promise<PluginState> {
  return requestJSON<PluginState>(`/api/assistant/plugins/${encodeURIComponent(id)}/install`, { method: "POST" });
}

export function uninstallPlugin(id: string): Promise<PluginState> {
  return requestJSON<PluginState>(`/api/assistant/plugins/${encodeURIComponent(id)}/uninstall`, { method: "POST" });
}

export interface RepoPluginPermission {
  id: string;
  label: string;
  /** 高敏感权限在安装确认框里置顶并加醒目标记。 */
  sensitive?: boolean;
}

export interface RepoPluginRisk {
  /** true 表示安装的是默认分支最新提交，内容与权限随时可能变化。 */
  floating_ref?: boolean;
  warnings?: string[];
}

export interface RepoPluginSourceRef {
  owner: string;
  repo: string;
  ref?: string;
}

/** 第三方仓库插件的安装来源；只在从 GitHub 安装的插件上出现。 */
export interface RepoPluginSource {
  id: string;
  owner: string;
  repo: string;
  ref?: string;
  /** 实际安装的提交 SHA；ref 是分支或 tag 时会移动，commit 不会。 */
  commit?: string;
  version: string;
  /** 上传压缩包安装时为空，此时 archive 是压缩包文件名、commit 是它的 SHA-256。 */
  url: string;
  archive?: string;
  installed_at?: string;
}

/** 粘贴 GitHub 链接后的安装预览：确认框据此渲染权限、设置与风险。 */
export interface RepoPluginPreview {
  source: RepoPluginSourceRef;
  /** 预览读到的提交；安装时原样带回，仓库在中间有新提交会被拒绝。压缩包安装时是文件的 SHA-256。 */
  commit: string;
  /** 上传压缩包预览时的文件名；此时 source 各字段为空。 */
  archive?: string;
  manifest: PluginManifest;
  permissions: RepoPluginPermission[];
  files: string[];
  risk: RepoPluginRisk;
  /** 这个 ID 已经被占用时出现：已装版本、升降级关系、是否内置。 */
  installed?: RepoPluginInstalledVersion;
}

/** 同 ID 已被占用时的情况；内置插件不可替换，第三方覆盖需要显式确认。 */
export interface RepoPluginInstalledVersion {
  version: string;
  /** upgrade / downgrade / same */
  change?: string;
  built_in?: boolean;
}

export function previewRepoPlugin(url: string): Promise<RepoPluginPreview> {
  return requestJSON<RepoPluginPreview>("/api/assistant/plugins/repo/preview", {
    method: "POST",
    body: JSON.stringify({ url })
  });
}

export function installRepoPlugin(
  url: string,
  acceptRisk: boolean,
  commit: string,
  replace = false
): Promise<PluginState> {
  return requestJSON<PluginState>("/api/assistant/plugins/repo/install", {
    method: "POST",
    body: JSON.stringify({ url, accept_risk: acceptRisk, commit, replace })
  });
}

// 压缩包上传：请求体就是文件本身，其余参数走查询串。headers 整个替换掉默认的 JSON 类型。
function repoPluginArchiveRequest<T>(path: string, file: File, params: Record<string, string>): Promise<T> {
  const query = new URLSearchParams({ filename: file.name, ...params });
  return requestJSON<T>(`${path}?${query.toString()}`, {
    method: "POST",
    headers: { "Content-Type": "application/octet-stream" },
    body: file
  });
}

export function previewRepoPluginArchive(file: File): Promise<RepoPluginPreview> {
  return repoPluginArchiveRequest<RepoPluginPreview>("/api/assistant/plugins/repo/archive/preview", file, {});
}

export function installRepoPluginArchive(file: File, acceptRisk: boolean, commit: string, replace = false): Promise<PluginState> {
  return repoPluginArchiveRequest<PluginState>("/api/assistant/plugins/repo/archive/install", file, {
    accept_risk: String(acceptRisk),
    commit,
    replace: String(replace)
  });
}

/** 已内化但仍有参数的能力（文件解析、文件交付）的设置，机器人页用，所有机器人共用。保存走 updatePluginSettings。 */
export function listBuiltInPluginSettings(): Promise<PluginState[]> {
  return requestJSON<PluginState[]>("/api/assistant/plugins/builtin-settings");
}

export function setPluginEnabled(id: string, enabled: boolean, profile = ""): Promise<PluginState> {
  return requestJSON<PluginState>(`/api/assistant/plugins/${encodeURIComponent(id)}/enabled?profile=${encodeURIComponent(profile)}`, {
    method: "POST",
    body: JSON.stringify({ enabled })
  });
}

export function updatePluginSettings(
  id: string,
  settings: Record<string, unknown>,
  clearSecrets: string[] = [],
  profileID = ""
): Promise<PluginState> {
  return requestJSON<PluginState>(`/api/assistant/plugins/${encodeURIComponent(id)}/settings?profile=${encodeURIComponent(profileID)}`, {
    method: "POST",
    body: JSON.stringify({ settings, clear_secrets: clearSecrets })
  });
}

export type CredentialState = "valid" | "invalid" | "unverified" | "unconfigured" | "error";

export interface CredentialCheck {
  key: string;
  label: string;
  configured: boolean;
  state: CredentialState;
  account?: string;
  message: string;
  file_format_checked?: boolean;
}

export interface MusicConnectionStatus {
  source: string;
  label: string;
  search_ok: boolean;
  playable: boolean;
  // 拿到地址后实测下载开头一小段；海外出口被 QQ 音乐 CDN 拒绝只在这一步暴露。
  downloadable: boolean;
  proxied: boolean;
  api_configured: boolean;
  cookie_configured: boolean;
  login?: CredentialCheck;
  // 账号档位，和后端点歌时排曲库顺序用的是同一套。
  tier?: "member" | "expired" | "not_member" | "unknown" | "invalid" | "guest";
  membership_end?: string;
  message: string;
}

// 全局网络代理实际落在哪；地址只有协议、主机和端口，不含账号密码。
export interface MusicProxyStatus {
  ok: boolean;
  address?: string;
  message: string;
}

export function testMusicConnections(
  settings: Record<string, unknown>,
  clearSecrets: string[] = [],
  profileID = ""
): Promise<{ sources: MusicConnectionStatus[]; proxy?: MusicProxyStatus }> {
  return requestJSON<{ sources: MusicConnectionStatus[]; proxy?: MusicProxyStatus }>(`/api/assistant/plugins/music/test?profile=${encodeURIComponent(profileID)}`, {
    method: "POST",
    body: JSON.stringify({ settings, clear_secrets: clearSecrets })
  });
}

export function testResolverCredentials(
  settings: Record<string, unknown>,
  clearSecrets: string[] = [],
  profileID = "",
  options: { credentialKey?: string; signal?: AbortSignal } = {}
): Promise<{ credentials: CredentialCheck[] }> {
  const filter = options.credentialKey ? `&credential_key=${encodeURIComponent(options.credentialKey)}` : "";
  return requestJSON<{ credentials: CredentialCheck[] }>(`/api/assistant/plugins/resolver/test?profile=${encodeURIComponent(profileID)}${filter}`, {
    method: "POST",
    body: JSON.stringify({ settings, clear_secrets: clearSecrets }),
    signal: options.signal
  });
}

export function testGitHubCredentials(
  settings: Record<string, unknown>,
  clearSecrets: string[] = [],
  profileID = ""
): Promise<{ credentials: CredentialCheck[] }> {
  return requestJSON<{ credentials: CredentialCheck[] }>(`/api/assistant/plugins/github/credentials/test?profile=${encodeURIComponent(profileID)}`, {
    method: "POST",
    body: JSON.stringify({ settings, clear_secrets: clearSecrets })
  });
}

export function listRepositoryIssueDrafts(status = "all"): Promise<{ drafts: RepositoryIssueDraft[] }> {
  return requestJSON<{ drafts: RepositoryIssueDraft[] }>(`/api/assistant/plugins/repository-publish/drafts?status=${encodeURIComponent(status)}`);
}

export function restoreRepositoryIssueDraft(id: string, profileID = ""): Promise<{ draft: RepositoryIssueDraft }> {
  return requestJSON<{ draft: RepositoryIssueDraft }>(
    `/api/assistant/plugins/repository-publish/drafts/${encodeURIComponent(id)}/restore?profile=${encodeURIComponent(profileID)}`,
    { method: "POST" }
  );
}

export function editRepositoryIssueDraft(
  id: string,
  input: { title: string; body: string; labels: string[] },
  profileID = ""
): Promise<{ draft: RepositoryIssueDraft }> {
  return requestJSON<{ draft: RepositoryIssueDraft }>(
    `/api/assistant/plugins/repository-publish/drafts/${encodeURIComponent(id)}?profile=${encodeURIComponent(profileID)}`,
    { method: "PATCH", body: JSON.stringify(input) }
  );
}

export function deleteRepositoryIssueDraft(id: string, profileID = ""): Promise<{ deleted: boolean }> {
  return requestJSON<{ deleted: boolean }>(
    `/api/assistant/plugins/repository-publish/drafts/${encodeURIComponent(id)}?profile=${encodeURIComponent(profileID)}`,
    { method: "DELETE" }
  );
}

export function publishRepositoryIssueDraft(id: string, profileID = ""): Promise<RepositoryIssueCreateResult> {
  return requestJSON<RepositoryIssueCreateResult>(
    `/api/assistant/plugins/repository-publish/drafts/${encodeURIComponent(id)}/publish?profile=${encodeURIComponent(profileID)}`,
    { method: "POST" }
  );
}

export function listPluginDependencies(refresh = false): Promise<PluginDependencyResponse> {
  const suffix = refresh ? "?refresh=1" : "";
  return requestJSON<PluginDependencyResponse>(`/api/assistant/plugins/dependencies${suffix}`);
}

export function installResolverDependency(name: string): Promise<ResolverDependencyInstallResponse> {
  return requestJSON<ResolverDependencyInstallResponse>(
    `/api/assistant/plugins/dependencies/${encodeURIComponent(name)}/install`,
    { method: "POST" }
  );
}

export function getUpdateStatus(): Promise<UpdateStatus> {
  return requestJSON<UpdateStatus>("/api/system/update");
}

export function pullFromGitHub(force = false): Promise<UpdateResult> {
  return requestJSON<UpdateResult>("/api/system/update", {
    method: "POST",
    body: JSON.stringify(force ? { force: true, confirmation: "force-update" } : { force: false, confirmation: "apply-update" })
  });
}

export function downloadSystemUpdate(force = false): Promise<UpdateResult> {
	return requestJSON<UpdateResult>("/api/system/update/download", {
		method: "POST",
		body: JSON.stringify({ force, confirmation: "download-update" })
	});
}

export function installDownloadedSystemUpdate(): Promise<UpdateResult> {
	return requestJSON<UpdateResult>("/api/system/update/install", {
		method: "POST",
		body: JSON.stringify({ confirmation: "install-restart" })
	});
}

export interface UpdatePolicy {
	channel?: "release" | "beta" | "canary";
	auto_download: boolean;
	auto_install: boolean;
	docker_auto_install?: boolean;
	/** 下载加速策略：auto（实测挑线路）、direct（始终直连）或一条具体的镜像地址。 */
	github_mirror?: string;
}

export interface UpdateGitHubTokenStatus {
	configured: boolean;
	source?: "stored" | "environment" | "";
}

export function getUpdateGitHubToken(): Promise<UpdateGitHubTokenStatus> {
	return requestJSON<UpdateGitHubTokenStatus>("/api/system/update/github-token");
}

export function saveUpdateGitHubToken(token: string, clear = false): Promise<UpdateGitHubTokenStatus> {
	return requestJSON<UpdateGitHubTokenStatus>("/api/system/update/github-token", {
		method: "PUT",
		body: JSON.stringify({ token, clear })
	});
}

export function getUpdatePolicy(): Promise<UpdatePolicy> {
	return requestJSON<UpdatePolicy>("/api/system/update/policy");
}

export function saveUpdatePolicy(policy: UpdatePolicy): Promise<UpdatePolicy> {
	return requestJSON<UpdatePolicy>("/api/system/update/policy", {
		method: "PUT",
		body: JSON.stringify(policy)
	});
}

export function restartSystem(): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>("/api/system/restart", {
    method: "POST",
    body: JSON.stringify({ confirmation: "restart-service" })
  });
}

/** 启动配置页：config.yaml 基础设施项、环境变量和命令行参数。 */
export interface RuntimeConfigItem {
  key: string;
  label: string;
  kind: "string" | "int" | "bool" | "list" | "port";
  default: string;
  resolved_default?: string;
  hint?: string;
  editable: boolean;
  bot_editable: boolean;
  secret?: boolean;
  risky?: boolean;
  min?: number;
  max?: number;
  section: string;
  value: string;
  file_value: string;
  file_set: boolean;
  source: "default" | "config_file" | "env" | "arg";
  pending: boolean;
}

export interface RuntimeConfigEnvItem {
  name: string;
  label: string;
  secret?: boolean;
  set: boolean;
  value?: string;
}

export interface RuntimeConfigSnapshot {
  config_path: string;
  config_exists: boolean;
  args: string[];
  items: RuntimeConfigItem[];
  env: RuntimeConfigEnvItem[];
  restart_needed: boolean;
}

export function getRuntimeConfig(): Promise<RuntimeConfigSnapshot> {
  return requestJSON<RuntimeConfigSnapshot>("/api/system/runtime-config");
}

export function saveRuntimeConfig(values: Record<string, string>): Promise<RuntimeConfigSnapshot> {
  return requestJSON<RuntimeConfigSnapshot>("/api/system/runtime-config", {
    method: "PUT",
    body: JSON.stringify({ values })
  });
}

export interface NetworkAddress {
  interface: string;
  ip: string;
  family: "ipv4" | "ipv6";
  scope: "loopback" | "lan" | "public" | "link_local";
  url?: string;
}

export interface NetworkSnapshot {
  listen_host: string;
  port: string;
  hostname: string;
  addresses: NetworkAddress[];
  public?: { ip?: string; source?: string; error?: string; checked_at: string; url?: string };
  container: boolean;
}

/** public 为 true 时后端会访问外部服务查公网出口地址。 */
export function getNetworkInfo(options: { public?: boolean; force?: boolean } = {}): Promise<NetworkSnapshot> {
  const params = new URLSearchParams();
  if (options.public) params.set("public", "1");
  if (options.force) params.set("force", "1");
  const query = params.toString();
  return requestJSON<NetworkSnapshot>(`/api/system/network${query ? `?${query}` : ""}`);
}

export interface MediaCachePolicy {
  retention_days: number;
  max_mb: number;
}

export function getMediaCachePolicy(): Promise<MediaCachePolicy> {
  return requestJSON<MediaCachePolicy>("/api/system/media-cache");
}

export function saveMediaCachePolicy(policy: MediaCachePolicy): Promise<MediaCachePolicy> {
  return requestJSON<MediaCachePolicy>("/api/system/media-cache", {
    method: "POST",
    body: JSON.stringify(policy)
  });
}

/** 设置页存储卡片的载荷：整块盘的容量 + Diana 数据目录按文件类型的拆分。 */
export interface StorageUsageCategory {
  key: string;
  label: string;
  bytes: number;
  files: number;
}

export interface StorageUsage {
  collected_at: string;
  path: string;
  disk_total_bytes?: number;
  disk_used_bytes?: number;
  disk_free_bytes?: number;
  disk_usage_percent?: number;
  diana_bytes: number;
  diana_files: number;
  categories: StorageUsageCategory[];
  /** 按目录的拆分（workspace/keep、history-media 之类），已按体积倒序；旧后端没有这个字段 */
  directories?: StorageUsageCategory[];
  /** 后台遍历完成的时间；从没跑完过时缺省 */
  scanned_at?: string;
  /** 正在后台遍历数据目录，拆分结果还是上一次的（或为空） */
  scanning: boolean;
  disk_unavailable?: string;
}

export function getStorageUsage(): Promise<StorageUsage> {
  return requestJSON<StorageUsage>("/api/system/storage");
}

export interface DataBackup {
  id: string;
  created_at: string;
  version: string;
  messages: number;
  media: number;
  files: number;
  bytes: number;
}

export function getDataBackupStatus(): Promise<{ pending: DataBackup | null }> {
  return requestJSON("/api/system/backup");
}

export function exportDataBackup(): Promise<DataBackup> {
  return requestJSON("/api/system/backup/export", { method: "POST" });
}

export function previewDataBackup(file: File): Promise<DataBackup> {
  const body = new FormData();
  body.append("backup", file);
  return requestJSON("/api/system/backup/import", { method: "POST", body });
}

export function changeDataRestore(action: "confirm" | "cancel", id: string): Promise<{ pending: DataBackup | null }> {
  return requestJSON(`/api/system/backup/${action}`, { method: "POST", body: JSON.stringify({ id }) });
}

export interface StorageUpdateBackupCleanupResult {
  deleted_backups: number;
  deleted_files: number;
  deleted_bytes: number;
}

export function cleanupUpdateBackups(): Promise<StorageUpdateBackupCleanupResult> {
  return requestJSON<StorageUpdateBackupCleanupResult>("/api/system/storage/update-backups/cleanup", { method: "POST" });
}

/**
 * 工作区里的一项。kind 为 link 表示目标已经不在了的符号链接，打不开；external 表示链接
 * 指到了工作区外面，照样能进能看，只是标出来。
 */
export interface WorkspaceEntry {
  name: string;
  path: string;
  kind: "dir" | "file" | "link";
  size: number;
  modified: string;
  symlink?: boolean;
  external?: boolean;
  /** 运行时自己的配置或凭据（明文令牌、扩展开关、长期区索引），能看能删，页面上打个标记 */
  protected?: boolean;
  /** 长期保存区的条目：存进来时写的说明、谁存的、什么时候 */
  description?: string;
  saved_by?: string;
  saved_at?: string;
}

/** 目录所在的分区和清理规则，例如「下载 · 7 天后自动清理」。 */
export interface WorkspaceAreaHint {
  key: string;
  label: string;
  retention: string;
  bot_id?: string;
  bot_name?: string;
}

export interface WorkspaceListing {
  root: string;
  /** 相对工作区根目录，根目录是空串 */
  path: string;
  /** 工作区还没建出来（Agent 第一次写文件时才创建） */
  exists: boolean;
  entries: WorkspaceEntry[];
  truncated?: boolean;
  /** 分区目录还没建出来（Agent 第一次往这里写文件时才创建），当空目录显示 */
  missing?: boolean;
  /** 当前目录经符号链接到了工作区外面：能看能下载，不能删 */
  external?: boolean;
  /** 根目录、编码仓库这类不按分区管的目录没有 */
  area?: WorkspaceAreaHint;
}

/** box 是工作区容器里的范围目录名；空串是宿主工作目录。 */
function workspaceParams(path: string, box: string): URLSearchParams {
  const params = new URLSearchParams({ path });
  if (box) params.set("box", box);
  return params;
}

export function listWorkspace(path: string, box = ""): Promise<WorkspaceListing> {
  return requestJSON<WorkspaceListing>(`/api/system/workspace?${workspaceParams(path, box).toString()}`);
}

/** 当前目录下每个子目录的大小，按目录名索引；链接过去的目录没有。大目录要算一会儿，和列表分开取。 */
export async function getWorkspaceDirSizes(path: string, box = ""): Promise<Record<string, number>> {
  return (await requestJSON<{ sizes: Record<string, number> }>(`/api/system/workspace/sizes?${workspaceParams(path, box).toString()}`)).sizes ?? {};
}

/** 预览和下载共用一个地址，download 为真时后端一律按附件给。 */
export function workspaceFileURL(path: string, download = false, box = ""): string {
  const params = workspaceParams(path, box);
  if (download) params.set("download", "1");
  return `/api/system/workspace/file?${params.toString()}`;
}

/**
 * 工作区容器里的一个会话范围（机器人 × 平台 × 群或私聊）。范围目录名是哈希；session 为空
 * 表示还没认出是哪个会话（这项登记加上之前建的范围，要等那个会话再用一次工作区才补上）。
 */
export interface WorkspaceBoxScope {
  scope: string;
  bot_id?: string;
  bot_name?: string;
  platform?: string;
  session?: string;
  session_label?: string;
  /** 群号或对方账号 */
  session_id?: string;
  /** 群名或昵称，本地库里没有时不返回 */
  session_name?: string;
}

export interface WorkspaceBoxOverview {
  available: boolean;
  /** 容器不可用的原因 */
  reason?: string;
  root: string;
  scopes: WorkspaceBoxScope[];
}

export function getWorkspaceBox(): Promise<WorkspaceBoxOverview> {
  return requestJSON<WorkspaceBoxOverview>("/api/workspace/box");
}

/** 每个会话目录占的大小，按范围目录名索引。 */
export async function getWorkspaceBoxSizes(): Promise<Record<string, number>> {
  return (await requestJSON<{ sizes: Record<string, number> }>("/api/workspace/box/sizes")).sizes ?? {};
}

/** 概览里只报告不处理的条目：根下散落的文件、闲置的编码工作区。 */
export interface WorkspaceFileEntry {
  /** 相对工作目录根的路径 */
  path: string;
  name: string;
  size: number;
  modified: string;
  is_dir?: boolean;
}

/** 文件页顶部的一张分区卡片。 */
export interface WorkspaceArea {
  /** keep | downloads | outputs | tmp | browser | trash | other */
  key: string;
  label: string;
  /** 点卡片时跳到的目录；「其他目录」是 "."，即根目录 */
  path: string;
  /** 只有 keep 区按机器人分，其它区是整个工作目录共用的 */
  bot_id?: string;
  bot_name?: string;
  /** 清理规则的说明，例如「7 天后自动清理」 */
  retention: string;
  bytes: number;
  files: number;
  quota_bytes?: number;
}

export interface WorkspaceOverview {
  root: string;
  collected_at: string;
  areas: WorkspaceArea[];
  /** 工作目录根下的散落文件，不会被自动清理 */
  loose: WorkspaceFileEntry[];
  /** 长期未动、也没有机器人配置引用的编码工作区，只提示不删 */
  orphan_coding: WorkspaceFileEntry[];
}

export function getWorkspaceOverview(): Promise<WorkspaceOverview> {
  return requestJSON<WorkspaceOverview>("/api/workspace/files");
}

/** 删除是挪进回收站，返回它在回收站里的位置。 */
export function deleteWorkspaceFile(path: string, box = ""): Promise<{ trash_path: string }> {
  return requestJSON<{ trash_path: string }>("/api/workspace/delete", {
    method: "POST",
    body: JSON.stringify({ path, box })
  });
}

/** 停掉一个会话的进程并永久清空它的工作区，等于在那个会话里执行 sh_reset。 */
export function resetWorkspaceBox(scope: string): Promise<{ scope: string }> {
  return requestJSON<{ scope: string }>("/api/workspace/box/reset", { method: "POST", body: JSON.stringify({ scope }) });
}

export function emptyWorkspaceTrash(box = ""): Promise<{ deleted_files: number; deleted_bytes: number }> {
  return requestJSON<{ deleted_files: number; deleted_bytes: number }>(`/api/workspace/trash/empty${box ? `?${new URLSearchParams({ box })}` : ""}`, { method: "POST" });
}

/** 系统设置里唯一的出站代理。url 里的密码以 ****** 回显，原样提交表示不改。 */
export interface NetworkProxySettings { url: string; notice?: string; }
export interface NetworkProxyTestResult { ok: boolean; ip?: string; location?: string; latency_ms?: number; error?: string; }
export function getNetworkProxy(): Promise<NetworkProxySettings> { return requestJSON<NetworkProxySettings>("/api/system/network-proxy"); }
export function saveNetworkProxy(url: string): Promise<NetworkProxySettings> {
  return requestJSON<NetworkProxySettings>("/api/system/network-proxy", { method: "PUT", body: JSON.stringify({ url }) });
}
export function testNetworkProxy(url: string): Promise<NetworkProxyTestResult> {
  return requestJSON<NetworkProxyTestResult>("/api/system/network-proxy/test", { method: "POST", body: JSON.stringify({ url }) });
}
export interface HistoryMediaPolicy { retention_days: number; max_mb: number; }
export function getHistoryMediaPolicy(): Promise<HistoryMediaPolicy> { return requestJSON<HistoryMediaPolicy>("/api/system/history-media"); }
export function saveHistoryMediaPolicy(policy: HistoryMediaPolicy): Promise<HistoryMediaPolicy> {
  return requestJSON<HistoryMediaPolicy>("/api/system/history-media", { method: "POST", body: JSON.stringify(policy) });
}

export interface MediaBaseURLSetting {
  base_url: string;
  source: "database" | "config" | "auto";
}
export function getMediaBaseURLSetting(): Promise<MediaBaseURLSetting> {
  return requestJSON<MediaBaseURLSetting>("/api/system/media-base-url");
}
export function saveMediaBaseURLSetting(setting: { base_url: string }): Promise<MediaBaseURLSetting> {
  return requestJSON<MediaBaseURLSetting>("/api/system/media-base-url", { method: "POST", body: JSON.stringify(setting) });
}

export interface SystemVersion {
  build_version: string;
  build_type?: BuildType;
  version_label: string;
  git_available: boolean;
  deployment_mode: "git" | "release" | "docker";
  update_supported: boolean;
  docker_update_configured?: boolean;
  update_unsupported_reason?: string;
  head_commit?: string;
  head_subject?: string;
  branch?: string;
  behind?: number;
  manual_update?: ManualUpdateCommand;
}

// 自更新失败时后端给的兜底命令，与 README 的一键安装/Docker 命令逐字一致。
// 版本接口和更新失败的错误响应都会带上；源码部署没有。
export interface ManualUpdateCommand {
  deployment: "docker" | "host";
  shell: "sh" | "powershell";
  command: string;
  image?: string;
  note?: string;
}

// manualUpdateFromError 从更新接口的错误响应里取出兜底命令。
export function manualUpdateFromError(error: unknown): ManualUpdateCommand | null {
  if (!(error instanceof ApiError) || !error.responseBody) return null;
  try {
    const parsed = JSON.parse(error.responseBody) as { manual_update?: ManualUpdateCommand };
    return parsed.manual_update?.command ? parsed.manual_update : null;
  } catch {
    return null;
  }
}

export interface ChangelogEntry {
  sha: string;
  short: string;
  message: string;
  author?: string;
  date?: string;
  url?: string;
}

export interface ReleaseEntry {
  tag: string;
  name?: string;
  notes?: string;
  prerelease?: boolean;
  date?: string;
  url?: string;
  checksum_available: boolean;
  checksum_url?: string;
}

export interface ChangelogResponse {
  repo: string;
  kind: "releases" | "commits";
  entries?: ChangelogEntry[];
  releases?: ReleaseEntry[];
  cached?: boolean;
}

export interface RollbackResponse {
  result: UpdateResult;
  policy?: UpdatePolicy;
}

/** 同一条连接上的另一台机器人及其群归属：路由表散在各台自己的配置里，这是那张全貌。 */
export interface ConnectionPeer {
  bot_profile_id: string;
  name?: string;
  /** 这台机器人本身启不启用。停用的不参与回复。 */
  enabled: boolean;
  /** 新群默认工作：相当于这台收所有群，白名单模式才是划分。 */
  new_group_enabled: boolean;
  /** 明确开着的群号。新群默认为开时，这份名单之外的群它也照收。 */
  enabled_groups?: string[];
}

export interface ConsoleGroupsResponse {
  groups: BotGroupSummary[];
  plugins: PluginState[];
  live_available: boolean;
  warning?: string;
  connection_peers?: ConnectionPeer[];
  /** 额度统计窗口长度，前端据此写「最近 N 小时」，不要自己写死 5。 */
  quota_window_seconds?: number;
}

export function listBotGroups(refresh = false, profile = ""): Promise<ConsoleGroupsResponse> {
  const params = new URLSearchParams();
  if (refresh) params.set("refresh", "1");
  if (profile) params.set("profile", profile);
  const suffix = params.size > 0 ? `?${params.toString()}` : "";
  return requestJSON<ConsoleGroupsResponse>(`/api/assistant/groups${suffix}`);
}

/**
 * saveBotGroupSwitches 是群管理里那排批量操作：一键开关传进来的这些群，
 * 以及「新加入的群默认工作吗」。两件事可以一起提交，也可以只提一件。
 */
export function saveBotGroupSwitches(payload: {
  bot_profile_id: string;
  group_ids?: string[];
  enabled?: boolean;
  new_group_enabled?: boolean;
  min_group_level?: number;
  level_unknown_policy?: "allow" | "deny";
  disabled_mode?: "dormant" | "observe";
  /** 清掉 group_ids 里各群单独指定的聊天模型，改回跟随机器人。 */
  reset_chat_model?: boolean;
}): Promise<{ ok: boolean; updated: number; warning?: string }> {
  return requestJSON<{ ok: boolean; updated: number; warning?: string }>("/api/assistant/groups/switches", {
    method: "POST",
    body: JSON.stringify(payload)
  });
}

export function saveBotGroup(config: BotGroupConfig): Promise<{ config: BotGroupConfig; warning?: string }> {
  return requestJSON<{ config: BotGroupConfig; warning?: string }>("/api/assistant/groups", {
    method: "POST",
    body: JSON.stringify({ config })
  });
}

export function rollbackSystem(ref: string): Promise<RollbackResponse> {
  return requestJSON<RollbackResponse>("/api/system/update/rollback", {
    method: "POST",
    body: JSON.stringify({ ref, confirmation: "rollback-version" })
  });
}

// 版本号缓存 60 秒是给频繁读用的；重启之后、升级之后必须拿真值，这两处传
// refresh 绕过缓存（约定见 cacheTTL：带 refresh=1 的请求 TTL 为 0）。
export function getSystemVersion(refresh = false): Promise<SystemVersion> {
  return requestJSON<SystemVersion>(`/api/system/version${refresh ? "?refresh=1" : ""}`);
}

export type BuildType = "release" | "source";

export interface UpdateCheckResponse {
  deployment_mode: "git" | "release" | "docker";
  current_version: string;
  latest_version?: string;
  latest_published_at?: string;
  checked_at: string;
  update_available: boolean;
  update_supported: boolean;
  /** update_supported 为 false 时说明为什么升不了级。 */
  update_unsupported_reason?: string;
  build_type: BuildType;
  switch_to_release_available: boolean;
  integrity_mode: "git-object-hash" | "sha256" | "oci-digest";
  checksum_available: boolean;
  checksum_url?: string;
  status?: UpdateStatus;
	policy: UpdatePolicy;
}

export function checkForUpdate(): Promise<UpdateCheckResponse> {
  return requestJSON<UpdateCheckResponse>("/api/system/update/check", { method: "POST" });
}

export function getChangelog(): Promise<ChangelogResponse> {
  return requestJSON<ChangelogResponse>("/api/system/update/changelog");
}

/** "all" 是操作和错误合在一起（不含调试追踪）。 */
/** 日志页的筛选：日期是 RFC3339 边界 [since, until)；status/model/purpose 只对 llm 页签有效。 */
export interface AppLogQueryOptions {
  before?: string;
  query?: string;
  actions?: string[];
  profile?: string;
  since?: string;
  until?: string;
  status?: "" | "ok" | "failed";
  model?: string;
  purpose?: string;
}

export function listAppLogs(kind?: AppLogKind | AppLogTab, limit = 100, options: AppLogQueryOptions = {}): Promise<AppLogsResponse> {
  const params = new URLSearchParams({ limit: String(limit) });
  if (kind) {
    params.set("kind", kind);
  }
  if (options.before) params.set("before", options.before);
  const query = options.query?.trim();
  if (query) params.set("q", query);
  if (options.actions?.length) params.set("action", options.actions.join(","));
  for (const key of ["profile", "since", "until", "status", "model", "purpose"] as const) {
    const value = options[key];
    if (value) params.set(key, value);
  }
  return requestJSON<AppLogsResponse>(`/api/logs?${params.toString()}`);
}

/** 浏览器页的操作记录：机器人的浏览器动作，加上你在浏览器页上的启停、接管和打开网页。 */
export const browserActivityActions = [
  "browser_action",
  "browser_box_start",
  "browser_box_stop",
  "browser_box_takeover",
  "browser_box_navigate",
  "browser_box_handoff",
  "browser_box_tab_open",
  "browser_box_tab_close",
  "browser_source",
  "browser_control_connect",
  "browser_control_disconnect",
  "browser_control_takeover"
];

/** 取浏览器相关的操作记录；带 botID 时只取这台机器人的。成功和失败的都在里面。 */
export function listBrowserActivity(botID?: string, limit = 30): Promise<AppLogsResponse> {
  const params = new URLSearchParams({ kind: "all", limit: String(limit), action: browserActivityActions.join(",") });
  if (botID) params.set("profile", botID);
  return requestJSON<AppLogsResponse>(`/api/logs?${params.toString()}`);
}

export interface StatsBotSummary {
  running: boolean;
  connected: boolean;
  self_id?: string;
  active_workers: number;
  plugins_enabled: number;
  plugins_total: number;
  last_error?: string;
}

export interface StatsServerSummary {
  collected_at: string;
  hostname?: string;
  os: string;
  arch: string;
  process_id: number;
  cpu_model?: string;
  cpu_cores: number;
  cpu_usage_percent?: number;
  process_cpu_percent?: number;
  memory_total_bytes?: number;
  memory_used_bytes?: number;
  memory_usage_percent?: number;
  process_memory_bytes?: number;
  /** 最近 24 小时（重启清零）本进程常驻内存的峰值、峰值时间和均值，每分钟采一次 */
  process_memory_peak_bytes?: number;
  process_memory_peak_at?: string;
  process_memory_avg_bytes?: number;
  /** 上面这组统计里最早那个样本的时间 */
  process_memory_since?: string;
  /** Diana 数据目录体积；首次采样跑完前是 0 */
  process_storage_bytes?: number;
  storage_path?: string;
  storage_total_bytes?: number;
  storage_used_bytes?: number;
  storage_available_bytes?: number;
  storage_usage_percent?: number;
  metrics_unavailable_reason?: string;
  process_metrics_unavailable?: string;
  storage_metrics_unavailable?: string;
}

/** 单台机器人的那部分计数，字段名和快照里对应的一致，可以直接覆盖上去。 */
export interface StatsProfileCounters {
  total_events: number;
  handled_events: number;
  error_events: number;
  today_events: number;
  today_handled: number;
  today_errors: number;
  by_kind: Record<string, number>;
  avg_reply_ms: number;
  last_event_at?: string;
}

export interface StatsSnapshot {
  started_at: string;
  uptime_seconds: number;
  total_events: number;
  handled_events: number;
  error_events: number;
  today_events: number;
  today_handled: number;
  today_errors: number;
  by_kind: Record<string, number>;
  avg_reply_ms: number;
  last_event_at?: string;
  bot: StatsBotSummary;
  server?: StatsServerSummary;
  /** 每台机器人各自的计数；运行时长、服务器占用这类进程级指标不在里面。 */
  by_profile?: Record<string, StatsProfileCounters>;
}

/**
 * scopeStatsSnapshot 把快照收敛到某台机器人。留空返回原样（全部机器人）；
 * 选中的机器人还没有任何事件时给一份空计数，而不是退回合计——切过去看到别人的
 * 数字比看到 0 更容易让人误判。
 */
export function scopeStatsSnapshot(snapshot: StatsSnapshot | null, profileID: string): StatsSnapshot | null {
  if (!snapshot || !profileID) {
    return snapshot;
  }
  const scoped = snapshot.by_profile?.[profileID];
  if (scoped) {
    return { ...snapshot, ...scoped };
  }
  return {
    ...snapshot,
    total_events: 0,
    handled_events: 0,
    error_events: 0,
    today_events: 0,
    today_handled: 0,
    today_errors: 0,
    by_kind: {},
    avg_reply_ms: 0,
    last_event_at: undefined
  };
}

export interface HealthResponse {
  status: string;
  started_at: string;
  uptime_seconds: number;
  version: string;
  repository?: string;
  repository_url?: string;
}

export function getStats(): Promise<StatsSnapshot> {
  return requestJSON<StatsSnapshot>("/api/stats");
}

/** 总览页能切的时间窗。today 走实时统计，其余走库里的窗口查询。 */
export type StatsRangeID = "1h" | "12h" | "24h";

/** 一个时间窗内的模型用量。cached_input_tokens 已包含在 input_tokens 里。 */
export interface LLMUsageSummary {
  since: string;
  until: string;
  recorded_calls: number;
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  cached_input_tokens: number;
  usage_missing_calls?: number;
  /** 窗口内失败的模型请求数，不算在 recorded_calls 里；旧版后端没有这一项。 */
  failed_calls?: number;
  recovered_calls?: number;
  duration_ms?: number;
  output_tokens_per_second?: number;
  avg_ttft_ms?: number;
  ttft_calls?: number;
  breakdown?: LLMUsageBreakdown[];
}

/** 一个时间窗内总览页要用的全部数字。 */
export interface StatsRange {
  id: StatsRangeID;
  since: string;
  until: string;
  messages: number;
  handled: number;
  errors: number;
  avg_reply_ms: number;
  /** 平均耗时的样本数；为 0 说明这段时间没有可计时的回复，平均值不该显示成 0。 */
  replies_measured: number;
  usage: LLMUsageSummary;
}

export interface StatsRanges {
  until: string;
  ranges: StatsRange[];
}

/**
 * 按时间窗读总览页统计。数字来自库里的队列事件和用量日志而非进程内累加器，
 * 所以跨重启仍然成立，和「今日」那一档不是同一个口径。
 */
export function getStatsRanges(): Promise<StatsRanges> {
  return requestJSON<StatsRanges>("/api/stats/ranges");
}

export type StatsOverviewRange = "today" | "1h" | "12h" | "24h" | "7d" | "30d" | "90d" | "365d" | "custom";

export interface StatsOverviewWindowSummary {
  since: string;
  until: string;
  messages: number;
  handled: number;
  not_replied: number;
  pending: number;
  errors: number;
  active_groups: number;
  active_users: number;
  avg_reply_ms: number;
  replies_measured: number;
  app_error_logs: number;
  usage: LLMUsageSummary;
}

export interface StatsOverviewPreviousSummary {
  since: string;
  until: string;
  messages: number;
  handled: number;
  errors: number;
  avg_reply_ms: number;
  replies_measured: number;
  recorded_calls: number;
  failed_calls: number;
  total_tokens: number;
  app_error_logs: number;
}

export interface StatsGroupItem {
  profile_id?: string;
  platform?: string;
  group_id: string;
  group_name?: string;
  messages: number;
  handled: number;
  errors: number;
  recorded_calls: number;
  failed_calls: number;
  input_tokens: number;
  output_tokens: number;
  cached_input_tokens: number;
  total_tokens: number;
}

export interface StatsErrorCategory {
  source: "event" | "llm" | "log";
  key: string;
  label: string;
  model?: string;
  purpose?: string;
  action?: string;
  count: number;
  recovered_count?: number;
  latest_at: string;
  sample?: string;
}

export interface StatsErrorItem {
  id: string;
  at: string;
  source: "event" | "llm" | "log";
  action?: string;
  outcome?: string;
  message: string;
  detail?: string;
  model?: string;
  provider?: string;
  purpose?: string;
  profile_id?: string;
  group_id?: string;
  group_name?: string;
  user_id?: string;
  message_id?: string;
  recovered?: boolean;
}

export interface StatsErrorOverview {
  event_errors: number;
  llm_failed_calls: number;
  llm_recovered_calls: number;
  app_error_logs: number;
  categories: StatsErrorCategory[];
  recent: StatsErrorItem[];
}

export interface StatsOverviewResponse {
  range: string;
  utc_offset: string;
  current: StatsOverviewWindowSummary;
  previous: StatsOverviewPreviousSummary;
  groups: StatsGroupItem[];
  errors: StatsErrorOverview;
}

export function getStatsOverview(options: {
  range?: StatsOverviewRange;
  since?: string;
  until?: string;
  profileId?: string;
} = {}): Promise<StatsOverviewResponse> {
  const params = new URLSearchParams();
  if (options.range) params.set("range", options.range);
  if (options.since) params.set("since", options.since);
  if (options.until) params.set("until", options.until);
  if (options.profileId) params.set("profile_id", options.profileId);
  const query = params.toString();
  return requestJSON<StatsOverviewResponse>(`/api/stats/overview${query ? `?${query}` : ""}`);
}

export type LatencyWindowID = "1h" | "24h" | "7d" | "30d" | "90d";

/** 一组耗时的分布；samples 为 0 时其余字段没有意义，界面显示「—」。 */
export interface LatencyDistribution {
  samples: number;
  avg_ms: number;
  p50_ms: number;
  p90_ms: number;
  p99_ms: number;
  min_ms: number;
  max_ms: number;
}

/** 一次回复的耗时。阶段字段缺省表示这一条量不到，不是 0。 */
export interface ReplyLatencySample {
  event_id: string;
  message_id?: string;
  profile_id?: string;
  kind: string;
  group_id?: string;
  completed_at: string;
  total_ms: number;
  wait_ms?: number;
  ttft_ms?: number;
  model_ms?: number;
  tool_ms?: number;
  model_calls?: number;
}

export interface ReplyLatencySummary {
  since: string;
  until: string;
  total: LatencyDistribution;
  wait: LatencyDistribution;
  ttft: LatencyDistribution;
  model: LatencyDistribution;
  tool: LatencyDistribution;
  slowest?: ReplyLatencySample[];
  fastest?: ReplyLatencySample[];
}

export interface LatencyWindow {
  id: LatencyWindowID;
  current: ReplyLatencySummary;
  /** 紧挨着的前一段等长窗口，用来看变快还是变慢。 */
  previous: ReplyLatencySummary;
}

export interface StatsLatency {
  until: string;
  windows: LatencyWindow[];
}

/**
 * 回复耗时分位数和阶段分解；profileID 为空表示全部机器人。给了 window 只算这一档：
 * 7 天档要读两周的日志，界面默认的 24 小时只需要两天，不该陪着一起等。
 */
export function getStatsLatency(profileID = "", window?: LatencyWindowID): Promise<StatsLatency> {
  const params = new URLSearchParams();
  if (profileID) params.set("profile_id", profileID);
  if (window) params.set("window", window);
  const query = params.toString();
  return requestJSON<StatsLatency>(`/api/stats/latency${query ? `?${query}` : ""}`);
}

export type ActivityWindowID = "7d" | "28d" | "84d";

export interface ActivityWindow {
  id: ActivityWindowID;
  weeks: number;
  since: string;
  total: number;
  /** cells[星期][小时]：星期从周一（0）到周日（6），小时按服务器本地时间。 */
  cells: number[][];
  /** 窗口里最早一条消息所在的 15 分钟；比 since 晚一大截说明实例还没跑满这个窗口。 */
  first_event_at?: string;
}

export interface ActivityDay {
  /** 服务器本地日期，YYYY-MM-DD。 */
  date: string;
  count: number;
}

export interface StatsActivity {
  until: string;
  /** 服务器本地的今天，YYYY-MM-DD。 */
  today: string;
  /** 钟点和日期所用的服务器时区，形如 +08:00。 */
  utc_offset: string;
  windows: ActivityWindow[];
  /** 近一年里有消息的日子，按日期升序；没列出的过去日子就是没有消息。 */
  days: ActivityDay[];
  /** 近一年里有模型 Token 消耗的日子（count 为当日总 Token）。 */
  token_days?: ActivityDay[];
}

/** 收到的消息按「星期几 × 几点」的分布和近一年按天的数量；profileID、groupID 为空表示不筛选。 */
export function getStatsActivity(profileID = "", groupID = ""): Promise<StatsActivity> {
  const params = new URLSearchParams();
  if (profileID) params.set("profile_id", profileID);
  if (groupID) params.set("group_id", groupID);
  const query = params.toString();
  return requestJSON<StatsActivity>(`/api/stats/activity${query ? `?${query}` : ""}`);
}

export type AssistantEventRange = "today" | "1h" | "12h" | "24h" | "7d" | "30d" | "90d" | "365d" | "custom" | "all";
export type AssistantEventResultFilter = "all" | "replied" | "not_replied" | "processing" | "pending" | "error" | "notice";

export interface AssistantEventImage {
  index: number;
  summary?: string;
  unavailable?: boolean;
}

export interface AssistantEventMemory {
  id?: string;
  kind?: string;
  topic?: string;
  entity?: string;
  content: string;
  source_type?: string;
  scope_key?: string;
  source_group_id?: string;
  source_message_id?: string;
  visibility?: string;
  sensitive?: boolean;
  confidence?: number;
  importance?: number;
  retrieval_score?: number;
  retrieval_reason?: string;
}

export interface AssistantEventTemporaryMemory {
  id?: string;
  kind: "session_thread" | "private_thread_state" | string;
  scope?: "user" | "session" | string;
  task_kind?: string;
  topic?: string;
  content: unknown;
  version?: number;
  expires_at?: string;
  source_message_id?: string;
}

export interface AssistantEventPurposeUsage {
  purpose: string;
  calls: number;
  input_tokens: number;
  cached_input_tokens: number;
  total_tokens?: number;
}

export interface AssistantEventDetail extends BotEvent {
  id: string;
  external_group_id?: string;
  external_user_id?: string;
  sender_name?: string;
  sender_role?: string;
  /** 发言者当时的群等级；回复门槛按等级卡人，排查时要能直接看到。 */
  sender_level?: number;
  sender_level_label?: string;
  sub_type?: string;
  original_time?: string;
  /** 平台已编辑这条消息；事件时间仍是原始发送时间。 */
  edited?: boolean;
  /** 平台提供的最近编辑时间。 */
  edit_time?: string;
  operator_id?: string;
  operator_name?: string;
  operator_role?: string;
  status: string;
  outcome?: string;
  llm_calls?: number;
  /** Agent 实际执行的工具次数；一条消息跑过几轮（比如重试）就加总。 */
  tool_calls?: number;
  input_tokens?: number;
  output_tokens?: number;
  total_tokens?: number;
  cached_input_tokens?: number;
  /** 算缓存命中率用的输入和命中：剔除发送前审核和回复触发判断。旧版后端没有这两项。 */
  cache_rate_input_tokens?: number;
  cache_rate_cached_input_tokens?: number;
  /** 这条消息所有模型调用的墙钟耗时之和；和 duration_ms（整条消息的处理耗时）不同。 */
  llm_duration_ms?: number;
  /** 输出 token 速率，由 output_tokens 和 llm_duration_ms 算出。 */
  output_tokens_per_second?: number;
  /** 首 token 时延均值；只有流式跑通的调用才有样本。 */
  avg_ttft_ms?: number;
  ttft_calls?: number;
  /** 主回复实际用到的模型，按首次调用排序；带图的一轮可能先走视觉模型。 */
  /** 上游没报用量的调用数；不为 0 时这条的 token 数偏少。 */
  usage_missing_calls?: number;
  reply_models?: string[];
  /** 这条消息所有模型调用按模型汇总的次数，路由、审核、记忆抽取都算。 */
  models?: AssistantEventModelUsage[];
  /** 这条消息的模型调用按用途汇总的次数、输入和缓存命中。旧版后端没有。 */
  purposes?: AssistantEventPurposeUsage[];
  decision: "replied" | "not_replied" | "pending" | "error" | string;
  reason: string;
  delivery_stage?: "generated" | "send_attempted" | "acknowledged" | "echo_persisted" | "echo_missing" | "failed" | string;
  outbound_message_id?: string;
  reply_generated_at?: string;
  send_attempted_at?: string;
  send_acked_at?: string;
  self_echo_at?: string;
  delivery_error?: string;
  images?: AssistantEventImage[];
  /** 实际进入本轮模型上下文的长期记忆；仅管理员事件接口返回。 */
  memories?: AssistantEventMemory[];
  /** 实际进入本轮模型上下文的短期会话状态；仅管理员事件接口返回。 */
  temporary_memories?: AssistantEventTemporaryMemory[];
  /** 发送者头像地址；只有 QQ 系给得出，其余平台为空，界面退回首字母占位。 */
  sender_avatar_url?: string;
  /** 这条消息触发的后台子任务。图片是任务跑完后异步发出去的。 */
  subtasks?: AssistantEventSubtask[];
  /** 这一轮实际发出去的内容概览。reply 只是文本，说不出还发了卡片和媒体。 */
  delivery?: AssistantEventDelivery;
  /** 这一轮发出去的消息后来被撤回的记录；撤回通知那一行据此合进原回复。 */
  recalls?: AssistantEventRecall[];
  /** 这条消息引用的原消息；正文里不再夹「[回复 某人：原话]」，单独画成引用块。 */
  quote?: AssistantEventQuote;
}

export interface AssistantEventQuote {
  message_id?: string;
  user_id?: string;
  sender_name?: string;
  /** 原话摘要；原消息没存下来时为空，只剩消息号。 */
  text?: string;
}

export interface AssistantEventRecall {
  /** 被撤回的消息号：等于事件自己的 message_id 时撤的是收到的这条消息，否则是 outbound_message_id 里的一项。 */
  message_id: string;
  at: string;
  operator_id?: string;
  operator_name?: string;
  operator_role?: string;
  /** 机器人自己撤回的，不是被别人撤。 */
  self_recall?: boolean;
}

export interface AssistantEventModelUsage {
  model: string;
  provider?: string;
  calls: number;
}

/** 一轮里发出去的一张图；来源路径不下发，按序号从 outbound-images 接口取。 */
export interface AssistantEventOutboundMedia {
  kind: string;
  label?: string;
  /** 内联图片（data URI）不落库，没法预览。 */
  inline?: boolean;
}

export interface AssistantEventDelivery {
  messages?: number;
  images?: number;
  videos?: number;
  audios?: number;
  forward_cards?: number;
  forward_nodes?: number;
  media?: AssistantEventOutboundMedia[];
}

export interface AssistantEventSubtask {
  task_id: string;
  kind: string;
  name: string;
  phase: string;
  completed?: number;
  total?: number;
  detail?: string;
  error?: string;
  started_at: string;
  updated_at: string;
  finished_at?: string;
  /** 后台 task / job 自己的 token 消耗；job 不调模型，恒为 0。 */
  tokens?: number;
  /** 后台 task 的各轮记录；job 是脚本里每次工具调用的摘要（只留最近 30 条）。 */
  progress?: string[];
}

export interface AssistantEventsResponse {
  range: AssistantEventRange;
  result: AssistantEventResultFilter;
  since?: string;
  events: AssistantEventDetail[];
  total: number;
  filtered_total: number;
  replied: number;
  not_replied: number;
  processing?: number;
  pending: number;
  errors: number;
  notices: number;
  llm_calls: number;
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  cached_input_tokens: number;
  /** 算缓存命中率用的输入和命中：剔除发送前审核和回复触发判断。旧版后端没有这两项。 */
  cache_rate_input_tokens?: number;
  cache_rate_cached_input_tokens?: number;
  llm_duration_ms: number;
  output_tokens_per_second: number;
  avg_ttft_ms: number;
  ttft_calls: number;
  /** 上游没报用量的调用数；不为 0 时 token 合计偏少。 */
  usage_missing_calls?: number;
  page: number;
  limit: number;
  has_more: boolean;
  group?: string;
  groups: AssistantEventGroup[];
  user?: string;
  query?: string;
  private_chats: AssistantEventPrivateChat[];
  context_budget?: AssistantContextBudget;
  resident_context?: AssistantResidentContext;
  recent_requests?: AssistantReplyRequestStats;
}

/** 一个群最近几轮主回复实际发给模型的请求（选了群时才有）。 */
export interface AssistantReplyRequestStats {
  since: string;
  turns: number;
  /** 这些轮里主回复调用模型的总次数，工具步骤每步一次。 */
  requests: number;
  first_input_median: number;
  first_input_max: number;
  /** 缓存占比按 token 加权，0–100。first 只看每轮第一次请求，all 含工具步骤。 */
  first_cached_percent: number;
  all_cached_percent: number;
  /** 第一次请求缓存命中不到三成的轮数。 */
  misses: number;
  models: Record<string, number>;
}

export interface AssistantEventGroup {
  group_id: string;
  external_group_id?: string;
  events: number;
  group_name?: string;
  avatar_url?: string;
}

export interface AssistantEventPrivateChat {
  user_id: string;
  external_user_id?: string;
  events: number;
  user_name?: string;
  bot_profile_id?: string;
  avatar_url?: string;
}

/** 每轮都注入、与当前消息无关的一块上下文。 */
export interface AssistantResidentContextBlock {
  key: string;
  label: string;
  tokens: number;
  /** 这块所在层的 token 配额；0 表示它不单独占一层配额。 */
  budget?: number;
  content?: string;
  note?: string;
}

export interface AssistantResidentContext {
  profile_id?: string;
  group_id?: string;
  context_window: number;
  blocks: AssistantResidentContextBlock[];
  total_tokens: number;
  note?: string;
}

export interface AssistantContextBudgetLayer {
  key: string;
  label: string;
  share_percent: number;
  ceiling: number;
  tokens: number;
  capped_by_ceiling: boolean;
}

export interface AssistantContextBudget {
  group_id?: string;
  context_window: number;
  /** 窗口没人填、用的兜底常量时为 true，不代表模型的真实上限。 */
  context_window_fallback?: boolean;
  layers: AssistantContextBudgetLayer[];
  allocated: number;
  headroom: number;
}

export function getAssistantEvents(
  range: AssistantEventRange,
  result: AssistantEventResultFilter = "all",
  page = 1,
  limit = 50,
  group = "",
  profile = "",
  user = "",
  query = "",
  mode: "full" | "list" | "summary" = "full",
  signal?: AbortSignal,
  bounds?: { since?: string; until?: string }
): Promise<AssistantEventsResponse> {
  const params = new URLSearchParams({ range, result, page: String(page), limit: String(limit) });
  params.set("mode", mode);
  if (group) params.set("group", group);
  if (user) params.set("user", user);
  if (query) params.set("q", query);
  if (profile) params.set("profile", profile);
  if (bounds?.since) params.set("since", bounds.since);
  if (bounds?.until) params.set("until", bounds.until);
  return requestJSON<AssistantEventsResponse>(`/api/assistant/events?${params.toString()}`, { signal });
}

export interface AssistantEventTraceResponse {
  memories?: AssistantEventMemory[];
  temporary_memories?: AssistantEventTemporaryMemory[];
  event_id: string;
  message_id?: string;
  steps: AppLogEntry[];
  /** steps 为空时后端给出的真实原因，例如「在调用模型之前就结束了：未被点名」。 */
  empty_reason?: string;
}

/** 表情包池里的一张表情包；同一张图在多个会话出现只列一次，字段取最近那次。 */
export interface StickerLibraryItem {
  hash: string;
  summary: string;
  /** 视觉模型写的简介；还没被搜到过的表情包没有。 */
  description?: string;
  /** 检索关键词，和简介一起由视觉模型标注；没标注过的没有。 */
  tags?: string[];
  /** 画风大类（二次元、真人、动物、文字、其他）；还没判过的没有。 */
  category?: string;
  mime?: string;
  kind: string;
  group_id?: string;
  user_id?: string;
  profile_id?: string;
  /** 出现过的会话数。 */
  sessions: number;
  last_seen: string;
  /** 机器人发过几次、最近一次什么时候。 */
  sent_count: number;
  last_sent?: string;
}

export interface StickerLibraryPage {
  items: StickerLibraryItem[];
  total: number;
}

/** 画风大类筛选里「还没判出大类」那一项的值。 */
export const stickerUncategorized = "none";

/** 表情包池的筛选条件，各条件同时生效；列表、分类栏和批量清理共用。 */
export type StickerLibraryFilter = {
  q?: string;
  /** 画风大类，stickerUncategorized 表示没判出大类的。 */
  category?: string;
  tag?: string;
  /** group:<群号>、private 或 imported（控制台导入的）。 */
  source?: string;
  /** 只看这么多天既没人发、机器人也没发过的。 */
  idle_days?: number;
  never_sent?: boolean;
  sort?: "recent" | "oldest" | "recent_used" | "idle" | "most_sent" | "least_sent";
};

export type StickerFacetCount = { value: string; count: number };

/** 分类栏：每一栏按「其他条件不变、只放开这一栏」计数。 */
export interface StickerLibraryFacets {
  categories: StickerFacetCount[];
  sources: StickerFacetCount[];
  tags: StickerFacetCount[];
}

export interface StickerCleanupResult {
  /** 涉及几张不同的图。 */
  stickers: number;
  /** 删掉几条会话记录（同一张图在多个群算多条）。 */
  removed: number;
  dry_run?: boolean;
}

function stickerLibraryParams(profile: string, filter: StickerLibraryFilter): URLSearchParams {
  const params = new URLSearchParams();
  if (profile) params.set("profile", profile);
  if (filter.q?.trim()) params.set("q", filter.q.trim());
  if (filter.category) params.set("category", filter.category);
  if (filter.tag) params.set("tag", filter.tag);
  if (filter.source) params.set("source", filter.source);
  if (filter.idle_days) params.set("idle_days", String(filter.idle_days));
  if (filter.never_sent) params.set("never_sent", "true");
  if (filter.sort && filter.sort !== "recent") params.set("sort", filter.sort);
  return params;
}

export function listStickerLibrary(profile: string, filter: StickerLibraryFilter, offset: number, limit: number): Promise<StickerLibraryPage> {
  const params = stickerLibraryParams(profile, filter);
  params.set("offset", String(offset));
  params.set("limit", String(limit));
  return requestJSON<StickerLibraryPage>(`/api/assistant/stickers?${params.toString()}`);
}

export function listStickerFacets(profile: string, filter: StickerLibraryFilter): Promise<StickerLibraryFacets> {
  const suffix = stickerLibraryParams(profile, filter).toString();
  return requestJSON<StickerLibraryFacets>(`/api/assistant/stickers/facets${suffix ? `?${suffix}` : ""}`);
}

/** 把符合筛选条件的表情包批量移出池子；dryRun 只数不删。按来源筛时只移出这个来源的记录。 */
export function cleanupStickers(profile: string, filter: StickerLibraryFilter, options: { block: boolean; dryRun: boolean }): Promise<StickerCleanupResult> {
  const params = stickerLibraryParams(profile, filter);
  if (options.block) params.set("block", "true");
  if (options.dryRun) params.set("dry_run", "true");
  return requestJSON<StickerCleanupResult>(`/api/assistant/stickers/cleanup?${params.toString()}`, { method: "POST" });
}

/** 导出按当前筛选条件打包的 zip 下载地址，原图和标注一起带走。 */
export function stickerExportURL(profile: string, filter: StickerLibraryFilter): string {
  const suffix = stickerLibraryParams(profile, filter).toString();
  return `/api/assistant/stickers/export${suffix ? `?${suffix}` : ""}`;
}

export interface StickerImportResult {
  /** 包里收下了几张不同的图。 */
  images: number;
  /** 新收进池子的条数，按「图 × 机器人」计。 */
  imported: number;
  /** 这台机器人已经导入过的。 */
  duplicate: number;
  /** 不是图片、太大或读不出来的文件。 */
  skipped: number;
  profiles: string[];
  errors?: string[];
}

/** 导入表情包 zip：Diana 导出的包连标注一起导入，别处的图片包按文件名当表情名。profile 为空时导给全部机器人。 */
export function importStickers(profile: string, file: File): Promise<StickerImportResult> {
  const params = new URLSearchParams();
  if (profile) params.set("profile", profile);
  const suffix = params.toString();
  return requestJSON<StickerImportResult>(`/api/assistant/stickers/import${suffix ? `?${suffix}` : ""}`, {
    method: "POST",
    headers: { "Content-Type": "application/octet-stream" },
    body: file
  });
}

/** 移出表情包池，之后再有人发同一张也不收录；聊天记录里的图片不受影响。 */
export function deleteSticker(hash: string, profile: string): Promise<{ removed: number }> {
  const params = new URLSearchParams();
  if (profile) params.set("profile", profile);
  const suffix = params.toString();
  return requestJSON<{ removed: number }>(`/api/assistant/stickers/${encodeURIComponent(hash)}${suffix ? `?${suffix}` : ""}`, { method: "DELETE" });
}

export function stickerImageURL(hash: string, profile: string, thumbnail = false): string {
  const params = new URLSearchParams();
  if (profile) params.set("profile", profile);
  if (thumbnail) params.set("thumbnail", "1");
  const query = params.toString();
  return `/api/assistant/stickers/${encodeURIComponent(hash)}/image${query ? `?${query}` : ""}`;
}

export function getAssistantEventTrace(eventID: string): Promise<AssistantEventTraceResponse> {
  return requestJSON<AssistantEventTraceResponse>(`/api/assistant/events/${encodeURIComponent(eventID)}/trace`);
}

/** 调试轨迹里的一步，带完整模型请求上下文；列表里超大的 request 只给了 request_omitted_bytes。 */
export async function getAssistantEventTraceStep(eventID: string, stepID: string): Promise<AppLogEntry> {
  const result = await requestJSON<{ step: AppLogEntry }>(`/api/assistant/events/${encodeURIComponent(eventID)}/trace/steps/${encodeURIComponent(stepID)}`);
  return result.step;
}

/**
 * 一条原始发言缓冲。它不是长期记忆：入库时没有模型参与，只按「至少两个字」过滤，
 * 每人只留最近 20 条。控制台按「最近发言」显示，只给排查用。
 */
export interface UserMemoryItem {
  text: string;
  source?: string;
  group_id?: string;
  message_id?: string;
  at?: string;
}

/** 人员画像里的一条：这个人住在哪、做什么、有什么生活习惯。 */
export interface UserPortraitTrait {
  field: string;
  label: string;
  value: string;
  evidence?: string;
  confidence?: number;
  /** stated 是本人明说的，inferred 是机器人据上下文推断的，manual 是当面记下的。 */
  source?: string;
  updated_at?: string;
}

/** 画像栏目表，由后端给出，前端不再自己抄一份字段到中文的映射。 */
export interface PortraitFieldSpec {
  field: string;
  label: string;
  hint: string;
  capacity: number;
}

export interface UserMemoryProfile {
	bot_profile_id?: string;
  user_id: string;
  external_user_id?: string;
  display_name?: string;
  message_count: number;
  /** 原始发言缓冲，不是长期记忆；见 UserMemoryItem。 */
  memories?: UserMemoryItem[];
  portrait?: UserPortraitTrait[];
  /** 列表接口不带正文，只带条数；详情接口带完整内容。 */
  memory_count?: number;
  /** 门控器写出来的长期记忆条数，和 memory_count 不是一回事。 */
  structured_memory_count?: number;
  portrait_count?: number;
  /** 像不像机器人：长期记忆门控顺带打的分，攒够几次才算数；主人可以手动改判。 */
  ai?: UserAIJudgment;
  last_seen_at?: string;
  updated_at?: string;
}

export type UserAIOverride = "" | "human" | "bot";

export interface UserAIJudgment {
  /** 平滑后的 AI 率，0 到 1。 */
  likelihood: number;
  reason?: string;
  observations: number;
  override?: UserAIOverride;
  /** 当前是否算作机器人；算作机器人的人不作为学说话的参照。 */
  likely: boolean;
  updated_at?: string;
}

export type MemoryLedgerStage = "window" | "dream";
export type MemoryLedgerStatus = "applied" | "noop" | "failed";

export interface MemoryLedgerParticipant {
  user_id: string;
  sender_name?: string;
}

export interface MemoryLedgerMemoryChange {
  action: "added" | "updated" | "merged" | "corrected" | "forgotten" | "public_wiki" | "summary" | "thread" | string;
  key: string;
  kind?: string;
  subject_user_id?: string;
  subject_name?: string;
  entity?: string;
  topic?: string;
  content?: string;
  previous_content?: string;
  reason?: string;
}

export interface MemoryLedgerPortraitChange {
  user_id: string;
  sender_name?: string;
  field: string;
  label: string;
  value: string;
  source?: string;
}

export interface MemoryLedgerRecord {
  id: number;
  bot_profile_id?: string;
  session: string;
  chat_kind: "group" | "private" | string;
  group_id?: string;
  stage: MemoryLedgerStage;
  manual?: boolean;
  status: MemoryLedgerStatus;
  trigger_reason?: string;
  message_count: number;
  window_start?: string;
  window_end?: string;
  participants: MemoryLedgerParticipant[];
  memory_changes: MemoryLedgerMemoryChange[];
  memory_change_count: number;
  portrait_changes: MemoryLedgerPortraitChange[];
  portrait_change_count: number;
  mood_delta?: number;
  style_updated?: boolean;
  style_preview?: string;
  model?: string;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  duration_ms: number;
  summary_note?: string;
  error?: string;
  created_at: string;
}

export interface MemoryLedgerSummary {
  total_runs: number;
  window_runs: number;
  dream_runs: number;
  applied_runs: number;
  failed_runs: number;
  memory_changes: number;
  portrait_changes: number;
  style_updates: number;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens: number;
}

export interface MemoryLedgerResponse {
  records: MemoryLedgerRecord[];
  summary: MemoryLedgerSummary;
  group_names?: Record<string, string>;
  next_before_id?: number;
}

export interface MemoryLedgerQuery {
  profile?: string;
  stage?: "" | MemoryLedgerStage;
  statuses?: MemoryLedgerStatus[];
  chat?: "" | "group" | "private";
  groupID?: string;
  person?: string;
  search?: string;
  model?: string;
  since?: number;
  manualOnly?: boolean;
  memoryChangesOnly?: boolean;
  styleUpdatedOnly?: boolean;
  beforeID?: number;
  limit?: number;
}

export function listMemoryLedger(query: MemoryLedgerQuery = {}): Promise<MemoryLedgerResponse> {
  const params = new URLSearchParams({ limit: String(query.limit ?? 40) });
  if (query.profile) params.set("profile", query.profile);
  if (query.stage) params.set("stage", query.stage);
  if (query.statuses) params.set("status", query.statuses.join(","));
  if (query.chat) params.set("chat", query.chat);
  if (query.groupID) params.set("group_id", query.groupID);
  if (query.person) params.set("person", query.person);
  if (query.search) params.set("q", query.search);
  if (query.model) params.set("model", query.model);
  if (query.since) params.set("since", String(query.since));
  if (query.manualOnly) params.set("manual", "1");
  if (query.memoryChangesOnly) params.set("memory_changes", "1");
  if (query.styleUpdatedOnly) params.set("style_updated", "1");
  if (query.beforeID) params.set("before_id", String(query.beforeID));
  return requestJSON<MemoryLedgerResponse>(`/api/assistant/ledger?${params.toString()}`);
}

export interface DreamTargetItem {
  profile_id: string;
  session?: string;
  chat_kind: "group" | "private" | string;
  group_id?: string;
  group_name?: string;
  pending_count?: number;
  last_activity_at?: string;
  last_dream_at?: string;
}

export function listDreamTargets(profile?: string): Promise<{ targets: DreamTargetItem[] }> {
  const params = new URLSearchParams();
  if (profile) params.set("profile", profile);
  const qs = params.toString();
  return requestJSON<{ targets: DreamTargetItem[] }>(`/api/assistant/ledger/dream-targets${qs ? `?${qs}` : ""}`);
}

export function runMemoryDream(payload: { profile_id?: string; group_id?: string; session?: string } = {}): Promise<{ record: MemoryLedgerRecord }> {
  return requestJSON<{ record: MemoryLedgerRecord }>("/api/assistant/ledger/dream", {
    method: "POST",
    body: JSON.stringify(payload)
  });
}

export interface AssistantUsersResponse {
  users: UserMemoryProfile[];
  total: number;
  query?: string;
  /** 后端收敛后的排序键与方向；传了不认识的值会回落到最近更新倒序。 */
  sort?: AssistantUsersSort;
  order?: AssistantUsersOrder;
  limit: number;
  offset: number;
}

export type AssistantUsersSort = "updated" | "last_seen" | "messages";
export type AssistantUsersOrder = "asc" | "desc";

/**
 * 门控器筛出来的一条长期记忆。和 UserMemoryItem 的区别是它由模型判定值不值得记、
 * 带主题和置信度、按相关性被检索进提示词。
 */
export interface UserStructuredMemory {
  scope?: string;
  target?: string;
  legacy?: boolean;
  id: string;
  subject_user_id?: string;
  subject_name?: string;
  key: string;
  kind: string;
  topic: string;
  entity?: string;
  content: string;
  evidence?: string;
  source_type: string;
  source_group_id?: string;
  source_message_id?: string;
  source_event_time?: string;
  confidence: number;
  importance: number;
  visibility: string;
  sensitive: boolean;
  expires_at?: string;
  last_verified_at?: string;
  version: number;
  status: string;
  created_at: string;
  updated_at: string;
}

export interface AssistantLinkedUserSummary {
  message_count: number;
  portrait_count: number;
  account_count: number;
}

export interface AssistantUserDetailResponse {
  profile: UserMemoryProfile;
  portrait_fields: PortraitFieldSpec[];
  structured_memories: UserStructuredMemory[];
  linked_summary?: AssistantLinkedUserSummary;
}

export function listAssistantUsers(
  query = "",
  limit = 50,
  offset = 0,
  profile = "",
  sort: AssistantUsersSort = "updated",
  order: AssistantUsersOrder = "desc"
): Promise<AssistantUsersResponse> {
  const params = new URLSearchParams({ limit: String(limit), offset: String(offset), sort, order });
  if (query) {
    params.set("q", query);
  }
  if (profile) {
    params.set("profile", profile);
  }
  return requestJSON<AssistantUsersResponse>(`/api/assistant/users?${params.toString()}`);
}

export function getAssistantUser(userID: string, profile = ""): Promise<AssistantUserDetailResponse> {
  const suffix = `?profile=${encodeURIComponent(profile)}`;
  return requestJSON<AssistantUserDetailResponse>(`/api/assistant/users/${encodeURIComponent(userID)}${suffix}`);
}

export function saveAssistantUser(profile: UserMemoryProfile, remove = false): Promise<{ ok: boolean }> {
  return requestJSON(`/api/assistant/users/${encodeURIComponent(profile.user_id)}?profile=${encodeURIComponent(profile.bot_profile_id ?? "")}`, {
    method: remove ? "DELETE" : "PUT", body: JSON.stringify({ profile })
  });
}

export interface MemoryOption { value: string; label: string }
export interface ManagedMemories {
  profile: string;
  profiles: MemoryOption[];
  personas: MemoryOption[];
  items: UserStructuredMemory[];
  more: boolean;
}

export function listManagedMemories(profile: string, scope: string, q: string, offset: number): Promise<ManagedMemories> {
  const query = new URLSearchParams({ profile, scope, q, offset: String(offset) });
  return requestJSON(`/api/assistant/memories?${query}`);
}

export function writeManagedMemory(profile: string, id: string, data?: {
  topic: string; content: string; kind: string; expires_at: string | null; scope: string; target: string;
}): Promise<{ ok: boolean }> {
  const suffix = id ? "/" + encodeURIComponent(id) : "";
  return requestJSON(`/api/assistant/memories${suffix}?profile=${encodeURIComponent(profile)}`, {
    method: data ? id ? "PUT" : "POST" : "DELETE", body: data ? JSON.stringify(data) : undefined
  });
}

export function saveAssistantUserMemory(
  userID: string, profile: string,
  data: Pick<UserStructuredMemory, "topic" | "kind" | "content" | "visibility"> & { expires_at: string | null },
  memoryID = ""
): Promise<{ ok: boolean; memory: UserStructuredMemory }> {
  const suffix = memoryID ? `/${encodeURIComponent(memoryID)}` : "";
  return requestJSON(
    `/api/assistant/users/${encodeURIComponent(userID)}/memories${suffix}?profile=${encodeURIComponent(profile)}`,
    { method: memoryID ? "PUT" : "POST", body: JSON.stringify(data) }
  );
}

/** 清空一个人的结构化长期记忆；给 memoryID 就只删那一条。profile 必须显式指定。 */
export function clearAssistantUserMemories(userID: string, profile: string, memoryID = ""): Promise<{ ok: boolean; cleared: number }> {
  const suffix = memoryID ? `/${encodeURIComponent(memoryID)}` : "";
  return requestJSON(
    `/api/assistant/users/${encodeURIComponent(userID)}/memories${suffix}?profile=${encodeURIComponent(profile)}`,
    { method: "DELETE" }
  );
}

export interface AssistantMemorySourceMessage {
  message_id?: string;
  user_id?: string;
  sender_name?: string;
  text: string;
  time?: string;
  /** 机器人自己发的。 */
  outbound?: boolean;
  /** 这条就是记忆的原消息。 */
  source?: boolean;
}

/** 一条长期记忆的来源：证据片段、原消息和前后几条聊天。 */
export interface AssistantMemorySource {
  memory_id: string;
  evidence?: string;
  source_type?: string;
  source_session?: string;
  source_group_id?: string;
  source_message_id?: string;
  /** message 找到了原消息；summary 来自会话摘要；missing 原消息已不在记录里。 */
  origin: "message" | "summary" | "missing" | string;
  note?: string;
  messages: AssistantMemorySourceMessage[];
}

export function getAssistantUserMemorySource(userID: string, profile: string, memoryID: string): Promise<AssistantMemorySource> {
  return requestJSON<AssistantMemorySource>(
    `/api/assistant/users/${encodeURIComponent(userID)}/memories/${encodeURIComponent(memoryID)}/source?profile=${encodeURIComponent(profile)}`
  );
}

/** 手动把一个人定为真人或机器人；override 留空交回自动判断。 */
export function setAssistantUserAI(userID: string, profile: string, override: UserAIOverride): Promise<{ ok: boolean; ai: UserAIJudgment }> {
  return requestJSON(`/api/assistant/users/${encodeURIComponent(userID)}/ai?profile=${encodeURIComponent(profile)}`, {
    method: "PUT", body: JSON.stringify({ override })
  });
}

/** 跨平台账号关联里的一个账号；判定只认 user_id，用户名和昵称只用于展示。 */
export interface IdentityAccount {
  person_id?: string;
  profile_id: string;
  platform: string;
  user_id: string;
  username?: string;
  display_name?: string;
  source?: string;
  created_at?: string;
}

export interface IdentityPerson {
  person_id: string;
  accounts: IdentityAccount[];
}

export function listIdentityLinks(): Promise<{ people: IdentityPerson[] }> {
  return requestJSON("/api/assistant/identity-links");
}

export function unlinkIdentityAccount(account: Pick<IdentityAccount, "profile_id" | "platform" | "user_id">): Promise<{ removed: boolean }> {
  return requestJSON("/api/assistant/identity-links/unlink", {
    method: "POST", body: JSON.stringify({ profile_id: account.profile_id, platform: account.platform, user_id: account.user_id })
  });
}

export function deleteBotGroup(groupID: string, profile = ""): Promise<{ ok: boolean }> {
  return requestJSON(`/api/assistant/groups/${encodeURIComponent(groupID)}?profile=${encodeURIComponent(profile)}`, { method: "DELETE" });
}

export interface AssistantUserNamesResponse {
  /** 只包含查到昵称的号；查不到的号不会出现在这里。 */
  names: Record<string, string>;
  /** 可选的外部平台用户标识（如桥接端提供的原始账号 ID）。 */
  external_ids?: Record<string, string>;
}

/** 把用户 ID 换成昵称，供各处「填个 QQ 号」的输入框回显。 */
export function fetchAssistantUserNames(userIDs: string[], profile = ""): Promise<AssistantUserNamesResponse> {
  const params = new URLSearchParams({ ids: userIDs.join(",") });
  if (profile) {
    params.set("profile", profile);
  }
  return requestJSON<AssistantUserNamesResponse>(`/api/assistant/user-names?${params.toString()}`);
}

/** QQ 官方机器人绑定主人：主人把 command 发给机器人，验证码对上就把发送者的 openid 存成主人。 */
/** QQ 官方机器人用聊天里拿到的验证码绑定主人，返回绑上的 openid。 */
export function bindOwnerByCode(profile: string, code: string): Promise<{ owner_id: string }> {
  return requestJSON<{ owner_id: string }>(`/api/assistant/owner-bind?${new URLSearchParams({ profile }).toString()}`, {
    method: "POST",
    body: JSON.stringify({ code }),
  });
}

/** QQ 官方机器人的入群自动审批策略，字段照开放平台原样。 */
export interface QQJoinStrategy {
  strategy_id: string;
  group_openids?: string[];
  group_ids?: string[];
  whitelist_user_count?: number;
  is_enable?: "on" | "off";
  expire_at?: string;
  created_at?: string;
  updated_at?: string;
  remark?: string;
}

export type QQJoinStrategyOp = "list" | "create" | "update" | "delete" | "execute" | "whitelist";

/** 管理入群自动审批策略：一个入口按 op 分派，body 字段名照平台文档。 */
export function qqJoinStrategy<T = Record<string, unknown>>(profile: string, op: QQJoinStrategyOp, strategyID = "", body?: Record<string, unknown>): Promise<T> {
  return requestJSON<T>(`/api/assistant/qq-join-strategy?${new URLSearchParams({ profile }).toString()}`, {
    method: "POST",
    body: JSON.stringify({ op, strategy_id: strategyID, body }),
  });
}

/** 人设库里的一份人设，正文就是一份 SOUL.md。builtin 的是编译在程序里的内置人设，只读。 */
export interface Persona {
  id: string;
  name: string;
  system_prompt?: string;
  builtin?: boolean;
  updated_at?: string;
}

export interface PersonaListResponse {
  personas: Persona[];
  limit: number;
}

export function listPersonas(): Promise<PersonaListResponse> {
  return requestJSON<PersonaListResponse>("/api/assistant/personas");
}

export interface PersonaSaveResponse {
  persona: Persona;
  personas: Persona[];
}

/** 带 id 是改，不带是新增。返回落库后的那一份和整库。 */
export function savePersona(persona: Persona | Omit<Persona, "id">): Promise<PersonaSaveResponse> {
  return requestJSON<PersonaSaveResponse>("/api/assistant/personas", {
    method: "POST",
    body: JSON.stringify({ persona })
  });
}

/** 回复口吻库里的具名模板。builtin 项编译在后端里，只读。 */
export interface ReplyTonePreset {
  id: string;
  name: string;
  text: string;
  builtin?: boolean;
  updated_at?: string;
}

export interface ReplyToneListResponse {
  presets: ReplyTonePreset[];
  limit: number;
}

export function listReplyTones(): Promise<ReplyToneListResponse> {
  return requestJSON<ReplyToneListResponse>("/api/assistant/reply-tones");
}

export function saveReplyTone(preset: ReplyTonePreset | Omit<ReplyTonePreset, "id">): Promise<{ preset: ReplyTonePreset; presets: ReplyTonePreset[] }> {
  return requestJSON("/api/assistant/reply-tones", { method: "POST", body: JSON.stringify({ preset }) });
}

export function deleteReplyTone(id: string): Promise<{ presets: ReplyTonePreset[] }> {
  return requestJSON("/api/assistant/reply-tones/delete", { method: "POST", body: JSON.stringify({ id }) });
}

export interface PersonaImportResult {
  personas: Persona[];
  imported: number;
  skipped: number;
  renamed: number;
  dropped: number;
  /** 旧文件中无法识别的表达风格；忽略该字段并保留人设正文。 */
  unknown_styles?: string[];
}

/** 动态页里的一张配图。字节不随列表返回，用 feedImageURL 按 ID 取。 */
export interface FeedImage {
  id: string;
  mime: string;
  width?: number;
  height?: number;
  bytes: number;
  position: number;
}

export type FeedKind = "post" | "diary";

/** author_kind：bot 是机器人自己，admin 是控制台里的主人。 */
export interface FeedComment {
  id: string;
  post_id: string;
  /** 回复所在串的顶层评论；顶层评论为空。 */
  parent_id?: string;
  reply_to_id?: string;
  reply_to_author?: "bot" | "admin";
  author_kind: "bot" | "admin";
  content: string;
  created_at: string;
}

/** 机器人自己发的一条动态或日记。发帖只有机器人能做，控制台只看和删。 */
export interface FeedPost {
  id: string;
  profile_id?: string;
  kind: FeedKind;
  title?: string;
  content: string;
  images: FeedImage[];
  comments: FeedComment[];
  like_count: number;
  liked_by_bot: boolean;
  liked_by_admin: boolean;
  source_user_id?: string;
  created_at: string;
}

export interface FeedListResult {
  posts: FeedPost[];
  /** 非空表示还有更早的，原样作为下一页的 before 传回去。 */
  next_before?: string;
}

export function listFeed(profile: string, kind: FeedKind | "" = "", before = ""): Promise<FeedListResult> {
  const params = new URLSearchParams();
  if (profile) params.set("profile", profile);
  if (kind) params.set("kind", kind);
  if (before) params.set("before", before);
  const search = params.toString();
  return requestJSON<FeedListResult>(`/api/assistant/feed${search ? `?${search}` : ""}`);
}

export function deleteFeedPost(id: string): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>(`/api/assistant/feed/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export interface FeedCommentResult {
  comment: FeedComment;
  /** 机器人开了自动回复：后台正在写回复，前端该去轮询新评论。 */
  reply_pending: boolean;
}

export interface FeedLikes {
  like_count: number;
  liked_by_bot: boolean;
  liked_by_admin: boolean;
}

export function likeFeedPost(postID: string, liked: boolean): Promise<FeedLikes> {
  return requestJSON<FeedLikes>(`/api/assistant/feed/${encodeURIComponent(postID)}/like`, {
    method: "POST",
    body: JSON.stringify({ liked })
  });
}

export function addFeedComment(postID: string, content: string, replyTo = ""): Promise<FeedCommentResult> {
  return requestJSON<FeedCommentResult>(`/api/assistant/feed/${encodeURIComponent(postID)}/comments`, {
    method: "POST",
    body: JSON.stringify({ content, reply_to: replyTo || undefined })
  });
}

export function deleteFeedComment(postID: string, commentID: string): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>(
    `/api/assistant/feed/${encodeURIComponent(postID)}/comments/${encodeURIComponent(commentID)}`,
    { method: "DELETE" }
  );
}

export function feedImageURL(id: string): string {
  return `/api/assistant/feed/images/${encodeURIComponent(id)}`;
}

/** 导入一份 SOUL.md：名字取第一行一级标题，没有标题用文件名。 */
export function importPersonaSource(source: string, filename: string): Promise<PersonaImportResult> {
  return requestJSON<PersonaImportResult>("/api/assistant/personas/import", {
    method: "POST",
    body: JSON.stringify({ source, filename })
  });
}

export function deletePersona(id: string): Promise<{ personas: Persona[] }> {
  return requestJSON<{ personas: Persona[] }>("/api/assistant/personas/delete", {
    method: "POST",
    body: JSON.stringify({ id })
  });
}

/** 世界书的一条世界观设定。树是全局一棵，parent_id 挂父节点，空表示根。 */
export interface WorldBookNode {
  id: string;
  parent_id?: string;
  title: string;
  content?: string;
  /** 触发词：最近对话里出现任意一个就注入本条。 */
  keywords?: string[];
  /** 副触发词（AND 逻辑）：填了之后主词命中还要求任一副词在场才注入。 */
  secondary_keywords?: string[];
  /** 常驻：每轮都注入，不看触发词。 */
  always_on?: boolean;
  /** 关掉后整个子树都不注入；缺省启用。 */
  enabled?: boolean;
  updated_at?: string;
}

export interface WorldBookListResponse {
  nodes: WorldBookNode[];
  limit: number;
}

export function listWorldBook(): Promise<WorldBookListResponse> {
  return requestJSON<WorldBookListResponse>("/api/assistant/world-book");
}

/** 带 id 是改，不带是新增。返回落库后的那一份和整棵树。 */
export function saveWorldBookNode(node: WorldBookNode | Omit<WorldBookNode, "id">): Promise<{ node: WorldBookNode; nodes: WorldBookNode[] }> {
  return requestJSON<{ node: WorldBookNode; nodes: WorldBookNode[] }>("/api/assistant/world-book", {
    method: "POST",
    body: JSON.stringify({ node })
  });
}

/** 删掉一个节点，它的子节点会接到它的父节点上。 */
export function deleteWorldBookNode(id: string): Promise<{ nodes: WorldBookNode[] }> {
  return requestJSON<{ nodes: WorldBookNode[] }>("/api/assistant/world-book/delete", {
    method: "POST",
    body: JSON.stringify({ id })
  });
}

export interface WorldBookImportResult {
  nodes: WorldBookNode[];
  imported: number;
  dropped: number;
}

/** 导出文件的格式。version 现在不参与判断，只为将来能认出旧文件。 */
export const WORLD_BOOK_EXPORT_VERSION = 1;

export function importWorldBook(nodes: WorldBookNode[]): Promise<WorldBookImportResult> {
  return requestJSON<WorldBookImportResult>("/api/assistant/world-book/import", {
    method: "POST",
    body: JSON.stringify({ version: WORLD_BOOK_EXPORT_VERSION, nodes })
  });
}

/** 导入 SillyTavern 世界书/角色卡 character_book 的原始 entries；转换在后端做，规则只维护一份。 */
export function importWorldBookSillyTavern(entries: unknown): Promise<WorldBookImportResult> {
  return requestJSON<WorldBookImportResult>("/api/assistant/world-book/import", {
    method: "POST",
    body: JSON.stringify({ entries })
  });
}

export interface CharacterCardImportResult {
  /** 导入后的那套人设；同名同内容被跳过时为空。 */
  persona?: Persona;
  personas: Persona[];
  skipped: number;
  renamed: number;
  book_name?: string;
  book_imported: number;
  book_dropped: number;
  nodes?: WorldBookNode[];
}

/** 导入 SillyTavern 角色卡（JSON 或 PNG 内嵌卡的原始字节，base64 递交）：人设进人设库，内嵌世界书并进世界书。 */
export function importCharacterCard(cardBase64: string): Promise<CharacterCardImportResult> {
  return requestJSON<CharacterCardImportResult>("/api/assistant/personas/import-card", {
    method: "POST",
    body: JSON.stringify({ card_base64: cardBase64 })
  });
}

/** 笔记类型。后端给出全量清单，前端不自己维护一份。 */
export type NotebookKind = "term" | "fact" | "preference" | "event" | "todo" | "person";

export interface NotebookKindOption {
  value: NotebookKind;
  label: string;
}

export interface NotebookRevision {
  version: number;
  kind?: NotebookKind;
  meaning?: string;
  example?: string;
  aliases?: string[];
  note?: string;
  editor_user_id?: string;
  editor_name?: string;
  recorded_at: string;
}

export interface NotebookEntry {
  id: string;
  scope_key: string;
  kind: NotebookKind;
  /** 标题：词条是那个词本身，其余类型是一句概括。 */
  term: string;
  aliases?: string[];
  meaning: string;
  example?: string;
  note?: string;
  author_user_id?: string;
  author_name?: string;
  editor_user_id?: string;
  editor_name?: string;
  usage_count: number;
  last_used_at?: string;
  version: number;
  status: "active" | "deleted";
  created_at: string;
  updated_at: string;
  /** 只有详情接口带修订记录。 */
  revisions?: NotebookRevision[];
}

export interface NotebookScopeSummary {
  scope_key: string;
  active_count: number;
  deleted_count: number;
  updated_at: string;
}

export interface NotebookListResponse {
  scopes: NotebookScopeSummary[];
  scope: string;
  entries: NotebookEntry[];
  query?: string;
  kinds: NotebookKindOption[];
  kind?: string;
}

export interface NotebookEntryInput {
  scope: string;
  kind?: NotebookKind;
  term: string;
  aliases?: string[];
  meaning?: string;
  example?: string;
  note?: string;
}

export function listNotebook(
  scope = "",
  query = "",
  includeDeleted = false,
  botProfileID = "",
  kind = ""
): Promise<NotebookListResponse> {
  const params = new URLSearchParams();
  if (scope) {
    params.set("scope", scope);
  }
  if (kind) {
    params.set("kind", kind);
  }
  if (query) {
    params.set("q", query);
  }
  if (includeDeleted) {
    params.set("include_deleted", "true");
  }
  if (botProfileID) {
    params.set("profile", botProfileID);
  }
  const search = params.toString();
  return requestJSON<NotebookListResponse>(`/api/assistant/notebook${search ? `?${search}` : ""}`);
}

export function getNotebookEntry(scope: string, term: string): Promise<NotebookEntry> {
  const params = new URLSearchParams({ scope, term });
  return requestJSON<NotebookEntry>(`/api/assistant/notebook/entry?${params.toString()}`);
}

export function saveNotebookEntry(input: NotebookEntryInput): Promise<NotebookEntry> {
  return requestJSON<NotebookEntry>("/api/assistant/notebook", {
    method: "POST",
    body: JSON.stringify(input)
  });
}

export function deleteNotebookEntry(scope: string, term: string, note = ""): Promise<NotebookEntry> {
  return requestJSON<NotebookEntry>("/api/assistant/notebook/delete", {
    method: "POST",
    body: JSON.stringify({ scope, term, note })
  });
}

export function restoreNotebookEntry(scope: string, term: string): Promise<NotebookEntry> {
  return requestJSON<NotebookEntry>("/api/assistant/notebook/restore", {
    method: "POST",
    body: JSON.stringify({ scope, term })
  });
}

export type AssistantTaskKind = "reminder" | "event_trigger" | "schedule" | "repository_watch" | "rss_watch";
// 空数组表示「全部种类都要」——后端也是这么存的，别把空当成「一条都不要」。
export type RepositoryWatchPullEvent = "opened" | "updated" | "closed" | "merged";
export type RepositoryWatchIssueEvent = "opened" | "updated" | "closed" | "reopened";
export type RepositoryWatchReleaseKind = "stable" | "prerelease";
export type AssistantTaskStatus = "active" | "retrying" | "paused" | "used" | "cancelled" | "expired";

export interface AssistantTask {
  id: string;
  kind: AssistantTaskKind;
  platform?: string;
  profile_id?: string;
  owner_id: string;
  group_id?: string;
  user_id?: string;
  notification_enabled?: boolean;
  notification_targets?: RepositoryWatchTarget[];
  message: string;
  // 一次性提醒到点会实际执行 message 里的事（可以调工具），而不是原样念出来。
  run_query?: boolean;
  status: AssistantTaskStatus;
  trigger_at: string;
  interval_seconds?: number;
  // 按日历月重复的周期订阅（每月、每年）才有；这时 interval_seconds 只是折算值。
  interval_months?: number;
  // 按月订阅的日期规则说明，例如「每月最后一天」「每月第 1 个周一」。
  schedule_rule?: string;
  last_run_at?: string;
  cancelled_at?: string;
  last_error?: string;
  consecutive_failures?: number;
  pending_delivery?: boolean;
  pending_since?: string;
  // 周期查询的前置检查命令：到点先在工作区容器里跑，退出 0 才叫模型，1 跳过本轮。
  check_command?: string;
  // 周期查询因鉴权失败告警后自动暂停的时间和原因；恢复后清空。
  paused_at?: string;
  pause_reason?: string;
  repository?: string;
  repository_branch?: string;
  /** 推送里对仓库的称呼，代替 owner/repo。 */
  repository_display_name?: string;
  /** 打码模式：空为自动（私有仓库打码），always 总是打码，never 不打码。 */
  repository_mask?: "" | "always" | "never";
  /** 仓库是否私有；还没查到时没有这一项。 */
  repository_private?: boolean;
  /** 推送实际会不会打码。 */
  repository_masked?: boolean;
  watch_commits?: boolean;
  watch_pull_requests?: boolean;
  watch_pull_request_events?: RepositoryWatchPullEvent[];
  watch_issue_events?: RepositoryWatchIssueEvent[];
  watch_issues?: boolean;
  watch_releases?: boolean;
  watch_release_kinds?: RepositoryWatchReleaseKind[];
  blocked_users?: string[];
  watch_stars?: boolean;
  star_notify_mode?: "growth" | "milestone";
  star_notify_threshold?: number;
  star_notify_milestones?: number[];
  last_commit_sha?: string;
  last_pull_request_cursor?: string;
  last_issue_cursor?: string;
  last_release_tag?: string;
  last_star_count?: number;
  last_notified_star_count?: number;
  feed_url?: string;
  feed_source?: "rss" | "twitter" | "bilibili_dynamic" | "bilibili_live" | "bilibili_bangumi";
  feed_handle?: string;
  feed_sources?: RSSWatchSource[];
  feed_judge_prompt?: string;
  feed_rule_mode?: string;
  feed_delivery?: RSSDelivery;
  feed_topic_pool_size?: number;
  feed_media_mode?: string;
  feed_reply_prompt?: string;
  feed_reply_mode?: string;
  feed_judge_model_id?: string;
  feed_translation_model_id?: string;
  feed_media_failure?: string;
  last_feed_item_id?: string;
  last_feed_published_at?: string;
  // 只在事件触发任务上有值。
  trigger?: string;
  trigger_action?: "message" | "agent";
  trigger_repeat?: boolean;
  trigger_fire_count?: number;
  trigger_expires_at?: string;
  created_at: string;
  consumes_quota: boolean;
}

export interface RepositoryWatchTarget {
  profile_id?: string;
  platform?: string;
  destination: "private" | "group";
  group_id?: string;
  user_id?: string;
}

export interface AssistantTasksResponse {
  items: AssistantTask[];
}

export interface RepositoryWatchInput {
  repository: string;
  branch?: string;
  repository_display_name?: string;
  repository_mask?: "auto" | "always" | "never";
  interval_seconds: number;
  watch_commits: boolean;
  watch_pull_requests: boolean;
  watch_pull_request_events?: RepositoryWatchPullEvent[];
  watch_issue_events?: RepositoryWatchIssueEvent[];
  watch_issues: boolean;
  watch_releases: boolean;
  watch_release_kinds?: RepositoryWatchReleaseKind[];
  blocked_users?: string[];
  watch_stars: boolean;
  star_notify_mode?: "growth" | "milestone";
  star_notify_threshold?: number;
  star_notify_milestones?: number[];
  profile_id?: string;
  destination?: "private" | "group";
  group_id?: string;
  user_id?: string;
  notification_enabled?: boolean;
  notification_targets?: RepositoryWatchTarget[];
}

// 一条订阅可以盯多个来源，它们共用同一套判断规则。
export interface RSSWatchSource {
  feed_url: string;
  source?: "rss" | "twitter" | "bilibili_dynamic" | "bilibili_live" | "bilibili_bangumi";
  handle?: string;
  name?: string;
}

export interface RSSWatchInput {
  notification_targets?: RepositoryWatchTarget[];
  feed_url?: string;
  twitter_handle?: string;
  feed_urls?: string[];
  twitter_handles?: string[];
  rule_mode?: string;
  media_mode?: string;
  reply_prompt?: string;
  reply_mode?: string;
  judge_model_id?: string;
  translation_model_id?: string;
  media_failure?: string;
  judge_prompt: string;
  /** push 直接推送（默认）；pool 存进话题池，群里冷场主动开口时再提。 */
  delivery?: RSSDelivery;
  interval_seconds: number;
  profile_id?: string;
  destination?: "private" | "group";
  group_id?: string;
  user_id?: string;
}

export function getAssistantTasks(): Promise<AssistantTasksResponse> {
  return requestJSON<AssistantTasksResponse>("/api/assistant/tasks");
}

export function createRepositoryWatch(input: RepositoryWatchInput): Promise<AssistantTask> {
  return requestJSON<AssistantTask>("/api/assistant/tasks/repository-watches", {
    method: "POST",
    body: JSON.stringify(input)
  });
}

export function updateRepositoryWatch(id: string, input: RepositoryWatchInput): Promise<AssistantTask> {
  return requestJSON<AssistantTask>(`/api/assistant/tasks/repository-watches/${encodeURIComponent(id)}`, {
    method: "PUT",
    body: JSON.stringify(input)
  });
}

export function cancelRepositoryWatch(id: string): Promise<AssistantTask> {
  return requestJSON<AssistantTask>(`/api/assistant/tasks/repository-watches/${encodeURIComponent(id)}/cancel`, { method: "POST" });
}

export function runRepositoryWatch(id: string): Promise<AssistantTask> {
  return requestJSON<AssistantTask>(`/api/assistant/tasks/repository-watches/${encodeURIComponent(id)}/run`, { method: "POST" });
}

export function deleteRepositoryWatch(id: string): Promise<void> {
  return requestJSON<void>(`/api/assistant/tasks/repository-watches/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export type RSSDelivery = "push" | "pool";

export function createRSSWatch(input: RSSWatchInput): Promise<AssistantTask> {
  return requestJSON<AssistantTask>("/api/assistant/tasks/rss-watches", { method: "POST", body: JSON.stringify(input) });
}

export function updateRSSWatch(id: string, input: Partial<Pick<RSSWatchInput, "feed_url" | "twitter_handle" | "feed_urls" | "twitter_handles" | "judge_prompt" | "rule_mode" | "delivery" | "media_mode" | "reply_prompt" | "reply_mode" | "judge_model_id" | "translation_model_id" | "media_failure" | "interval_seconds">>): Promise<AssistantTask> {
  return requestJSON<AssistantTask>(`/api/assistant/tasks/rss-watches/${encodeURIComponent(id)}`, { method: "PUT", body: JSON.stringify(input) });
}

export function cancelRSSWatch(id: string): Promise<AssistantTask> {
  return requestJSON<AssistantTask>(`/api/assistant/tasks/rss-watches/${encodeURIComponent(id)}/cancel`, { method: "POST" });
}

/** 订阅表单「粘贴链接添加」的识别结果；value 是交给创建接口的写法。 */
export interface RSSWatchResolvedSource {
  kind: "twitter" | "bilibili" | "rss";
  value: string;
  source: NonNullable<RSSWatchSource["source"]>;
  handle?: string;
  feed_url: string;
  name?: string;
  recent?: string[];
}

/** 识别推特、B 站或网站链接；网页会找它声明的 RSS/Atom。只识别不保存。 */
export function resolveRSSWatchSource(input: string, profileID?: string): Promise<RSSWatchResolvedSource> {
  return requestJSON<RSSWatchResolvedSource>("/api/assistant/tasks/rss-watches/resolve", { method: "POST", body: JSON.stringify({ input, profile_id: profileID || "" }) });
}

export function deleteRSSWatch(id: string): Promise<void> {
  return requestJSON<void>(`/api/assistant/tasks/rss-watches/${encodeURIComponent(id)}`, { method: "DELETE" });
}

// 周期查询在聊天里创建，WebUI 只改前置检查命令（传空清掉）和恢复暂停的任务。
export function updateScheduleCheckCommand(id: string, checkCommand: string): Promise<AssistantTask> {
  return requestJSON<AssistantTask>(`/api/assistant/tasks/schedules/${encodeURIComponent(id)}`, { method: "PUT", body: JSON.stringify({ check_command: checkCommand }) });
}

export function resumeSchedule(id: string): Promise<AssistantTask> {
  return requestJSON<AssistantTask>(`/api/assistant/tasks/schedules/${encodeURIComponent(id)}/resume`, { method: "POST" });
}

export function cancelEventTrigger(id: string): Promise<AssistantTask> {
  return requestJSON<AssistantTask>(`/api/assistant/tasks/event-triggers/${encodeURIComponent(id)}/cancel`, { method: "POST" });
}

export function deleteEventTrigger(id: string): Promise<void> {
  return requestJSON<void>(`/api/assistant/tasks/event-triggers/${encodeURIComponent(id)}`, { method: "DELETE" });
}

export function getHealth(): Promise<HealthResponse> {
  return requestJSON<HealthResponse>("/api/health");
}

export interface GroupWordCloudWord {
  text: string;
  count: number;
}

export interface GroupWordCloud {
  group_id: string;
  since?: string;
  messages: number;
  speakers: number;
  words: GroupWordCloudWord[];
  /** dict 是词典分词；ngram 是没开词典时的启发式切法。 */
  segmenter: "dict" | "ngram";
  truncated?: boolean;
}

export interface GroupWordCloudResponse {
  range: AssistantEventRange;
  cloud: GroupWordCloud;
}

/** 设置页说明 Agent 能力用的事实。只读。 */
export interface AgentRecommendedDefaults {
  /** 这台机器能不能起工作区容器；不能时 reason 写明原因。 */
  agent_box_status?: { available: boolean; reason?: string };
  /** 安全模式关掉的能力，按类别排好；界面的说明和确认框照它生成。 */
  agent_safe_mode?: AgentSafeModeCategory[];
}

export function getAgentDefaults(): Promise<AgentRecommendedDefaults> {
  return requestJSON<AgentRecommendedDefaults>("/api/assistant/agent-defaults");
}

/** 切到安全模式前的现场情况：这台机器人还在跑的编码任务数。只读。 */
export function getAgentModeImpact(profile: string): Promise<{ running_coding_jobs: number; held_tasks?: number }> {
  return requestJSON(`/api/assistant/agent-mode/impact?profile=${encodeURIComponent(profile)}`);
}

export function getGroupWordCloud(groupID: string, range: AssistantEventRange = "7d", profile = ""): Promise<GroupWordCloudResponse> {
  const params = new URLSearchParams({ range });
  if (profile) params.set("profile", profile);
  return requestJSON<GroupWordCloudResponse>(`/api/assistant/groups/${encodeURIComponent(groupID)}/wordcloud?${params.toString()}`);
}

export function codingAgentSetup(agent: string, operation: "status" | "install" | "test" | "login-start" | "login-status" | "login-cancel"): Promise<{installed: boolean; key_configured: boolean; installable: boolean; message: string; login_url?: string; device_code?: string; login_state?: string}> {
  return requestJSON("/api/assistant/plugins/coding-agent/setup", {method: "POST", body: JSON.stringify({agent, operation})});
}

// ---------------------------------------------------------------------------
// 内置浏览器：Diana 自己那个常驻浏览器，画面和输入都走 /api/browser-box。
// ---------------------------------------------------------------------------

export interface BrowserBoxSettings {
  enabled: boolean;
  /** 有头窗口。新装时按本机条件自动选：有显示器或能起 Xvfb 就开。 */
  headful?: boolean;
  window_width?: number;
  window_height?: number;
  denied_hosts?: string[];
  executable?: string;
}

export interface BrowserBoxStatus {
  settings: BrowserBoxSettings;
  running: boolean;
  takeover: boolean;
  cdp_url?: string;
  executable?: string;
  profile_dir?: string;
  started_at?: string;
  last_error?: string;
  available: boolean;
  /** 机器人正在等主人处理的那一步（登录、扫码、验证码）。 */
  handoff?: BrowserBoxHandoff | null;
}

/** 机器人请主人亲手在内置浏览器里做的一步。 */
export interface BrowserBoxHandoff {
  id: string;
  reason: string;
  requested_at: string;
  deadline: string;
}

export interface BrowserBoxTab {
  id: string;
  title?: string;
  url?: string;
  /** 主人在画面里自己开的标签：机器人不碰，不用接管就能操作，离开画面一段时间会自动关掉。 */
  user?: boolean;
}

/** 机器人用的浏览器：Diana 内置、用户自己的 Chrome（扩展）；off 表示这一轮一个都用不上。 */
export type BrowserSource = "off" | "box" | "extension";

export interface BrowserSourceSwitch {
  enabled: boolean;
  /** 这一轮能用上：内置是找得到 Chrome，扩展是有扩展连着且没被接管。 */
  usable: boolean;
  /** 检测到了：内置是本机找得到 Chrome，扩展是有扩展连上来过。 */
  detected: boolean;
  /** 运行依赖，和插件页同一种形状；内置那边的 display 是可选项。 */
  dependencies: ResolverDependency[];
}

/** 所有 Diana 拉起的 Chromium 的进程沙箱档位：仅沙箱（默认）、自动、关闭。 */
export type BrowserSandboxMode = "sandbox" | "auto" | "off";

export interface BrowserSandboxStatus {
  mode: BrowserSandboxMode;
  /** 接下来启动的浏览器会不会带沙箱。 */
  active: boolean;
  /** 没带沙箱的原因（Termux、root、自动降级、手动关闭）。 */
  reason?: string;
}

export type GuestOuterSandbox = "seatbelt" | "bubblewrap" | "landlock" | "landlock-fs" | "none";

/** 两个开关各自独立，按 order 每一轮取第一个开着且用得上的，就是 active。 */
export interface BrowserSourceState {
  order: Exclude<BrowserSource, "off">[];
  active: BrowserSource;
  box: BrowserSourceSwitch;
  extension: BrowserSourceSwitch;
  sandbox: BrowserSandboxStatus;
  /** 群友和个人浏览器实际用上的那一层系统沙箱；none 表示只有 Chrome 自带的沙箱。 */
  guest_outer_sandbox: GuestOuterSandbox;
}

export function getBrowserSource(): Promise<BrowserSourceState> {
  return requestJSON<BrowserSourceState>("/api/browser-source");
}

export function saveBrowserSource(patch: {
  order?: Exclude<BrowserSource, "off">[];
  box_enabled?: boolean;
  extension_enabled?: boolean;
  sandbox?: BrowserSandboxMode;
}): Promise<BrowserSourceState> {
  return requestJSON<BrowserSourceState>("/api/browser-source", {
    method: "PUT",
    body: JSON.stringify(patch)
  });
}

// 内置浏览器按机器人各用一份登录态，进程相关的接口都带上 ?bot=。不带时 status
// 只回全局配置和本机能不能找到浏览器。
function browserBoxPath(path: string, botID?: string, extra?: Record<string, string>): string {
  const params = new URLSearchParams();
  if (botID) params.set("bot", botID);
  for (const [key, value] of Object.entries(extra ?? {})) params.set(key, value);
  const query = params.toString();
  return `/api/browser-box/${path}${query ? `?${query}` : ""}`;
}

export function getBrowserBoxStatus(botID?: string): Promise<BrowserBoxStatus> {
  return requestJSON<BrowserBoxStatus>(browserBoxPath("status", botID));
}

export function saveBrowserBoxSettings(
  settings: BrowserBoxSettings,
  botID?: string
): Promise<{ settings: BrowserBoxSettings; status: BrowserBoxStatus }> {
  return requestJSON<{ settings: BrowserBoxSettings; status: BrowserBoxStatus }>(browserBoxPath("settings", botID), {
    method: "PUT",
    body: JSON.stringify(settings)
  });
}

export function startBrowserBox(botID: string): Promise<{ status: BrowserBoxStatus }> {
  return requestJSON<{ status: BrowserBoxStatus }>(browserBoxPath("start", botID), { method: "POST" });
}

/** 回答机器人的交接请求：做完了（done）或做不了（failed），机器人随后接着做。 */
export function resolveBrowserBoxHandoff(botID: string, id: string, outcome: "done" | "failed"): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>(browserBoxPath("handoff", botID), {
    method: "POST",
    body: JSON.stringify({ id, outcome })
  });
}

export function setBrowserBoxTakeover(botID: string, active: boolean): Promise<{ ok: boolean; active: boolean }> {
  return requestJSON<{ ok: boolean; active: boolean }>(browserBoxPath("takeover", botID), {
    method: "POST",
    body: JSON.stringify({ active })
  });
}

export function listBrowserBoxTabs(botID: string): Promise<{ tabs: BrowserBoxTab[] }> {
  return requestJSON<{ tabs: BrowserBoxTab[] }>(browserBoxPath("tabs", botID));
}

export function openBrowserBoxTab(botID: string, url: string): Promise<{ tab: BrowserBoxTab }> {
  return requestJSON<{ tab: BrowserBoxTab }>(browserBoxPath("tabs", botID), {
    method: "POST",
    body: JSON.stringify({ url })
  });
}

export function closeBrowserBoxTab(botID: string, id: string): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>(browserBoxPath(`tabs/${encodeURIComponent(id)}`, botID), { method: "DELETE" });
}

/** 实时画面的 WebSocket 地址。页面是 https 时自动用 wss。 */
export function browserBoxLiveURL(botID: string, tabID?: string): string {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  return `${protocol}//${window.location.host}${browserBoxPath("live", botID, tabID ? { tab: tabID } : undefined)}`;
}

export interface GroupUsageSummary {
  since: string;
  until: string;
  recorded_calls: number;
  input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  cached_input_tokens: number;
  usage_missing_calls?: number;
  failed_calls?: number;
  breakdown?: LLMUsageBreakdown[];
}
export interface GroupTokenUsage {
  profile_id?: string;
  platform?: string;
  group_id: string;
  usage: GroupUsageSummary;
  purposes: Record<string, GroupUsageSummary>;
}
export interface GroupUsageReport {
  usage: GroupUsageSummary;
  groups: GroupTokenUsage[];
}
export function getGroupTokenUsage(profile: string, hours: number, bounds?: { since?: string; until?: string }): Promise<GroupUsageReport> {
  const params = new URLSearchParams({ hours: String(hours) });
  if (profile) params.set("profile", profile);
  if (bounds?.since) params.set("since", bounds.since);
  if (bounds?.until) params.set("until", bounds.until);
  return requestJSON(`/api/assistant/llm-usage?${params}`);
}

// 费用：模型调用按单价折算成钱。金额一律以微美元（1e-6 USD）整数下发，
// 换算成人民币只在显示时做，见 lib/billing.ts。
export type BillingCurrency = "USD" | "CNY";

export interface BillingPriceOverride {
  model: string;
  input: number;
  output: number;
  cache_read?: number;
  per_call?: number;
  note?: string;
}

export interface BillingSettings {
  currency: BillingCurrency;
  cny_per_usd: number;
  /** 默认倍率，乘在 models.dev 原厂价上。 */
  multiplier: number;
  /** 按供应商（配置档 ID）单独设的倍率，没列出的用默认倍率；0 表示免费渠道。 */
  provider_multipliers?: Record<string, number>;
  overrides: BillingPriceOverride[];
}

export interface BillingAmount {
  /** 统一显示的花费：按量花费 cost_micros 加套餐折算 plan_reference_micros。 */
  total_micros: number;
  /** 各分项含套餐折算，历史记录未拆分的金额只在 total_micros 里。 */
  cached_micros?: number;
  uncached_micros?: number;
  output_micros?: number;
  per_call_micros?: number;
  /** 按量计费的花费，不含套餐调用。 */
  cost_micros: number;
  calls: number;
  input_tokens: number;
  output_tokens: number;
  cached_input_tokens: number;
  unpriced_calls: number;
  /** 走包月套餐的调用，不计入 cost_micros。 */
  plan_calls: number;
  /** 套餐调用按开放平台价折算的值（微美元），计入 total_micros。 */
  plan_reference_micros: number;
  /** 套餐调用里查不到参考价、没折算进去的次数。 */
  plan_unrated_calls: number;
}

export interface BillingSlice extends BillingAmount {
  key: string;
  profile_id?: string;
  platform?: string;
  group_id?: string;
  /** 供应商名字（按供应商分时才有）。 */
  name?: string;
}

export interface BillingOverview {
  settings: BillingSettings;
  /** 统计区间，两端都含，服务器本地日期。 */
  from: string;
  to: string;
  today: BillingAmount;
  month: BillingAmount;
  window: BillingAmount;
  daily: (BillingAmount & { day: string })[];
  hourly?: (BillingAmount & { start: string; end: string })[];
  by_model: BillingSlice[];
  by_group: BillingSlice[];
  by_purpose: BillingSlice[];
  by_profile: BillingSlice[];
  /** 按答出调用的供应商分；key 为空是没记到供应商的调用。 */
  by_provider: BillingSlice[];
}

export interface BillingRate {
  source: "override" | "models.dev" | "plan-reference";
  provider?: string;
  input: number;
  output: number;
  cache_read?: number;
  per_call?: number;
  multiplier?: number;
  /** multiplier 是供应商单独设的倍率。 */
  provider_multiplier?: boolean;
  approximated_by?: string;
}

export interface BillingCatalogPrice {
  input: number;
  output: number;
  cache_read?: number;
  cache_write?: number;
  context_over_200k?: { input: number; output: number; cache_read?: number };
  /** 目录里没有原名，去掉思考档位后缀后按这个型号近似的价。 */
  approximated_by?: string;
}

/** 价格表的一行：同一模型经几个供应商调用过就拆成几行，各按该供应商的倍率定价。 */
export interface BillingPriceRow {
  model: string;
  /** 答出调用的供应商（配置档）ID 和记账时的名字；直连或没调用过时为空。 */
  provider_id?: string;
  provider_name?: string;
  calls: number;
  cost_micros: number;
  unpriced_calls: number;
  plan_calls?: number;
  /** 套餐调用按开放平台价的折算值，显示时与 cost_micros 合计。 */
  plan_reference_micros?: number;
  priced: boolean;
  /** 近 90 天有调用走了包月套餐：provider 是 models.dev 的套餐服务商，canonical 是对应的开放平台模型。 */
  plan?: { provider: string; canonical?: string };
  /** 对应开放平台模型的按量价，只作参考。 */
  reference?: BillingCatalogPrice;
  reference_provider?: string;
  rate?: BillingRate;
  catalog?: BillingCatalogPrice;
  catalog_provider?: string;
  override?: BillingPriceOverride;
}

export function getBillingSettings(): Promise<BillingSettings> {
  return requestJSON<BillingSettings>("/api/assistant/billing/settings");
}

export function saveBillingSettings(settings: BillingSettings): Promise<BillingSettings> {
  return requestJSON<BillingSettings>("/api/assistant/billing/settings", { method: "PUT", body: JSON.stringify(settings) });
}

export function getBillingOverview(range: BillingRange, profile = ""): Promise<BillingOverview> {
  const params = new URLSearchParams(range);
  if (profile) params.set("profile", profile);
  return requestJSON<BillingOverview>(`/api/assistant/billing/overview?${params}`);
}

export function getBillingPrices(model = ""): Promise<{ settings: BillingSettings; models: BillingPriceRow[] }> {
  const params = new URLSearchParams();
  if (model.trim()) params.set("model", model.trim());
  const suffix = params.size > 0 ? `?${params}` : "";
  return requestJSON(`/api/assistant/billing/prices${suffix}`);
}

export function backfillBilling(days: number): Promise<{ filled_days: number; repriced_rows: number }> {
  return requestJSON(`/api/assistant/billing/backfill?days=${days}`, { method: "POST" });
}

// 小窝：机器人自己的零花钱账本。金额一律以分为单位。
export type WalletEntryKind = "allowance" | "adjust" | "spend" | "refund";

export interface WalletEntry {
  id: string;
  kind: WalletEntryKind;
  amount_cents: number;
  balance_after_cents: number;
  reason?: string;
  actor_name?: string;
  created_at: string;
}

export interface OwnSpace {
  room?: RoomState;
  /** 小窝开没开。关着时账本照样能读，只是她用不了。 */
  enabled: boolean;
  wallet: { balance_cents: number; recent: WalletEntry[] };
}

function ownSpaceQuery(profile: string): string {
  return profile ? `?profile=${encodeURIComponent(profile)}` : "";
}

export async function getOwnSpace(profile: string): Promise<OwnSpace> {
  return requestJSON<OwnSpace>(`/api/assistant/own-space${ownSpaceQuery(profile)}`);
}

export async function recordOwnSpaceWallet(profile: string, kind: "allowance" | "adjust", amountCents: number, reason: string): Promise<OwnSpace> {
  return requestJSON<OwnSpace>(`/api/assistant/own-space/wallet${ownSpaceQuery(profile)}`, {
    method: "POST",
    body: JSON.stringify({ kind, amount_cents: amountCents, reason })
  });
}

export interface DesktopPolicy {
  enabled: boolean;
  write_enabled: boolean;
  allowed_apps?: string[];
  denied_apps?: string[];
  command_timeout_ms?: number;
  commands_per_minute?: number;
}
export interface DesktopJob {
  id: string;
  goal: string;
  status: string;
  wait_reason?: string;
  error?: string;
  budget: { steps_used: number };
}
export interface DesktopStatus {
 takeover: boolean;
 permissions?: { screen_recording: boolean; accessibility: boolean };
 /** 要在 macOS「隐私与安全性」里打开的那一项：一键安装是 Diana.app，手动部署是程序文件。非 macOS 没有。 */
 authorize?: DesktopAuthorize | null;
  policy: DesktopPolicy;
  ready: boolean;
  helper_configured: boolean;
  executor?: string;
  detail: string;
  connections: { id: string; takeover: boolean }[];
}
export interface DesktopAuthorize { name: string; path: string; bundle: boolean }
export type DesktopPermissionKind = "screen_recording" | "accessibility";
/** 让执行器触发 macOS 授权弹窗，并在运行 Diana 的那台 Mac 上打开对应的隐私设置。 */
export const requestDesktopPermission = (kind: DesktopPermissionKind) => requestJSON<{ permissions: { screen_recording: boolean; accessibility: boolean }; opened: boolean; authorize?: DesktopAuthorize | null }>("/api/desktop-control/permissions/request", { method: "POST", body: JSON.stringify({ kind }) });
/** 重启执行器：刚在系统设置里给的权限，往往要新进程才认。 */
export const reconnectDesktop = () => requestJSON<{ ready: boolean; executor: string }>("/api/desktop-control/reconnect", { method: "POST" });
export const getDesktopStatus = () => requestJSON<DesktopStatus>("/api/desktop-control/status");
export const getDesktopJobs = () => requestJSON<{jobs: DesktopJob[]}>("/api/desktop-control/jobs");
export const saveDesktopPolicy = (policy: DesktopPolicy) => requestJSON("/api/desktop-control/policy", {method: "PUT", body: JSON.stringify(policy)});
export const setDesktopTakeover = (active: boolean) => requestJSON("/api/desktop-control/takeover", {method: "POST", body: JSON.stringify({active})});
export const controlDesktopJob = (id: string, action: "pause" | "resume" | "confirm" | "cancel") => requestJSON(`/api/desktop-control/jobs/${encodeURIComponent(id)}/${action}`, {method: "POST"});

export interface GitHubUserIdentity { login: string; name?: string; }
export function lookupGitHubUser(login: string): Promise<{ user?: GitHubUserIdentity }> {
  return requestJSON(`/api/assistant/plugins/github/user?login=${encodeURIComponent(login)}`);
}

export function revealResolverCookie(key: string, signal: AbortSignal): Promise<{ value: string }> {
  return requestJSON("/api/assistant/plugins/resolver/cookie/reveal", {
    method: "POST", body: JSON.stringify({ key }), cache: "no-store", signal,
  });
}

export function readResolverCookieFile(): Promise<{ content: string; configured: boolean }> {
 return requestJSON("/api/assistant/plugins/resolver/cookie-file/read", { method: "POST", body: "{}" });
}
export function saveResolverCookieFile(content: string): Promise<{ path: string }> {
 return requestJSON("/api/assistant/plugins/resolver/cookie-file", { method: "POST", body: JSON.stringify({ content }) });
}

export function checkResolverCookieFile(content: string, format = false): Promise<{ count: number; youtube_count: number; expired_count: number; content?: string }> {
 return requestJSON("/api/assistant/plugins/resolver/cookie-file/check", { method: "POST", body: JSON.stringify({ content, format }) });
}

export function testResolverCookieLogin(content: string): Promise<{ account?: string; state: "valid" | "invalid" | "unknown"; message: string }> {
 return requestJSON("/api/assistant/plugins/resolver/cookie-file/login", { method: "POST", body: JSON.stringify({ content }) });
}

export interface TrustedLoginApp { id: string; name: string; profile_id: string; disabled: boolean; last_login_at?: string | null }
export interface TrustedLoginRecord { app_id: string; profile_id: string; platform: string; user_id: string; at: string }
export interface TrustedLoginSettings {
 enabled: boolean;
 apps: TrustedLoginApp[];
 profiles: { id: string; name: string; platform: string; available: boolean; reason: string }[];
 records: TrustedLoginRecord[] | null;
}
export const getTrustedLoginSettings = () => requestJSON<TrustedLoginSettings>('/api/auth/apps/settings');
export const setTrustedLoginEnabled = (enabled: boolean) => requestJSON('/api/auth/apps/settings', {method: 'PUT', body: JSON.stringify({enabled})});
export const saveTrustedLoginApp = (app: Pick<TrustedLoginApp,'id'|'name'|'profile_id'|'disabled'>, create: boolean) => requestJSON<{id:string;secret:string}>(`/api/auth/apps/settings/apps${create ? '' : '/' + encodeURIComponent(app.id)}`, {method:create ? 'POST' : 'PATCH',body:JSON.stringify(app)});
export const rotateTrustedLoginSecret = (id: string) => requestJSON<{id:string;secret:string}>(`/api/auth/apps/settings/apps/${encodeURIComponent(id)}/rotate`, {method:'POST',body:'{}'});

export interface ReplayMessage {
  role: "system" | "user" | "assistant";
  content: string;
}

export interface ReplayRequest {
  profile_id: string;
  model: string;
  messages: ReplayMessage[];
  temperature?: number;
  max_output_tokens?: number;
}

export interface ReplayResult {
  text: string;
  model: string;
  duration_ms: number;
  usage?: { input_tokens?: number; output_tokens?: number; total_tokens?: number };
}

export function replayModel(draft: ReplayRequest): Promise<ReplayResult> {
  return requestJSON("/api/llm/replay", { method: "POST", body: JSON.stringify(draft) });
}

export interface SimulationAction {
  display_text?: string;
  reply_id?: string;
  reaction?: string;
  action: string;
  params: {
    message?: { type: string; data: Record<string, string> }[];
    message_id?: number;
    emoji_id?: string;
  };
  result: { status: string; simulated?: boolean; data: { message_id?: number } };
}

export interface SimulationScope {
  platform: string;
  kind: "group" | "private";
  profile_id?: string;
  group_id?: string;
}

export interface SimulationContext {
  platform: string;
  name: string;
  group_applied: boolean;
  prompt: string;
  model: string;
  provider_profile_id: string;
}

export function getSimulationContext(input: SimulationScope): Promise<SimulationContext> {
  return requestJSON("/api/assistant/simulation/context", { method: "POST", body: JSON.stringify(input) });
}

export function previewChatReply(input: SimulationScope & {
  user_id: string;
  message_ids: number[];
  text: string;
  alias: string;
}): Promise<{ actions: SimulationAction[]; warnings: string[] }> {
  return requestJSON("/api/assistant/simulation", { method: "POST", body: JSON.stringify(input) });
}

/** /goal 设的目标。没做完的会重启续跑；做完的在后端保留一小时。 */
export interface AssistantGoal {
  id: string;
  goal: string;
  phase: string;
  phase_label: string;
  finished: boolean;
  round: number;
  token_budget?: number;
  tokens_used?: number;
  pending_question?: string;
  /** 每轮的记录，按轮次顺序。 */
  notes?: string[];
  /** 发起人中途补充的话。 */
  user_messages?: string[];
  result?: string;
  profile_id?: string;
  platform?: string;
  chat_type?: string;
  group_id?: string;
  user_id?: string;
  sender_name?: string;
  started_at: string;
  updated_at: string;
}

export function getAssistantGoals(): Promise<{ items: AssistantGoal[] }> {
  return requestJSON<{ items: AssistantGoal[] }>("/api/assistant/goals");
}

export function clearAssistantGoal(id: string): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>(`/api/assistant/goals/${encodeURIComponent(id)}/clear`, { method: "POST" });
}

export function editAssistantGoal(id: string, goal: string): Promise<{ ok: boolean }> {
  return requestJSON<{ ok: boolean }>(`/api/assistant/goals/${encodeURIComponent(id)}/edit`, { method: "POST", body: JSON.stringify({ goal }) });
}

/** 全部目标，含做完的，按开始时间新的在前。 */
export function getAssistantGoalHistory(limit = 100): Promise<{ items: AssistantGoal[] }> {
  return requestJSON<{ items: AssistantGoal[] }>(`/api/assistant/goals/history?limit=${limit}`);
}
