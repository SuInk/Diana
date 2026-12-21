# syntax=docker/dockerfile:1

# Copyright (c) 2025-now SuInk.
# Licensed under the Limited Redistribution License in the repository root.

FROM --platform=$BUILDPLATFORM node:22-alpine AS frontend-next
WORKDIR /src/frontend
COPY frontend/package*.json ./
RUN npm ci
COPY frontend/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.28rc1-alpine AS backend
ARG BUILD_VERSION=dev
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN sh scripts/sync-models-dev.sh
# 前端编进二进制，镜像里和发布包一样只有一个程序。
COPY --from=frontend-next /src/frontend/dist/ ./cmd/diana/webdist/
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -X main.buildVersion=${BUILD_VERSION}" -o /out/diana ./cmd/diana

# 随镜像发布的 yt-dlp：同样只收官方产物并校验 SHA-256。不用发行版的包是因为
# 它必须新——Debian stable 把它冻在发布那天的版本，视频站解析会成片失效。
FROM --platform=$BUILDPLATFORM debian:bookworm-slim AS yt-dlp
ARG TARGETOS
ARG TARGETARCH
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*
COPY scripts/fetch-yt-dlp.sh /usr/local/bin/fetch-yt-dlp.sh
RUN /usr/local/bin/fetch-yt-dlp.sh "${TARGETOS}" "${TARGETARCH}" /out

