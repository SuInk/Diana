// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SuInk/diana/model/agent"
)

type finalizeFilesKey struct{}

// finalizeFiles 把模型在 send 的 files 参数里附带的工作区文件/图片列表，
// 从 generateReply 带回到 replyTo 的统一出站投递阶段。
type finalizeFiles struct {
	prepared preparedFinalizeFiles
}

func withFinalizeFiles(ctx context.Context) (context.Context, *finalizeFiles) {
	holder := &finalizeFiles{}
	return context.WithValue(ctx, finalizeFilesKey{}, holder), holder
}

func finalizeFilesFromContext(ctx context.Context) *finalizeFiles {
	holder, _ := ctx.Value(finalizeFilesKey{}).(*finalizeFiles)
	return holder
}

var errReplyAttachment = errors.New("回复附件未能发送")

// 在收尾时就校验文件。让模型有机会沿用工具结果修正路径，最终投递只用已校验的
// 字节，避免同群另一轮写入同名文件后交付了不同的内容。收尾钩子和取用都在主循环串行执行。
func (r *Runtime) reviewReplyFiles(hooks *agent.RunHooks, event MessageEvent, owner bool, holder *finalizeFiles) {
	next := hooks.BeforeFinish
	hooks.BeforeFinish = func(ctx context.Context, c agent.FinishCandidate) (agent.FinishDecision, error) {
		holder.prepared = preparedFinalizeFiles{}
		if len(c.FinalizeFiles) > 0 {
			prepared, err := r.prepareFinalizeFiles(ctx, event, owner, c.FinalizeFiles)
			if err != nil {
				log.Printf("diana finalize files prepare failed (platform=%s group=%s message=%s): %v", event.Platform, event.GroupID, event.MessageID, err)
				if !c.CanContinue {
					return agent.FinishDecision{}, errReplyAttachment
				}
				var linkErr *finalizeURLError
				if errors.As(err, &linkErr) {
					return agent.FinishDecision{Feedback: "这次文字和文件都没发出：" + linkErr.Error() + "。无法取得时请如实说明，不能声称已发送。"}, nil
				}
				return agent.FinishDecision{Feedback: "附件无法读取或不符合发送要求，这次文字和文件都没发出。核对本会话工具返回的路径和文件类型，MCP 返回的媒体可用对应的 media_id 发送。不要重复已经执行的操作。无法取得附件时请如实说明，不能声称已发送。"}, nil
			}
			holder.prepared = prepared
		}
		if next != nil {
			return next(ctx, c)
		}
		return agent.FinishDecision{}, nil
	}
}

// finalizeURLError 是公网直链取不到或内容不对。原因只涉及模型自己填的地址，可以原样告诉它。
type finalizeURLError struct{ err error }

func (e *finalizeURLError) Error() string { return "url " + e.err.Error() }
func (e *finalizeURLError) Unwrap() error { return e.err }

// finalizeURLFile 下载公网直链，返回文件名和内容。走和 download(url) 同一个挡内网的下载。
func finalizeURLFile(ctx context.Context, item agent.FinalizeFile, maxBytes int64) (string, []byte, error) {
	link, _ := url.Parse(item.URL)
	// 防盗链和失效的图片地址常以 200 返回一张网页，自动模式下不能把它当文件发出去。
	wantsImage := item.As == "photo" || (item.As != "document" && link != nil && isFinalizeAutoPhotoExt(path.Ext(link.Path)))
	payload, err := fetchPublicFile(ctx, item.URL, item.Headers, wantsImage, maxBytes)
	if err != nil {
		return "", nil, &finalizeURLError{fmt.Errorf("%w，换一个直链", err)}
	}
	mediaType := agent.SniffMediaType(payload.data)
	if wantsImage && !strings.HasPrefix(mediaType, "image/") {
		return "", nil, &finalizeURLError{fmt.Errorf("返回的是 %s，不是图片，换一个直链", mediaType)}
	}
	name, err := fileDeliveryName(agent.CorrectFileExtension(workspaceFileName(payload, time.Now()), mediaType))
	if err != nil {
		return "", nil, &finalizeURLError{err}
	}
	return name, payload.data, nil
}

