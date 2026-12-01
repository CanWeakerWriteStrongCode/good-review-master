package speech

import (
	"strings"
	"testing"

	"good-review-master/conversation"
)

// TestChatLog收集短ID映射 发言者与正文里 @ 到的 openid 都要拿去查短号；
// 注入 nil 时退回原值（不改变未接工作空间时的行为）。
func TestChatLog收集短ID映射(t *testing.T) {
	window := []conversation.Message{
		{RowID: 1, MessageID: "m1", UserID: "speaker-openid", Nickname: "甲", Content: "你好 @乙(target-openid)"},
		{RowID: 2, MessageID: "m2", UserID: "speaker-openid", Nickname: "甲", Content: "又一条"},
	}

	var asked []string
	r := &Router{}
	r.SetMemberShortIDs(func(groupID string, userIDs []string) map[string]string {
		asked = append(asked, userIDs...)
		return map[string]string{"speaker-openid": "u7", "target-openid": "u9"}
	})

	log := r.chatLog("g1", window)
	if !strings.Contains(log, `"user_id":"u7"`) {
		t.Fatalf("发言者应换成短号：%s", log)
	}
	if !strings.Contains(log, "u9") {
		t.Fatalf("被 @ 的人也应换成短号：%s", log)
	}
	if len(asked) != 2 {
		t.Fatalf("发言者应去重后只查一次、@ 目标各查一次，实际查询 %v", asked)
	}

	r.SetMemberShortIDs(nil)
	log = r.chatLog("g1", window)
	if !strings.Contains(log, `"user_id":"speaker-openid"`) {
		t.Fatalf("没有映射函数时应保持原值：%s", log)
	}
}
