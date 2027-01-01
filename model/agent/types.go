// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package agent

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/SuInk/diana/model/llm"
)

const (
	// DefaultMaxSteps 为零表示不限制工具调用次数。
	DefaultMaxSteps = 0
	// ToolOutputMaxChars 是每次工具结果回给模型的上限，所有人、所有工具一样（codemode
	// 照 Pi 另有 max_output_tokens，见 codeModeModelOutput；脚本里的子调用按
	// codeModeChildOutputBudget 分页），
	// 照 Pi 的做法：上限写死、不按身份放宽或收紧，超出时工具按整条分页并在结果里
	// 写明怎么续读，不在内部按预算缩短正文、抽样或静默丢条目。中文 2 万字与 Pi 的
	// 50KB 在 token 量上相当。搜索、读网页也用这个上限：以前它们另有 5000 字的小页，
	// 并行搜几个查询时首页只放得下四五条命中，长文要翻几十页，模型看不全一次的结果
	// 就换词重搜、换关键词重读。
	ToolOutputMaxChars = 20000
	// DefaultFileWriteMaxBytes 是单次写入的默认上限。比读的上限大一些：模型生成
	// 一个完整文件时经常一次写下去，卡太死会让它退化成反复追加。
	DefaultFileWriteMaxBytes = 256 * 1024
	DefaultSkillsListBudget  = 8000
	// ResidentSkillBodyBudget 是常驻 skill 正文在一次请求里的总字符上限。超出的那几个
	// 只留目录行,退回 read_skill,不会把整轮上下文撑爆。
	ResidentSkillBodyBudget = 24000
	// DefaultSkillTriggerScanDepth 是关键词扫描回看的用户消息条数。只看最近几条：
	// 很久以前提过一次的词不该让那份正文从此每轮都在。
	DefaultSkillTriggerScanDepth = 2
	// defaultMCPConfigFileName 里存着 MCP 的访问令牌，对文件工具关闭，见
	// agentProtectedFiles。
	defaultMCPConfigFileName        = ".mcp.json"
	DefaultMCPStartupTimeoutMS      = 10_000
	DefaultMCPToolTimeoutMS         = 60_000
	DefaultCommandTimeoutMS         = 10_000
	DefaultBrowserTimeoutMS         = 15_000
	DefaultFinalizationReserveMS    = 20_000
	DefaultProtocolRepairLimit      = 3
	MaxAllowedReadFileMaxBytes      = 512 * 1024
	MaxAllowedFileWriteMaxBytes     = 2 << 20
	MaxAllowedCommandTimeoutMS      = 60_000
	MaxAllowedBrowserTimeoutMS      = 60_000
	MaxAllowedToolTimeoutMS         = 120_000
	MaxAllowedFinalizationReserveMS = 60_000
	MaxAllowedProtocolRepairLimit   = 6
)

type LLMClient interface {
	Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error)
}

