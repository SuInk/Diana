// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import "time"

// 群友顺着机器人的话吐槽、感叹，没在等它回应时，接不接看时机：刚聊上，接一两句很自然；
// 没人问它，它还一轮一轮接，就是刷屏。
//
// 闲聊分看不出这个。2026-12-24 线上一个群里，机器人 5 分钟内已经接了一轮还是四轮没人在等
// 的话，下一句吐槽的闲聊分中位都在 0.7 到 0.8，有几串连着接了五六轮。所以次数由程序记，
// 接得越多，门槛越高；有人问它、叫它，说明又轮到它说话了，重新算。
const (
	// asideWindow 是往回数多久的回复。用线上 42 条吐槽按顺序模拟，10 分钟、每轮加 0.15 时接 29 条、
	// 收 13 条，开头的来回都留着；只看闲聊分的话接 37 条。
	asideWindow = 10 * time.Minute
	// asideFreeReplies 是不加门槛的轮数：插了一句，对方接话，再回一句是正常的来回。
	asideFreeReplies = 1
	// asideBarStep 是之后每多接一轮，闲聊分门槛提高多少。
	asideBarStep = 0.15
)

// asideBar 是已经接了 unasked 轮没人在等的话之后，再接一句随口吐槽要的闲聊分。
// 完全不限制档没有分数门槛，这里也不加。
func (p ParticipationPreferences) asideBar(unasked int) float64 {
	threshold, ok := chatLevelThresholds[p.chatLevel()]
	if !ok {
		return 0
	}
	return threshold + asideBarStep*float64(max(0, unasked-asideFreeReplies))
}

// recentUnasked 去掉已经过了窗口的时间，返回新切片。
func recentUnasked(times []time.Time, now time.Time) []time.Time {
	var recent []time.Time
	for _, at := range times {
		if now.Sub(at) < asideWindow {
			recent = append(recent, at)
		}
	}
	return recent
}

// unaskedReplies 返回本群自上次有人找机器人以来、窗口内它发出过几轮没人在等的回复，
// 主动插话和接吐槽都算。
func (r *Runtime) unaskedReplies(event MessageEvent, now time.Time) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(recentUnasked(r.groupReplies[chatInCooldownKey(event)].unasked, now))
}

// chatInTargetVerdict 返回这次闲聊要接的那一条的相关度判断：合并评分可能选中前面的连发。
func chatInTargetVerdict(ratings participationRatings, burst []proactiveReplyCandidate, current MessageEvent) participationRelevance {
	if index := resolveChatInTargetIndex(ratings.ChatIn.Target, burst, current); index >= 0 {
		return ratings.Burst[index+1]
	}
	return ratings.Relevance
}
