// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/internal/procgroup"
	"github.com/SuInk/diana/model/agent"
)

// 音乐增强做两件事，共用同一条「把一首歌变成一条语音」的通路：
//
//  1. 群里丢一条网易云链接，别人得切出去开 App 才能听——这里把链接换成一条语音，
//     点开就响。这条走插件的消息通路，认的是链接形状。
//  2. 点歌。「放首稻香」「来一首适合睡前听的」都是点歌，但它们没有共同的关键词，
//     补一张同义词表是补不完的。所以这条走 Agent 工具 music：模型读完整条
//     消息自己决定要不要点歌、点哪一首，判断留给它做。
//
// 曲库目前只有网易云（见 netease_source.go）。取源的部分单独成文件，将来加别的
// 平台时这里不用动。

const (
	musicPluginID = "official.music"
	musicToolName = "music"

	musicSettingSources     = "enabled_sources"
	musicSettingPreferred   = "preferred_source"
	musicSettingBitrate     = "bitrate"
	musicSettingMaxDuration = "max_duration_seconds"
	musicSettingMaxMB       = "max_file_mb"
	musicSettingTimeout     = "timeout_seconds"
	musicSettingSendInfo    = "send_song_info"
	musicSettingCoverMode   = "cover_mode"
	musicSettingSilkEncoder = "silk_encoder_path"

	musicCoverOnDemand = "on_demand"
	musicCoverAlways   = "always"
	musicCoverOff      = "off"

	defaultMusicBitrate     = 320000
	defaultMusicMaxDuration = 600
	defaultMusicMaxMB       = 20
	defaultMusicTimeout     = 45
	musicMediaTTL           = 10 * time.Minute
	musicSilkBitrate        = 40000
)

type MusicPlugin struct {
	fetcher       *musicFetcher
	sources       []musicSource
	commandRunner voiceCommandRunner

	logins musicLoginCache

	mu      sync.RWMutex
	sharer  LocalMediaSharer
	runtime *Runtime
	// renewSettings 和 renewTimer 管后台续期，见 music_credential_renew.go。
	renewSettings SettingValues
	renewTimer    *time.Timer
}

// MusicConnectionStatus is safe to return to the settings page. It reports
// capability and configuration state without ever echoing credentials.
type MusicConnectionStatus struct {
	Source   string `json:"source"`
	Label    string `json:"label"`
	SearchOK bool   `json:"search_ok"`
	Playable bool   `json:"playable"`
	// Downloadable 是拿到地址后实测下载开头一小段的结果，海外出口被 CDN 拒绝只在这一步暴露。
	Downloadable bool `json:"downloadable"`
	// Proxied 表示这家的请求走了音乐代理。
	Proxied          bool `json:"proxied"`
	APIConfigured    bool `json:"api_configured"`
	CookieConfigured bool `json:"cookie_configured"`
	// Login 只在填了 Cookie 时出现，是账号接口的实测结果。
	Login *CredentialCheck `json:"login,omitempty"`
	// Tier 是账号档位，设置页拿它显示状态并按和点歌时一样的规则排顺序。
	Tier          string `json:"tier"`
	MembershipEnd string `json:"membership_end,omitempty"`
	Message       string `json:"message"`
}

// TestConnections performs one small real query per source. After resolving a
// playable URL it fetches only the first kilobyte, never the whole audio file.
func (p *MusicPlugin) TestConnections(ctx context.Context, settings SettingValues) []MusicConnectionStatus {
	cfg := musicConfigFromSettings(settings)
	results := make([]MusicConnectionStatus, 0, len(p.sources))
	for _, source := range p.sources {
		options := cfg.sourceOptions(source.Key())
		status := MusicConnectionStatus{
			Source:           source.Key(),
			Label:            source.Label(),
			APIConfigured:    strings.TrimSpace(options.APIBase) != "",
			CookieConfigured: strings.TrimSpace(options.Cookie) != "",
		}
		if !cfg.sourceEnabled(source.Key()) {
			status.Message = "当前未启用"
			results = append(results, status)
			continue
		}
		status.Proxied = cfg.Proxy.enabled() && (cfg.Proxy.Scope == musicProxyScopeAll || source.Key() == "qq")
		testCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
		testCtx, diagnostics := withMusicDiagnostics(testCtx)
		if checker, ok := source.(musicLoginChecker); ok && status.CookieConfigured {
			login := checker.CheckLogin(testCtx, p.fetcher, cfg)
			// 测试刚问过的结果顺手记下，自动排序就不用再问一遍。
			p.logins.put(source.Key(), strings.TrimSpace(options.Cookie), login)
			status.Login = &login
		}
		if status.Login != nil {
			status.Tier = musicLoginTier(*status.Login, true)
			status.MembershipEnd = status.Login.MembershipEnd
		} else {
			status.Tier = musicLoginTier(CredentialCheck{}, false)
		}
		found, ok := source.Search(testCtx, p.fetcher, cfg, "晴天 周杰伦")
		status.SearchOK = ok
		if ok {
			if playURL := source.PlayableURL(testCtx, p.fetcher, cfg, found.ID); playURL != "" {
				status.Playable = true
				status.Downloadable = p.fetcher.probeAudio(testCtx, cfg, playURL, map[string]string{"User-Agent": resolverUserAgent(), "Referer": source.Referer()})
			}
		}
		cancel()
		loginInvalid := status.Login != nil && status.Login.State == CredentialInvalid
		switch {
		case !status.SearchOK && diagnostics.proxyProblem() != "":
			status.Message = diagnostics.proxyProblem()
		case !status.SearchOK && diagnostics.credentialProblem() != "":
			status.Message = diagnostics.credentialProblem()
		case status.Playable && !status.Downloadable:
			status.Message = firstNonEmpty(diagnostics.proxyProblem(), "能取得播放地址，但下载音频失败，请检查网络出口")
		case status.Playable && loginInvalid:
			status.Message = "能下载音频，但登录态无效，会员歌曲会放不了"
		case status.Playable:
			status.Message = "搜索、取地址和下载音频都正常"
		case status.SearchOK && loginInvalid:
			status.Message = "搜索正常，但登录态无效，取不到播放地址"
		case status.SearchOK && status.Login != nil && status.Login.MembershipExpired:
			status.Message = "搜索正常、登录有效，但会员已过期；测试曲是会员歌曲，拿不到播放地址"
		case status.SearchOK && status.Login != nil && status.Login.State == CredentialValid:
			status.Message = "搜索正常、登录有效，但测试曲没取到播放地址，可能是这家的版权限制"
		case status.SearchOK:
			status.Message = "搜索正常，但未取得播放地址；会员凭据可能缺失或失效"
		default:
			status.Message = "曲库请求失败，请检查 API 地址和网络"
		}
		results = append(results, status)
	}
	return results
}

