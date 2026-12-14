// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/netguard"
)

// save_to_workspace 把二进制文件存进 Agent 工作目录：聊天里的图片、视频、语音、文件
// （包括机器人自己发出去的生成图），网址上的文件，MCP 工具交出来的媒体。
//
// 以前工作目录只有文本工具：主人说「把刚才那张图存下来」，模型只能用 write_file
// 写一份 .md 描述，然后说存好了。这里不重新发明下载：聊天媒体走历史媒体那套解析和
// 缓存，网址走带 SSRF 防护的下载缓存，MCP 媒体直接从暂存区取字节。
const dianaSaveToWorkspaceToolName = "save_to_workspace"

const (
	saveSourceChat = "chat"
	saveSourceURL  = "url"
	saveSourceMCP  = "mcp"
	// saveWorkspaceFetchTimeout 是网址下载的整体时限，和视频上下文下载同一量级。
	saveWorkspaceFetchTimeout = 60 * time.Second
	// saveWorkspaceNameMaxRunes 限制文件名长度：平台给的文件名偶尔是一整句话。
	saveWorkspaceNameMaxRunes = 80
)

type dianaSaveToWorkspaceTool struct {
	runtime *Runtime
	event   MessageEvent
	now     func() time.Time
}

func newDianaSaveToWorkspaceTool(r *Runtime, event MessageEvent) *dianaSaveToWorkspaceTool {
	return &dianaSaveToWorkspaceTool{runtime: r, event: event}
}

func (t *dianaSaveToWorkspaceTool) Name() string { return dianaSaveToWorkspaceToolName }

// 二进制走这里、文本走 write_file：模型曾用 write_file 写图片字节，存下来是坏文件
// （#811）。source=chat 也能取机器人自己发出的生成图。默认目录 downloads/ 7 天、
// outputs/ 30 天清理；keep/ 长期区每台机器人上限 2 GB，超了 Run 会拒绝。
func (t *dianaSaveToWorkspaceTool) Description() string {
	return "把会话附件或公网文件原样存进 Agent 工作目录，支持 HTML、图片、视频、PDF 等。聊天附件用 source=chat 和原消息的 message_id，不填 url。按内容纠正扩展名，返回的 path 可直接交给 send.files 或在可用的 bash 中处理。" +
		"群成员可保存本群附件或公网文件，本群共享返回的 path。成品可用 send(files) 直接发。渲染源码文件时把路径填入 source 并指定 source_type=path。不能访问其他群或主人私有文件。" +
		"普通成员仅能指定文件名，不能覆盖、存长期区或读取 MCP 暂存；主人可指定工作目录路径。新写文本用 write，整理用 files。"
}

func (t *dianaSaveToWorkspaceTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"source"}, map[string]any{
		"source":      toolEnumParam("chat 会话消息媒体（含你发的生成图），url 公网文件，mcp MCP 媒体", saveSourceChat, saveSourceURL, saveSourceMCP),
		"message_id":  toolStringParam("source=chat，用引用的 quote id 或媒体标签的 message_id；仅当前消息或明确引用的附件可自动定位时能省略"),
		"media_index": toolIntParam("source=chat，消息里第几个媒体，从 1 起，只有一个可省略", 1, 64),
		"url":         toolStringParam("公网文件直链用 source=url；聊天附件优先传 message_id，不要编造链接"),
		"media_id":    toolStringParam("source=mcp，MCP 结果里的 media_id"),
		"path":        toolStringParam("群成员可省略或只给文件名，自动存入本群目录。主人可给相对路径，/ 结尾为目录；默认存 downloads/ 或 outputs/，会定期清理"),
		"overwrite":   toolBoolParam("仅主人：同名时覆盖，默认自动加序号"),
		"keep":        toolBoolParam("仅主人：存进长期区 " + agent.WorkspaceKeepDir + "/ 不清理"),
		"description": toolStringParam("keep=true 时写一句这是什么，记进长期区索引"),
	})
}

