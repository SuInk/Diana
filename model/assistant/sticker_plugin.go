// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "context"

const (
	stickerPluginID = "official.sticker-sender"

	stickerSettingHistoryLimit   = "history_limit"
	stickerSettingSearchResults  = "search_results"
	stickerSettingIncludeGeneric = "include_generic_animated"
	// 共享开关原来叫 cross_group / cross_private、默认关。前端保存时会把默认值一起写进库，
	// 只改默认值的话，保存过设置的实例还是关着；换个键名让旧值作废，统一回到默认开。
	stickerSettingCrossGroup   = "share_groups"
	stickerSettingCrossPrivate = "share_private"
	stickerSettingLibraryLimit = "library_capacity"
	stickerSettingTurnLimit    = "turn_limit"
	stickerSettingHourlyLimit  = "hourly_limit"
	// stickerSettingStandardFilter 打开后按主人写的标准筛表情包，见 sticker_standard.go。
	stickerSettingStandardFilter = "standard_filter"
	// stickerSettingStyles 是只发哪些画风大类，见 stickerStyleFilter。
	stickerSettingStyles = "styles"
	// stickerSettingQQOfficialShrink 打开后 QQ 官方机器人发表情包前把大图缩小，见 stickerSendPath。
	stickerSettingQQOfficialShrink = "qq_official_shrink"
	// stickerSettingQQOfficialLongEdge 是官方机器人缩小表情包时的最大长边（像素）。
	stickerSettingQQOfficialLongEdge = "qq_official_long_edge"
)

// StickerPlugin exposes a conversation-local sticker library backed by durable message history.
type StickerPlugin struct{}

func NewStickerPlugin() *StickerPlugin { return &StickerPlugin{} }

