// Copyright (c) 2025-now SuInk.
// Licensed under the Limited Redistribution License in the repository root.

package assistant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/SuInk/diana/model/agent"
	"github.com/SuInk/diana/model/llm"
)

// identityAliasPrefix 是所有脱敏别名的共同前缀。
//
// 刻意不带平台名：同一套脱敏要服务 QQ、Telegram 以及以后接入的平台，叫 qq_ 会让
// 模型以为当前一定是 QQ。im_ 取 instant messaging，平台中立。
const identityAliasPrefix = "im_"

// identityAliasRoles 是别名里出现过的全部角色，顺序即提示词里的列举顺序。
// 除 message 外都来自 normalizeIdentityPrivacyRole 的返回值。
//
// 所有人类账号统一使用 user；主人配置变化不改变账号别名，也不在别名中固化权限。
//
// 当前发言者不单独成档：别名哈希里含角色，同一个人当上发言者就换一个别名，整段
// 历史里他的每一行都跟着重写，上游前缀缓存从那一行起全部失效（线上一天几百次，
// 每次几万 token）。谁在说话由尾部【当前发言者】给出，别名在历史和尾部保持一致。
var identityAliasRoles = []string{"bot", "user", "group", "message"}

// llmIdentityPrivacyPrompt 里的前缀由 identityAliasPrefix 拼出来，不写死。
//
// 这里原本是手写的 im_owner、im_message_xxx 一串字面量。前缀从 qq_ 改成 im_ 那次，
// 提示词跟着改了，散落在别处讲同一件事的注释没跟上，于是照着注释找 bug 的人会被
// 带到一个已经不存在的前缀上。拼出来之后，改前缀这一处就够了。
var llmIdentityPrivacyPrompt = llmIdentityPrivacyIntro + llmIdentityPrivacyContract

// 拆成两段：前半段是说明，可以改措辞；后半段教模型原样复制别名，代理靠它把别名换回
// 真实标识，锁定为 Contract。
//
// 「用户问号码就写别名」放在 Contract 里：只说「不要猜测真实数字」时，模型会把别名
// 当成拿不到的东西，用户问群号就回「获取不到群号」，调群工具也不敢填。改过前半段的
// 人设同样需要这句，所以不能放在可改的说明里。
var (
	llmIdentityPrivacyIntro = "【会话标识隐私代理】消息中的真实用户 ID、群 ID 和消息 ID 已由本地代理替换为不透明别名。相同别名始终表示同一对象；" +
		identityAliasRoleList() + " 前缀仅区分机器人、账号、群和消息，不表示主人或群管理权限。按相同账号标识关联消息，身份以当前配置或查询结果为准，不要猜测真实数字。"
	llmIdentityPrivacyContract = "调用工具或在回复中需要引用标识时，必须原样复制别名——包括 <message quote=\"" + identityAlias("message") + "xxx\">、" +
		"<at>" + identityAlias("user") + "xxx</at> 这类标记；本地代理会在执行工具或发送消息前自动恢复真实标识。" +
		"别名就代表真实号码：用户问群号、QQ 号时，直接在回复里写出对应别名，发出去就是真实号码，不要说获取不到；" +
		"工具需要当前群或某个人时，照抄 " + identityAlias("group") + "、" + identityAlias("user") + " 这类别名填进参数。"
	// 精简版只在极简主聊天和插话路由里用，那里各段用 XML 标签分隔。
	llmIdentityPrivacyCompactNotice = "<id_proxy>\n号码代理：机器人、用户、群和消息的 ID 都换成了不透明别名（" +
		identityAlias("bot") + "/" + identityAlias("user") + "/" + identityAlias("group") + "/" + identityAlias("message") +
		"*）；回复（包括 <message quote=\"" + identityAlias("message") + "xxx\"> 和 <at>" + identityAlias("user") + "xxx</at>）和工具参数里逐字照抄（本地会换回真实 ID）。\n</id_proxy>"
)

var promptIdentityPrivacySpec = registerPrompt(PromptSpec{
	Key:      "reply.identity_privacy",
	Group:    PromptGroupReplyRules,
	Title:    "会话标识隐私代理",
	Usage:    "开启“对模型隐藏账号 ID”时，加在每次请求第一条 system 消息最前面，说明账号和消息 ID 已换成别名。末尾原样复制别名那句是锁定的，代理靠它把别名换回真实标识。",
	Default:  llmIdentityPrivacyIntro,
	Contract: llmIdentityPrivacyContract,
})

// identityAlias 拼出某个角色的别名前缀：b_、u_、g_、m_。
func identityAlias(role string) string {
	switch role {
	case "bot":
		return "b_"
	case "group":
		return "g_"
	case "message":
		return "m_"
	default:
		return "u_"
	}
}

// identityAliasRoleList 把角色前缀连成提示词里那串顿号分隔的列举。
func identityAliasRoleList() string {
	parts := make([]string, 0, len(identityAliasRoles))
	for _, role := range identityAliasRoles {
		parts = append(parts, identityAlias(role))
	}
	return strings.Join(parts, "、")
}