type musicConfig struct {
	EnabledSources  []string
	PreferredSource string
	SourceOptions   map[string]musicSourceOptions
	Bitrate         int
	MaxDuration     time.Duration
	MaxBytes        int64
	Timeout         time.Duration
	SendSongInfo    bool
	CoverMode       string
	OutputDir       string
	FFmpegPath      string
	SilkEncoder     string
	SilkBitrate     int
	Proxy           musicProxyConfig
}

func (c musicConfig) sourceOptions(key string) musicSourceOptions {
	return c.SourceOptions[key]
}

// withSourceCookie 换掉某家曲库的 Cookie，返回副本，不动调用方手里的 cfg。
func (c musicConfig) withSourceCookie(key, cookie string) musicConfig {
	options := make(map[string]musicSourceOptions, len(c.SourceOptions))
	for name, value := range c.SourceOptions {
		options[name] = value
	}
	current := options[key]
	current.Cookie = cookie
	options[key] = current
	c.SourceOptions = options
	return c
}

func (c musicConfig) sourceEnabled(key string) bool {
	return slices.Contains(c.EnabledSources, key)
}

func NewMusicPlugin(client *http.Client) *MusicPlugin {
	plugin := &MusicPlugin{
		sources: defaultMusicSources(),
		commandRunner: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return procgroup.CommandContext(ctx, name, args...).CombinedOutput()
		},
	}
	plugin.fetcher = &musicFetcher{client: client, saveCookie: plugin.saveSourceCookie, resolverProxy: plugin.resolverProxySetting}
	return plugin
}

// musicCoverTimeout 是 Seed-VC 转一首歌的上限。
const musicCoverTimeout = 6 * time.Minute

func (p *MusicPlugin) boundRuntime() *Runtime {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.runtime
}

func (p *MusicPlugin) bindRuntime(runtime *Runtime) {
	p.mu.Lock()
	p.runtime = runtime
	p.mu.Unlock()
}

// saveSourceCookie 把曲库续期得到的新 Cookie 写回全局设置并落盘。只改这一个键，
// 其余设置按现值原样提交；不写回的话，重启后又拿已经作废的 refresh_token 去换。
func (p *MusicPlugin) saveSourceCookie(ctx context.Context, source, cookie string) error {
	p.mu.RLock()
	runtime := p.runtime
	p.mu.RUnlock()
	if runtime == nil || runtime.plugins == nil {
		return fmt.Errorf("音乐插件未接入运行时，无法保存新 Cookie")
	}
	state, ok := runtime.plugins.Get(musicPluginID)
	if !ok {
		return ErrPluginNotFound
	}
	values := make(map[string]any, len(state.Settings)+1)
	for key, value := range state.Settings {
		values[key] = value
	}
	values[musicSourceCookieSetting(source)] = cookie
	if _, err := runtime.plugins.UpdateSettingsForProfile(musicPluginID, "", values, nil); err != nil {
		return err
	}
	runtime.mu.RLock()
	persist := runtime.pluginStatePersister
	runtime.mu.RUnlock()
	if persist != nil {
		return persist(ctx)
	}
	return nil
}

// resolverProxySetting 读链接解析的全局「解析代理」。它本来就是所有机器人共用的一份。
func (p *MusicPlugin) resolverProxySetting() string {
	p.mu.RLock()
	runtime := p.runtime
	p.mu.RUnlock()
	if runtime == nil || runtime.plugins == nil {
		return ""
	}
	state, ok := runtime.plugins.Get(resolverPluginID)
	if !ok {
		return ""
	}
	return strings.TrimSpace(SettingValues(state.Settings).String(resolverSettingProxyURL, ""))
}

