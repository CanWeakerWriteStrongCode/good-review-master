package speech

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"good-review-master/logutil"
	"good-review-master/onebot"
)

var addCmdRe = regexp.MustCompile(`添加人格\((.+?)\)指令类型\((\w+)\)大模型想提示词\((.+)\)`)
var delCmdRe = regexp.MustCompile(`删除人格\((.+)\)`)
var addRuleRe = regexp.MustCompile(`添加指令规则\((.+?)\)规则要点\((.+)\)`)
var delRuleRe = regexp.MustCompile(`删除指令规则\((.+)\)`)

const ruleGenSystem = `你是一个提示词工程师。根据用户描述的规则要点，生成简洁、清晰的规则文本。每行一条，直接输出规则，不要多余解释。`

const (
	fmtAddCmd  = "添加人格(人格名)指令类型(指令类型)大模型想提示词(要点)"
	helpAddCmd = "格式：" + fmtAddCmd + "\n可用指令类型: chat_review"

	fmtDelCmd  = "删除人格(人格名)"
	helpDelCmd = "格式：" + fmtDelCmd

	fmtAddRule  = "添加指令规则(指令类型)规则要点(要点)"
	helpAddRule = "格式：" + fmtAddRule + "\n可用指令类型: chat_review\n动态修改 prompt 中特定类型指令的共享规则，如：禁止骂人"

	fmtDelRule  = "删除指令规则(类型)"
	helpDelRule = "格式：" + fmtDelRule + "\n删除 prompt 中特定类型指令的共享规则"

	fmtSwitchPersona  = "#切换人格 (人格名)"
	helpSwitchPersona = "格式：" + fmtSwitchPersona + "\n切换本群普通@聊天的回复人格（取自带人格的关键字）。\n发 #切换人格 可查看可选人格。\n仅对未命中关键字的@聊天生效，功能指令不受影响。"

	fmtCancelPersona  = "#取消人格"
	helpCancelPersona = "格式：" + fmtCancelPersona + "\n取消本群人格，恢复普通聊天。"

	helpHelp = "查看可用指令"
)

// internalKeywordHelp 是「#帮助」的关键字。它对未授权用户也开放：
// 查看指令列表没有副作用，而且新部署上线时会话里可能只有这一条能回应。
const internalKeywordHelp = "#帮助"

// registerInternalCommands 向路由器注册所有内置管理指令
func (r *Router) registerInternalCommands() {
	r.register(Command{Keyword: "#添加人格", Help: helpAddCmd, Category: "internal", Handler: r.handleAddCommand})
	r.register(Command{Keyword: "#删除人格", Help: helpDelCmd, Category: "internal", Handler: r.handleDeleteCommand})
	r.register(Command{Keyword: "#添加指令规则", Help: helpAddRule, Category: "internal", Handler: r.handleAddRule})
	r.register(Command{Keyword: "#删除指令规则", Help: helpDelRule, Category: "internal", Handler: r.handleDeleteRule})
	r.register(Command{Keyword: "#切换人格", Help: helpSwitchPersona, Category: "internal",
		Handler: r.handleSwitchPersona,
		// 切成功才让这条消息继续去 agent——它要用刚换来的人格回这句话。
		// 没切成的三种分支（只列可选人格 / 名字不存在 / 关键字没人格）到此为止，
		// 否则群里会先看到报错、再收到一句莫名其妙的应答。
		ContinueAfterRun: true,
		ContinueWhen: func(extra string) bool {
			name := strings.TrimSpace(extra)
			return name != "" && r.personaBinding(name) != nil
		},
	})
	r.register(Command{Keyword: "#取消人格", Help: helpCancelPersona, Category: "internal", Handler: r.handleCancelPersona})
	// 门控指令：唯一两条执行完还要让消息继续往下走的指令。
	// #启动 必须继续——它打开的就是下游那两个域，本条 @ 要由它们答。
	// #关闭 不继续：开关已关，再走两跳只会在两个关掉的域里空跑。
	r.register(Command{Keyword: keywordAgentStart, Help: helpAgentStart, Category: "internal",
		Handler: r.handleAgentStart, ContinueAfterRun: true})
	r.register(Command{Keyword: keywordAgentStop, Help: helpAgentStop, Category: "internal",
		Handler: r.handleAgentStop})
	r.registerTaskCommands()
	r.register(Command{Keyword: internalKeywordHelp, Help: helpHelp, Category: "internal", Handler: r.handleListCommands})
}

