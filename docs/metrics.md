# Prometheus Metrics & Grafana Dashboard

Looking Glass exposes comprehensive Prometheus metrics on a **separate, dedicated HTTP listener** configured under `metrics:` in `config.yaml`. Keeping exposition completely isolated from `grpc.listen` ensures public-facing Ingresses, LoadBalancers, and proxies serving the WebUI and gRPC API cannot accidentally expose operational telemetry.

---

## Configuration

Metrics are **disabled by default**. When enabled without an explicit `listen` address, Looking Glass binds `":9090"` (use `"127.0.0.1:9090"` if you want loopback-only local binding):

```yaml
metrics:
    enabled: true
    listen: ":9090"          # Use "127.0.0.1:9090" for loopback-only binding
    path: "/metrics"
    go_runtime: true
    per_peer_bmp: false
```

| Field | Default | Description |
| :--- | :--- | :--- |
| `metrics.enabled` | `false` | Enables the isolated Prometheus metrics HTTP server and internal metric recording. |
| `metrics.listen` | `":9090"` | TCP `host:port` bind address (defaults to `":9090"`; set `"127.0.0.1:9090"` for loopback-only local binding). |
| `metrics.path` | `"/metrics"` | Clean single-slash HTTP path (must start with `/`, no queries, fragments, `..` segments, or backslashes). |
| `metrics.go_runtime` | `true` | Registers Prometheus Go runtime, process, and build collectors (`go_*`, `process_*`). |
| `metrics.per_peer_bmp` | `false` | Emits per-BGP-peer BMP gauges (`looking_glass_bmp_peer_up`, `looking_glass_bmp_peer_prefixes`). Disabled by default to bound series cardinality on full-table routers. |

### Startup Safety & Fail-Fast Behavior

When `metrics.enabled: true`:

1. `ValidateConfig` rejects overlapping `metrics.listen` / `grpc.listen` or `metrics.listen` / `bmp.listen` bindings (when `bmp.enabled: true`), invalid ports (outside `0`–`65535`; port `0` requests an OS-assigned ephemeral port and skips overlap checks), and unsafe `metrics.path` strings before starting listeners.
2. `ListenAndServe` binds `metrics.listen` synchronously via `net.Listen`. If binding fails, the server exits immediately with exit code `5` (`exitMetricsStart`) and logs an error on component `metrics`.
3. The metrics server mounts **only** `GET` and `HEAD` handlers at `metrics.path` (returning `404` elsewhere and `405` with `Allow: GET, HEAD` for other methods) with `X-Content-Type-Options: nosniff`, `Cache-Control: no-store`, and `X-Frame-Options: DENY`.
4. `Makefile`'s `docker-run` target publishes `-p 9090:9090`, while `Dockerfile` intentionally does **not** declare `EXPOSE 9090`.

---

## Kubernetes Deployment

In Kubernetes, bind `metrics.listen: ":9090"` on the container without exposing port `9090` on any external `Ingress` or `LoadBalancer`. Restrict scraping inside the cluster using a `ServiceMonitor` / `PodMonitor` and `NetworkPolicy`:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: looking-glass-metrics
  labels:
    app: looking-glass
spec:
  selector:
    app: looking-glass
  ports:
    - name: metrics
      port: 9090
      targetPort: 9090
      protocol: TCP
---
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: looking-glass
spec:
  selector:
    matchLabels:
      app: looking-glass
  endpoints:
    - port: metrics
      path: /metrics
      interval: 30s
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: looking-glass-metrics-ingress
spec:
  podSelector:
    matchLabels:
      app: looking-glass
  policyTypes:
    - Ingress
  ingress:
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: monitoring
      ports:
        - port: 9090
          protocol: TCP
