// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package storage

import (
	"context"

	"github.com/SuInk/diana/model/assistant"
)

const goalStatesKey = "goal_states"

// SaveGoalStates 把没做完的 /goal 目标整份写进 app_state。
func (s *SQLiteStore) SaveGoalStates(ctx context.Context, goals map[string]assistant.GoalSnapshot) error {
	return s.saveJSON(ctx, goalStatesKey, goals)
}

// LoadGoalStates 读回目标；从没存过时返回空表。
func (s *SQLiteStore) LoadGoalStates(ctx context.Context) (map[string]assistant.GoalSnapshot, error) {
	goals := map[string]assistant.GoalSnapshot{}
	if _, err := s.loadJSON(ctx, goalStatesKey, &goals); err != nil {
		return nil, err
	}
	return goals, nil
}
