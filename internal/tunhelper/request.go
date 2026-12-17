// Package tunhelper defines the narrow interface between the TUN
// component and GClash. No executable, file path or proxy config crosses it.
package tunhelper

import (
	"errors"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
)

type Request struct {
	Bridge      Bridge
	Device      string
	MTU         uint32
	IPv6        bool
	AutoRoute   bool
	StrictRoute bool
	DNSMode     string
	Include     []netip.Prefix
	Exclude     []netip.Prefix
}

func (r Request) Validate() error { return r.validateFor(runtime.GOOS) }

func (r Request) validateFor(platform string) error {
	if platform == "darwin" && r.Device != "" {
		unit, ok := strings.CutPrefix(r.Device, "utun")
		n, err := strconv.ParseUint(unit, 10, 16)
		if !ok || err != nil || strconv.Itoa(int(n)) != unit {
			return errors.New("网卡名称应为 utun 加数字，或留空自动分配")
		}
	}
	if platform != "darwin" && r.Device != "" {
		if len(r.Device) > 15 || strings.HasPrefix(r.Device, "-") || r.Device == "." || r.Device == ".." {
			return errors.New("无效的 TUN 网卡名称")
		}
		for _, c := range r.Device {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-", c)) {
				return errors.New("无效的 TUN 网卡名称")
			}
		}
	}
	if r.MTU != 0 && (r.MTU < 576 || r.MTU > 65535 || r.IPv6 && r.MTU < 1280) {
		return errors.New("MTU 应在 576 到 65535 之间，IPv6 至少需要 1280")
	}
	switch r.DNSMode {
	case "", "disabled", "native", "hijack":
	default:
		return errors.New("无效的 TUN DNS 模式")
	}
	if len(r.Include)+len(r.Exclude) > 256 {
		return errors.New("TUN 路由网段过多")
	}
	for _, list := range [][]netip.Prefix{r.Include, r.Exclude} {
		for _, p := range list {
			if !p.IsValid() || p.Addr().Is4In6() {
				return errors.New("无效的 TUN 路由网段")
			}
		}
	}
	return nil
}
