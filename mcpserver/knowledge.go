package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// KnowledgeScope 项目知识调用的范围与调用方身份（全部在 Go 侧对照数据库校验）：
//   - 子代理：task_id + subagent_id（tasks.external_id）+ workspace_id + group_id + project_id；
//   - 根会话：root_session_id（group_settings.harness_session_id）+ workspace_id + group_id + project_id。
//
// 模型不能靠伪造参数越权读别的项目：任何一项与数据库记录对不上都会被 ResolveProject 拒绝。
type KnowledgeScope struct {
	TaskID        string `json:"task_id,omitempty"`
	SubagentID    string `json:"subagent_id,omitempty"`
	RootSessionID string `json:"root_session_id,omitempty"`
	WorkspaceID   string `json:"workspace_id,omitempty"`
	GroupID       string `json:"group_id,omitempty"`
	ProjectID     string `json:"project_id,omitempty"`
}

// ProjectFileInfo 群文件元数据（MCP 返回给模型的最小字段集）。
type ProjectFileInfo struct {
	FileID     string `json:"file_id"`
	FileName   string `json:"file_name"`
	Mime       string `json:"mime,omitempty"`
	Size       int64  `json:"size,omitempty"`
	SHA256     string `json:"sha256,omitempty"`
	Workspace  string `json:"workspace_id,omitempty"`
	GroupID    string `json:"group_id,omitempty"`
	MessageID  string `json:"message_id,omitempty"`
	SenderID   string `json:"sender_id,omitempty"`
	SenderName string `json:"sender_name,omitempty"`
	TS         int64  `json:"ts,omitempty"`
	Status     string `json:"status,omitempty"`
	LocalPath  string `json:"local_path,omitempty"`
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
  "workspace_id": {"type":"string","description":"必填：机器人账号 workspace_id"},
  "group_id": {"type":"string","description":"必填：群 group_id"},
  "project_id": {"type":"string","description":"必填：项目 project_id，必须与群当前映射的活跃项目一致"},
  "task_id": {"type":"string","description":"子代理必填：所属任务 task_id（与 subagent_id 一起传，MCP 对照数据库校验）"},
  "subagent_id": {"type":"string","description":"子代理必填：派发时分配的子代理身份 ID（必须等于任务记录的 external_id）"},
  "root_session_id": {"type":"string","description":"根会话必填（子代理不要传）：群窗口根会话 session_id（必须等于 group_settings.harness_session_id）"}`

var (
	listProjectFilesSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "group": {"type":"string","description":"可选：只列某个群的文件"},
  "limit": {"type":"integer","description":"最多返回条数，默认 50"}}}`)

	searchProjectFilesSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "query": {"type":"string","description":"按文件名 / 发送人 / 平台文件 ID / 来源消息正文检索"},
  "limit": {"type":"integer","description":"最多返回条数，默认 30"}},"required":["query"]}`)

	readProjectFileSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "file_id": {"type":"string","description":"list_project_files 返回的 file_id"},
  "mode": {"type":"string","enum":["text","meta"],"description":"text 读正文（默认）/ meta 只返回元数据与本地路径"},
  "max_chars": {"type":"integer","description":"最多返回字符数，默认 8000"}},"required":["file_id"]}`)
)

// registerKnowledgeTools 把项目知识工具注册到内嵌 MCP 服务（与 view_image 同端点）。
// 模型看到的工具名带服务器 namespace（如 mcp__good-review__list_project_files）。
func (s *Server) registerKnowledgeTools(server *mcp.Server) {
	server.AddTool(&mcp.Tool{
		Name:        "list_project_files",
		Description: "列出项目群内已收集的群文件（按时间倒序），返回 file_id、文件名、发送人、时间与是否已下载。",
		InputSchema: listProjectFilesSchema,
	}, s.handleListProjectFiles)
	server.AddTool(&mcp.Tool{
		Name:        "search_project_files",
		Description: "在项目群文件里按文件名、发送人、平台文件 ID 或来源消息正文检索。",
		InputSchema: searchProjectFilesSchema,
	}, s.handleSearchProjectFiles)
	server.AddTool(&mcp.Tool{
		Name:        "read_project_file",
		Description: "读取项目群文件的本地副本：mode=text 返回正文片段（默认最多 8000 字符），mode=meta 只返回元数据与 local_path。",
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

// normalizeKnowledgeScope 规范空白并校验必填范围/身份字段；返回错误文案（空 = 通过）。
// 各字段与数据库记录的一致性由 Knowledge.ResolveProject 进一步校验。
func normalizeKnowledgeScope(scope KnowledgeScope) (KnowledgeScope, string) {
	scope.WorkspaceID = strings.TrimSpace(scope.WorkspaceID)
	scope.GroupID = strings.TrimSpace(scope.GroupID)
	scope.ProjectID = strings.TrimSpace(scope.ProjectID)
	scope.TaskID = strings.TrimSpace(scope.TaskID)
	scope.SubagentID = strings.TrimSpace(scope.SubagentID)
	scope.RootSessionID = strings.TrimSpace(scope.RootSessionID)
	if scope.WorkspaceID == "" || scope.GroupID == "" || scope.ProjectID == "" {
		return scope, "缺少范围：workspace_id、group_id、project_id 均为必填"
	}
	if scope.TaskID != "" || scope.SubagentID != "" {
		if scope.TaskID == "" || scope.SubagentID == "" {
			return scope, "子代理查询必须同时传 task_id 与 subagent_id"
		}
		return scope, ""
	}
	if scope.RootSessionID == "" {
		return scope, "缺少身份：子代理传 task_id + subagent_id；根会话传 root_session_id"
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
