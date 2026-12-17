package tunhelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"
)

// Windows Wintun sessions cannot be inherited via exec.ExtraFiles. The
// adapter instead relays to two dedicated loopback listeners in mihomo.
type Bridge struct {
	SOCKS, DNS uint16
	Stack      string
	Hijack     []string
}

func (b Bridge) Validate() error {
	if b.SOCKS < 1024 || b.DNS < 1024 || b.DNS == b.SOCKS {
		return errors.New("无效的 TUN 本地端口")
	}
	switch b.Stack {
	case "mixed", "system", "gvisor", "mips":
	default:
		return errors.New("无效的 TUN 协议栈")
	}
	return nil
}

func (b Bridge) IsDNS(protocol string, dest netip.AddrPort) bool {
	if dest.Port() == 53 && (dest.Addr() == netip.MustParseAddr("198.18.0.2") || dest.Addr() == netip.MustParseAddr("fdfe:dcba:9876::2")) {
		return true
	}
	for _, entry := range b.Hijack {
		if network, addr, ok := strings.Cut(entry, "://"); ok {
			if network != protocol {
				continue
			}
			entry = addr
		}
		addr, err := netip.ParseAddrPort(strings.Replace(entry, "any:", "0.0.0.0:", 1))
		if err == nil && addr.Port() == dest.Port() && (addr.Addr().IsUnspecified() || addr == dest) {
			return true
		}
	}
	return false
}

func NewBridge() (Bridge, error) {
	var b Bridge
	for _, port := range []*uint16{&b.SOCKS, &b.DNS} {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return b, err
		}
		defer ln.Close()
		udp, err := net.ListenPacket("udp4", ln.Addr().String())
		if err != nil {
			return b, err
		}
		defer udp.Close()
		*port = uint16(ln.Addr().(*net.TCPAddr).Port)
	}
	return b, nil
}

func ConnectBridge(ctx context.Context, pipe net.Conn, r Request) (*os.File, net.Conn, error) {
	var err error
	deadline, _ := ctx.Deadline()
	pipe.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { pipe.Close() })
	defer stop()
	if err = json.NewEncoder(pipe).Encode(r); err == nil {
		var reply string
		err = json.NewDecoder(pipe).Decode(&reply)
		if err == nil && reply != "" {
			err = errors.New(reply)
		}
	}
	if err != nil {
		pipe.Close()
		return nil, nil, fmt.Errorf("启动 Wintun 失败：%w", err)
	}
	pipe.SetDeadline(time.Time{})
	return nil, pipe, nil
}