func (p *MusicPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:          musicPluginID,
		Name:        "音乐增强",
		Version:     "0.3.6",
		Description: "支持网易云和 QQ 音乐点歌、链接解析及本地 Seed-VC 机器人音色 AI 翻唱。OneBot QQ 和 QQ 官方机器人发送语音，Telegram 上传歌曲并使用原生音乐播放器，其他平台发送歌曲来源链接。",
		Official:    true,
		BuiltIn:     true,
		Permissions: []string{"agent:tool", "network:http", "file:write", "process:execute", "message:read", "message:send"},
		Settings: []PluginSettingSpec{
			{
				Key:         musicSettingSources,
				Label:       "启用曲库",
				Type:        PluginSettingTypeMultiSelect,
				Default:     musicSourceKeys(),
				Options:     musicSourceOptionsList(),
				Description: "一首歌在这家是会员专享、在那家能试听是常事。勾多几家，一家放不出来就自动换下一家。",
			},
			{
				Key:         musicSettingPreferred,
				Label:       "曲库优先级",
				Type:        PluginSettingTypeSelect,
				Default:     "",
				Options:     append([]PluginSettingOption{{Value: "", Label: "自动"}}, musicSourceOptionsList()...),
				Description: "点歌时先问哪家。自动按实测登录态排：会员有效的先问，登录但不是会员的其次，没填或失效的最后。选了某家就固定先问它。分享链接始终用链接自己的平台。",
			},
			// 每家的自建接口和 Cookie 分开填：它们的地址格式和凭据形式本来就不一样，
			// 挤成一个框只会让人不知道该填哪个。
			{
				Key:         musicSourceAPIBaseSetting("netease"),
				Label:       "网易云自建 API 地址",
				Type:        PluginSettingTypeString,
				Default:     "",
				Description: "自建 NeteaseCloudMusicApi 的地址，例如 http://127.0.0.1:3000。留空走官方接口，只能拿到可试听的歌曲。",
			},
			{
				Key:         musicSourceCookieSetting("netease"),
				Label:       "网易云 MUSIC_U Cookie",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
				Description: "登录 Cookie 里的 MUSIC_U，用于会员音质和受限曲目。每天自动续期一次并写回这里。",
			},
			{
				Key:         musicSourceAPIBaseSetting("qq"),
				Label:       "QQ 音乐自建 API 地址",
				Type:        PluginSettingTypeString,
				Default:     "",
				Description: "自建 QQMusicApi 的地址，Node 版和 L-1124 版都认。留空走官方接口，无登录态时多数曲目取不到播放地址。",
			},
			{
				Key:         musicSourceCookieSetting("qq"),
				Label:       "QQ 音乐 Cookie",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
				Description: "完整的 Cookie 串，用于会员和独家曲目。在 y.qq.com 用 QQ 登录后复制的整串 Cookie 会自动续期并写回这里；QQMusicApi 的 musicid/musickey 带 refresh_key 时经自建接口续期。",
			},
			{
				Key:     musicSettingProxyMode,
				Label:   "音乐代理",
				Type:    PluginSettingTypeSelect,
				Default: musicProxyOff,
				Options: []PluginSettingOption{
					{Value: musicProxyOff, Label: "不使用"},
					{Value: musicProxyCustom, Label: "自定义地址"},
					{Value: musicProxyResolver, Label: "沿用链接解析的代理"},
					{Value: musicProxySystem, Label: "系统代理（HTTPS_PROXY 等环境变量）"},
				},
				Description: "部署机在海外时，QQ 音乐 CDN 会拒绝下载音频（403），需要经中国大陆出口的代理。只影响曲库的官方接口和音频下载，自建 API 照旧直连。",
				GlobalOnly:  true,
			},
			{
				Key:         musicSettingProxyURL,
				Label:       "代理地址",
				Type:        PluginSettingTypeString,
				Default:     "",
				Secret:      true,
				GlobalOnly:  true,
				ShowWhen:    &PluginSettingCondition{Key: musicSettingProxyMode, Values: []string{musicProxyCustom}},
				Description: "支持 http://、https://、socks5://、socks5h://，可带账号密码，例如 socks5://user:pass@1.2.3.4:1080。",
			},
			{
				Key:     musicSettingProxyScope,
				Label:   "代理范围",
				Type:    PluginSettingTypeSelect,
				Default: musicProxyScopeQQ,
				Options: []PluginSettingOption{
					{Value: musicProxyScopeQQ, Label: "仅 QQ 音乐"},
					{Value: musicProxyScopeAll, Label: "全部曲库"},
				},
				GlobalOnly:  true,
				ShowWhen:    &PluginSettingCondition{Key: musicSettingProxyMode, Values: []string{musicProxyCustom, musicProxyResolver, musicProxySystem}},
				Description: "网易云在海外通常能直接下载，默认只让 QQ 音乐走代理。",
			},
			{
				Key:     musicSettingBitrate,
				Label:   "音质",
				Type:    PluginSettingTypeSelect,
				Default: strconv.Itoa(defaultMusicBitrate),
				Options: []PluginSettingOption{
					{Value: "128000", Label: "标准 128k"},
					{Value: "192000", Label: "较高 192k"},
					{Value: "320000", Label: "极高 320k"},
				},
				Description: "用于网易云自建 API；QQ 音乐官方接口有登录态且选择 320k 时优先获取高品质，不可用时回退标准音质。其余情况由音源决定。",
			},
			{
				Key:         musicSettingMaxDuration,
				Label:       "最长时长",
				Type:        PluginSettingTypeNumber,
				Default:     defaultMusicMaxDuration,
				Min:         settingRange(30),
				Max:         settingRange(1800),
				Step:        30,
				Unit:        "秒",
				Description: "超过这个时长的曲目只发歌曲信息，不发语音。",
			},
			{
				Key:     musicSettingMaxMB,
				Label:   "最大文件",
				Type:    PluginSettingTypeNumber,
				Default: defaultMusicMaxMB,
				Min:     settingRange(1),
				Max:     settingRange(100),
				Step:    1,
				Unit:    "MB",
			},
			{
				Key:     musicSettingTimeout,
				Label:   "请求超时",
				Type:    PluginSettingTypeNumber,
				Default: defaultMusicTimeout,
				Min:     settingRange(5),
				Max:     settingRange(180),
				Step:    5,
				Unit:    "秒",
			},
			{
				Key:         musicSettingSendInfo,
				Label:       "同时发送歌曲信息",
				Type:        PluginSettingTypeBool,
				Default:     true,
				Description: "在语音前补一条「歌名 - 歌手」，否则群里只看到一条不知道是什么的语音。",
			},
			{
				Key:     musicSettingCoverMode,
				Label:   "机器人音色 AI 翻唱",
				Type:    PluginSettingTypeSelect,
				Default: musicCoverOnDemand,
				Options: []PluginSettingOption{
					{Value: musicCoverOnDemand, Label: "按需翻唱（用户要求自己唱时翻唱，普通点歌放原曲）"},
					{Value: musicCoverAlways, Label: "全部翻唱（点歌一律用机器人音色唱）"},
					{Value: musicCoverOff, Label: "关闭翻唱（始终播放原曲）"},
				},
				Description: "需先在「模型提供商 → 本地语音与唱歌引擎」一键安装 Seed-VC 并上传角色参考音频，推理闲置后自动休眠释放显存。",
			},
			{
				Key:         musicSettingSilkEncoder,
				Label:       "Silk 编码器路径",
				Type:        PluginSettingTypeString,
				Default:     "",
				Description: "填了就把音频转成 Tencent Silk 再发，只适合自己不做转码的 OneBot 客户端。SnowLuma 会自己转码，请留空：SnowLuma 量不出现成 Silk 的时长，QQ 里会显示成 1 秒。",
			},
		},
	}
}

// ShouldHandle 让没有 @ 机器人的分享消息也能被处理。
//
// 这里认的是链接形状，不是「用户想不想听歌」那种语义意图——和链接解析同一类判断。
// 点歌那半边正相反，没有可认的形状，所以交给模型走 music，不在这里猜。
func (p *MusicPlugin) ShouldHandle(event MessageEvent, text string) bool {
	// 触发判断用「全部曲库」而不是「启用的曲库」：这里还读不到会话级的插件设置，
	// 少认一家的代价是那条链接彻底没反应，多认一家的代价只是 Handle 里空跑一次。
	for _, source := range p.sources {
		if len(source.References(resolverSourceText(event, text))) > 0 {
			return true
		}
	}
	return false
}

func (p *MusicPlugin) SetLocalMediaSharer(sharer LocalMediaSharer) {
	p.mu.Lock()
	p.sharer = sharer
	p.mu.Unlock()
}

func (p *MusicPlugin) share(path string) (string, bool) {
	p.mu.RLock()
	sharer := p.sharer
	p.mu.RUnlock()
	if sharer == nil {
		return "", false
	}
	return sharer.Share(path, musicMediaTTL)
}

func (p *MusicPlugin) AgentTools(settings SettingValues) ([]agent.Tool, error) {
	return p.AgentToolsForPlatform("", settings)
}

