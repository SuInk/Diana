// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/applog"
	"github.com/SuInk/diana/model/llm"
)

// 跨会话发送：把这一轮的内容送进另一条会话，而不是发在当前这条里。
//
// 在这之前，一轮回复只能发回它自己的会话——群里有人说「私聊发给我」，机器人只能
// 回一句「等会儿你来私聊敲我一下」，把本该现在做完的事推给对方再来一次。要发的
// 内容此刻已经在手里，缺的只是一个出口。
//
// 出口开在工具上而不是回复通道上：另一条会话有自己的准入、屏蔽和开关，谁能收到
// 必须当场判定，不能由模型在正文里自己决定。写死在这里的约束——
//
//  1. 目的地不能是当前这条会话。这一条让工具没法被拿来代替正常回复：想对眼前的人
//     说话就写正文，这个工具只通向别处。
//  2. 私聊默认只能发给当前说话的人。群里的第三个人没有开口，凭一句「顺便告诉他」
//     就收到机器人的私信，那是骚扰不是服务。
//  3. 指定别人、以及往某个群里发，都只有主人能要求。
//  4. 目的地本来就不该收到消息时不发：私聊准入挡住的人、群准入或群开关关掉的群、
//     屏蔽名单里的人，都不该因为换了条通道就绕过去。
//  5. 同一个目标不连着发、同一个来源会话十分钟内有总量上限。模型的工具循环失败
//     重试时，代价是对方那边多出一串重复的小作文。
const (
	dianaCrossSessionToolName = "cross_session_message"
	// crossSessionMaxRunes 是单条正文的上限。这个工具的典型用途就是「当前会话里
	// 放不下的长篇」，所以给得比提醒正文宽，但仍要有个头：再长的内容该发文件。
	crossSessionMaxRunes = 4000
	// crossSessionTargetCooldown 是同一个目标两条之间的最小间隔。它挡的不是人的
	// 正常追问（追问会先经过一轮完整对话，早就过了这点时间），而是模型在同一轮里
	// 把同一条内容连发两遍。
	crossSessionTargetCooldown = 15 * time.Second
	// 普通成员在 crossSessionWindow 内同一个来源会话最多发 crossSessionLimit 条。
	crossSessionWindow = 10 * time.Minute
	crossSessionLimit  = 5
	// crossSessionMaxForwards 是一次最多原样转发几条已有消息。「把刚才那几条转过去」
	// 很少超过这个数，再多就该用合并转发。
	crossSessionMaxForwards = 5
)

var errCrossSessionRateLimited = fmt.Errorf("刚给这个目标发过，或者这个会话最近发得太多了，这条先不发")

// crossSessionTarget 是一次投递的目的地：要么某个人的私聊，要么某个群。
type crossSessionTarget struct {
	// event 是按目的地造出来的投递事件。
	event MessageEvent
	// key 用于限流分桶，也用于日志里指认目的地。
	key string
	// label 是报给模型和日志看的人话。
	label string
}

// dianaCrossSessionTool 把当前这轮想说的话发进另一条会话。
type dianaCrossSessionTool struct {
	runtime *Runtime
	event   MessageEvent
	owner   bool
}

func newDianaCrossSessionTool(runtime *Runtime, event MessageEvent, owner bool) *dianaCrossSessionTool {
	return &dianaCrossSessionTool{runtime: runtime, event: event, owner: owner}
}

func (t *dianaCrossSessionTool) Name() string { return dianaCrossSessionToolName }

func (t *dianaCrossSessionTool) CatalogDescription() string {
	return "把内容、原消息或附件发到另一条会话（私聊发给当前说话人；主人可指定他人或群）"
}

func (t *dianaCrossSessionTool) Description() string {
	// 发完怎么交代、pending（未加好友、内容已存）时怎么说，都由 Run 的结果
	// Message 现场给出，这里不重复。
	base := "把内容发到另一条会话，最常见是主动私聊：有人说私聊发我、别发群里，或只关乎一个人的长篇。" +
		"被要求就当场发完，别回一句等你来私聊推回去；对方没要求、只是想避人耳目或已说过的话不要发。不能发回当前会话。"
	if t.owner {
		base += "主人可指定 user_id 或 group_id，默认发给当前说话人的私聊；带 profile_id 发到名下另一台机器人（别的平台）的群或私聊。"
	} else {
		base += "只能发给当前说话的人（本条消息发送者），未填 user_id 即发给当前说话人，绝不能用来联系记忆或其他群里的其他人。"
	}
	base += "要把已有的消息（别人的或你自己的，含链接、图片）转过去时填 message_ids，原消息会原样发出，" +
		"不要自己把正文复述或改写进 message；当前消息引用的那条可以直接用它的 ID。只转原消息时 message 留空。"
	base += "要转发图片、视频、语音、文件时填 forward_media=true，当前消息和它引用的那条里的附件会一并发过去；只转附件时 message 可留空。"
	return base + "被拒绝就照实说，不要换工具绕过。"
}

func (t *dianaCrossSessionTool) InputSchema() map[string]any {
	properties := map[string]any{
		"message":       toolStringParam("完整正文，≤" + itoa(crossSessionMaxRunes) + " 字，勿写见私聊占位；分条用 <diana-message/>；只转附件时可留空"),
		"forward_media": toolBoolParam("把当前消息和它引用的消息里的图片、视频、语音、文件一并发过去"),
		"message_ids": toolStringArrayParam("要原样转发的消息 ID，按发送顺序，≤" + itoa(crossSessionMaxForwards) +
			" 条；只能是当前会话里的消息，从上下文逐字复制，勿猜。填了这里就不要再把原文写进 message；带 profile_id 发到别的机器人时只带过去这些消息里的附件，文字写进 message"),
	}
	if t.owner {
		properties["user_id"] = toolStringParam("私聊目标账号，取自 @ 或成员查询，勿按昵称猜；与 group_id 二选一")
		properties["group_id"] = toolStringParam("目标群 ID，须是机器人在的其他群；与 user_id 二选一")
		properties["profile_id"] = toolStringParam("发到你名下另一台机器人（别的平台）的群或私聊：机器人 ID 取自 search 的 chat（operation=sessions）；默认当前机器人")
	} else {
		properties["user_id"] = toolStringParam("私聊目标账号，默认当前说话人；非主人只能填当前说话人或留空，禁止把给别人的话留空发给当前说话人")
	}
	return toolObjectSchema(nil, properties)
}

