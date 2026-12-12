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

闲聊分的锚点（0.00/0.10/0.30/0.50/0.70/0.90）是 Jev 的档位列表，返回的加权档位均值按锚点线性插值还原成 0~1 的分数，阈值完全不变。

## 边界

- **没有理由文本。** 日志里的 reason 由程序按「结论 + 概率」合成，够复盘用，但不会有模型写的那句话。
- **看不到图片。** Jev 只吃文本，消息里的图片在 state 里变成一条 `[图片 ×N，判断模型看不到画面]` 标记。依赖看图判断的场景仍应绑对话模型。
- **没有工具调用。** 带工具的请求会被直接拒绝。
- **多选拆成多题。** `turn_message_ids` 这种数组答案由逐条候选各问一次是非题拼出来，候选越多题目越多。

## OpenAI Decisions 与 Gemini Decisions

这两家的判断接口不用单独建渠道。判断类用途（例如 `proactive_reply_router`）绑到的模型支持 Decisions 时，判断请求自动改走 Decisions 接口；同一个模型的聊天、摘要等请求照常走对话接口。做法参照 LiteLLM 的模型表：一个模型可以同时支持对话和 Decisions，按这次请求要什么来选接口。

| 模型 | 在哪个渠道 | 怎么认出来 | 判断请求 | 其他请求 |
|---|---|---|---|---|
| `gpt-6-luna` | OpenAI Responses / OpenAI Completions | 内置名单，按完整模型名匹配（OpenAI 的 `/v1/models` 不声明能力；`gpt-6-luna-healthcare`、`gpt-5.6-luna` 不支持） | `POST /v1/decisions` | 照常走对话接口 |
| `gemini-decision-1` | Google Gemini 原生 | 同步模型时记下 `supportedGenerationMethods`：只有 `createDecision`、没有 `generateContent` | `POST /v1beta/decisions` | 报「绑定的是只做判断的模型」 |

Gemini 渠道没同步过模型清单（旧配置、手填的模型 ID）时，退回按 `gemini-decision-` 前缀认。以后哪个 Gemini 模型同时声明了 `generateContent` 和 `createDecision`，也会自动按上表第一行的方式分流。

### 反代和中转站

中转站常把 `gpt-6-luna` 列出来，却不转发 `/v1/decisions`。上游对 Decisions 回 404、405、501，或回的不是 JSON（例如 HTML 错误页）时，这次请求当场退回文字判断（判断题写进提示词、解析 JSON），并记住这个「接口地址 + 模型」一天（只在内存里，重启后重新探测），期间直接走文字判断，过期后重新探测。输入里有 Decisions 接不了的内容（工具历史、音频等）时同样走文字判断。

`gemini-decision-1` 没有文字接口可退，反代不支持就照实报错，不会当成否定答案。限流、鉴权失败这类真实错误也照实返回，不退回。

### 适配细节

- OpenAI：是非题映射为 `predicate`，单选为 `choice`，评分为 `score`。保留系统提示词，支持用户消息中的图片。请求会传递缓存分区键，统计上游返回的输入 token 和缓存命中 token。官方协议和价格见 [OpenAI Decisions 文档](https://developers.openai.com/api/docs/guides/decisions)。
- Gemini：`noul`（含 `true_description` / `false_description`）、`choice`、`score` 原样透传，整批题目共享同一份 `input` 前缀（只编码、计费一次），保留系统提示词并支持用户消息中的图片与音频。上游内容拦截（`prompt_feedback.block_reason`）会报错。
- 两边都复用现有判断题、评分映射和阈值；上游拒答、缺题、重复题、多余题或非法概率会报错，不当成否定答案。Decisions 不生成文字，性能应比较端到端判断延迟，而非输出 TPS。

### 从旧版升级

旧版的「OpenAI Decisions 判断模型」「Gemini Decisions 判断模型」两个接入类型已经删除。升级后首次启动会把已保存的这类渠道自动改成「OpenAI Responses」和「Google Gemini 原生」，地址去掉 `/decisions` 结尾，Key、模型和绑定都不变。
