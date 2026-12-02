# `lg-cli` Reference

`lg-cli` is the command-line client for Looking Glass instances. It speaks the same ConnectRPC API as the WebUI, supports the public-index registry for instance lookup, and ships four output modes (`pretty`, `json`, `ndjson`, `raw`) for both humans and scripts.

The binary is built from `cmd/cli/` and released alongside the server. Build locally with `make build-cli`.

## Installation

Install the latest release on Linux or macOS (`amd64` / `arm64`) using the static installer script (verifies SHA-256 against `checksums.txt` and installs to `$XDG_BIN_HOME` or `~/.local/bin` by default, or `/usr/local/bin` as root):

```bash
curl -fsSL https://as203038.github.io/looking-glass/install-cli.sh | sh
```

Common installer options:

```bash
# Pin a specific release tag
curl -fsSL https://as203038.github.io/looking-glass/install-cli.sh | sh -s -- --version v1.2.3

# Install system-wide into /usr/local/bin
curl -fsSL https://as203038.github.io/looking-glass/install-cli.sh | sudo sh -s -- --system

# Custom directory
curl -fsSL https://as203038.github.io/looking-glass/install-cli.sh | sh -s -- --dir ~/bin
```

For Windows (`.zip`) or manual downloads on any platform, grab the archive and `checksums.txt` from [GitHub Releases](https://github.com/AS203038/looking-glass/releases).

## Synopsis

```
lg-cli [global flags] <command> [args...]
```

The single-source help (`lg-cli --help`) is always authoritative — this page is the longer-form companion.

## Global flags

| Flag                | Env var          | Default                                                                          | Notes                                                                                              |
| ------------------- | ---------------- | -------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------- |
| `--index <url>`     | `LG_INDEX_URL`   | `https://raw.githubusercontent.com/AS203038/looking-glass/next/public_index.yaml` | Source of the public-index registry.                                                                |
| `-i, --instance <arg>` | `LG_INSTANCE` | —                                                                                | Default Looking Glass instance (name, ASN, or URL); allows omitting the `<instance>` positional arg. |
| `-o, --output FMT`  | `LG_OUTPUT`      | `pretty`                                                                          | One of `pretty | json | ndjson | raw`.                                                             |
| `--timeout DUR`     | `LG_TIMEOUT`     | `60s`                                                                            | Per-invocation timeout for unary RPCs; **sliding idle-receive timeout** for `*Stream` RPCs (wall-clock ceiling `max(30m, --timeout)`). Unparseable `LG_TIMEOUT` falls back to `60s`. |
| `--no-color`        | `LG_NO_COLOR` / `NO_COLOR` | (auto) when set                                                          | Disable ANSI colour in pretty output. Also auto-off when stdout isn't a TTY.                        |
| `--force-color`     | —                | off                                                                              | Force ANSI colour in pretty output even when redirected (overrides `--no-color` / `NO_COLOR`).      |
| `--raw-communities` | `LG_RAW_COMMUNITIES` | off                                                                            | Display raw numeric BGP communities instead of decoded labels in `pretty` mode (any non-empty env value enables). |
| `-q, --quiet`       | —                | off                                                                              | Suppress trailing footers, TTY spinners, update notices, `Interrupted.`, and `update` stderr progress. |
| `-v, --verbose`     | —                | off                                                                              | Diagnostic lines to stderr.                                                                          |
| `-u, --update`      | —                | off                                                                              | Force update of locally cached data (`public_index.yaml` and `routers_<hash>.json`).               |
| `--api-version VER` | `LG_API_VERSION` | auto (`autopin`)                                                                 | Pin API microversion sent in `Api-Version` header (e.g. `1.0` or `1.1`). Default auto-pins per host via `version-intercept`. |
| `-h, --help`        | —                | —                                                                                | Show help. Works at every level (`lg-cli`, `lg-cli bgp`, `lg-cli bgp route --help`).               |

`--quiet` and `--verbose` are mutually exclusive.

## Argument resolution

### Instance argument

Subcommands that target a Looking Glass instance accept `<instance>` as their first positional argument — or you can pass `-i` / `--instance` (or set `LG_INSTANCE`) and omit the positional `<instance>` argument. It can be:

1. **A public-index name** — exact case-insensitive match against `index[].name` in `public_index.yaml` (e.g. `quxlabs`).
2. **An ASN** — with or without the `AS` prefix; matched against `index[].asn` (e.g. `203038`, `AS203038`, `as203038`).
3. **A full URL** — any argument parsed by `url.Parse` with a non-empty scheme and host (e.g. `http://localhost:8080`, `https://lg.example.net`) is used verbatim and skips the index fetch entirely.

URLs are the escape hatch for local / private deployments. For instance resolution on `info`/`routers` and operation commands, the public-index lookup has a 15s sub-budget derived from the command context (streaming commands then allocate a fresh stream context; `lg-cli instances` uses `--timeout` directly without a 15s cap).

If an instance argument does not match any index entry, `lg-cli` computes the Levenshtein distance between the query and known names/ASNs. If a close match (distance ≤ 3) is found, it suggests the closest name (e.g., `"instance "foo" not found in index (did you mean "bar"?)"`).

### Router argument

Subcommands that target routers (`ping`, `traceroute`, `bgp …`) take a `<router>` argument. It can be:

1. **A numeric ID** — the `id` from `GetRouters` (e.g. `1`, `3`). This is the fast path; no extra round-trip is needed.
2. **A case-insensitive substring of the router's name** — exact match first, then substring. Ambiguous substring matches are rejected with a list of candidates:
   ```
   Error: router "rt" is ambiguous; matches 2 routers: 1:rt1.sto1.se, 2:rt2.sto1.se
   ```
3. **A comma-separated list of router IDs or names** — e.g. `ams-01,fra-01` or `1,2` (validated and deduplicated against `GetRouters`). Runs concurrently across up to 6 routers at a time and prints ordered per-router sections (in `pretty`/`raw`), a JSON array (in `json`), or `router_id`/`router_name`-annotated records (in `ndjson`).
4. **`all`** — runs concurrently (max 6 at a time) against every healthy router on the instance.

Use IDs in scripts; use names, comma lists, or `all` interactively.

## Local caching

To optimize performance and avoid excessive network requests, `lg-cli` caches data locally in a private (`0700`) `~/.cache/looking-glass/` directory (falling back to a per-UID `$TMPDIR/looking-glass-<uid>` directory if `os.UserCacheDir()` is unavailable):

* **Public Index Cache**: Cached at `~/.cache/looking-glass/public_index.yaml` (`0600`, fetched up to 2 MiB) for **30 days**. If a network error occurs while fetching the remote public index, `lg-cli` falls back to this stale local cache (HTTP non-200 errors do not fall back).
* **Router Catalogue Cache**: Cached at `~/.cache/looking-glass/routers_<hash>.json` for **1 hour** per Looking Glass instance. Used during router-argument resolution and shell completion so resolving router names to IDs does not require a round-trip on every command execution. (`lg-cli routers` always queries the server live and refreshes this cache.)
* **Update Check Cache**: Cached at `~/.cache/looking-glass/update_check.json` for **24 hours**. Stores the latest discovered release tag so interactive commands can show an upgrade hint without adding latency.

To bypass the cache and force an immediate update of `public_index.yaml` and the router resolution cache, use the `-u` / `--update` global flag (does not bypass `update_check.json`).

## Commands

### `instances`

```
lg-cli instances [--filter <substr>]
```

Lists the public-index entries. No instance argument required. Pass `--filter <substr>` to narrow by ASN, name, or URL.

### `info [<instance>]`

```
lg-cli info as203038
```

Calls `GetInfo` and prints the server hostname and version.

### `routers [<instance>]`

```
lg-cli routers as203038 [--healthy] [--bmp] [--location <substr>]
```

Pages through `GetRouters` and prints the catalogue as a table (showing relative `LAST CHECK` timestamps and a `BMP` column when any router has active BMP telemetry):

```
ID  NAME         LOCATION           HEALTH     LAST CHECK
1   rt1.sto1.se  Stockholm, Sweden  ✓ healthy  12s ago
2   rt2.sto1.se  Stockholm, Sweden  ✓ healthy  12s ago
3   rt1.lon1.uk  London, UK         ✗ unhealthy  45s ago
```

The health glyph is `✓ healthy`, `✗ unhealthy`, or `? unknown` (never probed yet). Filter flags: `--healthy`, `--bmp`, and `--location <substr>`.

### `ping [<instance>] <router> <target>`

```
lg-cli ping as203038 1 1.1.1.1
lg-cli ping as203038 rt1.sto1 8.8.8.8
lg-cli ping http://localhost:8080 rt 1.1.1.1
```

Calls `PingStream` (falling back automatically to unary `Ping` on `1.0` servers or with `--api-version 1.0`). With `-o raw`, chunks stream live to stdout; with `-o pretty`, live echo progress updates on TTY stderr while incremental `stats` and terminal `complete` assemble the final summary; with `-o ndjson`, each `stats` frame is emitted immediately as one JSON line. `<target>` may be an IPv4 or IPv6 address; the server-side `NewIPNetFromProtobuf` will also DNS-resolve a hostname. The server's vendor template picks the right family.

### `traceroute [<instance>] <router> <target>` (alias `trace`)

Calls `TracerouteStream` (with automatic `Traceroute` unary fallback). Streams raw chunks in `-o raw`, prints each merged hop line live as TTLs complete in `-o pretty`, and emits one JSON line per merged hop in `-o ndjson`.

### `bgp summary [<instance>] <router>`

```
lg-cli bgp summary as203038 1
lg-cli bgp summary as203038 rt1.sto1 --down
```

Calls `BGPSummaryStream` (with automatic `BGPSummary` unary fallback). Streams or prints the neighbour-summary table. Supported flags (applied to structured parsed records): `--filter <substr>`, `--established`, `--down` (`--established` and `--down` are mutually exclusive).

### `bgp route [<instance>] <router> <prefix>`

```
lg-cli bgp route as203038 1 8.8.8.0/24
lg-cli bgp route as203038 all 2001:db8::/32 --best-only
```

Calls `BGPRouteStream` (with automatic `BGPRoute` unary fallback). `<prefix>` may be either family, with or without a mask. The server picks the right family-specific template. Supported flags: `--filter <substr>`, `--best-only`.

### `bgp community [<instance>] <router> <community>`

```
lg-cli bgp community as203038 1 65000:100        # RFC 1997 standard
lg-cli bgp community as203038 1 214503:8:3607    # RFC 8092 large
```

The format is auto-detected from the number of colon-separated fields:

* Two fields → `BGPCommunityStream` (standard; falls back to `BGPCommunity`).
* Three fields → `BGPLargeCommunityStream` (large; falls back to `BGPLargeCommunity`).
* Anything else → error.

Supported flags: `--filter <substr>`, `--best-only`.

### `bgp aspath [<instance>] <router> <regex>` (alias `as-path`)

```
lg-cli bgp aspath as203038 1 65000
lg-cli bgp aspath as203038 1 _65000_
```

Calls `BGPASPathStream` (with automatic `BGPASPath` unary fallback). The regex is forwarded verbatim; the server's `SanitizeASPathRegex` enforces the allow-list (digits, `_`, optional leading `^`, optional trailing `$`, requiring at least one digit `[0-9]`, max 30 chars). Supported flags (when structured output is available): `--filter <substr>`, `--best-only`.

### `bgp peer-routes [<instance>] <router> <peer_ip>`

```
lg-cli bgp peer-routes as203038 1 192.0.2.1 --type=received
lg-cli bgp peer-routes as203038 1 192.0.2.1 --type=accepted --name=peer_member_100
lg-cli bgp peer-routes as203038 1 'fe80::1%et-0/0/1:0.0'
```

Calls `BGPPeerRoutesStream` (with automatic `BGPPeerRoutes` unary fallback) to query routing details on a per-peer session basis (automatically paging through `next_page_token` when paginated by BMP mode). Useful for route-server debugging at IXPs.
A link-local IPv6 peer can have its interface after `%`, as the router shows it in the BGP summary.

Supported flags:
* `-t, --type`: Peer route query type: `received` (default), `accepted`, `rejected`, or `advertised`.
* `-n, --name`: Administrative peer session/protocol name (required for name-based route servers like BIRD).
* `--filter <substr>`: Filter returned paths by prefix, next-hop, ASN, or community.
* `--best-only`: Show only best paths.

### `version`

```
lg-cli version
```

Prints the CLI version (from build-time `-X main.Version`). Note this is the *client* version; use `lg-cli info <instance>` to read the server version.

### `update`

```
lg-cli update [--check] [--version <tag>] [--force]
```

Checks GitHub Releases for a newer `lg-cli` release or replaces the running binary in place after verifying its SHA-256 checksum against `checksums.txt`.

Supported flags:
* `--check`: Check whether a newer version is available without modifying the binary.
* `--version <tag>`: Install a specific release tag (supports pinning or rollback, e.g. `v1.2.3`).
* `--force`: Reinstall even if already on the target version, running a `dev` build, or installed in a package-managed path.

Supports `-o json`, `-o ndjson`, and `-o raw` (prints the resolved target tag).

**Periodic update notice:** When running release builds interactively (`pretty` output on a TTY stderr), `lg-cli` checks for newer releases in the background at most once every 24 hours (2-second timeout, zero added latency for fast/offline commands) and prints a short upgrade hint to stderr when a newer version is available. This check is automatically suppressed when `LG_NO_UPDATE_CHECK` or `CI` is set, when `--quiet` is passed, when `-o` is not `pretty`, when stderr is not a TTY, on non-release (`dev` / dirty) builds, and on `update` / `completion` / `help` subcommands.

### `completion <shell>`

```
lg-cli completion bash > /etc/bash_completion.d/lg-cli
lg-cli completion zsh  > "${fpath[1]}/_lg-cli"
lg-cli completion fish > ~/.config/fish/completions/lg-cli.fish
lg-cli completion powershell > lg-cli.ps1
```

Cobra-generated shell completion for bash, zsh, fish, and powershell. Completion dynamically suggests cached instance names, router names (plus `all` and comma-separated lists), output formats, and `--type` values from the local cache without blocking on network requests.

## Output modes

The output mode is set via `-o`/`--output` or `LG_OUTPUT`. When talking to `1.1` servers, `lg-cli` uniformly requests `STREAM_MODE_PREFER_STRUCTURED` across all commands (`pretty`, `json`, `ndjson`), switching to `STREAM_MODE_RAW_ONLY` when `-o raw` is selected.

### `pretty` (default)

* ANSI colour on a TTY, plain text otherwise (`--force-color` overrides `--no-color`). Control and ANSI escape sequences returned from remote servers/routers are stripped from untrusted fields in `pretty` tables and on interactive TTY output (`piped` `-o raw` output preserves raw bytes verbatim).
* Streams traceroute hops line-by-line as each TTL completes, updates live ping / large BGP row counters on TTY stderr, and bounds fallback raw buffering at 4 MiB from the start — discarding the fallback buffer once structured rows begin arriving (except `ping`, which retains it) so full BGP tables stay memory-bounded.
* For operation results: when the server returned a structured payload (the router template declared a parser and it produced output), emit a **typed table** rendered with `text/tabwriter` — a ping stat block, a traceroute hop table, a BGP-paths table (rendering decoded, colour-coded community labels by default when `community_metadata` is present, or numeric values with `--raw-communities`), or a peer-table for `bgp summary`. When no structured payload is available (parser disabled, missing template, or output drift), fall through to the raw router text.
* The dim footer goes to **stderr** so redirecting stdout to a file produces a clean result file. The footer also names the parser pipe that produced the structured view, e.g. `ts: 2026-05-14T16:21:00Z · parser: textfsm`.
* `--quiet` suppresses the footer, TTY spinners, and update notices.
* `--no-color` disables ANSI even on a TTY.

```bash
lg-cli ping as203038 1 1.1.1.1 > result.txt        # result.txt is just the (structured or raw) output
lg-cli ping as203038 1 1.1.1.1 2>/dev/null         # suppresses stderr footer/spinner (stdout stays coloured if TTY)
lg-cli ping --no-color as203038 1 1.1.1.1 2>/dev/null # plain text, no footer
```

### `json`

Machine-readable JSON shape — exact fields depend on the command. For operation responses:

```json
{
  "result": "PING 1.1.1.1 (1.1.1.1) ...\n...",
  "timestamp": "2026-05-14T16:21:00Z",
  "parsed": {
    "target": "1.1.1.1",
    "source": "192.0.2.1",
    "packets_sent": 5,
    "packets_received": 5,
    "loss_pct": 0,
    "rtt_min_ms": 1.99,
    "rtt_avg_ms": 2.14,
    "rtt_max_ms": 2.46,
    "rtt_mdev_ms": 0.16
  },
  "parser_kind": "builtin",
  "parse_status": "ok"
}
```

`parsed`, `parser_kind` and `parse_status` are only emitted when the server populated them (i.e. a parser was configured for the operation; see [router-templates.md § Parsers](./router-templates.md#parsers-structured-output)). On `1.1` streams using `STREAM_MODE_PREFER_STRUCTURED`, `result` is `""` when `parse_status == "ok"` to avoid transmitting raw text alongside `parsed`, and is populated with the full unparsed raw output (unbounded in `json` mode) whenever `parse_status != "ok"` (or on `1.0` unary fallback). When `parse_status != "ok"` the `parsed` field is omitted and clients should fall back to `result`. On multi-router queries, `json` emits a JSON array where `"result"` is omitted when empty.

`result` is decoded from `bytes` to a string for ergonomics; if you need the raw bytes, use `--output raw`.

For `routers`:

```json
[
  {
    "id": 1,
    "name": "rt1.sto1",
    "location": "Stockholm",
    "healthy": true,
    "bmp_active": true,
    "timestamp": "2026-05-14T16:20:00Z"
  }
]
```

(`"bmp_active"` is omitted when `false`.)

### `ndjson`

Emits one compact JSON object per streamed record (`PingStats`, merged `TracerouteHop`, `BGPPeer`, or `BGPPath`) immediately to stdout as frames arrive on single-router queries, enabling constant-memory pipeline streaming (`lg-cli -o ndjson bgp route ... | jq ...`). Falls back to a single `opResult` JSON line when parsing is disabled or fails. On multi-router queries, `ndjson` buffers per-router runs so lines are emitted in router order with `router_id` and `router_name` fields; non-operation commands (`instances`, `info`, `routers`, `version`) ignore `ndjson` and render `pretty` output (`update` supports `ndjson`).

### `raw`

Just the result bytes for single-router queries — no metadata, no timestamps, no JSON. (Multi-router queries prepend `# === <router-name> ===` headers.) Useful for piping into shell tools:

```bash
lg-cli -o raw bgp route as203038 1 8.8.8.0/24 | grep AS-Path
```

## Exit codes

| Code | Meaning                                                                  |
| ---- | ------------------------------------------------------------------------ |
| 0    | Success.                                                                  |
| 1    | Generic error (RPC failure, unknown subcommand, invalid args, or any router failure in multi-router mode). |
| 130  | Interrupted via `SIGINT` (`Ctrl-C`) or `SIGTERM`.                        |

Errors are written to stderr with an `Error:` prefix across all output modes (and multi-router `pretty` mode prints per-router errors inline before exiting `1`). When the server returns `resource_exhausted` (SSH pool exhaustion), `lg-cli` automatically retries with exponential backoff (`100ms`–`5s`) bounded by the command timeout.

## Signals and cancellation

`lg-cli` installs a `signal.NotifyContext` for `SIGINT` / `SIGTERM` and cancels the request context on receipt. This means hitting `Ctrl-C` during a slow RPC closes the connection immediately rather than waiting for the request timeout. Cobra's help output is unaffected.

## Examples

### Quick check of a private instance

```bash
lg-cli info http://10.0.0.5:8080
lg-cli routers http://10.0.0.5:8080
lg-cli ping http://10.0.0.5:8080 1 1.1.1.1
```

### Scripted BGP poll

```bash
#!/usr/bin/env bash
set -euo pipefail

INSTANCE="as203038"
ROUTERS="$(lg-cli -o json routers "$INSTANCE" | jq -r '.[].id')"
PREFIX="8.8.8.0/24"

for id in $ROUTERS; do
  echo "== router $id =="
  lg-cli -o raw --timeout 30s --quiet bgp route "$INSTANCE" "$id" "$PREFIX"
done
```

### Honouring `NO_COLOR` in CI

```bash
NO_COLOR=1 lg-cli routers as203038
```

Or per-invocation:

```bash
lg-cli --no-color routers as203038
```

### Long-running BGP query

```bash
lg-cli --timeout 5m bgp route as203038 1 0.0.0.0/0
```

The default 60s timeout is comfortable for ping/traceroute and small lookups; full-table BGP queries can take minutes on slow routers.

## Environment variables summary

```
LG_INDEX_URL       override --index
LG_INSTANCE        default --instance (allows omitting positional <instance>)
LG_OUTPUT          override --output (pretty|json|ndjson|raw)
LG_TIMEOUT         override --timeout (Go duration)
LG_API_VERSION     override --api-version
LG_RAW_COMMUNITIES any non-empty value enables --raw-communities
LG_NO_COLOR        any non-empty value disables ANSI
NO_COLOR           standard https://no-color.org/ — same effect
LG_NO_UPDATE_CHECK disable automatic background CLI update checks (when non-empty and not 0/false)
CI                 also disables automatic background CLI update checks (when non-empty and not 0/false)
```

Set `LG_INSTANCE` (or pass `-i`/`--instance`) to target a default Looking Glass without repeating the instance on every invocation:

```bash
export LG_INSTANCE=https://lg.example.net
lg-cli ping 1 1.1.1.1
# or via flag / alias:
alias mylg='lg-cli -i https://lg.example.net'
mylg ping 1 1.1.1.1
```

## Limitations

* **Legacy servers buffer output** — against servers without microversion `1.1` streaming (or when `--api-version 1.0` is set), `lg-cli` falls back automatically to the `1.0` unary RPCs (`Unimplemented` fallback) and prints the response once complete. On `1.1` servers, `-o raw` streams stdout chunks incrementally as they arrive.
* **No TLS verification opt-out** — the underlying ConnectRPC client uses Go's default TLS config. Self-signed or expired certificates will fail. If you need to talk to such an endpoint, use the JSON-over-POST protocol with `curl -k` (see [api.md](./api.md)).

## Internals (for contributors)

The CLI is structured as one file per concern:

| File                     | Purpose                                                      |
| ------------------------ | ------------------------------------------------------------ |
| `cmd/cli/main.go`        | Entry point (`Version`, `context.Canceled` → exit `130`, `formatCLIError`). |
| `cmd/cli/root.go`        | Global flags, env-var fallbacks, context construction.       |
| `cmd/cli/client.go`      | ConnectRPC client factory, retries, and router-arg resolution. |
| `cmd/cli/index.go`       | Public-index fetch + name/ASN/URL resolution.                |
| `cmd/cli/multi.go`       | Concurrent multi-router fan-out and ordered rendering.       |
| `cmd/cli/output.go`      | Pretty / JSON / NDJSON / raw printers; ANSI & community formatting. |
| `cmd/cli/spinner.go`     | Animated TTY stderr progress spinner.                        |
| `cmd/cli/completion.go`  | Offline cache-backed shell completion helpers.               |
| `cmd/cli/cmd_instances.go` | `instances` subcommand.                                    |
| `cmd/cli/cmd_info.go`    | `info` subcommand.                                           |
| `cmd/cli/cmd_routers.go` | `routers` subcommand.                                        |
| `cmd/cli/cmd_pingtrace.go` | `ping` / `traceroute` subcommands.                         |
| `cmd/cli/cmd_bgp.go`     | `bgp summary` / `route` / `community` / `aspath` / `peer-routes`. |
| `cmd/cli/cmd_meta.go`    | `version`, `completion`.                                     |
| `cmd/cli/cmd_update.go`  | `update` subcommand; checksum verification and atomic binary swap. |
| `cmd/cli/update_check.go` | Semver comparison, release discovery, and 24h background update check. |

When adding a new subcommand, mirror the structure: one file named `cmd_<verb>.go` exposing `new<Verb>Cmd() *cobra.Command`, called from `newRootCmd()` in `root.go`.
