<div align="center">

# Diana

[简体中文](./README.md) · **繁體中文** · [English](./README.en.md) · [日本語](./README.ja.md) · [한국어](./README.ko.md) · [Français](./README.fr.md) · [Deutsch](./README.de.md) · [Nederlands](./README.nl.md) · [Español](./README.es.md)

**像真人一樣聊天，像 Agent 一樣做事。**<br />
*Talks like a human, works like an agent.*

自架單一執行檔 AI Agent —— 不用 @ 也會看氣氛搭話，日常能記事、看圖、點歌、解析連結，辦事能連網、呼叫 Skills / MCP、派本機程式碼代理改程式；資料與每一步決策都留在你的機器上。

<sub>OneBot v11 · Telegram · QQ 官方機器人 · 微信 · iMessage · 內建控制台 —— 一個實例，同時上線</sub>

[![CI](https://github.com/SuInk/Diana/actions/workflows/ci.yml/badge.svg)](https://github.com/SuInk/Diana/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/SuInk/Diana?color=159f6c)](https://github.com/SuInk/Diana/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Limited%20Redistribution-informational)](./LICENSE)
[![QQ 交流群 1127671893](https://img.shields.io/badge/QQ%20交流群-1127671893-12B7F5?logo=qq&logoColor=white)](https://qm.qq.com/q/4o6zEBs4h2)

[官網與文件](https://suink.github.io/Diana/) · [線上展示](https://suink.github.io/Diana/demo/) · [下載最新版本](https://github.com/SuInk/Diana/releases/latest)

</div>

<br />

<img src="./docs/assets/diana-webui-overview-green.jpg" alt="Diana 控制台總覽：通道狀態、訊息統計、系統資源與即時事件流" width="100%" />

## 三分鐘跑起來

**① 安裝。** 複製對應系統的一行指令執行，腳本會自動下載、校驗並啟動：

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

也可以把這句話傳給能在這台機器上執行指令的 AI（如 Claude Code、Codex），讓它幫你安裝：

```text
请读取 https://raw.githubusercontent.com/SuInk/Diana/main/skills/diana-install/SKILL.md，按其中的指引帮我在当前机器安装 Diana 最新稳定版。
```

**② 登入控制台。** 瀏覽器開啟 `http://127.0.0.1:18080`（從其他裝置存取就換成這台機器的 IP）。管理員帳號密碼在安裝結束時顯示在終端機裡，**只顯示一次，請當場保存**；Docker 可用 `docker logs diana` 查看。忘了密碼執行 `diana passwd` 重設。

**③ 設定。** 控制台介面只有簡體中文，下文引號裡的頁面與選單名照介面原文。在控制台裡依序完成三件事：

1. 「LLM 配置」頁填入你的 API Key，同步模型清單，選一個預設模型；
2. 「机器人」頁選平台、填憑證（各平台要填什麼見[支援的平台](#支援的平台)）；
3. 傳則訊息給機器人試試——私訊直接回，群組先 @ 它或用觸發詞開頭測通，之後再視需要開啟主動搭話。

就這樣。沒回覆？事件中心會告訴你原因；`diana doctor` 能檢查服務健康狀態。

> [!TIP]
> **從其他電腦打不開控制台？** 預設只允許本機存取。在「设置 → 启动配置」把監聽位址改成 `0.0.0.0`，重新啟動服務即可。開放後請加上 HTTPS 反向代理，別直接暴露在公網。


## 支援的平台

啟用的機器人設定會同時上線，回覆始終回到訊息來源的那個通道；家用寬頻或內網不需公網 IP 即可執行。

| 平台 | 要準備的憑證 | 連線方向 |
| --- | --- | --- |
| **OneBot v11**（推薦 SnowLuma） | 支援正向 WS、反向 WS、HTTP API + HTTP 事件上報，在機器人頁選擇連線方式 | 連線方向取決於所選方式，可在區域網路使用 |
| **Telegram** | BotFather 的 Bot Token（中國大陸網路通常還需要代理位址） | Diana 主動對外連線，不需公網 |
| **QQ 官方機器人** | 開放平台的 AppID + AppSecret（未上架可用沙箱） | Diana 主動對外連線，不需公網 |
| **微信** | 不用填：儲存機器人後在「接入」裡掃碼登入（騰訊 iLink Bot，只有私訊） | Diana 主動對外連線，不需公網 |
| **iMessage** | 常開 Mac 上 BlueBubbles Server 的位址與密碼，詳見 [iMessage 接入說明](docs/imessage.md) | BlueBubbles webhook → Diana，Mac 能連到 Diana 即可，可選輪詢備援 |
| **內建機器人** | 不用填：不接任何外部平台，在控制台「聊天」頁直接私訊或語音通話 | 僅在控制台內執行，零門檻體驗 |

平台接入細節：

- **OneBot v11**：QQ 個人帳號推薦用 SnowLuma 作接入端（群組歷史與成員介面已做適配）。反向 WS（預設）接入 `ws://<Diana 主机>:18080/onebot/v11/ws`；正向 WS 可設定多個機器人（填同時提供 API 和事件的通用 WS 位址）；HTTP 模式將事件 POST 到 `/onebot/v11/http` 並配對 HMAC-SHA1 `secret`。固定的反向 WS 與 HTTP 上報入口各支援一個啟用設定檔，不包含 OneBot v12。
- **Telegram**：主人帳號支援數字 ID、使用者名稱與 `@用户名`（詳見[Telegram 主人帳號](docs/telegram-owner.md)）；媒體格式與群組訊息收回的按需核查見[Telegram 媒體與收回說明](docs/telegram-media.md)。
- **iMessage & QQ 官方**：iMessage 回呼位址在機器人頁直接顯示；各平台細微差異（如 QQ 官方機器人預設只收 `@` 訊息，需群主調整訊息範圍）見[設定文件](https://suink.github.io/Diana/configuration.html)。

## 內建能力

這些能力隨單一執行檔內建，在控制台裡視需要開關，不必折騰額外相依套件：

- **主動搭話** —— 不用 `@` 也能判斷何時插話、何時保持安靜，回不回、為什麼，事件中心全有紀錄（需平台推送完整群組訊息）。
- **記憶與筆記本** —— 分層記憶穩定控制 token 消耗；群規、忌口、約定等重要事實記進筆記本，隨時可審、可改、可還原。
- **內建 Agent 與安全模式** —— 可呼叫檔案、指令、瀏覽器工具並視需要載入 Skills 與 MCP 服務；支援一鍵切換**安全模式**，隔離本機指令、寫入檔案、程式碼代理與帶登入狀態的瀏覽器，防範群組提示詞注入。
- **程式碼代理** —— 只對主人開放（預設關閉）：在聊天裡把改程式、跑測試的長任務派給本機 Claude Code / Codex CLI，撐得住重新啟動，危險操作在聊天裡二次確認，詳見[多個程式碼代理](docs/coding-agents.md)。
- **連網搜尋** —— 時效性問題預設透過沙盒瀏覽器平行檢索並細讀頁面，也可在「提供商 → 搜索提供商」全域切換主備搜尋來源，詳見[搜尋提供商設定](docs/search-providers.md)。
- **連結與檔案解析** —— 自動解析 B 站 / YouTube / X / 小紅書 / 抖音影片圖片與 [X 使用者主頁](docs/twitter-profiles.md)，以及群組檔案、PDF、Office、EPUB 內容。
- **看圖與繪圖出圖** —— 視覺模型替純文字模型「看」圖（詳見[媒體預處理](docs/media-preprocessing.md)）；表格、流程圖、時序圖自動算繪成圖片傳回聊天，缺少的字型按需下載（詳見[多語言出圖](docs/fonts.md)）。
- **點歌、貼圖與隨機複讀** —— 網易雲 / QQ 音樂多曲庫自動切換（OneBot 傳語音、Telegram 傳帶中繼資料的原生 MP3 播放器）；從群組見過的貼圖裡挑合適的圖；支援依群組設定純文字隨機跟讀。
- **群組級策略** —— 每個群組獨立設定回覆時段、黑白名單、人設、觸發條件與工具權限。

還有這些好玩的：

- **語音通話** —— 在控制台打電話，也能接 QQ 電話；點歌可用機器人自己的聲音 AI 翻唱。
- **本地群組** —— 幾台帶人設的內建機器人拉一個群組，一起聊。
- **生圖** —— 文生圖、改圖，支援 GIF 和 SVG。
- **訂閱與主動開口** —— RSS、GitHub Release 推送到群組；冷場時自己找話題。
- **小窩** —— 每台機器人有自己的房間和錢包。
- **語意檢索** —— 內建本機向量模型，不用設定 embedding。
- **費用統計** —— 依模型單價算出每次呼叫花了多少錢。
- **備份遷移** —— 一鍵匯出整套資料，換機器匯入即可。

每項能力的完整說明見[設定文件](https://suink.github.io/Diana/configuration.html)。

## 日常管理

```sh
diana status      # 运行状态、版本、地址
diana logs -f     # 看日志
diana restart     # 重启
diana doctor      # 体检
diana passwd      # 忘了密码就重置
diana uninstall   # 卸载，保留数据；加 --purge 连数据一起删
```

Docker 部署在指令前加 `docker exec diana`，例如 `docker exec diana diana logs -f`；重設密碼要先 `docker compose stop diana`，再 `docker compose run --rm diana passwd`，最後 `docker compose start diana`。

**升級**：重新執行安裝指令，或在控制台點升級，失敗會自動回滾。Docker 拉取新映像檔重建容器即可。

**聊天指令**（群組裡要 @ 機器人，`#diana` 除外）：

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

## 設定去哪改

平時的設定都在控制台裡改，立即生效。安裝目錄下的 `config.yaml` 只管監聽位址、連接埠、資料路徑這類啟動項目，改完要重新啟動（控制台「设置 → 启动配置」也能改），欄位說明見 [`config.example.yaml`](./config.example.yaml)。

## 安全須知

- 控制台強制登入，無匿名介面；密碼錯誤依來源 IP 退避鎖定，防暴力破解。
- API Key、token 寫入資料庫後不再回傳明文，讀取介面只顯示「已配置」。
- 加了反向代理必須在 `config.yaml` 裡宣告 `trusted_proxies`（或為程序設定環境變數 `DIANA_TRUSTED_PROXIES`），否則限流和日誌裡的來源 IP 都會變成代理位址。
- 設定好主人帳號後可用「快速登录」：登入頁取得一個 6 位驗證碼，私訊傳給機器人即登入，機器人會回報來源 IP 和裝置，被冒用能當場發現。
- 自己寫的其他應用程式也能借這套私訊確認來登入（[第三方授權](docs/trusted-app-login.md)），預設關閉。

更多細節（工作階段管理、豁免路徑、Agent 指令沙盒）見[設定文件](https://suink.github.io/Diana/configuration.html)。

## 參與開發

後端 Go（Gin + SQLite），前端 Vue 3 + TypeScript（`frontend/`）。在本機啟動整套開發環境：

```sh
make dev        # 后端 :18080 + Vite 前端 :5173，热更新
go test ./...   # 后端测试
```

提交前確保 `gofmt` 乾淨、`go mod tidy` 無 diff、後端測試與前端 `vue-tsc` 通過，CI 會檢查這幾項。開發環境、測試和 PR 要求的完整說明見 [CONTRIBUTING.md](./CONTRIBUTING.md)，發布流程等約定見 [AGENTS.md](./AGENTS.md)。

### 提交 PR

非常歡迎 PR！修 Bug、補文件、加功能都行；改動較大時建議先開 Issue 聊一下思路，免得白忙。

- **一個 PR 只做一件事**，從最新的 `main` 開分支，不要夾帶無關改動或格式化。
- **標題寫實際改動**，格式 `type(scope): 使用者能感知的變化`，例如 `fix(onebot): WebSocket 加心跳，死连接不再占着唯一的连接位`。`type` 常用 `feat` / `fix` / `security` / `docs` / `chore`；不要只寫版本號或編號。
- **內文寫清楚**：改了什麼、為什麼改、對使用者或開發者的影響、驗證方式；修 Bug 還要寫根因。沒實際跑過的部分如實說明。
- **CI 全綠再合併**：Go 測試、前端建置、各平台交叉編譯和 Docker 映像檔都要通過。行為有變化時同步更新 `docs/` 或 README。
- 引用其他 PR 時附上標題或一句話摘要，不要只寫裸編號 `#123`。
- 標題和內文不寫 `Co-Authored-By` 之類的代理署名尾注。

## 文件

| | |
| --- | --- |
| [部署](https://suink.github.io/Diana/deploy.html) | 各種安裝方式、伺服器部署、首次登入 |
| [設定](https://suink.github.io/Diana/configuration.html) | 通道接入、模型分配、群組策略、內建能力、安全邊界 |
| [實作](https://suink.github.io/Diana/implementation.html) | 架構、訊息決策鏈路、記憶分層 |
| [鏈路](https://suink.github.io/Diana/pipeline.html) | 回覆觸發與斷線補拉、回覆流程、Agent 執行、瀏覽器機制、傳送前審核（含流程圖） |
| [記憶檢索](docs/memory-recall.md) | 長期與跨平台召回、關聯擴展、按需查閱和隱私邊界 |
| [外掛與訂閱](docs/plugin-sharing.md) | 全域共享設定、舊設定遷移與跨機器人多目標通知 |
| [維運](https://suink.github.io/Diana/operations.html) | 更新回滾、日誌備份、故障排除 |
| [線上展示](https://suink.github.io/Diana/demo/) | 真實控制台 + 模擬資料，隨便點 |

## 交流

有問題、想法或想曬曬你的機器人，歡迎加入 [QQ 交流群 1127671893](https://qm.qq.com/q/4o6zEBs4h2)，也可以提 [Issue](https://github.com/SuInk/Diana/issues)。

## 致謝

感謝以下開源專案。

- [pi-extension-telegram-agent](https://github.com/mizorewww/pi-extension-telegram-agent)
- [MaiBot](https://github.com/Mai-with-u/MaiBot)
- [ChatLuna](https://github.com/ChatLunaLab/chatluna)
- [ChatLuna Character](https://github.com/ChatLunaLab/chatluna-character)

## 授權條款

`Limited Redistribution License (SuInk)`，禁止商業使用。[第 5 條（NO CLAUDE）](./LICENSE) 排除對 Anthropic 及其關聯企業的授權。一般使用者仍可為自己獲准的用途串接 Claude 或使用 Claude Code。
