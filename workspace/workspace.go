// Package workspace 管理机器人账号的工作空间。
//
// 一个工作空间 = 一个接收账号的可观察状态：消息缓存、选窗锚点、群人格、成员显示名。
// 档案统一落在共享 state.db，用 workspace_id 隔离；提示词是全局一份，所有工作空间共享；
// 大模型、MCP 等外部资源由组合根共享。
//
// 工作空间的键是 `{platform}_{account}`：platform 来自事件标准字段 self.platform，
// account 来自入站路径 /im/event/{account}。self.user_id 不参与归属——QQ 官方的
// 群内 openid 换群就变，做路由键会让同一账号被拆成多个工作空间。
package workspace

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"good-review-master/assets"
	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/llm"
	"good-review-master/logutil"
	"good-review-master/onebot"
	"good-review-master/speech"
	"good-review-master/state"
	"good-review-master/telemetry"
)

// platformPattern 是 OneBot 12 对平台名的约束（不允许下划线，所以不能用 qq_official）。
var platformPattern = regexp.MustCompile(`^[a-z][-a-z0-9]*(\.[-a-z0-9]+)*$`)

// accountPattern 约束路径里的接收账号：它会进数据库列与面板 URL。
var accountPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// idPattern 约束工作空间 ID：platform + account_kind + account，比账号多两段。
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// 账号类型：平台只表示 IM 软件，账号模式必须单独表达，并进入工作空间键。
const (
	AccountKindOfficialBot     = "official_bot"
	AccountKindPersonalAccount = "personal_account"
	AccountKindApp             = "app"
)

// ErrAccountKindRequired 表示事件没有 account_kind，且找不到可匹配的已有工作空间。
var ErrAccountKindRequired = errors.New("缺少 account_kind")

// ValidAccountKind 判断账号类型是否为受支持的枚举值。
func ValidAccountKind(kind string) bool {
	switch kind {
	case AccountKindOfficialBot, AccountKindPersonalAccount, AccountKindApp:
		return true
	}
	return false
}

// nameSyncInterval 是「入站时核对机器人昵称」的最小间隔：改名不常见，
// 每条消息都去问实现端没有意义，但也不能像缓存那样永远不失效。
const nameSyncInterval = 10 * time.Minute

// WorkspaceID 把平台、账号类型与接收账号拼成工作空间 ID。
//
// 逻辑键是 (platform, account_kind, account) 三元组；ID 只是可读的派生值，
// 代码不解析 ID 反推三段。平台名里的点号替换成下划线（`zulip.my-instance`
// → `zulip_my-instance`），因为点号在 ID 里没有额外语义。
func WorkspaceID(platform, accountKind, account string) (string, error) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	accountKind = strings.ToLower(strings.TrimSpace(accountKind))
	account = strings.TrimSpace(account)
	if !platformPattern.MatchString(platform) {
		return "", fmt.Errorf("平台名 %q 不合法：必须匹配 [a-z][-a-z0-9]*", platform)
	}
	if !ValidAccountKind(accountKind) {
		return "", fmt.Errorf("账号类型 %q 不合法：必须是 official_bot、personal_account 或 app", accountKind)
	}
	if !accountPattern.MatchString(account) {
		return "", fmt.Errorf("账号 %q 不合法：只能包含字母、数字、下划线和短横线（最多 64 字符）", account)
	}
	id := strings.ReplaceAll(platform, ".", "_") + "_" + accountKind + "_" + account
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("工作空间 ID %q 不合法：最多 128 字符", id)
	}
	return id, nil
}

// Workspace 一个接收账号的运行时。
type Workspace struct {
	ID          string
	Platform    string
	AccountKind string
	Account     string

	Router *speech.Router
	// Prompt 是所有工作空间共享的同一份提示词配置（全局 prompt_system.yaml +
	// prompt_custom.yaml）。私有数据一律进 state.db，不再有工作空间级配置文件。
	Prompt *config.PromptConfig
	Cache  *conversation.Store
	State  *state.Scope // nil = 持久化不可用，纯内存运行

	appCfg config.Snapshot

	ob      *onebot.Client
	members *directory

	// ctx 是进程的关闭信号：历史 @ 回填这类后台活儿靠它收手。
	ctx context.Context
	// 历史消息里 @ 占位的回填：同一群同时只跑一个协程，
	// 名字一个个学到时合并成一遍（见 scheduleMentionBackfill）。
	mentionMu     sync.Mutex
	mentionQueued map[string]bool
	mentionAgain  map[string]bool

	nameMu sync.RWMutex
	name   string // 面板展示名（get_self_info 的 user_name，或 meta 缓存）
	// 昵称核对（平台侧可能改名）的节流：每工作空间最快 nameSyncInterval 查一次。
	nameSyncMu sync.Mutex
	nameSyncAt time.Time

	identityMu sync.RWMutex
	// selfUserID 这个账号的机器人 openid。openid 由账号决定，同一个机器人在
	// 所有群是同一个值，所以只存一份（见 state.SaveSelfUserID），学到一次全群可用。
	selfUserID string

	// peerRobots 同平台其他机器人账号的 self openid（运行时派生，不落库）。
	peerRobots func() []string

	groupMu sync.RWMutex
	groups  map[string]string // group_id -> 群名；空串表示已建档但平台没给名字
}

// View 是面板用的只读视图（不含 Router/Prompt 等运行时对象）。
//
// Store 是内存缓存，State 是同一个工作空间的库句柄：面板的统计数字走 State，
// 只有 State 为 nil（纯内存运行）时才退回 Store。
type View struct {
	ID          string
	Name        string
	Platform    string
	AccountKind string
	Account     string
	Groups      []string
	Store       *conversation.Store
	State       *state.Scope
	HasState    bool
}

// Manager 持有全部工作空间，并负责按事件自动开通。
type Manager struct {
	appCfg      config.Snapshot
	llmClient   llm.Client
	obClient    *onebot.Client
	mcp         speech.MCPProvider
	shutdownCtx context.Context
	stateStore  *state.Store
	prompt      *config.PromptConfig
	tagger      *assets.ImageTagger
	backfiller  *assets.Backfiller

	mu         sync.RWMutex
	list       []*Workspace
	taskBridge speech.TaskBridgeFunc
	byID       map[string]*Workspace
}

