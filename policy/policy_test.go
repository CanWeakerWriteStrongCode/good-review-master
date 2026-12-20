package policy

import "testing"

func TestCanDispatch(t *testing.T) {
	admins := []string{"u1", "u2"}
	if !CanDispatch(admins, "u1") || !CanDispatch(admins, "u2") {
		t.Fatal("名单内成员应放行")
	}
	if CanDispatch(admins, "u3") {
		t.Fatal("名单外成员必须拒绝")
	}
	if CanDispatch(admins, "") {
		t.Fatal("空用户必须拒绝")
	}
	if CanDispatch(nil, "u1") || CanDispatch([]string{}, "u1") {
		t.Fatal("空名单必须 fail-closed")
	}
	if !CanDispatch([]string{"*"}, "anyone") {
		t.Fatal("通配符应放行任意成员")
	}
	// 精确匹配：不做前缀/子串。
	if CanDispatch([]string{"u1"}, "u") || CanDispatch([]string{"u1"}, "u12") {
		t.Fatal("只能精确匹配")
	}
}

func TestCanUseCommand(t *testing.T) {
	admins := []string{"u1"}
	if !CanUseCommand(admins, "g1", "u1") {
		t.Fatal("管理员应放行")
	}
	if CanUseCommand(admins, "g1", "u2") {
		t.Fatal("非管理员必须拒绝")
	}
	if CanUseCommand(nil, "g1", "u1") {
		t.Fatal("没配名单的群必须拒绝")
	}
	if !CanUseCommand([]string{"*"}, "g1", "anyone") {
		t.Fatal("群内通配符应放行任意成员")
	}
	// 私聊不受限。
	if !CanUseCommand(nil, "private:u9", "u9") {
		t.Fatal("私聊必须放行")
	}
	if CanUseCommand(admins, "g1", "") {
		t.Fatal("空用户必须拒绝")
	}
}
