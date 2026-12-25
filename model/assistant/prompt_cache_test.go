// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// 消息时间只写绝对时间，同一条在相邻两轮里必须渲染成同一个字符串（#1140）。
func TestContextMessageTimingIsAbsolute(t *testing.T) {
	got := contextMessageTiming(1000, time.UTC)
	if got != "<message_time value=\"1970-01-01 00:16:40（UTC+00:00）\"/>" {
		t.Fatalf("contextMessageTiming = %q", got)
	}
}

// 同一条历史在相邻两轮里必须渲染成同一个字符串，否则整段历史无法命中前缀缓存。
func TestHistoryLineIsByteStableAcrossTurns(t *testing.T) {
	event := MessageEvent{
		Time:       1000,
		SenderName: "沐言",
		MessageID:  "m-1",
		Segments:   []MessageSegment{{Type: "text", Data: map[string]string{"text": "旧问题"}}},
	}
	first := historyPromptTextAt(event, 1100)
	second := historyPromptTextAt(event, 90000)
	if first != second {
		t.Fatalf("history line drifted between turns: %q vs %q", first, second)
	}
	want := "[" + time.Unix(1000, 0).Local().Format("01-02 15:04:05") + "] 沐言: 旧问题"
	if first != want {
		t.Fatalf("history line = %q, want %q", first, want)
	}
	if strings.Contains(first, "距当前") {
		t.Fatalf("history line must not carry request-relative timing: %q", first)
	}
	media := agentImageHistoryPromptTextWithDescriptions(MessageEvent{
		Time:       1000,
		SenderName: "沐言",
		MessageID:  "m-2",
		Segments:   []MessageSegment{{Type: "image", Data: map[string]string{}}},
	}, 1100, nil)
	if !strings.HasPrefix(media, "[") || strings.Contains(media, "距当前") {
		t.Fatalf("media history line = %q", media)
	}
}

// 真机跑一轮 QQ 群聊时发现：探针把所有 system 消息合成一段，于是每条消息都报
// 「system 分叉、可复用前缀 0 字节」，而实际缓存命中率有九成。开头的 system 才是
// 稳定段，靠后的（发言者尾部、实时时钟）本来就每轮变，要按位置进消息序列。
func TestPromptCacheProbeIgnoresExpectedTailChurn(t *testing.T) {
	build := func(clock string) llm.GenerateRequest {
		return llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "稳定人设与规则"},
			{Role: llm.RoleUser, Content: "[历史 2026-09-03 10:00:00] 小林: 旧问题"},
			{Role: llm.RoleAssistant, Content: "旧回复", CacheBreakpoint: true},
			{Role: llm.RoleSystem, Content: "当前发言者：小林"},
			{Role: llm.RoleSystem, Content: clock},
			{Role: llm.RoleUser, Content: "【当前需要回复的消息】新问题"},
		}}
	}
	first := observePromptCachePayload(build("当前运行时钟：10:00:00"))
	second := observePromptCachePayload(build("当前运行时钟：10:00:31"))
	if first.SystemHash != second.SystemHash {
		t.Fatalf("leading system must stay stable across turns")
	}
	if first.StableBoundary != 1 {
		t.Fatalf("stable boundary = %d, want the marked history message", first.StableBoundary)
	}
	divergence := comparePromptCachePayload(first, second)
	if divergence.Segment != "messages" || divergence.MessageIndex <= first.StableBoundary {
		t.Fatalf("tail churn must be reported after the stable boundary: %#v", divergence)
	}
	if !divergence.Expected(first) {
		t.Fatalf("tail churn must not be logged as a cache problem: %#v", divergence)
	}
	if divergence.ReusablePrefixBytes <= 0 {
		t.Fatalf("reusable prefix must cover the stable head and history: %#v", divergence)
	}

	// 真正的前缀断裂仍然要报：历史被改写时命中率是真的会掉。
	broken := build("当前运行时钟：10:00:31")
	broken.Messages[1].Content = "[历史 2026-09-03 10:00:00] 小林: 改写过的旧问题"
	real := comparePromptCachePayload(first, observePromptCachePayload(broken))
	if real.Segment != "messages" || real.MessageIndex != 0 || real.Expected(first) {
		t.Fatalf("a real history rewrite must still be reported: %#v", real)
	}
	// 头部变了同样要报。
	headChanged := build("当前运行时钟：10:00:31")
	headChanged.Messages[0].Content = "换了人设"
	if got := comparePromptCachePayload(first, observePromptCachePayload(headChanged)); got.Segment != "system" || got.Expected(first) {
		t.Fatalf("a system head change must still be reported: %#v", got)
	}
}

