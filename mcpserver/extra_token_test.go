package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// postMCP 发送单条 JSON-RPC 请求并返回状态码、响应正文与 session id。
func postMCP(t *testing.T, baseURL, token, sessionID string, payload map[string]any) (int, string, string) {
	t.Helper()
	return postMCPWithHost(t, baseURL, token, sessionID, "", payload)
}

func postMCPWithHost(t *testing.T, baseURL, token, sessionID, host string, payload map[string]any) (int, string, string) {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/mcp", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if host != "" {
		req.Host = host
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(buf), resp.Header.Get("Mcp-Session-Id")
}

func TestStreamableHTTP允许反向隧道非回环Host(t *testing.T) {
	// 服务端监听在 127.0.0.1（localAddr 为回环），模拟沙箱经反向隧道带来的非回环 Host。
	srv := New(nil, "main-mcp-token")
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	base := strings.TrimSuffix(ts.URL, "/mcp")

	code, _, _ := postMCPWithHost(t, base, "", "", "172.17.0.1:19100", map[string]any{
		"jsonrpc": "2.0", "id": "server-discover-probe-1", "method": "server/discover", "params": map[string]any{},
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("非回环 Host 无 token 仍应 401，实际 %d", code)
	}

	code, body, sid := postMCPWithHost(t, base, "main-mcp-token", "", "172.17.0.1:19100", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "sandbox", "version": "1"}},
	})
	if code != http.StatusOK || sid == "" {
		t.Fatalf("非回环 Host 带 token initialize 不应被 localhost 保护拦截：code=%d body=%s", code, body)
	}
	_, _, _ = postMCPWithHost(t, base, "main-mcp-token", sid, "172.17.0.1:19100", map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	code, body, _ = postMCPWithHost(t, base, "main-mcp-token", sid, "172.17.0.1:19100", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{},
	})
	if code != http.StatusOK || !strings.Contains(body, "search_project_messages") {
		t.Fatalf("非回环 Host tools/list 应返回知识工具：code=%d body=%s", code, body)
	}
}

func TestExtraTokenScopeGuard动态注入与MCP会话隔离(t *testing.T) {
	fetcherCalled := false
	stub := &stubKnowledge{imageData: []byte("png"), imageMime: "image/png"}
	srv := NewWithKnowledge(FetcherFunc(func(_ context.Context, _ string) ([]byte, string, error) {
		fetcherCalled = true
		return []byte("img"), "image/png", nil
	}), "main-mcp-token", stub)

	// 先启动/包装 Handler，再注入额外校验器：验证请求时动态读取（修复 app.Start 后注入不生效的问题）。
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	base := strings.TrimSuffix(ts.URL, "/mcp")
	srv.SetExtraTokenValidator(func(tok string) bool { return tok == "extra-tok" })
	srv.SetExtraTokenScopeValidator(func(tok, scope string) bool {
		return tok == "extra-tok" && (scope == "r1" || scope == "t10")
	})

	// 1) 无凭证 / 错凭证 401
	code, _, _ := postMCP(t, base, "", "", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	if code != http.StatusUnauthorized {
		t.Fatalf("无 token 应 401，实际 %d", code)
	}

	// 2) 主 token 会话可访问任意 scope
	code, body, _ := postMCP(t, base, "main-mcp-token", "", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "main", "version": "1"}},
	})
	if code != http.StatusOK || body == "" {
		t.Fatalf("主 token initialize 失败：%d %s", code, body)
	}

	// 3) 额外令牌会话：本群 scope 放行，别群 scope 被 guard 拦截（且不会调用底层 Knowledge）
	initExtra := func() string {
		c, b, sid := postMCP(t, base, "extra-tok", "", map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "initialize",
			"params": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "extra", "version": "1"}},
		})
		if c != http.StatusOK || sid == "" {
			t.Fatalf("extra initialize 失败：%d sid=%s body=%s", c, sid, b)
		}
		_, _, _ = postMCP(t, base, "extra-tok", sid, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
		return sid
	}
	sid := initExtra()
	_, allowedBody, _ := postMCP(t, base, "extra-tok", sid, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "view_image", "arguments": map[string]any{"scope": "r1", "image_id": "i3"}},
	})
	if !strings.Contains(allowedBody, "image") || strings.Contains(allowedBody, "权限不足") {
		t.Fatalf("本群 scope 应放行：%s", allowedBody)
	}

	// 篡改别群 scope 被拒，且 ReadImage 不被调用
	stub.gotScope = ""
	_, deniedBody, _ := postMCP(t, base, "extra-tok", sid, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "view_image", "arguments": map[string]any{"scope": "r2", "image_id": "i9"}},
	})
	if !strings.Contains(deniedBody, "权限不足") || stub.gotScope != "" {
		t.Fatalf("越界 scope 应被拦截且不触发 ReadImage：body=%s gotScope=%s", deniedBody, stub.gotScope)
	}

	// 知识检索工具同样受 scope guard 约束（search_project_messages 不查库直接报错文本）
	_, deniedMsg, _ := postMCP(t, base, "extra-tok", sid, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "search_project_messages", "arguments": map[string]any{"scope": "t99"}},
	})
	if !strings.Contains(deniedMsg, "权限不足") {
		t.Fatalf("search_project_messages 越界应被拦截：%s", deniedMsg)
	}

	// 额外令牌不允许用裸 url 触发宿主下载（SSRF 收敛）
	_, urlBody, _ := postMCP(t, base, "extra-tok", sid, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{"name": "view_image", "arguments": map[string]any{"url": "http://127.0.0.1:9/a.png"}},
	})
	if fetcherCalled || !strings.Contains(urlBody, "scope + image_id") {
		t.Fatalf("额外令牌裸 url 应拒绝且不调 fetcher：called=%v body=%s", fetcherCalled, urlBody)
	}
}
