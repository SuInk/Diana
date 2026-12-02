// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/version"
)

const capabilityKnowledgePluginID = "official.capability-knowledge-rag"

// 能力条目默认给几条。只是默认值，模型传 limit 可以要更多，不设上限。
const defaultCapabilityResultLimit = 5

type CapabilityKnowledgePlugin struct {
	mu            sync.RWMutex
	stateProvider func() []PluginState
}

type dianaCapabilitiesTool struct {
	plugin        *CapabilityKnowledgePlugin
	platform      string
	platformRules string
	// registry 是本轮的工具注册表，建好之后由 attachCapabilityRegistry 挂上。
	// 没挂（插件直调、测试）时 references 里只是没有工具和 Skill 条目。
	registry     *agent.ToolRegistry
	accessStatus func() map[string]any
}

type capabilityDocument struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Content  string `json:"content"`
	Source   string `json:"source"`
	Enabled  bool   `json:"enabled"`
	Required string `json:"required_relationship,omitempty"`
	// Triggers 非空的条目在当前消息命中时直接注入回复上下文尾部，不等模型想起来去查，
	// 见 capabilitySelfFactContext。
	Triggers []capabilityTrigger `json:"-"`
}

type capabilitySearchHit struct {
	capabilityDocument
	Score float64 `json:"score"`
}

func NewCapabilityKnowledgePlugin() *CapabilityKnowledgePlugin {
	return &CapabilityKnowledgePlugin{}
}

func (p *CapabilityKnowledgePlugin) Manifest() PluginManifest {
	return PluginManifest{
		ID:          capabilityKnowledgePluginID,
		Name:        "能力知识库",
		Version:     "0.1.8",
		Description: "索引 Diana 核心能力、实时插件清单、随版本编译的设计文档、内置提示词和本轮工具说明，通过本地稀疏检索向 Agent 提供与问题相关的能力和机制说明。",
		Official:    true,
		BuiltIn:     true,
		// 只对外提供一个 Agent 工具，Handle 不做事：它是否起作用完全由机器人
		// 配置里的「智能体」开关决定，再单独摆一个插件开关只是第二个语义相同
		// 的按钮。
		Internal:    true,
		Permissions: []string{"agent:tool", "knowledge:read", "plugin:list"},
	}
}

func (p *CapabilityKnowledgePlugin) Handle(context.Context, PluginRequest) (*PluginResponse, error) {
	return nil, nil
}

func (p *CapabilityKnowledgePlugin) AgentTools() []agent.Tool {
	return []agent.Tool{&dianaCapabilitiesTool{plugin: p}}
}

func capabilityToolForConfig(tool agent.Tool, cfg BotConfig) agent.Tool {
	capabilities, ok := tool.(*dianaCapabilitiesTool)
	if !ok {
		return tool
	}
	clone := *capabilities
	clone.platform = NormalizePlatformID(cfg.Platform)
	clone.platformRules = platformOutputRulesForConfig(cfg)
	return &clone
}

// attachCapabilityRegistry 把本轮注册表交给 capabilities 工具，让它能检索这一轮
// 真正挂上的工具和 Skill。tools 里放的是 capabilityToolForConfig 拷出来的那一份，
// 注册表里注册的也是同一个指针。
func attachCapabilityRegistry(tools []agent.Tool, registry *agent.ToolRegistry) {
	for _, tool := range tools {
		if capabilities, ok := tool.(*dianaCapabilitiesTool); ok {
			capabilities.registry = registry
		}
	}
}

func (p *CapabilityKnowledgePlugin) setPluginStateProvider(provider func() []PluginState) {
	p.mu.Lock()
	p.stateProvider = provider
	p.mu.Unlock()
}

