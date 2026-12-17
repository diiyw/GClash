package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"gclash/internal/tunhelper"

	"github.com/Microsoft/go-winio"
	tun "github.com/metacubex/sing-tun"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func main() {
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	sid, err := windows.StringToSid(os.Args[2])
	if err != nil || sid.String() != os.Args[2] {
		os.Exit(2)
	}
	name := tunhelper.ServiceName(sid.String())
	if os.Args[1] == "serve" {
		err = svc.Run(name, service{sid.String()})
	} else {
		err = manage(name, sid.String(), os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func manage(name, sid, action string) error {
	path, err := tunhelper.WindowsBinary()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil || !strings.EqualFold(exe, path) {
		return os.ErrPermission
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	s, err := manager.OpenService(name)
	if action == "uninstall" {
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return nil
		}
		if err != nil {
			return err
		}
		defer s.Close()
		if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return err
		}
		return s.Delete()
	}
	if action != "install" {
		return os.ErrInvalid
	}
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		s, err = manager.CreateService(name, path, mgr.Config{DisplayName: "GClash TUN (" + sid + ")", StartType: mgr.StartAutomatic}, "serve", sid)
	}
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return err
	}
	return nil
}

type service struct{ sid string }

func (s service) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	listener, err := winio.ListenPipe(tunhelper.PipeName(s.sid), &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;SY)(A;;GRGW;;;" + s.sid + ")",
	})
	if err != nil {
		return false, 1
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			stop := context.AfterFunc(ctx, func() { conn.Close() })
			handle(ctx, conn)
			stop()
			conn.Close()
		}
	}()
	running := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	status <- running
	for {
		select {
		case <-done:
			cancel()
			listener.Close()
			return false, 1
		case change := <-requests:
			switch change.Cmd {
			case svc.Interrogate:
				status <- running
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				listener.Close()
				<-done
				return false, 0
			}
		}
	}
}

func prepareDevice(_ *tun.Options) error { return nil }
