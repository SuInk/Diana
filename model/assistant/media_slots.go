// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/SuInk/diana/model/llm"
)

// 语音合成、语音识别和视频生成是模型分配里的三个插槽。它们和生图一样是单一用途，
// 但比生图更进一步：不配就是没有这项能力，不回落到对话模型——对话模型接不了
// /audio/speech，回落过去只会每次都先失败一次。
const (
	mediaSlotTTS   = llm.GroupTTS
	mediaSlotSTT   = llm.GroupSTT
	mediaSlotVideo = llm.GroupVideo
)

// 插槽参数的键。界面上按插槽给出对应的几项，运行时只认这些。
const (
	mediaParamAPI          = "api"
	mediaParamVoice        = "voice"
	mediaParamFormat       = "format"
	mediaParamSpeed        = "speed"
	mediaParamInstructions = "instructions"
	mediaParamLanguage     = "language"
	mediaParamPrompt       = "prompt"
	mediaParamSize         = "size"
	mediaParamSeconds      = "seconds"
	mediaParamRatio        = "ratio"
	mediaParamResolution   = "resolution"
	mediaParamTimeout      = "timeout_seconds"
	mediaParamPollInterval = "poll_interval_seconds"
)

// mediaSlotRoute 是插槽解析出来的一条路由：主路由在前，后备按顺序跟在后面。
type mediaSlotRoute struct {
	Name   string
	Config llm.ProviderConfig
	Model  string
	// Params 合并机器人行为参数与当前提供商的服务参数，旧配置仍兼容插槽参数。
	Params map[string]string
	// API 是内置语音服务固定的接口形态；普通提供商留空，按参数和地址判断。
	API llm.SpeechAPI
	// Profile 是这条路由对应的提供商配置档（模型换成这条路由的），记冷却用，见 noteRouteCall。
	Profile llm.Profile
}

// speechAPI 是这条路由实际走的语音接口：内置服务固定，其余先看参数，再按地址认。
func (route mediaSlotRoute) speechAPI() llm.SpeechAPI {
	if route.API != "" {
		return route.API
	}
	return llm.ResolveSpeechAPI(route.param(mediaParamAPI), route.Config)
}

// builtinSpeechProfile 是不用建提供商就能直接选的语音服务：免费不要 Key，或者就在
// 本机。ID 带 builtin: 前缀，前端模型分配里写死了同一份名单。
type builtinSpeechProfile struct {
	ID, Name, Slot, BaseURL, Model string
	API                            llm.SpeechAPI
}

var builtinSpeechProfiles = []builtinSpeechProfile{
	{ID: "builtin:cosyvoice", Name: "本机 CosyVoice 2（零样本克隆）", Slot: mediaSlotTTS, API: llm.SpeechAPICosyVoiceLocal, Model: "cosyvoice2-0.5b"},
	{ID: "builtin:edge-tts", Name: "Edge 朗读（免费）", Slot: mediaSlotTTS, API: llm.SpeechAPIEdge, Model: "edge-tts"},
	{ID: "builtin:google-translate-tts", Name: "谷歌翻译朗读（免费）", Slot: mediaSlotTTS, API: llm.SpeechAPIGoogleTranslate, BaseURL: "https://translate.google.com", Model: "google-translate"},
	{ID: "builtin:whisper-cli", Name: "本机 Whisper（whisper.cpp）", Slot: mediaSlotSTT, API: llm.SpeechAPIWhisperCLI, Model: "whisper-cli"},
}

func builtinSpeechProfileByID(id string) (builtinSpeechProfile, bool) {
	for _, builtin := range builtinSpeechProfiles {
		if builtin.ID == id {
			return builtin, true
		}
	}
	return builtinSpeechProfile{}, false
}

// withBuiltinSpeechProfiles 把这个插槽能用的内置服务当成虚拟提供商补进配置集，
// 绑定解析、后备和轮换都照常走。
func withBuiltinSpeechProfiles(set llm.ProfileSet, slot string) llm.ProfileSet {
	profiles := append([]llm.Profile(nil), set.Profiles...)
	for _, builtin := range builtinSpeechProfiles {
		if builtin.Slot != slot {
			continue
		}
		profiles = append(profiles, llm.Profile{
			ID: builtin.ID, Name: builtin.Name, Group: slot,
			Config: llm.ProviderConfig{Provider: llm.ProviderOpenAICompatible, BaseURL: builtin.BaseURL, Model: builtin.Model},
		})
	}
	set.Profiles = profiles
	return set
}