// shortBase36Hash 把 32 位哈希压缩成固定 5 位 base36（容量 6046 万，比 6 位 hex 更大且更短）。
func shortBase36Hash(sum [32]byte) string {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	const space = 36 * 36 * 36 * 36 * 36
	n := (uint32(sum[0])<<24 | uint32(sum[1])<<16 | uint32(sum[2])<<8 | uint32(sum[3])) % space
	var out [5]byte
	for i := 4; i >= 0; i-- {
		out[i] = alphabet[n%36]
		n /= 36
	}
	return string(out[:])
}

// shortDigitHash 把 32 位哈希压缩成固定 7 位十进制（容量 1000 万）。身份别名只用
// 数字：视觉上和真实账号同类，模型会按「照抄号码」处理而不是普通字符串——线上
// 出现过名字写对、别名串抄错成别人的号，数字形态把这个抄写环节压到最熟。
func shortDigitHash(sum [32]byte) string {
	n := binary.BigEndian.Uint64(sum[:8]) % 10000000
	return fmt.Sprintf("%07d", n)
}

// identityShortAliasPattern 是生成器产出的短别名的精确形态：现行 7 位数字
// （shortDigitHash），以及旧版 5 位 base36。不可信文本里的伪造中和只认这两种，免得把
// m_message、u_profile 这类更长的普通写法也换成全角。
//
// 下面两条认领用的正则故意更宽（5 位以上任意字母数字）：流式草稿要把多一位的未知
// 别名、流到一半的残缺别名都扣下，不能只认完整形态。改别名格式时三处都要对得上，
// TestGeneratedAliasesMatchEveryAliasPattern 守着这件事。
const identityShortAliasPattern = `[bugm]_(?:[0-9]{7}|[0-9a-z]{5})`

var (
	identityPrivacyAliasTokenPattern = regexp.MustCompile(`\b(?:im_[A-Za-z0-9_]+|[bugm]_[0-9a-z]{5,})\b`)
	identityShortAliasPrefixPattern  = regexp.MustCompile(`^[bugm]_[0-9a-z]{5,}`)
)

func isIdentityAliasToken(value string) bool {
	return strings.HasPrefix(value, identityAliasPrefix) || identityShortAliasPrefixPattern.MatchString(value)
}

func containsIdentityAliasToken(text string) bool {
	return strings.Contains(text, identityAliasPrefix) || identityPrivacyAliasTokenPattern.MatchString(text)
}

var (
	identityPrivacyJSONIDPattern = regexp.MustCompile(`(?i)"([a-z0-9_]*(?:user_id|group_id|qq|uin)|owner_id|operator_id|self_id)"\s*:\s*(?:"([^"\\]+)"|(-?[1-9][0-9]{4,13}))`)
	identityPrivacyCQIDPattern   = regexp.MustCompile(`(?i)\[CQ:(?:at|contact),[^\]]*(?:qq|id)=([1-9][0-9]{4,13})`)
	identityPrivacyLabelPattern  = regexp.MustCompile(`(?i)(?:QQ号|QQ群号|QQ|UIN)\s*[:：=为]?\s*([1-9][0-9]{4,13})`)
	// 消息 ID 单独匹配：它允许负号，长度范围也和 QQ 号不同。
	identityPrivacyMessageIDPattern = regexp.MustCompile(`(?i)"([a-z0-9_]*message_ids?)"\s*:\s*(?:"(-?[0-9]{4,19})"|(-?[0-9]{4,19}))`)
	// 交给模型的聊天记录把引用写成 chatluna 的 <quote id='…'/>（见 historyChatlunaTags），回复里是
	// <message quote="…">，几种写法都认。
	identityPrivacyReplyMarkerPattern = regexp.MustCompile(`<(?:diana-quote|reply) id="(-?[0-9]{4,19})"/>|\[回复:(-?[0-9]{4,19})\]|<(?:quote id|message quote)=["'](-?[0-9]{4,19})["']`)
	// 媒体索引、chat_history 结果这类行写的是 message_id=<号>，历史行的媒体标签和当前
	// 消息写成 <media message_id="<号>" …/>、<message_id value="<号>"/>。只追加续接会把
	// 前几轮的这些行原样带着走，短号（Telegram 六位递增 ID）不进全局名单，要是只靠本轮
	// 登记，同一行这次是别名、下次是真号，前缀从那里断开，真号也发给了上游。
	identityPrivacyMessageIDLabelPattern = regexp.MustCompile(`(?:message_id="?|<message_id value="|#)(-?[0-9]{4,19})(?:[^0-9]|$)`)
	// 提及标记里的 id 也要脱敏（兼容纯数字 QQ 号、E.164 手机号和 QQ 官方 32 位 hex openid；
	// 不放开任意英文词，避免把系统提示词示例里的 <at>USER_ID</at> 当成真实账号替换掉 JSON 键名）。
	// <diana-at id/> 和下面引用的 <diana-quote id/> 是 2026-12-16 前入库的旧写法，兼容到 2027-06-16。
	identityPrivacyMentionMarkerPattern = regexp.MustCompile(`<diana-at id="([1-9][0-9]{4,13}|\+[0-9]{6,15}|[0-9A-Fa-f]{32})"/>|<at(?:\s[^>\n]*)?>([1-9][0-9]{4,13}|\+[0-9]{6,15}|[0-9A-Fa-f]{32})</at>`)
	// 历史行和提及渲染里的 QQ 官方 32 位十六进制 openid（例如「[历史 ...] 乔安（7F1E...）:」
	// 或「@TeaSU（4E13...）」）。进程重启后从磁盘读回续接前缀时全局名单还是空的，靠这条
	// 结构化识别保证重启后第一轮也能稳定替换为同一别名，不在原 ID 和别名间翻来覆去。
	identityPrivacyHistoryOpenIDPattern = regexp.MustCompile(`(?m)^\[(?:(?:历史|跨群历史) )?[^\]]+\] [^\n]+?（([0-9A-F]{32})）:`)
	// 聊天记录里的 @ 现在写成 <at name='昵称'>ID</at>（见 historyAtTags），两种写法都认。
	identityPrivacyMentionOpenIDPattern = regexp.MustCompile(`@[^\n（]+?（([0-9A-F]{32})）|<at[^>\n]*>([0-9A-F]{32})</at>`)
	// 合并转发展开后的发言行「昵称（账号）: 正文」和嵌套转发的「昵称（账号） 转发：」。
	// 这些账号不在事件字段里，不登记就会以真号发给上游。只认行首，不碰正文里的括号数字。
	identityPrivacyForwardLinePattern = regexp.MustCompile(`(?m)^[^\n（]{0,64}（([1-9][0-9]{4,13}|[0-9A-F]{32})）(?:: | 转发：)`)
)

