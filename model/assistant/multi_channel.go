// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

const (
	defaultChannelReconnectInitialDelay = time.Second
	defaultChannelReconnectMaxDelay     = 30 * time.Second
)

// ChannelBinding associates one transport with the persisted bot profile that
// owns it. Conversation keys and reply routing always use the source profile.
type ChannelBinding struct {
	// ConnectionID groups explicit aliases of the same physical transport.
	ConnectionID string
	ProfileID    string
	Platform     string
	Name         string
	Channel      Channel
	// Fingerprint 是建这条连接时所用配置的摘要，同一连接上的几台机器人取同一个值。
	// Reconcile 只在连接 ID、通道实例和它都没变时保留连接；留空的连接每次都重建。
	Fingerprint string
}

type MultiChannel struct {
	// opMu 让 Reconcile 和 Connect 的收尾一次只跑一个，免得一边换连接一边全部关掉。
	opMu     sync.Mutex
	mu       sync.RWMutex
	bindings []ChannelBinding
	// runCtx、handler、runs 只在 Connect 运行期间有值：Reconcile 新接上的连接
	// 沿用同一个上下文和事件处理器。
	runCtx                context.Context
	handler               EventHandler
	runs                  map[string]*connectionRun
	reconnectInitialDelay time.Duration
	reconnectMaxDelay     time.Duration
}

// connectionRun 是一条正在运行的物理连接。
type connectionRun struct {
	connectionID string
	channel      Channel
	fingerprint  string
	cancel       context.CancelFunc
	done         chan struct{}
}

// keeps 判断换配置后这条连接能不能原样留着：只认同一个连接 ID、同一个通道实例、
// 同一份连接配置。共享监听器（OneBot 反连、HTTP 回调）实例不变但配置可能变，
// 所以指纹也得一样。
func (run *connectionRun) keeps(binding ChannelBinding) bool {
	return run.connectionID != "" && run.connectionID == binding.ConnectionID &&
		run.fingerprint != "" && run.fingerprint == binding.Fingerprint &&
		run.channel == binding.Channel
}

