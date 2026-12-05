// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// memoryIdentityLinkStore 是和 SQLite 实现同语义的内存版：一边有归属就并进那一边，
// 两边分属不同的人时拒绝。
type memoryIdentityLinkStore struct {
	mu   sync.Mutex
	next int
	rows map[string]IdentityAccount
}

func newMemoryIdentityLinkStore() *memoryIdentityLinkStore {
	return &memoryIdentityLinkStore{rows: map[string]IdentityAccount{}}
}

func (s *memoryIdentityLinkStore) ListIdentityLinks(context.Context) ([]IdentityAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]IdentityAccount, 0, len(s.rows))
	for _, row := range s.rows {
		out = append(out, row)
	}
	return out, nil
}

func (s *memoryIdentityLinkStore) group(person string) []IdentityAccount {
	var out []IdentityAccount
	for _, row := range s.rows {
		if row.PersonID == person {
			out = append(out, row)
		}
	}
	return out
}

func (s *memoryIdentityLinkStore) LinkIdentityAccounts(_ context.Context, a, b IdentityAccount) ([]IdentityAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, b = a.normalized(), b.normalized()
	pa, pb := s.rows[a.key()].PersonID, s.rows[b.key()].PersonID
	person := pa
	switch {
	case pa != "" && pb != "" && pa != pb:
		return nil, ErrIdentityLinkConflict
	case pa == "" && pb == "":
		s.next++
		person = fmt.Sprintf("person-%d", s.next)
	case pa == "":
		person = pb
	}
	for _, account := range []IdentityAccount{a, b} {
		if _, ok := s.rows[account.key()]; !ok {
			account.PersonID = person
			account.CreatedAt = time.Now()
			s.rows[account.key()] = account
		}
	}
	return s.group(person), nil
}

func (s *memoryIdentityLinkStore) UnlinkIdentityAccount(_ context.Context, account IdentityAccount) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	account = account.normalized()
	row, ok := s.rows[account.key()]
	if !ok {
		return false, nil
	}
	delete(s.rows, account.key())
	if rest := s.group(row.PersonID); len(rest) < 2 {
		for _, item := range rest {
			delete(s.rows, item.key())
		}
	}
	return true, nil
}

func (s *memoryIdentityLinkStore) LinkedIdentityAccounts(_ context.Context, account IdentityAccount) ([]IdentityAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row, ok := s.rows[account.normalized().key()]
	if !ok {
		return nil, nil
	}
	return s.group(row.PersonID), nil
}

// profileUserMemoryStore 按 机器人+账号 存画像，和真库的归属规则一致。
type profileUserMemoryStore struct {
	mu          sync.Mutex
	profiles    map[string]UserMemoryProfile
	changes     map[string][]UserFavorabilityChange
	nextChange  int64
	evaluations []RelationshipEvaluationRecord
}

func (s *profileUserMemoryStore) UpdateUserMemory(_ context.Context, event MessageEvent, update UserMemoryUpdate) (UserMemoryProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.profiles == nil {
		s.profiles = map[string]UserMemoryProfile{}
	}
	key := event.ProfileID + "\x00" + event.UserID
	profile, ok := s.profiles[key]
	if !ok {
		profile = UserMemoryProfile{BotProfileID: event.ProfileID, UserID: event.UserID, Favorability: DefaultUserFavorability}
	}
	before := profile.Favorability
	if update.SetFavorability != nil {
		profile.Favorability = *update.SetFavorability
	} else {
		profile.Favorability += update.FavorabilityDelta
	}
	for _, field := range update.PortraitRemovals {
		profile.Portrait, _ = RemovePortraitField(profile.Portrait, field)
	}
	for _, trait := range update.PortraitValueRemovals {
		profile.Portrait, _ = RemovePortraitValue(profile.Portrait, trait.Field, trait.Value)
	}
	if len(update.PortraitTraits) > 0 {
		profile.Portrait = MergePortraitTraits(profile.Portrait, update.PortraitTraits, time.Now())
	}
	s.profiles[key] = profile
	if profile.Favorability != before && (update.SetFavorability != nil || update.FavorabilityDelta != 0) {
		if s.changes == nil {
			s.changes = map[string][]UserFavorabilityChange{}
		}
		s.nextChange++
		change := UserFavorabilityChange{
			ID:         s.nextChange,
			UserID:     event.UserID,
			Delta:      profile.Favorability - before,
			Before:     before,
			After:      profile.Favorability,
			Source:     firstNonEmpty(update.FavorabilityChangeSource, "interaction"),
			Reason:     update.FavorabilityChangeReason,
			OperatorID: update.FavorabilityChangeOperator,
			GroupID:    event.GroupID,
			MessageID:  event.MessageID,
			CreatedAt:  time.Now(),
		}
		s.changes[key] = append([]UserFavorabilityChange{change}, s.changes[key]...)
	}
	return profile, nil
}

func (s *profileUserMemoryStore) GetUserMemory(_ context.Context, botProfileID, userID string) (UserMemoryProfile, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	profile, ok := s.profiles[botProfileID+"\x00"+userID]
	return profile, ok, nil
}

func (s *profileUserMemoryStore) changesBeforeLocked(botProfileID, userID string, beforeID int64) []UserFavorabilityChange {
	items := s.changes[botProfileID+"\x00"+userID]
	if beforeID <= 0 {
		return append([]UserFavorabilityChange(nil), items...)
	}
	out := make([]UserFavorabilityChange, 0, len(items))
	for _, item := range items {
		if item.ID < beforeID {
			out = append(out, item)
		}
	}
	return out
}

func (s *profileUserMemoryStore) ListUserFavorabilityChanges(_ context.Context, botProfileID, userID string, beforeID int64, limit int) ([]UserFavorabilityChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := s.changesBeforeLocked(botProfileID, userID, beforeID)
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

func (s *profileUserMemoryStore) CountUserFavorabilityChanges(_ context.Context, botProfileID, userID string, beforeID int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.changesBeforeLocked(botProfileID, userID, beforeID)), nil
}

func (s *profileUserMemoryStore) RecordRelationshipEvaluation(_ context.Context, record RelationshipEvaluationRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evaluations = append(s.evaluations, record)
	return nil
}

const (
	identityTestQQOwner   = "10001"
	identityTestQQBot     = "20002"
	identityTestTGUser    = "30003"
	identityTestTGBot     = "40004"
	identityTestStranger  = "50005"
	identityTestMarkedBot = "60006"
)

