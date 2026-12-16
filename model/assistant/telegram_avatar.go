package assistant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

type MemberAvatarChannel interface {
	MemberAvatar(context.Context, string) (GroupAvatar, error)
}

// MemberAvatarForProfile 找到指定机器人对应的通道，取一个账号的头像。
// Telegram 的文件下载地址带 Bot Token，WebUI 只能通过运行时拿到图片字节，
// 不能把上游地址直接交给浏览器。
func (r *Runtime) MemberAvatarForProfile(ctx context.Context, profileID, userID string) (GroupAvatar, bool) {
	if provider, ok := channelFor[MemberAvatarChannel](r, profileID); ok {
		if avatar, err := provider.MemberAvatar(ctx, userID); err == nil && validAvatar(avatar) {
			return avatar, true
		}
	}
	return r.pausedProfileSelfAvatar(ctx, profileID, userID)
}

func validAvatar(avatar GroupAvatar) bool {
	return len(avatar.Data) > 0 && strings.HasPrefix(avatar.ContentType, "image/")
}

// selfAvatarChannel 是不用建连接、只凭凭据就能取机器人自己头像的通道。
type selfAvatarChannel interface {
	selfAvatar(context.Context) (GroupAvatar, error)
}

// pausedProfileSelfAvatar 给暂停的机器人取它自己的头像。暂停的机器人不在运行中的
// 通道里，QQ 官方和 Telegram 的机器人头像又只能凭凭据调平台接口取，没有固定地址；
// 进程重启后内存里的头像缓存也没了，机器人列表里它就一直空着。这里按配置临时造一个
// 通道对象，不 Start、不建连接，只调一次取头像的接口。只取机器人自己的账号：
// 暂停的机器人不替别人查东西。
func (r *Runtime) pausedProfileSelfAvatar(ctx context.Context, profileID, userID string) (GroupAvatar, bool) {
	if r == nil {
		return GroupAvatar{}, false
	}
	r.mu.RLock()
	profile, ok := r.lookupProfileLocked(profileID)
	r.mu.RUnlock()
	userID = strings.TrimSpace(userID)
	if !ok || profile.Enabled || userID == "" || userID != strings.TrimSpace(profile.BotAccount) {
		return GroupAvatar{}, false
	}
	switch NormalizePlatformID(profile.Platform) {
	case PlatformQQOfficial, PlatformTelegram:
	default:
		return GroupAvatar{}, false
	}
	var (
		avatar GroupAvatar
		err    error
	)
	switch channel := NewChannelForConfig(profile.WithDefaults()).(type) {
	case selfAvatarChannel:
		avatar, err = channel.selfAvatar(ctx)
	case MemberAvatarChannel:
		avatar, err = channel.MemberAvatar(ctx, userID)
	default:
		return GroupAvatar{}, false
	}
	if err != nil || !validAvatar(avatar) {
		return GroupAvatar{}, false
	}
	return avatar, true
}

func (c *TelegramChannel) MemberAvatar(ctx context.Context, userID string) (GroupAvatar, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(userID), 10, 64)
	if err != nil || id <= 0 {
		return GroupAvatar{}, fmt.Errorf("telegram: valid user_id is required")
	}
	// getUserProfilePhotos 的第一张不一定是当前头像：用户把旧照片设回主头像时，
	// 列表顺序不变（线上实测当前头像排在第 3 张）。getChat 的 photo 才是别人看到的那张，
	// 先用它；拿不到（比如服务端不给这个用户的 getChat）再退回列表。
	if body, err := c.currentUserPhoto(ctx, id); err == nil {
		return body, nil
	}
	raw, err := c.callRaw(ctx, "getUserProfilePhotos", map[string]any{"user_id": id, "limit": 1})
	if err != nil {
		return GroupAvatar{}, err
	}
	var photos struct {
		Photos [][]telegramPhoto `json:"photos"`
	}
	if err := json.Unmarshal(raw, &photos); err != nil {
		return GroupAvatar{}, err
	}
	if len(photos.Photos) == 0 || len(photos.Photos[0]) == 0 {
		return GroupAvatar{}, fmt.Errorf("telegram: no accessible profile photo")
	}
	photo := photos.Photos[0][0]
	for _, candidate := range photos.Photos[0][1:] {
		if candidate.Width*candidate.Height > photo.Width*photo.Height || candidate.Width*candidate.Height == photo.Width*photo.Height && candidate.FileSize >= photo.FileSize {
			photo = candidate
		}
	}
	body, _, err := c.downloadFileByID(ctx, photo.FileID, telegramGroupAvatarMaxBytes)
	if err != nil {
		return GroupAvatar{}, err
	}
	mime := http.DetectContentType(body)
	if !strings.HasPrefix(mime, "image/") {
		return GroupAvatar{}, fmt.Errorf("telegram: profile photo is not an image")
	}
	return GroupAvatar{Data: body, ContentType: mime}, nil
}