type identityPrivacyContextKey struct{}

type identityPrivacyContextState struct {
	enabled bool
	scope   *identityPrivacyScope
}

type identityPrivacyScope struct {
	mu          sync.Mutex
	salt        string
	realToAlias map[string]string
	aliasToReal map[string]string
	// overrides 是建 scope 时那台机器人的提示词覆盖，只用来取隐私说明的正文。
	overrides PromptOverrides
	// known 是进程级的号码名单：新登记的号码记进去，正文里见过的号码照名单替换。
	known *identityAliasRegistry
}

type identityPrivacyProvider struct {
	provider      LLMProvider
	scope         *identityPrivacyScope
	compactNotice bool
}

// IdentityAliasSaltStore 持久化脱敏别名的盐。
//
// 盐必须跨进程重启保持不变，否则每次重启所有别名都会换一遍，等于把历史缓存全部作废。
type IdentityAliasSaltStore interface {
	LoadIdentityAliasSalt(ctx context.Context) (string, error)
	SaveIdentityAliasSalt(ctx context.Context, salt string) error
}

func newIdentityAliasSalt() string {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		sum := sha256.Sum256([]byte(time.Now().String()))
		random = sum[:16]
	}
	return hex.EncodeToString(random)
}

func newIdentityPrivacyScope() *identityPrivacyScope {
	return newIdentityPrivacyScopeWithSalt(newIdentityAliasSalt())
}

func newIdentityPrivacyScopeWithSalt(salt string) *identityPrivacyScope {
	if strings.TrimSpace(salt) == "" {
		salt = newIdentityAliasSalt()
	}
	return &identityPrivacyScope{
		salt:        salt,
		realToAlias: map[string]string{},
		aliasToReal: map[string]string{},
	}
}

// identityAliasSalt 返回全局固定的盐，必要时生成并落库。
//
// 这里原本是每个 scope 一个随机盐，而 scope 每轮对话新建一次。后果是同一个账号每轮
// 拿到不同的别名——别名遍布每一条历史行，线上单条请求里出现 982 处——于是整段历史
// 文本逐字不同，供应商的前缀缓存在历史这一段永远不可能命中。
//
// 本机实测：同一轮 agent 内的三次调用别名一致，换一轮就全变：
//
//	19:24:35  im_bot_owner_d8922d4b7dbd
//	19:24:41  im_bot_owner_d8922d4b7dbd
//	19:25:21  im_bot_owner_d8922d4b7dbd
//	19:27:25  im_bot_owner_1bfe23ea72dc   ← 换轮，全变
//
// 改成全局固定后，同一个账号在任何时间、任何会话都是同一个别名，历史可以整段命中。
// 盐落库保证重启后不变；没有存储时退回进程级，至少单进程内稳定。
func (r *Runtime) identityAliasSalt(ctx context.Context) string {
	r.mu.Lock()
	if r.aliasSalt != "" {
		salt := r.aliasSalt
		r.mu.Unlock()
		return salt
	}
	store, _ := r.messageStore.(IdentityAliasSaltStore)
	r.mu.Unlock()

	if store != nil {
		loadCtx, cancel := context.WithTimeout(ctx, auditPersistTimeout)
		saved, err := store.LoadIdentityAliasSalt(loadCtx)
		cancel()
		if err == nil && strings.TrimSpace(saved) != "" {
			r.mu.Lock()
			r.aliasSalt = saved
			r.mu.Unlock()
			return saved
		}
	}

	salt := newIdentityAliasSalt()
	r.mu.Lock()
	if r.aliasSalt != "" {
		// 并发下别人已经定了，用它的，保证全进程一个值。
		salt = r.aliasSalt
		r.mu.Unlock()
		return salt
	}
	r.aliasSalt = salt
	r.mu.Unlock()

	if store != nil {
		saveCtx, cancel := context.WithTimeout(ctx, auditPersistTimeout)
		err := store.SaveIdentityAliasSalt(saveCtx, salt)
		// 落库是「没有才写」，所以写完要回读一次：别的进程先写过的话，以库里那个为准，
		// 否则两个进程各用各的盐，别名还是对不上。
		if err == nil {
			if stored, loadErr := store.LoadIdentityAliasSalt(saveCtx); loadErr == nil && strings.TrimSpace(stored) != "" && stored != salt {
				salt = stored
				r.mu.Lock()
				r.aliasSalt = salt
				r.mu.Unlock()
			}
		} else {
			log.Printf("diana identity privacy: 别名盐落库失败，重启后别名会变、历史缓存会失效: %v", err)
		}
		cancel()
	}
	return salt
}