// newIdentityLinkTestRuntime 起一个两台机器人的实例：QQ（OneBot，配了主人）和
// Telegram（没配主人）。
func newIdentityLinkTestRuntime(t *testing.T, mutate func(qq, tg *BotConfig)) (*Runtime, *recordingChannel, *memoryIdentityLinkStore) {
	t.Helper()
	channel := &recordingChannel{}
	qq := BotConfig{ID: "qq", Platform: PlatformOneBotV11, Enabled: true, OwnerID: identityTestQQOwner, BotAccount: identityTestQQBot, MarkedBotIDs: []string{identityTestMarkedBot}}
	tg := BotConfig{ID: "tg", Platform: PlatformTelegram, Enabled: true, BotAccount: identityTestTGBot}
	qq.PrivateAdmission.Mode, tg.PrivateAdmission.Mode = PrivateAdmissionAll, PrivateAdmissionAll
	if mutate != nil {
		mutate(&qq, &tg)
	}
	r := NewRuntime(qq, channel, NewPluginManager(), nil, nil, nil, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{qq, tg}})
	store := newMemoryIdentityLinkStore()
	r.SetIdentityLinkStore(store)
	return r, channel, store
}

func identityTestEvent(profile, platform string, kind EventKind, userID, text string) MessageEvent {
	event := MessageEvent{
		Kind: kind, ProfileID: profile, ContextNamespace: profile, Platform: platform, UserID: userID,
		SenderName: "Alice", MessageID: fmt.Sprintf("m-%s-%s-%d", profile, userID, time.Now().UnixNano()),
		RawMessage: text, Segments: []MessageSegment{{Type: "text", Data: map[string]string{"text": text}}},
	}
	if kind == EventKindGroup {
		event.GroupID = "77001"
		event.ToMe = true
	}
	return event
}

func lastIdentityReply(t *testing.T, channel *recordingChannel) string {
	t.Helper()
	sent := channel.sentSnapshot()
	if len(sent) == 0 {
		t.Fatal("bot sent nothing")
	}
	return sent[len(sent)-1].Text
}

func identityBindCodeFrom(t *testing.T, reply string) string {
	t.Helper()
	code := regexp.MustCompile(`\d{8}`).FindString(reply)
	if code == "" {
		t.Fatalf("no code in reply %q", reply)
	}
	return code
}

// bindQQOwnerToTelegram 走一遍自助绑定：QQ 私聊取码，Telegram 私聊兑码。
func bindQQOwnerToTelegram(t *testing.T, r *Runtime, channel *recordingChannel) string {
	t.Helper()
	ctx := context.Background()
	if !r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "/bind")) {
		t.Fatal("issue command not handled")
	}
	code := identityBindCodeFrom(t, lastIdentityReply(t, channel))
	redeem := identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind "+code)
	redeem.SenderUsername = "alice_tg"
	if !r.handleIdentityBind(ctx, redeem) {
		t.Fatal("redeem command not handled")
	}
	return lastIdentityReply(t, channel)
}

func TestIdentityBindLinksAccountsAcrossBotsAndSharesOwner(t *testing.T) {
	r, channel, store := newIdentityLinkTestRuntime(t, nil)
	tgEvent := identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "你好")
	if r.withLinkedOwner(tgEvent).linkedOwner {
		t.Fatal("unlinked account must not be owner")
	}

	reply := bindQQOwnerToTelegram(t, r, channel)
	if !strings.Contains(reply, "已关联") || !strings.Contains(reply, "QQ") || !strings.Contains(reply, "主人") {
		t.Fatalf("unexpected redeem reply %q", reply)
	}
	rows, _ := store.ListIdentityLinks(context.Background())
	if len(rows) != 2 || rows[0].PersonID != rows[1].PersonID {
		t.Fatalf("store rows = %#v", rows)
	}

	// 关联到 QQ 机器人的主人后，在没配主人的 Telegram 机器人上按主人认，各条权限入口都一致。
	marked := r.withLinkedOwner(tgEvent)
	cfg := r.effectiveConfigForEvent(marked)
	if !cfg.IsOwnerEvent(marked) || !cfg.IsManagerEvent(marked) || !r.relationshipPolicy(context.Background(), marked).Owner {
		t.Fatal("linked account should be owner on the Telegram bot")
	}
	if cfg.IsAdminEvent(marked) {
		t.Fatal("linked owner must not also count as admin")
	}
	// 主人配置本身不被改写：私聊通知仍然发给配置里的那个号。
	if r.profileConfig("tg").OwnerID != "" {
		t.Fatal("owner config must not be rewritten")
	}
	// 机器人消息、自己发出的消息不认。
	botEvent := tgEvent
	botEvent.SenderIsBot = true
	if r.withLinkedOwner(botEvent).linkedOwner {
		t.Fatal("bot messages must not inherit owner")
	}
	// 关联标记只对它算出来的那台机器人有效。
	if r.profileConfig("qq").IsOwnerEvent(marked) {
		t.Fatal("linked flag must not apply to another bot's config")
	}

	// 解除关联后重新进门就不再是主人。
	if _, err := r.UnlinkIdentityAccount(context.Background(), IdentityAccount{ProfileID: "tg", Platform: PlatformTelegram, UserID: identityTestTGUser}); err != nil {
		t.Fatal(err)
	}
	if r.withLinkedOwner(tgEvent).linkedOwner {
		t.Fatal("unlinked account must lose owner")
	}
}

func TestIdentityBindLinkedOwnerRespectsConfiguredOwners(t *testing.T) {
	// Telegram 机器人配了别的主人：关联到 QQ 主人不能顶替它。
	r, channel, _ := newIdentityLinkTestRuntime(t, func(_, tg *BotConfig) { tg.OwnerID = "39999" })
	bindQQOwnerToTelegram(t, r, channel)
	tgEvent := identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "你好")
	if r.withLinkedOwner(tgEvent).linkedOwner {
		t.Fatal("configured owner of the Telegram bot must win over a linked owner of another bot")
	}

	// 实例里还有另一位主人时，没配主人的机器人不交给其中任何一位。
	r, channel, _ = newIdentityLinkTestRuntime(t, nil)
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{
		r.profileConfig("qq"), r.profileConfig("tg"),
		{ID: "qq2", Platform: PlatformOneBotV11, Enabled: true, OwnerID: "10777"},
	}})
	bindQQOwnerToTelegram(t, r, channel)
	if r.withLinkedOwner(tgEvent).linkedOwner {
		t.Fatal("ownerless bot must not be inherited when the instance has several owners")
	}
}

