#!/usr/bin/env bash
# Repack Onix's Linux portable release as an installable Debian package.
set -euo pipefail
umask 022

version="${1:?usage: package-linux.sh VERSION}"
archive="${2:?usage: package-linux.sh VERSION ARCHIVE}"
output="${3:?usage: package-linux.sh VERSION ARCHIVE OUTPUT}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
payload="$(mktemp -d)"
trap 'rm -rf "$payload"' EXIT
chmod 755 "$payload"

mkdir -p "$payload/DEBIAN" "$payload/usr/lib/gclash" \
  "$payload/usr/share/applications" \
  "$payload/usr/share/icons/hicolor/scalable/apps"
tar -xzf "$archive" -C "$payload" --strip-components=1 \
  GClash/GClash GClash/GClash.svg GClash/resources
mv "$payload/GClash" "$payload/usr/lib/gclash/GClash"
(cd "$root" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$payload/usr/lib/gclash/gclash-tun" ./cmd/gclash-tun)
mv "$payload/GClash.svg" "$payload/usr/share/icons/hicolor/scalable/apps/gclash.svg"
[ -e "$payload/usr/lib/gclash/resources" ] || mv "$payload/resources" "$payload/usr/lib/gclash/resources"
cat >"$payload/usr/share/applications/gclash.desktop" <<'DESKTOP'
[Desktop Entry]
Type=Application
Name=GClash
Exec=/usr/lib/gclash/GClash
Icon=gclash
Terminal=false
Categories=Network;
DESKTOP
cat >"$payload/DEBIAN/control" <<CONTROL
Package: gclash
Version: ${version}-1
Section: net
Priority: optional
Architecture: $(dpkg --print-architecture)
License: MIT
Maintainer: diiyw <zhuohong@live.com>
Installed-Size: $(du -sk "$payload/usr" | cut -f1)
Depends: pkexec, systemd
Homepage: https://github.com/diiyw/GClash
Description: Desktop GUI for the mihomo proxy core
CONTROL
cat >"$payload/DEBIAN/postinst" <<'POSTINST'
#!/bin/sh
set -e
ln -sfn /usr/lib/gclash/GClash /usr/bin/gclash
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database -q /usr/share/applications || true
fi
if command -v gtk-update-icon-cache >/dev/null 2>&1; then
  gtk-update-icon-cache -q -t -f /usr/share/icons/hicolor || true
fi
# Interactive sudo apt installs can launch into the invoking user's desktop.
# In-app updates already relaunch from their original session after dpkg exits.
if [ -n "${SUDO_USER:-}" ] && [ "${SUDO_UID:-0}" != 0 ] && [ -z "${PKEXEC_UID:-}" ] &&
   [ "${DEBIAN_FRONTEND:-}" != noninteractive ] && [ -S "/run/user/$SUDO_UID/bus" ]; then
  if runuser -u "$SUDO_USER" -- env XDG_RUNTIME_DIR="/run/user/$SUDO_UID" \
       systemctl --user --quiet is-active graphical-session.target &&
     ! pgrep -u "$SUDO_UID" -x GClash >/dev/null; then
    runuser -u "$SUDO_USER" -- env XDG_RUNTIME_DIR="/run/user/$SUDO_UID" \
      systemd-run --user --quiet --collect /usr/lib/gclash/GClash || true
  fi
fi
POSTINST
cat >"$payload/DEBIAN/prerm" <<'PRERM'
#!/bin/sh
# Preserve the account-specific sockets on upgrades. On removal, do not
# leave systemd trying to activate a program that will no longer exist.
if [ "$1" = remove ]; then
  for socket in /etc/systemd/system/gclash-tun-*.socket; do
    [ -f "$socket" ] || continue
    name=${socket##*/}
    uid=${name#gclash-tun-}
    uid=${uid%.socket}
    case "$uid" in ''|*[!0-9]*) continue ;; esac
    systemctl disable --now "$name" || true
    rm -f "$socket" "/etc/systemd/system/gclash-tun-$uid@.service"
  done
  systemctl daemon-reload || true
fi
rm -f /usr/bin/gclash
PRERM
chmod 755 "$payload/DEBIAN/postinst" "$payload/DEBIAN/prerm" \
  "$payload/usr/lib/gclash/GClash" "$payload/usr/lib/gclash/gclash-tun"
(cd "$payload" && find usr -type f -print0 | sort -z | xargs -0 md5sum > DEBIAN/md5sums)
# Compress the GUI and helper together so xz can share their Go runtime code.
dpkg-deb --root-owner-group -Zxz -z8 -Sextreme --build "$payload" "$output"
