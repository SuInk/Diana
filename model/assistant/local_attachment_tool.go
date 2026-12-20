package assistant

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"

	"github.com/SuInk/diana/model/agent"
)

// noSizeLimit 见 agent.NoSizeLimit：文件大小不设上限。
const noSizeLimit = agent.NoSizeLimit

// localAttachmentMaxBytes、oneBotFileMaxBytes 是发本地文件时程序自己的上限：不设。
const localAttachmentMaxBytes = agent.NoSizeLimit

const oneBotFileMaxBytes = agent.NoSizeLimit

// outboundFileMaxBytes 是往这个平台发一个本地文件的上限：只按平台自己的硬限制走
// （Telegram Bot API 50 MB、QQ 官方 100 MB，超了对方直接拒收），其余不设上限。
func outboundFileMaxBytes(platform string) int64 {
	switch NormalizePlatformID(platform) {
	case PlatformTelegram:
		return telegramMaxUploadBytes
	case PlatformQQOfficial:
		return qqMaxFileBytes
	}
	if IsOneBotPlatform(platform) {
		return oneBotFileMaxBytes
	}
	return localAttachmentMaxBytes
}

// telegramPhotoMaxBytes / telegramPhotoMaxDimensionSum / telegramPhotoMaxAspect 是
// Bot API sendPhoto 对照片的限制：最大 10MB，宽高之和不超过 10000，长宽比不超过 20。
// 超了 Telegram 直接拒收，这时才退回给模型用的那份缩放版。
const (
	telegramPhotoMaxBytes        = 10 << 20
	telegramPhotoMaxDimensionSum = 10000
	telegramPhotoMaxAspect       = 20
)

// outgoingLocalImage 决定发哪一份字节：默认发原文件。只有原图超出平台的照片限制时才退回缩放版，
// 第二个返回值说明发的是不是原图。
func outgoingLocalImage(platform string, data []byte, mediaType string) (string, bool, error) {
	if localImageFitsPlatform(platform, data) {
		return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data), true, nil
	}
	images, err := normalizeLLMImageParts(data, mediaType)
	if err != nil {
		return "", false, err
	}
	return images[0], false, nil
}

// localImageFitsPlatform 按平台的照片限制判断原图能不能直接发。OneBot（QQ）这边没有
// 比读文件时的上限更严的公开限制，原图照发。
func localImageFitsPlatform(platform string, data []byte) bool {
	if NormalizePlatformID(platform) != PlatformTelegram {
		return true
	}
	if len(data) > telegramPhotoMaxBytes {
		return false
	}
	width, height, ok := agent.ImageDimensions(data)
	if !ok {
		// 解不出尺寸的格式（HEIC、AVIF）Telegram 也未必认，交给缩放那条路去判断。
		return false
	}
	long, short := max(width, height), min(width, height)
	return width+height <= telegramPhotoMaxDimensionSum && long <= short*telegramPhotoMaxAspect
}

// sendFileAttachment 把内存里的数据作为原文件附件发到当前会话。先写成私有
// 临时快照再上传，发送过程中数据不会再被外部改动。
// sendFileAttachmentPath 直接按宿主机原路径发文件，不读进内存、不复制临时快照。
func (r *Runtime) sendFileAttachmentPath(ctx context.Context, event MessageEvent, path, name string) error {
	platform, err := r.outboundPlatformForEvent(event)
	if err != nil {
		return err
	}
	event.Platform = platform
	if platform != PlatformTelegram && platform != PlatformQQOfficial && !IsOneBotPlatform(platform) {
		return fmt.Errorf("file attachment sending is unavailable for this platform")
	}
	return r.sendLocalFile(ctx, event, path, name)
}

func (r *Runtime) sendFileAttachment(ctx context.Context, event MessageEvent, name string, data []byte) error {
	platform, err := r.outboundPlatformForEvent(event)
	if err != nil {
		return err
	}
	event.Platform = platform
	if platform != PlatformTelegram && platform != PlatformQQOfficial && !IsOneBotPlatform(platform) {
		return fmt.Errorf("file attachment sending is unavailable for this platform")
	}
	dir, err := os.MkdirTemp("", "diana-attachment-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	snapshot := filepath.Join(dir, name)
	if err = os.WriteFile(snapshot, data, 0600); err != nil {
		return err
	}
	return r.sendLocalFile(ctx, event, snapshot, name)
}
