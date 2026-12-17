//go:build darwin || linux

package main

import (
	"encoding/json"
	"io"
	"net"
	"time"

	"gclash/internal/tunhelper"
	tun "github.com/metacubex/sing-tun"
	"golang.org/x/sys/unix"
)

func serve(conn *net.UnixConn) error {
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	var request tunhelper.Request
	if err := json.NewDecoder(io.LimitReader(conn, 32768)).Decode(&request); err != nil {
		return err
	}
	if err := request.Validate(); err != nil {
		return err
	}
	options := deviceOptions(request)
	if err := prepareDevice(&options); err != nil {
		return err
	}
	device, err := tun.New(options)
	if err != nil {
		return err
	}
	defer device.Close()
	fd, err := deviceFD(options.Name)
	if err != nil {
		return err
	}
	if _, _, err := conn.WriteMsgUnix([]byte{1}, unix.UnixRights(fd), nil); err != nil {
		return err
	}
	// EOF releases the interface and any temporary system DNS registration.
	_ = conn.SetDeadline(time.Time{})
	var end [1]byte
	_, _ = conn.Read(end[:])
	return nil
}
