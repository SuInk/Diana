# 主聊天循环改造：去掉后台代理

**当前行为（2026-12-12）** 主聊天仍由主模型直接调用工具。每步都提供当前发言者可用的全部原生工具定义，包含完整的工具族动作和参数。按需目录只用于显式启用延迟加载的任务，详见[原生工具与延迟加载](deferred-tools.md)。下文保留当时的决策与回放记录。

历史状态（2026-12-06）：「落地顺序」第 1 步（删除 `use_tool`，主聊天改用延迟工具协议，#1795）和第 2 步（job 轮询用法、尾部「没调工具不说已设好」提醒）已实现；第 3 步的核心层取舍和 `<rules>` 工具说明挪进 description 已实现，人设换位试过后决定不做；第 4 步（调工具同一步的正文先发出去）已实现。

## 背景

#1780（全量切换极简聊天主循环）之后，主聊天模型只有 `search`、`use_tool`、`send` 三个顶层工具。凡是 `search` 族以外的动作，都要经过 `use_tool` 交给后台工具代理：代理自己再跑一轮模型，选工具、执行，然后把结果带回来。这个设计压住了工具定义的体积和前缀缓存的抖动，代价在下面这条生产记录里看得很清楚。

2026-12-05 群 1002009003，消息 `-1486961142`（嘉然代打楚河弈，trace 在 miku 的 `data/debug-traces/2026-12-05/group-1002009003/-1486961142/`）：

| 步骤 | 主模型 | 耗时 |
|---|---|---|
| 1 | `use_tool`：curl 进房 | 16.1s |
| 2 | `use_tool`：curl 查合法走法 | 12.8s |
| 3 | `use_tool`：curl 走马8进7 | 13.5s |
| 4 | 纯文本收尾：「进房成功啦…」「我走了马8进7…等对面出招」 | — |

- 整轮 89.3s，调用 10 次模型。三次 curl 本身只要几秒，时间几乎都花在后台代理那一轮模型调用上。
- `first_sent_ms = 89551`：两句话是最后一起发出的。中途 send 的能力一直都在（[runner.go](../model/agent/runner.go) 里的 all-terminate 规则），工具描述也写了 "ONLY for mid-turn updates alongside other tools"，但模型三步都只调了 `use_tool`，没有一起调 `send`。
- 这一轮以「等对面出招」结束，之后没有任何东西去查棋局。对面走完以后，除非有人再叫嘉然，这盘棋就停在那里。

#1780 之前的完整模式用的是按需加载（[deferred-tools.md](deferred-tools.md)）：系统提示里放工具目录，模型通过 `tool_search` / `tools_execute` 调用。早期模型常常先 `tool_search` 取定义再调用，多走一步；2026-11-07 起目录行带上参数签名后，大多数调用已经能直接 `tools_execute`。极简模式把这套协议换成了后台代理，反而每个动作都多了一轮完整的模型调用。

## 参考：雨夹雪怎么做

雨夹雪（`mizorewww/pi-extension-telegram-agent`，参考的是 2026-12-02 的 `8de20fc`）是 Diana 工作区容器和工具短名对齐的对象（见 [workbox.md](workbox.md)，`legacyToolAliases`）。

- **工具全部直接挂上，顺序固定。** 主模型一直带着 `send`、`search`、`tg_messages`、`bash`、`read`、`write`、`edit`、`codemode`、`job`、`task`、`cron` 等十来个工具。工具定义是缓存协议的一部分，改动就递增 `CACHE_SCHEMA_VERSION`，不按场景增减工具。
- **没有 planner。** `decider` 只判断要不要接话：一个分类模型读最近的群聊片段，输出概率。它不选工具，也不进主模型前缀。
- **系统提示的顺序是：群聊协议 → 工具规则 → 人设。** 工具规则只有几行，开头写明 schema 负责解释参数，这里只写 Telegram 相关的规则。
- **只有 `send` 会公开。** 普通 Assistant 文字和工具结果只有模型自己能看到。直接调用 `send` 结束本轮，在 codemode 脚本里调用 `send` 不结束本轮，提示词里写了「codemode 里的 send 可先报进展再继续做事」。
- **提醒写在工具里。** `job` 的描述写「启动后先用 send 告知」，`job` 和 `task` 的返回结果是 `started tN; tell the requester now`。
- **等待也不靠专门的原语。** codemode 脚本里没有定时器；job 脚本调用 `tools.bash({command: "sleep …"})`，bash 默认超时 60 秒、最长 600 秒，job 总时长 1 小时，结果以 `[job jN]` 回流唤醒主模型。`cron` 支持 `15m` 这样的相对时长，到点以 `[cron cN]` 唤醒主模型。

