// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	OneBotTransportReverseWS = "reverse_ws"
	OneBotTransportForwardWS = "forward_ws"
	OneBotTransportHTTP      = "http"
)

type OneBotConfig struct {
	HTTPSecret  string
	Endpoint    string
	AccessToken string
}

type OneBotChannel struct {
	cfg     OneBotConfig
	dialer  *websocket.Dialer
	connMu  sync.RWMutex
	writeMu sync.Mutex
	conn    *websocket.Conn
	status  ChannelStatus
	pending sync.Map
	closed  chan struct{}
}

func (c *OneBotChannel) OutboundBackoffEnabled() bool { return true }

type callResult struct {
	data map[string]any
	err  error
}

type oneBotEnvelope struct {
	Time        int64  `json:"time,omitempty"`
	SelfID      any    `json:"self_id,omitempty"`
	PostType    string `json:"post_type,omitempty"`
	MessageType string `json:"message_type,omitempty"`
	SubType     string `json:"sub_type,omitempty"`
	NoticeType  string `json:"notice_type,omitempty"`
	RequestType string `json:"request_type,omitempty"`
	Comment     string `json:"comment,omitempty"`
	Flag        string `json:"flag,omitempty"`
	MessageID   any    `json:"message_id,omitempty"`
	MessageSeq  any    `json:"message_seq,omitempty"`
	UserID      any    `json:"user_id,omitempty"`
	GroupID     any    `json:"group_id,omitempty"`
	OperatorID  any    `json:"operator_id,omitempty"`
	TargetID    any    `json:"target_id,omitempty"`
	// Duration 是 group_ban 通知的禁言秒数。
	Duration   any             `json:"duration,omitempty"`
	Message    json.RawMessage `json:"message,omitempty"`
	RawMessage string          `json:"raw_message,omitempty"`
	// Likes 和 IsAdd 是贴表情通知（group_msg_emoji_like）的字段：
	// 谁给哪条消息贴上或取消了哪个表情。
	Likes []struct {
		EmojiID any `json:"emoji_id"`
	} `json:"likes,omitempty"`
	IsAdd  *bool `json:"is_add,omitempty"`
	Sender struct {
		Nickname string `json:"nickname,omitempty"`
		Card     string `json:"card,omitempty"`
		Role     string `json:"role,omitempty"`
		Level    any    `json:"level,omitempty"`
		Title    string `json:"title,omitempty"`
		// IsRobot 少数实现会直接放在消息的 sender 里；没有时靠成员资料补（见 memberCache.RobotFor）。
		IsRobot any `json:"is_robot,omitempty"`
	} `json:"sender,omitempty"`

	Echo    string `json:"echo,omitempty"`
	Status  any    `json:"status,omitempty"`
	RetCode int    `json:"retcode,omitempty"`
	Data    any    `json:"data,omitempty"`
	Wording string `json:"wording,omitempty"`

	// 与标准 OneBot v11 字段分开的可选外部标识扩展（见 onebot_external_id.go）。
	oneBotExternalIDs
}

// NewOneBotChannel 创建正向 OneBot WebSocket channel。
func NewOneBotChannel(cfg OneBotConfig) *OneBotChannel {
	return &OneBotChannel{
		cfg:    cfg,
		dialer: websocket.DefaultDialer,
		status: ChannelStatus{
			AccessTokenConfigured: strings.TrimSpace(cfg.AccessToken) != "",
			Endpoint:              cfg.Endpoint,
			UpdatedAt:             time.Now(),
		},
		closed: make(chan struct{}),
	}
}

// OneBotEndpointOrigin 从 OneBot 接入端地址解析出 http(s) 源（协议 + 主机名，
// 不含端口和路径）：ws→http、wss→https，http/https 原样。正向 ws / HTTP 接入
// 没有入站握手，媒体回源地址推断不了「对端用哪个地址连到了本服务」，只能以
// 配置里这个「本服务连得通接入端」的主机回推——同机或容器（host.docker.internal）
// 部署时它同样回源得到本服务。端口由调用方按本服务实际监听端口补；解析不出
// 主机名时返回空串。
func OneBotEndpointOrigin(endpoint string) string {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	switch scheme {
	case "ws":
		scheme = "http"
	case "wss":
		scheme = "https"
	case "http", "https":
	default:
		return ""
	}
	return scheme + "://" + parsed.Hostname()
}

// ConnectionOrigin 返回按正向 ws 配置地址推导的 http(s) 源（不含端口）。
// 正向 ws 是 Diana 主动外连，没有入站握手可查，这里退而用接入端地址回推；
// 与反向 ws 的同名方法同一约定，供 LocalMediaStore 的 origin provider 串在同
// 一条兜底链里。
func (c *OneBotChannel) ConnectionOrigin() string {
	// cfg 构造后不再变更（Connect 同样不加锁直读），这里直接读。
	return OneBotEndpointOrigin(c.cfg.Endpoint)
}

// Connect 主动连接 OneBot WebSocket 并读取事件。
func (c *OneBotChannel) Connect(ctx context.Context, handler EventHandler) error {
	if strings.TrimSpace(c.cfg.Endpoint) == "" {
		return ErrMissingOneBotEndpoint
	}

	header := http.Header{}
	if c.cfg.AccessToken != "" {
		// 正向 WebSocket 连接时 token 放在 Authorization 里，兼容常见 OneBot 客户端配置。
		header.Set("Authorization", "Bearer "+c.cfg.AccessToken)
	}

	conn, _, err := c.dialer.DialContext(ctx, c.cfg.Endpoint, header)
	if err != nil {
		c.setStatus(false, "", err.Error())
		return err
	}

	conn.SetReadLimit(maxOneBotWebSocketFrameBytes)
	refresh, stopKeepalive := startOneBotKeepalive(conn, &c.writeMu)
	defer stopKeepalive()
	stopCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopCancel()
	defer conn.Close()
	c.connMu.Lock()
	if c.conn != nil {
		// 重新连接成功后关闭旧连接，避免两个 read loop 同时消费事件。
		_ = c.conn.Close()
	}
	c.conn = conn
	c.status.ConnectionEpoch++
	c.connMu.Unlock()
	c.setStatus(true, "", "")
	defer func() {
		c.connMu.Lock()
		if c.conn == conn {
			c.conn = nil
			c.status.Connected = false
			c.status.UpdatedAt = time.Now()
		}
		c.connMu.Unlock()
		c.pending.Range(func(key, value any) bool {
			if result, ok := c.pending.LoadAndDelete(key); ok {
				select {
				case result.(chan callResult) <- callResult{err: errOneBotDisconnectedAwaitingResponse}:
				default:
				}
			}
			return true
		})
	}()

	for {
		select {
		case <-ctx.Done():
			_ = conn.Close()
			return ctx.Err()
		case <-c.closed:
			return nil
		default:
		}

		_, data, err := conn.ReadMessage()
		if err != nil {
			c.setStatus(false, c.Status().SelfID, oneBotReadError(err))
			return err
		}
		refresh()
		if err := c.handleFrame(ctx, handler, data); err != nil {
			c.setStatus(c.Status().Connected, c.Status().SelfID, err.Error())
		}
	}
}

