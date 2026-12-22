package projectworkspace

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"good-review-master/state"
)

func TestPrepareGitAuthToken(t *testing.T) {
	gitAvailable(t)
	auth, err := prepareGitAuth("https://git.example.com/team/repo.git", &state.ProjectRepoCredential{
		Type: "token", Token: "s3cr3t-token",
	})
	if err != nil {
		t.Fatalf("prepareGitAuth: %v", err)
	}
	if auth == nil {
		t.Fatal("应返回鉴权环境")
	}
	joined := strings.Join(auth.env, "\n")
	for _, want := range []string{"GIT_CONFIG_COUNT=2", "credential.helper", "GOOD_REVIEW_GIT_TOKEN=s3cr3t-token"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("鉴权环境缺少 %q：%s", want, joined)
		}
	}
	// 用 git credential fill 验证 helper 真正生效，且不依赖全局凭据助手。
	cmd := exec.Command("git", "credential", "fill")
	cmd.Env = append(os.Environ(), append([]string{"GIT_TERMINAL_PROMPT=0"}, auth.env...)...)
	cmd.Stdin = strings.NewReader("protocol=https\nhost=git.example.com\n\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git credential fill 失败：%v\n%s", err, string(out))
	}
	text := string(out)
	if !strings.Contains(text, "username=oauth2") || !strings.Contains(text, "password=s3cr3t-token") {
		t.Fatalf("helper 未返回预期凭据：%s", text)
	}

	// 自定义用户名。
	auth2, err := prepareGitAuth("https://git.example.com/team/repo.git", &state.ProjectRepoCredential{
		Type: "token", Username: "deploy-bot", Token: "tok",
	})
	if err != nil {
		t.Fatalf("prepareGitAuth(custom user): %v", err)
	}
	if !strings.Contains(strings.Join(auth2.env, "\n"), "GOOD_REVIEW_GIT_USERNAME=deploy-bot") {
		t.Fatalf("自定义用户名未注入：%v", auth2.env)
	}

	// 错误信息脱敏。
	redacted := auth.redact("fatal: Authentication failed for token s3cr3t-token")
	if strings.Contains(redacted, "s3cr3t-token") || !strings.Contains(redacted, "***") {
		t.Fatalf("脱敏失败：%s", redacted)
	}
}

func TestPrepareGitAuthSSHKey(t *testing.T) {
	auth, err := prepareGitAuth("git@git.example.com:team/repo.git", &state.ProjectRepoCredential{
		Type:       "ssh_key",
		PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\r\nb3BlbnNzaA==\r\n-----END OPENSSH PRIVATE KEY-----",
	})
	if err != nil {
		t.Fatalf("prepareGitAuth(ssh): %v", err)
	}
	if auth == nil {
		t.Fatal("应返回鉴权环境")
	}
	sshCmd := ""
	for _, kv := range auth.env {
		if strings.HasPrefix(kv, "GIT_SSH_COMMAND=") {
			sshCmd = strings.TrimPrefix(kv, "GIT_SSH_COMMAND=")
		}
	}
	for _, want := range []string{"-i '", "IdentitiesOnly=yes", "BatchMode=yes", "StrictHostKeyChecking=accept-new"} {
		if !strings.Contains(sshCmd, want) {
			t.Fatalf("GIT_SSH_COMMAND 缺少 %q：%s", want, sshCmd)
		}
	}
	start := strings.Index(sshCmd, "-i '")
	if start < 0 {
		t.Fatalf("GIT_SSH_COMMAND 缺少 -i：%s", sshCmd)
	}
	rest := sshCmd[start+len("-i '"):]
	end := strings.Index(rest, "'")
	if end < 0 {
		t.Fatalf("GIT_SSH_COMMAND 路径未闭合：%s", sshCmd)
	}
	keyPath := rest[:end]
	data, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("临时私钥文件不存在：%v", err)
	}
	if strings.Contains(string(data), "\r") || !strings.HasSuffix(string(data), "\n") {
		t.Fatalf("临时私钥应统一为 LF 并以换行结尾：%q", string(data))
	}
	auth.Close()
	if _, err := os.Stat(keyPath); !os.IsNotExist(err) {
		t.Fatalf("Close 后临时私钥应被删除：%v", err)
	}
	auth.Close() // 可重复调用
}

func TestPrepareGitAuthRejectsInvalidCredential(t *testing.T) {
	if _, err := prepareGitAuth("git@git.example.com:team/repo.git", &state.ProjectRepoCredential{
		Type: "token", Token: "tok",
	}); err == nil {
		t.Fatal("token 配 SSH 地址应被拒绝")
	}
	if auth, err := prepareGitAuth("https://git.example.com/team/repo.git", nil); err != nil || auth != nil {
		t.Fatalf("未配置凭据应返回 nil：auth=%v err=%v", auth, err)
	}
}
