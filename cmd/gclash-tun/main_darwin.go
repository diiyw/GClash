// gclash-tun runs under launchd. It can only create a temporary utun device
// for the account that installed it. The mihomo process remains unprivileged.
package main

import (
	"fmt"
	"net"
	"os"
	"strconv"

	tun "github.com/metacubex/sing-tun"
	"golang.org/x/sys/unix"
)

func main() {
	if os.Geteuid() != 0 || len(os.Args) != 2 {
		os.Exit(1)
	}
	uid, err := strconv.ParseUint(os.Args[1], 10, 32)
	if err != nil || uid == 0 {
		os.Exit(1)
	}
	// inetdCompatibility with Wait=false gives each request a connected
	// Unix socket on stdin. Authenticate before reading any client data.
	peer, err := unix.GetsockoptXucred(0, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil || peer.Uid != uint32(uid) {
		os.Exit(1)
	}
	conn, err := net.FileConn(os.Stdin)
	if err != nil {
		os.Exit(1)
	}
	defer conn.Close()
	if err := serve(conn.(*net.UnixConn)); err != nil {
		fmt.Fprint(conn, err)
	}
}

func prepareDevice(_ *tun.Options) error { return nil }

func deviceFD(deviceName string) (int, error) {
	// sing-tun owns the descriptor and DNS registration. Identify its socket
	// by the kernel-assigned UTUN_OPT_IFNAME, never by a client-supplied fd.
	entries, err := os.ReadDir("/dev/fd")
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		name, err := unix.GetsockoptString(fd, 2, 2) // SYSPROTO_CONTROL, UTUN_OPT_IFNAME
		if err != nil || name != deviceName {
			continue
		}
		return fd, nil
	}
	return 0, fmt.Errorf("无法获取 %s 虚拟网卡", deviceName)
}
