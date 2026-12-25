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

// ProjectMessageAttachment 消息附件摘要（短号 + 会话工作区相对路径）。
type ProjectMessageAttachment struct {
	FileID   string `json:"file_id,omitempty"`
	ImageID  string `json:"image_id,omitempty"`
	FileName string `json:"file_name,omitempty"`
	Path     string `json:"path,omitempty"`
}

// ProjectMessageInfo 聊天检索结果里的一条消息（短引用，不含平台长 ID）。
type ProjectMessageInfo struct {
	MsgID       string                     `json:"msg_id"`
	Group       string                     `json:"group,omitempty"`
	GroupName   string                     `json:"group_name,omitempty"`
	Sender      string                     `json:"sender,omitempty"`
	TS          int64                      `json:"ts"`
	Snippet     string                     `json:"snippet"`
	ReplyTo     string                     `json:"reply_to,omitempty"`
	Attachments []ProjectMessageAttachment `json:"attachments,omitempty"`
}

// MessageSearchFilter search_project_messages 的入参。
type MessageSearchFilter struct {
	Query  string
	Group  string
	From   int64
	To     int64
	Limit  int
	Cursor string
}

// MessageSearchResult search_project_messages 的结果。
type MessageSearchResult struct {
	Messages   []ProjectMessageInfo `json:"messages"`
	Count      int                  `json:"count"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

// MessageContextResult get_message_context 的结果。
type MessageContextResult struct {
	Message ProjectMessageInfo   `json:"message"`
	Before  []ProjectMessageInfo `json:"before"`
	After   []ProjectMessageInfo `json:"after"`
}

// Knowledge 由知识服务实现（消费 state.db 与内容寻址文件库），内嵌 MCP 只负责协议适配。
type Knowledge interface {
	ListFiles(ctx context.Context, scope KnowledgeScope, group string, limit int) ([]ProjectFileInfo, error)
	SearchFiles(ctx context.Context, scope KnowledgeScope, query string, limit int) ([]ProjectFileInfo, error)
	ReadFile(ctx context.Context, scope KnowledgeScope, fileID, mode string, maxChars int) (ProjectFileContent, error)
	SearchMessages(ctx context.Context, scope KnowledgeScope, filter MessageSearchFilter) (MessageSearchResult, error)
	GetMessageContext(ctx context.Context, scope KnowledgeScope, messageID string, before, after int) (MessageContextResult, error)
	ReadImage(ctx context.Context, scope KnowledgeScope, imageID string) (data []byte, mime string, err error)
}

const knowledgeScopeProps = `
  "scope": {"type":"string","description":"必填：会话身份短号——根会话传 r<id>（如 r3），子代理传任务号 t<id>（如 t12）；Go 按它查表解析项目范围并校验"}`

var (
	listProjectFilesSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "group": {"type":"string","description":"可选：传当前会话所属群的短号（如 g12）；只能等于当前 scope 所属群，其他群会被拒绝"},
  "limit": {"type":"integer","description":"最多返回条数，默认 50"}},"required":["scope"]}`)

	searchProjectFilesSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "query": {"type":"string","description":"按文件名 / 发送人 / 来源消息正文检索"},
  "limit": {"type":"integer","description":"最多返回条数，默认 30"}},"required":["scope","query"]}`)

	readProjectFileSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "file_id": {"type":"string","description":"list_project_files 返回的 file_id（数字，可带 f 前缀）"},
  "mode": {"type":"string","enum":["text","meta"],"description":"text 读正文（默认）/ meta 只返回元数据与本地路径"},
  "max_chars": {"type":"integer","description":"最多返回字符数，默认 8000"}},"required":["scope","file_id"]}`)

	searchProjectMessagesSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "query": {"type":"string","description":"可选：按消息正文关键词检索（不区分大小写）；留空表示按时间倒序列出"},
  "group": {"type":"string","description":"可选：传当前会话所属群的短号（如 g12）；只能等于当前 scope 所属群，其他群会被拒绝"},
  "from": {"type":"integer","description":"可选：起始秒级时间戳（含）"},
  "to": {"type":"integer","description":"可选：结束秒级时间戳（含）"},
  "limit": {"type":"integer","description":"最多返回条数，默认 30，上限 100"},
  "cursor": {"type":"string","description":"可选：分页游标（上一页返回的 next_cursor 原样传入）"}},"required":["scope"]}`)

	getMessageContextSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "message_id": {"type":"string","description":"目标消息短号 m<id>（search_project_messages 返回的 msg_id）"},
  "before": {"type":"integer","description":"向前取多少条上下文，默认 10，上限 20"},
  "after": {"type":"integer","description":"向后取多少条上下文，默认 10，上限 20"}},"required":["scope","message_id"]}`)
)

