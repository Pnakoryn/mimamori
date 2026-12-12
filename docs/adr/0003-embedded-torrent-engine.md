# ADR 0003: Embedded torrent engine

- **Status:** accepted
- **Implementation:** `internal/client/embedded`
- **Prototype:** a throwaway Go module outside this repository

## Context

mimamori hands every release to an external client: qBittorrent over its WebUI API,
or Transmission or Deluge through `[client]`. A household that runs only
this LXC has to install, secure and keep a second service running just to transfer files. The
proposal is a built-in client as an alternative: `[client] type = "embedded"`. This ADR decides
whether that is feasible in a CGO-free single binary in a 512 MB / 1 vCPU LXC, which library to
use, and what the adapter has to build around it.

The only serious pure-Go candidate is **[anacrolix/torrent](https://github.com/anacrolix/torrent)**.
It is a mature, widely used library with regular releases, maintained mostly by one author. The alternatives are libtorrent
(C++, would need CGO, which rules it out) and smaller Go engines without DHT, encryption or
recent releases. v1.61.0 (2026-10) was evaluated.

## Findings

### License: compatible

anacrolix/torrent and its own modules (dht, utp, upnp, log, sync, generics, multiless) are
**MPL-2.0** without the "Incompatible With Secondary Licenses" notice, so §3.3 allows
distributing them in a GPL-3.0-or-later work. The other 61 modules linked into the binary are
MIT (35), BSD (16), Apache-2.0 (9) and ISC (1), all GPLv3-compatible. No copyleft beyond MPL's
file-level obligation: the MPL files stay under MPL and their source is available (Go modules,
and we change none).

### CGO-free cross build: yes

With `CGO_ENABLED=0` the build tags select pure-Go code: `anacrolix/utp` instead of the C
libutp, and bbolt instead of SQLite for piece completion. `make cross` style builds for
linux/amd64 and linux/arm64 succeed. The module needs Go 1.24, like the project.

### Binary size: +11 MB

Same ldflags as `make cross` (`-s -w`), with the engine linked in (a client created, a torrent
added, stats and verify called):

| | linux/amd64 | linux/arm64 |
|---|---|---|
| without the engine | 18.2 MB | 17.2 MB |
| with the engine | 29.5 MB (+11.2) | 27.8 MB (+10.6) |

About 60 % more. It includes pion/webrtc (WebTorrent peers), which is linked in even when
`DisableWebtorrent` is set. go.sum gains ~70 modules, and golang.org/x/{sys,net,text,crypto}
are bumped.

### Memory, CPU and throughput

`TestMeasure` downloads 64 MiB torrents at once from a seeder in a child process over loopback.
The leecher is pinned to one core (`taskset -c 0`, `GOMAXPROCS=1`) and the seeder to other cores.
The run was on WSL2 (Ubuntu, ext4), not in the LXC, so the numbers are indications, not
limits.

| torrents | file IO | wall | MiB/s | CPU (one core) | RSS anonymous at completion | RSS file-backed | Go heap peak |
|---|---|---|---|---|---|---|---|
| 5 | mmap (default) | 6.3 s | 51 | 1.1 s (17 %) | 12 MiB | 217 MiB (340 idle) | 8 MiB |
| 20 | mmap (default) | 20.6 s | 62 | 8.5 s (41 %) | 42 MiB | 986 MiB (1258 idle) | 44 MiB |
| 5 | classic | 1.7 s | 184 | 1.4 s (79 %) | 12 MiB | 20 MiB | 12 MiB |
| 20 | classic | 16.6 s | 77 | 6.7 s (40 %) | 35 MiB | 20 MiB | 36 MiB |

The test process alone is 20 MiB RSS (2 MiB anonymous). "File-backed" is the mapped download
data; "idle" is 5 s after completion with every torrent still connected. Throughput on loopback
is bounded by the single core and by WSL's disk, and it was noisy: an earlier run of 5 torrents
with classic IO took 17 s (18 MiB/s).

- **The engine's own memory is small:** tens of MiB of anonymous memory and a Go heap below
  50 MiB, at 5 or 20 active torrents. It does not grow with torrent size.
  `MaxUnverifiedBytes` (64 MiB by default) caps the data held before it is hashed.
- **The default file IO is mmap.** The downloaded files are mapped into the process, and their
  pages count as RSS (file-backed). In an LXC they are charged to the container's memory
  cgroup. They can be reclaimed, but they make the process look like it uses hundreds of MiB.
  They also raise SIGBUS instead of an error when a mapped file on a network share goes away,
  and the library can sit on SMB or NFS. The alternative ("classic" read/write calls) kept RSS
  flat at the same throughput. With a persistent completion database it fsyncs the file after
  every piece, which costs more with the test's 256 KiB pieces than with real releases
  (1–16 MiB pieces). The choice is **only an
  environment variable** (`TORRENT_STORAGE_DEFAULT_FILE_IO`), read in a package `init`, so
  code cannot set it.
- **CPU:** SHA-1 piece hashing and the protocol cost 3–7 ms of one core per MiB. A gigabit
  line would take most of a vCPU; a typical home line (100–250 Mbit/s) takes a fraction.

### What fits `client.DownloadClient`

The prototype implements `Add`, `List`, `Remove` and `Capabilities`, plus `Pause`, `Resume`
and `Verify`. Its tests cover everything below.

| Need | Engine | Notes |
|---|---|---|
| Add a .torrent file / magnet | `AddTorrentOpt` with `InfoBytes` / info hash; metadata by BEP 9 | No URL fetching: the adapter fetches like qBittorrent's `torrentfile.go`. |
| Verified stopped add (`StoppedAdd`) | `DisallowDataDownload` + `DisallowDataUpload` right after the add | **`AddTorrentOpts.DisallowDataDownload/Upload` are never read in v1.61.0.** A stopped add downloaded everything. Calling the methods before any peer or tracker is known stops it in process, synchronously. No polling, no 15 s timeout. |
| Info hash check | ours, before adding | The adapter refuses a file whose hash is not the release's. |
| Progress, seeds, downloaded | `BytesCompleted`/`Length`, `Stats().ConnectedSeeders`, `BytesReadUsefulData` | No ETA: the adapter derives it from a moving rate if wanted. |
| States | ours | Metadata missing → queued, stopped → queued, complete → completed, no active peer → stalled, else downloading. |
| Tags, category | ours | The engine has none: the adapter persists them. |
| Pause / resume | `Disallow*/Allow*` | Instant. |
| Verify | `VerifyDataContext` | Bad pieces are downloaded again (tested). |
| Remove (+ files) | `Drop`; files deleted by the adapter | The engine never deletes data. |
| Save path | a file storage per torrent rooted at `SavePath` | `PathMap` is unnecessary (same filesystem). |
| Move into the library | none (no move-storage API) | The dispatcher's path for clients without `IncompleteDirClient` fits: download into `download_dir`, `Track` copies into the series folder, the torrent keeps seeding from the download dir. |
| Credentials, `ErrUnauthorized` | none | In process. clienttest's "bad credentials" case does not apply. |
| Concurrency | the engine is goroutine-safe | The adapter guards its own map. |

### Seeding and ratio limits

The engine has a global `Seed` flag and nothing else: no ratio, seeding time or queue. The
adapter implements them on a ticker: upload ratio = `Stats().BytesWrittenData` / length, and
seeding time from completion. When a limit is reached it either stops the torrent
(`DisallowDataUpload`) or removes it (`Drop`, files kept). Per-torrent speed limits do not
exist. Global limits are `rate.Limiter`s that can be changed at runtime. "Max active downloads"
is also the adapter's job: it keeps the extra torrents `DisallowDataDownload` and promotes them
in order.

### Network: port, NAT, proxy, interface binding, encryption

- **Listen port:** `ListenPort`/`ListenHost`, TCP and uTP on the same port. Inbound
  connections are optional (`AcceptPeerConnections`).
- **Port mapping:** UPnP IGD only (`anacrolix/upnp`), no NAT-PMP or PCP. It is on by default
  and multicasts SSDP on the LAN, so the adapter must default it off.
- **Proxy (hard requirement): feasible, and proven for SOCKS5.** The engine has no proxy
  setting for peers (`HTTPProxy` covers HTTP trackers and web seeds only), but every outgoing
  path has a hook. Set `DialForPeerConns = false` plus `AddDialer` with a SOCKS5 dialer
  (golang.org/x/net/proxy) for peers, `TrackerDialContext` and `HTTPDialContext`/`WebTransport`
  for HTTP. Everything SOCKS5 CONNECT cannot carry is switched off: inbound connections, uTP,
  DHT, UDP trackers (`TrackerListenPacket` returns an error), UPnP and WebRTC.
  `TestPeersThroughSOCKS5` downloads through a loopback SOCKS5 server and checks that the peer
  connection went through it. This matches qBittorrent's "proxy peer connections" without
  "UDP through proxy". UDP trackers and the DHT are lost in proxy mode, so magnets without
  HTTP trackers will not resolve there. nyaa torrents carry HTTP trackers.
- **Binding to an interface (VPN):** `ListenHost` binds the listening sockets (and the DHT and
  uTP, which share them) to the VPN address. **Outgoing TCP dials are not bound**
  (`dialTcpFromListenPort` is a constant `false`), so the adapter adds its own dialer with
  `net.Dialer{LocalAddr: vpnIP}`. On Linux the dialer's `Control` can also set
  `SO_BINDTODEVICE`, which needs `CAP_NET_RAW`. The same dialer goes into the tracker and HTTP
  hooks. Binding to a source address is not a kill switch on its own: without policy routing
  or `SO_BINDTODEVICE`, a dial from the VPN address leaves through whatever the routing table
  says.
- **Encryption (MSE/PE):** `HeaderObfuscationPolicy{Preferred, RequirePreferred}` and
  `CryptoProvides` give the usual three settings: prefer (default), require, off.
- **DHT, PEX:** both built in, each switchable. Web seeds (BEP 19) are supported.

### Resume after restart and data integrity

The engine persists nothing about the session. The adapter keeps its own state file (torrent
bytes, save path, tags, category, stopped) in `data_dir`, writes it atomically, and re-adds
everything at start. Piece completion lives in one bbolt database in `data_dir`, shared by all
torrents.

- **Part files must be off.** With `UsePartFiles` (the default), opening a torrent marks every
  piece of a file still named `.part` incomplete: a restart threw away a half-finished episode.
  The `.part` → final rename also raced with the torrent being reported complete, so
  `Track` could look for a file that was not there yet. Without part files, `TestResumeAfterRestart`
  restarts halfway and finishes having downloaded less than the whole file.
- **Crash safety:** the completion database can claim a piece whose data never reached the disk
  if the process dies. The prototype writes a clean-shutdown marker on `Close` and, when it is
  missing at start, verifies every torrent. `TestCrashVerifiesData` corrupts a completed file,
  removes the marker, and checks that the bad piece is found and downloaded again. A full
  verify reads all data, so after a crash a large seeding set costs disk time; it happens only
  after a crash.
- Received pieces are always SHA-1 checked before they count. Peers that sent bad data are
  banned (smart ban).

### Other risks

- **Upstream quality and churn.** The evaluation hit three surprises in one release: the add options
  are never read, part files lose progress, and file IO is chosen by an environment variable.
  The API is v1 in name but changes between minor versions. A single main maintainer is a bus
  factor. Mitigation: pin the version, keep the engine behind our adapter with its own tests,
  and upgrade deliberately.
- **Side effects of importing it.** Packages register `/debug/vars` (expvar) and
  `/debug/shared-files` on `http.DefaultServeMux`, and `envpprof` reads environment variables.
  The web server uses its own mux, and it must stay that way: the adapter adds a test that
  `DefaultServeMux` is never served.
- **A torrent can stall when its only peer drops.** A peer address is used up when it is
  dialled. In a first 20-torrent run on one busy core one torrent lost its only connection,
  never redialled, and was still at 0 after 10 minutes (the measurement now hands the address
  out again, as a tracker would). In the wild, trackers and the DHT re-announce, but the adapter should re-announce a
  stalled torrent early rather than wait for the tracker interval.
- **Pure-Go uTP** (`anacrolix/utp` v0.1.0) is old and CPU-hungry compared to libutp. TCP alone
  reaches the libtorrent peers that dominate anime swarms. Default uTP off.
- **Windows:** the engine keeps file handles open after `Close`. Not a target platform, but it
  stops the prototype's tests from cleaning up there.
- **A torrent client in the same process as the web UI and scheduler:** a panic in the engine,
  or a memory spike, takes the whole service down. Peers on the internet reach our process
  directly (inbound port). The engine is widely deployed, and Go is memory-safe, but the attack
  surface is larger than an HTTP client to qBittorrent.

## Decision

**Yes: build the built-in client on anacrolix/torrent, as an optional client next to qBittorrent, Transmission
and Deluge.**

- `[client] type = "embedded"` is opt-in. qBittorrent stays the default and the recommendation
  for large seeding libraries.
- The engine is compiled into the single binary (ADR 0002: compile-time adapters), and the
  +11 MB is accepted. No build tag: one artefact, one test matrix.
- Version pinned. Upgrades are their own PRs, with the adapter's tests and a loopback swarm test.
- Defaults: DHT and PEX on, UPnP off, uTP off, encryption preferred, inbound port configurable,
  seeding by ratio/time rules. With a proxy or bound interface configured, the proxy mode above
  is enforced, and the settings page says what it switches off.
- Files are written under their final names (no part files), into `download_dir`. `Track`
  copies them into the library, and the torrent keeps seeding from the download dir.

Rejected:

- **Keep external clients only** (qBittorrent, Transmission, Deluge). They work, but a second service to install and secure is the most
  common setup hurdle. The engine removes it for the simple case.
- **libtorrent** (rasterbar) through CGO. It is the better engine, but it breaks the static
  CGO-free binary and cross builds.
- **A separate engine process** (our own small daemon). It isolates crashes, but brings back a
  second service, and ADR 0002 rejected out-of-process plugins.
- **mmap file IO** (the engine's default). The RSS accounting in a memory-limited LXC, and
  SIGBUS on network shares.

## What the adapter builds

1. **Own storage implementation** (`storage.ClientImpl`, plain files, ~200 lines) instead of
   the engine's file storage. This picks classic IO in code (no environment variable), writes
   final names, fsyncs when a file completes rather than after every piece, and keeps paths
   under `SavePath`. Piece completion stays in bbolt in `data_dir`.
2. **State:** the torrent list in the SQLite store (a table or settings JSON) rather than a side
   file, plus the clean-shutdown marker and verify-after-crash.
3. **Add:** .torrent bytes or magnet. URLs are fetched by the adapter (reuse
   `qbittorrent/torrentfile.go`). Refuse a mismatched info hash. Stopped adds call `Disallow*`
   immediately (do not rely on `AddTorrentOpts`), and the `StoppedAdd` capability is true.
4. **Contract suite:** clienttest's "bad credentials" case needs a way out for in-process
   clients. Add a `Harness.NoCredentials` that skips it, and keep the rest. The swarm tests
   from the prototype (add/progress/remove, stopped, restart, crash verify, SOCKS5) move into
   the adapter's own tests, loopback only.
5. **Wiring and options.** `adapters.ParseClient` turns the `[client]` table into a
   `provider.Instance`, the registry builds it, and the single-section `[qbittorrent]` is the
   default. So the adapter only registers `type = "embedded"` in
   `adapters.Builtin()` and decodes its settings from the table: `listen_port`, `upnp`
   (default false), `dht`/`pex` (default true), `utp` (default false),
   `encryption = "prefer" | "require" | "off"`, `proxy` (`socks5://host:port`) or
   `bind_address`/`bind_interface`, `download_limit`/`upload_limit` (global), `max_active`,
   and seeding rules (`ratio`, `seed_time`, `action = "stop" | "remove"`). The proxy password
   is a declared credential like `client.transmission.password` (here
   `client.embedded.proxy_password`, `MIMAMORI_CLIENT_EMBEDDED_PROXY_PASSWORD`), never part of
   the URL. `category` works as for Transmission (`Config.ClientCategory`). There is no
   `path_map`, because the engine sees the same paths: `adapters.ClientPathMap` returns none,
   and doctor's path-map step passes without one. The
   engine's data (state, completion database) lives under `data_dir`, not in `[client]`.
6. **Proxy mode** as in the prototype: peers through `AddDialer`, trackers through
   `TrackerDialContext`, HTTP through `HTTPDialContext`/`WebTransport`. Inbound, uTP, DHT, UDP
   trackers, UPnP and WebRTC are off. A test that no socket is opened except through the dialer
   (a counting dialer plus a closed listener).
7. **Queue and seeding rules** on a one-second ticker. Re-add the known peers of a stalled
   torrent and force a re-announce after a minute without peers (with peers connected but
   no data, after five minutes, `connectedStallFactor`, because a choking swarm is normal; the
   connections are then closed first, for one that stays open but never answers). A torrent counts as
   complete only when every piece is verified, not when all chunks have arrived.
8. **Capabilities:** `Magnet`, `TorrentFile`, `TorrentURL` (by fetching), `Tags`, `Category`,
   `StoppedAdd`, not `IncompleteDir`, `SpeedLimits` false (global only).
9. **UI page** for active torrents (state, rate, peers, ratio), and `doctor` checks (port
   reachable, proxy reachable, `data_dir` writable).
10. **Guard** that `http.DefaultServeMux` is never served (the engine registers debug handlers
    on it).
11. **Measure in the LXC:** the same `TestMeasure` (5 and 20 torrents) on the
    512 MB / 1 vCPU container with the adapter's storage, plus one real-size torrent (1.4 GB,
    2 MiB pieces) from a loopback seeder. If anonymous RSS at 20 torrents passes 150 MiB,
    lower `MaxUnverifiedBytes` and the connection limits (`EstablishedConnsPerTorrent` 50 →
    20).

## Implementation

`internal/client/embedded` follows the list above. Where it differs, and what it found:

- **Seeding action.** The setting is `seed_action` (`"remove"` by default, or `"stop"`), not `action`, which
  would be ambiguous in the flat `[client]` table. `remove` deletes the torrent's files only when the dispatcher
  copied them elsewhere (its `downloads` row names another folder than the torrent's: the `download_dir` copy);
  without `download_dir` the files are the library's and stay. Defaults: `ratio = 1.0`, `seed_time = "168h"`,
  whichever first.
- **Seeding waits for the dispatcher.** A torrent done seeding is stopped or removed only once its `downloads` row
  is inactive (or it has none). Otherwise a fast ratio could remove it before `Track` saw it complete,
  and `Track` would mark the download "no longer in the client".
- **Crash verify in the background.** The prototype verified every torrent before the engine was usable; a large
  seeding set would hold `serve`'s startup. The torrents are listed `queued` ("checking") until theirs is done.
- **Proxy mode listens.** `AcceptPeerConnections = false` still opens the TCP port. `DisableTCP = true` keeps it
  closed; the dialer added with `AddDialer` is used anyway. `TestProxyCarriesEverySocket` gives the engine a
  trap listener as its only peer, which the proxy forwards to the seeder: a direct dial would land in the trap.
- **Lifecycle.** Building the adapter starts nothing; one engine per data folder per process serves every client
  built for it (doctor and the web UI's connection test run probes without starting one), and a second process
  fails within a second on the bbolt lock instead of waiting. `serve` starts it and closes it last.
- **Fewer options** (the option audit, ADR 0004 §6): `pex` and `utp` are not settings; PEX is on and uTP
  off in code. Every other key is advanced, `type` the only essential one (docs/OPTIONS.md).
- **`bind_interface`** needs Linux (`SO_BINDTODEVICE`); elsewhere use `bind_address`.
- **Listen port** defaults to 6881 (the engine's own default is 42069).
- **Windows:** the storage closes its file handles when a torrent closes, so files can be removed.
- **Measurement** (item 11), `TestMeasure` with the adapter's storage, on WSL2 (16 cores, leecher pinned to
  one, `GOMAXPROCS=1`): 5 × 64 MiB in 1.0 s, 14 MiB anonymous RSS, 21 MiB file-backed, Go heap
  peak 8 MiB; 20 × 64 MiB in 61 s at 7 % of a core (the time is stalls on one seeder, recovered by the
  re-announce), 34 MiB anonymous, 22 MiB file-backed, heap peak 35 MiB. Far below the 150 MiB threshold, so
  `MaxUnverifiedBytes` and the connection limits keep the engine's defaults. The LXC run is below.
- **Binary size:** amd64 18.4 → 29.8 MB (+11.5), arm64 17.4 → 28.2 MB (+10.8).

## Measured in a 512 MB LXC

A throwaway CT of the recommended size: Debian 12.12 from the same template, 1 core, 512 MB RAM, 512 MB swap,
unprivileged, no network interface (loopback only). The `TestMeasure` binary was run with `MIMAMORI_MEASURE=20 GOMAXPROCS=1`, the seeder in the same CT. The CT was destroyed
afterwards.

| | RSS | anonymous | file-backed |
|---|---|---|---|
| before the engine | 26 MiB | 2 MiB | 23 MiB |
| engine started | 28 MiB | 4 MiB | 24 MiB |
| at completion | 55 MiB | 30 MiB | 24 MiB |
| idle after GC | 55 MiB | 30 MiB | 24 MiB |

- **20 × 64 MiB** in 64.4 s (20 MiB/s), CPU 4.5 s (7 % of the core, 3.5 ms per MiB). The Go heap peaked at 30 MiB.
- **The OOM killer never ran:** `memory.events` shows `oom 0`, `oom_kill 0` and `max 0`.
- **Swap:** the CT as a whole used up to 72 MiB of swap with no failures (`memory.swap.events` all 0). The CT's memory charge reached its 512 MiB limit (`memory.peak`), with 15 047 `high` events. That counts the page cache of the 2.5 GiB the test writes (the seeder's payload and the download) and the seeder process, not the engine alone. The kernel reclaimed it without an OOM.
- **Stalls:** 751 polls found a torrent without peers, as on WSL2: one seeder on a single shared core drops handshakes. The stall rule re-offered the peer and every torrent completed.

**Verdict:** anonymous RSS at 20 torrents is 30 MiB, a fifth of the 150 MiB threshold of item 11.
`MaxUnverifiedBytes` and the connection limits keep the engine's defaults. The built-in client fits the recommended
512 MB CT.

**Not measured:** the 5-torrent run and the real-size torrent (1.4 GB, 2 MiB pieces) of item 11. The
20-torrent run is the heavier case for memory.
