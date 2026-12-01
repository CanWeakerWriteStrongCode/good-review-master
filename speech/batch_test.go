package speech

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/conversation"
	"good-review-master/onebot"
)

// ---- 批量解析 ----

func TestParseBatchReplies(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		wantIDs  []int64
		wantBody []string
		wantErr  bool
	}{
		{
			name:     "标准列表",
			raw:      `{"replies":[{"id":11,"content":"一"},{"id":12,"content":"二"}]}`,
			wantIDs:  []int64{11, 12},
			wantBody: []string{"一", "二"},
		},
		{
			name:     "代码围栏与散文",
			raw:      "好的：\n```json\n{\"replies\":[{\"id\":13,\"content\":\"三\"}]}\n```",
			wantIDs:  []int64{13},
			wantBody: []string{"三"},
		},
		{
			name:     "顶层数组",
			raw:      `[{"id":14,"content":"四"}]`,
			wantIDs:  []int64{14},
			wantBody: []string{"四"},
		},
		{
			name:     "单条旧形状",
			raw:      `{"content":"旧格式回复"}`,
			wantIDs:  []int64{0},
			wantBody: []string{"旧格式回复"},
		},
		{name: "空列表", raw: `{"replies":[]}`, wantErr: true},
		{name: "非JSON", raw: "不回了", wantErr: true},
		{name: "空输出", raw: "", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseBatchReplies(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("期望解析失败，实际 %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("解析失败：%v", err)
			}
			if len(got) != len(tc.wantIDs) {
				t.Fatalf("条数 = %d，期望 %d：%+v", len(got), len(tc.wantIDs), got)
			}
			for i := range tc.wantIDs {
				if got[i].ID != tc.wantIDs[i] || got[i].Content != tc.wantBody[i] {
					t.Fatalf("第 %d 条 = %+v，期望 id=%d content=%q", i+1, got[i], tc.wantIDs[i], tc.wantBody[i])
				}
			}
		})
	}
}

// ---- 裁判归属校验 ----

func TestReconcileFocus归属校验(t *testing.T) {
	candidates := []judgeCandidate{{ID: 1, Addressed: true}, {ID: 2}}
	verdict := judgeVerdict{Focus: []FocusItem{
		{ID: 1, Reason: ""},       // 被点名但没给理由：补默认理由
		{ID: 1, Reason: "重复"},     // 重复 id 丢掉
		{ID: 3, Reason: "编造的 id"}, // 未知 id 丢掉
		{ID: 2, LongForm: true, Reason: "值得接"},
	}}
	got := reconcileFocus(verdict, candidates)
	if len(got.Focus) != 2 {
		t.Fatalf("focus 条数 = %d，期望 2：%+v", len(got.Focus), got.Focus)
	}
	if got.Focus[0].ID != 1 || got.Focus[0].Reason != "被点名" {
		t.Fatalf("被点名的理由应补成默认值：%+v", got.Focus[0])
	}
	if got.Focus[1].ID != 2 || !got.Focus[1].LongForm {
		t.Fatalf("主动目标的 long_form 应保留：%+v", got.Focus[1])
	}
}

func TestReconcileFocus强制补回被点名(t *testing.T) {
	candidates := []judgeCandidate{{ID: 7, Addressed: true}, {ID: 8}}
	got := reconcileFocus(judgeVerdict{Focus: []FocusItem{{ID: 8, Reason: "主动"}}}, candidates)
	if len(got.Focus) != 2 {
		t.Fatalf("被点名目标必须补回：%+v", got.Focus)
	}
	if got.Focus[1].ID != 7 || got.Focus[1].LongForm {
		t.Fatalf("补回的目标 id=7 且 long_form=false：%+v", got.Focus[1])
	}
}

// ---- 已回复目标过滤 ----