// SendTargetParams 是并进 send 定义的目标参数：send 带了其中的 group_id、user_id 或
// profile_id 就交给这个工具发到那条会话。对谁都是同一份（权限在 Run 里判），免得
// send 的定义按发言者分叉。
func (t *dianaCrossSessionTool) SendTargetParams() map[string]any {
	return map[string]any{
		"user_id":    toolStringParam("发到某人的私聊：有人要求私聊发他、别发群里时填他的账号（非主人只能填当前说话人）；主人可填任何人。取自 @ 或成员查询，勿按昵称猜"),
		"group_id":   toolStringParam("仅主人：发到机器人在的另一个群，与 user_id 二选一"),
		"profile_id": toolStringParam("仅主人：发到名下另一台机器人（别的平台）的群或私聊，配合 group_id 或 user_id；机器人 ID 取自 search 的 chat（operation=sessions）"),
		"message_ids": toolStringArrayParam("仅带目标时用：要原样转过去的当前会话消息 ID（≤" + itoa(crossSessionMaxForwards) +
			" 条，从上下文逐字复制）；发到别的机器人时只带过去其中的附件。只转附件用 files 的 message_id"),
	}
}

// fromSendInput 把 send 的写法（messages 数组、files 列表）换成这里的 message 和附件。
// files 按 send 收尾时同一套规则从当前会话取（工作区路径或消息里的原件），存成本机
// 文件后随正文发过去：私聊没加好友时内容会存下来晚点再发，所以不能用发完就删的临时文件。
func (t *dianaCrossSessionTool) fromSendInput(ctx context.Context, input map[string]any) (map[string]any, crossSessionMedia, error) {
	var media crossSessionMedia
	if _, ok := input["messages"]; !ok && input["files"] == nil {
		return input, media, nil
	}
	out := make(map[string]any, len(input))
	for key, value := range input {
		out[key] = value
	}
	if strings.TrimSpace(configToolString(out, "message")) == "" {
		if parts := agent.SendMessages(llm.ToolCall{Name: agent.FinalizeToolName, Arguments: out}); len(parts) > 0 {
			out["message"] = strings.Join(parts, "<diana-message/>")
		}
	}
	items := agent.FinalizeFilesFromInput(out)
	delete(out, "files")
	if len(items) == 0 {
		return out, media, nil
	}
	prepared, err := t.runtime.prepareFinalizeFiles(ctx, t.event, t.owner, items)
	if err != nil {
		return nil, media, fmt.Errorf("files：%w", err)
	}
	for _, photo := range prepared.photos {
		path, _, err := t.runtime.cacheAgentImage(photo.data, photo.mediaType, filepath.Ext(photo.name))
		if err != nil {
			return nil, media, fmt.Errorf("files：缓存 %s 失败：%w", photo.name, err)
		}
		media.images = append(media.images, path)
	}
	for _, doc := range prepared.documents {
		if doc.path != "" {
			media.files = append(media.files, MessageSegment{Type: "file", Data: map[string]string{"file": doc.path, "name": doc.name}})
			continue
		}
		dir, err := os.MkdirTemp("", "diana-cross-file-*")
		if err != nil {
			return nil, media, err
		}
		path := filepath.Join(dir, doc.name)
		if err := os.WriteFile(path, doc.data, 0o600); err != nil {
			return nil, media, err
		}
		media.files = append(media.files, MessageSegment{Type: "file", Data: map[string]string{"file": path, "name": doc.name}})
	}
	return out, media, nil
}

type dianaCrossSessionResult struct {
	OK bool `json:"ok"`
	// Delivered 区分「已经送到」和「存下了等加好友」。模型必须据此说不同的话，
	// 所以不能把两种情况都压成 ok:true 了事。
	Delivered bool   `json:"delivered"`
	Pending   bool   `json:"pending,omitempty"`
	Target    string `json:"target"`
	Runes     int    `json:"runes"`
	Media     int    `json:"media,omitempty"`
	// Forwarded 是原样转发出去的已有消息条数，Replayed 是其中接入端转不了、
	// 改成照原文重发的条数。
	Forwarded int    `json:"forwarded,omitempty"`
	Replayed  int    `json:"replayed,omitempty"`
	Message   string `json:"message"`
}

// crossSessionOutcome 描述一次投递的去向。
type crossSessionOutcome struct {
	// Pending 为真表示没能当场发出，内容已经存下，等加上好友再自动发。
	Pending bool
	// Note 是给模型看的补充说明，直接进工具结果。
	Note string
	// Replayed 是没能原生转发、改成照原文重发的已有消息条数。
	Replayed int
}

func (t *dianaCrossSessionTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("跨会话发送：运行时不可用")
	}
	input, files, err := t.fromSendInput(ctx, input)
	if err != nil {
		return "", err
	}
	if profileID := strings.TrimSpace(configToolString(input, "profile_id")); profileID != "" && profileID != strings.TrimSpace(t.event.ProfileID) {
		return t.sendToOwnedBot(ctx, profileID, input, files)
	}
	forwards, err := t.runtime.crossSessionForwardsFromInput(ctx, t.event, input)
	if err != nil {
		return "", err
	}
	message, media, err := crossSessionSendInputAllowEmpty(input, crossSessionEventWithoutForwarded(t.event, forwards), false, len(forwards) > 0 || !files.empty())
	if err != nil {
		return "", err
	}
	media = files.merge(media)
	target, err := t.resolveTarget(ctx, input)
	if err != nil {
		return "", err
	}
	payload := crossSessionPayload{message: message, media: media, forwards: forwards}
	outcome, err := t.runtime.sendCrossSessionMessage(ctx, t.event, target, payload)
	if err != nil {
		return "", err
	}
	// 送出去的撤不回来，存下的会自己发出去：两种都得让这一轮回复活着到达。标记
	// 之后它不会再被后续消息打断丢弃——那边收到了东西这边却没交代固然糟，存了
	// 一条等好友却没人告诉对方去加好友更糟：那条话就一直躺到过期。
	markExternalSideEffect(ctx)
	result := dianaCrossSessionResult{
		OK:        true,
		Delivered: !outcome.Pending,
		Pending:   outcome.Pending,
		Target:    target.label,
		Runes:     len([]rune(message)),
		Media:     media.count(),
		Forwarded: len(forwards),
		Replayed:  outcome.Replayed,
		Message: "已经发到" + target.label + "了。在当前会话里只说一句交代，" +
			"不要把正文复述出来，也不要向同一目标重复发送；用户要求多个目标时继续处理尚未发送的目标。",
	}
	if outcome.Replayed > 0 {
		result.Message = "已经发到" + target.label + "了。其中 " + itoa(outcome.Replayed) + " 条接入端没法原生转发，" +
			"改成了照原文重发（文字和附件都是原样的，但表情、回复引用这类可能丢了）。" +
			"在当前会话里只说一句交代，如实提一下这点，不要把正文复述出来，也不要向同一目标重复发送；用户要求多个目标时继续处理尚未发送的目标。"
	}
	if outcome.Pending {
		result.Message = outcome.Note
	}
	body, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// resolveTarget 决定这条消息发去哪，并挡掉不该收到它的目的地。
