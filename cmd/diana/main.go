// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package main

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	// 把 IANA 时区表编进二进制。运行镜像带不带 tzdata 不由我们决定（精简镜像
	// 常常不带），Release 里的裸二进制在 Windows 上也没有系统时区库；缺了它
	// LoadLocation("Asia/Shanghai") 会静默退回 UTC，让按时区配置的
	// 回复时段整体偏移几个小时。
	_ "time/tzdata"

	"github.com/SuInk/diana/internal/backup"
	"github.com/SuInk/diana/internal/dlog"
	"github.com/SuInk/diana/internal/localembed"
	"github.com/SuInk/diana/internal/termux"
	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/assistant"
	"github.com/SuInk/diana/model/browserbox"
	"github.com/SuInk/diana/model/browserctl"
	"github.com/SuInk/diana/model/desktopctl"
	"github.com/SuInk/diana/model/ghmirror"
	"github.com/SuInk/diana/model/hostinfo"
	"github.com/SuInk/diana/model/llm"
	"github.com/SuInk/diana/model/netproxy"
	"github.com/SuInk/diana/model/storage"
	"github.com/SuInk/diana/model/updater"
	"github.com/SuInk/diana/model/version"
	"github.com/SuInk/diana/model/voiceengine"
	"github.com/SuInk/diana/webui"

	"github.com/gin-gonic/gin"
)

// main 初始化存储、路由、机器人运行时并启动 WebUI 服务。
// buildVersion 由构建时 -ldflags "-X main.buildVersion=<version>" 注入；
// Release 使用语义化 tag，普通开发构建使用 dev。
var buildVersion = "dev"

// runtimeVersion 是对外展示、并参与 Release 更新比较的版本号。
// 没有注入正式 tag 时回落到源码基线（如 v0.8.36-dev），
// 保证本地构建也能和最新 Release 做语义化比较。
var runtimeVersion = version.Resolve(buildVersion)

const maxHTTPRequestBodyBytes = 8 << 20

// forwardWSOriginTracker 收集当前配置集里正向 ws 配置档的渠道实例。媒体回源
// 地址推断需要「接入端回源得到本服务」的地址：反向 ws 有入站握手可用，正向
// ws 只能按配置地址回推主机，而渠道实例由工厂在每次配置变更时重建，所以由
// 工厂顺手登记到这里。
type forwardWSOriginTracker struct {
	mu       sync.Mutex
	channels []*assistant.OneBotChannel
}

func (t *forwardWSOriginTracker) reset(channels []*assistant.OneBotChannel) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.channels = channels
}

// origin 返回第一个能推出主机的正向 ws 渠道的 http(s) 源（不含端口）。
func (t *forwardWSOriginTracker) origin() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, channel := range t.channels {
		if channel == nil {
			continue
		}
		if origin := channel.ConnectionOrigin(); origin != "" {
			return origin
		}
	}
	return ""
}

// localMediaOriginProvider 串起媒体回源地址的兜底链，原则只有一个：「接入端
// 回源用哪个地址，就拼哪个地址」。
//  1. 反向 ws 握手 Host——桥主动连入用的地址，一定也回源得到本服务；
//  2. 正向 ws 配置地址回推——Diana 外连桥用的主机，同机/容器
//     （host.docker.internal）部署时桥同样回源得到本服务；
//  3. HTTP API 地址回推——同上；
//
// 都推不出来返回空串，LocalMediaStore 退回构造时的静态基址（此时多半是跨机
// 部署，应显式配置 local_media_base_url）。正向 ws / HTTP 推出来的是「协议 +
// 主机名」，端口一律补本服务自己的 web 端口：媒体由本服务提供，接入端的
// ws/http 端口上并没有媒体服务。
func localMediaOriginProvider(oneBotServer *assistant.OneBotReverseServer, forwardTracker *forwardWSOriginTracker, httpChannel *assistant.OneBotHTTPChannel, port string) func() string {
	return func() string {
		if origin := oneBotServer.ConnectionOrigin(); origin != "" {
			return origin
		}
		origin := forwardTracker.origin()
		if origin == "" && httpChannel != nil {
			origin = httpChannel.ConnectionOrigin()
		}
		if origin == "" {
			return ""
		}
		scheme, host, found := strings.Cut(origin, "://")
		if !found || host == "" {
			return ""
		}
		return scheme + "://" + net.JoinHostPort(host, port)
	}
}

// cachedBotConnection 是通道工厂上一次建好的一条独立连接。
type cachedBotConnection struct {
	fingerprint string
	channel     assistant.Channel
}

// newBotChannelSetFactory 按配置集组装全部通道，配置没变的独立连接沿用上次的实例。OneBot 反连监听器是进程内共享
// 的单个实例，它的 endpoint/token 只能由这里决定——这是唯一的写入点，别处再写
// 就会出现运行态和存储配置对不上的 401。
func newBotChannelSetFactory(oneBotServer *assistant.OneBotReverseServer, forwardTracker *forwardWSOriginTracker, httpServers ...*assistant.OneBotHTTPChannel) func(assistant.ProfileSet) assistant.Channel {
	httpServer := assistant.NewOneBotHTTPChannel(assistant.OneBotConfig{})
	if len(httpServers) > 0 {
		httpServer = httpServers[0]
	}
	// 上一次建好的独立连接，按连接 ID 记下实例和配置指纹。配置没变的连接这次原样
	// 交回去，运行时据此只增删变了的那几条，启停一台机器人不会让别的机器人掉线。
	var cacheMu sync.Mutex
	cache := map[string]cachedBotConnection{}
	return func(set assistant.ProfileSet) assistant.Channel {
		cacheMu.Lock()
		defer cacheMu.Unlock()
		set = set.WithDefaults()
		bindings := make([]assistant.ChannelBinding, 0, len(set.Profiles))
		oneBotAdded := false
		httpAdded := false
		var forwardChannels []*assistant.OneBotChannel
		connections := make(map[string]assistant.Channel)
		fingerprints := make(map[string]string)
		nextCache := make(map[string]cachedBotConnection)
		// reuse 取回配置没变的那份连接实例，没有就用 build 新建，并记进这次的缓存。
		reuse := func(connectionID, fingerprint string, build func() assistant.Channel) assistant.Channel {
			if cached, ok := cache[connectionID]; ok && cached.fingerprint == fingerprint {
				nextCache[connectionID] = cached
				return cached.channel
			}
			channel := build()
			if channel != nil {
				nextCache[connectionID] = cachedBotConnection{fingerprint: fingerprint, channel: channel}
			}
			return channel
		}
		for _, profile := range set.Profiles {
			profile = profile.WithDefaults()
			if !profile.Enabled {
				continue
			}
			connectionID := profile.ID
			if profile.ConnectionProfileID != "" {
				connectionID = profile.ConnectionProfileID
			}
			resolved, err := set.ResolveConnection(profile)
			if err != nil {
				// 启用中的机器人整台接不上，至少要在日志里说清是哪台、为什么，
				// 否则只会看到它一直不在线。
				log.Printf("diana 机器人「%s」(%s) 未接入：%v", profile.Name, profile.ID, err)
				continue
			}
			profile = resolved
			channel := connections[connectionID]
			if channel != nil {
				bindings = append(bindings, assistant.ChannelBinding{ProfileID: profile.ID, Platform: profile.Platform, Name: profile.Name, Channel: channel, ConnectionID: connectionID, Fingerprint: fingerprints[connectionID]})
				continue
			}
			fingerprint := assistant.ConnectionFingerprint(profile)
			if assistant.IsOneBotPlatform(profile.Platform) && profile.OneBotTransport == assistant.OneBotTransportHTTP {
				if httpAdded {
					log.Printf("diana 机器人「%s」(%s) 未接入：HTTP 回调只有一个进程级监听，已由另一台独立机器人占用；请改为复用那台的连接", profile.Name, profile.ID)
					continue
				}
				httpAdded = true
				httpServer.SetConfig(assistant.OneBotConfig{Endpoint: profile.OneBotHTTPURL, AccessToken: profile.OneBotAccessToken, HTTPSecret: profile.OneBotHTTPSecret})
				channel = httpServer
			} else if assistant.IsOneBotPlatform(profile.Platform) && profile.OneBotTransport == assistant.OneBotTransportReverseWS {
				// The reverse listener is process-wide. Explicit aliases were bound
				// above; legacy independent profiles still attach only the first.
				if oneBotAdded {
					log.Printf("diana 机器人「%s」(%s) 未接入：反向 WebSocket 只有一个进程级监听，已由另一台独立机器人占用；请改为复用那台的连接，或改用正向 WebSocket", profile.Name, profile.ID)
					continue
				}
				oneBotAdded = true
				// 空 token 曾经等于「不鉴权」，现在一律拒绝握手。升级上来的旧配置
				// 会就此静默掉线：客户端每几秒被拒一次，机器人一条消息都收不到。
				// 这种配置必须在启动时说清楚，而不是让人去翻握手日志。
				if strings.TrimSpace(profile.OneBotAccessToken) == "" {
					log.Printf("diana 机器人「%s」(%s) 收不到消息：反向 WebSocket 必须配置 Access Token，当前为空，所有握手都会被拒绝（reason=server_token_unset）。请在「机器人 → 配置 → 接入」填写，并与 OneBot 客户端保持一致", profile.Name, profile.ID)
				}
				oneBotServer.SetConfig(assistant.OneBotConfig{
					Endpoint:    profile.OneBotReverseWSEndpoint,
					AccessToken: profile.OneBotAccessToken,
				})
				channel = oneBotServer
			} else if assistant.IsOneBotPlatform(profile.Platform) && profile.WithDefaults().OneBotTransport == assistant.OneBotTransportForwardWS {
				// 与 NewChannelForConfig 同一构造，额外登记一份给媒体回源推断。
				channel = reuse(connectionID, fingerprint, func() assistant.Channel {
					return assistant.NewOneBotChannel(assistant.OneBotConfig{Endpoint: profile.OneBotWSEndpoint, AccessToken: profile.OneBotAccessToken})
				})
				if forwardChannel, ok := channel.(*assistant.OneBotChannel); ok {
					forwardChannels = append(forwardChannels, forwardChannel)
				}
			} else {
				channel = reuse(connectionID, fingerprint, func() assistant.Channel {
					return assistant.NewChannelForConfig(profile)
				})
			}
			if channel != nil {
				connections[connectionID] = channel
				fingerprints[connectionID] = fingerprint
				bindings = append(bindings, assistant.ChannelBinding{
					ConnectionID: connectionID,
					ProfileID:    profile.ID,
					Platform:     profile.Platform,
					Name:         profile.Name,
					Channel:      channel,
					Fingerprint:  fingerprint,
				})
			}
		}
		cache = nextCache
		if forwardTracker != nil {
			forwardTracker.reset(forwardChannels)
		}
		if !httpAdded {
			httpServer.SetConfig(assistant.OneBotConfig{})
		}
		if !oneBotAdded {
			// 没有启用中的 OneBot 配置档时要显式清空监听器,否则它会一直拿着上一
			// 次的 token 收连接。清空后握手会以 server_token_unset 被拒,状态和
			// 日志里看得见原因,而不是一个对不上任何配置的神秘 401。
			oneBotServer.SetConfig(assistant.OneBotConfig{})
		}
		return assistant.NewMultiChannel(bindings)
	}
}