func identityPrivacyScopeFromContext(ctx context.Context) *identityPrivacyScope {
	state, _ := identityPrivacyStateFromContext(ctx)
	if state == nil || !state.enabled {
		return nil
	}
	return state.scope
}

func identityPrivacyStateFromContext(ctx context.Context) (*identityPrivacyContextState, bool) {
	if ctx == nil {
		return nil, false
	}
	state, ok := ctx.Value(identityPrivacyContextKey{}).(*identityPrivacyContextState)
	return state, ok
}

func withIdentityPrivacyScope(ctx context.Context, scope *identityPrivacyScope) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if scope == nil || identityPrivacyScopeFromContext(ctx) == scope {
		return ctx
	}
	return context.WithValue(ctx, identityPrivacyContextKey{}, &identityPrivacyContextState{enabled: true, scope: scope})
}

func (r *Runtime) withIdentityPrivacyContext(ctx context.Context, event MessageEvent, history []MessageEvent) context.Context {
	return r.withIdentityPrivacyContextVerifying(ctx, event, history, false)
}

// withReplyIdentityPrivacyContext 用在已经确定要回复的地方：正文里没见过的账号数字
// 这时才去平台核实。路由之前那次每条群消息都会经过，不能为它们等平台。
func (r *Runtime) withReplyIdentityPrivacyContext(ctx context.Context, event MessageEvent, history []MessageEvent) context.Context {
	return r.withIdentityPrivacyContextVerifying(ctx, event, history, true)
}

func (r *Runtime) withIdentityPrivacyContextVerifying(ctx context.Context, event MessageEvent, history []MessageEvent, verify bool) context.Context {
	cfg := r.effectiveConfigForEvent(event)
	if !llmIdentityMaskingEnabled(cfg) {
		if ctx == nil {
			ctx = context.Background()
		}
		return context.WithValue(ctx, identityPrivacyContextKey{}, &identityPrivacyContextState{enabled: false})
	}
	scope := identityPrivacyScopeFromContext(ctx)
	if scope == nil {
		scope = newIdentityPrivacyScopeWithSalt(r.identityAliasSalt(ctx))
		scope.overrides = cfg.PromptOverrides
		scope.known = &r.identityAliases
		ctx = withIdentityPrivacyScope(ctx, scope)
	}
	scope.register(cfg.OwnerIDForEvent(event), "bot_owner")
	// 人设里的 {{owner}} 展开成配置的主人账号，关联账号发言时它和上面那个不同，也要换成别名。
	scope.register(strings.TrimSpace(cfg.OwnerID), "bot_owner")
	scope.register(firstNonEmpty(cfg.BotAccount, event.SelfID), "bot")
	scope.register(event.UserID, "user")
	scope.register(event.GroupID, "group")
	// 尾部会写出关联账号，它们和发言者一样按账号别名发给模型。
	for _, account := range r.linkedIdentityAccounts(event) {
		scope.register(account.UserID, "user")
	}
	scope.registerEvent(event)
	for _, item := range history {
		scope.registerEvent(item)
	}
	// 放在结构化登记之后：已经认识的号不必再去平台问。
	r.registerBodyAccounts(ctx, cfg, scope, event, history, verify)
	return ctx
}

func llmIdentityMaskingEnabled(cfg BotConfig) bool {
	cfg = cfg.WithDefaults()
	return cfg.LLMIdentityMaskingEnabled != nil && *cfg.LLMIdentityMaskingEnabled
}

func (r *Runtime) withLLMIdentityPrivacyRun(ctx context.Context, run llmProviderRunFunc) llmProviderRunFunc {
	if run == nil {
		return run
	}
	state, hasState := identityPrivacyStateFromContext(ctx)
	if hasState && (state == nil || !state.enabled) {
		return run
	}
	if !hasState && !llmIdentityMaskingEnabled(r.configForContext(ctx)) {
		return run
	}
	scope := identityPrivacyScopeFromContext(ctx)
	if scope == nil {
		// 兜底路径同样要用全局盐，否则这一条链路的别名会和主路径对不上。
		scope = newIdentityPrivacyScopeWithSalt(r.identityAliasSalt(ctx))
		scope.overrides = r.configForContext(ctx).PromptOverrides
		scope.known = &r.identityAliases
	}
	compactNotice := chatGatewayActive(ctx)
	return func(provider LLMProvider) (string, error) {
		return run(&identityPrivacyProvider{provider: provider, scope: scope, compactNotice: compactNotice})
	}
}