## 目标

1. 简单动作（一条 shell 命令、读写一个文件）不再多跑一轮后台代理模型。
2. 多步任务能在中途把已确定的进展发出去。
3. 「过一会儿再看」类的任务（等对面走棋、等构建跑完）可以交给后台，到点或有结果时唤醒主会话。
4. 人设不被工具规则冲淡：闲聊轮次的表现不比现在的极简模式差。
5. 前缀缓存稳定：同一个群里主人和群友交替说话时，工具定义和系统提示头部逐字相同。

不在本次范围：接话判断（router）、记忆召回、`search` 族内部实现。

## 设计

### 1. 工具分三层

| 层 | 工具 | 怎么暴露 |
|---|---|---|
| 核心层 | `send`、`search`（现有工具族）、`bash`、`read`、`write`、`edit`、`codemode`、`job`、`task`、`cron`（现有工具族） | 每轮都带完整定义，顺序固定 |
| 按需 | 生图、戳一戳、表情包、贴表情、群管（`platform`）、跨群发送、GitHub、记忆和笔记写入、人员画像、媒体、改配置等专项工具 | 不进 API 的 `tools` 数组，只在目录里占一行签名。单个动作用 `tools_execute` 直接调用，多步编排在 codemode 脚本里调用 `tools.<名>(...)` |
| 删除 | `use_tool`（后台工具代理） | 整套删掉，见下面的「删除 use_tool」 |

核心层这几个名字（`bash`、`read`、`write`、`edit`）是模型训练时见得最多的形式，Diana 已经通过 `legacyToolAliases` 改成了这套短名，直接沿用。

### 2. 按需调用：`tool_search` + `tools_execute`，多步用 codemode

按需层复用 [deferred-tools.md](deferred-tools.md) 里已有的延迟工具协议（[deferred_tools.go](../model/agent/deferred_tools.go)），取代后台代理。这套协议在 #1780 之前的完整模式里跑过，零额外模型调用，已经支持：

- 目录每行是 `- 名字(参数签名): 一句用途`，大多数工具看签名就能直接 `tools_execute`，不用先 `tool_search`（2026-11-07 的回放数据见 deferred-tools.md）；
- 参数不合法时不执行，把校验错误和完整契约一起交回，下一步改好直接重调；
- 领域工具族（`normalizeFamilyCall`，按族名或成员名都能调）；
- 同一步里的多个只读 `tools_execute` 并行执行（[runner_parallel.go](../model/agent/runner_parallel.go)）；
- 目录对每个发言者是同一份：公共工具写签名，主人专属和随发言者变化的列在「仅主人可用」段里（`Config.SharedTools` / `Config.OwnerTools`，见 deferred-tools.md），执行时按权限拒绝。

两条调用路径的分工：单个专项动作走 `tools_execute`，例如戳一戳、贴表情；需要循环、筛选或者多个工具串起来的任务写 codemode 脚本，codemode 里同样可以按签名调用目录里的任何工具，不用 `tool_search`。

**需要改的地方：** 现在 `PlainTextReplyMode` 下 `Runner.systemPrompt()` 直接返回空字符串（[runner.go](../model/agent/runner.go)），目录根本不会出现。要改成：`PlainTextReplyMode` 且 `r.loader != nil` 时，只输出精简的按需工具目录和一两句调用说明，不带旧的 `sendProtocol` 和那一大段规则。主聊天直接用完整注册表跑单循环，`CoreTools` 设为第 1 节的核心层（加上通话中才注册的 `hang_up`）。

### 2a. 删除 use_tool

后台代理和延迟工具协议做的是同一件事，后者少一轮模型调用，所以整套删掉，不留兼容路径：

