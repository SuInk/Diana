// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"fmt"
	"strings"
)

const (
	PlatformOneBotV11    = "onebot-v11"
	PlatformOneBotV11Ext = "onebot-v11-ext"
	PlatformTelegram     = "telegram"
	PlatformQQOfficial   = "qq-official"
	PlatformWeixin       = "weixin"
	PlatformIMessage     = "imessage"
	// PlatformLocal 是内置机器人：不接任何聊天平台，只在控制台聊天页、电话和本地群里说话。
	PlatformLocal = "local"

	ProtocolOneBotV11    = "onebot-v11"
	ProtocolOneBotV11Ext = "onebot-v11-ext"
	ProtocolTelegramBot  = "telegram-bot-api"
	ProtocolQQOfficialWS = "qq-official-gateway-ws"
	ProtocolWeixinILink  = "weixin-ilink-longpoll"
	ProtocolBlueBubbles  = "bluebubbles"
	ProtocolLocal        = "diana-local"

	// PlatformCategory* 用于在 WebUI 里按聊天平台分组。
	PlatformCategoryOneBotV11    = "onebot_v11"
	PlatformCategoryOneBotV11Ext = "onebot_v11_ext"
	PlatformCategoryTelegram     = "telegram"
	PlatformCategoryQQOfficial   = "qq_official"
	PlatformCategoryWeixin       = "weixin"
	PlatformCategoryIMessage     = "imessage"
	PlatformCategoryLocal        = "local"
)

// PlatformInbound 说明消息是怎么进来的。这决定了部署形态：只有 InboundCallback
// 的平台需要一个公网可达的 HTTPS 回调地址，其余两种都是本机主动出站。
type PlatformInbound string

const (
	// InboundReverseWS 由接入端反连到本机监听的 WebSocket。
	InboundReverseWS PlatformInbound = "reverse_ws"
	// InboundOutbound 由本机主动出站建立连接（长轮询或长连接）。
	InboundOutbound PlatformInbound = "outbound"
	// InboundCallback 由平台把事件 POST 到本机暴露的回调地址。
	InboundCallback PlatformInbound = "callback"
)

// PlatformDefinition 描述一个机器人接入平台及其使用的协议适配器。
type PlatformDefinition struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	// Category 是聊天平台本身；Label 是分类的展示名。
	Category      string          `json:"category"`
	CategoryLabel string          `json:"category_label"`
	Description   string          `json:"description,omitempty"`
	Inbound       PlatformInbound `json:"inbound,omitempty"`
	// CallbackPath 是 InboundCallback 平台在本机监听的回调路径，供 WebUI 拼出
	// 完整地址让用户填到对方后台。
	CallbackPath string `json:"callback_path,omitempty"`
	// RichText 表示这个平台的出站适配器能把 Markdown 渲染出来。
	//
	// 判据是「Diana 实际发得出富文本」，不是「平台文档里写了支持」：标成 true 而
	// 适配器还在发纯文本 msgtype，只会让 ** 和 # 以字面量漏进聊天窗口。所以新增
	// 平台时先把出站改成发富文本，再来翻这个字段。
	//
	// 各家认的 Markdown 子集并不一样（QQ 官方机器人不认行内代码，都不认表格），
	// 差异由各自适配器的 platformMarkdownFeatures 抹平。
	RichText bool `json:"rich_text,omitempty"`
	// Untested 表示适配器只按协议文档实现，还没在真实账号上跑通收发。WebUI 据此
	// 给平台打「未测试」标记，提醒用户出问题时先怀疑适配器本身。
	Untested bool `json:"untested,omitempty"`
}