func TestRepliedTargets窗口识别(t *testing.T) {
	instance, _ := newProactiveTestRouter(t, proactiveTestConfig())
	window := []conversation.Message{
		{MessageID: "m1", UserID: "u1", Content: "原始问题"},
		{MessageID: "bot-1", UserID: "bot-openid", Content: "机器人回过", ReplyToID: "m1"},
		// 用户引用别人不算"机器人回过"。
		{MessageID: "m2", UserID: "u2", Content: "引用回复", ReplyToID: "other"},
	}
	units := []AgentUnit{
		{MessageID: "m1"},
		{MessageID: "m2"},
	}
	got := instance.repliedTargets(window, units, "g1")
	if !got["m1"] {
		t.Fatal("bot 出站消息指向的 m1 应被判为已回复")
	}
	if got["m2"] {
		t.Fatal("用户引用消息不应算机器人已回复")
	}
}

func TestRepliedTargets按库兜底(t *testing.T) {
	instance, _ := newProactiveTestRouter(t, proactiveTestConfig())
	var asked []string
	instance.SetRepliedLookup(func(groupID string, ids []string, botID string) map[string]bool {
		asked = ids
		return map[string]bool{"m4": true}
	})
	units := []AgentUnit{{MessageID: "m3"}, {MessageID: "m4"}}
	got := instance.repliedTargets(nil, units, "g1")
	if !got["m4"] {
		t.Fatalf("库兜底命中的目标应被过滤：%+v", got)
	}
	if len(asked) != 2 {
		t.Fatalf("应把未命中的候选 id 交给库查询，实际 %v", asked)
	}
}

// ---- 批量主链路 ----

func batchMessages(specs ...[2]string) []conversation.Message {
	msgs := make([]conversation.Message, 0, len(specs))
	for i, spec := range specs {
		msgs = append(msgs, conversation.Message{
			MessageID: spec[0], GroupID: "g1", UserID: "u1", Nickname: "张三",
			Content: spec[1], RowID: int64(101 + i),
		})
	}
	return msgs
}

func batchUnits(msgs []conversation.Message, addressed ...bool) []AgentUnit {
	units := make([]AgentUnit, 0, len(msgs))
	for i, msg := range msgs {
		isAddressed := true
		if i < len(addressed) {
			isAddressed = addressed[i]
		}
		units = append(units, AgentUnit{
			Event:     proactiveEvent("u1", msg.MessageID, msg.Content),
			Content:   msg.Content,
			MessageID: msg.MessageID,
			RowID:     msg.RowID,
			Addressed: isAddressed,
			Snapshot:  msgs[:i+1],
		})
	}
	return units
}

func botReplies(instance *Router, cfg *config.Config) []conversation.Message {
	var out []conversation.Message
	for _, msg := range instance.cacheStore().GetGroupCache("g1", cfg.MaxCacheMsg).GetAll() {
		if strings.HasPrefix(msg.MessageID, "bot-") {
			out = append(out, msg)
		}
	}
	return out
}

// TestRewriteReplies批量缺id回退原文：一次排版里某个 id 缺失时，只有该目标回退原文，
// 其它目标正常使用排版结果。
func TestRewriteReplies批量缺id回退原文(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.LLMConfig.ReplyMaxSentences = 5
	cfg.LLMConfig.ReplyRewriteMinRunes = 0
	instance, fake := newProactiveTestRouter(t, cfg)
	fake.SetStructuredReply(`{"replies":[{"id":11,"sentences":["一","二"]}]}`)

	out := instance.rewriteReplies(context.Background(), cfg,
		[]ReplyItem{{ID: 11, Content: "草稿一"}, {ID: 12, Content: "草稿二"}}, "聊天记录", "bot", "bot-id")
	if len(out[11]) != 2 || out[11][0] != "一" || out[11][1] != "二" {
		t.Fatalf("id=11 应使用排版结果：%+v", out[11])
	}
	if len(out[12]) != 1 || out[12][0] != "草稿二" {
		t.Fatalf("id=12 缺结果时应回退原文：%+v", out[12])
	}
}