func (route mediaSlotRoute) label() string {
	parts := make([]string, 0, 2)
	if name := strings.TrimSpace(route.Name); name != "" {
		parts = append(parts, "“"+name+"”")
	}
	if route.Model != "" {
		parts = append(parts, route.Model)
	}
	return strings.Join(parts, " ")
}

func (route mediaSlotRoute) param(key string) string {
	return strings.TrimSpace(route.Params[key])
}

func (route mediaSlotRoute) paramFloat(key string) float64 {
	value, err := strconv.ParseFloat(route.param(key), 64)
	if err != nil {
		return 0
	}
	return value
}

func (route mediaSlotRoute) paramInt(key string) int {
	value, err := strconv.Atoi(route.param(key))
	if err != nil || value < 0 {
		return 0
	}
	return value
}

func (route mediaSlotRoute) paramSeconds(key string) time.Duration {
	return time.Duration(route.paramFloat(key) * float64(time.Second))
}

// mediaSlotRoutes 按当前机器人的模型分配解析某个插槽。没配、或者配成了「跟随对话」
// 都返回空：这几个插槽不存在可跟随的对话模型。
func (r *Runtime) mediaSlotRoutes(ctx context.Context, slot string) []mediaSlotRoute {
	return r.resolveMediaSlotRoutes(ctx, slot, false)
}

func (r *Runtime) resolveMediaSlotRoutes(ctx context.Context, slot string, schedule bool) []mediaSlotRoute {
	r.mu.RLock()
	store := r.llmStore
	r.mu.RUnlock()
	if store == nil {
		return nil
	}
	role, ok := r.modelRolesForContext(ctx)[slot]
	if !ok || role.FollowChat {
		return nil
	}
	set := withBuiltinSpeechProfiles(store.Profiles().WithDefaults(), slot)
	if schedule {
		// Media slots accept service-specific IDs without requiring a catalog entry.
		for i := range set.Profiles {
			set.Profiles[i].Config.Models = nil
		}
		profiles, err := r.scheduledRoleProfiles(ctx, slot, set, slot, map[string]ModelRole{slot: role})
		if err != nil {
			return nil
		}
		routes := make([]mediaSlotRoute, 0, len(profiles))
		for _, profile := range profiles {
			routes = append(routes, newMediaSlotRoute(profile, profile.Config.Model, slot, role.Params))
		}
		return routes
	}
	routes := make([]mediaSlotRoute, 0, 1+len(role.Fallbacks))
	seen := map[string]bool{}
	for _, binding := range append([]ModelRole{role}, role.Fallbacks...) {
		if binding.Disabled || binding.FollowChatRoute {
			continue
		}
		model := mediaSlotModel(binding)
		for _, profile := range mediaSlotProfiles(set, binding) {
			key := profile.ID + "\x00" + model
			if seen[key] {
				continue
			}
			seen[key] = true
			routes = append(routes, newMediaSlotRoute(profile, model, slot, role.Params))
		}
	}
	return routes
}

func newMediaSlotRoute(profile llm.Profile, model, slot string, params map[string]string) mediaSlotRoute {
	merged := make(map[string]string)
	for key, value := range params {
		merged[key] = value
	}
	if service, configured := profile.Config.SpeechParams[slot]; configured && (slot == mediaSlotTTS || slot == mediaSlotSTT || slot == mediaSlotVideo) {
		// 提供商是完整的服务配置，不能泄漏主路由或旧插槽的协议、音色到后备。
		clear(merged)
		for key, value := range service {
			merged[key] = value
		}
		for _, key := range []string{mediaParamSendMode, mediaParamMaxChars, "private_enabled", "max_duration_seconds"} {
			delete(merged, key)
			if value, ok := params[key]; ok {
				merged[key] = value
			}
		}
	}
	keyed := profile
	keyed.Config.Model = model
	route := mediaSlotRoute{Name: profile.Name, Config: profile.Config.WithDefaults(), Model: model, Params: merged, Profile: keyed}
	if builtin, ok := builtinSpeechProfileByID(profile.ID); ok {
		route.API = builtin.API
	}
	return route
}

func mediaSlotModel(binding ModelRole) string {
	if binding.ProviderID != "" {
		return strings.TrimPrefix(firstNonEmpty(binding.ModelID, binding.Model), binding.ProviderID+":")
	}
	return strings.TrimSpace(binding.Model)
}

