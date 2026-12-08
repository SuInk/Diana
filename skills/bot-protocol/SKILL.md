---
name: bot-protocol
description: 群资料和群管选用当前平台支持的协议工具；回复行为、入群欢迎和脱敏诊断用 Diana 的配置工具。
---

# 机器人协议

按当前事件的平台和机器人身份操作。不拿别的机器人顶替，不从昵称猜账号 ID，也不用文字假装操作已经成功。

## 平台操作

- 群资料、成员和群管走 `platform`（见 `platform` skill）：`group_info`、`member_list`、`member_info` 是读取；`mute`、`unmute`、`kick` 只有主人能用。群管理员不等于机器人主人。
- 只有在没注册 `platform` 时（非 OneBot 平台且关了平台接口），才用只读的 `group_directory` 工具，它提供 `info`、`members` 和 `member`。注意 `member_list_complete`、`member_source` 和警告信息。不要把部分结果当成完整群名单，也不要编造不支持的群管操作。
- 图片和头像比对是本地操作：用 `match_avatar` 工具；注册了 `group_directory` 的地方，改用它的 `match_avatar` 操作。不要凭图片猜身份。
- 操作被拒后，不要用 shell、直接发网络请求、换别名或换工具绕过去。

## Diana 配置

Diana 的设置和脱敏诊断用 `bot_config`。平台协议操作不会改这些设置：

- `{"operation":"get","scope":"group"}` 读当前群实际生效的行为。
- `{"operation":"update","scope":"group","desire_level":"off"}` 停止在本群主动插话。它不会关掉机器人、不会禁言平台账号，也不会停止回应明确的请求。
- `desire_level` 可选 `off`、`low`、`medium`、`high`、`max`。调到 `low` 和关掉插话是两回事。
- `relevance_level` 是「回应提问」开关：`on` 或 `off`。`chat_level` 可选 `off`、`minimal`、`low`、`medium`、`high`、`always`；四个打分档位的阈值分别是 0.90、0.70、0.50、0.30。消息是对 Diana 说的且开关打开时回复，或者冷却过后闲聊判断通过时回复。不要提交 `answerability_level` 或 `substance_level`：单独的「能否回答」关卡已经移除，旧的数值阈值也不控制这个判断。不要声称改了这个已移除的关卡。
- 闲聊分支会暂停的情况：最近 10 分钟、最多 30 条上下文里，Diana 发了至少 3 条、占全部消息至少 25%，且除她以外不止一个人在说话。`chat_level=always` 不受这个占比限制；提问分支不受影响。打分返回的 JSON 解析不了会重试一次，再失败就丢弃这条消息。只想关闭闲聊，设 `chat_level=off`；两种主动回复都关，再加 `relevance_level=off`。旧的 `desire_level=off` 也会同时关掉两条路径。
- `cooldown_seconds` 取 0 到 3600；0 表示不冷却，不是关掉插话。
- 回复有两层触发，问到「触发模式」时两层都要讲。直接触发（@、引用机器人、群触发词）一定进入回复流程；`group_settings.trigger_word_mode`（`loose`、`smart`、`strict`）只决定触发词什么时候算数。主动插话看 `proactive_mode`：`semantic` 对每条候选消息调插话打分模型，用 `relevance_level`、`chat_level` 和冷却；`rules`（规则触发，省 Token）不调这个模型，冷却过后以 `rule_chance`（0–100 百分比，默认 30）为基础概率，再按本地信号调整（聊天节奏、提问、低信息量消息、有人接着和机器人聊、两人对聊、回复疲劳；最多是基础概率的两倍，接着聊时 2.5 倍，100 表示总是）抽样；`random`（普通）也不调模型，对每条消息按固定的 `rule_chance` 抽样。`rules` 和 `random` 下 `relevance_level`、`chat_level` 和阈值都不起作用，`rule_chance=0` 时只回应直接触发。省掉的只是打分调用：生成、工具、记忆、媒体和审核照常运行。返回的 `proactive` 对象显示实际生效的模式。
- 例：`{"operation":"update","scope":"group","proactive_mode":"rules","rule_chance":10}`。`rules` 和 `random` 下，`desire_level=off` 会把 `rule_chance` 设为 0。
- 只有主人明确要改当前机器人的默认值时才用 `scope=bot`。群管理员经后端核验后只能改自己所在的当前群。
- 只提交用户要求的字段。改插话意愿时要保留其他设置和冷却。不要提交旧字段 `chat_in_enabled`、`chat_in_level` 或 `natural_interjection_enabled`。
- 保存成功后才报告成功，并以返回的 `proactive` 对象为准。它只列出当前模式实际用到的值（semantic：`relevance_level`、`chat_level`、`chat_threshold`、`cooldown_seconds`；rules/random：`rule_chance`、`cooldown_seconds`）。被问 Diana 怎么决定插话时，按这个对象解释；没有别的意愿值或 0–100 阈值可报。失败就报告错误，不要只承诺「以后安静点」，好像配置已经改了一样。