func TestIdentityBindCodeExpiresAndIsSingleUse(t *testing.T) {
	r, channel, store := newIdentityLinkTestRuntime(t, nil)
	now := time.Unix(1_790_000_000, 0)
	r.now = func() time.Time { return now }
	ctx := context.Background()
	r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "/bind"))
	code := identityBindCodeFrom(t, lastIdentityReply(t, channel))
	now = now.Add(identityBindCodeTTL + time.Second)
	r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind "+code))
	if reply := lastIdentityReply(t, channel); !strings.Contains(reply, "已过期") {
		t.Fatalf("expired code reply %q", reply)
	}
	if rows, _ := store.ListIdentityLinks(ctx); len(rows) != 0 {
		t.Fatalf("expired code must not link, rows=%#v", rows)
	}

	// 同一台机器人上兑自己的码不行，码同时作废。
	r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "/bind"))
	code = identityBindCodeFrom(t, lastIdentityReply(t, channel))
	r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "/bind "+code))
	if reply := lastIdentityReply(t, channel); !strings.Contains(reply, "另一个平台") {
		t.Fatalf("self redeem reply %q", reply)
	}
	r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind "+code))
	if reply := lastIdentityReply(t, channel); !strings.Contains(reply, "已过期") {
		t.Fatalf("used code must be gone, reply %q", reply)
	}
}

func TestIdentityBindRateLimitsWrongCodes(t *testing.T) {
	r, channel, _ := newIdentityLinkTestRuntime(t, nil)
	ctx := context.Background()
	r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "/bind"))
	code := identityBindCodeFrom(t, lastIdentityReply(t, channel))
	wrong := identityBindWrongCode(code)
	for range identityBindAccountFailureLimit {
		r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestStranger, "/bind "+wrong))
	}
	r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestStranger, "/bind "+code))
	if reply := lastIdentityReply(t, channel); !strings.Contains(reply, "次数太多") {
		t.Fatalf("guessing account should be locked out, reply %q", reply)
	}
}

func identityBindWrongCode(code string) string {
	if code == "00000000" {
		return "00000001"
	}
	return "00000000"
}

// 很多账号一起输错，也不能让别人十分钟里都绑不了。
func TestIdentityBindWrongCodesFromManyAccountsDoNotLockOthers(t *testing.T) {
	r, channel, store := newIdentityLinkTestRuntime(t, nil)
	ctx := context.Background()
	for i := range 300 {
		guesser := fmt.Sprintf("%d", 70000+i)
		r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, guesser, "/bind 00000000"))
	}
	if reply := bindQQOwnerToTelegram(t, r, channel); !strings.Contains(reply, "已关联") {
		t.Fatalf("bind after others' wrong guesses reply %q", reply)
	}
	if rows, _ := store.ListIdentityLinks(ctx); len(rows) != 2 {
		t.Fatalf("want 2 linked rows, got %#v", rows)
	}
}

// 私聊准入照常生效：关了私聊就不理；准入没放行的人拿不到码、输错不回话，但能兑别处拿到的码。
func TestIdentityBindHonorsPrivateAdmission(t *testing.T) {
	ctx := context.Background()
	r, channel, _ := newIdentityLinkTestRuntime(t, func(qq, tg *BotConfig) {
		tg.PrivateAdmission.Mode = PrivateAdmissionDisabled
	})
	if r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind")) {
		t.Fatal("bot with private chat disabled must not handle the issue command")
	}
	if r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind 00000000")) {
		t.Fatal("bot with private chat disabled must not handle the redeem command")
	}
	if sent := channel.sentSnapshot(); len(sent) != 0 {
		t.Fatalf("disabled private chat must stay silent, sent %#v", sent)
	}

	r, channel, store := newIdentityLinkTestRuntime(t, func(qq, tg *BotConfig) {
		tg.PrivateAdmission.Mode = PrivateAdmissionOwnerOnly
	})
	if r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind")) {
		t.Fatal("non-admitted user must not get a code")
	}
	r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "/bind"))
	code := identityBindCodeFrom(t, lastIdentityReply(t, channel))
	before := len(channel.sentSnapshot())
	if !r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind "+identityBindWrongCode(code))) {
		t.Fatal("wrong code from non-admitted user should be consumed")
	}
	if len(channel.sentSnapshot()) != before {
		t.Fatal("wrong code from non-admitted user must not get a reply")
	}
	if !r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind "+code)) {
		t.Fatal("valid code from non-admitted user should be redeemed")
	}
	if reply := lastIdentityReply(t, channel); !strings.Contains(reply, "已关联") || !strings.Contains(reply, "主人") {
		t.Fatalf("valid code reply %q", reply)
	}
	if rows, _ := store.ListIdentityLinks(ctx); len(rows) != 2 {
		t.Fatalf("want 2 linked rows, got %#v", rows)
	}
}

func TestIdentityBindNotIssuedInGroupAndLeakedCodeRevoked(t *testing.T) {
	r, channel, store := newIdentityLinkTestRuntime(t, nil)
	ctx := context.Background()
	groupAddressed := identityTestEvent("qq", PlatformOneBotV11, EventKindGroup, identityTestQQOwner, "/bind")
	groupAddressed.SelfID = identityTestQQBot
	groupAddressed.Segments = []MessageSegment{
		{Type: "at", Data: map[string]string{"qq": identityTestQQBot}},
		{Type: "text", Data: map[string]string{"text": " /bind"}},
	}
	if !r.handleIdentityBind(ctx, groupAddressed) {
		t.Fatal("group command addressed to the bot should be answered")
	}
	if reply := lastIdentityReply(t, channel); regexp.MustCompile(`\d{6}`).MatchString(reply) || !strings.Contains(reply, "私聊") {
		t.Fatalf("group reply must not carry a code: %q", reply)
	}
	// 没点名机器人的群内单独 /bind 静默吞掉，不回话。
	before := len(channel.sentSnapshot())
	quiet := identityTestEvent("qq", PlatformOneBotV11, EventKindGroup, identityTestQQOwner, "/bind")
	quiet.ToMe = false
	if !r.handleIdentityBind(ctx, quiet) || len(channel.sentSnapshot()) != before {
		t.Fatal("unaddressed group /bind must be silently ignored without replying")
	}

	r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "/bind"))
	code := identityBindCodeFrom(t, lastIdentityReply(t, channel))
	leaked := identityTestEvent("tg", PlatformTelegram, EventKindGroup, identityTestTGUser, "/bind@tg_bot "+code)
	leaked.SelfUsername = "tg_bot"
	r.handleIdentityBind(ctx, leaked)
	if reply := lastIdentityReply(t, channel); !strings.Contains(reply, "已作废") {
		t.Fatalf("leaked code reply %q", reply)
	}
	r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind "+code))
	if rows, _ := store.ListIdentityLinks(ctx); len(rows) != 0 {
		t.Fatalf("code leaked in a group must not link, rows=%#v", rows)
	}
}