// workspaceMediaPayload 是从某个来源取到的一份字节，以及给它起名要用的线索。
type workspaceMediaPayload struct {
	data []byte
	// name 是来源自带的文件名（群文件名、网址末段、MCP 给的名字），可能为空。
	name string
	// kind 在没有文件名时用来起名：image、video、audio、file。
	kind string
	// generated 表示这是机器人自己产出的东西，默认落进 outputs/ 而不是 downloads/。
	generated bool
}

type saveToWorkspaceResult struct {
	Status             string `json:"status"`
	Source             string `json:"source"`
	Path               string `json:"path"`
	Bytes              int    `json:"bytes"`
	MIME               string `json:"mime"`
	Width              int    `json:"width,omitempty"`
	Height             int    `json:"height,omitempty"`
	ExtensionCorrected string `json:"extension_corrected,omitempty"`
	Area               string `json:"area,omitempty"`
	Message            string `json:"message"`
}

func (t *dianaSaveToWorkspaceTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("save_to_workspace: runtime is not configured")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !t.runtime.effectiveConfigForEvent(t.event).agentFileWriteAllowed() {
		return "", fmt.Errorf("当前未允许写入工作区（写入开关关闭或处于安全模式）")
	}
	source := strings.ToLower(strings.TrimSpace(configToolString(input, "source")))
	owner := t.runtime.relationshipPolicy(ctx, t.event).toolScope().Owner
	target := configToolString(input, "path")
	if !owner {
		scope := t.runtime.workspaceGroupScope(t.event)
		if scope == "" {
			return "", fmt.Errorf("普通成员只能在群聊中保存本群文件")
		}
		if source != saveSourceChat && source != saveSourceURL {
			return "", fmt.Errorf("群成员只支持 source=chat 或 url，不能读取 MCP 暂存")
		}
		if toolInputBool(input, "overwrite") || toolInputBool(input, "keep") || workspacePathInKeep(target) {
			return "", fmt.Errorf("群成员不能覆盖文件或写入长期区")
		}
		target = strings.TrimSpace(target)
		if target != "" && (strings.ContainsAny(target, `/\\`) || target == "." || target == "..") {
			return "", fmt.Errorf("群成员的 path 只能是文件名，保存目录由运行时按群分配")
		}
		// 工作区在容器里时本身就是本群的范围目录；在宿主上时各群分开放、另记访问权限。
		if t.runtime.boxWorkspaceStore(t.event) != nil {
			target = agent.WorkspaceDownloadsDir + "/" + target
		} else {
			target = "downloads/groups/" + scope + "/" + target
		}
	}
	var (
		payload workspaceMediaPayload
		err     error
	)
	messageID := strings.TrimSpace(configToolString(input, "message_id"))
	rawURL := configToolString(input, "url")
	// 模型把直链标成 chat 时，只在没有聊天来源的情况下纠正。不能因原消息读取失败而改取另一个文件。
	if source == saveSourceChat && messageID == "" && isHTTPURL(rawURL) &&
		explicitQuotedMessageID(t.event) == "" && len(chatMediaRefs(t.event)) == 0 {
		source = saveSourceURL
	}
	switch source {
	case saveSourceChat:
		index := intFromAny(input["media_index"])
		if messageID == "" {
			messageID, payload, err = t.readCurrentChatMedia(ctx, index)
		} else {
			payload, err = t.runtime.workspaceChatMedia(ctx, t.event, messageID, index)
		}
	case saveSourceURL:
		payload, err = fetchWorkspaceURL(ctx, rawURL)
	case saveSourceMCP:
		payload, err = workspaceMCPMedia(configToolString(input, "media_id"))
	default:
		return "", fmt.Errorf("source 必须是 chat、url 或 mcp")
	}
	if err != nil {
		return "", err
	}
	now := time.Now
	if t.now != nil {
		now = t.now
	}
	var keep *agent.KeepMeta
	if toolInputBool(input, "keep") || workspacePathInKeep(configToolString(input, "path")) {
		keep = &agent.KeepMeta{
			BotID:       firstNonEmpty(t.event.ProfileID, t.runtime.effectiveConfigForEvent(t.event).ID),
			Description: configToolString(input, "description"),
			SavedBy:     t.event.UserID,
			Now:         now(),
		}
		switch source {
		case saveSourceChat:
			keep.SourceMessageID = messageID
		case saveSourceURL:
			keep.SourceURL = normalizedHTTPURL(rawURL)
		}
	}
	result, err := t.runtime.saveWorkspacePayloadWith(t.event, payload, target, toolInputBool(input, "overwrite"), now(), keep)
	if err != nil {
		return "", err
	}
	result.Source = source
	body, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// saveWorkspacePayload 给一份字节定下保存路径并落盘：按内容认类型、纠正扩展名，
// 没给路径时按来源选默认目录。生图落盘也走这里。
func (r *Runtime) saveWorkspacePayload(event MessageEvent, payload workspaceMediaPayload, target string, overwrite bool, now time.Time) (saveToWorkspaceResult, error) {
	return r.saveWorkspacePayloadWith(event, payload, target, overwrite, now, nil)
}

// workspacePathInKeep 报告模型给的保存路径是不是写在长期区里。
func workspacePathInKeep(target string) bool {
	target = strings.TrimPrefix(strings.TrimSpace(strings.ReplaceAll(target, "\\", "/")), "./")
	return target == agent.WorkspaceKeepDir || target == agent.WorkspaceKeepDir+"/" || strings.HasPrefix(target, agent.WorkspaceKeepDir+"/")
}

// saveWorkspacePayloadWith 和 saveWorkspacePayload 一样，keep 非空时存进这台机器人的
// 长期保存区：path 是长期区内的相对路径，留空就放在长期区根下。
func (r *Runtime) saveWorkspacePayloadWith(event MessageEvent, payload workspaceMediaPayload, target string, overwrite bool, now time.Time, keep *agent.KeepMeta) (saveToWorkspaceResult, error) {
	if len(payload.data) == 0 {
		return saveToWorkspaceResult{}, fmt.Errorf("取到的内容是空的，没有可保存的东西")
	}
	if len(payload.data) > agent.WorkspaceMediaMaxBytes {
		return saveToWorkspaceResult{}, fmt.Errorf("文件 %d MB，超过工作目录单文件 %d MB 上限", len(payload.data)>>20, agent.WorkspaceMediaMaxBytes>>20)
	}
	mediaType := agent.SniffMediaType(payload.data)
	target = strings.TrimSpace(strings.ReplaceAll(target, "\\", "/"))
	if keep != nil {
		area := agent.KeepAreaPath(keep.BotID)
		if area == "" {
			return saveToWorkspaceResult{}, fmt.Errorf("这台机器人没有 ID，用不了长期保存区；改存到 %s/", agent.WorkspaceDownloadsDir)
		}
		// 模型可能写 keep/a.png、keep/<机器人>/a.png 或者只写 a.png，统一落到本机器人的长期区。
		if !workspacePathInKeep(target) {
			target = area + "/" + strings.TrimPrefix(target, "/")
		}
	}
	dir, name := "", ""
	switch {
	case target == "":
		dir = agent.WorkspaceDownloadsDir
		if payload.generated {
			dir = agent.WorkspaceOutputsDir
		}
	case strings.HasSuffix(target, "/"):
		dir = strings.TrimSuffix(target, "/")
	default:
		dir, name = path.Split(target)
		dir = strings.TrimSuffix(dir, "/")
	}
	requested := name
	if name == "" {
		name = workspaceFileName(payload, now)
	}
	name = agent.CorrectFileExtension(name, mediaType)
	rel := name
	if dir != "" && dir != "." {
		rel = dir + "/" + name
	}
	box := r.boxWorkspaceStore(event)
	store := box
	if store == nil {
		store = agent.HostFileStore(r.agentWorkspaceConfig(event))
	}
	saved, err := agent.WriteStoreBytes(context.Background(), store, rel, payload.data, agent.WorkspaceWriteOptions{Overwrite: overwrite, Keep: keep})
	if err != nil {
		return saveToWorkspaceResult{}, err
	}
	const delivery = "还没发给用户。用 send 的 files 参数传返回的 path，原图或原文件用 as=document，图片预览用 as=photo。"
	message := "已原样存进工作目录。" + delivery
	if box != nil {
		// 容器里的范围目录只有本会话进得来，用不着另记访问权限。
		message = "已原样存进本会话的工作区；path 以这里返回的为准，bash 在同一个目录里，命令里直接写这个相对路径。" + delivery
	} else if err := r.grantWorkspaceGroupFile(event, filepath.Clean(filepath.FromSlash(saved)), payload.data); err != nil {
		return saveToWorkspaceResult{}, fmt.Errorf("文件已保存，但登记本群访问权限失败：%w", err)
	}
	result := saveToWorkspaceResult{
		Status:  "saved",
		Path:    saved,
		Bytes:   len(payload.data),
		MIME:    mediaType,
		Message: message,
	}
	if requested != "" && requested != name {
		result.ExtensionCorrected = requested + " → " + name
	}
	if keep != nil {
		result.Area = "长期保存区，不会自动清理；删除用 manage_files delete（进回收站）"
	}
	if strings.HasPrefix(mediaType, "image/") {
		if width, height, ok := agent.ImageDimensions(payload.data); ok {
			result.Width, result.Height = width, height
		}
	}
	return result, nil
}

// agentWorkspaceConfig 是按工作目录读写文件时判断凭据名单要用的配置：MCP 配置
// 可能被机器人配置指到别处，名单要跟着它走。
func (r *Runtime) agentWorkspaceConfig(event MessageEvent) agent.Config {
	cfg := agent.Config{WorkDir: AgentWorkspaceDir()}
	if r != nil {
		cfg.MCPConfigPath = r.effectiveConfigForEvent(event).AgentMCPConfigPath
	}
	return cfg
}

// workspaceFileName 给没有文件名的媒体起名。来源给的名字优先，但要清掉路径分隔符
// 和控制字符；图片、语音这类平台只给一串哈希当名字的，按「类型-时间」起名更好认。
func workspaceFileName(payload workspaceMediaPayload, now time.Time) string {
	if name := sanitizeWorkspaceFileName(payload.name); name != "" {
		return name
	}
	kind := firstNonEmpty(payload.kind, "file")
	return kind + "-" + now.Format("20060102-150405")
}

func sanitizeWorkspaceFileName(name string) string {
	name = strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	name = path.Base(name)
	if name == "." || name == "/" {
		return ""
	}
	var builder strings.Builder
	count := 0
	for _, r := range name {
		if count >= saveWorkspaceNameMaxRunes {
			break
		}
		switch {
		case unicode.IsControl(r), strings.ContainsRune(`<>:"|?*`, r):
			builder.WriteRune('_')
		default:
			builder.WriteRune(r)
		}
		count++
	}
	cleaned := strings.Trim(builder.String(), " .")
	if cleaned == "" {
		return ""
	}
	return cleaned
}

// workspaceMCPMedia 从 MCP 暂存区取一份媒体。MCP 工具的产物算机器人自己产出的东西。
func workspaceMCPMedia(id string) (workspaceMediaPayload, error) {
	media, ok := agent.LookupMCPMedia(id)
	if !ok {
		return workspaceMediaPayload{}, fmt.Errorf("media_id 无效或已过期（只暂存 30 分钟）；重新调用对应的 MCP 工具拿新的 media_id")
	}
	return workspaceMediaPayload{data: media.Data, name: media.Name, kind: string(media.Kind), generated: true}, nil
}

// fetchWorkspaceURL 下载公网文件。复用下载缓存：同一个地址不重复下载，客户端是
// 挡内网地址的那一个，大小超限在读的过程中就截住。
func fetchWorkspaceURL(ctx context.Context, raw string) (workspaceMediaPayload, error) {
	source := normalizedHTTPURL(raw)
	if source == "" {
		return workspaceMediaPayload{}, fmt.Errorf("url 必须是 http(s) 公网地址")
	}
	parsed, _ := url.Parse(source)
	name := ""
	if parsed != nil {
		name = path.Base(parsed.Path)
	}
	cached, _, release, err := acquireMediaDownload(ctx, netguard.NewPublicDownloadClient(), source, name, "", "public", agent.WorkspaceMediaMaxBytes)
	defer release()
	if err != nil {
		return workspaceMediaPayload{}, fmt.Errorf("下载失败：%s", describeVideoContextError(err, agent.WorkspaceMediaMaxBytes))
	}
	data, err := readBoundedFile(cached, agent.WorkspaceMediaMaxBytes)
	if err != nil {
		return workspaceMediaPayload{}, err
	}
	return workspaceMediaPayload{data: data, name: name, kind: "file"}, nil
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("文件超过 %d MB 上限", limit>>20)
	}
	return data, nil
}