func mediaSlotProfiles(set llm.ProfileSet, binding ModelRole) []llm.Profile {
	id := firstNonEmpty(binding.ProviderID, binding.ProfileID)
	if id == "" && binding.Group != "" {
		return set.GroupProfiles(binding.Group)
	}
	for _, profile := range set.Profiles {
		if profile.ID == id {
			return []llm.Profile{profile}
		}
	}
	return nil
}

// mediaSlotConfigured 报告插槽有没有可用的路由，工具据此决定挂不挂。
func (r *Runtime) mediaSlotConfigured(ctx context.Context, slot string) bool {
	return len(r.mediaSlotRoutes(ctx, slot)) > 0
}

var errMediaSlotNotConfigured = errors.New("模型分配里没有配置这个插槽")

// runMediaSlot 按路由顺序调用，失败了换下一条。调用方取消和内容被拒不换：
// 前者没人在等了，后者换一家多半照样被拒，只会多扣一次钱。视频任务一旦可能已经
// 在服务端建好（llm.VideoJobMayBeBilled），也不换：再提交一遍就是两份钱，只如实报错。
// mediaRouteNoter 给 runMediaSlot 记每条路由的成败，见 noteRouteCall。
func (r *Runtime) mediaRouteNoter(ctx context.Context, slot string) func(mediaSlotRoute, error) {
	return func(route mediaSlotRoute, err error) {
		r.noteRouteCall(ctx, slot, route.Profile, err, err != nil && llm.MediaErrorKindOf(err) == llm.MediaErrorContentPolicy)
	}
}

func runMediaSlot[T any](ctx context.Context, routes []mediaSlotRoute, label string, note func(mediaSlotRoute, error), call func(mediaSlotRoute) (T, error)) (T, mediaSlotRoute, error) {
	var zero T
	if len(routes) == 0 {
		return zero, mediaSlotRoute{}, fmt.Errorf("%s：%w", label, errMediaSlotNotConfigured)
	}
	var errs []error
	for _, route := range routes {
		if err := ctx.Err(); err != nil {
			return zero, route, err
		}
		result, err := call(route)
		if note != nil {
			note(route, err)
		}
		if err == nil {
			return result, route, nil
		}
		if errors.Is(err, context.Canceled) {
			return zero, route, err
		}
		errs = append(errs, fmt.Errorf("%s %s 调用失败：%w", label, route.label(), err))
		if llm.MediaErrorKindOf(err) == llm.MediaErrorContentPolicy || llm.VideoJobMayBeBilled(err) {
			break
		}
	}
	return zero, mediaSlotRoute{}, errors.Join(errs...)
}

func (r *Runtime) recordMediaSlotUsage(ctx context.Context, route mediaSlotRoute, purpose string, started time.Time) {
	var event MessageEvent
	if state := llmUsageFromContext(ctx); state != nil {
		event = state.event
	}
	r.recordLLMUsage(ctx, event, route.Config.Provider, route.Model, llm.Usage{}, purpose, time.Since(started), 0)
}

// synthesizeSpeech 用语音合成插槽把文字合成为音频。format 非空时盖过插槽上的格式，
// 给那些只收得下某种格式的调用方用。
func (r *Runtime) synthesizeSpeech(ctx context.Context, text, format string) (*llm.SpeechResponse, error) {
	return r.synthesizeSpeechWithStyle(ctx, text, format, "")
}

func (r *Runtime) synthesizeSpeechWithStyle(ctx context.Context, text, format, style string) (*llm.SpeechResponse, error) {
	resp, _, err := runMediaSlot(ctx, r.resolveMediaSlotRoutes(ctx, mediaSlotTTS, true), "语音合成", r.mediaRouteNoter(ctx, mediaSlotTTS), func(route mediaSlotRoute) (*llm.SpeechResponse, error) {
		started := time.Now()
		instructions := firstNonEmpty(strings.TrimSpace(style), route.param(mediaParamInstructions))
		resp, err := r.synthesizeRouteSpeech(ctx, route, llm.SpeechRequest{
			API:          route.speechAPI(),
			Model:        route.Model,
			Input:        text,
			Voice:        route.param(mediaParamVoice),
			Format:       firstNonEmpty(format, route.param(mediaParamFormat)),
			Speed:        route.paramFloat(mediaParamSpeed),
			Instructions: instructions,
			Timeout:      route.paramSeconds(mediaParamTimeout),
			Options:      route.Params,
		})
		if err == nil {
			r.recordMediaSlotUsage(ctx, route, "tts", started)
		}
		return resp, err
	})
	return resp, err
}

