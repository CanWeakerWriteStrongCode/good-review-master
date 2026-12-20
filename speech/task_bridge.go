package speech

import (
	"context"
	"errors"
	"strings"

	"good-review-master/onebot"
)

// ErrSubAgentDown 表示 harness（DSH）侧不可用：插件不可达、子代理服务挂掉。
// 群任务指令投递失败时由桥接层返回，Router 统一回给群里的提示见 Error()。
var ErrSubAgentDown = errors.New("子 Agent 已经挂掉了，联系管理员处理。")

// TaskBridgeFunc 把任务指令原文交给 harness 桥接（workspace 在 app 层注入）。
// 返回 error 时 Router 会把错误文案回给群里；指令执行完不继续走聊天 agent。
type TaskBridgeFunc func(ctx context.Context, workspaceID string, event onebot.Event, groupID, command, text string) error

// 任务指令关键字（由 super agent 判定文档名/派活权限；Go 只做门控与投递，不预匹配）。
const (
	KeywordTaskNew    = "#新建任务"
	KeywordTaskQuery  = "#项目查询"
	KeywordTaskRevise = "#修改任务"
	KeywordTaskStart  = "#开始任务"
	KeywordTaskCancel = "#取消任务"
)

// SetTaskBridge 注入 harness 任务桥接。nil 时任务指令会提示"任务服务未接入"。
func (r *Router) SetTaskBridge(fn TaskBridgeFunc) { r.taskBridge = fn }

func (r *Router) registerTaskCommands() {
	for _, kw := range []string{KeywordTaskNew, KeywordTaskQuery, KeywordTaskRevise, KeywordTaskStart, KeywordTaskCancel} {
		keyword := kw
		r.register(Command{Keyword: keyword, Help: taskCommandHelp(keyword), Category: "internal",
			Handler: r.handleTaskCommand(keyword)})
	}
}

func taskCommandHelp(keyword string) string {
	switch keyword {
	case KeywordTaskNew:
		return "格式：" + KeywordTaskNew + " <自然语言任务描述>\n例：#新建任务 把上周群里定下的方案整理成实施计划"
	case KeywordTaskQuery:
		return "格式：" + KeywordTaskQuery + " <问题>\n只读查询本项目群聊记录、群文件与项目文档"
	case KeywordTaskRevise:
		return "格式：" + KeywordTaskRevise + " <文档名> <修改意见>\n文档名必须与计划声明的产物文档名完全一致"
	case KeywordTaskStart:
		return "格式：" + KeywordTaskStart + " <文档名>\n文档名必须与计划声明的产物文档名完全一致"
	default:
		return "格式：" + KeywordTaskCancel + " <文档名>"
	}
}

func (r *Router) handleTaskCommand(keyword string) HandlerFunc {
	return func(ctx context.Context, event onebot.Event, groupID string, _ string, _ string, _ string, extra string, _ botIdentity) {
		if r.settings != nil && !r.TaskEnabled(groupID) {
			r.reply(event, groupID, "本群未开启任务功能（请先在管理端「机器人与群」打开 task_enabled）")
			return
		}
		text := strings.TrimSpace(extra)
		if text == "" {
			r.reply(event, groupID, taskCommandHelp(keyword))
			return
		}
		if r.taskBridge == nil {
			r.reply(event, groupID, "任务服务未接入（尚未配置 harness）")
			return
		}
		if err := r.taskBridge(ctx, r.workspace, event, groupID, keyword, text); err != nil {
			if errors.Is(err, ErrSubAgentDown) {
				r.reply(event, groupID, ErrSubAgentDown.Error())
				return
			}
			r.reply(event, groupID, "任务服务暂不可用："+err.Error())
		}
	}
}
