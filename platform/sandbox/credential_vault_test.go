package sandbox

import (
	"testing"

	opensandbox "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
)

func TestOpenSandbox凭据代理与默认deny网络策略(t *testing.T) {
	p := NewOpenSandboxProvider(OpenSandboxConfig{DefaultImage: "img:1"})
	spec := SandboxSpec{
		Image: "img:1",
		Env: map[string]string{
			"HARNESS_HUB_URL":     "http://172.21.48.1:17090",
			"HARNESS_HUB_MCP_URL": "http://172.21.48.1:19100/mcp",
		},
		Credentials: []CredentialSpec{{Name: "model-key", Value: "sk-secret"}},
		CredentialBindings: []CredentialBindingSpec{{
			Name: "b-http", Credential: "model-key", Schemes: []string{"http"}, Hosts: []string{"llm.example.com"},
		}, {
			Name: "b-https", Credential: "model-key", Schemes: []string{"https"}, Hosts: []string{"api.example.com"},
			AuthType: "apiKey", HeaderName: "X-Key",
		}},
	}
	spec.Env["KEEP"] = "1"
	opts := p.buildCreateOptions(spec)
	if opts.CredentialProxy == nil || !opts.CredentialProxy.Enabled {
		t.Fatalf("应固定开启 CredentialProxy: %+v", opts.CredentialProxy)
	}
	if opts.NetworkPolicy == nil || opts.NetworkPolicy.DefaultAction != "deny" {
		t.Fatalf("应固定 defaultAction=deny: %+v", opts.NetworkPolicy)
	}
	wantTargets := map[string]bool{"172.21.48.1": false} // 去重后同 IP 只保留一条
	var targets []string
	for _, r := range opts.NetworkPolicy.Egress {
		targets = append(targets, r.Target)
		if _, ok := wantTargets[r.Target]; ok {
			wantTargets[r.Target] = true
		}
	}
	if !wantTargets["172.21.48.1"] || len(targets) != 1 {
		t.Fatalf("平台与 MCP 同主机应去重成 1 条规则: %v", targets)
	}
	// 含 http 绑定 → 给 sidecar 传 REQUIRE_TLS=false，且不改写原始 spec.Env。
	if opts.Env["OPENSANDBOX_EGRESS_CREDENTIAL_VAULT_REQUIRE_TLS"] != "false" {
		t.Fatalf("HTTP 绑定应传 REQUIRE_TLS=false: %v", opts.Env)
	}
	if _, exists := spec.Env["OPENSANDBOX_EGRESS_CREDENTIAL_VAULT_REQUIRE_TLS"]; exists {
		t.Fatalf("不应污染调用方原始 spec.Env")
	}

	// 纯 https 绑定不应传 REQUIRE_TLS=false。
	httpsOnly := spec
	httpsOnly.CredentialBindings = spec.CredentialBindings[1:]
	optsHTTPS := p.buildCreateOptions(httpsOnly)
	if _, exists := optsHTTPS.Env["OPENSANDBOX_EGRESS_CREDENTIAL_VAULT_REQUIRE_TLS"]; exists {
		t.Fatalf("纯 HTTPS 绑定不应设置 REQUIRE_TLS=false")
	}

	// Vault 请求翻译。
	vreq := buildCredentialVaultRequest(spec)
	if len(vreq.Credentials) != 1 || vreq.Credentials[0].Source.Type != opensandbox.CredentialSourceInline || vreq.Credentials[0].Source.Value != "sk-secret" {
		t.Fatalf("凭据翻译不对: %+v", vreq.Credentials)
	}
	if vreq.Bindings[0].Auth.Type != opensandbox.CredentialAuthBearer || vreq.Bindings[0].Match.Paths[0] != "/*" {
		t.Fatalf("默认 bearer 与路径通配不对: %+v", vreq.Bindings[0])
	}
	if vreq.Bindings[1].Auth.Type != opensandbox.CredentialAuthAPIKey || vreq.Bindings[1].Auth.Name != "X-Key" {
		t.Fatalf("apiKey 自定义头翻译不对: %+v", vreq.Bindings[1].Auth)
	}
}