// registerKnowledgeTools 把项目知识工具注册到内嵌 MCP 服务（与 view_image 同端点）。
// 模型看到的工具名带服务器 namespace（如 mcp__good-review__list_project_files）。
func (s *Server) registerKnowledgeTools(server *mcp.Server) {
	server.AddTool(&mcp.Tool{
		Name:        "list_project_files",
		Description: "列出当前 scope 所属群窗口内已收集的群文件（按时间倒序），返回 file_id、文件名、发送人、时间与是否已下载。只需传 scope（会话身份短句柄），不要传 workspace_id / group_id / project_id；不跨群/跨项目。",
		InputSchema: listProjectFilesSchema,
	}, s.handleListProjectFiles)
	server.AddTool(&mcp.Tool{
		Name:        "search_project_files",
		Description: "在当前 scope 所属群窗口的群文件里按文件名、发送人或来源消息正文检索。只需传 scope；不跨群/跨项目。",
		InputSchema: searchProjectFilesSchema,
	}, s.handleSearchProjectFiles)
	server.AddTool(&mcp.Tool{
		Name:        "read_project_file",
		Description: "读取当前 scope 所属群窗口的群文件本地副本：mode=text 返回正文片段（默认最多 8000 字符），mode=meta 只返回元数据与 local_path。只能读本窗口文件，只需传 scope 与 file_id。",
		InputSchema: readProjectFileSchema,
	}, s.handleReadProjectFile)
	server.AddTool(&mcp.Tool{
		Name:        "search_project_messages",
		Description: "检索当前 scope 所属群窗口的历史聊天记录：支持关键词、时间范围与游标分页，按时间倒序返回消息短号、发送人、摘要与附件相对路径（knowledge/...）。只覆盖当前群，不跨群/跨项目；历史聊天/谁说过什么/找某轮讨论优先用本工具；只需传 scope（会话身份短号），不要传 project_id / group_id / workspace_id。",
		InputSchema: searchProjectMessagesSchema,
	}, s.handleSearchProjectMessages)
	server.AddTool(&mcp.Tool{
		Name:        "get_message_context",
		Description: "查看当前 scope 所属群窗口内某条历史消息及其前后相邻消息（含发送人、时间、引用与附件摘要）。目标消息必须属于当前群窗口；message_id 传 search_project_messages 返回的短号 m<id>；只需传 scope。",
		InputSchema: getMessageContextSchema,
	}, s.handleGetMessageContext)
	s.registerDocTools(server)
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
	if msg := s.scopeGuardMessage(ctx, scope.Scope); msg != "" {
		return textResult(msg, true), nil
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
	if msg := s.scopeGuardMessage(ctx, scope.Scope); msg != "" {
		return textResult(msg, true), nil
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
	if msg := s.scopeGuardMessage(ctx, scope.Scope); msg != "" {
		return textResult(msg, true), nil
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

func (s *Server) handleSearchProjectMessages(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.getKnowledge() == nil {
		return textResult("项目知识服务未启用", true), nil
	}
	var args struct {
		KnowledgeScope
		Query  string `json:"query"`
		Group  string `json:"group"`
		From   int64  `json:"from"`
		To     int64  `json:"to"`
		Limit  int    `json:"limit"`
		Cursor string `json:"cursor"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("search_project_messages 入参不是合法 JSON", true), nil
	}
	scope, problem := normalizeKnowledgeScope(args.KnowledgeScope)
	if problem != "" {
		return textResult(problem, true), nil
	}
	if msg := s.scopeGuardMessage(ctx, scope.Scope); msg != "" {
		return textResult(msg, true), nil
	}
	result, err := s.getKnowledge().SearchMessages(ctx, scope, MessageSearchFilter{
		Query:  strings.TrimSpace(args.Query),
		Group:  strings.TrimSpace(args.Group),
		From:   args.From,
		To:     args.To,
		Limit:  args.Limit,
		Cursor: strings.TrimSpace(args.Cursor),
	})
	if err != nil {
		return textResult("检索项目历史消息失败："+err.Error(), true), nil
	}
	return jsonResult(result), nil
}

func (s *Server) handleGetMessageContext(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.getKnowledge() == nil {
		return textResult("项目知识服务未启用", true), nil
	}
	var args struct {
		KnowledgeScope
		MessageID string `json:"message_id"`
		Before    int    `json:"before"`
		After     int    `json:"after"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("get_message_context 入参不是合法 JSON", true), nil
	}
	scope, problem := normalizeKnowledgeScope(args.KnowledgeScope)
	if problem != "" {
		return textResult(problem, true), nil
	}
	if msg := s.scopeGuardMessage(ctx, scope.Scope); msg != "" {
		return textResult(msg, true), nil
	}
	if strings.TrimSpace(args.MessageID) == "" {
		return textResult("message_id 不能为空（应传短号 m<id>）", true), nil
	}
	result, err := s.getKnowledge().GetMessageContext(ctx, scope, strings.TrimSpace(args.MessageID), args.Before, args.After)
	if err != nil {
		return textResult("读取消息上下文失败："+err.Error(), true), nil
	}
	return jsonResult(result), nil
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