var supportedPlatforms = []PlatformDefinition{
	{ID: PlatformOneBotV11, Name: "OneBot v11", Protocol: ProtocolOneBotV11, Category: PlatformCategoryOneBotV11, CategoryLabel: "OneBot v11", Description: "OneBot v11 正向 WebSocket、反向 WebSocket 和 HTTP 接入", Inbound: InboundReverseWS},
	{ID: PlatformTelegram, Name: "Telegram", Protocol: ProtocolTelegramBot, Category: PlatformCategoryTelegram, CategoryLabel: "Telegram", Description: "官方 Bot API 长轮询，不需要公网地址", Inbound: InboundOutbound, RichText: true},
	{ID: PlatformQQOfficial, Name: "QQ 官方机器人", Protocol: ProtocolQQOfficialWS, Category: PlatformCategoryQQOfficial, CategoryLabel: "QQ 官方机器人", Description: "QQ 开放平台 WebSocket 网关，出站长连接，不需要公网地址", Inbound: InboundOutbound, RichText: true},
	{ID: PlatformWeixin, Name: "微信", Protocol: ProtocolWeixinILink, Category: PlatformCategoryWeixin, CategoryLabel: "微信", Description: "腾讯 iLink Bot 扫码登录，长轮询收发私聊，不需要公网地址", Inbound: InboundOutbound, Untested: true},
	{ID: PlatformLocal, Name: "内置机器人", Protocol: ProtocolLocal, Category: PlatformCategoryLocal, CategoryLabel: "内置", Description: "只在 Diana 里：不接任何聊天平台，不用填连接，在控制台聊天页私聊、打电话，也能拉进本地群一起讨论", Inbound: InboundOutbound, RichText: true},
	{ID: PlatformIMessage, Name: "iMessage", Protocol: ProtocolBlueBubbles, Category: PlatformCategoryIMessage, CategoryLabel: "iMessage", Description: "通过 Mac 上的 BlueBubbles Server 收发，webhook 回调需要 Mac 能访问到本机", Inbound: InboundCallback, CallbackPath: IMessageCallbackPath, Untested: true},
	{ID: PlatformOneBotV11Ext, Name: "OneBot v11 扩展", Protocol: ProtocolOneBotV11Ext, Category: PlatformCategoryOneBotV11Ext, CategoryLabel: "OneBot v11 扩展", Description: "OneBot v11 外部桥接扩展，复用 WS/HTTP 传输，支持可选 external_user_id / external_group_id 展示", Inbound: InboundReverseWS},
}

// IsOneBotPlatform 判断平台是否走 OneBot v11 适配器（含标准版和外部桥接扩展版）。
func IsOneBotPlatform(id string) bool {
	def, ok := PlatformByID(id)
	return ok && (def.Protocol == ProtocolOneBotV11 || def.Protocol == ProtocolOneBotV11Ext)
}

// IsQQOneBotPlatform 判断平台是否为标准 QQ OneBot v11（排除不适用 QQ 头像等规则的外部扩展）。
func IsQQOneBotPlatform(id string) bool {
	def, ok := PlatformByID(id)
	return ok && def.Protocol == ProtocolOneBotV11
}

// SupportedPlatforms 返回平台注册表副本。
func SupportedPlatforms() []PlatformDefinition {
	return append([]PlatformDefinition(nil), supportedPlatforms...)
}

// QQOfficialMemberAvatarURL 给出 QQ 官方机器人眼里某个用户的头像地址。openid 只在
// 签发它的那台机器人（AppID）下有意义，所以两个都要；对不上的组合 qlogo 回的是
// 一张统一的默认头像，形状不对时干脆不给。
func QQOfficialMemberAvatarURL(appID, openID string) string {
	appID, openID = strings.TrimSpace(appID), strings.TrimSpace(openID)
	if appID == "" || len(openID) != 32 {
		return ""
	}
	for _, char := range appID {
		if char < '0' || char > '9' {
			return ""
		}
	}
	for _, char := range openID {
		if !('0' <= char && char <= '9' || 'a' <= char && char <= 'f' || 'A' <= char && char <= 'F') {
			return ""
		}
	}
	return "https://q.qlogo.cn/qqapp/" + appID + "/" + openID + "/640"
}