- [chat_gateway.go](../model/assistant/chat_gateway.go) 里的 `dianaChatGatewayTool`、`prepareChatGatewayRun`、`mergeChatGatewayResponse`、`buildChatGatewayPrimaryRegistry`、`chatGatewayWorkerCoreTools`，以及 `isChatGatewayNoOpTask`、`isChatGatewayCurrentSessionTextSendTask` 这些只为 `use_tool` 存在的拦截；
- `PurposeChatGatewayWorker`（[model_binding.go](../model/assistant/model_binding.go)）和前端用量页的 `chat_gateway_worker` 标签（[llm-usage.ts](../frontend/src/lib/llm-usage.ts)）；
- 只测这些路径的测试一并删除。

要保留的东西：`use_tool` 的 `TerminalResult` 透传了 TTS 语音直发（`[CQ:record,file=...]`），删之前要确认语音工具在直连调用时也能走到同样的终止结果；`sanitizeChatGatewayHistoryMessages` 会把历史里已经不存在的工具调用压平成纯文本，历史里留着的 `use_tool` 调用同样要靠它处理。

### 3. 系统提示结构与人设

现在 `chatGatewaySystemPromptParts` 的顺序是：人设 → 名字和别名 → `<rules>`。`<rules>` 里有不少「什么时候用哪个 search」的说明，核心层工具一多，这一段一定会膨胀。

- 「什么时候用这个工具」的说明挪进各自工具的 description。`<rules>` 只留和聊天平台、回复格式有关的规则，目标是不比现在长。
- 人设段放到工具规则后面，离对话最近，和雨夹雪一致。这会改变前缀，上线时所有会话的缓存要重建一次。
- 新增工具的 description 一律写成「做什么 + 什么时候用」的一两句话，不写使用教程。

### 4. 公开输出和中途 send

- **保持纯文本直出，不改成只认 send。** 纯文本模式下，不带工具调用的那一步正文作为最终回复发出（[runner.go](../model/agent/runner.go) 中 `PlainTextReplyMode && len(resp.ToolCalls) == 0` 的分支）。
- **中途 send 有三条路径**：和其他工具在同一步一起调用 `send`；在 codemode 脚本里 `await tools.send(...)`；以及调工具同一步写的正文（`agent.Config.PlainTextSendToolCallText`，主聊天打开）。第三条原来是丢掉的，现在当作中途消息先发出去；同一步已经显式调了 `send`、或正文是 `<silent/>`/空时不发，次数和显式 `send` 共用每轮 6 条的上限。
- **为什么不靠提示词**：生产里（miku，12-05～12-06）43 个多步工具调用的主聊天轮次，41 个是工具全跑完才发第一句，一次中途 send 都没有，常常四五十秒到两分多钟没动静。而 219 个调工具的步骤里本来就有 25 个顺手写了正文（「好嘞，我去翻翻 X 上现在热闹的新闻，稍等」、下棋时「红方上马了，我走这手」），全被丢掉。k3 回放（6 条多步 trace + 2 条闲聊对照，录制的工具结果）试过三种提示：
  - 工具结果后提醒「已确定的进展可以先 send」：0 次中途 send。
  - 措辞更直接的提醒：只有 1 条 trace 用了中途 send，而且那一轮以进度话收尾，没给最终答案。
  - tail 里写「调工具时顺手写一句会先发给对方」：写正文的轮次 16 次里从 5 次到 6 次，几乎没变；有一次在 5 个步骤里各写了一句差不多的「我来翻记录」，真发出去就是刷屏。闲聊对照不受影响。
  - 所以不改提示词，只把模型本来就写的那句发出去。现有那些正文大多是「我去查一下」或已确定的结果，少数是过程话（「没搜到，我再翻翻」），发出去也说得通。

### 5. 等待：job 加 bash sleep

不新增 `sleep(ms)` 原语，照雨夹雪的做法来。

- Diana 工作区容器里的 `bash` 默认超时 60 秒、最长 600 秒（`BoxCommandDefaultTimeout` / `BoxCommandMaxTimeout`），已经和雨夹雪一致。
- job 脚本用的是和主回复相同的工具注册表（`runBackgroundJobScript` → `newReplyAgentRegistry`），工作区容器对当前发言者开放时就能调用 `bash`。job 总时长 60 分钟，最多 128 次工具调用。
- 需要改的只是 `job` 的描述：写清楚「循环查状态 → 没轮到就 `bash sleep` → 轮到了 return，return 的内容回流给主会话」这个用法。
- 等得更久、或者不想占着一个 job 名额时，用 `cron` 族的定时唤醒。现有的 `reminder` 和 `event_agent` 哪个能「到点交给主模型执行一段指令」，要在实现前核实。

