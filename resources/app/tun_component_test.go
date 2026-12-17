package app

import (
	"testing"

	"gclash/core"
)

func TestTunHint(t *testing.T) {
	status := core.Status{Running: true}
	component := core.TunComponentStatus{Supported: true}
	check := func(want string, requested bool, progress string) {
		t.Helper()
		if hint := tunHint(component, status, requested, progress); hint != want {
			t.Fatalf("want %q, got %q", want, hint)
		}
	}
	check("首次开启需授权安装", false, "")
	check("正在安装…", false, "正在安装…")
	component.Installed = true
	check("组件异常，开启可修复", true, "")
	component.Ready = true
	check("组件已安装", false, "")
	check("未生效，请检查日志", true, "")
	status.Tun = true
	check("已开启", true, "")
	check("正在卸载…", true, "正在卸载…")
}