```

---

## Grafana Dashboard

Import [`deploy/grafana/looking-glass-dashboard.json`](https://github.com/AS203038/looking-glass/blob/next/deploy/grafana/looking-glass-dashboard.json) into Grafana (also bundled in GoReleaser server release archives):

- **Template variables:** `datasource` (Prometheus), `job`, `instance`, `router`, `op`.
- **9 organized sections:**
  1. Overview & Golden Signals
  2. Router Fleet & Health Checks
  3. ConnectRPC, Streaming & API Microversions
  4. SSH Pools, Commands & NETCONF (including OpenSSH CA cert expiration countdown)
  5. Output Parsers & Templates
  6. Redis & RPC Response Cache
  7. BMP Collector Telemetry
  8. BGP Communities, DNS & HTTP Edge
  9. Go Runtime, Process, Logs & Metrics Endpoint (`promhttp_metric_handler_*`)

---

## Metric Reference

### Process, Build, Runtime & Inventory

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_build_info` | Gauge | `version`, `go_version` | Build metadata (`1`). |
| `looking_glass_start_time_seconds` | Gauge | — | Unix timestamp when the metrics registry initialized. |
| `looking_glass_runtime_gomaxprocs` | Gauge | — | Configured `GOMAXPROCS`. |
| `looking_glass_runtime_gomemlimit_bytes` | Gauge | — | Configured `GOMEMLIMIT` in bytes (`0` if unlimited). |
| `looking_glass_feature_enabled` | Gauge | `feature` | Enabled state (`1`/`0`) for each major subsystem (`grpc`, `web`, `redis`, `bmp`, `communities`, `communities_rpki_cdr`, `communities_well_known_http`, `communities_publish`, `sentry`, `security_txt`, `grpc_tls`). |
| `looking_glass_routers_configured` | Gauge | — | Active configured routers in `RouterMap`. |
| `looking_glass_routers_dropped_total` | Counter | `reason` | Devices skipped at startup (`empty_hostname`, `unknown_type`). |
| `looking_glass_router_templates_loaded` | Gauge | `source` | Loaded YAML templates by source (`builtin`, `override`, `custom`). |
| `looking_glass_template_render_errors_total` | Counter | `router_type`, `op`, `reason` | Router template command rendering errors. |
| `looking_glass_log_messages_total` | Counter | `component`, `level` | Structured `slog` messages emitted after level filtering. |

When `metrics.go_runtime: true`, standard Prometheus `go_*`, `process_*`, and `promhttp_metric_handler_requests_total`, `promhttp_metric_handler_requests_in_flight`, and `promhttp_metric_handler_errors_total` metrics are also exported.

### HTTP Edge Listener

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_http_requests_total` | Counter | `route`, `method`, `code` | Total HTTP requests on the main listener (`route` normalized via allowlist). |
| `looking_glass_http_requests_in_flight` | Gauge | `route` | In-flight HTTP requests on the main listener. |
| `looking_glass_http_request_duration_seconds` | Histogram | `route`, `method` | HTTP request duration in seconds. |
| `looking_glass_http_response_bytes_total` | Counter | `route` | HTTP response body bytes written. |
| `looking_glass_http_etag_not_modified_total` | Counter | `route` | `304 Not Modified` responses served by ETag validation. |

### ConnectRPC, Streaming & API Microversions

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_rpc_requests_total` | Counter | `method`, `stream`, `code` | Completed ConnectRPC requests by Connect status code. |
| `looking_glass_rpc_requests_in_flight` | Gauge | `method`, `stream` | Currently executing ConnectRPC requests. |
| `looking_glass_rpc_duration_seconds` | Histogram | `method`, `stream`, `outcome` | Total ConnectRPC execution duration. |
| `looking_glass_rpc_api_version_total` | Counter | `method`, `version`, `deprecated` | Requests by negotiated `Api-Version` microversion (`1.0`, `1.1`, `unspecified`, `other`) and `Deprecation` status. |
| `looking_glass_rpc_router_requests_total` | Counter | `op`, `router`, `source`, `outcome` | Router-scoped diagnostic operations by source (`ssh`, `netconf`, `bmp`, `cache`, etc.). |
| `looking_glass_rpc_router_errors_total` | Counter | `op`, `router`, `stage` | Router-scoped diagnostic errors by stage. |
| `looking_glass_rpc_router_duration_seconds` | Histogram | `op`, `router`, `source` | Router-scoped diagnostic latency. |
| `looking_glass_rpc_stream_mode_total` | Counter | `op`, `mode` | Streaming RPC requests by requested `StreamMode`. |
| `looking_glass_rpc_stream_fallback_raw_total` | Counter | `op`, `router` | `STREAM_MODE_PREFER_STRUCTURED` streams that fell back to raw chunks. |
| `looking_glass_rpc_response_bytes_total` | Counter | `op`, `router`, `source` | Raw diagnostic payload bytes returned. |
| `looking_glass_rpc_stream_messages_sent_total` | Counter | `op`, `event` | Streaming ConnectRPC frames emitted by event type. |

