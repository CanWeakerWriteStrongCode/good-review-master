package state

// gate.go：群级配置（group_settings）的 Scope 入口。
//
// group_settings 是「机器人 × 群」的唯一事实源：
//
//	chat_enabled     普通 @ 聊天是否推给 Agent（#启动 / #关闭 与面板开关写同一个字段）
//	task_enabled     是否允许任务指令（任务路径的准入）
//	command_admins   管理指令管理员名单（原 bot.command_admins）
//	harness_session  super agent 根会话 id
//
// 没有行 = 从未配置过：按默认值 chat_enabled=0 / task_enabled=0 / command_admins=[] 处理
// （只留档，不推给任何 Agent）。新群默认静默，管理端显式开启或群内 #启动 才生效。

// SaveGroupGate 记录某会话的 chat_enabled（#启动 / #关闭）。
func (s *Scope) SaveGroupGate(chatID string, enabled bool) error {
	if s == nil || s.store == nil || s.store.closed.Load() || chatID == "" {
		return nil
	}
	return s.store.SetGroupChatEnabled(s.workspaceID, chatID, enabled)
}

// LoadGroupGates 返回本工作空间所有已配置会话的 chat_enabled（chatID → 开关）。
// 没有任何配置行时返回空 map，不是错误。
func (s *Scope) LoadGroupGates() (map[string]bool, error) {
	if s == nil || s.store == nil || s.store.closed.Load() {
		return nil, nil
	}
	rows, err := s.store.ListGroupSettings(s.workspaceID)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.GroupID == "" {
			continue
		}
		out[row.GroupID] = row.ChatEnabled != 0
	}
	return out, nil
}

// GroupSettingsFor 读某会话的群配置行；不存在返回 ok=false。
func (s *Scope) GroupSettingsFor(chatID string) (GroupSettings, bool) {
	if s == nil || s.store == nil || s.store.closed.Load() || chatID == "" {
		return GroupSettings{}, false
	}
	row, ok, err := s.store.GroupSettingsOf(s.workspaceID, chatID)
	if err != nil || !ok {
		return GroupSettings{}, false
	}
	return row, true
}

// GroupChatEnabled 判断某会话是否开启普通聊天（缺省关闭）。
func (s *Scope) GroupChatEnabled(chatID string) bool {
	if s == nil || s.store == nil || s.store.closed.Load() || chatID == "" {
		return false
	}
	row, ok, err := s.store.GroupSettingsOf(s.workspaceID, chatID)
	if err != nil || !ok {
		return false
	}
	return row.ChatEnabled != 0
}

// GroupTaskEnabled 判断某会话是否开启任务功能（缺省关闭）。
func (s *Scope) GroupTaskEnabled(chatID string) bool {
	if s == nil || s.store == nil || s.store.closed.Load() || chatID == "" {
		return false
	}
	row, ok, err := s.store.GroupSettingsOf(s.workspaceID, chatID)
	if err != nil || !ok {
		return false
	}
	return row.TaskEnabled != 0
}

// GroupCommandAdmins 读取某会话的管理指令管理员名单；没配返回 nil（fail-closed）。
func (s *Scope) GroupCommandAdmins(chatID string) []string {
	if s == nil || s.store == nil || s.store.closed.Load() || chatID == "" {
		return nil
	}
	row, ok, err := s.store.GroupSettingsOf(s.workspaceID, chatID)
	if err != nil || !ok {
		return nil
	}
	return row.CommandAdminsList()
}