func main() {
	// 安卓 Termux 里没有 /etc/resolv.conf，纯 Go 解析器会去问 [::1]:53，全部域名解析失败。
	// 必须赶在任何联网之前改好，子命令也一样要联网。
	termux.ConfigureDNS()
	// 全局网络代理：默认 Transport 和 WebSocket 拨号器都按它出站，同样要赶在任何联网之前。
	// 读到数据库里的设置之前一律直连。
	netproxy.Install()
	// 编码任务的审批 hook：编码 CLI 以这个子命令回调 Diana 自己，问一句「这一步
	// 能不能做」。它必须在任何配置加载之前处理掉——这是个短命的一问一答进程，
	// 不该去连数据库，也不该往日志里写启动信息。
	if len(os.Args) == 3 && os.Args[1] == assistant.CodingApprovalHookCommand {
		os.Exit(assistant.RunCodingApprovalHook(os.Args[2], os.Stdin, os.Stdout, os.Stderr))
	}
	// ACP 编码任务的会话进程：它替 Diana 当 ACP 客户端、写任务日志，同样不碰配置
	// 和数据库，stdout 就是任务日志。
	if len(os.Args) == 3 && os.Args[1] == assistant.CodingACPSessionCommand {
		os.Exit(assistant.RunCodingACPSession(os.Args[2], os.Stdout, os.Stderr))
	}

	if len(os.Args) == 3 && os.Args[1] == updater.InternalReleaseApplyCommand {
		if err := updater.RunReleaseApplyHelper(os.Args[2]); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "release update failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if handled, err := handleCLI(os.Args[1:]); handled {
		if err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "diana: %v\n", err)
			os.Exit(1)
		}
		return
	}
	appCfg, err := loadAppConfig(resolveConfigPath(os.Args[1:]))
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	logWriter, closeLog, logStartupDone := setupLogging(appCfg.Storage.LogPath)
	defer closeLog()
	startPprofFromEnv()
	if appCfg.path != "" {
		log.Printf("config loaded from %s", appCfg.path)
	} else {
		log.Print("no config file found; using built-in defaults (pass --config to select a file)")
	}
	port := stringOr(appCfg.Server.Port, "18080")
	host := strings.TrimSpace(appCfg.Server.Host)
	dbPath, err := storage.ResolveDatabasePath(strings.TrimSpace(appCfg.Storage.DBPath))
	if err != nil {
		log.Fatal(err)
	}
	var instance *instanceLock
	if dbPath != "" {
		instance, err = acquireInstanceLock(dbPath, webuiAddress(appCfg))
		if err != nil {
			log.Fatal(err)
		}
		defer instance.Release()
	}
	listener, err := listenWebUI(appCfg)
	if err != nil {
		log.Fatal(err)
	}

	// 所有后台 goroutine 共用这个根 context。收到 Ctrl+C 或 SIGTERM、WebUI 重启、完整包
	// 更新时都走 shutdown：先排空在途对话轮次，再以 agent.ErrShutdown 为原因取消它。
	ctx, cancelCause := context.WithCancelCause(context.Background())
	cancel := func() { cancelCause(agent.ErrShutdown) }
	defer cancel()
	shutdown := newGracefulShutdown(cancel, shutdownGrace(appCfg.Server.ShutdownGraceSeconds))
	stopSignals := make(chan os.Signal, 2)
	signal.Notify(stopSignals, os.Interrupt, syscall.SIGTERM)
	go func() {
		defer recoverGoroutinePanic("shutdown.signals")
		shutdown.watchSignals(stopSignals)
	}()
	hostinfo.StartMemoryHistory(ctx)

	llmSeed, llmSeeded, err := appCfg.llmSeedConfig()
	if err != nil {
		log.Fatal(err)
	}

	mediaStore := assistant.NewMediaStore(strings.TrimSpace(appCfg.Storage.MediaDir))
	backupStore := backup.Store{DB: dbPath, Version: runtimeVersion, MediaDir: mediaStore.Dir()}
	if previous, err := backupStore.Apply(); errors.Is(err, backup.ErrDeferred) {
		log.Printf("恢复待处理：%v", err)
	} else if err != nil {
		log.Fatalf("应用 Diana 备份失败：%v", err)
	} else if previous != "" {
		log.Printf("已恢复 Diana 备份，原数据保存在 %s", previous)
	}

	// Docker 拉新镜像、源码重新构建时没有更新器替换前的那次备份，版本一变就在
	// 迁移之前先备份数据库。备份不成功不启动：宁可停在旧库上，也不在没有备份的
	// 情况下迁移。
	if dockerDeployment() || version.BuildType(buildVersion) == version.BuildTypeSource {
		backup, err := updater.BackupDatabaseOnVersionChange(dbPath, appCfg.Update.WorkDir, runtimeVersion, time.Now())
		if err != nil {
			log.Fatalf("back up database before migrating to %s: %v (database left untouched; free disk space or fix permissions and restart)", runtimeVersion, err)
		}
		if backup != "" {
			log.Printf("version changed to %s; database backed up to %s before migration", runtimeVersion, backup)
		}
	}
	// 过期的升级备份不必等下次升级才删：启动时和运行期间定期清一次。
	go func() {
		defer recoverGoroutinePanic("update_backup_pruner")
		updater.RunUpdateBackupPruner(ctx, dbPath, appCfg.Update.WorkDir)
	}()

	// SQLite 同时保存模型、助手、插件、提醒和操作日志配置。
	sqliteStore, err := storage.NewSQLiteStore(strings.TrimSpace(appCfg.Storage.DBPath))
	if err != nil {
		log.Fatal(err)
	}
	if sqliteStore.Path() != "" {
		// 这不是配置入口，是往进程内部传值：model 层几个模块（如历史媒体目录）
		// 按数据库位置决定自己的落盘路径，通过环境变量拿到解析后的绝对路径。
		_ = os.Setenv("APP_DB_PATH", sqliteStore.Path())
	}
	defer func() {
		_ = sqliteStore.Close()
	}()
	mediaCacheHandler, err := webui.NewMediaCacheHandler(ctx, sqliteStore, assistant.MediaDownloadCachePolicy{
		RetentionDays: appCfg.Storage.DownloadCacheRetentionDays,
		MaxMB:         appCfg.Storage.DownloadCacheMaxMB,
	})
	if err != nil {
		log.Fatal(err)
	}
	mediaCacheHandler.SetLogStore(sqliteStore)
	historyMediaHandler, err := webui.NewHistoryMediaHandler(ctx, sqliteStore, assistant.HistoryMediaRetentionPolicy{
		RetentionDays: appCfg.Storage.HistoryMediaRetentionDays,
		MaxMB:         appCfg.Storage.HistoryMediaMaxMB,
	})
	if err != nil {
		log.Fatal(err)
	}
	historyMediaHandler.SetLogStore(sqliteStore)
	// 老版本的扩展开关、对象名单、扩展位置放在工作目录根下，启动时搬进 .diana/。
	if err := agent.MigrateWorkspaceState(assistant.AgentWorkspaceDir()); err != nil {
		log.Printf("工作目录运行时配置迁移到 .diana/ 失败，暂时沿用旧位置：%v", err)
	}
	// 存储维护比机器人运行时先起来；运行时建好之后才判断得了哪些编码工作区还有人用。
	var maintenanceRuntime atomic.Pointer[assistant.Runtime]
	stopStorageMaintenance := startStorageMaintenance(ctx, sqliteStore, appCfg.Storage, func() func(string) bool {
		if runtime := maintenanceRuntime.Load(); runtime != nil {
			return runtime.CodingWorkspaceReferenced()
		}
		return nil
	})
	defer stopStorageMaintenance()

	store, err := webui.NewPersistentLLMProfileStore(ctx, sqliteStore, llmSeed)
	if err != nil {
		log.Fatal(err)
	}
	// 修复前播种的提供商配置档每次启动换 ID，机器人配置里记着旧 ID 的模型绑定
	// 要在机器人配置的存储读库之前改回来。
	if err := webui.RepairSeedLLMProfileRefs(ctx, sqliteStore, store.SeedProfileID()); err != nil {
		log.Fatal(err)
	}
	botSeed, botSeeded, err := appCfg.botSeedConfig(defaultOneBotEndpoint(port))
	if err != nil {
		log.Fatal(err)
	}
	botProfileStore, err := webui.NewPersistentBotProfileStore(ctx, sqliteStore, botSeed)
	if err != nil {
		log.Fatal(err)
	}
	// 业务配置的真相源是数据库。config.yaml 里写了但没被采用时必须说清楚，
	// 否则就退回到以前那种「改了配置文件重启没反应也不报错」的状态。
	reportSeedOutcome(appCfg.path, llmSeeded, llmSeed, store.Current(), botSeeded, botSeed, firstBotProfile(botProfileStore.Profiles()))
	botGroupConfigStore, err := webui.NewPersistentBotGroupConfigStore(ctx, sqliteStore)
	if err != nil {
		log.Fatal(err)
	}
	// 逐群开关以前分在群配置、聊天指令和白名单三处，现在只剩群配置里那一份。
	// 迁移要赶在运行时读配置之前跑完，否则这一瞬间被关掉的群会开口说话。
	if err := webui.MigrateGroupScopeSwitches(botProfileStore, botGroupConfigStore); err != nil {
		log.Fatal(err)
	}
	// 旧版群配置把机器人的触发词、欢迎、上下文预算等抄成了快照；同样要赶在有人改
	// 机器人配置之前迁完，否则按「和机器人现值相同」判断的快照就对不上了。
	if err := webui.MigrateGroupInheritance(botProfileStore, botGroupConfigStore); err != nil {
		log.Fatal(err)
	}
	reminderStore, err := webui.NewPersistentReminderStore(ctx, sqliteStore)
	if err != nil {
		log.Fatal(err)
	}
	llm.SetOutputTokenCeiling(appCfg.LLMRuntime.OutputTokenMax)
	// models.dev 目录先用随版本打包的快照，后台定时拉最新的一份换上，查窗口、单价、
	// 思考档位和补全模型列表都读这一份。
	modelCatalog := llm.SharedModelsDevCatalog()
	modelsDevCacheDir := ""
	if sqliteStore.Path() != "" {
		modelsDevCacheDir = llm.ModelsDevCacheDir(filepath.Dir(sqliteStore.Path()))
	}
	go func() {
		defer recoverGoroutinePanic("models_dev_refresh")
		modelCatalog.RunRemoteRefresh(ctx, llm.ModelsDevRefreshOptions{CacheDir: modelsDevCacheDir, AppVersion: runtimeVersion})
	}()
	// 模型列表从当前提供商读取；公共目录只补全后端省略的模态和 token 限制。
	modelListFactory := func(ctx context.Context, cfg llm.ProviderConfig) ([]llm.ModelInfo, error) {
		models, err := llm.ListModels(ctx, cfg)
		if err != nil {
			return nil, err
		}
		return modelCatalog.Enrich(ctx, cfg, models), nil
	}
	handler := webui.NewLLMConfigHandler(store)
	handler.SetModelListFactory(modelListFactory)
	handler.SetLogStore(sqliteStore)
	// 打开了「自动同步模型」的提供商由后台定时刷新模型列表。
	go func() {
		defer recoverGoroutinePanic("llm_model_auto_sync")
		handler.RunModelAutoSync(ctx)
	}()
	systemUpdater, err := newSystemUpdater(appCfg.Update)
	if err != nil {
		log.Fatal(err)
	}
	systemHandler := webui.NewSystemUpdateHandler(systemUpdater)
	systemHandler.SetLogStore(sqliteStore)
	systemHandler.SetBuildVersion(runtimeVersion)
	systemHandler.SetBuildType(version.BuildType(buildVersion))
	if err := systemHandler.SetUpdatePolicyStore(ctx, sqliteStore); err != nil {
		log.Fatal(err)
	}
	if err := systemHandler.SetReleaseCacheStore(ctx, sqliteStore); err != nil {
		log.Printf("load system release cache: %v", err)
	}
	// 下载线路选择器由 webui 和 updater 共用：界面上改了策略，下一次下载就按新策略走。
	mirrorSelector := ghmirror.NewSelector(&http.Client{Timeout: 60 * time.Second})
	systemHandler.SetGitHubMirrorSelector(mirrorSelector)
	releaseUpdater, err := updater.NewReleasePackageUpdater(updater.ReleasePackageOptions{
		CurrentVersion: runtimeVersion,
		Mirror:         mirrorSelector,
		DatabasePath:   sqliteStore.Path(),
		HealthURL:      "http://" + net.JoinHostPort(displayHost(host), port) + "/api/health",
		Arguments:      os.Args[1:],
		Shutdown:       shutdown.Request,
		ShutdownGrace:  shutdownGrace(appCfg.Server.ShutdownGraceSeconds),
		UpdatesDir:     appCfg.Update.WorkDir,
		Disable:        !boolOr(appCfg.Update.ReleaseEnabled, true),
		Container:      dockerDeployment(),
	})
	if err != nil {
		log.Fatal(err)
	}
	systemHandler.SetReleasePackageUpdater(releaseUpdater)
	if dockerDeployment() {
		systemHandler.SetDockerDeployment(webui.NewDockerUpdateTrigger(
			os.Getenv("DIANA_DOCKER_IMAGE"), os.Getenv("DIANA_DOCKER_UPDATE_TOKEN"),
		))
	}
	systemHandler.StartAutoUpdate(ctx)
	runtimePersistor := webui.NewRuntimePersistor(botProfileStore)
	runtimePersistor.SetAppLogWriter(sqliteStore)
	plugins := assistant.NewDefaultPluginManager()
	if savedPluginStates, _, err := sqliteStore.LoadPluginStates(ctx); err != nil {
		log.Fatal(err)
	} else {
		// 要在 Restore 之前：Restore 会按清单清掉旧的代理设置键。
		migrateLegacyNetworkProxy(ctx, sqliteStore, savedPluginStates, botProfileStore.Profiles().Profiles)
	}
	networkProxyHandler, err := webui.NewNetworkProxyHandler(ctx, sqliteStore)
	if err != nil {
		log.Fatal(err)
	}
	networkProxyHandler.SetLogStore(sqliteStore)
	if savedPluginStates, ok, err := sqliteStore.LoadPluginStates(ctx); err != nil {
		log.Fatal(err)
	} else if ok {
		// 语音插件已拆掉，Restore 会丢下它们的状态；要在任何一次保存插件状态之前
		// 把它们的设置搬到模型分配里。
		if err := webui.MigrateVoicePlugins(savedPluginStates, botProfileStore, store); err != nil {
			log.Printf("%v", err)
		}
		plugins.Restore(savedPluginStates)
	}
	// 第三方仓库插件：按来源记录把已安装的插件重新登记进管理器，再套用一次
	// 已保存的开关与设置。登记在 Restore 之后、迁移之前，老的持久化数据路径
	// 不需要为第三方插件做任何特殊处理。
	dataDir := filepath.Dir(sqliteStore.Path())
	protectRuntimeSecrets(appCfg, sqliteStore.Path(), dataDir)
	repoPluginStore := assistant.NewRepoPluginStore(dataDir)
	if err := repoPluginStore.Load(); err != nil {
		log.Printf("第三方插件来源记录读取失败，本次跳过恢复: %v", err)
	}
	if savedPluginStates, ok, err := sqliteStore.LoadPluginStates(ctx); err == nil && ok {
		for _, source := range repoPluginStore.List() {
			plugin, err := assistant.LoadRepoPlugin(dataDir, source)
			if err != nil {
				log.Printf("第三方插件 %s 恢复失败，跳过: %v", source.ID, err)
				continue
			}
			if err := plugins.RegisterPlugin(plugin); err != nil {
				log.Printf("第三方插件 %s 登记失败，跳过: %v", source.ID, err)
			}
		}
		plugins.Restore(savedPluginStates)
	}
	botSet := botProfileStore.Profiles()
	if plugins.MigrateProfileConfigurations(botSet.Profiles) {
		if err := sqliteStore.SavePluginStates(ctx, plugins.Snapshot()); err != nil {
			log.Fatal(err)
		}
	}
	// OneBot 接入端使用反向 WebSocket 连接本服务；这里保留同一个 server 实例，由通道工厂按
	// 机器人配置设置 token/endpoint。
	oneBotServer := assistant.NewOneBotReverseServer(assistant.OneBotConfig{})
	oneBotHTTPServer := assistant.NewOneBotHTTPChannel(assistant.OneBotConfig{})
	forwardTracker := &forwardWSOriginTracker{}
	channelSetFactory := newBotChannelSetFactory(oneBotServer, forwardTracker, oneBotHTTPServer)
	newLLMClient := func(cfg llm.ProviderConfig) (llm.LLMClient, error) {
		return llm.NewClient(cfg)
	}
	botRuntime := assistant.NewRuntime(firstBotProfile(botSet), channelSetFactory(botSet), plugins, store, reminderStore, runtimePersistor, func() (assistant.LLMProvider, error) {
		return newLLMClient(store.Current())
	})
	botRuntime.SetProfiles(botSet)
	maintenanceRuntime.Store(botRuntime)
	// 种子机器人修复前每次重启都换档案 ID，按旧 ID 记下的编码任务靠这张表认回来。
	botRuntime.SetProfileAliases(botProfileStore.LegacyProfileAliases())
	botRuntime.SetLLMProviderConfigFactory(func(cfg llm.ProviderConfig) (assistant.LLMProvider, error) {
		return newLLMClient(cfg)
	})
	botRuntime.SetGroupConfigStore(botGroupConfigStore)
	botRuntime.SetPluginStatePersister(func(ctx context.Context) error {
		return sqliteStore.SavePluginStates(ctx, plugins.Snapshot())
	})
	botRuntime.SetMessageHistoryStore(sqliteStore)
	// 内置向量模型放在数据目录下，第一次开语义检索又没配 embedding 时才下载。
	localEmbedder := localembed.NewManager(filepath.Join(dataDir, "models"), nil)
	botRuntime.SetLocalEmbedder(localEmbedder)
	handler.SetBuiltinEmbeddingStatus(localEmbedder.Status)
	botRuntime.SetInboundEventStore(sqliteStore)
	botRuntime.SetUserMemoryStore(sqliteStore)
	botRuntime.SetLLMDowngradeStore(sqliteStore)
	botRuntime.SetStructuredMemoryStore(sqliteStore)
	botRuntime.SetThreadStateStore(sqliteStore)
	botRuntime.SetOneBotRequestStore(sqliteStore)
	botRuntime.SetIdentityLinkStore(sqliteStore)
	botRuntime.SetPendingDirectMessageStore(sqliteStore)
	botRuntime.SetNotebookStore(sqliteStore)
	botRuntime.SetWorldBookStore(sqliteStore)
	botRuntime.SetWalletStore(sqliteStore)
	botRuntime.SetRoomStore(sqliteStore)
	botRuntime.SetFeedStore(sqliteStore)
	// 版本号只活在构建期注入的变量里，机器人自己看不到就只能按训练记忆编一个。
	// 「有没有新版本」的判断只该有一份，在更新器那边；机器人问它要结论。
	botRuntime.SetReleaseStatusProvider(systemHandler)
	botRuntime.SetBuildInfo(assistant.BuildInfo{
		Version:   runtimeVersion,
		BuildType: version.BuildType(buildVersion),
		StartedAt: time.Now(),
		// 仓库地址启动时定一次，version 每次查都用，不能每次去问 git。
		RepositoryURL: systemHandler.RepositoryURL(ctx),
	})
	botRuntime.SetRepositoryIssueDraftStore(sqliteStore)
	if err := botRuntime.SetReplySuppressionStore(ctx, sqliteStore); err != nil {
		log.Printf("assistant reply suppression load failed: %v", err)
	}
	botRuntime.SetLLMModelLister(modelListFactory)
	botRuntime.SetAppLogWriter(sqliteStore)
	runtimeConfigManager, err := newRuntimeConfigManager(appCfg, host, port)
	if err != nil {
		log.Fatalf("runtime config: %v", err)
	}
	botRuntime.SetRuntimeConfig(runtimeConfigManager)
	oneBotServer.SetAppLogWriter(sqliteStore)
	configuredMediaBaseURL := strings.TrimSpace(appCfg.Storage.LocalMediaBaseURL)
	localMediaBaseURL := stringOr(
		configuredMediaBaseURL,
		"http://"+net.JoinHostPort(displayHost(host), port)+"/media/resolver",
	)
	localMediaStore := assistant.NewLocalMediaStore(localMediaBaseURL)
	if err := localMediaStore.SetIndexDir(filepath.Join(filepath.Dir(sqliteStore.Path()), "local-media-shares")); err != nil {
		log.Fatalf("local media share index: %v", err)
	}
	if configuredMediaBaseURL == "" {
		localMediaStore.SetOriginProvider(localMediaOriginProvider(oneBotServer, forwardTracker, oneBotHTTPServer, port))
	}
	// WebUI 可读写同一项设置：数据库里保存的值优先，保存即热生效；没保存过时
	// 回落到 config.yaml 的 storage.local_media_base_url，再没有才走推断链。
	mediaBaseURLHandler, err := webui.NewMediaBaseURLHandler(ctx, sqliteStore, configuredMediaBaseURL, localMediaStore.SetConfiguredBaseURL)
	if err != nil {
		log.Fatalf("media base url handler: %v", err)
	}
	mediaBaseURLHandler.SetLogStore(sqliteStore)
	botRuntime.SetLocalMediaSharer(localMediaStore)
	// 入站图片下载后持久化，识图一律用本地文件的 base64，不依赖模型服务商
	// 能否访问聊天平台那些短时效地址。
	mediaStore.SetLimits(
		int64(appCfg.Storage.MediaMaxMB)<<20,
		int64(appCfg.Storage.MediaCacheMB)<<20,
	)
	botRuntime.SetMediaStore(mediaStore)
	// 先钉住持久统计的快照再挂监听器。配置保存或切换只重启机器人连接，
	// 不会重置这组计数；进程重启也能从去重消息记录恢复基线。
	//
	// 读基线要把两张大表各扫一遍，生产上 3–16 秒，不再让启动等它：快照在机器人
	// 启动之前就定住，后台读完再加到实时计数上，启动前的事件只在基线里、启动后的
	// 只在实时计数里，不重不漏。
	statsCollector := webui.NewStatsCollector()
	if loadBaselines, err := sqliteStore.BeginDashboardEventStatsSnapshot(ctx, time.Now()); err != nil {
		log.Printf("dashboard stats restore failed: %v", err)
	} else {
		go func() {
			defer recoverGoroutinePanic("main.go:dashboard_baseline")
			baselines, err := loadBaselines()
			if err != nil {
				log.Printf("dashboard stats restore failed: %v", err)
				return
			}
			statsCollector.MergeDurableBaselines(baselines)
		}()
	}
	// 今日 Token 同理：Start 之前垫好，之后的调用才接着往上加，不会被数两遍。
	if err := botRuntime.RestoreLLMUsageToday(ctx, sqliteStore); err != nil {
		log.Printf("llm usage today restore failed: %v", err)
	}
	// 心情同理：读回重启前的状态，停机这段时间按半衰期照常回落。
	if err := botRuntime.RestoreMoods(ctx); err != nil {
		log.Printf("mood restore failed: %v", err)
	}
	eventHub := webui.NewEventHub()
	// 主人在聊天里让机器人换模型、改屏蔽名单，改的是 WebUI 这同一份机器人配置。
	// 页面只在自己发过写请求后才重新拉配置，所以不播这一条，开着的控制台会一直
	// 停在旧值，要手动刷新才对得上。
	botProfileStore.SetChangeListener(func() { eventHub.PublishConfigChanged("bot") })
	botRuntime.SetEventListener(func(event assistant.EventRecord) {
		auditCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if err := sqliteStore.RecordInboundEventAudit(auditCtx, event); err != nil {
			log.Printf("persist assistant event audit failed: %v", err)
		}
		cancel()
		statsCollector.Observe(event)
		eventHub.PublishBotEvent(event)
	})
	botRuntime.SetEventProgressListener(eventHub.PublishEventProgress)
	shutdown.SetDrainer(botRuntime)
	// 没有启用的机器人时 Start 返回 ErrBotDisabled，不算错误。
	if err := botRuntime.Start(ctx); err != nil && !errors.Is(err, assistant.ErrBotDisabled) {
		log.Printf("assistant start skipped: %v", err)
	}
	// 后台任务扛过重启：/goal 目标、后台 task 和脚本 job 没做完的接着跑，沿用原任务号。
	if resumed, err := botRuntime.ResumeGoals(ctx); err != nil {
		log.Printf("background task resume failed: %v", err)
	} else if resumed > 0 {
		log.Printf("resumed %d background task(s)", resumed)
	}
	// 剩下没接上的未完成任务（生图、OCR 这类不落库的，或接续失败的）不会再有人更新，
	// 收尾成「已中断」，免得一直挂在处理中。
	if interrupted, err := sqliteStore.InterruptUnfinishedInboundEventSubtasks(ctx, time.Now(), botRuntime.ActiveSubagentTaskIDs()); err != nil {
		log.Printf("interrupt unfinished subtasks failed: %v", err)
	} else if interrupted > 0 {
		log.Printf("marked %d unfinished subtask(s) from the previous run as interrupted", interrupted)
	}
	botHandler := webui.NewBotHandlerWithFactory(ctx, botRuntime, func(cfg assistant.BotConfig) assistant.Channel {
		// 这里必须和 channelSetFactory 用同一个平台判断。以前是「不是 Telegram
		// 就当 OneBot」,平台字段一旦不是已注册的 OneBot 平台,两边判断就分叉:
		// 这条路径拿它的(往往是空的)token 覆盖了共享监听器,配置集那条路径又不
		// 认它、不会把 token 写回去,监听器就此停在一个谁都对不上的 token 上。
		if !assistant.IsOneBotPlatform(cfg.Platform) || cfg.WithDefaults().OneBotTransport == assistant.OneBotTransportForwardWS {
			return assistant.NewChannelForConfig(cfg)
		}
		if cfg.OneBotTransport == assistant.OneBotTransportHTTP {
			oneBotHTTPServer.SetConfig(assistant.OneBotConfig{Endpoint: cfg.OneBotHTTPURL, AccessToken: cfg.OneBotAccessToken, HTTPSecret: cfg.OneBotHTTPSecret})
			return oneBotHTTPServer
		}
		oneBotServer.SetConfig(assistant.OneBotConfig{
			Endpoint:    cfg.OneBotReverseWSEndpoint,
			AccessToken: cfg.OneBotAccessToken,
		})
		return oneBotServer
	})
	botHandler.SetChannelSetFactory(channelSetFactory)
	botHandler.SetFeatureFlags(webui.BotFeatureFlags{
		GroupTest: boolOr(appCfg.Update.GroupTest, false),
	})
	botHandler.SetLocalMediaSharer(localMediaStore)
	botHandler.SetProfileStore(botProfileStore)
	// 「提供商」页要标出「这套配置正被哪个机器人的哪个用途、按哪个模型使用」：
	// 机器人多半用的是模型分配里另选的模型，只按配置默认模型说话会误导。
	handler.SetBotProfileSource(botProfileStore)
	botHandler.SetGroupConfigStore(botGroupConfigStore)
	// 聊天里 bot_config 改设置走和 WebUI 设置页同一套校验与重连。
	botRuntime.SetConfigFieldsSaver(botHandler)
	botHandler.SetSQLiteStore(sqliteStore)
	botHandler.SetPlanStore(store)
	voiceEngineManager := voiceengine.NewManager(voiceengine.Options{
		RootDir: filepath.Join(dataDir, "voice-engines"),
		GitHubMirror: func(ctx context.Context, rawURL string) string {
			return ghmirror.Rewrite(mirrorSelector.Base(ctx, rawURL), rawURL)
		},
		OnEngineReady: func(engine voiceengine.EngineID) {
			webui.AutoBindEngineOnInstall(botHandler, engine)
		},
	})
	defer voiceEngineManager.Close()
	botRuntime.SetLocalVoiceEngine(voiceEngineManager)
	voiceEngineHandler := webui.NewVoiceEngineHandler(voiceEngineManager, botHandler)
	voiceEngineHandler.SetLogStore(sqliteStore)
	repoPluginInstaller := assistant.NewRepoPluginInstaller(dataDir, &http.Client{Timeout: 3 * time.Minute})
	repoPluginInstaller.MirrorBase = func(ctx context.Context) string {
		return mirrorSelector.Base(ctx, "https://raw.githubusercontent.com/SuInk/diana/main/model/version/VERSION")
	}
	botHandler.SetRepoPluginInstaller(repoPluginInstaller)
	botHandler.SetRepoPluginSourceStore(repoPluginStore)
	logHandler := webui.NewAppLogHandler(sqliteStore).WithGroupNames(botHandler.AllGroupNames)
	statsHandler := webui.NewStatsHandler(statsCollector, botRuntime, sqliteStore.Path()).WithRangeReaders(sqliteStore, sqliteStore).WithLatencyReader(sqliteStore).WithActivityReader(sqliteStore).WithOverviewReader(sqliteStore).WithGroupNames(botHandler.AllGroupNames)
	eventStreamHandler := webui.NewEventStreamHandler(eventHub, botRuntime, statsCollector, sqliteStore.Path())
	eventStreamHandler.StartWatcher(ctx, 2*time.Second)
	healthHandler := webui.NewHealthHandlerWithVersion(runtimeVersion)
	// 源码部署用 git remote 覆盖仓库标识，Fork 后后台展示的是自己的仓库地址。
	if status, err := systemUpdater.Status(ctx); err == nil {
		healthHandler.SetRepositoryRemote(status.RemoteURL)
	}

	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(limitRequestBody(maxHTTPRequestBodyBytes))
	router.Use(webuiAccessLogger(logWriter), gin.RecoveryWithWriter(logWriter))
	// 鉴权中间件必须在业务路由之前挂载；未设密码时等价于关闭。
	authManager := webui.NewAuthManager(sqliteStore)
	bootstrap, err := authManager.Bootstrap(strings.TrimSpace(appCfg.Admin.Username), appCfg.Admin.Password)
	if err != nil {
		// 只有数据库还没有管理员时才会用到 admin 段，所以这里才检查，已有管理员的部署不受影响。
		if configErr := appCfg.validateAdmin(); configErr != nil {
			log.Fatal(configErr)
		}
		log.Fatalf("bootstrap admin credentials: %v", err)
	}
	if bootstrap.Created {
		_, _ = fmt.Fprintf(os.Stderr, "\nDiana administrator credentials (shown once)\n  username: %s\n", bootstrap.Username)
		if bootstrap.GeneratedPassword != "" {
			_, _ = fmt.Fprintf(os.Stderr, "  password: %s\n", bootstrap.GeneratedPassword)
		} else {
			_, _ = fmt.Fprintln(os.Stderr, "  password: 使用 config.yaml 中的 admin.password")
		}
		_, _ = fmt.Fprintln(os.Stderr)
	} else {
		log.Printf("管理员账号：%s；沿用已有密码（数据库仅保存密码哈希，无法显示原密码）。", bootstrap.Username)
	}
	// 反向 ws 客户端可能只填裸地址（如 ws://host:18080，没有 /onebot/v11/ws
	// 后缀）。带 OneBot 握手特征的升级请求不论路径都直接交给 oneBotServer，
	// 它自带 access token 鉴权；必须放在 WebUI 鉴权中间件之前。
	router.Use(func(c *gin.Context) {
		if assistant.IsOneBotReverseHandshake(c.Request) {
			oneBotServer.ServeHTTP(c.Writer, c.Request)
			c.Abort()
			return
		}
		c.Next()
	})
	router.Use(authManager.Middleware())
	authHandler := webui.NewAuthHandler(authManager)
	authHandler.SetLogStore(sqliteStore)
	authHandler.Register(router)
	webui.RegisterDataBackup(router, backupStore, sqliteStore)
	// ownerLoginHandler 在 botRuntime 创建后注册（见下方）。
	// 默认谁都不信：ClientIP() 直接取 TCP 对端地址，伪造 X-Forwarded-For 无效。
	// 但套上反向代理之后所有请求的对端地址都是代理自己，按来源计数的限流会退化
	// 成全局限流，真管理员会被攻击者的失败次数连坐。部署在反代后面时用
	// DIANA_TRUSTED_PROXIES 声明代理地址（逗号分隔的 IP 或 CIDR），声明之后才
	// 会解析 X-Forwarded-For。
	trustedProxies := trimmedList(appCfg.Server.TrustedProxies)
	if err := router.SetTrustedProxies(trustedProxies); err != nil {
		log.Fatalf("DIANA_TRUSTED_PROXIES 配置无效：%v", err)
	}
	if len(trustedProxies) > 0 {
		log.Printf("已信任反向代理 %s，客户端 IP 取自 X-Forwarded-For", strings.Join(trustedProxies, ", "))
	}
	handler.Register(router)
	voiceEngineHandler.Register(router)
	systemHandler.Register(router)
	mediaCacheHandler.Register(router)
	historyMediaHandler.Register(router)
	networkProxyHandler.Register(router)
	webui.NewStorageUsageHandler(sqliteStore.Path()).Register(router)
	workspaceHandler := webui.NewAgentWorkspaceHandler(assistant.AgentWorkspaceDir, botRuntime)
	workspaceHandler.SetLogStore(sqliteStore)
	workspaceHandler.SetNameStore(sqliteStore)
	workspaceHandler.Register(router)
	mediaBaseURLHandler.Register(router)
	botHandler.Register(router)
	ownerLoginHandler := webui.NewOwnerLoginHandler(authManager, botRuntime)
	ownerLoginHandler.SetLogStore(sqliteStore)
	ownerLoginHandler.Register(router)
	trustedLoginPath := filepath.Join(dataDir, "trusted-login.json")
	var trustedApps []webui.TrustedLoginApp
	if _, statErr := os.Stat(trustedLoginPath); os.IsNotExist(statErr) {
		trustedApps, err = webui.LoadTrustedLoginApps(strings.TrimSpace(os.Getenv("DIANA_TRUSTED_LOGIN_APPS_FILE")))
		if err != nil {
			log.Fatalf("加载受信应用登录配置失败：%v", err)
		}
	}
	trustedLoginHandler, err := webui.NewManagedTrustedLoginHandler(ownerLoginHandler, trustedLoginPath, trustedApps)
	if err != nil {
		log.Fatalf("初始化受信应用登录失败：%v", err)
	}
	trustedLoginHandler.Register(router)
	botRuntime.SetPrivateMessageInterceptor(func(ctx context.Context, event assistant.MessageEvent, text string) bool {
		return trustedLoginHandler.ConsumePrivateMessage(ctx, event, text) || ownerLoginHandler.ConsumePrivateMessage(ctx, event, text)
	})
	webui.NewChannelCallbackHandler().Register(router)
	// 浏览器控制扩展：/api/browser-control 下的管理接口走会话鉴权，
	// /browser-control/v1/socket 由令牌加来源白名单自行鉴权。默认全关，
	// 策略里没打开总开关、没列站点之前，工具那一侧连注册都不会发生。
	browserControlRegistry := browserctl.NewRegistry(ctx, sqliteStore)
	browserControlHub := browserctl.NewHub(browserControlRegistry)
	browserControlHandler := webui.NewBrowserControlHandler(browserControlRegistry, browserControlHub)
	browserControlHandler.SetLogStore(sqliteStore)
	browserControlHandler.Register(router)
	botRuntime.SetBrowserControl(browserControlHub)
	defer browserControlHub.CloseAll()
	// 桌面控制：默认全关。策略与令牌落盘；本阶段无完整 WebUI 管理页。
	// 打开总开关并连接执行器后，标准模式的机器人对主人就有 desktop_* 工具。
	desktopControlRegistry := desktopctl.NewRegistry(ctx, sqliteStore)
	desktopControlHub := desktopctl.NewHub(desktopControlRegistry)
	desktopControlJobs := desktopctl.NewJobManager(ctx, sqliteStore)
	desktopControlHub.SetJobManager(desktopControlJobs)
	botRuntime.SetDesktopControl(desktopControlHub)
	defer desktopControlHub.CloseAll()
	desktopLocal := desktopctl.NewLocalService(desktopControlHub)
	// 执行器是 trycua 的 cua-driver（MIT）：主人第一次打开桌面控制时按锁定版本
	// 下载到数据目录并校验 SHA-256，完整包不必为不用这项功能的人多带 50MB。
	// DIANA_CUA_DRIVER 可指定自备的 cua-driver。
	desktopLocal.UseCUADriver(strings.TrimSpace(os.Getenv("DIANA_CUA_DRIVER")), desktopctl.NewCUADriverInstaller(
		filepath.Join(dataDir, "desktop", "cua-driver"),
		&http.Client{Timeout: 10 * time.Minute},
		func(ctx context.Context, rawURL string) string {
			return ghmirror.Rewrite(mirrorSelector.Base(ctx, rawURL), rawURL)
		},
	))
	go func() {
		defer recoverGoroutinePanic("desktopctl.local-service")
		desktopLocal.Run(ctx)
	}()
	defer desktopLocal.Close()
	desktopControlHandler := webui.NewDesktopControlHandler(desktopControlRegistry, desktopControlHub, desktopLocal, desktopControlJobs)
	desktopControlHandler.Register(router)

	// 内置浏览器：Diana 自己那个常驻 Chrome，profile 落在数据目录里，
	// 用户在 WebUI 里能看画面、能直接操作。默认关着，开了才会有进程。
	browserBoxManager := browserbox.New(ctx, sqliteStore, dataDir)
	// 按机器人拆分之前所有机器人共用一份登录态，交给第一台机器人，免得升级后要重新登录。
	if err := browserBoxManager.AdoptLegacyProfile(firstBotProfile(botSet).ID); err != nil {
		log.Printf("diana 内置浏览器旧登录态迁移失败：%v", err)
	}
	// 新装时替用户把内置浏览器打开：本机找得到 Chrome 就开，有显示器（或能起 Xvfb）
	// 就开真窗口。和扩展不冲突：两边可以同时开着，由优先级决定每一轮先用谁。
	if enabled, err := browserBoxManager.EnableByDefault(ctx); err != nil {
		log.Printf("diana 内置浏览器已按本机条件默认打开，但没能启动：%v", err)
	} else if enabled {
		log.Printf("diana 内置浏览器已按本机条件默认打开（有头：%v）", browserBoxManager.Settings().Headful)
	}
	browserBoxHandler := webui.NewBrowserBoxHandler(browserBoxManager)
	browserBoxHandler.SetLogStore(sqliteStore)
	browserBoxHandler.Register(router)
	botRuntime.SetBrowserBox(browserBoxManager)
	botRuntime.SetUserBrowsers(browserbox.NewUserSessionPool(dataDir, func() string { return browserBoxManager.Settings().Executable }))
	defer browserBoxManager.Stop()
	// 浏览器来源：Diana 内置和用户自己的 Chrome 各自开关，按优先级每一轮取第一个用得上的。
	browserSourceHandler := webui.NewBrowserSourceHandler(ctx, browserBoxManager, browserControlRegistry, browserControlHub, sqliteStore)
	browserSourceHandler.SetLogStore(sqliteStore)
	browserSourceHandler.Register(router)
	botRuntime.SetBrowserSource(browserSourceHandler.Current)
	// 浏览器页和插件页要的「运行依赖」第一次探测要真起 Chrome，放到后台先做掉。
	assistant.WarmBrowserDependencies()
	// 群友和个人浏览器用哪一层系统沙箱，启动时就试跑决定，第一次有人用时不用再等。
	browserbox.WarmOuterSandbox()
	// 重启复用 SIGTERM 的优雅关停链路：取消根 ctx 让 Serve 返回，再由
	// main 收尾时判断 restartRequested 原地重启。
	var restartRequested atomic.Bool
	restartHandler := webui.NewRestartHandler(func() {
		if restartRequested.CompareAndSwap(false, true) {
			shutdown.Request()
		}
	})
	restartHandler.SetLogStore(sqliteStore)
	restartHandler.Register(router)
	runtimeConfigHandler := webui.NewRuntimeConfigHandler(runtimeConfigManager)
	runtimeConfigHandler.SetLogStore(sqliteStore)
	runtimeConfigHandler.Register(router)
	consoleConfig := webui.NewConsoleConfigManager(botHandler, handler, mediaCacheHandler, historyMediaHandler, authHandler, trustedLoginHandler)
	consoleConfig.SetSwitchHandlers(webui.ConsoleSwitchHandlers{
		BrowserSource:  browserSourceHandler,
		BrowserControl: browserControlHandler,
		DesktopControl: desktopControlHandler,
		BrowserBox:     browserBoxHandler,
		SystemUpdate:   systemHandler,
	})
	botRuntime.SetConsoleConfigManager(consoleConfig)
	logHandler.Register(router)
	statsHandler.Register(router)
	eventStreamHandler.Register(router)
	healthHandler.Register(router)
	// This tokenized endpoint intentionally sits outside /api so a separate
	// OneBot client container can fetch media without a WebUI login session.
	router.GET("/media/resolver/:token", func(c *gin.Context) {
		localMediaStore.ServeToken(c.Writer, c.Request, c.Param("token"))
	})
	// 这条 token-only 路由不含可浏览的文件路径，有意不走会话鉴权。
	router.GET("/api/assistant/media/:token", func(c *gin.Context) {
		localMediaStore.ServeToken(c.Writer, c.Request, c.Param("token"))
	})
	// OneBot 路由必须在 SPA fallback 之前注册，否则接入端会拿到前端 HTML 而不是 WebSocket。
	router.GET("/onebot/v11/ws", gin.WrapH(oneBotServer))
	router.POST("/onebot/v11/http", gin.WrapH(oneBotHTTPServer))
	frontendRoot, frontendEmbedded := frontendFileSystem()
	botRuntime.SetRoomSnapshotRenderer(assistant.NewRoomSnapshotRenderer(func(name string) (io.ReadCloser, error) {
		return frontendRoot.Open(name)
	}))
	if !frontendEmbedded {
		log.Printf("webui frontend warning: this build has no embedded frontend; build it with `make build` (copies frontend/dist into cmd/diana/webdist)")
	}
	router.NoRoute(spaHandler(frontendRoot))

	log.Printf("webui listening on http://%s (监听地址；Docker 请使用宿主机地址和映射端口访问)", listener.Addr())
	logStartupDone()
	server := &http.Server{
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		defer recoverGoroutinePanic("main.go:491")
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
			log.Printf("webui shutdown failed: %v", shutdownErr)
		}
	}()
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	// 后台 worker 必须赶在数据库关闭之前停下：入站队列和记忆任务退出时要释放
	// 租约、存恢复检查点。以前没人停它们，main 一返回 defer 就把库关了，worker
	// 还在收尾，关机日志里一串 sql: database is closed，租约留在库里，下次启动
	// 要等租约过期才接得回那些任务。原地重启走 exec，不跑 defer，同样要先停。
	stopBotRuntime(botRuntime)
	voiceEngineManager.Close()
	if restartRequested.Load() {
		// exec 不跑 defer：主人的内置浏览器要在这里先停，否则新进程再起一个 Chrome
		// 抢同一个 profile，旧的那组留着占内存（看门狗也会收，这里是正常路径）。
		browserBoxManager.Stop()
		log.Printf("webui restarting")
		instance.Release()
		if err := relaunchSelf(closeLog); err != nil {
			log.Fatalf("webui restart failed: %v", err)
		}
	}
}

