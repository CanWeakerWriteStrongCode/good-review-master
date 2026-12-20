package plugins

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func writeFingerprintFixture(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFingerprintDir随内容变化(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"package.json":     `{"name":"demo"}`,
		"index.js":         `export default 1`,
		"lib/helper.js":    `export const x = 2`,
		"cordis.patch.yml": `bundles: []`,
	}
	writeFingerprintFixture(t, dir, files)
	first, err := FingerprintDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 16 {
		t.Fatalf("指纹应为 16 位 hex，实际 %q", first)
	}
	again, err := FingerprintDir(dir)
	if err != nil || again != first {
		t.Fatalf("同样内容指纹应稳定：%s / %s，err=%v", first, again, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(`export default 3`), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := FingerprintDir(dir)
	if err != nil || changed == first {
		t.Fatalf("改内容后指纹应变化：%s / %s，err=%v", first, changed, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(files["index.js"]), 0o644); err != nil {
		t.Fatal(err)
	}
	restored, err := FingerprintDir(dir)
	if err != nil || restored != first {
		t.Fatalf("改回原内容指纹应还原：%s / %s，err=%v", first, restored, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte(`new`), 0o644); err != nil {
		t.Fatal(err)
	}
	added, err := FingerprintDir(dir)
	if err != nil || added == first {
		t.Fatalf("新增文件后指纹应变化：%s / %s，err=%v", first, added, err)
	}
}

func TestFingerprintDir符号链接与复制目录等价(t *testing.T) {
	source := t.TempDir()
	writeFingerprintFixture(t, source, map[string]string{
		"package.json": `{"name":"demo"}`,
		"index.js":     `export default 1`,
		"sub/a.js":     `a`,
	})
	want, err := FingerprintDir(source)
	if err != nil {
		t.Fatal(err)
	}

	copyDir := t.TempDir()
	writeFingerprintFixture(t, copyDir, map[string]string{
		"package.json": `{"name":"demo"}`,
		"index.js":     `export default 1`,
		"sub/a.js":     `a`,
	})
	got, err := FingerprintDir(copyDir)
	if err != nil || got != want {
		t.Fatalf("内容相同的复制目录指纹应一致：%s / %s，err=%v", want, got, err)
	}

	// pnpm link 本地插件会在 node_modules 下生成符号链接；WalkDir 默认不跟随，
	// 这里保证安装目录为链接时也能算出与源码一致的指纹。
	link := filepath.Join(t.TempDir(), "dsh-good-review-superagent")
	if err := os.Symlink(source, link); err != nil {
		if runtime.GOOS != "windows" {
			t.Skipf("当前环境不允许创建目录符号链接：%v", err)
		}
		// Windows 普通用户没有创建 symlink 的权限，但 mklink /J 的 junction 不需要提权，
		// 而且 pnpm 在 Windows 上也常生成 junction；同样不会被 WalkDir 跟随。
		if out, jerr := exec.Command("cmd", "/c", "mklink", "/J", link, source).CombinedOutput(); jerr != nil {
			t.Skipf("当前环境既不能创建符号链接也不能创建 junction：%v / %v / %s", err, jerr, out)
		}
	}
	got, err = FingerprintDir(link)
	if err != nil || got != want {
		t.Fatalf("符号链接目录指纹应与源目录一致：%s / %s，err=%v", want, got, err)
	}
}

func TestFingerprintDir空目录报错(t *testing.T) {
	if _, err := FingerprintDir(t.TempDir()); err == nil {
		t.Fatal("空插件目录应返回错误")
	}
}