// New 从 state.db 恢复已有工作空间，之后的账号由第一条事件自动开通。
func New(appCfg config.Snapshot, systemPromptPath, customPromptPath string,
	llmClient llm.Client, obClient *onebot.Client, mcp speech.MCPProvider,
	shutdownCtx context.Context) (*Manager, error) {

	// 提示词只有一份：所有工作空间共享根目录的 prompt_system.yaml / prompt_custom.yaml。
	// 分开建对象会让各 Router 的写操作各有一把锁，最终仍写同一个文件，迟早互相覆盖。
	promptCfg, err := config.LoadPromptConfig(systemPromptPath, customPromptPath)
	if err != nil {
		return nil, err
	}

	m := &Manager{
		appCfg:      appCfg,
		llmClient:   llmClient,
		obClient:    obClient,
		mcp:         mcp,
		shutdownCtx: shutdownCtx,
		prompt:      promptCfg,
		byID:        make(map[string]*Workspace),
	}

	// 所有工作空间共用一个 PostgreSQL 库（同表、按 workspace_id 隔离）。
	// 连不上直接拦下启动：没有档案库时消息、群配置、任务与权限判定都不可用。
	dbCfg := appCfg().Database
	opened, err := state.Open(dbCfg)
	if err != nil {
		logutil.Error("连接 PostgreSQL 失败，启动中止",
			"host", dbCfg.Host, "port", dbCfg.Port, "dbname", dbCfg.DBName, "user", dbCfg.User, "err", err)
		return nil, fmt.Errorf("连接 PostgreSQL 失败（%s:%d/%s）：%w", dbCfg.Host, dbCfg.Port, dbCfg.DBName, err)
	}
	m.stateStore = opened
	opened.Report()

	// 全局 settings 表覆盖 config.yaml（库 > 文件）；只影响运行时参数。
	m.appCfg = newSettingsOverlay(appCfg, m.stateStore, shutdownCtx).Snapshot

	m.tagger = assets.NewImageTagger(m.appCfg, llmClient, promptCfg.ImageDescribePrompt, m.stateStore)
	m.backfiller = assets.NewBackfiller(m.stateStore, m.tagger, func() *assets.BackfillConfig {
		cfg := m.appCfg()
		return &assets.BackfillConfig{
			Enabled:      cfg.Assets.BackfillEnabled,
			Interval:     cfg.Assets.BackfillInterval,
			Batch:        cfg.Assets.BackfillBatch,
			MaxAttempts:  cfg.Assets.BackfillMaxAttempts,
			Retention:    cfg.Assets.JobRetention,
			ClaimTimeout: cfg.Assets.BackfillClaimTimeout,
		}
	})
	if shutdownCtx != nil {
		go m.backfiller.Run(shutdownCtx)
	}

	if err := m.restoreExisting(); err != nil {
		return nil, err
	}
	return m, nil
}

// restoreExisting 从 state.db 恢复已记录的工作空间。
//
// 工作空间没有自己的目录或配置文件，meta 表是它在磁盘上的身份；
// 所以重启直接按库恢复，不依赖第一次事件到达，面板启动即可看到。
// 名单只管新建，不限制已有工作空间的使用。
func (m *Manager) restoreExisting() error {
	if m.stateStore == nil {
		return nil
	}
	metas, err := m.stateStore.Workspaces()
	if err != nil {
		return fmt.Errorf("读取工作空间档案失败：%w", err)
	}
	for _, meta := range metas {
		if !idPattern.MatchString(meta.ID) {
			logutil.Warn("跳过不是合法工作空间 ID 的档案", "workspace", meta.ID)
			continue
		}
		if meta.Platform == "" || meta.AccountKind == "" || meta.Account == "" {
			logutil.Warn("跳过缺少平台、账号类型或账号的档案",
				"workspace", meta.ID, "platform", meta.Platform,
				"account_kind", meta.AccountKind, "account", meta.Account)
			continue
		}
		ws, err := m.load(meta.ID, meta.Platform, meta.AccountKind, meta.Account)
		if err != nil {
			logutil.Error("加载工作空间失败，跳过该档案", "id", meta.ID, "err", err)
			continue
		}
		m.list = append(m.list, ws)
		m.byID[meta.ID] = ws
		telemetry.WorkspaceResolveTotal.WithLabelValues("loaded").Inc()
	}
	sort.Slice(m.list, func(i, j int) bool { return m.list[i].ID < m.list[j].ID })
	return nil
}

// ResolveOrCreate 按 (platform, account_kind, account) 找到或开通工作空间。
//
// 全量接入：任何账号的推送事件都会自动登记工作空间，不再有账号白名单。
// 是否推给 Agent 由 state.db 的 group_settings 决定（新群默认 0/0，只留档）。
//
// 事件没带 account_kind 时，只按 (platform, account) 找已有工作空间；
// 找到就沿用（兼容旧桥接），找不到返回 ErrAccountKindRequired，不猜账号类型。
//
// 同步部分只做本地 IO（开 SQLite、建 Router）；昵称与成员名是网络调用，
// 异步补，绝不阻塞入站。
func (m *Manager) ResolveOrCreate(platform, accountKind, account string) (*Workspace, error) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	accountKind = strings.ToLower(strings.TrimSpace(accountKind))
	account = strings.TrimSpace(account)
	if accountKind == "" {
		if ws, ok := m.Find(platform, account); ok {
			return ws, nil
		}
		telemetry.WorkspaceResolveTotal.WithLabelValues("missing_kind").Inc()
		return nil, fmt.Errorf("%w：platform=%s account=%s", ErrAccountKindRequired, platform, account)
	}
	id, err := WorkspaceID(platform, accountKind, account)
	if err != nil {
		telemetry.WorkspaceResolveTotal.WithLabelValues("invalid").Inc()
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if ws := m.byID[id]; ws != nil {
		return ws, nil
	}

	ws, err := m.load(id, platform, accountKind, account)
	if err != nil {
		return nil, err
	}
	logutil.Info("已自动开通工作空间", "id", id, "platform", platform,
		"account_kind", accountKind, "account", account)
	telemetry.WorkspaceResolveTotal.WithLabelValues("created").Inc()
	m.list = append(m.list, ws)
	m.byID[id] = ws
	return ws, nil
}

