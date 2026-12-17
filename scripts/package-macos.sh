#!/bin/bash
set -euo pipefail
version=${1:?usage: package-macos.sh VERSION ARCH}
arch=${2:?usage: package-macos.sh VERSION ARCH}
root=$(cd "$(dirname "$0")/.." && pwd)
out="$root/dist/macos"
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

# Both the drag-to-Applications image and the updater's installer carry the same bundle.
mkdir "$stage/image"
app="$stage/image/GClash.app"
ditto "$out/GClash.app" "$app"
numeric=${version%%-*}
/usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString $numeric" "$app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Set :CFBundleVersion $numeric" "$app/Contents/Info.plist"
mkdir -p "$app/Contents/Helpers"
(cd "$root" && CGO_ENABLED=0 GOOS=darwin GOARCH="$arch" go build -trimpath -ldflags "-s -w" -o "$app/Contents/Helpers/gclash-tun" ./cmd/gclash-tun)
codesign --force --sign - "$app/Contents/Helpers/gclash-tun"
codesign --force --sign - "$app"
codesign --verify --deep --strict "$app"

pkgbuild --analyze --root "$stage/image" "$stage/components.plist"
/usr/libexec/PlistBuddy -c 'Set :0:BundleIsRelocatable false' "$stage/components.plist"
# Old DMGs advertised 1.0.0 even when the GClash release tag was 0.x.
/usr/libexec/PlistBuddy -c 'Set :0:BundleIsVersionChecked false' "$stage/components.plist"
# Match Go 1.27's deployment target when selecting the payload compression.
pkgbuild --min-os-version 13.0 --compression latest \
  --root "$stage/image" --component-plist "$stage/components.plist" \
  --identifier com.gclash.desktop --version "$version" --install-location /Applications \
  --scripts "$root/scripts/macos" "$out/GClash_${version}_${arch}.pkg"
ln -s /Applications "$stage/image/Applications"
hdiutil create -ov -format ULMO -volname GClash -srcfolder "$stage/image" "$out/GClash_${version}_${arch}.dmg"
