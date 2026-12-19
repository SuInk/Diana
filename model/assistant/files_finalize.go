// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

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

type preparedFinalizePhoto struct {
	name      string
	data      []byte
	mediaType string
}

type preparedFinalizeDoc struct {
	name string
	data []byte
}

type preparedFinalizeFiles struct {
	photos    []preparedFinalizePhoto
	documents []preparedFinalizeDoc
}

func (p preparedFinalizeFiles) empty() bool {
	return len(p.photos) == 0 && len(p.documents) == 0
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
	if owner {
		platform := event.Platform
		if r != nil {
			if resolved, err := r.outboundPlatformForEvent(event); err == nil {
				platform = resolved
			}
		}
		maxBytes = outboundFileMaxBytes(platform)
	} else {
		maxBytes = defaultFileDeliveryMaxSize
	}
	if r == nil {
		return false, maxBytes
	}
	if _, settings, enabled := r.pluginWithSettingsForEvent(fileDeliveryPluginID, event); enabled {
		ownerOnly = settings.Bool(fileDeliverySettingOwnerOnly, false)
		if !owner {
			maxBytes = settings.Bytes(fileDeliverySettingMaxFileBytes, defaultFileDeliveryMaxSize)
		}
	}
	if maxBytes <= 0 {
		maxBytes = defaultFileDeliveryMaxSize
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
	for _, item := range items {
		var (
			rawPath string
			name    string
			data    []byte
		)
		if messageID := strings.TrimSpace(item.MessageID); messageID != "" && strings.TrimSpace(item.Path) == "" {
			// 聊天记录里的原件直接发：取法和 download 相同（同一套群隔离），不经工作区。
			rawPath = "message_id=" + messageID
			payload, err := r.workspaceChatMedia(ctx, event, messageID, item.MediaIndex)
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
			data, err = toolFileSource(r, event, owner, map[string]any{"path": resolvedPath}, maxBytes)
			if err != nil {
				return preparedFinalizeFiles{}, fmt.Errorf("%s: %w", rawPath, err)
			}
		}
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
		if _, blocked := fileDeliveryBlockedExts[ext]; blocked {
			return preparedFinalizeFiles{}, fmt.Errorf("不发送 .%s 这类可执行或安装文件", ext)
		}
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
		if err := r.sendFileAttachment(ctx, event, doc.name, doc.data); err != nil {
			return fmt.Errorf("%w: %s: %w", errReplyAttachment, doc.name, err)
		}
	}
	return nil
}
