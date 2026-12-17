//go:build darwin || linux

package tunhelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// The core inherits the descriptor. Its parent keeps the control connection
// open for exactly the lifetime of that core's TUN session.
func Open(ctx context.Context, request Request) (*os.File, net.Conn, error) {
	return OpenAt(ctx, socketPath(), request)
}

func OpenAt(ctx context.Context, path string, request Request) (*os.File, net.Conn, error) {
	if err := request.Validate(); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, nil, fmt.Errorf("无法连接 TUN 组件，请检查后台项目或重新安装：%w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	file, err := receiveDevice(conn.(*net.UnixConn), request)
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("创建 TUN 网卡失败：%w", err)
	}
	_ = conn.SetDeadline(time.Time{})
	return file, &session{conn.(*net.UnixConn)}, nil
}

type session struct {
	*net.UnixConn
}

// Wait for the helper to drop its last reference to utun. A rapid restart
// can otherwise race the removal of routes or reuse a still busy device name.
func (s *session) Close() error {
	if s.CloseWrite() == nil {
		_ = s.SetReadDeadline(time.Now().Add(time.Second))
		var end [1]byte
		_, _ = s.Read(end[:])
	}
	return s.UnixConn.Close()
}

func receiveDevice(conn *net.UnixConn, request Request) (*os.File, error) {
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return nil, err
	}
	buf := make([]byte, 1024)
	oob := make([]byte, unix.CmsgSpace(4))
	n, oobn, flags, _, err := conn.ReadMsgUnix(buf, oob)
	if err != nil {
		return nil, err
	}
	if oobn == 0 && n > 0 {
		return nil, errors.New(string(buf[:n]))
	}
	messages, err := unix.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(messages) != 1 {
		return nil, errors.New("组件未返回网卡")
	}
	fds, err := unix.ParseUnixRights(&messages[0])
	if err != nil || len(fds) != 1 || flags&unix.MSG_CTRUNC != 0 || n != 1 || buf[0] != 1 {
		for _, fd := range fds {
			unix.Close(fd)
		}
		return nil, errors.New("组件返回了无效的网卡")
	}
	unix.CloseOnExec(fds[0])
	return os.NewFile(uintptr(fds[0]), "utun"), nil
}
