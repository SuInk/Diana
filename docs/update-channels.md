# 更新通道

在 WebUI 版本面板中选择更新通道，设置会保存在数据库中，重启后继续生效。旧配置默认使用 Release。

切换通道前会弹出确认：切到 Beta 或 Canary 时说明会收到哪些预发布版本，开启了自动安装时额外提醒会自动装上；切回 Release 时说明不会自动降级。版本面板的版本历史只列出所选通道能更新到的版本，规则与服务端挑选更新候选相同，当前运行的版本始终保留。

| 通道 | 可接收的版本 |
| --- | --- |
| Release（默认） | 正式版，例如 `v0.8.127` |
| Beta | Beta 测试版、RC 候选版及正式版，例如 `v0.8.127-beta.1`、`v0.8.127-rc.1`、`v0.8.127` |
| Canary | 以上全部，再加每次合并到 main 自动构建的 Canary 版，例如 `v0.8.128-canary.3` |

Canary 未经人工验证，适合想第一时间用上刚合并改动的实例。旧版客户端不认识 Canary 通道，需要先升级到支持它的正式版再切换。

RC 只是可选的预发布阶段，不是独立的更新通道。通常直接从 Beta 发布正式版即可。

检查更新、手动下载、后台自动下载和安装都使用所选通道，在最近 30 条 Release 中按版本号选择最新的匹配版本。版本先比较主、次、修订号，同一基线按 `beta.2 < beta.10 < canary.1 < rc.1 < 正式版` 排序，构建元数据不影响排序。草稿和其他未支持的预发布标签不作为更新候选。

切换通道不会自动降级。例如当前运行 `v0.8.128-beta.1`，正式版只有 `v0.8.127`，切回 Release 后会等待更高版本；需要立即退回时可使用现有的稳定版回退入口。切换后必须重新检查，其他通道已下载的包不能直接通过普通安装入口安装。后台更新执行期间修改策略会提示稍后重试。

回退范围固定为 GitHub 最新 5 个稳定 Release，当前版本和较新版本也占名额；只能回退到其中比当前版本旧的版本，不会按当前版本向前补足 5 个旧版本。Beta、RC 和 Canary 不占稳定版名额。

WebUI 回退会在切换版本前关闭并保存自动下载、自动安装策略，重启后继续保持关闭，避免刚回退就再次自动升级。后台更新执行期间不能同时回退；策略保存失败时不会启动回退。切换版本失败后自动更新也保持关闭，需要时手动重新开启。

完整包升级和回退由独立辅助进程执行。辅助进程先等旧服务正常退出，15 秒后仍未退出则强制终止，再最多等待 5 秒确认退出；未确认退出时不会替换程序或备份数据库。随后按原有流程安装、启动并检查健康状态，启动检查失败则尝试恢复旧版本。强制终止会中断尚未完成的请求。这项保护需要当前安装版本已包含该逻辑；从不支持的旧版本首次升级时，若退出卡住仍需手动结束旧进程。Docker 更新和普通重启不使用这条完整包安装流程。

自动下载、自动安装仍由各自开关控制。源码构建仍需显式选择切换。Docker 一键安装默认配置独立更新助手：WebUI 的手动更新按钮会请求助手拉取镜像并重建容器，「自动安装并重启」开关默认关闭，开启后后台每 30 分钟检查一次；未安装助手时仍由部署环境更新镜像。GitHub 不可用时现有静态清单回退可能只包含正式版，不能保证发现最新 Beta；恢复连接后重新检查。

WebUI 里下载、安装或请求 Docker 更新失败时，失败提示下方会附一条手动更新命令并可一键复制：完整包部署按当前系统给 README 的一键安装命令（macOS/Linux Shell、Termux、Windows PowerShell 三选一，一键命令只装最新正式版），Docker 部署给 README 的 Docker 命令，并写出与所选通道一致的 `DIANA_IMAGE`（`latest`、`beta` 或 `canary`，沿用 `-slim`）。源码部署不给。命令只在 `webui/system_update_manual.go` 维护，测试逐字核对 README。