func TestReplyPresentationChangesOnlyPromptTail(t *testing.T) {
	cfg := BotConfig{}.WithDefaults()
	r := NewRuntime(cfg, nilChannel{}, NewPluginManager(), nil, nil, nil, nil)
	event := MessageEvent{Kind: EventKindGroup, GroupID: "group-a", UserID: "alice", RawMessage: "test"}
	policy := RelationshipPolicyFor("owner", "alice")
	var previous promptCachePayloadObservation
	var firstHead string
	for index, mode := range []replyDeliveryMode{replyDeliveryAuto, replyDeliverySingle} {
		event.replyDeliveryMode = mode
		head, tail := r.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, policy, true, nil)
		// 默认版不再把长格式墙放进 head；本轮要求一次发完时只在尾部覆盖单条规则。
		if index == 0 {
			firstHead = head
		} else if head != firstHead {
			t.Fatalf("mode %s changed the head", mode)
		}
		override := strings.Contains(tail, cfg.prompt(promptReplySegmentationOffSpec))
		if override != (mode == replyDeliverySingle) {
			t.Fatalf("mode %s override in tail = %v", mode, override)
		}
		request := llm.GenerateRequest{Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: head},
			{Role: llm.RoleUser, Content: "stable history", CacheBreakpoint: true},
			{Role: llm.RoleSystem, Content: tail},
			{Role: llm.RoleUser, Content: "current input"},
		}}
		current := observePromptCachePayload(request)
		if index > 0 {
			divergence := comparePromptCachePayload(previous, current)
			if divergence.Clean() || !divergence.Expected(previous) {
				t.Fatalf("delivery change must differ only after history: %#v", divergence)
			}
		}
		previous = current
	}
}

func TestAgentVideoHistoryLineCarriesCachedFrameDescriptions(t *testing.T) {
	event := MessageEvent{
		Time:       1000,
		SenderName: "沐言",
		MessageID:  "video-message-1",
		Segments: []MessageSegment{
			{Type: "video", Data: map[string]string{"file": "clip.mp4"}},
			{Type: "image", Data: map[string]string{"source_type": "video_frame"}},
		},
	}

	text := agentImageHistoryPromptTextWithDescriptions(event, 1120, []string{"视频关键帧1摘要=桌面上放着一台笔记本电脑"})
	for _, want := range []string{
		"<media message_id=\"video-message-1\" summary=\"视频×1、视频关键帧×1\"/>",
		"视频关键帧1摘要=桌面上放着一台笔记本电脑",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("video history line missing %q: %q", want, text)
		}
	}
	// 为零的种类和工具调用说明不再逐行重复：那些在 system 头部只说一次。
	for _, stale := range []string{"语音", "文件", "count=", "operation=media", "当前未附加"} {
		if strings.Contains(text, stale) {
			t.Fatalf("video history line carries boilerplate %q: %q", stale, text)
		}
	}
}

func TestAgentImageHistoryLineCarriesCachedDescriptions(t *testing.T) {
	event := MessageEvent{
		Time:       1000,
		SenderName: "沐言",
		MessageID:  "image-message-1",
		Segments: []MessageSegment{
			{Type: "image", Data: map[string]string{}},
		},
	}

	bare := agentImageHistoryPromptTextWithDescriptions(event, 1120, nil)
	if !strings.Contains(bare, "<media message_id=\"image-message-1\" summary=\"图片×1\"/>") {
		t.Fatalf("bare line = %q", bare)
	}
	if strings.Contains(bare, "报纸与干花") {
		t.Fatalf("bare line should not invent a description: %q", bare)
	}

	described := agentImageHistoryPromptTextWithDescriptions(event, 1120, []string{"图片1摘要=报纸与干花拼贴的二次元人物"})
	if !strings.Contains(described, "<image message_id=image-message-1>报纸与干花拼贴的二次元人物</image>") {
		t.Fatalf("described line = %q", described)
	}
}

