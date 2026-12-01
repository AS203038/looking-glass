# BGP Monitoring Protocol (BMP) Support

Looking Glass integrates a production-grade, vendor-agnostic BGP Monitoring Protocol (BMP, RFC 7854 / RFC 8671 / RFC 9069) collector with full BGP-4 wire decoding (RFC 4271 / 4760 / 4724 / 6793 / 7911 / 8092 / 8654 / 8950 / 9072). This document describes how BMP is implemented in Looking Glass, its benefits and drawbacks, how it interacts with standard SSH-based operations, configuration guidelines, and operational details.

---

## 1. Overview of BMP in Looking Glass

The Looking Glass BMP collector runs a background TCP listener that receives real-time BGP telemetry directly from BMP-capable routers and route servers. Instead of running heavy command-line parsing over SSH on every user request, Looking Glass ingests standard BMP streams to build and maintain a real-time copy of the routing tables (Adj-RIB-In pre-policy and post-policy, Adj-RIB-Out, and Loc-RIB) and BGP peer session states.

Each incoming TCP session runs a bounded two-stage pipeline:
1. **Reader**: Validates BMP framing (`maxBMPMessageLen` 1 MiB cap), parses Initiation, Termination, Peer Up (including Sent/Received BGP OPEN messages, negotiated capabilities, and ADD-PATH flags), Peer Down (notification/FSM reasons), Stats Reports, and Route Monitoring messages (supporting 2-byte/4-byte ASNs, `AS4_PATH`, ADD-PATH, Extended Next Hop, End-of-RIB, and mixed IPv4/IPv6 UPDATEs), and pushes events onto a bounded queue.
2. **Coalescing Writer**: Batches consecutive route updates per `(table, peer)` into single `HMGet` + Redis `Pipeline` operations (flushing on `flush_batch_size`, `flush_interval`, or lifecycle/EoR barriers), refreshes session heartbeats (`stale_ttl`), and reconciles stale peers after reconnection.

This telemetry is stored in **Redis**, structured across specific namespaces:

*   **Router Session Metadata** (`lg:bmp:session:<router>`): JSON `RouterSessionInfo` holding `session_id`, `local_asn`, `router_id`, `sys_name`, `sys_descr`, and heartbeat timestamps with `stale_ttl` expiry.
*   **BGP Peers Index** (`lg:bmp:peers:<router>`): A Hash mapping canonical peer key (`<peer_ip>` or `<peer_ip>@<rd>`) to `PeerInfo` (ASN, BGP ID, description, negotiated address families, dynamic uptime from `established_at`, state detail, and received/accepted/sent prefix counts).
*   **Adj-RIB-In** (`lg:bmp:rib:<router>:<peer_key>`): A Hash mapping BGP prefixes to `RouteInfo` (or JSON arrays of `RouteInfo` when ADD-PATH supplies multiple Path IDs for a prefix), including AS-Path, Next-Hop, Origin, MED, Local-Pref, Communities, Large Communities, and pre/post-policy flags.
*   **Adj-RIB-Out** (`lg:bmp:rib:out:<router>:<peer_key>`): A Hash storing routes advertised *to* each peer when the router emits RFC 8671 `O=1` messages (`BGPPeerRoutes` in `advertised` mode).
*   **Loc-RIB** (`lg:bmp:locrib:<router>`): A Hash storing local bestpath selections when the router emits RFC 9069 `PeerType=3` Loc-RIB feeds, used to annotate `Bestpath` on `BGPRoute` lookups and support Loc-RIB-only BMP routers.
*   **Secondary Lookup Indexes** (Redis Sets, streamed via `SScan`):
    *   **AS Path Index**: `lg:bmp:index:as:<router>:<asn>` contains IPv6-safe members formatted as `<peer_key>|<prefix>` for rapid AS-Path filtering (automatically falling back to `HScan` when regex alternation/quantifiers are used).
    *   **Community Index**: `lg:bmp:index:community:<router>:<community>` maps Standard Communities to `<peer_key>|<prefix>`.
    *   **Large Community Index**: `lg:bmp:index:large_community:<router>:<lc>` maps Large Communities to `<peer_key>|<prefix>`.

---

## 2. Benefits of BMP

Implementing BMP in Looking Glass offers several advantages over traditional SSH command scraping:

*   **Extreme Performance (`< 1ms` Lookups)**: Since the routing table is cached in-memory inside Redis, BGP lookups bypass the router completely. Query latency drops from seconds (needed for SSH handshakes and CLI scraping) to sub-millisecond speeds.
*   **Zero CPU Load on Core Routers**: In high-traffic environments, hundreds of users querying a Looking Glass simultaneously can exhaust SSH connection pools or peg the CPU of a production router's control plane. BMP shifts all lookup computation and querying load away from the router to Looking Glass and Redis.
*   **SSH-Free (Credential-Free) Setup**: For high-scale public Internet Exchange Points (IXPs) or route servers, exposing SSH credentials to a looking glass application is a security risk. In BMP mode, Looking Glass can run without *any* SSH credentials or key access configured for the router, relying purely on the incoming BMP telemetry stream.
*   **Automatic Route Reconciliation & Session Fencing**: When a `PeerUp` message is received, Looking Glass flushes pre-existing RIB-In/RIB-Out entries and secondary index Sets for that peer before processing the fresh dump. On collector reconnection, the new session fences and cancels any prior in-process session for the same router, runs `ReconcileStalePeers` after End-of-RIB (or a 10s fallback), and expires stale Redis state after `stale_ttl` if a router disconnects without a `Termination` message.
*   **Instantaneous Session Teardown**: When a `PeerDown` or `Termination` message is processed, Looking Glass purges the associated peer or router session state in Redis immediately, ensuring withdrawn routes and dead sessions disappear right away.

---

## 3. Drawbacks and Limitations

While BMP is highly performant, it has distinct architectural trade-offs that operators must understand:

*   **BGP-Only Scope**: BMP only monitors BGP telemetry. It cannot execute active diagnostics like `ping` or `traceroute`. If a router is deployed in a BMP-only/SSH-free setup, trying to execute a ping or traceroute will return a clear error.
*   **Adj-RIB-Out & Loc-RIB Require Router Support**: `BGPPeerRoutes` in `advertised` mode requires the router to send RFC 8671 Adj-RIB-Out (`O=1`) Route Monitoring messages, and `best` path annotation requires RFC 9069 Loc-RIB (`PeerType=3`) feeds. Routers exporting Adj-RIB-In only will report empty `advertised` results under BMP mode.
*   **Vendor-Dependent Attribute Coverage**: Some vendors may omit specific path attributes (such as transit communities, MEDs, or Local Preference) in their BMP Route Monitoring messages or format them in a proprietary manner.
*   **Hard Redis Dependency**: The BMP collector cannot operate without Redis. If `bmp.enabled` is `true` while `redis.enabled` is `false`, Looking Glass logs an error and does not start the BMP collector.

---

## 4. BMP and SSH Mutual Exclusivity

In Looking Glass, BGP queries for a single router are **mutually exclusive** between BMP and SSH modes.

### The Mutual Exclusivity Decision Flow

When a client requests a BGP query (`BGPSummary`, `BGPRoute`, `BGPPeerRoutes`, `BGPCommunity`, `BGPLargeCommunity`, or `BGPASPath`), the Looking Glass server determines how to serve the request:

```mermaid
flowchart TD
    Start["Client BGP Request"] --> Decision{"Is BMP telemetry active in Redis?<br><code>IsBMPActive(router_name)</code>"}
    
    Decision -->|Yes| BMPActive["<b>[BMP Active Mode]</b><br>- Serve instantly from Redis BMP indices<br>- Bypasses SSH completely"]
    Decision -->|No| SSHConfigured{"Is SSH configured?<br><code>HasSSHCredentials(router)</code>"}
    
    SSHConfigured -->|Yes| SSHExec["<b>[SSH Fallback Mode]</b><br>Execute CLI over SSH and parse raw output"]
    SSHConfigured -->|No| Fail["<b>[Auth/Sentinel Error]</b><br>Fail immediately"]
```

### Operational Modes Explained

1.  **BMP Active Mode**: If Looking Glass detects active peer or Loc-RIB telemetry in Redis for a router (`IsBMPActive` is true), BGP queries are served **exclusively** from Redis. The server returns a success response with a banner `Served from stateless BMP Redis store\n` and **never** makes an SSH connection.
2.  **SSH Fallback Mode (with SSH configured)**: If there is no active BMP telemetry in Redis (e.g., the BMP session is down and `stale_ttl` has expired, or has never connected), the server falls back to standard SSH execution. It connects to the router using configured credentials, runs the templated CLI commands, and parses the raw text.
3.  **BMP-Only Setup (No SSH credentials)**: If the router has no SSH credentials configured in `config.yaml` (`HasSSHCredentials` is false) and BMP telemetry is inactive, BGP queries **fail immediately** and gracefully with an authentication sentinel error (`errs.AuthFailed`), completely bypassing any SSH dial attempts or socket connections.