### Output Parsers & Target Validation

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_parse_total` | Counter | `router_type`, `op`, `parser_kind`, `status` | Output parser executions (`native_json`, `textfsm`, `builtin`, etc.). |
| `looking_glass_parse_duration_seconds` | Histogram | `router_type`, `op`, `parser_kind` | Output parser execution duration. |
| `looking_glass_parse_input_bytes_total` | Counter | `router_type`, `op`, `parser_kind` | Raw router output bytes fed into parsers. |
| `looking_glass_dns_lookups_total` | Counter | `result` | Server-side DNS target resolution outcomes. |
| `looking_glass_dns_lookup_duration_seconds` | Histogram | — | Server-side DNS resolution duration. |
| `looking_glass_target_validation_rejected_total` | Counter | `reason` | Diagnostic target inputs rejected by validation. |

### Router Fleet & Health Checks

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_router_info` | Gauge | `router`, `type`, `location`, `transport`, `has_ssh`, `host_key_mode` | Scrape-time metadata per configured router. |
| `looking_glass_router_health_up` | Gauge | `router`, `type`, `location` | Current health indicator (`1` = healthy, `0` = unhealthy). |
| `looking_glass_router_health_last_check_timestamp_seconds` | Gauge | `router` | Unix timestamp of latest health evaluation (`0` if unchecked). |
| `looking_glass_health_probes_total` | Counter | `router`, `source`, `method`, `result` | Individual health evaluations (`local` vs `redis`). |
| `looking_glass_health_probe_duration_seconds` | Histogram | `router` | Local probe latency per router. |
| `looking_glass_health_transitions_total` | Counter | `router`, `to` | Health state flips (`healthy`, `unhealthy`). |
| `looking_glass_health_sweep_duration_seconds` | Histogram | — | Full fleet sweep duration. |
| `looking_glass_health_coordination_total` | Counter | `op`, `result` | Redis health lease/lock/state operations. |

