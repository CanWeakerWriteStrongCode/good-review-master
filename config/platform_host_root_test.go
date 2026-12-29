package config

import "testing"

func TestPlatformSandboxHostDataRoot校验(t *testing.T) {
	cases := []struct {
		in     string
		wantOK bool
	}{
		{"", true}, // 默认空：不挂载，向后兼容
		{"/home/xcxia/harness-sandboxes", true},
		{"/srv/harness/sandboxes/", true}, // 尾部斜杠归一化去掉
		{"relative/path", false},
		{"D:/harness/sandboxes", false}, // Windows 盘符路径不允许（Docker 宿主在 WSL2 Linux）
		{"/", false},
		{"/srv/../etc", false},
		{"/srv/has space", false},
	}
	for _, tc := range cases {
		var s platformSection
		s.SandboxHostDataRoot = tc.in
		s.SetDefaults()
		err := s.Validate()
		if (err == nil) != tc.wantOK {
			t.Errorf("SandboxHostDataRoot(%q) Validate err=%v，期望 ok=%v", tc.in, err, tc.wantOK)
		}
		if tc.in == "/srv/harness/sandboxes/" && s.SandboxHostDataRoot != "/srv/harness/sandboxes" {
			t.Errorf("尾部斜杠未归一化: %q", s.SandboxHostDataRoot)
		}
	}
}
