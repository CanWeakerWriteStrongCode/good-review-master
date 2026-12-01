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

// TestBotShortID 机器人身份行必须与聊天记录共用短号：事件带 self 时直接映射；
// 普通群消息（哨兵）用库里学到的 self openid 兜底；成员表没有映射时退回原值。
func TestBotShortID(t *testing.T) {
	r := &Router{}
	r.SetMemberShortIDs(func(groupID string, userIDs []string) map[string]string {
		return map[string]string{"self-openid": "u6"}
	})
	r.SetSelfUserID(func() string { return "self-openid" })

	if got := r.botShortID("g1", "self-openid"); got != "u6" {
		t.Fatalf("事件带 self 时应换成短号，实际 %q", got)
	}
	if got := r.botShortID("g1", ""); got != "u6" {
		t.Fatalf("哨兵事件应回落到库里学到的 self openid 再换短号，实际 %q", got)
	}
	if got := r.botShortID("", ""); got != "self-openid" {
		t.Fatalf("没有群（私聊）时不能查成员表，应保持原值，实际 %q", got)
	}

	bare := &Router{}
	if got := bare.botShortID("g1", "raw-openid"); got != "raw-openid" {
		t.Fatalf("没有映射函数时应保持原值，实际 %q", got)
	}
	if got := bare.botShortID("g1", ""); got != "" {
		t.Fatalf("既没有事件 self 也没有库值时应为空，实际 %q", got)
	}

	unmapped := &Router{}
	unmapped.SetMemberShortIDs(func(groupID string, userIDs []string) map[string]string { return nil })
	unmapped.SetSelfUserID(func() string { return "self-openid" })
	if got := unmapped.botShortID("g1", ""); got != "self-openid" {
		t.Fatalf("成员表没有映射时应退回原值（聊天记录对同一用户也保持原值），实际 %q", got)
	}
}

// TestIdentityLine短号与昵称兜底 身份行给短号；只有昵称时明确提示按昵称识别。
func TestIdentityLine短号与昵称兜底(t *testing.T) {
	if got, want := identityLine("小助理", "u6"), "【机器人】昵称：小助理，ID：u6"; got != want {
		t.Fatalf("identityLine = %q，期望 %q", got, want)
	}
	if got := identityLine("小助理", ""); !strings.Contains(got, "昵称：小助理") || !strings.Contains(got, "按昵称识别") {
		t.Fatalf("没有 ID 时应提示按昵称识别，实际 %q", got)
	}
	if got := identityLine("", ""); got != "" {
		t.Fatalf("昵称和 ID 都没有时应返回空串，实际 %q", got)
	}
}
