package projectworkspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"good-review-master/state"
)

const (
	gitTimeout   = 5 * time.Minute
	maxRepoBytes = int64(2) << 30 // 2 GiB
	maxGitError  = 1200
)

// syncProjectCode 把 knowledge.repo_url 对应的标准 git 仓库同步到当前群窗口的
// code/（会话可写区）。只有直接更新成功才覆盖旧副本；
// clone/更新失败保留上一版副本并返回错误，由 worker 写入 .sync.json。
func syncProjectCode(ctx context.Context, knowledge state.ProjectKnowledgeConfig, prevState SourceState, prevManifest *Manifest, workspaceRoot, projectID, workspaceID, groupSeg string) (*ManifestEntry, SourceState) {
	url := strings.TrimSpace(knowledge.RepoURL)
	ref := strings.TrimSpace(knowledge.RepoRef)
	repoPath := strings.TrimSpace(knowledge.RepoPath)
	projectDir := ProjectDir(workspaceRoot, workspaceID, projectID, groupSeg)
	dest := filepath.Join(projectDir, CodeDirName)
	stateOut := SourceState{RepoURL: url, RepoRef: ref, RepoPath: repoPath}

	prevManaged := strings.TrimSpace(prevState.RepoURL) != "" || (prevManifest != nil && prevManifest.Code != nil)
	if url == "" {
		if prevManaged {
			if err := removeDir(dest); err != nil {
				stateOut.Error = fmt.Sprintf("清理旧 code 工作副本失败：%v", err)
				stateOut.Commit = prevState.Commit
				return existingCodeEntry(ctx, dest, prevManifest, prevState), stateOut
			}
			stateOut.Cleared = true
		}
		stateOut.OK = true
		return nil, stateOut
	}

	fail := func(err error) (*ManifestEntry, SourceState) {
		stateOut.Error = err.Error()
		stateOut.Commit = prevState.Commit
		return existingCodeEntry(ctx, dest, prevManifest, prevState), stateOut
	}
	if err := state.ValidateRepoURL(url); err != nil {
		return fail(err)
	}
	if err := state.ValidateRepoRef(ref); err != nil {
		return fail(err)
	}
	if err := state.ValidateRepoPath(repoPath); err != nil {
		return fail(err)
	}
	if _, err := exec.LookPath("git"); err != nil {
		return fail(errors.New("未找到 git 命令，无法同步代码仓库（请先安装 git 并加入 PATH）"))
	}
	auth, err := prepareGitAuth(url, knowledge.RepoCredential)
	if err != nil {
		return fail(err)
	}
	defer auth.Close()
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		return fail(fmt.Errorf("创建项目工作目录失败：%w", err))
	}

	if strings.TrimSpace(prevState.RepoURL) == url && isGitRepo(dest) {
		conflict, commit, err := updateCodeRepo(ctx, dest, url, ref, repoPath, auth)
		stateOut.ConflictOverwritten = conflict
		if err != nil {
			return fail(err)
		}
		stateOut.OK = true
		stateOut.Commit = commit
		return codeManifestEntry(projectID, url, ref, repoPath, commit), stateOut
	}

	commit, err := cloneCodeRepo(ctx, dest, url, ref, repoPath, auth)
	if err != nil {
		return fail(err)
	}
	stateOut.OK = true
	stateOut.Commit = commit
	return codeManifestEntry(projectID, url, ref, repoPath, commit), stateOut
}

func codeManifestEntry(_ string, repoURL, repoRef, repoPath, commit string) *ManifestEntry {
	return &ManifestEntry{
		Kind:     "code",
		Name:     repoDisplayName(repoURL),
		Path:     RelativeCodePath(),
		Source:   "repo_url",
		RepoURL:  repoURL,
		RepoRef:  repoRef,
		RepoPath: repoPath,
		Commit:   commit,
	}
}

func existingCodeEntry(ctx context.Context, dest string, prevManifest *Manifest, prevState SourceState) *ManifestEntry {
	if info, err := os.Stat(dest); err != nil || !info.IsDir() || !isGitRepo(dest) {
		return nil
	}
	if prevManifest != nil && prevManifest.Code != nil {
		copied := *prevManifest.Code
		return &copied
	}
	commit, err := runGit(ctx, "", "-C", dest, "rev-parse", "HEAD")
	if err != nil {
		return nil
	}
	url := strings.TrimSpace(prevState.RepoURL)
	if url == "" {
		if out, err := runGit(ctx, "", "-C", dest, "remote", "get-url", "origin"); err == nil {
			url = strings.TrimSpace(out)
		}
	}
	return codeManifestEntry("", url, prevState.RepoRef, prevState.RepoPath, strings.TrimSpace(commit))
}

func isGitRepo(dest string) bool {
	info, err := os.Stat(filepath.Join(dest, ".git"))
	return err == nil && (info.IsDir() || info.Mode().IsRegular())
}