func TestIdentityBindRejectsBotAccounts(t *testing.T) {
	r, channel, store := newIdentityLinkTestRuntime(t, nil)
	ctx := context.Background()
	for _, id := range []string{identityTestQQBot, identityTestMarkedBot} {
		r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, id, "/bind"))
		if reply := lastIdentityReply(t, channel); !strings.Contains(reply, "机器人账号") {
			t.Fatalf("bot account %s got reply %q", id, reply)
		}
	}
	_, err := r.LinkIdentityAccounts(ctx,
		IdentityAccount{ProfileID: "qq", Platform: PlatformOneBotV11, UserID: identityTestQQOwner},
		IdentityAccount{ProfileID: "tg", Platform: PlatformTelegram, UserID: identityTestTGBot})
	if err == nil || !strings.Contains(err.Error(), "机器人账号") {
		t.Fatalf("linking a bot account err=%v", err)
	}
	if rows, _ := store.ListIdentityLinks(ctx); len(rows) != 0 {
		t.Fatalf("bot accounts must not be stored, rows=%#v", rows)
	}
}

func TestIdentityLinksToolOwnerOnly(t *testing.T) {
	r, _, store := newIdentityLinkTestRuntime(t, func(qq, _ *BotConfig) { qq.AdminIDs = []string{"10888"} })
	ctx := context.Background()
	input := map[string]any{"operation": "link", "user_id": identityTestQQOwner, "other_profile_id": "tg", "other_user_id": identityTestTGUser}

	for _, id := range []string{identityTestStranger, "10888"} {
		tool := newDianaIdentityLinksTool(r, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, id, "关联"))
		if _, err := tool.Run(ctx, input); err == nil {
			t.Fatalf("%s must not manage identity links", id)
		}
	}
	if rows, _ := store.ListIdentityLinks(ctx); len(rows) != 0 {
		t.Fatalf("rejected calls must not write, rows=%#v", rows)
	}

	owner := newDianaIdentityLinksTool(r, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "关联"))
	out, err := owner.Run(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	var linked struct {
		Person IdentityPerson `json:"person"`
	}
	if err := json.Unmarshal([]byte(out), &linked); err != nil || len(linked.Person.Accounts) != 2 {
		t.Fatalf("link result %s err=%v", out, err)
	}
	out, err = owner.Run(ctx, map[string]any{"operation": "list"})
	if err != nil || !strings.Contains(out, identityTestTGUser) || !strings.Contains(out, `"profile_id":"tg"`) {
		t.Fatalf("list result %s err=%v", out, err)
	}
	if _, err := owner.Run(ctx, map[string]any{"operation": "link", "user_id": identityTestQQOwner, "other_profile_id": "nope", "other_user_id": "1"}); err == nil {
		t.Fatal("unknown bot must be rejected")
	}
	if _, err := owner.Run(ctx, map[string]any{"operation": "unlink", "profile_id": "tg", "user_id": identityTestTGUser}); err != nil {
		t.Fatal(err)
	}
	if rows, _ := store.ListIdentityLinks(ctx); len(rows) != 0 {
		t.Fatalf("unlink should drop the lone account too, rows=%#v", rows)
	}
}

func TestIdentityLinksToolRegisteredForOwnerOnlyAndBlockedInSafeMode(t *testing.T) {
	r, _, _ := newIdentityLinkTestRuntime(t, func(qq, _ *BotConfig) {
		qq.AgentEnabled = true
		qq.AdminIDs = []string{"10888"}
	})
	ctx := context.Background()
	has := func(userID string) bool {
		event := identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, userID, "hi")
		cfg := r.effectiveConfigForEvent(event)
		registry, err := r.newReplyAgentRegistry(ctx, cfg, event, r.relationshipPolicy(ctx, event), nil)
		if err != nil {
			t.Fatal(err)
		}
		_, ok := registry.Get(dianaIdentityLinksToolName)
		return ok
	}
	if !has(identityTestQQOwner) {
		t.Fatal("owner should get identity_links")
	}
	if has("10888") || has(identityTestStranger) {
		t.Fatal("admins and members must not get identity_links")
	}
	found := false
	for _, rule := range AgentSafeModeRules {
		if rule.Tool == dianaIdentityLinksToolName {
			found = strings.Join(rule.Operations, ",") == "link,unlink"
		}
	}
	if !found {
		t.Fatal("safe mode must block identity_links link/unlink")
	}
}

func TestIdentityLinksMergeFavorabilityAndPrompt(t *testing.T) {
	r, channel, _ := newIdentityLinkTestRuntime(t, nil)
	memory := &profileUserMemoryStore{profiles: map[string]UserMemoryProfile{
		"qq\x00" + identityTestQQOwner: {BotProfileID: "qq", UserID: identityTestQQOwner, Favorability: 60, MessageCount: 5,
			Portrait: []UserPortraitTrait{{Field: "city", Value: "杭州"}}},
		"tg\x00" + identityTestTGUser: {BotProfileID: "tg", UserID: identityTestTGUser, Favorability: 25, MessageCount: 2},
	}}
	r.SetUserMemoryStore(memory)
	bindQQOwnerToTelegram(t, r, channel)

	event := r.withLinkedOwner(identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "你好"))
	profile, ok := r.loadUserMemoryProfile(context.Background(), event)
	// 25 + (60 - 10)：只累加关联账号相对起始分的变化。
	if !ok || profile.Favorability != 75 || profile.MessageCount != 7 || len(profile.Portrait) != 1 {
		t.Fatalf("merged profile = %#v ok=%v", profile, ok)
	}
	// 写仍只写当前账号。
	if _, ok := r.writeUserMemory(event, UserMemoryUpdate{FavorabilityDelta: 3}); !ok {
		t.Fatal("write failed")
	}
	if memory.profiles["qq\x00"+identityTestQQOwner].Favorability != 60 || memory.profiles["tg\x00"+identityTestTGUser].Favorability != 28 {
		t.Fatalf("write must stay on the current account: %#v", memory.profiles)
	}

	// 当前账号还没建档：按起始分算。
	fresh := &profileUserMemoryStore{profiles: map[string]UserMemoryProfile{
		"qq\x00" + identityTestQQOwner: {BotProfileID: "qq", UserID: identityTestQQOwner, Favorability: -40, MessageCount: 9},
	}}
	r.SetUserMemoryStore(fresh)
	profile, _ = r.loadUserMemoryProfile(context.Background(), event)
	if profile.Favorability != -40 {
		t.Fatalf("negative favorability must carry over, got %d", profile.Favorability)
	}

	prompt := r.linkedIdentityPrompt(event, r.effectiveConfigForEvent(event))
	if !strings.Contains(prompt, "QQ Alice（"+identityTestQQOwner+"）") {
		t.Fatalf("linked prompt = %q", prompt)
	}
	stranger := identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestStranger, "你好")
	if r.linkedIdentityPrompt(stranger, r.effectiveConfigForEvent(stranger)) != "" {
		t.Fatal("unlinked speakers get no linked-account line")
	}
	// 关联账号不再每轮动态注入系统提示词，头部和尾部均不随关联变化。
	head, tail := r.systemPromptPartsWithRelationshipAndAgentTools(event, nil, false, r.relationshipPolicy(context.Background(), event), false, nil)
	if strings.Contains(head, identityTestQQOwner) || strings.Contains(tail, "QQ Alice（"+identityTestQQOwner+"）") {
		t.Fatalf("linked accounts should not bloat per-turn system prompt")
	}
}