// NormalizePlatformID 归一化平台 ID：大小写、空白和常见写法都收敛到注册表里的
// 那一个值，空值按默认平台处理。调用方遍布配置、路由和存储，不能直接比较字符串。
func NormalizePlatformID(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "onebot", "onebot-v11", "onebot v11":
		return PlatformOneBotV11
	case "onebot-v11-ext", "onebot_v11_ext", "onebot-ext", "onebot v11 ext", "onebot v11 扩展":
		return PlatformOneBotV11Ext
	case "telegram", "tg", "telegram bot":
		return PlatformTelegram
	case "qq-official", "qq_official", "qqbot", "qq bot", "qq official":
		return PlatformQQOfficial
	// 下面几家已暂时下线，别名仍收敛到原来的 ID，老配置才能被认出来并提示下线。
	case "dingtalk", "ding", "ding-talk", "钉钉":
		return "dingtalk"
	case "feishu", "lark", "飞书":
		return "feishu"
	case "wecom", "wework", "work-weixin", "企业微信":
		return "wecom"
	case "weixin", "wechat", "ilink", "微信":
		return PlatformWeixin
	case "imessage", "i-message", "bluebubbles", "apple-messages":
		return PlatformIMessage
	case "local", "builtin", "built-in", "内置", "内置机器人":
		return PlatformLocal
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

// PlatformInboundMode 返回平台的消息入站方式，未知平台按出站处理。
func PlatformInboundMode(id string) PlatformInbound {
	def, ok := PlatformByID(id)
	if !ok {
		return InboundOutbound
	}
	return def.Inbound
}

// PlatformSupportsRichText 判断平台的出站适配器能不能渲染 Markdown。
// 未知平台按不能处理：宁可多降级一次，也不要把标记以字面量发出去。
func PlatformSupportsRichText(id string) bool {
	def, ok := PlatformByID(id)
	return ok && def.RichText
}

// PlatformNeedsCallback 判断平台是否要求本机暴露公网回调地址。
func PlatformNeedsCallback(id string) bool {
	return PlatformInboundMode(id) == InboundCallback
}

// NewChannelForConfig 按平台造出对应的通道实现。
//
// 三处工厂（启动时的配置集、WebUI 单机器人保存、默认工厂）以前各写一份平台判断，
// 分叉过一次就出过「一边认这个平台、另一边不认」的线上问题。新增平台后分支更多，
// 所以收敛到这一个函数。OneBot 反向 WS 的共享监听器仍由调用方提供；
// HTTP 工厂实例需由调用方同时挂载事件上报路由。
func NewChannelForConfig(cfg BotConfig) Channel {
	switch NormalizePlatformID(cfg.Platform) {
	case PlatformOneBotV11, PlatformOneBotV11Ext:
		switch cfg.WithDefaults().OneBotTransport {
		case OneBotTransportForwardWS:
			return NewOneBotChannel(OneBotConfig{Endpoint: cfg.OneBotWSEndpoint, AccessToken: cfg.OneBotAccessToken})
		case OneBotTransportHTTP:
			return NewOneBotHTTPChannel(OneBotConfig{Endpoint: cfg.OneBotHTTPURL, AccessToken: cfg.OneBotAccessToken, HTTPSecret: cfg.OneBotHTTPSecret})
		}
	case PlatformTelegram:
		return NewTelegramChannel(TelegramConfig{
			BotToken:     cfg.TelegramBotToken,
			APIBaseURL:   cfg.TelegramAPIBaseURL,
			RichMessages: cfg.TelegramRichMessagesEnabled(),
		})
	case PlatformQQOfficial:
		return NewQQOfficialChannel(QQOfficialConfig{
			AppID:     cfg.QQAppID,
			AppSecret: cfg.QQAppSecret,
			Sandbox:   cfg.QQSandbox,
		})
	case PlatformWeixin:
		return NewWeixinChannel(WeixinConfig{
			ProfileID: cfg.ID,
			BotToken:  cfg.WeixinBotToken,
			BotID:     cfg.WeixinBotID,
			BaseURL:   cfg.WeixinBaseURL,
		})
	case PlatformLocal:
		return newLocalChannel(cfg)
	case PlatformIMessage:
		return NewIMessageChannel(IMessageConfig{
			ProfileID:    cfg.ID,
			ServerURL:    cfg.IMessageServerURL,
			Password:     cfg.IMessagePassword,
			WebhookToken: cfg.IMessageWebhookToken,
			PollSeconds:  cfg.IMessagePollSeconds,
		})
	default:
		// 不在注册表里的平台（老配置里已下线的平台）给一个只报告原因的占位通道。
		return newUnsupportedPlatformChannel(cfg)
	}
	return nil
}

// PlatformByID 查找平台定义。
func PlatformByID(id string) (PlatformDefinition, bool) {
	id = NormalizePlatformID(id)
	for _, platform := range supportedPlatforms {
		if platform.ID == id {
			return platform, true
		}
	}
	return PlatformDefinition{}, false
}

// retiredPlatformNames 是暂时下线的接入平台（ID → 展示名）。老配置里可能还留着
// 这些平台的机器人：它们照常加载和列出，只是不启动通道，状态里说明已下线。
var retiredPlatformNames = map[string]string{
	"dingtalk": "钉钉",
	"feishu":   "飞书",
	"wecom":    "企业微信",
}

// RetiredPlatformName 判断平台是否已暂时下线，是的话返回它的展示名。
func RetiredPlatformName(id string) (string, bool) {
	name, ok := retiredPlatformNames[NormalizePlatformID(id)]
	return name, ok
}

// UnsupportedPlatformMessage 给不受支持的平台一句面向用户的说明。
func UnsupportedPlatformMessage(id string) string {
	if name, ok := RetiredPlatformName(id); ok {
		return fmt.Sprintf("%s 平台已暂时下线，这个机器人不会启动", name)
	}
	return fmt.Sprintf("不支持的平台 %q，这个机器人不会启动", strings.TrimSpace(id))
}

// ValidatePlatform 校验平台是否有可用适配器。
func ValidatePlatform(id string) error {
	if _, ok := PlatformByID(id); !ok {
		if name, retired := RetiredPlatformName(id); retired {
			return fmt.Errorf("diana: %s 平台已暂时下线", name)
		}
		return fmt.Errorf("diana: unsupported platform %q", id)
	}
	return nil
}