// Find 按 (platform, account) 找一个已有工作空间；命中多个时返回 false。
// 只用于兼容不带 account_kind 的旧事件，不参与新开通。
func (m *Manager) Find(platform, account string) (*Workspace, bool) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	account = strings.TrimSpace(account)
	m.mu.RLock()
	defer m.mu.RUnlock()
	var found *Workspace
	for _, ws := range m.list {
		if ws.Platform != platform || ws.Account != account {
			continue
		}
		if found != nil {
			return nil, false
		}
		found = ws
	}
	return found, found != nil
}

// load 构造一个工作空间并登记到 state.db 的 meta（platform/account_kind/account）。
func (m *Manager) load(id, platform, accountKind, account string) (*Workspace, error) {
	cfg := m.appCfg()

	st := m.stateStore.Scope(id)
	// 平台名里的点号在 ID 中被替换成下划线，从 ID 反推会丢信息；
	// 画像里存的是原始 (platform, account_kind, account)，已有记录以它为准。
	if profile, ok, err := st.LoadProfile(); err != nil {
		logutil.Warn("读取工作空间画像失败，按事件参数继续", "workspace", id, "err", err)
	} else if ok {
		if profile.Platform != "" {
			platform = profile.Platform
		}
		if profile.AccountKind != "" {
			accountKind = profile.AccountKind
		}
		if profile.Account != "" {
			account = profile.Account
		}
	}

	ws := &Workspace{
		ID:          id,
		Platform:    platform,
		AccountKind: accountKind,
		Account:     account,
		Prompt:      m.prompt,
		Cache:       conversation.NewStore(),
		State:       st,
		ob:          m.obClient.For(id),
		ctx:         m.shutdownCtx,
		groups:      make(map[string]string),
	}
	ws.members = newDirectory(ws.ob, st)
	ws.members.onName = ws.onChangeMemberName
	ws.appCfg = func() *config.Config { return ws.snapshot(m.appCfg()) }

	ws.Router = speech.NewRouter(ws.appCfg, m.prompt, m.llmClient, ws.ob, m.mcp, m.shutdownCtx)
	ws.Router.SetStore(ws.Cache)
	ws.Router.SetWorkspace(id)
	if m.taskBridge != nil {
		ws.Router.SetTaskBridge(m.taskBridge)
	}
	if st != nil {
		ws.Router.SetPersonaStore(st)
		// 群级配置（chat_enabled / task_enabled / command_admins / 项目映射）以 state.db 为唯一事实源。
		ws.Router.SetGroupSettings(groupSettingsAdapter{ws: ws})
		// 机器人自己的回复也要落库：否则重启后模型只能看到用户说过的话。
		ws.Router.SetMessageSink(st.SaveMessage)
		// 选窗锚点也要落库：它是"上次发到哪"的位置，重启后靠它接着往后加，
		// 不然每个群重启后第一次请求都得当冷启动处理。
		ws.Router.SetAnchorSink(st.SaveAnchor)
		// 已经回复过的入站消息：窗口里看不到那条出站回复时按 messages.reply_to 兜底。
		ws.Router.SetRepliedLookup(st.RepliedMessages)
		// 聊天记录里的 openid 换成 members.id 短号：省 token，也免得 32 位长串分散模型注意力。
		ws.Router.SetMemberShortIDs(st.LookupMemberShortIDs)
		// 机器人身份行也要用同一个短号：普通群消息的 self 是哨兵，用学到的 openid 兜底。
		// 读的是 Workspace 内存缓存，不查库。
		ws.Router.SetSelfUserID(ws.SelfUserID)
		ws.Router.SetSendLedger(sendLedger{scope: st})
	}

	ws.peerRobots = func() []string { return m.peerRobotIDs(id) }
	ws.restore(cfg)
	if err := st.SaveProfile(state.WorkspaceProfile{
		Platform: platform, AccountKind: accountKind, Account: account,
		Name: ws.Name(), Impl: "astrbot-bridge",
	}); err != nil {
		logutil.Warn("保存工作空间画像失败", "workspace", id, "err", err)
	}
	ws.scheduleNameLookup(st)
	return ws, nil
}

// restore 从 state.db 把档案读回内存：消息（尾部 N 条）、锚点、成员名、身份、群人格。
// 任何一步失败都只告警——档案是附加能力，不能拦住启动。
func (w *Workspace) restore(cfg *config.Config) {
	if w.State == nil {
		return
	}
	// 成员名要先于消息恢复：messages 表不存 nickname（昵称会变，属于目录数据），
	// 历史消息的昵称只能按 (group, user_id) 回查成员目录补上。
	if members, err := w.State.LoadMembers(); err != nil {
		logutil.Warn("读取成员名失败", "workspace", w.ID, "err", err)
	} else {
		w.members.seed(members)
	}
	if msgs, err := w.State.LoadRecent(cfg.MaxCacheMsg); err != nil {
		logutil.Warn("读取历史消息失败", "workspace", w.ID, "err", err)
	} else {
		for _, msg := range msgs {
			if msg.Nickname == "" {
				msg.Nickname = w.members.peek(msg.GroupID, msg.UserID)
			}
			w.Cache.GetGroupCache(msg.GroupID, cfg.MaxCacheMsg).Add(msg)
		}
		for _, groupID := range w.Cache.ListGroupIDs() {
			if gc := w.Cache.GetCache(groupID); gc != nil {
				telemetry.CacheMessages.WithLabelValues(w.ID, groupID).Set(float64(gc.Len()))
			}
		}
		logutil.Info("已从 state.db 恢复消息", "workspace", w.ID, "messages", len(msgs))
	}
	// 名字已经恢复，正文里还留着的 @用户(id) 顺手换掉（异步，不拦启动）。
	w.backfillAllMentions()
	if anchors, err := w.State.LoadAnchors(); err != nil {
		logutil.Warn("读取选窗锚点失败", "workspace", w.ID, "err", err)
	} else {
		for group, anchor := range anchors {
			w.Cache.SetLLMAnchor(group, anchor)
		}
	}
	if selfUserID, err := w.State.LoadSelfUserID(); err != nil {
		logutil.Warn("读取机器人身份失败", "workspace", w.ID, "err", err)
	} else if selfUserID != "" {
		w.identityMu.Lock()
		w.selfUserID = selfUserID
		w.identityMu.Unlock()
		// 身份是以前学到的，对应的空 user_id 可能还没补上（回填比学习晚上线，
		// 或上次进程在回填前退出），启动时补一遍。
		w.backfillSelfMessages(selfUserID)
	}
	if groups, err := w.State.LoadGroups(); err != nil {
		logutil.Warn("读取群档案失败", "workspace", w.ID, "err", err)
	} else {
		w.groupMu.Lock()
		for groupID, name := range groups {
			w.groups[groupID] = name
		}
		w.groupMu.Unlock()
	}
	if personas, err := w.State.LoadGroupPersonas(); err != nil {
		logutil.Warn("读取群人格失败", "workspace", w.ID, "err", err)
	} else {
		w.Router.RestorePersonas(personas)
	}
	if profile, ok, err := w.State.LoadProfile(); err != nil {
		logutil.Warn("读取工作空间画像失败", "workspace", w.ID, "err", err)
	} else if ok && profile.Name != "" {
		w.setName(profile.Name)
	}
}

