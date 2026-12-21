package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubKnowledge struct {
	imageData []byte
	imageMime string
	imageErr  error
	gotScope  string
	gotImage  string
}

func (s *stubKnowledge) ListFiles(context.Context, KnowledgeScope, string, int) ([]ProjectFileInfo, error) {
	return nil, nil
}
func (s *stubKnowledge) SearchFiles(context.Context, KnowledgeScope, string, int) ([]ProjectFileInfo, error) {
	return nil, nil
}
func (s *stubKnowledge) ReadFile(context.Context, KnowledgeScope, string, string, int) (ProjectFileContent, error) {
	return ProjectFileContent{}, nil
}
func (s *stubKnowledge) SearchMessages(context.Context, KnowledgeScope, MessageSearchFilter) (MessageSearchResult, error) {
	return MessageSearchResult{}, nil
}
func (s *stubKnowledge) GetMessageContext(context.Context, KnowledgeScope, string, int, int) (MessageContextResult, error) {
	return MessageContextResult{}, nil
}
func (s *stubKnowledge) ReadImage(_ context.Context, scope KnowledgeScope, imageID string) ([]byte, string, error) {
	s.gotScope = scope.Scope
	s.gotImage = imageID
	return s.imageData, s.imageMime, s.imageErr
}

func TestViewImageScopeImageID(t *testing.T) {
	stub := &stubKnowledge{imageData: []byte("png"), imageMime: "image/png"}
	server := NewWithKnowledge(FetcherFunc(func(context.Context, string) ([]byte, string, error) {
		t.Fatal("项目图片不应走 url 下载")
		return nil, "", nil
	}), "", stub)
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Name:      ToolName,
		Arguments: json.RawMessage(`{"scope":"r3","image_id":"i8"}`),
	}}
	res, err := server.handleViewImage(context.Background(), req)
	if err != nil {
		t.Fatalf("handleViewImage: %v", err)
	}
	if res.IsError {
		t.Fatalf("不应返回错误：%+v", res.Content)
	}
	if stub.gotScope != "r3" || stub.gotImage != "i8" {
		t.Fatalf("ReadImage 入参 = %q/%q", stub.gotScope, stub.gotImage)
	}
	if len(res.Content) != 1 {
		t.Fatalf("返回内容数量 = %d", len(res.Content))
	}
	img, ok := res.Content[0].(*mcp.ImageContent)
	if !ok || string(img.Data) != "png" || img.MIMEType != "image/png" {
		t.Fatalf("返回图像内容不对：%+v", res.Content[0])
	}

	// 只传 image_id 不传 scope 时应返回可读错误。
	bad := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Name:      ToolName,
		Arguments: json.RawMessage(`{"image_id":"i8"}`),
	}}
	res, err = server.handleViewImage(context.Background(), bad)
	if err != nil || !res.IsError {
		t.Fatalf("缺 scope 应报错：res=%+v err=%v", res, err)
	}
	if txt, ok := res.Content[0].(*mcp.TextContent); !ok || !strings.Contains(txt.Text, "scope") {
		t.Fatalf("错误文案应提示 scope：%+v", res.Content)
	}
}