// Send 通过 OneBot API 发送私聊或群聊消息。
func (c *OneBotChannel) Send(ctx context.Context, msg OutgoingMessage) error {
	_, err := c.SendWithResult(ctx, msg)
	return err
}

// SendWithResult sends a message and preserves the OneBot response message_id.
func (c *OneBotChannel) SendWithResult(ctx context.Context, msg OutgoingMessage) (map[string]any, error) {
	return sendOneBotMessage(ctx, msg, c.CallAPI)
}

func sendOneBotMessage(ctx context.Context, msg OutgoingMessage, call func(context.Context, string, map[string]any) (map[string]any, error)) (map[string]any, error) {
	if strings.TrimSpace(msg.Text) == "" && len(msg.Segments) == 0 && len(msg.ImageURLs) == 0 && len(msg.VideoURLs) == 0 && len(msg.AudioURLs) == 0 {
		return nil, nil
	}
	parts := splitOneBotStandaloneMedia(buildOutgoingSegments(msg))
	var first map[string]any
	for index, part := range parts {
		result, err := sendOneBotSegments(ctx, msg, part, call)
		if err != nil {
			if index > 0 {
				// 前面几条已经发出去了，整条重试会把它们再发一遍。
				return first, fmt.Errorf("%w: %d/%d parts sent before failure: %w", errOutboundPermanentRejection, index, len(parts), err)
			}
			return nil, err
		}
		if index == 0 {
			first = result
		}
	}
	return first, nil
}

// splitOneBotStandaloneMedia 把视频、语音、文件拆成单独的消息。
//
// QQ 不允许这几种段和别的内容同条发送：NapCat 会在接入端自己拆开，SnowLuma 则整条
// 拒收（message element "video" must be the only segment in a message）。10/21 线上
// 一条渲染出的视频因为带着 reply 段被拒，只能退回群文件上传。这里在发出前就拆好：
// 正文（连同 reply、at）一条，每个独立媒体各一条；只有独立媒体时，引用和 @ 没有
// 可以依附的正文，直接丢掉，媒体照常发。
func splitOneBotStandaloneMedia(segments []map[string]any) [][]map[string]any {
	var rest, standalone []map[string]any
	for _, segment := range segments {
		if kind, _ := segment["type"].(string); outboundStandaloneMedia[kind] {
			standalone = append(standalone, segment)
			continue
		}
		rest = append(rest, segment)
	}
	if len(standalone) == 0 {
		return [][]map[string]any{segments}
	}
	parts := make([][]map[string]any, 0, 1+len(standalone))
	if oneBotSegmentsHaveContent(rest) {
		parts = append(parts, rest)
	}
	for _, segment := range standalone {
		parts = append(parts, []map[string]any{segment})
	}
	return parts
}

