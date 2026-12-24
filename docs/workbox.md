# 工作区容器（work box）

`bash` 在一个常驻的 Docker 容器里用 bash 运行命令，主人、管理员和群成员用同一个工具，所有会话共用这一个容器，每个会话在里面有自己的目录和 uid。做法照雨夹雪（mizorewww/pi-extension-telegram-agent）的 `src/sandbox/box.ts`：容器负责隔离，容器里没有任何机密，弄坏了重置即可。

机器人设置里的「工作区容器」（`agent_box_access`）有三档：**仅主人**（默认，升级后主人原来的 `bash` 继续可用）、**所有人**（群成员也能用，同一个群共用一个工作区目录）、**关闭**。安全模式下哪一档都不提供；这台机器没有可用的隔离运行时时也不提供，设置页会写明原因。

## 容器长什么样

- **粒度**：整台机器一个容器 `diana-sandbox`、一个命名卷 `diana-sandbox`，挂在 `/work`。每个会话范围（机器人 × 平台 × 群或私聊对象）在卷里有自己的目录 `/work/s-<哈希>`，归一个专属 uid（从 10000 起分配，一个范围一个、永不复用），权限 `0700`；`/work` 本身归 root、`0711`，各范围进得去自己的目录，列不出、读不到、写不进别人的，也不能在 `/work` 下直接建文件。范围和 uid 的对应记在宿主机工作目录的 `.diana/box-scopes.json` 里，不放卷里：放在容器里的话，任何范围都能改它把自己指到别人的 uid 上。
- **磁盘上限**：每个范围目录单独有一个大小上限，是机器人设置「工作区磁盘上限」（`agent_box_disk_limit_mb`），默认 5120 MB，最小 100 MB，范围目录里 `.output` 的命令输出也算在内。Docker 的 local 卷驱动没有通用的大小配额，所以由 Diana 在容器里自己管：每条命令开始前用 `du` 看一次，已经超限就先清掉可重新下载的包缓存（uv、pip、npm、rattler）再看一次，仍超限才不执行；命令运行中每 3 秒 `du` 一次，超限就停掉整条命令；`ulimit -f` 再兜住单个文件；文件工具写入前也先看剩余空间，写入会超限时同样先清缓存，还不够才整次拒绝。清缓存不动装好的包、虚拟环境和项目；本会话还有命令或后台进程在跑时不自动清，因为它们可能正在用缓存。超限时工具结果写明用了多少、上限多少、占用最大的几个目录，并告诉主人可以只清缓存或回收站、调高上限，或者备份后清空工作区。按间隔检查意味着一条命令在两次检查之间最多能多写几秒钟的量，不是精确到字节的配额。
- **资源占用**：所有会话共用一个容器，最多 2 GB 内存、2 核、256 个进程；每个范围的进程数另按 uid 限成容器上限的一半（`ulimit` 的 NPROC），一个范围的失控并发占不满整个容器。代价是资源不再按会话隔开：一个会话跑很重的命令（比如转长视频、装大依赖）会拖慢同时在跑的其他会话，内存超限时容器里的命令会被一起杀掉。卷大小不设总上限，只按范围限。
- **生命周期**：有人用的时候才启动；所有范围都空闲 15 分钟后删掉容器、保留卷，下次用时重建，各范围目录里的东西还在。每次用之前检查容器在跑、镜像对得上，不对就删掉重建（`docker run --detach … sleep infinity`），先写防火墙，再以 root 把 `/work` 收成 `0711`；一个范围第一次在这个容器里用时，root 只建 `/work/s-<哈希>` 这一层、交给范围 uid，里面的 `.home`、`.output`、`tmp` 由范围 uid 自己建，root 不碰范围 uid 能控制的任何路径。防火墙规则活在容器的网络命名空间里：Diana 记下写规则时容器的 ID 和启动时间，复用前比对，容器被外部重启过或者是上一次运行留下的，就先重写规则再用。网络模式、内存、CPU、进程数和当前配置对不上时也删掉重建。空闲回收在动手前会在锁内再确认一次没有任何范围的命令正在跑。`DIANA_BOX_*` 设置改了要重启 Diana 才生效。
- **隔离参数**：`--cap-drop ALL --cap-add CHOWN --cap-add DAC_OVERRIDE --cap-add FOWNER --security-opt no-new-privileges --read-only --init`，`/tmp` 是 256 MB tmpfs，内存 2 GB、2 核、256 个进程。留下的三项能力只给 Diana 自己以 root 进容器建范围目录用：命令一律以范围 uid 运行，Docker 不给非 root 用户任何能力，`no-new-privileges` 又挡住 setuid，命令里 `/proc/self/status` 的 `CapEff` 是全 0。不挂任何宿主目录、不挂 docker socket；容器本身不带环境变量，`HOME`、`TMPDIR`、`UV_CACHE_DIR`、`NPM_CONFIG_PREFIX`、`PATH` 在每次 exec 时按范围给，都指向范围自己的目录。`--init` 是 Diana 加的：超时被杀的后台进程要有人回收，否则僵尸会占满进程数。
- **联网**：默认开。容器接在专用 bridge 网络 `diana-sandbox` 上，和别的 compose 网络隔开。每次起容器时，Diana 另起一个一次性容器，只带 `NET_ADMIN`，进入 box 的网络命名空间写出站规则：回环（Docker 内置 DNS `127.0.0.11`）放行，`10/8`、`172.16/12`、`192.168/16`、`100.64/10`（Tailscale）、`127/8`、`169.254/16`、`198.18/15`、组播和 IPv6 的 `fc00::/7`、`fe80::/10` 一律拒绝；原生部署时宿主机自己网卡上的地址（包括公网 IPv4 和全局 IPv6）也按单个地址拒绝。规则用 `iptables-restore` / `ip6tables-restore` 一次性替换整张 filter 表，重写时不会有出站全开的间隙。宿主内核写不了 IPv6 规则时（没有 ip6tables 能用的表），Diana 用 `--sysctl net.ipv6.conf.all.disable_ipv6=1` 关掉容器里的 IPv6 重建，之后只靠 IPv4 规则。box 自己没有 `NET_ADMIN`，改不了规则；规则写不上时容器会被删掉，不会留下一个没有防火墙的联网容器。
  **限制**：Diana 自己跑在容器里（Docker 部署）时看不到宿主机的网卡，宿主机的公网地址不在拒绝名单里。宿主机上监听在公网地址的服务需要部署方自己用宿主防火墙挡住 rootless Docker 的出口（slirp4netns 默认已经挡住宿主回环）。
  这一层是雨夹雪没有的：它跑在 Linux rootless Docker 上，slirp4netns 默认就访问不到宿主回环；Docker Desktop 的容器却能经 `host.docker.internal` 直接访问宿主机 127.0.0.1 上的 WebUI、OneBot、VNC 等服务。
