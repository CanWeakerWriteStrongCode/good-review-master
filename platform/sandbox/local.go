package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// LocalProcessProvider 本地计算面实现。
//
// 说明：本地模式复用现有单 DSH harness 进程（任务投递走插件桥接），本 Provider 负责
// 为每个平台会话分配独立工作目录并跟踪生命周期状态；它不会为每个会话单独拉起进程。
type LocalProcessProvider struct {
	root string

	mu        sync.Mutex
	instances map[string]localInstance
}

type localInstance struct {
	dir       string
	startedAt time.Time
	stopped   bool
}

// NewLocalProcessProvider 构造 LocalProcessProvider；root 为空时用当前目录下 data/platform-sandboxes。
func NewLocalProcessProvider(root string) *LocalProcessProvider {
	if strings.TrimSpace(root) == "" {
		root = filepath.Join("data", "platform-sandboxes")
	}
	return &LocalProcessProvider{root: root, instances: make(map[string]localInstance)}
}

// Name 实现 SandboxProvider。
func (p *LocalProcessProvider) Name() string { return "local" }

// Start 实现 SandboxProvider：为会话分配/复用工作目录。
func (p *LocalProcessProvider) Start(_ context.Context, spec SandboxSpec) (*SandboxHandle, error) {
	if strings.TrimSpace(spec.SessionKey) == "" {
		return nil, errors.New("local sandbox: SessionKey 不能为空")
	}
	dir := strings.TrimSpace(spec.WorkspaceDir)
	if dir == "" {
		sum := sha256.Sum256([]byte(spec.SessionKey))
		safe := sanitizeDirName(spec.SessionKey)
		dir = filepath.Join(p.root, fmt.Sprintf("%s-%s", safe, hex.EncodeToString(sum[:4])))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("local sandbox mkdir %s: %w", dir, err)
	}
	sum := sha256.Sum256([]byte(spec.SessionKey))
	id := "local-" + hex.EncodeToString(sum[:6])
	started := time.Now()

	p.mu.Lock()
	if existing, ok := p.instances[id]; ok {
		existing.stopped = false
		p.instances[id] = existing
	} else {
		p.instances[id] = localInstance{dir: dir, startedAt: started}
	}
	p.mu.Unlock()

	return &SandboxHandle{ID: id, StartedAt: started}, nil
}

// WorkspaceDir 返回本地沙箱工作目录（供平台会话记录 cwd）。
func (p *LocalProcessProvider) WorkspaceDir(id string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.instances[id].dir
}

// Stop 实现 SandboxProvider：标记停止，默认保留工作目录文件。
func (p *LocalProcessProvider) Stop(_ context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	inst, ok := p.instances[id]
	if !ok {
		return nil
	}
	inst.stopped = true
	p.instances[id] = inst
	return nil
}

// Status 实现 SandboxProvider。
func (p *LocalProcessProvider) Status(_ context.Context, id string) (SandboxStatus, error) {
	p.mu.Lock()
	inst, ok := p.instances[id]
	p.mu.Unlock()
	if !ok || inst.stopped {
		return SandboxStatus{ID: id, State: "stopped", Reason: "local"}, nil
	}
	return SandboxStatus{ID: id, State: "running"}, nil
}

// Exec 在会话工作目录内以 argv 方式执行命令（仅用于本地开发诊断）。
func (p *LocalProcessProvider) Exec(ctx context.Context, id string, cmd []string) (ExecResult, error) {
	if len(cmd) == 0 {
		return ExecResult{}, errors.New("local exec: empty command")
	}
	p.mu.Lock()
	inst, ok := p.instances[id]
	p.mu.Unlock()
	if !ok || inst.stopped {
		return ExecResult{}, errors.New("local exec: sandbox not running")
	}

	c := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
	c.Dir = inst.dir
	var stdout, stderr bytes.Buffer
	c.Stdout = &stdout
	c.Stderr = &stderr
	err := c.Run()
	res := ExecResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

// Logs 实现 SandboxProvider。
func (p *LocalProcessProvider) Logs(_ context.Context, _ string, _ int) (string, error) {
	return "", ErrUnsupported
}

// CopyIn 本地文件复制（复制到本地沙箱目录内）。
func (p *LocalProcessProvider) CopyIn(ctx context.Context, id, srcPath, dstPath string) error {
	return copyLocalFile(ctx, srcPath, dstPath)
}

// CopyOut 本地文件复制（从本地沙箱目录复制到控制面目标）。
func (p *LocalProcessProvider) CopyOut(ctx context.Context, id, srcPath, dstPath string) error {
	return copyLocalFile(ctx, srcPath, dstPath)
}

func copyLocalFile(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func sanitizeDirName(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), "_")
	if len(out) > 48 {
		out = out[:48]
	}
	if out == "" {
		return "session"
	}
	return out
}