func TestAgentHistoryLineCarriesVoiceAndSupportedFileDescriptions(t *testing.T) {
	event := MessageEvent{
		MessageID: "media-message-1",
		Segments: []MessageSegment{
			{Type: "record", Data: map[string]string{voiceSTTTranscriptKey: "明天下午三点开会"}},
			{Type: "file", Data: map[string]string{"name": "会议纪要.pdf"}},
			{Type: "file", Data: map[string]string{"name": "数据.csv", "summary": "本月订单共 42 条"}},
		},
	}
	descriptions := historicalNonImageMediaDescriptions(event.Segments)
	text := agentImageHistoryPromptTextWithDescriptions(event, 0, descriptions)
	for _, want := range []string{
		"<media message_id=\"media-message-1\" summary=\"语音×1、文件×2\"/>",
		"语音1转写=明天下午三点开会",
		"文件1摘要=格式：pdf；正文尚未解析",
		"文件2摘要=格式：csv；内容摘要：本月订单共 42 条",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("history media line missing %q: %q", want, text)
		}
	}
}

// 以前语音转写和文件摘要在历史行里截到 400 字、截了也不说。
func TestHistoryMediaLineKeepsFullTranscriptAndFileSummary(t *testing.T) {
	transcript := strings.Repeat("转", 900)
	summary := strings.Repeat("摘", 900)
	lines := historicalNonImageMediaDescriptions([]MessageSegment{
		{Type: "record", Data: map[string]string{voiceSTTTranscriptKey: transcript}},
		{Type: "file", Data: map[string]string{"name": "长文.txt", "summary": summary}},
	})
	if len(lines) != 2 || lines[0] != "语音1转写="+transcript || !strings.HasSuffix(lines[1], "内容摘要："+summary) {
		t.Fatalf("history media lines must keep full text: %#v", lines)
	}
}

func TestEverySupportedFileFormatGetsHistoryMetadataDescription(t *testing.T) {
	for extension := range supportedFileExts {
		name := "fixture" + extension
		lines := historicalNonImageMediaDescriptions([]MessageSegment{{Type: "file", Data: map[string]string{"name": name}}})
		if len(lines) != 1 || strings.Contains(lines[0], name) || !strings.Contains(lines[0], "正文尚未解析") {
			t.Fatalf("supported file %q description = %#v", extension, lines)
		}
	}
}

func TestAgentImageHistoryPromptNeverSerializesImagePlaceholder(t *testing.T) {
	event := MessageEvent{
		MessageID: "image-with-placeholder",
		UserID:    "user-1",
		Segments: []MessageSegment{
			{Type: "text", Data: map[string]string{"text": "说明 [图片] 之后的内容"}},
			{Type: "image", Data: map[string]string{"url": "data:image/png;base64,YQ=="}},
		},
		Quoted: &QuotedMessage{
			MessageID: "quoted-image",
			Segments: []MessageSegment{
				{Type: "text", Data: map[string]string{"text": "[图片] 引用说明"}},
				{Type: "image", Data: map[string]string{"url": "data:image/png;base64,Yg=="}},
			},
		},
	}
	text := agentImageHistoryPromptTextWithDescriptions(event, 0, nil)
	if strings.Contains(text, "[图片]") || !strings.Contains(text, "说明") || !strings.Contains(text, "引用说明") {
		t.Fatalf("history image prompt = %q", text)
	}
}