// chatMediaRef 是一条消息里的一个媒体段，quoted 表示它在被引用的那条消息里。
type chatMediaRef struct {
	segment MessageSegment
	quoted  bool
}

// chatMediaRefs 按出现顺序列出消息里的图片、视频、语音和文件，被引用消息里的排在后面。
func chatMediaRefs(event MessageEvent) []chatMediaRef {
	var refs []chatMediaRef
	collect := func(segments []MessageSegment, quoted bool) {
		for _, segment := range segments {
			// 视频关键帧是运行时从视频里抽出来的图片段，不是用户发的媒体，不参与编号。
			if segment.Type == "image" && strings.EqualFold(strings.TrimSpace(segment.Data["source_type"]), "video_frame") {
				continue
			}
			switch segment.Type {
			case "image", "video", "record", "file":
				refs = append(refs, chatMediaRef{segment: segment, quoted: quoted})
			}
		}
	}
	collect(event.Segments, false)
	if event.Quoted != nil {
		collect(event.Quoted.Segments, true)
	}
	return refs
}

// 省略 ID 时只认本轮直接附件或唯一显式引用，不猜历史消息，也不跨会话搜索。
func (t *dianaSaveToWorkspaceTool) readCurrentChatMedia(ctx context.Context, index int) (string, workspaceMediaPayload, error) {
	event := t.event
	id := explicitQuotedMessageID(event)
	replies := replyReferenceIDs(event.Segments)
	direct := event
	direct.Quoted = nil
	hasDirect := len(chatMediaRefs(direct)) != 0
	if len(replies) > 1 || (len(replies) == 1 && replies[0] != id) || (hasDirect && id != "") {
		return "", workspaceMediaPayload{}, fmt.Errorf("有多个可能的来源，请指定要保存的原消息。%s", chatSaveIDHint)
	}
	if hasDirect && event.MessageID != "" {
		payload, err := t.runtime.readWorkspaceChatMedia(ctx, event, direct, index)
		return event.MessageID, payload, err
	}
	if id == "" {
		return "", workspaceMediaPayload{}, errors.New(chatSaveIDHint)
	}
	payload, err := t.runtime.workspaceChatMedia(ctx, event, id, index)
	return id, payload, err
}