// saveName 把展示名同步到画像；失败只记日志（内存里的名字仍然生效）。
func (w *Workspace) saveName(name string) {
	if w.State == nil || name == "" {
		return
	}
	profile, _, err := w.State.LoadProfile()
	if err != nil {
		logutil.Warn("读取工作空间画像失败", "workspace", w.ID, "err", err)
		return
	}
	profile.Name = name
	if err := w.State.SaveProfile(profile); err != nil {
		logutil.Warn("更新工作空间画像失败", "workspace", w.ID, "err", err)
	}
}

// scheduleNameLookup 异步补昵称：网络调用不能挡在入站路径上。
//
// 只负责「缓存缺失时补一次」；改名后的核对走 SyncSelfName——那需要一条入站消息
// 提供账号身份（self_id / group_id），否则多账号共用一个实现端时可能问错机器人。
func (w *Workspace) scheduleNameLookup(st *state.Scope) {
	if w.name != "" || w.ob == nil || w.ob.Base() == "" {
		return
	}
	go func() {
		info, err := w.ob.GetSelfInfo()
		if err != nil {
			logutil.Debug("查询机器人自身信息失败（昵称暂缺）", "workspace", w.ID, "err", err)
			return
		}
		name := info.UserDisplayName
		if name == "" {
			name = info.UserName
		}
		if name == "" {
			return
		}
		w.setName(name)
		w.saveName(name)
		logutil.Info("已补全工作空间昵称", "workspace", w.ID, "name", name)
	}()
}

// SyncSelfName 借入站消息核对机器人昵称：昵称可能在平台侧被改，
// 而 state.db 里的缓存不会自己失效。每工作空间最快 nameSyncInterval 查一次。
//
// 必须带上 self_id（真实 openid）或 group_id：一个实现端可能同时服务多个账号，
// 只有这两个参数能让它定位到「本条消息属于哪个机器人」，不带就会按最近事件猜。
func (w *Workspace) SyncSelfName(selfID, groupID string) {
	if w.ob == nil || w.ob.Base() == "" {
		return
	}
	w.nameSyncMu.Lock()
	if !w.nameSyncAt.IsZero() && time.Since(w.nameSyncAt) < nameSyncInterval {
		w.nameSyncMu.Unlock()
		return
	}
	w.nameSyncAt = time.Now()
	w.nameSyncMu.Unlock()

	go func() {
		info, err := w.ob.GetSelfInfoFor(selfID, groupID)
		if err != nil {
			logutil.Debug("核对机器人昵称失败（沿用缓存）", "workspace", w.ID, "err", err)
			return
		}
		name := info.UserDisplayName
		if name == "" {
			name = info.UserName
		}
		if name == "" {
			return
		}
		old := w.Name()
		// 先改 members：群友看到的 @ 名字来自成员目录，meta 只是它的镜像，
		// 所以成员目录先更新；即使 meta 已经是新名也要检查一次（可能只有库里的行还旧）。
		w.renameSelfInMembers(old, name)
		if old == name {
			return
		}
		w.setName(name)
		w.saveName(name)
		logutil.Info("机器人昵称已更新", "workspace", w.ID, "old", old, "name", name)
	}()
}

// renameSelfInMembers 把机器人自己在各群成员目录里的旧名改掉。
//
// openid 是账号级的，同一个 id 在每群都指同一个机器人，所以目录里出现过的群
// 都要看一眼，有那一行的才动。内存与 members 表一起改，否则 @ 渲染还会用旧名。
func (w *Workspace) renameSelfInMembers(oldName, newName string) {
	w.identityMu.RLock()
	selfID := w.selfUserID
	w.identityMu.RUnlock()
	if selfID == "" {
		return
	}
	w.members.renameSelfEverywhere(selfID, oldName, newName)
}

// Snapshot 返回带上本工作空间昵称的配置快照。
// 每次调用都从最新全局快照取，因此全局白名单的修改可以热生效。
func (w *Workspace) Snapshot() config.Snapshot { return w.appCfg }

// Snapshot 返回叠加了 settings 表的全局配置快照（不含工作空间昵称）。
func (m *Manager) Snapshot() config.Snapshot { return m.appCfg }

// Tagger 返回共享的图片标签器（所有工作空间共用全局图库与模型）。
func (m *Manager) Tagger() *assets.ImageTagger { return m.tagger }

// SetTaskBridge 注入任务指令到 harness 的桥接函数；新开通的工作空间也会自动接上。
func (m *Manager) SetTaskBridge(fn speech.TaskBridgeFunc) {
	m.mu.Lock()
	m.taskBridge = fn
	existing := make([]*Workspace, 0, len(m.byID))
	for _, ws := range m.byID {
		existing = append(existing, ws)
	}
	m.mu.Unlock()
	for _, ws := range existing {
		if ws.Router != nil {
			ws.Router.SetTaskBridge(fn)
		}
	}
}

// StateStore 返回共享档案（报警、补标签欠条等跨工作空间操作使用）。
func (m *Manager) StateStore() *state.Store { return m.stateStore }