// oneBotSegmentsHaveContent 判断拆掉独立媒体后剩下的部分还值不值得单独发一条。
// 只剩 reply、at 和空白时不发：那是一条看不出内容的空引用。
func oneBotSegmentsHaveContent(segments []map[string]any) bool {
	for _, segment := range segments {
		kind, data := oneBotSegmentTypeData(segment)
		switch kind {
		case "reply", "at":
			continue
		case "text":
			if strings.TrimSpace(data["text"]) != "" {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func sendOneBotSegments(ctx context.Context, msg OutgoingMessage, segments []map[string]any, call func(context.Context, string, map[string]any) (map[string]any, error)) (map[string]any, error) {
	params := map[string]any{"message": segments}
	action := "send_private_msg"
	if msg.GroupID != "" {
		action = "send_group_msg"
		groupID, err := strconv.ParseInt(msg.GroupID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("diana: invalid group id %q", msg.GroupID)
		}
		params["group_id"] = groupID
	} else {
		userID, err := strconv.ParseInt(msg.UserID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("diana: invalid user id %q", msg.UserID)
		}
		params["user_id"] = userID
		// 临时会话：对方不是好友时，send_private_msg 要带上共同群的 group_id 才
		// 发得出去。只有调用方确认过不是好友才会填，所以这里不再判一次。
		if temp := strings.TrimSpace(msg.TempSessionGroupID); temp != "" {
			groupID, err := strconv.ParseInt(temp, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("diana: invalid temp session group id %q", temp)
			}
			params["group_id"] = groupID
		}
	}
	return call(ctx, action, params)
}

// sendOneBotInputStatus 用 set_input_status 显示「对方正在输入」。
// 该扩展只对私聊生效，群聊直接跳过。
func sendOneBotInputStatus(ctx context.Context, msg OutgoingMessage, action string, call func(context.Context, string, map[string]any) (map[string]any, error)) error {
	if strings.TrimSpace(msg.GroupID) != "" || strings.TrimSpace(action) != "typing" {
		return nil
	}
	userID, err := strconv.ParseInt(strings.TrimSpace(msg.UserID), 10, 64)
	if err != nil {
		return fmt.Errorf("diana: invalid user id %q", msg.UserID)
	}
	_, err = call(ctx, "set_input_status", map[string]any{"user_id": userID, "event_type": 1})
	return err
}

func (c *OneBotChannel) SendChatAction(ctx context.Context, msg OutgoingMessage, action string) error {
	return sendOneBotInputStatus(ctx, msg, action, c.CallAPI)
}

// mentionSegmentData 组 at 段的 data。知道昵称就带上 name：接入端渲染 @ 时从
// 自己的群成员缓存取名字，刚入群的人还不在缓存里，只会被写成 @QQ号。
func mentionSegmentData(userID string, names map[string]string) map[string]string {
	data := map[string]string{"qq": userID}
	if name := strings.TrimSpace(names[userID]); name != "" {
		data["name"] = name
	}
	return data
}

// buildOutgoingSegments 将回复消息转换为 OneBot segment 列表。
func buildOutgoingSegments(msg OutgoingMessage) []map[string]any {
	segments := make([]map[string]any, 0, 3+len(msg.ImageURLs)+len(msg.VideoURLs))
	if msg.ReplyMessageID != "" {
		// 群聊回复先带 reply，再 at 原发送者，接入端会按 OneBot segment 顺序发送。
		segments = append(segments, map[string]any{
			"type": "reply",
			"data": map[string]string{"id": msg.ReplyMessageID},
		})
	}
	if msg.MentionUserID != "" {
		segments = append(segments, map[string]any{
			"type": "at",
			"data": mentionSegmentData(msg.MentionUserID, msg.MentionNames),
		})
		segments = append(segments, map[string]any{
			"type": "text",
			"data": map[string]string{"text": " "},
		})
	}
	if len(msg.Segments) > 0 {
		for _, segment := range sendableOneBotSegments(msg.Segments) {
			segmentType := strings.TrimSpace(segment.Type)
			if segmentType == "" || segmentType == "notice" {
				continue
			}
			data := cloneSegmentData(segment.Data)
			if (segmentType == "image" || segmentType == "video") && strings.TrimSpace(data["cached_file"]) != "" {
				data["file"] = data["cached_file"]
			}
			segments = append(segments, map[string]any{"type": segmentType, "data": data})
		}
		return segments
	}
	if msg.ImagesFirst {
		segments = appendOutgoingImageSegments(segments, msg.ImageURLs, msg.ImagesAsStickers)
	}
	if msg.Text != "" {
		if msg.LiteralText {
			segments = append(segments, map[string]any{
				"type": "text",
				"data": map[string]string{"text": msg.Text},
			})
		} else {
			for _, segment := range sendableOneBotSegments(textToOneBotSegments(msg.Text, !msg.NoPlainAtMentions)) {
				segments = append(segments, map[string]any{
					"type": segment.Type,
					"data": segment.Data,
				})
			}
		}
	}
	if !msg.ImagesFirst {
		segments = appendOutgoingImageSegments(segments, msg.ImageURLs, msg.ImagesAsStickers)
	}
	for _, videoURL := range msg.VideoURLs {
		videoURL = videoFileForOutgoingSegment(videoURL)
		if videoURL == "" {
			continue
		}
		segments = append(segments, map[string]any{
			"type": "video",
			"data": map[string]string{"file": videoURL},
		})
	}
	for _, audio := range msg.AudioURLs {
		if audio = strings.TrimSpace(audio); audio != "" {
			segments = append(segments, map[string]any{"type": "record", "data": map[string]string{"file": audio}})
		}
	}
	return segments
}

// sendableOneBotSegments 丢掉接入端一定会拒收的段，其余原样保留。
//
// at 的 qq、reply 的 id 在 NapCat 那边是数字字段，混进一个非数字值，整条消息都会被
// 拒（numeric message segment field must contain only an integer），同一条回复里的
// 正文也跟着没了。提及标记在 normalizeOutgoingMentions 里已经按 mentionIDAcceptable
// 筛过，模型直接手写的 CQ 码却不经过那一步：9/20 那条 [CQ:at,qq=im_current_user_…]
// 别名少写了一位，restoreText 认不出，原样进了 at 段，整条回复被拒。
//
// 处理和提及标记一致：整段丢掉，不降级成纯文本。别名当正文发出去既点不动，又把内部
// 标识露给群友；少一个 @ 句子照样完整。只在出站用，入站解析仍由 CQToSegments 原样保留。
func sendableOneBotSegments(segments []MessageSegment) []MessageSegment {
	out := make([]MessageSegment, 0, len(segments))
	trimSpacer := false
	for _, segment := range segments {
		if trimSpacer && segment.Type == "text" {
			trimSpacer = false
			// 提及后面那个空格是给 @ 和正文分隔用的，@ 没了它就成了多余的缩进。
			text := segment.Data["text"]
			if strings.HasPrefix(text, " ") {
				if text == " " {
					continue
				}
				data := cloneSegmentData(segment.Data)
				data["text"] = text[1:]
				segment = MessageSegment{Type: segment.Type, Data: data}
			}
		}
		trimSpacer = false
		if oneBotSegmentSendable(segment) {
			out = append(out, segment)
			continue
		}
		log.Printf("diana dropped unsendable onebot segment: type=%s data=%v", segment.Type, segment.Data)
		trimSpacer = segment.Type == "at"
	}
	return out
}

// oneBotSegmentSendable 检查段里的数字字段是不是真是数字。
func oneBotSegmentSendable(segment MessageSegment) bool {
	switch segment.Type {
	case "at":
		qq := segment.Data["qq"]
		return qq == "all" || numericChatID(qq)
	case "reply":
		return validOutgoingReplyMessageID(segment.Data["id"])
	case "poke":
		for _, key := range []string{"qq", "id"} {
			if value, ok := segment.Data[key]; ok && !numericChatID(value) {
				return false
			}
		}
	}
	return true
}

func buildForwardOutgoingSegments(msg OutgoingMessage) []map[string]any {
	msg.MentionUserID = ""
	segments := buildOutgoingSegments(msg)
	filtered := make([]map[string]any, 0, len(segments))
	for _, segment := range segments {
		if segment["type"] == "at" {
			continue
		}
		filtered = append(filtered, segment)
	}
	return filtered
}

// asStickers 为 true 时按 QQ 表情包的形状发，和 stickerOutgoingMessage 一致。
func appendOutgoingImageSegments(segments []map[string]any, imageURLs []string, asStickers bool) []map[string]any {
	for _, imageURL := range imageURLs {
		imageURL = imageFileForOutgoingSegment(imageURL)
		if imageURL == "" {
			continue
		}
		data := map[string]string{"file": imageURL}
		if asStickers {
			data["sub_type"] = "1"
			data["summary"] = "[动画表情]"
		}
		segments = append(segments, map[string]any{"type": "image", "data": data})
	}
	return segments
}

func imageFileForOutgoingSegment(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if strings.HasPrefix(value, "data:image/") {
		if _, data, ok := strings.Cut(value, ","); ok && strings.TrimSpace(data) != "" {
			return "base64://" + strings.TrimSpace(data)
		}
		return ""
	}
	return value
}

func videoFileForOutgoingSegment(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if filepath.IsAbs(value) {
		return "file://" + value
	}
	return value
}

func buildForwardNodes(chunks []string, senderName string, senderUIN string) []map[string]any {
	nodes := make([]map[string]any, 0, len(chunks))
	for _, chunk := range chunks {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" {
			continue
		}
		nodes = append(nodes, map[string]any{
			"type": "node",
			"data": map[string]any{
				"name":    senderName,
				"uin":     senderUIN,
				"content": buildForwardOutgoingSegments(OutgoingMessage{Text: chunk}),
			},
		})
	}
	return nodes
}

var oneBotEchoSeq atomic.Uint64

// newOneBotEcho 给一次 action 调用生成 echo。只用时间戳会撞：macOS 的时钟只到
// 微秒，连接一就绪几条排队的投递同时发出，两条拿到同一个 echo，pending 里后一个
// 盖掉前一个，前一个再也收不到回执，只能干等到超时、被当成结果不明。
func newOneBotEcho() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36) + "-" + strconv.FormatUint(oneBotEchoSeq.Add(1), 36)
}

// CallAPI 发送 OneBot action 并等待 echo 响应。
func (c *OneBotChannel) CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
	ctx, cancel := withOneBotCallTimeout(ctx, oneBotCallTimeout(action, params, oneBotTextActionTimeout))
	defer cancel()
	c.connMu.RLock()
	conn := c.conn
	c.connMu.RUnlock()
	if conn == nil {
		return nil, newChannelNotConnectedError("diana: onebot websocket is not connected")
	}

	echo := newOneBotEcho()
	resultCh := make(chan callResult, 1)
	// OneBot API 调用通过 echo 关联异步返回；pending map 等待 read loop 解析响应。
	c.pending.Store(echo, resultCh)
	defer c.pending.Delete(echo)

	req := map[string]any{
		"action": action,
		"params": params,
		"echo":   echo,
	}
	if err := writeOneBotJSON(ctx, conn, &c.writeMu, req); err != nil {
		return nil, err
	}
	// 写出去之后再超时，接入端可能已经执行了：交给调用方去确认，不能直接重发。
	return oneBotAwaitResponse(ctx, action, resultCh)
}