type Config struct {
	// CodeModeEnabled enables the capability-only JavaScript composer when Node is available.
	CodeModeEnabled bool
	// SystemPrompt 为专用子代理替换通用角色提示词；空值保留默认行为。仅由可信调用方设置。
	SystemPrompt string
	// FinalizationPrompt 替换预算耗尽或收尾预留时的默认收尾指令；留空用面向普通对话的默认文案。
	FinalizationPrompt string
	WorkDir            string
	// MaxSteps is an optional budget for isolated evaluations; zero means unlimited.
	MaxSteps         int
	SkillRoots       []string
	ManagedSkillRoot string
	SkillsListBudget int
	// SkillTriggerScanDepth 是关键词扫描回看的用户消息条数。
	SkillTriggerScanDepth int
	// SkillScriptsDisabled 停用 run_skill_script（如安全模式），默认 false 允许执行已启用 Skill 的脚本。
	SkillScriptsDisabled bool
	MCPConfigPath        string
	MCPStartupTimeoutMS  int
	MCPToolTimeoutMS     int
	ExtensionManagement  bool
	BuiltinExtensions    []BuiltinExtension
	BuiltinSkills        []SkillMetadata
	ReservedSkillNames   []string
	// FileWriteEnabled 打开 write_file / edit_file 和 manage_files 的写操作。默认关闭：读错文件浪费一次
	// 调用，写错文件改的是磁盘，这一档该由部署方显式点头。
	FileWriteEnabled bool
	// Files 不为空时，文件工具（读写、整理、解压、截图落盘、代码模式的完整输出）都经由
	// 它，比如工作区容器里的会话范围（NewBoxFileStore）；为空时用 WorkDir 上的宿主目录。
	Files FileStore
	// FileWriteMaxBytes 是单次写入的字节上限，留空按 DefaultFileWriteMaxBytes。
	FileWriteMaxBytes int
	// CommandEnabled 注册宿主机上的 run_command，只给评测程序（benchmarks/terminalbench）用；
	// Diana 自己的 run_command 跑在工作区容器里，见 workbox.go 和 assistant.boxCommandTool。
	CommandEnabled   bool
	CommandTimeoutMS int
	// CommandSandbox 见 CommandSandbox* 常量，默认 auto。
	CommandSandbox string
	// CommandSandboxAllowNetwork 放开 install_package 和插件脚本、插件 MCP 在沙盒内的
	// 网络访问，默认关闭。工作区容器里的 run_command 不受它影响。
	CommandSandboxAllowNetwork bool
	BrowserCDPURL              string
	BrowserTimeoutMS           int
	// BrowserToolsDisabled 为 true 时 browser_open 那组 CDP 工具不登记：浏览器来源
	// 选的不是内置浏览器，这台机器人也没另配外部 CDP 地址。
	BrowserToolsDisabled     bool
	BrowserOperationDisabled bool
	// PersonalBrowser is a request-scoped, user-owned browser, never an external CDP.
	PersonalBrowser       PersonalBrowserBridge `json:"-"`
	BrowserOperationHosts []string
	// BrowserScreenshotDisabled 由调用方按本轮发言者和截图策略判断，停用时不登记工具。
	BrowserScreenshotDisabled bool
	// 非主人只能截取明确指定的授权网站，不允许文件路径或自动挑选标签页。
	BrowserScreenshotRestricted bool
	BrowserScreenshotHosts      []string
	// BrowserControl 是浏览器控制扩展的控制面句柄，由运行时注入，不是可序列化
	// 的配置项：为 nil 时 browser_ext_* 那组工具根本不登记。共享扩展底座按
	// ExtensionScope 取字段，它不在其中，所以不会被带进缓存键。
	BrowserControl BrowserControlBridge `json:"-"`
	// DesktopControl 是桌面控制执行器的控制面句柄，由运行时注入。
	// 为 nil 时 desktop_* 与 desktop_job_* 都不登记。
	DesktopControl DesktopControlBridge `json:"-"`
	// BuiltinBrowser 是内置浏览器（model/browserbox）的句柄，同样由运行时注入。
	// 它在时 browser_* 那组 CDP 工具就接到 Diana 自己那个常驻浏览器上，带着
	// 用户在里面建立的登录态；不在时沿用 BrowserCDPURL 指的外部浏览器。
	BuiltinBrowser BuiltinBrowserBridge `json:"-"`
	// BrowserSessionKey 认出「同一个对话」：同一个键的前后几轮共用当前标签页，不同的
	// 键各用各的标签页。运行时按机器人加群或私聊对象拼出来；留空时只在这一张工具表里
	// 记当前页。
	BrowserSessionKey string `json:"-"`
	// ChatImages 让 browser_upload 按消息 ID 取当前会话里的图片，由运行时按本轮会话
	// 注入；为 nil 时不登记 browser_upload。
	ChatImages ChatImageSource `json:"-"`
	// WorkspaceBotID 是这张工具表所属的机器人（配置档 ID），决定长期保存区落在
	// keep/<机器人>/ 下；留空时长期区不可写。WorkspaceActorID 是本轮发言者，记进
	// 长期区索引的 saved_by。两者都随事件变化，不进扩展底座的缓存键。
	WorkspaceBotID   string `json:"-"`
	WorkspaceActorID string `json:"-"`
	// ToolTimeoutMS 是 Runner 给单次工具调用加的期限，默认 0 不加：工具各自的请求、
	// 命令、浏览器、MCP 超时管着自己，父级取消照样生效。统一套 60 秒会把本来就慢的
	// 正常调用掐掉——11-20 一张密字长截图逐字转写要 3500 token、约 110 秒，两次都
	// 在 60 秒处被掐。只有测试和需要硬上限的调用方才显式给正数。
	ToolTimeoutMS         int
	FinalizationReserveMS int
	ProtocolRepairLimit   int
	// PlainTextNotSent 让带工具定义的规划步里写出来的纯文本不当回复发出：先退回一次，
	// 告诉模型这段没发出去、只有 send 会发；再写纯文本就当作 send 收尾。只给主回复开：
	// 子任务和别的调用方要的正是 Runner 交回的那段文本。见 plainTextNotSentPrompt。
	PlainTextNotSent bool `json:"-"`
	// PlainTextReplyMode 开启纯文本直出模式：不要求把日常回复写进 send JSON，普通
	// Assistant 正文直接作为本轮回复，空正文或 <silent/> 按静默收尾。若同时留空
	// SystemPrompt，则不再插入内置 Agent 协议系统消息，把上下文完全交给调用方控制。
	PlainTextReplyMode bool `json:"-"`
	// PlainTextAllowSendTool 配合 PlainTextReplyMode 使用：在保持纯文本直出与精简
	// 上下文的同时，依然暴露 send 工具以支持中途多次发送（MidTurnSend）以及单步携带
	// messages[] 气泡、reply_to、sticker、reaction、files 等结构化收尾字段。
	PlainTextAllowSendTool bool `json:"-"`
	// PlainTextSendToolCallText 允许把原生工具步骤中剥离调用副本后的正文作为中途消息发送。
	// 仅用于纯文本直出模式，同一步显式调用 send 时以 send 为准。
	PlainTextSendToolCallText bool `json:"-"`
	// FinalizeFields 给 send 追加可选的字符串字段，模型在收尾时顺手填写，
	// 值原样出现在 Response.FinalizeFields 里，由调用方决定怎么用（例如按关键词配一张
	// 表情包）。让模型「多填一个字段」比让它先加载、再调用一个工具容易得多。
	// 字段集合要在同一个会话里保持稳定：它是工具定义的一部分，变了就打断前缀缓存。
	FinalizeFields []FinalizeField
	// FinalizeFilesEnabled 为 true 时，给 send 追加可选的 files 数组，允许模型在发消息
	// 的同一跳顺手把工作区里已生成的图片或文件一并发出（as: auto/photo/document）。
	FinalizeFilesEnabled bool `json:"-"`
	// CoreTools 是每一步都带完整定义的工具；其余工具按需加载，见 deferred_tools.go。
	// 留空时全部工具都带完整定义。
	CoreTools []string
	// DeferredTools 和 CoreTools 方向相反：只有列出的工具按需，其余照旧带完整定义。主聊天
	// 用它收起少用的工具；填了 CoreTools 时不看这一项。见 native_deferred.go。
	DeferredTools []string
	// SharedTools 列出「按需目录里对谁都一样」的工具：它们的目录行、使用规则和已加载
	// 契约进历史之前的稳定部分。注册表里其余工具（主人专属、单独放行的扩展等）不在这
	// 一份里，目录改由 OwnerTools 列出。nil 表示全部当作公共工具。
	SharedTools map[string]bool
	// OwnerTools 是目录里「仅主人可用」那一段：主人能用、群友默认用不了的按需工具。
	// 对同一个会话里的每个发言者都是同一份（调用方取主人那一份的快照），所以目录不随
	// 发言者来回变；权限在执行时按注册表校验，没权限的调用直接回「只对主人开放」。
	OwnerTools []OwnerTool
	// FeaturedTools 在按需目录里写完整描述而不是压成一行：常用、或者「什么时候该用」
	// 只写在描述里的工具（戳一戳、群管），压短了模型就不会想到去加载。
	FeaturedTools []string
	// SubtaskResultReminder 非空时，本轮成功跑过 subtask 调研后，工具跑完的那一步规划在
	// 请求末尾临时带上这段提醒，不写进上下文：委派调研的人要的是整理好的结果。
	SubtaskResultReminder string
	// MidTurnSend 允许「同一步伴随其他工具的 send」以及「codemode 脚本内的 tools.send」
	// 立即发出而不结束本轮（all-terminate 规则：单独只调 send 仍直接收尾）。
	// 留空时保持旧行为：混合步里的 send 不发、codemode 内禁用 send。
	MidTurnSend func(ctx context.Context, input MidTurnSendInput) (string, error) `json:"-"`
	// SendTargetTool 是带 group_id / user_id / profile_id 的 send 实际交给的工具名。
	// 那个工具实现 SendTargetTool 接口、不进工具目录；它的参数并进 send 的定义。
	// 留空时 send 只能发到当前会话。
	SendTargetTool string
}