func (p *identityPrivacyProvider) Generate(ctx context.Context, req llm.GenerateRequest) (*llm.GenerateResponse, error) {
	if p == nil || p.provider == nil {
		return nil, errors.New("diana: identity privacy provider is not configured")
	}
	if p.scope == nil {
		return p.provider.Generate(ctx, req)
	}
	purpose := llmUsagePurposeFromContext(ctx)
	compact := purpose == PurposeProactiveReplyRouter || (p.compactNotice && (purpose == "" || purpose == PurposeReply))
	protected := p.scope.protectRequestWithCompact(req, compact)
	response, err := p.provider.Generate(withIdentityPrivacyScope(ctx, p.scope), protected)
	if err != nil || response == nil {
		return response, err
	}
	copyResponse := *response
	copyResponse.Text = p.scope.restoreText(response.Text)
	// 工具参数同样要还原。提示词明确告诉模型「原样复制别名，本地代理会在执行工具前
	// 自动恢复真实标识」，模型照做了，可这里以前只还原回复正文，别名就原封不动地进了
	// 工具——提醒工具收到 im_user_f49c630bf7cf 这种值，只能报「必须是有效账号」。
	copyResponse.ToolCalls = p.scope.restoreToolCalls(response.ToolCalls)
	return &copyResponse, nil
}

// unresolvableIdentityPlaceholder 用于「留空会默认回退到当前发言者」的工具参数：
// 既不透传伪造别名，也不让空串静默回退把原本给别人的消息或提醒错发给当前发言人。
const unresolvableIdentityPlaceholder = "im_unresolvable"

func toolDefaultsEmptyIdentityToSpeaker(toolName, key string) bool {
	// send 带 user_id / group_id 时发往那条会话；还原不出来清成空串，这次 send 就成了
	// 发在当前会话的回复，原本给别人的话当众发了出去。
	if strings.TrimSpace(toolName) == agent.FinalizeToolName {
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "user_id", "group_id":
			return true
		}
	}
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "user_id", "target_user_id":
	default:
		return false
	}
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case dianaCrossSessionToolName, "cross_bot_message", "reminder", "subscription", "schedule", "tasks", "relationship":
		return true
	default:
		return false
	}
}

// restoreToolCalls 把工具参数里的别名换回真实标识。参数是任意 JSON 结构，字符串可能
// 藏在嵌套的对象或数组里，所以要递归走一遍。
func (s *identityPrivacyScope) restoreToolCalls(calls []llm.ToolCall) []llm.ToolCall {
	if s == nil || len(calls) == 0 {
		return calls
	}
	out := make([]llm.ToolCall, 0, len(calls))
	for _, call := range calls {
		restored := call
		if len(call.Arguments) > 0 {
			arguments := make(map[string]any, len(call.Arguments))
			for key, value := range call.Arguments {
				// 执行前校验：身份类参数里还原不出来的别名一律清掉，不放行成垃圾字符串。
				if cleared, rejected := s.rejectUnresolvableIdentityArgument(key, value); rejected {
					if toolDefaultsEmptyIdentityToSpeaker(call.Name, key) {
						arguments[key] = unresolvableIdentityPlaceholder
					} else {
						arguments[key] = cleared
					}
					continue
				}
				arguments[key] = s.restoreValue(value)
			}
			restored.Arguments = arguments
		}
		out = append(out, restored)
	}
	return out
}

// identityArgumentKeyPattern 标出「这个参数是一个身份标识」的参数名。
//
// 只对这些键做严格校验：自由文本参数（要发送的正文、搜索词）里出现别名形态的字符串
// 是正常的——用户就在聊这个——整段拒绝会把正常功能一起拒掉。
var identityArgumentKeyPattern = regexp.MustCompile(`(?i)(^|_)(user|group|owner|operator|target|sender|member|message)_?ids?$|^(user|group|target|qq|uin|reply_to|reaction_target)$`)