### SSH Pools, Auth & NETCONF Transport

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_ssh_pool_max_size` | Gauge | `router` | Configured SSH connection pool capacity per router. |
| `looking_glass_ssh_pool_connections` | Gauge | `router`, `state` | Live SSH pool occupancy (`in_use`, `idle`). |
| `looking_glass_ssh_pool_checkouts_total` | Counter | `router`, `result` | SSH pool checkout attempts. |
| `looking_glass_ssh_pool_recycles_total` | Counter | `router`, `result` | SSH connection return/discard actions. |
| `looking_glass_ssh_keepalives_total` | Counter | `router`, `stage`, `result` | SSH keepalive probes. |
| `looking_glass_ssh_dials_total` | Counter | `router`, `mode`, `result` | SSH TCP/handshake dial attempts. |
| `looking_glass_ssh_dial_duration_seconds` | Histogram | `router` | SSH dial + handshake latency. |
| `looking_glass_ssh_auth_errors_total` | Counter | `router`, `reason` | SSH key/certificate/host-key configuration errors. |
| `looking_glass_ssh_cert_valid_before_timestamp_seconds` | Gauge | `router` | Finite OpenSSH user certificate expiration Unix timestamp. |
| `looking_glass_ssh_cert_validity_warnings_total` | Counter | `router`, `reason` | OpenSSH certificate expiry/clock warnings. |
| `looking_glass_ssh_commands_total` | Counter | `router`, `mode`, `result` | SSH commands executed (`buffered`, `stream`). |
| `looking_glass_ssh_command_duration_seconds` | Histogram | `router`, `mode` | SSH command latency. |
| `looking_glass_ssh_output_bytes_total` | Counter | `router`, `mode` | SSH stdout bytes read. |
| `looking_glass_stream_watchdog_timeouts_total` | Counter | `router`, `transport`, `reason` | Streaming idle/max/downstream-stall watchdog timeouts. |
| `looking_glass_netconf_sessions_total` | Counter | `router`, `result` | NETCONF subsystem + hello establishment outcomes. |
| `looking_glass_netconf_session_setup_duration_seconds` | Histogram | `router` | NETCONF session setup duration. |
| `looking_glass_netconf_rpcs_total` | Counter | `router`, `mode`, `result` | NETCONF RPC command executions. |
| `looking_glass_netconf_rpc_duration_seconds` | Histogram | `router`, `mode` | NETCONF RPC execution duration. |
| `looking_glass_netconf_output_bytes_total` | Counter | `router`, `mode` | NETCONF RPC reply payload bytes decoded. |

### Redis & RPC Response Cache

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_rpc_cache_requests_total` | Counter | `op`, `result` | RPC response cache lookups (`hit`, `miss`, `error`, etc.). |
| `looking_glass_rpc_cache_writes_total` | Counter | `op`, `result` | RPC response cache write attempts. |
| `looking_glass_rpc_cache_stream_overflow_total` | Counter | `op` | Streaming responses skipped due to cache size limits. |
| `looking_glass_rpc_cache_entry_bytes` | Histogram | `op` | Serialized cache entry sizes in bytes. |
| `looking_glass_rpc_cache_ttl_seconds` | Gauge | — | Configured RPC response cache TTL. |
| `looking_glass_redis_commands_total` | Counter | `cmd`, `result` | Executed Redis commands and pipelines (`ok`, `nil`, `error`). |
| `looking_glass_redis_command_duration_seconds` | Histogram | `cmd` | Redis command/pipeline latency. |
| `looking_glass_redis_pool_hits_total` | Counter | — | Scrape-time `go-redis` pool hits. |
| `looking_glass_redis_pool_misses_total` | Counter | — | Scrape-time `go-redis` pool misses. |
| `looking_glass_redis_pool_timeouts_total` | Counter | — | Scrape-time `go-redis` pool wait timeouts. |
| `looking_glass_redis_pool_connections` | Gauge | `state` | `go-redis` pool connection counts (`total`, `idle`, `stale`). |

