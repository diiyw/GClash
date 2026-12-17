//go:build windows || linux

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
	"time"

	"gclash/internal/tunhelper"
	tun "github.com/metacubex/sing-tun"
	"github.com/metacubex/sing/common/buf"
	"github.com/metacubex/sing/common/bufio"
	"github.com/metacubex/sing/common/canceler"
	"github.com/metacubex/sing/common/control"
	"github.com/metacubex/sing/common/logger"
	M "github.com/metacubex/sing/common/metadata"
	N "github.com/metacubex/sing/common/network"
	"github.com/metacubex/sing/common/udpnat"
	"github.com/metacubex/sing/protocol/socks"
)

// A Wintun session belongs to the service. Forward traffic to the regular
// user's core so no subscription, proxy executable or rule runs as SYSTEM.
type bridgeHandler struct {
	tunhelper.Bridge
	proxy *socks.Client
	*udpnat.Service[netip.AddrPort]
}

type loopbackDialer struct{ N.DefaultDialer }

func (d *loopbackDialer) DialContext(ctx context.Context, network string, addr M.Socksaddr) (net.Conn, error) {
	// A SOCKS UDP response may advertise a bind address. Never dial off-host.
	if addr.Addr.IsUnspecified() {
		addr.Addr = netip.MustParseAddr("127.0.0.1")
	}
	if !addr.Addr.IsLoopback() || addr.Fqdn != "" {
		return nil, errors.New("non-local TUN relay")
	}
	return d.DefaultDialer.DialContext(ctx, network, addr)
}

func localAddress(port uint16) M.Socksaddr {
	return M.Socksaddr{Addr: netip.MustParseAddr("127.0.0.1"), Port: port}
}

func startBridge(ctx context.Context, device tun.Tun, options tun.Options, b tunhelper.Bridge) (tun.Stack, error) {
	h := &bridgeHandler{Bridge: b, proxy: socks.NewClient(&loopbackDialer{}, localAddress(b.SOCKS), socks.Version5, "", "")}
	h.Service = udpnat.New[netip.AddrPort](120, h)
	stack, err := tun.NewStack(b.Stack, tun.StackOptions{
		Context: ctx, Tun: device, TunOptions: options, Handler: h, Logger: logger.NOP(),
		InterfaceFinder: control.NewDefaultInterfaceFinder(), UDPTimeout: 2 * time.Minute,
	})
	if err != nil {
		return nil, err
	}
	if err := stack.Start(); err != nil {
		stack.Close()
		return nil, err
	}
	return stack, nil
}

func (*bridgeHandler) NewError(context.Context, error) {}
func (*bridgeHandler) PrepareConnection(string, M.Socksaddr, M.Socksaddr, tun.DirectRouteContext, time.Duration) (tun.DirectRouteDestination, error) {
	return nil, nil
}

func (h *bridgeHandler) NewConnection(ctx context.Context, in net.Conn, m M.Metadata) error {
	defer in.Close()
	var out net.Conn
	var err error
	if h.IsDNS("tcp", m.Destination.AddrPort()) {
		out, err = (&net.Dialer{}).DialContext(ctx, "tcp", localAddress(h.DNS).String())
	} else {
		out, err = h.proxy.DialContext(ctx, "tcp", m.Destination)
	}
	if err != nil {
		return err
	}
	defer out.Close()
	return bufio.CopyConn(ctx, in, out)
}

func (h *bridgeHandler) NewPacket(ctx context.Context, key netip.AddrPort, packet *buf.Buffer, m M.Metadata, init func(N.PacketConn) N.PacketWriter) {
	if !h.IsDNS("udp", m.Destination.AddrPort()) {
		h.Service.NewPacket(ctx, key, packet, m, init)
		return
	}
	writer := init(nil)
	go func() {
		defer packet.Release()
		conn, err := (&net.Dialer{}).DialContext(ctx, "udp", localAddress(h.DNS).String())
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write(packet.Bytes()); err != nil {
			return
		}
		reply := buf.NewSize(65535)
		reply.Resize(N.CalculateFrontHeadroom(writer), 0)
		if _, err := reply.ReadOnceFrom(conn); err != nil {
			reply.Release()
			return
		}
		_ = writer.WritePacket(reply, m.Destination)
	}()
}

func (h *bridgeHandler) NewPacketConnection(ctx context.Context, in N.PacketConn, m M.Metadata) error {
	out, err := h.proxy.ListenPacket(ctx, m.Destination)
	if err != nil {
		return err
	}
	defer out.Close()
	ctx, packets := canceler.NewTimeoutPacketConn(ctx, in, 2*time.Minute)
	return bufio.CopyPacketConn(ctx, packets, bufio.NewPacketConn(out))
}

func handle(ctx context.Context, conn net.Conn) {
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	encoder := json.NewEncoder(conn)
	var r tunhelper.Request
	if err := json.NewDecoder(io.LimitReader(conn, 32768)).Decode(&r); err != nil {
		return
	}
	if err := r.Validate(); err != nil {
		encoder.Encode(err.Error())
		return
	}
	if err := r.Bridge.Validate(); err != nil {
		encoder.Encode(err.Error())
		return
	}
	options := deviceOptions(r)
	if _, err := net.InterfaceByName(options.Name); err == nil {
		encoder.Encode("网卡名称已被占用")
		return
	}
	if err := prepareDevice(&options); err != nil {
		encoder.Encode(err.Error())
		return
	}
	device, err := tun.New(options)
	if err != nil {
		encoder.Encode(err.Error())
		return
	}
	defer device.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stack, err := startBridge(ctx, device, options, r.Bridge)
	if err != nil {
		encoder.Encode(err.Error())
		return
	}
	defer stack.Close()
	if encoder.Encode("") != nil {
		return
	}
	conn.SetDeadline(time.Time{})
	var end [1]byte
	_, _ = conn.Read(end[:])
}