// MidTurnSendInput 是本轮未结束时通过并发 send 或 codemode 内 tools.send 发出的中途内容。
type MidTurnSendInput struct {
	// ReportSentText 仅在成功投递文字后同步调用，每个分段一次。不要传入原始工具参数。
	ReportSentText func(string) `json:"-"`
	Text           string
	FinalizeFields map[string]string
	FinalizeFiles  []FinalizeFile
}

// FinalizeFile 是模型在 send 的 files 数组里附带的工作区文件或图片。
type FinalizeFile struct {
	Path string `json:"path,omitempty"`
	// MessageID 指向聊天记录里带图片或文件的消息，和 Path 二选一：直接发出那条里的原件，
	// 不必先 download 进工作区再发。
	MessageID  string `json:"message_id,omitempty"`
	MediaIndex int    `json:"media_index,omitempty"`
	As         string `json:"as,omitempty"`
	// URL 是公网文件直链，由 Diana 下载后直接发出，不进工作区。Headers 是下载时附带的
	// 请求头，防盗链的图床要看 Referer 或 User-Agent。
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	// Content、Paths、DraftID 是另外三种来源，都要带 Filename：把正文直接打包成文件、
	// 几个工作区文本文件按顺序接成一个、本轮工具返回的正文版本。
	Content  string   `json:"content,omitempty"`
	Paths    []string `json:"paths,omitempty"`
	DraftID  string   `json:"draft_id,omitempty"`
	Filename string   `json:"filename,omitempty"`
	// Preview 为 nil 时按插件设置决定要不要先发一张渲染预览图。
	Preview *bool `json:"preview,omitempty"`
	// FromGroupID、FromProfileID、FromUserID 指 message_id 所在的别的会话（群、名下另一台
	// 机器人、私聊），照抄检索结果里的会话参数；只有主人能从别的会话取。
	FromGroupID   string `json:"from_group_id,omitempty"`
	FromProfileID string `json:"from_profile_id,omitempty"`
	FromUserID    string `json:"from_user_id,omitempty"`
}

