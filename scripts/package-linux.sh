#!/usr/bin/env bash
# Repack Onix's Linux portable release as an installable Debian package.
set -euo pipefail

version="${1:?usage: package-linux.sh VERSION}"
archive="${2:?usage: package-linux.sh VERSION ARCHIVE}"
output="${3:?usage: package-linux.sh VERSION ARCHIVE OUTPUT}"
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
stage="$root/dist/linux/.deb-stage"
payload="$stage/payload"
deb_arch="$(dpkg --print-architecture)"

rm -rf "$stage"
mkdir -p "$payload/usr/lib/gclash" \
  "$payload/usr/share/applications" \
  "$payload/usr/share/icons/hicolor/scalable/apps"
tar -xzf "$archive" -C "$payload" --strip-components=1 \
  GClash/GClash GClash/GClash.svg GClash/resources
mv "$payload/GClash" "$payload/usr/lib/gclash/GClash"
(cd "$root" && CGO_ENABLED=0 go build -trimpath -o "$payload/usr/lib/gclash/gclash-tun" ./cmd/gclash-tun)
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
cat >"$stage/postinstall.sh" <<'POSTINST'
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
cat >"$stage/preremove.sh" <<'PRERM'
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
chmod 755 "$stage/postinstall.sh" "$stage/preremove.sh" \
  "$payload/usr/lib/gclash/GClash" "$payload/usr/lib/gclash/gclash-tun"
sed -e "s|__VERSION__|$version|g" \
    -e "s|__ARCH__|$deb_arch|g" \
    -e "s|__STAGE__|$payload|g" \
    -e "s|__ROOT__|$stage|g" \
    "$root/scripts/nfpm.yaml.tmpl" > "$stage/nfpm.yaml"
nfpm package --config "$stage/nfpm.yaml" --packager deb --target "$output"
