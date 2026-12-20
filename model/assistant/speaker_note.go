package assistant

import (
	"context"
	"strings"
	"time"
)

// 一句话印象：做梦时给发过言的人各写一句跟他聊天最用得上的长期情况（所在地和时差优先），
// 存进人员画像的 note 栏。主回复只给当前发言者带上这一句，不再整份注入长期记忆。

const speakerNoteTag = "speaker_note"

// speakerNotePrompt 是当前发言者的一句话印象，没有时为空。它随发言者变化，只进尾部。
func (r *Runtime) speakerNotePrompt(event MessageEvent) string {
	if strings.TrimSpace(event.UserID) == "" {
		return ""
	}
	profile := event.userProfile
	if !event.userProfileLoaded {
		loaded, ok := r.loadUserMemoryProfile(context.Background(), event)
		if !ok {
			return ""
		}
		profile = loaded
	}
	note := PortraitNote(profile.Portrait)
	if note == "" {
		return ""
	}
	return "<" + speakerNoteTag + ">" + note + "</" + speakerNoteTag + ">"
}

// dreamBotTimezoneLabel 写成「Asia/Shanghai（UTC+08:00）」，给模型算时差用。
func dreamBotTimezoneLabel(location *time.Location, now time.Time) string {
	if location == nil {
		return ""
	}
	_, offset := now.In(location).Zone()
	return location.String() + "（UTC" + formatUTCOffset(offset) + "）"
}

// dreamSpeakerFactLimit 是写一句话印象时每人单独带的长期事实条数。existing_memories
// 整批共用一个上限、按发言先后分，发言靠后的人常常一条都分不到，所以这里每人单列。
const dreamSpeakerFactLimit = 12

// dreamSpeaker 是写一句话印象的素材：这个人已有的印象和他名下的长期事实。
type dreamSpeaker struct {
	UserID     string   `json:"user_id"`
	SenderName string   `json:"sender_name,omitempty"`
	Note       string   `json:"note,omitempty"`
	Facts      []string `json:"facts,omitempty"`
}

// dreamSpeakers 给本批每个发言者取已有印象和最多 dreamSpeakerFactLimit 条非敏感的
// fact / preference。
func (r *Runtime) dreamSpeakers(ctx context.Context, store StructuredMemoryStore, sample MessageEvent, session string, participants []MemoryLedgerParticipant, now time.Time) []dreamSpeaker {
	speakers := make([]dreamSpeaker, 0, len(participants))
	for _, p := range participants {
		speaker := dreamSpeaker{UserID: p.UserID, SenderName: p.SenderName}
		ev := sample
		ev.UserID = p.UserID
		ev.SenderName = p.SenderName
		if profile, ok := r.loadUserMemoryProfile(ctx, ev); ok {
			speaker.Note = PortraitNote(profile.Portrait)
		}
		if store != nil {
			items, err := store.ListStructuredMemories(ctx, StructuredMemoryQuery{
				SubjectUserID: p.UserID,
				Session:       session,
				GroupID:       sample.GroupID,
				Now:           now,
				MaxCandidates: dreamSpeakerFactLimit,
				Kinds:         []MemoryKind{MemoryKindFact, MemoryKindPreference},
			})
			if err == nil {
				for _, item := range items {
					if item.Sensitive || strings.TrimSpace(item.Content) == "" {
						continue
					}
					speaker.Facts = append(speaker.Facts, strings.TrimSpace(item.Content))
				}
			}
		}
		if speaker.Note == "" && len(speaker.Facts) == 0 {
			continue
		}
		speakers = append(speakers, speaker)
	}
	return speakers
}

// applyDreamSpeakerNotes 把做梦写的一句话印象存进画像。只收本批发过言的人，
// 防止模型给没出现的账号乱写；内容没变的不重写。
func (r *Runtime) applyDreamSpeakerNotes(sample MessageEvent, notes []dreamSpeakerNote, participants map[string]string) []MemoryLedgerPortraitChange {
	var changes []MemoryLedgerPortraitChange
	seen := map[string]bool{}
	for _, item := range notes {
		uid := strings.TrimSpace(item.UserID)
		note := strings.Join(strings.Fields(item.Note), " ")
		name, ok := participants[uid]
		if uid == "" || note == "" || !ok || seen[uid] {
			continue
		}
		seen[uid] = true
		ev := sample
		ev.UserID = uid
		ev.SenderName = firstNonEmpty(name, strings.TrimSpace(item.SenderName))
		if before, loaded := r.loadUserMemoryProfile(context.Background(), ev); loaded && PortraitNote(before.Portrait) == note {
			continue
		}
		trait := UserPortraitTrait{Field: PortraitFieldNote, Value: note, Source: PortraitSourceInferred}
		// Administrative：做梦补写不算一次互动，不能给互动次数加一。
		if _, stored := r.writeUserMemory(ev, UserMemoryUpdate{Administrative: true, PortraitTraits: []UserPortraitTrait{trait}}); !stored {
			continue
		}
		changes = append(changes, MemoryLedgerPortraitChange{
			UserID: uid, SenderName: ev.SenderName,
			Field: string(PortraitFieldNote), Label: PortraitFieldLabel(PortraitFieldNote), Value: note, Source: PortraitSourceInferred,
		})
	}
	return changes
}
