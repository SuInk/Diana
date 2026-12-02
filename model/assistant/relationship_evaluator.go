// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"fmt"
	"strings"

	"github.com/SuInk/diana/model/applog"
)

const (
	relationshipEvaluationMinConfidence = 0.75
)

type relationshipEvaluationDecision struct {
	ShouldUpdate bool    `json:"should_update"`
	Delta        int     `json:"delta"`
	Confidence   float64 `json:"confidence"`
	Reason       string  `json:"reason"`
}

func (decision relationshipEvaluationDecision) effectiveDelta() int {
	if !decision.ShouldUpdate || decision.Confidence < relationshipEvaluationMinConfidence {
		return 0
	}
	return decision.Delta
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