func (p *MusicPlugin) AgentToolsForPlatform(platform string, settings SettingValues) ([]agent.Tool, error) {
	// 点歌和链接解析同属这个插件，不再单设「允许点歌」：不想点歌就关插件。
	// 旧配置里残留的 request_song_enabled 一律忽略。
	return []agent.Tool{&dianaMusicTool{plugin: p, settings: settings, platform: platform}}, nil
}

func (p *MusicPlugin) Handle(ctx context.Context, req PluginRequest) (*PluginResponse, error) {
	cfg := musicConfigFromSettings(req.Settings)
	references := p.musicReferencesIn(cfg, resolverSourceText(req.Event, req.Text))
	if len(references) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	ctx, diagnostics := withMusicDiagnostics(ctx)

	// 一条消息里贴了好几首也只发第一首：连着甩出几条语音在群里是刷屏，
	// 剩下的仍然由链接解析给出标题。
	found, ok := p.songFromReference(ctx, cfg, references[0])
	if !ok {
		// 连歌名都拿不到就别抢这条消息，让链接解析去抓标题。
		return nil, nil
	}
	if !musicPlatformSendsAudio(req.Event.Platform) {
		return &PluginResponse{Handled: true, Reply: musicLinkReply(found)}, nil
	}
	if reason := musicVoiceUnavailableReason(cfg, found); reason != "" {
		return musicNoticeResponse(found, reason), nil
	}
	playable, ok := p.playableSong(ctx, cfg, found)
	if !ok {
		reason := "各家曲库都拿不到可播放的音频，可能是会员或独家曲目"
		if problem := diagnostics.credentialProblem(); problem != "" {
			reason = "各家曲库都拿不到可播放的音频；" + problem
		} else if problem := diagnostics.proxyProblem(); problem != "" {
			reason = "各家曲库都拿不到可播放的音频；" + problem
		} else if notes := p.membershipNotes(ctx, cfg); notes != "" {
			reason = "各家曲库都拿不到可播放的音频；" + notes
		}
		return musicNoticeResponse(found, reason), nil
	}
	record, covered, err := p.prepareSongVoiceWithCover(ctx, cfg, playable, cfg.CoverMode == musicCoverAlways, false, 0, req.Event.Platform)
	if err != nil {
		return musicNoticeResponse(playable, err.Error()), nil
	}
	return &PluginResponse{
		Handled: true,
		Reply:   musicVoiceReplyWithCover(cfg, playable, record, covered),
		Context: musicSongContext(p, playable, "已准备音频，按当前平台发送"),
	}, nil
}

// songFromReference 把一条分享引用变成一首歌。
func (p *MusicPlugin) songFromReference(ctx context.Context, cfg musicConfig, ref musicReference) (song, bool) {
	source, ok := p.sourceByKey(ref.Source)
	if !ok {
		return song{}, false
	}
	songID := source.ResolveSongID(ctx, p.fetcher, cfg, ref)
	if songID == "" {
		return song{}, false
	}
	return source.SongDetail(ctx, p.fetcher, cfg, songID)
}

// playableSong 补上播放地址。分享链接那首放不出来时，按歌名去别家再找一遍
// ——听的人要的是这首歌，不是这条链接来自哪个 App。
func (p *MusicPlugin) playableSong(ctx context.Context, cfg musicConfig, found song) (song, bool) {
	if source, ok := p.sourceByKey(found.Source); ok && cfg.sourceEnabled(found.Source) {
		if playURL := source.PlayableURL(ctx, p.fetcher, cfg, found.ID); playURL != "" {
			found.PlayURL = playURL
			return found, true
		}
	}
	title := found.Title()
	if title == "" {
		return song{}, false
	}
	return p.pickSong(ctx, cfg, title, found.Source)
}

// pickSong 依次问各家曲库，返回第一首「搜得到而且放得出来」的歌。
//
// 只搜到不算数：搜到却拿不到播放地址是会员和独家曲目的常态，那种结果发不出声，
// 拿它当命中就等于让上层去下载一个空地址。skip 里的曲库刚试过，不必再问一遍。
func (p *MusicPlugin) pickSong(ctx context.Context, cfg musicConfig, query string, skip ...string) (song, bool) {
	found, ok, _ := p.pickSongWithStatus(ctx, cfg, query, skip...)
	return found, ok
}

// pickSongWithStatus 额外报告是否至少有一家搜到了歌曲。这样工具能区分
// 「歌名确实没有匹配」和「搜到了，但所有平台都因会员/版权拿不到播放地址」。
func (p *MusicPlugin) pickSongWithStatus(ctx context.Context, cfg musicConfig, query string, skip ...string) (song, bool, bool) {
	query = strings.TrimSpace(query)
	if query == "" {
		return song{}, false, false
	}
	matched := false
	for _, source := range p.rankedSources(ctx, cfg) {
		if slices.Contains(skip, source.Key()) {
			continue
		}
		found, ok := source.Search(ctx, p.fetcher, cfg, query)
		if !ok {
			continue
		}
		matched = true
		playURL := source.PlayableURL(ctx, p.fetcher, cfg, found.ID)
		if playURL == "" {
			continue
		}
		found.PlayURL = playURL
		return found, true, true
	}
	return song{}, false, matched
}

// musicPlatformSendsAudio 判断平台能不能把歌发成音频：OneBot 认 record 段；Telegram 和
// QQ 官方由 prepareChannelAudio 把 [CQ:record] 换成本机文件，各自上传（QQ 官方按语音
// file_type 3 上传，平台转码）。其余平台原样发 CQ 码会变成乱字符，只发链接。
func musicPlatformSendsAudio(platform string) bool {
	switch NormalizePlatformID(platform) {
	case PlatformTelegram, PlatformQQOfficial:
		return true
	}
	return IsOneBotPlatform(platform)
}

// musicVoiceReplyWithCover 把歌名和语音拼成一条待分条的回复，翻唱曲目附带 AI 翻唱标记。
//
// 中间那个换行是有用的：语音气泡不显示任何文字，自然分条会把它拆成「先一条歌名、
// 再一条语音」两条消息，否则群里只看到一条不知道是什么的语音。
func musicVoiceReplyWithCover(cfg musicConfig, item song, record string, covered bool) string {
	if !cfg.SendSongInfo {
		return record
	}
	title := item.Title()
	if title == "" {
		return record
	}
	prefix := "🎵 "
	if covered {
		prefix = "🎤 AI 翻唱 · "
	}
	return prefix + title + notificationSplitMarker + record
}