// TestDeliverBatch按目标引用与限流计数：每个目标各自引用自己的入站消息、
// 各自最多 5 条；整批结束后直答只清一次连续计数、主动只加一次。
func TestDeliverBatch按目标引用与限流计数(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ReplySendInterval = time.Millisecond
	instance, _ := newProactiveTestRouter(t, cfg)

	batch := &BatchReply{ChatID: "g1", Parts: []BatchReplyPart{
		{Event: proactiveEvent("u1", "m1", "直答"),
			Sentences: []string{"一", "二", "三", "四", "五", "六", "七"}},
		{Event: proactiveEvent("u1", "m2", "接话"), Proactive: true,
			Sentences: []string{"甲", "乙", "丙"}},
	}}
	if err := instance.DeliverBatch(context.Background(), "g1", batch); err != nil {
		t.Fatalf("交付失败：%v", err)
	}
	countByTarget := func() map[string]int {
		out := map[string]int{}
		for _, msg := range botReplies(instance, cfg) {
			out[msg.ReplyToID]++
		}
		return out
	}
	counts := countByTarget()
	if counts["m1"] != maxReplyMessages {
		t.Fatalf("单个目标最多 %d 条，实际 m1=%d", maxReplyMessages, counts["m1"])
	}
	if counts["m2"] != 3 {
		t.Fatalf("m2 应发 3 条，实际 %d", counts["m2"])
	}

	instance.proactive.mu.Lock()
	streak := instance.proactive.group("g1").streak
	instance.proactive.mu.Unlock()
	if streak != 1 {
		t.Fatalf("整批计数应为 1（直答清零 + 主动加 1），实际 %d", streak)
	}

	// 幂等：同一批再交一次，台账全部命中，不重复发送。
	if err := instance.DeliverBatch(context.Background(), "g1", batch); err != nil {
		t.Fatalf("二次交付失败：%v", err)
	}
	again := countByTarget()
	if again["m1"] != counts["m1"] || again["m2"] != counts["m2"] {
		t.Fatalf("重试不应重复发送：第一次 %+v，第二次 %+v", counts, again)
	}
}

// TestDeliverBatch纯主动批只加一次连续计数：一批里回几条主动消息，
// 连发上限按批算，而不是按条算。
func TestDeliverBatch纯主动批只加一次连续计数(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ReplySendInterval = time.Millisecond
	instance, _ := newProactiveTestRouter(t, cfg)

	batch := &BatchReply{ChatID: "g1", Parts: []BatchReplyPart{
		{Event: proactiveEvent("u1", "m1", "接话一"), Proactive: true, Sentences: []string{"一"}},
		{Event: proactiveEvent("u1", "m2", "接话二"), Proactive: true, Sentences: []string{"二"}},
	}}
	if err := instance.DeliverBatch(context.Background(), "g1", batch); err != nil {
		t.Fatalf("交付失败：%v", err)
	}
	instance.proactive.mu.Lock()
	streak := instance.proactive.group("g1").streak
	instance.proactive.mu.Unlock()
	if streak != 1 {
		t.Fatalf("纯主动批连续计数应只加 1，实际 %d", streak)
	}
}

// TestDeliverBatch纯直答批清零连续计数：被点名回复后，主动接话重新计数。
func TestDeliverBatch纯直答批清零连续计数(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ReplySendInterval = time.Millisecond
	instance, _ := newProactiveTestRouter(t, cfg)
	instance.proactive.recordReply("g1", time.Now())

	batch := &BatchReply{ChatID: "g1", Parts: []BatchReplyPart{
		{Event: proactiveEvent("u1", "m1", "直答"), Sentences: []string{"一"}},
	}}
	if err := instance.DeliverBatch(context.Background(), "g1", batch); err != nil {
		t.Fatalf("交付失败：%v", err)
	}
	instance.proactive.mu.Lock()
	streak := instance.proactive.group("g1").streak
	instance.proactive.mu.Unlock()
	if streak != 0 {
		t.Fatalf("直答后连续计数应清零，实际 %d", streak)
	}
}

