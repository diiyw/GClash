package tunhelper

import (
	"crypto/sha256"
	"encoding/xml"
	"net/netip"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestJobIsAccountScoped(t *testing.T) {
	j := userJob(501)
	if err := xml.Unmarshal([]byte(j.manifest()), new(any)); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{j.binary, j.socket, j.label, "<string>501</string>", "inetdCompatibility", "<false/>"} {
		if !strings.Contains(j.manifest(), value) {
			t.Fatalf("job missing %q", value)
		}
	}
	source := "/Applications/John's $(echo example)/gclash-tun"
	install := j.installScript(source, sha256.Sum256([]byte("helper")))
	remove := j.removeScript()
	for _, value := range []string{j.binary, j.plist, j.socket, "bootout system/" + j.label} {
		if !strings.Contains(remove, value) {
			t.Fatalf("uninstall missing %q", value)
		}
	}
	if !strings.Contains(install, `'/Applications/John'\''s $(echo example)/gclash-tun'`) ||
		strings.Contains(remove, "502") || strings.Contains(remove, "/Applications") {
		t.Fatal("installer did not isolate the source path from privileged operations")
	}
	if runtime.GOOS != "windows" {
		for _, script := range []string{install, remove} {
			if out, err := exec.Command("/bin/sh", "-n", "-c", script).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
	}
}

func TestDeviceRequests(t *testing.T) {
	for _, invalid := range []Request{
		{Device: "en0"}, {Device: "utun-1"}, {Device: "utun1\n"}, {Device: "utun01"},
		{MTU: 1}, {MTU: 65536}, {MTU: 1200, IPv6: true}, {DNSMode: "invalid"},
		{Include: []netip.Prefix{{}}}, {Exclude: make([]netip.Prefix, 257)},
	} {
		if invalid.validateFor("darwin") == nil {
			t.Errorf("accepted invalid request %+v", invalid)
		}
	}
	for _, valid := range []Request{{}, {Device: "utun2", MTU: 1500, IPv6: true, DNSMode: "native", AutoRoute: true}} {
		if err := valid.Validate(); err != nil {
			t.Error(err)
		}
	}
}
