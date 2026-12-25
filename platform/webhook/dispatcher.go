package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"good-review-master/logutil"
	"good-review-master/platform/secret"
	"good-review-master/state"
)

// EventPayload 发送给订阅方的 Webhook 请求体。
type EventPayload struct {
	EventID    string `json:"event_id"`
	Type       string `json:"type"`
	OccurredAt int64  `json:"occurred_at"`
	TenantID   string `json:"tenant_id"`
	AppID      string `json:"app_id"`
	SessionID  string `json:"session_id"`
	RunID      string `json:"run_id,omitempty"`
	Seq        int64  `json:"seq"`
	Data       any    `json:"data"`
}

// Sign 计算请求体 HMAC-SHA256 签名头值（格式 sha256=<hex>）。
func Sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature 校验 X-Platform-Signature-256 签名头（供接收方参考与测试）。
func VerifySignature(secret, body []byte, header string) bool {
	return hmac.Equal([]byte(Sign(secret, body)), []byte(strings.TrimSpace(header)))
}

// DispatcherOptions 投递器配置。
type DispatcherOptions struct {
	HTTPClient  *http.Client
	RetryDelays []time.Duration // 每次重试前的等待（默认 1s/3s/10s）；测试可设为毫秒级
	Workers     int             // 并发投递 worker 数（默认 4）
	QueueSize   int             // 队列缓冲（默认 1024）
}

type job struct {
	wh      state.PlatformWebhook
	secret  string
	payload EventPayload
	body    []byte
}

// Dispatcher 消费平台事件并按订阅投递 Webhook。
type Dispatcher struct {
	store       *state.Store
	broker      *secret.Broker
	client      *http.Client
	retryDelays []time.Duration
	queue       chan job
	stopCh      chan struct{}
	stopOnce    sync.Once
	wg          sync.WaitGroup
}

// NewDispatcher 创建并启动投递 worker。
func NewDispatcher(store *state.Store, broker *secret.Broker, opts DispatcherOptions) *Dispatcher {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	delays := opts.RetryDelays
	if delays == nil {
		delays = []time.Duration{time.Second, 3 * time.Second, 10 * time.Second}
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = 4
	}
	qsize := opts.QueueSize
	if qsize <= 0 {
		qsize = 1024
	}
	d := &Dispatcher{
		store: store, broker: broker, client: client, retryDelays: delays,
		queue: make(chan job, qsize), stopCh: make(chan struct{}),
	}
	for i := 0; i < workers; i++ {
		d.wg.Add(1)
		go d.worker()
	}
	return d
}

// Close 停止 worker（尽力终止重试等待）。
func (d *Dispatcher) Close() {
	d.stopOnce.Do(func() { close(d.stopCh) })
	d.wg.Wait()
}

// HandleEvent 匹配订阅并入队（非阻塞；队列满记日志丢弃，不影响业务事件落库）。
func (d *Dispatcher) HandleEvent(ev state.PlatformSessionEvent) {
	if d.store == nil || d.broker == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sess, ok, err := d.store.GetPlatformSession(ctx, ev.SessionID)
	if err != nil || !ok {
		return
	}
	whs, err := d.store.ListPlatformWebhooks(ctx, sess.TenantID, "", "active")
	if err != nil {
		return
	}
	var payloadData any
	if err := json.Unmarshal([]byte(ev.PayloadJSON), &payloadData); err != nil {
		payloadData = map[string]any{"raw": ev.PayloadJSON}
	}

	for _, wh := range whs {
		if wh.AppID != "" && wh.AppID != sess.AppID {
			continue
		}
		if !eventMatches(decodeList(wh.EventsJSON), ev.Type) {
			continue
		}
		var secretPlain string
		if err := d.broker.DecryptJSON(wh.SecretEncrypted, &secretPlain); err != nil {
			logutil.Warn("webhook 密钥解密失败", "webhook_id", wh.ID, "err", err)
			continue
		}
		payload := EventPayload{
			Type:       ev.Type,
			OccurredAt: time.Now().Unix(),
			TenantID:   sess.TenantID,
			AppID:      sess.AppID,
			SessionID:  ev.SessionID,
			RunID:      ev.RunID,
			Seq:        ev.Seq,
			Data:       payloadData,
		}
		// 每次投递生成唯一事件 ID（重试复用同一 ID 供接收方去重）。
		payload.EventID = newEventID()
		body, err := json.Marshal(payload)
		if err != nil {
			continue
		}
		j := job{wh: wh, secret: secretPlain, payload: payload, body: body}
		select {
		case d.queue <- j:
		default:
			logutil.Warn("webhook 投递队列已满，丢弃投递任务", "webhook_id", wh.ID, "type", ev.Type)
		}
	}
}

func (d *Dispatcher) worker() {
	defer d.wg.Done()
	for {
		select {
		case <-d.stopCh:
			return
		case j := <-d.queue:
			d.deliver(j)
		}
	}
}

func (d *Dispatcher) deliver(j job) {
	attempts := 1 + len(d.retryDelays)
	if j.wh.MaxAttempts > 0 && j.wh.MaxAttempts < attempts {
		attempts = j.wh.MaxAttempts
	}
	for i := 0; i < attempts; i++ {
		if i > 0 {
			if !d.sleepRetry(d.retryDelays[i-1]) {
				return
			}
		}
		if err := d.postOnce(j); err == nil {
			return
		}
	}
	logutil.Warn("webhook 投递重试耗尽", "webhook_id", j.wh.ID, "url", j.wh.URL, "event_id", j.payload.EventID, "event", j.payload.Type)
}

func (d *Dispatcher) sleepRetry(dur time.Duration) bool {
	if dur <= 0 {
		return true
	}
	t := time.NewTimer(dur)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-d.stopCh:
		return false
	}
}

func (d *Dispatcher) postOnce(j job) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, j.wh.URL, bytes.NewReader(j.body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Platform-Event", j.payload.Type)
	req.Header.Set("X-Platform-Event-ID", j.payload.EventID)
	req.Header.Set("X-Platform-Signature-256", Sign([]byte(j.secret), j.body))
	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func eventMatches(events []string, typ string) bool {
	for _, e := range events {
		if e == "*" || e == typ {
			return true
		}
	}
	return false
}

func newEventID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "evt_" + hex.EncodeToString(b[:])
}