- **命令**：`bash -c`，以范围 uid 运行，工作目录是范围目录（工具结果里的 `cwd`），stdout 和 stderr 合并。超时默认 180 秒，最长 30 分钟；到点由容器里的 GNU `timeout` 杀掉整个进程组（退出码 124 报超时；137 是被 SIGKILL，耗时到了超时时间的算超时，没到的比如内存超限不算），调用被取消时 Diana 按记下的进程组号杀掉；服务重启、更新时不杀，命令留在容器里跑完，退出码写进日志旁的 `.exit` 文件，重启后续跑的那一轮接上它的日志和退出码（见 [重启与在途轮次](restart-in-flight-turns.md)）。完整输出直接写进范围目录的 `.output/`，只留最新 20 份，还在跑的命令的那份不删；Diana 只读回尾部窗口，照工具结果的统一规则按整行分页，放不下时写明一共多少行、给了哪几行、全文路径和续读方式。
- **工作区就在容器里**：容器可用、这台机器人的「工作区容器」不是「关闭」时，范围目录就是这个会话的工作区：
  - `read`、`write`、`edit` 读写这里。能用工作区 `bash` 时，列目录、搜索、整理和解压交给它。没有工作区命令权限时，按原权限提供 `list_files`、`grep`、`find_files`、`manage_files` 和 `extract_archive`。
  - 下载只选一个来源。聊天附件用 `download(message_id="42")`，MCP 产物用 `download(media_id="…")`，平台头像用 `download(avatar="…")`，只看画面用 `read(avatar="…")`，不用下载。公网文件用 `download(url="https://example.org/image.webp")`，走全局网络代理，防盗链的处理和下面 `send` 的 `url` 一样；普通文件或批量下载有 `bash` 时也可以用 `curl`（容器出网不走全局代理）。等返回 `path`、`size`（字节）、`mime` 后，按实际路径使用文件。下载的附件、生图和 SVG 落盘、子任务产物、`browser_screenshot` 截图、代码模式放不下的完整输出也都存在这里。
  - `send` 的 `files`、`render`、`send_attachment`、`view_image`、动态配图从这里取文件。

  批处理、数据计算后绘图、转码和复杂合成优先用可用的 `bash`，按工作区相对路径读写。已生成的图片或文件可用 `send(files=[{"path":"outputs/chart.png","as":"photo"}])` 直接交付。只是把网上的图片或文件发出去，用 `send(files=[{"url":"https://example.org/image.webp","as":"photo"}])`，不用先存；遇到防盗链会自动补来源页 `Referer` 和浏览器 `User-Agent` 重试一次，也可以在 `headers` 里自己填，`Cookie`、`Authorization` 不接受。要发原文件用 `as="document"`。数据已知的常规图表直接用 `render`，已有源码文件需要渲染时传 `source_type="path"` 和 `source`。

  「仅主人」和「所有人」只决定谁能跑 `bash`：群成员不能跑命令时，存的文件也进本群的范围目录，本群的人共用，别的群和私聊看不到，不再需要旧版按文件登记的群访问记录。

  文件工具以范围 uid 在容器里执行，每个目标先取真实路径、确认仍在本范围目录内，指向容器 `/tmp` 或别的范围的软链接读写不了。路径写相对路径或 `/work/...` 都行，老写法 `/work/<文件>`（以前每个会话的根就是 `/work`）按本范围目录下的同名文件算。

  容器关闭或 Docker 不可用时，工作区照旧是宿主工作目录：主人看得到整个工作目录，群成员只能用本群保存过的文件（`downloads/groups/<群>/`，按内容哈希登记），`read` 和 `send` 的 `files` 都按这个规则。列目录、搜索和写入仍然仅主人。

  **已知边界**：
  - 跨会话取文件（主人在私聊里用群里存的东西）要等全局文件索引，在此之前只看得到本会话的。
  - WebUI 的「文件」页还只显示宿主工作目录。
  - 升级前存在宿主工作目录里的文件不会搬进容器，在宿主上原样保留。
