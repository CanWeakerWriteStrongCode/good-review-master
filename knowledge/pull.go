package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"good-review-master/mcpserver"
)

const maxPullDocBytes = 50 << 20 // 按需拉取单文件上限 50MB

// ErrPullDocInvalid 入参或目标相对路径不合法（映射 HTTP 400）。
var ErrPullDocInvalid = errors.New("拉取参数不合法")

// ErrPullDocTooLarge 文档超过按需拉取单文件大小上限（映射 HTTP 413）。
var ErrPullDocTooLarge = errors.New("文档超过按需拉取大小上限")

// validatePulledRelPath 在 cleanDocSubPath 基础上增加本地文件系统（含 Windows NTFS）安全约束。
func validatePulledRelPath(p string) (string, error) {
	cleaned, err := cleanDocSubPath(p, false)
	if err != nil {
		return "", fmt.Errorf("%w：%s", ErrPullDocInvalid, err.Error())
	}
	for _, seg := range strings.Split(cleaned, "/") {
		lower := strings.ToLower(seg)
		if seg == ".git" || strings.Contains(seg, ":") || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return "", fmt.Errorf("%w：路径段 %q 不适合落盘到本地文件系统", ErrPullDocInvalid, seg)
		}
		base := strings.SplitN(lower, ".", 2)[0]
		switch base {
		case "con", "prn", "aux", "nul", "com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9",
			"lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9":
			return "", fmt.Errorf("%w：路径段 %q 是系统保留名", ErrPullDocInvalid, seg)
		}
	}
	return cleaned, nil
}

// DownloadDocForScope 按 scope 校验项目与云存储配置后，从对象存储拉取单个对象字节供下载端落盘。
// 返回字节内容与内容的 SHA256 十六进制摘要；凭据只在 Go 内存中使用。
func (s *Service) DownloadDocForScope(ctx context.Context, scope mcpserver.KnowledgeScope, docPath string) ([]byte, string, error) {
	cleaned, err := validatePulledRelPath(docPath)
	if err != nil {
		return nil, "", err
	}
	client, st, err := s.docClientForScope(scope)
	if err != nil {
		return nil, "", err
	}
	fullKey := st.EffectivePrefix() + cleaned
	data, err := client.GetObject(ctx, fullKey, maxPullDocBytes)
	if err != nil {
		msg := err.Error()
		if strings.Contains(msg, "超过上限") {
			return nil, "", fmt.Errorf("%w：单文件不能超过 50MB", ErrPullDocTooLarge)
		}
		return nil, "", err
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]), nil
}