func updateCodeRepo(ctx context.Context, dest, repoURL, repoRef, repoPath string, auth *gitAuth) (conflict bool, commit string, err error) {
	if status, statusErr := runGit(ctx, dest, "status", "--porcelain"); statusErr == nil && strings.TrimSpace(status) != "" {
		conflict = true
	}
	if _, setErr := runGit(ctx, dest, "remote", "set-url", "origin", repoURL); setErr != nil {
		if _, addErr := runGit(ctx, dest, "remote", "add", "origin", repoURL); addErr != nil {
			return conflict, "", fmt.Errorf("设置 git remote 失败：%v", setErr)
		}
	}
	target := repoRef
	if target == "" {
		target = "HEAD"
	}
	if _, err := runGitAuth(ctx, dest, auth, "fetch", "--depth", "1", "--no-tags", "origin", target); err != nil {
		return conflict, "", fmt.Errorf("git fetch 失败：%w", err)
	}
	if err := validateRepoPathInTree(ctx, dest, "FETCH_HEAD", repoPath); err != nil {
		return conflict, "", err
	}
	if _, err := runGit(ctx, dest, "reset", "--hard", "FETCH_HEAD"); err != nil {
		return conflict, "", fmt.Errorf("git reset 失败：%w", err)
	}
	if err := applyCodeRepoPath(ctx, dest, repoPath); err != nil {
		return conflict, "", err
	}
	out, err := runGit(ctx, dest, "rev-parse", "HEAD")
	if err != nil {
		return conflict, "", fmt.Errorf("读取 git commit 失败：%w", err)
	}
	return conflict, strings.TrimSpace(out), nil
}

func cloneCodeRepo(ctx context.Context, dest, repoURL, repoRef, repoPath string, auth *gitAuth) (string, error) {
	parent := filepath.Dir(dest)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp(parent, ".code-clone-")
	if err != nil {
		return "", fmt.Errorf("创建临时目录失败：%w", err)
	}
	if err := os.Remove(tmpDir); err != nil {
		return "", fmt.Errorf("准备临时目录失败：%w", err)
	}
	if err := cloneCodeAtRef(ctx, tmpDir, repoURL, repoRef, auth); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", fmt.Errorf("git clone 失败：%w", err)
	}
	if err := validateRepoPathInTree(ctx, tmpDir, "HEAD", repoPath); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	if err := applyCodeRepoPath(ctx, tmpDir, repoPath); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", err
	}
	if size, err := dirSize(tmpDir); err == nil && size > maxRepoBytes {
		_ = os.RemoveAll(tmpDir)
		return "", fmt.Errorf("代码仓库体积超过上限 %dMB，已放弃同步", maxRepoBytes>>20)
	}
	// 用临时目录替换旧工作副本；替换失败恢复旧副本。
	backup := ""
	if _, statErr := os.Stat(dest); statErr == nil {
		backup, err = os.MkdirTemp(parent, ".code-old-")
		if err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", fmt.Errorf("创建旧副本备份目录失败：%w", err)
		}
		if err := os.Remove(backup); err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", err
		}
		if err := os.Rename(dest, backup); err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", fmt.Errorf("暂存旧代码副本失败：%w", err)
		}
	}
	if err := os.Rename(tmpDir, dest); err != nil {
		if backup != "" {
			_ = os.Rename(backup, dest)
		}
		_ = os.RemoveAll(tmpDir)
		return "", fmt.Errorf("替换代码工作副本失败：%w", err)
	}
	if backup != "" {
		_ = removeDir(backup)
	}
	out, err := runGit(ctx, dest, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("读取 git commit 失败：%w", err)
	}
	return strings.TrimSpace(out), nil
}

// cloneCodeAtRef 克隆指定引用：分支/标签走 clone --branch；提交哈希（如短 SHA）
// 无法被 --branch 识别时，回退到 init + fetch 指定提交 + detach checkout。
func cloneCodeAtRef(ctx context.Context, dest, repoURL, repoRef string, auth *gitAuth) error {
	args := []string{"clone", "--depth", "1"}
	if repoRef != "" {
		args = append(args, "--branch", repoRef)
	}
	args = append(args, "--", repoURL, dest)
	_, err := runGitAuth(ctx, "", auth, args...)
	if err == nil || repoRef == "" || !looksLikeCommitHash(repoRef) {
		return err
	}
	if rmErr := os.RemoveAll(dest); rmErr != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	if _, err := runGit(ctx, "", "init", dest); err != nil {
		return err
	}
	if _, err := runGit(ctx, "", "-C", dest, "remote", "add", "origin", repoURL); err != nil {
		return err
	}
	if _, err := runGitAuth(ctx, dest, auth, "fetch", "--depth", "1", "--no-tags", "origin", repoRef); err != nil {
		return err
	}
	if _, err := runGit(ctx, dest, "checkout", "--detach", "FETCH_HEAD"); err != nil {
		return err
	}
	return nil
}

func looksLikeCommitHash(ref string) bool {
	if len(ref) < 7 || len(ref) > 64 {
		return false
	}
	for _, r := range ref {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			continue
		}
		return false
	}
	return true
}

