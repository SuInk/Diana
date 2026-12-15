// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

const dianaNotebookToolName = "notebook"

const defaultNotebookListLimit = 20

// dianaNotebookTool 是模型维护笔记本的入口：查、记、改、删、恢复。
//
// 笔记本默认跟随机器人，群聊私聊共用一本，所有条目都写进这台机器人的全局本。
// 只有管理员关掉「跟随机器人」、改成按会话隔离时，才有「global 作用域只有主人能写、
// 其余留给当前会话」这条分界。删除对普通成员限于自己教过的条目——否则谁都能把
// 别人立的规矩抹掉，而笔记本是共用的。
type dianaNotebookTool struct {
	runtime      *Runtime
	event        MessageEvent
	relationship RelationshipPolicy
}

type dianaNotebookResult struct {
	OK      bool   `json:"ok"`
	Action  string `json:"action"`
	Message string `json:"message,omitempty"`
	Scope   string `json:"scope,omitempty"`
	// Entry 是单条操作的结果；列表结果另走 notebookListResult，带分页字段。
	Entry *NotebookEntry `json:"entry,omitempty"`
	// ReplyGuidance 和 relationship 同理：怎么把结果说出来的约束放在返回值里，
	// 只在真调用了才付 token，而且正好在要用它的那一刻送到。
	ReplyGuidance string `json:"reply_guidance,omitempty"`
}

const notebookReplyGuidance = "用自然的中文回答，不要把条目按字段抄成清单。" +
	"记住或改完一个词时说一句就够，不要复述整条条目，也不要报版本号和作用域，除非用户问。" +
	"检索没命中时直接说不知道这个说法，不要编释义。"

func newDianaNotebookTool(runtime *Runtime, event MessageEvent, relationship RelationshipPolicy) *dianaNotebookTool {
	return &dianaNotebookTool{runtime: runtime, event: event, relationship: relationship}
}

func (t *dianaNotebookTool) Name() string {
	return dianaNotebookToolName
}

func (t *dianaNotebookTool) CollapseCatalogSignature() bool { return true }

func (t *dianaNotebookTool) CatalogDescription() string {
	return "维护笔记本（梗黑话、群规、偏好、事件、待办、人物）；命中自动注入，有人解释新说法或异义时不等吩咐就 upsert，问词义或翻本子时 get/list"
}

func (t *dianaNotebookTool) Description() string {
	// 以前这些写在系统提示词 promptToolNotebook 里；只写「可以查笔记本」的话，模型会查
	// 不会写，更不会改，所以「不等吩咐就记」「一个人说不对先记成补充」都要写明。
	// notebook 在 replyFeaturedTools 里，目录写全文，模型不加载也看得到。
	return `维护 Diana 的笔记本，记需要长期准确的事：梗和黑话、群规、偏好忌口、事件、待办、人物。` +
		`命中的条目会自动出现在【笔记本命中】里，对方问某个说法什么意思或要翻笔记本时才 get/list。` +
		`有人解释了没记过的说法、或用法和现有释义明显不同时，不等吩咐就 upsert；同一个词改原条目并在 note 写改了什么，不另建。` +
		`一个人说某条不对先记成补充，回复说清两种用法各是谁的。没人解释、自己也拿不准就不记，普通词、一次性玩笑和随口闲聊不记。`
}

// InputSchema 声明参数契约。aliases 的说明保留「没有触发词基本命不中」：
// 非 term 类笔记的标题不会原样出现在聊天里，漏填 aliases 的笔记形同虚设。
func (t *dianaNotebookTool) InputSchema() map[string]any {
	return toolObjectSchema([]string{"operation"}, map[string]any{
		"operation": toolEnumParam("delete 作废，restore 恢复作废条目",
			"get", "list", "upsert", "delete", "restore"),
		"kind": toolEnumParam("upsert 类型，默认 term（梗/黑话/外号）；fact 群规约定；todo 待办",
			notebookKindValues()...),
		"term":            toolStringParam("标题：term 填词本身，其余填一句概括；list 外必填"),
		"meaning":         toolStringParam("upsert 必填：正文一两句；非主人或原作者写时作为补充并存"),
		"aliases":         toolStringArrayParam("触发词：词的其它写法或该勾起它的话题；没有基本命不中"),
		"example":         toolStringParam("用法例句"),
		"note":            toolStringParam("改动或作废原因，记入修订记录"),
		"global":          toolBoolParam("仅主人：笔记本按会话隔离时写入全局笔记本，默认不传"),
		"query":           toolStringParam("list：关键词过滤"),
		"kinds":           toolStringArrayParam("list：类型过滤"),
		"limit":           toolCountParam("list 条数，默认 "+itoa(defaultNotebookListLimit)+"，不设上限；按新到旧，超出单次结果上限时按整条分页", 1),
		"cursor":          toolStringParam("list 续读时原样传回上次的 next_cursor，其他参数不变"),
		"include_deleted": toolBoolParam("list/get：包含已作废条目"),
	})
}