const chatSaveIDHint = "source=chat 需要 message_id。用 files(action=save, source=chat, message_id=原消息ID)，从 quote id 或图片、贴纸、附件标签取实际 ID，不要填占位 url。只有公网直链时用 files(action=save, source=url, url=文件直链)，否则先查聊天记录。"

// workspaceChatMedia 取某条消息的第 index 个媒体的原始字节：当前会话，或私聊里 scope=all
// 检索到、请求者能读的群和私聊（群里仍只能存本群的，见下面的检查）。
func (r *Runtime) workspaceChatMedia(ctx context.Context, event MessageEvent, messageID string, index int) (workspaceMediaPayload, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return workspaceMediaPayload{}, fmt.Errorf("source=chat 需要 message_id")
	}
	// 显式引用只在本会话取，防止别处的同号消息被误存。传入 ID 和自动补 ID 共用此路径。
	quoted := messageID == explicitQuotedMessageID(event)
	if quoted && event.Quoted != nil && event.Quoted.GroupID != "" && event.Quoted.GroupID != event.GroupID {
		return workspaceMediaPayload{}, fmt.Errorf("引用的文件不属于当前会话")
	}
	source, found, _ := newDianaChatHistoryTool(r, event).findMediaSource(ctx, event, messageID, quoted)
	if !found && quoted && event.Quoted != nil && !event.Quoted.Semantic && quotedMessageID(event.Quoted) == messageID {
		// 历史里还没有这条消息时，引用本身也可能携带文件或语音。
		source = event
		source.MessageID = messageID
		source.UserID = event.Quoted.UserID
		source.Segments = event.Quoted.Segments
		source.Quoted = nil
		found = len(chatMediaRefs(source)) != 0
	}
	if !found {
		if quoted {
			return workspaceMediaPayload{}, fmt.Errorf("本会话找不到引用的原消息。%s", chatSaveIDHint)
		}
		return workspaceMediaPayload{}, fmt.Errorf("当前会话和你能读的其他群、私聊里都找不到 message_id=%s", messageID)
	}
	return r.readWorkspaceChatMedia(ctx, event, source, index)
}