func TestIdentityLinksPersonalMemoryQueryAndRanking(t *testing.T) {
	r, channel, _ := newIdentityLinkTestRuntime(t, nil)
	bindQQOwnerToTelegram(t, r, channel)
	event := identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "喝什么")
	query := r.memoryQueryForEvent(context.Background(), event, "喝什么", 20)
	if len(query.LinkedSubjects) != 1 || query.LinkedSubjects[0] != (StructuredMemorySubject{Namespace: "qq:", UserID: identityTestQQOwner}) {
		t.Fatalf("linked subjects = %#v", query.LinkedSubjects)
	}
	stranger := identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestStranger, "喝什么")
	if subjects := r.memoryQueryForEvent(context.Background(), stranger, "喝什么", 20).LinkedSubjects; len(subjects) != 0 {
		t.Fatalf("stranger must not read linked memories: %#v", subjects)
	}

	items := []StructuredMemoryItem{
		{ID: "own", SubjectUserID: identityTestQQOwner, Visibility: MemoryVisibilityUser, SourceSession: "qq:private:" + identityTestQQOwner,
			Kind: MemoryKindInstruction, Content: "回复永远带颜文字", Confidence: 0.95, Importance: 0.9},
		{ID: "session", SubjectUserID: identityTestQQOwner, Visibility: MemoryVisibilitySession, SourceSession: "qq:group:77001",
			Kind: MemoryKindInstruction, Content: "群里的说法", Confidence: 0.95, Importance: 0.9},
	}
	markLinkedMemorySubjects(query, items)
	if !items[0].LinkedSubject || items[1].LinkedSubject {
		t.Fatalf("only the linked account's user-visible memory is marked: %#v", items)
	}
	ranked := rankStructuredMemories(items[:1], event, "喝什么", time.Now())
	if len(ranked) != 1 {
		t.Fatalf("linked core memory should be kept as the speaker's own, got %#v", ranked)
	}
}

// 提醒、定时任务到点时的来源事件是从记录重建的，关联算主人的人照样算主人。
func TestReminderSourceEventKeepsLinkedOwner(t *testing.T) {
	r, channel, _ := newIdentityLinkTestRuntime(t, nil)
	item := Reminder{ProfileID: "tg", ContextNamespace: "tg", Platform: PlatformTelegram, UserID: identityTestTGUser, Message: "查一下天气"}
	cfg := r.effectiveConfigForEvent(reminderSourceEvent(item))
	if cfg.IsOwnerEvent(r.sourceEventForReminder(item)) {
		t.Fatal("unlinked account must not be owner")
	}
	if reply := bindQQOwnerToTelegram(t, r, channel); !strings.Contains(reply, "已关联") {
		t.Fatalf("bind reply %q", reply)
	}
	if !cfg.IsOwnerEvent(r.sourceEventForReminder(item)) {
		t.Fatal("reminder from linked owner account must count as owner")
	}
	if cfg.IsOwnerEvent(reminderSourceEvent(item)) {
		t.Fatal("bare rebuilt event carries no link flag; callers must use sourceEventForReminder")
	}
}