func (p *StickerPlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:          stickerPluginID,
		Name:        "表情包发送",
		Version:     "0.2.10",
		Description: "启用内置 Agent 后，从持久表情资产库中按关键词检索候选；当前会话和其他群聊、私聊（默认共享）各有独立配额。Agent 查看候选的名称、标签与简介后选择一张发送，显式搜索时也会把候选预览图带给支持识图的模型；本会话几小时内发过的不再给，更早发过的往后排（在别的群刚发过的也算，一天内逐渐恢复）；可选按自定标准筛掉不合适的表情包、只发某几种画风。",
		Official:    true,
		BuiltIn:     true,
		Permissions: []string{"message:read", "message:send"},
		Commands: []PluginCommandSpec{{
			Name:            "remove",
			Kind:            PluginCommandSlash,
			Usage:           "/remove",
			Description:     "引用表情包图片发送，移出表情包库并拉黑",
			AudienceSetting: commandAudienceSettingKey,
		}},
		Settings: []PluginSettingSpec{
			{
				Key:         stickerSettingHistoryLimit,
				Label:       "每个范围候选上限",
				Description: "当前会话和已开启的共享范围分别最多读取多少个持久表情资产。旧配置继续兼容。",
				Type:        PluginSettingTypeNumber,
				Default:     1000,
				Min:         settingRange(100),
				Max:         settingRange(4096),
			},
			{
				Key:         stickerSettingSearchResults,
				Label:       "候选返回数量",
				Description: "每次搜索最多交给 Agent 多少个候选。图片不会在搜索阶段发送。",
				Type:        PluginSettingTypeNumber,
				Default:     8,
				Min:         settingRange(3),
				Max:         settingRange(20),
			},
			{
				Key:         stickerSettingTurnLimit,
				Label:       "每轮最多发几张",
				Description: "机器人一次回复里最多发几张表情包。",
				Type:        PluginSettingTypeNumber,
				Default:     1,
				Min:         settingRange(1),
				Max:         settingRange(5),
			},
			{
				Key:         stickerSettingHourlyLimit,
				Label:       "每个会话每小时最多发几张",
				Description: "同一个群聊或私聊在任意一小时内最多发几张表情包，到了上限这段时间只用文字回应。默认 0 不限；哪个会话发得太密再单独调。",
				Type:        PluginSettingTypeNumber,
				Default:     0,
				Min:         settingRange(0),
				Max:         settingRange(120),
			},
			{
				Key:         stickerSettingStandardFilter,
				Label:       "按标准筛表情包",
				Description: "开启后，识图模型给表情包做标注时顺带按提示词「表情包标注 · 发送标准」判一句合不合，不另花调用，判过不合的之后不再拿给模型挑。标准可在提示词设置里改，写想要什么样的图，比如“可爱、画面干净，不要实拍糊图”；改了之后旧判定作废。开启前收的旧图没判过，照常给，拿给模型看时每次在后台补标几张（每张一次看图调用）。",
				Type:        PluginSettingTypeBool,
				Default:     false,
			},
			{
				Key:         stickerSettingStyles,
				Label:       "发送的画风",
				Description: "只发勾选画风的表情包，全选（默认）不筛。画风是标注时由识图模型判的大类，偶尔会判错；还没判过画风的旧图在只勾部分画风时先不发，被关键词搜到时在后台补判一次（一次看图调用）。",
				Type:        PluginSettingTypeMultiSelect,
				Default:     append([]string(nil), StickerCategories...),
				Options:     stickerStyleOptions(),
			},
			{
				Key:         stickerSettingLibraryLimit,
				Label:       "每个会话表情包上限",
				Description: "每个群聊或私聊最多收录多少张不同的表情包。超出后淘汰最久没人发、机器人也最久没用过的；只移出表情包库，聊天记录里的图片不受影响。",
				Type:        PluginSettingTypeNumber,
				Default:     1000,
				Min:         settingRange(50),
				Max:         settingRange(10000),
			},
			{
				Key:         stickerSettingCrossGroup,
				Label:       "跨群共享表情包",
				Description: "在一个群里收到的表情包，到别的群也能发。默认开启，不会跨机器人配置。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         stickerSettingCrossPrivate,
				Label:       "跨私聊共享表情包",
				Description: "私聊里收到的表情包，到群里和别的私聊也能发。默认开启，不会暴露来源用户。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         stickerSettingIncludeGeneric,
				Label:       "收录未命名动画表情",
				Description: "把名称只有动画表情的图片也纳入随机候选；关闭后只使用带具体名称的表情包。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         stickerSettingQQOfficialShrink,
				Label:       "QQ 官方机器人缩小表情包",
				Description: "官方机器人发不了 QQ 表情，表情包只能当普通图片发、显示得很大。开启后长边超过下面尺寸的先等比缩小再发；动图不缩。默认开启。",
				Type:        PluginSettingTypeBool,
				Default:     true,
			},
			{
				Key:         stickerSettingQQOfficialLongEdge,
				Label:       "官方机器人表情包最大长边",
				Description: "缩小后的长边像素，只缩不放。QQ 会把 40～50 像素以下的图撑到最小尺寸，723 以上的撑满气泡。默认 160。",
				Type:        PluginSettingTypeNumber,
				Default:     stickerSendDefaultLongEdge,
				Min:         settingRange(50),
				Max:         settingRange(723),
				Unit:        "像素",
				ShowWhen:    &PluginSettingCondition{Key: stickerSettingQQOfficialShrink, Values: []string{"true"}},
			},
			commandAudienceSetting(CommandAudienceManagers, "谁能用 /remove。选「所有人」后群成员也能把表情包移出库并拉黑；"),
		},
	}
}

func stickerStyleOptions() []PluginSettingOption {
	options := make([]PluginSettingOption, 0, len(StickerCategories))
	for _, category := range StickerCategories {
		options = append(options, PluginSettingOption{Value: category, Label: category})
	}
	return options
}

// stickerStyleFilter 返回允许发的画风大类；没设或全选时返回 nil，表示不筛。和界面上多选框的
// 说法一致，一个都没勾就是全部停用，返回空表，什么画风都不发。
func stickerStyleFilter(settings SettingValues) map[string]bool {
	if _, set := settings[stickerSettingStyles]; !set {
		return nil
	}
	allowed := map[string]bool{}
	for _, value := range settings.StringSlice(stickerSettingStyles) {
		if category := NormalizeStickerCategory(value); category != "" {
			allowed[category] = true
		}
	}
	if len(allowed) == len(StickerCategories) {
		return nil
	}
	return allowed
}

// stickerStyleAllowed 判断一张表情包的画风能不能发；没判过画风的只在不筛时能发。
func stickerStyleAllowed(allowed map[string]bool, category string) bool {
	return allowed == nil || allowed[NormalizeStickerCategory(category)]
}

func (p *StickerPlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

// RunChatCommand 执行 /remove：引用一张表情包图片，把它移出表情包库并拉黑。
func (p *StickerPlugin) RunChatCommand(ctx context.Context, req ChatCommandRequest) string {
	if req.runtime == nil || req.Command.Name != "remove" {
		return ""
	}
	if req.Args != "" {
		return "用法：/remove（请引用要移除的表情包图片发送）"
	}
	return runOwnerStickerRemove(ctx, req.runtime, req.Event)
}
