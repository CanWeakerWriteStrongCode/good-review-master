package knowledge

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"good-review-master/state"
)

const gitCommandTimeout = 3 * time.Minute

// gitAuthEnv 只在单次 git 子进程环境里注入的临时鉴权信息；不写 remote URL、不进命令行参数。
type gitAuthEnv struct {
	envVars  map[string]string
	cleanup  func()
	secrets  []string
	repoURL  string
}

func buildGitAuth(repoURL string, cred *state.ProjectRepoCredential) (*gitAuthEnv, error) {
	if cred == nil || strings.TrimSpace(cred.Type) == "" {
		return &gitAuthEnv{envVars: map[string]string{}, cleanup: func() {}, repoURL: repoURL}, nil
	}
	if err := state.ValidateRepoCredential(repoURL, cred); err != nil {
		return nil, err
	}
	switch cred.Type {
	case state.RepoCredentialTypeToken:
		// http.extraHeader 绑定到本仓库 URL 前缀，避免跨域重定向泄露；禁用外部 credential.helper。
		basic := basicAuthHeaderValue(cred.Username, cred.Token)
		envVars := map[string]string{
			"GIT_CONFIG_COUNT":         "2",
			"GIT_CONFIG_KEY_0":         "credential.helper",
			"GIT_CONFIG_VALUE_0":       "",
			"GIT_CONFIG_KEY_1":         "http." + repoURL + ".extraHeader",
			"GIT_CONFIG_VALUE_1":       basic,
		}
		return &gitAuthEnv{
			envVars: envVars,
			cleanup: func() {},
			secrets: []string{cred.Token, basic},
			repoURL: repoURL,
		}, nil
	case state.RepoCredentialTypeSSHKey:
		dir, err := os.MkdirTemp("", "gr-repo-key-*")
		if err != nil {
			return nil, fmt.Errorf("创建临时密钥目录失败：%w", err)
		}
		keyPath := filepath.Join(dir, "id_key")
		keyText := strings.TrimSpace(cred.PrivateKey)
		if !strings.HasSuffix(keyText, "\n") {
			keyText += "\n"
		}
		if err := os.WriteFile(keyPath, []byte(keyText), 0o600); err != nil {
			_ = os.RemoveAll(dir)
			return nil, fmt.Errorf("写入临时私钥失败：%w", err)
		}
		_ = os.Chmod(keyPath, 0o600)
		sshCmd := fmt.Sprintf(`ssh -i "%s" -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new`, filepath.ToSlash(keyPath))
		return &gitAuthEnv{
			envVars: map[string]string{"GIT_SSH_COMMAND": sshCmd},
			cleanup: func() { _ = os.RemoveAll(dir) },
			repoURL: repoURL,
		}, nil
	default:
		return nil, fmt.Errorf("不支持的仓库凭据类型：%s", cred.Type)
	}
}

func (a *gitAuthEnv) redact(s string) string {
	out := s
	if a != nil {
		for _, sec := range a.secrets {
			if len(sec) >= 4 {
				out = strings.ReplaceAll(out, sec, "***")
			}
		}
	}
	out = strings.TrimSpace(out)
	runes := []rune(out)
	if len(runes) > 600 {
		out = string(runes[len(runes)-600:])
	}
	return out
}

func gitAuthRun(ctx context.Context, dir string, auth *gitAuthEnv, timeout time.Duration, args ...string) (string, error) {
	if timeout <= 0 {
		timeout = gitCommandTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	base := map[string]string{}
	for _, kv := range os.Environ() {
		i := strings.IndexByte(kv, '=')
		if i > 0 {
			base[kv[:i]] = kv[i+1:]
		}
	}
	// 清掉宿主环境可能残留的 GIT_CONFIG_*，避免索引错位。
	for k := range base {
		if strings.HasPrefix(k, "GIT_CONFIG_") {
			delete(base, k)
		}
	}
	base["GIT_TERMINAL_PROMPT"] = "0"
	if auth != nil {
		for k, v := range auth.envVars {
			base[k] = v
		}
	}
	env := make([]string, 0, len(base))
	for k, v := range base {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if cctx.Err() != nil {
		if auth != nil {
			return "", fmt.Errorf("git %s 超时：%s", args[0], auth.redact(string(out)))
		}
		return "", fmt.Errorf("git %s 超时", args[0])
	}
	if err != nil {
		msg := string(out)
		if auth != nil {
			msg = auth.redact(msg)
		} else {
			msg = strings.TrimSpace(msg)
		}
		return "", fmt.Errorf("git %s 失败：%s", args[0], msg)
	}
	return strings.TrimSpace(string(out)), nil
}

func base64Std(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func basicAuthHeaderValue(username, token string) string {
	if username == "" {
		username = state.DefaultRepoTokenUsername
	}
	return "Authorization: Basic " + base64Std(username+":"+token)
}