// TestRunAgentBatch一次裁判一次生成多次交付：三条被点名消息进同一轮，
// 裁判/生成各只调一次，交付按各自触发的消息引用回复。
func TestRunAgentBatch一次裁判一次生成多次交付(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ProactiveEnabled = false
	cfg.LLMConfig.ReplyMaxSentences = 0 // 关闭排版，只验证批量生成链路
	instance, fake := newProactiveTestRouter(t, cfg)

	msgs := batchMessages(
		[2]string{"m1", "第一条"},
		[2]string{"m2", "第二条"},
		[2]string{"m3", "第三条"},
	)
	seedMessages(instance, cfg, msgs...)
	fake.SetJSONReply(`{"judgements":[{"id":101,"reply":true,"long_form":false,"reason":"a"},{"id":102,"reply":true,"long_form":false,"reason":"b"},{"id":103,"reply":true,"long_form":true,"reason":"c"}]}`)
	fake.SetStructuredReply(`{"replies":[{"id":101,"content":"回复一"},{"id":102,"content":"回复二"},{"id":103,"content":"回复三"}]}`)

	instance.RunAgentBatch(context.Background(), "g1", batchUnits(msgs))

	if got := len(fake.JSONCalls()); got != 1 {
		t.Fatalf("裁判调用 = %d，期望 1", got)
	}
	judgeUser := fake.JSONCalls()[0].Messages[len(fake.JSONCalls()[0].Messages)-1].Content
	for _, id := range []string{"message_id=101", "message_id=102", "message_id=103"} {
		if !strings.Contains(judgeUser, id) {
			t.Fatalf("裁判候选缺少 %s：%s", id, judgeUser)
		}
	}
	structured := fake.StructuredCalls()
	if len(structured) != 1 {
		t.Fatalf("生成调用 = %d，期望 1", len(structured))
	}
	genUser := structured[0].Messages[len(structured[0].Messages)-1].Content
	for _, id := range []string{"id=101", "id=102", "id=103"} {
		if !strings.Contains(genUser, id) {
			t.Fatalf("生成候选缺少 %s：%s", id, genUser)
		}
	}

	replies := botReplies(instance, cfg)
	if len(replies) != 3 {
		t.Fatalf("出站回复 = %d，期望 3：%+v", len(replies), replies)
	}
	byTarget := map[string]string{}
	for _, msg := range replies {
		byTarget[msg.ReplyToID] = msg.Content
	}
	if byTarget["m1"] != "回复一" || byTarget["m2"] != "回复二" || byTarget["m3"] != "回复三" {
		t.Fatalf("每条回复应引用自己的入站消息：%+v", byTarget)
	}
}