// HasSource 报告这一项有没有可发的来源。
func (f FinalizeFile) HasSource() bool {
	return len(f.Sources()) > 0
}

// Sources 列出这一项填了哪些来源字段。每项只该有一个：模型常在 message_id 旁边顺手编一个
// path，那样按 path 取会报「文件不存在」，看不出真正的错在哪。
func (f FinalizeFile) Sources() []string {
	var sources []string
	if strings.TrimSpace(f.Path) != "" {
		sources = append(sources, "path")
	}
	if strings.TrimSpace(f.MessageID) != "" {
		sources = append(sources, "message_id")
	}
	if strings.TrimSpace(f.URL) != "" {
		sources = append(sources, "url")
	}
	if f.Content != "" {
		sources = append(sources, "content")
	}
	if len(f.Paths) > 0 {
		sources = append(sources, "paths")
	}
	if strings.TrimSpace(f.DraftID) != "" {
		sources = append(sources, "draft_id")
	}
	return sources
}

type Request struct {
	Hooks    RunHooks
	Messages []llm.Message
	TraceID  string
	Observer RunObserver
	// ExtensionConfirmationText 非空指针指定本人当条消息的正文，扩展变更须在其中
	// 找到确认码。正文为空也不从模型上下文或之前的待确认操作补授权。
	ExtensionConfirmationText *string `json:"-"`
	// LookupImageNotes 检索时读取本轮图片最新的识图结果，不写进长期历史。
	LookupImageNotes func(context.Context) string
	// LoadedTools carries session discoveries, never tool instances or authority.
	LoadedTools []string
	// ToolsLoaded is called immediately, including when a later model call fails.
	ToolsLoaded func([]string)
	// Interjections 不为空时，每步规划前接入用户中途的补充；正在进行的那一步不打断。
	Interjections Interjections
	// Redo 不为空时，这一版是同一轮的重新生成（对方在上一版发出前又补了话），带着
	// 上一版已经执行过的工具调用和结果接着答，不用重查，见 ExecutedTools。
	Redo *ExecutedTools
	// OnExecuted 不为空时，每完成一批工具调用（结果已经进了消息历史）就把到目前为止
	// 执行过的全部工具交换交给它，含 Redo 带进来的。调用方据此写检查点：服务中途重启，
	// 下次启动把它当 Redo 传回来接着跑，见 assistant/turn_checkpoint.go。同步调用，
	// 拿到的切片归调用方。
	OnExecuted func(ExecutedTools)
	// Directed 表示对方点名要机器人做事（群里 @ 或回复机器人、私聊）。这样的轮次里
	// 工具失败后的提示会讲明不能静默收尾，见 directedToolFailureNoticeText。
	Directed bool
	// Proactive 是路由已决定参与的群聊。未能发起查询时静默结束。
	Proactive bool
	// CallerClock 表示调用方已经在当前消息里带了可信的当前时间，Runner 不再另插一条
	// 运行时钟。时钟是 system 消息，续接时会留在前缀里：每轮一条，十几轮后历史里夹着
	// 十几条过期时钟（12-05 生产一份续接请求里 15 条）。时间跟着当前消息走，换轮后就是
	// 那条消息自己的时间，不再像一条过期的「现在」。
	CallerClock bool
}

