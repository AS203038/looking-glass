# Configuration Reference

Looking Glass is configured by a single YAML file: `config.yaml` in the server's working directory. There is no command-line flag for config path, no environment-variable equivalents for individual keys, and no runtime reload — restart the server to apply changes.

The application-specific environment variable consulted by the server itself is **`ROUTER_DIR`** (see [Router templates](#router-templates)). At startup, `cmd/server` also honors Go's standard **`GOMAXPROCS`** and **`GOMEMLIMIT`** environment variables as well as **`AUTOMEMLIMIT`** (`0.0`–`1.0` cgroup memory ratio, default `0.9`, or `off` to disable automatic memory-limit tuning).

The canonical, fully-annotated example lives at [`example.config.yaml`](../example.config.yaml). This page is the spec.

## Top-level shape

```yaml
devices:        []          # required (may be empty but key must exist)
grpc:           {}          # gRPC/HTTP listener
web:            {}          # embedded WebUI + runtime env
redis:          {}          # optional response cache
bmp:            {}          # optional BGP Monitoring Protocol listener
logging:        {}          # optional slog-based event-stream settings
security.txt:   {}          # optional RFC 9116 endpoint
```

YAML unknown keys are ignored (yaml.v2 default), so older configs keep working after upgrades. Validation happens once at startup in `utils.ValidateConfig`:

* Devices without a `hostname` are silently dropped.
* Devices without `source4` default to `127.0.0.1`.
* Devices without `source6` default to `::1`.

## `devices` (required)

A list of routers. Order matters: a router's stable ID is its 1-based position in this list (`devices[0]` is ID 1, etc.). The ID is exposed to clients via gRPC, the CLI, and in WebUI URLs.

```yaml
devices:
  - name: "rt1.sto1.example"          # required, free text
    type: "frrouting"                 # required, must match a template
    location: "Stockholm, Sweden"     # optional, used to group in WebUI
    hostname: "10.0.0.1:22"           # required, host:port
    username: "lg"                    # required for SSH login
    password: "secret"                # optional (use ssh_key instead)
    ssh_key:  "/run/secrets/lg-key"   # optional, takes precedence if set
    ssh_cert: "/run/secrets/lg-key-cert.pub" # optional OpenSSH certificate for ssh_key
    source4:  "192.0.2.1"             # required for IPv4 ping/traceroute
    source6:  "2001:db8::1"           # required for IPv6 ping/traceroute
    vrf:      "default"               # required (use "default" / "main" / "Base" if you don't run VRFs)
    ssh_pool_size: 5                  # optional maximum open connections to this device, idle ones are pooled (0 disables pooling)
    command_timeout: "60s"            # optional command execution timeout override (Go duration)
```

### Field semantics

| Key         | Type   | Default     | Notes                                                                                                                                          |
| ----------- | ------ | ----------- | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| `name`      | string | —           | Shown in the picker and CLI. No syntax restrictions.                                                                                           |
| `type`      | string | —           | Must equal the `name:` field of a loaded router template. Unknown types log an error and the device is skipped (server still starts).          |
| `location`  | string | `""`        | Free-form site label. Routers sharing a `location` are grouped in the WebUI picker; missing/empty becomes "Other".                             |
| `hostname`  | string | —           | SSH endpoint in `host:port` form. The port is required: use `:22` for SSH exec, or the NETCONF port (usually `:830`) for a template with `transport: netconf`. Devices without this are dropped at validation. |
| `bmp_address` | string | `""`      | Optional IP address, CIDR prefix, or hostname identifying the source address used by this device's BMP feed.                                    |
| `username`  | string | —           | SSH login. For a template with `transport: netconf`, the user needs NETCONF access on the device.                                             |
| `password`  | string | `""`        | Always added as an SSH auth method. Ignored at handshake time when the router prefers public-key auth.                                         |
| `ssh_key`   | string | `""`        | Filesystem path to a PEM-encoded private key. Read at every connection. When set, it's appended to the auth methods.                          |
| `ssh_cert`  | string | `""`        | Filesystem path to an OpenSSH user certificate (`*-cert.pub`) for `ssh_key`. Read at every connection and offered before the plain key. Requires `ssh_key`: without it, the server does not start. A certificate for another key fails the connection with an authentication error. |
| `source4`   | IPNet  | `127.0.0.1` | IPv4 source address bound on ping/traceroute. Used as `{{.Cfg.Source4.IP}}` in templates.                                                      |
| `source6`   | IPNet  | `::1`       | IPv6 source address bound on ping/traceroute.                                                                                                  |
| `vrf`       | string | `""`        | Routing-instance name interpolated as `{{.Cfg.VRF}}`. **Every bundled template threads this through every operation.** Use the platform default (`default` for IOS/EOS/FRR, `main` for RouterOS, `Base` for SR OS, `inet` for JunOS) if you don't run VRFs. |
| `ssh_pool_size` | int | `0`        | Maximum number of open SSH connections to this device. `0` means no limit and no pooling. With a value `> 0`, SSH exec keeps idle connections open and uses them again. When all connections are in use, a request fails at once with a `resource_exhausted` error, and the health check marks the device unhealthy unless BMP is active for it. A NETCONF template never uses a connection again, see [Connection and sessions](router-templates.md#connection-and-sessions). |
| `command_timeout` | duration | `grpc.command_timeout` (or `60s` SSH / `10m` NETCONF) | Optional Go [`time.ParseDuration`](https://pkg.go.dev/time#ParseDuration) string bounding unary command execution for this device (capped at 64 MiB per command). On streaming RPCs (`SSHExecStream` and `NetconfExecStream`), output size is uncapped to support full BGP tables and `command_timeout` acts as a sliding idle-read timeout (bounded overall by a 30-minute hard stream ceiling). Negative values fail startup validation. |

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
| `command_timeout`  | duration | `60s` (SSH) / `10m` (NETCONF) | Default Go [`time.ParseDuration`](https://pkg.go.dev/time#ParseDuration) string inherited by devices that omit `command_timeout`. Bounds unary command execution (64 MiB output cap); on streaming RPCs (`SSHExecStream` and `NetconfExecStream`), output size is uncapped and `command_timeout` acts as a sliding idle-read timeout (bounded by a 30-minute hard stream ceiling). Operators behind a reverse proxy with a 60s upstream timeout can set a lower value (e.g. `45s`) or raise the proxy timeout so slow unary or stalled commands surface as `deadline_exceeded` instead of an upstream HTTP 504. Negative values fail startup validation. |
| `tls.enabled`      | bool     | `false` | When false the listener runs h2c (HTTP/2 cleartext). Required for gRPC clients that won't downgrade. |
| `tls.self_signed`  | bool   | `false` | Generate an in-memory cert at startup via `utils.GenerateSelfSignedPair`. Useful behind an ingress that re-terminates TLS. |
| `tls.cert`         | string | —       | PEM-encoded chain. Ignored when `self_signed` is true.                                              |
| `tls.key`          | string | —       | PEM-encoded private key. Ignored when `self_signed` is true.                                        |

The listener serves *all* HTTP surfaces from this one port:

* `/lookingglass.v0.LookingGlassService/*` — ConnectRPC handlers
* `/grpc.health.v1.Health/*` — gRPC health protocol
* `/_app/env.js` — WebUI runtime-config injector
* `/.well-known/security.txt` — only when `security.txt.enabled`
* `/.well-known/bgp-communities.json` — RFC 7951 YANG JSON when `communities.publish.enabled`
* `/*` — embedded SvelteKit static bundle

There is no way to disable the WebUI mount independently of the gRPC mount; toggle `web.enabled` instead.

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
| `enabled`            | bool    | `false` | When false, neither `/_app/env.js` nor static files are mounted.                                  |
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
| `sentry.environment` | string  | `""`    | Tag attached to every event. Treated by Sentry as "production" when blank.                        |
| `sentry.sample_rate` | float   | `0.0`   | Traces-sample-rate `[0,1]`. `0` keeps error reporting but disables performance tracing.            |
| `sentry.replay`      | bool    | `false` | Enables Sentry Session Replay in the browser when `sentry.enabled` is true.                        |

The link list is serialised into a `"name|href,name|href"` string in `/_app/env.js` (see `utils.HFBlock.LinksString`). This is an implementation detail of the env bridge and not part of any public API.

## `redis` (optional response cache)

```yaml
redis:
  enabled: true
  ttl: 5m
  uri: "redis://redis-svc.lg.svc.cluster.local:6379/0?protocol=3"
```

| Key       | Type   | Default | Notes                                                                                                                                          |
| --------- | ------ | ------- | ---------------------------------------------------------------------------------------------------------------------------------------------- |
| `enabled` | bool   | `false` | When false, the shared response cache is disabled.                                                                                              |
| `uri`     | string | —       | Parsed by `redis.ParseURL`. Standard `redis://` and `rediss://` schemes; `?protocol=3` enables RESP3. Parse failure disables the cache and logs. |
| `ttl`     | string | `1m`    | Go [`time.ParseDuration`](https://pkg.go.dev/time#ParseDuration) string. Malformed values fall back to 60 seconds and log a warning.            |

RPC payloads are cached inside the ConnectRPC layer (under `pkg/http/grpc/`). The cache keys are method-specific and structured as follows:

* `Ping`: `lg:rpc:<version>:ping:<router_id>:<target>`
* `Traceroute`: `lg:rpc:<version>:traceroute:<router_id>:<target>`
* `BGPSummary`: `lg:rpc:<version>:bgpsummary:<router_id>`
* `BGPRoute`: `lg:rpc:<version>:bgproute:<router_id>:<target>`
* `BGPCommunity`: `lg:rpc:<version>:bgpcommunity:<router_id>:<community>`
* `BGPLargeCommunity`: `lg:rpc:<version>:bgplargecommunity:<router_id>:<community>`
* `BGPASPath`: `lg:rpc:<version>:bgpaspath:<router_id>:<md5(pattern)>`
* `BGPPeerRoutes`: `lg:rpc:<version>:peerroutes:<router_id>:<peer_ip>:<peer_name>:<query_type>`

Hits serve the cached protobuf message and set the `X-Cache: HIT` response header so the structured access log shows cache effectiveness:

```json
{"time":"2026-05-16T06:00:00Z","level":"INFO","msg":"http access","component":"httpaccess","remote":"192.0.2.42","method":"POST","uri":"/lookingglass.v0.LookingGlassService/Ping","status":200,"duration":12400000,"cache":"HIT"}
```

There is no manual invalidation API. Wait for the TTL or flush the Redis database.

## `bmp` (optional BGP Monitoring Protocol collector)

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
| `strict_router_match` | bool     | `false`   | When true, closes BMP connections that do not match a configured device by IP/CIDR or `Initiation` `sysName`.                              |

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
| `server`     | —                                                                                             | `maxprocs:` / `GOMEMLIMIT` startup messages; `server starting` (`version`, `pid`, `devices`, `gomaxprocs`, `gomemlimit`) / `server shutting down`. |
| `http`       | —                                                                                             | `listening` / `connecting to redis` / TLS choice / Sentry init.              |
| `httpaccess` | —                                                                                             | One `INFO http access` record per request.                                   |
| `rpccache`   | `cache hit` / `cache miss` / `cache store ok` / `cache skip oversized entry`.               | `cache get failed` / `cache entry unmarshal failed` / `cache marshal failed` / `cache set failed` (DEBUG). |
| `rpc`        | `rpc start` (per handler entry).                                                              | `rpc ok` (INFO per success: op, router, duration, parser kind/status); `rpc failed` (WARN). |
| `version`    | `version-intercept` microversion negotiation diagnostics.                                     | Rejected or mismatched `Api-Version` requests.                               |
| `health`     | `healthcheck tick` (per minute) / `healthcheck probe ok` / `healthcheck probe failed` (per router). | State transitions only: `router healthy` (INFO) / `router unhealthy` (WARN). |
| `ssh`        | `ssh dial start` / `ssh dial ok` / `ssh exec start` / `ssh stream exec start` / `ssh stream exec ok` / `ssh client close`. | `command timed out` (WARN); `dial failed` / `new session failed` / `command failed` (ERROR). |
| `netconf`    | `netconf session open` / `netconf rpc start` / `netconf rpc ok`, and all records of the NETCONF client library. | `netconf subsystem failed` / `netconf hello failed` / `netconf rpc-error` / `netconf rpc failed` / `netconf reply has no output element` (ERROR). |
| `routers`    | `router bound` per device.                                                                    | `router catalogue built` summary (INFO); `router type not found` (ERROR).    |
| `yaml`       | —                                                                                             | `router registered` per template; `unknown parser kind` (WARN); load failures (ERROR + exit). |
| `tpl`        | `tpl render` per rendered command (with the final rendered string).                          | `operation not defined for router` (WARN); `parse failed` / `execute failed` (ERROR). |
| `parse`      | `parser run` / `parser ok` (per parser invocation: parser, op, raw bytes, records/paths/peers/hops). | `template missing` / `no projection` (WARN); load / exec failures (ERROR).  |
| `bmp`        | `BMP accept failed` / TCP parsing / payload read details (DEBUG).                             | `BMP router telemetry feed connected` / peer up/down sessions (INFO) / malformed common headers (ERROR). |
| `stdlog`     | —                                                                                             | Anything routed via the stdlib `log` package (e.g. `net/http` server errors). |

### Process exit codes

The server uses distinct exit codes for distinct startup failures so the cause is recoverable from the shell without scraping log output:

| Code | Source                              | Meaning                                                |
| ---: | ----------------------------------- | ------------------------------------------------------ |
|    2 | `cmd/server/main.go`                | Embedded WebUI filesystem unavailable.                 |
|    3 | `cmd/server/main.go`                | `config.yaml` parse failed.                            |
|    4 | `cmd/server/main.go`                | `logging.Init` failed (bad level / format / output).   |
|   10 | `pkg/routers/routers.go::register`  | Router template registered with an empty name.         |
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
| `rpki_cdr.feed_url` / `feed_file` | string | `""` | Relying Party JSON CDR export URL or file. |
| `rpki_cdr.cdr_dir` | string | `""` | Directory of signed `.cdr` DER/CMS files. |
| `well_known_http.enabled` | bool | `false` | Enables HTTPS `/.well-known/bgp-communities.json` probing for public ASNs. |
| `well_known_http.domains` | map | `{}` | Explicit `ASN -> hostname/URL` overrides. |
| `well_known_http.resolver` | string | `"none"` | Optional automatic website lookup (`none`, `peeringdb`, `rdap`). |
| `publish.enabled` | bool | `false` | Serves the chosen local definition at `/.well-known/bgp-communities.json` (`application/yang-data+json`). |

## Router templates

In addition to the bundled `pkg/routers/*.yml` templates compiled into the binary, the server can load **additional** templates from a directory specified by the `ROUTER_DIR` environment variable.

```bash
ROUTER_DIR=/etc/looking-glass/routers ./looking-glass
```

Loading rules (see `pkg/routers/yaml.go`):

1. If `ROUTER_DIR` is set, every `*.yml` / `*.yaml` file in that directory is parsed and registered first. A template here with the same `name:` as a bundled template **wins** — this is the supported escape hatch for overriding shipped templates.
2. Bundled templates are then iterated. Each is registered only if no template under its name has been registered yet; otherwise a warning is logged and the bundled copy is skipped.

Any parse or read error at this stage logs an `ERROR` event and exits the process with a distinct non-zero exit code (20–25, [see exit-code table](#process-exit-codes)) — a malformed template would otherwise render the device that references it permanently broken at request time, and failing at startup is strictly better than failing on every request. Validate templates before deploying them.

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

* SSH **host-key verification** is currently `InsecureIgnoreHostKey`. There is no `known_hosts` mode yet.
* SSH **connections are pooled** if `ssh_pool_size` is configured on the device to a value greater than `0`. When configured, at most that many SSH connections are open at a time. Each request checks out one connection exclusively. SSH exec keeps idle connections open for the next request and validates or reestablishes them if stale. NETCONF uses `ssh_pool_size` only as a limit on open connections and closes each connection after the request. When a client disconnects, the server closes the connection of its request, so the request does not keep its slot.
* The **health check interval** is hardcoded to 60 seconds (see `pkg/http/grpc/grpc.go:healthcheck`).
* The **WebUI router-list refresh** is hardcoded to 5 minutes (see `webui/src/lib/stores/routers.ts`).
* Build-time **`-ldflags "-X .../utils.release=…"`** is the only way to set the version string shown in `GetInfo` / WebUI footer / ETag / Sentry release. The Makefile and Dockerfile both handle this automatically.

## Validation behaviour cheat sheet

| Input                                   | Behaviour                                                              |
| --------------------------------------- | ---------------------------------------------------------------------- |
| `config.yaml` missing                   | Logged at ERROR; process exits with code 3.                            |
| Malformed YAML                          | Logged at ERROR; process exits with code 3.                            |
| Invalid `logging.*` key                 | Logged at ERROR; process exits with code 4.                            |
| Device without `hostname`               | Silently dropped from `devices`.                                       |
| Device without `source4` / `source6`    | Defaults inserted (`127.0.0.1` / `::1`).                                |
| Device with unknown `type:`             | Logged and skipped; remaining devices keep their IDs from list order. |
| Invalid `redis.ttl`                     | Falls back to 60s; logged at WARNING.                                  |
| Invalid `redis.uri`                     | Cache disabled; logged at ERROR; server keeps starting.                |
| Bundled template name clash             | Embedded copy skipped; external (ROUTER_DIR) copy wins; warning logged. |
| External template parse error           | Logged at ERROR; process exits with code 22.                           |
| Template missing requested op           | RPC returns `errs.OperationUnknown` ("operation unknown").             |