// TestRunAgentBatch使用入库时带下来的身份 sync 已经把机器人昵称/短号解析进 AgentUnit 时，
// 裁判、生成、排版都直接用它，不再查 members/workspace_profile（这里 Router 没注入查询函数）。
func TestRunAgentBatch使用入库时带下来的身份(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ProactiveEnabled = false
	cfg.LLMConfig.ReplyMaxSentences = 2
	cfg.LLMConfig.ReplyRewriteMinRunes = 0
	instance, fake := newProactiveTestRouter(t, cfg)

	msgs := batchMessages([2]string{"m1", "帮我查一下"})
	seedMessages(instance, cfg, msgs...)
	units := batchUnits(msgs)
	for i := range units {
		units[i].BotName = "带下来的昵称"
		units[i].BotShortID = "u42"
	}
	fake.SetJSONReply(`{"judgements":[{"id":101,"reply":true,"long_form":false,"reason":"点名"}]}`)
	fake.SetStructuredScript(
		`{"replies":[{"id":101,"content":"草稿一句。"}]}`,
		`{"replies":[{"id":101,"sentences":["草稿一句。"]}]}`,
	)

	instance.RunAgentBatch(context.Background(), "g1", units)

	const identity = "【机器人】昵称：带下来的昵称，ID：u42"
	judgeUser := fake.JSONCalls()[0].Messages[len(fake.JSONCalls()[0].Messages)-1].Content
	if !strings.Contains(judgeUser, identity) {
		t.Fatalf("裁判应使用带下来的身份：%s", judgeUser)
	}
	structured := fake.StructuredCalls()
	if len(structured) != 2 {
		t.Fatalf("生成/排版调用 = %d，期望 2", len(structured))
	}
	genSystem := structured[0].Messages[0].Content
	if !strings.Contains(genSystem, "你的昵称是【带下来的昵称】，用户ID是【u42】") {
		t.Fatalf("生成 system 应使用带下来的身份：%s", genSystem)
	}
	formatUser := structured[1].Messages[len(structured[1].Messages)-1].Content
	if !strings.Contains(formatUser, identity) {
		t.Fatalf("排版应使用带下来的身份：%s", formatUser)
	}
}

// TestRunAgentBatch聊天记录短号只查一次 裁判和生成共用同一份窗口，短号映射
// 也不该各查一遍：一次批量里 memberShortIDs 只被调用一次。
func TestRunAgentBatch聊天记录短号只查一次(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ProactiveEnabled = false
	cfg.LLMConfig.ReplyMaxSentences = 0
	instance, fake := newProactiveTestRouter(t, cfg)

	calls := 0
	instance.SetMemberShortIDs(func(_ string, userIDs []string) map[string]string {
		calls++
		out := make(map[string]string, len(userIDs))
		for _, id := range userIDs {
			out[id] = "u9"
		}
		return out
	})

	msgs := batchMessages(
		[2]string{"m1", "第一条"},
		[2]string{"m2", "第二条"},
	)
	seedMessages(instance, cfg, msgs...)
	units := batchUnits(msgs)
	for i := range units {
		units[i].BotName = "小助理"
		units[i].BotShortID = "u1"
	}
	fake.SetJSONReply(`{"judgements":[{"id":101,"reply":true,"long_form":false,"reason":"a"}]}`)
	fake.SetStructuredReply(`{"replies":[{"id":101,"content":"回复一"}]}`)

	instance.RunAgentBatch(context.Background(), "g1", units)

	if calls != 1 {
		t.Fatalf("短号映射应每批只查一次，实际 %d 次", calls)
	}
}

// TestRunAgentBatch已有回复不再次进裁判：窗口里能看到机器人回过的消息时，
// 候选列表把它剔掉，但聊天记录仍然保留给裁判和生成看。
func TestRunAgentBatch已有回复不再次进裁判(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ProactiveEnabled = false
	cfg.LLMConfig.ReplyMaxSentences = 0
	instance, fake := newProactiveTestRouter(t, cfg)

	msgs := batchMessages(
		[2]string{"m1", "已经回复过"},
		[2]string{"m2", "新问题"},
	)
	window := []conversation.Message{
		msgs[0],
		// 模拟上一轮已经回了 m1：机器人的出站消息通过 ReplyToID 指向它。
		{MessageID: "bot-1", GroupID: "g1", UserID: "bot-openid", Content: "回过了", ReplyToID: "m1"},
		msgs[1],
	}
	seedMessages(instance, cfg, window...)
	fake.SetJSONReply(`{"focus":[{"id":102,"long_form":false,"reason":"新问题"}]}`)
	fake.SetStructuredReply(`{"replies":[{"id":102,"content":"只回新的"}]}`)

	units := batchUnits(msgs)
	units[0].Snapshot = window[:2]
	units[1].Snapshot = window
	instance.RunAgentBatch(context.Background(), "g1", units)

	calls := fake.JSONCalls()
	if len(calls) != 1 {
		t.Fatalf("裁判调用 = %d，期望 1", len(calls))
	}
	judgeUser := calls[0].Messages[len(calls[0].Messages)-1].Content
	if strings.Contains(judgeUser, "message_id=101") {
		t.Fatalf("已回复的 m1 不应进入候选：%s", judgeUser)
	}
	if !strings.Contains(judgeUser, "message_id=102") {
		t.Fatalf("新消息 m2 应进入候选：%s", judgeUser)
	}
	replies := botReplies(instance, cfg)
	var toM1, toM2 int
	for _, msg := range replies {
		// 窗口里预置的 bot-1 是上一轮的回复（Time=0），这里只数本轮新发出的。
		if msg.Time == 0 {
			continue
		}
		switch msg.ReplyToID {
		case "m1":
			toM1++
		case "m2":
			toM2++
		}
	}
	if toM1 != 0 || toM2 != 1 {
		t.Fatalf("只应回复新消息：m1=%d m2=%d (%+v)", toM1, toM2, replies)
	}
}

