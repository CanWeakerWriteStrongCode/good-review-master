// Package policy 是访问策略判定的纯函数集合：谁能执行管理指令、谁能派活。
//
// 这些规则原来分散在 config（Config.CommandAdmins）与各调用点里，同一条规则多份实现，
// 改一处漏一处。集中到这里之后，每条规则只有一个实现，输入来自 state.db 的
// group_settings / project_groups。
//
// 本包只有纯函数：不持有状态，不 import 项目内的任何包。
package policy

import "strings"

// wildcard 是所有名单都认的通配符。
const wildcard = "*"

// privateChatPrefix 是私聊会话 ID 的前缀（见 onebot.Event.ChatID）：
// 私聊的 ID 是 "private:" + userID，无法当作固定的群 ID 配置。
const privateChatPrefix = "private:"

// CanDispatch 判断某个用户能否派活/修改/批准/取消任务。
//
// 输入是该群在 project_groups 里的 dispatch_admins 名单（由 state.db 读出）。
// 精确匹配，支持 "*"（该群所有人）；名单为空或用户不在名单内一律拒绝（fail-closed）。
// 私聊不放行：调用方在私聊上下文应传 nil 名单，或先判断会话类型，不能把私聊当成
// 「没有群限制」的通道。
func CanDispatch(admins []string, userID string) bool {
	if strings.TrimSpace(userID) == "" {
		return false
	}
	return contains(admins, wildcard) || contains(admins, userID)
}

// CanUseCommand 判断某个会话成员能否执行管理指令（Category == "internal"）。
//
// 输入是该群在 group_settings.command_admins 里的管理员名单。
// 没配这个群、或这个群里没有这个人 → 拒绝（fail-closed）。
// 群内的管理员列表里可以写 "*"，表示该群所有人都能执行——通配只开放到“成员”这一层：
// 群 ID 仍要逐个列出，一个“全体群”开关等于把所有群的管理权一起交出去，不该顺手提供。
// 私聊直接放行：对话人只有账号主人自己，没有越权面。
func CanUseCommand(admins []string, chatID, userID string) bool {
	if strings.HasPrefix(chatID, privateChatPrefix) {
		return true
	}
	if strings.TrimSpace(userID) == "" {
		return false
	}
	return contains(admins, wildcard) || contains(admins, userID)
}

// contains 是这几个名单唯一的匹配方式：逐项相等比较，不做前缀或正则匹配。
func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}