// ExecutedTools 是一次运行里真正执行过的工具：Messages 是发给模型的那几组「调用 + 结果」
// 原样（含随结果附带的图片和检索提示），Steps 是对应的运行记录。
//
// 同一轮因为补充消息整轮重来时，上一版查到的东西以前全部丢掉：11-22 群里说「GTA6 算是
// 烂了」，上一版搜了两次、查到 11 月 19 日已经发售，对方又连发三条，重来的那一版没再搜，
// 凭旧印象说「明年 11 月 19 才上」。重来是同一轮，上一版的结果原样带过去，不截断。
type ExecutedTools struct {
	Messages []llm.Message
	Steps    []Step
}

type Response struct {
	Text         string            `json:"text"`
	Steps        []Step            `json:"steps,omitempty"`
	Provider     llm.Provider      `json:"provider,omitempty"`
	Model        string            `json:"model,omitempty"`
	Usage        llm.Usage         `json:"usage,omitempty"`
	TraceID      string            `json:"trace_id,omitempty"`
	ModelTurns   int               `json:"model_turns,omitempty"`
	FinishReason string            `json:"finish_reason,omitempty"`
	DurationMS   int64             `json:"duration_ms,omitempty"`
	Sources      []SourceReference `json:"sources,omitempty"`
	// Silent 表示模型收尾的 send 正文为空，自己选择了这一轮不发消息。Text 为空但这不是
	// 生成失败：调用方必须按「本轮不发送」处理，不要用任何兜底文案补一句。
	Silent bool `json:"silent,omitempty"`
	// SilentReason 是静默的来由，只用于事件记录和日志，不发给用户。
	SilentReason string `json:"silent_reason,omitempty"`
	// Executed 是这一版执行过的工具（含 Request.Redo 带进来的），同一轮再重来时
	// 交给下一版的 Request.Redo。
	Executed ExecutedTools `json:"-"`
	// FinalizeFields 是模型在 send 上填的 Config.FinalizeFields 字段，没填的不出现。
	// Silent 时同样会带：调用方可以据此「不说话、只做字段表达的事」。
	FinalizeFields map[string]string `json:"finalize_fields,omitempty"`
	// FinalizeFiles 是模型在 send 的 files 参数里附带的工作区文件或图片列表，
	// 仅在 Config.FinalizeFilesEnabled 为 true 时保留并交给调用方交付。
	FinalizeFiles []FinalizeFile `json:"finalize_files,omitempty"`
	// MidTurnSent 报告本轮是否已通过中途 send（同一步并发或 codemode）发过内容。
	MidTurnSent bool `json:"mid_turn_sent,omitempty"`
}