// musicVoiceUnavailableReason 返回不发语音的原因，可以发就返回空串。
func musicVoiceUnavailableReason(cfg musicConfig, item song) string {
	if cfg.MaxDuration > 0 && item.Duration > cfg.MaxDuration {
		return fmt.Sprintf("时长 %s 超过设置的上限，没发语音", formatSongDuration(item.Duration))
	}
	return ""
}

func (p *MusicPlugin) localVoiceEngine() LocalVoiceEngine {
	p.mu.RLock()
	rt := p.runtime
	p.mu.RUnlock()
	if rt == nil {
		return nil
	}
	return rt.localVoiceEngine()
}

func (p *MusicPlugin) prepareSongVoice(ctx context.Context, cfg musicConfig, item song, platforms ...string) (string, error) {
	record, _, err := p.prepareSongVoiceWithCover(ctx, cfg, item, false, false, 0, platforms...)
	return record, err
}

// prepareSongVoiceWithCover 把一首歌做成可以直接发出去的 CQ record，下载、可选 AI 翻唱、转码、共享
// 都在这里，链接解析和点歌走的是同一条路。
func (p *MusicPlugin) prepareSongVoiceWithCover(ctx context.Context, cfg musicConfig, item song, wantCover, explicitCover bool, pitchShift int, platforms ...string) (string, bool, error) {
	if strings.TrimSpace(item.PlayURL) == "" {
		return "", false, fmt.Errorf("拿不到可播放的音频")
	}
	dlCtx, dlCancel := context.WithTimeout(ctx, cfg.Timeout)
	path, err := p.downloadAudio(dlCtx, cfg, item)
	dlCancel()
	if err != nil {
		log.Printf("music download failed: source=%s song=%s: %v", item.Source, item.ID, err)
		// 代理没配好、出口不在大陆这类提示要带出去，聊天里才知道该去改代理；其余错误
		// 带着本机缓存路径，只进日志。
		if diagnostics, _ := ctx.Value(musicDiagnosticsKey{}).(*musicDiagnostics); diagnostics.proxyProblem() != "" {
			return "", false, fmt.Errorf("下载音频失败：%s", diagnostics.proxyProblem())
		}
		return "", false, fmt.Errorf("下载音频失败")
	}
	covered := false
	if wantCover && cfg.CoverMode != musicCoverOff {
		engine := p.localVoiceEngine()
		if engine == nil || !engine.SeedVCInstalled() {
			if explicitCover {
				cleanupLocalMediaFile(path)
				return "", false, fmt.Errorf("本地 Seed-VC 翻唱引擎尚未安装，请先在控制台「模型提供商 → 本地语音与唱歌引擎」一键安装并上传角色参考音频")
			}
		} else {
			coverCtx, coverCancel := context.WithTimeout(ctx, musicCoverTimeout)
			coverPath, coverErr := engine.ConvertSongCover(coverCtx, path, "", pitchShift)
			coverCancel()
			if coverErr != nil {
				cleanupLocalMediaFile(path)
				return "", false, fmt.Errorf("AI 翻唱失败：%w", coverErr)
			}
			cleanupLocalMediaFile(path)
			path = coverPath
			covered = true
		}
	}
	if len(platforms) > 0 && NormalizePlatformID(platforms[0]) == PlatformTelegram {
		encoded := path + ".telegram.mp3"
		artist := item.Artists
		if covered {
			artist = "AI 翻唱（原唱：" + item.Artists + "）"
		}
		if _, err := p.runCommand(ctx, cfg.FFmpegPath, "-hide_banner", "-loglevel", "error", "-y", "-i", path, "-vn", "-codec:a", "libmp3lame", "-q:a", "0", "-metadata", "title="+item.Name, "-metadata", "artist="+artist, encoded); err != nil {
			cleanupLocalMediaFile(path)
			cleanupLocalMediaFile(encoded)
			return "", false, fmt.Errorf("转换 Telegram 音频失败，请检查 ffmpeg")
		}
		cleanupLocalMediaFile(path)
		path = encoded
	} else if encoded, encodeErr := p.encodeSilkIfConfigured(ctx, cfg, path); encodeErr != nil {
		log.Printf("music silk encode failed: song=%s: %v", item.ID, encodeErr)
	} else if encoded != path {
		cleanupLocalMediaFile(path)
		path = encoded
	}
	sharedURL, shared := p.share(path)
	if !shared {
		cleanupLocalMediaFile(path)
		return "", false, fmt.Errorf("本地媒体共享未配置，语音发不出去")
	}
	cleanupLocalMediaFilesLater([]string{path}, musicMediaTTL)
	return "[CQ:record,file=" + escapeCQParameter(sharedURL) + "]", covered, nil
}

// downloadAudio 把音频落到本地缓存文件。
func (p *MusicPlugin) downloadAudio(ctx context.Context, cfg musicConfig, item song) (string, error) {
	if err := os.MkdirAll(cfg.OutputDir, 0o700); err != nil {
		return "", fmt.Errorf("创建音乐缓存目录失败: %w", err)
	}
	file, err := os.CreateTemp(cfg.OutputDir, "diana-music-*"+musicAudioExt(item.PlayURL))
	if err != nil {
		return "", fmt.Errorf("创建音乐缓存文件失败: %w", err)
	}
	path := file.Name()
	if closeErr := file.Close(); closeErr != nil {
		cleanupLocalMediaFile(path)
		return "", fmt.Errorf("创建音乐缓存文件失败: %w", closeErr)
	}
	headers := map[string]string{"User-Agent": resolverUserAgent()}
	if source, ok := p.sourceByKey(item.Source); ok {
		headers["Referer"] = source.Referer()
	}
	diagnostics, _ := ctx.Value(musicDiagnosticsKey{}).(*musicDiagnostics)
	if diagnostics == nil {
		ctx, diagnostics = withMusicDiagnostics(ctx)
	}
	if !p.fetcher.downloadToFile(ctx, cfg, item.PlayURL, path, headers) {
		cleanupLocalMediaFile(path)
		if problem := diagnostics.proxyProblem(); problem != "" {
			return "", fmt.Errorf("下载音频失败：%s", problem)
		}
		return "", fmt.Errorf("下载音频失败")
	}
	return path, nil
}

func musicAudioExt(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return ".mp3"
	}
	ext := strings.ToLower(filepath.Ext(parsed.Path))
	if slices.Contains(musicAudioExtensions, ext) {
		return ext
	}
	return ".mp3"
}