下棋这个例子就变成：主会话进房、走完一步，同一步里用 send 报「等对面出招」，再起一个 job 轮询棋局；轮到我方时 job 回流，主会话走下一步。

### 6. 权限与缓存

- 核心层的工具定义对所有发言者一样，权限在执行时判断。
- 工作区容器有 `off` / `owner` / `all` 三档（`AgentBoxAccess`）。现在 `boxExposed` 不放行时，`bash` 等工具根本不挂，这样主人和群友交替说话时工具定义会不一样。两种处理方式：
  - 一直挂着 `bash` 等工具，不放行的发言者调用时返回「这里没有开放工作区」；
  - 不放行的档位整组不挂，接受这个档位下的缓存分叉。
  倾向第一种，但需要确认被拒绝的调用不会诱导模型换个说法去绕。
- 安全模式（`agentSafeMode`）下照旧不挂工作区工具。

## 风险

- **工具定义变长。** 核心层新增的六七个工具会让每个请求的前缀变长，缓存命中时成本不高，未命中时会贵一些。实现前用 `llm.EstimateToolDefinitionTokens` 算出具体数字，和现在的三工具对比。
- **人设被冲淡。** 工具多了以后，模型在闲聊时也可能想「查一查」「跑一下」。要靠回放里的闲聊样本来盯。
- **模型乱用 bash。** 群友能用 `bash` 时，可能被人诱导去做和聊天无关的重活。工作区容器本身是隔离的（见 [workbox.md](workbox.md)），但要注意资源和刷屏。
- **中途 send 刷屏。** 提醒写得太强，模型可能每一步都播报。单轮中途发送已有 6 次的上限（`maxMidTurnSendsPerRun`）。

## 验证计划

用当前生产模型 k3 做回放，注意 429 限流。对照组是 #1780 之后的极简模式。

1. **纯闲聊**：从 miku 取近期群聊里没有调用工具的轮次，看回复的人设口吻、长度、是否出现「我来查一下」之类的过程描述，以及是否无故调用工具。
2. **多步工具任务**：包括本文开头的下棋 trace，以及跑命令、读写文件、生图、戳一戳等任务。看总耗时、模型调用次数、是否中途 send，以及按需调用（`tools_execute` 和 codemode）的参数是否一次填对、`tool_search` 的比例。
3. **缓存**：同一个群里主人和群友交替说话，检查工具定义和系统提示头部是否逐字相同（扩展 `TestReplyPrefixSameForOwnerAndMember`），统计命中率。
4. **等待**：用一个假的棋局接口跑 job 轮询，确认 sleep、超时和回流都正常。

## 落地顺序

