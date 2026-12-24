package template

import (
	"context"
	"testing"

	"good-review-master/internal/testutil"
	"good-review-master/state"
)

func Test模板版本不可变回滚与SandboxSpec渲染(t *testing.T) {
	ctx := context.Background()
	st, err := state.Open(testutil.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	svc := NewService(st)
	v1, err := svc.CreateVersion(ctx, "tenant-a", Input{
		Name: "go-worker", Image: "img:1", Resources: map[string]string{"cpu": "1", "memory": "1Gi"},
		TTLSeconds: 600, Entrypoint: []string{"/bin/sh"}, Env: map[string]string{"A": "1"},
	})
	if err != nil || v1.Version != 1 {
		t.Fatalf("v1 = %+v err=%v", v1, err)
	}
	v2, err := svc.CreateVersion(ctx, "tenant-a", Input{Name: "go-worker", Image: "img:2"})
	if err != nil || v2.Version != 2 {
		t.Fatalf("v2 = %+v err=%v", v2, err)
	}
	// 平台全局模板（同名时租户版优先）。
	_, _ = svc.CreateVersion(ctx, "", Input{Name: "go-worker", Image: "global-img"})

	latest, err := svc.ListLatest(ctx, "tenant-a")
	if err != nil || len(latest) != 1 || latest[0].Version != 2 || latest[0].Image != "img:2" {
		t.Fatalf("ListLatest = %+v err=%v", latest, err)
	}
	gotV1, err := svc.Get(ctx, "tenant-a", v1.ID)
	if err != nil || gotV1.Image != "img:1" {
		t.Fatalf("v1 不应被修改: %+v err=%v", gotV1, err)
	}

	// 回滚到 v1 → 生成 v3（image=img:1），历史版本不变。
	rolled, err := svc.Rollback(ctx, "tenant-a", v1.ID)
	if err != nil || rolled.Version != 3 || rolled.Image != "img:1" {
		t.Fatalf("Rollback = %+v err=%v", rolled, err)
	}
	// 跨租户不能读非全局模板。
	if _, err := svc.Get(ctx, "tenant-b", v1.ID); err != ErrNotFound {
		t.Fatalf("跨租户 Get 应 ErrNotFound，实际 %v", err)
	}

	spec, err := gotV1.RenderSandboxSpec("session-1")
	if err != nil || spec.Image != "img:1" || spec.Resources.CPU != "1" || spec.Resources.Memory != "1Gi" || spec.TTL.Seconds() != 600 || spec.Env["A"] != "1" {
		t.Fatalf("RenderSandboxSpec = %+v err=%v", spec, err)
	}
}