func (t *dianaNotebookTool) Run(ctx context.Context, input map[string]any) (string, error) {
	if t == nil || t.runtime == nil {
		return "", fmt.Errorf("diana notebook: runtime is not configured")
	}
	store := t.runtime.notebookStore()
	if store == nil {
		return "", fmt.Errorf("笔记本功能需要持久化存储，当前部署没有启用")
	}
	operation := strings.ToLower(strings.TrimSpace(configToolString(input, "operation")))
	if operation == "" {
		operation = "get"
	}
	switch operation {
	case "get", "lookup":
		return t.get(ctx, store, input)
	case "list", "search":
		return t.list(ctx, store, input)
	case "upsert", "set", "update", "add":
		return t.upsert(ctx, store, input)
	case "delete", "remove", "forget":
		return t.delete(ctx, store, input)
	case "restore", "undelete":
		return t.restore(ctx, store, input)
	default:
		return "", fmt.Errorf("不支持的操作: %s", operation)
	}
}

func (t *dianaNotebookTool) get(ctx context.Context, store NotebookStore, input map[string]any) (string, error) {
	term := TruncateNotebookText(configToolString(input, "term"), NotebookTitleMaxRunes)
	if strings.TrimSpace(term) == "" {
		return "", fmt.Errorf("要查的条目不能为空")
	}
	includeDeleted := toolInputBool(input, "include_deleted")
	for _, scope := range notebookScopeKeys(t.event) {
		entry, found, err := store.NotebookEntryDetail(ctx, scope, term)
		if err != nil {
			return "", err
		}
		if !found || (entry.Status == NotebookStatusDeleted && !includeDeleted) {
			continue
		}
		return marshalDianaNotebookResult(dianaNotebookResult{
			OK:     true,
			Action: "retrieved",
			Scope:  entry.ScopeKey,
			Entry:  &entry,
		})
	}
	// 自己这本没有时再看别的机器人记下的词条：黑话全平台共享（见 NotebookQuery.SharedTerms）。
	if !includeDeleted {
		shared, err := store.LookupNotebookEntries(ctx, NotebookQuery{
			ScopeKeys:   notebookScopeKeys(t.event),
			Terms:       []string{term},
			Limit:       1,
			Now:         time.Now(),
			SharedTerms: true,
		})
		if err != nil {
			return "", err
		}
		if len(shared) > 0 {
			return marshalDianaNotebookResult(dianaNotebookResult{
				OK:     true,
				Action: "retrieved",
				Scope:  shared[0].ScopeKey,
				Entry:  &shared[0],
			})
		}
	}
	return marshalDianaNotebookResult(dianaNotebookResult{
		OK:      true,
		Action:  "missing",
		Message: "笔记本里没有“" + term + "”。如果这轮对话里有人解释了它，可以用 upsert 记下来。",
	})
}

