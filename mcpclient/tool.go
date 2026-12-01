package mcpclient

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"

	"good-review-master/llm"
	"good-review-master/logutil"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// buildTransport 按配置构造 MCP 传输层。
//
// stdio 子进程绑在 m.lifetime 上，而不是调用方那次操作（握手/拉清单）的超时 ctx：
// exec.CommandContext 在 ctx 取消时会杀掉进程，而操作 ctx 是用完即取消的，
// 绑它等于"刚连上就把子进程杀了"（会话看着还在，工具调用必然失败）。
// 子进程的终止只有两个来源：Close 里取消 lifetime，或 Close 里 session.Close()
// 走 SDK 的优雅关闭（关 stdin → 子进程自己退 → 超时才 SIGTERM/SIGKILL）。
func (s *serverConn) buildTransport() (mcp.Transport, error) {
	switch s.cfg.Transport {
	case "stdio":
		cmd := exec.CommandContext(s.mgr.lifetime, s.cfg.Command, s.cfg.Args...)
		cmd.Env = s.stdioEnv()
		// stdout 是 JSON-RPC 通道，绝不能占用；stderr 是子进程日志，转进本项目日志
		if pipe, err := cmd.StderrPipe(); err == nil {
			go scanStderr(s.cfg.Name, pipe)
		}
		return &mcp.CommandTransport{Command: cmd}, nil

	case "http":
		return &mcp.StreamableClientTransport{
			Endpoint:   s.cfg.URL,
			HTTPClient: authHTTPClient(s.cfg.Token),
		}, nil

	case "sse":
		// 老式 SSE 传输（2024-11-05 规范），部分存量 MCP 服务只支持这个
		return &mcp.SSEClientTransport{
			Endpoint:   s.cfg.URL,
			HTTPClient: authHTTPClient(s.cfg.Token),
		}, nil
	}
	return nil, fmt.Errorf("不支持的 transport: %q", s.cfg.Transport)
}

// stdioEnv 构造子进程环境：当前进程环境 + 配置 env。
// open-websearch 额外拿到托管的 Playwright 模块路径；用户显式配置（配置或父进程环境）
// 优先，绝不覆盖。
func (s *serverConn) stdioEnv() []string {
	env := s.cfg.Env
	if s.mgr.playwrightDir != "" && serverNeedsPlaywright(s.cfg) &&
		env["PLAYWRIGHT_MODULE_PATH"] == "" && os.Getenv("PLAYWRIGHT_MODULE_PATH") == "" {
		merged := make(map[string]string, len(env)+1)
		for k, v := range env {
			merged[k] = v
		}
		merged["PLAYWRIGHT_MODULE_PATH"] = s.mgr.playwrightDir
		env = merged
	}
	return append(os.Environ(), envPairs(env)...)
}

// envPairs 把 map 展开成 KEY=VALUE 列表。按 key 排序，保证同一份配置每次拉起子进程的环境一致。
func envPairs(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	pairs := make([]string, 0, len(keys))
	for _, k := range keys {
		pairs = append(pairs, k+"="+env[k])
	}
	return pairs
}

// stderrBlockMax 单个 stderr 块的上限：正常转储几十 KB，超过这个量说明子进程在刷屏，
// 截断后继续读，避免把整块内容无限堆在内存里。
const stderrBlockMax = 256 * 1024

// scanStderr 把 MCP 子进程的 stderr 收进本项目 Debug 日志。
//
// 子进程常常把整个错误对象（Node 的 util.inspect 输出）打到 stderr：
// 一次请求失败就能展开成上百行 Symbol(...)/_header/... 的转储。
// 逐行落日志会让一次失败变成上百条日志；这里把“顶格行 + 后续缩进续行”合并成一块，
// 一次性打成一条（内容不丢），既保留完整现场又不再逐行刷屏。
func scanStderr(serverName string, r io.ReadCloser) {
	defer r.Close()
	readStderrBlocks(r, func(block string) {
		logutil.Debug("MCP 子进程日志", "server", serverName, "line", block)
	})
}