// musicNoticeResponse 在发不出语音时仍然把歌曲信息交出去，
// 并说清楚为什么没有语音——只丢一条「解析失败」等于让人自己猜。
func musicNoticeResponse(item song, reason string) *PluginResponse {
	title := item.Title()
	if title == "" {
		return nil
	}
	return &PluginResponse{
		Handled: true,
		Reply:   "🎵 " + title + "（" + reason + "）",
		Context: "音乐：" + title + "\n  备注：" + reason,
	}
}

// musicSongContext 是给模型看的来源标签。带上平台名，模型才知道刚才那条语音
// 是从哪家放的——分享的是网易云链接、实际从 QQ 音乐放出来的情况是存在的。
func musicSongContext(p *MusicPlugin, item song, note string) string {
	var builder strings.Builder
	builder.WriteString("音乐：")
	builder.WriteString(item.Title())
	if source, ok := p.sourceByKey(item.Source); ok {
		builder.WriteString("\n  来源：")
		builder.WriteString(source.Label())
	}
	if album := strings.TrimSpace(item.Album); album != "" {
		builder.WriteString("\n  专辑：")
		builder.WriteString(album)
	}
	if item.Duration > 0 {
		builder.WriteString("\n  时长：")
		builder.WriteString(formatSongDuration(item.Duration))
	}
	if note = strings.TrimSpace(note); note != "" {
		builder.WriteString("\n  备注：")
		builder.WriteString(note)
	}
	return builder.String()
}

func formatSongDuration(d time.Duration) string {
	total := int(d / time.Second)
	return fmt.Sprintf("%d:%02d", total/60, total%60)
}

// dianaMusicTool 是点歌工具。
type dianaMusicTool struct {
	plugin   *MusicPlugin
	settings SettingValues
	platform string
}

type musicToolResult struct {
	OK       bool   `json:"ok"`
	Action   string `json:"action"`
	Song     string `json:"song"`
	Source   string `json:"source"`
	CQRecord string `json:"cq_record"`
	Reply    string `json:"reply"`
	TaskID   string `json:"task_id,omitempty"`
	Note     string `json:"note,omitempty"`
}

// enqueueCover 把 AI 翻唱登记成后台任务：Seed-VC 转一首歌要几十秒到几分钟（上限 6 分钟），
// 会话里同一时刻只跑一轮回复，同步等着的话这段时间群里谁叫机器人都得排队。这一轮回一句
// 「在唱了」就收，唱好由运行时直接发语音。ok 为 false 表示这次翻唱不会真的发生（引擎没装、
// 拿不到触发消息），调用方照常同步处理：没装引擎时同步那条路会报错或退回原曲。
func (t *dianaMusicTool) enqueueCover(ctx context.Context, cfg musicConfig, found song, explicitCover bool, pitchShift int) (string, bool, error) {
	runtime := t.plugin.boundRuntime()
	usage := llmUsageFromContext(ctx)
	engine := t.plugin.localVoiceEngine()
	if runtime == nil || usage == nil || engine == nil || !engine.SeedVCInstalled() {
		return "", false, nil
	}
	event := usage.event
	platform := t.platform
	task := PluginTask{
		Kind:    "music_cover",
		Name:    "AI 翻唱",
		Request: found.Title(),
		Key:     fmt.Sprintf("music-cover:%s:%s:%s:%d", sessionKey(event), found.Source, found.ID, pitchShift),
		Timeout: musicCoverTimeout + time.Minute,
		Run: func(taskCtx context.Context, _ PluginTaskServices) (PluginTaskResult, error) {
			record, covered, err := t.plugin.prepareSongVoiceWithCover(taskCtx, cfg, found, true, explicitCover, pitchShift, platform)
			if err != nil {
				return PluginTaskResult{}, fmt.Errorf("《%s》%w", found.Title(), err)
			}
			return PluginTaskResult{Messages: musicVoiceMessages(cfg, found, record, covered)}, nil
		},
	}
	result := musicToolResult{OK: true, Action: "song_cover_queued", Song: found.Title(), Source: found.Source,
		Note: "翻唱已在后台开始，唱好后运行时会自动把语音发出来。这一轮只用一句话告诉对方在唱了，不要说已经唱好，也不要描述成品。"}
	if duplicate, ok := runtime.duplicatePluginTask(event, task); ok {
		result.TaskID = duplicate.ID
		body, err := json.Marshal(result)
		return string(body), true, err
	}
	reservation := runtime.reservePluginTasksForTurn(ctx, event, []PluginTask{task})
	switch {
	case len(reservation.reserved) > 0:
		result.TaskID = reservation.reserved[0].id
		if sink := imageAnnouncementSinkFrom(ctx); sink != nil {
			sink.deferTask(
				func() { runtime.startPluginTaskReservation(reservation) },
				func() { runtime.cancelPluginTaskReservation(reservation) },
			)
		} else {
			runtime.startPluginTaskReservation(reservation)
		}
	case len(reservation.duplicates) > 0:
		result.TaskID = reservation.duplicates[0].ID
	default:
		return "", true, fmt.Errorf("《%s》翻唱任务没能启动", found.Title())
	}
	body, err := json.Marshal(result)
	return string(body), true, err
}

// musicVoiceMessages 是后台翻唱做好后发出的消息：和同步点歌一样先一条歌名、再一条语音。
func musicVoiceMessages(cfg musicConfig, item song, record string, covered bool) []OutgoingMessage {
	var messages []OutgoingMessage
	for _, part := range strings.Split(musicVoiceReplyWithCover(cfg, item, record, covered), notificationSplitMarker) {
		if part = strings.TrimSpace(part); part != "" {
			messages = append(messages, OutgoingMessage{Text: part})
		}
	}
	return messages
}

func (t *dianaMusicTool) Name() string { return musicToolName }

func (t *dianaMusicTool) Description() string {
	return `按歌名或歌手点播歌曲，或用机器人自己的音色 AI 翻唱歌曲：QQ 发语音，Telegram 发音频，其他平台发链接。当用户说「唱一首…」「用你的声音唱…」时将 sing_cover 设为 true；普通「放首…」设为 false。聊音乐、问歌词不用。点歌会完成本次回复，不再重复发文字；AI 翻唱在后台做，返回 song_cover_queued 时只回一句在唱了，唱好会自动发出。没有可用音频时如实说明，不说播放成功。`
}

