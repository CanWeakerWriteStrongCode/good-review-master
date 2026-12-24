package state

// 项目知识配置里代码仓库字段的校验：repo_url 只接受标准 git 能识别的写法，
// 统一由 git CLI 拉取，不做平台适配器。校验同时用于管理端保存与 worker 同步前自检。

import (
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

const (
	// MaxRepoURLLength repo_url 长度上限。
	MaxRepoURLLength = 512
	// MaxRepoRefLength 分支/标签/提交引用长度上限。
	MaxRepoRefLength = 256
	// MaxRepoPathLength repo_path 长度上限。
	MaxRepoPathLength = 256
	// MaxRepoTokenLength HTTPS Token/密码长度上限。
	MaxRepoTokenLength = 4096
	// MaxRepoPrivateKeyLength SSH 私钥长度上限。
	MaxRepoPrivateKeyLength = 16384
	// MaxRepoUsernameLength 仓库鉴权用户名长度上限。
	MaxRepoUsernameLength = 128
)

// 代码仓库鉴权方式。
const (
	RepoCredentialTypeToken  = "token"
	RepoCredentialTypeSSHKey = "ssh_key"
)

// DefaultRepoTokenUsername HTTPS Token 模式未填用户名时的默认值（GitHub / GitLab / Gitea 均可用）。
const DefaultRepoTokenUsername = "oauth2"

var (
	scpRepoPattern   = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[^\s]+$`)
	drivePathPattern = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
)

// ValidateRepoURL 校验代码仓库地址；空串表示未配置，返回 nil。
//
// 允许：
//   - https:// / http:// / ssh:// / file://（git:// 不支持，提示改用 https/ssh）
//   - SCP 风格 git@host:path
//   - 本机绝对路径（如 /srv/repo 或 D:/repo 或 D:\repo）
//
// 拒绝：空白、换行、控制字符、明显命令注入字符、URL 内嵌密码/token、相对路径。
func ValidateRepoURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > MaxRepoURLLength {
		return fmt.Errorf("repo_url 长度不能超过 %d 个字符", MaxRepoURLLength)
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return errors.New("repo_url 不能包含空白、换行或控制字符")
		}
		if strings.ContainsRune(";|&$`<>\"'(){}", r) {
			return fmt.Errorf("repo_url 包含不支持的字符 %q", r)
		}
	}
	if strings.HasPrefix(raw, "-") {
		return errors.New("repo_url 不能以 - 开头")
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "git://") {
		return errors.New("repo_url 不支持 git:// 协议，请改用 https:// 或 ssh://（私有仓库请配置 Token 或 SSH 私钥）")
	}
	for _, scheme := range []string{"https://", "http://", "ssh://", "file://"} {
		if !strings.HasPrefix(lower, scheme) {
			continue
		}
		parsed, err := url.Parse(raw)
		if err != nil {
			return fmt.Errorf("repo_url 不是合法 URL：%w", err)
		}
		if parsed.Scheme == "file" {
			if parsed.User != nil {
				return errors.New("repo_url 不能包含用户名或密码/token")
			}
			if parsed.Path == "" && parsed.Host == "" {
				return errors.New("repo_url 的 file:// 地址缺少路径")
			}
			return nil
		}
		if parsed.Host == "" {
			return errors.New("repo_url 缺少主机名")
		}
		if strings.Trim(parsed.Path, "/") == "" {
			return errors.New("repo_url 缺少仓库路径")
		}
		if parsed.User != nil {
			if _, hasPassword := parsed.User.Password(); hasPassword {
				return errors.New("repo_url 不能包含明文密码/token，请使用系统 git credential helper 或 ssh-agent")
			}
			if parsed.Scheme != "ssh" {
				return errors.New("repo_url 不能内嵌用户名/token（私有仓库请用 git credential helper；SSH 仅支持 ssh://git@host/path）")
			}
		}
		return nil
	}
	if scpRepoPattern.MatchString(raw) {
		return nil
	}
	// POSIX 绝对路径在 Windows 上 filepath.IsAbs 返回 false，这里显式按前导 / 识别。
	if filepath.IsAbs(raw) || drivePathPattern.MatchString(raw) || strings.HasPrefix(raw, "/") {
		return nil
	}
	return errors.New("repo_url 只支持 https://、http://、ssh://、file://、git@host:path 或本机绝对路径（git:// 请改用 https 或 ssh）")
}

// ValidateRepoRef 校验可选的分支/标签/提交引用；空 = 仓库默认分支。
func ValidateRepoRef(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > MaxRepoRefLength {
		return fmt.Errorf("repo_ref 长度不能超过 %d 个字符", MaxRepoRefLength)
	}
	if strings.HasPrefix(raw, "-") {
		return errors.New("repo_ref 不能以 - 开头")
	}
	if strings.Contains(raw, "..") || strings.Contains(raw, "@{") {
		return errors.New("repo_ref 不能包含 .. 或 @{")
	}
	for _, r := range raw {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return errors.New("repo_ref 不能包含空白、换行或控制字符")
		}
		if strings.ContainsRune("~^:?*[\\", r) {
			return fmt.Errorf("repo_ref 包含不支持的字符 %q", r)
		}
	}
	return nil
}

