// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

const (
	dianaVideoToolName = "video"
	// 视频比图片大得多，接入端取文件也慢，共享链接多留一会儿。
	dianaVideoMediaTTL     = 30 * time.Minute
	dianaVideoTimeoutGrace = time.Minute
	dianaVideoMaxSeconds   = 60
)

var errVideoSourceNotFound = errors.New("没有找到可作为首帧的图片：当前消息、引用消息和 source_message_ids 指向的消息里都没有图。这次没有开始生成；要图生视频就请用户发图或引用那张图，否则去掉 use_image 和 source_message_ids 改为纯文字生成")

// dianaVideoTool 把视频生成插槽交给模型。视频任务要跑几分钟，所以和生图一样
// 受理后放进后台任务，完成时由运行时补发。
type dianaVideoTool struct {
	runtime      *Runtime
	event        MessageEvent
	relationship RelationshipPolicy
}

type dianaVideoToolResult struct {
	OK        bool   `json:"ok"`
	Queued    bool   `json:"queued"`
	TaskID    string `json:"task_id,omitempty"`
	Mode      string `json:"mode"`
	Reused    bool   `json:"reused,omitempty"`
	Announced bool   `json:"announced,omitempty"`
	Note      string `json:"note,omitempty"`
	// QuotaExceeded 表示今天的视频次数用完了，这次没有受理；Notice 是要照实转告
	// 用户的说明。
	QuotaExceeded bool   `json:"quota_exceeded,omitempty"`
	Notice        string `json:"notice,omitempty"`
}

type dianaVideoRequest struct {
	Prompt  string
	Caption string
	Image   string
	Seconds int
	Size    string
	// quota 是受理时占下的每日视频次数，任务结束时按是否计费结清。
	quota *mediaGenerationReservation
}

func newDianaVideoTool(runtime *Runtime, event MessageEvent, relationship RelationshipPolicy) agent.Tool {
	return &dianaVideoTool{runtime: runtime, event: event, relationship: relationship}
}

func (t *dianaVideoTool) Name() string { return dianaVideoToolName }

// 视频要几分钟，模型曾等待、重复调用或说成已经生成好；次数用完后曾换途径交付（#851）。
func (t *dianaVideoTool) Description() string {
	return "异步生成短视频并发到当前会话，只在用户明确要视频时用。填 use_image 或 source_message_ids 为图生视频。调用后直接写文字回复说清准备生成什么，不等待、不重复调用、不说成已生成好。quota_exceeded 为 true 时照 notice 转告，不换途径交付。"
}

func (t *dianaVideoTool) InputSchema() map[string]any {
	return withOwnerTargetParams(toolObjectSchema([]string{"prompt"}, map[string]any{
		"prompt":             toolStringParam("给视频模型的完整自包含画面描述（主体、动作、镜头、风格），不用上下文指代"),
		"caption":            toolStringParam("随视频发送的一句短文字"),
		"use_image":          map[string]any{"type": "boolean", "description": "用当前或引用消息里的图作首帧"},
		"source_message_ids": toolStringArrayParam("首帧图所在消息的 message_id，只取第一张"),
		"seconds":            map[string]any{"type": "integer", "description": "时长（秒），默认按模型分配", "minimum": 1, "maximum": dianaVideoMaxSeconds},
		"size":               toolStringParam("分辨率，如 1280x720，默认按模型分配"),
	}))
}