func (w *Workspace) snapshot(global *config.Config) *config.Config {
	cp := *global
	if name := w.Name(); name != "" {
		cp.BotNickname = name
	}
	if w.peerRobots != nil {
		cp.PeerRobots = w.peerRobots()
	}
	return &cp
}

// Name 返回展示名（昵称）。
func (w *Workspace) Name() string {
	w.nameMu.RLock()
	defer w.nameMu.RUnlock()
	return w.name
}

func (w *Workspace) setName(name string) {
	w.nameMu.Lock()
	w.name = name
	w.nameMu.Unlock()
}

// Nickname 返回当前生效的昵称（与 Name 相同，保留给既有调用方）。
func (w *Workspace) Nickname() string { return w.Name() }

// SelfUserID 返回缓存里机器人自身的 openid；没学到过时为空。
// 启动恢复与 LearnIdentity 维护这份缓存，调用方不需要再查库。
func (w *Workspace) SelfUserID() string {
	w.identityMu.RLock()
	defer w.identityMu.RUnlock()
	return w.selfUserID
}

// LearnIdentity 记住这个账号的机器人 openid。
//
// openid 由账号决定，同一个机器人在所有群是同一个值（实测同账号 3 个群一个值），
// 所以学会一次就全账号可用，不用等每个群各 @ 一次（见 state.SaveSelfUserID）。
//
// 值没变化时立刻返回：这个函数每条入站消息都会调用。
// 学到真值的这一刻顺手回填历史：机器人自己的回复出站时拿不到身份，
// messages 里 user_id 只能存空串，一直在等这个 ID。
func (w *Workspace) LearnIdentity(selfUserID string) {
	if selfUserID == "" || onebot.IsSelfPlaceholder(selfUserID) {
		// 占位值不是身份：存下来只会把已经学到的真值冲掉。
		return
	}
	w.identityMu.Lock()
	changed := w.selfUserID != selfUserID
	w.selfUserID = selfUserID
	w.identityMu.Unlock()
	if !changed {
		return
	}
	if w.State != nil {
		w.State.SaveSelfUserID(selfUserID)
		w.backfillSelfMessages(selfUserID)
	}
}

// backfillSelfMessages 把这个账号下机器人自己发的消息补上发送者 ID。
//
// 放协程里跑：这条 UPDATE 不该挡住消息处理；openid 是全账号通用的，
// 一次就把每个群里攒下的空行都补掉了。
func (w *Workspace) backfillSelfMessages(selfUserID string) {
	go func() {
		rows, err := w.State.BackfillSelfUserID(selfUserID)
		if err != nil {
			logutil.Warn("回填机器人自己的消息 ID 失败", "workspace", w.ID, "err", err)
			return
		}
		if rows > 0 {
			logutil.Info("已回填机器人自己的消息 ID", "workspace", w.ID, "rows", rows)
		}
	}()
}

// DisplayNameFor 返回某群里某个用户的显示名（用于把 mention 渲染成 @昵称(ID)）。
// 未知成员返回空串并触发一次异步查询；渲染层会回退成「用户」。
func (w *Workspace) DisplayNameFor(groupID string) func(userID string) string {
	return func(userID string) string { return w.members.name(groupID, userID) }
}

// MemberName 返回成员目录里已知的显示名；未命中返回空串，不触发网络查询。
func (w *Workspace) MemberName(groupID, userID string) string {
	return w.members.peek(groupID, userID)
}

// ResolveNames 批量解析成员的显示名，用于入站消息缺昵称时补全。
//
// 先查内存目录（启动时已按 members 表整表载入），缺的再按群批量查一次库；
// 查到的名字回填内存目录，后续消息不用再查。只读不写库，也不触发单人的
// get_group_member_info（网络补名仍由 DisplayNameFor 的异步链路负责）。
func (w *Workspace) ResolveNames(groupID string, userIDs []string) map[string]string {
	out := make(map[string]string, len(userIDs))
	missing := make([]string, 0, len(userIDs))
	seen := make(map[string]struct{}, len(userIDs))
	for _, userID := range userIDs {
		if userID == "" {
			continue
		}
		if _, dup := seen[userID]; dup {
			continue
		}
		seen[userID] = struct{}{}
		if name := w.members.peek(groupID, userID); name != "" {
			out[userID] = name
			continue
		}
		missing = append(missing, userID)
	}
	if len(missing) == 0 || w.State == nil {
		return out
	}
	for userID, name := range w.State.LookupMemberNames(groupID, missing) {
		w.members.remember(groupID, userID, name)
		out[userID] = name
	}
	return out
}

// EnsureGroup 保证这个群在 state.db 里有档案；每个群只写一次。
//
// 群名在 QQ 官方通常拿不到，所以先落一条空名记录，再异步向实现端补；
// 补到后更新同一行。失败不影响消息处理。
func (w *Workspace) EnsureGroup(groupID string) {
	w.EnsureGroupFrom(groupID, "")
}

// EnsureGroupFrom 保证群有档案，并把触发消息编号带进群信息历史。
func (w *Workspace) EnsureGroupFrom(groupID, sourceMessageID string) {
	if groupID == "" {
		return
	}
	w.groupMu.Lock()
	if _, known := w.groups[groupID]; known {
		w.groupMu.Unlock()
		return
	}
	w.groups[groupID] = ""
	w.groupMu.Unlock()

	if w.State != nil {
		if _, err := w.State.SaveGroupInfo(groupID, "", "group_info", sourceMessageID, "{}"); err != nil {
			logutil.Warn("保存群档案失败", "workspace", w.ID, "group", groupID, "err", err)
		}
	}
	w.lookupGroupName(groupID)
}