func newSystemUpdater(cfg updateConfig) (*updater.GitUpdater, error) {
	root := stringOr(cfg.Root, ".")
	runningExecutable, _ := os.Executable()
	runningCommit := strings.TrimSpace(buildVersion)
	if strings.EqualFold(runningCommit, "dev") {
		runningCommit = ""
	}
	options := updater.Options{
		RunningCommit:     runningCommit,
		RunningExecutable: runningExecutable,
	}
	applyScript := filepath.Join(root, "scripts", "apply-update.sh")
	if runtime.GOOS != "windows" && boolOr(cfg.ApplyEnabled, true) {
		if info, statErr := os.Stat(applyScript); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			options.ApplyCommand = []string{applyScript}
		}
	}
	return updater.NewGitUpdaterWithOptions(root, options)
}

// listenWebUI 在打开数据库之前先占住端口。
//
// 监听原先放在初始化最后：服务已在后台运行时再敲一次 `diana`，第二个进程会先
// 打开同一个 SQLite、起存储维护，最后才撞上 address already in use 退出，
// 报错也看不出是「已经在跑了」。先占端口，占不到就问一下 health 接口是不是 Diana。
func listenWebUI(config appConfig) (net.Listener, error) {
	addr := net.JoinHostPort(strings.TrimSpace(config.Server.Host), stringOr(config.Server.Port, "18080"))
	listener, err := net.Listen("tcp", addr)
	if err == nil {
		return listener, nil
	}
	if health, healthErr := fetchHealth(context.Background(), healthAddress(config)); healthErr == nil {
		return nil, fmt.Errorf("Diana %s is already running at %s; use `diana status`, `diana restart` or `diana logs` to manage it", health.Version, webuiAddress(config))
	}
	return nil, err
}