// relationship 工具的单查、群榜与变动流水都要合并跨平台关联账号，同时在群聊里不泄露另一平台账号与群号。
func TestRelationshipToolMergesLinkedAccountsGetListAndHistory(t *testing.T) {
	r, channel, _ := newIdentityLinkTestRuntime(t, nil)
	now := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
	memory := &profileUserMemoryStore{
		profiles: map[string]UserMemoryProfile{
			"qq\x00" + identityTestQQOwner: {
				BotProfileID: "qq", UserID: identityTestQQOwner, DisplayName: "Alice",
				Favorability: 189, MessageCount: 100,
				Portrait: []UserPortraitTrait{
					{Field: PortraitFieldOccupation, Label: "职业", Value: "做后端开发", Source: PortraitSourceStated},
				},
			},
			"tg\x00" + identityTestTGUser: {
				BotProfileID: "tg", UserID: identityTestTGUser, DisplayName: "AliceTG",
				Favorability: 21, MessageCount: 25,
				Portrait: []UserPortraitTrait{
					{Field: PortraitFieldResidence, Label: "居住地点", Value: "住在杭州", Source: PortraitSourceStated},
					// 单值栏目在当前账号已有值时，不再把关联账号的旧值并排叠上来。
					{Field: PortraitFieldOccupation, Label: "职业", Value: "旧职业", Source: PortraitSourceInferred},
				},
			},
			"qq\x00" + identityTestStranger: {
				BotProfileID: "qq", UserID: identityTestStranger, DisplayName: "Bob",
				Favorability: 195, MessageCount: 50,
			},
		},
		changes: map[string][]UserFavorabilityChange{
			"qq\x00" + identityTestQQOwner: {
				{ID: 30, UserID: identityTestQQOwner, Delta: -1, Before: 190, After: 189, Source: "interaction", Reason: "QQ 扣分", GroupID: "77001", MessageID: "m-30", CreatedAt: now.Add(-1 * time.Hour)},
				{ID: 10, UserID: identityTestQQOwner, Delta: 2, Before: 188, After: 190, Source: "interaction", Reason: "QQ 加分", GroupID: "77001", MessageID: "m-10", CreatedAt: now.Add(-3 * time.Hour)},
			},
			"tg\x00" + identityTestTGUser: {
				{ID: 20, UserID: identityTestTGUser, Delta: 1, Before: 20, After: 21, Source: "interaction", Reason: "TG 加分", GroupID: "-90001", MessageID: "tg-20", CreatedAt: now.Add(-2 * time.Hour)},
			},
		},
	}
	r.SetUserMemoryStore(memory)
	bindQQOwnerToTelegram(t, r, channel)

	ctx := context.Background()

	// 1. QQ 私聊本人单查：好感度 189 + (21 - 10) = 200，消息数 125，画像合并且单值栏目不冲突，变更记录合并且带平台名。
	qqPrivate := r.withLinkedOwner(identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "好感度多少了"))
	res := runRelationshipGet(t, ctx, r, qqPrivate, map[string]any{"history_limit": 2})
	if res.Target.Favorability != 200 || res.Target.MessageCount != 125 || !res.Target.Owner || res.Target.ScheduleLimit != 50 {
		t.Fatalf("QQ private merged target = %+v", res.Target)
	}
	if len(res.Target.Portrait) != 2 {
		t.Fatalf("QQ private merged portrait should keep 2 traits (no duplicate single-value field), got %+v", res.Target.Portrait)
	}
	if res.Target.RecentChangesTotal != 3 || len(res.Target.RecentChanges) != 2 ||
		res.Target.RecentChanges[0].ID != 30 || res.Target.RecentChanges[1].ID != 20 {
		t.Fatalf("merged recent changes page 1 = %+v", res.Target.RecentChanges)
	}
	tgChange := res.Target.RecentChanges[1]
	if tgChange.UserID != identityTestQQOwner || tgChange.GroupID != "" || tgChange.MessageID != "" || tgChange.Platform != "Telegram" {
		t.Fatalf("linked change in private self view = %+v", tgChange)
	}
	if res.Target.RecentChangesPage == nil || res.Target.RecentChangesPage.RemainingCount != 1 {
		t.Fatalf("expected remaining page, got %+v", res.Target.RecentChangesPage)
	}
	page2 := runRelationshipGet(t, ctx, r, qqPrivate, map[string]any{"history_limit": 2, "cursor": res.Target.RecentChangesPage.NextCursor})
	if len(page2.Target.RecentChanges) != 1 || page2.Target.RecentChanges[0].ID != 10 || page2.Target.RecentChangesPage != nil {
		t.Fatalf("merged recent changes page 2 = %+v", page2.Target)
	}

	// 2. Telegram 关联主人私聊单查：同样看到合并分 200、bot_owner=true，且禁止自设好感度。
	tgPrivate := r.withLinkedOwner(identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "好感度多少了"))
	tgRes := runRelationshipGet(t, ctx, r, tgPrivate, map[string]any{})
	if tgRes.Target.Favorability != 200 || !tgRes.Target.Owner || tgRes.Target.ScheduleLimit != 50 {
		t.Fatalf("TG linked owner target = %+v", tgRes.Target)
	}
	if _, err := newDianaRelationshipTool(r, tgPrivate).Run(ctx, map[string]any{"operation": "set", "target_user_id": identityTestTGUser, "value": 500}); err == nil || !strings.Contains(err.Error(), "不能自己给自己设置") {
		t.Fatalf("linked owner must not set own favorability, got err=%v", err)
	}

	// 3. QQ 群聊中普通成员查别人和查群榜：分数合并（200 > 195 排第一），但变动记录不泄露另一平台名和账号。
	channel.apiResponses = map[string]map[string]any{
		"get_group_member_info": {"group_id": 77001, "user_id": 10001, "nickname": "Alice", "role": "member"},
		"get_group_member_list": {
			"members": []any{
				map[string]any{"group_id": "77001", "user_id": identityTestStranger, "nickname": "Bob"},
				map[string]any{"group_id": "77001", "user_id": identityTestQQOwner, "nickname": "Alice"},
			},
		},
	}
	groupStranger := identityTestEvent("qq", PlatformOneBotV11, EventKindGroup, identityTestStranger, "查榜")
	groupGet := runRelationshipGet(t, ctx, r, groupStranger, map[string]any{"target_user_id": identityTestQQOwner, "history_limit": 5})
	if groupGet.Target.Favorability != 200 || groupGet.Target.MessageCount != 125 || !groupGet.Target.Owner {
		t.Fatalf("group get merged target = %+v", groupGet.Target)
	}
	if len(groupGet.Target.RecentChanges) != 3 || groupGet.Target.RecentChanges[1].Platform != "" || groupGet.Target.RecentChanges[1].UserID != identityTestQQOwner {
		t.Fatalf("group get must not leak linked platform/account: %+v", groupGet.Target.RecentChanges)
	}
	listRaw, err := newDianaRelationshipTool(r, groupStranger).Run(ctx, map[string]any{"operation": "list"})
	if err != nil {
		t.Fatal(err)
	}
	var listRes dianaRelationshipResult
	if err := json.Unmarshal([]byte(listRaw), &listRes); err != nil {
		t.Fatal(err)
	}
	if len(listRes.Items) != 2 || listRes.Items[0].UserID != identityTestQQOwner || listRes.Items[0].Favorability != 200 {
		t.Fatalf("group list must rank by merged favorability: %+v", listRes.Items)
	}

	// 4. 当前平台未建档、仅关联平台有记录时，HasHistory 必须为 true 且返回合并分。
	delete(memory.profiles, "tg\x00"+identityTestTGUser)
	freshTG := runRelationshipGet(t, ctx, r, tgPrivate, map[string]any{})
	if !freshTG.Target.HasHistory || freshTG.Target.Favorability != 189 {
		t.Fatalf("fresh TG account linked to QQ(189) should report HasHistory=true & Favorability=189, got %+v", freshTG.Target)
	}
}