func (w *Workspace) lookupGroupName(groupID string) {
	// 先看档案：上次启动已经查到的群名不必每次再问实现端。
	if w.State != nil {
		if name := w.State.GroupName(groupID); name != "" {
			w.groupMu.Lock()
			w.groups[groupID] = name
			w.groupMu.Unlock()
			return
		}
	}
	if w.ob == nil || w.ob.Base() == "" {
		return
	}
	go func() {
		info, err := w.ob.GetGroupInfo(groupID)
		if err != nil {
			logutil.Debug("查询群信息失败（群名暂缺）", "workspace", w.ID, "group", groupID, "err", err)
			return
		}
		name := strings.TrimSpace(info.GroupName)
		// 实现端拿不到名字时会把 group_id 原样返回，那不是群名。
		if name == "" || name == groupID {
			return
		}
		w.groupMu.Lock()
		w.groups[groupID] = name
		w.groupMu.Unlock()
		if w.State != nil {
			_, _ = w.State.SaveGroupInfo(groupID, name, "group_info", "", "{}")
		}
	}()
}

// RecordOnly 该机器人账号是否「只记录不回复」（workspace_settings.record_only）。
// 没有配置行时返回 false（正常回复）。
func (w *Workspace) RecordOnly() bool {
	if w.State == nil || w.State.Store() == nil {
		return false
	}
	return w.State.Store().RecordOnly(w.ID)
}

// HasGroup 判断该工作空间是否已见过某个会话（群档案或内存已知）。
func (w *Workspace) HasGroup(groupID string) bool {
	if groupID == "" {
		return false
	}
	w.groupMu.RLock()
	_, ok := w.groups[groupID]
	w.groupMu.RUnlock()
	return ok
}

// groupIDs 返回已见过的会话 ID（排序后）。
func (w *Workspace) groupIDs() []string {
	w.groupMu.RLock()
	out := make([]string, 0, len(w.groups))
	for id := range w.groups {
		out = append(out, id)
	}
	w.groupMu.RUnlock()
	sort.Strings(out)
	return out
}