// FinalizeField 是 send 上一个由调用方定义的可选字符串字段。
type FinalizeField struct {
	Name        string
	Description string
	// Enum 非空时字段只能取这几个值，由 provider 在解码层约束。
	Enum []string
	// Delivers 表示调用方会把这个字段单独发出去（例如表情包）：填了它、正文留空的
	// send 是「只发这个」，不是忘了写正文，不再退回去要模型补正文或表态。
	Delivers bool
	// MaxRunes 大于 0 时，超出的正文不收尾，退回去让模型删减后重发。
	MaxRunes int
}

type Step struct {
	// SentText 只供本轮回执使用，不写入工具输出或持久化记录。
	SentText   string         `json:"-"`
	CacheHit   bool           `json:"cache_hit,omitempty"`
	Index      int            `json:"index,omitempty"`
	Tool       string         `json:"tool"`
	Input      map[string]any `json:"input,omitempty"`
	Output     string         `json:"output,omitempty"`
	Error      string         `json:"error,omitempty"`
	Skipped    bool           `json:"skipped,omitempty"`
	DurationMS int64          `json:"duration_ms,omitempty"`
	// Interrupted 表示这次调用被服务关停打断，Error 是 ShutdownInterruptedToolError 开头
	// 的说明。续跑时工作区命令的这一步会换成命令的真结果。
	Interrupted bool `json:"interrupted,omitempty"`
}

type RunPhase string

const (
	RunPhaseStarted        RunPhase = "started"
	RunPhaseModelCompleted RunPhase = "model_completed"
	RunPhaseProtocolRepair RunPhase = "protocol_repair"
	RunPhaseToolStarted    RunPhase = "tool_started"
	RunPhaseToolCompleted  RunPhase = "tool_completed"
	RunPhaseCompleted      RunPhase = "completed"
	RunPhaseFailed         RunPhase = "failed"
)

// RunEvent is emitted by the Agent harness. Normal observers should continue to
// use the summary fields; raw fields are for an explicitly enabled debug sink.
type RunEvent struct {
	TraceID      string
	Phase        RunPhase
	ModelTurn    int
	ToolCall     int
	MaxToolCalls int
	Tool         string
	// DisplayTool 与 DisplayInput 记录模型原始调用的工具族名与入参（例如 search + action=read）；
	// 执行、权限与脱敏仍按底层成员 Tool 判定，调试面板优先展示用户与模型看到的族名。
	DisplayTool    string
	DisplayInput   map[string]any
	InputKeys      []string
	ToolInput      map[string]any
	ToolOutput     string
	Metadata       map[string]any
	AvailableTools []ToolCatalogItem
	OutputChars    int
	DurationMS     int64
	Error          string
	FinishReason   string
	Usage          llm.Usage
	// ToolsExecuted 只在 completed/failed 上有值：本轮实际执行的工具总数。
	// ToolCall 只数占 MaxSteps 预算的调用，tools_load 和自省不算进去，拿它当「调了几次工具」会少数。
	ToolsExecuted int
	// ToolsDurationMS 同样只在 completed/failed 上有值：本轮执行工具的耗时之和。
	ToolsDurationMS int64
}

