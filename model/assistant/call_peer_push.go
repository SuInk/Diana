// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"slices"
	"strings"
	"time"
)

// 私聊电话接通那一刻，客户端会推一条 msgType=529/11 的私聊。SnowLuma 解不出内容，
// 照样当成一条私聊转给 Diana：没有 raw_message、没有 segments，user_id 就是对方。
//
// 这条推送是认对方账号最直接的来源：call-agent 从 SnowLuma 日志里读的也是它，但日志
// 一写满就切到 snowluma-<日期>.1.log、.2.log，agent 盯着的文件不再更新，主人的电话
// 就会因为「读不到对方账号」被挂掉。所以通话进行中收到的空私聊不进聊天（不然模型只
// 看到主人发来一条空消息，会回「连叫三声」），记下账号给 connected 核对身份用；
// agent 报来的账号仍然认，两边对不上就挂。

const (
	// bridgeCallPeerPushWait 是接通后等那条推送的最长时间。推送一般在 agent 报接通之前
	// 就到了，这里只兜 agent 先到的情况。
	bridgeCallPeerPushWait = 5 * time.Second
	// bridgeCallPeerPushKeep 是推送记录保留多久，比一通电话从接听到报接通的时间长得多。
	bridgeCallPeerPushKeep = time.Minute
	// bridgeCallPeerPushSlack 容忍推送比「决定接听」早一点点到（时钟和调度误差）。
	bridgeCallPeerPushSlack = 2 * time.Second
)

type bridgeCallPeerPush struct {
	profileID string
	uin       string
	at        time.Time
}

// isCallConnectPush 判断是不是那条接通推送：OneBot 私聊，什么内容都没有。
func isCallConnectPush(event MessageEvent) bool {
	return event.Platform == PlatformOneBotV11 &&
		event.Kind == EventKindPrivate &&
		!event.Edited &&
		strings.TrimSpace(event.UserID) != "" &&
		strings.TrimSpace(event.RawMessage) == "" &&
		len(event.Segments) == 0 &&
		event.Quoted == nil
}

// observeCallConnectPush 在有电话进行中时收下接通推送，返回 true 表示这条不再往下处理。
func (r *Runtime) observeCallConnectPush(event MessageEvent) bool {
	if r.plugins == nil || !isCallConnectPush(event) {
		return false
	}
	plugin, _, enabled := r.plugins.PluginWithSettingsForProfile(callPluginID, event.ProfileID)
	bridge, ok := plugin.(*CallPlugin)
	if !enabled || !ok {
		return false
	}
	calls := bridge.currentCalls()
	if calls == nil {
		return false
	}
	return calls.notePeerPush(event.ProfileID, strings.TrimSpace(event.UserID), time.Now())
}

// notePeerPush 记下一条接通推送。只有在接或在打电话时才算数，否则不是电话推送，
// 交回聊天照常处理。
func (s *bridgeCallSet) notePeerPush(profileID, uin string, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.answered) == 0 && s.active == nil {
		return false
	}
	kept := s.peerPushes[:0]
	for _, push := range s.peerPushes {
		if at.Sub(push.at) <= bridgeCallPeerPushKeep {
			kept = append(kept, push)
		}
	}
	s.peerPushes = append(kept, bridgeCallPeerPush{profileID: profileID, uin: uin, at: at})
	return true
}

// pushedPeers 是 since 之后这个机器人收到的接通推送里的账号，去重。
func (s *bridgeCallSet) pushedPeers(profileID string, since time.Time) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var peers []string
	for _, push := range s.peerPushes {
		if push.profileID != profileID || push.at.Before(since.Add(-bridgeCallPeerPushSlack)) {
			continue
		}
		if !slices.Contains(peers, push.uin) {
			peers = append(peers, push.uin)
		}
	}
	return peers
}

// callPeer 定下这通私聊电话的对方账号：推送里的和 agent 报的合在一起，只有一个账号时
// 才算认出来。推送还没到时最多等 pushWait。
func (s *bridgeCallSet) callPeer(ctx context.Context, target bridgeCallTarget, agentPeer string) string {
	deadline := time.Now().Add(s.pushWait)
	for {
		peers := s.pushedPeers(target.profileID, target.answeredAt)
		if agentPeer != "" && !slices.Contains(peers, agentPeer) {
			peers = append(peers, agentPeer)
		}
		if len(peers) == 1 {
			return peers[0]
		}
		if len(peers) > 1 || !time.Now().Before(deadline) {
			return ""
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(100 * time.Millisecond):
		}
	}
}
