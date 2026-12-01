// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/SuInk/diana/model/applog"
)

const (
	relationshipEvaluationMinConfidence = 0.75
	// maxPortraitObservationsPerTurn 限制一条消息能带来几条画像。画像是慢慢攒
	// 的，一次说出三件稳定的事已经很多；不封顶的话模型会把整段话拆成一堆条目。
	maxPortraitObservationsPerTurn = 3
	// portraitInferredMinConfidence 只管推断来的条目：本人明说的照收，推断的必须
	// 很有把握——画像会被当成事实用出去，记错比不记更糟。
	portraitInferredMinConfidence = 0.85
)

type relationshipEvaluationDecision struct {
	ShouldUpdate bool    `json:"should_update"`
	Delta        int     `json:"delta"`
	Confidence   float64 `json:"confidence"`
	Reason       string  `json:"reason"`
	// Portrait 是这一轮观察到的人员画像。它和好感度共用同一次评估调用：两者问
	// 的都是「这个人是谁、我们处得怎么样」，各跑一次模型等于每条消息付两遍钱。
	Portrait []relationshipPortraitObservation `json:"portrait,omitempty"`
}

// relationshipPortraitObservation 是模型给出的一条画像观察，落库前还要经过
// NormalizePortraitTrait 的字段、长度和置信度校验。
type relationshipPortraitObservation struct {
	Field      string  `json:"field"`
	Value      string  `json:"value"`
	Evidence   string  `json:"evidence,omitempty"`
	Source     string  `json:"source,omitempty"`
	Confidence float64 `json:"confidence,omitempty"`
}

// relationshipKnownPortrait 是喂回给模型的已知画像，只带栏目和值：模型要用它避免
// 重复上报，不需要证据和时间。
type relationshipKnownPortrait struct {
	Field string `json:"field"`
	Label string `json:"label"`
	Value string `json:"value"`
}

func (decision relationshipEvaluationDecision) effectiveDelta() int {
	if !decision.ShouldUpdate || decision.Confidence < relationshipEvaluationMinConfidence {
		return 0
	}
	return decision.Delta
}

// portraitTraits 把模型的观察整理成可入库的画像条目。
func (decision relationshipEvaluationDecision) portraitTraits(now time.Time) []UserPortraitTrait {
	observations := decision.Portrait
	if len(observations) > maxPortraitObservationsPerTurn {
		observations = observations[:maxPortraitObservationsPerTurn]
	}
	traits := make([]UserPortraitTrait, 0, len(observations))
	for _, observation := range observations {
		source := strings.ToLower(strings.TrimSpace(observation.Source))
		if source != PortraitSourceStated && observation.Confidence < portraitInferredMinConfidence {
			continue
		}
		trait, ok := NormalizePortraitTrait(UserPortraitTrait{
			Field:      UserPortraitField(observation.Field),
			Value:      observation.Value,
			Evidence:   observation.Evidence,
			Source:     source,
			Confidence: observation.Confidence,
			UpdatedAt:  now,
		}, now)
		if !ok {
			continue
		}
		traits = append(traits, trait)
	}
	return traits
}

// knownPortraitForEvaluation 压缩已有画像，喂回给模型做去重参考。
func knownPortraitForEvaluation(traits []UserPortraitTrait) []relationshipKnownPortrait {
	known := make([]relationshipKnownPortrait, 0, len(traits))
	for _, trait := range traits {
		known = append(known, relationshipKnownPortrait{
			Field: string(trait.Field),
			Label: trait.Label,
			Value: trait.Value,
		})
	}
	return known
}

var (
	relationshipEvaluationPortraitFieldsOnce   sync.Once
	relationshipEvaluationPortraitFieldsCached string
)

// relationshipEvaluationPortraitFieldsPrompt 把完全静态的 portrait_fields 定义表提升到
// 系统提示词末尾：提升后静态前缀超过 1500 token，跨群共享命中前缀缓存。
func relationshipEvaluationPortraitFieldsPrompt() string {
	relationshipEvaluationPortraitFieldsOnce.Do(func() {
		encoded, err := json.Marshal(PortraitFieldSpecs())
		if err != nil {
			return
		}
		relationshipEvaluationPortraitFieldsCached = "可用人员画像字段定义（portrait_fields）：\n" + string(encoded)
	})
	return relationshipEvaluationPortraitFieldsCached
}

// relationshipEvaluationResult 是一次评估的完整结果。除了决定本身，还带着用了
// 哪个模型、失败时的原因，好感与画像记录要把这些都写下来。
type relationshipEvaluationResult struct {
	decision  relationshipEvaluationDecision
	profile   UserMemoryProfile
	model     string
	err       error
	evaluated bool
}

func (r *Runtime) recordRelationshipEvaluation(ctx context.Context, event MessageEvent, before UserMemoryProfile, after UserMemoryProfile, decision relationshipEvaluationDecision, status string, traits []UserPortraitTrait) {
	writer := r.appLogWriter()
	if writer == nil {
		return
	}
	portrait := make([]string, 0, len(traits))
	for _, trait := range traits {
		portrait = append(portrait, trait.Label+" "+trait.Value)
	}
	_ = writer.AppendLog(ctx, applog.Entry{
		Kind:    applog.KindOperation,
		Level:   applog.LevelInfo,
		Action:  "relationship_evaluation",
		Message: relationshipEvaluationLogMessage(event, before, after, decision, status, portrait),
		Detail:  truncateRunesFromStart(decision.Reason, 240),
		Actor:   oneBotEventActor(event),
		Target:  event.MessageID,
		Metadata: map[string]any{
			"group_id":       event.GroupID,
			"user_id":        event.UserID,
			"status":         status,
			"before_score":   before.Favorability,
			"after_score":    after.Favorability,
			"delta":          decision.effectiveDelta(),
			"proposed_delta": decision.Delta,
			"confidence":     decision.Confidence,
			"should_update":  decision.ShouldUpdate,
			"reason":         truncateRunesFromStart(decision.Reason, 240),
			"portrait":       portrait,
			"portrait_count": len(after.Portrait),
		},
	})
}

// relationshipEvaluationLogMessage 是运行日志里这次评估的一句话。以前一律写
// 「模型已完成关系与画像评估」，每条回复一条、条条一样，看不出是谁、加了还是减了。
func relationshipEvaluationLogMessage(event MessageEvent, before, after UserMemoryProfile, decision relationshipEvaluationDecision, status string, portrait []string) string {
	who := strings.TrimSpace(event.SenderNameOrID())
	var message string
	switch status {
	case RelationshipEvaluationChanged:
		message = fmt.Sprintf("%s：好感度 %+d（%d → %d）", who, after.Favorability-before.Favorability, before.Favorability, after.Favorability)
	case RelationshipEvaluationCapped:
		message = fmt.Sprintf("%s：好感度已到头（%d），模型给的 %+d 没加上", who, after.Favorability, decision.Delta)
	case RelationshipEvaluationLowConfidence:
		message = fmt.Sprintf("%s：模型想 %+d，但把握不够（%d%%），好感度不变", who, decision.Delta, int(decision.Confidence*100+0.5))
	default:
		message = fmt.Sprintf("%s：好感度不变", who)
	}
	if len(portrait) > 0 {
		message += "；记下画像：" + strings.Join(portrait, "、")
	}
	return message
}