func (r *Runtime) avatarSourceURL(ctx context.Context, event MessageEvent, id string, group bool) string {
	ctx = withDirectoryEvent(ctx, event)
	if r.currentPlatform(event) == PlatformOneBotV11 {
		if group {
			return OneBotGroupAvatarURL(id)
		}
		return OneBotMemberAvatarURL(id)
	}
	if !group && r.currentPlatform(event) == PlatformQQOfficial {
		// 成员头像按 openid 拼；机器人自己的 ID 不是 openid 拼不出来，交给通道走 /users/@me。
		if url := r.qqOfficialMemberAvatarURL(event, id); url != "" {
			return url
		}
		// 配置里的机器人账号可能填的是别的写法，通道只认 AppID 和网关给的 ID。
		if id == r.avatarBotID(event) {
			id = firstNonEmpty(r.profileConfig(r.eventProfileID(event)).QQAppID, id)
		}
	}
	var avatar GroupAvatar
	var err error
	if group {
		provider, ok := eventChannelFor[GroupAvatarChannel](r, event)
		if !ok {
			return ""
		}
		avatar, err = provider.GroupAvatar(ctx, id)
	} else {
		provider, ok := eventChannelFor[MemberAvatarChannel](r, event)
		if !ok {
			return ""
		}
		avatar, err = provider.MemberAvatar(ctx, id)
	}
	if err != nil || len(avatar.Data) == 0 || !strings.HasPrefix(avatar.ContentType, "image/") {
		return ""
	}
	// Credential-bearing Telegram URLs never leave the channel. Image providers
	// receive image bytes, not a URL containing the bot token.
	return "data:" + avatar.ContentType + ";base64," + base64.StdEncoding.EncodeToString(avatar.Data)
}

// qqOfficialMemberAvatarURL 按事件所属机器人的 AppID 拼 QQ 官方机器人的成员头像。
func (r *Runtime) qqOfficialMemberAvatarURL(event MessageEvent, openID string) string {
	return QQOfficialMemberAvatarURL(r.profileConfig(r.eventProfileID(event)).QQAppID, openID)
}

// currentUserPhoto 按 getChat 给的当前头像下载大图。
func (c *TelegramChannel) currentUserPhoto(ctx context.Context, id int64) (GroupAvatar, error) {
	data, err := c.CallAPI(ctx, "getChat", map[string]any{"chat_id": id})
	if err != nil {
		return GroupAvatar{}, err
	}
	fields := data
	if nested, ok := data["result"].(map[string]any); ok {
		fields = nested
	}
	photo, _ := fields["photo"].(map[string]any)
	fileID := strings.TrimSpace(stringFromAny(photo["big_file_id"]))
	if fileID == "" {
		return GroupAvatar{}, fmt.Errorf("telegram: user has no current photo")
	}
	body, _, err := c.downloadFileByID(ctx, fileID, telegramGroupAvatarMaxBytes)
	if err != nil {
		return GroupAvatar{}, err
	}
	mime := http.DetectContentType(body)
	if !strings.HasPrefix(mime, "image/") {
		return GroupAvatar{}, fmt.Errorf("telegram: profile photo is not an image")
	}
	return GroupAvatar{Data: body, ContentType: mime}, nil
}
