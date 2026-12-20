package plugins

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

const fingerprintMaxDepth = 32

// FingerprintDir 计算插件目录内容指纹：目录下所有普通文件按相对路径排序，
// 依次把「相对路径 + 内容」写入 SHA-256，返回前 16 位 hex。
// 任意文件新增/修改/删除都会改变指纹；link 目录与复制目录只要内容相同，指纹就相同。
//
// pnpm 安装本地插件时可能把 node_modules/<包名> 建成符号链接或 Windows junction：
// filepath.WalkDir 用 Lstat，遇到链接只看到一个条目、不会深入，目录会误判为「空」。
// 因此这里自己递归：os.ReadDir 打开目录时跟随链接，逐项用 os.Stat 跟随判断类型。
// 深度上限避免链接成环时无限递归。
func FingerprintDir(dir string) (string, error) {
	type fileEntry struct {
		rel string
		abs string
	}
	var files []fileEntry
	var walk func(current string, depth int) error
	walk = func(current string, depth int) error {
		if depth > fingerprintMaxDepth {
			return fmt.Errorf("插件目录层级过深（可能是符号链接环）：%s", current)
		}
		entries, err := os.ReadDir(current)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			p := filepath.Join(current, entry.Name())
			info, err := os.Stat(p) // 跟随链接；不能用 entry.Type()，Windows junction 下它不可靠
			if err != nil {
				return err
			}
			if info.IsDir() {
				if err := walk(p, depth+1); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			files = append(files, fileEntry{rel: filepath.ToSlash(rel), abs: p})
		}
		return nil
	}
	if err := walk(dir, 0); err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", fmt.Errorf("插件目录为空：%s", dir)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].rel < files[j].rel })
	hasher := sha256.New()
	for _, file := range files {
		data, err := os.ReadFile(file.abs)
		if err != nil {
			return "", err
		}
		_, _ = hasher.Write([]byte(file.rel))
		_, _ = hasher.Write([]byte{0})
		_, _ = hasher.Write(data)
		_, _ = hasher.Write([]byte{0})
	}
	return hex.EncodeToString(hasher.Sum(nil))[:16], nil
}