// peerRobotIDs 同平台上其他工作空间学到的机器人 self openid。
// 机器人之间的发言不作触发源：@ 命中或发送者属于 peer 时直接跳过。
func (m *Manager) peerRobotIDs(selfID string) []string {
	list := m.snapshot()
	platform := ""
	for _, ws := range list {
		if ws.ID == selfID {
			platform = ws.Platform
			break
		}
	}
	if platform == "" {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, ws := range list {
		if ws.ID == selfID || ws.Platform != platform {
			continue
		}
		if id := ws.SelfUserID(); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// GroupHasPeerBot 判断某个群（同平台、同 group_id）里是否存在另一个机器人账号的记录。
// 存在第二个机器人时禁用「@昵称」兜底，只认标准 mention。
func (m *Manager) GroupHasPeerBot(workspaceID, groupID string) bool {
	if workspaceID == "" || groupID == "" {
		return false
	}
	list := m.snapshot()
	platform := ""
	for _, ws := range list {
		if ws.ID == workspaceID {
			platform = ws.Platform
			break
		}
	}
	if platform == "" {
		return false
	}
	for _, ws := range list {
		if ws.ID == workspaceID || ws.Platform != platform {
			continue
		}
		if ws.HasGroup(groupID) {
			return true
		}
	}
	return false
}

// GroupName 返回已记录的群名；没有名字（或还没查到）返回空串。
func (w *Workspace) GroupName(groupID string) string {
	w.groupMu.RLock()
	defer w.groupMu.RUnlock()
	return w.groups[groupID]
}

// ObserveMember 记录消息里出现过的成员（发送者或 @ 对象）。
//
// QQ 官方只给 openid、不给昵称，行里的 name 可能一直为空；但它仍然是
// “已收录的人”，不能因为没有名字就丢掉。
func (w *Workspace) ObserveMember(groupID, userID string) {
	w.ObserveMemberFrom(groupID, userID, "")
}

// ObserveMemberFrom 记录消息里出现过的成员，并把触发消息编号写进成员历史。
func (w *Workspace) ObserveMemberFrom(groupID, userID, sourceMessageID string) {
	if !w.members.observe(groupID, userID) {
		return
	}
	if w.State != nil {
		_, _ = w.State.SaveMemberInfo(state.MemberInfo{
			GroupID: groupID, UserID: userID, Source: "observed", SourceMessageID: sourceMessageID,
		})
	}
}

// LearnMemberName 用消息里自带的显示名（AstrBot 的 sender 字段）更新成员目录。
// QQ 官方事件通常没有昵称，但桥接拿到时会透传；学到后本条消息的 @ 渲染、
// 聊天记录昵称和后续反查都能直接用，不必等 get_group_member_info。
// 返回值表示名字是否变化：变化时调用方可以顺手补全该用户更早的消息。
func (w *Workspace) LearnMemberName(groupID, userID, name string) bool {
	return w.members.learn(groupID, userID, name, "")
}

// LearnMemberNameFrom 用消息自带的显示名更新成员目录，并记录触发消息编号。
func (w *Workspace) LearnMemberNameFrom(groupID, userID, name, sourceMessageID string) bool {
	return w.members.learn(groupID, userID, name, sourceMessageID)
}

// MemberCount 返回已收录的群成员数（说过话或被 @ 过的人）。
// QQ 官方没有成员列表接口，所以这是观察到的数量，不是群真实人数。
func (w *Workspace) MemberCount(groupID string) int {
	return w.members.count(groupID)
}

// snapshot 复制一份工作空间列表：自动开通会并发 append，读者不能直接遍历底层切片。
func (m *Manager) snapshot() []*Workspace {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]*Workspace(nil), m.list...)
}

// List 返回全部工作空间（按 ID 排序的副本）。
func (m *Manager) List() []*Workspace { return m.snapshot() }

// Default 只在一个工作空间时返回它。多工作空间下不猜账号：调用方必须给 workspace_id。
func (m *Manager) Default() *Workspace {
	list := m.snapshot()
	if len(list) == 1 {
		return list[0]
	}
	return nil
}

// ByID 按 ID 查找工作空间。
func (m *Manager) ByID(id string) (*Workspace, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ws, ok := m.byID[id]
	return ws, ok
}

// NicknameUnique 判断该昵称是否唯一属于一个工作空间。
// 只有唯一时才能用 "@昵称" 做归属兜底：同名账号下无法判断 @ 的是谁。
func (m *Manager) NicknameUnique(nickname string) bool {
	if nickname == "" {
		return false
	}
	hits := 0
	for _, ws := range m.snapshot() {
		if ws.Name() == nickname {
			hits++
		}
	}
	return hits == 1
}

// Views 返回面板用的工作空间视图。
func (m *Manager) Views() []View {
	list := m.snapshot()
	views := make([]View, 0, len(list))
	for _, ws := range list {
		views = append(views, View{
			ID:          ws.ID,
			Name:        displayName(ws),
			Platform:    ws.Platform,
			AccountKind: ws.AccountKind,
			Account:     ws.Account,
			Groups:      ws.groupIDs(),
			Store:       ws.Cache,
			State:       ws.State,
			HasState:    ws.State != nil,
		})
	}
	return views
}

// GroupName 返回某个工作空间下已记录的群名（空串表示平台没给）。
func (m *Manager) GroupName(workspaceID, groupID string) string {
	ws := m.get(workspaceID)
	if ws == nil {
		return ""
	}
	return ws.GroupName(groupID)
}

// MemberCount 返回某个工作空间下已收录的群成员数。
func (m *Manager) MemberCount(workspaceID, groupID string) int {
	ws := m.get(workspaceID)
	if ws == nil {
		return 0
	}
	return ws.MemberCount(groupID)
}

func (m *Manager) get(workspaceID string) *Workspace {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.byID[workspaceID]
}

// ViewByID 返回单个工作空间视图。
func (m *Manager) ViewByID(id string) (View, bool) {
	for _, view := range m.Views() {
		if view.ID == id {
			return view, true
		}
	}
	return View{}, false
}

func displayName(ws *Workspace) string {
	if name := ws.Name(); name != "" {
		return name
	}
	return ws.ID
}

// ReloadPrompts 重读共享提示词并重建每个工作空间的路由表。
// 数据只有一份，但要逐个重建 Router：路由表里存着按人格展开的指令。
func (m *Manager) ReloadPrompts() {
	m.prompt.Reload()
	list := m.snapshot()
	for _, ws := range list {
		ws.Router.Rebuild()
	}
	logutil.Info("提示词已热更新并重建路由表", "工作空间数", len(list))
}

// Wait 等待全部工作空间的异步任务退出。
func (m *Manager) Wait() error {
	var firstErr error
	for _, ws := range m.snapshot() {
		if err := ws.Router.Wait(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Close 关闭共享的 state.db。必须在 Wait 之后调用。
func (m *Manager) Close() {
	if err := m.stateStore.Close(); err != nil {
		logutil.Warn("关闭 state.db 失败", "err", err)
	}
}

// ResetAll 清空全部工作空间的内存缓存与库里的业务数据（仅测试/调试）。
//
// 面板现在只从库读数，只清内存会让重置后的页面继续显示上一次注入的群。
func (m *Manager) ResetAll() {
	for _, ws := range m.snapshot() {
		ws.Cache.ResetAll()
		// 身份也一起忘掉：ResetData 只清了库，内存里还留着的话，下次学到同一个
		// openid 会被 LearnIdentity 判成“没变化”，于是不再写库——重置后的档案
		// 就永远补不回身份了。
		ws.identityMu.Lock()
		ws.selfUserID = ""
		ws.identityMu.Unlock()
		if ws.State == nil {
			continue
		}
		if err := ws.State.ResetData(); err != nil {
			logutil.Warn("清空工作空间数据失败", "workspace", ws.ID, "err", err)
		}
	}
}

// LogSummary 打启动摘要。
func (m *Manager) LogSummary() {
	for _, ws := range m.snapshot() {
		logutil.Info("工作空间已加载",
			"id", ws.ID,
			"platform", ws.Platform,
			"account", ws.Account,
			"nickname", ws.Name(),
			"persistent", ws.State != nil,
			"groups", len(ws.groupIDs()))
	}
}

// directory 群成员显示名目录：内存优先，未命中时异步查 get_group_member_info。
type directory struct {
	mu    sync.RWMutex
	names map[string]map[string]string
	// seen 记录“出现过”的成员（有名字或只有 ID），用于统计已收录人数；
	// names 只负责展示名，两者不能混用。
	seen    map[string]map[string]struct{}
	pending map[string]map[string]struct{}
	ob      *onebot.Client
	state   *state.Scope
	// onName 在成员名写入目录之后回调（learn / fetchAsync 两条路）。
	// 群友的名字用来回填历史消息里的 @ 占位；机器人自己那一行还要镜像到展示名。
	onName func(groupID, userID, name string)
}

func newDirectory(ob *onebot.Client, st *state.Scope) *directory {
	return &directory{
		names:   make(map[string]map[string]string),
		seen:    make(map[string]map[string]struct{}),
		pending: make(map[string]map[string]struct{}),
		ob:      ob,
		state:   st,
	}
}

func (d *directory) seed(all map[string]map[string]string) {
	if len(all) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for group, members := range all {
		if d.names[group] == nil {
			d.names[group] = make(map[string]string, len(members))
		}
		if d.seen[group] == nil {
			d.seen[group] = make(map[string]struct{}, len(members))
		}
		for userID, name := range members {
			d.names[group][userID] = name
			d.seen[group][userID] = struct{}{}
		}
	}
}

// observe 记录一个出现过的成员，返回是否首次见到。
func (d *directory) observe(groupID, userID string) bool {
	if groupID == "" || userID == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seen[groupID] == nil {
		d.seen[groupID] = make(map[string]struct{})
	}
	if _, ok := d.seen[groupID][userID]; ok {
		return false
	}
	d.seen[groupID][userID] = struct{}{}
	return true
}

// count 返回该群已收录的成员数（说过话或被 @ 过的人，不要求有名字）。
func (d *directory) count(groupID string) int {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return len(d.seen[groupID])
}

func (d *directory) name(groupID, userID string) string {
	if userID == "" {
		return ""
	}
	d.mu.RLock()
	name := d.names[groupID][userID]
	d.mu.RUnlock()
	if name != "" {
		return name
	}
	d.fetchAsync(groupID, userID)
	return ""
}

// peek 只读内存目录，不触发异步成员信息查询。
// 入站补名要先用它过滤掉已知成员，避免批量查库变成每条消息一次无谓的 SQL。
func (d *directory) peek(groupID, userID string) string {
	if userID == "" {
		return ""
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.names[groupID][userID]
}

// remember 把库里已经有的名字写进内存目录：不回写数据库，也不触发改名回调。
// 只填空位——内存里的名字来自更近的消息，不会被更旧的库记录覆盖。
func (d *directory) remember(groupID, userID, name string) {
	if groupID == "" || userID == "" || name == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.names[groupID] == nil {
		d.names[groupID] = make(map[string]string)
	}
	if d.seen[groupID] == nil {
		d.seen[groupID] = make(map[string]struct{})
	}
	if d.names[groupID][userID] == "" {
		d.names[groupID][userID] = name
	}
	d.seen[groupID][userID] = struct{}{}
}

// rename 更新某个成员的内存显示名，并把改名落到 state.db。
//
// 先看成员目录里已有的名字：已经是新名就什么都不做；只有确实要改（为空或仍是旧名）
// 才更新内存，随后再写库。内存里已有独立群名片（不等于旧账号名）时保持原样，
// 与 RenameSelfMember 的 SQL 语义一致：账号改名不该覆盖群管理员单独设的名片。
func (d *directory) rename(groupID, userID, oldName, newName string) {
	if groupID == "" || userID == "" || newName == "" {
		return
	}
	d.mu.Lock()
	current := d.names[groupID][userID]
	if current == newName {
		d.mu.Unlock()
		return
	}
	if current == "" || current == oldName {
		if d.names[groupID] == nil {
			d.names[groupID] = make(map[string]string)
		}
		d.names[groupID][userID] = newName
	}
	d.mu.Unlock()
	if d.state != nil {
		d.state.RenameSelfMember(groupID, userID, oldName, newName)
	}
}

// renameSelfEverywhere 机器人改名：目录里出现过的每个群都改它自己那一行。
//
// openid 是账号级的，同一个 id 在每群都指同一个机器人，所以不用逐群判断
// "这个群认不认识它"；没有那一行的群也会补一行，@ 渲染才不会回退成「用户」。
func (d *directory) renameSelfEverywhere(userID, oldName, newName string) {
	if userID == "" || newName == "" {
		return
	}
	d.mu.RLock()
	groups := make([]string, 0, len(d.names))
	for groupID := range d.names {
		groups = append(groups, groupID)
	}
	d.mu.RUnlock()
	for _, groupID := range groups {
		d.rename(groupID, userID, oldName, newName)
	}
}

// learn 用消息里直接拿到的显示名更新目录（来源：AstrBot 透传的 sender）。
// 与 fetchAsync 共用同一套写入规则：只有名字确实变化才写内存与库，避免每条消息一次 DB 写。
// 返回是否真的写入了一个新名字（调用方据此决定要不要补全历史消息的昵称）。
func (d *directory) learn(groupID, userID, name, sourceMessageID string) bool {
	name = strings.TrimSpace(name)
	if groupID == "" || userID == "" || name == "" {
		return false
	}
	d.mu.Lock()
	if d.names[groupID][userID] == name {
		d.mu.Unlock()
		return false
	}
	if d.names[groupID] == nil {
		d.names[groupID] = make(map[string]string)
	}
	if d.seen[groupID] == nil {
		d.seen[groupID] = make(map[string]struct{})
	}
	d.names[groupID][userID] = name
	d.seen[groupID][userID] = struct{}{}
	d.mu.Unlock()
	if d.state != nil {
		_, _ = d.state.SaveMemberInfo(state.MemberInfo{
			GroupID: groupID, UserID: userID, Name: name, DisplayName: name,
			Source: "sender", SourceMessageID: sourceMessageID,
		})
	}
	if d.onName != nil {
		d.onName(groupID, userID, name)
	}
	return true
}

func (d *directory) fetchAsync(groupID, userID string) {
	if d.ob == nil || d.ob.Base() == "" {
		return
	}
	d.mu.Lock()
	if d.pending[groupID] == nil {
		d.pending[groupID] = make(map[string]struct{})
	}
	if _, ok := d.pending[groupID][userID]; ok {
		d.mu.Unlock()
		return
	}
	d.pending[groupID][userID] = struct{}{}
	d.mu.Unlock()

	go func() {
		defer func() {
			d.mu.Lock()
			delete(d.pending[groupID], userID)
			d.mu.Unlock()
		}()
		info, err := d.ob.GetGroupMemberInfo(groupID, userID)
		if err != nil {
			return
		}
		name := info.DisplayName()
		if name == "" {
			return
		}
		// 先看 members 里已有的名字：一样就不写内存、不写库；
		// 不一样才更新成员目录，机器人自己那一行再顺手镜像到 meta。
		d.mu.Lock()
		current := d.names[groupID][userID]
		if current == name {
			d.mu.Unlock()
			return
		}
		if d.names[groupID] == nil {
			d.names[groupID] = make(map[string]string)
		}
		if d.seen[groupID] == nil {
			d.seen[groupID] = make(map[string]struct{})
		}
		d.names[groupID][userID] = name
		d.seen[groupID][userID] = struct{}{}
		d.mu.Unlock()
		if d.state != nil {
			d.state.SaveMember(groupID, userID, info.UserName, info.UserDisplayName)
		}
		if d.onName != nil {
			d.onName(groupID, userID, name)
		}
	}()
}

// onChangeMemberName 在成员名写入目录之后回调（learn / fetchAsync 两条路都走这里）。
//
// 两件事：历史正文里的 @用户(id) 要换成真名；机器人自己那一行还要把名字镜像到展示名。
func (w *Workspace) onChangeMemberName(groupID, userID, name string) {
	if name == "" {
		return
	}
	w.scheduleMentionBackfill(groupID)
	w.mirrorSelfName(userID, name)
}

// mirrorSelfName 机器人自己在群里的名字变了，同步到工作空间展示名；
// 群友的名字只留在 members，不能动 meta。
func (w *Workspace) mirrorSelfName(userID, name string) {
	w.identityMu.RLock()
	selfID := w.selfUserID
	w.identityMu.RUnlock()
	if selfID == "" || selfID != userID || w.Name() == name {
		return
	}
	old := w.Name()
	w.setName(name)
	w.saveName(name)
	w.renameSelfInMembers(old, name)
	logutil.Info("机器人昵称已更新", "workspace", w.ID, "old", old, "name", name)
}
