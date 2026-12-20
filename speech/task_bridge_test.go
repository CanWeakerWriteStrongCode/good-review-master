package speech

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"good-review-master/onebot"
)

// Test任务指令子代理挂掉回复 桥接返回 ErrSubAgentDown（DSH 插件不可达/子代理挂掉）时，
// 群里必须看到明确提示，而不是把底层网络错误堆在聊天里。
func Test任务指令子代理挂掉回复(t *testing.T) {
	e := newSwitchTestEnv(t)
	e.router.settings.(*fakeGroupSettings).task[e.groupID] = true
	e.router.SetTaskBridge(func(_ context.Context, _ string, _ onebot.Event, _, command, text string) error {
		if command != KeywordTaskNew || text != "写个计划" {
			t.Fatalf("桥接收到的指令 = (%q, %q)", command, text)
		}
		return fmt.Errorf("%w（dial tcp 127.0.0.1:19300: connectex: connection refused）", ErrSubAgentDown)
	})

	event := gateGroupEvent(e.groupID, "@bot(u1) #新建任务 写个计划")
	if !e.router.RunInternalCommand(context.Background(), event, e.groupID, event.PlainText(), true) {
		t.Fatal("#新建任务 应当命中内部指令")
	}
	want := "子 Agent 已经挂掉了，联系管理员处理。"
	if got := lastSelfReply(t, e); got != want {
		t.Fatalf("回复 = %q，want %q", got, want)
	}
}

// Test任务指令普通错误回复 门控/参数类错误仍按原格式提示，不误报子代理挂掉。
func Test任务指令普通错误回复(t *testing.T) {
	e := newSwitchTestEnv(t)
	e.router.settings.(*fakeGroupSettings).task[e.groupID] = true
	e.router.SetTaskBridge(func(context.Context, string, onebot.Event, string, string, string) error {
		return errors.New("本群还没有关联项目，无法处理任务")
	})

	event := gateGroupEvent(e.groupID, "@bot(u1) #项目查询 这个项目发生了什么")
	if !e.router.RunInternalCommand(context.Background(), event, e.groupID, event.PlainText(), true) {
		t.Fatal("#项目查询 应当命中内部指令")
	}
	want := "任务服务暂不可用：本群还没有关联项目，无法处理任务"
	if got := lastSelfReply(t, e); got != want {
		t.Fatalf("回复 = %q，want %q", got, want)
	}
}