func webuiAddress(config appConfig) string {
	return "http://" + net.JoinHostPort(displayHost(config.Server.Host), stringOr(config.Server.Port, "18080"))
}

func displayHost(host string) string {
	host = strings.TrimSpace(host)
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		return "127.0.0.1"
	default:
		return host
	}
}

func limitRequestBody(maxBytes int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Body == nil || maxBytes <= 0 {
			c.Next()
			return
		}
		limit := maxBytes
		if c.Request.Method == http.MethodPost && c.Request.URL.Path == webui.BackupUploadPath {
			limit = backup.MaxUpload
		}
		if c.Request.ContentLength > limit {
			c.AbortWithStatusJSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body is too large"})
			return
		}
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		c.Next()
	}
}

// dockerDeployment 报告是否运行在官方 Docker 镜像里（镜像设置 DIANA_DEPLOYMENT=docker）。
func dockerDeployment() bool {
	return strings.TrimSpace(os.Getenv("DIANA_DEPLOYMENT")) == "docker"
}

// logRotationBackups 是日志轮转保留的旧文件数：<log>.1 … <log>.N。
const logRotationBackups = 5

// setupLogging 配置控制台和文件日志输出。返回的 startupDone 在服务开始监听后调用：
// 标准输出只需要启动阶段那几行时（见 logStdoutEnv），从这里开始只写文件。
func setupLogging(logPath string) (io.Writer, func(), func()) {
	logPath = strings.TrimSpace(logPath)
	if logPath == "" {
		return os.Stdout, func() {}, func() {}
	}
	// Gin 请求日志和标准 log 共用同一个 writer，方便部署时只收集一个文件。
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		log.Printf("create log directory skipped: %v", err)
		return os.Stdout, func() {}, func() {}
	}
	file, err := newRotatingLogWriter(logPath, 20<<20, logRotationBackups)
	if err != nil {
		log.Printf("open log file skipped: %v", err)
		return os.Stdout, func() {}, func() {}
	}
	writer := newLogOutput(file, os.Stdout)
	// 统一日志管道：slog 默认 logger 与标准 log 都写到同一 writer，
	// 输出行格式与历史 log.SetOutput 行为保持一致（见 internal/dlog）。
	dlog.Init(writer)
	mode := resolveLogStdoutMode(currentStdoutFacts())
	log.Printf("logging to %s (stdout copy: %s)", logPath, mode)
	startupDone := func() {
		if mode == logStdoutStartup {
			writer.stopMirror(logPath)
		}
	}
	return writer, func() {
		dlog.Init(nil)
		_ = file.Close()
	}, startupDone
}