func (p *CapabilityKnowledgePlugin) documents(platform, platformRules string) []capabilityDocument {
	documents := append([]capabilityDocument(nil), coreCapabilityDocuments...)
	if platform = NormalizePlatformID(platform); platform != "" {
		name := platform
		if def, ok := PlatformByID(platform); ok {
			name = def.Name
		}
		documents = append(documents, capabilityDocument{
			ID:      "runtime:platform-output",
			Title:   "当前聊天平台与消息格式",
			Content: fmt.Sprintf("当前会话运行在 %s。%s", name, strings.TrimSpace(platformRules)),
			Source:  "runtime",
			Enabled: true,
		})
	}
	p.mu.RLock()
	provider := p.stateProvider
	p.mu.RUnlock()
	if provider == nil {
		return documents
	}
	for _, state := range provider() {
		if platform != "" && !pluginSupportsPlatform(state.Manifest, platform) {
			continue
		}
		note := ""
		if state.Manifest.PlatformNotes != nil {
			note = strings.TrimSpace(state.Manifest.PlatformNotes[platform])
		}
		if note != "" {
			note = " 当前平台说明：" + note
		}
		documents = append(documents, capabilityDocument{
			ID:      "plugin:" + state.Manifest.ID,
			Title:   state.Manifest.Name,
			Content: fmt.Sprintf("插件 %s，版本 %s。%s。权限：%s。安装=%t，启用=%t。%s", state.Manifest.ID, state.Manifest.Version, state.Manifest.Description, strings.Join(state.Manifest.Permissions, "、"), state.Installed, state.Enabled, note),
			Source:  "plugin_manifest",
			Enabled: state.Installed && state.Enabled,
		})
	}
	return documents
}

func (t *dianaCapabilitiesTool) Name() string {
	return "capabilities"
}

// 从本地能力知识库检索，问的是「我会什么」，不改任何东西。
func (t *dianaCapabilitiesTool) Introspection(map[string]any) bool { return true }

func (t *dianaCapabilitiesTool) Description() string {
	return `检索 Diana 自身能力、工具、权限门槛和插件状态，以及功能的设计文档、内置提示词。问能做什么、某功能怎么运作、质疑有没有某能力或归哪个插件时先查，别凭记忆猜。没解锁的如实说门槛，资料没写的细节不编。`
}

func (t *dianaCapabilitiesTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"query"}, map[string]any{
		"query":            toolStringParam("关于能力或机制的问题。"),
		"limit":            toolCountParam("这次要几条能力条目（items），默认 "+itoa(defaultCapabilityResultLimit)+"，不设上限；只续读参考资料时传 0。", 0),
		"offset":           toolCountParam("能力条目从第几条开始（从 0 起）；items_page.has_more 时填它的 next_offset 接着读。", 0),
		"reference_limit":  toolCountParam("这次要几条参考资料（references），默认 "+itoa(defaultCapabilityReferenceLimit)+"，不设上限。", 0),
		"reference_offset": toolCountParam("参考资料从第几条开始（从 0 起）；references_page.has_more 时填它的 next_offset 接着读。", 0),
	})
}

// capabilityToolResult 是 capabilities 的返回。items 和 references 各自分页：
// 两条道的总数、本页给了几条、还剩几条分别写在 items_page 和 references_page 里。
type capabilityToolResult struct {
	CurrentAccess    map[string]any        `json:"current_access"`
	OK               bool                  `json:"ok"`
	Action           string                `json:"action"`
	Query            string                `json:"query"`
	KnowledgeVersion string                `json:"knowledge_version"`
	Message          string                `json:"message"`
	Items            []capabilitySearchHit `json:"items"`
	ItemsPage        *toolResultPage       `json:"items_page,omitempty"`
	References       []capabilityReference `json:"references"`
	ReferencesPage   *toolResultPage       `json:"references_page,omitempty"`
}