// transcribeAudio 用语音识别插槽转写一段音频。language 非空时盖过插槽上的语言。
// 返回实际应答的那条路由：后备顶上时，缓存和记录要记在后备的模型名下。
func (r *Runtime) transcribeAudio(ctx context.Context, audio []byte, filename, language string) (*llm.TranscriptionResponse, mediaSlotRoute, error) {
	return runMediaSlot(ctx, r.resolveMediaSlotRoutes(ctx, mediaSlotSTT, true), "语音识别", r.mediaRouteNoter(ctx, mediaSlotSTT), func(route mediaSlotRoute) (*llm.TranscriptionResponse, error) {
		started := time.Now()
		if route.speechAPI() == llm.SpeechAPIWhisperCLI {
			resp, err := transcribeWithWhisperCLI(ctx, route, audio, r.localVoiceEngine())
			if err == nil {
				r.recordMediaSlotUsage(ctx, route, "stt", started)
			}
			return resp, err
		}
		resp, err := llm.TranscribeAudio(ctx, route.Config, llm.TranscriptionRequest{
			API:      route.speechAPI(),
			Model:    route.Model,
			Audio:    audio,
			Filename: filename,
			Language: firstNonEmpty(language, route.param(mediaParamLanguage)),
			Prompt:   route.param(mediaParamPrompt),
			Timeout:  route.paramSeconds(mediaParamTimeout),
		})
		if err == nil {
			r.recordMediaSlotUsage(ctx, route, "stt", started)
		}
		return resp, err
	})
}

// defaultVideoSlotTimeout 是插槽没配总时限时，一个视频任务从提交到取回成品的上限。
const defaultVideoSlotTimeout = 10 * time.Minute

func (route mediaSlotRoute) videoJobTimeout() time.Duration {
	if timeout := route.paramSeconds(mediaParamTimeout); timeout > 0 {
		return timeout
	}
	return defaultVideoSlotTimeout
}

// videoGenerator 按路由参数里的「接口」建客户端。接口格式、自定义模板都是提供商的
// 视频服务参数，每个后备用自己的；旧配置写在插槽参数里的照旧生效。
func (route mediaSlotRoute) videoGenerator() (llm.VideoGenerator, error) {
	api := llm.VideoAPI(strings.ToLower(route.param(mediaParamAPI)))
	if api != llm.VideoAPICustom {
		return llm.NewVideoGenerator(route.Config, api, 0)
	}
	spec, err := llm.VideoTaskSpecFromParams(route.Params)
	if err != nil {
		return nil, err
	}
	return llm.NewVideoTaskGenerator(route.Config, spec, 0)
}

// generateVideo 用视频生成插槽跑完一个异步任务，返回成品和实际用到的路由。
func (r *Runtime) generateVideo(ctx context.Context, req llm.VideoGenerateRequest, onProgress func(llm.VideoJob)) (*llm.VideoResult, mediaSlotRoute, error) {
	return runMediaSlot(ctx, r.resolveMediaSlotRoutes(ctx, mediaSlotVideo, true), "视频生成", r.mediaRouteNoter(ctx, mediaSlotVideo), func(route mediaSlotRoute) (*llm.VideoResult, error) {
		generator, err := route.videoGenerator()
		if err != nil {
			return nil, err
		}
		request := req
		request.Model = route.Model
		if request.Size == "" {
			request.Size = route.param(mediaParamSize)
			// 模型自己点了尺寸就按它推比例；插槽的比例只是默认值。
			request.Ratio = route.param(mediaParamRatio)
		}
		// 分辨率档位是厂商的固定写法（MiniMax 的 768P），从尺寸推不出来，插槽填了就用。
		request.Resolution = route.param(mediaParamResolution)
		if request.Seconds == 0 {
			request.Seconds = route.paramInt(mediaParamSeconds)
		}
		started := time.Now()
		result, err := llm.GenerateVideo(ctx, generator, request, llm.VideoPollOptions{
			Interval:   route.paramSeconds(mediaParamPollInterval),
			Timeout:    route.videoJobTimeout(),
			OnProgress: onProgress,
		})
		// 任务受理之后不管结果如何都记一次：失败、超时的任务照样花了钱，只记成功的
		// 话群额度就挡不住一个反复失败的高价任务。
		if err == nil || llm.VideoJobMayBeBilled(err) {
			r.recordMediaSlotUsage(ctx, route, "video_generate", started)
		}
		return result, err
	})
}