// spaHandler 返回前端单页应用的兜底路由处理器。
func spaHandler(root http.FileSystem) gin.HandlerFunc {
	return func(c *gin.Context) {
		// API 未命中时返回 JSON 404，避免前端路由兜底掩盖接口拼写错误。
		if strings.HasPrefix(c.Request.URL.Path, "/api/") {
			c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
			return
		}

		path := strings.TrimPrefix(c.Request.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}

		file, err := root.Open(path)
		if err != nil {
			// 旧版本标签页可能请求已替换的哈希资源；不能把 HTML 入口当 JS 返回。
			if strings.HasPrefix(path, "assets/") {
				c.Header("Cache-Control", "no-store")
				c.Status(http.StatusNotFound)
				return
			}
			path = "index.html"
			file, err = root.Open(path)
			if err != nil {
				c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
				return
			}
		}
		serveFile(c, file, path)
	}
}

// acceptsGzip 只在客户端明确接受 gzip 时压缩。
func acceptsGzip(header string) bool {
	for _, item := range strings.Split(header, ",") {
		name, param, hasParam := strings.Cut(item, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		if !hasParam {
			return true
		}
		key, value, ok := strings.Cut(param, "=")
		q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		return ok && strings.EqualFold(strings.TrimSpace(key), "q") && err == nil && q > 0 && q <= 1
	}
	return false
}

// serveFile 按静态文件路径写出响应内容。
func serveFile(c *gin.Context, file http.File, path string) {
	defer file.Close()

	contentType := mime.TypeByExtension(filepath.Ext(path))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if filepath.Base(path) == "index.html" {
		// SPA 入口只做 ETag 条件校验；未变化返回 304，新构建才重新下载。
		c.Header("Cache-Control", "no-cache, must-revalidate")
	} else if strings.HasPrefix(filepath.ToSlash(path), "assets/") {
		// Vite 产物文件名带内容哈希，可以长期缓存；新构建会生成新 URL。
		c.Header("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		c.Header("Cache-Control", "no-cache")
	}
	compressed := false
	if stat, statErr := file.Stat(); statErr == nil {
		variant := ""
		switch filepath.Ext(path) {
		case ".js", ".css", ".html", ".svg":
			if stat.Size() >= 1024 {
				c.Writer.Header().Add("Vary", "Accept-Encoding")
				compressed = acceptsGzip(strings.Join(c.Request.Header.Values("Accept-Encoding"), ","))
				if compressed {
					variant = "-gzip"
					c.Header("Content-Encoding", "gzip")
				}
			}
		}
		// 内嵌文件没有修改时间，拿构建版本区分新旧前端。
		etag := `"` + strconv.FormatInt(stat.Size(), 16) + "-" + strconv.FormatInt(stat.ModTime().UnixNano(), 16) + "-" + buildVersion + variant + `"`
		c.Header("ETag", etag)
		if c.GetHeader("If-None-Match") == etag {
			c.Status(http.StatusNotModified)
			return
		}
	}
	c.Header("Content-Type", contentType)
	c.Status(http.StatusOK)
	if c.Request.Method == http.MethodHead {
		return
	}
	var dst io.Writer = c.Writer
	if compressed {
		writer, _ := gzip.NewWriterLevel(dst, gzip.BestSpeed)
		defer writer.Close()
		dst = writer
	}
	if _, err := io.Copy(dst, file); err != nil {
		log.Printf("serve %s: %v", path, err)
	}
}

// firstBotProfile 返回配置集里的第一台机器人，配置集为空时返回默认配置。
// 只用于种子配置核对和构造运行时，随后 SetProfiles 会换上整套配置。
func firstBotProfile(set assistant.ProfileSet) assistant.BotConfig {
	if set = set.WithDefaults(); len(set.Profiles) > 0 {
		return set.Profiles[0]
	}
	return assistant.DefaultBotConfig()
}
