#!/usr/bin/env bash
# Exercise real packet routing without touching the host's routes or services.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export GCLASH_TEST_CORE="${GCLASH_CORE:-$(command -v mihomo)}"
test -x "$GCLASH_TEST_CORE"
cat > "$work/core" <<'CORE'
#!/bin/sh
exec setpriv --bounding-set=-all --inh-caps=-all --ambient-caps=-all "$GCLASH_TEST_CORE" "$@"
CORE
chmod +x "$work/core"
export GCLASH_CORE="$work/core" GCLASH_TUN_NETNS=1
go build -o "$work/helper" ./cmd/gclash-tun
go test -tags with_gvisor -c -o "$work/relay" ./cmd/gclash-tun
go test -c -o "$work/route.test" ./core
for mode in helper relay native; do
  export GCLASH_TUN_HELPER="$work/$mode" GCLASH_TEST_BRIDGE=0
  if [[ "$mode" == relay ]]; then export GCLASH_TEST_BRIDGE=1; fi
  if [[ "$mode" == native ]]; then export GCLASH_TUN_HELPER="" GCLASH_CORE="$GCLASH_TEST_CORE"; fi
  echo "Testing TUN ($mode)"
  unshare -Urn -- sh -ec '
    ip link set lo up
    ip link add test-uplink type dummy
    ip addr add 192.0.2.1/24 dev test-uplink
    ip link set test-uplink up
    ip route add default via 192.0.2.2
    rules=$(ip rule show)
    "$1" -test.run "^TestTunRoutesSelectedGroup$" -test.v -test.timeout 40s
    test "$rules" = "$(ip rule show)"
  ' test "$work/route.test"
done