// ConnectionFingerprint 给一台机器人的连接配置算摘要，供通道工厂判断能不能沿用
// 上次建好的连接。取整份配置而不是挑几个连接字段：漏掉一个字段就会把改过的连接
// 当成没变，多算的代价只是偶尔多重连一次。
func ConnectionFingerprint(profile BotConfig) string {
	body, err := json.Marshal(profile.WithDefaults())
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func NewMultiChannel(bindings []ChannelBinding) *MultiChannel {
	clean := make([]ChannelBinding, 0, len(bindings))
	for _, binding := range bindings {
		if binding.Channel == nil {
			continue
		}
		binding.ProfileID = strings.TrimSpace(binding.ProfileID)
		binding.Platform = NormalizePlatformID(binding.Platform)
		binding.Name = strings.TrimSpace(binding.Name)
		clean = append(clean, binding)
	}
	return &MultiChannel{
		bindings:              clean,
		reconnectInitialDelay: defaultChannelReconnectInitialDelay,
		reconnectMaxDelay:     defaultChannelReconnectMaxDelay,
	}
}

func (c *MultiChannel) Connect(ctx context.Context, handler EventHandler) error {
	if c == nil {
		return fmt.Errorf("assistant: no enabled channels")
	}
	c.mu.Lock()
	if len(c.bindings) == 0 {
		c.mu.Unlock()
		return fmt.Errorf("assistant: no enabled channels")
	}
	c.runCtx = ctx
	c.handler = handler
	c.runs = map[string]*connectionRun{}
	keys, groups := groupConnections(c.bindings)
	for _, key := range keys {
		c.startConnectionLocked(key, groups[key])
	}
	c.mu.Unlock()
	<-ctx.Done()
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	runs := c.runs
	c.runs = nil
	c.runCtx = nil
	c.handler = nil
	c.mu.Unlock()
	for _, run := range runs {
		_ = run.channel.Close()
	}
	for _, run := range runs {
		<-run.done
	}
	return ctx.Err()
}

// Reconcile 把 next 的绑定换进正在运行的 c。连接 ID、通道实例和连接配置都没变的
// 物理连接原样留着，不断线；其余旧连接关掉，新增的接上。启停一台机器人只动它自己
// 那条连接，别的机器人照常收发。c 没在运行时只换绑定，下次 Connect 按新绑定接。
func (c *MultiChannel) Reconcile(next *MultiChannel) {
	if c == nil || next == nil {
		return
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()
	bindings := next.Bindings()
	keys, groups := groupConnections(bindings)
	c.mu.Lock()
	c.bindings = bindings
	if c.runs == nil {
		c.mu.Unlock()
		return
	}
	var stopping []*connectionRun
	for key, run := range c.runs {
		if group, ok := groups[key]; ok && run.keeps(group[0]) {
			continue
		}
		stopping = append(stopping, run)
		delete(c.runs, key)
	}
	c.mu.Unlock()
	// 先关旧的再接新的：共享监听器换配置时，关掉和接上的是同一个实例。
	for _, run := range stopping {
		run.cancel()
		_ = run.channel.Close()
	}
	for _, run := range stopping {
		select {
		case <-run.done:
		case <-time.After(5 * time.Second):
			log.Printf("assistant channel %q did not stop within 5s while applying bot changes", run.connectionID)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runs == nil {
		return
	}
	for _, key := range keys {
		if _, running := c.runs[key]; !running {
			c.startConnectionLocked(key, groups[key])
		}
	}
}

// startConnectionLocked 接上一条物理连接。调用方持有 c.mu。
func (c *MultiChannel) startConnectionLocked(key string, group []ChannelBinding) {
	binding := group[0]
	ctx, cancel := context.WithCancel(c.runCtx)
	run := &connectionRun{
		connectionID: binding.ConnectionID,
		channel:      binding.Channel,
		fingerprint:  binding.Fingerprint,
		cancel:       cancel,
		done:         make(chan struct{}),
	}
	c.runs[key] = run
	handler := c.handler
	go func() {
		defer recoverGoroutinePanic("multi_channel.connection")
		defer close(run.done)
		wrapped := func(eventCtx context.Context, event MessageEvent) error {
			var failures []error
			for _, target := range connectionEventTargets(c.connectionGroup(binding, group), event) {
				delivered := cloneHistoricalImageEvent(event)
				delivered.MentionTargets = append([]MessageMention(nil), event.MentionTargets...)
				delivered.Platform = target.Platform
				delivered.ProfileID = target.ProfileID
				delivered.ContextNamespace = target.ProfileID
				if err := handler(eventCtx, delivered); err != nil {
					failures = append(failures, err)
				}
			}
			return errors.Join(failures...)
		}
		c.connectBinding(ctx, binding, wrapped)
	}()
}

// connectionGroup 取一条连接当前挂着的机器人。复用连接的机器人可能在连接不断的
// 情况下启用或停用，所以按连接 ID 现查；没有连接 ID 的连接只属于建它的那台。
func (c *MultiChannel) connectionGroup(binding ChannelBinding, fallback []ChannelBinding) []ChannelBinding {
	if binding.ConnectionID == "" {
		return fallback
	}
	var group []ChannelBinding
	for _, candidate := range c.Bindings() {
		if candidate.ConnectionID == binding.ConnectionID {
			group = append(group, candidate)
		}
	}
	if len(group) == 0 {
		return fallback
	}
	return group
}

// Bindings 返回当前挂着的绑定；切片整体替换、不原地改，调用方只读即可。
func (c *MultiChannel) Bindings() []ChannelBinding {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.bindings
}

// connectBinding supervises one transport without taking healthy siblings
// offline. A channel may fail its initial handshake while networking is still
// coming up during boot; keep retrying with bounded backoff until the shared
// runtime is stopped.
func (c *MultiChannel) connectBinding(ctx context.Context, binding ChannelBinding, handler EventHandler) {
	delay := c.reconnectInitialDelay
	if delay <= 0 {
		delay = defaultChannelReconnectInitialDelay
	}
	maxDelay := c.reconnectMaxDelay
	if maxDelay <= 0 {
		maxDelay = defaultChannelReconnectMaxDelay
	}
	if maxDelay < delay {
		maxDelay = delay
	}
	for {
		err := binding.Channel.Connect(ctx, handler)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			return
		}
		log.Printf("assistant channel connect failed: profile=%q platform=%q name=%q err=%v; retrying in %s", binding.ProfileID, binding.Platform, binding.Name, err, delay)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return
		case <-timer.C:
		}
		if delay < maxDelay {
			delay *= 2
			if delay > maxDelay {
				delay = maxDelay
			}
		}
	}
}

func (c *MultiChannel) Send(ctx context.Context, msg OutgoingMessage) error {
	_, err := c.SendWithResult(ctx, msg)
	return err
}

func (c *MultiChannel) SendWithResult(ctx context.Context, msg OutgoingMessage) (map[string]any, error) {
	binding, err := c.bindingFor(msg.ProfileID, msg.Platform)
	if err != nil {
		return nil, err
	}
	if channel, ok := binding.Channel.(ResultChannel); ok {
		return channel.SendWithResult(ctx, msg)
	}
	return nil, binding.Channel.Send(ctx, msg)
}

func (c *MultiChannel) SendTextDraft(ctx context.Context, msg OutgoingMessage, draftID int64) error {
	binding, err := c.bindingFor(msg.ProfileID, msg.Platform)
	if err != nil {
		return err
	}
	channel, ok := binding.Channel.(TextDraftChannel)
	if !ok {
		return fmt.Errorf("assistant: channel %q does not support text drafts", binding.Platform)
	}
	return channel.SendTextDraft(ctx, msg, draftID)
}

func (c *MultiChannel) AbandonTextDraft(ctx context.Context, msg OutgoingMessage) error {
	binding, err := c.bindingFor(msg.ProfileID, msg.Platform)
	if err != nil {
		return err
	}
	if channel, ok := binding.Channel.(TextDraftAbandoner); ok {
		return channel.AbandonTextDraft(ctx, msg)
	}
	return nil
}

func (c *MultiChannel) SendChatAction(ctx context.Context, msg OutgoingMessage, action string) error {
	binding, err := c.bindingFor(msg.ProfileID, msg.Platform)
	if err != nil {
		return err
	}
	channel, ok := binding.Channel.(ChatActionChannel)
	if !ok {
		return fmt.Errorf("assistant: channel %q does not support chat actions", binding.Platform)
	}
	return channel.SendChatAction(ctx, msg, action)
}

// OneBotBinding 返回负责 OneBot 的那条绑定。
//
// 反连监听器是进程内共享的一个实例，OneBot 和 Telegram 可以同时跑；OneBot 连接收到的
// 消息属于哪台机器人，由这条绑定决定。
func (c *MultiChannel) OneBotBinding() (ChannelBinding, bool) {
	if c == nil {
		return ChannelBinding{}, false
	}
	for _, binding := range c.Bindings() {
		if IsOneBotPlatform(binding.Platform) {
			return binding, true
		}
	}
	return ChannelBinding{}, false
}

// bindingForPlatform 找出负责某个平台的那条绑定。
func (c *MultiChannel) bindingForPlatform(platform string) (ChannelBinding, bool) {
	if c == nil {
		return ChannelBinding{}, false
	}
	platform = NormalizePlatformID(platform)
	if IsOneBotPlatform(platform) {
		return c.OneBotBinding()
	}
	for _, binding := range c.Bindings() {
		if NormalizePlatformID(binding.Platform) == platform {
			return binding, true
		}
	}
	return ChannelBinding{}, false
}

func (c *MultiChannel) CallAPI(ctx context.Context, action string, params map[string]any) (map[string]any, error) {
	bindings := c.Bindings()
	for _, binding := range bindings {
		if IsOneBotPlatform(binding.Platform) {
			return binding.Channel.CallAPI(ctx, action, params)
		}
	}
	if len(bindings) == 1 {
		return bindings[0].Channel.CallAPI(ctx, action, params)
	}
	return nil, fmt.Errorf("assistant: API call %q has no routable OneBot channel", action)
}

func (c *MultiChannel) Status() ChannelStatus {
	statuses := c.ChannelStatuses()
	combined := ChannelStatus{Endpoint: fmt.Sprintf("%d enabled channels", len(statuses))}
	var errors []string
	for _, status := range statuses {
		if status.Connected {
			combined.Connected = true
			if combined.SelfID == "" {
				combined.SelfID = status.SelfID
			}
		}
		if status.UpdatedAt.After(combined.UpdatedAt) {
			combined.UpdatedAt = status.UpdatedAt
		}
		if status.LastError != "" {
			errors = append(errors, firstNonEmpty(status.Name, status.Platform, status.ProfileID)+": "+status.LastError)
		}
	}
	if combined.UpdatedAt.IsZero() {
		combined.UpdatedAt = time.Now()
	}
	combined.LastError = strings.Join(errors, "; ")
	return combined
}

func (c *MultiChannel) ChannelStatuses() []ChannelStatus {
	if c == nil {
		return nil
	}
	bindings := c.Bindings()
	statuses := make([]ChannelStatus, 0, len(bindings))
	for _, binding := range bindings {
		status := binding.Channel.Status()
		status.ProfileID = binding.ProfileID
		status.Platform = binding.Platform
		status.Name = binding.Name
		statuses = append(statuses, status)
	}
	return statuses
}

// ConnectionStatuses 每条物理连接返回一份状态，复用同一连接的几台机器人只算一次，
// 身份取这条连接上的第一台。
func (c *MultiChannel) ConnectionStatuses() []ChannelStatus {
	if c == nil {
		return nil
	}
	groups := c.connectionGroups()
	statuses := make([]ChannelStatus, 0, len(groups))
	for _, group := range groups {
		binding := group[0]
		status := binding.Channel.Status()
		status.ProfileID = binding.ProfileID
		status.Platform = binding.Platform
		status.Name = binding.Name
		statuses = append(statuses, status)
	}
	return statuses
}

func (c *MultiChannel) Close() error {
	if c == nil {
		return nil
	}
	var firstErr error
	for _, group := range c.connectionGroups() {
		if err := group[0].Channel.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (c *MultiChannel) bindingFor(profileID, platform string) (ChannelBinding, error) {
	profileID = strings.TrimSpace(profileID)
	platform = NormalizePlatformID(platform)
	bindings := c.Bindings()
	if profileID != "" {
		for _, binding := range bindings {
			if binding.ProfileID == profileID {
				return binding, nil
			}
		}
	}
	if platform != "" {
		var match *ChannelBinding
		for index := range bindings {
			if bindings[index].Platform != platform {
				continue
			}
			if match != nil {
				if match.ConnectionID != "" && match.ConnectionID == bindings[index].ConnectionID {
					continue
				}
				return ChannelBinding{}, fmt.Errorf("assistant: platform %q matches multiple channels", platform)
			}
			match = &bindings[index]
		}
		if match != nil {
			return *match, nil
		}
	}
	if len(bindings) == 1 {
		return bindings[0], nil
	}
	return ChannelBinding{}, fmt.Errorf("assistant: no channel for profile %q platform %q", profileID, platform)
}

// A transport is connected and closed once even when several profiles use it.
func (c *MultiChannel) connectionGroups() [][]ChannelBinding {
	keys, groups := groupConnections(c.Bindings())
	out := make([][]ChannelBinding, 0, len(keys))
	for _, key := range keys {
		out = append(out, groups[key])
	}
	return out
}

// groupConnections 按物理连接分组，keys 保持绑定原来的顺序。没有连接 ID 的绑定
// 各占一组，用下标做键。
func groupConnections(bindings []ChannelBinding) ([]string, map[string][]ChannelBinding) {
	var keys []string
	groups := map[string][]ChannelBinding{}
	for index, binding := range bindings {
		key := "connection:" + binding.ConnectionID
		if binding.ConnectionID == "" {
			key = fmt.Sprintf("binding:%d", index)
		}
		if _, ok := groups[key]; !ok {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], binding)
	}
	return keys, groups
}

// connectionEventTargets 决定复用连接上的一个事件交给哪几台机器人。
//
// 群里的消息交给每一台，各自按人设和群配置决定回不回。私聊不行：对方看到的是同一个
// 账号，几台都回就是同一个账号连回好几遍，所以私聊、私聊里的通知和好友请求只交给
// 连接的来源机器人；来源停用时交给第一台启用的复用机器人。
func connectionEventTargets(group []ChannelBinding, event MessageEvent) []ChannelBinding {
	if len(group) <= 1 || !privateScopeEvent(event) {
		return group
	}
	for _, binding := range group {
		if binding.ConnectionID != "" && binding.ProfileID == binding.ConnectionID {
			return []ChannelBinding{binding}
		}
	}
	return group[:1]
}

func privateScopeEvent(event MessageEvent) bool {
	if event.Kind == EventKindPrivate {
		return true
	}
	if event.Kind == EventKindGroup {
		return false
	}
	return strings.TrimSpace(event.GroupID) == "" && strings.TrimSpace(event.GuildID) == ""
}
