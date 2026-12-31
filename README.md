<div align="center">

# Diana

**简体中文** · [繁體中文](./README.zh-TW.md) · [English](./README.en.md) · [日本語](./README.ja.md) · [한국어](./README.ko.md) · [Français](./README.fr.md) · [Deutsch](./README.de.md) · [Nederlands](./README.nl.md) · [Español](./README.es.md)

**像真人一样聊天，像 Agent 一样干活。**<br />
*Talks like a human, works like an agent.*

自托管单二进制 AI Agent —— 不用 @ 也会看气氛搭话，日常能记事、看图、点歌、扒链接，办事能联网、调 Skills / MCP、派本地编码代理改代码；数据与每一步决策都留在你机器上。

<sub>OneBot v11 · Telegram · QQ 官方机器人 · 微信 · iMessage · 内置控制台 —— 一个实例，同时在线</sub>

[![CI](https://github.com/SuInk/Diana/actions/workflows/ci.yml/badge.svg)](https://github.com/SuInk/Diana/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/SuInk/Diana?color=159f6c)](https://github.com/SuInk/Diana/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Limited%20Redistribution-informational)](./LICENSE)
[![QQ 交流群 1127671893](https://img.shields.io/badge/QQ%20交流群-1127671893-12B7F5?logo=qq&logoColor=white)](https://qm.qq.com/q/4o6zEBs4h2)

[官网与文档](https://suink.github.io/Diana/) · [在线演示](https://suink.github.io/Diana/demo/) · [下载最新版本](https://github.com/SuInk/Diana/releases/latest)

</div>

<br />

<img src="./docs/assets/diana-webui-overview-green.jpg" alt="Diana 控制台总览：通道状态、消息统计、系统资源与实时事件流" width="100%" />

## 三分钟跑起来

**① 安装。** 复制对应系统的一条命令运行，脚本会自动下载、校验并启动：

```sh
# Linux / macOS / 安卓（在 Termux App 里运行）
curl -fsSL https://raw.githubusercontent.com/SuInk/Diana/main/scripts/install.sh | sh
```

```powershell
# Windows PowerShell
irm https://raw.githubusercontent.com/SuInk/Diana/main/scripts/install.ps1 | iex
```

```sh
# Docker（在想放数据的目录里运行）
curl -fsSL https://raw.githubusercontent.com/SuInk/Diana/main/scripts/docker.sh | sh
```

也可以把这句话发给能在这台机器上执行命令的 AI（如 Claude Code、Codex），让它帮你装：

```text
请读取 https://raw.githubusercontent.com/SuInk/Diana/main/skills/diana-install/SKILL.md，按其中的指引帮我在当前机器安装 Diana 最新稳定版。
```

**② 登录控制台。** 浏览器打开 `http://127.0.0.1:18080`（从别的设备访问就换成这台机器的 IP）。管理员账号密码在安装结束时显示在终端里，**只显示一次，请当场保存**；Docker 可用 `docker logs diana` 查看。忘了密码运行 `diana passwd` 重置。

使用 ChatGPT 方案时，在配置向导中选择「OpenAI Responses → OpenAI 官方 → ChatGPT 登录」，或打开「提供商 → ChatGPT OAuth」。点击「Continue with ChatGPT」，在运行 Diana 的电脑上授权并选择模型。符合条件的账户可使用[方案额度或可用点数](https://developers.openai.com/siwc/quickstart)，无需 API Key。

- 只用管理助手时，选择「仅进入管理助手」。登录本身不会改变机器人配置。
- 要让机器人使用额度，明确授权后在「机器人 → 模型分配」选择 ChatGPT OAuth，也可在授权时设为全局默认。已单独指定的机器人和群仍沿用各自配置。
- 如果只想让周期查询使用额度，保留原来的 API Key 对话模型，在「机器人 → 配置 → 模型 → 定时查询」单独选择 ChatGPT OAuth。留空时定时查询跟随对话。一次性提醒和后台 Agent 不使用定时查询的独立配置。
- 分配到此提供商的群聊、私聊、Agent 和定时任务会把相关对话与工具结果发给 OpenAI。群成员和后台任务可能在你离线时消耗额度。在「提供商 → ChatGPT OAuth」停用授权或退出后，请为相关任务改选模型。

此入口仅支持直接访问本机地址、浏览器与 Diana 共享回环网络的单用户实例。凭据保存在操作系统用户配置目录的 Diana 子目录中。控制台会话变化后需重新授权管理入口。

**③ 配置。** 控制台里依次完成三件事：

1. 「LLM 配置」页填上你的 API Key，同步模型列表，选一个默认模型；
2. 「机器人」页选平台、填凭据（各平台要填什么见[支持的平台](#支持的平台)）；
3. 给机器人发条消息试试——私聊直接回，群聊先 @ 它或用触发词开头测通，之后再按需打开主动搭话。

就这些。没回复？事件中心会告诉你原因；`diana doctor` 能检查服务健康。

> [!TIP]
> **从别的电脑打不开控制台？** 默认只允许本机访问。在「设置 → 启动配置」把监听地址改成 `0.0.0.0`，重启服务即可。开放后请套 HTTPS 反向代理，别直接暴露在公网。


## 支持的平台

启用的机器人配置会同时在线，回复始终回到消息来的那个通道；家庭宽带或内网无需公网 IP 即可运行。

| 平台 | 要准备的凭据 | 连接方向 |
| --- | --- | --- |
| **OneBot v11**（推荐 SnowLuma） | 支持正向 WS、反向 WS、HTTP API + HTTP 事件上报，在机器人页选择连接方式 | 连接方向取决于所选方式，可在局域网使用 |
| **Telegram** | BotFather 的 Bot Token（国内网络通常还要代理地址） | Diana 主动出站，无需公网 |
| **QQ 官方机器人** | 开放平台的 AppID + AppSecret（未上架可用沙箱） | Diana 主动出站，无需公网 |
| **微信** | 不用填：保存机器人后在「接入」里扫码登录（腾讯 iLink Bot，只有私聊） | Diana 主动出站，无需公网 |
| **iMessage** | 常开 Mac 上 BlueBubbles Server 的地址与密码，详见 [iMessage 接入说明](docs/imessage.md) | BlueBubbles webhook → Diana，Mac 能访问到 Diana 即可，可选轮询兜底 |
| **内置机器人** | 不用填：不接任何外部平台，在控制台「聊天」页直接私聊或语音通话 | 仅在控制台内运行，零门槛体验 |

平台接入细节：

- **OneBot v11**：QQ 个人号推荐用 SnowLuma 作接入端（群历史与成员接口已做适配）。反向 WS（默认）接入 `ws://<Diana 主机>:18080/onebot/v11/ws`；正向 WS 可配多个机器人（填同时提供 API 和事件的通用 WS 地址）；HTTP 模式将事件 POST 到 `/onebot/v11/http` 并配对 HMAC-SHA1 `secret`。固定的反向 WS 与 HTTP 上报入口各支持一个启用档，不包含 OneBot v12。
- **Telegram**：主人账号支持数字 ID、用户名与 `@用户名`（详见[Telegram 主人账号](docs/telegram-owner.md)）；媒体格式与群消息撤回按需核查见[Telegram 媒体与撤回说明](docs/telegram-media.md)。
- **iMessage & QQ 官方**：iMessage 回调地址在机器人页直接显示；各平台细微差异（如 QQ 官方机器人默认只收 `@` 消息，需群主调整消息范围）见[配置文档](https://suink.github.io/Diana/configuration.html)。

## 内置能力

这些能力随单二进制自带，在控制台里按需开关，无需折腾额外依赖：

- **主动搭话** —— 不用 `@` 也能判断何时插话、何时保持安静，回不回、为什么，事件中心全有记录（需平台推送全量群消息）。
- **记忆与笔记本** —— 分层记忆稳控 token 消耗；群规、忌口、约定等重要事实记进笔记本，随时可审、可改、可恢复。
- **内置 Agent 与安全模式** —— 可调用文件、命令、浏览器工具并按需装载 Skills 与 MCP 服务；支持一键切换**安全模式**，隔离本机命令、写文件、编码代理与带登录态浏览器，防群聊提示词注入。
- **编码代理** —— 只对主人开放（默认关闭）：在聊天里把改代码、跑测试的长任务派给本机 Claude Code / Codex CLI，扛得住重启，危险操作在聊天里二次确认，详见[多个编码代理](docs/coding-agents.md)。
- **联网搜索** —— 时效性问题默认通过沙盒浏览器并行检索并细读页面，也可在「提供商 → 搜索提供商」全局切换主备搜索源，详见[搜索提供商配置](docs/search-providers.md)。
- **链接与文件解析** —— 自动解析 B 站 / YouTube / X / 小红书 / 抖音视频图片与 [X 用户主页](docs/twitter-profiles.md)，以及群文件、PDF、Office、EPUB 内容。
- **看图与画图出图** —— 视觉模型替纯文本模型「看」图（详见[媒体预处理](docs/media-preprocessing.md)）；表格、流程图、时序图自动渲染成图片发回聊天，缺失字体按需下载（详见[多语言出图](docs/fonts.md)）。
- **点歌、表情包与随机复读** —— 网易云 / QQ 音乐多曲库自动切换（OneBot 发语音、Telegram 发带元数据的原生 MP3 播放器）；从群聊见过的表情包里挑合适的图；支持按群配置纯文字随机跟读。
- **群级策略** —— 每个群独立设置回复时段、黑白名单、人设、触发条件与工具权限。

还有这些好玩的：

- **语音通话** —— 在控制台打电话，也能接 QQ 电话；点歌可用机器人自己的声音 AI 翻唱。
- **本地群** —— 几台带人设的内置机器人拉一个群，一起聊。
- **生图** —— 文生图、改图，支持 GIF 和 SVG。
- **订阅与主动开口** —— RSS、GitHub Release 推送到群；冷场时自己找话题。
- **小窝** —— 每台机器人有自己的房间和钱包。
- **语义检索** —— 内置本地向量模型，不用配 embedding。
- **费用统计** —— 按模型单价算出每次调用花了多少钱。
- **备份迁移** —— 一键导出整套数据，换机器导入即可。

每项能力的完整说明见[配置文档](https://suink.github.io/Diana/configuration.html)。

## 日常管理

```sh
diana status      # 运行状态、版本、地址
diana logs -f     # 看日志
diana restart     # 重启
diana doctor      # 体检
diana passwd      # 忘了密码就重置
diana uninstall   # 卸载，保留数据；加 --purge 连数据一起删
```

Docker 部署在命令前加 `docker exec diana`，例如 `docker exec diana diana logs -f`；重置密码要先 `docker compose stop diana`，再 `docker compose run --rm diana passwd`，最后 `docker compose start diana`。

**升级**：重跑安装命令，或在控制台点升级，失败会自动回滚。Docker 拉新镜像重建容器即可。

**聊天指令**（群里要 @ 机器人，`#diana` 除外）：

```text
/help       列出当前可用的全部指令
#diana      运行状态卡片，不用 @
/status     状态、当前模型、缓存命中率、上下文占用
/model      查看或切换模型
/new        开启新会话（清空上下文）
/stop       中断正在进行的回复和后台任务
/compact    把较早的消息压缩成摘要
/task       查看或取消后台任务
/goal       设一个目标，在后台一轮轮做到完成；/goal edit 改目标，重启后接着做
/recall     引用一条消息发送，直接撤回
/remove     引用表情包发送，移出表情包库
/bind       跨平台绑定自己的账号
```

## 配置去哪改

平时的设置都在控制台里改，立即生效。安装目录下的 `config.yaml` 只管监听地址、端口、数据路径这类启动项，改完要重启（控制台「设置 → 启动配置」也能改），字段说明见 [`config.example.yaml`](./config.example.yaml)。

## 安全须知

- 控制台强制登录，无匿名接口；密码错误按来源 IP 退避锁定，防爆破。
- API Key、token 落库后不再回传明文，读接口只说「已配置」。
- 套了反向代理必须在 `config.yaml` 里声明 `trusted_proxies`（或给进程设环境变量 `DIANA_TRUSTED_PROXIES`），否则限流和日志里的来源 IP 都会变成代理地址。
- 配好主人账号后可用「快速登录」：登录页取一个 6 位验证码，私聊发给机器人即登录，机器人会回执来源 IP 和设备，被冒用能当场发现。
- 自己写的其他应用也能借这套私聊确认来登录（[第三方授权](docs/trusted-app-login.md)），默认关闭。

更多细节（会话管理、豁免路径、Agent 命令沙盒）见[配置文档](https://suink.github.io/Diana/configuration.html)。

## 参与开发

后端 Go（Gin + SQLite），前端 Vue 3 + TypeScript（`frontend/`）。本机起全套开发环境：

```sh
make dev        # 后端 :18080 + Vite 前端 :5173，热更新
go test ./...   # 后端测试
```

提交前保证 `gofmt` 干净、`go mod tidy` 无 diff、后端测试与前端 `vue-tsc` 通过，CI 会检查这几项。开发环境、测试和 PR 要求的完整说明见 [CONTRIBUTING.md](./CONTRIBUTING.md)，发布流程等约定见 [AGENTS.md](./AGENTS.md)。

### 提交 PR

非常欢迎 PR！修 Bug、补文档、加功能都行；改动较大时建议先开 Issue 聊一下思路，免得白忙。

- **一个 PR 只做一件事**，从最新的 `main` 拉分支，不要夹带无关改动或格式化。
- **标题写实际改动**，格式 `type(scope): 用户能感知的变化`，例如 `fix(onebot): WebSocket 加心跳，死连接不再占着唯一的连接位`。`type` 常用 `feat` / `fix` / `security` / `docs` / `chore`；不要只写版本号或编号。
- **正文写清楚**：改了什么、为什么改、对用户或开发者的影响、验证方式；修 Bug 还要写根因。没实际跑过的部分如实说明。
- **CI 全绿再合并**：Go 测试、前端构建、各平台交叉编译和 Docker 镜像都要通过。行为有变化时同步更新 `docs/` 或 README。
- 引用其他 PR 时带上标题或一句话摘要，不要只写裸编号 `#123`。
- 标题和正文不写 `Co-Authored-By` 之类的代理署名尾注。

## 文档

| | |
| --- | --- |
| [部署](https://suink.github.io/Diana/deploy.html) | 各种安装方式、服务器部署、首次登录 |
| [配置](https://suink.github.io/Diana/configuration.html) | 通道接入、模型分配、群策略、内置能力、安全边界 |
| [实现](https://suink.github.io/Diana/implementation.html) | 架构、消息决策链路、记忆分层 |
| [链路](https://suink.github.io/Diana/pipeline.html) | 回复触发与断线补拉、回复流程、Agent 运行、浏览器机制、发送前审核（含流程图） |
| [记忆检索](docs/memory-recall.md) | 长期与跨平台召回、关联扩展、按需查阅和隐私边界 |
| [插件与订阅](docs/plugin-sharing.md) | 全局共享配置、旧配置迁移与跨机器人多目标通知 |
| [运维](https://suink.github.io/Diana/operations.html) | 更新回滚、日志备份、故障排查 |
| [在线演示](https://suink.github.io/Diana/demo/) | 真实控制台 + 模拟数据，随便点 |

## 交流

有问题、想法或想晒晒你的机器人，欢迎加入 [QQ 交流群 1127671893](https://qm.qq.com/q/4o6zEBs4h2)，也可以提 [Issue](https://github.com/SuInk/Diana/issues)。

## 致谢

感谢以下开源项目。

- [pi-extension-telegram-agent](https://github.com/mizorewww/pi-extension-telegram-agent)
- [MaiBot](https://github.com/Mai-with-u/MaiBot)
- [ChatLuna](https://github.com/ChatLunaLab/chatluna)
- [ChatLuna Character](https://github.com/ChatLunaLab/chatluna-character)

## 许可证

`Limited Redistribution License (SuInk)`，禁止商业使用。[第 5 条（NO CLAUDE）](./LICENSE) 排除对 Anthropic 及其关联方的授权。普通用户仍可为自己获准的用途接入 Claude 或使用 Claude Code。