func (r *Runtime) readWorkspaceChatMedia(ctx context.Context, event, source MessageEvent, index int) (workspaceMediaPayload, error) {
	messageID := source.MessageID
	if event.Kind == EventKindGroup && r.workspaceGroupScope(source) != r.workspaceGroupScope(event) {
		return workspaceMediaPayload{}, fmt.Errorf("不能从其他群聊或机器人会话保存文件")
	}
	refs := chatMediaRefs(source)
	if len(refs) == 0 {
		return workspaceMediaPayload{}, fmt.Errorf("message_id=%s 里没有图片、视频、语音或文件", messageID)
	}
	switch {
	case index <= 0 && len(refs) == 1:
		index = 1
	case index <= 0:
		return workspaceMediaPayload{}, fmt.Errorf("message_id=%s 里有 %d 个媒体，用 media_index 指定要第几个", messageID, len(refs))
	case index > len(refs):
		return workspaceMediaPayload{}, fmt.Errorf("message_id=%s 里只有 %d 个媒体，没有第 %d 个", messageID, len(refs), index)
	}
	ref := refs[index-1]
	item := source
	if ref.quoted && source.Quoted != nil {
		item.GroupID = firstNonEmpty(source.Quoted.GroupID, source.GroupID)
		item.UserID = firstNonEmpty(source.Quoted.UserID, source.UserID)
		item.MessageID = source.Quoted.MessageID
	}
	if event.Kind == EventKindGroup && r.workspaceGroupScope(item) != r.workspaceGroupScope(event) {
		return workspaceMediaPayload{}, fmt.Errorf("引用的文件不属于当前群聊")
	}
	item.Quoted = nil
	segment := ref.segment
	payload := workspaceMediaPayload{generated: !ref.quoted && r.isSelfMessage(source)}
	switch segment.Type {
	case "image":
		payload.kind = "image"
	case "video":
		payload.kind = "video"
	case "record":
		payload.kind = "audio"
	default:
		payload.kind = "file"
		payload.name = mediaSegmentName(segment)
	}
	data, err := r.readChatMediaSegment(ctx, item, segment)
	if err != nil {
		return workspaceMediaPayload{}, fmt.Errorf("message_id=%s 的第 %d 个媒体读取失败：%w", messageID, index, err)
	}
	payload.data = data
	return payload, nil
}