func (t *dianaVideoTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("视频工具未配置")
	}
	if scopedEvent, moved, err := t.runtime.ownerTargetEvent(t.event, input); err != nil {
		return "", err
	} else if moved {
		scoped := *t
		scoped.event = scopedEvent
		t = &scoped
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !t.relationship.Owner && !t.relationship.AllowImageGeneration {
		return "", fmt.Errorf("当前用户没有生成图片或视频的权限")
	}
	if !t.runtime.mediaSlotConfigured(withModelConfigEvent(ctx, t.event), mediaSlotVideo) {
		return "", fmt.Errorf("视频生成：%w，请主人在模型分配里给视频生成选好提供商和模型", errMediaSlotNotConfigured)
	}
	request, err := t.prepareRequest(ctx, input)
	if err != nil {
		return "", err
	}
	result, start, err := t.enqueue(ctx, request)
	var quotaErr *mediaGenerationQuotaError
	if errors.As(err, &quotaErr) {
		// 超限是明确的业务结果，不是工具故障：给模型一句能照念的话，别让它去重试。
		body, marshalErr := json.Marshal(dianaVideoToolResult{
			Mode: request.mode(), QuotaExceeded: true,
			Notice: videoQuotaExceededInstruction(quotaErr, t.runtime.effectiveConfigForEvent(t.event)),
		})
		if marshalErr != nil {
			return "", marshalErr
		}
		return string(body), nil
	}
	if err != nil {
		return "", err
	}
	if announcement := dianaVideoStartedMessage(request, result); announcement != "" {
		if sink := imageAnnouncementSinkFrom(ctx); sink != nil {
			sink.offer(announcement)
		} else if sendErr := t.runtime.send(ctx, t.event, announcement); sendErr != nil {
			log.Printf("diana video task announcement failed: %v", sendErr)
		} else {
			result.Announced = true
		}
	}
	// 开场白发完才放后台任务跑，免得成品抢在开场白前面发出去。
	start()
	body, err := json.Marshal(result)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (t *dianaVideoTool) prepareRequest(ctx context.Context, input map[string]any) (dianaVideoRequest, error) {
	prompt := strings.TrimSpace(configToolString(input, "prompt"))
	if prompt == "" {
		return dianaVideoRequest{}, fmt.Errorf("prompt 不能为空")
	}
	if len([]rune(prompt)) > 4000 {
		return dianaVideoRequest{}, fmt.Errorf("prompt 过长，请压缩到 4000 字以内")
	}
	caption := strings.TrimSpace(configToolString(input, "caption"))
	if runes := []rune(caption); len(runes) > 200 {
		caption = string(runes[:200])
	}
	request := dianaVideoRequest{Prompt: prompt, Caption: caption, Size: strings.TrimSpace(configToolString(input, "size"))}
	if seconds, ok := numberValue(input["seconds"]); ok && seconds > 0 {
		if seconds > dianaVideoMaxSeconds {
			return dianaVideoRequest{}, fmt.Errorf("seconds 最多 %d", dianaVideoMaxSeconds)
		}
		request.Seconds = int(seconds)
	}
	sourceMessageIDs := configToolStringSlice(input, "source_message_ids")
	useImage, _ := input["use_image"].(bool)
	if len(sourceMessageIDs) > maxImageEditSourceMessages {
		return dianaVideoRequest{}, fmt.Errorf("source_message_ids 最多 %d 条", maxImageEditSourceMessages)
	}
	if useImage || len(sourceMessageIDs) > 0 {
		// 首帧在受理时就解析：找不到图能当场告诉模型，而不是先说「在生成了」。
		sources, _, err := t.runtime.resolveImageEditSources(ctx, t.event, imageEditSourcePlan{SourceMessageIDs: sourceMessageIDs})
		if err != nil {
			return dianaVideoRequest{}, err
		}
		if len(sources) == 0 {
			return dianaVideoRequest{}, errVideoSourceNotFound
		}
		request.Image = sources[0]
	}
	return request, nil
}

func (request dianaVideoRequest) mode() string {
	if request.Image != "" {
		return "image_to_video"
	}
	return "text_to_video"
}

func dianaVideoTaskKey(event MessageEvent, request dianaVideoRequest) string {
	payload := strings.Join([]string{sessionKey(event), event.MessageID, request.Prompt, request.Image, strconv.Itoa(request.Seconds), request.Size}, "\x00")
	digest := sha256.Sum256([]byte(payload))
	return fmt.Sprintf("video:%x", digest[:12])
}

func (t *dianaVideoTool) taskTimeout() time.Duration {
	routes := t.runtime.mediaSlotRoutes(withModelConfigEvent(context.Background(), t.event), mediaSlotVideo)
	timeout := defaultVideoSlotTimeout
	if len(routes) > 0 {
		timeout = routes[0].videoJobTimeout()
	}
	// 后备路由各自有一整份时限，任务总时限按条数放宽，否则主路由超时后后备来不及跑。
	if len(routes) > 1 {
		timeout *= time.Duration(len(routes))
	}
	return timeout + dianaVideoTimeoutGrace
}

func (t *dianaVideoTool) enqueue(ctx context.Context, request dianaVideoRequest) (dianaVideoToolResult, func(), error) {
	taskKey := dianaVideoTaskKey(t.event, request)
	result := dianaVideoToolResult{OK: true, Queued: true, Mode: request.mode()}
	// 同样的任务已经在跑就直接复用，不占次数。
	if duplicate, ok := t.runtime.duplicatePluginTask(t.event, PluginTask{Key: taskKey}); ok {
		result.TaskID, result.Reused = duplicate.ID, true
		return result, noopStart, nil
	}
	quota, err := t.runtime.reserveMediaGeneration(ctx, t.event, MediaGenerationVideo, 1)
	if err != nil {
		return dianaVideoToolResult{}, noopStart, err
	}
	request.quota = quota
	task := PluginTask{
		Kind:    "video",
		Name:    "视频生成",
		Request: request.Prompt,
		Key:     taskKey,
		Timeout: t.taskTimeout(),
		// execute 按是否计费结清；这里兜没跑起来、半路被取消的那些。
		Finish: quota.release,
		Run: func(ctx context.Context, services PluginTaskServices) (PluginTaskResult, error) {
			message, err := t.execute(ctx, request, services)
			if err != nil {
				return PluginTaskResult{}, err
			}
			return PluginTaskResult{Messages: []OutgoingMessage{message}}, nil
		},
	}
	reservation := t.runtime.reservePluginTasksForTurn(ctx, t.event, []PluginTask{task})
	if !reservation.handled {
		quota.release()
		return dianaVideoToolResult{}, noopStart, fmt.Errorf("视频任务无法启动")
	}
	if len(reservation.reserved) > 0 {
		result.TaskID = reservation.reserved[0].id
		result.Note = "任务已受理，视频还没生成出来；完成后运行时会自动发送。回复里只说准备生成什么，不要描述成品。"
		if sink := imageAnnouncementSinkFrom(ctx); sink != nil {
			sink.deferTask(
				func() { t.runtime.startPluginTaskReservation(reservation) },
				func() { t.runtime.cancelPluginTaskReservation(reservation) },
			)
			return result, noopStart, nil
		}
		return result, func() { t.runtime.startPluginTaskReservation(reservation) }, nil
	}
	// 查重和预约之间同样的任务刚被别人受理：复用它，这边的预占退回。
	quota.release()
	if len(reservation.duplicates) > 0 {
		result.TaskID = reservation.duplicates[0].ID
		result.Reused = true
		return result, noopStart, nil
	}
	return dianaVideoToolResult{}, noopStart, fmt.Errorf("视频任务无法启动")
}

func dianaVideoStartedMessage(request dianaVideoRequest, result dianaVideoToolResult) string {
	if !result.OK || result.TaskID == "" {
		return ""
	}
	action := "生成视频"
	if request.Image != "" {
		action = "用这张图生成视频"
	}
	if result.Reused {
		return "同样的视频任务已经在处理中，完成后我会把视频发出来。"
	}
	if subject := imageAnnouncementSubject(request.Prompt); subject != "" {
		return fmt.Sprintf("开始%s：%s，要几分钟，好了我发出来。", action, subject)
	}
	return fmt.Sprintf("开始%s，要几分钟，好了我发出来。", action)
}

func (t *dianaVideoTool) execute(ctx context.Context, request dianaVideoRequest, services PluginTaskServices) (OutgoingMessage, error) {
	// 后台任务的 ctx 不带消息事件；不挂上的话插槽按默认机器人解析，用量也记不到这条消息名下。
	if llmUsageFromContext(ctx) == nil {
		ctx = withLLMUsageContext(ctx, t.event)
	}
	lastProgress := -1
	result, route, err := t.runtime.generateVideo(ctx, llm.VideoGenerateRequest{
		Prompt:  request.Prompt,
		Image:   request.Image,
		Seconds: request.Seconds,
		Size:    request.Size,
	}, func(job llm.VideoJob) {
		if services.Report == nil || job.Progress == lastProgress {
			return
		}
		lastProgress = job.Progress
		// 只更新后台任务状态，不往聊天里发进度。
		services.Report(PluginTaskProgress{Phase: string(job.Status), Completed: job.Progress, Total: 100})
	})
	// 记账口径和用量记录一致：任务被受理后（成功，或 VideoJobMayBeBilled）就算一次，
	// 失败、超时的任务照样花了钱；提交阶段就被明确拒绝的不算。
	if err == nil || llm.VideoJobMayBeBilled(err) {
		request.quota.commit(ctx, 1)
	} else {
		request.quota.release()
	}
	if err != nil {
		return OutgoingMessage{}, err
	}
	shared, err := t.runtime.shareGeneratedVideo(t.event.Platform, result)
	if err != nil {
		return OutgoingMessage{}, err
	}
	log.Printf("diana video: %s 已完成（%s，%s）", request.mode(), route.label(), sessionKey(t.event))
	message := OutgoingMessage{Text: request.Caption, VideoURLs: []string{shared}}
	if t.event.Kind == EventKindGroup {
		message.ReplyMessageID = t.event.MessageID
	}
	return message, nil
}

// shareGeneratedVideo 把成品落到本地，再交给平台能取到的地址：Telegram 直接上传
// 本地文件；OneBot 的接入端多半不在本机，走本地媒体代理给一个 HTTP 地址。
func (r *Runtime) shareGeneratedVideo(platform string, result *llm.VideoResult) (string, error) {
	if result == nil || len(result.Video) == 0 {
		return "", fmt.Errorf("视频接口没有返回视频")
	}
	extension := agent.CanonicalMediaExtension(result.MediaType)
	if extension == "" || !strings.HasPrefix(strings.ToLower(result.MediaType), "video/") {
		extension = ".mp4"
	}
	workDir, err := os.MkdirTemp("", "diana-agent-video-")
	if err != nil {
		return "", err
	}
	path := filepath.Join(workDir, "video"+extension)
	if err := os.WriteFile(path, result.Video, 0o600); err != nil {
		_ = os.RemoveAll(workDir)
		return "", err
	}
	cleanupLocalMediaFilesLater([]string{path}, dianaVideoMediaTTL)
	if NormalizePlatformID(platform) == PlatformTelegram {
		return path, nil
	}
	r.mu.RLock()
	sharer := r.localMedia
	r.mu.RUnlock()
	if sharer == nil {
		return path, nil
	}
	shared, ok := sharer.Share(path, dianaVideoMediaTTL)
	if !ok {
		return "", fmt.Errorf("生成的视频无法通过本地媒体代理共享")
	}
	return shared, nil
}

// 视频次数用完时同样要堵住两种岔子：照样说「在生成了」，或者拿生图、拼图、网页
// 之类变相交一段「视频」。
const promptVideoQuotaExceeded = "【本轮视频任务】{notice}。这次没有开始生成，之后也不会补发。照实把这句话告诉用户，不要说在生成了、马上发出来，不要再调用 video，也不要改用生图、拼接图片、网页、浏览器、插件或其他任何途径变相交付视频。"

var promptVideoQuotaExceededSpec = registerPrompt(PromptSpec{
	Key:     "media.video_quota_exceeded",
	Group:   PromptGroupMedia,
	Title:   "视频次数已用完",
	Usage:   "本群或这个人今天的视频生成次数用完时，告诉正式回复如实转告、别换别的途径交付。",
	Default: promptVideoQuotaExceeded,
	Vars: []PromptVar{
		{Name: "notice", Description: "给用户的说明，如“今天本群的视频生成次数已用完（3/3），明天再来”"},
	},
})

func videoQuotaExceededInstruction(err *mediaGenerationQuotaError, configs ...BotConfig) string {
	return promptOverridesOf(configs).render(promptVideoQuotaExceededSpec, map[string]string{"notice": err.Notice()})
}