// readStderrBlocks 按“日志块”读取 stderr：顶格行开启新块，缩进行并入当前块；
// 下一个顶格行到来或流结束时，把上一块整块交给 emit。
//
// util.inspect 的续行（对象字段、Symbol(...)、栈帧）都带缩进；
// 真正的日志/错误摘要顶格，所以这个边界足够稳。
func readStderrBlocks(r io.Reader, emit func(block string)) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var block strings.Builder
	flush := func() {
		if block.Len() == 0 {
			return
		}
		emit(block.String())
		block.Reset()
	}
	for scanner.Scan() {
		raw := strings.TrimRight(scanner.Text(), "\r")
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if !stderrContinuation(raw) {
			flush()
		}
		if block.Len() > 0 {
			block.WriteByte('\n')
		}
		block.WriteString(raw)
		if block.Len() >= stderrBlockMax {
			block.WriteString("\n…（转储过长，已截断）")
			flush()
		}
	}
	flush()
}

// stderrContinuation 判断这一行是不是多行对象转储的续行（带缩进）。
func stderrContinuation(raw string) bool {
	return strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t")
}

// authHTTPClient 构造带可选 Bearer Token 的 HTTP 客户端。
// SDK 的 Streamable/SSE 传输没有暴露 header 注入入口，包一层 RoundTripper 最稳。
// 注意不设 Client.Timeout：streamable HTTP 会挂长连 SSE 流，客户端级超时会把它掐断，
// 超时统一交给每次调用的 ctx 控制。
func authHTTPClient(token string) *http.Client {
	base := http.DefaultTransport.(*http.Transport).Clone()
	if strings.TrimSpace(token) == "" {
		return &http.Client{Transport: base}
	}
	return &http.Client{Transport: authRoundTripper{base: base, token: strings.TrimSpace(token)}}
}

// authRoundTripper 给每个请求补 Authorization 头（调用方已显式设置时不覆盖）
type authRoundTripper struct {
	base  http.RoundTripper
	token string
}

func (rt authRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Header.Get("Authorization") == "" {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+rt.token)
	}
	return rt.base.RoundTrip(req)
}

// sanitizeToolName 把 MCP 工具名规整成 OpenAI function name 允许的字符集（^[a-zA-Z0-9_-]{1,64}$）。
// 很多 MCP 服务的工具名带点号、斜杠甚至中文，不规整会被模型服务商直接拒掉整个请求。
func sanitizeToolName(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := strings.Trim(b.String(), "_-")
	if out == "" {
		return "tool"
	}
	if len(out) > 64 {
		out = strings.TrimRight(out[:64], "_-")
	}
	return out
}

// marshalInputSchema 把 MCP 工具的 inputSchema 序列化成原始 JSON，直接透传给
// OpenAI 的 function.parameters。服务端没给 schema 时补一个空对象 schema，
// 否则 parameters 会变成 null 被模型服务商拒掉。
func marshalInputSchema(schema any) json.RawMessage {
	if schema == nil {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	raw, err := json.Marshal(schema)
	if err != nil || len(raw) == 0 || string(raw) == "null" {
		logutil.Debug("MCP 工具 inputSchema 无法序列化，回退空 schema", "err", err)
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return raw
}

// sortTools 按工具名字典序原地排序。
// 排序是快照稳定性的关键：map 遍历顺序随机，不排序会导致每次重建快照下发的
// tools 字段字节序不同，直接击穿大模型的 prefix cache，把命中价变成未命中价。
func sortTools(tools []llm.Tool) {
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
}

// maxToolDescriptionRune 是单个工具描述下发给大模型的上限（按 rune 计）。
// MCP 服务端常把 Python docstring 原样暴露：Args 段落重复了 inputSchema 已经表达的信息，
// ctx 之类的内部参数对模型没有意义，却会按 token 计费并挤占系统提示的空间。
const maxToolDescriptionRune = 400

// sanitizeToolDescription 把 MCP 工具描述收敛成给模型看的样子：
//   - 截掉 Args:/Arguments:/Parameters: 之后的参数说明；
//   - 丢掉提到 MCP context / ctx 的内部行；
//   - 压缩空白，按整段拼接；整段放不下就停，不留半句话；
//   - 以 Note: 开头的安全提示始终保留，不占上限。
//
// 规则必须是确定性的：同样的输入永远得到同样的输出，否则 tools 字段抖动会击穿 prefix cache。
func sanitizeToolDescription(desc string) string {
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return ""
	}

	var paragraphs []string
	var current []string
	flush := func() {
		if len(current) > 0 {
			paragraphs = append(paragraphs, strings.Join(current, " "))
			current = nil
		}
	}

collect:
	for _, line := range strings.Split(desc, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			flush()
			continue
		}
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "args:"),
			strings.HasPrefix(lower, "arguments:"),
			strings.HasPrefix(lower, "parameters:"):
			break collect
		case strings.HasPrefix(lower, "ctx:"), strings.Contains(lower, "mcp context"):
			continue
		}
		current = append(current, line)
	}
	flush()

	out := make([]string, 0, len(paragraphs))
	used := 0
	for _, paragraph := range paragraphs {
		paragraph = strings.TrimSpace(paragraph)
		if paragraph == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(paragraph), "note:") {
			out = append(out, paragraph)
			used += len([]rune(paragraph))
			continue
		}
		if used >= maxToolDescriptionRune {
			continue
		}
		size := len([]rune(paragraph))
		if used+size > maxToolDescriptionRune {
			// 首段就超长时按句子边界截一段；后面的段落整段放不下就丢掉。
			if used > 0 {
				continue
			}
			paragraph = truncateDescription(paragraph, maxToolDescriptionRune)
			if paragraph == "" {
				continue
			}
			size = len([]rune(paragraph))
		}
		out = append(out, paragraph)
		used += size
	}
	return strings.Join(out, " ")
}

