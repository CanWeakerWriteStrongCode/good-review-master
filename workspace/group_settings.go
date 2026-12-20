package workspace

// groupSettingsAdapter 把 state.db 的 group_settings / project_groups 暴露给 speech.Router。
//
// 唯一事实源是 group_settings：没有配置行的群默认 chat_enabled=0 / task_enabled=0
// （只留档，不推给任何 Agent）；私聊默认开启普通聊天（1:1 对话人只有账号主人自己），
// 但显式配置过（#关闭）的行以配置为准。

import (
	"strings"

	"good-review-master/speech"
)

type groupSettingsAdapter struct {
	ws *Workspace
}

var _ speech.GroupSettings = groupSettingsAdapter{}

// isPrivateChat 与 onebot.Event.ChatID 的私聊前缀保持一致。
func isPrivateChat(chatID string) bool { return strings.HasPrefix(chatID, "private:") }

func (a groupSettingsAdapter) ChatEnabled(chatID string) bool {
	if a.ws == nil || a.ws.State == nil {
		return isPrivateChat(chatID)
	}
	if row, ok := a.ws.State.GroupSettingsFor(chatID); ok {
		return row.ChatEnabled != 0
	}
	// 新群没有配置行：默认关闭；私聊默认开启。
	return isPrivateChat(chatID)
}

func (a groupSettingsAdapter) TaskEnabled(chatID string) bool {
	if a.ws == nil || a.ws.State == nil {
		return false
	}
	return a.ws.State.GroupTaskEnabled(chatID)
}

func (a groupSettingsAdapter) SetChatEnabled(chatID string, enabled bool) error {
	if a.ws == nil || a.ws.State == nil {
		return nil
	}
	return a.ws.State.SaveGroupGate(chatID, enabled)
}

func (a groupSettingsAdapter) CommandAdmins(chatID string) []string {
	if a.ws == nil || a.ws.State == nil {
		return nil
	}
	return a.ws.State.GroupCommandAdmins(chatID)
}

func (a groupSettingsAdapter) MappedToProject(chatID string) bool {
	if a.ws == nil || a.ws.State == nil || a.ws.State.Store() == nil {
		return false
	}
	_, ok, err := a.ws.State.Store().ProjectOfGroup(a.ws.ID, chatID)
	return err == nil && ok
}