### 内置入群欢迎

- 用 `{"operation":"update","welcome_enabled":true}` 或 `false` 开关入群欢迎。在群里只改当前群的设置；`scope=bot` 改当前机器人的默认值，只有主人能用。
- 可改 `welcome_message`、`welcome_mode`（`fixed`、`template`、`llm`）、`welcome_templates`（最多 50 条，每条最多 200 字）或 `welcome_llm_cooldown_seconds`（0–86400）。0 表示用机器人或系统默认值。只提交用户要求的字段；改欢迎设置要保留插话设置。
- 「开启入群欢迎」这类请求配置的是已有的内置功能，重复请求改的也是同一个设置。不要建 `event_trigger` 任务来实现欢迎开关或改欢迎语。只有用户明确要另加一个事件任务时才用 `event_trigger`。
- 保存成功后，才按返回的实际生效 `welcome` 设置报告。

### 回复行为

- 回复发送相关的开关在 `behavior` 对象里：`reply_line_split_enabled`、`natural_reply_split_enabled`、`typing_delay_enabled`、`forward_reply_enabled`、`social_reply_enabled`、`style_filter_enabled`、`recall_reply_auto_delete_enabled` 和 `recall_reply_auto_delete_delay_seconds`、`member_commands_enabled`（机器人是否响应普通成员的命令：斜杠命令、`/bind` 和 `#diana`；关掉后静默忽略，主人和管理员不受影响）、`max_reply_chars`、`reply_max_bubbles`、控制被禁言时还运行什么的 `muted_*` 开关，以及 `random_repeat_enabled` / `random_repeat_threshold` / `random_repeat_probability` / `random_repeat_cooldown_seconds`。
- 例：「以后别按换行拆成好几条」→ `{"operation":"update","behavior":{"reply_line_split_enabled":false}}`；「复读概率调到 50%」→ `{"operation":"update","behavior":{"random_repeat_enabled":true,"random_repeat_probability":50}}`。
- 在群里改动只对这个群生效。某个键传 `null` 会清掉本群的覆盖，重新跟随机器人默认值；`scope=bot` 不接受 `null`。
- `get` 返回 `behavior.values`（实际生效值），在群里还返回 `behavior.group_overrides`（本群覆盖了哪些键）。保存成功后按这些返回值报告改动。

### 主人诊断

- `{"operation":"get","section":"all","scope":"bot"}` 读取脱敏后的机器人、运行时、LLM、已装 skill/插件和路径信息。可选 `bot`、`runtime`、`llm`、`skills` 或 `paths` 缩小输出范围。这些部分只有主人能读，且只读；scope 可以省略或设为 `bot`。`section=settings` 是默认的可编辑设置视图。
- 模型分配仍由 `llm_config` 负责。没有单独的 `config` 工具，也没有兼容别名。

## 屏蔽某个人

永久不理某个人，和调低插话不是一回事，也不是平台禁言。用 `reply_block`：

- `{"operation":"block","user_id":"123456"}` 在当前群停止回复这个账号的一切消息，直到解除。没有时限；这不是 30 分钟的自动抑制。
- `{"operation":"unblock","user_id":"123456"}` 恢复回复，`{"operation":"list"}` 查看当前名单。
- 在群里默认 `scope=group`，需要主人或经后端核验的群管理员。`scope=bot` 覆盖这台机器人的所有群和私聊，只有主人能用。
- `blocked_users` 是在请求的范围里设的。`inherited_blocked_users` 来自机器人级名单：这里同样生效，但只有主人能用 `scope=bot` 解除。
- `user_id` 取自 @ 片段、被引用消息的发送者或成员查询结果，绝不从昵称猜。屏蔽机器人主人或机器人自己的账号会被拒绝。
- 屏蔽不会在平台上禁言、踢出或移除任何人，也不删消息。保存成功后才报告成功。

这个 skill 说明的是流程，以后端的授权和保存结果为准。

### 当前群设置

当前群的 `enabled`、`triggers`、`trigger_mode` 和 `plugins` 用 `bot_config` 加 `scope=group` 和 `group_settings` 改。先读设置，找出已装插件的 ID；只发用户要求的开关。插件值是布尔值，或者 `null` 表示恢复继承。触发词数组为空或触发模式为空，表示恢复机器人默认值。内部能力和网页搜索不接受群开关。这些设置和其他群设置一样，实时核验主人或管理员权限。关闭一个群会按它现有的关闭模式处理；如果那个模式下聊天命令用不了，就到 WebUI 里重新打开。
