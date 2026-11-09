# GClash

A desktop GUI for the [mihomo](https://github.com/MetaCubeX/mihomo) core, written
in Go on the [Onix](https://github.com/onix-engine/onix) HTML/CSS UI engine.

GClash does **not** link the core as a library. It writes a `config.yaml`, starts
`mihomo` as a separate child process, and drives it entirely over the RESTful
controller API — the same interface used by every other mihomo dashboard. The
core can therefore be upgraded, replaced or run by hand without rebuilding the
GUI.

## Features

- **Node management** — import share links (`ss://`, `socks5://`, `http(s)://`,
  `trojan://`) in bulk, pick the active node, delete nodes, and measure real
  latency through the core.
- **Subscription management** — add remote subscriptions, refresh one or all of
  them, and see node counts, last update time and failures. Both base64 share-link
  lists and clash/mihomo YAML `proxies:` documents are parsed.
- **System proxy** — one switch writes the desktop proxy settings
  (`gsettings` on Linux, WinINet registry on Windows, `networksetup` on macOS) and
  reverts them on shutdown or on the next launch after a crash.
- **TUN mode** — one switch patches the core's TUN inbound with `auto-route` and
  DNS hijacking; a device the kernel refuses is reported and the switch is
  rolled back instead of silently doing nothing.
- **Proxy modes** — global / rule / direct pills that `PATCH /configs`
  immediately and persist the choice. The overview switches to the matching
  selector: GCLASH for rules, GLOBAL for global, and DIRECT for direct.
- **Live status** — upload/download rate, total traffic, active connections,
  the core's resident memory, plus the currently selected node.
- **Core version** — the sidebar shows the version of the process that is
  actually running, e.g. `MIHOMO 内核 v1.19.33`.
- **Automatic core install** — a missing core is downloaded for the current
  platform on first launch, with a banner and a live progress bar.
- **Rules** — a 规则 page that applies the `rules:` field of every
  subscription, shows the rule table the running core has loaded
  (`GET /rules`), and adds hand-written rules through a dialog with type,
  content and policy selectors (DIRECT / REJECT / GCLASH / any node).
- **Logs** — a 日志 page that merges the core's `/logs` stream with GClash's own
  actions, filterable by source (全部 / 内核 / GUI), with 刷新 and 清空.
- **Iconic navigation** — every sidebar entry leads with an SVG icon
  (`resources/app/icons/nav-*.svg`); the active row swaps to its `-active`
  variant, because the rasterizer bakes an SVG's paint into the texture.

## Layout

```
main.go                Onix entry point; the scene forwards input to the module
resources/app/         The whole UI: mod.json, app.html and the module behaviour
resources/app/icons/   Sidebar icons (nav-*.svg, plus the -active accent variants)
core/                  Settings store, core process + REST client, subscription
                       fetch, and per-platform system-proxy backends
```

`core` is deliberately UI-free. `core/client.go` is a thin REST client
(`/configs`, `/proxies`, `/connections`, `/version`), `core/process.go` locates,
starts, reaps and stops the `mihomo` executable, and `core/engine.go` composes
them: build YAML from the store, reload it, then forward the UI actions. The Onix
module only translates DOM events into those calls and renders the result.

## Locating the core

The order is:

1. `Settings.CoreBinary` — the path field in 设置 → 内核;
2. `$GCLASH_CORE`;
3. `<config dir>/mihomo` (or `mihomo.exe` on Windows);
4. `PATH`.

If none exists the window opens, the sidebar reads `MIHOMO 内核 未运行`, and a
banner at the top of the window offers the automatic install.

## Automatic core install

On first launch GClash detects the missing core and downloads one for the
current platform by itself:

1. `GET https://api.github.com/repos/MetaCubeX/mihomo/releases/latest` — the
   newest tag and its assets;
2. pick the asset for `GOOS`/`GOARCH` — `amd64` prefers the `-compatible`
   build, 32 bit ARM maps to `armv7` (`GOARM`), the `-v1/-v2/-v3` variants are
   the last resort;
3. download `.gz` (unix) or `.zip` (Windows) into the config directory with
   live progress, retrying transient network errors up to three times;
4. unpack over `<config dir>/mihomo`, `chmod 0755`, and verify by running
   `mihomo -v`;
5. apply the configuration, so the core comes up immediately.

The UI mirrors this: a banner at the top plus a progress bar with stage, byte
percentage and the asset name, then the sidebar switches to the new version. A
failure keeps the banner up, shows the reason and turns the button into 重试.

Knobs:

| Variable | Effect |
|---|---|
| `GCLASH_NO_AUTO_INSTALL=0` | never download automatically, only via the button |
| `GCLASH_RELEASE_API` | release endpoint override (mirror or test server) |

Downloads honor `HTTP_PROXY`/`HTTPS_PROXY` but ignore the desktop proxy
settings, because those usually point at the core that is not installed yet.

## Nodes

订阅管理 is a two-column card grid as well: each card shows the label, the URL
as secondary text, the node/group counts, the last update time and two
icon-only actions (↻ update, ✕ delete) that carry their meaning in the tooltip.

Adding a subscription only asks for the URL, and the card label is the name of
the document that URL serves: a subscription is really one downloaded YAML file,
so the label is that file's name. The server's `Content-Disposition` file name
wins when it sends one; otherwise the last segment of the URL is used
(`…/sub/abc.yaml` → `abc.yaml`), and only a link with no file name at all falls
back to the host (`…/api/v1/subscribe?token=x` → `proxy.example.com`). The label
follows every refresh until a name of your own is stored, so a card never shows
a long URL. Node labels can still be changed through the store API
(`SetNodeRename`), which keeps
a `Renames[providerName] = label` mapping on the subscription so the label
survives the next refresh: the fetched node keeps the provider name in
`Node.Original` and the label in `Node.Name`, and the subscription's groups are
rewritten to the label too.

Node cards and the overview preview are both switch targets: clicking anywhere on
a card selects that node, so there is no separate 使用 button. The small ✕ stays a
distinct target inside the card so deleting never selects.

Both node surfaces render the same card grid — 节点管理 (the full list) and the
当前节点 preview on 概览 — so a node looks identical wherever it appears. Three
cards per row at the default window width; each card carries the node name, a
delay badge, the protocol tag, a selection dot and its action (删除 in the list,
nothing in the preview). Long names are clipped with an ellipsis while the full
name stays in the store and in the generated config.

节点管理 files the cards under collapsible groups that mirror the proxy-groups
the subscription itself ships, in the subscription's own order and with the
members in each group's order. A node commonly appears in several selectors, so
it is shown once per group it belongs to. Anything no selector mentions — and
every hand-imported link — lands in a trailing 未分组 bucket, so a node is never
hidden. A group header shows its name, the group type and subscription host, the
node count and a ▾/▸ caret; clicking it folds or unfolds that group, and 全部展开
/ 全部折叠 drive every group at once. The fold state is keyed by group name, so it
survives a redraw. Because groups reorder the page, card and delete controls are
addressed by node id (`pick-<id>`, `delnode-<id>`) rather than by their position
in the list.

Node names are kept exactly as the provider ships them. The subscription label is
metadata only — it is never prefixed onto a node name, because that pushed the
real name out of the card and left only the label visible. Older builds did add
the prefix (`Lan · 香港-直连`); those names are rewritten on load. Two
subscriptions that ship the same node name keep unique entries by appending a
suffix, and the group members follow the same rename.

A subscription without a name is labelled with the downloaded file name
(`https://proxy.example.com/sub/x.yaml` → `x.yaml`), or its host when the URL
carries no file name, so the URL never stands in for a name either. A label an
earlier build derived from the URL — the whole link or just its host — is
rewritten to the file name on load; a name you chose is kept.

## Subscriptions

Refreshing a subscription replaces its node objects. A stored selection whose
node no longer exists would make the core answer `400 Selector update error:
proxy not exist`, which used to fail the whole update. The engine now checks the
name against the core's proxy list and, when it is gone, keeps the core's current
choice and logs a warning instead of failing. A rename that collides with an
existing name is re-pointed at the surviving node.

A subscription is more than a node list: providers often ship `proxy-groups`
that nodes reference through `dialer-proxy`, and mihomo aborts at startup when
such a reference cannot be resolved (`proxy [x] dialer-proxy [y] not found`).
GClash therefore keeps three things from a downloaded document:

- **nodes** — every mapping under `proxies:`
- **groups** — `proxy-groups`, stored on the subscription itself so deleting the
  subscription removes them too
- **members** — a group member list is filtered against the names that really
  exist, and a group that ends up empty is dropped

Node and group names both get the subscription name as a prefix (`Lan · 手动选择`),
so members are renamed with the same rule; otherwise every member would look
unknown and the group would collapse to a single entry.

The generated `config.yaml` writes `name`/`type`/`server`/`port` exactly once —
`ParseSubscription` stores the raw mapping, so a naive copy would produce a
duplicate YAML key and mihomo would answer `mapping key "type" already defined`.
A `dialer-proxy` whose target did not survive is dropped rather than emitted, so
a stale record can never stop the core from starting.

## Rules

The 规则 page shows three sections:

- **订阅规则** — the `rules:` field each subscription document ships, stored on
  the subscription and applied directly. A document with an invalid rule keeps
  its nodes; the rules are skipped. Two-part payload entries such as
  `DOMAIN-SUFFIX,example.com` use the `GCLASH` selector, as do entries whose
  outbound is `PROXY`; explicit outbounds are preserved and a terminal `MATCH`
  is replaced by GClash's own.
- **新增规则** — hand-written rules (`Settings.ExtraRules`) added through a
  centered dialog with three selectors: 规则类型 (DOMAIN-SUFFIX, IP-CIDR, GEOIP,
  …, each labelled in Chinese), 代理内容 and 代理策略 (DIRECT, REJECT, GCLASH
  or a proxy-group — never an individual node, so the rule follows the group's
  active node). They apply after the subscription rules, before the
  local-network fallback and the terminal `MATCH,GCLASH`.
- **内核规则** — the rule table the running core reports through `GET /rules`.

## Logs

The 日志 view merges two sources, each keeping the last 500 lines in memory:

| Source | Where it comes from | Where it is persisted |
|---|---|---|
| 内核 | the RESTful `/logs` event stream (`?level=` follows 设置 → 日志等级) | `mihomo.log`, rewritten on every core start |
| GUI | GClash itself — config applies, mode switches, proxy/TUN toggles, errors | `gui.log`, appended |

The core emits its startup lines before a stream can be subscribed, so the engine
seeds the store from `mihomo.log` first and then follows the stream; the merged
view is sorted chronologically. If the stream breaks, a warning is logged and the
file tail remains readable.

`core.LogStore` is the shared ring buffer, `Client.Logs` is the stream reader and
`Engine.watchLogs` connects them. Both streams are cancelled on shutdown and
replaced on reload.

## Data

Settings, nodes and subscriptions live in one file:

- `$GCLASH_HOME/gclash.json`, or
- `$XDG_CONFIG_HOME/gclash/gclash.json` (`~/Library/Application Support` on
  macOS, `%AppData%` on Windows).

The same directory is passed to the core with `-d`, so it also holds
`config.yaml` (regenerated from the store on every change), `mihomo.log`,
`mihomo.pid`, mihomo's `cache.db`, and the system-proxy record. Nothing is
written to `~/.config/mihomo`.

## Version reporting

The memory figure is labeled 内核内存 for a reason: it is the RSS of the
`mihomo` process, not of the GUI. It comes from the `/memory` event stream,
because the `memory` field inside `/connections` is never updated by the core
(it always reads zero). When the stream is unavailable, GClash falls back to
reading the child process RSS through `ps` (Linux/macOS) or
`K32GetProcessMemoryInfo` (Windows). While the core is running and the figure is
still unknown the cell shows `…`, and `-` when nothing is running.

The sidebar version comes from the core process itself, never from a compiled-in
string:

- before the first start GClash runs `mihomo -v` and parses the banner
  (`Mihomo Meta v1.19.33 …`);
- once the process is up, `GET /version` is authoritative.

So replacing the binary is all it takes to upgrade — no rebuild, no `go.mod`
bump.

## Run

```sh
go run .            # needs a display (X11/Wayland) and a mihomo binary
GCLASH_CORE=/opt/mihomo go run .
```

Closing the window, or `Ctrl+C`, runs `Destroy`: it stops the child process
(SIGTERM first, so the core flushes its cache) and restores the system proxy.

Two safety nets keep a crash from leaving a stray core behind: on Linux the child
gets `Pdeathsig`, so the kernel kills it when the GUI dies, and `mihomo.pid`
makes the next start reap an orphan that still holds the mixed port.

## Tests

```sh
go test ./...                                  # store, parsing, UI wiring
GCLASH_CORE=/path/to/mihomo go test ./...      # adds the end-to-end process test
```

`GCLASH_NO_CORE=1` keeps the process out of the test (the UI tests use it so they
never bind ports), `GCLASH_CORE` points at a real binary for the integration
test, `GCLASH_RELEASE_API` swaps GitHub for a local server so the install tests
never touch the network, and `GCLASH_HOME` redirects the settings directory. The
integration test skips itself when no binary is available.

## Releases

Pushing a `v*` tag, for example `git tag v0.1.0 && git push origin v0.1.0`,
runs [`.github/workflows/release.yml`](.github/workflows/release.yml). It builds
installers for Linux, Windows and both macOS architectures, writes
`SHA256SUMS`, and publishes a GitHub Release for that tag. The release attaches
`GClash_<version>_amd64.deb`, `GClash_<version>_x64.msi`,
`GClash_<version>_amd64.dmg` (Intel) and `GClash_<version>_arm64.dmg` (Apple
Silicon). A macOS app is ad-hoc signed, not notarized.

The Onix release builder packages the HTML/UI resources next to the executable;
`scripts/package-linux.sh` turns its Linux portable archive into a DEB with a
desktop entry, icon and `/usr/bin/gclash` launcher. GClash downloads the mihomo
core separately on first launch, so installers contain only the GUI.

## Notes

- TUN needs root or `CAP_NET_ADMIN` for the *core*; run GClash (or the core) with
  the capability if the switch reports it cannot create the device.
- Rule mode ships with local-network `DIRECT` rules and a final
  `MATCH,GCLASH`, so a first launch works with no geodata download. Add richer
  rules through the 规则 page or a subscription's `rules:` field.
- The generated group is `GCLASH`. Rule and global modes keep independent
  selections for `GCLASH` and mihomo's `GLOBAL` selector; switching mode
  restores that mode's selection, and direct mode always displays `DIRECT`.
- Because the control channel is local, the HTTP client for the controller
  explicitly ignores the system proxy; otherwise enabling the proxy would route
  GClash's own API calls back into the core.

## Process lifecycle

```
GClash (GUI)                 mihomo (child process)
    │  writes config.yaml            │
    ├──── exec mihomo -d DIR -f ────►│
    │                                │
    ├──── PATCH /configs (mode) ────►│
    ├──── PUT   /proxies/GCLASH ────►│
    ├──── GET   /connections ───────►│
    │                                │
    └──── SIGTERM (or Pdeathsig) ───►│ exit
```

`mihomo.pid` records the child so `core.ReapStale` can kill an orphan from a
crashed session before a new one tries to bind the same port.

### No repeat downloads

An install checks the version of the core already on disk first. If it matches
the latest release the archive is skipped entirely — only the small release
lookup happens — and the existing file is left untouched. The button reports
`检查更新` in that state, and a successful no-op says `内核 vX 已存在，未重复下载`.

A download still happens when the local build is older, cannot be executed, or
the platform asset changed. Point 设置 → 内核 at a specific binary to keep a
hand-managed build out of this logic entirely.
