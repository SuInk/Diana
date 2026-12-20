---
name: platform
description: 通过当前平台跨平台读取群资料和成员、撤回机器人自己最近发的消息，并为机器人主人、群主和群管理员做群管（禁言、解禁、踢人、群公告、精华/置顶消息、群名片和头衔、全员禁言、撤回成员消息、改群名、邀请链接、任免管理员）；机器人主人还能让机器人退群或列出好友。用户明确要读群状态、机器人要收回刚发的话，或者要做群管时使用。
---

# 平台接口

群资料和群管统一用 `platform` 这一个跨平台入口。不要用文字假装做了操作，普通聊天也不要调它。操作名是和平台无关的动词，Go 工具会把每个操作映射到当前平台的原生 API（OneBot v11、Telegram Bot API 或 QQ 官方机器人开放平台）。

## 操作

- `group_info` — 读当前群的实时资料和人数。
- `member_info` — 按 `user_id` 核验某个账号当前是否在群里、是什么身份。
- `member_list` — 拉成员候选。注意 `member_list_complete`、`member_source`、`member_count_known` 和 `warnings`；Telegram 上只有管理员加上见过的账号，从来不是完整名单。
- `recall` — 删除一条机器人自己发的消息。`message_id` 可选，省略就是本会话里机器人自己最近的一条。所有人都能用。
- `mute` — 按明确的正数 `duration`（秒）限制一个账号发言。只有管理者能用。
- `unmute` — 解除限制。只有管理者能用。
- `kick` — 移出一个账号。可选 `reject_add_request` 同时拒绝再加入。只有管理者能用。
- `announce_list` — 列出群公告（带 `notice_id`）；Telegram 上读当前最新的置顶消息，Telegram 不提供置顶历史。只读，普通成员也能用。
- `announce` — 用 `content` 发布群公告。只有管理者能用。
- `announce_delete` — 按 `announce_list` 里的 `notice_id` 删除一条公告。只有管理者能用。
- `essence_set` / `essence_unset` — 把消息设为或取消精华（Telegram 上是置顶）。`message_id` 取自历史，省略时用被引用的消息。只有管理者能用。
- `set_card` — 改成员的群名片；`card` 为空就清除。只有管理者能用。
- `set_title` — 改成员的专属头衔；`title` 为空就清除。QQ 上只有群主能改。只有管理者能用。
- `mute_all` / `unmute_all` — 开关全员禁言。只有管理者能用。
- `recall_messages` — 撤回成员的消息，用来清理刷屏、广告或调用人自己发错的消息：传历史里的一个 `message_id`（或被引用的消息），或者传 `user_id` 加 `count`（默认 10，最多 50），撤回本会话里见到的这个账号最近的几条。会报告撤回了几条、失败几条。管理者按身份层级对成员操作；机器人是群管理员时，普通成员只能用它撤回自己在当前群发的消息。
- `set_group_name` — 把群名改成 `name`。只有管理者能用。
- `invite_link` — 再建一个邀请链接（Telegram；已有链接继续有效）。只有管理者能用。
- `set_admin` / `unset_admin` — 按 `user_id` 任命或撤销群管理员。只有机器人主人和群主能用；群管理员之间不能互相任命。
- `group_list` — 统计机器人加入的群数；只有机器人主人能看到群名。
- `friend_list` — 列出机器人账号的好友。只有机器人主人能用。
- `leave_group` — 让机器人退出 `group_id`（默认当前群）。只有机器人主人能用，私聊里也能用。机器人是群主的群不会被解散。

好友申请、加群申请和群邀请由单独的 `platform_requests` 工具处理（只有机器人主人能用），不归 `platform`。

## 撤回自己的消息

说一句「当我没说」或「收回刚才那句」什么也删不掉：错的那条还留在群里，大多数人只会看到那一条。需要更正时，先调 `recall`，再把改正后的内容作为普通消息发出去。

- `recall` 只能撤回机器人自己发的消息。`message_id` 必须取自会话历史里机器人自己的消息；不要从文字内容猜，也不要传别的成员或别的机器人的消息 ID。Go 工具会拒绝这些请求。
- 省略 `message_id` 会撤回机器人自己最近的一条。只有要收回的确实是最后一条时才这样用。
- 调用失败（平台不支持、超过平台撤回时限、没有权限、消息已经没了）时，原消息还在。直接说没能撤回，再发更正。不要把失败或没做的撤回说成成功。
- 撤回不是用来掩盖对话的。它用于机器人自己的错误，不用来抹掉别人要求保留的记录。

## 权限边界