// 主人设分/增减分要对齐合并后的最终分数；画像设置不覆盖关联画像，忘掉画像会同步清理关联账号上的对应条目。
func TestRelationshipToolSetAdjustAndPortraitForgetWithLinkedAccounts(t *testing.T) {
	r, _, _ := newIdentityLinkTestRuntime(t, nil)
	ctx := context.Background()
	if _, err := r.LinkIdentityAccounts(ctx,
		IdentityAccount{ProfileID: "qq", Platform: PlatformOneBotV11, UserID: "10005", DisplayName: "MemberQQ"},
		IdentityAccount{ProfileID: "tg", Platform: PlatformTelegram, UserID: "30005", DisplayName: "MemberTG"},
	); err != nil {
		t.Fatal(err)
	}
	memory := &profileUserMemoryStore{
		profiles: map[string]UserMemoryProfile{
			"qq\x0010005": {
				BotProfileID: "qq", UserID: "10005", DisplayName: "MemberQQ",
				Favorability: 50, MessageCount: 10,
				Portrait: []UserPortraitTrait{
					{Field: PortraitFieldOther, Label: "其他", Value: "左撇子", Source: PortraitSourceManual},
				},
			},
			"tg\x0030005": {
				BotProfileID: "tg", UserID: "30005", DisplayName: "MemberTG",
				Favorability: 30, MessageCount: 4,
				Portrait: []UserPortraitTrait{
					{Field: PortraitFieldResidence, Label: "居住地点", Value: "住在上海", Source: PortraitSourceStated},
					{Field: PortraitFieldOther, Label: "其他", Value: "对猫毛过敏", Source: PortraitSourceStated},
				},
			},
		},
	}
	r.SetUserMemoryStore(memory)

	// 1. 主人 set value=90：关联偏移为 30-10=+20，应把 QQ 原分写成 70，合并后正好 90，TG 保持 30 不动。
	ownerQQ := identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "改分")
	setRaw, err := newDianaRelationshipTool(r, ownerQQ).Run(ctx, map[string]any{"operation": "set", "target_user_id": "10005", "value": 90})
	if err != nil {
		t.Fatal(err)
	}
	var setRes dianaRelationshipResult
	if err := json.Unmarshal([]byte(setRaw), &setRes); err != nil {
		t.Fatal(err)
	}
	if setRes.Target.Favorability != 90 || !strings.Contains(setRes.Message, "90") {
		t.Fatalf("set merged favorability mismatch: %+v", setRes)
	}
	if memory.profiles["qq\x0010005"].Favorability != 70 || memory.profiles["tg\x0030005"].Favorability != 30 {
		t.Fatalf("raw profiles after set: qq=%d tg=%d", memory.profiles["qq\x0010005"].Favorability, memory.profiles["tg\x0030005"].Favorability)
	}

	// 2. 主人 adjust delta=-15：QQ 70->55，合并后 75，TG 仍为 30。
	adjRaw, err := newDianaRelationshipTool(r, ownerQQ).Run(ctx, map[string]any{"operation": "adjust", "target_user_id": "10005", "delta": -15})
	if err != nil {
		t.Fatal(err)
	}
	var adjRes dianaRelationshipResult
	if err := json.Unmarshal([]byte(adjRaw), &adjRes); err != nil {
		t.Fatal(err)
	}
	if adjRes.Target.Favorability != 75 || memory.profiles["qq\x0010005"].Favorability != 55 || memory.profiles["tg\x0030005"].Favorability != 30 {
		t.Fatalf("adjust mismatch: res=%+v qq=%d tg=%d", adjRes.Target, memory.profiles["qq\x0010005"].Favorability, memory.profiles["tg\x0030005"].Favorability)
	}

	// 3. 本人在 QQ 上新增画像条目，返回的 snapshot 必须保留关联 TG 的画像，不被单账号覆盖。
	memberQQ := identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, "10005", "记一下")
	pSetRaw, err := newDianaRelationshipTool(r, memberQQ).Run(ctx, map[string]any{"operation": "portrait_set", "portrait_field": "interest", "portrait_value": "打羽毛球"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(pSetRaw, "住在上海") || !strings.Contains(pSetRaw, "打羽毛球") {
		t.Fatalf("portrait_set lost linked traits: %s", pSetRaw)
	}

	// 4. 本人在 QQ 上忘掉一条只存在关联 TG 账号里的画像，应同步删掉 TG 里的那条。
	if _, err := newDianaRelationshipTool(r, memberQQ).Run(ctx, map[string]any{"operation": "portrait_forget", "portrait_field": "other", "portrait_value": "猫毛过敏"}); err != nil {
		t.Fatal(err)
	}
	if portraitHasValue(memory.profiles["tg\x0030005"].Portrait, PortraitFieldOther, "对猫毛过敏") {
		t.Fatalf("linked TG portrait trait was not forgotten: %+v", memory.profiles["tg\x0030005"].Portrait)
	}
	if !portraitHasValue(memory.profiles["qq\x0010005"].Portrait, PortraitFieldOther, "左撇子") {
		t.Fatalf("unrelated QQ trait should remain: %+v", memory.profiles["qq\x0010005"].Portrait)
	}

	// 5. 不带 portrait_value 清空整栏时，当前与关联账号该栏一起清空。
	if _, err := newDianaRelationshipTool(r, memberQQ).Run(ctx, map[string]any{"operation": "portrait_forget", "portrait_field": "residence"}); err != nil {
		t.Fatal(err)
	}
	if portraitHasField(memory.profiles["tg\x0030005"].Portrait, PortraitFieldResidence) {
		t.Fatalf("linked TG residence field was not cleared: %+v", memory.profiles["tg\x0030005"].Portrait)
	}
}

// 后台关系评估写入当前账号后，落库记录里的 before_score / after_score / applied_delta
// 都要保持跨平台合并口径一致（例如 200 -> 201, +1，而不是 200 -> 190, -10）。
func TestRelationshipEvaluatorRecordsMergedBeforeAndAfterScores(t *testing.T) {
	r, channel, _ := newIdentityLinkTestRuntime(t, nil)
	memory := &profileUserMemoryStore{
		profiles: map[string]UserMemoryProfile{
			"qq\x00" + identityTestQQOwner: {BotProfileID: "qq", UserID: identityTestQQOwner, DisplayName: "Alice", Favorability: 189, MessageCount: 100},
			"tg\x00" + identityTestTGUser:  {BotProfileID: "tg", UserID: identityTestTGUser, DisplayName: "AliceTG", Favorability: 21, MessageCount: 25},
		},
	}
	r.SetUserMemoryStore(memory)
	structured := &testStructuredMemoryStore{}
	r.SetStructuredMemoryStore(structured)
	r.llmFactory = func() (LLMProvider, error) {
		return &sequenceLLMProvider{replies: []string{
			`{"memories":[],"relationships":[{"user_id":"` + identityTestQQOwner + `","should_update":true,"delta":1,"confidence":0.95,"reason":"夸奖了机器人","portrait":[]}]}`,
		}}, nil
	}
	bindQQOwnerToTelegram(t, r, channel)

	event := r.withLinkedOwner(identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "干得漂亮"))
	if err := r.processEventMemoryJobs(context.Background(), structured, []MemoryJobPayload{{
		Kind: MemoryJobEvent, ProfileID: event.ProfileID, Session: sessionKey(event), Event: event,
	}}); err != nil {
		t.Fatal(err)
	}

	if memory.profiles["qq\x00"+identityTestQQOwner].Favorability != 190 || memory.profiles["tg\x00"+identityTestTGUser].Favorability != 21 {
		t.Fatalf("raw favorability mismatch: qq=%d tg=%d", memory.profiles["qq\x00"+identityTestQQOwner].Favorability, memory.profiles["tg\x00"+identityTestTGUser].Favorability)
	}
	if len(memory.evaluations) != 1 {
		t.Fatalf("expected 1 evaluation record, got %d", len(memory.evaluations))
	}
	rec := memory.evaluations[0]
	if rec.BeforeScore != 200 || rec.AfterScore != 201 || rec.AppliedDelta != 1 || rec.Status != RelationshipEvaluationChanged {
		t.Fatalf("evaluation record must use merged scores: %+v", rec)
	}
}

