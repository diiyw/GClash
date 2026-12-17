package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"gclash/internal/tunhelper"
	tun "github.com/metacubex/sing-tun"
	"github.com/sagernet/netlink"
	"golang.org/x/sys/unix"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if os.Geteuid() != 0 {
		return os.ErrPermission
	}
	if len(os.Args) == 2 {
		uid, err := strconv.ParseUint(os.Getenv("PKEXEC_UID"), 10, 32)
		if err != nil || uid == 0 {
			return os.ErrPermission
		}
		return manageUnits(int(uid), os.Args[1])
	}
	if len(os.Args) != 3 || os.Args[1] != "serve" {
		return os.ErrInvalid
	}
	peer, err := unix.GetsockoptUcred(0, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil || strconv.Itoa(int(peer.Uid)) != os.Args[2] {
		return os.ErrPermission
	}
	conn, err := net.FileConn(os.Stdin)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := serve(conn.(*net.UnixConn)); err != nil {
		fmt.Fprint(conn, err)
	}
	return nil
}

func units(uid int) (string, string) {
	return fmt.Sprintf(`[Unit]
Description=GClash TUN socket for UID %[1]d
[Socket]
ListenStream=/run/%[2]s.sock
SocketUser=%[1]d
SocketMode=0600
Accept=yes
MaxConnections=1
RemoveOnStop=yes
[Install]
WantedBy=sockets.target
`, uid, tunhelper.LinuxUnit(uid)), fmt.Sprintf(`[Unit]
Description=GClash TUN adapter for UID %d
[Service]
ExecStart=%s serve %d
StandardInput=socket
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
`, uid, tunhelper.LinuxBinary, uid)
}

func manageUnits(uid int, action string) error {
	name := tunhelper.LinuxUnit(uid)
	socket := name + ".socket"
	path := "/etc/systemd/system/" + name
	ctl := func(args ...string) error {
		cmd := exec.Command("/usr/bin/systemctl", args...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	remove := func() error {
		for _, suffix := range []string{".socket", "@.service"} {
			if err := os.Remove(path + suffix); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return ctl("daemon-reload")
	}
	switch action {
	case "install":
		if _, err := os.Stat("/dev/net/tun"); err != nil {
			return errors.New("缺少 /dev/net/tun，请检查系统 TUN 驱动")
		}
		socketText, serviceText := units(uid)
		if err := os.WriteFile(path+"@.service", []byte(serviceText), 0644); err != nil {
			return err
		}
		if err := os.WriteFile(path+".socket", []byte(socketText), 0644); err != nil {
			return err
		}
		if err := ctl("daemon-reload"); err != nil {
			return err
		}
		if err := ctl("enable", "--now", socket); err != nil {
			_ = ctl("disable", "--now", socket)
			return errors.Join(err, remove())
		}
		return nil
	case "uninstall":
		if err := ctl("disable", "--now", socket); err != nil {
			return err
		}
		return remove()
	default:
		return os.ErrInvalid
	}
}

func prepareDevice(options *tun.Options) error {
	if _, err := net.InterfaceByName(options.Name); err == nil {
		return fmt.Errorf("网卡 %s 已被占用", options.Name)
	}
	// sing-tun manages a block of policy rules. Never clear an occupied block.
	options.IPRoute2RuleIndex = tun.DefaultIPRoute2RuleIndex
	if options.AutoRoute {
		rules, err := netlink.RuleList(netlink.FAMILY_ALL)
		if err != nil {
			return err
		}
		for _, rule := range rules {
			if rule.Priority >= options.IPRoute2RuleIndex && rule.Priority <= options.IPRoute2RuleIndex+10 {
				return errors.New("TUN 路由规则优先级已被占用，请先关闭其他 VPN")
			}
		}
	}
	return nil
}

func deviceFD(deviceName string) (int, error) {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return 0, err
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		if err != nil || fd < 3 {
			continue
		}
		path, _ := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if !strings.HasSuffix(path, "/net/tun") {
			continue
		}
		ifr, err := unix.NewIfreq("")
		if err != nil {
			return 0, err
		}
		if unix.IoctlIfreq(fd, unix.TUNGETIFF, ifr) == nil && ifr.Name() == deviceName {
			return fd, nil
		}
	}
	return 0, fmt.Errorf("未找到 TUN 网卡 %s", deviceName)
}
