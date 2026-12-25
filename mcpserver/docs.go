package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ProjectDocInfo 对象存储文档元数据（只暴露文档根目录内的相对路径，不暴露 endpoint/bucket 或凭据）。
type ProjectDocInfo struct {
	Path         string `json:"path"` // 相对文档根目录的路径（如 guide/intro.md），read_project_doc 直接传它
	Name         string `json:"name"`
	Size         int64  `json:"size,omitempty"`
	LastModified int64  `json:"last_modified,omitempty"` // 秒级时间戳
	Snippet      string `json:"snippet,omitempty"`       // search_project_docs 正文命中片段
}

// ProjectDocContent read_project_doc 的返回。
type ProjectDocContent struct {
	ProjectDocInfo
	Content   string `json:"content"`
	Truncated bool   `json:"truncated,omitempty"`
}

// DocKnowledge 由 knowledge.Service 实现的云文档只读接口（独立于 Knowledge，兼容旧 stub）。
// 云 harness 不挂载 Go 本地磁盘目录，通过这组 MCP 工具经服务端对象存储接口读取文档。
type DocKnowledge interface {
	ListDocs(ctx context.Context, scope KnowledgeScope, prefix string, limit int) ([]ProjectDocInfo, error)
	SearchDocs(ctx context.Context, scope KnowledgeScope, query string, limit int) ([]ProjectDocInfo, error)
	ReadDoc(ctx context.Context, scope KnowledgeScope, path string, maxChars int) (ProjectDocContent, error)
}

var (
	listProjectDocsSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "prefix": {"type":"string","description":"可选：文档根目录下的相对路径前缀，如 guide/；留空列出全部"},
  "limit": {"type":"integer","description":"最多返回条数，默认 50，上限 200"}},"required":["scope"]}`)

	searchProjectDocsSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "query": {"type":"string","description":"关键词（不区分大小写）：先按文件名/路径匹配，再检索文本类文档正文"},
  "limit": {"type":"integer","description":"最多返回条数，默认 30，上限 100"}},"required":["scope","query"]}`)

	readProjectDocSchema = json.RawMessage(`{"type":"object","properties":{` + knowledgeScopeProps + `,
  "path": {"type":"string","description":"list_project_docs / search_project_docs 返回的 path（相对文档根目录路径）"},
  "max_chars": {"type":"integer","description":"最多返回字符数，默认 12000，上限 50000"}},"required":["scope","path"]}`)
)

func (s *Server) registerDocTools(server *mcp.Server) {
	server.AddTool(&mcp.Tool{
		Name:        "list_project_docs",
		Description: "列出当前 scope 所属项目的云对象存储文档清单（只返回相对路径 path、文件名、大小，不下载正文）。想看具体文件时，把返回的 path 传给本地工具 download_project_doc 下载到当前工作目录后再用本地文件工具读。只需传 scope。",
		InputSchema: listProjectDocsSchema,
	}, s.handleListProjectDocs)
	server.AddTool(&mcp.Tool{
		Name:        "search_project_docs",
		Description: "在当前 scope 所属项目的云对象存储文档中按关键词检索清单（文件名/路径 + 文本片段 snippet，不落盘）。要看完整文件用本地工具 download_project_doc（传返回的 path）下载到本地阅读。只需传 scope 与 query。",
		InputSchema: searchProjectDocsSchema,
	}, s.handleSearchProjectDocs)
	server.AddTool(&mcp.Tool{
		Name:        "read_project_doc",
		Description: "快速预览云文档文本正文（不落盘、按 max_chars 截断，不支持二进制）。需要完整文档、二进制文件或留在本地工作目录的文件副本时，改用本地工具 download_project_doc（传 path）下载后用本地文件工具读取。",
		InputSchema: readProjectDocSchema,
	}, s.handleReadProjectDoc)
}

func (s *Server) docKnowledge() DocKnowledge {
	k := s.getKnowledge()
	if k == nil {
		return nil
	}
	dk, _ := k.(DocKnowledge)
	return dk
}

func (s *Server) handleListProjectDocs(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	dk := s.docKnowledge()
	if dk == nil {
		return textResult("项目文档服务未启用", true), nil
	}
	var args struct {
		KnowledgeScope
		Prefix string `json:"prefix"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("list_project_docs 入参不是合法 JSON", true), nil
	}
	scope, problem := normalizeKnowledgeScope(args.KnowledgeScope)
	if problem != "" {
		return textResult(problem, true), nil
	}
	if msg := s.scopeGuardMessage(ctx, scope.Scope); msg != "" {
		return textResult(msg, true), nil
	}
	docs, err := dk.ListDocs(ctx, scope, strings.TrimSpace(args.Prefix), args.Limit)
	if err != nil {
		return textResult("列出项目云文档失败："+err.Error(), true), nil
	}
	if docs == nil {
		docs = []ProjectDocInfo{}
	}
	return jsonResult(map[string]any{"docs": docs, "count": len(docs)}), nil
}

func (s *Server) handleSearchProjectDocs(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	dk := s.docKnowledge()
	if dk == nil {
		return textResult("项目文档服务未启用", true), nil
	}
	var args struct {
		KnowledgeScope
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("search_project_docs 入参不是合法 JSON", true), nil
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
	docs, err := dk.SearchDocs(ctx, scope, strings.TrimSpace(args.Query), args.Limit)
	if err != nil {
		return textResult("检索项目云文档失败："+err.Error(), true), nil
	}
	if docs == nil {
		docs = []ProjectDocInfo{}
	}
	return jsonResult(map[string]any{"docs": docs, "count": len(docs)}), nil
}

func (s *Server) handleReadProjectDoc(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	dk := s.docKnowledge()
	if dk == nil {
		return textResult("项目文档服务未启用", true), nil
	}
	var args struct {
		KnowledgeScope
		Path     string `json:"path"`
		MaxChars int    `json:"max_chars"`
	}
	if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
		return textResult("read_project_doc 入参不是合法 JSON", true), nil
	}
	scope, problem := normalizeKnowledgeScope(args.KnowledgeScope)
	if problem != "" {
		return textResult(problem, true), nil
	}
	if msg := s.scopeGuardMessage(ctx, scope.Scope); msg != "" {
		return textResult(msg, true), nil
	}
	if strings.TrimSpace(args.Path) == "" {
		return textResult("path 不能为空", true), nil
	}
	got, err := dk.ReadDoc(ctx, scope, strings.TrimSpace(args.Path), args.MaxChars)
	if err != nil {
		return textResult("读取项目云文档失败："+err.Error(), true), nil
	}
	return jsonResult(got), nil
}
