package tunhelper

import (
	"fmt"
	"strconv"
	"strings"
)

// Each account has a distinct launchd job. Only fixed paths derived from the
// numeric uid are ever removed by the privileged installer.
type job struct {
	label, binary, plist, socket string
	uid                          int
}

func userJob(uid int) job {
	label := "com.gclash.desktop.tun." + strconv.Itoa(uid)
	return job{
		label: label, uid: uid,
		binary: "/Library/PrivilegedHelperTools/" + label,
		plist:  "/Library/LaunchDaemons/" + label + ".plist",
		socket: "/var/run/" + label + ".sock",
	}
}

func (j job) manifest() string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>%d</string></array>
<key>inetdCompatibility</key><dict><key>Wait</key><false/></dict>
<key>Sockets</key><dict><key>Listeners</key><dict>
<key>SockPathName</key><string>%s</string>
<key>SockPathMode</key><integer>438</integer>
</dict></dict>
</dict></plist>`, j.label, j.binary, j.uid, j.socket)
}

func (j job) removeScript() string {
	return fmt.Sprintf(`set -eu
if /bin/launchctl print system/%[1]s >/dev/null 2>&1; then
    /bin/launchctl bootout system/%[1]s
fi
/bin/rm -f '%[2]s' '%[3]s' '%[4]s'
`, j.label, j.plist, j.binary, j.socket)
}

// Verify the staged copy before publishing it. The app may live in a
// user-writable directory and the authorization dialog can stay up for minutes.
func (j job) installScript(source string, digest [32]byte) string {
	quoted := "'" + strings.ReplaceAll(source, "'", "'\\''") + "'"
	return fmt.Sprintf(`set -eu
umask 022
stage=$(/usr/bin/mktemp -d /private/var/tmp/gclash-tun.XXXXXXXX)
trap '/bin/rm -f "$stage/helper" "$stage/daemon.plist"; /bin/rmdir "$stage"' EXIT
/usr/bin/install -o root -g wheel -m 0755 %s "$stage/helper"
echo '%x  '"$stage/helper" | /usr/bin/shasum -a 256 -c - >/dev/null
/usr/bin/codesign --verify --strict "$stage/helper"
/bin/cat > "$stage/daemon.plist" <<'PLIST'
%s
PLIST
/usr/bin/plutil -lint "$stage/daemon.plist" >/dev/null
/bin/mkdir -p /Library/PrivilegedHelperTools /Library/LaunchDaemons
%s
/bin/mv "$stage/helper" '%s'
/bin/mv "$stage/daemon.plist" '%s'
if ! /bin/launchctl bootstrap system '%s'; then
    /bin/rm -f '%s' '%s'
    exit 1
fi
`, quoted, digest, j.manifest(), j.removeScript(), j.binary, j.plist, j.plist, j.plist, j.binary)
}