// 工具定义排在请求最前面（DeepSeek 等按前缀命中缓存的供应商把它放在 system 之前），
// 同一个群里的非主人发言者必须拿到逐字相同的一份，否则有授权和没授权的人一交替，
// 整段前缀缓存连同后面的历史一起作废。授权差异只能出现在尾部。
func TestReplyToolDefinitionsStableAcrossGroupSpeakers(t *testing.T) {
	plugins := NewDefaultPluginManager()
	if _, err := plugins.UpdateSettings(repositoryPublishPluginID, map[string]any{
		repositoryPublishSettingAllowlist:    "acme/demo",
		repositoryPublishSettingManagerUsers: "20001 = acme/demo",
	}); err != nil {
		t.Fatal(err)
	}
	cfg := BotConfig{OwnerID: "10001", BotAccount: "10000", AgentEnabled: true, Platform: PlatformOneBotV11}
	r := NewRuntime(cfg, nilChannel{}, plugins, nil, nil, nil, nil)
	definitions := func(user, role string) (string, string) {
		event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: user, SelfID: "10000", SenderRole: role, Platform: PlatformOneBotV11}
		policy := RelationshipPolicyFor("10001", user)
		registry, err := r.newReplyAgentRegistry(context.Background(), r.ProfileConfig(""), event, policy, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer registry.Close()
		for _, name := range []string{dianaGitHubToolName} {
			if _, ok := registry.Get(name); !ok {
				t.Fatalf("user %s: %s tool not registered", user, name)
			}
		}
		raw, err := json.Marshal(registry.Definitions())
		if err != nil {
			t.Fatal(err)
		}
		_, tail := r.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, policy, true, registry)
		return string(raw), tail
	}
	granted, grantedTail := definitions("20001", "admin")
	stranger, strangerTail := definitions("20002", "member")
	if granted != stranger {
		t.Fatalf("tool definitions differ between speakers:\n%s\n%s", granted, stranger)
	}
	if strings.Contains(grantedTail, "【GitHub 授权】") || strings.Contains(strangerTail, "【GitHub 授权】") {
		t.Fatalf("github auth should be enforced at execution time, not dynamically injected into tail: granted=%q stranger=%q", grantedTail, strangerTail)
	}
}

// 主人和群友在同一个群里交替说话时，工具声明和稳定的系统消息必须逐字一致；声明一样
// 不等于能用，群友自己的工具表里仍然没有主人的工具。
func TestReplyPrefixStableAcrossOwnerAndMembers(t *testing.T) {
	t.Setenv("APP_DB_PATH", filepath.Join(t.TempDir(), "app.db"))
	workDir := t.TempDir()
	cfg := standardModeBotConfig()
	cfg.BotAccount, cfg.OwnerID = "10000", "10001"
	cfg.GroupTriggers = []string{"Diana"}
	cfg.AgentSkillRoots = []string{filepath.Join(workDir, "skills")}
	cfg.AgentMCPConfigPath = filepath.Join(workDir, "missing-mcp.json")
	cfg.ReplySafetyMasterEnabled = boolPointer(false)
	provider := &agentRequestRecorder{}
	runtime := NewRuntime(cfg, &recordingChannel{}, NewDefaultPluginManager(), nil, nil, nil, func() (LLMProvider, error) {
		return provider, nil
	})
	defer runtime.closeAgentRegistryCache()
	prefix := func(user, id string) (string, llm.GenerateRequest) {
		event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: user, SelfID: "10000", MessageID: id, RawMessage: "Diana 你好", Platform: PlatformOneBotV11, Time: time.Now().Unix()}
		if _, err := runtime.replyTo(context.Background(), event, event.RawMessage); err != nil {
			t.Fatal(err)
		}
		req := provider.agent
		if len(req.Tools) == 0 {
			t.Fatalf("user %s: no agent request captured", user)
		}
		var builder strings.Builder
		for _, definition := range req.Tools {
			raw, _ := json.Marshal(definition)
			builder.Write(raw)
			builder.WriteString("\n")
		}
		for _, message := range req.Messages {
			if message.Role != llm.RoleSystem || message.TrailingSystem {
				break
			}
			builder.WriteString(message.Content + "\n")
		}
		return builder.String(), req
	}
	firstOwner, _ := prefix("10001", "m0")
	member, memberReq := prefix("20002", "m1")
	owner, ownerReq := prefix("10001", "m2")
	secondMember, _ := prefix("20002", "m3")
	if firstOwner != owner || member != secondMember || owner != member {
		t.Fatalf("tool and system prefix must be identical across speakers and turns:\n%s\n%s", owner, member)
	}
	for _, prefix := range []string{owner, member} {
		// 少用的工具只在目录里各占一行，常用工具不重复进目录。
		if strings.Count(prefix, "<tools_catalog>") != 1 || !strings.Contains(prefix, "\n- "+dianaAdminFamilyName+": ") || strings.Contains(prefix, "\n- write(") {
			t.Fatalf("the catalog must list only the deferred tools:\n%s", prefix)
		}
	}
	if strings.Contains(member, promptTaskRepositoryWatch) {
		t.Fatal("repository watch rule depends on the speaker and must stay in the tail")
	}
	for _, req := range []llm.GenerateRequest{ownerReq, memberReq} {
		names := map[string]bool{}
		for _, def := range req.Tools {
			names[def.Name] = true
		}
		for _, name := range []string{"write", "edit", hostAccessToolName, dianaSocialFamilyName, dianaGitHubToolName, agent.SearchFamilyName, dianaNotesFamilyName, agent.ToolsLoadToolName, agent.ToolsExecuteToolName} {
			if !names[name] {
				t.Fatalf("shared declaration lacks %s: %v", name, names)
			}
		}
		// 浏览器的动作要给全：只给读网页时，模型会以为自己不能点、不能按键。
		for _, def := range req.Tools {
			if def.Name != agent.BrowserToolFamilyName {
				continue
			}
			raw, _ := json.Marshal(def.Parameters)
			for _, want := range []string{`"open"`, `"click"`, `"press_key"`, `"selector"`} {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("browser declaration lacks %s: %s", want, raw)
				}
			}
		}
		if !names[agent.BrowserToolFamilyName] {
			t.Fatalf("shared declaration lacks browser: %v", names)
		}
		for _, name := range mainChatDeferredTools {
			if names[name] {
				t.Fatalf("%s must only appear in the catalog", name)
			}
		}
	}
}