// list 按 (created_at, id) 新到旧整条分页，用键集游标续读。不按命中次数排：命中次数
// 在后台被异步加一，翻页之间名次一变就会跳条或重复。存储层只取这一页。
func (t *dianaNotebookTool) list(ctx context.Context, store NotebookStore, input map[string]any) (string, error) {
	before, err := toolKeysetCursor(input)
	if err != nil {
		return "", err
	}
	query := NotebookQuery{
		ScopeKeys:      notebookScopeKeys(t.event),
		Kinds:          notebookKindFilter(configToolStringSlice(input, "kinds")),
		Text:           strings.TrimSpace(configToolString(input, "query")),
		IncludeDeleted: toolInputBool(input, "include_deleted"),
		Now:            time.Now(),
		ByCreated:      true,
		Before:         before,
		SharedTerms:    true,
	}
	matched, err := store.CountNotebookEntries(ctx, query)
	if err != nil {
		return "", err
	}
	query.Limit = toolKeysetFetchLimit(ctx, chatHistoryCount(input, "limit", defaultNotebookListLimit))
	entries, err := store.ListNotebookEntries(ctx, query)
	if err != nil {
		return "", err
	}
	message := ""
	if len(entries) == 0 && before == nil {
		message = "当前作用域的笔记本还是空的。"
	}
	keyAt := func(i int) KeysetCursor { return KeysetCursor{At: entries[i].CreatedAt, ID: entries[i].ID} }
	return marshalToolCursorPage(ctx, len(entries), matched, keyAt, func(n int, page toolCursorPage) any {
		return notebookListResult{OK: true, Action: "listed", Message: message, Items: entries[:n], toolCursorPage: page, ReplyGuidance: notebookReplyGuidance}
	})
}

// notebookListResult 是 list 的结果：条目给全文，按整条分页，用 next_cursor 续读。
type notebookListResult struct {
	OK      bool            `json:"ok"`
	Action  string          `json:"action"`
	Message string          `json:"message,omitempty"`
	Items   []NotebookEntry `json:"items"`
	toolCursorPage
	ReplyGuidance string `json:"reply_guidance"`
}

