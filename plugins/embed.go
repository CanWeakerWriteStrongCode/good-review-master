// Package plugins 把 harness 插件源码内嵌进二进制：部署时即使插件目录不在工作目录旁，
// harness 自动启动器也能把插件落到本地磁盘再装进 dsh profile。
package plugins

import (
	"embed"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// SuperagentName 是 superagent 插件包在 dsh profile 里的依赖名。
const SuperagentName = "dsh-good-review-superagent"

// LegacySuperagentNames 是插件用过但已淘汰的包名：升级时从 dsh profile 里移除，避免新旧插件同时挂载。
var LegacySuperagentNames = []string{"dsh-qq-superagent", "dsh-superagent"}

// SuperagentPlugin 是插件运行时名（cordis 插件 id / index.js 的 name / /channel/health 的 plugin 字段）。
const SuperagentPlugin = "superagent"

// SuperagentFS 内嵌 plugins/superagent 下的插件文件（package.json / cordis.patch.yml / index.js）。
//
//go:embed superagent
var SuperagentFS embed.FS

// MaterializeSuperagent 把内嵌插件写到目标目录（覆盖旧文件），返回目标目录路径。
func MaterializeSuperagent(dir string) error {
	src, err := fs.Sub(SuperagentFS, "superagent")
	if err != nil {
		return err
	}
	return fs.WalkDir(src, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		target := filepath.Join(dir, filepath.FromSlash(path))
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := fs.ReadFile(src, path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		// 内容一致就不重写，避免每次启动都改文件时间
		if existing, err := os.ReadFile(target); err == nil && string(existing) == string(data) {
			return nil
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// NormalizePathSpec 把本地插件目录转成 pnpm 的 link: 说明符（本地 checkout 链接安装）。
// Windows 下反斜杠会让 pnpm 解析出错，统一转成 /。
func NormalizePathSpec(dir string) string {
	dir = strings.ReplaceAll(dir, "\\", "/")
	return "link:" + dir
}