func (t *dianaCrossSessionTool) resolveTarget(ctx context.Context, input map[string]any) (crossSessionTarget, error) {
	owner := t.runtime.relationshipPolicy(ctx, t.event).Owner
	groupID := strings.TrimSpace(configToolString(input, "group_id"))
	userID := strings.TrimSpace(configToolString(input, "user_id"))
	if groupID != "" && userID != "" {
		return crossSessionTarget{}, fmt.Errorf("user_id 和 group_id 只能填一个：要么发给某个人，要么发到某个群")
	}
	if groupID != "" {
		if !owner {
			return crossSessionTarget{}, fmt.Errorf("往群里发消息只有主人能要求")
		}
		return t.resolveGroupTarget(groupID)
	}
	if userID != "" && userID != strings.TrimSpace(t.event.UserID) && !owner {
		return crossSessionTarget{}, fmt.Errorf("只能发给当前说话的人；指定别人只有主人能要求")
	}
	return t.resolveUserTarget(ctx, userID)
}

func (t *dianaCrossSessionTool) resolveUserTarget(ctx context.Context, userID string) (crossSessionTarget, error) {
	speaker := strings.TrimSpace(t.event.UserID)
	target := firstNonEmpty(userID, speaker)
	if target == "" {
		return crossSessionTarget{}, fmt.Errorf("跨会话发送：不知道该发给谁")
	}
	if err := validatePlatformTargetID(target); err != nil {
		return crossSessionTarget{}, err
	}
	cfg := t.runtime.effectiveConfigForEvent(t.event)
	if selfID := firstNonEmpty(strings.TrimSpace(t.event.SelfID), strings.TrimSpace(cfg.BotAccount)); selfID != "" && target == selfID {
		return crossSessionTarget{}, fmt.Errorf("不能给机器人自己发消息")
	}
	// 已经在和这个人私聊还调这个工具，就是把本该直接说的话绕一圈送回同一个窗口。
	if t.event.Kind == EventKindPrivate && target == speaker {
		return crossSessionTarget{}, fmt.Errorf("你正在和对方私聊，直接把话说出来就行，不用这个工具")
	}
	event := crossSessionPrivateEvent(t.event, target, time.Now())
	if !privateAdmissionAllowsConfig(t.runtime.effectiveConfigForEvent(event), event) {
		return crossSessionTarget{}, fmt.Errorf("这台机器人的私聊准入没放行这个人，不能给他发私聊")
	}
	label := "对方的私聊"
	if target != speaker {
		label = "账号 " + target + " 的私聊"
	}
	return crossSessionTarget{event: event, key: "private|" + target, label: label}, nil
}

func (t *dianaCrossSessionTool) resolveGroupTarget(groupID string) (crossSessionTarget, error) {
	if err := validatePlatformTargetID(groupID); err != nil {
		return crossSessionTarget{}, fmt.Errorf("目标群必须是群 ID，不能使用群名")
	}
	if t.event.Kind == EventKindGroup && groupID == strings.TrimSpace(t.event.GroupID) {
		return crossSessionTarget{}, fmt.Errorf("这就是当前这个群，直接把话说出来就行，不用这个工具")
	}
	event := crossSessionGroupEvent(t.event, groupID, time.Now())
	cfg := t.runtime.effectiveConfigForEvent(event)
	// 准入名单和群开关是「这台机器人在这个群里不出声」的意思，不该因为主人换了条
	// 通道就绕过去——真要在那个群说话，先把群打开。
	if !t.runtime.admitsGroupScope(cfg, event) {
		return crossSessionTarget{}, fmt.Errorf("群 %s 没有准入或已被关掉，先在控制台打开再发", groupID)
	}
	if missing, verified := t.runtime.groupMissingFromOneBot(event); verified && missing {
		return crossSessionTarget{}, fmt.Errorf("机器人不在群 %s 里", groupID)
	}
	return crossSessionTarget{event: event, key: "group|" + groupID, label: "群 " + groupID}, nil
}

// crossSessionPrivateEvent 按目标账号造一条私聊事件。它只描述「发到哪」，不带当前
// 这轮的消息体——带过去会让引用、@ 和媒体索引指向另一条会话里的消息。
func crossSessionPrivateEvent(source MessageEvent, target string, now time.Time) MessageEvent {
	return MessageEvent{
		Kind:             EventKindPrivate,
		Platform:         source.Platform,
		PlatformScope:    source.PlatformScope,
		ProfileID:        source.ProfileID,
		ContextNamespace: source.ContextNamespace,
		SelfID:           source.SelfID,
		SelfUsername:     source.SelfUsername,
		UserID:           target,
		Time:             now.Unix(),
	}
}

// crossSessionGroupEvent 按目标群造一条群聊事件。
func crossSessionGroupEvent(source MessageEvent, groupID string, now time.Time) MessageEvent {
	return MessageEvent{
		Kind:             EventKindGroup,
		Platform:         source.Platform,
		PlatformScope:    source.PlatformScope,
		GuildID:          source.GuildID,
		ProfileID:        source.ProfileID,
		ContextNamespace: source.ContextNamespace,
		SelfID:           source.SelfID,
		SelfUsername:     source.SelfUsername,
		GroupID:          groupID,
		Time:             now.Unix(),
	}
}

// sendCrossSessionMessage 把 message 投递到 target 那条会话。
//
// 私聊有三条路，按「对方是不是好友」分：是好友就普通私聊；不是好友就借共同群走
// 临时会话；临时会话也走不通时把内容存下来，等加上好友再自动发（见
// pending_direct_message.go）。发群没有这些分支。
// crossSessionMedia 是要随正文一起转过去的附件。来源是当前消息和它引用的那条：
// 「把这张图发到群里」时图要么就在这条里，要么在被引用的那条里。合并转发展开出的
// 媒体在入站时已经补进了消息段，这里一并带上。
type crossSessionMedia struct {
	images, videos, audios []string
	files                  []MessageSegment
}

// crossSessionSendInput 读出正文和要转发的附件，两个发送工具共用同一套校验。
// portable 为真时目的地在另一个平台，只留链接和本机文件：Telegram 的 file_id
// 这类平台内部引用换了平台就认不出来。
func crossSessionSendInput(input map[string]any, event MessageEvent, portable bool) (string, crossSessionMedia, error) {
	return crossSessionSendInputAllowEmpty(input, event, portable, false)
}

// crossSessionSendInputAllowEmpty 在 allowEmpty 为真时放行空正文：这一次还有
// 要原样转发的已有消息，正文和附件都可以不填。
func crossSessionSendInputAllowEmpty(input map[string]any, event MessageEvent, portable, allowEmpty bool) (string, crossSessionMedia, error) {
	message := strings.TrimSpace(configToolString(input, "message"))
	var media crossSessionMedia
	if toolInputBool(input, "forward_media") {
		media = crossSessionMediaFromEvent(event, portable)
		if media.empty() && message == "" && !allowEmpty {
			return "", media, fmt.Errorf("当前消息和它引用的消息里都没有能转发的图片、视频、语音或文件")
		}
	}
	if message == "" && media.empty() && !allowEmpty {
		return "", media, fmt.Errorf("message 不能为空：要发什么，在这里写完整")
	}
	if count := len([]rune(message)); count > crossSessionMaxRunes {
		return "", media, fmt.Errorf("正文 %d 个字符，超过上限 %d，自己先精简或分几次发", count, crossSessionMaxRunes)
	}
	return message, media, nil
}