func normalizeRepoPath(repoPath string) string {
	return strings.Trim(strings.ReplaceAll(strings.TrimSpace(repoPath), "\\", "/"), "/")
}

// validateRepoPathInTree 校验 repo_path 在指定提交中确实是目录，避免 sparse-checkout 静默产出空目录。
func validateRepoPathInTree(ctx context.Context, dir, treeish, repoPath string) error {
	rel := normalizeRepoPath(repoPath)
	if rel == "" {
		return nil
	}
	out, err := runGit(ctx, "", "-C", dir, "cat-file", "-t", treeish+":"+rel)
	if err != nil {
		return fmt.Errorf("repo_path %q 在仓库中不存在", rel)
	}
	if strings.TrimSpace(out) != "tree" {
		return fmt.Errorf("repo_path %q 不是目录", rel)
	}
	return nil
}

// applyCodeRepoPath 用 sparse-checkout 只保留 repo_path 子树并保留其仓库内相对路径；
// repo_path 为空时关闭 sparse-checkout，恢复整个仓库工作副本。
func applyCodeRepoPath(ctx context.Context, dest, repoPath string) error {
	rel := normalizeRepoPath(repoPath)
	if rel == "" {
		out, err := runGit(ctx, "", "-C", dest, "config", "--bool", "core.sparseCheckout")
		if err != nil || strings.TrimSpace(out) != "true" {
			return nil
		}
		if _, err := runGit(ctx, "", "-C", dest, "sparse-checkout", "disable"); err != nil {
			return fmt.Errorf("关闭 sparse-checkout 失败：%w", err)
		}
		return nil
	}
	if _, err := runGit(ctx, "", "-C", dest, "sparse-checkout", "init", "--no-cone"); err != nil {
		return fmt.Errorf("启用 sparse-checkout 失败：%w", err)
	}
	if _, err := runGit(ctx, "", "-C", dest, "sparse-checkout", "set", "--no-cone", "--", "/"+rel+"/"); err != nil {
		return fmt.Errorf("设置 repo_path sparse-checkout 失败：%w", err)
	}
	return nil
}

// runGit 执行无 shell 的 git 命令：禁用 hooks、禁止交互提示、默认 5 分钟超时。
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitAuth(ctx, dir, nil, args...)
}

// runGitAuth 与 runGit 相同，额外注入本次同步的临时鉴权环境（见 auth.go），
// 并在错误输出中脱敏密钥。
func runGitAuth(ctx context.Context, dir string, auth *gitAuth, args ...string) (string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	fullArgs := append([]string{"-c", "core.hooksPath="}, args...)
	cmd := exec.CommandContext(cmdCtx, "git", fullArgs...)
	if dir != "" {
		cmd.Dir = dir
	}
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never")
	if auth != nil {
		env = append(env, auth.env...)
	}
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := strings.TrimSpace(buf.String())
	if cmdCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		return out, fmt.Errorf("git %s 超时（%s）", gitSubcommand(args), gitTimeout)
	}
	if err != nil {
		detail := clipText(out, maxGitError)
		if detail == "" {
			detail = err.Error()
		}
		if auth != nil {
			detail = auth.redact(detail)
		}
		return out, fmt.Errorf("%s", detail)
	}
	return out, nil
}

func gitSubcommand(args []string) string {
	skipNext := false
	for _, arg := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if arg == "-c" || arg == "-C" {
			skipNext = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return arg
	}
	return "命令"
}

func clipText(text string, max int) string {
	text = strings.TrimSpace(text)
	if len(text) <= max {
		return text
	}
	return text[:max] + "…"
}

func repoDisplayName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return CodeDirName
	}
	if strings.Contains(raw, "://") {
		if idx := strings.Index(raw, "://"); idx >= 0 {
			rest := raw[idx+3:]
			if slash := strings.IndexByte(rest, '/'); slash >= 0 {
				rest = rest[slash+1:]
			} else {
				rest = ""
			}
			raw = rest
		}
	} else if at := strings.IndexByte(raw, ':'); at > 0 && strings.Contains(raw[:at], "@") {
		raw = raw[at+1:]
	}
	raw = strings.TrimSuffix(strings.ReplaceAll(raw, "\\", "/"), "/")
	name := path.Base(raw)
	name = strings.TrimSuffix(name, ".git")
	if name == "" || name == "." || name == "/" {
		return CodeDirName
	}
	return name
}

func dirSize(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
			if total > maxRepoBytes {
				return errors.New("超过大小上限")
			}
		}
		return nil
	})
	if err != nil {
		return total, err
	}
	return total, nil
}

// removeDir 递归删除目录；Windows 上只读文件先改权限再重试。
func removeDir(dir string) error {
	err := os.RemoveAll(dir)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if !entry.IsDir() {
			_ = os.Chmod(path, 0o600)
		}
		return nil
	})
	return os.RemoveAll(dir)
}