// ValidateRepoProtectedBranches 校验代理推送保护分支名列表（允许带或不带 refs/heads/ 前缀）。
func ValidateRepoProtectedBranches(list []string) ([]string, error) {
	if len(list) > 50 {
		return nil, errors.New("repo_protected_branches 最多配置 50 个分支")
	}
	out := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, raw := range list {
		name := strings.TrimSpace(raw)
		name = strings.TrimPrefix(name, "refs/heads/")
		if name == "" {
			continue
		}
		if err := ValidateRepoRef(name); err != nil {
			return nil, fmt.Errorf("repo_protected_branches 包含非法分支名 %q：%v", raw, err)
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, nil
}

// ValidateRepoPath 校验可选的仓库内子目录路径（相对路径）；空 = 整个仓库。
func ValidateRepoPath(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > MaxRepoPathLength {
		return fmt.Errorf("repo_path 长度不能超过 %d 个字符", MaxRepoPathLength)
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(normalized, "/") || drivePathPattern.MatchString(raw) {
		return errors.New("repo_path 必须是仓库内的相对路径")
	}
	for _, r := range normalized {
		if r < 0x20 || r == 0x7f {
			return errors.New("repo_path 不能包含控制字符")
		}
	}
	for _, seg := range strings.Split(normalized, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.New("repo_path 不能包含空路径段或 ..")
		}
		if strings.ContainsRune(seg, ':') {
			return errors.New("repo_path 不能包含冒号")
		}
	}
	return nil
}

// ValidateRepoCredential 校验项目级仓库凭据；cred 为 nil 表示未配置。
//
//   - token：HTTPS/HTTP 仓库使用，token 必填，username 可选（缺省 oauth2）；
//   - ssh_key：SSH 仓库（ssh:// 或 git@host:path）使用，私钥必填且不支持带口令的私钥。
func ValidateRepoCredential(repoURL string, cred *ProjectRepoCredential) error {
	if cred == nil {
		return nil
	}
	repoURL = strings.TrimSpace(repoURL)
	credType := strings.TrimSpace(cred.Type)
	if credType == "" {
		if strings.TrimSpace(cred.Token) != "" || strings.TrimSpace(cred.PrivateKey) != "" || strings.TrimSpace(cred.Username) != "" {
			return errors.New("repo_credential 缺少 type（可选 token / ssh_key）")
		}
		return nil
	}
	if repoURL == "" {
		return errors.New("配置仓库凭据前请先填写代码仓库地址（repo_url）")
	}
	switch credType {
	case RepoCredentialTypeToken:
		if strings.TrimSpace(cred.PrivateKey) != "" {
			return errors.New("token 鉴权模式不能同时填写私钥")
		}
		lower := strings.ToLower(repoURL)
		if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") {
			return errors.New("HTTPS Token 鉴权仅适用于 https:// 或 http:// 仓库地址；SSH 地址请改用 SSH 私钥")
		}
		token := strings.TrimSpace(cred.Token)
		if token == "" {
			return errors.New("HTTPS Token 鉴权需要填写 Token 或密码")
		}
		if len(token) > MaxRepoTokenLength {
			return fmt.Errorf("仓库 Token 长度不能超过 %d 个字符", MaxRepoTokenLength)
		}
		for _, r := range token {
			if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
				return errors.New("仓库 Token 不能包含空白、换行或控制字符")
			}
		}
		username := strings.TrimSpace(cred.Username)
		if username != "" {
			if len(username) > MaxRepoUsernameLength {
				return fmt.Errorf("仓库用户名长度不能超过 %d 个字符", MaxRepoUsernameLength)
			}
			for _, r := range username {
				if unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == ':' {
					return errors.New("仓库用户名不能包含空白、冒号或控制字符")
				}
			}
		}
		return nil
	case RepoCredentialTypeSSHKey:
		if strings.TrimSpace(cred.Token) != "" {
			return errors.New("SSH 私钥鉴权模式不能同时填写 Token")
		}
		if strings.TrimSpace(cred.Username) != "" {
			return errors.New("SSH 私钥鉴权不需要用户名（用户名请写在 repo_url 中，如 git@host:org/repo.git）")
		}
		lower := strings.ToLower(repoURL)
		if !strings.HasPrefix(lower, "ssh://") && !scpRepoPattern.MatchString(repoURL) {
			return errors.New("SSH 私钥鉴权仅适用于 ssh:// 或 git@host:path 仓库地址")
		}
		key := strings.TrimSpace(cred.PrivateKey)
		if key == "" {
			return errors.New("SSH 私钥鉴权需要填写私钥内容")
		}
		if len(key) > MaxRepoPrivateKeyLength {
			return fmt.Errorf("SSH 私钥长度不能超过 %d 个字符", MaxRepoPrivateKeyLength)
		}
		if !strings.HasPrefix(key, "-----BEGIN ") || !strings.Contains(key, "PRIVATE KEY-----") {
			return errors.New("SSH 私钥格式不正确（应为 -----BEGIN ... PRIVATE KEY----- 开头的 PEM/OpenSSH 私钥）")
		}
		if strings.Contains(key, "ENCRYPTED") {
			return errors.New("不支持带口令的 SSH 私钥，请生成无口令的专用 deploy key")
		}
		for _, r := range key {
			if r < 0x20 && r != '\n' && r != '\r' && r != '\t' {
				return errors.New("SSH 私钥包含不支持的控制字符")
			}
			if r == 0x7f {
				return errors.New("SSH 私钥包含不支持的控制字符")
			}
		}
		return nil
	default:
		return fmt.Errorf("不支持的 repo_credential.type：%s（可选 token / ssh_key）", credType)
	}
}