1. **删除 `use_tool`，主聊天改用延迟工具协议**：基于 `origin/main`（`9ee1e30f`）动手，按第 2、2a 节改。核心层先只放 `search`、`send`（通话中加 `hang_up`），其余工具全部进目录。这一步先拿掉后台代理那一轮模型调用，回放对比延迟和按需调用的准确率。
2. **job 描述补上轮询用法**，加上 `tell the requester now` 的结果提醒。实现时发现 `job`/`task` 启动结果里已有「先简短告诉发起人」，不用再加；`job` 挂在 `work` 族下，目录里只显示族那一行，所以轮询用法写进族定位和 `job` 的成员说明。k3 回放（「20s看一次」「怎么还没继续」两个场景）还暴露了更大的问题：模型常常一个工具不调就说「定时器挂上了」。同一句规则放进 head 的 `<rules>` 几乎没用（6 次里仍有 4 次空口答应），放进紧挨当前消息的 tail 后 6 次里 5 次真去调工具，所以这条提醒放在 tail。
3. **`codemode`、`bash`、`read`、`write`、`edit`、`job`、`task`、`cron` 进核心层**，同时把 `<rules>` 里的工具说明挪进 description、调整人设顺序。这一步按回放结果决定每个工具进核心层还是留在目录里。
   - 回放（k3，下棋 trace、「20s看一次」「怎么还没继续」、闲聊；工具结果是假的、样本小）的结论：
     - 只有 `search`/`send`（对照）：每轮输入约 9.7k token。两个等待场景里一次 job 都没开，还出现过虚构的工具结果。
     - 加 `codemode`、`bash`、`read`：多约 620 token。模型会直接调 `bash`，但仍不开 job。
     - 再加 `work` 族（`job`/`task`/`subtask`/`status`）：共多约 2.2k token。「20s看一次」3 次里 2 次真调 `work`。
     - 再加 `cron` 族：一族就约 3k token，等待场景的表现没有比上一组更好，耗时从 25–35 秒涨到 47–64 秒。
     - 闲聊回复在各组之间没有可见差别。
   - 所以核心层定为 `send`、`search`，加上 `codemode`、`read`、`bash`、`write`、`edit`、`work`（通话中再加 `hang_up`）。`cron` 留在目录里。
   - 工作区工具只在注册了、而且对谁都一样（`agent.Config.SharedTools`）时才进核心层。只有主人能用的 `write`/`edit` 留在目录的「仅主人可用」段里，这样主人和群友交替说话时工具定义前缀不变。这也回答了待定问题 1：不放行的发言者照旧不挂，靠 SharedTools 把差异挡在核心层之外。
   - 本地 OneBot 实测：算 2 的 100 次方直接走核心层的 `codemode`；「每 20 秒看一次」经目录调用 `cron` 真建了订阅才回「设好啦」；闲聊口吻不变。
   - `<rules>` 工具说明挪进 description、人设换位会改动整段缓存前缀，单独开 PR、单独回放：
     - 试过把主聊天开头改成「`<rules>` → 工具协议与目录 → 人设和名字 → 历史」，结论是不改，保持「人设 → `<rules>` → 工具目录」。理由见下面的回放。
     - `<rules>` 里「拿不准的名字、梗先 recall，看不懂的图先 image」这段路由挪进 search 族 `recall`、`image` 的成员说明，`<rules>` 只留「别猜，先查，查不到就直说」。
     - k3 回放（11 条闲聊/群聊 trace 各跑 1 次，其中 2 条报错；另挑 3 条有差异的各跑 3 次）：两边的口吻、长度没有可见差别。3 条加跑里，旧结构 9 次中有 6 次调了查询工具，新结构只有 3 次；少掉的主要是旧结构里没必要的调用（翻 tasks、跑 bash、读文件）。另外有一次私聊被问到 NASA 梗时新结构回了 `<silent/>`。样本太小，看不出是不是退步，但换位还要让所有会话重建一次缓存，收益又看不出来，所以只保留路由挪进 search 说明这一项。
     - 只改路由、顺序不变，再单独回放一次（同 3 条各跑 5 次，另 6 条闲聊各 1 次）：现状 15 次里 8 次调了查询工具，只改路由 9 次；私聊 NASA 梗那条现状自己也有 2 次回 `<silent/>`，只改路由 0 次，所以上一轮那次 `<silent/>` 是噪声，不是这项改动带来的。现状还出现过一次凭空描述一张没有的图、一次把上下文压缩说明原样吐出来；只改路由没有这类问题，但有一次在群里静默、一次多余地调了 cron。闲聊两边没有差别。结论：这项改动中性，可以上。

4. **调工具同一步的正文当中途消息发出**（第 4 节）：不加提示词，主聊天打开 `PlainTextSendToolCallText`。回放里另外看到 k3 被问域名是否注册时，有时一个工具不调就编出 RDAP/whois 结果，和这项无关，另行处理。

每一步单独开 PR，单独回放。

## 待定问题

1. 工作区容器不放行的发言者，`bash` 等工具是「挂着但执行时拒绝」还是「不挂」？（第 3 步先按「不挂」做，见落地顺序。）
2. 按需目录放在系统提示里（延迟工具协议现在的做法），还是像雨夹雪那样放进 codemode 的工具描述里？
3. 现有 `cron` 族里哪个成员能到点唤醒主模型执行指令？不能的话，要不要补一个？