// readChatMediaSegment 读一个聊天媒体段的原始字节：先用已有的本地缓存，没有再按
// 平台接口补全下载地址。图片走 WebUI 预览同一套读取（缓存优先、逐个地址回退）。
func (r *Runtime) readChatMediaSegment(ctx context.Context, item MessageEvent, segment MessageSegment) ([]byte, error) {
	if segment.Type == "image" {
		if strings.EqualFold(strings.TrimSpace(segment.Data[imageUnavailableKey]), "true") && segment.Data["cached_file"] == "" {
			return nil, fmt.Errorf("原始图片已失效或无法恢复")
		}
		if data, _, err := ReadMessageImageSegment(ctx, segment); err == nil {
			return data, nil
		}
	} else if data, err := r.readChatMediaSources(ctx, item, segment); err == nil {
		return data, nil
	}
	enriched, _ := r.enrichMediaSegmentsDetailed(ctx, item, []MessageSegment{segment})
	if len(enriched) == 1 {
		segment = enriched[0]
	}
	if segment.Type == "image" {
		data, _, err := ReadMessageImageSegment(ctx, segment)
		if err != nil {
			return nil, errors.New("图片取不到了（缓存已清理、平台地址也已失效）")
		}
		return data, nil
	}
	return r.readChatMediaSources(ctx, item, segment)
}