// rejectUnresolvableIdentityArgument 在工具拿到参数之前清掉还原不出来的身份标识。
//
// 别名只可能由本轮的隐私代理生成。一个 im_ 开头的标识还原不出真实账号，就说明它不是
// 本轮提供的候选——要么模型自己编的，要么是从用户正文里抄来的伪造标识（用户完全可以
// 在消息里手写 im_user_deadbeef 冒充运行时提供的账号别名）。
//
// 以前这种值是「原样返回」，于是伪造标识直接进到工具内部。多数工具拿它比对真实 ID 会
// 失败，算是兜住了，但兜住的方式是「碰巧没匹配」而不是「明确拒绝」，而且这个由攻击者
// 控制的字符串还会出现在错误信息里。
//
// 清成空串之后，每个工具现成的必填校验都会拒绝它，并给出自己那句明确的提示（例如
// 「请指定目标账号 ID 或引用目标消息」），模型据此就知道要改用 identity_check 核实或
// 从本轮候选里逐字复制，不需要在执行层再铺一套管道。
func (s *identityPrivacyScope) rejectUnresolvableIdentityArgument(key string, value any) (any, bool) {
	if s == nil || !identityArgumentKeyPattern.MatchString(strings.TrimSpace(key)) {
		return value, false
	}
	text, ok := value.(string)
	if !ok || text == "" {
		return value, false
	}
	for _, alias := range identityPrivacyAliasTokenPattern.FindAllString(text, -1) {
		s.mu.Lock()
		_, known := s.aliasToReal[alias]
		s.mu.Unlock()
		if !known {
			log.Printf("diana identity privacy: 工具参数 %s 含无法还原的标识 %q，已清空（不是本轮候选）", key, alias)
			return "", true
		}
	}
	return value, false
}

func (s *identityPrivacyScope) restoreValue(value any) any {
	switch typed := value.(type) {
	case string:
		return s.restoreText(typed)
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = s.restoreValue(item)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, s.restoreValue(item))
		}
		return out
	}
	return value
}

func (s *identityPrivacyScope) registerEvent(event MessageEvent) {
	for _, mention := range event.MentionTargets {
		s.register(mention.UserID, "user")
	}
	s.register(event.UserID, "user")
	s.register(event.ExternalUserID, "user")
	s.register(event.OperatorID, "user")
	s.register(event.GroupID, "group")
	s.register(event.ExternalGroupID, "group")
	s.registerMessageID(event.MessageID)
	if event.ReplyTarget != nil {
		s.register(event.ReplyTarget.UserID, "user")
		s.registerMessageID(event.ReplyTarget.MessageID)
	}
	if event.Quoted != nil {
		s.register(event.Quoted.UserID, "user")
		s.register(event.Quoted.GroupID, "group")
		s.registerMessageID(event.Quoted.MessageID)
		s.registerSegments(event.Quoted.Segments)
	}
	s.registerSegments(event.Segments)
}

func (s *identityPrivacyScope) registerSegments(segments []MessageSegment) {
	for _, segment := range segments {
		for key, value := range segment.Data {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "group_id", "source_group_id":
				s.register(value, "group")
			case "qq", "user_id", "uin", "operator_id", "source_user_id":
				s.register(value, "user")
			case "id", "message_id", "source_message_id":
				// reply 段的 id 指向被引用的那条消息。
				if strings.EqualFold(strings.TrimSpace(segment.Type), "reply") || strings.Contains(strings.ToLower(key), "message") {
					s.registerMessageID(value)
				}
			}
		}
	}
}

func (s *identityPrivacyScope) register(realID string, role string) string {
	realID = strings.TrimSpace(realID)
	if !isLikelyChatIdentifier(realID) && !isOpaqueChatIdentifier(realID) && !isNegativeChatIdentifier(realID) {
		return realID
	}
	role = normalizeIdentityPrivacyRole(role)
	s.mu.Lock()
	defer s.mu.Unlock()
	if alias := s.realToAlias[realID]; alias != "" {
		return alias
	}
	alias := s.digitAlias(realID, role)
	s.realToAlias[realID] = alias
	s.aliasToReal[alias] = realID
	s.known.remember(realID, role)
	return alias
}

// digitAlias 生成 role 前缀 + 7 位数字的别名；撞车（两个不同号码压出同一段数字）
// 时给输入追加计数器重哈希。调用者必须持有 s.mu。
func (s *identityPrivacyScope) digitAlias(realID, role string) string {
	for retry := 0; ; retry++ {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d", s.salt, role, realID, retry)))
		alias := identityAlias(role) + shortDigitHash(sum)
		if other, taken := s.aliasToReal[alias]; !taken || other == realID {
			return alias
		}
	}
}

func normalizeIdentityPrivacyRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "owner", "bot_owner":
		return "user"
	case "bot", "self":
		return "bot"
	case "group":
		return "group"
	default:
		return "user"
	}
}

