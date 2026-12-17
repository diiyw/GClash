//go:build darwin || linux

package tunhelper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReceiveDevice(t *testing.T) {
	for _, test := range []string{"descriptor", "error", "cancel"} {
		t.Run(test, func(t *testing.T) {
			// macOS limits Unix socket paths to 104 bytes.
			dir, err := os.MkdirTemp("/tmp", "gclash-test-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(dir)
			addr := &net.UnixAddr{Name: filepath.Join(dir, "socket"), Net: "unix"}
			listener, err := net.ListenUnix("unix", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			request := Request{Device: "utun7", MTU: 1500}
			done := make(chan error, 1)
			go func() {
				conn, err := listener.AcceptUnix()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				var req Request
				if err := json.NewDecoder(conn).Decode(&req); err != nil || req.Device != request.Device {
					done <- errors.New("wrong device request")
					return
				}
				switch test {
				case "descriptor":
					reader, writer, err := os.Pipe()
					if err != nil {
						done <- err
						return
					}
					defer reader.Close()
					_, _ = writer.WriteString("tunnel")
					writer.Close()
					if _, _, err := conn.WriteMsgUnix([]byte{1}, unix.UnixRights(int(reader.Fd())), nil); err != nil {
						done <- err
						return
					}
				case "error":
					_, err := conn.Write([]byte("device busy"))
					done <- err
					return
				case "cancel":
					cancel()
				}
				_, err = conn.Read(make([]byte, 1))
				if errors.Is(err, io.EOF) {
					err = nil
				}
				done <- err
			}()
			device, conn, err := OpenAt(ctx, addr.Name, request)
			if test == "descriptor" {
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(device)
				device.Close()
				conn.Close()
				if err != nil || string(data) != "tunnel" {
					t.Fatalf("fd: %q, %v", data, err)
				}
			} else if err == nil || device != nil || conn != nil || test == "error" && !strings.Contains(err.Error(), "device busy") {
				t.Fatalf("unexpected response: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