- **删除和恢复**。在工作区的交互式 `bash` 里直接运行 `rm -- "路径"`，文件会移到 `.trash/`。按输出的路径用 `mv` 恢复。回收站仍占用磁盘空间。直接调用系统删除程序或在其他脚本里删除文件可能永久删除数据。
- **定期清理**。启动时和之后每 24 小时，各会话的 `tmp/` 超过 1 天、`downloads/` 超过 7 天、`outputs/` 超过 30 天的文件，以及回收站里超过 7 天的内容会永久删除，和宿主工作目录的保留时长一致。按文件状态的改动时间（ctime）算，不看修改时间：解压出来的旧文件不会刚落地就过期。`keep/` 和其他目录（项目、装好的包）不动。会话里还有命令或后台进程在跑时，这一轮整个跳过这个会话。`tmp/`、`downloads/`、`outputs/` 下的某个目录里有项目标志（`.git`、`package.json`、`pyproject.toml`、`requirements.txt`、`go.mod`、`Cargo.toml`、`Makefile` 等）时整个目录不清；认不出标志的脚本和资料照常按期清，要留的放到 `keep/` 或这几个目录以外。
- **长期保存**。主人可用 `download(message_id="42", keep=true)` 保存附件。已有文件可用 `mkdir -p "$DIANA_KEEP" && cp -n outputs/poster.png "$DIANA_KEEP/"` 保存。交互式命令执行后会同步本机器人的长期区索引。群内工作区由同群成员共享，请勿在其中存放私密文件。
- **只清一部分**。机器人主人可调用 `sh_reset(scope="cache")` 或发送 `/box clean cache` 只清包缓存（会先停止本会话的进程），用 `scope="trash"` 或 `/box clean trash` 只清空回收站，其他文件不动。
- **重置**。只有机器人主人可调用 `sh_reset` 或发送 `/box reset`，这会停止本会话的进程，永久清空本会话的工作区，包括长期区和回收站，其他会话不受影响。主人发送 `/new` 时也会清空工作区，管理员发送 `/new` 时保留文件。
- **镜像**：`deploy/box/Dockerfile`，编进程序里。第一次使用时 Diana 在本机执行 `docker build`，标签是 `diana-sandbox:<Dockerfile 哈希前 12 位>`，所以 Dockerfile 一改就会重建镜像和容器。镜像约 2 GB：Node 24、uv、Python（含 PIL、numpy、requests）、git、curl、ripgrep、fd、sqlite3、ffmpeg、ImageMagick、poppler、Chromium 和 CJK 字体。`pip`、`npm`、`uv` 装的东西落在范围目录的 `.home` 里，清空该范围时一起删掉。

## 从旧版升级

旧版每个会话一个容器 `diana-box-<哈希>`、一个卷 `diana-work-<哈希>`。升级后 Diana 在后台把每个旧卷的内容并进共享卷里对应的范围目录（不覆盖迁移前范围里已经写过的文件），交给范围 uid，然后删掉旧容器和旧卷（旧版的专用网络 `diana-box` 和旧镜像 `diana-box:<哈希>` 不再使用，留着无害，可以手动 `docker network rm diana-box`、`docker image rm`）；旧容器里还有命令在跑时等下一分钟再搬。迁移在一个不联网、只挂这两个卷的一次性容器里做。这段迁移代码自 2026-11 起保留 6 个月。

