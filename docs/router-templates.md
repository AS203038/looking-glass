# Router Templates

Vendor support in Looking Glass is **data, not code**: every router type is a single YAML file describing how to render the right CLI command for each operation. Adding a new vendor is therefore a matter of writing a YAML file and dropping it into the loader. No Go changes, no recompilation.

This document is the authoritative reference for template authors and operators who want to override or extend shipped templates. Pair it with the existing files in [`pkg/routers/`](https://github.com/AS203038/looking-glass/tree/next/pkg/routers/) — they are the best examples.

## Mental model

Each template implements the `Router` interface (`pkg/utils/interface.go`) for one vendor:

```go
type Router interface {
    Ping              (*RouterConfig, *IPNet)                   ([]string, error)
    Traceroute        (*RouterConfig, *IPNet)                   ([]string, error)
    BGPSummary        (*RouterConfig)                           ([]string, error)
    BGPRoute          (*RouterConfig, *IPNet)                   ([]string, error)
    BGPCommunity      (*RouterConfig, string /*comm*/)          ([]string, error)
    BGPLargeCommunity (*RouterConfig, string /*lcomm*/)         ([]string, error)
    BGPASPath         (*RouterConfig, string /*regex*/)         ([]string, error)
    BGPPeerRoutes     (*RouterConfig, string, string, string)   ([]string, error)
}
```

For YAML templates the implementation is shared: `pkg/routers/Yaml` loads the YAML, exposes the same eight methods, and returns the rendered command list. Execution (SSH, output capture) is handled once in `pkg/utils.SSHExec` / `pkg/utils.SSHExecStream` — the template only declares the strings to run. A template with `transport: netconf` runs the same strings through `pkg/utils.NetconfExec` / `pkg/utils.NetconfExecStream` instead (see [Transport](#transport)).

A request like "ping 1.1.1.1 from router 3" therefore flows:

```
gRPC handler
   ↓
RouterInstance.Ping(ctx, target)        ← pkg/utils/interface.go (or PingStream)
   ↓
Yaml.Ping(cfg, target)                  ← pkg/routers/yaml.go
   ↓  renders the templates in ping.ipv4 / ping.ipv6
[]string{"ping -n -4 -c5 -I 192.0.2.1 1.1.1.1"}
   ↓
SSHExec(ctx, cfg, cmds)                 ← pkg/utils/ssh.go (or SSHExecStream)
   ↓
PingResponse.Result = stdout
```

## File layout

```yaml
name: my_vendor_v1            # required, must be unique in the registry

transport: ssh                # optional: ssh (default) or netconf, see "Transport"
# netconf:                    # required with transport: netconf, not allowed with ssh
#     rpc: <xml>              # RPC body; {{.Command}} is the XML-escaped command
#     output: <element>       # local name of the reply elements that hold the output
#     error: <element>        # optional: local name of the reply elements that hold a command error

ping:                         # optional but recommended
    any: []                   # parsed in YAML schema, but see "Family selection" below
    ipv4:                     # used for IPv4 operands
        - <cmd>
        - <cmd>               # multiple commands run sequentially, output concatenated
    ipv6:                     # used for IPv6 operands
        - <cmd>

traceroute:                   # same shape as ping
    any: []
    ipv4: []
    ipv6: []

bgp:                          # BGP operations
    summary:                  # bgp.summary — no operand
        - <cmd>
    route:                    # bgp.route — operand: prefix/address (IPNet)
        - <cmd>
    community:                # bgp.community — operand: ASN:VALUE (string)
        - <cmd>
    largecommunity:           # bgp.largecommunity — operand: G:L1:L2 (string)
        - <cmd>
    aspath:                   # bgp.aspath — operand: sanitised regex (string)
        - <cmd>
    peer_routes:              # bgp.peer_routes — per-peer session routing lookup
        received:             # flat list (any), or mapping with any/ipv4/ipv6/name
            - <cmd>
        accepted:
            ipv4:
                - <cmd>
            ipv6:
                - <cmd>
            name:             # optional: used when only PeerName is supplied
                - <cmd>
        rejected:
            - <cmd>
        advertised:
            - <cmd>

parsers:                      # optional structured-output parsers (see "Parsers")
    ping:
        kind: builtin
```

Notes:

* The `name:` field is what users put in `devices[].type:` in `config.yaml`. Make it unique and stable.
* Every operation section is **optional**. A missing section causes `_tpl` to return `errs.OperationUnknown` (logged at `WARN`), which `execError` maps to `errs.ExecFailed` (`unavailable`, `"execution error"`) on the wire.
* Because `_tpl` unconditionally overwrites `tpl` with `ipv4` or `ipv6` after setting `any`, define `ipv4` and `ipv6` explicitly for `ping` and `traceroute` (see [Family selection](#family-selection)).
* Each entry in a list is a separate command. They are executed in order; outputs are concatenated with `\n` before returning to the client.

## Template variables

Templates use Go's [`text/template`](https://pkg.go.dev/text/template) syntax. The data context is the unexported `_tpl_data` struct in `pkg/routers/yaml.go`:

```go
type _tpl_data struct {
    Cfg            *utils.RouterConfig // the operator's device entry
    IP             *utils.IPNet        // for ping/traceroute/bgp.route
    Community      string              // for bgp.community
    LargeCommunity string              // for bgp.largecommunity
    ASPath         string              // for bgp.aspath (already sanitised)
    peerIP         string              // accessed via PeerIP() (for bgp.peer_routes)
    peerName       string              // accessed via PeerName() (for bgp.peer_routes)
}
```

`PeerIP()` and `PeerName()` are methods on `_tpl_data`: a command that uses `{{.PeerIP}}` or `{{.PeerName}}` does not run when the request has no value for it — the request fails with `InvalidArgument` (`errs.PeerIPRequired` / `errs.PeerNameRequired`).

### Custom Template Functions

The Go template engine implements custom functions to assist with vendor-specific formatting quirks:

- `bird_community`: Translates a standard community string like `"65000:100"` into BIRD's native `(65000, 100)` tuple format. E.g. `{{bird_community .Community}}`.
- `bird_large_community`: Translates a standard large community string like `"65000:100:200"` into BIRD's native `(65000, 100, 200)` tuple format. E.g. `{{bird_large_community .LargeCommunity}}`.

Practical reference:

| Expression                | Type            | Value                                                                 | Where it applies                          |
| ------------------------- | --------------- | --------------------------------------------------------------------- | ----------------------------------------- |
| `{{.Cfg.Name}}`           | string          | Device display name from `config.yaml`                                | Anywhere                                  |
| `{{.Cfg.Hostname}}`       | string          | SSH endpoint (`host:port`)                                            | Anywhere (rare; usually not needed)       |
| `{{.Cfg.Username}}`       | string          | SSH login                                                             | Anywhere (rare)                           |
| `{{.Cfg.VRF}}`            | string          | Routing-instance label                                                | VRF-aware commands — see [VRF](#vrf-handling) |
| `{{.Cfg.Location}}`       | string          | Free-form location                                                    | Anywhere (rare)                           |
| `{{.Cfg.Source4.IP}}`     | string          | IPv4 source address (defaults `127.0.0.1` if unset)                   | ping/traceroute, ipv4                     |
| `{{.Cfg.Source6.IP}}`     | string          | IPv6 source address (defaults `::1` if unset)                         | ping/traceroute, ipv6                     |
| `{{.IP.IP}}`              | string          | Bare operand IP / network address (without `/prefix`)                 | ping, traceroute, bgp.route               |
| `{{.IP.CIDR}}`            | string          | Prefix length (without `/`)                                           | ping, traceroute, bgp.route               |
| `{{.IP.Family}}`          | `utils.IPFamily`| Literal `ipv4` / `ipv6` (lowercase)                                   | ping, traceroute, bgp.route               |
| `{{.Community}}`          | string          | `ASN:VALUE` (RFC 1997)                                                | bgp.community                             |
| `{{.LargeCommunity}}`     | string          | `GLOBAL:LOCAL1:LOCAL2` (RFC 8092)                                     | bgp.largecommunity                        |
| `{{.ASPath}}`             | string          | Sanitised regex (digits, `_`, optional leading `^` / trailing `$`)    | bgp.aspath                                |
| `{{.PeerIP}}`             | string          | BGP peer IP (or `PeerIPRequired` if empty)                            | bgp.peer_routes.*                         |
| `{{.PeerName}}`           | string          | BGP peer/protocol name (or `PeerNameRequired` if empty)               | bgp.peer_routes.*                         |

`{{.IP.Family}}` is what makes the bundled templates emit "`ipv4`" / "`ipv6`" literally. It's especially useful for single-command `bgp.route` lookups where you can avoid a Go-template conditional. When the platform needs a *different* keyword (e.g. Arista EOS uses `ip` / `ipv6` rather than `ipv4` / `ipv6`), use a conditional:

```yaml
bgp:
  route:
    - 'show {{if eq .IP.Family "ipv4"}}ip{{else}}ipv6{{end}} bgp {{.IP.IP}} vrf {{.Cfg.VRF}}'
```

### Useful Go-template idioms

```
{{if eq .IP.Family "ipv4"}}…{{else}}…{{end}}        # family branching
{{ .Cfg.VRF | printf "%q" }}                         # double-quote a value
{{- ... -}}                                          # trim leading / trailing whitespace
```

The full `text/template` action grammar is supported. Just remember that the command is rendered to a single string, then handed to the remote shell verbatim; multi-line templates produce literal embedded newlines.

## Family selection

`ping.ipv4` / `ping.ipv6` / `ping.any` (and the same for traceroute) are selected by `_tpl()` in `pkg/routers/yaml.go`:

```go
case "ping":
    tpl = rt.Template.Ping.Any
    if data.IP.IsIPv4() {
        tpl = rt.Template.Ping.IPv4
    } else if data.IP.IsIPv6() {
        tpl = rt.Template.Ping.IPv6
    }
```

Behaviour:

* Because `utils.NewIPNET` always assigns `Family` to either `ipv4` or `ipv6` and `_tpl()` does not check `len(IPv4) > 0` before assigning, `tpl = rt.Template.Ping.Any` (and `Traceroute.Any`) is **overwritten** by `IPv4` or `IPv6`.
* Always define both `ipv4` and `ipv6` explicitly in `ping` and `traceroute` (if `ipv4` or `ipv6` is omitted, requests for that family render nothing and fail with `errs.OperationUnknown` internally / `errs.ExecFailed` on the wire).

For BGP operations, `bgp.summary`, `bgp.community`, `bgp.largecommunity`, and `bgp.aspath` have no per-family lists (`bgp.route` renders a single list against the operand's family via `{{.IP.Family}}`). Each `bgp.peer_routes.*` action accepts either a flat command list (treated as `any`) or a mapping with `ipv4`, `ipv6`, `any`, and `name`: when `PeerIP` is provided, the server picks `ipv4` or `ipv6` based on the peer address's family (falling back to `any`, then `name`); when only `PeerName` is provided, it picks `name` (falling back to `any`, or failing with `PeerIPRequired` if only address-family lists exist).

## VRF handling

VRF (routing-instance / virtual-router / routing-table) support is threaded through `{{.Cfg.VRF}}` wherever the platform supports it:

| Platform           | ping/traceroute                       | BGP                                      |
| ------------------ | ------------------------------------- | ---------------------------------------- |
| BIRD 2             | Source-IP binding (`-I`/`-s`, no VRF) | Not used (`birdc`)                       |
| FRRouting          | Source-IP binding (`-I`/`-s`, no VRF) | `vtysh -c 'show bgp vrf {{.Cfg.VRF}} …'` |
| Cisco IOS/IOS-XE   | `vrf {{.Cfg.VRF}}`                    | `show bgp vrf {{.Cfg.VRF}} …`            |
| Arista EOS         | `vrf {{.Cfg.VRF}}`                    | `show {ip\|ipv6} bgp … vrf {{.Cfg.VRF}}` |
| Juniper JunOS      | `routing-instance {{.Cfg.VRF}}`       | `table {{.Cfg.VRF}}.inet{,6}.0` / `instance {{.Cfg.VRF}}` (`peer_routes.{received,rejected,advertised}` omit VRF) |
| Nokia SR OS        | `router {{.Cfg.VRF}}`                 | `show router {{.Cfg.VRF}} bgp …`         |
| MikroTik RouterOS  | `vrf={{.Cfg.VRF}}`                    | Not used (implicit in `/routing ...`)    |

For platforms with a "default" routing instance, use the platform-native default name in `config.yaml` (`default`, `main`, `Base`, or your JunOS routing-instance name — note JunOS templates already append `.inet.0`/`.inet6.0`, so do not use `inet`) — your template should not have to special-case the empty string.

## Operand types

### IP / CIDR (ping, traceroute, bgp.route)

The gRPC layer accepts a string from the client and runs it through `utils.NewIPNetFromProtobuf`:

1. If it parses as a literal IP / CIDR, use that.
2. Otherwise, run a DNS lookup and use the first returned address.
3. Empty or unparseable input is rejected as `errs.IPInvalid`.

`NewIPNET` splits the address and prefix length into `IP` and `CIDR` (defaulting `CIDR` to `32` or `128`), so `{{.IP.IP}}` is always a single bare literal address (never includes `/prefix` and never a hostname; use `{{.IP}}` / `{{.IP.String}}` for `IP/CIDR`).

### Standard community (bgp.community)

Always `ASN:VALUE` (two colon-separated integers). The gRPC layer constructs this string from the `BGPCommunity{asn, value}` protobuf message; the WebUI/CLI parse the user's "65000:100" form into the same shape.

### Large community (bgp.largecommunity)

Always `GLOBAL:LOCAL1:LOCAL2` (three 32-bit values, decimal, colon-separated). Built the same way as the standard community.

Vendors with no native large-community CLI knob (Nokia SR OS, notably) typically use a `large:G:L1:L2` shorthand inside their existing community query — the bundled SR OS template uses exactly that.

### AS-path regex (bgp.aspath)

Validated and normalised by `utils.SanitizeASPathRegex` **before** being rendered. The rules:

* Empty input is rejected with `errs.ASPathEmpty`; length > 30 characters is rejected with `errs.ASPathTooLong`.
* Only ASCII digits, `_`, an optional leading `^`, and an optional trailing `$` are allowed (`^\^?[0-9_]+\$?$`). Everything else (parentheses, `|`, `*`, `+`, …) is rejected with `errs.ASPathMalformed`.
* A leading `_` is automatically prepended if the first byte is neither `_` nor `^`.
* A trailing `$` is automatically appended if the last byte is neither `_` nor `$`.

This prevents both command-injection (no characters that close quotes) and ReDoS (no repetition operators). The template just gets `{{.ASPath}}` and can interpolate it verbatim, including inside double-quoted vendor syntax (JunOS, Nokia).

### Peer IP & Peer Name (`bgp.peer_routes.*`)

* **`PeerIP`** — validated by `utils.SanitizePeerIP`, accepting IPv4/IPv6 addresses as well as IPv6 link-local addresses with interface zone IDs matching `^[a-zA-Z0-9._:/-]{1,64}$` (e.g. `fe80::1%et-0/0/1:0.0`).
* **`PeerName`** — validated by `utils.SanitizeBGPPeerName`, allowing 1–64 characters matching `^[a-zA-Z0-9_-]+$`.

## Error handling

The template-rendering layer (`_tpl`) returns one of:

* **Success** — list of rendered strings, returned to `SSHExec` / `NetconfExec` (or streaming equivalents).
* **Validation / missing operand** — `errs.IPInvalid`, `errs.PeerIPRequired`, or `errs.PeerNameRequired` (the latter two pass straight through `execError` as `invalid_argument`).
* **Missing / broken template op** — `errs.OperationUnknown` when:
  * the requested operation has no list defined,
  * a `text/template` parse error occurs,
  * a `text/template` execute error occurs (e.g. referencing a nil field).
  (The gRPC `execError` wrapper maps template-level `errs.OperationUnknown` to `errs.ExecFailed` / `"execution error"` on the wire.)

The underlying `text/template` error is logged server-side on component `tpl` with structured attributes (router type, op, command index, raw template) — see `tplAttrs` in `pkg/routers/yaml.go`. RPC clients only ever see the coarse sentinel.

After rendering, command execution failures (`errs.ConnectionFailed`, `errs.AuthFailed`, `errs.ExecFailed`, `errs.ExecTimeout`, `errs.ExecCanceled`, `errs.PoolExhausted`) are logged in detail server-side and mapped through `execError` (which preserves `PoolExhausted`, `ExecTimeout`, `ExecCanceled`, `PeerIPRequired`, `PeerNameRequired`, and flattens `ConnectionFailed`/`AuthFailed`/`OperationUnknown` to `ExecFailed`); see [api.md § Error mapping](./api.md#error-mapping) and [architecture.md](./architecture.md). By default, unary `SSHExec` bounds command execution to `60s` and caps output at 64 MiB per command, while streaming `SSHExecStream` leaves output uncapped (for full BGP tables) and uses `command_timeout` as a sliding idle-read timeout bounded overall by `max(30m, command_timeout)`; both can be tuned globally via `grpc.command_timeout` or per device via `devices[].command_timeout`.

## Loading rules

Templates are loaded from two sources in this order:

1. **`$ROUTER_DIR`** (if set, at process start). Every `*.yml` / `*.yaml` file is parsed and registered. A name clash within `$ROUTER_DIR` stops the process (exit 11); an empty `name:` logs an error and skips the file; a name clash with an embedded template overrides the embedded template (the embedded copy logs `WARN "router already registered; skipping builtin"` and is skipped).
2. **Embedded bundle** — `pkg/routers/*.yml`, compiled into the binary. Each is registered only if no template under its name has been loaded yet; otherwise a warning is logged and the bundled copy is skipped.

So if you want to override the bundled `cisco_ios` template, drop your replacement at `$ROUTER_DIR/cisco_ios.yml`. If you want to add a new vendor that nobody else has implemented, drop it at `$ROUTER_DIR/myvendor.yml`.

Any parse error in either source, or an invalid `transport` or `netconf` block (see [Transport](#transport)), **stops the process at startup**: it logs the error and exits with a non-zero code (see [Process exit codes](./configuration.md#process-exit-codes)). Validate your template (`yamllint`, `kubectl apply --dry-run=client` on a ConfigMap, etc.) before deploying it.

## Parsers (structured output)

Beyond `name`, `ping`, `traceroute` and the `bgp` block, a template can declare an optional `parsers:` map that turns vendor command output into the typed `parsed` payload on each gRPC response (see [api.md § Structured output](./api.md#structured-output) for the wire shape). Templates that omit `parsers:` keep working exactly as before — the response simply has no structured view.

The map is keyed by operation name and each entry declares the parser to run plus, optionally, an asset name:

```yaml
parsers:
  ping:
    kind: builtin
  traceroute:
    kind: builtin
  bgp.summary:
    kind: native_json
    schema: frr_bgp_summary_v1
  bgp.route:
    kind: textfsm
    template: arista_eos_show_bgp_paths
```

Valid keys: `ping`, `traceroute`, `bgp.summary`, `bgp.route`, `bgp.community`, `bgp.largecommunity`, `bgp.aspath`, `bgp.peer_routes.received`, `bgp.peer_routes.accepted`, `bgp.peer_routes.rejected`, `bgp.peer_routes.advertised`. Unknown keys are ignored; unknown `kind:` values fall back to `raw` with a warning in the log.

### Parser kinds

| `kind`        | When to use                                                                                                                                                                                                                                  |
| ------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `raw`         | Default. No parsing; the response only carries the verbatim bytes. Pick this when you don't have a template yet — it's strictly safer than shipping a wrong parser.                                                                          |
| `textfsm`     | The recommended default. Run a TextFSM template (compatible with the `networktocode/ntc-templates` ecosystem) on plain CLI output, server-side. Cheap on the router because it's just running its normal `show` command.                     |
| `native_json` | Tell the template to ask the router for JSON directly (`vtysh -c '... json'`, `\| display json`, `\| json`). **Opt-in only** — see the policy box below. Currently routinely-recommended only for FRR, where it's essentially free.            |
| `builtin`     | A small, hand-rolled Go parser. Used for trivially-structured outputs whose format has been stable for decades (Linux iputils `ping` and `traceroute`). New `builtin` handlers should be added sparingly — TextFSM is the right tool for nearly everything else. |

### Asset fields

* `template:` — the **TextFSM template name** (without extension). The dispatcher looks for it under `$ROUTER_DIR/textfsm/<name>.textfsm` first, then under the bundled embedded assets. Lookup tries `.textfsm` then `.tfsm`. Used only for `kind: textfsm`.
* `schema:` — the **native-JSON schema label** (e.g. `frr_bgp_route_v1`, `frr_bgp_summary_v1`). Currently logged for observability while `JSONParser.NewStream` dispatches by operation (`bgp.summary` vs BGP path ops). Used only for `kind: native_json`.

### Policy: router CPU is the bottleneck

Looking Glass parses on its own machine, not on the router. The default for every vendor is plain CLI → TextFSM. JSON pipelines on JunOS (`| display json`), Arista (`| json`) and Cisco IOS-XE (`| json`) re-serialise text the box has already rendered and typically cost **1.5–3× the CPU and 2–4× the byte volume** on large outputs. Pick `native_json` only when you have evidence that the router-side cost is low.

The one routinely-recommended exception is **FRRouting**: FRR holds the RIB as structured data in its userland daemon, so `vtysh -c '... json'` is essentially a `memcpy`. The shipped FRR template therefore uses `native_json` for every BGP op.

### How a parser failure is reported

* When the parser succeeds, the response's `parse_status` is `PARSE_STATUS_OK` and `parsed` is populated. Clients render the structured view; `result` is still available as a fallback.
* When the parser runs but produces nothing useful (vendor output drift, malformed JSON, …), `parse_status` is `PARSE_STATUS_PARSE_FAILED`. Server-side logs include the parser name and op for triage. The request **does not fail** — `result` is still returned and the WebUI/CLI falls back to the raw view.
* When `kind: textfsm` is declared but `template:` is missing or points to a non-existent asset, `parse_status` is `PARSE_STATUS_TEMPLATE_MISSING`. Same fallback behaviour.

This makes structured output strictly additive: a broken parser declaration can only cost you the structured view, never the raw output.

### Authoring a TextFSM template

Templates live at `pkg/routers/parse/textfsm/<name>.textfsm` in the bundled set, or `$ROUTER_DIR/textfsm/<name>.textfsm` for operator overrides. They use the standard TextFSM grammar — networktocode/ntc-templates is a good reference. The Go parser backend is [`sirikothe/gotextfsm`](https://github.com/sirikothe/gotextfsm).

The Go side projects records into typed payloads by **column name** (checking exact lowercase `name` or `UPPER_SNAKE_CASE`, i.e. `strings.ToUpper(name)` — avoid mixed case). Note that templates using TextFSM `Fillup` buffer until command completion instead of streaming mid-command. Per operation:

* `ping` → summary columns `target`, `source`, `packets_sent`, `packets_received`, `loss_pct`, `rtt_min_ms`, `rtt_avg_ms`, `rtt_max_ms`, `rtt_mdev_ms` (and microsecond summary variants `rtt_min_us`, `rtt_avg_us`, `rtt_max_us`); plus optional per-reply streaming columns `seq`, `rtt_ms`, and `rtt_us` so `PingStream` can emit live `PingStats` snapshots as replies arrive.
* `traceroute` → one record per hop (or probe) with `ttl`, `ip`, `hostname`, `rtt_ms`, `asn`, plus optional `meta` (raw `<MPLS:...>`, `[MPLS: Label ...]`, and `[AS ...]` decorations), `ann` (ICMP flags like `!H`/`!N`), and `mtu` (or multi-probe numbered columns `ip1`/`hostname1`/`meta1`/`rtt_ms1`/`ann1`/`asn1`/`mtu1` … up to `9` when a hop line carries multiple probes/ECMP responders); plus optional `target` / `source` Filldown'd across rows.
* `bgp.summary` → one record per peer with `peer_ip`, `peer_asn` (supports asdot e.g. `1.10`), `description`, `state`, `state_detail`, `uptime` (mapped to protobuf `uptime_seconds`), `prefixes_received`, `prefixes_accepted`, `prefixes_sent`, `address_family`; plus optional `local_asn` / `router_id` Filldown'd.
* `bgp.route` / `bgp.community` / `bgp.largecommunity` / `bgp.aspath` / `bgp.peer_routes.{received,accepted,rejected,advertised}` → one record per BGP path with `prefix`, `nexthop`, `as_path` (List of ASNs or single space-joined string, including `{AS-SET}` / `(confed)` delimiters), `origin`, `med`, `local_pref`, `communities` (List of `ASN:VAL` strings, named well-known communities, or BIRD `(ASN, VAL)` tuples), `large_communities` (List), `best` (string; recognised truthy values include `true`, `1`, `yes`, `y`, `>`, `*`, `*bgp`, `a`, `best`), `peer_ip`, `peer_asn`, `age` (mapped to protobuf `age_seconds`).

Columns the template does not emit simply land at their proto zero value — nothing in the parser is mandatory.

Caveat: gotextfsm treats the first blank line after the `Value` declarations as the end of the Values block. **Don't put blank lines between the header comments and the first `Value` line**; the first blank line should come after the last `Value`.

### Authoring native-JSON schema support

`native_json` schema names map to Go streaming decoders in `pkg/routers/parse/json.go`. To add a new schema you need a small Go change (define the input shape, wire a streaming decoder in `JSONParser.NewStream`, project onto `StreamEvent` batches and the terminal payload). The intent is that operators need to do this very rarely — TextFSM should be the path of least resistance for adding new vendors.

## Authoring a new template

Pick a vendor that isn't shipped (let's pretend we're adding OpenBSD `bgpd`):

1. **Choose a unique name** — `openbsd_bgpd`. This is the value operators put in `devices[].type:`.
2. **Identify the platform's command surface.** For OpenBSD that's `ping`, `ping6`, `traceroute`, `traceroute6`, and `bgpctl`.
3. **Write the YAML.** Start from a copy of the closest existing template (`frrouting.yml` is a good base for Unix-style hosts).
4. **Drop the file at `$ROUTER_DIR/openbsd_bgpd.yml`.**
5. **Add a device** in `config.yaml` using `type: openbsd_bgpd`.
6. **Run the server.** The startup log (component `yaml`) should show:
   ```json
   {"level":"INFO","msg":"loading routers from dir","component":"yaml","dir":"/etc/looking-glass/routers"}
   {"level":"INFO","msg":"router registered","component":"yaml","router":"openbsd_bgpd","source":"/etc/looking-glass/routers/openbsd_bgpd.yml"}
   ```
7. **Exercise each operation** via the WebUI or `lg-cli` and adjust commands until they match the platform's native CLI output.
8. **Optional but encouraged**: open a PR to add the template to `pkg/routers/` so everyone benefits.

### Walked-through example

```yaml
# /etc/looking-glass/routers/openbsd_bgpd.yml
name: openbsd_bgpd

ping:
    ipv4:
        - /sbin/ping -c5 -V {{.Cfg.VRF}} -I {{.Cfg.Source4.IP}} {{.IP.IP}}
    ipv6:
        - /sbin/ping6 -c5 -V {{.Cfg.VRF}} -I {{.Cfg.Source6.IP}} {{.IP.IP}}

traceroute:
    ipv4:
        - /usr/sbin/traceroute -V {{.Cfg.VRF}} -s {{.Cfg.Source4.IP}} {{.IP.IP}}
    ipv6:
        - /usr/sbin/traceroute6 -V {{.Cfg.VRF}} -s {{.Cfg.Source6.IP}} {{.IP.IP}}

bgp:
    route:
        - bgpctl -n {{.Cfg.VRF}} show rib {{.IP.IP}}
    community:
        - bgpctl -n {{.Cfg.VRF}} show rib community {{.Community}}
    largecommunity:
        - bgpctl -n {{.Cfg.VRF}} show rib large-community {{.LargeCommunity}}
    aspath:
        - bgpctl -n {{.Cfg.VRF}} show rib as {{.ASPath}}
```

The example shows the three things every template tends to do:

1. **Split per family** for ping/traceroute (binary name differs).
2. **Thread `{{.Cfg.VRF}}` through every command** (here as `bgpd`'s `-n` routing-domain selector).
3. **Use a single `bgp.route` command** with the operand's family handled by the vendor's CLI.

## Multi-command operations

Each entry in a list is a separate command. For example, to query both IPv4 and IPv6 unicast tables on Cisco IOS (because `community` has no operand-derived family):

```yaml
bgp:
  community:
    - show bgp vrf {{.Cfg.VRF}} ipv4 unicast community {{.Community}}
    - show bgp vrf {{.Cfg.VRF}} ipv6 unicast community {{.Community}}
```

Both commands run in separate SSH sessions (over the same TCP connection) and the outputs are joined with `\n` in the order listed. If any command fails, the whole operation fails — there is no partial-success path.

## Transport

By default every command runs over SSH exec: one SSH session per command, and its stdout is the output. Some platforms do not allow this. A template can run its commands over NETCONF (RFC 6241) instead:

```yaml
name: my_sros_mdcli
transport: netconf
netconf:
  rpc: '<action xmlns="urn:ietf:params:xml:ns:yang:1"><global-operations xmlns="urn:nokia.com:sros:ns:yang:sr:oper-global"><md-cli-raw-command><md-cli-input-line>{{.Command}}</md-cli-input-line></md-cli-raw-command></global-operations></action>'
  output: md-cli-output-block
  error: error-message
bgp:
  summary:
    - show router {{.Cfg.VRF}} bgp summary
```

The command lists are rendered as for SSH exec. Then, for each command:

1. `netconf.rpc` is rendered with `text/template`. `{{.Command}}` is the rendered command. The server XML-escapes it, so do not escape it in the template.
2. The result is sent as the body of one `<rpc>`.
3. The text of all reply elements whose local name is `netconf.output` is joined, in document order. Namespaces and prefixes are ignored. This text is the command output. Parsers get it in the same way as SSH exec output.
4. When `netconf.error` is set and the reply has text in elements with that local name, the text is added after the output on a new line, as the device CLI shows it.

| Key              | Required          | Notes                                                                                       |
| ---------------- | ----------------- | ------------------------------------------------------------------------------------------- |
| `transport`      | no                | `ssh` (default) or `netconf`.                                                               |
| `netconf.rpc`    | with `netconf`    | RPC body as a Go template. Its only template action is `{{.Command}}`, without functions, pipelines or variables. Must render exactly one well-formed XML element. Only whitespace, comments and processing instructions can be around it. Must use `{{.Command}}` in element text. It must not use it in a comment or CDATA. It must not have an XML declaration (`<?xml ...?>`), because the body goes inside `<rpc>`. |
| `netconf.output` | with `netconf`    | Local name of the reply elements that hold the command output, without a prefix.           |
| `netconf.error`  | no                | Local name of the reply elements that hold an error of a command that ran, without a prefix. Must differ from `netconf.output`. |

### Connection and sessions

* The device `hostname` must point at the NETCONF port, usually `host:830`. The server opens the SSH subsystem `netconf` (RFC 6242) there and supports base:1.0 and base:1.1 framing.
* `username`, `password`, `ssh_key`, `ssh_cert`, `ssh_pool_size`, and `command_timeout` work as for SSH exec. The user needs NETCONF access on the device.
* Each request opens a new SSH connection and a NETCONF session (hello exchange), sends one RPC per command in order, then closes the session and the connection. No connection is reused, because SR OS drops it after `close-session`. `ssh_pool_size` only limits the number of open connections. When all of them are in use, a request fails at once with a `resource_exhausted` error, and the health check marks the device unhealthy unless BMP is active for it. Set `ssh_pool_size` to at least the number of parallel requests you expect, or to `0` for no limit.
* The NETCONF subsystem request and the hello exchange have a timeout of 30 seconds. Each unary RPC (`NetconfExec`) has a timeout of 10 minutes (or `command_timeout`) and a 64 MiB output cap, which includes the read of the reply: an SR OS traceroute with all probes lost takes 30 hops × 3 probes × 5 seconds = 7.5 minutes. Streaming RPCs (`NetconfExecStream`) stream XML output blocks incrementally without an output byte cap (matching `SSHExecStream` for full BGP tables), using `command_timeout` as a sliding idle-read timeout bounded overall by `max(30m, command_timeout)` or caller cancellation/deadline. The `close-session` RPC has a timeout of 10 seconds. A unary request can run several commands, and each RPC has its own timeout. A reverse proxy in front of the server must allow a response time that covers the whole request: the SSH connection setup (up to 60 seconds: 30 for the TCP connect and 30 for the handshake), the NETCONF setup (30 seconds), 10 minutes for each command and the `close-session` RPC (10 seconds).
* When the client disconnects, the server closes the SSH connection, so the request does not keep its `ssh_pool_size` slot. An SSH connection setup that is in progress first runs to its limit of up to 60 seconds.
* The health check opens and closes a NETCONF session. A device whose SSH port answers but whose NETCONF does not is marked unhealthy, unless BMP is active for it.

### Errors

* An `<rpc-error>` reply fails the operation with `errs.ExecFailed`. The `error-tag` and `error-message` are logged on the `netconf` component.
* A reply without a `netconf.output` element fails with `errs.ExecFailed`. Check the element name.
* Text in a `netconf.error` element does not fail the operation. It is added after the output and logged as `netconf command error`. SR OS uses this for a command that it stops, for example `MINOR: CLI #2005: ... BGP routing daemon is busy`, with the partial output in `md-cli-output-block`.
* The SSH connection fails as for SSH exec: an unreachable device logs `errs.ConnectionFailed` and a router without credentials logs `errs.AuthFailed` (both mapped via `execError` to `errs.ExecFailed` / `"execution error"` on the wire).
* A timeout of the setup (subsystem request and hello) or of an RPC fails with `errs.ExecTimeout`. The client gets `deadline_exceeded` with the message "router did not answer in time". A failed NETCONF subsystem request or hello, or a transport error during an RPC, fails with `errs.ExecFailed`. A request that the client ends fails with `errs.ExecCanceled` (`canceled`), and this does not count as a router failure in the log.
* A `close-session` that fails or times out does not fail the operation. It is logged at debug level on the `netconf` component.

### Examples

Nokia SR OS, MD-CLI commands through the `md-cli-raw-command` action:

```yaml
transport: netconf
netconf:
  rpc: '<action xmlns="urn:ietf:params:xml:ns:yang:1"><global-operations xmlns="urn:nokia.com:sros:ns:yang:sr:oper-global"><md-cli-raw-command><md-cli-input-line>{{.Command}}</md-cli-input-line></md-cli-raw-command></global-operations></action>'
  output: md-cli-output-block
  error: error-message
```

Juniper Junos, text output of a CLI command. Junos does not apply CLI pipes such as `| match` in this RPC, so the reply holds the full output:

```yaml
transport: netconf
netconf:
  rpc: '<command format="text">{{.Command}}</command>'
  output: output
```

## Security considerations

The template body is operator-controlled, so the threat model is **not** "untrusted user injects shell metacharacters". But it is:

* **Operator typos** that produce unexpected commands.
* **Operand-derived injection** — what happens if `{{.IP.IP}}` contained a shell metacharacter?

The codebase prevents the latter by parsing every operand into a strict type:

* **IP / CIDR** — parsed by `netip.ParseAddr` / `netip.ParsePrefix`. Output is always `[0-9a-f.:/]+`.
* **Community / large-community** — built from integer fields, so the rendered string is always `\d+:\d+` / `\d+:\d+:\d+`.
* **AS-path regex** — `SanitizeASPathRegex` allow-listing (`^\^?[0-9_]+\$?$`).
* **Peer IP / Peer Name** — `SanitizePeerIP` (`netip.ParseAddr` + optional IPv6 link-local zone ID `[a-zA-Z0-9._:/-]{1,64}`) and `SanitizeBGPPeerName` (`^[a-zA-Z0-9_-]{1,64}$`).

So **the only way to get shell metacharacters into a rendered command is via the template itself or the operator's config fields** (e.g. a `vrf:` containing a literal `; rm -rf /`). The realistic guidance is therefore:

1. Don't put untrusted data in `config.yaml`. (It contains credentials anyway; protect it accordingly.)
2. Use read-only router accounts.
3. Test templates against a non-production device before deploying widely.

### Privilege & command authorization on the device side

The LG only ever runs a small, fixed set of commands against each vendor (the contents of the `ping` / `traceroute` / `bgp.*` blocks in the template). Operators should configure a **bespoke, least-privilege role/class/profile** on each device that permits exactly those commands and denies everything else — not a generic `network-admin` / `privilege 15` account.

Copy-pasteable per-vendor role definitions (Arista `role …`, Cisco `parser view` / privilege levels, JunOS `login class`, SR OS `profile`, RouterOS `/user group`, FRR and BIRD 2 sshd `ForceCommand` wrappers) live in [router-hardening.md](./router-hardening.md). When you author a new template, update `router-hardening.md` in the same PR — the two documents are a contract:

* `router-templates.md` defines which CLI commands the LG sends.
* `router-hardening.md` defines which commands the device permits.

If those two ever drift, either the LG breaks (template adds a command the role denies) or the security boundary leaks (role permits more than the template needs).

## Style guide

When contributing a template to the bundled set:

* **File name** `<vendor>_<model>.yml` (e.g. `cisco_ios.yml`, `juniper_junos.yml`).
* **`name:`** matches the file's basename (so users have an easy mapping from filesystem to config field).
* **Order**: `ping → traceroute → bgp.summary → bgp.route → bgp.community → bgp.largecommunity → bgp.aspath → bgp.peer_routes → parsers`. Matches all bundled templates.
* **Family handling**: prefer per-family lists for ping/traceroute; rely on `{{.IP.Family}}` (or a `{{if eq .IP.Family …}}` conditional) for `bgp.route`; fan out to both families for the operand-less BGP operations where needed.
* **VRF**: include `{{.Cfg.VRF}}` wherever the vendor platform scopes commands by VRF / routing-instance.

## Testing a new template

Template rendering, parser projection, and documentation examples are covered by automated Go tests (`pkg/routers/yaml_test.go`, `pkg/routers/templates_doc_test.go`, and `pkg/routers/parse/{textfsm,json,builtin}_test.go`). Note that `TestRouterTemplatesDocExamplesCompile` automatically parses and compiles every complete YAML block in this document.

To test a new template locally:

1. **Render in isolation.** A short Go snippet:
   ```go
   y := &routers.Yaml{Path: "x"}
   yaml.Unmarshal(file, &y.Template)
   cmds, _ := y.Ping(&utils.RouterConfig{
       Source4: must(utils.NewIPNET("192.0.2.1")),
       VRF:     "default",
   }, must(utils.NewIPNET("1.1.1.1")))
   fmt.Println(cmds)
   ```
2. **Smoke against the device.** Copy the rendered command to your SSH session and verify the router accepts and produces useful output.
3. **Add a test device** in `config.yaml` and run the server with `ROUTER_DIR` pointing at your work-in-progress template. Use `lg-cli ping http://localhost:8080 1 1.1.1.1` to exercise it end-to-end.

## Troubleshooting

| Symptom                                            | Likely cause / fix                                                                          |
| -------------------------------------------------- | ------------------------------------------------------------------------------------------- |
| Process exits (code `22`/`25`) with `could not unmarshal` | Malformed YAML; run `yamllint`.                                                        |
| `router name cannot be empty` (`ERROR` log)        | Missing `name:` field (`ROUTER_DIR` files are skipped; built-ins exit with code `10`).     |
| `router already registered; skipping builtin` (`WARN`) | Two templates share the same `name:`. External (`ROUTER_DIR`) wins, embedded is skipped (duplicate names inside `ROUTER_DIR` exit with code `11`). |
| RPC returns `"execution error"` (`errs.ExecFailed`) | Template doesn't define a list for that op (logged as `operation not defined for router`), OR a parse/execute error in the template body. |
| Output looks empty or fails op lookup              | Did you forget to define `ipv4` and `ipv6`? Check `_tpl` family selection rules (`any` does not act as a fallback when `IPv4`/`IPv6` is omitted). |
| `template: x: function "foo" not defined`          | Used a sprig-style function that `text/template` doesn't ship; stick to Go built-ins plus `bird_community` / `bird_large_community`. |
| Quotes broken on JunOS / Nokia                     | Wrap regex operands in `"…"` literally in the template — see `juniper_junos.yml`.            |
| `invalid router file` with exit code 26            | Bad `transport` or `netconf` block. The log line names the problem.                         |
| `invalid builtin file` with exit code 27           | The same for an embedded template in `pkg/routers/`.                                        |
| NETCONF router unhealthy, SSH login works          | `hostname` points at the SSH port, not the NETCONF port (usually 830), or the user has no NETCONF access. |
| `netconf reply has no output element` in the log   | `netconf.output` does not match the element name in the reply.                              |

## Reference: shipped templates

| Template            | File                                       | Notes                                                                     |
| ------------------- | ------------------------------------------ | ------------------------------------------------------------------------- |
| `bird`              | `pkg/routers/bird.yml`                     | BIRD 2 route server / daemon via `birdc` using `bird_community` / `bird_large_community` helpers. |
| `frrouting`         | `pkg/routers/frrouting.yml`                | Unix `ping`/`traceroute`; `vtysh -c` for BGP. Best base for Linux hosts.  |
| `cisco_ios`         | `pkg/routers/cisco_ios.yml`                | Uses `{{.IP.Family}}` directly for `bgp.route`.                            |
| `arista_eos`        | `pkg/routers/arista_eos.yml`               | EOS wants `ip`/`ipv6` before `bgp`, not `ipv4`/`ipv6` — uses a conditional; IPv6 `peer_routes` uses `show ipv6 bgp peers` while IPv4 uses `show ip bgp neighbors`. |
| `juniper_junos`     | `pkg/routers/juniper_junos.yml`            | Per-VRF tables (`<VRF>.inet.0`); `aspath-regex` requires double-quotes.   |
| `nokia_sros`        | `pkg/routers/nokia_sros.yml`               | Single `bgp.route` command (SR OS auto-detects family); large-community via `large:` shorthand. |
| `mikrotik_routeros` | `pkg/routers/mikrotik_routeros.yml`        | RouterOS 7 only; RouterOS 6 lacks the columns these queries filter on.    |

Read them — they are the best examples of the patterns and vendor-specific quirks described here.
