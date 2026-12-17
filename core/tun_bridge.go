package core

import (
	"context"
	"errors"
	"net"
	"time"

	"gclash/internal/tunhelper"
)

type tunBridge struct {
	tunhelper.Bridge
	uplink string
}

// Find the outbound interface before Wintun installs its default route.
// UDP connect chooses a source address locally without sending a packet.
func defaultUplink() (string, error) {
	for _, target := range []string{"1.1.1.1:53", "[2606:4700:4700::1111]:53"} {
		c, err := net.Dial("udp", target)
		if err != nil {
			continue
		}
		local := c.LocalAddr().(*net.UDPAddr).IP
		c.Close()
		ifaces, err := net.Interfaces()
		if err != nil {
			return "", err
		}
		for _, iface := range ifaces {
			addrs, _ := iface.Addrs()
			for _, addr := range addrs {
				if ip, ok := addr.(*net.IPNet); ok && ip.IP.Equal(local) {
					return iface.Name, nil
				}
			}
		}
	}
	return "", errors.New("无法确定 TUN 出口网卡，请检查网络连接")
}

func (e *Engine) prepareBridge(settings Settings) error {
	if !settings.Tun {
		e.bridge = nil
		return nil
	}
	if e.bridge == nil {
		ports, err := tunhelper.NewBridge()
		if err != nil {
			return err
		}
		e.bridge = &tunBridge{Bridge: ports}
	}
	opts := settings.EffectiveTunOptions()
	if opts.AutoDetectInterface && e.bridge.uplink == "" {
		name, err := defaultUplink()
		if err != nil {
			return err
		}
		e.bridge.uplink = name
	}
	if !opts.AutoDetectInterface {
		e.bridge.uplink = ""
	}
	e.bridge.Stack = settings.TunStackOrDefault()
	e.bridge.Hijack = opts.DNSHijack
	return nil
}

func (e *Engine) bridgeReady(ctx context.Context) bool {
	if e.proc == nil || e.proc.tunSession == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		ready := true
		for _, port := range []uint16{e.bridge.SOCKS, e.bridge.DNS} {
			addr := net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)}
			conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", addr.String())
			if err != nil {
				ready = false
				break
			}
			conn.Close()
		}
		if ready {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (e *Engine) watchBridge(proc *process, control net.Conn) {
	var end [1]byte
	_, _ = control.Read(end[:])
	e.lifecycleMu.Lock()
	defer e.lifecycleMu.Unlock()
	if e.proc != proc || !e.ProcessAlive() || e.lifecycle.Err() != nil {
		return
	}
	e.Log("error", "TUN 服务已断开，恢复普通代理")
	_ = e.stopChild()
	settings := e.store.SettingsSnapshot()
	settings.Tun = false
	_ = e.applyConfig(settings)
}