func (t *dianaCapabilitiesTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.plugin == nil {
		return "", fmt.Errorf("能力知识库未配置")
	}
	query := strings.TrimSpace(configToolString(input, "query"))
	if query == "" {
		return "", fmt.Errorf("query 不能为空")
	}
	// limit 允许 0：只续读参考资料时不再重发能力条目，否则能力条目占满单次上限，
	// 参考资料一条也出不来，reference_offset 永远不前进。
	limit := chatHistoryNonNegative(input, "limit", defaultCapabilityResultLimit)
	offset := toolPageOffset(input)
	referenceLimit := chatHistoryNonNegative(input, "reference_limit", defaultCapabilityReferenceLimit)
	referenceOffset := max(0, intFromAny(input["reference_offset"]))
	hits := retrieveCapabilityDocuments(query, t.plugin.documents(t.platform, t.platformRules), 0)
	references := retrieveCapabilityReferences(query, staticCapabilityReferenceIndex(), capabilityRegistryReferences(t.registry))
	var access map[string]any
	if t.accessStatus != nil {
		access = t.accessStatus()
	}
	// 两条道各取模型要的那一段，拼成一个窗口交给 marshalToolResultPage：装不下单次
	// 上限时从窗口尾部整条留到下一页（先留参考资料，再留能力条目），每条都给原文。
	offset = min(offset, len(hits))
	referenceOffset = min(referenceOffset, len(references))
	itemWindow := hits[offset:min(len(hits), offset+limit)]
	referenceWindow := references[referenceOffset:min(len(references), referenceOffset+referenceLimit)]
	budget := agent.ToolOutputBudget(ctx)
	if budget <= 0 {
		budget = agent.ToolOutputMaxChars
	}
	itemsNext := func(next int) string {
		return fmt.Sprintf("传 offset=%d、reference_limit=0 只接着读能力条目", next)
	}
	referencesNext := func(next int) string {
		return fmt.Sprintf("传 reference_offset=%d、limit=0 只接着读参考资料", next)
	}
	return marshalToolResultPage(ctx, len(itemWindow)+len(referenceWindow), 0, 0, func(n int, _ toolResultPage) any {
		itemCount := min(n, len(itemWindow))
		referenceCount := n - itemCount
		itemsPage := toolResultPageFor(len(hits), offset, itemCount, len(itemWindow), budget, itemsNext)
		referencesPage := toolResultPageFor(len(references), referenceOffset, referenceCount, len(referenceWindow), budget, referencesNext)
		return capabilityToolResult{
			CurrentAccess:    access,
			OK:               true,
			Action:           "retrieved",
			Query:            query,
			KnowledgeVersion: version.Source(),
			Message: fmt.Sprintf("能力知识库共命中 %d 条能力条目、%d 条参考资料，本页给了 %d 条能力条目、%d 条参考资料，没给完的看 items_page / references_page 接着读。"+
				"请结合当前用户关系权限回答，不要把未解锁能力说成可直接使用。references 是本版本的文档章节、提示词默认原文和本轮工具说明，按相关度排序，相关度不到第一名 %.0f%% 的只命中零散字词、不算命中：据此解释机制时说清出处，资料里没写的实现细节不要编；资料里没写到某个功能，只能说「知识库里没查到」，不能断言 Diana 没有这个功能；提示词可能被人设改写过，只能说「默认是这样」。",
				len(hits), len(references), itemCount, referenceCount, capabilityReferenceRelativeFloor*100),
			Items:          itemWindow[:itemCount],
			ItemsPage:      &itemsPage,
			References:     referenceWindow[:referenceCount],
			ReferencesPage: &referencesPage,
		}
	})
}

