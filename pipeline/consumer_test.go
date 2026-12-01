package pipeline

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"good-review-master/telemetry"
)

func nodeConfig(batch, concurrency, retries int) func() ConsumerConfig {
	return func() ConsumerConfig {
		return ConsumerConfig{Batch: batch, Concurrency: concurrency, Retries: retries}
	}
}

func TestConsumer同会话串行与跨会话并行(t *testing.T) {
	buf := NewMemoryBuffer(100, 100)
	var mu sync.Mutex
	order := map[string][]string{}
	var active, maxActive atomic.Int32
	consumer := NewConsumer(ConsumerOptions{
		Name:   "test",
		Buffer: buf,
		Config: nodeConfig(4, 2, 0),
		Handler: func(ctx context.Context, key string, items []Item) []FailedItem {
			now := active.Add(1)
			for {
				old := maxActive.Load()
				if now <= old || maxActive.CompareAndSwap(old, now) {
					break
				}
			}
			defer active.Add(-1)
			mu.Lock()
			for _, item := range items {
				order[key] = append(order[key], item.ID)
			}
			mu.Unlock()
			time.Sleep(10 * time.Millisecond)
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Run(ctx)

	for _, key := range []string{"a", "b"} {
		for i := 0; i < 4; i++ {
			item := mustItem(t, NodeSync, key, key+string(rune('0'+i)), struct{}{})
			if err := buf.Put(ctx, item); err != nil {
				t.Fatal(err)
			}
			consumer.Submit(key)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		done := len(order["a"]) == 4 && len(order["b"]) == 4
		mu.Unlock()
		if done {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order["a"]) != 4 || len(order["b"]) != 4 {
		t.Fatalf("处理数量不对：%+v", order)
	}
	for _, key := range []string{"a", "b"} {
		for i, id := range order[key] {
			want := "sync|" + key + "|" + key + string(rune('0'+i))
			if id != want {
				t.Fatalf("%s 顺序错误：%v", key, order[key])
			}
		}
	}
	if maxActive.Load() > 2 {
		t.Fatalf("全局并发超限：%d", maxActive.Load())
	}
}

func TestConsumer批量取数与重试死信(t *testing.T) {
	buf := NewMemoryBuffer(100, 100)
	var attempts atomic.Int32
	var dead []string
	consumer := NewConsumer(ConsumerOptions{
		Name:   "test",
		Buffer: buf,
		Config: nodeConfig(3, 1, 1),
		Handler: func(ctx context.Context, key string, items []Item) []FailedItem {
			var failed []FailedItem
			for _, item := range items {
				if item.ID == "sync|k|bad" {
					attempts.Add(1)
					failed = append(failed, FailedItem{Item: item, Err: errors.New("boom")})
				}
			}
			return failed
		},
		OnDeadLetter: func(item Item, err error) { dead = append(dead, item.ID) },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Run(ctx)

	for _, id := range []string{"good1", "good2", "bad"} {
		item := mustItem(t, NodeSync, "k", id, struct{}{})
		if err := buf.Put(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	consumer.Submit("k")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(dead) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	// 初次 + 1 次重试 = 2 次，然后进死信。
	if attempts.Load() != 2 {
		t.Fatalf("重试次数 = %d, want 2", attempts.Load())
	}
	if len(dead) != 1 || dead[0] != "sync|k|bad" {
		t.Fatalf("死信 = %v", dead)
	}
	if buf.Len("k") != 0 {
		t.Fatalf("失败项应已出队，剩余 %d", buf.Len("k"))
	}
}

// 名额只有 1 个时，已经闲下来的会话不该继续占着名额：
// 否则 b、c 要等 a 的数据到了才轮得到。
func TestConsumer空闲会话不占名额(t *testing.T) {
	buf := NewMemoryBuffer(10, 100)
	handled := make(chan string, 10)
	consumer := NewConsumer(ConsumerOptions{
		Name:   "test",
		Buffer: buf,
		Config: nodeConfig(1, 1, 0),
		Handler: func(ctx context.Context, key string, items []Item) []FailedItem {
			for _, item := range items {
				handled <- item.ID
			}
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Run(ctx)

	put := func(key, id string) {
		item := mustItem(t, NodeSync, key, id, struct{}{})
		if err := buf.Put(ctx, item); err != nil {
			t.Fatal(err)
		}
		consumer.Submit(key)
	}

	// a 先干完活然后闲着，此时它不该占着唯一的名额。
	put("a", "a1")
	select {
	case id := <-handled:
		if id != "sync|a|a1" {
			t.Fatalf("处理了 %q", id)
		}
	case <-time.After(time.Second):
		t.Fatal("a 未被处理")
	}

	put("b", "b1")
	put("c", "c1")
	got := map[string]bool{}
	deadline := time.Now().Add(2 * time.Second)
	for len(got) < 2 && time.Now().Before(deadline) {
		select {
		case id := <-handled:
			got[id] = true
		case <-time.After(5 * time.Millisecond):
		}
	}
	if !got["sync|b|b1"] || !got["sync|c|c1"] {
		t.Fatalf("空闲会话占住了名额，b/c 没被处理：%v", got)
	}
}

// 并发数只在 Run 时读一次：运行中改配置不动池子，重启才生效。
// 这条同时钉住「Run 之前 Submit 拉不起协程」——那正是无 ctx 协程的来源。
func TestConsumer并发数只在启动时定下来(t *testing.T) {
	buf := NewMemoryBuffer(10, 100)
	var limit atomic.Int32
	limit.Store(1)
	consumer := NewConsumer(ConsumerOptions{
		Name:   "test",
		Buffer: buf,
		Config: func() ConsumerConfig {
			return ConsumerConfig{Batch: 1, Concurrency: int(limit.Load())}
		},
		Handler: func(context.Context, string, []Item) []FailedItem { return nil },
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Run 之前投一条：只登记就绪队列，不拉起任何协程。
	if err := buf.Put(ctx, mustItem(t, NodeSync, "k", "0", struct{}{})); err != nil {
		t.Fatal(err)
	}
	consumer.Submit("k")
	if got := consumer.Workers(); got != 0 {
		t.Fatalf("Run 之前不该有协程，实际 %d", got)
	}

	consumer.Run(ctx)
	if got := consumer.Workers(); got != 1 {
		t.Fatalf("初始协程数 = %d，want 1", got)
	}

	// Run 之前投的那条不能被漏掉：Signal 在没人等的时候是空操作，
	// 但就绪队列是持久状态，协程起来后会先扫一遍。
	deadline := time.Now().Add(time.Second)
	for buf.Len("k") > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if buf.Len("k") != 0 {
		t.Fatalf("Run 之前投递的那条没被处理，剩余 %d", buf.Len("k"))
	}

	// 运行中调大：池子不动，不会凭空多出协程。
	limit.Store(4)
	if err := buf.Put(ctx, mustItem(t, NodeSync, "k", "1", struct{}{})); err != nil {
		t.Fatal(err)
	}
	consumer.Submit("k")
	if got := consumer.Workers(); got != 1 {
		t.Fatalf("运行中改并发数不该生效，实际协程数 %d，want 1", got)
	}
	time.Sleep(20 * time.Millisecond)
	if got := consumer.Workers(); got != 1 {
		t.Fatalf("运行中改并发数不该生效，20ms 后协程数 %d，want 1", got)
	}
}

// 指标要真的跟着状态走：池子大小、排队会话数、正在处理的会话数、耗时直方图。
// 标签写错不会报错，只会多一条永远为 0 的时间线，所以这里把名字固定死。
func TestConsumer指标跟着状态走(t *testing.T) {
	const nodeName = "metricstest"
	buf := NewMemoryBuffer(10, 10)
	handled := make(chan struct{}, 1)
	consumer := NewConsumer(ConsumerOptions{
		Name:   nodeName,
		Buffer: buf,
		Config: nodeConfig(1, 2, 0),
		Handler: func(context.Context, string, []Item) []FailedItem {
			handled <- struct{}{}
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Run(ctx)

	gauge := func(g *prometheus.GaugeVec) float64 {
		return testutil.ToFloat64(g.WithLabelValues(nodeName))
	}
	if got := gauge(telemetry.PipelineNodeWorkers); got != 2 {
		t.Fatalf("workers = %v, want 2", got)
	}

	if err := buf.Put(ctx, mustItem(t, NodeSync, "k", "1", struct{}{})); err != nil {
		t.Fatal(err)
	}
	consumer.Submit("k")
	select {
	case <-handled:
	case <-time.After(time.Second):
		t.Fatal("消息未被处理")
	}

	// 交还之后：正在处理、排队、积压都应该归零。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if gauge(telemetry.PipelineNodeActive) == 0 &&
			gauge(telemetry.PipelineNodeReady) == 0 &&
			gauge(telemetry.PipelineNodeBacklog) == 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := gauge(telemetry.PipelineNodeActive); got != 0 {
		t.Fatalf("active = %v, want 0", got)
	}
	if got := gauge(telemetry.PipelineNodeReady); got != 0 {
		t.Fatalf("ready = %v, want 0", got)
	}
	if got := gauge(telemetry.PipelineNodeBacklog); got != 0 {
		t.Fatalf("backlog = %v, want 0", got)
	}
	if n := testutil.CollectAndCount(telemetry.PipelineNodeBatchDurationSeconds); n == 0 {
		t.Fatal("批次耗时直方图没有记录")
	}
}

// 池里有多个协程，但同一个会话同时只能有一个在处理。
func TestConsumer同一会话不并发(t *testing.T) {
	buf := NewMemoryBuffer(100, 100)
	var running, overlapped atomic.Int32
	consumer := NewConsumer(ConsumerOptions{
		Name:   "test",
		Buffer: buf,
		Config: nodeConfig(1, 3, 0),
		Handler: func(ctx context.Context, key string, items []Item) []FailedItem {
			if running.Add(1) > 1 {
				overlapped.Store(1)
			}
			time.Sleep(3 * time.Millisecond)
			running.Add(-1)
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Run(ctx)

	for i := 0; i < 20; i++ {
		item := mustItem(t, NodeSync, "same", string(rune('a'+i)), struct{}{})
		if err := buf.Put(ctx, item); err != nil {
			t.Fatal(err)
		}
		consumer.Submit("same")
	}

	deadline := time.Now().Add(2 * time.Second)
	for buf.Len("same") > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if buf.Len("same") != 0 {
		t.Fatalf("积压未处理完，剩余 %d", buf.Len("same"))
	}
	if overlapped.Load() == 1 {
		t.Fatal("同一个会话被两个协程同时处理")
	}
}

// opaqueBuffer 只实现 Buffer、不实现 Peeker：模拟“看不见队列”的传输（MQ 的推送模型）。
type opaqueBuffer struct{}

func (opaqueBuffer) Put(context.Context, Item) error                   { return nil }
func (opaqueBuffer) Take(context.Context, string, int) ([]Item, error) { return nil, nil }
func (opaqueBuffer) Ack(context.Context, []Item) error                 { return nil }
func (opaqueBuffer) Close() error                                      { return nil }
func (opaqueBuffer) Total() int                                        { return 0 }

// Test看不见队列的缓冲不能直接套Consumer 把“为什么不能套”钉在测试里：
// Consumer 靠 Peeker 发现“处理完还有没有剩下的”，少了它消息会滞留在队列里。
// 与其静默少处理，不如构造期就报出来。
func Test看不见队列的缓冲不能直接套Consumer(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("Buffer 不实现 Peeker 时 NewConsumer 应当 panic")
		}
	}()
	NewConsumer(ConsumerOptions{Name: "opaque", Buffer: opaqueBuffer{}})
}

// 队列不足一批时，首条到达后要等 Linger 再取，给同一会话的后续消息一个攒批窗口。
func TestConsumer不足一批时先等Linger(t *testing.T) {
	buf := NewMemoryBuffer(10, 10)
	got := make(chan int, 1)
	consumer := NewConsumer(ConsumerOptions{
		Name:   "test",
		Buffer: buf,
		Config: func() ConsumerConfig {
			return ConsumerConfig{Batch: 3, Linger: 200 * time.Millisecond, Concurrency: 1}
		},
		Handler: func(ctx context.Context, key string, items []Item) []FailedItem {
			got <- len(items)
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Run(ctx)

	start := time.Now()
	if err := buf.Put(ctx, mustItem(t, NodeSync, "k", "one", struct{}{})); err != nil {
		t.Fatal(err)
	}
	consumer.Submit("k")

	select {
	case n := <-got:
		if n != 1 {
			t.Fatalf("本批条数 = %d，期望 1", n)
		}
		if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
			t.Fatalf("不足一批时应等 Linger，实际只用了 %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 handler 超时")
	}
}

// 队列里已经够一批时不等 Linger：积压是上一轮处理期间攒下的，再等只是白拖延迟。
func TestConsumer满批不等Linger(t *testing.T) {
	buf := NewMemoryBuffer(10, 10)
	got := make(chan int, 1)
	consumer := NewConsumer(ConsumerOptions{
		Name:   "test",
		Buffer: buf,
		Config: func() ConsumerConfig {
			return ConsumerConfig{Batch: 3, Linger: 500 * time.Millisecond, Concurrency: 1}
		},
		Handler: func(ctx context.Context, key string, items []Item) []FailedItem {
			got <- len(items)
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Run(ctx)

	for _, id := range []string{"a", "b", "c"} {
		if err := buf.Put(ctx, mustItem(t, NodeSync, "k", id, struct{}{})); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	consumer.Submit("k")

	select {
	case n := <-got:
		if n != 3 {
			t.Fatalf("本批条数 = %d，期望 3", n)
		}
		if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
			t.Fatalf("满批不应等 Linger，实际用了 %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 handler 超时")
	}
}

// Linger 等待期间新到的同会话消息会被补进本批。
func TestConsumerLinger期间补足一批(t *testing.T) {
	buf := NewMemoryBuffer(10, 10)
	got := make(chan int, 1)
	consumer := NewConsumer(ConsumerOptions{
		Name:   "test",
		Buffer: buf,
		Config: func() ConsumerConfig {
			return ConsumerConfig{Batch: 3, Linger: 200 * time.Millisecond, Concurrency: 1}
		},
		Handler: func(ctx context.Context, key string, items []Item) []FailedItem {
			got <- len(items)
			return nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Run(ctx)

	start := time.Now()
	if err := buf.Put(ctx, mustItem(t, NodeSync, "k", "a", struct{}{})); err != nil {
		t.Fatal(err)
	}
	consumer.Submit("k")
	time.Sleep(50 * time.Millisecond)
	for _, id := range []string{"b", "c"} {
		if err := buf.Put(ctx, mustItem(t, NodeSync, "k", id, struct{}{})); err != nil {
			t.Fatal(err)
		}
	}

	select {
	case n := <-got:
		if n != 3 {
			t.Fatalf("Linger 期间到达的消息应补进本批，实际 %d 条", n)
		}
		if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
			t.Fatalf("应在 Linger 结束后才处理，实际 %v", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待 handler 超时")
	}
}