func (r *Router) handleAddCommand(ctx context.Context, event onebot.Event, groupID string, systemPrompt string, keywordPrompt string, mentionerNick string, extra string, _ botIdentity) {
	content := event.PlainText()
	matches := addCmdRe.FindStringSubmatch(content)
	if len(matches) != 4 {
		r.reply(event, groupID, "❌ 格式错误\n正确格式："+fmtAddCmd)
		return
	}
	keyword := matches[1]
	category := matches[2]
	requirements := matches[3]

	// 类别必须是已注册的 handler：写进未知类别只会得到一条永远建不出路由的配置，
	// 表现为"添加成功"但 #切换人格/#帮助 都找不到，所以在这里直接拒绝。
	if r.handlerMap[category] == nil {
		r.reply(event, groupID, "❌ 不支持的指令类型: "+category+"\n可用指令类型: "+r.availableCategories())
		return
	}

	if r.promptCfg.KeywordInSystemCmd(keyword) || r.isInternalKeyword(keyword) {
		r.reply(event, groupID, "❌ 该人格名与系统/内部指令冲突，禁止覆盖")
		return
	}

	logutil.InfoCtx(ctx, "使用 LLM 生成提示词+人格", "category", category, "keyword", keyword)
	// 以分发链路的 ctx 为父：既继承 trace span，也让关机信号能取消这次生成
	// （改造前这里用的是 context.Background()，进程退出时这次调用会继续跑完）
	genCtx, cancel := context.WithTimeout(ctx, r.appCfg().LLMTimeout)
	defer cancel()
	generated, err := r.llmClient.SingleChat(genCtx, requirements, r.promptCfg.AddPersonaPrompt())
	if err != nil {
		logutil.Error("LLM 生成提示词失败", "err", err)
		r.reply(event, groupID, "❌ 生成提示词失败: "+err.Error())
		return
	}
	finalPrompt, persona, err := parseAddCommandOutput(generated)
	if err != nil {
		logutil.Error("解析 LLM 输出失败（persona 缺失或不完整）", "err", err)
		r.reply(event, groupID, "❌ 生成失败，请重试: "+err.Error())
		return
	}

	if err := r.promptCfg.AddCommand(category, keyword, finalPrompt, persona); err != nil {
		logutil.Error("添加指令失败", "err", err)
		r.reply(event, groupID, "❌ 添加指令失败: "+err.Error())
		return
	}
	r.promptCfg.Reload()
	r.Rebuild()
	r.reply(event, groupID, "✅ 人格已添加: "+keyword)
}

func (r *Router) handleDeleteCommand(_ context.Context, event onebot.Event, groupID string, systemPrompt string, keywordPrompt string, mentionerNick string, extra string, _ botIdentity) {
	content := event.PlainText()
	matches := delCmdRe.FindStringSubmatch(content)
	if len(matches) != 2 {
		r.reply(event, groupID, "❌ 格式错误\n正确格式："+fmtDelCmd)
		return
	}
	keyword := matches[1]

	if r.promptCfg.KeywordInSystemCmd(keyword) || r.isInternalKeyword(keyword) {
		r.reply(event, groupID, "❌ 该人格名与系统/内部指令冲突，禁止删除")
		return
	}

	if err := r.promptCfg.DeleteCommand(keyword); err != nil {
		r.reply(event, groupID, "❌ 删除失败: "+err.Error())
		return
	}
	r.promptCfg.Reload()
	r.Rebuild()
	r.reply(event, groupID, "✅ 人格已删除: "+keyword)
}

func (r *Router) handleAddRule(ctx context.Context, event onebot.Event, groupID string, systemPrompt string, keywordPrompt string, mentionerNick string, extra string, _ botIdentity) {
	content := event.PlainText()
	matches := addRuleRe.FindStringSubmatch(content)
	if len(matches) != 3 {
		r.reply(event, groupID, "❌ 格式错误\n正确格式："+fmtAddRule)
		return
	}
	category := matches[1]
	requirements := matches[2]

	if r.promptCfg.CategoryInSystemRule(category) {
		r.reply(event, groupID, "❌ 该类型的规则在 prompt_system.yaml 中已存在，禁止覆盖")
		return
	}

	logutil.InfoCtx(ctx, "使用 LLM 生成规则", "category", category)
	genCtx, cancel := context.WithTimeout(ctx, r.appCfg().LLMTimeout)
	defer cancel()
	generated, err := r.llmClient.SingleChat(genCtx, requirements, ruleGenSystem)
	if err != nil {
		logutil.Error("LLM 生成规则失败", "err", err)
		r.reply(event, groupID, "❌ 生成规则失败: "+err.Error())
		return
	}
	ruleText := strings.TrimSpace(generated)

	if err := r.promptCfg.AddRule(category, ruleText); err != nil {
		logutil.Error("添加规则失败", "err", err)
		r.reply(event, groupID, "❌ 添加规则失败: "+err.Error())
		return
	}
	r.promptCfg.Reload()
	r.reply(event, groupID, "✅ 规则已添加: "+category)
}