type RunObserver func(context.Context, RunEvent)

// WithDefaults 补齐 Agent 配置默认值并限制上限。
func (cfg Config) WithDefaults() Config {
	if cfg.WorkDir == "" {
		cfg.WorkDir = "."
	}
	if cfg.FileWriteMaxBytes <= 0 {
		cfg.FileWriteMaxBytes = DefaultFileWriteMaxBytes
	}
	if cfg.FileWriteMaxBytes > MaxAllowedFileWriteMaxBytes {
		cfg.FileWriteMaxBytes = MaxAllowedFileWriteMaxBytes
	}
	if cfg.SkillTriggerScanDepth <= 0 {
		cfg.SkillTriggerScanDepth = DefaultSkillTriggerScanDepth
	}
	if cfg.SkillsListBudget <= 0 {
		cfg.SkillsListBudget = DefaultSkillsListBudget
	}
	if cfg.MCPStartupTimeoutMS <= 0 {
		cfg.MCPStartupTimeoutMS = DefaultMCPStartupTimeoutMS
	}
	if cfg.MCPToolTimeoutMS <= 0 {
		cfg.MCPToolTimeoutMS = DefaultMCPToolTimeoutMS
	}
	if cfg.CommandTimeoutMS <= 0 {
		cfg.CommandTimeoutMS = DefaultCommandTimeoutMS
	}
	if cfg.CommandTimeoutMS > MaxAllowedCommandTimeoutMS {
		cfg.CommandTimeoutMS = MaxAllowedCommandTimeoutMS
	}
	cfg.CommandSandbox = normalizeCommandSandboxMode(cfg.CommandSandbox)
	if cfg.BrowserTimeoutMS <= 0 {
		cfg.BrowserTimeoutMS = DefaultBrowserTimeoutMS
	}
	if cfg.BrowserTimeoutMS > MaxAllowedBrowserTimeoutMS {
		cfg.BrowserTimeoutMS = MaxAllowedBrowserTimeoutMS
	}
	if cfg.ToolTimeoutMS < 0 {
		cfg.ToolTimeoutMS = 0
	}
	if cfg.ToolTimeoutMS > MaxAllowedToolTimeoutMS {
		cfg.ToolTimeoutMS = MaxAllowedToolTimeoutMS
	}
	if cfg.FinalizationReserveMS <= 0 {
		cfg.FinalizationReserveMS = DefaultFinalizationReserveMS
	}
	if cfg.FinalizationReserveMS > MaxAllowedFinalizationReserveMS {
		cfg.FinalizationReserveMS = MaxAllowedFinalizationReserveMS
	}
	if cfg.ProtocolRepairLimit <= 0 {
		cfg.ProtocolRepairLimit = DefaultProtocolRepairLimit
	}
	if cfg.ProtocolRepairLimit > MaxAllowedProtocolRepairLimit {
		cfg.ProtocolRepairLimit = MaxAllowedProtocolRepairLimit
	}
	if strings.TrimSpace(cfg.BrowserCDPURL) == "" {
		cfg.BrowserCDPURL = "http://127.0.0.1:9222"
	}
	cfg.SkillRoots = defaultSkillRoots(cfg.WorkDir, cfg.SkillRoots)
	workDir, err := filepath.Abs(cfg.WorkDir)
	if err != nil {
		workDir = cfg.WorkDir
	}
	if strings.TrimSpace(cfg.ManagedSkillRoot) == "" {
		cfg.ManagedSkillRoot = filepath.Join(workDir, ".agents", "skills")
	}
	if !filepath.IsAbs(cfg.ManagedSkillRoot) {
		cfg.ManagedSkillRoot = filepath.Join(workDir, cfg.ManagedSkillRoot)
	}
	cfg.ManagedSkillRoot = filepath.Clean(cfg.ManagedSkillRoot)
	if strings.TrimSpace(cfg.MCPConfigPath) == "" {
		cfg.MCPConfigPath = defaultMCPConfigPath(workDir)
	}
	cfg.BuiltinExtensions = normalizeBuiltinExtensions(cfg.BuiltinExtensions)
	cfg.BuiltinSkills = normalizeBuiltinSkills(cfg.BuiltinSkills)
	cfg.ReservedSkillNames = cleanStringList(cfg.ReservedSkillNames)
	return cfg
}

