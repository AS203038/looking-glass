# Configuration Reference

Looking Glass is configured by a single YAML file: `config.yaml` in the server's working directory. There is no command-line flag for config path, no environment-variable equivalents for individual keys, and no runtime reload — restart the server to apply changes.

The application-specific environment variable consulted by the server itself is **`ROUTER_DIR`** (see [Router templates](#router-templates)). At startup, `cmd/server` also honors Go's standard **`GOMAXPROCS`** and **`GOMEMLIMIT`** environment variables as well as **`AUTOMEMLIMIT`** (`0.0`–`1.0` cgroup memory ratio, default `0.9`, or `off` to disable automatic memory-limit tuning).

The canonical, fully-annotated example lives at [`example.config.yaml`](https://github.com/AS203038/looking-glass/blob/next/example.config.yaml). This page is the spec.

## Top-level shape

```yaml
devices:        []          # required (may be empty but key must exist)
grpc:           {}          # gRPC/HTTP listener
web:            {}          # embedded WebUI + runtime env
redis:          {}          # optional Redis store (RPC cache, health coordination, BMP, community cache)
bmp:            {}          # optional BGP Monitoring Protocol listener
metrics:        {}          # optional isolated Prometheus metrics HTTP listener
communities:    {}          # optional BGP community decoding, discovery & publishing
logging:        {}          # optional slog-based event-stream settings
security.txt:   {}          # optional RFC 9116 endpoint
```

YAML unknown keys are ignored (yaml.v2 default), so older configs keep working after upgrades. Validation happens once at startup in `utils.ValidateConfig`:

* Devices without a `hostname` are silently dropped (shifting subsequent IDs).
* Devices without `source4` default to `127.0.0.1`.
* Devices without `source6` default to `::1`.
* Devices omitting `ssh_pool_size` (or setting `0`) default to `5`.
* Invalid IP/CIDR values in `source4`/`source6` (including explicit `""`), `ssh_cert` set without `ssh_key`, invalid `host_key` / unreadable `known_hosts` (or setting both simultaneously), negative durations or connection/batch limits (`grpc.command_timeout`, `devices[].command_timeout`, `communities.refresh_interval`, `communities.rpki_cdr.refresh_interval`, `communities.well_known_http.{cache_ttl,negative_ttl}`, `bmp.{max_connections,read_timeout,stale_ttl,flush_interval,flush_batch_size}`), invalid `communities.well_known_http.resolver` (`""`, `"none"`, `"peeringdb"`, or `"rdap"`), invalid `bmp.allowed_cidrs` entries, and invalid/overlapping `metrics.{listen,path}` settings (when `metrics.enabled: true`) fail startup with exit code `3`.

## `devices` (required)

A list of routers. Order matters: a router's ID is its 1-based position in the active `RouterMap` (`1`, `2`, …) — meaning if earlier devices are dropped for an empty `hostname` or skipped for an unknown `type`, subsequent devices' IDs shift down. The ID is exposed to clients via gRPC, the CLI, and in WebUI URLs.

```yaml
devices:
  - name: "rt1.sto1.example"          # required, free text
    type: "frrouting"                 # required, must match a template
    location: "Stockholm, Sweden"     # optional, used to group in WebUI
    hostname: "10.0.0.1:22"           # required, host:port
    bmp_address: "10.0.0.1"           # optional BMP source IP/CIDR/hostname
    username: "lg"                    # required for SSH login
    password: "secret"                # optional (ignored when ssh_key is set)
    ssh_key:  "/run/secrets/lg-key"   # optional, key-only auth when set
    ssh_cert: "/run/secrets/lg-key-cert.pub" # optional OpenSSH certificate for ssh_key
    host_key: "ssh-ed25519 AAAA..."   # optional pinned SSH host public key
    known_hosts: "/etc/lg/known_hosts" # optional OpenSSH known_hosts path (mutually exclusive with host_key)
    source4:  "192.0.2.1"             # optional, defaults to 127.0.0.1
    source6:  "2001:db8::1"           # optional, defaults to ::1
    vrf:      "default"               # VRF name for VRF-aware templates (not used by bird)
    ssh_pool_size: 5                  # optional maximum open connections (defaults to 5 when omitted/0; negative disables pooling)
    command_timeout: "60s"            # optional command execution timeout override (Go duration)
```

### Field semantics

| Key         | Type   | Default     | Notes                                                                                                                                          |
| ----------- | ------ | ----------- | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| `name`      | string | —           | Shown in the picker and CLI. No syntax restrictions.                                                                                           |
| `type`      | string | —           | Must equal the `name:` field of a loaded router template. Unknown types log an error and the device is skipped (shifting subsequent devices' IDs; server still starts).          |
| `location`  | string | `""`        | Free-form site label. Routers sharing a `location` are grouped in the WebUI picker; missing/empty becomes "Other".                             |
| `hostname`  | string | —           | SSH endpoint in `host:port` form. The port is required: use `:22` for SSH exec, or the NETCONF port (usually `:830`) for a template with `transport: netconf`. Devices without this are dropped at validation. |
| `bmp_address` | string | `""`      | Optional IP address, CIDR prefix, or hostname identifying the source address used by this device's BMP feed.                                    |
| `username`  | string | —           | SSH login. For a template with `transport: netconf`, the user needs NETCONF access on the device.                                             |
| `password`  | string | `""`        | When non-empty **and** `ssh_key` is unset, configures `ssh.Password` and `ssh.KeyboardInteractive` auth methods (ignored when `ssh_key` is set). |
| `ssh_key`   | string | `""`        | Filesystem path to a PEM-encoded private key. Read at every new connection and offered exclusively via `ssh.PublicKeys` (password/keyboard-interactive fallback is omitted when `ssh_key` is set). |
| `ssh_cert`  | string | `""`        | Filesystem path to an OpenSSH user certificate (`*-cert.pub`) for `ssh_key`. Read at every connection and offered before the plain key. Requires `ssh_key`: without it, the server does not start. A certificate for another key fails the connection with an authentication error. |
| `host_key`  | string | `""`        | Optional SSH host public key in OpenSSH authorized-key format (`ssh-ed25519 AAAA...`) pinned with `ssh.FixedHostKey`. Mutually exclusive with `known_hosts`. When both `host_key` and `known_hosts` are omitted, falls back to `ssh.InsecureIgnoreHostKey` for backward compatibility. |
| `known_hosts` | string | `""`      | Optional path to an OpenSSH `known_hosts` file checked during SSH handshake. Mutually exclusive with `host_key`. Validated at startup. |
| `source4`   | IPNet  | `127.0.0.1` | IPv4 source address bound on ping/traceroute. Used as `{{.Cfg.Source4.IP}}` in templates.                                                      |
| `source6`   | IPNet  | `::1`       | IPv6 source address bound on ping/traceroute.                                                                                                  |
| `vrf`       | string | `""`        | Routing-instance name interpolated as `{{.Cfg.VRF}}` in VRF-aware templates (`bird.yml` does not use it; `frrouting.yml` uses it on BGP only; `mikrotik_routeros.yml` uses it on ping/traceroute only; `juniper_junos.yml` uses it on ping/traceroute/BGP except `peer_routes.{received,rejected,advertised}` and appends `.inet.0`/`.inet6.0` — do not pass `inet` for JunOS). Use the platform default (`default` for IOS/EOS/FRR, `main` for RouterOS, `Base` for SR OS, or your JunOS routing-instance name) when not using custom VRFs. |
| `ssh_pool_size` | int | `5`        | Maximum number of open SSH connections to this device. Omitted or `0` defaults to `5` (`utils.DefaultSSHPoolSize`); negative values (e.g. `-1`) explicitly disable pooling. With a value `> 0`, SSH exec keeps idle connections open and uses them again. When all connections are in use, a request fails at once with a `resource_exhausted` error, and the health check marks the device unhealthy unless BMP is active for it. A NETCONF template never uses a connection again, see [Connection and sessions](router-templates.md#connection-and-sessions). |
| `command_timeout` | duration | `grpc.command_timeout` (or `60s` SSH / `10m` NETCONF) | Optional Go [`time.ParseDuration`](https://pkg.go.dev/time#ParseDuration) string bounding unary command execution for this device (capped at 64 MiB per command; applied across the command sequence for SSH or per command RPC for NETCONF). On streaming RPCs (`SSHExecStream` and `NetconfExecStream`), output size is uncapped to support full BGP tables and `command_timeout` acts as a sliding idle-read timeout, bounded overall by `max(30m, command_timeout)`. Negative values fail startup validation. |

### A note on credentials

Credentials are stored in plain text in the config file. The recommended deployment posture is:

* Restrict the file's permissions (`chmod 0600` and a dedicated user/group).
* In Kubernetes, project the file in from a `Secret` (not a `ConfigMap`).
* Use SSH keys (`ssh_key:`) over passwords where possible, and put the key in a `Secret` too.
* For short-lived credentials, let an SSH CA sign the key and set `ssh_cert:` to the certificate file. Looking Glass reads the key and the certificate at every new connection, so a renewal that replaces the file in place needs no restart. Pooled idle connections keep the certificate from their handshake.
* Bind a per-router, read-only account on the router. Looking Glass never issues configuration commands, but defence in depth is cheap.

## `grpc` (HTTP/2 listener)

```yaml
grpc:
  enabled: true
  listen: ":8080"
  command_timeout: "60s"
  cors_allowed_origins: []
  tls:
    enabled: false
    self_signed: false
    cert: "/path/to/fullchain.pem"
    key:  "/path/to/privkey.pem"
```

| Key                | Type     | Default | Notes                                                                                              |
| ------------------ | -------- | ------- | -------------------------------------------------------------------------------------------------- |
| `enabled`          | bool     | `false` | When false, the gRPC service handlers are not mounted. The WebUI can still serve, but it will be useless. |
| `listen`           | string   | —       | Bind address. `:8080` for "all interfaces, port 8080".                                              |
| `command_timeout`  | duration | `60s` (SSH) / `10m` (NETCONF) | Default Go [`time.ParseDuration`](https://pkg.go.dev/time#ParseDuration) string copied at startup onto any device that omits `command_timeout` (so setting a non-zero `grpc.command_timeout` also overrides NETCONF's `10m` default). Bounds unary command execution (64 MiB output cap; per sequence for SSH, per RPC for NETCONF); on streaming RPCs (`SSHExecStream` and `NetconfExecStream`), output size is uncapped and `command_timeout` acts as a sliding idle-read timeout bounded overall by `max(30m, command_timeout)`. Negative values fail startup validation. |
| `cors_allowed_origins` | []string | `[]`  | Cross-origin CORS allowlist. When empty, cross-origin browser requests are denied by default (same-origin WebUI and CLI/gRPC clients still work). Set explicit origins (or `["*"]`) when WebUI and gRPC run on separate origins. |
| `tls.enabled`      | bool     | `false` | When false the listener runs h2c (HTTP/2 cleartext). Required for gRPC clients that won't downgrade. When true, responses also include `Strict-Transport-Security: max-age=31536000; includeSubDomains`. |
| `tls.self_signed`  | bool   | `false` | Generate an in-memory cert at startup via `utils.GenerateSelfSignedPair`. Useful behind an ingress that re-terminates TLS. |
| `tls.cert`         | string | —       | PEM-encoded chain. Ignored when `self_signed` is true.                                              |
| `tls.key`          | string | —       | PEM-encoded private key. Ignored when `self_signed` is true.                                        |

Every HTTP response also carries baseline security headers (`X-Content-Type-Options: nosniff`, `Referrer-Policy: strict-origin-when-cross-origin`, `X-Frame-Options: DENY`, and a `Content-Security-Policy` dynamically allowing `web.grpc_url` and `web.sentry.dsn` origins in `connect-src`).

The listener serves *all* HTTP surfaces from this one port:

* `/lookingglass.v0.LookingGlassService/*` — ConnectRPC handlers (when `grpc.enabled`)
* `/grpc.health.v1.Health/*` — gRPC health protocol (when `grpc.enabled`)
* `/_app/env.js` — WebUI runtime-config injector (when `web.enabled`)
* `/site.webmanifest` — WebUI web app manifest injector (when `web.enabled`)
* `/.well-known/security.txt` — only when `security.txt.enabled`
* `/.well-known/bgp-communities.json` — RFC 7951 YANG JSON when both `communities.enabled` and `communities.publish.enabled` are true
* `/*` — embedded SvelteKit static bundle (when `web.enabled`)

All mounted HTTP surfaces share the single `grpc.listen` port; toggle `grpc.enabled` and `web.enabled` independently to control which handlers are mounted.

## `web` (embedded WebUI)

The WebUI is a SvelteKit static build embedded into the Go binary at compile time. This section controls a small runtime configuration object (`/_app/env.js`) the WebUI fetches on boot.

```yaml
web:
  enabled: true
  grpc_url: ""                        # empty = same origin as the page
  title: "AS203038 Looking Glass"
  header:
    text: "AS203038"
    logo: "/logo.svg"                 # optional URL
    links:
      - text: "Status"
        url: "https://status.example.net"
  footer:
    text: "© 2026 Example"
    logo: ""
    links:
      - text: "Source"
        url: "https://github.com/AS203038/looking-glass"
  sentry:
    enabled: false
    dsn: "https://...sentry.io/..."
    environment: "production"
    sample_rate: 0.1
    replay: false
```

| Key                  | Type    | Default | Notes                                                                                            |
| -------------------- | ------- | ------- | ------------------------------------------------------------------------------------------------ |
| `enabled`            | bool    | `false` | When false, `/_app/env.js`, `/site.webmanifest`, and static WebUI files are not mounted.         |
| `grpc_url`           | string  | `""`    | Origin the WebUI dials for gRPC-Web. Empty means "same origin as the served page". Set when the WebUI and gRPC live on different hosts. |
| `title`              | string  | `""`    | `<title>` of the page.                                                                            |
| `header.text`        | string  | `""`    | Brand bar text.                                                                                   |
| `header.logo`        | string  | `""`    | URL to a logo image; renders next to `header.text`.                                               |
| `header.links`       | list    | `[]`    | Links rendered in the header. Each entry is `{ text, url }`.                                      |
| `footer.text`        | string  | `""`    | Footer text.                                                                                      |
| `footer.logo`        | string  | `""`    | URL to a logo image; renders next to `footer.text`.                                               |
| `footer.links`       | list    | `[]`    | Links rendered in the footer.                                                                     |
| `sentry.enabled`     | bool    | `false` | Toggles **both** the server-side `sentry-go` middleware AND the WebUI's lazy `@sentry/svelte` init. |
| `sentry.dsn`         | string  | `""`    | Sentry project DSN. Forwarded to the browser when `sentry.enabled` is true.                       |
| `sentry.environment` | string  | `""`    | Tag attached to every event. The Go backend passes `""` (treated by Sentry as `"production"`), while the WebUI defaults a blank `PUBLIC_SENTRY_ENV` to `"dev"`. |
| `sentry.sample_rate` | float   | `0.0`   | Traces-sample-rate `[0,1]`. `0` keeps error reporting but disables performance tracing.            |
| `sentry.replay`      | bool    | `false` | Enables Sentry Session Replay in the browser when `sentry.enabled` is true.                        |

The link list is serialised into a `"name|href,name|href"` string in `/_app/env.js` (see `utils.HFBlock.LinksString`). This is an implementation detail of the env bridge and not part of any public API.

## `redis` (RPC cache, health coordination, BMP & community cache)

```yaml
redis:
  enabled: true
  ttl: 5m
  uri: "redis://redis-svc.lg.svc.cluster.local:6379/0?protocol=3"
```

| Key       | Type   | Default | Notes                                                                                                                                          |
| --------- | ------ | ------- | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| `enabled` | bool   | `false` | When false, disables the RPC response cache, multi-replica health-check coordination, the BMP collector, and shared Redis community caching.    |
| `uri`     | string | —       | Parsed by `redis.ParseURL`. Standard `redis://` and `rediss://` schemes; `?protocol=3` enables RESP3. Parse failure disables Redis wiring and logs an error. |
| `ttl`     | string | `60s`   | Go [`time.ParseDuration`](https://pkg.go.dev/time#ParseDuration) string for the RPC response cache. Omitted or malformed values fall back to `60s` and log a warning. |

When `redis.enabled` is true, Redis backs four subsystems:

1. **RPC response cache** (`pkg/http/grpc/cache.go`; entries larger than 8 MiB are skipped).
2. **Multi-replica router health coordination** (`lg:health:lease:<router>`, `lg:health:state:<router>`).
3. **BMP collector datastore** (`lg:bmp:*`).
4. **Shared external BGP community definition cache** (`lg:commdef:v1:<asn>`).

RPC payloads are cached inside the ConnectRPC layer (under `pkg/http/grpc/`). The cache keys are method-specific and structured as follows:

* `Ping` / `PingStream`: `lg:rpc:<version>:ping:<router_id>:<canonical_ip>` (CIDR suffix stripped, e.g. `1.1.1.1`)
* `Traceroute` / `TracerouteStream`: `lg:rpc:<version>:traceroute:<router_id>:<canonical_ip>`
* `BGPSummary` / `BGPSummaryStream`: `lg:rpc:<version>:bgpsummary:<router_id>`
* `BGPRoute` / `BGPRouteStream`: `lg:rpc:<version>:bgproute:<router_id>:<canonical_target>`
* `BGPCommunity` / `BGPCommunityStream`: `lg:rpc:<version>:bgpcommunity:<router_id>:<community>`
* `BGPLargeCommunity` / `BGPLargeCommunityStream`: `lg:rpc:<version>:bgplargecommunity:<router_id>:<community>`
* `BGPASPath` / `BGPASPathStream`: `lg:rpc:<version>:bgpaspath:<router_id>:<md5(pattern)>`
* `BGPPeerRoutes` / `BGPPeerRoutesStream` (BMP): `lg:rpc:<version>:peerroutes:<router_id>:<peer_ip>:<peer_name>:<query_type>:<cursor>:<limit>`
* `BGPPeerRoutes` / `BGPPeerRoutesStream` (SSH): `lg:rpc:<version>:peerroutes:<router_id>:<peer_ip>:<peer_name>:<query_type>:ssh`
* `STREAM_MODE_RAW_ONLY` stream responses are cached under `<key>:raw` without overwriting parsed keys.

Hits serve the cached protobuf message and set the `X-Cache: HIT` response header so the structured access log shows cache effectiveness (logging both the TCP peer address in `remote` and any `X-Forwarded-For` header in `xff`):

```json
{"time":"2026-05-16T06:00:00Z","level":"INFO","msg":"http access","component":"httpaccess","remote":"10.0.0.5:51234","xff":"192.0.2.42","method":"POST","proto":"HTTP/2.0","uri":"/lookingglass.v0.LookingGlassService/Ping","status":200,"duration":12400000,"content_length":18,"referer":"","user_agent":"lg-cli/1.0","cache":"HIT"}
```

There is no manual invalidation API. Wait for the TTL or flush the Redis database.

## `bmp` (optional BGP Monitoring Protocol collector)

> ⚠️ **Security Note — Privileged Interface**: The BMP TCP listener (`bmp.listen`, default `:11019`) is a privileged, unauthenticated telemetry port. Operators must restrict access at the network/host firewall level (and/or use `bmp.allowed_cidrs` and `bmp.strict_router_match: true`) so untrusted sources cannot inject arbitrary RIB telemetry.

The server integrates a vendor-agnostic BGP Monitoring Protocol (BMP, RFC 7854 / RFC 8671 / RFC 9069) collector that ingests real-time routing tables (Adj-RIB-In, Adj-RIB-Out, and Loc-RIB) and peer notifications, caching them in Redis to serve queries in `< 1ms` with zero router CPU overhead.

For full architectural details, benefits, drawbacks, and mutual exclusivity considerations with SSH execution, please see the dedicated [BMP Support Guide](./bmp.md).

```yaml
bmp:
  enabled: true
  listen: ":11019"             # standard or custom TCP listen port
  max_connections: 256         # max concurrent BMP feeds
  read_timeout: "0s"           # optional idle read deadline (0 = TCP keepalives)
  stale_ttl: "90s"             # session heartbeat & disconnect grace TTL
  flush_interval: "100ms"      # write-coalescing flush interval
  flush_batch_size: 256        # max updates buffered per flush
  allowed_cidrs: []            # optional IP/CIDR allowlist
  strict_router_match: false   # reject unmatched BMP feeds when true
```

| Key                   | Type     | Default   | Notes                                                                                                                                      |
| --------------------- | -------- | --------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `enabled`             | bool     | `false`   | When true, starts the background TCP listener and enables real-time RIB caching. Requires `redis.enabled: true`.                           |
| `listen`              | string   | `":11019"`| Bind address. BMP-capable routers/route-servers must be configured to dial this endpoint as a BMP Collector.                               |
| `max_connections`     | int      | `256`     | Maximum concurrent BMP TCP connections (`<= 0` uses default `256`; negative values fail startup validation).                               |
| `read_timeout`        | duration | `0s`      | Optional idle read timeout per BMP frame (`0` relies on 30s OS TCP keepalives; negative values fail startup validation).                   |
| `stale_ttl`           | duration | `90s`     | Session heartbeat TTL and disconnect grace window before stale peer/RIB state expires (`<= 0` uses `90s`; negative fails validation).      |
| `flush_interval`      | duration | `100ms`   | Coalescing interval for batching `RouteMonitoring` writes into Redis (`<= 0` uses `100ms`; negative fails validation).                     |
| `flush_batch_size`    | int      | `256`     | Maximum route mutations buffered before flushing to Redis (`<= 0` uses `256`; negative fails validation).                                  |
| `allowed_cidrs`       | []string | `[]`      | Optional IP/CIDR allowlist for incoming BMP TCP connections; invalid entries fail startup validation.                                      |
| `strict_router_match` | bool     | `false`   | When true, closes BMP connections that do not match a configured device by `bmp_address`, `hostname` (IP or DNS), `source4`/`source6`, or `Initiation` `sysName`. |

## `metrics` (optional Prometheus listener)

When enabled, Looking Glass starts an **isolated** Prometheus HTTP exposition server on `metrics.listen` (never on `grpc.listen`). See [Metrics & Dashboards](./metrics.md) for the complete metric catalogue, Kubernetes `ServiceMonitor`/`NetworkPolicy` manifests, and Grafana dashboard.

```yaml
metrics:
  enabled: false
  listen: ":9090"           # Use "127.0.0.1:9090" for loopback-only binding
  path: "/metrics"
  go_runtime: true
  per_peer_bmp: false
```

| Key            | Type   | Default            | Notes |
| -------------- | ------ | ------------------ | ----- |
| `enabled`      | bool   | `false`            | Enables metric collection and starts the dedicated HTTP listener on `metrics.listen`. |
| `listen`       | string | `":9090"`          | TCP `host:port` bind address (port `0`–`65535`; non-zero ports must not overlap `grpc.listen` or active `bmp.listen`). |
| `path`         | string | `"/metrics"`       | Clean HTTP endpoint path starting with `/`. |
| `go_runtime`   | bool   | `true`             | Export Go runtime, process, and `looking_glass_build_info` collectors. |
| `per_peer_bmp` | bool   | `false`            | Emit per-BGP-peer BMP gauges (`looking_glass_bmp_peer_*`); keep `false` unless you need per-peer series. |

## `logging` (optional)

The server emits every diagnostic event through `log/slog`. Records are filtered by a configurable minimum level (default `info`), encoded in a configurable format (default `json`), and written to a configurable sink (default `stdout`). Each event carries a `component=<name>` attribute identifying the subsystem so operators can grep / filter / aggregate by subsystem.

```yaml
logging:
  level: info               # debug | info | warn | error
  format: json              # json | text
  output: stdout            # stdout | stderr | <file path>
  source: false             # add file:line annotations
  components:               # per-component level overrides
    ssh: debug
    parse: warn
```

| Key          | Type   | Default  | Notes                                                                                                                                          |
| ------------ | ------ | -------- | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| `level`      | string | `info`   | Default minimum level for all components.                                                                                                       |
| `format`     | string | `json`   | `json` for machine-parseable output; `text` for slog's `key=value` form when tailing a terminal.                                               |
| `output`     | string | `stdout` | Sink. `stdout`, `stderr`, or a filesystem path. Files are opened with `O_APPEND|O_CREATE`; rotate them out-of-process.                          |
| `source`     | bool   | `false`  | When true, each record carries `source` (file:line). Useful for debugging at higher cost.                                                       |
| `components` | map    | `{}`     | Per-component level overrides; a component's threshold replaces `level` for that subsystem. Unknown components are accepted (no-op).            |

The HTTP access log, previously emitted in Apache Common Log Format, is now a structured `INFO` record on the `httpaccess` component carrying every field the old single-line format carried.

### Components

Each component emits events at the levels below. Setting `level: debug` globally (or for one component via `components: { name: debug }`) turns on the additional per-request / per-tick / per-render visibility marked "DEBUG". The default `level: info` is appropriate for production.

| Component    | DEBUG events                                                                                  | INFO/WARN/ERROR events                                                       |
| ------------ | --------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------- |
| `server`     | —                                                                                             | `maxprocs:` / `GOMEMLIMIT` startup messages; `automaxprocs failed` (WARN); `server starting` (`version`, `pid`, `devices`, `gomaxprocs`, `gomemlimit`) / `server shutting down`. |
| `http`       | —                                                                                             | `listening` / `connecting to redis` / TLS choice / Sentry init; Redis/BMP/config errors. |
| `httpaccess` | —                                                                                             | One `INFO http access` record per request.                                   |
| `rpccache`   | `cache hit` / `cache miss` / `cache store ok` / `cache skip oversized entry` / `cache get failed` / `cache entry unmarshal failed` / `cache marshal failed` / `cache set failed`. | — |
| `rpc`        | `rpc start` (per handler entry).                                                              | `rpc ok` (INFO per success: op, router, duration, parser kind/status); `rpc failed` (WARN). |
| `version`    | `version-intercept` microversion negotiation diagnostics.                                     | Rejected or mismatched `Api-Version` requests.                               |
| `health`     | `healthcheck tick` (per minute) / `healthcheck probe ok` / `healthcheck probe failed` (per router). | Redis coordination startup (INFO); lease/state failures (WARN); state transitions: `router healthy` (INFO) / `router unhealthy` (WARN). |
| `ssh`        | `ssh dial start (unpooled)` / `ssh dial ok (unpooled)` / `ssh exec start` / `ssh stream exec start` / `ssh stream exec ok` / `ssh client close (unpooled)` / pool checkout & idle events. | `command timed out` (WARN); caller-canceled failures (INFO); `dial failed` / `checkout failed` / `new session failed` / `command failed` / key-cert load failures (ERROR). |
| `netconf`    | `netconf session open` / `netconf rpc start` / `netconf rpc ok`, and all records of the NETCONF client library. | `netconf command error` (WARN); `netconf subsystem failed` / `netconf hello failed` / `netconf rpc-error` / `netconf rpc failed` / `netconf reply has no output element` (ERROR). |
| `routers`    | `router bound` per device.                                                                    | `router catalogue built` summary (INFO); `router type not found` (ERROR).    |
| `yaml`       | —                                                                                             | `loading routers from dir` / `router registered` (INFO); `router already registered; skipping builtin` / `unknown parser kind` (WARN); load failures (ERROR + exit, or skip on empty external name). |
| `tpl`        | `tpl render` per rendered command (with the final rendered string).                          | `operation not defined for router` (WARN); `parse failed` / `execute failed` (ERROR). |
| `parse`      | `parser run` / `parser stream start` / `parser ok` (per parser invocation: parser, op, raw bytes, records/paths/peers/hops). | `template missing` / `no projection` / builtin & JSON parser notices (WARN); load / exec failures (ERROR). |
| `communities`| `refreshed RPKI CDR index` / `RPKI CDR fetch failed` / `well-known community fetch failed`.   | `loaded local BGP community definitions` (INFO); local/CDR parse, read, or compile errors (WARN). |
| `bmp`        | `BMP accept failed` / TCP parsing details (DEBUG).                                            | `BMP router telemetry feed connected` / peer up/down sessions (INFO); allowlist / `max_connections` / `strict_router_match` rejections (WARN); `failed to read BMP payload` / malformed common headers (ERROR). |
| `metrics`    | `metrics scrape` per Prometheus scrape request (`remote`, `method`, `path`, `duration`).      | `metrics listening` (`addr`, `path`, INFO); bind failures (ERROR); unexpected server errors (WARN/ERROR). |
| `stdlog`     | —                                                                                             | Anything routed via the stdlib `log` package (e.g. `net/http` server errors). |

### Process exit codes

The server uses distinct exit codes for distinct startup failures so the cause is recoverable from the shell without scraping log output:

| Code | Source                              | Meaning                                                |
| ---: | ----------------------------------- | ------------------------------------------------------ |
|    2 | `cmd/server/main.go`                | Embedded WebUI filesystem unavailable.                 |
|    3 | `cmd/server/main.go`                | `config.yaml` parse or validation failed.              |
|    4 | `cmd/server/main.go`                | `logging.Init` failed (bad level / format / output).   |
|    5 | `cmd/server/main.go`                | Dedicated Prometheus `metrics.listen` TCP bind failed. |
|   10 | `pkg/routers/routers.go::register`  | Builtin or directly registered router template has an empty name (external `ROUTER_DIR` files with an empty name log `ERROR` and are skipped). |
|   11 | `pkg/routers/routers.go::register`  | Duplicate router-template name.                        |
|   20 | `pkg/routers/yaml.go::init`         | `ROUTER_DIR` directory unreadable.                     |
|   21 | `pkg/routers/yaml.go::init`         | YAML file in `ROUTER_DIR` unreadable.                  |
|   22 | `pkg/routers/yaml.go::init`         | YAML file in `ROUTER_DIR` unparseable.                 |
|   23 | `pkg/routers/yaml.go::init`         | Embedded template directory unreadable.                |
|   24 | `pkg/routers/yaml.go::init`         | Embedded template file unreadable.                     |
|   25 | `pkg/routers/yaml.go::init`         | Embedded template file unparseable.                    |
|   26 | `pkg/routers/yaml.go::init`         | YAML file in `ROUTER_DIR` has an invalid `transport` or `netconf` block. |
|   27 | `pkg/routers/yaml.go::init`         | Embedded template file has an invalid `transport` or `netconf` block. |

## `security.txt` (optional)

When enabled, the server publishes an RFC 9116 document at `/.well-known/security.txt`.

```yaml
security.txt:
  enabled: true
  contact: "mailto:security@example.net"
  canonical: "https://lg.example.net/.well-known/security.txt"
  encryption: "https://example.net/pgp.asc"
  acknowledgements: "https://example.net/security/hall-of-fame"
  preferred-languages: "en, sv"
  policy: "https://example.net/security-policy"
  hiring: "https://example.net/jobs"
  csaf: "https://example.net/.well-known/csaf/provider-metadata.json"
  expires: "2026-12-31T23:59:59Z"     # optional; auto-generates +1 year if omitted
```

All fields are rendered verbatim, one per line, in the order shown in `utils.SecurityTxtConfig.String`. Empty fields still emit blank values to keep the document shape deterministic.

## `communities` (BGP community decoding, discovery & publishing)

Supports `draft-ietf-grow-yang-bgp-communities-10` community definitions across a local YAML/JSON repository, built-in IANA well-known communities, RPKI CDR objects/feeds, and HTTP `/.well-known/bgp-communities.json` discovery.

```yaml
communities:
  enabled: true
  local_dir: "/etc/looking-glass/communities"
  files: []
  refresh_interval: "5m"
  well_known_iana: true
  rpki_cdr:
    enabled: false
    feed_url: ""
    feed_file: ""
    cdr_dir: ""
    refresh_interval: "30m"
  well_known_http:
    enabled: false
    domains:
      64497: "example.net"
    resolver: "none" # none | peeringdb | rdap
    cache_ttl: "6h"
    negative_ttl: "1h"
  publish:
    enabled: false
    source_file: ""
    asn: 0
```

| Key | Type | Default | Notes |
| --- | --- | ------- | ----- |
| `enabled` | bool | `true` | Enables BGP community decoding. |
| `local_dir` | string | `""` | Directory of `*.yaml`, `*.yml`, and `*.json` draft-10 files (highest precedence; allows private ASNs). |
| `files` | list | `[]` | Explicit list of local draft-10 YAML/JSON files. |
| `refresh_interval` | duration | `0` | Periodic reload interval for local files. |
| `well_known_iana` | bool | `true` | Built-in RFC/IANA well-known communities (`BLACKHOLE`, `NO_EXPORT`, `GRACEFUL_SHUTDOWN`, etc.). |
| `rpki_cdr.enabled` | bool | `false` | Enables RPKI Community Definition Reference (CDR) discovery. |
| `rpki_cdr.feed_url` / `feed_file` | string | `""` | HTTPS Relying Party JSON CDR export URL (`http://` URLs, non-443 ports, and private/loopback/link-local/CGNAT/multicast/broadcast/unspecified IPs are rejected in production) or local JSON file. |
| `rpki_cdr.cdr_dir` | string | `""` | Directory of signed `.cdr` DER/CMS files. Looking Glass extracts the CMS `encapContentInfo` payload without performing full RPKI X.509/ROA chain validation, so point this at a Relying-Party-validated directory. |
| `rpki_cdr.refresh_interval` | duration | `0` | Periodic refresh interval for CDR feed/dir (negative values fail validation). |
| `well_known_http.enabled` | bool | `false` | Enables HTTPS `/.well-known/bgp-communities.json` probing for public ASNs. |
| `well_known_http.domains` | map | `{}` | Explicit `ASN -> hostname/URL` overrides. |
| `well_known_http.resolver` | string | `"none"` | Optional automatic website lookup (`none`, `peeringdb`, `rdap`). Invalid values fail validation. |
| `well_known_http.cache_ttl` | duration | `6h` | Positive cache lifetime for discovered definitions (also used for RPKI CDR external cache; `<= 0` uses `6h`; negative fails validation). |
| `well_known_http.negative_ttl` | duration | `1h` | Negative cache lifetime for missing/failed lookups (`<= 0` uses `1h`; negative fails validation). |
| `publish.enabled` | bool | `false` | Serves the chosen local definition at `/.well-known/bgp-communities.json` (`application/yang-data+json`) when `communities.enabled` is also true. |
| `publish.source_file` | string | `""` | Local file path, absolute path, or basename to publish (optional). |
| `publish.asn` | uint32 | `0` | Select the local document matching this `autonomous-system-id` (optional; falls back to the first local document if neither `source_file` nor `asn` matches). |

## Router templates

In addition to the bundled `pkg/routers/*.yml` templates compiled into the binary, the server can load **additional** templates and custom TextFSM parser overlays from a directory specified by the `ROUTER_DIR` environment variable (`$ROUTER_DIR/*.{yml,yaml}` and `$ROUTER_DIR/textfsm/<name>.{textfsm,tfsm}`).

```bash
ROUTER_DIR=/etc/looking-glass/routers ./looking-glass
```

Loading rules (see `pkg/routers/yaml.go`):

1. If `ROUTER_DIR` is set, every `*.yml` / `*.yaml` file in that directory is parsed and registered first. A template here with the same `name:` as a bundled template **wins** — this is the supported escape hatch for overriding shipped templates.
2. Bundled templates are then iterated. Each is registered only if no template under its name has been registered yet; otherwise a warning is logged and the bundled copy is skipped.

Any parse or read error at this stage logs an `ERROR` event and exits the process with a distinct non-zero exit code (20–27, [see exit-code table](#process-exit-codes); an empty `name:` in `ROUTER_DIR` logs `ERROR` and skips that file) — a malformed template would otherwise render the device that references it permanently broken at request time, and failing at startup is strictly better than failing on every request. Validate templates before deploying them.

See [router-templates.md](./router-templates.md) for authoring guidance.

## A complete reference example

Trimmed copy of `example.config.yaml`:

```yaml
devices:
  - name: "rt1.sto1.example"
    type: "frrouting"
    location: "Stockholm, Sweden"
    hostname: "10.0.0.1:22"
    username: "lg"
    ssh_key: "/run/secrets/lg-key"
    source4: "192.0.2.1"
    source6: "2001:db8::1"
    vrf: "default"

grpc:
  enabled: true
  listen: ":8080"
  tls:
    enabled: false

redis:
  enabled: true
  ttl: 5m
  uri: "redis://redis-svc:6379/0?protocol=3"

bmp:
  enabled: true
  listen: ":11019"

web:
  enabled: true
  title: "AS65000 Looking Glass"
  header:
    text: "AS65000"
    links:
      - { text: "Home", url: "https://example.net" }
  footer:
    text: "© 2026 Example AB"
    links:
      - { text: "Source", url: "https://github.com/AS203038/looking-glass" }

security.txt:
  enabled: true
  contact: "mailto:security@example.net"
  canonical: "https://lg.example.net/.well-known/security.txt"
```

## What is *not* configurable

In case it saves you time grepping:

* SSH **host-key verification** is optional via `host_key` or `known_hosts` on each device; when neither is set, Looking Glass falls back to `InsecureIgnoreHostKey` for backward compatibility.
* SSH **connections are pooled** by default (`ssh_pool_size` defaults to `5` when omitted or `0`; set a negative value such as `-1` to disable pooling). When enabled, at most that many SSH connections are open at a time. Each request checks out one connection exclusively. SSH exec keeps idle connections open for the next request and validates or reestablishes them if stale. NETCONF uses `ssh_pool_size` only as a limit on open connections and closes each connection after the request. When a client disconnects, the server closes the connection of its request, so the request does not keep its slot.
* The **health check interval** is hardcoded to 60 seconds (see `pkg/http/grpc/grpc.go:healthcheck`).
* The **WebUI router-list refresh** is hardcoded to 5 minutes (see `webui/src/lib/stores/routers.ts`).
* Build-time **`-ldflags "-X .../utils.release=…"`** is the only way to set the version string shown in `GetInfo` / WebUI footer / ETag / Sentry release. The Makefile and Dockerfile both handle this automatically.

## Validation behaviour cheat sheet

| Input                                   | Behaviour                                                              |
| --------------------------------------- | ---------------------------------------------------------------------- |
| `config.yaml` missing                   | Logged at ERROR; process exits with code 3.                            |
| Malformed YAML or failed `ValidateConfig` | Logged at ERROR; process exits with code 3.                          |
| Invalid `logging.*` key                 | Logged at ERROR; process exits with code 4.                            |
| Device without `hostname`               | Silently dropped from `devices` (shifting subsequent IDs).             |
| Device without `source4` / `source6`    | Defaults inserted (`127.0.0.1` / `::1`). Invalid or explicit `""` fails validation (exit 3). |
| Device with unknown `type:`             | Logged at ERROR and skipped; remaining devices compact into `RouterMap` (shifting subsequent IDs). |
| Invalid `redis.ttl`                     | Falls back to 60s; logged at WARNING.                                  |
| Invalid `redis.uri`                     | Redis wiring (RPC cache, health coordination, BMP, community cache) disabled; logged at ERROR; server keeps starting. |
| Bundled template name clash             | Embedded copy skipped; external (ROUTER_DIR) copy wins; warning logged. |
| External template parse error           | Logged at ERROR; process exits with code 22.                           |
| Template missing requested op           | Internal `errs.OperationUnknown` logged at WARN; RPC returns `errs.ExecFailed` ("execution error", `unavailable`). |
