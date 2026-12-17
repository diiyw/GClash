//go:build !windows

package autostart

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestDesktopEntry(t *testing.T) {
	entry, err := desktopEntry(`/opt/My App/$user "100%"/GClash`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(entry, `Exec="/opt/My App/\\$user \\"100%%\\"/GClash"`) {
		t.Fatalf("invalid executable quoting: %s", entry)
	}
	if _, err := desktopEntry("/opt/App\nName=other"); err == nil {
		t.Fatal("allowed extra desktop keys")
	}
}

func TestLaunchAgent(t *testing.T) {
	exe := "/Applications/A & B/GClash.app/Contents/MacOS/GClash"
	var plist struct {
		Arguments []string `xml:"dict>array>string"`
	}
	if err := xml.Unmarshal([]byte(launchAgent(exe)), &plist); err != nil {
		t.Fatal(err)
	}
	if len(plist.Arguments) != 1 || plist.Arguments[0] != exe {
		t.Fatalf("launch arguments = %q", plist.Arguments)
	}
}