// defaultMCPConfigPath 把 MCP 配置放在 Agent 工作目录的隔壁，而不是里面。
//
// 这个文件里是 access token 原文。放在工作目录里，它就落在文件工具的可达范围内——
// 工具只校验「不许走出工作目录」，不看读的是什么，于是一句「读一下 .mcp.json」就能
// 把令牌打进聊天记录。放到外面，safePath 那道边界本身就够了，不用指望黑名单记全。
//
// 黑名单仍然留着（见 agentProtectedFiles）：用户可以把路径显式指回工作目录里，
// 扩展开关和对象名单也仍然住在里面。run_command 两头都挡不住——命令沙箱只限制写入，
// 读是放开的。
func defaultMCPConfigPath(workDir string) string {
	parent := filepath.Dir(workDir)
	if parent == "" || parent == workDir {
		// 工作目录已经是根了，再往上没有位置可放，只能退回原处，靠黑名单挡。
		return filepath.Join(workDir, defaultMCPConfigFileName)
	}
	return filepath.Join(parent, defaultMCPConfigFileName)
}

func cleanStringList(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func defaultSkillRoots(workDir string, configured []string) []string {
	base, err := filepath.Abs(workDir)
	if err != nil {
		base = workDir
	}
	seen := map[string]bool{}
	var roots []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(base, path)
		}
		cleaned := filepath.Clean(path)
		if !seen[cleaned] {
			seen[cleaned] = true
			roots = append(roots, cleaned)
		}
	}
	for _, path := range configured {
		add(path)
	}
	add(filepath.Join(base, ".agents", "skills"))
	add(filepath.Join(base, "skills"))
	return roots
}

// ExtensionScope 只保留扩展管理（Skills 目录、MCP 配置与进程）用到的字段。
// 共享扩展底座按它区分：各机器人的步数、命令开关、沙盒这些设置不影响扩展本身，
// 不该让同一套 MCP 服务因此被拉起好几份。
func (cfg Config) ExtensionScope() Config {
	cfg = cfg.WithDefaults()
	return Config{
		WorkDir:             cfg.WorkDir,
		SkillRoots:          append([]string(nil), cfg.SkillRoots...),
		ManagedSkillRoot:    cfg.ManagedSkillRoot,
		MCPConfigPath:       cfg.MCPConfigPath,
		MCPStartupTimeoutMS: cfg.MCPStartupTimeoutMS,
		MCPToolTimeoutMS:    cfg.MCPToolTimeoutMS,
		ExtensionManagement: cfg.ExtensionManagement,
		ReservedSkillNames:  append([]string(nil), cfg.ReservedSkillNames...),
	}.WithDefaults()
}

// OwnerTool 是「仅主人可用」目录里的一行。
type OwnerTool struct {
	// Name 是目录里的名字（工具族写族名）。
	Name string `json:"name"`
	// Purpose 是一句用途，参数定义用到时再 tool_search 取。
	Purpose string `json:"purpose"`
	// Tools 是这一行背后的注册表工具名（工具族写各成员），用来判断该不该带对应的
	// 使用规则，以及群友调用时按没权限回话。
	Tools []string `json:"tools,omitempty"`
}