func crossSessionMediaFromEvent(event MessageEvent, portable bool) crossSessionMedia {
	segments := append([]MessageSegment(nil), event.Segments...)
	if event.Quoted != nil {
		segments = append(segments, event.Quoted.Segments...)
	}
	return crossSessionMediaFromSegments(segments, portable)
}

func crossSessionMediaFromSegments(segments []MessageSegment, portable bool) crossSessionMedia {
	_, images, videos, audios, files := nativeRecallMessageParts(OutgoingMessage{Segments: segments})
	media := crossSessionMedia{images: images, videos: videos, audios: audios, files: files}
	for _, file := range media.files {
		source := file.Data["file"]
		if portableMediaSource(source) && source != file.Data["file_id"] && source != file.Data["fileId"] && source != file.Data["id"] {
			// 跨会话重发必须重新上传；接入端会优先使用旧 ID，忽略下载 URL。
			delete(file.Data, "file_id")
			delete(file.Data, "fileId")
			delete(file.Data, "id")
		}
	}
	if portable {
		media.images = filterStrings(media.images, portableMediaSource)
		media.videos = filterStrings(media.videos, portableMediaSource)
		media.audios = filterStrings(media.audios, portableMediaSource)
		kept := media.files[:0]
		for _, file := range media.files {
			if portableMediaSource(file.Data["file"]) {
				kept = append(kept, file)
			}
		}
		media.files = kept
	}
	return media
}

func portableMediaSource(source string) bool {
	source = strings.TrimSpace(source)
	lower := strings.ToLower(source)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "base64://") || strings.HasPrefix(lower, "file://") || filepath.IsAbs(source)
}

func filterStrings(values []string, keep func(string) bool) []string {
	out := values[:0]
	for _, value := range values {
		if keep(value) {
			out = append(out, value)
		}
	}
	return out
}

func (m crossSessionMedia) count() int {
	return len(m.images) + len(m.videos) + len(m.audios) + len(m.files)
}

func (m crossSessionMedia) empty() bool { return m.count() == 0 }

// merge 按来源去重合并两组附件，m 的排在前面。
func (m crossSessionMedia) merge(other crossSessionMedia) crossSessionMedia {
	out := crossSessionMedia{
		images: dedupeStrings(append(append([]string(nil), m.images...), other.images...)),
		videos: dedupeStrings(append(append([]string(nil), m.videos...), other.videos...)),
		audios: dedupeStrings(append(append([]string(nil), m.audios...), other.audios...)),
	}
	seen := map[string]struct{}{}
	for _, file := range append(append([]MessageSegment(nil), m.files...), other.files...) {
		key := file.Data["file"]
		if _, dup := seen[key]; dup && key != "" {
			continue
		}
		seen[key] = struct{}{}
		out.files = append(out.files, file)
	}
	return out
}

// messages 拆成一条条单独发：多数平台一条消息只能带一种媒体，混在一起发会整条被拒。
func (m crossSessionMedia) messages() []OutgoingMessage {
	out := make([]OutgoingMessage, 0, m.count())
	for _, image := range m.images {
		out = append(out, OutgoingMessage{ImageURLs: []string{image}})
	}
	for _, video := range m.videos {
		out = append(out, OutgoingMessage{VideoURLs: []string{video}})
	}
	for _, audio := range m.audios {
		out = append(out, OutgoingMessage{AudioURLs: []string{audio}})
	}
	for _, file := range m.files {
		out = append(out, OutgoingMessage{Segments: []MessageSegment{file}})
	}
	return out
}

// crossSessionForward 是一条要原样转发的已有消息。
//
// 以前这个工具只收模型自己写的正文：主人说「把这条转到种子群」，模型就把原消息
// 重写一遍发过去，链接被改、配图丢掉；说「还有你发的三个」，它还会猜错是哪三条。
// 按 ID 转发让发出去的就是原消息本身，模型只负责指认是哪一条。
type crossSessionForward struct {
	messageID string
	segments  []MessageSegment
	raw       string
}

// crossSessionPayload 是一次跨会话投递的全部内容，按 forwards、message、media 的
// 顺序发出：先是被转的原消息，再是附言和附件。
type crossSessionPayload struct {
	message  string
	media    crossSessionMedia
	forwards []crossSessionForward
}

// crossSessionForwardsFromInput 读出 message_ids 并逐条找到原消息。
//
// 只认当前会话里的消息：当前这条、它引用的那条，或者这条会话历史里的。按 ID 去
// 接入端取消息能取到机器人见过的任何一条，放开了就能把别的群、别人私聊里的话
// 搬出来——找不到就拒绝，不替模型去别处翻。
func (r *Runtime) crossSessionForwardsFromInput(ctx context.Context, event MessageEvent, input map[string]any) ([]crossSessionForward, error) {
	ids := crossSessionMessageIDs(input["message_ids"])
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > crossSessionMaxForwards {
		return nil, fmt.Errorf("一次最多原样转发 %d 条消息，这次填了 %d 条", crossSessionMaxForwards, len(ids))
	}
	forwards := make([]crossSessionForward, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		// 隐私代理还原不出来的别名会原样留在这里，它不可能是真的消息 ID。
		if strings.HasPrefix(id, "im_") {
			return nil, fmt.Errorf("消息 ID %q 不是本轮上下文里的 ID，要从上下文逐字复制", id)
		}
		forward, ok, err := r.crossSessionForwardSource(ctx, event, id)
		if err != nil {
			return nil, fmt.Errorf("读取消息 %s 失败：%w", id, err)
		}
		if !ok {
			return nil, fmt.Errorf("当前会话里找不到消息 %s：只能转发这条会话里的消息，ID 要从上下文逐字复制", id)
		}
		forwards = append(forwards, forward)
	}
	return forwards, nil
}

func (r *Runtime) crossSessionForwardSource(ctx context.Context, event MessageEvent, id string) (crossSessionForward, bool, error) {
	if id == strings.TrimSpace(event.MessageID) {
		return crossSessionForward{messageID: id, segments: event.Segments, raw: event.RawMessage}, true, nil
	}
	if quoted := event.Quoted; quoted != nil && id == strings.TrimSpace(quoted.MessageID) {
		return crossSessionForward{messageID: id, segments: quoted.Segments, raw: quoted.RawMessage}, true, nil
	}
	found, err := r.lookupQuotedMessageWithError(ctx, event, id)
	if err != nil {
		return crossSessionForward{}, false, err
	}
	if found == nil {
		// 文件上传的回推可能未独立入库，但上一轮的引用仍保存着附件。
		findQuote := func(items []MessageEvent) *QuotedMessage {
			for i := len(items) - 1; i >= 0; i-- {
				q := items[i].Quoted
				if q != nil && q.MessageID == id && (q.GroupID == "" || q.GroupID == event.GroupID) && (len(q.Segments) > 0 || q.RawMessage != "") {
					return q
				}
			}
			return nil
		}
		r.mu.RLock()
		found = findQuote(r.history[sessionKey(event)])
		store := r.messageStore
		r.mu.RUnlock()
		if found == nil && store != nil {
			loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			items, loadErr := store.ListRecentMessageEvents(loadCtx, sessionKey(event), 200)
			if loadErr != nil {
				return crossSessionForward{}, false, loadErr
			}
			found = findQuote(items)
		}
	}
	if found == nil {
		return crossSessionForward{}, false, nil
	}
	return crossSessionForward{messageID: id, segments: found.Segments, raw: found.RawMessage}, true, nil
}

