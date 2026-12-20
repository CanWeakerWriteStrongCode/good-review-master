package speech

import (
	"testing"

	"good-review-master/config"
	"good-review-master/onebot"
)

// 判定"这条消息是不是冲机器人来的"。从 bot 包搬过来：
// 同一个问题只该有一份实现，触发消息的调用方（agent）与分发都走这里。
//
// 标准触发看 mention.user_id 是否等于 self.user_id；昵称兜底只处理
// "适配器没有产出 mention 段"的情况，且在多账号重名时要由调用方关掉。
func TestIsAddressed判定各种点名写法(t *testing.T) {
	cfg := &config.Config{BotNickname: "不是好评大师"}
	groupEvent := func(text string, segs ...onebot.Segment) onebot.Event {
		all := append([]onebot.Segment{onebot.TextSegment(text)}, segs...)
		return onebot.Event{
			Type: "message", DetailType: "group", GroupID: "g1",
			UserID: "u1", MessageID: "m1",
			Self:    onebot.Self{Platform: "qq", UserID: "self-openid"},
			Message: all,
		}
	}

	cases := []struct {
		name          string
		event         onebot.Event
		content       string
		allowNickname bool
		want          bool
	}{
		{name: "手打昵称且昵称唯一", event: groupEvent("@不是好评大师 锐评"), content: "@不是好评大师 锐评", allowNickname: true, want: true},
		{name: "手打昵称但多账号不启用兜底", event: groupEvent("@不是好评大师 锐评"), content: "@不是好评大师 锐评", allowNickname: false, want: false},
		{name: "别人被 at 不算", event: groupEvent("@用户(3319D7) test", onebot.MentionSegment("3319D7")), content: "@用户(3319D7) test", allowNickname: true, want: false},
		{name: "标准 mention 段", event: groupEvent("锐评", onebot.MentionSegment("self-openid")), content: "锐评", allowNickname: false, want: true},
		{name: "@你 不算点名", event: groupEvent("@你 锐评"), content: "@你 锐评", allowNickname: false, want: false},
		{name: "普通文本", event: groupEvent("今天天气不错"), content: "今天天气不错", allowNickname: true, want: false},
		{name: "私聊一律算点名", event: onebot.Event{DetailType: "private", UserID: "u1"}, content: "在吗", allowNickname: false, want: true},
		{name: "昵称后跟数字不算点名", event: groupEvent("@不是好评大师2 锐评"), content: "@不是好评大师2 锐评", allowNickname: true, want: false},
		{name: "昵称后跟标点算点名", event: groupEvent("@不是好评大师，锐评"), content: "@不是好评大师，锐评", allowNickname: true, want: true},
		{name: "昵称后跟括号算点名", event: groupEvent("@不是好评大师(ID) 锐评"), content: "@不是好评大师(ID) 锐评", allowNickname: true, want: true},
		{name: "只有昵称结尾", event: groupEvent("@不是好评大师"), content: "@不是好评大师", allowNickname: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsAddressed(tc.event, tc.content, cfg, tc.allowNickname); got != tc.want {
				t.Fatalf("IsAddressed() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsAddressed空昵称不误判(t *testing.T) {
	cfg := &config.Config{}
	event := onebot.Event{DetailType: "group", GroupID: "g1", UserID: "u1",
		Message: []onebot.Segment{onebot.TextSegment("@ 锐评")}}
	if IsAddressed(event, "@ 锐评", cfg, true) {
		t.Fatal("昵称为空时不能把任意 @ 当成 @ 本账号")
	}
}

// TestIsAddressed机器人的发言不作触发源 同平台其他机器人账号的 self openid
// 发来的消息即使 @ 了本账号也不触发回复或主动插话。
func TestIsAddressed机器人的发言不作触发源(t *testing.T) {
	cfg := &config.Config{BotNickname: "小助理", PeerRobots: []string{"other-bot-openid"}}
	event := onebot.Event{
		Type: "message", DetailType: "group", GroupID: "g1",
		UserID:  "other-bot-openid",
		Self:    onebot.Self{Platform: "qq", UserID: "self-openid"},
		Message: []onebot.Segment{onebot.MentionSegment("self-openid"), onebot.TextSegment("转发")},
	}
	if IsAddressed(event, "@小助理 转发", cfg, true) {
		t.Fatal("peer 机器人的发言不应触发回复")
	}
	// 私聊同样跳过。
	event.DetailType = "private"
	if IsAddressed(event, "在吗", cfg, true) {
		t.Fatal("peer 机器人的私聊同样不应触发回复")
	}
}

// Test昵称兜底边界 脱标签时同样只认边界，避免把「@好评大师2」剥成「2」。
func Test昵称前缀剥离要求边界(t *testing.T) {
	cfg := &config.Config{BotNickname: "好评大师"}
	if got := stripCQPrefix("@好评大师 #帮助", cfg); got != "#帮助" {
		t.Fatalf("空白边界应剥离昵称，得到 %q", got)
	}
	if got := stripCQPrefix("@好评大师2 #帮助", cfg); got != "@好评大师2 #帮助" {
		t.Fatalf("昵称是更长名字的前缀时不应剥离，得到 %q", got)
	}
}

// Test主动插话只在主号群且跳过机器人 主动插话要求群开启普通聊天且映射到项目
// （super agent 所在 workspace 的群）；peer 机器人的发言不进入主动裁判。
func Test主动插话只在主号群且跳过机器人(t *testing.T) {
	settings := newFakeGroupSettings()
	settings.chat["g1"] = true
	settings.mapped["g1"] = true
	r := &Router{settings: settings}

	if !r.proactiveGroupAllowed("g1") {
		t.Fatal("开启且映射项目的群应允许主动插话")
	}
	if r.proactiveGroupAllowed("g2") {
		t.Fatal("未映射项目的群不应允许主动插话")
	}
	settings.mapped["g3"] = true // 映射了但 chat_enabled=0
	if r.proactiveGroupAllowed("g3") {
		t.Fatal("未开启普通聊天的群不应允许主动插话")
	}

	cfg := &config.Config{ProactiveEnabled: true, PeerRobots: []string{"peer"}}
	unit := AgentUnit{
		Event: onebot.Event{
			Type: "message", DetailType: "group", GroupID: "g1", UserID: "u1",
			Message: []onebot.Segment{onebot.TextSegment("hi")},
		},
		Content: "hi",
	}
	if !r.proactiveEligible(unit, cfg) {
		t.Fatal("普通群友的非 @ 消息应可进入主动裁判")
	}
	peer := unit
	peer.Event.UserID = "peer"
	if r.proactiveEligible(peer, cfg) {
		t.Fatal("peer 机器人的发言不应进入主动裁判")
	}
}
