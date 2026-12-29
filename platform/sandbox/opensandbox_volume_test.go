package sandbox

import "testing"

func TestOpenSandbox挂载宿主工作目录(t *testing.T) {
	p := NewOpenSandboxProvider(OpenSandboxConfig{DefaultImage: "img:1"})
	// 默认不挂载：Volumes 为空。
	if opts := p.buildCreateOptions(SandboxSpec{Image: "img:1"}); len(opts.Volumes) != 0 {
		t.Fatalf("未指定宿主目录时不应挂载，实际 %+v", opts.Volumes)
	}
	// 默认挂载到 /workspace。
	opts := p.buildCreateOptions(SandboxSpec{
		Image:             "img:1",
		WorkspaceHostPath: "/home/xcxia/harness-sandboxes/sess_abc123",
	})
	if len(opts.Volumes) != 1 {
		t.Fatalf("应生成 1 个挂载卷，实际 %+v", opts.Volumes)
	}
	v := opts.Volumes[0]
	if v.Host == nil || v.Host.Path != "/home/xcxia/harness-sandboxes/sess_abc123" || v.MountPath != "/workspace" || v.ReadOnly {
		t.Fatalf("挂载卷参数不符合预期: %+v", v)
	}
	// 自定义容器内工作目录时挂载目标跟随 WorkspaceDir。
	opts2 := p.buildCreateOptions(SandboxSpec{
		Image:             "img:1",
		WorkspaceDir:      "/custom/work",
		WorkspaceHostPath: "/srv/data/sess_x",
	})
	if len(opts2.Volumes) != 1 || opts2.Volumes[0].MountPath != "/custom/work" {
		t.Fatalf("自定义挂载目标不符合预期: %+v", opts2.Volumes)
	}
}
