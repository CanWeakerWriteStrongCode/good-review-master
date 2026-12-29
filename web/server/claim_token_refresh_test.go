package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"good-review-master/config"
	"good-review-master/internal/testutil"
	platformsandbox "good-review-master/platform/sandbox"
	platformsession "good-review-master/platform/session"
	"good-review-master/state"

	"github.com/gin-gonic/gin"
)

func TestClaim响应按阈值自动换发pst令牌(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := t.Context()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatalf("Open state: %v", err)
	}
	defer func() { _ = st.Close() }()

	svc := platformsession.NewService(platformsession.Options{
		Store:         st,
		Provider:      platformsandbox.NewLocalProcessProvider(t.TempDir()),
		DefaultTenant: "default",
		DefaultApp:    "default",
	})
	sess, _, err := svc.CreateSession(ctx, "default", "default", "claim-token-refresh", platformsession.CreateSessionOptions{})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	srv := &Server{
		cfg:                staticSnapshot(&config.Config{}),
		platformStore:      st,
		platformSessionSvc: svc,
	}
	engine := gin.New()
	engine.POST("/internal/platform/runs/claim", srv.handleInternalPlatformClaimRun)

	callClaim := func(tok string) map[string]any {
		raw, _ := json.Marshal(map[string]any{"session_id": sess.ID})
		req := httptest.NewRequest(http.MethodPost, "/internal/platform/runs/claim", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("claim 状态码 = %d，body=%s", rec.Code, rec.Body.String())
		}
		out := map[string]any{}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("解析响应: %v", err)
		}
		return out
	}

	// 1) 快过期的令牌（30 分钟后过期 < 24h 阈值）：即使未领到 Run 也应返回新令牌。
	shortTok := svc.IssueInternalToken(sess.ID, 30*time.Minute)
	resp1 := callClaim(shortTok)
	newTok, _ := resp1["session_token"].(string)
	if newTok == "" || newTok == shortTok {
		t.Fatalf("剩余不足 24h 应换发新 session_token，实际响应 %v", resp1)
	}
	expNew, ok := platformsession.ExpiresAtFromInternalToken(newTok)
	if !ok || !svc.VerifyInternalToken(newTok, sess.ID) {
		t.Fatalf("新签发的令牌未通过签名/有效期校验")
	}
	if expNew < time.Now().Add(60*time.Hour).Unix() {
		t.Fatalf("新令牌有效期异常: %d", expNew)
	}
	if _, ok := resp1["token_expires_at"]; !ok {
		t.Fatalf("响应缺少 token_expires_at: %v", resp1)
	}

	// 2) 充足有效期令牌（刚签发的 72h 令牌）：不重复下发。
	resp2 := callClaim(newTok)
	if _, exists := resp2["session_token"]; exists {
		t.Fatalf("有效期充足时不应下发新令牌: %v", resp2)
	}
}