## 发布

### Canary

每次推送到 main（即 PR 合并）时，CI 自动发布 Canary，无需改 `model/version/VERSION` 或手动打标签。版本号取最新正式版的下一个修订号，序号取该基线已有 Canary 的最大值加一：最新正式版为 `v0.8.127` 时，依次发布 `v0.8.128-canary.1`、`v0.8.128-canary.2`……发布 `v0.8.128` 后从 `v0.8.129-canary.1` 重新开始。

Canary 标签由 CI 在合并提交上创建，标记为 GitHub Prerelease，不设为最新 Release；产物和校验流程与正式版相同。更新说明只写提交和改动摘要，不走 AGENTS.md 里正式版的中文说明流程。手动推送的 `-canary.N` 标签会被 CI 拒绝。发布正式版时，CI 会删除基线不高于该正式版的 Canary Release 及其标签，避免它们占满更新器查看的最近 30 条 Release；手动发布的 Beta 和 RC 不受影响。

按版本排序，Canary 高于同一基线的 Beta。Canary 通道的实例已经运行 `v0.8.128-canary.5` 时，之后手动发布的 `v0.8.128-beta.1` 不会被安装；它会继续接收更高的 Canary、RC 和正式版。

### Beta、RC 与正式版

普通更新继续只递增 patch。以最新正式版 `v0.8.126` 为例：

1. 将 `model/version/VERSION` 更新为 `v0.8.127-beta.1`，完成验证和 PR 合并后，从默认分支的合并提交创建同名标签。
2. 后续测试版使用 `v0.8.127-beta.2` 等标签。需要候选阶段时可用 `v0.8.127-rc.1`。
3. 发布正式版时将源码版本改为 `v0.8.127`，按相同的验证和合并流程发布。每次标签必须与源码 VERSION 完全相同。

CI 自动将 Beta/RC 标记为 GitHub Prerelease，不设置为最新正式 Release；完整包和 latest.json 与正式版使用相同的构建和校验流程。latest.json 包含 prerelease 标记。中文更新说明、平台产物检查和下载校验仍按 AGENTS.md 发布要求完成。

### latest.json 的平台规则

每个版本的 `packages` 写明各平台怎么更新，WebUI 里的更新器照着走，不再从包名推：

```json
{"os": "windows", "arch": "amd64", "asset": "diana-windows-amd64.exe", "sha256": "e703…e227",
 "format": "exe", "install_as": "diana.exe"}
{"os": "linux", "arch": "amd64", "asset": "diana-linux-amd64.tar.gz", "sha256": "b13f…ce8f",
 "format": "tar.gz", "binary": "diana-linux-amd64/diana", "install_as": "diana"}
{"os": "linux", "arch": "amd64", "asset": "diana-linux-amd64", "sha256": "5c2a…91d0",
 "format": "exe", "install_as": "diana"}
{"os": "darwin", "arch": "arm64", "asset": "diana-macos-arm64.zip", "sha256": "7d41…0b2e",
 "format": "app.zip", "binary": "Diana.app/Contents/MacOS/diana", "install_as": "diana"}
```

