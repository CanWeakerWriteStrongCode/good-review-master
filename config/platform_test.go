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
		{Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review", Runtime: "bad runtime"},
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

	// runtime 不再硬编码 local|opensandbox：任意合法标识符都放行，是否已注册由 app 层启动校验。
	custom := platformSection{Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review", Runtime: "e2b"}
	custom.SetDefaults()
	if err := custom.Validate(); err != nil {
		t.Fatalf("自定义 runtime 标识符应通过 config 校验: %v", err)
	}
}

func TestPlatformChannelTaskEnabled校验(t *testing.T) {
	invalid := []platformSection{
		{Enabled: false, Runtime: "opensandbox", PublicBaseURL: "http://172.17.0.1:17090", ChannelTaskEnabled: true},
		{Enabled: true, Runtime: "opensandbox", PublicBaseURL: "", ChannelTaskEnabled: true},
	}
	for i, c := range invalid {
		s := c
		s.BasePath = "/v1"
		s.SetDefaults()
		if err := s.Validate(); err == nil {
			t.Fatalf("case %d channel_task_enabled 配置不合法应报错：%+v", i, c)
		}
	}
	ok := platformSection{Enabled: true, Runtime: "opensandbox", PublicBaseURL: "http://172.17.0.1:17090", ChannelTaskEnabled: true}
	ok.SetDefaults()
	if err := ok.Validate(); err != nil {
		t.Fatalf("合法 channel_task_enabled 配置未通过：%v", err)
	}
	if ok.ChannelTaskImage != defaultPlatformChannelTaskImage {
		t.Fatalf("channel_task_image 默认值不符：%q", ok.ChannelTaskImage)
	}
	if got := ok.convert().ChannelTaskImage; got != defaultPlatformChannelTaskImage {
		t.Fatalf("convert 未透传 ChannelTaskImage：%q", got)
	}
}