// TestRunAgentBatch主动目标受连续发言预算限制：已经连发 4 次、上限 5 时，
// 进裁判的主动候选只保留最新一条；裁判多选的其它 id 也不会被回复。
func TestRunAgentBatch主动目标受连续发言预算限制(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ProactiveMaxStreak = 5
	cfg.ProactiveCooldown = 0
	cfg.ProactiveJudgeEvery = 0
	cfg.LLMConfig.ReplyMaxSentences = 0
	instance, fake := newProactiveTestRouter(t, cfg)

	msgs := batchMessages(
		[2]string{"m1", "闲聊一"},
		[2]string{"m2", "闲聊二"},
		[2]string{"m3", "闲聊三"},
	)
	for i := 0; i < 4; i++ {
		instance.proactive.recordReply("g1", time.Now())
	}
	seedMessages(instance, cfg, msgs...)
	fake.SetJSONReply(`{"judgements":[{"id":101,"reply":true,"long_form":false,"reason":"a"},{"id":102,"reply":true,"long_form":false,"reason":"b"},{"id":103,"reply":true,"long_form":false,"reason":"c"}]}`)
	fake.SetStructuredReply(`{"replies":[{"id":103,"content":"只接最新"}]}`)

	instance.RunAgentBatch(context.Background(), "g1", batchUnits(msgs, false, false, false))

	calls := fake.JSONCalls()
	if len(calls) != 1 {
		t.Fatalf("裁判调用 = %d，期望 1", len(calls))
	}
	judgeUser := calls[0].Messages[len(calls[0].Messages)-1].Content
	if strings.Contains(judgeUser, "message_id=101") || strings.Contains(judgeUser, "message_id=102") {
		t.Fatalf("预算只剩 1 条时只该送最新候选：%s", judgeUser)
	}
	if !strings.Contains(judgeUser, "message_id=103") {
		t.Fatalf("最新候选应进入裁判：%s", judgeUser)
	}
	replies := botReplies(instance, cfg)
	if len(replies) != 1 || replies[0].ReplyToID != "m3" {
		t.Fatalf("只应主动回复最新一条：%+v", replies)
	}
}