func (t *dianaMusicTool) InputSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "「歌名 歌手」",
			},
			"sing_cover": map[string]any{
				"type":        "boolean",
				"description": "是否使用机器人自己的音色做 AI 翻唱（用户要求「你唱」时为 true，普通点歌放原曲为 false）",
			},
			"pitch_shift": map[string]any{
				"type":        "integer",
				"description": "翻唱升降调半音数（可选，默认 0，范围 -12 到 12，跨性别翻唱时可调整）",
			},
		},
		"required": []string{"query"},
	}
}

func (t *dianaMusicTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.plugin == nil {
		return "", fmt.Errorf("音乐插件未配置")
	}
	query := strings.TrimSpace(configToolString(input, "query"))
	if query == "" {
		return "", fmt.Errorf("query 不能为空")
	}
	singCover := musicToolBool(input, "sing_cover")
	pitchShift := musicToolInt(input, "pitch_shift")
	if pitchShift < -12 {
		pitchShift = -12
	} else if pitchShift > 12 {
		pitchShift = 12
	}
	cfg := musicConfigFromSettings(t.settings)
	searchCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	searchCtx, diagnostics := withMusicDiagnostics(searchCtx)
	found, ok, matched := t.plugin.pickSongWithStatus(searchCtx, cfg, query)
	if !ok {
		if matched {
			if problem := diagnostics.credentialProblem(); problem != "" {
				return "", fmt.Errorf("已找到《%s》，但启用的曲库都没有返回可播放地址；%s", query, problem)
			}
			if problem := diagnostics.proxyProblem(); problem != "" {
				return "", fmt.Errorf("已找到《%s》，但启用的曲库都没有返回可播放地址；%s", query, problem)
			}
			if notes := t.plugin.membershipNotes(searchCtx, cfg); notes != "" {
				return "", fmt.Errorf("已找到《%s》，但启用的曲库都没有返回可播放地址：%s", query, notes)
			}
			return "", fmt.Errorf("已找到《%s》，但启用的曲库都没有返回可播放地址；可能需要对应平台的有效会员 Cookie，或该曲目受版权/地区限制", query)
		}
		if problem := diagnostics.proxyProblem(); problem != "" {
			return "", fmt.Errorf("搜索《%s》时曲库请求失败：%s", query, problem)
		}
		if diagnostics.failed() {
			return "", fmt.Errorf("搜索《%s》时曲库请求异常，请稍后重试或检查曲库配置", query)
		}
		return "", fmt.Errorf("各家曲库都没搜到能放的《%s》，换个歌名或补上歌手再试", query)
	}
	if !musicPlatformSendsAudio(t.platform) {
		body, err := json.Marshal(musicToolResult{OK: true, Action: "song_link", Song: found.Title(), Source: found.Source, Reply: musicLinkReply(found)})
		return string(body), err
	}
	if reason := musicVoiceUnavailableReason(cfg, found); reason != "" {
		return "", fmt.Errorf("《%s》%s", found.Title(), reason)
	}
	wantCover := cfg.CoverMode == musicCoverAlways || (cfg.CoverMode == musicCoverOnDemand && singCover)
	if wantCover {
		if queued, ok, err := t.enqueueCover(ctx, cfg, found, singCover && cfg.CoverMode != musicCoverOff, pitchShift); ok || err != nil {
			return queued, err
		}
	}
	record, covered, err := t.plugin.prepareSongVoiceWithCover(ctx, cfg, found, wantCover, singCover && cfg.CoverMode != musicCoverOff, pitchShift, t.platform)
	if err != nil {
		return "", fmt.Errorf("《%s》%w", found.Title(), err)
	}
	action := "song_ready"
	if covered {
		action = "song_cover_ready"
	}
	body, err := json.Marshal(musicToolResult{
		OK:       true,
		Action:   action,
		Song:     found.Title(),
		Source:   found.Source,
		CQRecord: record,
		Reply:    musicVoiceReplyWithCover(cfg, found, record, covered),
	})
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func musicToolBool(input map[string]any, key string) bool {
	switch v := input[key].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	default:
		return false
	}
}

func musicToolInt(input map[string]any, key string) int {
	switch v := input[key].(type) {
	case int:
		return v
	case float64:
		return int(v)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	default:
		return 0
	}
}

// TerminalResult 让点歌成功后直接结束这一轮：歌已经发出去了，
// 再让模型补一段「我给你放了一首」只会变成两条重复的话。
func (t *dianaMusicTool) TerminalResult(output string) (string, bool) {
	var result musicToolResult
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		return "", false
	}
	if !result.OK || (strings.TrimSpace(result.CQRecord) == "" && result.Action != "song_link") {
		return "", false
	}
	reply := firstNonEmpty(strings.TrimSpace(result.Reply), result.CQRecord)
	return reply, strings.TrimSpace(reply) != ""
}

func musicConfigFromSettings(settings SettingValues) musicConfig {
	timeout := settings.Int(musicSettingTimeout, defaultMusicTimeout)
	if timeout < 5 {
		timeout = defaultMusicTimeout
	}
	maxMB := settings.Int(musicSettingMaxMB, defaultMusicMaxMB)
	if maxMB < 1 {
		maxMB = defaultMusicMaxMB
	}
	bitrate, err := strconv.Atoi(strings.TrimSpace(settings.String(musicSettingBitrate, "")))
	if err != nil || bitrate <= 0 {
		bitrate = defaultMusicBitrate
	}
	maxDuration := settings.Int(musicSettingMaxDuration, defaultMusicMaxDuration)
	if maxDuration < 0 {
		maxDuration = defaultMusicMaxDuration
	}
	coverMode := strings.ToLower(strings.TrimSpace(settings.String(musicSettingCoverMode, musicCoverOnDemand)))
	if coverMode != musicCoverAlways && coverMode != musicCoverOff {
		coverMode = musicCoverOnDemand
	}
	return musicConfig{
		EnabledSources:  musicEnabledSourcesFromSettings(settings),
		PreferredSource: musicPreferredSourceFromSettings(settings),
		SourceOptions:   musicSourceOptionsFromSettings(settings),
		Bitrate:         bitrate,
		MaxDuration:     time.Duration(maxDuration) * time.Second,
		MaxBytes:        int64(maxMB) << 20,
		Timeout:         time.Duration(timeout) * time.Second,
		SendSongInfo:    settings.Bool(musicSettingSendInfo, true),
		CoverMode:       coverMode,
		OutputDir:       musicOutputDir(),
		FFmpegPath:      firstNonEmpty(strings.TrimSpace(os.Getenv("DIANA_TTS_FFMPEG_PATH")), "ffmpeg"),
		SilkEncoder:     strings.TrimSpace(settings.String(musicSettingSilkEncoder, "")),
		SilkBitrate:     musicSilkBitrate,
		Proxy:           musicProxyConfigFromSettings(settings),
	}
}

