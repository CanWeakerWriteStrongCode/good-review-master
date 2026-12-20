package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// KnowledgeScope 项目知识调用的身份：模型侧只传一个本地短号 scope（计划 5.8）——
// 根会话传 r<group_settings.id>（如 r3），子代理传任务号 t<tasks.id>（如 t12）。
// Go 按它查表得到 workspace_id / group_id / project_id 并校验（任务/根会话存在、群仍映射到
// 活跃项目、根会话已绑定），模型不能传 project_id / group_id / workspace_id 等范围参数。
type KnowledgeScope struct {
	Scope string `json:"scope,omitempty"`
}

// ProjectFileInfo 群文件元数据（MCP 返回给模型的最小字段集，短引用、不含平台长 ID）。
type ProjectFileInfo struct {
	FileID     string `json:"file_id"`
	FileName   string `json:"file_name"`
	Mime       string `json:"mime,omitempty"`
	Size       int64  `json:"size,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
	TS         int64  `json:"ts,omitempty"`
	Status     string `json:"status,omitempty"`
	LocalPath  string `json:"local_path,omitempty"`
	MsgRef     string `json:"msg_id,omitempty"` // m<messages.id>
}

// ProjectFileContent 读取群文件本地副本的结果。
type ProjectFileContent struct {
	ProjectFileInfo
	Mode      string `json:"mode,omitempty"`
	Content   string `json:"content,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Knowledge 由知识服务实现（消费 state.db 与内容寻址文件库），内嵌 MCP 只负责协议适配。
type Knowledge interface {
	ListFiles(ctx context.Context, scope KnowledgeScope, group string, limit int) ([]ProjectFileInfo, error)
	SearchFiles(ctx context.Context, scope KnowledgeScope, query string, limit int) ([]ProjectFileInfo, error)
	ReadFile(ctx context.Context, scope KnowledgeScope, fileID, mode string, maxChars int) (ProjectFileContent, error)
}

const knowledgeScopeProps = `
  "scope": {"type":"string","description":"必填：会话身份短号——根会话传 r<id>（如 r3），子代理传任务号 t<id>（如 t12）；Go 按它查表解析项目范围并校验"}`

var (
	listProjectFilesSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "group": {"type":"string","description":"可选：只看某个群的文件，传群短号（如 g12）"},
  "limit": {"type":"integer","description":"最多返回条数，默认 50"}},"required":["scope"]}`)

	searchProjectFilesSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "query": {"type":"string","description":"按文件名 / 发送人 / 来源消息正文检索"},
  "limit": {"type":"integer","description":"最多返回条数，默认 30"}},"required":["scope","query"]}`)

	readProjectFileSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "file_id": {"type":"string","description":"list_project_files 返回的 file_id（数字，可带 f 前缀）"},
  "mode": {"type":"string","enum":["text","meta"],"description":"text 读正文（默认）/ meta 只返回元数据与本地路径"},
  "max_chars": {"type":"integer","description":"最多返回字符数，默认 8000"}},"required":["scope","file_id"]}`)
)

// registerKnowledgeTools 把项目知识工具注册到内嵌 MCP 服务（与 view_image 同端点）。
// 模型看到的工具名带服务器 namespace（如 mcp__good-review__list_project_files）。
func (s *Server) registerKnowledgeTools(server *mcp.Server) {
	server.AddTool(&mcp.Tool{
		Name:        "list_project_files",
		Description: "列出项目群内已收集的群文件（按时间倒序），返回 file_id、文件名、发送人、时间与是否已下载。只需传 scope（会话身份短句柄），不要传 workspace_id / group_id / project_id。",
		InputSchema: listProjectFilesSchema,
	}, s.handleListProjectFiles)
	server.AddTool(&mcp.Tool{
		Name:        "search_project_files",
		Description: "在项目群文件里按文件名、发送人或来源消息正文检索。只需传 scope。",
		InputSchema: searchProjectFilesSchema,
	}, s.handleSearchProjectFiles)
	server.AddTool(&mcp.Tool{
		Name:        "read_project_file",
		Description: "读取项目群文件的本地副本：mode=text 返回正文片段（默认最多 8000 字符），mode=meta 只返回元数据与 local_path。只需传 scope 与 file_id。",
		InputSchema: readProjectFileSchema,
	}, s.handleReadProjectFile)
}

func (s *Server) handleListProjectFiles(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.getKnowledge() == nil {
		return textResult("项目知识服务未启用", true), nil
	}
	var args struct {
		KnowledgeScope
		Group string `json:"group"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("list_project_files 入参不是合法 JSON", true), nil
	}
	scope, problem := normalizeKnowledgeScope(args.KnowledgeScope)
	if problem != "" {
		return textResult(problem, true), nil
	}
	files, err := s.getKnowledge().ListFiles(ctx, scope, strings.TrimSpace(args.Group), args.Limit)
	if err != nil {
		return textResult("列出项目群文件失败："+err.Error(), true), nil
	}
	return jsonResult(map[string]any{"files": files, "count": len(files)}), nil
}

func (s *Server) handleSearchProjectFiles(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.getKnowledge() == nil {
		return textResult("项目知识服务未启用", true), nil
	}
	var args struct {
		KnowledgeScope
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("search_project_files 入参不是合法 JSON", true), nil
	}
	scope, problem := normalizeKnowledgeScope(args.KnowledgeScope)
	if problem != "" {
		return textResult(problem, true), nil
	}
	if strings.TrimSpace(args.Query) == "" {
		return textResult("query 不能为空", true), nil
	}
	files, err := s.getKnowledge().SearchFiles(ctx, scope, strings.TrimSpace(args.Query), args.Limit)
	if err != nil {
		return textResult("检索项目群文件失败："+err.Error(), true), nil
	}
	return jsonResult(map[string]any{"files": files, "count": len(files)}), nil
}

func (s *Server) handleReadProjectFile(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.getKnowledge() == nil {
		return textResult("项目知识服务未启用", true), nil
	}
	var args struct {
		KnowledgeScope
		FileID   string `json:"file_id"`
		Mode     string `json:"mode"`
		MaxChars int    `json:"max_chars"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("read_project_file 入参不是合法 JSON", true), nil
	}
	scope, problem := normalizeKnowledgeScope(args.KnowledgeScope)
	if problem != "" {
		return textResult(problem, true), nil
	}
	if strings.TrimSpace(args.FileID) == "" {
		return textResult("file_id 不能为空", true), nil
	}
	got, err := s.getKnowledge().ReadFile(ctx, scope, strings.TrimSpace(args.FileID), strings.TrimSpace(args.Mode), args.MaxChars)
	if err != nil {
		return textResult("读取项目群文件失败："+err.Error(), true), nil
	}
	return jsonResult(got), nil
}

// normalizeKnowledgeScope 规范空白并校验必填身份；返回错误文案（空 = 通过）。
// 短号与数据库记录的一致性由 Knowledge 服务解析 scope 时校验。
func normalizeKnowledgeScope(scope KnowledgeScope) (KnowledgeScope, string) {
	scope.Scope = strings.TrimSpace(scope.Scope)
	if scope.Scope == "" {
		return scope, "缺少身份：scope 必填（根会话传 r<id>，子代理传任务号 t<id>，取 prompt 里的 scope 值）"
	}
	return scope, ""
}

func jsonResult(v any) *mcp.CallToolResult {
	data, err := json.Marshal(v)
	if err != nil {
		return textResult("结果序列化失败："+err.Error(), true)
	}
	return textResult(string(data), false)
}