// crossSessionEventWithoutForwarded 去掉已经要整条转发的当前消息或引用消息，
// 免得 forward_media 再把它们的附件单独发一遍。
//
// 只比消息 ID 不够：机器人自己发的消息有两个 ID，发送接口回的那个进了历史，
// 接入端回推的那个才是别人引用时带的。模型按历史里的 ID 转发、又让 forward_media
// 带上引用里的图时，两边 ID 对不上，同一张图就发了两遍。所以附件再按来源标识比一次。
func crossSessionEventWithoutForwarded(event MessageEvent, forwards []crossSessionForward) MessageEvent {
	forwardedMedia := map[string]struct{}{}
	for _, forward := range forwards {
		if forward.messageID == strings.TrimSpace(event.MessageID) {
			event.Segments = nil
		}
		if event.Quoted != nil && forward.messageID == strings.TrimSpace(event.Quoted.MessageID) {
			event.Quoted = nil
		}
		for _, segment := range forward.segments {
			for _, key := range crossSessionMediaKeys(segment) {
				forwardedMedia[key] = struct{}{}
			}
		}
	}
	if len(forwardedMedia) == 0 {
		return event
	}
	event.Segments = withoutForwardedMedia(event.Segments, forwardedMedia)
	if event.Quoted != nil {
		quoted := *event.Quoted
		quoted.Segments = withoutForwardedMedia(quoted.Segments, forwardedMedia)
		event.Quoted = &quoted
	}
	return event
}

func withoutForwardedMedia(segments []MessageSegment, forwarded map[string]struct{}) []MessageSegment {
	var kept []MessageSegment
	for _, segment := range segments {
		duplicate := false
		for _, key := range crossSessionMediaKeys(segment) {
			if _, ok := forwarded[key]; ok {
				duplicate = true
				break
			}
		}
		if !duplicate {
			kept = append(kept, segment)
		}
	}
	return kept
}