// Status 返回 OneBot channel 当前连接状态。
func (c *OneBotChannel) Status() ChannelStatus {
	c.connMu.RLock()
	defer c.connMu.RUnlock()
	return c.status
}

// Close 关闭 OneBot WebSocket 连接。
func (c *OneBotChannel) Close() error {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	select {
	case <-c.closed:
	default:
		close(c.closed)
	}

	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	c.status.Connected = false
	c.status.UpdatedAt = time.Now()
	return err
}

// handleFrame 解析单帧 OneBot 数据并分发响应或事件。
func (c *OneBotChannel) handleFrame(ctx context.Context, handler EventHandler, data []byte) error {
	var envelope oneBotEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}
	if envelope.Echo != "" {
		// 带 echo 的帧是 API 调用响应，不再当作消息事件处理。
		c.resolveCall(envelope)
		return nil
	}
	if envelope.PostType == "meta_event" {
		if selfID := stringifyID(envelope.SelfID); selfID != "" {
			c.setStatus(true, selfID, "")
		}
		return nil
	}
	if !oneBotDispatchedPostType(envelope.PostType) {
		// 其它未知事件当前不进入机器人处理链路。
		return nil
	}

	event := messageEventFromEnvelope(envelope)
	if event.Kind == "" {
		return nil
	}
	if event.SelfID != "" {
		c.setStatus(true, event.SelfID, "")
	}
	if handler == nil {
		return nil
	}
	go func() {
		defer recoverGoroutinePanic("onebot.go:396")
		if err := handler(ctx, event); err != nil {
			c.setStatus(c.Status().Connected, c.Status().SelfID, err.Error())
		}
	}()
	return nil
}

// resolveCall 根据 echo 唤醒等待中的 API 调用。
func (c *OneBotChannel) resolveCall(envelope oneBotEnvelope) {
	// 和反向连接一样，API 响应不能阻塞唯一的 WebSocket 读循环。原子移除 echo 后
	// 非阻塞投递，重复响应或调用方超时都只会丢掉这一帧，不会让后续事件断流。
	value, ok := c.pending.LoadAndDelete(envelope.Echo)
	if !ok {
		return
	}
	resultCh, ok := value.(chan callResult)
	if !ok {
		return
	}
	result := callResult{data: oneBotDataMap(envelope.Data)}
	if !envelopeStatusOK(envelope) {
		// 不同 OneBot 实现错误字段不一致，尽量取 wording/message/body，最后再拼状态码。
		message := envelope.Wording
		if message == "" {
			message = oneBotErrorMessage(envelope)
		}
		if message == "" {
			message = fmt.Sprintf("onebot api failed: status=%s retcode=%d", envelopeStatusText(envelope.Status), envelope.RetCode)
		}
		result = callResult{err: &oneBotActionError{retCode: envelope.RetCode, message: message}}
	}
	select {
	case resultCh <- result:
	default:
		// 通道已满说明调用方已经拿到结果或不再等待；丢弃重复/过期响应。
	}
}

func oneBotDataMap(data any) map[string]any {
	switch value := data.(type) {
	case nil:
		return nil
	case map[string]any:
		return value
	case []any:
		return map[string]any{"items": value, "list": value}
	default:
		return map[string]any{"value": value}
	}
}

// oneBotErrorMessage 从 OneBot 响应中提取错误信息。
func oneBotErrorMessage(envelope oneBotEnvelope) string {
	message := envelope.Wording
	if message != "" {
		return message
	}
	var messageText string
	if err := json.Unmarshal(envelope.Message, &messageText); err == nil {
		return messageText
	}
	if len(envelope.Message) > 0 {
		return string(envelope.Message)
	}
	return fmt.Sprintf("onebot api failed: status=%s retcode=%d", envelopeStatusText(envelope.Status), envelope.RetCode)
}

// envelopeStatusOK 判断 OneBot API 响应是否成功。
func envelopeStatusOK(envelope oneBotEnvelope) bool {
	if envelope.RetCode == 0 {
		return true
	}
	// 部分实现的响应会给 status=ok 但 retcode 不稳定，这里兼容 status 字符串。
	status, ok := envelope.Status.(string)
	return ok && strings.EqualFold(status, "ok")
}

// envelopeStatusText 将 OneBot status 字段转换为文本。
func envelopeStatusText(status any) string {
	switch value := status.(type) {
	case nil:
		return ""
	case string:
		return value
	default:
		data, err := json.Marshal(value)
		if err == nil {
			return string(data)
		}
		return fmt.Sprint(value)
	}
}

// setStatus 更新 OneBot channel 状态快照。
func (c *OneBotChannel) setStatus(connected bool, selfID string, lastError string) {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	c.status = ChannelStatus{
		Connected: connected,
		Endpoint:  c.cfg.Endpoint,
		SelfID:    selfID,
		LastError: lastError,
		UpdatedAt: time.Now(),
	}
}