## 各平台

| 部署方式 | 能不能用 | 说明 |
| --- | --- | --- |
| macOS 原生 | 能 | Docker Desktop、colima、OrbStack 都行，守护进程在虚拟机里。宿主回环由上面的防火墙挡住。注意虚拟机不是一道完整的墙：Docker Desktop 默认把 `/Users` 共享进虚拟机，容器逃逸到虚拟机后能读写宿主的 `/Users`。box 本身不挂任何宿主目录，这只在出现容器逃逸漏洞时才有影响。 |
| Linux 原生 | rootless Docker 才能用 | 照雨夹雪，`docker info` 的 SecurityOptions 里必须有 `rootless`。root 守护进程的 socket 等于宿主 root 权限，Diana 不用它。Diana 依次尝试 `DIANA_BOX_DOCKER_HOST`、docker CLI 的默认连接（`DOCKER_HOST`、`DOCKER_CONTEXT` 或当前上下文）和 `$XDG_RUNTIME_DIR/docker.sock`。 |
| Docker 部署 | 挂上 rootless socket 就能用 | 发布镜像带 docker CLI，默认连 `unix:///run/diana-box/docker.sock`。把宿主机上 rootless Docker 的 socket（一般是 `/run/user/<UID>/docker.sock`）挂到这个路径即可，属主不是 root 时入口脚本会把 socket 的属组加给容器里的 diana 用户，见 `docker-compose.yml` 里的注释。没挂时不提供 `bash`。**挂上之后，Diana 容器里跑的所有代码（包括插件和编码代理）都能控制那个宿主用户**：rootless Docker 的 socket 等于那个用户的权限，所以要给 rootless Docker 单独建一个不放别的东西的宿主用户。不要挂 Linux 宿主的 `/var/run/docker.sock`：那是 root 守护进程，Diana 会拒绝，入口脚本也不会给它加组。例外是 Docker Desktop：它的 `/var/run/docker.sock` 通往虚拟机里的守护进程，Diana 会接受，这时 Diana 容器能控制整个 Docker Desktop 虚拟机（也就能碰到共享进虚拟机的 `/Users`）。宿主机公网地址不在拒绝名单里，见上面「联网」的限制。 |
| Termux | 不能 | 没有 Docker，不提供 `bash`。 |
| Windows | 能 | Docker Desktop。 |

用不了时不会退回宿主机执行，`bash` 直接不提供；启动日志会写明原因。

## 部署方的环境变量

| 变量 | 默认 | 作用 |
| --- | --- | --- |
| `DIANA_BOX_DOCKER_HOST` | 原生部署为空（用 docker CLI 的默认连接，Linux 再试 rootless socket）；Docker 发布镜像为 `unix:///run/diana-box/docker.sock` | 只认本机 socket（`unix://`、`npipe://`），远端守护进程不用 |
| `DIANA_BOX_IMAGE` | 内置镜像 | 自定义镜像需要部署方自己先构建好；防火墙容器要用镜像里的 `iptables` |
| `DIANA_BOX_MEMORY` | `2g` | 所有会话共用这一份 |
| `DIANA_BOX_CPUS` | `2` | |
| `DIANA_BOX_PIDS` | `256` | |
| `DIANA_BOX_NETWORK` | 开 | 设成 `off` 时用 `--network none`，不再写防火墙 |

## 安全边界

- 容器里只有用户主动放进来的东西：聊天附件和命令自己下载的文件。Diana 的数据库、配置、API Key、Cookie、MCP 配置、编码代理登录态都不会进去。
- 同一个群的人共用一个范围目录，能看到彼此留在里面的文件。这是雨夹雪的设计。不同群、不同私聊之间靠范围 uid 和 `0700` 目录隔开，看不到彼此的文件；但共用一个容器，`/proc` 里能看到别的范围正在跑的进程的命令行，命令行里不要放敏感内容。
- `bash` 命令要往 catbox、tmpfiles、imgur 这类公共托管站传文件时不执行，并把原因告诉模型；发消息的人（包括主人）在这条消息里点名了那个站才放行，从这些站下载不受影响。它看的是命令写法和一份站点名单（`model/agent/public_upload.go`），先把上传写进脚本文件再运行、或者传到名单外的站，拦不住。
- 要在宿主机上做的事（改 Diana 的文件、跑宿主机上的脚本、访问内网）走 `host_access`，执行前要过审核。
- install_package 和插件声明的脚本、MCP 不在容器里运行，在宿主机上运行，有沙盒就套沙盒，见[扩展](extensions.md)。
