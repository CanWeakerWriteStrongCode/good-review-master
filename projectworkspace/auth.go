package projectworkspace

// auth.go：项目级仓库凭据 → git 子进程的临时鉴权环境。
//
// 约定：凭据只存在项目配置里，不进 repo_url、不进 git 命令行参数：
//   - HTTPS Token：用 GIT_CONFIG_COUNT 环境变量覆盖 credential.helper，由 git 通过
//     credential helper 协议读取用户名/Token（不落盘、进程参数不可见）；
//   - SSH 私钥：写入仅当前用户可读的临时文件（0600），通过 GIT_SSH_COMMAND 指定
//     -i 与 BatchMode/StrictHostKeyChecking=accept-new，同步结束即删除。
//
// git 子进程的输出在返回错误前会做密钥脱敏，避免 Token 进入日志或 .sync.json。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"good-review-master/state"
)

// gitAuth 一次同步操作使用的临时 git 鉴权环境。
type gitAuth struct {
	env     []string
	secrets []string
	cleanup func()
}

// Close 清理临时密钥文件；可重复调用。
func (a *gitAuth) Close() {
	if a == nil || a.cleanup == nil {
		return
	}
	a.cleanup()
	a.cleanup = nil
}

func (a *gitAuth) redact(text string) string {
	if a == nil {
		return text
	}
	for _, secret := range a.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "***")
		}
	}
	return text
}

// prepareGitAuth 根据项目凭据构造 git 鉴权环境；未配置凭据时返回 (nil, nil)。
func prepareGitAuth(repoURL string, cred *state.ProjectRepoCredential) (*gitAuth, error) {
	if cred == nil || strings.TrimSpace(cred.Type) == "" {
		return nil, nil
	}
	if err := state.ValidateRepoCredential(repoURL, cred); err != nil {
		return nil, err
	}
	switch strings.TrimSpace(cred.Type) {
	case state.RepoCredentialTypeToken:
		username := strings.TrimSpace(cred.Username)
		if username == "" {
			username = state.DefaultRepoTokenUsername
		}
		token := strings.TrimSpace(cred.Token)
		helper := `!f() { printf 'username=%s\npassword=%s\n' "$GOOD_REVIEW_GIT_USERNAME" "$GOOD_REVIEW_GIT_TOKEN"; }; f`
		return &gitAuth{
			env: []string{
				"GIT_CONFIG_COUNT=2",
				"GIT_CONFIG_KEY_0=credential.helper",
				"GIT_CONFIG_VALUE_0=",
				"GIT_CONFIG_KEY_1=credential.helper",
				"GIT_CONFIG_VALUE_1=" + helper,
				"GOOD_REVIEW_GIT_USERNAME=" + username,
				"GOOD_REVIEW_GIT_TOKEN=" + token,
			},
			secrets: []string{token},
		}, nil
	case state.RepoCredentialTypeSSHKey:
		return prepareSSHKeyAuth(cred.PrivateKey)
	default:
		return nil, fmt.Errorf("不支持的仓库凭据类型：%s", cred.Type)
	}
}

func prepareSSHKeyAuth(privateKey string) (*gitAuth, error) {
	key := strings.ReplaceAll(strings.TrimSpace(privateKey), "\r\n", "\n")
	dir, err := os.MkdirTemp("", "good-review-git-key-")
	if err != nil {
		return nil, fmt.Errorf("创建临时 SSH 密钥目录失败：%w", err)
	}
	keyPath := filepath.Join(dir, "deploy_key")
	if err := os.WriteFile(keyPath, []byte(key+"\n"), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("写入临时 SSH 密钥失败：%w", err)
	}
	_ = os.Chmod(keyPath, 0o600)
	sshCmd := "ssh -i " + shellSingleQuote(filepath.ToSlash(keyPath)) +
		" -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new" +
		" -o PasswordAuthentication=no -o KbdInteractiveAuthentication=no" +
		" -o PreferredAuthentications=publickey"
	auth := &gitAuth{
		env: []string{"GIT_SSH_COMMAND=" + sshCmd},
	}
	auth.cleanup = func() { _ = os.RemoveAll(dir) }
	return auth, nil
}

// shellSingleQuote 用单引号包裹参数，供 GIT_SSH_COMMAND 经 shell 解析时安全传递路径。
func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