func (t *dianaNotebookTool) upsert(ctx context.Context, store NotebookStore, input map[string]any) (string, error) {
	// 标题上限按类型走：词条仍然卡在一个词的长度，其余类型要放得下一句概括。
	kind := NormalizeNotebookKind(configToolString(input, "kind"))
	term := TruncateNotebookText(configToolString(input, "term"), kind.TitleLimit())
	meaning := TruncateNotebookText(configToolString(input, "meaning"), NotebookContentMaxRunes)
	if strings.TrimSpace(term) == "" {
		return "", fmt.Errorf("标题不能为空")
	}
	if strings.TrimSpace(meaning) == "" {
		return "", fmt.Errorf("正文不能为空；不知道内容就先别记，别编一个")
	}
	cfg := t.runtime.effectiveConfigForEvent(t.event)
	shared := boolValue(cfg.NotebookSharedScopeEnabled, true)
	global := toolInputBool(input, "global")
	// 共用一本笔记时不存在「全局是特权」这回事：所有条目本来就写进全局。
	if global && !shared && !t.relationship.Owner {
		return "", fmt.Errorf("只有主人能写全局笔记；这条会记在当前会话里")
	}
	now := time.Now()
	editorUserID := strings.TrimSpace(t.event.UserID)
	editorName := strings.TrimSpace(t.event.SenderNameOrID())
	aliases := configToolStringSlice(input, "aliases")
	example := TruncateNotebookText(configToolString(input, "example"), NotebookExampleMaxRunes)
	note := TruncateNotebookText(configToolString(input, "note"), NotebookNoteMaxRunes)

	// 先找有没有这一条：已存在就原地修订，不管它当初记在哪个作用域。否则「跟随机器人」
	// 之后修订一条老的会话条目会在全局本另起一条，读取时旧条目仍然优先，改了等于没改。
	existingScope, existing, found, err := t.findActiveEntry(ctx, store, term)
	if err != nil {
		return "", err
	}
	// 全局条目在按会话分本时归主人管，和删改（resolveWritableEntry）同一口径，补充说法也不行。
	if found && isNotebookGlobalScope(existingScope) && !shared && !t.relationship.Owner {
		return "", fmt.Errorf("“%s”是全局条目，只有主人能改", existing.Term)
	}
	// 没记作者的条目（控制台旧写入、作者列出现之前的老条目）只认主人定稿：以前空作者被当成
	// 「谁都能改」，主人在控制台立的世界书、群规，群友一句话就能覆盖。
	settles := t.relationship.Owner || !found || (existing.AuthorUserID != "" && existing.AuthorUserID == editorUserID)
	if found && !settles {
		// 不是主人也不是当初记它的人：不覆盖，作为补充说法并存（见 mergeNotebookSupplement）。
		merged := mergeNotebookSupplement(existing.Meaning, editorName, meaning, now)
		if merged == existing.Meaning && len(mergeNotebookAliases(existing.Term, existing.Aliases, aliases)) == len(existing.Aliases) {
			return marshalDianaNotebookResult(dianaNotebookResult{
				OK:      true,
				Action:  "unchanged",
				Message: "“" + existing.Term + "”已经有同样的说法，没有改动。",
				Scope:   existingScope,
				Entry:   &existing,
			})
		}
		entry, _, err := store.UpsertNotebookEntry(ctx, NotebookUpsertRequest{
			ScopeKey:        existingScope,
			Kind:            existing.Kind,
			Term:            existing.Term,
			Aliases:         mergeNotebookAliases(existing.Term, existing.Aliases, aliases),
			Meaning:         merged,
			Example:         firstNonEmpty(strings.TrimSpace(existing.Example), example),
			Note:            TruncateNotebookText(joinPromptSections("补充说法，未覆盖原释义", note), NotebookNoteMaxRunes),
			EditorUserID:    editorUserID,
			EditorName:      editorName,
			SourceSession:   sessionKey(t.event),
			SourceMessageID: strings.TrimSpace(t.event.MessageID),
			Now:             now,
		})
		if err != nil {
			return "", err
		}
		author := strings.TrimSpace(existing.AuthorName)
		if author == "" {
			author = "别人"
		}
		return marshalDianaNotebookResult(dianaNotebookResult{
			OK:      true,
			Action:  "supplemented",
			Message: "“" + entry.Term + "”已有释义（" + author + " 记的），这次的说法记为补充说法并存，没有覆盖原释义。回复时两种说法都可以提，说清各是谁的用法；主人或当初记它的人确认后才会改成主释义。",
			Scope:   entry.ScopeKey,
			Entry:   &entry,
		})
	}

	scope := existingScope
	if !found {
		scope, err = notebookScopeKeyForWrite(t.event, cfg, global, t.relationship.Owner)
		if err != nil {
			return "", err
		}
	}
	entry, created, err := store.UpsertNotebookEntry(ctx, NotebookUpsertRequest{
		ScopeKey:        scope,
		Kind:            kind,
		Term:            term,
		Aliases:         NormalizeNotebookAliases(term, aliases),
		Meaning:         meaning,
		Example:         example,
		Note:            note,
		EditorUserID:    editorUserID,
		EditorName:      editorName,
		SourceSession:   sessionKey(t.event),
		SourceMessageID: strings.TrimSpace(t.event.MessageID),
		Now:             now,
	})
	if err != nil {
		return "", err
	}
	action, message := "updated", "已更新“"+entry.Term+"”的释义，这是第 "+itoa(entry.Version)+" 版。"
	if created {
		action, message = "created", "已记住“"+entry.Term+"”。"
	}
	return marshalDianaNotebookResult(dianaNotebookResult{
		OK:      true,
		Action:  action,
		Message: message,
		Scope:   entry.ScopeKey,
		Entry:   &entry,
	})
}

// findActiveEntry 按读取顺序找这个标题现有的活跃条目。
func (t *dianaNotebookTool) findActiveEntry(ctx context.Context, store NotebookStore, term string) (string, NotebookEntry, bool, error) {
	for _, scope := range notebookScopeKeys(t.event) {
		entry, found, err := store.NotebookEntryDetail(ctx, scope, term)
		if err != nil {
			return "", NotebookEntry{}, false, err
		}
		if found && entry.Status != NotebookStatusDeleted {
			return scope, entry, true, nil
		}
	}
	return "", NotebookEntry{}, false, nil
}