// musicSourceKeys 是登记在册的曲库键，顺序就是默认的问询顺序。
func musicSourceKeys() []string {
	sources := defaultMusicSources()
	keys := make([]string, 0, len(sources))
	for _, source := range sources {
		keys = append(keys, source.Key())
	}
	return keys
}

func musicSourceOptionsList() []PluginSettingOption {
	sources := defaultMusicSources()
	options := make([]PluginSettingOption, 0, len(sources))
	for _, source := range sources {
		options = append(options, PluginSettingOption{Value: source.Key(), Label: source.Label()})
	}
	return options
}

func musicSourceAPIBaseSetting(key string) string { return key + "_api_base" }
func musicSourceCookieSetting(key string) string  { return key + "_cookie" }

// musicEnabledSourcesFromSettings 读勾选的曲库。没配过就是全开——新装一台机器
// 不该因为「还没勾」而什么都放不出来；勾成空则视为用户明确只留默认那家，
// 否则整个插件会静默失效，比留一家更难排查。
func musicEnabledSourcesFromSettings(settings SettingValues) []string {
	if _, configured := settings[musicSettingSources]; !configured {
		return musicSourceKeys()
	}
	known := musicSourceKeys()
	enabled := make([]string, 0, len(known))
	for _, key := range settings.StringSlice(musicSettingSources) {
		key = strings.TrimSpace(key)
		if slices.Contains(known, key) && !slices.Contains(enabled, key) {
			enabled = append(enabled, key)
		}
	}
	if len(enabled) == 0 {
		return known[:1]
	}
	return enabled
}

func musicPreferredSourceFromSettings(settings SettingValues) string {
	preferred := strings.TrimSpace(settings.String(musicSettingPreferred, ""))
	if !slices.Contains(musicSourceKeys(), preferred) {
		return ""
	}
	return preferred
}

func musicSourceOptionsFromSettings(settings SettingValues) map[string]musicSourceOptions {
	options := make(map[string]musicSourceOptions, len(musicSourceKeys()))
	for _, key := range musicSourceKeys() {
		options[key] = musicSourceOptions{
			APIBase: strings.TrimRight(strings.TrimSpace(settings.String(musicSourceAPIBaseSetting(key), "")), "/"),
			Cookie:  strings.TrimSpace(settings.String(musicSourceCookieSetting(key), "")),
		}
	}
	// 网易云这一项只要 MUSIC_U 的值，贴成整串 Cookie 也认得出来。
	netease := options["netease"]
	netease.Cookie = cookieFieldValue(netease.Cookie, "MUSIC_U")
	options["netease"] = netease
	return options
}

func musicOutputDir() string {
	if dbPath := strings.TrimSpace(os.Getenv("APP_DB_PATH")); dbPath != "" {
		if absolute, err := filepath.Abs(dbPath); err == nil {
			return filepath.Join(filepath.Dir(absolute), "music-cache")
		}
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		return filepath.Join(cacheDir, "diana", "music-cache")
	}
	return filepath.Join(os.TempDir(), "diana-music")
}

// encodeSilkIfConfigured 在配了编码器时把音频转成 Tencent Silk。
//
// 没配就原样返回：常见 OneBot 客户端自己会转码，逼所有人先装一个
// 编码器才能听歌是没必要的门槛。转码失败也返回原文件——发一条客户端可能转不了的
// mp3，好过什么都不发。
//
// 反过来，会自己转码的客户端别配：SnowLuma 收到现成的 Silk 时用 ffmpeg 量时长，
// 量出来是 0，再兜底成 1 秒，QQ 气泡就一直显示 1"（#920）。段里带 duration 它也不认。
func (p *MusicPlugin) encodeSilkIfConfigured(ctx context.Context, cfg musicConfig, audioPath string) (string, error) {
	if cfg.SilkEncoder == "" {
		return audioPath, nil
	}
	pcmPath := audioPath + ".pcm"
	silkPath := audioPath + ".silk"
	defer cleanupLocalMediaFile(pcmPath)

	output, err := p.runCommand(ctx, cfg.FFmpegPath,
		"-hide_banner", "-loglevel", "error", "-y", "-i", audioPath,
		"-ar", "24000", "-ac", "1", "-f", "s16le", pcmPath,
	)
	if err != nil {
		return audioPath, voiceCommandError("系统 ffmpeg 转换 PCM", output, err)
	}
	output, err = p.runCommand(ctx, cfg.SilkEncoder,
		"-i", pcmPath,
		"-o", silkPath,
		"-Fs_API", "24000",
		"-Fs_maxInternal", "24000",
		"-packetlength", "20",
		"-rate", strconv.Itoa(cfg.SilkBitrate),
		"-complexity", "2",
		"-STX=true",
	)
	if err != nil {
		cleanupLocalMediaFile(silkPath)
		return audioPath, voiceCommandError("Silk 编码", output, err)
	}
	header, err := readFilePrefix(silkPath, 16)
	if err != nil || !looksLikeTencentSilk(header) {
		cleanupLocalMediaFile(silkPath)
		return audioPath, fmt.Errorf("Silk 编码器未返回有效 Tencent Silk 音频")
	}
	return silkPath, nil
}

func (p *MusicPlugin) runCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	if p.commandRunner == nil {
		return procgroup.CommandContext(ctx, name, args...).CombinedOutput()
	}
	return p.commandRunner(ctx, name, args...)
}

// 下面几个原来和语音合成插件放在一起，插件拆掉后只剩点歌在用。

type voiceCommandRunner func(context.Context, string, ...string) ([]byte, error)

func voiceCommandError(action string, output []byte, err error) error {
	detail := strings.Join(strings.Fields(string(output)), " ")
	if runes := []rune(detail); len(runes) > 400 {
		detail = string(runes[:400])
	}
	if detail == "" {
		return fmt.Errorf("%s失败: %w", action, err)
	}
	return fmt.Errorf("%s失败: %w (%s)", action, err, detail)
}

func readFilePrefix(path string, maxBytes int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, maxBytes))
}

func looksLikeTencentSilk(audio []byte) bool {
	if bytes.HasPrefix(audio, []byte("#!SILK")) {
		return true
	}
	return len(audio) > 1 && audio[0] == 0x02 && bytes.HasPrefix(audio[1:], []byte("#!SILK"))
}