type preparedFinalizePhoto struct {
	name      string
	data      []byte
	mediaType string
}

type preparedFinalizeDoc struct {
	name string
	data []byte
	// path 非空时是宿主机上的原文件：直接交给接入端，不读进内存也不复制，data 为空。
	path string
}

type preparedFinalizeFiles struct {
	photos    []preparedFinalizePhoto
	documents []preparedFinalizeDoc
}

func (p preparedFinalizeFiles) empty() bool {
	return len(p.photos) == 0 && len(p.documents) == 0
}

// offersFileAttachments 报告这个会话的平台能不能上传文件附件。
func offersFileAttachments(event MessageEvent) bool {
	platform := NormalizePlatformID(event.Platform)
	return platform == PlatformTelegram || IsOneBotPlatform(platform)
}

func isFinalizeAutoPhotoExt(ext string) bool {
	switch strings.ToLower(strings.TrimPrefix(ext, ".")) {
	case "jpg", "jpeg", "jfif", "png", "webp", "gif", "bmp":
		return true
	default:
		return false
	}
}

func (r *Runtime) finalizeFileDeliveryPolicy(event MessageEvent, owner bool) (ownerOnly bool, maxBytes int64) {
	// 主人和群友一样，只受平台自己的硬限制；机器人页显式设了「单个文件大小上限」时群友再按它收紧。
	platform := event.Platform
	if r != nil {
		if resolved, err := r.outboundPlatformForEvent(event); err == nil {
			platform = resolved
		}
	}
	maxBytes = outboundFileMaxBytes(platform)
	if r == nil {
		return false, maxBytes
	}
	if _, settings, enabled := r.pluginWithSettingsForEvent(fileDeliveryPluginID, event); enabled {
		ownerOnly = settings.Bool(fileDeliverySettingOwnerOnly, false)
		if limit := settings.Bytes(fileDeliverySettingMaxFileBytes, 0); !owner && limit > 0 && int64(limit) < maxBytes {
			maxBytes = int64(limit)
		}
	}
	return ownerOnly, maxBytes
}