// readChatMediaSources 按段里记录的本地路径和下载地址逐个尝试。本地路径是平台适配器
// 给的缓存位置，照样过一遍凭据名单：不能让一条消息记录把数据库「存」进工作目录。
func (r *Runtime) readChatMediaSources(ctx context.Context, item MessageEvent, segment MessageSegment) ([]byte, error) {
	cfg := r.agentWorkspaceConfig(item)
	for _, key := range []string{"cached_file", "path", "file_path", "filePath", "local_path", "localPath", "sourcePath", "source_path", "file"} {
		local := rawAbsoluteMediaPath(segment.Data[key])
		if local == "" || !usableLocalMediaPath(local) || agent.RuntimeSecretPath(cfg, local) {
			continue
		}
		if data, err := readBoundedFile(local, agent.WorkspaceMediaMaxBytes); err == nil {
			return data, nil
		}
	}
	name := firstNonEmpty(mediaSegmentName(segment), "media")
	var lastErr error
	for _, key := range []string{"url", "download_url", "file_url", "video_url", "src", "file"} {
		source := normalizedHTTPURL(segment.Data[key])
		if source == "" {
			continue
		}
		// 群文件的下载地址是平台适配器查出来的，可能就在本机（适配器自己的文件服务），
		// 和文件解析插件一样用不挡内网的客户端，并按 adapter 信任域单独建缓存索引，
		// 不和公网下载混用。视频、语音照旧走挡内网的客户端。
		// 公网下载不设总时限，卡死由下载客户端按阶段断开；适配器在本机，仍限总时长。
		client, scope := netguard.NewPublicDownloadClient(), "public"
		callCtx, cancel := context.WithCancel(ctx)
		if segment.Type == "file" {
			cancel()
			client, scope = &http.Client{Timeout: saveWorkspaceFetchTimeout}, "adapter"
			callCtx, cancel = context.WithTimeout(ctx, saveWorkspaceFetchTimeout)
		}
		cached, _, release, err := acquireMediaDownload(callCtx, client, source, name, platformMediaMD5(item.Platform, segment), scope, agent.WorkspaceMediaMaxBytes)
		if err == nil {
			var data []byte
			data, err = readBoundedFile(cached, agent.WorkspaceMediaMaxBytes)
			release()
			cancel()
			if err == nil {
				return data, nil
			}
		} else {
			release()
			cancel()
		}
		lastErr = err
	}
	if lastErr != nil {
		// 下载地址里常带平台的临时凭据，报错只留原因，不带地址。
		return nil, errors.New(describeVideoContextError(lastErr, agent.WorkspaceMediaMaxBytes))
	}
	return nil, errors.New("没有可用的本地缓存或下载地址")
}

// platformMediaMD5 取 OneBot 媒体段里平台给的内容摘要，下载缓存据此复用同一份字节。
func platformMediaMD5(platform string, segment MessageSegment) string {
	if platform != PlatformOneBotV11 {
		return ""
	}
	return explicitMediaMD5(segment.Data)
}