func (t *dianaNotebookTool) delete(ctx context.Context, store NotebookStore, input map[string]any) (string, error) {
	term := TruncateNotebookText(configToolString(input, "term"), NotebookTitleMaxRunes)
	if strings.TrimSpace(term) == "" {
		return "", fmt.Errorf("要作废的条目不能为空")
	}
	scope, entry, err := t.resolveWritableEntry(ctx, store, term)
	if err != nil {
		return "", err
	}
	if entry.Status == NotebookStatusDeleted {
		return marshalDianaNotebookResult(dianaNotebookResult{
			OK:      true,
			Action:  "already_deleted",
			Message: "“" + entry.Term + "”之前已经作废过了。",
			Scope:   scope,
			Entry:   &entry,
		})
	}
	deleted, found, err := store.DeleteNotebookEntry(ctx, scope, term,
		strings.TrimSpace(t.event.UserID), strings.TrimSpace(t.event.SenderNameOrID()),
		TruncateNotebookText(configToolString(input, "note"), NotebookNoteMaxRunes), time.Now())
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("笔记本里没有“%s”", term)
	}
	return marshalDianaNotebookResult(dianaNotebookResult{
		OK:      true,
		Action:  "deleted",
		Message: "已作废“" + deleted.Term + "”，修订记录还留着，说错了可以 restore 回来。",
		Scope:   scope,
		Entry:   &deleted,
	})
}

func (t *dianaNotebookTool) restore(ctx context.Context, store NotebookStore, input map[string]any) (string, error) {
	term := TruncateNotebookText(configToolString(input, "term"), NotebookTitleMaxRunes)
	if strings.TrimSpace(term) == "" {
		return "", fmt.Errorf("要恢复的条目不能为空")
	}
	scope, _, err := t.resolveWritableEntry(ctx, store, term)
	if err != nil {
		return "", err
	}
	entry, found, err := store.RestoreNotebookEntry(ctx, scope, term,
		strings.TrimSpace(t.event.UserID), strings.TrimSpace(t.event.SenderNameOrID()), time.Now())
	if err != nil {
		return "", err
	}
	if !found {
		return "", fmt.Errorf("笔记本里没有“%s”", term)
	}
	return marshalDianaNotebookResult(dianaNotebookResult{
		OK:      true,
		Action:  "restored",
		Message: "已恢复“" + entry.Term + "”。",
		Scope:   scope,
		Entry:   &entry,
	})
}

// resolveWritableEntry 找到条目并检查改动权限。主人和当初教它的人能动——笔记本
// 是共用的，谁都能抹掉别人立的规矩就没法用了。按会话隔离时全局条目只有主人能动；
// 笔记本跟随机器人时所有条目本来就在全局本里，没有这层特权。
func (t *dianaNotebookTool) resolveWritableEntry(ctx context.Context, store NotebookStore, term string) (string, NotebookEntry, error) {
	shared := boolValue(t.runtime.effectiveConfigForEvent(t.event).NotebookSharedScopeEnabled, true)
	for _, scope := range notebookScopeKeys(t.event) {
		entry, found, err := store.NotebookEntryDetail(ctx, scope, term)
		if err != nil {
			return "", NotebookEntry{}, err
		}
		if !found {
			continue
		}
		if isNotebookGlobalScope(scope) && !shared && !t.relationship.Owner {
			return "", NotebookEntry{}, fmt.Errorf("“%s”是全局条目，只有主人能改", entry.Term)
		}
		if !t.relationship.Owner && (entry.AuthorUserID == "" || entry.AuthorUserID != strings.TrimSpace(t.event.UserID)) {
			return "", NotebookEntry{}, fmt.Errorf("“%s”不是你记下的条目，只有主人或当初记它的人能改", entry.Term)
		}
		return scope, entry, nil
	}
	return "", NotebookEntry{}, fmt.Errorf("笔记本里没有“%s”", term)
}

func marshalDianaNotebookResult(result dianaNotebookResult) (string, error) {
	if result.OK && result.ReplyGuidance == "" {
		result.ReplyGuidance = notebookReplyGuidance
	}
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return "", err
	}
	return string(body), nil
}

// notebookKindValues 是工具 schema 里 kind 的取值，顺序跟着展示顺序走。
func notebookKindValues() []string {
	kinds := NotebookKinds()
	values := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		values = append(values, string(kind))
	}
	return values
}

// notebookKindFilter 把模型给的类型名转成筛选条件，未知的直接丢掉——
// 写错一个类型名不该让整次 list 变成空结果。
func notebookKindFilter(raw []string) []NotebookKind {
	kinds := make([]NotebookKind, 0, len(raw))
	for _, value := range raw {
		kind := NotebookKind(strings.ToLower(strings.TrimSpace(value)))
		if kind.Valid() {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}
