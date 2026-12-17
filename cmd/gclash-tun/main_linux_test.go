package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gclash/internal/tunhelper"
)

func TestSystemdUnits(t *testing.T) {
	socket, service := units(1001)
	for _, arg := range []string{"ListenStream=/run/gclash-tun-1001.sock", "SocketUser=1001", "SocketMode=0600", "Accept=yes"} {
		if !strings.Contains(socket, arg) {
			t.Fatalf("socket missing %q", arg)
		}
	}
	if !strings.Contains(service, "ExecStart="+tunhelper.LinuxBinary+" serve 1001") || !strings.Contains(service, "StandardInput=socket") {
		t.Fatal("service is not bound to the expected user and socket")
	}
	bin, err := exec.LookPath("systemd-analyze")
	if err != nil {
		t.Skip("systemd-analyze unavailable")
	}
	base := filepath.Join(t.TempDir(), tunhelper.LinuxUnit(1001))
	// Verify both units without installing the helper or starting a service.
	service = strings.ReplaceAll(service, tunhelper.LinuxBinary, "/bin/true")
	for suffix, unit := range map[string]string{".socket": socket, "@.service": service} {
		if err := os.WriteFile(base+suffix, []byte(unit), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command(bin, "verify", base+".socket", base+"@.service").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