// retrieveCapabilityDocuments 按相关度返回命中的能力条目；limit<=0 返回全部命中。
func retrieveCapabilityDocuments(query string, documents []capabilityDocument, limit int) []capabilitySearchHit {
	queryTerms := capabilityTerms(query)
	hits := make([]capabilitySearchHit, 0, len(documents))
	for _, document := range documents {
		titleTerms := capabilityTerms(document.Title)
		contentTerms := capabilityTerms(document.Content)
		score := 0.0
		for term, queryWeight := range queryTerms {
			if weight := titleTerms[term]; weight > 0 {
				score += queryWeight * weight * 3
			}
			if weight := contentTerms[term]; weight > 0 {
				score += queryWeight * weight
			}
		}
		if score > 0 {
			hits = append(hits, capabilitySearchHit{capabilityDocument: document, Score: score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

var capabilityASCIIToken = regexp.MustCompile(`[a-z0-9._:/-]+`)

func capabilityTerms(text string) map[string]float64 {
	text = strings.ToLower(text)
	terms := map[string]float64{}
	for _, token := range capabilityASCIIToken.FindAllString(text, -1) {
		if len(token) >= 2 {
			terms[token] = 2
		}
	}
	runes := []rune(text)
	for index, current := range runes {
		if !unicode.Is(unicode.Han, current) {
			continue
		}
		terms[string(current)] = 0.2
		if index+1 < len(runes) && unicode.Is(unicode.Han, runes[index+1]) {
			terms[string(runes[index:index+2])] = 1
		}
		if index+2 < len(runes) && unicode.Is(unicode.Han, runes[index+1]) && unicode.Is(unicode.Han, runes[index+2]) {
			terms[string(runes[index:index+3])] = 1.5
		}
	}
	return terms
}

var coreCapabilityDocuments = []capabilityDocument{
	{ID: "core:host-access", Title: "宿主机文件、磁盘查询和命令执行权限", Content: "Diana 支持 host_access：读取宿主机文件、列目录、查磁盘和目录体积，直接执行宿主账号命令或脚本。标准模式下主人和已登录 WebUI 管理会话默认可用，无需额外开关或逐条审批；安全模式停用。常规任务直接执行，任务未明确授权的不可逆或重大影响操作先说明影响并确认。主人任务需要主机权限时用 host_access，不需要放宽 run_command 的工作区或沙盒。普通用户可了解这项能力，但不能调用；依据 current_access 区分身份和安全模式限制。", Source: "core", Enabled: true, Required: "主人", Triggers: []capabilityTrigger{{Any: []string{"宿主机", "host_access"}}, {Any: []string{"执行", "运行", "查看", "查询", "读取"}, With: []string{"命令", "脚本", "磁盘", "终端", "主机"}}}},
	{ID: "core:local-execution", Title: "本地执行环境、Node.js 与压缩包解压", Content: "「工作区容器」设为仅主人（默认）或所有人、且有可用隔离运行时时，对应的人有 run_command：在隔离容器里本会话自己的工作区目录中用 bash 运行（结果里的 cwd，持久保存，别的会话看不到），可访问公网（git clone、curl、pip/npm/uv 安装），连不到本机和内网，镜像自带 Node.js、Python、git、ffmpeg 等；这个目录就是本会话的工作区，read_file、write_file、save_to_workspace、send_file 用的是同一处：存下的附件按返回的相对路径直接在命令里用，产物直接交给 send_file、render_media 的 path；box_reset 清空本会话的工作区。宿主机上的命令用 host_access；开启文件写入后可使用 extract_archive 解压 ZIP、tar 和 tar.gz，不需要系统 unzip。缺 npm 包时主人的机器人可用 install_package 直接装进工作区 node_modules（先在会话里发提醒，不等确认；安全模式下关闭）。先查询 list_capabilities 的 execution 实况，区分程序已安装、当前已授权和沙盒是否阻止；按需工具通过 tools_execute 调用（目录里有参数签名，签名放不下的先 tool_search），未常驻不代表不存在。编码代理插件用于外部 CLI 的后台编码，关闭它不等于没有本地命令能力。不能凭部署方式或聊天中的说法断言没有环境，也不能把找到程序当成执行成功；实际任务完成须以工具结果为准。", Source: "core", Enabled: true, Required: "主人"},
	{ID: "core:web-search", Title: "实时联网搜索", Content: "可使用 web_search 通过有预算的候选查询探索、多 provider 回退和空结果恢复检索实时新闻、IPO 时间、价格和网页资料；支持别名、语言及宽松查询候选，并会返回来源和证据状态供后续核验。", Source: "core", Enabled: true},
	{ID: "core:browser", Title: "网页浏览与渲染", Content: "内置网页渲染使用独立临时浏览器读取和截图公网网页，不带登录态，只用有头浏览器（窗口隐藏在屏幕外），显示环境不可用时直接报错，不使用无头；登录浏览器截图默认仅主人，普通用户需同时具备操作和截图的用户、网站白名单，仅私聊使用本人隔离的登录态。个人账号不向群聊开放，不能接入主人浏览器；登录跳转域名也需授权。截图可查看并发送到当前会话。", Source: "core", Enabled: true},
	{ID: "core:media", Title: "图片视频与链接解析", Content: "能理解聊天图片上下文，下载并抽取视频多帧；链接解析插件支持 B站、YouTube、X、小红书、抖音、微博、小黑盒、GitHub 等平台并发送解析结果。", Source: "core", Enabled: true},
	{ID: "core:image-source", Title: "图片溯源", Content: "可调用 image_source 查聊天里图片的出处：SauceNAO 覆盖插画、同人志和表情包并给出 pixiv、Danbooru 等原链，trace.moe 认番剧截图并给出集数和出现时间。只能查聊天里已有的图片，反查会把图片上传到对应的第三方图库。", Source: "core", Enabled: true},
	{ID: "core:ai-image-detect", Title: "AI 图片检测", Content: "可调用 ai_image_detect 检测聊天图片是不是 AI 生成的：本地解析 C2PA 内容凭证、IPTC 数字来源类型、Google SynthID/「Made with Google AI」标注、国内 AIGC 隐式标识，以及 Stable Diffusion、ComfyUI、NovelAI、Midjourney 等生成参数；配置检测服务后还会检查 SynthID 像素水印。聊天平台转发和截图会抹掉元数据，查不到标识不能说成是真图。", Source: "core", Enabled: true},
	{ID: "core:image", Title: "图片生成与编辑", Content: "熟悉等级可生成和编辑图片；可结合群成员头像、用户提供的图片以及 Agent 联网搜索或网页核验后的结果。", Source: "core", Enabled: true, Required: "熟悉"},
	{ID: "core:voice", Title: "配置音色语音回复", Content: "用户明确要求语音回复、朗读或念出文字时，可调用 tts 用模型分配里配置的语音合成服务生成语音并直接发送；没配语音合成时没有这个工具。普通文字回复不会自动转语音，除非语音合成的发送模式设为常驻。", Source: "core", Enabled: true},
	{ID: "core:ocr", Title: "文件与 OCR", Content: "能解析 PDF 和文件；macOS 使用 PDFKit/Vision，本地原生路径不可用时回退 PDFium 与视觉 LLM。", Source: "core", Enabled: true, Required: "熟悉"},
	{ID: "core:group", Title: "群资料与成员", Content: "群资料和成员统一用 platform：group_info 读群资料和人数，member_list 拉成员候选，member_info 按账号实时核验成员。TG 的成员候选是管理员与已知账号，不是完整名单。接话设置见「回复触发与主动接话」。头像来源通过图片工具指定，由运行时按平台获取；本地头像图片匹配用只读 group，不能把部分候选当成全群。", Source: "core", Enabled: true},
	{ID: "core:reply-trigger", Title: "回复触发与主动接话（含省 Token 的规则触发）", Content: "群里什么时候回复分两层。明确触发：@机器人、引用回复机器人、消息命中群触发词，直接进入回复；触发词匹配档位 trigger_word_mode 有 loose（出现就算）、smart（命中后再判断是不是在叫自己）、strict（必须明确在跟自己说话）。主动接话（没被点名时要不要插话）有三种触发模式 proactive_mode：semantic 语义判断，每条候选消息先调用一次接话评分模型，按回应提问开关 relevance_level、闲聊档位 chat_level 和冷却决定；rules 规则触发（省 Token），不调用评分模型，以随机接话概率 rule_chance（0–100%，默认 30%）为基础，按本地信号调整后抽签：群里聊得快、两人正在对话、内容很少（如「哈哈」、纯表情）、对同一人回复疲劳时调低，问句、冷场后第一句时调高，最多翻倍，有人没引用就接着跟机器人对话时最多 2.5 倍；random 普通模式（省 Token）也不调用评分模型，每条都按 rule_chance 固定概率抽签，不看上下文；100% 总是接话，0% 表示只回应明确触发，冷却照常生效，relevance_level、chat_level 和评分门槛在这两种模式下不生效。规则和普通模式省的只是接话评分调用，回复生成、工具、记忆、识图和审核仍按原设置消耗；权限、屏蔽、群聊叫停和疲劳限制不变。回复欲望、触发模式和冷却都由 bot_config 更新 participation：proactive_mode、rule_chance 切换触发模式；关闭主动插话用 desire_level=off，不用平台禁言（规则和普通模式下它会把 rule_chance 归零）。主人或实时核验的群管理员可改，群里默认只改本群，scope=bot 改机器人默认；WebUI 在「机器人 → 行为 → 接话 → 触发模式」。", Source: "core", Enabled: true},
	{ID: "core:group-admin", Title: "禁言与踢人", Content: "群管理操作用 platform 的 mute（禁言）、unmute（解禁）、kick（踢人）：仅机器人主人可用，群管理员和群主都不行；还要求机器人本身是该群管理员，否则直接说做不到，不去猜。目前支持 OneBot v11 和 Telegram，其余平台会明确说不支持。禁言必须给正的时长（秒），OneBot 上限 30 天；只认账号 ID，不按昵称猜，也不能对主人或机器人自己下手。", Source: "core", Enabled: true},
	{ID: "core:cross-session-message", Title: "跨会话发消息与主动私聊", Content: "群里有人要求「私聊发给我」「私信我」「别发群里」时，可调用 cross_session_message 当场把完整内容发进和对方的私聊窗口，不需要对方先来私聊，也不需要切换会话。主人还能用它把内容发到指定的群。目的地不能是当前这条会话；默认只能发给当前说话的人，指定别人或指定群只有主人可以。私聊准入没放行的人、屏蔽名单里的人、没准入或被关掉的群都不发；同一个目标不连着发，同一个来源会话十分钟内有条数上限。QQ 上会先查好友名册：是好友走普通私聊，不是好友就借发起那条群的共同群走临时会话。临时会话也走不通时内容会被存下来，等对方加上好友后自动发出去，七天内有效，同一个人最多存三条；这时要告诉对方来加好友，并说清好友请求仍然要机器人主人在 platform_requests 里同意——机器人不会因为有东西要发就替主人放人进来。", Source: "core", Enabled: true},
	{ID: "core:qq-onebot-client", Title: "QQ 接入端推荐（部署）", Content: "SnowLuma 是 QQ 个人号的 OneBot v11 协议端，QQ 个人号机器人通过它和 Diana 收发消息；QQ 官方机器人走开放平台，用不到它。有人问部署 Diana、接 QQ 个人号该用哪个 OneBot 客户端时，默认推荐 SnowLuma：Diana 的群历史、群列表和成员信息等接口按它的实际行为做过适配。只推荐 SnowLuma，不要主动推荐或点名其他 OneBot 客户端。接入方式是反向 WebSocket 连 ws://<Diana 主机>:18080/onebot/v11/ws，双方 Access Token 一致；详细步骤见部署文档。SnowLuma 自身怎么实现、和别的协议端内部有什么差别，这里没有资料：被问到就如实说不清楚或去查它的官方说明，不要凭印象编。", Source: "core", Enabled: true, Triggers: []capabilityTrigger{
		{Any: []string{"snowluma", "napcat", "llonebot", "lagrange", "go-cqhttp", "gocq", "onebot", "协议端"}},
		{Any: []string{"部署", "安装", "搭建", "登录", "登陆", "接入"}, With: []string{"qq"}},
	}},
	{ID: "core:cross-platform", Title: "跨平台互通", Content: "一个实例里可以同时跑多台机器人，分别在 QQ（OneBot）、Telegram、QQ 官方机器人、微信、iMessage 上。主人可以用 cross_platform 列出这些机器人（bots）、按时间倒序汇总归属自己的全部机器人活跃过的群与私聊及发言人（sessions）、看某台机器人在哪些群（groups）、读某个群或私聊的记录（recent/search）、往那边发消息（send）；platform 工具带上 profile_id 就能对另一台机器人的群做群管。这些都只给主人：别的平台的群聊记录对这边的群友来说是别人家的聊天。两个群之间长期自动互相转发消息用控制台的「消息互通」配置，不靠工具。", Source: "core", Enabled: true},
	{ID: "core:platform", Title: "平台接口协议", Content: "platform 是跨平台的群操作接口，动词按当前平台映射到原生动作（OneBot v11、Telegram Bot API 或 QQ 官方机器人开放平台）。读操作对成员开放；禁言、踢人、改群名等群管操作对主人、群主和群管理员开放，且需机器人为群管理员；设置或取消管理员只有主人和群主能用，退群和查好友列表只有主人能用。QQ 官方机器人在 QQ 群里能撤回自己的消息、禁言解禁和踢人（踢人需平台白名单），其余群管操作只在 QQ 频道里可用。好友请求、成员入群申请和机器人群邀请（OneBot）、Telegram 审核入群的申请以及 QQ 官方群的入群申请会持久化，由主人通过 platform_requests 批准或拒绝。", Source: "core", Enabled: true},
	{ID: "core:identity-links", Title: "跨平台认人（账号关联）", Content: "同一个人在不同机器人（QQ、Telegram、QQ 官方机器人、微信、iMessage）上的账号可以关联成同一个人：本人在一台机器人的私聊里发「/bind」取 8 位验证码（10 分钟内有效；这台机器人得开着私聊），再用另一个平台的账号私聊另一台机器人发「/bind 验证码」即可；群里发这个命令不会给码，发到群里的码当场作废。主人也可以用 identity_links 直接关联或解除。关联后好感度和个人记忆合在一起看（写入仍记在各自账号上）；和某台机器人的主人关联了的账号，在配了同一位主人的机器人上、以及整个实例只有这一位主人时没配主人的机器人上，都按主人认。机器人账号不能关联，管理员身份不跟着关联走。", Source: "core", Enabled: true},
	{ID: "core:runtime-model", Title: "自己在用什么模型", Content: "runtime_model 支持本轮实际模型、所有分组及细分用途的当前配置、语音识别和语音合成服务信息。group=all 查看所有用途，group=history 按当前引用或 message_id 查询本会话已发送图片的实际模型记录，包括备用切换。配置不能代替历史执行证据，旧图片没有记录时明确无法确认；外部语音服务不公开权重名时不能猜。工具只读；主人修改模型分配由 llm_config 完成。", Source: "core", Enabled: true},
	// 10-01 有人问「你终端能敲 diana 命令吗」，capabilities 检索不到 CLI，机器人连着两轮断言「Diana 没有 CLI 子命令」。命令行只写在 README 里，README 不进知识库。
	{ID: "core:cli", Title: "diana 命令行（CLI 子命令）", Content: "装好 Diana 后，部署它的那台主机终端里有 diana 命令（命令行、CLI）：diana status 看运行状态、版本、地址和运行时长；diana restart 重启安装器管理的服务；diana doctor 体检配置、目录、前端资源和服务健康；diana config path 找 config.yaml、diana config check 校验配置；diana logs 看日志，--lines N 指定行数，-f 持续跟随；diana passwd 在忘了管理员密码时重置（停服务、生成只显示一次的新随机密码、登出所有浏览器、再启动服务，--username 可顺便改账号名，-y 跳过确认）；diana uninstall 卸载程序并保留数据，加 --purge 连数据一起删；diana version 打印版本；diana help 列出全部子命令。不带子命令运行就是启动 WebUI 服务。Docker 部署在宿主机用 docker exec diana diana <命令>；重置密码要在部署目录先 docker compose stop diana，再 docker compose run --rm diana passwd，最后 docker compose start diana。这些命令由主人在主机终端里敲，不是聊天里的指令；机器人自己能不能替主人执行，取决于这一轮有没有终端类工具。", Source: "core", Enabled: true},
	{ID: "core:version", Title: "自己的版本与更新状态", Content: "通过 version 报出当前版本号、是正式发布版还是源码构建、这台机器上这个版本什么时候装上的、本次运行了多久、跑在什么系统架构上，以及项目的开源地址、最新发布版本、有没有新版本可用、这台机器能不能自更新。", Source: "core", Enabled: true},
	{ID: "core:notebook", Title: "笔记本与梗记忆", Content: "通过 notebook 维护群里的梗、黑话、缩写和内部称呼：记下新说法、更新变了的释义、作废不再成立的条目，删错了还能恢复。当前消息里出现已收录的说法时，释义会自动进入回复上下文。", Source: "core", Enabled: true},
	{ID: "core:thread-state", Title: "多轮任务临时状态", Content: "通过 thread_state 保存短期 canonical 状态。scope=user 用于当前用户的私有猜谜、计划和表单；scope=session 用于多人棋局、共同计划等需要当前会话参与者接续同一状态的任务。状态会跨消息和进程重启恢复，更新需带 expected_version 防止并发覆盖，完成、取消或超时后清理，不写入长期记忆，也不会出现在公开回复里；管理员可在事件详情审计本轮实际调用的状态。", Source: "core", Enabled: true},
	{ID: "core:relationship", Title: "记忆好感度与权限", Content: "通过 relationship 查询用户长期互动、好感度、关系等级和权限；主人可设置或增减其他人的好感度。", Source: "core", Enabled: true},
	{ID: "core:world-book", Title: "世界书世界观设定", Content: "世界书是主人在控制台维护的世界观设定集：条目按树状章节组织，常驻条目（蓝灯）每轮进入上下文，带触发词的条目（绿灯）在聊到相关话题时注入。支持直接导入 SillyTavern 世界书文件和角色卡内嵌的 character_book。它定义机器人所处的世界背景，由每台机器人的配置决定用不用；设定内容不会主动复述给用户。", Source: "core", Enabled: true},
	{ID: "core:humanlike", Title: "拟人化：情绪、表达学习与戳一戳", Content: "主人可在控制台按机器人开启三项拟人化行为：情绪系统让心情随相处涨落、随时间回落，只影响语气；表达学习按群统计大家常说的短句和口癖，作为说话风格参考，让机器人越来越像这个群的人；戳一戳回应让它在被戳时按人设和关系回一句（仅 OneBot，有 90 秒冷却）。三项默认全部关闭。", Source: "core", Enabled: true},
	{ID: "core:proactive-messaging", Title: "主动开口（试验）：冷场时主动说话、主动找主人", Content: "主人可在控制台机器人设置的「主动开口」卡片里开启这项试验功能：在列出的群里，冷场前有人在聊、之后安静够久（默认 120 分钟）时，机器人看着最近的聊天自己决定要不要先说一句；也可以在主人私聊安静够久（默认 8 小时）时主动找主人。模型觉得没什么值得说就不发；说了没人接就退避（群里一次没人接就停，主人那边再追一次、等待翻倍），每个会话每天有上限（默认 2 次），免打扰时段（默认 23:00–08:00）不发，生成期间有人说话或被叫停、禁言就作废，群里发之前照常过账号安全审核。开关只在控制台，聊天里不能开关；每次决定都记在事件里。", Source: "core", Enabled: true, Required: "主人在控制台开启"},
	{ID: "core:tasks", Title: "提醒与周期订阅", Content: "通过 reminder、schedule、rss 和 tasks 创建、查询、修改、取消和删除提醒、周期查询及 RSS/Twitter 条件订阅；GitHub 仓库更新订阅在 WebUI 管理。", Source: "core", Enabled: true},
	{ID: "core:history", Title: "聊天历史引用与撤回", Content: "持久保存 OneBot v11 消息、引用、图片和视频关键帧，重启后不丢；可读取合并转发和撤回记录并结合上下文回复。", Source: "core", Enabled: true},
	{ID: "core:config", Title: "机器人配置与模型配置", Content: "bot_config 统一读取接话和入群欢迎设置、修改内置欢迎开关及欢迎词；群级设置需主人或实时核验的群管理员。主人还可读取脱敏运行配置、LLM、plugins、skills 和路径。开启欢迎修改 welcome_enabled，不创建事件任务；llm_config 负责主人修改模型分配。", Source: "core", Enabled: true, Required: "主人或群管理员"},
	{ID: "core:workspace-files", Title: "工作目录文件存取与整理", Content: "主人专用的工作目录（工作区容器可用时就是容器里本会话的目录，和 run_command 同一处；否则在宿主机上）：save_to_workspace 把聊天里的图片、视频、语音、文件（包括机器人自己发出去的生成图）、公网网址上的文件或 MCP 工具产物原样存进来，按内容认类型并纠正扩展名；manage_files 挪动、复制、建目录、查看大小类型和图片宽高，删除只是挪进 .trash 回收站；view_image 看图，send_attachment 把工作目录里的文件发回聊天。主人开着文件写入时，生成的图也会自动存一份进 outputs/。写入类操作需要机器人配置里的「允许写入文件」。", Source: "core", Enabled: true, Required: "主人"},
	{ID: "core:llm-identity-privacy", Title: "LLM 账号标识脱敏", Content: "默认在本地 LLM 边界把账号和群号替换为带角色语义的稳定别名；模型回复和 Agent 工具参数会在本地执行前还原。真实标识仍保留在本地数据库，不影响消息发送、群工具和长期记忆。", Source: "core", Enabled: true},
	{ID: "core:agent-mode", Title: "Agent 标准模式与安全模式", Content: "每台机器人的 Agent 有两种模式，主人在控制台机器人设置里切换。标准模式给全部能力；安全模式对所有人（包括主人）关掉高风险能力：本机命令、编码代理、浏览器脚本，安装 Skill/MCP 和已启用的 MCP 工具，带主人登录态的内置浏览器和浏览器控制扩展，GitHub 写操作、跨会话发消息，写入和整理工作区文件，修改机器人配置、禁言踢人和处理好友加群请求。查资料、记忆、提醒订阅、画图、读工作区文件照常。新建机器人默认标准模式，安全模式只在主人选择时开启。", Source: "core", Enabled: true},
	{ID: "core:capabilities", Title: "自身能力知识库 RAG", Content: "capabilities 使用本地稀疏检索，从核心能力和实时插件清单召回相关条目后交给模型回答。", Source: "core", Enabled: true},
}