- `asset`：要下载的文件，必须出现在同一版本的资产列表里，下载地址取自资产列表，不拿规则拼。
- `sha256`：包的摘要。新程序和一键安装脚本只从这里取；过渡期另发的 `SHA256SUMS` 只给旧版更新器用；GitHub 的 Release 页面也会给每个文件显示 sha256，手动下载可以对照。较早的版本没有这个字段，更新器退回去读当时发的 `SHA256SUMS`。
- `format`：`exe` 是程序本身（Windows 的 `.exe`，macOS、Linux、Termux 不带扩展名），下载后补上执行位、改名替换；`tar.gz` 解压后取 `binary` 指的文件，同目录的 `run.sh`、`README.txt` 一并更新；`app.zip` 是签好名、公证过的 macOS `Diana.app`，程序装在 `.app` 里时整个 bundle 一起换（只换程序会让签名失效），一键安装目录里旁边那份程序本身也跟着换，`install_as` 不参与改名；程序不在 `.app` 里时只取 `binary` 指的程序本身。Developer ID 签名的 bundle 换好后不再 ad-hoc 重签，更新助手也是整份 bundle 的拷贝，带着同一个 Team 的签名去替换。从「下载」里直接打开、被系统挪到临时位置运行（App Translocation）的 Diana.app 不支持自更新，要先拖进「应用程序」。
- `install_as`：装好后的程序名。和当前安装的程序名不同时，更新器顺带改名（`model/updater/release_rename.go`）：
  - 新程序装到新名字上，旧程序挪进本次备份；
  - 旧名字的位置留一个指向新程序的软链接，手写的启动脚本、PATH 里的 `diana` 命令照常能用（`.app` 里和 Windows 上不留，见下）；
  - 一键安装生成的启动入口里的旧名字换成新名字：`start-installed.sh`、`.app` 的 `Info.plist`、Windows 的 `diana.cmd`、`run.bat`；
  - 健康检查不过时，程序、软链接和启动入口一起回滚。

  `.app` 里不留软链接，因为会破坏整包签名；装在 `.app` 里却找不到旁边的 `start-installed.sh`（不是一键安装的）时拒绝改名，提示重跑一键安装。Windows 普通用户建不了软链接，只改 `diana.cmd` 和 `run.bat`，其他指向旧 `.exe` 的快捷方式要手动改。macOS 按路径记的授权（手动部署跑裸程序时）会跟着新路径失效，要在控制台重新请求授权；一键安装的 `.app` 按 identifier 记，不受影响。

  这套迁移从带它的版本起才有：更早的更新器遇到改名仍会拒绝，所以改名版本必须等用户先自动升到带迁移的版本之后再发。

同一平台可以列多条规则：v0.9.19 及更早的更新器只取第一条，之后的更新器取最后一条格式认得的。换格式时把旧格式排前面、新格式排后面，新旧更新器各取各的。macOS、Linux、Termux 改发程序本身后就是这样过渡的：清单里先列 `tar.gz`、再列程序本身；v0.9.19 及更早的更新器装程序本身时不补执行位，只能继续取 `tar.gz`。等用户都升过带新规则的版本，再删掉 `tar.gz` 和它的规则。macOS 的 `app.zip` 排在程序本身后面：认得它的更新器装在 `.app` 里时整个换，不认得的旧更新器跳过它、照旧取程序本身。

清单没有本平台的规则（较早的版本）时，按 `diana-<系统>-<架构>` 的命名约定找包。以后改包名或格式，只改 CI 里生成清单的那一段，已装好的更新器不用跟着改。

Docker 保留每个完整版本标签（及对应的 `-slim` 标签）。正式版更新 `latest` / `latest-slim`，Beta 和 RC 更新 `beta` / `beta-slim`，Canary 更新 `canary` / `canary-slim`；预发布不会覆盖 latest。需要修正或回退 `latest` / `latest-slim` 时，手动运行 `Docker Retag Latest` 工作流并填入已发布的正式版标签，它会把两个标签重新指向该版本的完整版和 slim 镜像，不重新构建。默认安装脚本仍安装正式版，完整包用户安装后可在版本面板切换 Beta；Docker 用户使用 `ghcr.io/suink/diana:beta`、`ghcr.io/suink/diana:canary` 或具体版本标签。启用更新助手后，镜像由宿主机侧助手拉取并重建；否则仍由原部署环境更新。

安装脚本 `scripts/docker.sh` 只在完整版和 slim 之间做选择（交互时提问，非交互默认完整版，`DIANA_VARIANT=full|slim` 可预先指定），通道固定为 Release。选定的镜像写进部署目录 `.env` 的 `DIANA_IMAGE=`，脚本重复执行不会覆盖已有取值；换通道同样改这一行，例如 `DIANA_IMAGE=ghcr.io/suink/diana:beta-slim`。

