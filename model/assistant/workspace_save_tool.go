// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/netguard"
)

// download 把二进制文件存进 Agent 工作目录：聊天里的图片、视频、语音、文件
// （包括机器人自己发出去的生成图），网址上的文件，MCP 工具交出来的媒体。
//
// 以前工作目录只有文本工具：主人说「把刚才那张图存下来」，模型只能用 write_file
// 写一份 .md 描述，然后说存好了。这里不重新发明下载：聊天媒体走历史媒体那套解析和
// 缓存，网址走带 SSRF 防护的下载缓存，MCP 媒体直接从暂存区取字节。
const dianaSaveToWorkspaceToolName = agent.DownloadToolName

const (
	saveSourceChat = "chat"
	saveSourceURL  = "url"
	saveSourceMCP  = "mcp"
	// saveSourceAvatar 按 avatarIdentitySources 那套来源取平台头像。Telegram 的头像地址带
	// Bot Token，QQ 的头像链接模型又不能自己编，以前想拿头像做视频只能找替代图。
	saveSourceAvatar = "avatar"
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
// （#811）。message_id 也能取机器人自己发出的生成图。默认目录 downloads/ 7 天、
// outputs/ 30 天清理；keep/ 长期区每台机器人上限 2 GB，超了 Run 会拒绝。
func (t *dianaSaveToWorkspaceTool) Description() string {
	return "把原文件取进工作区，每次一个来源：聊天图片、贴纸或附件用 download(message_id=原消息ID)，MCP 产物用 download(media_id=媒体ID)，平台头像用 download(avatar=来源)（只看画面用 read 的 avatar，不用下载），公网直链用 download(url=直链)，会处理防盗链；普通文件也可用 curl。" +
		"返回 path、size（字节）、mime。按返回的 path 用 read 查看、bash 加工或 send(files) 发送原件（as=document）。群成员限本群附件、公网直链和头像，文件在本群共享。"
}

func (t *dianaSaveToWorkspaceTool) InputSchema() map[string]any {
	return toolObjectSchema(nil, map[string]any{
		"message_id":  toolStringParam("聊天附件的原消息 ID，从 quote id 或媒体标签取，不能用文件名代替"),
		"media_index": toolIntParam("仅与 message_id 同用，第几个附件，从 1 起，只有一个可省略", 1, 64),
		"url":         toolStringParam("公开的 HTTP(S) 文件直链"),
		"headers":     agent.DownloadHeadersParam(),
		"media_id":    toolStringParam("仅主人，MCP 结果里的 media_id"),
		"avatar":      toolStringParam("平台头像：" + avatarSourceParamValues),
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
	Size               int    `json:"size"`
	MIME               string `json:"mime"`
	Width              int    `json:"width,omitempty"`
	Height             int    `json:"height,omitempty"`
	ExtensionCorrected string `json:"extension_corrected,omitempty"`
	Area               string `json:"area,omitempty"`
	Message            string `json:"message"`
}

func (t *dianaSaveToWorkspaceTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("download: runtime is not configured")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !t.runtime.effectiveConfigForEvent(t.event).agentFileWriteAllowed() {
		return "", fmt.Errorf("当前未允许写入工作区（写入开关关闭或处于安全模式）")
	}
	messageID := strings.TrimSpace(configToolString(input, "message_id"))
	rawURL := strings.TrimSpace(configToolString(input, "url"))
	mediaID := strings.TrimSpace(configToolString(input, "media_id"))
	avatar := strings.TrimSpace(configToolString(input, "avatar"))
	var source string
	filled := 0
	for _, value := range []string{messageID, rawURL, mediaID, avatar} {
		if value != "" {
			filled++
		}
	}
	switch {
	case filled > 1:
		return "", errors.New("download 只接受一个来源，message_id、url、media_id、avatar 请只填一个")
	case messageID != "":
		source = saveSourceChat
	case rawURL != "":
		source = saveSourceURL
	case mediaID != "":
		source = saveSourceMCP
	case avatar != "":
		source = saveSourceAvatar
	default:
		return "", errors.New(chatSaveIDHint)
	}
	if source != saveSourceChat && input["media_index"] != nil {
		return "", errors.New("media_index 只能和 message_id 一起使用")
	}
	owner := t.runtime.relationshipPolicy(ctx, t.event).toolScope().Owner
	target := configToolString(input, "path")
	if !owner {
		scope := t.runtime.workspaceGroupScope(t.event)
		if scope == "" {
			return "", fmt.Errorf("普通成员只能在群聊中保存本群文件")
		}
		if source == saveSourceMCP {
			return "", fmt.Errorf("群成员只能用 message_id、url 或 avatar，不能读取 MCP 暂存")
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
	switch source {
	case saveSourceChat:
		payload, err = t.runtime.workspaceChatMedia(ctx, t.event, messageID, intFromAny(input["media_index"]))
	case saveSourceURL:
		payload, err = fetchPublicFile(ctx, rawURL, agent.DownloadHeadersFromInput(input["headers"]), false, agent.WorkspaceFileMaxBytes)
	case saveSourceMCP:
		payload, err = workspaceMCPMedia(mediaID)
	case saveSourceAvatar:
		payload, err = t.runtime.workspaceAvatar(ctx, t.event, avatar)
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
	if len(payload.data) > agent.WorkspaceFileMaxBytes {
		return saveToWorkspaceResult{}, fmt.Errorf("文件 %d MB，超过工作目录单文件 %d MB 上限", len(payload.data)>>20, agent.WorkspaceFileMaxBytes>>20)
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
		Size:    len(payload.data),
		MIME:    mediaType,
		Message: message,
	}
	if requested != "" && requested != name {
		result.ExtensionCorrected = requested + " → " + name
	}
	if keep != nil {
		result.Area = "长期保存区，不会自动清理"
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

// workspaceAvatar 取一张平台头像的原始字节，download 和 read 共用。来源解析和改图共用，
// 平台差异（OneBot 公开链接、QQ 官方 openid、Telegram 服务端取字节）都在那里。
func (r *Runtime) workspaceAvatar(ctx context.Context, event MessageEvent, source string) (workspaceMediaPayload, error) {
	urls := r.avatarIdentityImageURLs(ctx, event, []string{source})
	if len(urls) == 0 {
		return workspaceMediaPayload{}, fmt.Errorf("取不到这个头像：来源无效、用户 ID 不对，或对方没有可见头像")
	}
	var (
		data []byte
		err  error
	)
	raw := strings.TrimSpace(urls[0])
	if prefix, encoded, ok := strings.Cut(raw, ","); ok && strings.HasPrefix(prefix, "data:image/") && strings.HasSuffix(prefix, ";base64") {
		data, err = base64.StdEncoding.DecodeString(encoded)
	} else {
		data, _, err = downloadImageBytesWithLimit(ctx, raw, maxLLMImageSourceBytes)
	}
	if err != nil {
		// QQ 官方的头像地址里带 AppID 和 openid，报错只留原因，不带地址。
		return workspaceMediaPayload{}, fmt.Errorf("头像下载失败：%s", describeVideoContextError(err, maxLLMImageSourceBytes))
	}
	if len(data) == 0 {
		return workspaceMediaPayload{}, fmt.Errorf("头像下载失败：平台返回的内容是空的")
	}
	return workspaceMediaPayload{data: data, name: "avatar-" + avatarFileLabel(source), kind: "image"}, nil
}

// avatarFileLabel 把 member_avatar:123 这类来源变成文件名里好认的一段。
func avatarFileLabel(source string) string {
	label := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(source), avatarSourceMemberPrefix), "_avatar")
	return firstNonEmpty(sanitizeWorkspaceFileName(strings.ReplaceAll(label, ":", "-")), "image")
}

// fetchWorkspaceURL 下载公网文件。复用下载缓存：同一个地址不重复下载，客户端是
// 挡内网地址的那一个，大小超限在读的过程中就截住。
func fetchWorkspaceURL(ctx context.Context, raw string, headers map[string]string, maxBytes int64) (workspaceMediaPayload, error) {
	source := normalizedHTTPURL(raw)
	if source == "" {
		return workspaceMediaPayload{}, fmt.Errorf("url 必须是 http(s) 公网地址")
	}
	requestHeaders, err := publicDownloadHeaders(headers)
	if err != nil {
		return workspaceMediaPayload{}, err
	}
	parsed, _ := url.Parse(source)
	name := ""
	if parsed != nil {
		name = path.Base(parsed.Path)
	}
	cached, _, release, err := acquireMediaDownloadWithHeaders(ctx, netguard.NewPublicDownloadClient(), source, name, "", "public", requestHeaders, maxBytes)
	defer release()
	if err != nil {
		return workspaceMediaPayload{}, &publicFileError{reason: "下载失败：" + describeVideoContextError(err, maxBytes), err: err}
	}
	data, err := readBoundedFile(cached, maxBytes)
	if err != nil {
		return workspaceMediaPayload{}, err
	}
	return workspaceMediaPayload{data: data, name: name, kind: "file"}, nil
}

// publicFileError 对外只说整理过的原因，原始错误留给调用方判断要不要重试。
type publicFileError struct {
	reason string
	err    error
}

func (e *publicFileError) Error() string { return e.reason }
func (e *publicFileError) Unwrap() error { return e.err }

// publicDownloadHeaders 只放行 agent.DownloadHeaderNames 里的请求头，凭据头直接报错。
func publicDownloadHeaders(headers map[string]string) (http.Header, error) {
	if len(headers) == 0 {
		return nil, nil
	}
	out := http.Header{}
	for name, value := range headers {
		name = http.CanonicalHeaderKey(name)
		if !slices.Contains(agent.DownloadHeaderNames, name) {
			return nil, fmt.Errorf("headers 只支持 %s", strings.Join(agent.DownloadHeaderNames, "、"))
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, fmt.Errorf("headers 的 %s 不能换行", name)
		}
		out.Set(name, value)
	}
	return out, nil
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

const chatSaveIDHint = "download 需要一个来源。聊天附件用 download(message_id=原消息ID)，从 quote id 或媒体标签取实际 ID；MCP 产物用 download(media_id=媒体ID)，平台头像用 download(avatar=来源)，公网直链用 download(url=直链)。不要编造链接或 ID。"

// workspaceChatMedia 取某条消息的第 index 个媒体的原始字节：当前会话，或私聊里 scope=all
// 检索到、请求者能读的群和私聊（群里仍只能存本群的，见下面的检查）。
func (r *Runtime) workspaceChatMedia(ctx context.Context, event MessageEvent, messageID string, index int) (workspaceMediaPayload, error) {
	messageID = strings.TrimSpace(messageID)
	if messageID == "" {
		return workspaceMediaPayload{}, errors.New(chatSaveIDHint)
	}
	// 显式引用只在本会话取，防止别处的同号消息被误存。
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
		if data, err := readBoundedFile(local, agent.WorkspaceFileMaxBytes); err == nil {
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
		cached, _, release, err := acquireMediaDownload(callCtx, client, source, name, platformMediaMD5(item.Platform, segment), scope, agent.WorkspaceFileMaxBytes)
		if err == nil {
			var data []byte
			data, err = readBoundedFile(cached, agent.WorkspaceFileMaxBytes)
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
		return nil, errors.New(describeVideoContextError(lastErr, agent.WorkspaceFileMaxBytes))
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

// avatarSourceForRead 让 read 直接看头像，取图和 download(avatar) 是同一套。
func (r *Runtime) avatarSourceForRead(event MessageEvent) agent.AvatarSource {
	return agent.AvatarSource{
		Values: avatarSourceParamValues,
		Load: func(ctx context.Context, source string) ([]byte, error) {
			payload, err := r.workspaceAvatar(ctx, event, source)
			return payload.data, err
		},
	}
}
