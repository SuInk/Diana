# 判断模型（Jev / OpenAI Decisions / Gemini Decisions）

意图识别问的本来就是「是不是在跟机器人说话」「这句插得自不自然」「哪一条值得回」。以前只能让对话模型把答案写成一段 JSON，程序再解析回来——上游多吐几个字符、输出被截断，整条判断就作废。TypeSafe 的 System One 模型 Jev 只回答有类型的题目并返回校准概率，不生成文本，正好对上这类用途。

## 接入

WebUI 的模型配置里，接入类型选「TypeSafe 判断模型（Jev）」，地址默认 `https://api.typesafe.ai`，模型填 `jev-latest`。它走的是 `POST /v1/systemone`，不是 OpenAI 兼容接口，也没有模型列表端点，固定版本号需要时手填。

## 只能绑判断类用途

「意图识别」是一档模型分组，底下挂着十几个用途，其中上下文压缩摘要、记忆提取与归纳、关系评估和几种发送前提示改写都要模型写字。整档绑到 Jev，这些用途会直接失败。

因此只把判断类用途单独绑过去，在模型绑定里按用途选：

- `proactive_reply_router`：要不要主动回复、是不是在跟机器人说话、闲聊适合度。
- 其余需要文本输出的用途保持绑对话模型。

绑错了不会静默降级：调用会返回「绑定的是只做判断的模型，它不生成文本」，并指出是哪个用途、该怎么改。

## 判据只有一份

对话模型读的是提示词里的评分规则，Jev 读的是逐题的 `criteria`，两边用的是同一组常量（`participationRelevanceTrue`、`participationChatInLevels` 等）。改判断口径只改一处，不会出现「同一个群换个模型就换套标准」。

闲聊分的锚点（0.00/0.10/0.30/0.50/0.70/0.90）是 Jev 的档位列表，返回的加权档位均值按锚点线性插值还原成 0~1 的分数，阈值和冷却完全不变。

## 边界

- **没有理由文本。** 日志里的 reason 由程序按「结论 + 概率」合成，够复盘用，但不会有模型写的那句话。
- **看不到图片。** Jev 只吃文本，消息里的图片在 state 里变成一条 `[图片 ×N，判断模型看不到画面]` 标记。依赖看图判断的场景仍应绑对话模型。
- **没有工具调用。** 带工具的请求会被直接拒绝。
- **多选拆成多题。** `turn_message_ids` 这种数组答案由逐条候选各问一次是非题拼出来，候选越多题目越多。

## OpenAI Decisions

WebUI 的模型配置新增渠道时，接入类型选「OpenAI Decisions 判断模型」，服务商选「OpenAI 官方」。地址填 `https://api.openai.com/v1`，模型填 `gpt-6-luna`，使用 OpenAI API Key，保存后点测试连接。同步模型只保留当前 Decisions 接口支持的 `gpt-6-luna`；模型可见不代表余额和调用权限已经验证。

在机器人模型绑定中，将需要的判断用途（例如 `proactive_reply_router`）绑定到这个渠道。聊天、摘要和其他需要生成文字的用途继续使用对话模型。无需替换现有聊天渠道，也不要把 Decisions 配成 Responses 或 Chat Completions。

适配器调用 `POST /v1/decisions`，复用现有判断题、评分映射和阈值；是非题映射为 `predicate`，单选为 `choice`，评分为 `score`。保留系统提示词，并支持用户消息中的图片。当前适配器明确拒绝工具历史、音频等未支持的输入，以及文本生成和工具调用请求。上游拒答、缺题、重复题或非法概率会报错，不当成否定答案。

请求会传递缓存分区键，统计上游返回的输入 token 和缓存命中 token。Decisions 不生成文字，性能应比较端到端判断延迟，而非输出 TPS；实际速度取决于网络、输入长度和服务端负载。

官方协议和价格见 [OpenAI Decisions 文档](https://developers.openai.com/api/docs/guides/decisions)。本地真实接口回放可用 `DIANA_LIVE_LLM=1 DIANA_TEST_DECISIONS_API_KEY=... scripts/test-serial.sh -v -run TestLiveOpenAIDecisionsParticipationRatings ./model/assistant`，覆盖点名、群友聊天、纯反应、追问和叫停场景，输出每次延迟。

## Gemini Decisions

有两种配置方式，二选一即可：

1. **直接复用现有「Google Gemini 原生」渠道**：如果已经配好 Gemini 原生渠道（如 `gemini官方`），同步模型后会列出 `gemini-decision-1`；直接在机器人模型绑定里给判断用途选用该模型即可，运行时和测试连接都会自动切到 `POST /v1beta/decisions`，无需重复填 API Key。
2. **单独新建「Gemini Decisions 判断模型」渠道**：接入类型选「Gemini Decisions 判断模型」，服务商选「Google 官方」（默认 `https://generativelanguage.googleapis.com`，模型 `gemini-decision-1`，请求头 `x-goog-api-key`）。同步模型只保留 `gemini-decision-*`，适合单独管理或走自定义代理地址。

在机器人模型绑定中，将需要的判断用途（例如 `proactive_reply_router`）绑定到 `gemini-decision-1`。聊天、摘要和其他需要生成文字的用途继续使用对话模型。

适配器调用 `POST /v1beta/decisions`，复用现有判断题、评分映射和阈值：`noul`（含 `true_description` / `false_description`）、`choice`、`score` 原样透传，整批题目共享同一份 `input` 前缀（只编码、计费一次），保留系统提示词并支持用户消息中的图片与音频。当前适配器明确拒绝工具历史、不支持的内容类型，以及文本生成和工具调用请求；上游内容拦截（`prompt_feedback.block_reason`）、缺题、多余题或非法概率会报错，不当成否定答案。

本地真实接口回放可用 `DIANA_LIVE_LLM=1 DIANA_TEST_GEMINI_API_KEY=... scripts/test-serial.sh -v -run TestLiveGeminiDecisionsParticipationRatings ./model/assistant`，覆盖点名、群友聊天、纯反应、追问和叫停场景，输出每次延迟。
