package config

import "testing"

func TestPlatformSectionDefaults(t *testing.T) {
	s := &platformSection{}
	s.SetDefaults()
	if s.Enabled {
		t.Fatal("platform 默认应为关闭")
	}
	if s.BasePath != "/v1" || s.DefaultTenant != "default" || s.DefaultApp != "good-review" {
		t.Fatalf("defaults = %+v", s)
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("默认配置应通过校验: %v", err)
	}
}

func TestPlatformSectionValidate(t *testing.T) {
	cases := []platformSection{
		{Enabled: true, BasePath: "v1", DefaultTenant: "default", DefaultApp: "good-review"},
		{Enabled: true, BasePath: "/", DefaultTenant: "default", DefaultApp: "good-review"},
		{Enabled: true, BasePath: "/api/v1", DefaultTenant: "default", DefaultApp: "good-review"},
		{Enabled: true, BasePath: "/internal/platform", DefaultTenant: "default", DefaultApp: "good-review"},
		{Enabled: true, BasePath: "/v1", DefaultTenant: "-bad", DefaultApp: "good-review"},
		{Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "a b"},
		{Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review", PublicBaseURL: "ftp://x"},
		{Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review", Runtime: "unknown"},
	}
	for i, c := range cases {
		s := c
		s.SetDefaults()
		if err := s.Validate(); err == nil {
			t.Errorf("case %d 应校验失败: %+v", i, c)
		}
	}

	ok := platformSection{Enabled: true, BasePath: "/v2/", DefaultTenant: "dept_a", DefaultApp: "bot-1"}
	ok.SetDefaults()
	if ok.BasePath != "/v2" {
		t.Fatalf("BasePath 尾斜杠应去除: %q", ok.BasePath)
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("合法配置未通过: %v", err)
	}
}
