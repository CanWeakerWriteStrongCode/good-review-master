package knowledge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"good-review-master/mcpserver"
	"good-review-master/secretbox"
	"good-review-master/state"
)

const maxPullDocBytes = 50 << 20 // 按需拉取单文件上限 50MB

// ErrPullDocInvalid 入参或目标相对路径不合法（映射 HTTP 400）。
var ErrPullDocInvalid = errors.New("拉取参数不合法")

// ErrPullDocTooLarge 文档超过按需拉取单文件大小上限（映射 HTTP 413）。
var ErrPullDocTooLarge = errors.New("文档超过按需拉取大小上限")

// RepoGitSource 下发给 harness 本机插件用于在 harness 本地执行 git clone/fetch 的仓库源信息。
// 凭据为解密后的明文，仅经带 harness_token 鉴权的内部接口下发给插件进程，绝不进入模型上下文。
type RepoGitSource struct {
	RepoURL    string `json:"repo_url"`
	RepoRef    string `json:"repo_ref,omitempty"`
	RepoPath   string `json:"repo_path,omitempty"`
	CredType   string `json:"cred_type,omitempty"` // token / ssh_key
	Username   string `json:"username,omitempty"`
	Token      string `json:"token,omitempty"`
	PrivateKey string `json:"private_key,omitempty"`
}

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

// RepoGitSourceForScope 校验 scope 后返回项目代码仓库地址、默认引用与解密后的项目级凭据。
func (s *Service) RepoGitSourceForScope(scope mcpserver.KnowledgeScope) (*RepoGitSource, error) {
	resolved, err := s.Resolve(scope)
	if err != nil {
		return nil, err
	}
	project, ok, err := s.store.GetProject(resolved.ProjectID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("项目不存在")
	}
	kc := project.KnowledgeConfig()
	if strings.TrimSpace(kc.RepoURL) == "" {
		return nil, errors.New("当前项目未配置代码仓库（repo_url）；请在项目配置的知识来源里选择代码仓库")
	}
	dec, err := state.DecryptProjectKnowledgeSecrets(kc, secretbox.DeriveKey(s.credentialPassphrase()))
	if err != nil {
		return nil, fmt.Errorf("仓库凭据解密失败：%w", err)
	}
	if err := state.ValidateRepoCredential(dec.RepoURL, dec.RepoCredential); err != nil {
		return nil, err
	}
	out := &RepoGitSource{
		RepoURL:  dec.RepoURL,
		RepoRef:  dec.RepoRef,
		RepoPath: dec.RepoPath,
	}
	if rc := dec.RepoCredential; rc != nil {
		out.CredType = rc.Type
		out.Username = rc.Username
		out.Token = rc.Token
		out.PrivateKey = rc.PrivateKey
	}
	return out, nil
}
