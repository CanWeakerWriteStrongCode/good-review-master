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
)

var (
	scpRepoPattern   = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[^\s]+$`)
	drivePathPattern = regexp.MustCompile(`^[A-Za-z]:[\\/]`)
)

// ValidateRepoURL 校验代码仓库地址；空串表示未配置，返回 nil。
//
// 允许：
//   - https:// / http:// / ssh:// / git:// / file://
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
	for _, scheme := range []string{"https://", "http://", "ssh://", "git://", "file://"} {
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
	return errors.New("repo_url 只支持 https://、http://、ssh://、git://、file://、git@host:path 或本机绝对路径")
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