// 声明里看得到的主人工具，群友的工具表里取不到、按没权限回话；管理员看得到但只归主人
// 本人的（增减管理员）同样取不到。声明里不带主人的 GitHub 仓库名。
func TestGroupToolDeclarationKeepsExecutionPermissions(t *testing.T) {
	plugins := NewDefaultPluginManager()
	if _, err := plugins.UpdateSettings(repositoryPublishPluginID, map[string]any{repositoryPublishSettingAllowlist: "acme/private-demo"}); err != nil {
		t.Fatal(err)
	}
	cfg := standardModeBotConfig()
	cfg.OwnerID, cfg.BotAccount, cfg.Platform = "10001", "10000", PlatformOneBotV11
	cfg.AdminIDs = []string{"10002"}
	r := NewRuntime(cfg, nilChannel{}, plugins, nil, nil, nil, nil)
	defer r.closeAgentRegistryCache()
	build := func(user string) (*agent.ToolRegistry, string) {
		event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: user, SelfID: "10000", SenderName: "用户" + user, Platform: PlatformOneBotV11}
		current := r.ProfileConfig("")
		registry, err := r.newReplyAgentRegistry(context.Background(), current, event, r.relationshipPolicy(context.Background(), event), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = registry.Close() })
		r.declareGroupTools(context.Background(), current, event, registry)
		raw, err := json.Marshal(registry.Definitions())
		if err != nil {
			t.Fatal(err)
		}
		return registry, string(raw)
	}
	owner, ownerDefs := build("10001")
	admin, adminDefs := build("10002")
	member, memberDefs := build("20002")
	if ownerDefs != adminDefs || ownerDefs != memberDefs {
		t.Fatalf("definitions differ:\nowner %s\nadmin %s\nmember %s", ownerDefs, adminDefs, memberDefs)
	}
	if strings.Contains(memberDefs, "private-demo") || strings.Contains(memberDefs, "10001") {
		t.Fatalf("shared declaration leaks owner data: %s", memberDefs)
	}
	for _, name := range []string{hostAccessToolName, "write", "edit", pluginManageToolName, botAdminsToolName, dianaUsageToolName} {
		if _, ok := owner.Get(name); !ok {
			t.Fatalf("owner lost %s", name)
		}
		if _, ok := member.Get(name); ok || !member.PolicyDenied(name) {
			t.Fatalf("member must be denied %s (ok=%v)", name, ok)
		}
	}
	if _, ok := admin.Get(botAdminsToolName); ok || !admin.PolicyDenied(botAdminsToolName) {
		t.Fatal("admins must not gain the owner-only admin list tool")
	}
}

