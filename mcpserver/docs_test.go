package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubDocKnowledge struct {
	*stubKnowledge
	gotScope KnowledgeScope
	lastPath string
}

func (s *stubDocKnowledge) ListDocs(_ context.Context, scope KnowledgeScope, _ string, _ int) ([]ProjectDocInfo, error) {
	s.gotScope = scope
	return []ProjectDocInfo{{Path: "a.md", Name: "a.md", Size: 10}}, nil
}

func (s *stubDocKnowledge) SearchDocs(_ context.Context, scope KnowledgeScope, query string, _ int) ([]ProjectDocInfo, error) {
	s.gotScope = scope
	s.lastPath = query
	return []ProjectDocInfo{{Path: "a.md", Name: "a.md", Snippet: "hit"}}, nil
}

func (s *stubDocKnowledge) ReadDoc(_ context.Context, scope KnowledgeScope, path string, _ int) (ProjectDocContent, error) {
	s.gotScope = scope
	s.lastPath = path
	return ProjectDocContent{
		ProjectDocInfo: ProjectDocInfo{Path: path, Name: "a.md"},
		Content:        "hello doc",
	}, nil
}

func textOfResult(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); ok {
		return tc.Text
	}
	return ""
}

func Test云文档MCPTools(t *testing.T) {
	stub := &stubDocKnowledge{stubKnowledge: &stubKnowledge{}}
	s := &Server{knowledge: stub}

	res, err := s.handleListProjectDocs(context.Background(), &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: "list_project_docs", Arguments: []byte(`{"scope":"r3"}`)},
	})
	if err != nil || res.IsError || !strings.Contains(textOfResult(res), `"path":"a.md"`) {
		t.Fatalf("list_project_docs 失败：%v %+v", err, res)
	}
	if stub.gotScope.Scope != "r3" {
		t.Fatalf("scope 未透传：%+v", stub.gotScope)
	}

	res, err = s.handleReadProjectDoc(context.Background(), &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: "read_project_doc", Arguments: []byte(`{"scope":"t12","path":"a.md"}`)},
	})
	if err != nil || res.IsError || !strings.Contains(textOfResult(res), "hello doc") || stub.lastPath != "a.md" {
		t.Fatalf("read_project_doc 失败：%v %+v", err, res)
	}

	// 缺少 scope 被拒
	res, err = s.handleSearchProjectDocs(context.Background(), &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Name: "search_project_docs", Arguments: []byte(`{"query":"abc"}`)},
	})
	if err != nil || !res.IsError {
		t.Fatalf("缺少 scope 应返回工具错误：%v %+v", err, res)
	}
}
