package app

import (
	"strings"
	"testing"
)

func Test群窗口键与元数据(t *testing.T) {
	adapter := qqChannelAdapter{}
	ws, group := "qq_official_bot_1906xxxx", "123456"
	want := "qq:" + ws + ":" + group
	if got := adapter.WindowKey(ws, group); got != want {
		t.Fatalf("WindowKey = %q, want %q", got, want)
	}
	key := adapter.SessionKey(ws, group, 1700000000)
	if key != want+":1700000000" || !strings.HasPrefix(key, want+":") {
		t.Fatalf("SessionKey = %q, want %q:<ts>", key, want)
	}
	meta := adapter.BindingMetadata(map[string]any{"workspace_id": ws, "group_id": group, "project_id": "p1"})
	if meta["channel_window_key"] != want {
		t.Fatalf("metadata.channel_window_key = %v, want %q", meta["channel_window_key"], want)
	}
}

func TestPlatform沙箱回连地址改写(t *testing.T) {
	publicBase := "http://172.17.0.1:17090"
	cases := []struct{ in, want string }{
		{"http://127.0.0.1:9070/v1", "http://172.17.0.1:9070/v1"},
		{"http://localhost:9070/v1", "http://172.17.0.1:9070/v1"},
		{"http://0.0.0.0:9070/v1", "http://172.17.0.1:9070/v1"},
		{"http://172.17.0.1:9070/v1", "http://172.17.0.1:9070/v1"},
		{"https://open.bigmodel.cn/api/paas/v4", "https://open.bigmodel.cn/api/paas/v4"},
	}
	for _, tc := range cases {
		if got := rewriteSandboxReachableURL(tc.in, publicBase); got != tc.want {
			t.Fatalf("rewriteSandboxReachableURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := sandboxMCPURL("127.0.0.1:19100", publicBase); got != "http://172.17.0.1:19100/mcp" {
		t.Fatalf("sandboxMCPURL = %q", got)
	}
	if got := sandboxMCPURL("", publicBase); got != "http://172.17.0.1:19100/mcp" {
		t.Fatalf("sandboxMCPURL 默认端口 = %q", got)
	}
}
