package assistant

const participationContentThreshold = 60

func participationThreshold(value *int) int {
	if value == nil {
		return participationContentThreshold
	}
	return max(0, min(100, *value))
}

func (p ParticipationPreferences) relevanceThreshold() int {
	return participationThreshold(p.RelevanceThreshold)
}

func (p ParticipationPreferences) substanceThreshold() int {
	return participationThreshold(p.SubstanceThreshold)
}