// truncateDescription 按句子边界把描述截到 limit 个 rune；找不到句末标点就退到词边界。
func truncateDescription(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	cut := runes[:limit]
	for i := len(cut) - 1; i > 0; i-- {
		switch cut[i] {
		case '.', '。', '!', '！', '?', '？', ';', '；':
			return strings.TrimSpace(string(cut[:i+1]))
		}
	}
	for i := len(cut) - 1; i > 0; i-- {
		if cut[i] == ' ' || cut[i] == ',' || cut[i] == '，' {
			return strings.TrimSpace(string(cut[:i]))
		}
	}
	return strings.TrimSpace(string(cut))
}

// flattenContent 把 MCP 返回的多段 Content 拍平成纯文本，并回报服务端是否标记了 isError。
// 非文本内容（图片/音频/资源链接）转成一行占位说明，避免把二进制塞进大模型上下文。
func flattenContent(res *mcp.CallToolResult) (string, bool) {
	if res == nil {
		return "", false
	}
	var parts []string
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcp.TextContent:
			if v != nil {
				parts = append(parts, v.Text)
			}
		case *mcp.EmbeddedResource:
			if v != nil {
				parts = append(parts, flattenResource(v.Resource))
			}
		case nil:
			continue
		default:
			parts = append(parts, fmt.Sprintf("[非文本内容（%T）已省略]", c))
		}
	}
	// 只有结构化输出的工具不带 Content，这时把 StructuredContent 序列化出来给模型看
	if len(parts) == 0 && res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			parts = append(parts, string(raw))
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if text == "" {
		text = "（工具无返回内容）"
	}
	return text, res.IsError
}

// flattenWithImages 同 flattenContent，但额外把 MCP 返回里的 ImageContent 原样带出
// （不转占位文本），供 agent「看图」把图片回传给视觉模型。Text 部分照常拍平。
func flattenWithImages(res *mcp.CallToolResult) (string, bool, []llm.Image) {
	if res == nil {
		return "", false, nil
	}
	var parts []string
	var imgs []llm.Image
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcp.TextContent:
			if v != nil {
				parts = append(parts, v.Text)
			}
		case *mcp.EmbeddedResource:
			if v != nil {
				parts = append(parts, flattenResource(v.Resource))
			}
		case *mcp.ImageContent:
			if v != nil && len(v.Data) > 0 {
				imgs = append(imgs, llm.Image{Data: v.Data, MIMEType: v.MIMEType})
			}
		case nil:
			continue
		default:
			parts = append(parts, fmt.Sprintf("[非文本内容（%T）已省略]", c))
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		if raw, err := json.Marshal(res.StructuredContent); err == nil {
			parts = append(parts, string(raw))
		}
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if text == "" && len(imgs) == 0 {
		text = "（工具无返回内容）"
	}
	return text, res.IsError, imgs
}

// flattenResource 把嵌入资源转成文本：文本资源直接取内容，二进制资源只报大小
func flattenResource(rc *mcp.ResourceContents) string {
	if rc == nil {
		return "[空资源]"
	}
	if rc.Text != "" {
		return rc.Text
	}
	if len(rc.Blob) > 0 {
		mime := rc.MIMEType
		if mime == "" {
			mime = "application/octet-stream"
		}
		return fmt.Sprintf("[二进制资源 %s，%s，%d 字节，内容已省略]", rc.URI, mime, len(rc.Blob))
	}
	return fmt.Sprintf("[空资源 %s]", rc.URI)
}