- 读取（`group_info`、`member_info`、`member_list`、`announce_list`）普通成员也能用。`group_list` 的详情和 `friend_list` 只给机器人主人。
- `leave_group` 只给机器人主人。`set_admin` / `unset_admin` 只给机器人主人和群主。
- `recall` 普通成员也能用，因为它只影响机器人自己发的内容。
- 所有群管操作（`mute`、`unmute`、`kick`、公告、精华、群名片、头衔、全员禁言、`recall_messages`）给管理者用：机器人主人，以及当前群的群主或群管理员。工具会实时向平台核验调用人的身份；消息里自称的身份或过期的发送者身份都不算。群主和群管理员只能管自己所在的群，私聊里不行。Go 工具在 `Run` 里强制执行这些限制；这里只是说明，不能代替它。
- 非主人调用时的目标层级：不能对机器人主人或机器人自己操作；群管理员不能对群主或其他管理员操作；群主可以对管理员操作。不针对个人的操作（公告、精华、全员禁言）没有目标限制。
- 群管要求机器人自己在该平台上是群管理员或群主。机器人只是普通成员时，工具会直接拒绝、不调用破坏性 API，并说明原因。
- 绝不对机器人主人或机器人自己的账号操作。
- 被拒后绝不用直接请求、别名、shell 命令、浏览器请求或别的工具绕过。

## 指定目标

`user_id` 取自 @ 片段、被引用消息的发送者，或 `member_info` / `member_list` 的结果。绝不从昵称猜账号 ID。拿不准就查成员或问一句。

## 平台支持

- OneBot v11（SnowLuma）：`group_info`、`member_info`、`member_list`、`recall`（`delete_msg`；QQ 只允许发出后短时间内撤回）、`mute`（`set_group_ban`，上限 2592000 秒，即 30 天）、`unmute`、`kick`（`set_group_kick`）、`announce_list` / `announce` / `announce_delete`（`_get_group_notice` / `_send_group_notice` / `_del_group_notice`）、`essence_set` / `essence_unset`（`set_essence_msg` / `delete_essence_msg`）、`set_card`（`set_group_card`）、`set_title`（`set_group_special_title`，仅群主）、`mute_all` / `unmute_all`（`set_group_whole_ban`）、`recall_messages`（逐条 `delete_msg`；管理员能撤回成员的消息，但不能撤回群主或其他管理员的）。
- OneBot v11 另外支持：`set_group_name`（`set_group_name`）、`set_admin` / `unset_admin`（`set_group_admin`；仅机器人是群主时）、`group_list`（`get_group_list`）、`friend_list`（`get_friend_list`）、`leave_group`（`set_group_leave`）。没有邀请链接 API。
- Telegram：`group_info`、`member_info`、`member_list`、`announce_list`（`getChat.pinned_message`，只有当前最新置顶，没有历史）、`recall`（`deleteMessage`，机器人自己的消息 48 小时内）、`mute`（`restrictChatMember` + `until_date`）、`unmute`、`kick`（`banChatMember`，`reject_add_request` 为 false 时再调 `unbanChatMember`）、`essence_set` / `essence_unset`（`pinChatMessage` / `unpinChatMessage`）、`set_title`（`setChatAdministratorCustomTitle`，仅限机器人提拔的管理员）、`mute_all` / `unmute_all`（`setChatPermissions`；禁言前会保存群原来的权限，解禁时恢复；如果结果说回退成了默认成员权限，要告诉用户）、`recall_messages`（`deleteMessage`，48 小时内）。Telegram 没有可发布的群公告对象，也没有每个群单独的群名片，所以 `announce`、`announce_delete` 和 `set_card` 不支持。另外支持 `set_group_name`（`setChatTitle`）、`invite_link`（`createChatInviteLink`）、`set_admin` / `unset_admin`（`promoteChatMember`；机器人需要有添加管理员的权限，被任命的管理员获得日常群管权限，但不能改群资料或提拔别人）、`leave_group`（`leaveChat`）。没有群列表和好友列表。
- QQ 官方机器人：QQ 群和私聊里只能 `recall` 机器人自己的消息（大约两分钟内）；开放平台不给 QQ 群提供群管和成员列表，其余操作都会明确拒绝。在 QQ 频道里，机器人有管理权限时还支持 `mute` / `unmute`（`PATCH /guilds/{guild_id}/members/{user_id}/mute`）、`kick`（`DELETE /guilds/{guild_id}/members/{user_id}`，`reject_add_request` 对应 `add_blacklist`）、`mute_all` / `unmute_all`（`PATCH /guilds/{guild_id}/mute`，最多 30 天）、`essence_set` / `essence_unset`（频道置顶）和 `recall_messages`。`group_list` 只列频道，不列 QQ 群。没有加群申请要审批：QQ 群管理员是直接把机器人拉进群的。

## Diana 自己的回复行为

Diana 插不插话不是平台属性。要停止主动回复，用 `bot_config` 在 `fields` 里设 `desire_level=off`，不是平台禁言。不想理某个人又不想动平台，用 `reply_block`。本地图片和头像比对用只读的 `match_avatar` 工具。

## 处理结果

- `ok: true` 表示平台返回成功；细节看返回内容。
- `access: owner_full` 表示用了主人授权；`member_read_only` 表示走的是成员只读路径。
- 权限错误是最终结果。按原因转告：群管需要机器人主人、群主或群管理员，要遵守目标层级，并且机器人自己得是群管理员。
- 传输或平台错误不算成功。报告做的是什么操作和简短的错误，不暴露 token 或凭据；没有成功结果时，绝不说改动已经成功。