// isLikelyMessageID 判定消息 ID。和 QQ 号不同，它允许前导负号，也允许比 QQ 号更短，
// OneBot 的消息 ID 就有负数形式。
func isLikelyMessageID(value string) bool {
	value = strings.TrimSpace(value)
	value = strings.TrimPrefix(value, "-")
	if len(value) < 4 || len(value) > 20 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// registerMessageID 给消息 ID 建别名。负号留在别名外面：正文里出现的是 -12345，
// 只把数字部分换掉会剩下一个孤零零的减号，所以连符号一起注册。
func (s *identityPrivacyScope) registerMessageID(realID string) string {
	realID = strings.TrimSpace(realID)
	if !isLikelyMessageID(realID) {
		return realID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if alias := s.realToAlias[realID]; alias != "" {
		return alias
	}
	alias := s.digitAlias(realID, "message")
	s.realToAlias[realID] = alias
	s.aliasToReal[alias] = realID
	s.known.remember(realID, "message")
	return alias
}

func isLikelyChatIdentifier(value string) bool {
	if len(value) < 5 || len(value) > 14 || value[0] == '0' {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// isNegativeChatIdentifier 认 Telegram 的群和频道号：负号加数字，超级群是 -100 开头的
// 十三位数字。它既不是 QQ 号那样的正整数，也不含字母，以前两条规则都接不住，群号就以
// 真号发给模型，和旁边的 g_ 别名格式不一样，模型会自己给它补个 g_ 前缀，结果被当成伪造
// 别名清空。只在结构化字段（事件、group_id 这类键）里登记，正文里的负数不会被误认。
func isNegativeChatIdentifier(value string) bool {
	digits, ok := strings.CutPrefix(value, "-")
	return ok && len(digits) >= 5 && len(digits) <= 16 && digits[0] != '0' && strings.Trim(digits, "0123456789") == ""
}

// Opaque platform IDs (for example QQ official openids and Telegram usernames)
// are trusted when supplied by an event or an explicit identity field. Keep
// the existing numeric-ID heuristic and never register an already masked ID.
func isOpaqueChatIdentifier(value string) bool {
	if value == "" || value == "all" || isIdentityAliasToken(value) {
		return false
	}
	// iMessage 用手机号当账号（+8613800000000），没有字母也超出 QQ 号的位数，
	// 两条规则都接不住，真号码就会原样进到模型上下文里。
	if isE164PhoneIdentifier(value) {
		return true
	}
	hasLetter := false
	for _, char := range value {
		if unicode.IsSpace(char) || unicode.IsControl(char) {
			return false
		}
		hasLetter = hasLetter || unicode.IsLetter(char)
	}
	return hasLetter
}

func isE164PhoneIdentifier(value string) bool {
	digits, ok := strings.CutPrefix(value, "+")
	if !ok || len(digits) < 6 || len(digits) > 15 {
		return false
	}
	for _, char := range digits {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func (s *identityPrivacyScope) protectRequest(req llm.GenerateRequest) llm.GenerateRequest {
	return s.protectRequestWithCompact(req, false)
}

func (s *identityPrivacyScope) protectRequestWithCompact(req llm.GenerateRequest, compactNotice bool) llm.GenerateRequest {
	// 找到最后一个缓存断点：断点之前的消息是跨轮复用的已缓存前缀，必须先只基于前缀内
	// 已有的结构化 ID 保护，不能让断点之后新发言者或工具输出里的 ID 倒灌改写前面消息，
	// 撕裂供应商前缀缓存（实机曾在历史第 152 条把裸号翻成别名导致整段缓存失效）。
	cacheEnd := -1
	for index, message := range req.Messages {
		if message.CacheBreakpoint {
			cacheEnd = index
		}
	}
	discoverSlice := func(msgs []llm.Message) {
		for _, message := range msgs {
			s.discoverStructuredIDs(message.Content)
			for _, part := range message.Parts {
				s.discoverStructuredIDs(part.Text)
			}
		}
	}
	protectMessage := func(message llm.Message) llm.Message {
		protectedMessage := message
		protectedMessage.Content = s.protectText(message.Content)
		if len(message.Parts) > 0 {
			protectedMessage.Parts = make([]llm.ContentPart, len(message.Parts))
			for partIndex, part := range message.Parts {
				protectedPart := part
				protectedPart.Text = s.protectText(part.Text)
				protectedMessage.Parts[partIndex] = protectedPart
			}
		}
		// Agent 循环会把上一轮的工具调用连同参数回放进历史。那些参数在执行前已经被
		// 还原成真实 QQ 号，不在这里重新替换回别名，真实标识就会从历史里漏回模型，
		// 隐私代理等于白做。
		protectedMessage.ToolCalls = s.protectToolCalls(message.ToolCalls)
		return protectedMessage
	}

	protected := req
	protected.Messages = make([]llm.Message, len(req.Messages))
	if cacheEnd >= 0 && cacheEnd < len(req.Messages)-1 {
		discoverSlice(req.Messages[:cacheEnd+1])
		for index := 0; index <= cacheEnd; index++ {
			protected.Messages[index] = protectMessage(req.Messages[index])
		}
		discoverSlice(req.Messages[cacheEnd+1:])
		for index := cacheEnd + 1; index < len(req.Messages); index++ {
			protected.Messages[index] = protectMessage(req.Messages[index])
		}
	} else {
		discoverSlice(req.Messages)
		for index, message := range req.Messages {
			protected.Messages[index] = protectMessage(message)
		}
	}
	privacyPrompt := s.overrides.text(promptIdentityPrivacySpec)
	if compactNotice && strings.TrimSpace(s.overrides[promptIdentityPrivacySpec.Key]) == "" {
		privacyPrompt = llmIdentityPrivacyCompactNotice
	}
	protected.Messages = appendLeadingSystemNotice(protected.Messages, privacyPrompt)
	return protected
}

func (s *identityPrivacyScope) protectToolCalls(calls []llm.ToolCall) []llm.ToolCall {
	if s == nil || len(calls) == 0 {
		return calls
	}
	out := make([]llm.ToolCall, 0, len(calls))
	for _, call := range calls {
		protected := call
		if len(call.Arguments) > 0 {
			arguments := make(map[string]any, len(call.Arguments))
			for key, value := range call.Arguments {
				arguments[key] = s.protectValue(value)
			}
			protected.Arguments = arguments
		}
		out = append(out, protected)
	}
	return out
}

func (s *identityPrivacyScope) protectValue(value any) any {
	switch typed := value.(type) {
	case string:
		return s.protectText(typed)
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = s.protectValue(item)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, s.protectValue(item))
		}
		return out
	}
	return value
}

func (s *identityPrivacyScope) protectText(text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	s.discoverStructuredIDs(text)
	s.mu.Lock()
	pairs := make([][2]string, 0, len(s.realToAlias))
	for realID, alias := range s.realToAlias {
		pairs = append(pairs, [2]string{realID, alias})
	}
	s.mu.Unlock()
	sort.Slice(pairs, func(i, j int) bool { return len(pairs[i][0]) > len(pairs[j][0]) })
	for _, pair := range pairs {
		text = replacePrivacyIdentifier(text, pair[0], pair[1])
	}
	return s.replaceKnownNumbers(text)
}

func (s *identityPrivacyScope) discoverStructuredIDs(text string) {
	for _, match := range identityPrivacyJSONIDPattern.FindAllStringSubmatch(text, -1) {
		value := firstNonEmpty(match[2], match[3])
		role := "user"
		key := strings.ToLower(match[1])
		if strings.Contains(key, "group_id") {
			role = "group"
		} else if key == "owner_id" {
			role = "bot_owner"
		} else if key == "bot_qq" || key == "self_id" {
			role = "bot"
		}
		s.register(value, role)
	}
	for _, match := range identityPrivacyCQIDPattern.FindAllStringSubmatch(text, -1) {
		s.register(match[1], "user")
	}
	for _, match := range identityPrivacyLabelPattern.FindAllStringSubmatch(text, -1) {
		s.register(match[1], "user")
	}
	// 消息 ID 也要脱敏，否则模型手里握着一批真实 ID。入站渲染的引用标记和结构化
	// 载荷里的 message_id 都要认，不然历史里出现过、但事件里没登记的那些会漏网。
	for _, match := range identityPrivacyMessageIDPattern.FindAllStringSubmatch(text, -1) {
		s.registerMessageID(firstNonEmpty(match[2], match[3]))
	}
	for _, match := range identityPrivacyReplyMarkerPattern.FindAllStringSubmatch(text, -1) {
		s.registerMessageID(firstNonEmpty(match[1], match[2], match[3]))
	}
	for _, match := range identityPrivacyMessageIDLabelPattern.FindAllStringSubmatch(text, -1) {
		s.registerMessageID(match[1])
	}
	for _, match := range identityPrivacyMentionMarkerPattern.FindAllStringSubmatch(text, -1) {
		s.register(firstNonEmpty(match[1], match[2]), "user")
	}
	for _, match := range identityPrivacyHistoryOpenIDPattern.FindAllStringSubmatch(text, -1) {
		s.register(match[1], "user")
	}
	for _, match := range identityPrivacyMentionOpenIDPattern.FindAllStringSubmatch(text, -1) {
		s.register(firstNonEmpty(match[1], match[2]), "user")
	}
	for _, match := range identityPrivacyForwardLinePattern.FindAllStringSubmatch(text, -1) {
		s.register(match[1], "user")
	}
	s.discoverPromptNoteIDs(text)
}

func (s *identityPrivacyScope) restoreText(text string) string {
	if strings.TrimSpace(text) == "" {
		return text
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// A valid alias followed by extra digits is a different, unknown identifier.
	// Substring replacement would turn that typo into a different numeric ID.
	return identityPrivacyAliasTokenPattern.ReplaceAllStringFunc(text, func(alias string) string {
		if realID, ok := s.aliasToReal[alias]; ok {
			return realID
		}
		return alias
	})
}

func replacePrivacyIdentifier(text string, identifier string, replacement string) string {
	opaque := isOpaqueChatIdentifier(identifier)
	isBoundaryByte := func(value byte) bool {
		if value >= '0' && value <= '9' {
			return true
		}
		return opaque && ((value >= 'a' && value <= 'z') || (value >= 'A' && value <= 'Z') || value == '_' || value == '-')
	}
	if identifier == "" || !strings.Contains(text, identifier) {
		return text
	}
	var builder strings.Builder
	remaining := text
	consumed := 0
	for {
		index := strings.Index(remaining, identifier)
		if index < 0 {
			builder.WriteString(remaining)
			break
		}
		beforeToken := consumed+index > 0 && isBoundaryByte(text[consumed+index-1])
		afterIndex := index + len(identifier)
		afterToken := afterIndex < len(remaining) && isBoundaryByte(remaining[afterIndex])
		builder.WriteString(remaining[:index])
		if beforeToken || afterToken {
			builder.WriteString(identifier)
		} else {
			builder.WriteString(replacement)
		}
		consumed += afterIndex
		remaining = remaining[afterIndex:]
	}
	return builder.String()
}
