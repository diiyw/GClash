//go:build darwin || linux || windows

package main

import (
	"net/netip"
	"runtime"

	"gclash/internal/tunhelper"
	tun "github.com/metacubex/sing-tun"
	"github.com/metacubex/sing/common/logger"
)

func deviceOptions(request tunhelper.Request) tun.Options {
	options := tun.Options{
		Logger: logger.NOP(), StrictRoute: request.StrictRoute,
		Name: request.Device, MTU: request.MTU, AutoRoute: request.AutoRoute, DNSMode: request.DNSMode,
		// Match the addresses mihomo derives from GClash's fake-ip-range.
		Inet4Address: []netip.Prefix{netip.MustParsePrefix("198.18.0.1/30")},
	}
	if request.IPv6 {
		options.Inet6Address = []netip.Prefix{netip.MustParsePrefix("fdfe:dcba:9876::1/126")}
	}
	if options.Name == "" {
		options.Name = "gclash-tun"
		if runtime.GOOS == "darwin" {
			options.Name = tun.CalculateInterfaceName("utun")
		}
	}
	if options.MTU == 0 {
		options.MTU = 9000
	}
	for _, p := range request.Include {
		if p.Addr().Is4() {
			options.Inet4RouteAddress = append(options.Inet4RouteAddress, p)
		} else {
			options.Inet6RouteAddress = append(options.Inet6RouteAddress, p)
		}
	}
	for _, p := range request.Exclude {
		if p.Addr().Is4() {
			options.Inet4RouteExcludeAddress = append(options.Inet4RouteExcludeAddress, p)
		} else {
			options.Inet6RouteExcludeAddress = append(options.Inet6RouteExcludeAddress, p)
		}
	}
	return options
}