// 只说仓库简称时按发言者本人可操作的仓库匹配，没授权的人得不到主人的清单。
func TestGitHubRepositoryShortNameFollowsSpeaker(t *testing.T) {
	r := NewRuntime(BotConfig{OwnerID: "10001", Platform: PlatformOneBotV11}, nilChannel{}, NewDefaultPluginManager(), nil, nil, nil, nil)
	resolve := func(user, name string) (string, error) {
		event := MessageEvent{Kind: EventKindGroup, GroupID: "30001", UserID: user, Platform: PlatformOneBotV11}
		return newDianaGitHubTool(r, event, &RepositoryPublishPlugin{}, SettingValues{repositoryPublishSettingAllowlist: "acme/demo, acme/site"}).resolveRepository(name)
	}
	if got, err := resolve("10001", "Demo"); err != nil || got != "acme/demo" {
		t.Fatalf("owner short name = %q, %v", got, err)
	}
	if _, err := resolve("10001", "acme"); err == nil || !strings.Contains(err.Error(), "acme/site") {
		t.Fatalf("ambiguous short name must list the choices: %v", err)
	}
	if got, err := resolve("20002", "demo"); err == nil || strings.Contains(err.Error(), "acme") {
		t.Fatalf("a member must not learn the owner's repositories: %q %v", got, err)
	}
}

// agentRequestRecorder 记下最近一次带工具定义的请求（Agent 主回复），其余调用一律答「好」。
type agentRequestRecorder struct{ agent llm.GenerateRequest }

func (p *agentRequestRecorder) Generate(_ context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if len(req.Tools) > 0 {
		p.agent = req
	}
	return &llm.GenerateResponse{Provider: llm.ProviderOpenAICompatible, Model: "test", Text: `{"action":"final","content":"好"}`}, nil
}

// 文件名只在发送者那行的「[文件:…]」里出现一次。12-14 生产里文件名带着另一位群友的
// 昵称，名字在摘要行又写了一遍，模型把文件认成了那人发的。
func TestHistoryFileNameAppearsOnce(t *testing.T) {
	event := MessageEvent{
		MessageID: "m-zip", SenderName: "远野", UserID: "u-tono",
		Segments: []MessageSegment{{Type: "file", Data: map[string]string{"name": "Yuki-Gemini-20261214.zip"}}},
	}
	text := agentImageHistoryPromptTextWithDescriptions(event, 0, historicalNonImageMediaDescriptions(event.Segments))
	if strings.Count(text, "Yuki-Gemini-20261214.zip") != 1 || !strings.Contains(text, `<file name="Yuki-Gemini-20261214.zip"/>`) {
		t.Fatalf("file name must appear once, in the sender line: %q", text)
	}
	tool := historyFileSummaries([]historyFileSource{{messageID: "m-zip", index: 1, segment: event.Segments[0]}})
	if len(tool) != 1 || !strings.Contains(tool[0], "文件名：Yuki-Gemini-20261214.zip") {
		t.Fatalf("chat_history file listing still names the file: %#v", tool)
	}
}

// 机器人自己带媒体的回复，正文已经是一条回复，媒体行只列媒体。
func TestOwnMediaLineDoesNotRepeatReplyText(t *testing.T) {
	event := MessageEvent{
		MessageID: "m-video", SenderName: "Diana", UserID: "bot", SelfID: "bot", Outbound: true,
		Segments: []MessageSegment{
			{Type: "text", Data: map[string]string{"text": "识别：小蓝鸟学习版\n文案：一大段文案"}},
			{Type: "video", Data: map[string]string{videoSTTTranscriptKey: "转写内容"}},
		},
	}
	text := historyMediaPromptText(event, []string{"视频关键帧1摘要=访谈画面"}, false)
	if strings.Contains(text, "文案") || strings.Contains(text, "转写内容") || !strings.Contains(text, "<media message_id=\"m-video\"") || !strings.Contains(text, "视频关键帧1摘要=访谈画面") {
		t.Fatalf("own media line must list media only: %q", text)
	}
}