// prepareFinalizeFiles 在任何网络发送前把所有待发文件从工作区读出并完成权限、大小、
// 类型校验与图片/文件分流：避免文字发了一半才因为缺文件或越权报错。
func (r *Runtime) prepareFinalizeFiles(ctx context.Context, event MessageEvent, owner bool, items []agent.FinalizeFile) (preparedFinalizeFiles, error) {
	var prepared preparedFinalizeFiles
	if len(items) == 0 {
		return prepared, nil
	}
	ownerOnly, maxBytes := r.finalizeFileDeliveryPolicy(event, owner)
	if ownerOnly && !owner {
		return prepared, fmt.Errorf("发文件目前只对主人开放")
	}
	store := r.workspaceFiles(event)
	for index, item := range items {
		if sources := item.Sources(); len(sources) > 1 {
			return preparedFinalizeFiles{}, fmt.Errorf("files 第 %d 项同时填了 %s：每项只填 path、message_id、url、content、paths、draft_id 之一；发聊天记录里的原件只填 message_id，不要再填 path", index+1, strings.Join(sources, "、"))
		}
		if item.Content != "" || len(item.Paths) > 0 || item.DraftID != "" || item.As == "markdown" {
			doc, preview, err := r.prepareComposedFile(ctx, event, owner, item, maxBytes)
			if err != nil {
				return preparedFinalizeFiles{}, err
			}
			if preview != nil {
				prepared.photos = append(prepared.photos, *preview)
			}
			prepared.documents = append(prepared.documents, doc)
			continue
		}
		var (
			rawPath string
			name    string
			data    []byte
		)
		if messageID := strings.TrimSpace(item.MessageID); messageID != "" && strings.TrimSpace(item.Path) == "" {
			// 聊天记录里的原件直接发：取法和 download 相同（同一套群隔离），不经工作区。
			rawPath = "message_id=" + messageID
			source, err := r.finalizeFileSourceEvent(ctx, event, owner, item)
			if err != nil {
				return preparedFinalizeFiles{}, fmt.Errorf("%s: %w", rawPath, err)
			}
			payload, err := r.workspaceChatMedia(ctx, source, messageID, item.MediaIndex)
			if err != nil {
				return preparedFinalizeFiles{}, err
			}
			if int64(len(payload.data)) > maxBytes {
				return preparedFinalizeFiles{}, fmt.Errorf("%s 的文件 %d MB，超过发送上限 %d MB", rawPath, len(payload.data)>>20, maxBytes>>20)
			}
			name, err = fileDeliveryName(agent.CorrectFileExtension(workspaceFileName(payload, time.Now()), agent.SniffMediaType(payload.data)))
			if err != nil {
				return preparedFinalizeFiles{}, fmt.Errorf("%s: %w", rawPath, err)
			}
			data = payload.data
		} else if link := strings.TrimSpace(item.URL); link != "" {
			rawPath = "url"
			var err error
			if name, data, err = finalizeURLFile(ctx, item, maxBytes); err != nil {
				return preparedFinalizeFiles{}, err
			}
		} else {
			rawPath = strings.TrimSpace(item.Path)
			if rawPath == "" {
				continue
			}
			resolvedPath, err := store.Resolve(rawPath)
			if err != nil {
				return preparedFinalizeFiles{}, fmt.Errorf("%s: %w", rawPath, err)
			}
			if store.Blocked(resolvedPath) {
				return preparedFinalizeFiles{}, fmt.Errorf("%s 是 Diana 的运行时配置，里面可能有 MCP 或编码代理的访问令牌，不能作为附件发送", resolvedPath)
			}
			name, err = fileDeliveryName(filepath.Base(resolvedPath))
			if err != nil {
				return preparedFinalizeFiles{}, fmt.Errorf("%s: %w", rawPath, err)
			}
			mode := strings.ToLower(strings.TrimSpace(item.As))
			ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
			if mode == "document" || ((mode == "" || mode == "auto") && !isFinalizeAutoPhotoExt(ext)) {
				hostPath, ok, err := localWorkspaceFilePath(r, event, owner, resolvedPath, maxBytes)
				if err != nil {
					return preparedFinalizeFiles{}, fmt.Errorf("%s: %w", rawPath, err)
				}
				if ok {
					prepared.documents = append(prepared.documents, preparedFinalizeDoc{name: name, path: hostPath})
					continue
				}
			}
			data, err = toolFileSource(r, event, owner, map[string]any{"path": resolvedPath}, maxBytes)
			if err != nil {
				return preparedFinalizeFiles{}, fmt.Errorf("%s: %w", rawPath, err)
			}
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
		mediaType := agent.SniffMediaType(data)
		isSVG := mediaType == "image/svg+xml" || ext == "svg"
		mode := strings.ToLower(strings.TrimSpace(item.As))
		if mode == "" {
			mode = "auto"
		}
		switch mode {
		case "document":
			prepared.documents = append(prepared.documents, preparedFinalizeDoc{name: name, data: data})
		case "photo":
			if isSVG {
				if mediaType != "image/svg+xml" {
					return preparedFinalizeFiles{}, fmt.Errorf("%s 扩展名是 .svg，内容却是 %s，不是 SVG 图片", rawPath, mediaType)
				}
				if r == nil || !r.sandboxedBrowserEnabled(event) {
					return preparedFinalizeFiles{}, fmt.Errorf("svg 作为图片发送需要先栅格化成 PNG，但内置网页渲染不可用；请改用 as=\"document\" 发送原始 SVG 文件")
				}
				png, err := r.renderContentPNG(ctx, event, renderFormatSVG, string(data), "")
				if err != nil {
					return preparedFinalizeFiles{}, fmt.Errorf("%s 渲染 SVG 失败：%w", rawPath, err)
				}
				prepared.photos = append(prepared.photos, preparedFinalizePhoto{name: strings.TrimSuffix(name, filepath.Ext(name)) + ".png", data: png, mediaType: "image/png"})
				continue
			}
			if !strings.HasPrefix(mediaType, "image/") {
				return preparedFinalizeFiles{}, fmt.Errorf("%s 的内容是 %s，不是图片；请改用 as=\"document\"", rawPath, mediaType)
			}
			if event.Platform == PlatformTelegram && len(data) > telegramPhotoMaxBytes {
				return preparedFinalizeFiles{}, fmt.Errorf("%s 超过 Telegram 照片 10 MB 上限，请改用 as=\"document\"", rawPath)
			}
			prepared.photos = append(prepared.photos, preparedFinalizePhoto{name: name, data: data, mediaType: mediaType})
		default: // auto
			photoCapable := !isSVG && isFinalizeAutoPhotoExt(ext) && strings.HasPrefix(mediaType, "image/") &&
				(event.Platform != PlatformTelegram || len(data) <= telegramPhotoMaxBytes)
			if photoCapable {
				prepared.photos = append(prepared.photos, preparedFinalizePhoto{name: name, data: data, mediaType: mediaType})
			} else {
				prepared.documents = append(prepared.documents, preparedFinalizeDoc{name: name, data: data})
			}
		}
	}
	return prepared, nil
}

// finalizeFileSourceInput 把 files 项里指向别的会话的参数换成历史工具认的写法。
func finalizeFileSourceInput(item agent.FinalizeFile) map[string]any {
	input := map[string]any{}
	if item.FromGroupID != "" {
		input["group_id"] = item.FromGroupID
	}
	if item.FromProfileID != "" {
		input["profile_id"] = item.FromProfileID
	}
	if item.FromUserID != "" {
		input["private_chat_user_id"] = item.FromUserID
	}
	return input
}

// finalizeFileSourceEvent 定出 message_id 从哪个会话取：没指定就是当前会话；指定了别的
// 会话只有主人能用，取法和读历史附件同一套校验（跨机器人限同一主人）。
func (r *Runtime) finalizeFileSourceEvent(ctx context.Context, event MessageEvent, owner bool, item agent.FinalizeFile) (MessageEvent, error) {
	input := finalizeFileSourceInput(item)
	if len(input) == 0 {
		return event, nil
	}
	scope, _, err := newDianaChatHistoryTool(r, event).mediaScope(ctx, input)
	if err != nil {
		return MessageEvent{}, err
	}
	if (sessionKey(scope) != sessionKey(event) || scope.ProfileID != event.ProfileID) && (!owner || !r.relationshipPolicy(ctx, event).Owner) {
		return MessageEvent{}, fmt.Errorf("只有主人能从别的会话取附件发出")
	}
	return scope, nil
}

// prepareComposedFile 取 content、paths、draft_id 打包成的文件，或把 message_id 指的
// 聊天文本附件转成 .md（as=markdown），按需先渲染一张预览图。预览失败不拦文件。
func (r *Runtime) prepareComposedFile(ctx context.Context, event MessageEvent, owner bool, item agent.FinalizeFile, limit int64) (preparedFinalizeDoc, *preparedFinalizePhoto, error) {
	var settings SettingValues
	if r != nil {
		_, settings, _ = r.pluginWithSettingsForEvent(fileDeliveryPluginID, event)
	}
	source := &fileDeliverySource{runtime: r, event: event, settings: settings, owner: owner}
	fromMessage := item.As == "markdown"
	filename := item.Filename
	label := filename
	if fromMessage {
		if strings.TrimSpace(item.MessageID) == "" {
			return preparedFinalizeDoc{}, nil, fmt.Errorf("as=markdown 要配 message_id，指向带文本附件的消息")
		}
		label = "message_id=" + item.MessageID
		if filename == "" {
			filename = "attachment.md"
		}
	}
	sources := 0
	for _, set := range []bool{item.Path != "", item.Content != "", len(item.Paths) > 0, item.DraftID != "", fromMessage} {
		if set {
			sources++
		}
	}
	if sources > 1 {
		return preparedFinalizeDoc{}, nil, fmt.Errorf("%s：每项 files 只填一个来源（path、message_id、content、paths、draft_id）", firstNonEmpty(label, "files"))
	}
	name, err := fileDeliveryName(filename)
	if err != nil {
		return preparedFinalizeDoc{}, nil, fmt.Errorf("%s：%w", firstNonEmpty(label, "files"), err)
	}
	var data []byte
	if fromMessage {
		if ext := fileDeliveryExt(name); ext != "md" && ext != "markdown" {
			return preparedFinalizeDoc{}, nil, fmt.Errorf("%s：聊天文本附件转出来是 Markdown，filename 请用 .md", label)
		}
		input := map[string]any{"message_id": item.MessageID}
		for key, value := range finalizeFileSourceInput(item) {
			input[key] = value
		}
		if item.MediaIndex > 0 {
			input["file_index"] = float64(item.MediaIndex)
		}
		data, err = source.chatDocument(ctx, input, limit)
	} else {
		input := map[string]any{}
		if item.Content != "" {
			input["content"] = item.Content
		}
		if len(item.Paths) > 0 {
			paths := make([]any, 0, len(item.Paths))
			for _, path := range item.Paths {
				paths = append(paths, path)
			}
			input["paths"] = paths
		}
		if item.DraftID != "" {
			input["draft_id"] = item.DraftID
		}
		if input, err = agent.ResolveTextDraft(ctx, input, false); err == nil {
			data, err = source.source(input, limit)
		}
	}
	if err != nil {
		return preparedFinalizeDoc{}, nil, fmt.Errorf("%s：%w", name, err)
	}
	doc := preparedFinalizeDoc{name: name, data: data}
	preview := item.DraftID == "" && settings.Bool(fileDeliverySettingPreview, true)
	if item.Preview != nil {
		preview = *item.Preview
	}
	if !preview || r == nil {
		return doc, nil, nil
	}
	var png []byte
	status := "skipped: 二进制文件没有预览"
	if fromMessage {
		png, status = source.documentPreviewPNG(ctx, string(data))
	} else if utf8.Valid(data) {
		png, status = source.previewPNG(ctx, name, string(data))
	}
	if len(png) == 0 {
		log.Printf("diana send files preview %s: %s", name, status)
		return doc, nil, nil
	}
	return doc, &preparedFinalizePhoto{name: strings.TrimSuffix(name, filepath.Ext(name)) + "-preview.png", data: png, mediaType: "image/png"}, nil
}

// deliverPreparedFinalizeFiles 按分流结果发送图片（单图或多图合发）与文件附件。
func (r *Runtime) deliverPreparedFinalizeFiles(ctx context.Context, event MessageEvent, prepared preparedFinalizeFiles) error {
	return r.deliverReplyWithFiles(ctx, event, prepared, nil)
}

// 先准备媒体分享地址，成功后再发正文；平台发送失败必须交回外层记录。
func (r *Runtime) deliverReplyWithFiles(ctx context.Context, event MessageEvent, prepared preparedFinalizeFiles, sendText func() error) error {
	var shared []string
	if len(prepared.photos) > 0 {
		imageURLs := make([]string, 0, len(prepared.photos))
		for _, photo := range prepared.photos {
			img, _, err := outgoingLocalImage(event.Platform, photo.data, photo.mediaType)
			if err != nil {
				return fmt.Errorf("%w: %s: %w", errReplyAttachment, photo.name, err)
			}
			imageURLs = append(imageURLs, img)
		}
		var tempPaths []string
		var err error
		shared, tempPaths, err = r.shareAgentImages(ctx, event.Platform, imageURLs)
		if err != nil {
			return fmt.Errorf("%w: %w", errReplyAttachment, err)
		}
		defer func() {
			for _, p := range tempPaths {
				cleanupLocalMediaFile(p)
			}
		}()
	}
	if sendText != nil {
		if err := sendText(); err != nil {
			return err
		}
	}
	if len(shared) > 0 {
		if err := r.sendOutgoing(ctx, event, routeOutgoingToEvent(event, OutgoingMessage{
			ImageURLs:  shared,
			ImageAlbum: len(shared) > 1,
		})); err != nil {
			return fmt.Errorf("%w: %w", errReplyAttachment, err)
		}
	}
	for _, doc := range prepared.documents {
		send := func() error { return r.sendFileAttachment(ctx, event, doc.name, doc.data) }
		if doc.path != "" {
			send = func() error { return r.sendFileAttachmentPath(ctx, event, doc.path, doc.name) }
		}
		if err := send(); err != nil {
			return fmt.Errorf("%w: %s: %w", errReplyAttachment, doc.name, err)
		}
	}
	return nil
}
