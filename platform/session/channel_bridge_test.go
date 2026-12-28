package session

import (
	"context"
	"testing"
	"time"

	"good-review-master/internal/testutil"
	platformsecret "good-review-master/platform/secret"
	"good-review-master/state"
)

func TestChannel平台会话参数覆盖与串行领取(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	broker, _ := platformsecret.New("qq-test-key")
	prov := newMockRemoteProvider()
	svc := NewService(Options{
		Store: st, Provider: prov, Bridge: PullQueueBridge{},
		DefaultImage: "alpine:latest", DefaultTTL: 600 * time.Second, Broker: broker,
		SerializePull: true,
	})

	sess, _, err := svc.CreateSession(ctx, "default", "good-review", "qq-w1-g1", CreateSessionOptions{
		ExternalRef: "qq:w1:g1",
		Image:       "custom/harness:latest",
		Entrypoint:  []string{"/usr/local/bin/harness-entrypoint.sh"},
		Metadata:    map[string]any{"channel": "qq", "channel_workspace_id": "w1", "channel_group_id": "g1"},
		ExtraEnvFunc: func(sessionID string) map[string]string {
			return map[string]string{"EXTRA_TOKEN": "tok-" + sessionID, "MCP": "1"}
		},
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	gotSpec := prov.starts[len(prov.starts)-1]
	if gotSpec.Image != "custom/harness:latest" || len(gotSpec.Entrypoint) != 1 {
		t.Fatalf("镜像或入口覆盖未生效：%+v", gotSpec)
	}
	if gotSpec.Env["EXTRA_TOKEN"] != "tok-"+sess.ID || gotSpec.Env["MCP"] != "1" {
		t.Fatalf("ExtraEnvFunc 未合并：%+v", gotSpec.Env)
	}

	tok := svc.IssueInternalToken(sess.ID, time.Hour)
	if sid, ok := svc.SessionIDFromInternalToken(tok); !ok || sid != sess.ID || !svc.VerifyInternalToken(tok, sess.ID) {
		t.Fatal("pst_ 令牌解析或验签失败")
	}
	if _, ok := svc.SessionIDFromInternalToken("pst_bad"); ok {
		t.Fatal("非法令牌不应解析成功")
	}

	for _, p := range []string{"#新建任务 第一个", "#新建任务 第二个"} {
		if _, _, err := svc.CreateRun(ctx, "default", sess.ID, map[string]any{
			"kind": "channel_task", "prompt": p, "channel": "qq", "channel_payload": map[string]any{"text": p},
		}, ""); err != nil {
			t.Fatal(err)
		}
	}

	c1, ok, err := svc.ClaimNextRun(ctx, sess.ID)
	if err != nil || !ok {
		t.Fatalf("第一次领取应成功：%v %v", ok, err)
	}
	if c1.Kind != "channel_task" || c1.Input["channel"] != "qq" || c1.Input["channel_payload"] == nil || c1.Prompt != "#新建任务 第一个" {
		t.Fatalf("ClaimResult 应携带 Kind/Input：%+v", c1)
	}
	if _, ok, err := svc.ClaimNextRun(ctx, sess.ID); err != nil || ok {
		t.Fatalf("首个 Run 未结束时串行模式不应领取第二个：ok=%v err=%v", ok, err)
	}
	if err := svc.HandleBridgeEvent(ctx, BridgeEvent{SessionID: sess.ID, RunID: c1.RunID, Type: "run.completed", Text: "done"}); err != nil {
		t.Fatal(err)
	}
	c2, ok, err := svc.ClaimNextRun(ctx, sess.ID)
	if err != nil || !ok || c2.Prompt != "#新建任务 第二个" {
		t.Fatalf("终态后应领取下一个：%+v ok=%v err=%v", c2, ok, err)
	}
}