// messageEventFromEnvelope 将 OneBot 原始 envelope 转换为内部事件。
func messageEventFromEnvelope(envelope oneBotEnvelope) MessageEvent {
	if envelope.PostType == "request" {
		return oneBotRequestMessageEvent(envelope)
	}
	if envelope.PostType == "notice" {
		// notice 没有正文，只保留群/用户/子类型供欢迎语等逻辑判断。
		subType := firstNonEmpty(envelope.NoticeType, envelope.SubType)
		// notify 类通知的有效子类型在 sub_type 里（poke/lucky_king/honor），
		// notice_type 只是一层壳；不展开的话戳一戳和抢红包王长得一模一样。
		if subType == "notify" && strings.TrimSpace(envelope.SubType) != "" {
			subType = envelope.SubType
		}
		messageID := firstNonEmpty(stringifyID(envelope.MessageID), stringifyID(envelope.TargetID))
		if subType == "group_msg_emoji_like" {
			return oneBotEmojiLikeEvent(envelope, messageID)
		}
		userID := stringifyID(envelope.UserID)
		groupID := stringifyID(envelope.GroupID)
		return MessageEvent{
			Kind:            EventKindNotice,
			SubType:         subType,
			Time:            envelope.Time,
			SelfID:          stringifyID(envelope.SelfID),
			UserID:          userID,
			ExternalUserID:  envelope.resolveUserID(userID),
			TargetID:        stringifyID(envelope.TargetID),
			OperatorID:      stringifyID(envelope.OperatorID),
			GroupID:         groupID,
			ExternalGroupID: envelope.resolveGroupID(groupID),
			MessageID:       messageID,
			MessageType:     envelope.MessageType,
			Segments:        noticeSegmentsFromEnvelope(envelope, subType, messageID),
		}
	}
	kind := EventKindPrivate
	if envelope.MessageType == "group" {
		kind = EventKindGroup
	}
	if envelope.MessageType != "private" && envelope.MessageType != "group" {
		return MessageEvent{}
	}

	segments := parseOneBotMessage(envelope.Message, envelope.RawMessage)
	rawMessage := envelope.RawMessage
	if rawMessage == "" {
		// 有些实现只给 message segment，没有 raw_message，需要反向拼成人可读文本。
		rawMessage = PlainText(segments)
	}
	selfID := stringifyID(envelope.SelfID)
	userID := stringifyID(envelope.UserID)
	groupID := stringifyID(envelope.GroupID)
	event := MessageEvent{
		Kind:             kind,
		SubType:          envelope.SubType,
		Time:             envelope.Time,
		SelfID:           selfID,
		UserID:           userID,
		ExternalUserID:   envelope.resolveUserID(userID),
		GroupID:          groupID,
		ExternalGroupID:  envelope.resolveGroupID(groupID),
		MessageID:        stringifyID(envelope.MessageID),
		MessageSeq:       stringifyID(envelope.MessageSeq),
		MessageType:      envelope.MessageType,
		RawMessage:       rawMessage,
		Segments:         segments,
		SenderName:       envelope.Sender.Card,
		SenderRole:       string(NormalizeGroupRole(envelope.Sender.Role)),
		SenderLevel:      parseGroupLevel(envelope.Sender.Level),
		SenderLevelLabel: strings.TrimSpace(stringFromAny(envelope.Sender.Level)),
		SenderTitle:      strings.TrimSpace(envelope.Sender.Title),
		SenderIsBot:      senderRobotFlag(envelope.Sender.IsRobot),
	}
	if event.SenderName == "" {
		event.SenderName = envelope.Sender.Nickname
	}
	// 私聊里机器人自己消息的回推，对方在 target_id 里；确认发送结果时靠它对上会话。
	event.TargetID = stringifyID(envelope.TargetID)
	// message_sent 是接入端推回来的机器人自己发出的消息，只用来确认送达，
	// 不能当成有人发来的消息去回复。
	event.selfSent = envelope.PostType == oneBotPostTypeMessageSent
	event.ToMe = hasAt(segments, selfID)
	return event
}

// oneBotEmojiLikeEvent 把贴表情通知翻成统一的 message_reaction 通知。
// 每次只带一个表情的贴上或取消，所以按增删处理；不带 is_add 的老版本按贴上算。
func oneBotEmojiLikeEvent(envelope oneBotEnvelope, messageID string) MessageEvent {
	emojis := make([]string, 0, len(envelope.Likes))
	for _, like := range envelope.Likes {
		if id := stringifyID(like.EmojiID); id != "" {
			emojis = append(emojis, id)
		}
	}
	mode := messageReactionAdd
	if envelope.IsAdd != nil && !*envelope.IsAdd {
		mode = messageReactionRemove
	}
	userID := stringifyID(envelope.UserID)
	groupID := stringifyID(envelope.GroupID)
	return MessageEvent{
		Kind:            EventKindNotice,
		SubType:         messageReactionSubType,
		Time:            envelope.Time,
		SelfID:          stringifyID(envelope.SelfID),
		UserID:          userID,
		ExternalUserID:  envelope.resolveUserID(userID),
		GroupID:         groupID,
		ExternalGroupID: envelope.resolveGroupID(groupID),
		MessageID:       messageID,
		MessageType:     "notice",
		Segments:        []MessageSegment{messageReactionSegment(messageID, emojis, mode)},
	}
}

func noticeSegmentsFromEnvelope(envelope oneBotEnvelope, subType string, messageID string) []MessageSegment {
	data := map[string]string{}
	add := func(key string, value string) {
		if value = strings.TrimSpace(value); value != "" {
			data[key] = value
		}
	}
	add("notice_type", subType)
	add("sub_type", envelope.SubType)
	add("message_id", messageID)
	add("target_id", stringifyID(envelope.TargetID))
	add("operator_id", stringifyID(envelope.OperatorID))
	add("duration", stringifyID(envelope.Duration))
	if len(data) == 0 {
		return nil
	}
	return []MessageSegment{{Type: "notice", Data: data}}
}

// parseOneBotMessage 解析 OneBot message 字段为 segment 列表。
func parseOneBotMessage(raw json.RawMessage, fallback string) []MessageSegment {
	if len(raw) > 0 && string(raw) != "null" {
		var segments []MessageSegment
		if err := json.Unmarshal(raw, &segments); err == nil {
			return dropBrokenDuplicateImages(expandMarkdownImages(segments))
		}
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			// message 字段可能是 CQ 字符串，也可能是 segment 数组，两种格式都支持。
			return dropBrokenDuplicateImages(CQToSegments(text))
		}
	}
	return dropBrokenDuplicateImages(CQToSegments(fallback))
}