// 收到消息先走 updateUserMemory 写缓存，再进 replyTo 拼系统提示词：
// 缓存下来的 event.userProfile 必须是跨平台合并后的结果，不能把单账号旧分（例如 TG -17）
// 塞进发言者好感度与语气指引，同时要带上关联账号的画像与时区。
func TestUpdateUserMemoryAndReplyUseMergedLinkedProfile(t *testing.T) {
	r, _, _ := newIdentityLinkTestRuntime(t, func(qq, tg *BotConfig) {
		*qq = qq.WithDefaults()
		*tg = tg.WithDefaults()
	})
	ctx := context.Background()
	if _, err := r.LinkIdentityAccounts(ctx,
		IdentityAccount{ProfileID: "qq", Platform: PlatformOneBotV11, UserID: "10011", DisplayName: "AliceQQ"},
		IdentityAccount{ProfileID: "tg", Platform: PlatformTelegram, UserID: "30011", DisplayName: "AliceTG"},
	); err != nil {
		t.Fatal(err)
	}
	memory := &profileUserMemoryStore{
		profiles: map[string]UserMemoryProfile{
			"qq\x0010011": {
				BotProfileID: "qq", UserID: "10011", DisplayName: "AliceQQ",
				Favorability: 105, MessageCount: 40,
				Portrait: []UserPortraitTrait{
					{Field: PortraitFieldTimezone, Label: "所在时区", Value: "Asia/Tokyo", Source: PortraitSourceStated},
					{Field: PortraitFieldInterest, Label: "兴趣爱好", Value: "喜欢摄影", Source: PortraitSourceStated},
				},
			},
			"tg\x0030011": {
				BotProfileID: "tg", UserID: "30011", DisplayName: "AliceTG",
				Favorability: -17, MessageCount: 5,
			},
		},
	}
	r.SetUserMemoryStore(memory)
	provider := &capturingLLMProvider{reply: "收到啦"}
	r.llmFactory = func() (LLMProvider, error) { return provider, nil }

	tgEvent := identityTestEvent("tg", PlatformTelegram, EventKindPrivate, "30011", "摸摸头")
	profile, stored := r.updateUserMemory(tgEvent, 0)
	if !stored {
		t.Fatal("expected updateUserMemory to store event")
	}
	// 合并公式：105 + (-17 - 10) = 78，消息数 40 + 5 = 45（memory store 未递增 MessageCount 时保留两者之和）。
	if profile.Favorability != 78 {
		t.Fatalf("updateUserMemory merged favorability = %d, want 78", profile.Favorability)
	}
	if !portraitHasValue(profile.Portrait, PortraitFieldTimezone, "Asia/Tokyo") || !portraitHasValue(profile.Portrait, PortraitFieldInterest, "喜欢摄影") {
		t.Fatalf("updateUserMemory lost linked portrait traits: %+v", profile.Portrait)
	}
	// 底层存储里两个单账号原始分数不能被覆盖成合并分。
	if memory.profiles["qq\x0010011"].Favorability != 105 || memory.profiles["tg\x0030011"].Favorability != -17 {
		t.Fatalf("raw stored favorability mutated: qq=%d tg=%d", memory.profiles["qq\x0010011"].Favorability, memory.profiles["tg\x0030011"].Favorability)
	}

	// 端到端走 prepareMessageEventWithContext -> replyTo（与 HandleEvent 同一链路）：
	// prepare 阶段把 updateUserMemory 结果写进 prepared.userProfile 并置 userProfileLoaded=true，
	// replyTo 复用该缓存时，系统提示词里必须是合并分 78 和关联时区，不能退化成单账号的 -17。
	tgEvent.MessageID = "m-tg-reply-merged"
	reqCtx, prepared, text, handled, _ := r.prepareMessageEventWithContext(ctx, tgEvent)
	if !handled {
		t.Fatal("expected prepareMessageEventWithContext to handle private event")
	}
	if !prepared.userProfileLoaded || prepared.userProfile.Favorability != 78 {
		t.Fatalf("prepared userProfile = (loaded=%v fav=%d), want (true, 78)", prepared.userProfileLoaded, prepared.userProfile.Favorability)
	}
	if _, err := r.replyTo(reqCtx, prepared, text); err != nil {
		t.Fatalf("replyTo() error = %v", err)
	}
	req := provider.requestSnapshot()
	var fullPrompt strings.Builder
	for _, msg := range req.Messages {
		fullPrompt.WriteString(msg.Content)
		fullPrompt.WriteByte('\n')
	}
	promptText := fullPrompt.String()
	if strings.Contains(promptText, "当前好感度：") {
		t.Fatalf("dynamic favorability block should no longer be injected; got:\n%s", promptText)
	}
	if strings.Contains(promptText, "Asia/Tokyo") {
		t.Fatalf("chat prompt must not auto-inject portrait timezone Asia/Tokyo; got:\n%s", promptText)
	}
}

// 关掉「响应普通成员的指令」后，普通成员的 /bind 当没看见；主人照旧能取码，群里泄露的验证码照常作废。
func TestIdentityBindIgnoredWhenMemberCommandsDisabled(t *testing.T) {
	disabled := false
	r, channel, store := newIdentityLinkTestRuntime(t, func(_, tg *BotConfig) { tg.MemberCommandsEnabled = &disabled })
	ctx := context.Background()

	before := len(channel.sentSnapshot())
	if !r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind")) {
		t.Fatal("member /bind should be consumed")
	}
	if len(channel.sentSnapshot()) != before {
		t.Fatalf("member /bind must not be answered: %+v", channel.sentSnapshot()[before:])
	}

	// QQ 机器人没关：主人照常取码。
	r.handleIdentityBind(ctx, identityTestEvent("qq", PlatformOneBotV11, EventKindPrivate, identityTestQQOwner, "/bind"))
	code := identityBindCodeFrom(t, lastIdentityReply(t, channel))

	before = len(channel.sentSnapshot())
	leaked := identityTestEvent("tg", PlatformTelegram, EventKindGroup, identityTestTGUser, "/bind@tg_bot "+code)
	leaked.SelfUsername = "tg_bot"
	if !r.handleIdentityBind(ctx, leaked) || len(channel.sentSnapshot()) != before {
		t.Fatal("leaked group /bind from a member must be consumed silently")
	}
	// 重新打开开关后兑码：验证码已经作废，不能关联。
	tg := r.profileConfig("tg")
	tg.MemberCommandsEnabled = nil
	r.SetProfiles(ProfileSet{Profiles: []BotConfig{r.profileConfig("qq"), tg}})
	r.handleIdentityBind(ctx, identityTestEvent("tg", PlatformTelegram, EventKindPrivate, identityTestTGUser, "/bind "+code))
	if rows, _ := store.ListIdentityLinks(ctx); len(rows) != 0 {
		t.Fatalf("code leaked in a group must stay revoked, rows=%#v", rows)
	}
}