### BMP Collector

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_bmp_connections_active` | Gauge | — | Current open BMP TCP feeds. |
| `looking_glass_bmp_connections_max` | Gauge | — | Configured concurrent BMP connection cap. |
| `looking_glass_bmp_connections_total` | Counter | `result` | Accepted/rejected BMP connections. |
| `looking_glass_bmp_session_up` | Gauge | `router`, `matched` | Active BMP session indicator per router. |
| `looking_glass_bmp_session_connected_timestamp_seconds` | Gauge | `router` | Connection Unix timestamp per router. |
| `looking_glass_bmp_session_peers_established` | Gauge | `router` | Established BGP peers per active BMP session. |
| `looking_glass_bmp_session_queue_length` | Gauge | `router` | Buffered BMP writer events per session. |
| `looking_glass_bmp_session_queue_capacity` | Gauge | — | Per-session BMP writer queue capacity. |
| `looking_glass_bmp_session_replacements_total` | Counter | `router` | Active sessions replaced by a reconnect. |
| `looking_glass_bmp_session_disconnects_total` | Counter | `router`, `reason` | BMP session disconnects by reason. |
| `looking_glass_bmp_messages_total` | Counter | `router`, `type` | Decoded RFC 7854 BMP messages. |
| `looking_glass_bmp_bytes_received_total` | Counter | `router` | Raw BMP frame bytes received. |
| `looking_glass_bmp_decode_errors_total` | Counter | `router`, `stage` | BMP/BGP decode errors by parser stage. |
| `looking_glass_bmp_route_mutations_total` | Counter | `router`, `table`, `action`, `policy` | Processed BMP RIB route announce/withdraw events. |
| `looking_glass_bmp_eor_total` | Counter | `router` | End-of-RIB markers observed. |
| `looking_glass_bmp_peer_events_total` | Counter | `router`, `event` | Peer Up/Down lifecycle transitions. |
| `looking_glass_bmp_rib_prefixes` | Gauge | `router`, `type` | In-memory prefix counts (`received`, `accepted`, `sent`, `locrib`). |
| `looking_glass_bmp_peer_up` | Gauge | `router`, `peer_ip`, `peer_asn` | Per-peer up state (only when `metrics.per_peer_bmp: true`). |
| `looking_glass_bmp_peer_prefixes` | Gauge | `router`, `peer_ip`, `peer_asn`, `type` | Per-peer prefix counts (only when `metrics.per_peer_bmp: true`). |
| `looking_glass_bmp_flush_batches_total` | Counter | `router`, `result` | Redis RIB flush batches. |
| `looking_glass_bmp_flush_batch_size` | Histogram | `router` | Mutations coalesced per flush batch. |
| `looking_glass_bmp_flush_duration_seconds` | Histogram | `router` | Redis flush batch write latency. |
| `looking_glass_bmp_heartbeats_total` | Counter | `router`, `result` | Session heartbeat refreshes in Redis. |
| `looking_glass_bmp_reconciliations_total` | Counter | `router`, `trigger`, `result` | Stale-peer reconciliations. |
| `looking_glass_bmp_stale_peers_removed_total` | Counter | `router` | Stale peers purged during reconciliation. |
| `looking_glass_bmp_queries_total` | Counter | `op`, `strategy`, `result` | Redis BMP route/peer lookups. |
| `looking_glass_bmp_query_duration_seconds` | Histogram | `op` | Redis BMP query latency. |

### BGP Communities

| Metric | Type | Labels | Description |
| :--- | :--- | :--- | :--- |
| `looking_glass_communities_documents_loaded` | Gauge | `source` | Loaded definition documents (`local`, `iana`). |
| `looking_glass_communities_rules_loaded` | Gauge | `source` | Compiled community rules (`local`, `iana`). |
| `looking_glass_communities_cdr_index_asns` | Gauge | — | ASNs indexed in RPKI CDR. |
| `looking_glass_communities_cdr_index_urls` | Gauge | — | Total CDR definition URLs indexed. |
| `looking_glass_communities_external_cache_entries` | Gauge | `state` | In-memory external community cache entries (`positive`, `negative`, `expired`). |
| `looking_glass_communities_external_fetches_in_flight` | Gauge | — | Current concurrent external ASN community fetches. |
| `looking_glass_communities_decodes_total` | Counter | `result` | Community decode outcomes. |
| `looking_glass_communities_cache_lookups_total` | Counter | `layer`, `result` | Cache lookups across memory/Redis layers. |
| `looking_glass_communities_cache_evictions_total` | Counter | `reason` | External cache evictions. |
| `looking_glass_communities_external_fetches_total` | Counter | `source`, `result` | Remote community definition fetches. |
| `looking_glass_communities_external_fetch_duration_seconds` | Histogram | `source` | Remote community fetch latency. |
| `looking_glass_communities_ssrf_blocked_total` | Counter | `reason` | Remote fetches blocked by SSRF/DNS validation. |
| `looking_glass_communities_resolver_lookups_total` | Counter | `backend`, `result` | ASN-to-website lookups (`peeringdb`, `rdap`). |
| `looking_glass_communities_reloads_total` | Counter | `source`, `result` | Community catalog reloads. |
| `looking_glass_communities_reload_errors_total` | Counter | `source`, `stage` | Reload failures by stage. |
| `looking_glass_communities_publish_requests_total` | Counter | `code` | HTTP responses served from `/.well-known/bgp-communities.json`. |
