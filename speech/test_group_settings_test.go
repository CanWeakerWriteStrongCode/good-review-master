package speech

import "strings"

// fakeGroupSettings 是 speech 单测用的 GroupSettings 内存实现。
type fakeGroupSettings struct {
	chat   map[string]bool
	task   map[string]bool
	admins map[string][]string
	mapped map[string]bool

	setCalls []string
}

func newFakeGroupSettings() *fakeGroupSettings {
	return &fakeGroupSettings{
		chat:   map[string]bool{},
		task:   map[string]bool{},
		admins: map[string][]string{},
		mapped: map[string]bool{},
	}
}

func (f *fakeGroupSettings) ChatEnabled(chatID string) bool {
	if v, ok := f.chat[chatID]; ok {
		return v
	}
	return strings.HasPrefix(chatID, "private:")
}

func (f *fakeGroupSettings) TaskEnabled(chatID string) bool { return f.task[chatID] }

func (f *fakeGroupSettings) SetChatEnabled(chatID string, enabled bool) error {
	if f.chat == nil {
		f.chat = map[string]bool{}
	}
	f.chat[chatID] = enabled
	f.setCalls = append(f.setCalls, chatID)
	return nil
}

func (f *fakeGroupSettings) CommandAdmins(chatID string) []string { return f.admins[chatID] }

func (f *fakeGroupSettings) MappedToProject(chatID string) bool { return f.mapped[chatID] }
