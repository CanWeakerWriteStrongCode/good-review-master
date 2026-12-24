// Package harness 是云 Harness 平台 /v1 API 的轻量 Go 客户端（零第三方依赖）。
//
// 认证：Token 支持 API Key（hk_...）或管理端 JWT。接口错误返回 *APIError（含 HTTP 状态码与 code/type）。
package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client 平台 API 客户端。
type Client struct {
	BaseURL    string // 例如 http://127.0.0.1:8080/v1
	Token      string // API Key 或 JWT
	HTTPClient *http.Client
}

// NewClient 构造客户端；httpClient 为 nil 时使用默认客户端。
func NewClient(baseURL, token string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), Token: token, HTTPClient: httpClient}
}

// APIError 平台错误信封。
type APIError struct {
	StatusCode int
	Code       string `json:"code"`
	Type       string `json:"type"`
	Message    string `json:"message"`
	RequestID  string `json:"request_id"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("harness api error (HTTP %d, %s): %s", e.StatusCode, e.Code, e.Message)
}

// Session 平台会话（与后端字段对齐的常用子集）。
type Session struct {
	ID               string `json:"id"`
	TenantID         string `json:"tenant_id"`
	AppID            string `json:"app_id"`
	SessionKey       string `json:"session_key"`
	Status           string `json:"status"`
	SandboxID        string `json:"sandbox_id"`
	WorkspaceDir     string `json:"workspace_dir"`
	HarnessSessionID string `json:"harness_session_id"`
	CreatedAt        int64  `json:"created_at"`
	UpdatedAt        int64  `json:"updated_at"`
}

// Run 平台一次运行。
type Run struct {
	ID         string `json:"id"`
	SessionID  string `json:"session_id"`
	Status     string `json:"status"`
	InputJSON  string `json:"input_json"`
	ResultJSON string `json:"result_json"`
	Error      string `json:"error"`
	CreatedAt  int64  `json:"created_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

type envelope[T any] struct {
	Data      T      `json:"data"`
	RequestID string `json:"request_id"`
}

// CreateSession 创建（或按 sessionKey 幂等复用）会话。
func (c *Client) CreateSession(ctx context.Context, sessionKey string, metadata map[string]any) (*Session, error) {
	body := map[string]any{"session_key": sessionKey}
	if len(metadata) > 0 {
		body["metadata"] = metadata
	}
	var out envelope[Session]
	if err := c.doJSON(ctx, http.MethodPost, "/sessions", body, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

// GetSession 获取会话。
func (c *Client) GetSession(ctx context.Context, id string) (*Session, error) {
	var out envelope[Session]
	if err := c.doJSON(ctx, http.MethodGet, "/sessions/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

// StopSession 停止会话。
func (c *Client) StopSession(ctx context.Context, id string) (*Session, error) {
	var out envelope[Session]
	if err := c.doJSON(ctx, http.MethodDelete, "/sessions/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

// CreateRun 发起一次 Run；idempotencyKey 非空时防止重复创建，wait=true 同步等待完成。
func (c *Client) CreateRun(ctx context.Context, sessionID, message, idempotencyKey string, wait bool) (*Run, error) {
	path := "/sessions/" + url.PathEscape(sessionID) + "/runs"
	if wait {
		path += "?wait=true"
	}
	headers := map[string]string{}
	if strings.TrimSpace(idempotencyKey) != "" {
		headers["Idempotency-Key"] = idempotencyKey
	}
	var out envelope[Run]
	if err := c.doJSONWithHeaders(ctx, http.MethodPost, path, map[string]any{"message": message}, headers, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

// GetRun 查询 Run。
func (c *Client) GetRun(ctx context.Context, runID string) (*Run, error) {
	var out envelope[Run]
	if err := c.doJSON(ctx, http.MethodGet, "/runs/"+url.PathEscape(runID), nil, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

// CancelRun 取消 Run。
func (c *Client) CancelRun(ctx context.Context, runID string) (*Run, error) {
	var out envelope[Run]
	if err := c.doJSON(ctx, http.MethodPost, "/runs/"+url.PathEscape(runID)+"/cancel", map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

// Event 一条平台 SSE 事件。
type Event struct {
	ID        string          `json:"-"`
	Seq       int64           `json:"seq"`
	Type      string          `json:"type"`
	RunID     string          `json:"run_id"`
	Data      json.RawMessage `json:"data"`
	CreatedAt int64           `json:"created_at"`
}

// StreamEvents 订阅 SSE 事件流；返回事件 channel 与取消函数。
// lastEventID > 0 时以 Last-Event-ID 头断点续传。
func (c *Client) StreamEvents(ctx context.Context, sessionID string, lastEventID int64, runIDFilter string) (<-chan Event, func(), error) {
	path := "/sessions/" + url.PathEscape(sessionID) + "/events"
	if runIDFilter != "" {
		path += "?run_id=" + url.QueryEscape(runIDFilter)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(c.Token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.Token))
	}
	if lastEventID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(lastEventID, 10))
	}

	// SSE 不能用固定总超时打断长连接，复用 Transport 新建无总超时 client。
	tr := http.DefaultTransport
	if c.HTTPClient != nil && c.HTTPClient.Transport != nil {
		tr = c.HTTPClient.Transport
	}
	streamClient := &http.Client{Transport: tr}
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		return nil, nil, decodeError(resp.StatusCode, b)
	}

	out := make(chan Event, 64)
	ctxDone, cancel := context.WithCancel(context.Background())
	go func() {
		defer close(out)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64*1024), 4<<20)
		var cur Event
		var dataLines []string
		flush := func() {
			if cur.Type != "" || len(dataLines) > 0 {
				_ = json.Unmarshal([]byte(strings.Join(dataLines, "\n")), &cur)
				if cur.Type == "" {
					cur.Type = "message"
				}
				select {
				case out <- cur:
				case <-ctxDone.Done():
				}
			}
			cur = Event{}
			dataLines = nil
		}
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				flush()
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			switch {
			case strings.HasPrefix(line, "id: "):
				cur.ID = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				cur.Type = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				dataLines = append(dataLines, strings.TrimPrefix(line, "data: "))
			}
		}
		resp.Body.Close()
	}()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			_ = resp.Body.Close()
		})
	}
	return out, stop, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any, out any) error {
	return c.doJSONWithHeaders(ctx, method, path, body, nil, out)
}

func (c *Client) doJSONWithHeaders(ctx context.Context, method, path string, body any, headers map[string]string, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if strings.TrimSpace(c.Token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.Token))
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return decodeError(resp.StatusCode, b)
	}
	return json.Unmarshal(b, out)
}

func decodeError(status int, b []byte) error {
	var e APIError
	_ = json.Unmarshal(b, &e)
	e.StatusCode = status
	if e.Message == "" {
		e.Message = strings.TrimSpace(string(b))
	}
	return &e
}
