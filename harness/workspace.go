package harness

import (
	"path/filepath"
	"strings"
)

// DefaultWorkspaceRoot 默认 harness 项目工作区根目录（相对程序工作目录）。
const DefaultWorkspaceRoot = "data/superagent-sessions"

// ResolveWorkspaceRoot 把配置的 harness.workspace_root 解析成绝对路径：
// 空值用默认 data/superagent-sessions；相对路径按 workDir（通常是程序工作目录）解析。
// 返回值同时作为 harness.Options.SessionDir（注入 GOOD_REVIEW_SESSION_CWD）与 Go worker 的根目录，
// 保证插件群窗口目录与 Go 投影目录（projects/<workspace_id>/<project_id>/<group_ref>/）一致。
func ResolveWorkspaceRoot(workDir, configured string) string {
	root := strings.TrimSpace(configured)
	if root == "" {
		root = DefaultWorkspaceRoot
	}
	if !filepath.IsAbs(root) {
		if strings.TrimSpace(workDir) == "" {
			if wd, err := filepath.Abs("."); err == nil {
				workDir = wd
			}
		}
		root = filepath.Join(workDir, root)
	}
	if abs, err := filepath.Abs(root); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(root)
}