// stringifyID 将 OneBot 里可能为数字或字符串的 ID 统一成字符串。
func stringifyID(value any) string {
	// OneBot ID 在不同实现里可能是 number/string/json.Number，统一转成字符串避免精度/比较问题。
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatInt(int64(v), 10)
	case json.Number:
		return v.String()
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

func parseGroupLevel(value any) int {
	text := stringifyID(value)
	if len(text) >= 2 && strings.EqualFold(text[:2], "lv") {
		text = strings.TrimSpace(text[2:])
	}
	level, err := strconv.Atoi(text)
	if err != nil || level < 0 {
		return 0
	}
	return level
}

// AtMentionName 取 at 段里附带的昵称。各家 OneBot 实现字段名不一致，按群名片、
// 昵称的优先级依次取。
func AtMentionName(segment MessageSegment) string {
	return strings.TrimSpace(firstNonEmpty(segment.Data["name"], segment.Data["card"], segment.Data["nickname"]))
}

// AtMentionText 把一次提及渲染成可读文本。只有账号时退回「@号码」——光一串数字
// 看不出提到了谁，但没有昵称可用时也只能如此。
func AtMentionText(qq, name string) string {
	qq = strings.TrimSpace(qq)
	if name = strings.TrimSpace(name); name == "" {
		return "@" + qq
	}
	if qq == "" {
		return "@" + name
	}
	return "@" + name + "（" + qq + "）"
}

// AtMentionNameResolver 给没带昵称的 at 段补一个名字。平台自己在 at 段里给了名字
// 时不会被调用，查不到名字返回空串即可。
type AtMentionNameResolver func(userID string) string

// plainTextOptions 调整几处标记的渲染方式。零值等于 PlainText 的原行为：at 段写成
// <at name='昵称'>账号</at>，引用段写成 <quote id='ID'/>。
type plainTextOptions struct {
	// resolveName 只在 at 段自己没带昵称时被调用。
	resolveName AtMentionNameResolver
	// renderAt 换掉 at 段的渲染，优先于 resolveName。返回空串表示这一段不写出来。
	renderAt func(userID string) string
	// readableAt 把 at 段写成给人看的「@昵称（账号）」，控制台和网页聊天显示用。
	readableAt bool
	// renderReply 换掉引用段的渲染。返回空串表示这一段不写出来。
	renderReply func(messageID string) string
	// renderForward 换掉合并转发段的渲染。留空时保持 PlainText 的原行为——正文里
	// 摊出那串 resid。
	renderForward func(segment MessageSegment) string
	// displayCards 把分享卡片写成给人看的「[卡片·来源] 标题」，控制台和网页聊天显示用；
	// 默认是给模型看的 <card source="来源">标题</card>。
	displayCards bool
}

// PlainText 将 OneBot segment 列表转换为入库和给模型看的纯文本。@ 和引用照
// chatluna 写成 <at name='昵称'>账号</at>、<quote id='ID'/>：入库、内部和给模型看的
// 是同一套写法，读的时候不用再来回转换。at 段直接写成标签，不先写成「@昵称（账号）」
// 再用正则拆回：昵称自带括号（群名片「Diana（bot）」）时拆错，12-10 生产 @ 的对象
// 成了「bot」。账号和昵称本来就是 at 段里分开的两个字段。
func PlainText(segments []MessageSegment) string {
	return plainTextWithOptions(segments, plainTextOptions{})
}

// rawMessagePlainText 渲染可能带着原始 CQ 码的 RawMessage：先过 CQ 解析再走
// PlainText——模型看到的始终是消解过的形态（「@某人」「回复某条」），不给它
// 裸 [CQ:at,qq=…]、[CQ:reply,id=…] 这种串去对着里面的号码归因。
func rawMessagePlainText(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	return PlainText(CQToSegments(raw))
}

func plainTextWithOptions(segments []MessageSegment, options plainTextOptions) string {
	var builder strings.Builder
	for _, segment := range segments {
		switch segment.Type {
		case "text":
			builder.WriteString(segment.Data["text"])
		case "at":
			if qq := segment.Data["qq"]; qq != "" && qq != "all" {
				if options.renderAt != nil {
					builder.WriteString(options.renderAt(qq))
					break
				}
				name := AtMentionName(segment)
				if name == "" && options.resolveName != nil {
					name = strings.TrimSpace(options.resolveName(qq))
				}
				if options.readableAt {
					builder.WriteString(AtMentionText(qq, name))
				} else {
					builder.WriteString(chatAtTag(qq, name))
				}
				builder.WriteString(" ")
			}
		case "face":
			// 带上表情 id，模型照抄回来时发送出口能还原成真表情（见 outgoingFace）。
			builder.WriteString(mediaFaceTag(segment.Data["id"], "", firstNonEmpty(segment.Data["name"], segment.Data["text"], segment.Data["faceText"])))
		case "image":
			// 图片通过多模态 part 传递，不伪装成模型无法读取的文本。
		case "video":
			builder.WriteString(mediaTranscribedTag("video", "", segment))
		case "record":
			if transcript := strings.TrimSpace(segment.Data[voiceSTTTranscriptKey]); transcript != "" {
				builder.WriteString(mediaVoiceTag(transcript))
			} else {
				builder.WriteString(mediaTagVoice)
			}
		case "file":
			// 文件段只放摘要文本，真正文件读取交给文件解析插件处理。
			name := firstNonEmpty(segment.Data["name"], segment.Data["file"], segment.Data["filename"])
			builder.WriteString(mediaTranscribedTag("file", xmlAttr("name", name), segment))
		case "reply":
			if id := segment.Data["id"]; id != "" {
				if options.renderReply != nil {
					builder.WriteString(options.renderReply(id))
					break
				}
				builder.WriteString(replyMarkerFor(id))
			}
		case "forward":
			if options.renderForward != nil {
				builder.WriteString(options.renderForward(segment))
				break
			}
			if summary := strings.TrimSpace(segment.Data["summary"]); summary != "" {
				builder.WriteString(summary)
			} else if id := firstNonEmpty(segment.Data["id"], segment.Data["resid"], segment.Data["forward_id"]); id != "" {
				builder.WriteString(mediaForwardTag(id))
			} else {
				builder.WriteString(mediaTagForward)
			}
		case "markdown":
			// QQ 官方机器人的回复几乎都是 markdown 段加按钮段，正文全在 content 里；
			// 按钮段只是交互入口，不写进正文。
			builder.WriteString(markdownSegmentText(segment.Data["content"]))
		case "json", "xml":
			// 分享卡片以前一个字都不写：卡片内容全靠链接解析那条路从原始串里抠 URL
			// 再去抓。链接解析没命中的卡片——小程序、群视频邀请、音乐分享——模型那边
			// 就是一片空白，只知道「有人说了句什么」。这里挖一行标题出来。
			//
			// 摘要里只放标题、描述和来源，不放 jumpUrl：正文里多一个链接会连带影响
			// 链接解析的命中判断，也容易被模型照抄进回复。
			builder.WriteString(cardSegmentLabel(segment, options.displayCards))
		}
	}
	return strings.TrimSpace(builder.String())
}

var (
	markdownImagePattern = regexp.MustCompile(`!\[[^\]]*\]\(([^)\s]*)\)`)
	markdownLinkPattern  = regexp.MustCompile(`\[([^\]]*)\]\([^)\s]*\)`)
)

// markdownSegmentText 把官方机器人的 markdown 正文压成模型读的纯文本。图片已经由
// expandMarkdownImages 拆成图片段走识图，这里只去掉语法；文字链接指向 mqqapi://
// 内部命令，开头还常有一个空标签的版本头，链接只留文字，空标签的直接去掉——
// 留着既没信息量，又会被链接解析当成要抓的网页。
func markdownSegmentText(content string) string {
	content = markdownImagePattern.ReplaceAllString(content, "")
	content = markdownLinkPattern.ReplaceAllString(content, "$1")
	return strings.TrimSpace(content)
}

// expandMarkdownImages 把 markdown 段里的 http(s) 图片拆成紧跟其后的图片段，让它们
// 和普通图片一样进识图、缓存和图片描述。官方机器人的查询结果常常只有一张图是正文。
func expandMarkdownImages(segments []MessageSegment) []MessageSegment {
	var out []MessageSegment
	for index, segment := range segments {
		var images []MessageSegment
		if segment.Type == "markdown" {
			for _, match := range markdownImagePattern.FindAllStringSubmatch(segment.Data["content"], -1) {
				if imageURL := strings.TrimSpace(match[1]); strings.HasPrefix(imageURL, "http://") || strings.HasPrefix(imageURL, "https://") {
					images = append(images, MessageSegment{Type: "image", Data: map[string]string{"url": imageURL, "file": imageURL}})
				}
			}
		}
		if len(images) == 0 {
			if out != nil {
				out = append(out, segment)
			}
			continue
		}
		if out == nil {
			out = append(make([]MessageSegment, 0, len(segments)+len(images)), segments[:index]...)
		}
		out = append(out, segment)
		out = append(out, images...)
	}
	if out == nil {
		return segments
	}
	return out
}

// 引用标记照 chatluna-character 写成 <quote id='ID'/>（出站时它把引用写成
// h('quote', { id })），与具体平台无关：入站把各平台的回复关系写成它入库、交给模型，
// 出站再解析回 OutgoingMessage.ReplyMessageID，由各平台适配器落成自己的形式
// （OneBot 的 reply 段、Telegram 的 reply_to_message_id）。
const (
	replyMarkerPrefix = `<quote id='`
	replyMarkerSuffix = `'/>`
)

// replyMarkerFor 生成一个引用标记。
func replyMarkerFor(messageID string) string {
	return replyMarkerPrefix + strings.TrimSpace(messageID) + replyMarkerSuffix
}

// extractOutgoingReplyMarker 解析模型写在正文开头的引用标记。
// 出站若不解析回来，标记就会作为纯文本发出去。只认开头，且 ID 形态可辨识——
// 拿不到平台上下文，没法像 replyMarkerIDAcceptable 那样按平台分支，所以按语法
// 放行：真 ID 不会带 ] 和空白，形态对得上就当标记处理，目标是否可发由消费侧
// 校验。分条发生在消费之前，这里若认不出 QQ 官方那种 ROBOT1.0_ 前缀的长 ID，
// 带标记的整行会被误判成「短标签：内容」的结构化行，自然分条就堵死了。
func extractOutgoingReplyMarker(text string) (string, string, bool) {
	if !strings.HasPrefix(text, replyMarkerPrefix) {
		return "", text, false
	}
	end := strings.Index(text, replyMarkerSuffix)
	if end < 0 {
		return "", text, false
	}
	id := text[len(replyMarkerPrefix):end]
	if !validReplyMarkerPayload(id) {
		return "", text, false
	}
	return id, strings.TrimLeft(text[end+len(replyMarkerSuffix):], " \t\r\n"), true
}

// stripReplyMarkers 去掉正文里的引用标记。标记表达的是回复关系，不是发送者写下
// 的字：拿它做触发称呼匹配，旧写法 <diana-quote/> 里的 "diana" 会让任何人回复任何
// 一条消息都命中称呼，从而被当成在叫机器人。新旧两种写法都去掉。
func stripReplyMarkers(text string) string {
	if !strings.Contains(text, "quote id=") {
		return text
	}
	return replyMarkerTokenPattern.ReplaceAllStringFunc(text, func(token string) string {
		match := replyMarkerTokenPattern.FindStringSubmatch(token)
		// 宽松形态：这里拿不到平台上下文，QQ 官方长 ID 要认得出；无法发送的目标在
		// 消费侧另有校验。认不出的不是真标记，原样留着。
		if !validReplyMarkerPayload(firstNonEmpty(match[1], match[2])) {
			return token
		}
		return ""
	})
}

// replyMarkerTokenPattern 匹配一个引用标记，新写法和入库的旧写法都认。
var replyMarkerTokenPattern = regexp.MustCompile(`<quote id='([^'\n]{1,200})'/>|<diana-quote id="([^"\n]{1,200})"/>`)

func validOutgoingReplyMessageID(id string) bool {
	if strings.HasPrefix(id, "-") {
		id = id[1:]
	}
	if id == "" || len(id) > 20 {
		return false
	}
	for index := 0; index < len(id); index++ {
		if id[index] < '0' || id[index] > '9' {
			return false
		}
	}
	return true
}

// validReplyMarkerPayload 按语法判断引用标记里的 ID 是否可辨识，不区分平台：
// 真消息 ID 要么是纯数字（OneBot/Telegram，含负号形式），要么是 QQ 官方的
// 长串——d.id（ROBOT1.0_ 前缀）和引用键 REFIDX_——由字母
// 数字和少量符号组成且不少于 9 个字符。脱敏别名 im_ 前缀和把标记名写进 ID 的
// 除外——别名能在 restoreText 那步换成真 ID，还原不了说明这个 ID 是编的。
// 能不能发由 replyMarkerIDAcceptable 按平台把关，这里只负责把标记认出来。
func validReplyMarkerPayload(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 200 {
		return false
	}
	if strings.Contains(strings.ToLower(id), "diana") || isIdentityAliasToken(id) {
		return false
	}
	if validOutgoingReplyMessageID(id) {
		return true
	}
	if len(id) < 9 {
		return false
	}
	for index := 0; index < len(id); index++ {
		if strings.IndexByte(replyMarkerIDCharset, id[index]) < 0 {
			return false
		}
	}
	return true
}

// replyMarkerIDCharset 是各平台消息 ID 里出现过的字节：字母数字加 QQ 官方
// d.id 使用的符号（下划线、点、加号、等号、斜杠、感叹号、连字符）。
// 不含 ] 和空白——那分别是标记的终结符和不可能出现在 ID 里的东西，也是拿
// 它们排除正文中伪装成标记的字样的依据。
const replyMarkerIDCharset = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_.+=/!-"

// ImageURLs 提取 OneBot 图片段里可被远端多模态模型读取的图片 URL。
func ImageURLs(segments []MessageSegment) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, segment := range segments {
		if segment.Type != "image" {
			continue
		}
		for _, key := range []string{"cached_file", "sourcePath", "source_path", "filePath", "file_path", "path", "url", "image_url", "src", "file"} {
			imageURL := normalizedImageURL(segment.Data[key])
			if imageURL == "" {
				continue
			}
			if _, ok := seen[imageURL]; ok {
				break
			}
			seen[imageURL] = struct{}{}
			out = append(out, imageURL)
			break
		}
	}
	return out
}