// TestBatchGeneration跳过排版的目标：long_form 目标原样交付，
// 普通目标走批量排版；排版请求里不应出现 long_form 的 id。
func TestBatchGeneration跳过排版的目标(t *testing.T) {
	cfg := proactiveTestConfig()
	cfg.ProactiveEnabled = false
	cfg.LLMConfig.ReplyMaxSentences = 2
	cfg.LLMConfig.ReplyRewriteMinRunes = 0
	instance, fake := newProactiveTestRouter(t, cfg)

	msgs := batchMessages(
		[2]string{"m1", "解释一下原理"},
		[2]string{"m2", "随便聊两句"},
	)
	seedMessages(instance, cfg, msgs...)
	fake.SetJSONReply(`{"judgements":[{"id":101,"reply":true,"long_form":true,"reason":"知识型"},{"id":102,"reply":true,"long_form":false,"reason":"闲聊"}]}`)
	fake.SetStructuredScript(
		`{"replies":[{"id":101,"content":"长篇原始答案"},{"id":102,"content":"普通答案"}]}`,
		`{"replies":[{"id":102,"sentences":["短一","短二"]}]}`,
	)

	instance.RunAgentBatch(context.Background(), "g1", batchUnits(msgs))

	structured := fake.StructuredCalls()
	if len(structured) != 2 {
		t.Fatalf("结构化调用 = %d，期望 2（生成 + 排版）", len(structured))
	}
	formatUser := structured[1].Messages[len(structured[1].Messages)-1].Content
	if strings.Contains(formatUser, "id=101") {
		t.Fatalf("long_form 目标不应送排版：%s", formatUser)
	}
	if !strings.Contains(formatUser, "id=102") {
		t.Fatalf("普通目标应送排版：%s", formatUser)
	}

	got := map[string][]string{}
	for _, msg := range botReplies(instance, cfg) {
		got[msg.ReplyToID] = append(got[msg.ReplyToID], msg.Content)
	}
	if len(got["m1"]) != 1 || got["m1"][0] != "长篇原始答案" {
		t.Fatalf("long_form 目标应原文一条发出：%+v", got["m1"])
	}
	// 默认 ReplySendInterval=0 时同一目标的多句合并成一条消息、按行分隔。
	if len(got["m2"]) != 1 || got["m2"][0] != "短一\n短二" {
		t.Fatalf("普通目标应按排版短句发出：%+v", got["m2"])
	}
}

// TestRunAgentBatch图片标明归属并复用给生成：裁判看到"第几张属于哪条消息"，
// 生成复用同一份像素（不再重新下载），user 消息里同样有归属说明。
func TestRunAgentBatch图片标明归属并复用给生成(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "a.png")
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := proactiveTestConfig()
	cfg.ProactiveEnabled = false
	cfg.LLMConfig.ReplyMaxSentences = 0
	cfg.LLMConfig.ImageMax = 1
	cfg.LLMConfig.ImageLocalDirs = []string{dir}
	cfg.ProactiveJudgeImages = 1
	instance, fake := newProactiveTestRouter(t, cfg)

	msgs := batchMessages(
		[2]string{"m1", "[图片]"},
		[2]string{"m2", "看图说话"},
	)
	seedMessages(instance, cfg, msgs...)
	units := batchUnits(msgs)
	units[0].Event = proactiveEvent("u1", "m1", "[图片]", onebot.ImageSegment(imgPath))
	fake.SetJSONReply(`{"judgements":[{"id":101,"reply":true,"long_form":false,"reason":"有图"},{"id":102,"reply":true,"long_form":false,"reason":"有图"}]}`)
	fake.SetStructuredReply(`{"replies":[{"id":101,"content":"图一"},{"id":102,"content":"图二"}]}`)

	instance.RunAgentBatch(context.Background(), "g1", units)

	judgeUser := fake.JSONCalls()[0].Messages[len(fake.JSONCalls()[0].Messages)-1].Content
	if !strings.Contains(judgeUser, "第1张属于 message_id=101") {
		t.Fatalf("裁判消息应标注图片归属：%s", judgeUser)
	}
	gen := fake.StructuredCalls()[0].Messages[len(fake.StructuredCalls()[0].Messages)-1]
	if len(gen.ImageDataURLs) != 1 {
		t.Fatalf("生成应复用裁判下载的图片，实际 %d 张", len(gen.ImageDataURLs))
	}
	if !strings.Contains(gen.Content, "第1张属于 id=101") {
		t.Fatalf("生成消息应标注图片归属：%s", gen.Content)
	}
}