// crossSessionMediaKeys 列出能认出「这是同一个附件」的标识：入库时算的内容哈希、
// 本机媒体分享链接的 ID（发出去后接入端回推时把它当 file 名带回来）、QQ 图床的
// fileid。都是现成字段，不为去重去下载图片。
func crossSessionMediaKeys(segment MessageSegment) []string {
	switch strings.ToLower(strings.TrimSpace(segment.Type)) {
	case "image", "video", "record", "file":
	default:
		return nil
	}
	var keys []string
	if hash := strings.ToLower(strings.TrimSpace(segment.Data[imageContentSHA256Key])); validSHA256(hash) {
		keys = append(keys, "sha256:"+hash)
	}
	for _, field := range []string{"file", "url", "path"} {
		value := strings.TrimSpace(segment.Data[field])
		if value == "" {
			continue
		}
		parsed, err := url.Parse(value)
		if err != nil {
			continue
		}
		switch {
		case isLocalMediaShareURL(value):
			if id := path.Base(parsed.Path); id != "" && id != "/" && id != "." {
				keys = append(keys, "name:"+id)
			}
		case parsed.Scheme == "http" || parsed.Scheme == "https":
			if fileID := parsed.Query().Get("fileid"); fileID != "" {
				keys = append(keys, "fileid:"+fileID)
			}
		case field == "file" && parsed.Scheme == "" && !strings.ContainsAny(value, `/\`):
			keys = append(keys, "name:"+value)
		}
	}
	return keys
}

// crossSessionMessageIDs 兼容字符串数组、单个字符串和数字：模型常把消息 ID 写成
// 数字，丢掉它们就等于让「转这条」静默变成什么都没转。
func crossSessionMessageIDs(value any) []string {
	var raw []any
	switch typed := value.(type) {
	case nil:
		return nil
	case []any:
		raw = typed
	case []string:
		for _, item := range typed {
			raw = append(raw, item)
		}
	default:
		raw = []any{typed}
	}
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		if id := strings.TrimSpace(stringifyID(item)); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// literal 把原消息拆成照原文重发用的文字和附件。文字只取正文和 @，不经过任何
// 改写；表情、回复引用这类离开原会话就没有意义的段落丢掉。
func (f crossSessionForward) literal(portable bool) (string, crossSessionMedia) {
	var text strings.Builder
	for _, segment := range f.segments {
		switch segment.Type {
		case "text":
			text.WriteString(segment.Data["text"])
		case "at":
			if qq := segment.Data["qq"]; qq != "" && qq != "all" {
				text.WriteString(AtMentionText(qq, AtMentionName(segment)))
				text.WriteString(" ")
			}
		}
	}
	body := strings.TrimSpace(text.String())
	if body == "" && len(f.segments) == 0 {
		body = strings.TrimSpace(f.raw)
	}
	return body, crossSessionMediaFromSegments(f.segments, portable)
}

// parkText 是托管能存下的部分：被转原消息的文字加上附言，附件存不下。
func (p crossSessionPayload) parkText() string {
	parts := make([]string, 0, len(p.forwards)+1)
	for _, forward := range p.forwards {
		if text, _ := forward.literal(false); text != "" {
			parts = append(parts, text)
		}
	}
	if p.message != "" {
		parts = append(parts, p.message)
	}
	return strings.Join(parts, "\n\n")
}

func (p crossSessionPayload) mediaCount() int {
	count := p.media.count()
	for _, forward := range p.forwards {
		_, media := forward.literal(false)
		count += media.count()
	}
	return count
}

func (r *Runtime) sendCrossSessionMessage(ctx context.Context, source MessageEvent, target crossSessionTarget, payload crossSessionPayload) (crossSessionOutcome, error) {
	now := time.Now()
	event := target.event
	platform, err := r.outboundPlatformForEvent(event)
	if err != nil {
		return crossSessionOutcome{}, fmt.Errorf("当前平台发不出跨会话消息：%w", err)
	}
	event.Platform = platform
	stranger := false
	if event.Kind == EventKindPrivate {
		if r.userBlocked(event) {
			return crossSessionOutcome{}, fmt.Errorf("对方在屏蔽名单里，不给他发私聊")
		}
		event, stranger = r.resolvePrivateDelivery(ctx, source, event)
	}
	if !r.claimCrossSessionSend(source, target.key, now, r.relationshipPolicy(ctx, source).Owner) {
		r.recordCrossSessionSent(ctx, source, event, target, payload, 0, errCrossSessionRateLimited)
		return crossSessionOutcome{}, errCrossSessionRateLimited
	}
	// 不是好友、又没有共同群可借：临时会话根本开不了，不必先白发一次再失败。
	if stranger && event.tempSessionGroupID == "" {
		return r.parkOrFail(ctx, source, event, payload, nil)
	}
	replayed, sendErr := r.deliverCrossSession(ctx, source, event, payload)
	r.recordCrossSessionSent(ctx, source, event, target, payload, replayed, sendErr)
	if sendErr == nil {
		return crossSessionOutcome{Replayed: replayed}, nil
	}
	// 临时会话可以被对方的隐私设置关掉，也不是每个 OneBot 实现都支持。这一步失败
	// 不代表这条话没救了，存下来等加好友即可；对好友的失败是真失败。
	if stranger {
		return r.parkOrFail(ctx, source, event, payload, sendErr)
	}
	// 平台自己的拒绝原因要原样带回去：Telegram 的「机器人不能主动找没聊过的人」
	// 和 QQ 的「不是好友」是两件事，含糊成一句「发不出去」就没法跟用户交代。
	return crossSessionOutcome{}, fmt.Errorf("没发出去：%w", sendErr)
}

// resolvePrivateDelivery 决定这条私聊走普通私聊还是临时会话，并报告对方是不是
// 已知的陌生人。
//
// QQ 给非好友发私聊必须借共同群走临时会话；对好友反过来，带上 group_id 会把消息
// 塞进临时会话那个独立的对话框。所以先问名册，问得出来才按答案分路；问不出来时
// 按普通私聊发，让平台自己给出拒绝原因，而不是替它猜一个——也正因为没问出来，
// 这时候不算「确认是陌生人」，失败了不去托管。
func (r *Runtime) resolvePrivateDelivery(ctx context.Context, source, event MessageEvent) (MessageEvent, bool) {
	friend, known := r.oneBotFriendship(ctx, event, event.UserID)
	if !known || friend {
		return event, false
	}
	// 来源群只有在同一台机器人上才算共同群：跨机器人发私聊时，这边的群号对那边的
	// 账号毫无意义，借过去只会让临时会话发到一个不存在的群上。
	if source.Kind == EventKindGroup && strings.TrimSpace(source.ProfileID) == strings.TrimSpace(event.ProfileID) {
		if shared := strings.TrimSpace(source.GroupID); shared != "" {
			event.tempSessionGroupID = shared
		}
	}
	return event, true
}

// deliverCrossSession 先发被转的原消息，再发正文，最后逐个发附件。中途失败时
// 已经发出的不撤回，错误里说清楚发到了哪，模型才能照实交代。返回值是改成照原文
// 重发的原消息条数。
func (r *Runtime) deliverCrossSession(ctx context.Context, source, event MessageEvent, payload crossSessionPayload) (int, error) {
	replayed, err := r.deliverCrossSessionForwards(ctx, source, event, payload.forwards)
	if err != nil {
		return replayed, err
	}
	sentBefore := len(payload.forwards) > 0
	message := payload.message
	if message != "" {
		if _, err := r.sendDecorated(ctx, event, message, outboundDecoration{Verbatim: true}); err != nil {
			if sentBefore {
				return replayed, fmt.Errorf("原消息已经转过去了，附言没发出去：%w", err)
			}
			return replayed, err
		}
		sentBefore = true
	}
	items := payload.media.messages()
	if len(items) == 0 {
		return replayed, nil
	}
	sendCtx := withContinuousOutboundDelivery(ctx)
	for index, item := range items {
		if err := r.sendOutgoing(sendCtx, event, item); err != nil {
			if !sentBefore && index == 0 {
				return replayed, err
			}
			return replayed, fmt.Errorf("附件发到第 %d/%d 个时失败（之前的已经发出）：%w", index+1, len(items), err)
		}
	}
	return replayed, nil
}

// deliverCrossSessionForwards 逐条转发已有消息。
//
// 同一台 OneBot 机器人上走接入端的原生单条转发（forward_group_single_msg /
// forward_friend_single_msg）：接入端拿自己存的原消息重发，链接、图片、表情都
// 一字不差。换了机器人或平台、借临时会话、或者接入端转不了（不支持这个接口、
// 消息已经不在它的缓存里、图片指纹过期）时，退回照原文重发：文字按 LiteralText
// 发，不经过任何改写和控制标记解析，附件逐个跟上。
//
// 原生转发结果不明（超时）时不退回：那条很可能已经发出去了，再照原文发一遍就成
// 了重复。
func (r *Runtime) deliverCrossSessionForwards(ctx context.Context, source, event MessageEvent, forwards []crossSessionForward) (int, error) {
	if len(forwards) == 0 {
		return 0, nil
	}
	native := r.crossSessionNativeForwardAvailable(source, event)
	if native {
		// 群被拉黑或机器人被禁言时原生转发和照原文重发都会失败，不必两条路都试一遍。
		if err := r.blockedGroupSendError(event); err != nil {
			return 0, err
		}
		if err := r.botMutedSendError(event); err != nil {
			return 0, err
		}
	}
	portable := NormalizePlatformID(event.Platform) != NormalizePlatformID(source.Platform)
	replayed := 0
	for index, forward := range forwards {
		var err error
		if native {
			err = r.forwardSingleMessageNative(ctx, event, forward)
			if err == nil {
				continue
			}
			if errors.Is(err, ErrOutboundOutcomeUnknown) || ctx.Err() != nil {
				return replayed, fmt.Errorf("第 %d/%d 条原样转发结果不明，可能已经发出去了，没有再重发：%w", index+1, len(forwards), err)
			}
		}
		if replayErr := r.replayCrossSessionForward(ctx, event, forward, portable); replayErr != nil {
			if err != nil {
				replayErr = fmt.Errorf("%w（原生转发也失败：%v）", replayErr, err)
			}
			if index == 0 {
				return replayed, replayErr
			}
			return replayed, fmt.Errorf("第 %d/%d 条转发失败（之前的已经发出）：%w", index+1, len(forwards), replayErr)
		}
		replayed++
	}
	return replayed, nil
}

// crossSessionNativeForwardAvailable 判断能不能让接入端原生转发：消息 ID 只在
// 同一台机器人的接入端里有意义，临时会话也没有对应的转发接口。
func (r *Runtime) crossSessionNativeForwardAvailable(source, event MessageEvent) bool {
	if strings.TrimSpace(source.ProfileID) != strings.TrimSpace(event.ProfileID) || event.tempSessionGroupID != "" {
		return false
	}
	if NormalizePlatformID(source.Platform) != NormalizePlatformID(event.Platform) {
		return false
	}
	return IsOneBotPlatform(event.Platform)
}

// forwardSingleMessageNative 让接入端把 forward 指的那条消息原样发到 event 的会话。
func (r *Runtime) forwardSingleMessageNative(ctx context.Context, event MessageEvent, forward crossSessionForward) error {
	id, err := strconv.ParseInt(strings.TrimSpace(forward.messageID), 10, 64)
	if err != nil {
		return fmt.Errorf("消息 ID %q 不是接入端认得的数字 ID", forward.messageID)
	}
	action := "forward_friend_single_msg"
	params := map[string]any{"message_id": id}
	if event.Kind == EventKindGroup {
		groupID, err := strconv.ParseInt(event.GroupID, 10, 64)
		if err != nil {
			return fmt.Errorf("diana: invalid group id %q", event.GroupID)
		}
		action = "forward_group_single_msg"
		params["group_id"] = groupID
	} else {
		userID, err := strconv.ParseInt(event.UserID, 10, 64)
		if err != nil {
			return fmt.Errorf("diana: invalid user id %q", event.UserID)
		}
		params["user_id"] = userID
	}
	callCtx, cancel := context.WithTimeout(ctx, oneBotMediaActionTimeout)
	defer cancel()
	result, err := r.callOneBotAPIForEvent(callCtx, event, action, params)
	if err != nil {
		return err
	}
	// 回推里会出现这条机器人自己的消息，认领掉才不会被当成别人发的新消息。
	messageID := apiMessageID(result)
	r.outboundEchoes.claim(event, messageID)
	r.groupOwnSends.note(event, time.Now())
	// 这条不经过 sendOutgoing，message_sent 回推也不入库，得在这里自己写进目标会话的
	// 历史，否则那边的人接着问，机器人不知道自己发过什么。
	sentTime := apiMessageTime(result)
	if sentTime > 0 {
		r.observePlatformTimestamp(event, sentTime)
	}
	r.rememberOutgoingWithMessageIDAndTime(ctx, event, routeOutgoingToEvent(event, forward.historyMessage()), messageID, sentTime)
	return nil
}

// historyMessage 是原生转发写进目标会话历史的内容。回复引用指向原会话里的消息，
// 在目标会话里没有意义，去掉。
func (f crossSessionForward) historyMessage() OutgoingMessage {
	segments := make([]MessageSegment, 0, len(f.segments))
	for _, segment := range f.segments {
		if segment.Type != "reply" {
			segments = append(segments, segment)
		}
	}
	if len(segments) == 0 {
		return OutgoingMessage{Text: strings.TrimSpace(f.raw), LiteralText: true}
	}
	msg := OutgoingMessage{Segments: segments}
	if PlainText(segments) == "" {
		// 段落渲染不出文字时用原文兜底，否则整条会因为没有内容而不入库。
		msg.Text = rawMessagePlainText(f.raw)
	}
	return msg
}

// replayCrossSessionForward 照原文重发一条已有消息：文字和图片合成一条，语音、
// 视频、文件各自单独发。
func (r *Runtime) replayCrossSessionForward(ctx context.Context, event MessageEvent, forward crossSessionForward, portable bool) error {
	text, media := forward.literal(portable)
	if text == "" && media.empty() {
		return fmt.Errorf("消息 %s 里没有能照原样发出的文字或附件", forward.messageID)
	}
	items := make([]OutgoingMessage, 0, media.count()+1)
	if text != "" || len(media.images) > 0 {
		items = append(items, OutgoingMessage{Text: text, LiteralText: true, ImageURLs: media.images})
		media.images = nil
	}
	items = append(items, media.messages()...)
	sendCtx := withContinuousOutboundDelivery(ctx)
	for _, item := range items {
		if err := r.sendOutgoing(sendCtx, event, item); err != nil {
			return err
		}
	}
	return nil
}

// parkOrFail 把发不出去的私聊交给托管；托管也不成才算真的失败。托管只存文字，
// 附件存不下来，要如实告诉模型。
func (r *Runtime) parkOrFail(ctx context.Context, source, event MessageEvent, payload crossSessionPayload, cause error) (crossSessionOutcome, error) {
	reason := "对方不是好友，这里也没有共同群可以借临时会话"
	if cause != nil {
		reason = "临时会话发不出去（" + cause.Error() + "）"
	}
	message := payload.parkText()
	if message == "" {
		return crossSessionOutcome{}, fmt.Errorf("%s，附件没法存下来等加好友", reason)
	}
	if err := r.parkPendingDirectMessage(ctx, source, event, message); err != nil {
		return crossSessionOutcome{}, fmt.Errorf("%s，内容也存不下来：%w", reason, err)
	}
	return crossSessionOutcome{
		Pending: true,
		Note: reason + "。内容已经存下来了：对方加上好友之后会自动发出去，" +
			itoa(int(pendingDirectMessageTTL/(24*time.Hour))) + " 天内有效。" +
			mediaParkNote(payload.mediaCount()) +
			"现在要在当前会话里告诉对方来加机器人好友，并且说清楚好友请求要等机器人主人同意——" +
			"你自己不能通过好友请求。不要把正文复述出来，也不要再调一次这个工具。",
	}, nil
}

func mediaParkNote(count int) string {
	if count == 0 {
		return ""
	}
	return "附件（" + itoa(count) + " 个）存不下来，加好友后只会收到文字，要跟对方说明。"
}

// claimCrossSessionSend 检查目标冷却及普通成员的会话总量，主人仍受目标冷却约束。
func (r *Runtime) claimCrossSessionSend(source MessageEvent, targetKey string, now time.Time, owner bool) bool {
	session := sessionKey(source)
	bucket := session + "|" + targetKey
	r.crossSessionMu.Lock()
	defer r.crossSessionMu.Unlock()
	if r.crossSessionLastSent == nil {
		r.crossSessionLastSent = map[string]time.Time{}
	}
	if r.crossSessionSessionSent == nil {
		r.crossSessionSessionSent = map[string][]time.Time{}
	}
	if last, ok := r.crossSessionLastSent[bucket]; ok && now.Sub(last) < crossSessionTargetCooldown {
		return false
	}
	recent := r.crossSessionSessionSent[session][:0]
	for _, at := range r.crossSessionSessionSent[session] {
		if now.Sub(at) < crossSessionWindow {
			recent = append(recent, at)
		}
	}
	if !owner && len(recent) >= crossSessionLimit {
		r.crossSessionSessionSent[session] = recent
		return false
	}
	r.crossSessionLastSent[bucket] = now
	// 主人的多目标发送不占普通成员额度；同一目标的冷却仍然生效。
	if !owner {
		recent = append(recent, now)
	}
	r.crossSessionSessionSent[session] = recent
	for key, at := range r.crossSessionLastSent {
		if now.Sub(at) > time.Hour {
			delete(r.crossSessionLastSent, key)
		}
	}
	return true
}

// recordCrossSessionSent 把这次跨会话投递记进事件流和运行日志。
//
// 它是机器人在一条会话里替另一条会话做的事：不记的话，那边那条消息凭空出现，
// 管理员既查不到是谁要求的，也查不到是从哪条会话发起的。
func (r *Runtime) recordCrossSessionSent(ctx context.Context, source, event MessageEvent, target crossSessionTarget, payload crossSessionPayload, replayed int, err error) {
	message := payload.message
	forwardedIDs := make([]string, 0, len(payload.forwards))
	for _, forward := range payload.forwards {
		forwardedIDs = append(forwardedIDs, forward.messageID)
	}
	reply := message
	if len(forwardedIDs) > 0 {
		reply = strings.TrimSpace("[原样转发 " + strings.Join(forwardedIDs, ",") + "]\n" + message)
	}
	if err == nil {
		r.record(EventRecord{
			At:        time.Now(),
			Kind:      event.Kind,
			Platform:  event.Platform,
			ProfileID: event.ProfileID,
			UserID:    event.UserID,
			GroupID:   event.GroupID,
			Text:      "[cross_session_message] " + sessionKey(source),
			Reply:     reply,
			Handled:   true,
			Outcome:   "cross_session_message",
			Decision:  "replied",
			Reason:    "按要求把内容发到" + target.label,
		})
	}
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	entry := applog.Entry{
		Kind:    applog.KindOperation,
		Level:   applog.LevelInfo,
		Action:  "cross_session_message_sent",
		Message: "已按要求把内容发到" + target.label,
		Actor:   oneBotEventActor(source),
		Target:  target.key,
		Metadata: map[string]any{
			"from_session": sessionKey(source),
			"target":       target.key,
			"temp_session": event.tempSessionGroupID != "",
			"runes":        len([]rune(message)),
			"media":        payload.media.count(),
			"preview":      truncateRunesFromStart(message, 200),
		},
		CreatedAt: time.Now(),
	}
	if len(forwardedIDs) > 0 {
		entry.Metadata["forwarded_message_ids"] = forwardedIDs
		entry.Metadata["replayed"] = replayed
	}
	if err != nil {
		entry.Message = "跨会话消息没有发出"
		entry.Detail = err.Error()
		entry.Metadata["skipped"] = err == errCrossSessionRateLimited
		if err != errCrossSessionRateLimited {
			entry.Kind = applog.KindError
			entry.Level = applog.LevelError
		}
	}
	_ = writer.AppendLog(ctx, entry)
}

// sendToOwnedBot 是主人带 profile_id 时的发送：发到他名下另一台机器人（多半是别的平台）
// 的群或私聊，投递链路和本机一样。目的地的准入、群开关、屏蔽名单按那台机器人的配置判，
// 不因为是主人从别处要求就绕过。跨平台没法原样转发消息，只发正文和附件。
func (t *dianaCrossSessionTool) sendToOwnedBot(ctx context.Context, profileID string, input map[string]any, files crossSessionMedia) (string, error) {
	if !t.runtime.relationshipPolicy(ctx, t.event).Owner {
		return "", fmt.Errorf("往其他机器人的会话发消息只有机器人主人能用")
	}
	groupID := strings.TrimSpace(configToolString(input, "group_id"))
	userID := strings.TrimSpace(configToolString(input, "user_id"))
	var target crossBotTarget
	var err error
	switch {
	case groupID != "" && userID != "":
		return "", fmt.Errorf("user_id 和 group_id 只能填一个：要么发给某个人，要么发到某个群")
	case groupID != "":
		target, err = t.runtime.ownedCrossBotTarget(t.event, profileID, EventKindGroup, groupID)
	case userID != "":
		target, err = t.runtime.ownedCrossBotTarget(t.event, profileID, EventKindPrivate, userID)
	default:
		return "", fmt.Errorf("带 profile_id 时要用 group_id 或 user_id 指明发到那台机器人的哪个会话；不知道就先用 search 的 chat（operation=sessions）列出来")
	}
	if err != nil {
		return "", err
	}
	portable := NormalizePlatformID(target.profile.Platform) != NormalizePlatformID(t.event.Platform)
	// 别的机器人没法原样转发这边的消息，message_ids 只取它们的附件：图常在更早那条
	// 里（引用了引用），forward_media 只看当前消息和它直接引用的那条，够不着。
	forwards, err := t.runtime.crossSessionForwardsFromInput(ctx, t.event, input)
	if err != nil {
		return "", err
	}
	forwardedMedia := files
	for _, forward := range forwards {
		forwardedMedia = forwardedMedia.merge(crossSessionMediaFromSegments(forward.segments, portable))
	}
	message, media, err := crossSessionSendInputAllowEmpty(input, crossSessionEventWithoutForwarded(t.event, forwards), portable, len(forwards) > 0 || !files.empty())
	if err != nil {
		return "", err
	}
	media = forwardedMedia.merge(media)
	if (len(forwards) > 0 || !files.empty()) && media.empty() && message == "" {
		return "", fmt.Errorf("message_ids 指的消息里没有能发过去的图片、视频、语音或文件；文字内容写进 message")
	}
	event := target.event
	if sessionKey(event) == sessionKey(t.event) && event.ProfileID == t.event.ProfileID {
		return "", fmt.Errorf("这就是当前会话，直接把话说出来就行，不用这个工具")
	}
	cfg := t.runtime.effectiveConfigForEvent(event)
	label := ""
	if event.Kind == EventKindGroup {
		if !t.runtime.admitsGroupScope(cfg, event) {
			return "", fmt.Errorf("机器人 %s 在群 %s 没有准入或已被关掉，先在控制台打开再发", target.profile.ID, event.GroupID)
		}
		if missing, verified := t.runtime.groupMissingFromOneBot(event); verified && missing {
			return "", fmt.Errorf("机器人 %s 不在群 %s 里", target.profile.ID, event.GroupID)
		}
		label = NormalizePlatformID(target.profile.Platform) + " 群 " + event.GroupID
	} else {
		if selfID := strings.TrimSpace(event.SelfID); selfID != "" && event.UserID == selfID {
			return "", fmt.Errorf("不能给机器人自己发消息")
		}
		if !privateAdmissionAllowsConfig(cfg, event) {
			return "", fmt.Errorf("机器人 %s 的私聊准入没放行这个人，不能给他发私聊", target.profile.ID)
		}
		label = NormalizePlatformID(target.profile.Platform) + " 账号 " + event.UserID + " 的私聊"
	}
	outcome, err := t.runtime.sendCrossSessionMessage(ctx, t.event, crossSessionTarget{
		event: event,
		key:   "profile|" + target.profile.ID + "|" + strings.TrimPrefix(sessionKey(event), event.ContextNamespace+":"),
		label: label,
	}, crossSessionPayload{message: message, media: media})
	if err != nil {
		return "", err
	}
	markExternalSideEffect(ctx)
	result := dianaCrossSessionResult{
		OK: true, Delivered: !outcome.Pending, Pending: outcome.Pending,
		Target: label, Runes: len([]rune(message)), Media: media.count(),
		Message: "已经发到" + label + "了。在当前会话里只说一句交代，不要把正文复述出来，也不要再发一次。",
	}
	if outcome.Pending {
		result.Message = outcome.Note
	}
	if toolInputBool(input, "forward_media") && media.empty() {
		result.Message += "注意：forward_media 没找到附件，这次只发了正文。图在更早的消息里的话，用 files 的 message_id 指那条再发一次附件。"
	}
	body, err := json.Marshal(result)
	return string(body), err
}
