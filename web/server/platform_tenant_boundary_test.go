package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	platformapi "good-review-master/platform/api"
	platformapikey "good-review-master/platform/apikey"
	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
	"gopkg.in/yaml.v3"
)

// labelStubProvider 只模拟沙箱生命周期元数据，不启动真实容器/进程。
type labelStubProvider struct {
	platformsandbox.SandboxProvider
	seq atomic.Int64
}

func (p *labelStubProvider) Name() string { return "label-stub" }
func (p *labelStubProvider) Start(_ context.Context, _ platformsandbox.SandboxSpec) (*platformsandbox.SandboxHandle, error) {
	n := p.seq.Add(1)
	return &platformsandbox.SandboxHandle{ID: fmt.Sprintf("sbx_label_%d", n), StartedAt: time.Now()}, nil
}
func (p *labelStubProvider) Stop(_ context.Context, _ string) error { return nil }
func (p *labelStubProvider) Status(_ context.Context, id string) (platformsandbox.SandboxStatus, error) {
	return platformsandbox.SandboxStatus{ID: id, State: "running"}, nil
}

// Test平台外接租户标签隔离与网关Key测试 验证「平台不内建租户业务体系、标签不透明」下的鉴权边界：
// 普通标签受限 Key 只能落在自身标签且跨标签按 ID 访问/代签聊天票据一律 404；网关级 Key（tenant_id="*"）与
// 管理员 JWT 可跨标签访问、按 X-Platform-Tenant / body tenant_id 指定目标标签创建会话；使用方后端可用
// /v1/sessions 列表与 /v1/sessions/{id}/dsh-ticket 为终端用户代签入口。
func Test平台外接租户标签隔离与网关Key测试(t *testing.T) {
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	const jwtSecret = "tenant-boundary-jwt-secret"
	gin.SetMode(gin.TestMode)
	sessSvc := platformsession.NewService(platformsession.Options{
		Store: st, Provider: &labelStubProvider{}, Bridge: platformsession.PullQueueBridge{},
		DefaultImage: "good-review/harness-sandbox:latest", DefaultTTL: 600 * time.Second,
		DefaultTenant: "default", DefaultApp: "good-review", WorkspaceRoot: t.TempDir(),
	})
	srv := &Server{
		cfg: staticSnapshot(&config.Config{
			JWTSecret: jwtSecret,
			Platform: config.PlatformConf{
				Enabled: true, BasePath: "/v1", DefaultTenant: "default", DefaultApp: "good-review",
			},
		}),
		platformStore:      st,
		platformSessionSvc: sessSvc,
	}
	engine := gin.New()
	srv.registerPlatformRoutes(engine)
	ts := httptest.NewServer(engine)
	defer ts.Close()

	akSvc := platformapikey.NewService(st)
	mkKey := func(label, app string) string {
		c, err := akSvc.Create(context.Background(), label, app, "key-"+label, []string{"sessions:read", "sessions:write", "runs:write"}, 1)
		if err != nil {
			t.Fatalf("创建测试 API Key 失败: %v", err)
		}
		return c.Key
	}
	keyA := mkKey("team-a", "good-review")
	keyB := mkKey("team-b", "good-review")
	keyGW := mkKey("*", "*")
	adminJWT, _ := GenerateJWT("admin", jwtSecret)

	client := ts.Client()
	// 封装带任意 header 的 JSON 请求，用于 X-Platform-Tenant 与 body tenant_id 测试。
	doFull := func(method, path, bearer string, body any, hdrs map[string]string) (int, map[string]any) {
		reqBody := []byte("{}")
		if body != nil {
			if rawB, ok := body.([]byte); ok {
				reqBody = rawB
			} else {
				reqBody, _ = json.Marshal(body)
			}
		}
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(string(reqBody)))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", bearer)
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var m map[string]any
		dec := json.NewDecoder(resp.Body)
		_ = dec.Decode(&m)
		if m == nil {
			m = map[string]any{}
		}
		return resp.StatusCode, m
	}
	dataOf := func(m map[string]any) map[string]any {
		if d, ok := m["data"].(map[string]any); ok {
			return d
		}
		return m
	}
	createSess := func(bearer, key, label string, hdrs map[string]string) (int, string, string) {
		body := map[string]any{"session_key": key}
		if label != "" {
			body["tenant_id"] = label
		}
		code, m := doFull(http.MethodPost, "/v1/sessions", bearer, body, hdrs)
		d := dataOf(m)
		tid, _ := d["tenant_id"].(string)
		id, _ := d["id"].(string)
		return code, id, tid
	}

	// 1) 网关级 Key（tenant_id="*"）可按指定标签创建会话；标签无需在 tenants 表预注册。
	code, idA, labelA := createSess("Bearer "+keyGW, "gw-s1", "gr:project:101", nil)
	if code != http.StatusCreated || labelA != "gr:project:101" {
		t.Fatalf("网关 Key 指定标签创建失败: code=%d label=%s", code, labelA)
	}
	code, idB, labelB := createSess("Bearer "+keyGW, "gw-s2", "team-b", map[string]string{"X-Platform-Tenant": "team-b"})
	if code != http.StatusCreated || labelB != "team-b" {
		t.Fatalf("网关 Key 经 X-Platform-Tenant 创建失败: code=%d label=%s", code, labelB)
	}
	// body 中显式传保留值 "*" 直接 400 拒绝；省略 tenant_id 时落默认标签 default。
	if code, _ := doFull(http.MethodPost, "/v1/sessions", "Bearer "+keyGW, map[string]any{"session_key": "gw-bad-star", "tenant_id": "*"}, nil); code != http.StatusBadRequest {
		t.Fatalf("显式传 tenant_id=* 应返回 400，实际 %d", code)
	}
	code, _, labelDef := createSess("Bearer "+keyGW, "gw-s3", "", nil)
	if code != http.StatusCreated || labelDef != "default" {
		t.Fatalf("网关 Key 未指定标签时应落 default: code=%d label=%s", code, labelDef)
	}

	// 2) 普通标签受限 Key：默认落自身标签；显式传其他标签 403；Header 试图指定其他标签被忽略。
	code, _, taDefault := createSess("Bearer "+keyA, "keyA-own-1", "", nil)
	if code != http.StatusCreated || taDefault != "team-a" {
		t.Fatalf("受限 Key 默认创建应落在 team-a: code=%d label=%s", code, taDefault)
	}
	code, _, taHdr := createSess("Bearer "+keyA, "keyA-own-2", "", map[string]string{"X-Platform-Tenant": "team-b"})
	if code != http.StatusCreated || taHdr != "team-a" {
		t.Fatalf("受限 Key 的 X-Platform-Tenant 头应被忽略: code=%d label=%s", code, taHdr)
	}
	code, _, _ = createSess("Bearer "+keyA, "keyA-cross", "team-b", nil)
	if code != http.StatusForbidden {
		t.Fatalf("受限 Key 在其他标签创建会话应 403，实际 %d", code)
	}

	// 3) 按 ID 跨标签读取/投递 Run/代签聊天票据全部 404（不泄露会话是否存在）。
	for _, tc := range [][2]string{
		{http.MethodGet, "/v1/sessions/" + idB},
		{http.MethodPost, "/v1/sessions/" + idB + "/runs"},
		{http.MethodPost, "/v1/sessions/" + idB + "/dsh-ticket"},
	} {
		code, _ := doFull(tc[0], tc[1], "Bearer "+keyA, map[string]any{}, nil)
		if code != http.StatusNotFound {
			t.Fatalf("受限 Key 跨标签访问 %s %s 应 404，实际 %d", tc[0], tc[1], code)
		}
	}
	// 同标签会话可正常访问并代签聊天票据（票据 URL 交给浏览器即可直接打开）。
	code, mTicket := doFull(http.MethodPost, "/v1/sessions/"+idA+"/dsh-ticket", "Bearer "+keyGW, map[string]any{}, nil)
	if code != http.StatusOK || !strings.Contains(fmt.Sprint(dataOf(mTicket)["url"]), "/harness-ui/"+idA+"/?ticket=") {
		t.Fatalf("网关 Key 代签聊天票据失败: code=%d resp=%v", code, mTicket)
	}
	code, _ = doFull(http.MethodGet, "/v1/sessions/"+idA, "Bearer "+keyB, nil, nil)
	if code != http.StatusNotFound {
		t.Fatalf("team-b Key 读 team-a 会话应 404，实际 %d", code)
	}

	// 4) 列表隔离：受限 Key 只看见自身标签；网关 Key 看全部或按 tenant_id 过滤。
	code, listA := doFull(http.MethodGet, "/v1/sessions?tenant_id=team-b", "Bearer "+keyA, nil, nil)
	if code != http.StatusOK {
		t.Fatalf("受限 Key 查询列表失败: %d", code)
	}
	itemsA := dataOf(listA)["items"].([]any)
	for _, it := range itemsA {
		if it.(map[string]any)["tenant_id"] != "team-a" {
			t.Fatalf("受限 Key 列表混入其他标签会话: %v", it)
		}
	}
	// team-a 有 idA 创建失败的会话? idA 属于 gr:project:101；team-a 有 keyA-own-1 与 keyA-own-2 共 2 个。
	if len(itemsA) != 2 {
		t.Fatalf("team-a 受限 Key 应看到 2 个会话，实际 %d", len(itemsA))
	}
	code, listGW := doFull(http.MethodGet, "/v1/sessions?tenant_id=gr:project:101", "Bearer "+keyGW, nil, nil)
	itemsGW := dataOf(listGW)["items"].([]any)
	if code != http.StatusOK || len(itemsGW) != 1 || itemsGW[0].(map[string]any)["id"] != idA {
		t.Fatalf("网关 Key 按标签过滤列表异常: code=%d items=%v", code, itemsGW)
	}
	code, listAll := doFull(http.MethodGet, "/v1/sessions", "Bearer "+keyGW, nil, nil)
	if code != http.StatusOK || int(dataOf(listAll)["total"].(float64)) < 5 {
		t.Fatalf("网关 Key 跨标签全量列表异常: %v", listAll)
	}

	// 5) 网关 Key / 管理员 JWT 跨标签按 ID 读取会话（管理员 JWT 不再被 default 标签卡住）。
	if code, _ := doFull(http.MethodGet, "/v1/sessions/"+idB, "Bearer "+keyGW, nil, nil); code != http.StatusOK {
		t.Fatalf("网关 Key 跨标签读取会话应 200，实际 %d", code)
	}
	if code, _ := doFull(http.MethodGet, "/v1/sessions/"+idB, "Bearer "+adminJWT, nil, nil); code != http.StatusOK {
		t.Fatalf("管理员 JWT 跨标签读取会话应 200，实际 %d", code)
	}

	// 6) /v1/info 返回 cross_namespace 标识。
	_, infoGW := doFull(http.MethodGet, "/v1/info", "Bearer "+keyGW, nil, nil)
	_, infoA := doFull(http.MethodGet, "/v1/info", "Bearer "+keyA, nil, nil)
	if dataOf(infoGW)["cross_namespace"] != true || dataOf(infoA)["cross_namespace"] != false || dataOf(infoA)["tenant_id"] != "team-a" {
		t.Fatalf("/v1/info cross_namespace 标识异常: gw=%v a=%v", infoGW, infoA)
	}

	// 7) OpenAPI 契约 YAML 语法有效且包含新增外接接口。
	var spec map[string]any
	if err := yaml.Unmarshal(platformapi.OpenAPISpec(), &spec); err != nil {
		t.Fatalf("OpenAPI YAML 解析失败: %v", err)
	}
	paths := spec["paths"].(map[string]any)
	sessPath := paths["/sessions"].(map[string]any)
	if _, ok := sessPath["get"]; !ok {
		t.Fatal("OpenAPI 缺少 GET /sessions")
	}
	if _, ok := paths["/sessions/{id}/dsh-ticket"]; !ok {
		t.Fatal("OpenAPI 缺少 /sessions/{id}/dsh-ticket")
	}
}