func hasImageSegment(segments []MessageSegment) bool {
	return imageSegmentCount(segments) > 0
}

func imageSegmentCount(segments []MessageSegment) int {
	count := 0
	for _, segment := range segments {
		if segment.Type == "image" {
			count++
		}
	}
	return count
}

func normalizedImageURL(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if strings.HasPrefix(value, "base64://") {
		data := strings.TrimSpace(strings.TrimPrefix(value, "base64://"))
		if data == "" {
			return ""
		}
		return "data:image/jpeg;base64," + data
	}
	if strings.HasPrefix(value, "data:image/") {
		return value
	}
	if localPath := normalizedLocalImagePath(value); localPath != "" {
		return localPath
	}
	return normalizedHTTPURL(value)
}

func normalizedLocalImagePath(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "file://") {
		value = strings.TrimPrefix(value, "file://")
	}
	if value == "" || !filepath.IsAbs(value) {
		return ""
	}
	info, err := os.Stat(value)
	if err != nil || info.IsDir() {
		return ""
	}
	return value
}

func normalizedHTTPURL(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	if parsed.Host == "" {
		return ""
	}
	return value
}

// TextToOneBotSegments 将文本转换为 OneBot segment 列表。
func TextToOneBotSegments(text string) []MessageSegment {
	return textToOneBotSegments(text, true)
}

