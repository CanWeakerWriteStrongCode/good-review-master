package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// BridgeRunRequest 控制面投递一次 Run 给插件桥接器的请求。
type BridgeRunRequest struct {
	RunID            string         `json:"run_id"`
	SessionID        string         `json:"session_id"`
	HarnessSessionID string         `json:"harness_session_id,omitempty"`
	Prompt           string         `json:"prompt"`
	WorkspaceDir     string         `json:"cwd"`
	Metadata         map[string]any `json:"metadata,omitempty"`
}

// BridgeRunResponse 插件接受 Run 后的响应。
type BridgeRunResponse struct {
	HarnessSessionID string `json:"harness_session_id"`
}

// PullQueueBridge 拉取模式的桥接占位：pump 不会主动推送 Run，Run 保持 queued，
// 由沙箱内插件通过 /internal/platform/runs/claim 原子领取执行。
type PullQueueBridge struct{}

// PullMode 标记拉取模式。
func (PullQueueBridge) PullMode() bool { return true }

// SubmitRun 实现 Bridge（拉取模式下不被 pump 调用，留作兜底）。
func (PullQueueBridge) SubmitRun(_ context.Context, _ BridgeRunRequest) (BridgeRunResponse, error) {
	return BridgeRunResponse{}, nil
}

// CancelRun 实现 Bridge（拉取模式取消状态已落库，插件下次领取/回传时自然收敛）。
func (PullQueueBridge) CancelRun(_ context.Context, _, _ string) error { return nil }

// Bridge 平台 Run 投递通道：本地模式走插件 HTTP 入口，远程沙箱模式可由 Provider 内桥接实现。
type Bridge interface {
	SubmitRun(ctx context.Context, req BridgeRunRequest) (BridgeRunResponse, error)
	CancelRun(ctx context.Context, sessionID, runID string) error
}

// HTTPBridge 通过 superagent 插件的 /platform/inbound、/platform/cancel 投递 Run。
type HTTPBridge struct {
	// BaseURL 插件 HTTP 基地址，如 http://127.0.0.1:19300。
	BaseURL string
	// Token Bearer token（HARNESS_HUB_INTERNAL_TOKEN / harness_token）。
	Token  string
	Client *http.Client
}

// NewHTTPBridge 构造 HTTPBridge。
func NewHTTPBridge(baseURL, token string, client *http.Client) *HTTPBridge {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &HTTPBridge{BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"), Token: token, Client: client}
}

// SubmitRun 实现 Bridge。
func (b *HTTPBridge) SubmitRun(ctx context.Context, in BridgeRunRequest) (BridgeRunResponse, error) {
	var out BridgeRunResponse
	err := b.postJSON(ctx, "/platform/inbound", in, &out)
	return out, err
}

// CancelRun 实现 Bridge（尽力取消插件侧正在跑的会话轮次）。
func (b *HTTPBridge) CancelRun(ctx context.Context, sessionID, runID string) error {
	return b.postJSON(ctx, "/platform/cancel", map[string]string{
		"session_id": sessionID, "run_id": runID,
	}, nil)
}

func (b *HTTPBridge) postJSON(ctx context.Context, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.BaseURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(b.Token) != "" {
		req.Header.Set("Authorization", "Bearer "+b.Token)
	}
	resp, err := b.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("plugin bridge %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("plugin bridge %s invalid JSON: %w", path, err)
		}
	}
	return nil
}