Docker 一键安装脚本默认生成内部令牌并加载 `docker-compose.update.yml`；已有部署须在原目录重跑同一安装命令，手工 Compose 部署须由宿主机配置助手。可用 `DIANA_DOCKER_SELF_UPDATE=0` 省略或关闭助手。助手只监控带标签的 Diana 容器，Docker socket 不挂给主程序，HTTP 接口不映射宿主机端口。WebUI 通道必须与 `DIANA_IMAGE` 的滚动标签一致；`latest` 仅接正式版，`beta` 对应 Beta/RC，`canary` 对应 Canary，`-slim` 同理。固定版本标签不自动前进。若 Beta/Canary 通道当前最新候选是正式版，旧的 `beta`/`canary` 标签并不因此前进，版本面板会拒绝将该候选误报为可安装；要切到正式版需在部署目录改用 `latest` 后重建。Docker 镜像更新不会像完整包更新那样在健康检查失败时自动回退，需在部署主机固定旧版本标签并重建。启用助手会授予它对宿主机 Docker 的控制权，应只在可信部署中使用。

## 发布产物

发版时核对产物用，改产物矩阵时同步更新这里。

- Release 必须包含各支持平台的下载文件和自更新清单 `latest.json`，新程序和一键安装脚本统一从 `latest.json` 取 SHA-256 与安装名。过渡期另发旧版自更新器用的 `diana-windows-amd64.zip` 和 `SHA256SUMS`，当前 CI 的预期资产数量为 16（5 个 macOS/Linux/Termux 单个程序 `diana-macos-amd64`、`diana-macos-arm64`、`diana-linux-amd64`、`diana-linux-arm64`、`diana-android-arm64`；2 个 macOS 签名 `Diana.app` 包 `diana-macos-amd64.zip`、`diana-macos-arm64.zip`；`diana-windows-amd64.exe`；过渡用的 5 个 `.tar.gz` 完整包、`.zip` 和 `SHA256SUMS`；`latest.json`）；若工作流调整了产物矩阵，应按工作流重新计算。
- 完整包统一使用 `diana-<系统>-<架构>.tar.gz`，包内只放一个 `diana`，不附带 `diana-webui-<系统>-<架构>` 兼容副本；Windows 直接发布 `diana-windows-amd64.exe`，macOS、Linux、Termux 直接发布不带扩展名的程序本身，卸载脚本都编在程序里（一键安装的 `run.sh` 由安装脚本生成）。`.tar.gz` 完整包现在都是过渡产物：v0.9.19 及更早的更新器只取清单里本平台第一条规则、装程序本身时不补执行位，所以 `latest.json` 里同一平台先列 `.tar.gz`、再列程序本身，新更新器取最后一条认得的规则。过渡期（CI 里标 LEGACY 的部分，几个版本后删）照旧给旧版自更新器发 `diana-windows-amd64.zip`、`SHA256SUMS`，包里保留 `frontend-next/dist`；`v0.9.10` 起的控制台可在 WebUI 里直接自动升级并迁移改名（`diana-webui` → `diana`），`v0.9.9` 及更早版本请重跑一键安装或手动安装。删掉过渡产物的那个版本，发布说明必须写明哪些旧版本要先重跑一键安装。
- `latest.json` 的 `packages` 必须为每个平台写明更新规则（`asset`、`sha256`、`format`、`binary`、`install_as`），自更新器照它下载和改名，格式见上文「latest.json 的平台规则」。改包名或格式时只改 CI 里生成清单的那一段，不在更新器里加兼容分支。程序改名（`install_as` 变化）由更新器统一迁移：新程序换名落地、旧名留兼容软链接、一键安装的启动入口同步改名，失败整体回滚，见 `model/updater/release_rename.go`；发改名版本前，确认用户已经能自动升到带这套迁移的版本，并在发布说明里写明从哪个版本起才能自动升级。
- 面向用户的 macOS 文件名使用 `macos` 而非 `darwin`，例如 `diana-macos-arm64`；内部 Go 交叉编译继续使用 `GOOS=darwin`。