# 两个运行时变体共用的基础。
#
# 底座是 Debian 12（bookworm）而不是 Alpine，换过来是为了 glibc：WebUI 会在容器里
# 装编码 CLI 和 npm 包，musl 下预编译产物和原生模块经常要自己编、甚至跑不起来；
# glibc 还让「无包管理器时改用 Chrome for Testing 下载」那条路在容器里也成立。
#
# 具体用 node 官方镜像而不是 debian:bookworm-slim：Node 由官方镜像钉版本（Debian
# stable 自带的是已经 EOL 的 18），npm 也一并带好，省掉自己加第三方源。剩下那些
# 跟着上游节奏走的工具同样不用发行版的包：yt-dlp 在上面的构建阶段按版本+SHA-256 取
# 官方产物。Chromium 则用 Debian 的——安全团队一直在回填新版本（bookworm 上就是 153）。
#
# ca-certificates 供 Go 进程访问 HTTPS API；fontconfig 是渲染出图的基础；
# bubblewrap 是 Agent 执行本地命令时的沙盒——装了它不代表一定能用：容器默认的
# seccomp 或 AppArmor 策略常常禁掉非特权用户命名空间，运行时会实际试跑一次再决定
# 用不用；但不装则连试的机会都没有，命令只能以主进程权限裸跑。
# tini 做 PID 1：Chromium 的子进程退出后会过继给 PID 1，diana-webui 不负责回收它们，
# 没有 init 时每次网页渲染都留下一串僵尸进程。-s 让它在外面又套了一层 init
# （docker run --init）时也以 subreaper 身份照常回收。
FROM node:24-bookworm-slim AS runtime-base
WORKDIR /app
# data 预建并交给运行用户，容器不挂卷也能直接跑。所有要持久化的东西（数据库、
# 日志、可选的 config.yaml、插件、登录态、升级备份）都在 /app/data 下，只挂这一个目录。
# git 供 WebUI 安装的编码 CLI（Codex 等）运行；运行用户的 home 放在数据目录下，
# 挂卷后 CLI 的设备登录态能跨容器重建保留。
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates fontconfig git bubblewrap tini \
    && rm -rf /var/lib/apt/lists/* \
    && useradd -M -d /app/data/home -u 10001 diana \
    && mkdir -p /app/data/home \
    && chown -R diana:diana /app/data
# 入口以 root 起步，把挂进来的 data 交给 diana 后再降权启动主程序。
# 不能直接 USER diana：Linux 上 bind mount 自动建出来的宿主机目录归 root，
# diana 写不进去，SQLite 和日志都起不来。
COPY --chmod=0755 scripts/docker/entrypoint.sh /usr/local/bin/diana-entrypoint
# docker exec <容器> diana <命令> 直接可用，root 身份执行时自动降权到 diana。
COPY --chmod=0755 scripts/docker/diana-cli.sh /usr/local/bin/diana
# DIANA_DEPLOYMENT 让控制台按 Docker 部署处理更新：只提示新版本，不在容器里下载和
# 替换程序（/app 只读，重建容器也会丢），升级靠拉新镜像。日志写进数据目录，
# 部署标识用于更新策略与容器默认日志目录；应用配置通过 YAML 管理。
ENV DIANA_DEPLOYMENT=docker
# 工作区容器（run_command）用的 docker CLI。守护进程不在这个镜像里：把宿主机上 rootless
# Docker 的 socket 挂到下面这个路径就能用（见 docs/workbox.md 和 docker-compose.yml）；
# 不挂时 run_command 不提供。不要挂宿主的 /var/run/docker.sock，那是 root 权限。
COPY --from=docker:29.1.3-cli@sha256:4fa0ee1f3a7e4354c4ea34558b6d4ee32859baf4973d4c8ccc8e7fe3dd730c04 /usr/local/bin/docker /usr/local/bin/docker
ENV DIANA_BOX_DOCKER_HOST=unix:///run/diana-box/docker.sock

# 完整版运行时：预装 Chromium（网页读取/截图）、Noto CJK 字体、ffmpeg 与 yt-dlp。
#
# xvfb 是内置浏览器「有头」那一档的底座：容器里没有显示器，有头的 Chromium 要一块屏
# 才开得起窗口，Diana 打开有头时自己拉一块（Selenium Grid、Playwright 官方镜像和
# Steel 的容器都是这个形状）。看画面仍然走 CDP screencast，所以不需要 VNC/noVNC。
#
# 装完删掉几样用不到的文件（包是 chromium/ffmpeg/xvfb 的硬依赖，删包会把它们一起带走）：
# mesa 的 DRI 驱动和它链接的 libLLVM——容器没有 GPU，有头 Chromium 在 Xvfb 上指定
# 走自带的 SwiftShader（见 agent.VirtualDisplayGLArgs），不经过 mesa；Chromium 的
# Vulkan 校验层只在调试开关下加载；文档和 man 页。
FROM runtime-base AS runtime-full
RUN apt-get update \
    && apt-get install -y --no-install-recommends \
        chromium fonts-noto-cjk ffmpeg xvfb \
    && rm -rf /var/lib/apt/lists/* \
    && rm -rf /usr/share/doc/* /usr/share/man/* \
        /usr/lib/chromium/libVkLayer_khronos_validation.so \
        /usr/lib/*-linux-gnu/dri /usr/lib/*-linux-gnu/libLLVM-15.so*
COPY --from=yt-dlp /out/yt-dlp /usr/local/bin/yt-dlp

# slim 版运行时：不预装浏览器/字体/媒体/OCR 栈，体积约为完整版的四分之一。
# 后续想用网页渲染，在宿主机以 root 执行：
#   docker exec -u root <容器名> sh -c 'apt-get update && apt-get install -y chromium fonts-noto-cjk'
# WebUI 里的一键安装会因进程非 root 失败，报错会附上同样的命令；无包管理器的
# glibc Linux 裸机部署则会自动改用 Chrome for Testing 无 root 下载。
FROM runtime-base AS runtime-slim
COPY --from=backend /out/diana /app/diana
RUN ln -sf /app/diana /app/diana-webui
# 浏览器控制扩展的源码。容器用户没有仓库检出，WebUI 的「下载扩展」就是从这里打包。
COPY packaging/browser-control-extension /app/browser-control-extension
EXPOSE 18080
ENTRYPOINT ["/usr/bin/tini", "-s", "--", "/usr/local/bin/diana-entrypoint", "/app/diana"]

FROM runtime-full AS runtime
COPY --from=backend /out/diana /app/diana
RUN ln -sf /app/diana /app/diana-webui
COPY packaging/browser-control-extension /app/browser-control-extension
EXPOSE 18080
ENTRYPOINT ["/usr/bin/tini", "-s", "--", "/usr/local/bin/diana-entrypoint", "/app/diana"]