func (r *Router) handleDeleteRule(_ context.Context, event onebot.Event, groupID string, systemPrompt string, keywordPrompt string, mentionerNick string, extra string, _ botIdentity) {
	content := event.PlainText()
	matches := delRuleRe.FindStringSubmatch(content)
	if len(matches) != 2 {
		r.reply(event, groupID, "❌ 格式错误\n正确格式："+fmtDelRule)
		return
	}
	category := matches[1]

	if r.promptCfg.CategoryInSystemRule(category) {
		r.reply(event, groupID, "❌ 该类型的规则在 prompt_system.yaml 中，禁止删除")
		return
	}

	if err := r.promptCfg.DeleteRule(category); err != nil {
		r.reply(event, groupID, "❌ 删除失败: "+err.Error())
		return
	}
	r.promptCfg.Reload()
	r.reply(event, groupID, "✅ 规则已删除: "+category)
}

func (r *Router) handleListCommands(_ context.Context, event onebot.Event, groupID string, systemPrompt string, keywordPrompt string, mentionerNick string, extra string, _ botIdentity) {
	var buf strings.Builder
	buf.WriteString("【指令帮助】\n\n")
	buf.WriteString("使用方式：@机器人 + 关键词\n\n")
	buf.WriteString("▎管理指令：\n")
	for _, cmd := range r.routesSnapshot() {
		if cmd.Category != "internal" || cmd.Help == "" {
			continue
		}
		buf.WriteString("→ " + cmd.Keyword + "\n")
		helpLines := strings.Split(cmd.Help, "\n")
		for i, line := range helpLines {
			buf.WriteString(fmt.Sprintf("    %d.%s\n", i+1, line))
		}
	}
	buf.WriteString("\n▎功能指令：\n")
	for _, cmd := range r.routesSnapshot() {
		if cmd.Category == "internal" || cmd.Keyword == "" {
			continue
		}
		buf.WriteString("  " + cmd.Keyword + " [" + cmd.Category + "]\n")
	}
	r.reply(event, groupID, buf.String())
}

// availableCategories 列出已注册的指令类型（handlerMap 的键），供报错提示。
func (r *Router) availableCategories() string {
	names := make([]string, 0, len(r.handlerMap))
	for name := range r.handlerMap {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, "、")
}

// handleSwitchPersona #切换人格 <人格名>：在路由表里找"自带人格"的关键字，
// 找到就把该人格值拷贝记为本群当前人格。
// 内存里存的是自包含的值拷贝，state.db 里只存源关键字（启动时经 RestorePersonas 重绑）。
// 仅对未命中关键字的纯 @ 聊天生效，命中关键字的指令仍用自带人格。
// 切换成功后这条消息继续往下走（ContinueAfterRun），由 agent 用新人格回它。
func (r *Router) handleSwitchPersona(_ context.Context, event onebot.Event, groupID string, systemPrompt string, keywordPrompt string, mentionerNick string, extra string, _ botIdentity) {
	name := strings.TrimSpace(extra)

	// 不带参数：给出用法并列出可选人格
	if name == "" {
		var buf strings.Builder
		buf.WriteString("用法：" + fmtSwitchPersona + "\n")
		if names := r.availablePersonaNames(); len(names) > 0 {
			buf.WriteString("可选人格：\n")
			for _, n := range names {
				buf.WriteString("  " + n + "\n")
			}
		} else {
			buf.WriteString("当前无可切换人格，可用 #添加人格 创建自带人格的指令")
		}
		r.reply(event, groupID, strings.TrimSpace(buf.String()))
		return
	}

	for _, route := range r.routesSnapshot() {
		if route.Keyword != name {
			continue
		}
		if route.Persona == nil {
			r.reply(event, groupID, "❌ 关键字「"+name+"」没有可绑定的人格")
			return
		}
		r.setGroupPersona(groupID, &groupPersonaBinding{
			keyword:     name,
			persona:     *route.Persona,
			sharedRules: route.SharedRules,
		})
		r.personaBanner(event, groupID, name, route.Persona.Art)
		return
	}

	msg := "❌ 未找到人格：" + name
	if names := r.availablePersonaNames(); len(names) > 0 {
		msg += "\n可选人格：" + strings.Join(names, "、")
	} else {
		msg += "\n当前无可切换人格。"
	}
	r.reply(event, groupID, msg)
}

// handleCancelPersona #取消人格：清空本群当前人格，纯 @ 聊天恢复无人格。
func (r *Router) handleCancelPersona(_ context.Context, event onebot.Event, groupID string, systemPrompt string, keywordPrompt string, mentionerNick string, extra string, _ botIdentity) {
	if _, ok := r.getGroupPersona(groupID); !ok {
		r.reply(event, groupID, "ℹ️ 本群未设置人格")
		return
	}
	r.clearGroupPersona(groupID)
	r.reply(event, groupID, "✅ 已取消人格，恢复正常聊天")
}
