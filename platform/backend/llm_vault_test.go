package backend

import (
	"context"
	"testing"

	platformsandbox "good-review-master/platform/sandbox"
)

type vaultCaptureProvider struct {
	fakeSandboxProvider
	gotSpec platformsandbox.SandboxSpec
}

func (p *vaultCaptureProvider) Start(_ context.Context, spec platformsandbox.SandboxSpec) (*platformsandbox.SandboxHandle, error) {
	p.gotSpec = spec
	return &platformsandbox.SandboxHandle{ID: "sbx-vault-1"}, nil
}

func Test沙箱Backend模型Key只进保险柜不进环境变量(t *testing.T) {
	// 1) HTTPS FQDN 标准端口：生成 bearer 保险柜绑定。
	p := &vaultCaptureProvider{}
	b, err := New(Options{
		Name:            "opensandbox",
		SandboxProvider: p,
		PublicBaseURL:   "http://172.21.48.1:17090",
		LLMBaseURL:      "https://open.bigmodel.cn/api/paas/v4",
		LLMAPIKey:       "sk-real-secret",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := b.Start(context.Background(), platformsandbox.SandboxSpec{Image: "img"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	spec := p.gotSpec
	if got := spec.Env["HARNESS_HUB_LLM_API_KEY"]; got != platformsandbox.PlaceholderSecretValue {
		t.Fatalf("沙箱 env Key 应为占位值，实际 %q", got)
	}
	if len(spec.Credentials) != 1 || spec.Credentials[0].Value != "sk-real-secret" {
		t.Fatalf("保险柜凭据应持有真实 Key: %+v", spec.Credentials)
	}
	if len(spec.CredentialBindings) != 1 {
		t.Fatalf("应生成 1 条绑定: %+v", spec.CredentialBindings)
	}
	bd := spec.CredentialBindings[0]
	if bd.AuthType != "bearer" || len(bd.Hosts) != 1 || bd.Hosts[0] != "open.bigmodel.cn" ||
		len(bd.Schemes) != 1 || bd.Schemes[0] != "https" || len(bd.Paths) != 2 || bd.Paths[0] != "/api/paas/v4" || bd.Paths[1] != "/api/paas/v4/*" {
		t.Fatalf("绑定参数不符合预期: %+v", bd)
	}
	foundEgress := false
	for _, e := range spec.Network.EgressAllow {
		if e == "open.bigmodel.cn" {
			foundEgress = true
		}
	}
	if !foundEgress {
		t.Fatalf("模型域名应自动加入出站白名单: %v", spec.Network.EgressAllow)
	}

	// 2) 自定义 Header（apiKey 模式）。
	p2 := &vaultCaptureProvider{}
	b2, _ := New(Options{
		Name: "opensandbox", SandboxProvider: p2, LLMBaseURL: "https://api.example.com/v1",
		LLMAPIKey: "sk-2", LLMAuthHeader: "X-Custom-Key",
	})
	_, _ = b2.Start(context.Background(), platformsandbox.SandboxSpec{Image: "img"})
	if len(p2.gotSpec.CredentialBindings) != 1 {
		t.Fatalf("自定义头应生成绑定")
	}
	bd2 := p2.gotSpec.CredentialBindings[0]
	if bd2.AuthType != "apiKey" || bd2.HeaderName != "X-Custom-Key" {
		t.Fatalf("apiKey 绑定参数不对: %+v", bd2)
	}

	// 3) 本地 IP + 非标准端口：env 用占位 Key，不放 Vault 绑定，只放行出站主机。
	p3 := &vaultCaptureProvider{}
	b3, _ := New(Options{
		Name: "opensandbox", SandboxProvider: p3, LLMBaseURL: "http://172.21.48.1:9070/v1", LLMAPIKey: "sk-local",
	})
	_, _ = b3.Start(context.Background(), platformsandbox.SandboxSpec{Image: "img"})
	if p3.gotSpec.Env["HARNESS_HUB_LLM_API_KEY"] != platformsandbox.PlaceholderSecretValue {
		t.Fatalf("本地模型也不应把真 Key 写进 env: %q", p3.gotSpec.Env["HARNESS_HUB_LLM_API_KEY"])
	}
	if len(p3.gotSpec.Credentials) != 0 || len(p3.gotSpec.CredentialBindings) != 0 {
		t.Fatalf("非标准端口/IP 地址不应生成 Vault 绑定: %+v", p3.gotSpec.CredentialBindings)
	}
}
