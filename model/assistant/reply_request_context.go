package assistant

// A projection for semantic routers; quoted content must not be flattened into
// unrelated history or confused with the current sender's own text.
type replyRequestContext struct {
	MessageID string         `json:"message_id,omitempty"`
	UserID    string         `json:"user_id,omitempty"`
	Text      string         `json:"text"`
	Quoted    map[string]any `json:"quoted,omitempty"`
}

func requestContextForReply(event MessageEvent, fallback string) replyRequestContext {
	request := replyRequestContext{
		MessageID: event.MessageID, UserID: event.UserID,
		Text: readableEventText(event, fallback), Quoted: directReplyQuotedContext(event.Quoted),
	}
	if request.Quoted == nil {
		if ids := replyReferenceIDs(event.Segments); len(ids) > 0 {
			request.Quoted = map[string]any{"message_id": ids[0], "source": "explicit_quote", "content_available": false}
		}
	}
	return request
}

func replyRequestContexts(candidates []proactiveReplyCandidate) []replyRequestContext {
	requests := make([]replyRequestContext, 0, len(candidates))
	for _, candidate := range candidates {
		requests = append(requests, requestContextForReply(candidate.Event, candidate.Text))
	}
	return requests
}