func textToOneBotSegments(text string, allowPlainAt bool) []MessageSegment {
	// 平台中立的提及标记先翻成 CQ at 码，后面照原路走。模型写的是
	// <at>ID</at>，OneBot 这边它就是一个 at 段。
	parsed := CQToSegments(dianaMentionsToCQ(text))
	segments := make([]MessageSegment, 0, len(parsed)+2)
	for index, segment := range parsed {
		if segment.Type == "text" {
			if allowPlainAt {
				segments = appendTextWithMentions(segments, segment.Data["text"])
			} else {
				segments = append(segments, segment)
			}
			continue
		}
		segments = append(segments, segment)
		if segment.Type == "at" && !nextSegmentStartsWithWhitespace(parsed, index+1) {
			segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": " "}})
		}
	}
	if len(segments) == 0 {
		return []MessageSegment{{Type: "text", Data: map[string]string{"text": ""}}}
	}
	return segments
}

func appendTextWithMentions(segments []MessageSegment, text string) []MessageSegment {
	start := 0
	for index := 0; index < len(text); index++ {
		if text[index] != '@' || !mentionPrefixAllowed(text, index) {
			continue
		}
		end := index + 1
		for end < len(text) && text[end] >= '0' && text[end] <= '9' {
			end++
		}
		digits := end - index - 1
		if digits < 5 || digits > 12 || (end < len(text) && mentionIDContinuation(text[end])) {
			continue
		}
		if index > start {
			segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": text[start:index]}})
		}
		segments = append(segments, MessageSegment{Type: "at", Data: map[string]string{"qq": text[index+1 : end]}})
		if end >= len(text) || !chatWhitespaceByte(text[end]) {
			segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": " "}})
		}
		start = end
		index = end - 1
	}
	if start < len(text) {
		segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": text[start:]}})
	} else if start == 0 && text == "" {
		segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": ""}})
	}
	return segments
}

func mentionPrefixAllowed(text string, index int) bool {
	if index == 0 {
		return true
	}
	previous := text[index-1]
	return !((previous >= 'a' && previous <= 'z') ||
		(previous >= 'A' && previous <= 'Z') ||
		(previous >= '0' && previous <= '9') ||
		previous == '_' || previous == '@' || previous == '/')
}

func mentionIDContinuation(value byte) bool {
	return (value >= 'a' && value <= 'z') ||
		(value >= 'A' && value <= 'Z') ||
		(value >= '0' && value <= '9') || value == '_'
}

func chatWhitespaceByte(value byte) bool {
	return value == ' ' || value == '\t' || value == '\r' || value == '\n'
}

func nextSegmentStartsWithWhitespace(segments []MessageSegment, index int) bool {
	if index >= len(segments) || segments[index].Type != "text" {
		return false
	}
	text := segments[index].Data["text"]
	return text != "" && chatWhitespaceByte(text[0])
}

// CQToSegments 将 CQ 码文本解析为 OneBot segment 列表。
func CQToSegments(text string) []MessageSegment {
	var segments []MessageSegment
	for len(text) > 0 {
		idx := strings.Index(text, "[CQ:")
		if idx < 0 {
			if text != "" {
				segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": text}})
			}
			break
		}
		if idx > 0 {
			segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": text[:idx]}})
		}
		end := strings.Index(text[idx:], "]")
		if end < 0 {
			// 不完整 CQ 码按普通文本保留，避免吞掉用户输入。
			segments = append(segments, MessageSegment{Type: "text", Data: map[string]string{"text": text[idx:]}})
			break
		}
		code := text[idx+4 : idx+end]
		segments = append(segments, parseCQSegment(code))
		text = text[idx+end+1:]
	}
	if len(segments) == 0 {
		return []MessageSegment{{Type: "text", Data: map[string]string{"text": ""}}}
	}
	return segments
}

// parseCQSegment 解析单个 CQ 码片段。
func parseCQSegment(code string) MessageSegment {
	parts := strings.Split(code, ",")
	segment := MessageSegment{Type: parts[0], Data: map[string]string{}}
	for _, part := range parts[1:] {
		key, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		segment.Data[key] = unescapeCQ(value)
	}
	return segment
}

// unescapeCQ 还原 CQ 参数里的转义字符。
func unescapeCQ(text string) string {
	replacer := strings.NewReplacer("&#91;", "[", "&#93;", "]", "&amp;", "&", "&#44;", ",")
	return replacer.Replace(text)
}

// hasAt 判断消息 segment 是否 at 了机器人。
func hasAt(segments []MessageSegment, selfID string) bool {
	if selfID == "" {
		return false
	}
	for _, segment := range segments {
		if segment.Type == "at" && segment.Data["qq"] == selfID {
			return true
		}
	}
	return false
}

// stripBotMentions 从输入文本里移除机器人的 at 标记。
func stripBotMentions(text string, botAccount string) string {
	text = strings.TrimSpace(text)
	if botAccount == "" {
		return text
	}
	replacements := []string{
		"[CQ:at,qq=" + botAccount + "]",
		"@" + botAccount,
	}
	for _, value := range replacements {
		text = strings.ReplaceAll(text, value, "")
	}
	return strings.TrimSpace(text)
}

func senderRobotFlag(value any) bool {
	robot, _ := parseMemberRobotFlag(value)
	return robot
}