> ⚠️ **Warning on Hybrid/Fallback Setups**: If you configure both SSH credentials and BMP on a single router, an interruption in the BMP session lasting beyond `stale_ttl` will cause BGP queries to fall back to SSH template execution. Under heavy looking glass traffic, this can suddenly flood your router's control plane with SSH login requests and CLI parsing jobs. For production high-traffic deployments, **BMP-Only setups** (omitting SSH credentials) are strongly recommended to enforce absolute protection.

---

## 5. Configuration Reference & Operational Quirks

### Enabling BMP

To enable the BMP collector, configure the top-level `bmp` block in `config.yaml` (alongside `redis`):

```yaml
bmp:
  enabled: true
  listen: ":11019"             # TCP listen address for incoming feeds
  max_connections: 256         # Max concurrent BMP TCP connections
  read_timeout: "0s"           # Optional idle read deadline (0 = TCP keepalives)
  stale_ttl: "90s"             # Session heartbeat & disconnect grace TTL
  flush_interval: "100ms"      # Write-coalescing flush interval
  flush_batch_size: 256        # Max updates buffered per flush
  allowed_cidrs: []            # Optional IP/CIDR allowlist
  strict_router_match: false   # Reject unmatched BMP feeds when true
```

*   **`enabled`**: Set to `true` to start the concurrent background TCP server and enable BMP lookups. Requires a configured `redis` block.
*   **`listen`**: The address and TCP port where Looking Glass listens for BMP client connections (defaults to `":11019"`).
*   **`max_connections`**: Caps concurrent incoming BMP TCP feeds (defaults to `256`).
*   **`read_timeout`**: Optional idle read deadline per BMP frame (`0` relies on OS TCP keepalives set at 30s).
*   **`stale_ttl`**: Controls both the active session heartbeat TTL in Redis and the grace period before disconnected router state expires (defaults to `90s`).
*   **`flush_interval` / `flush_batch_size`**: Controls write coalescing into batched Redis `HMGet` + `Pipeline` operations (defaults to `100ms` and `256` updates).
*   **`allowed_cidrs`**: Optional list of IPv4/IPv6 addresses or CIDR prefixes allowed to connect to the BMP TCP port.
*   **`strict_router_match`**: When `true`, closes connections that do not match any configured device by IP/CIDR or `Initiation` `sysName` instead of falling back to the raw remote IP.
*   **Frame Size Cap & Pagination**: Incoming BMP frames larger than 1 MiB (`maxBMPMessageLen`) are rejected before payload allocation. `BGPPeerRoutes` queries stream via Redis `HScan` (`limit` / `page_token`), and secondary index lookups stream via `SScan`.

### Device Matching

When a router dials the Looking Glass BMP TCP port, Looking Glass associates the incoming telemetry with one of the devices in `devices` using the following priority order (normalizing IPv4-mapped IPv6 addresses):

1.  **`devices[].bmp_address`**: Explicit IPv4/IPv6 address, CIDR prefix (e.g. `"198.51.100.0/24"`), or hostname from which the router originates BMP connections.
2.  **`devices[].hostname`**: Literal IP (with `:port` stripped).
3.  **`devices[].source4` / `source6`**: Non-loopback configured source addresses (or loopback when connecting from loopback).
4.  **DNS resolution**: Resolves non-IP `bmp_address` or `hostname` values (2s timeout).
5.  **BMP `Initiation` `sysName`**: Case-insensitive match against `devices[].name` or stripped `devices[].hostname`.

*   **Fallback Behavior**: If none of the above match and `strict_router_match` is `false`, Looking Glass registers telemetry under the normalized remote IP address. If your router dials from a loopback or management IP that differs from `hostname`, set `bmp_address` on the device entry (or enable `strict_router_match: true` during rollout to catch mismatches early).

### Longest Prefix Match (LPM) Probing

Looking Glass's BMP lookup engine implements a global Longest Prefix Match (LPM) algorithm:

1.  **Enclosing Candidate Generation**: For a bare IP (`192.0.2.1`), Looking Glass generates all 33 IPv4 (or 129 IPv6) enclosing masks from `/32` down to `/0`. For a CIDR (`192.0.2.0/24`), generation starts at the prefix's own mask length (`/24` down to `/0`) so more-specifics are never returned as enclosing matches.
2.  **Pipelined `HMGet` Probing**: Looking Glass probes all peer Adj-RIB-In hashes (in pipelined batches of 64 peers) and Loc-RIB (`lg:bmp:locrib:<router>`) in a single pass.
3.  **Global LPM Selection**: Looking Glass picks the longest prefix mask across all peers/Loc-RIB that has at least one non-rejected path, returns all non-rejected paths at that exact winning prefix length, and sets `Bestpath = true` on paths matching Loc-RIB.
