package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"good-review-master/logutil"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolName 内嵌 MCP 服务提供给 agent 的「看图」工具名。
const ToolName = "view_image"

// toolSchema view_image 的入参 JSON Schema：项目图片用 scope + image_id（本地副本，
// 服务端校验图片属于当前 scope 对应群窗口）；兼容旧调用可传 url。
const toolSchema = `{"type":"object","properties":{"scope":{"type":"string","description":"项目图片必填：会话身份短号（根会话 r<id> / 子代理任务号 t<id>）"},"image_id":{"type":"string","description":"项目图片必填：图片短号 i<id>（manifest 或 search_project_messages 附件里的 image_id）"},"url":{"type":"string","description":"兼容旧调用：要查看的平台图片地址（项目图片不要传 url）"}}}`

const toolDescriptionText = "查看图片内容。一次只能看一张。查看项目资料图片优先读取当前群窗口 knowledge/images/ 下的本地文件；若当前客户端不能读本地图片，则传 scope（会话身份短号）与 image_id（图片短号 i<id>）调用本工具，服务端校验图片属于当前 scope 对应群窗口后返回本地副本。兼容旧调用可传 url。"

// Server 进程内嵌 MCP 服务端：只监听 127.0.0.1，供本机 agent（mcpclient）连回调用 view_image。
// token 非空时所有请求要求 Authorization: Bearer <token>（可选鉴权，防止误暴露被白嫖）。
// 【未来外开放口】对外暴露需参数化监听地址/固定端口 + view_image 下载域名白名单（防 SSRF） + 建议反代 TLS；
// 当前定位为 loopback 自用，start 固定绑 127.0.0.1:0。
type Server struct {
	fetcher   Fetcher
	token     string
	knowledge Knowledge
	handler   http.Handler

	mu       sync.Mutex
	httpSrv  *http.Server
	baseAddr string
}

// New 构造内嵌 MCP 服务端。fetcher 传 nil 时用默认下载器。
func New(fetcher Fetcher, token string) *Server {
	return NewWithKnowledge(fetcher, token, nil)
}

// NewWithKnowledge 构造内嵌 MCP 服务端并挂上项目知识工具（与 view_image 同端点）。
func NewWithKnowledge(fetcher Fetcher, token string, knowledge Knowledge) *Server {
	if fetcher == nil {
		fetcher = DefaultFetcher()
	}
	s := &Server{fetcher: fetcher, token: token, knowledge: knowledge}

	server := mcp.NewServer(&mcp.Implementation{Name: "good-review", Version: "0.1.0"}, nil)
	server.AddTool(&mcp.Tool{
		Name:        ToolName,
		Description: toolDescriptionText,
		InputSchema: json.RawMessage(toolSchema),
	}, s.handleViewImage)
	s.registerKnowledgeTools(server)

	streamable := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	s.handler = streamable
	return s
}

// Handler 返回带可选 Bearer 鉴权的 streamable HTTP handler（挂到 /mcp）。
func (s *Server) Handler() http.Handler {
	return s.bearerWrap(s.handler)
}

// Start 在 127.0.0.1 的随机端口启动 HTTP 服务，返回实际地址（http://127.0.0.1:port/mcp）。
func (s *Server) Start() (string, error) {
	return s.StartAt("")
}

// StartAt 在指定监听地址启动（空则 127.0.0.1:0 随机端口）；
// harness 通过固定地址连内嵌 MCP 读项目知识，所以对接时传 harness.mcp_listen_addr。
func (s *Server) StartAt(addr string) (string, error) {
	if strings.TrimSpace(addr) == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.httpSrv = &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	s.baseAddr = "http://" + ln.Addr().String()
	s.mu.Unlock()

	go func() {
		if err := s.httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logutil.Error("内嵌 MCP 服务端退出异常", "err", err)
		}
	}()
	return s.baseAddr + "/mcp", nil
}

// SetKnowledge 在启动后注入项目知识后端（app 在拿到 workspaces 的 state store 后调用）。
// 工具始终注册，未注入时调用会返回"项目知识服务未启用"。
func (s *Server) SetKnowledge(k Knowledge) {
	s.mu.Lock()
	s.knowledge = k
	s.mu.Unlock()
}

// Addr 返回启动后的 /mcp 地址（未启动返回空）。
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.baseAddr + "/mcp"
}

// Close 关闭内嵌 HTTP 服务。
func (s *Server) Close() error {
	s.mu.Lock()
	hs := s.httpSrv
	s.httpSrv = nil
	s.mu.Unlock()
	if hs == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return hs.Shutdown(ctx)
}

// handleViewImage 执行 view_image：下载 url → 返回 ImageContent。
// 失败时返回文本错误给模型看（模型可换图或放弃），不向上抛。
func (s *Server) getKnowledge() Knowledge {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.knowledge
}

func (s *Server) handleViewImage(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var args struct {
		URL     string `json:"url"`
		Scope   string `json:"scope"`
		ImageID string `json:"image_id"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("看图失败：入参不是合法 JSON", true), nil
	}
	scope := strings.TrimSpace(args.Scope)
	imageID := strings.TrimSpace(args.ImageID)
	if scope != "" || imageID != "" {
		if s.getKnowledge() == nil {
			return textResult("项目知识服务未启用", true), nil
		}
		if scope == "" || imageID == "" {
			return textResult("看图失败：查看项目图片需要同时传 scope 与 image_id", true), nil
		}
		data, mime, err := s.getKnowledge().ReadImage(ctx, KnowledgeScope{Scope: scope}, imageID)
		if err != nil {
			return textResult("看图失败："+err.Error(), true), nil
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.ImageContent{Data: data, MIMEType: mime}},
		}, nil
	}
	url := strings.TrimSpace(args.URL)
	if url == "" {
		return textResult("看图失败：缺少图片参数，请传 scope + image_id（项目图片）或 url（兼容旧调用）", true), nil
	}

	data, mime, err := s.fetcher.FetchImage(ctx, url)
	if err != nil {
		return textResult("看图失败："+err.Error(), true), nil
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.ImageContent{Data: data, MIMEType: mime}},
	}, nil
}

// bearerWrap 可选鉴权：token 为空则不校验；否则要求 Authorization: Bearer <token>。
func (s *Server) bearerWrap(next http.Handler) http.Handler {
	token := strings.TrimSpace(s.token)
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Authorization"), "Bearer "+token) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":-32001,"message":"unauthorized"},"id":null}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// textResult 构造纯文本（可带 isError）的工具结果。
func textResult(text string, isErr bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: isErr,
	}
}
