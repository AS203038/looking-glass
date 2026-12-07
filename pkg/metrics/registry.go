// Package metrics provides an isolated Prometheus registry, typed subsystem
// instrumentation helpers, and a dedicated HTTP exposition server.
package metrics

import (
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Options configures a [Registry] instance.
type Options struct {
	// GoRuntime toggles Go runtime, process, and build info collectors.
	GoRuntime bool
	// PerPeerBMP toggles per-BGP-peer BMP gauges during scrapes.
	PerPeerBMP bool
	// Version is the server build version reported on looking_glass_build_info.
	Version string
}

var defaultRegistry atomic.Pointer[Registry]

// Default returns the active process-wide [Registry], or nil when metrics are disabled.
func Default() *Registry {
	return defaultRegistry.Load()
}

// SetDefault installs r as the process-wide [Registry] and returns the previous registry.
func SetDefault(r *Registry) *Registry {
	return defaultRegistry.Swap(r)
}

var (
	httpBuckets     = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600}
	rpcBuckets      = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1800}
	parseBuckets    = []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5}
	dnsBuckets      = []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 3}
	dialBuckets     = []float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
	execBuckets     = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1800}
	healthBuckets   = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}
	sweepBuckets    = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	redisBuckets    = []float64{0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 5}
	bmpFlushSizeB   = []float64{1, 4, 16, 64, 128, 256, 512, 1024}
	bmpBuckets      = []float64{0.0005, 0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 5}
	extFetchBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 8}
	cacheBytesB     = prometheus.ExponentialBuckets(256, 4, 9)
)

// Registry owns an isolated Prometheus registry and all Looking Glass metric families.
type Registry struct {
	reg        *prometheus.Registry
	perPeerBMP bool

	handlerOnce sync.Once
	handler     http.Handler

	buildInfo          *prometheus.GaugeVec
	runtimeGOMAXPROCS  prometheus.Gauge
	runtimeGOMEMLIMIT  prometheus.Gauge
	featureEnabled     *prometheus.GaugeVec
	startTimeSeconds   prometheus.Gauge
	routersConfigured  prometheus.Gauge
	routersDropped     *prometheus.CounterVec
	templatesLoaded    *prometheus.GaugeVec
	templateRenderErrs *prometheus.CounterVec

	httpRequestsTotal   *prometheus.CounterVec
	httpInFlight        *prometheus.GaugeVec
	httpRequestDuration *prometheus.HistogramVec
	httpResponseBytes   *prometheus.CounterVec
	httpEtagNotMod      *prometheus.CounterVec

	rpcRequestsTotal   *prometheus.CounterVec
	rpcInFlight        *prometheus.GaugeVec
	rpcDuration        *prometheus.HistogramVec
	rpcAPIVersion      *prometheus.CounterVec
	rpcRouterReqs      *prometheus.CounterVec
	rpcRouterErrs      *prometheus.CounterVec
	rpcRouterDuration  *prometheus.HistogramVec
	rpcStreamMode      *prometheus.CounterVec
	rpcStreamFallback  *prometheus.CounterVec
	rpcResponseBytes   *prometheus.CounterVec
	rpcStreamMsgsSent  *prometheus.CounterVec
	parseTotal         *prometheus.CounterVec
	parseDuration      *prometheus.HistogramVec
	parseInputBytes    *prometheus.CounterVec
	dnsLookups         *prometheus.CounterVec
	dnsLookupDuration  prometheus.Histogram
	targetRejected     *prometheus.CounterVec
	sshPoolCheckouts   *prometheus.CounterVec
	sshPoolRecycles    *prometheus.CounterVec
	sshKeepalives      *prometheus.CounterVec
	sshDials           *prometheus.CounterVec
	sshDialDuration    *prometheus.HistogramVec
	sshAuthErrors      *prometheus.CounterVec
	sshCertValidBefore *prometheus.GaugeVec
	sshCertWarnings    *prometheus.CounterVec
	sshCommands        *prometheus.CounterVec
	sshCommandDuration *prometheus.HistogramVec
	sshOutputBytes     *prometheus.CounterVec
	watchdogTimeouts   *prometheus.CounterVec

	netconfSessions     *prometheus.CounterVec
	netconfSetupDur     *prometheus.HistogramVec
	netconfRPCs         *prometheus.CounterVec
	netconfRPCDuration  *prometheus.HistogramVec
	netconfOutputBytes  *prometheus.CounterVec
	healthProbes        *prometheus.CounterVec
	healthProbeDuration *prometheus.HistogramVec
	healthTransitions   *prometheus.CounterVec
	healthSweepDuration prometheus.Histogram
	healthCoordination  *prometheus.CounterVec

	rpcCacheRequests       *prometheus.CounterVec
	rpcCacheWrites         *prometheus.CounterVec
	rpcCacheStreamOverflow *prometheus.CounterVec
	rpcCacheEntryBytes     *prometheus.HistogramVec
	rpcCacheTTLSeconds     prometheus.Gauge
	redisCommands          *prometheus.CounterVec
	redisCommandDuration   *prometheus.HistogramVec

	bmpConnections         *prometheus.CounterVec
	bmpSessionReplacements *prometheus.CounterVec
	bmpSessionDisconnects  *prometheus.CounterVec
	bmpMessages            *prometheus.CounterVec
	bmpBytesReceived       *prometheus.CounterVec
	bmpDecodeErrors        *prometheus.CounterVec
	bmpRouteMutations      *prometheus.CounterVec
	bmpEoR                 *prometheus.CounterVec
	bmpPeerEvents          *prometheus.CounterVec
	bmpFlushBatches        *prometheus.CounterVec
	bmpFlushBatchSize      *prometheus.HistogramVec
	bmpFlushDuration       *prometheus.HistogramVec
	bmpHeartbeats          *prometheus.CounterVec
	bmpReconciliations     *prometheus.CounterVec
	bmpStalePeersRemoved   *prometheus.CounterVec
	bmpQueries             *prometheus.CounterVec
	bmpQueryDuration       *prometheus.HistogramVec

	commDecodes         *prometheus.CounterVec
	commCacheLookups    *prometheus.CounterVec
	commCacheEvictions  *prometheus.CounterVec
	commExternalFetches *prometheus.CounterVec
	commExternalDur     *prometheus.HistogramVec
	commSSRFBlocked     *prometheus.CounterVec
	commResolverLookups *prometheus.CounterVec
	commReloads         *prometheus.CounterVec
	commReloadErrors    *prometheus.CounterVec
	commPublishRequests *prometheus.CounterVec

	logMessages *prometheus.CounterVec
}

// New constructs and initializes a dedicated Prometheus [Registry] configured by opts.
func New(opts Options) *Registry {
	reg := prometheus.NewRegistry()
	if opts.GoRuntime {
		reg.MustRegister(
			collectors.NewGoCollector(),
			collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
			collectors.NewBuildInfoCollector(),
		)
	}

	r := &Registry{
		reg:        reg,
		perPeerBMP: opts.PerPeerBMP,

		buildInfo: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "looking_glass_build_info",
			Help: "Build metadata for the Looking Glass server process.",
		}, []string{"version", "go_version"}),
		runtimeGOMAXPROCS: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "looking_glass_runtime_gomaxprocs",
			Help: "Configured Go runtime GOMAXPROCS value.",
		}),
		runtimeGOMEMLIMIT: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "looking_glass_runtime_gomemlimit_bytes",
			Help: "Configured Go runtime GOMEMLIMIT in bytes (0 when unlimited).",
		}),
		featureEnabled: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "looking_glass_feature_enabled",
			Help: "Whether each major Looking Glass subsystem is enabled (1) or disabled (0).",
		}, []string{"feature"}),
		startTimeSeconds: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "looking_glass_start_time_seconds",
			Help: "Unix timestamp in seconds when the metrics registry initialized.",
		}),
		routersConfigured: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "looking_glass_routers_configured",
			Help: "Number of active routers registered in the server RouterMap.",
		}),
		routersDropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_routers_dropped_total",
			Help: "Total configured devices skipped at startup by drop reason.",
		}, []string{"reason"}),
		templatesLoaded: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "looking_glass_router_templates_loaded",
			Help: "Number of loaded router YAML templates by source.",
		}, []string{"source"}),
		templateRenderErrs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_template_render_errors_total",
			Help: "Total router command template rendering failures.",
		}, []string{"router_type", "op", "reason"}),

		httpRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_http_requests_total",
			Help: "Total HTTP requests handled by the main listener.",
		}, []string{"route", "method", "code"}),
		httpInFlight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "looking_glass_http_requests_in_flight",
			Help: "Current number of in-flight HTTP requests on the main listener.",
		}, []string{"route"}),
		httpRequestDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_http_request_duration_seconds",
			Help:    "Duration of HTTP requests handled by the main listener.",
			Buckets: httpBuckets,
		}, []string{"route", "method"}),
		httpResponseBytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_http_response_bytes_total",
			Help: "Total HTTP response body bytes written by route.",
		}, []string{"route"}),
		httpEtagNotMod: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_http_etag_not_modified_total",
			Help: "Total HTTP 304 Not Modified responses served by ETag validation.",
		}, []string{"route"}),

		rpcRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_requests_total",
			Help: "Total ConnectRPC requests completed by method, stream mode, and Connect code.",
		}, []string{"method", "stream", "code"}),
		rpcInFlight: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "looking_glass_rpc_requests_in_flight",
			Help: "Current number of in-flight ConnectRPC requests.",
		}, []string{"method", "stream"}),
		rpcDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_rpc_duration_seconds",
			Help:    "Duration of ConnectRPC requests in seconds.",
			Buckets: rpcBuckets,
		}, []string{"method", "stream", "outcome"}),
		rpcAPIVersion: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_api_version_total",
			Help: "Total ConnectRPC requests by negotiated API microversion and deprecation header.",
		}, []string{"method", "version", "deprecated"}),
		rpcRouterReqs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_router_requests_total",
			Help: "Total router-scoped diagnostic RPC executions by op, router, data source, and outcome.",
		}, []string{"op", "router", "source", "outcome"}),
		rpcRouterErrs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_router_errors_total",
			Help: "Total router-scoped diagnostic RPC errors by op, router, and stage.",
		}, []string{"op", "router", "stage"}),
		rpcRouterDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_rpc_router_duration_seconds",
			Help:    "Duration of router-scoped diagnostic RPC executions by op, router, and data source.",
			Buckets: rpcBuckets,
		}, []string{"op", "router", "source"}),
		rpcStreamMode: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_stream_mode_total",
			Help: "Total streaming RPC requests by op and requested StreamMode.",
		}, []string{"op", "mode"}),
		rpcStreamFallback: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_stream_fallback_raw_total",
			Help: "Total STREAM_MODE_PREFER_STRUCTURED streams that fell back to emitting buffered raw chunks.",
		}, []string{"op", "router"}),
		rpcResponseBytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_response_bytes_total",
			Help: "Total raw payload bytes produced by diagnostic RPCs by op, router, and source.",
		}, []string{"op", "router", "source"}),
		rpcStreamMsgsSent: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_stream_messages_sent_total",
			Help: "Total ConnectRPC stream frames sent by op and event type.",
		}, []string{"op", "event"}),

		parseTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_parse_total",
			Help: "Total router output parser runs by router type, op, parser kind, and status.",
		}, []string{"router_type", "op", "parser_kind", "status"}),
		parseDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_parse_duration_seconds",
			Help:    "Duration of router output parsing in seconds.",
			Buckets: parseBuckets,
		}, []string{"router_type", "op", "parser_kind"}),
		parseInputBytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_parse_input_bytes_total",
			Help: "Total raw router output bytes processed by parsers.",
		}, []string{"router_type", "op", "parser_kind"}),

		dnsLookups: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_dns_lookups_total",
			Help: "Total server-side DNS target resolutions by outcome.",
		}, []string{"result"}),
		dnsLookupDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "looking_glass_dns_lookup_duration_seconds",
			Help:    "Duration of server-side DNS target resolutions in seconds.",
			Buckets: dnsBuckets,
		}),
		targetRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_target_validation_rejected_total",
			Help: "Total diagnostic target inputs rejected during validation.",
		}, []string{"reason"}),

		sshPoolCheckouts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_ssh_pool_checkouts_total",
			Help: "Total SSH connection pool checkout attempts by router and result.",
		}, []string{"router", "result"}),
		sshPoolRecycles: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_ssh_pool_recycles_total",
			Help: "Total SSH connection pool recycle actions by router and result.",
		}, []string{"router", "result"}),
		sshKeepalives: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_ssh_keepalives_total",
			Help: "Total SSH keepalive probes by router, stage, and result.",
		}, []string{"router", "stage", "result"}),
		sshDials: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_ssh_dials_total",
			Help: "Total SSH TCP/handshake dial attempts by router, pooling mode, and result.",
		}, []string{"router", "mode", "result"}),
		sshDialDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_ssh_dial_duration_seconds",
			Help:    "Duration of SSH dial and handshake attempts in seconds.",
			Buckets: dialBuckets,
		}, []string{"router"}),
		sshAuthErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_ssh_auth_errors_total",
			Help: "Total local SSH authentication or host-key configuration errors by router and reason.",
		}, []string{"router", "reason"}),
		sshCertValidBefore: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "looking_glass_ssh_cert_valid_before_timestamp_seconds",
			Help: "Unix expiration timestamp of the most recently loaded finite OpenSSH user certificate per router.",
		}, []string{"router"}),
		sshCertWarnings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_ssh_cert_validity_warnings_total",
			Help: "Total OpenSSH user certificate validity warnings emitted by router and reason.",
		}, []string{"router", "reason"}),
		sshCommands: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_ssh_commands_total",
			Help: "Total SSH commands executed by router, mode, and result.",
		}, []string{"router", "mode", "result"}),
		sshCommandDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_ssh_command_duration_seconds",
			Help:    "Duration of SSH command executions in seconds.",
			Buckets: execBuckets,
		}, []string{"router", "mode"}),
		sshOutputBytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_ssh_output_bytes_total",
			Help: "Total stdout bytes received from SSH commands by router and mode.",
		}, []string{"router", "mode"}),
		watchdogTimeouts: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_stream_watchdog_timeouts_total",
			Help: "Total streaming command watchdog timeouts by router, transport, and cause.",
		}, []string{"router", "transport", "reason"}),

		netconfSessions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_netconf_sessions_total",
			Help: "Total NETCONF session establishment attempts by router and result.",
		}, []string{"router", "result"}),
		netconfSetupDur: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_netconf_session_setup_duration_seconds",
			Help:    "Duration of NETCONF subsystem and hello exchange in seconds.",
			Buckets: dialBuckets,
		}, []string{"router"}),
		netconfRPCs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_netconf_rpcs_total",
			Help: "Total NETCONF command RPC executions by router, mode, and result.",
		}, []string{"router", "mode", "result"}),
		netconfRPCDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_netconf_rpc_duration_seconds",
			Help:    "Duration of NETCONF command RPC executions in seconds.",
			Buckets: execBuckets,
		}, []string{"router", "mode"}),
		netconfOutputBytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_netconf_output_bytes_total",
			Help: "Total reply character-data bytes decoded from NETCONF RPCs by router and mode.",
		}, []string{"router", "mode"}),

		healthProbes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_health_probes_total",
			Help: "Total router health probe evaluations by router, source, method, and result.",
		}, []string{"router", "source", "method", "result"}),
		healthProbeDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_health_probe_duration_seconds",
			Help:    "Duration of local/fallback router health probes in seconds.",
			Buckets: healthBuckets,
		}, []string{"router"}),
		healthTransitions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_health_transitions_total",
			Help: "Total router health state transitions by target state.",
		}, []string{"router", "to"}),
		healthSweepDuration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "looking_glass_health_sweep_duration_seconds",
			Help:    "Total duration of each fleet-wide router health sweep.",
			Buckets: sweepBuckets,
		}),
		healthCoordination: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_health_coordination_total",
			Help: "Total Redis health-coordination operations by op and result.",
		}, []string{"op", "result"}),

		rpcCacheRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_cache_requests_total",
			Help: "Total RPC response cache lookups by op and result.",
		}, []string{"op", "result"}),
		rpcCacheWrites: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_cache_writes_total",
			Help: "Total RPC response cache write attempts by op and result.",
		}, []string{"op", "result"}),
		rpcCacheStreamOverflow: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_rpc_cache_stream_overflow_total",
			Help: "Total streaming RPC responses skipped from cache due to size limits.",
		}, []string{"op"}),
		rpcCacheEntryBytes: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_rpc_cache_entry_bytes",
			Help:    "Serialized protobuf byte sizes observed during RPC cache reads and writes.",
			Buckets: cacheBytesB,
		}, []string{"op"}),
		rpcCacheTTLSeconds: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "looking_glass_rpc_cache_ttl_seconds",
			Help: "Configured RPC response cache TTL in seconds.",
		}),
		redisCommands: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_redis_commands_total",
			Help: "Total Redis commands and pipelines executed by command verb and result.",
		}, []string{"cmd", "result"}),
		redisCommandDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_redis_command_duration_seconds",
			Help:    "Duration of Redis commands and pipelines in seconds.",
			Buckets: redisBuckets,
		}, []string{"cmd"}),

		bmpConnections: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_connections_total",
			Help: "Total incoming BMP TCP connections by accept outcome.",
		}, []string{"result"}),
		bmpSessionReplacements: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_session_replacements_total",
			Help: "Total active BMP sessions replaced by a newer router connection.",
		}, []string{"router"}),
		bmpSessionDisconnects: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_session_disconnects_total",
			Help: "Total BMP session terminations by router and disconnect reason.",
		}, []string{"router", "reason"}),
		bmpMessages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_messages_total",
			Help: "Total decoded BMP messages by router and RFC 7854 message type.",
		}, []string{"router", "type"}),
		bmpBytesReceived: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_bytes_received_total",
			Help: "Total BMP frame bytes received by router.",
		}, []string{"router"}),
		bmpDecodeErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_decode_errors_total",
			Help: "Total BMP/BGP frame decode errors by router and parser stage.",
		}, []string{"router", "stage"}),
		bmpRouteMutations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_route_mutations_total",
			Help: "Total BMP route mutations processed by router, RIB table, action, and policy.",
		}, []string{"router", "table", "action", "policy"}),
		bmpEoR: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_eor_total",
			Help: "Total BGP End-of-RIB markers observed in BMP feeds per router.",
		}, []string{"router"}),
		bmpPeerEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_peer_events_total",
			Help: "Total BMP BGP peer lifecycle transitions by router and event.",
		}, []string{"router", "event"}),
		bmpFlushBatches: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_flush_batches_total",
			Help: "Total BMP Redis RIB flush batches by router and outcome.",
		}, []string{"router", "result"}),
		bmpFlushBatchSize: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_bmp_flush_batch_size",
			Help:    "Number of route mutations coalesced per BMP Redis flush batch.",
			Buckets: bmpFlushSizeB,
		}, []string{"router"}),
		bmpFlushDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_bmp_flush_duration_seconds",
			Help:    "Duration of BMP Redis RIB batch flush writes in seconds.",
			Buckets: bmpBuckets,
		}, []string{"router"}),
		bmpHeartbeats: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_heartbeats_total",
			Help: "Total BMP session Redis heartbeat refreshes by router and result.",
		}, []string{"router", "result"}),
		bmpReconciliations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_reconciliations_total",
			Help: "Total BMP stale-peer reconciliations by router, trigger, and result.",
		}, []string{"router", "trigger", "result"}),
		bmpStalePeersRemoved: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_stale_peers_removed_total",
			Help: "Total stale BMP peers purged during reconciliation.",
		}, []string{"router"}),
		bmpQueries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_bmp_queries_total",
			Help: "Total BMP datastore queries executed by op, lookup strategy, and result.",
		}, []string{"op", "strategy", "result"}),
		bmpQueryDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_bmp_query_duration_seconds",
			Help:    "Duration of BMP datastore queries in seconds.",
			Buckets: bmpBuckets,
		}, []string{"op"}),

		commDecodes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_decodes_total",
			Help: "Total BGP community decode lookups by resolution result.",
		}, []string{"result"}),
		commCacheLookups: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_cache_lookups_total",
			Help: "Total external community cache lookups by cache layer and result.",
		}, []string{"layer", "result"}),
		commCacheEvictions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_cache_evictions_total",
			Help: "Total in-memory external community cache evictions by reason.",
		}, []string{"reason"}),
		commExternalFetches: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_external_fetches_total",
			Help: "Total external community definition fetches by source and result.",
		}, []string{"source", "result"}),
		commExternalDur: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "looking_glass_communities_external_fetch_duration_seconds",
			Help:    "Duration of external community definition fetches in seconds.",
			Buckets: extFetchBuckets,
		}, []string{"source"}),
		commSSRFBlocked: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_ssrf_blocked_total",
			Help: "Total remote community fetches blocked by SSRF or validation guards.",
		}, []string{"reason"}),
		commResolverLookups: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_resolver_lookups_total",
			Help: "Total ASN-to-website discovery lookups by backend and result.",
		}, []string{"backend", "result"}),
		commReloads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_reloads_total",
			Help: "Total community definition reloads by source and result.",
		}, []string{"source", "result"}),
		commReloadErrors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_reload_errors_total",
			Help: "Total community definition reload errors by source and stage.",
		}, []string{"source", "stage"}),
		commPublishRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_communities_publish_requests_total",
			Help: "Total HTTP requests to /.well-known/bgp-communities.json by status code.",
		}, []string{"code"}),

		logMessages: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "looking_glass_log_messages_total",
			Help: "Total structured slog records emitted after level filtering by component and level.",
		}, []string{"component", "level"}),
	}

	reg.MustRegister(r.collectors()...)

	ver := strings.Split(strings.TrimSpace(opts.Version), "+")[0]
	if ver == "" {
		ver = "unknown"
	}
	r.buildInfo.WithLabelValues(ver, runtime.Version()).Set(1)
	r.startTimeSeconds.Set(float64(time.Now().UnixNano()) / 1e9)
	return r
}

func (r *Registry) collectors() []prometheus.Collector {
	return []prometheus.Collector{
		r.buildInfo,
		r.runtimeGOMAXPROCS,
		r.runtimeGOMEMLIMIT,
		r.featureEnabled,
		r.startTimeSeconds,
		r.routersConfigured,
		r.routersDropped,
		r.templatesLoaded,
		r.templateRenderErrs,
		r.httpRequestsTotal,
		r.httpInFlight,
		r.httpRequestDuration,
		r.httpResponseBytes,
		r.httpEtagNotMod,
		r.rpcRequestsTotal,
		r.rpcInFlight,
		r.rpcDuration,
		r.rpcAPIVersion,
		r.rpcRouterReqs,
		r.rpcRouterErrs,
		r.rpcRouterDuration,
		r.rpcStreamMode,
		r.rpcStreamFallback,
		r.rpcResponseBytes,
		r.rpcStreamMsgsSent,
		r.parseTotal,
		r.parseDuration,
		r.parseInputBytes,
		r.dnsLookups,
		r.dnsLookupDuration,
		r.targetRejected,
		r.sshPoolCheckouts,
		r.sshPoolRecycles,
		r.sshKeepalives,
		r.sshDials,
		r.sshDialDuration,
		r.sshAuthErrors,
		r.sshCertValidBefore,
		r.sshCertWarnings,
		r.sshCommands,
		r.sshCommandDuration,
		r.sshOutputBytes,
		r.watchdogTimeouts,
		r.netconfSessions,
		r.netconfSetupDur,
		r.netconfRPCs,
		r.netconfRPCDuration,
		r.netconfOutputBytes,
		r.healthProbes,
		r.healthProbeDuration,
		r.healthTransitions,
		r.healthSweepDuration,
		r.healthCoordination,
		r.rpcCacheRequests,
		r.rpcCacheWrites,
		r.rpcCacheStreamOverflow,
		r.rpcCacheEntryBytes,
		r.rpcCacheTTLSeconds,
		r.redisCommands,
		r.redisCommandDuration,
		r.bmpConnections,
		r.bmpSessionReplacements,
		r.bmpSessionDisconnects,
		r.bmpMessages,
		r.bmpBytesReceived,
		r.bmpDecodeErrors,
		r.bmpRouteMutations,
		r.bmpEoR,
		r.bmpPeerEvents,
		r.bmpFlushBatches,
		r.bmpFlushBatchSize,
		r.bmpFlushDuration,
		r.bmpHeartbeats,
		r.bmpReconciliations,
		r.bmpStalePeersRemoved,
		r.bmpQueries,
		r.bmpQueryDuration,
		r.commDecodes,
		r.commCacheLookups,
		r.commCacheEvictions,
		r.commExternalFetches,
		r.commExternalDur,
		r.commSSRFBlocked,
		r.commResolverLookups,
		r.commReloads,
		r.commReloadErrors,
		r.commPublishRequests,
		r.logMessages,
	}
}

// Registerer returns the underlying [prometheus.Registerer] for attaching collectors.
func (r *Registry) Registerer() prometheus.Registerer {
	if r == nil {
		return nil
	}
	return r.reg
}

// Gatherer returns the underlying [prometheus.Gatherer].
func (r *Registry) Gatherer() prometheus.Gatherer {
	if r == nil {
		return nil
	}
	return r.reg
}

// PerPeerBMP reports whether per-BGP-peer BMP gauges are enabled on this registry.
func (r *Registry) PerPeerBMP() bool {
	return r != nil && r.perPeerBMP
}

type promSlogLogger struct {
	log *slog.Logger
}

func (l promSlogLogger) Println(v ...any) {
	if l.log != nil {
		l.log.Error("promhttp error", slog.String("err", fmt.Sprint(v...)))
	}
}

// Handler returns the cached Prometheus HTTP handler instrumented with promhttp self-metrics.
func (r *Registry) Handler() http.Handler {
	if r == nil {
		return http.NotFoundHandler()
	}
	r.handlerOnce.Do(func() {
		h := promhttp.HandlerFor(r.reg, promhttp.HandlerOpts{
			ErrorLog:          promSlogLogger{log: logging.Component("metrics")},
			ErrorHandling:     promhttp.ContinueOnError,
			Registry:          r.reg,
			Timeout:           15 * time.Second,
			EnableOpenMetrics: true,
		})
		r.handler = promhttp.InstrumentMetricHandler(r.reg, h)
	})
	return r.handler
}

// NormalizeHTTPRoute maps an arbitrary URL path to a bounded route label.
func NormalizeHTTPRoute(p string) string {
	switch {
	case strings.HasPrefix(p, "/lookingglass.v0.LookingGlassService/"):
		return "rpc"
	case strings.HasPrefix(p, "/grpc.health.v1.Health/"):
		return "grpc_health"
	case p == "/_app/env.js":
		return "env_js"
	case p == "/site.webmanifest":
		return "manifest"
	case p == "/.well-known/security.txt":
		return "security_txt"
	case p == "/.well-known/bgp-communities.json":
		return "communities_publish"
	case p == "/" || strings.HasPrefix(p, "/_app/"):
		return "webui_asset"
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".png", ".ico", ".svg", ".txt", ".css", ".js", ".woff2", ".json", ".webp":
		return "webui_asset"
	default:
		return "other"
	}
}

// NormalizeHTTPMethod maps an HTTP method to a bounded uppercase method label.
func NormalizeHTTPMethod(method string) string {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet:
		return http.MethodGet
	case http.MethodPost:
		return http.MethodPost
	case http.MethodHead:
		return http.MethodHead
	case http.MethodOptions:
		return http.MethodOptions
	default:
		return "OTHER"
	}
}

// NormalizeRedisCommand maps a Redis command verb to a bounded lowercase allowlist.
func NormalizeRedisCommand(cmd string) string {
	switch strings.ToLower(strings.TrimSpace(cmd)) {
	case "get", "set", "setnx", "del", "expire", "exists",
		"hget", "hset", "hdel", "hmget", "hscan", "hgetall",
		"sadd", "srem", "sscan", "smembers",
		"pipeline", "hello", "client", "ping":
		return strings.ToLower(strings.TrimSpace(cmd))
	default:
		return "other"
	}
}

// NormalizeLogComponent maps an slog component name onto the known subsystem allowlist.
func NormalizeLogComponent(comp string) string {
	switch strings.ToLower(strings.TrimSpace(comp)) {
	case "server", "ssh", "netconf", "http", "httpaccess", "rpccache",
		"rpc", "version", "bmp", "health", "routers", "yaml",
		"tpl", "parse", "communities", "metrics", "stdlog":
		return strings.ToLower(strings.TrimSpace(comp))
	default:
		return "other"
	}
}

// NormalizeAPIVersion maps an Api-Version response header value to a bounded version label.
func NormalizeAPIVersion(header string) string {
	s := strings.TrimSpace(header)
	if s == "" {
		return "unspecified"
	}
	fields := strings.Fields(s)
	ver := fields[len(fields)-1]
	switch ver {
	case "1.0", "1.1":
		return ver
	default:
		return "other"
	}
}

func slogLevelLabel(lvl slog.Level) string {
	switch {
	case lvl < slog.LevelInfo:
		return "debug"
	case lvl < slog.LevelWarn:
		return "info"
	case lvl < slog.LevelError:
		return "warn"
	default:
		return "error"
	}
}

// SetRuntimeInfo sets the Go runtime configuration gauges on r.
func (r *Registry) SetRuntimeInfo(gomaxprocs int, gomemlimit int64) {
	if r == nil {
		return
	}
	r.runtimeGOMAXPROCS.Set(float64(gomaxprocs))
	if gomemlimit <= 0 || gomemlimit == math.MaxInt64 {
		r.runtimeGOMEMLIMIT.Set(0)
	} else {
		r.runtimeGOMEMLIMIT.Set(float64(gomemlimit))
	}
}

// SetFeatureEnabled records whether feature is enabled (1) or disabled (0).
func (r *Registry) SetFeatureEnabled(feature string, enabled bool) {
	if r == nil {
		return
	}
	v := 0.0
	if enabled {
		v = 1.0
	}
	r.featureEnabled.WithLabelValues(feature).Set(v)
}

// SetRoutersConfigured sets the number of active routers in RouterMap.
func (r *Registry) SetRoutersConfigured(n int) {
	if r == nil {
		return
	}
	r.routersConfigured.Set(float64(n))
}

// IncRoutersDropped increments the dropped-router counter for reason by n.
func (r *Registry) IncRoutersDropped(reason string, n int) {
	if r == nil || n <= 0 {
		return
	}
	r.routersDropped.WithLabelValues(reason).Add(float64(n))
}

// SetRouterTemplatesLoaded records loaded template counts by source.
func (r *Registry) SetRouterTemplatesLoaded(builtin, override, custom int) {
	if r == nil {
		return
	}
	r.templatesLoaded.WithLabelValues("builtin").Set(float64(builtin))
	r.templatesLoaded.WithLabelValues("override").Set(float64(override))
	r.templatesLoaded.WithLabelValues("custom").Set(float64(custom))
}

// ObserveLog increments looking_glass_log_messages_total for component and level.
func (r *Registry) ObserveLog(component string, level slog.Level) {
	if r == nil {
		return
	}
	r.logMessages.WithLabelValues(NormalizeLogComponent(component), slogLevelLabel(level)).Inc()
}

// RecordTemplateRenderError increments looking_glass_template_render_errors_total on [Default].
func RecordTemplateRenderError(routerType, op, reason string) {
	if r := Default(); r != nil {
		r.templateRenderErrs.WithLabelValues(routerType, op, reason).Inc()
	}
}

// IncHTTPInFlight increments the in-flight HTTP request gauge for route.
func (r *Registry) IncHTTPInFlight(route string) {
	if r == nil {
		return
	}
	r.httpInFlight.WithLabelValues(route).Inc()
}

// DecHTTPInFlight decrements the in-flight HTTP request gauge for route.
func (r *Registry) DecHTTPInFlight(route string) {
	if r == nil {
		return
	}
	r.httpInFlight.WithLabelValues(route).Dec()
}

// RecordHTTPRequest records a completed HTTP request on the main listener.
func (r *Registry) RecordHTTPRequest(route, method string, code int, dur time.Duration, respBytes int64) {
	if r == nil {
		return
	}
	if code == 0 {
		code = http.StatusOK
	}
	m := NormalizeHTTPMethod(method)
	r.httpRequestsTotal.WithLabelValues(route, m, strconv.Itoa(code)).Inc()
	r.httpRequestDuration.WithLabelValues(route, m).Observe(dur.Seconds())
	if respBytes > 0 {
		r.httpResponseBytes.WithLabelValues(route).Add(float64(respBytes))
	}
}

// RecordHTTPEtagNotModified increments the ETag 304 counter for route.
func (r *Registry) RecordHTTPEtagNotModified(route string) {
	if r == nil {
		return
	}
	r.httpEtagNotMod.WithLabelValues(route).Inc()
}

// IncRPCInFlight increments the in-flight RPC gauge on [Default].
func IncRPCInFlight(method string, stream bool) {
	if r := Default(); r != nil {
		r.rpcInFlight.WithLabelValues(method, strconv.FormatBool(stream)).Inc()
	}
}

// DecRPCInFlight decrements the in-flight RPC gauge on [Default].
func DecRPCInFlight(method string, stream bool) {
	if r := Default(); r != nil {
		r.rpcInFlight.WithLabelValues(method, strconv.FormatBool(stream)).Dec()
	}
}

// RecordRPCRequest records a completed ConnectRPC invocation on [Default].
func RecordRPCRequest(method string, stream bool, code, apiVersion string, deprecated bool, dur time.Duration) {
	if r := Default(); r != nil {
		s := strconv.FormatBool(stream)
		outcome := "ok"
		if code != "ok" {
			outcome = "error"
		}
		r.rpcRequestsTotal.WithLabelValues(method, s, code).Inc()
		r.rpcDuration.WithLabelValues(method, s, outcome).Observe(dur.Seconds())
		r.rpcAPIVersion.WithLabelValues(method, NormalizeAPIVersion(apiVersion), strconv.FormatBool(deprecated)).Inc()
	}
}

// RecordRPCRouterRequest records a router-scoped RPC outcome and duration on [Default].
func RecordRPCRouterRequest(op, router, source, outcome string, dur time.Duration, respBytes int) {
	if r := Default(); r != nil {
		r.rpcRouterReqs.WithLabelValues(op, router, source, outcome).Inc()
		r.rpcRouterDuration.WithLabelValues(op, router, source).Observe(dur.Seconds())
		if respBytes > 0 {
			r.rpcResponseBytes.WithLabelValues(op, router, source).Add(float64(respBytes))
		}
	}
}

// RecordRPCRouterError increments looking_glass_rpc_router_errors_total on [Default].
func RecordRPCRouterError(op, router, stage string) {
	if r := Default(); r != nil {
		r.rpcRouterErrs.WithLabelValues(op, router, stage).Inc()
	}
}

// RecordRPCStreamMode increments looking_glass_rpc_stream_mode_total on [Default].
func RecordRPCStreamMode(op, mode string) {
	if r := Default(); r != nil {
		r.rpcStreamMode.WithLabelValues(op, mode).Inc()
	}
}

// RecordRPCStreamFallbackRaw increments looking_glass_rpc_stream_fallback_raw_total on [Default].
func RecordRPCStreamFallbackRaw(op, router string) {
	if r := Default(); r != nil {
		r.rpcStreamFallback.WithLabelValues(op, router).Inc()
	}
}

// RecordRPCStreamMessage increments looking_glass_rpc_stream_messages_sent_total on [Default].
func RecordRPCStreamMessage(op, event string) {
	if r := Default(); r != nil {
		r.rpcStreamMsgsSent.WithLabelValues(op, event).Inc()
	}
}

// RecordParse records a router output parser run on [Default].
func RecordParse(routerType, op, parserKind, status string, dur time.Duration, inputBytes int) {
	if r := Default(); r != nil {
		r.parseTotal.WithLabelValues(routerType, op, parserKind, status).Inc()
		r.parseDuration.WithLabelValues(routerType, op, parserKind).Observe(dur.Seconds())
		if inputBytes > 0 {
			r.parseInputBytes.WithLabelValues(routerType, op, parserKind).Add(float64(inputBytes))
		}
	}
}

// RecordDNSLookup records a server-side DNS target resolution on [Default].
func RecordDNSLookup(result string, dur time.Duration) {
	if r := Default(); r != nil {
		r.dnsLookups.WithLabelValues(result).Inc()
		r.dnsLookupDuration.Observe(dur.Seconds())
	}
}

// RecordTargetRejected increments looking_glass_target_validation_rejected_total on [Default].
func RecordTargetRejected(reason string) {
	if r := Default(); r != nil {
		r.targetRejected.WithLabelValues(reason).Inc()
	}
}

// RecordSSHPoolCheckout increments looking_glass_ssh_pool_checkouts_total on [Default].
func RecordSSHPoolCheckout(router, result string) {
	if r := Default(); r != nil {
		r.sshPoolCheckouts.WithLabelValues(router, result).Inc()
	}
}

// RecordSSHPoolRecycle increments looking_glass_ssh_pool_recycles_total on [Default].
func RecordSSHPoolRecycle(router, result string) {
	if r := Default(); r != nil {
		r.sshPoolRecycles.WithLabelValues(router, result).Inc()
	}
}

// RecordSSHKeepalive increments looking_glass_ssh_keepalives_total on [Default].
func RecordSSHKeepalive(router, stage, result string) {
	if r := Default(); r != nil {
		r.sshKeepalives.WithLabelValues(router, stage, result).Inc()
	}
}

// RecordSSHDial records an SSH TCP/handshake dial attempt on [Default].
func RecordSSHDial(router, mode, result string, dur time.Duration) {
	if r := Default(); r != nil {
		r.sshDials.WithLabelValues(router, mode, result).Inc()
		r.sshDialDuration.WithLabelValues(router).Observe(dur.Seconds())
	}
}

// RecordSSHAuthError increments looking_glass_ssh_auth_errors_total on [Default].
func RecordSSHAuthError(router, reason string) {
	if r := Default(); r != nil {
		r.sshAuthErrors.WithLabelValues(router, reason).Inc()
	}
}

// SetSSHCertValidBefore updates the OpenSSH user certificate expiration timestamp gauge on [Default].
func SetSSHCertValidBefore(router string, tsUnix int64) {
	if r := Default(); r != nil {
		r.sshCertValidBefore.WithLabelValues(router).Set(float64(tsUnix))
	}
}

// RecordSSHCertWarning increments looking_glass_ssh_cert_validity_warnings_total on [Default].
func RecordSSHCertWarning(router, reason string) {
	if r := Default(); r != nil {
		r.sshCertWarnings.WithLabelValues(router, reason).Inc()
	}
}

// RecordSSHCommand records a completed SSH command execution on [Default].
func RecordSSHCommand(router, mode, result string, dur time.Duration, outputBytes int) {
	if r := Default(); r != nil {
		r.sshCommands.WithLabelValues(router, mode, result).Inc()
		r.sshCommandDuration.WithLabelValues(router, mode).Observe(dur.Seconds())
		if outputBytes > 0 {
			r.sshOutputBytes.WithLabelValues(router, mode).Add(float64(outputBytes))
		}
	}
}

// RecordStreamWatchdogTimeout increments looking_glass_stream_watchdog_timeouts_total on [Default].
func RecordStreamWatchdogTimeout(router, transport, reason string) {
	if r := Default(); r != nil {
		r.watchdogTimeouts.WithLabelValues(router, transport, reason).Inc()
	}
}

// RecordNetconfSession records a NETCONF session setup attempt on [Default].
func RecordNetconfSession(router, result string, dur time.Duration) {
	if r := Default(); r != nil {
		r.netconfSessions.WithLabelValues(router, result).Inc()
		r.netconfSetupDur.WithLabelValues(router).Observe(dur.Seconds())
	}
}

// RecordNetconfRPC records a NETCONF command RPC execution on [Default].
func RecordNetconfRPC(router, mode, result string, dur time.Duration, outputBytes int) {
	if r := Default(); r != nil {
		r.netconfRPCs.WithLabelValues(router, mode, result).Inc()
		r.netconfRPCDuration.WithLabelValues(router, mode).Observe(dur.Seconds())
		if outputBytes > 0 {
			r.netconfOutputBytes.WithLabelValues(router, mode).Add(float64(outputBytes))
		}
	}
}

// RecordHealthProbe records a router health evaluation on [Default].
func RecordHealthProbe(router, source, method, result string, dur time.Duration, observeDuration bool) {
	if r := Default(); r != nil {
		r.healthProbes.WithLabelValues(router, source, method, result).Inc()
		if observeDuration {
			r.healthProbeDuration.WithLabelValues(router).Observe(dur.Seconds())
		}
	}
}

// RecordHealthTransition increments looking_glass_health_transitions_total on [Default].
func RecordHealthTransition(router, to string) {
	if r := Default(); r != nil {
		r.healthTransitions.WithLabelValues(router, to).Inc()
	}
}

// RecordHealthSweep records the duration of a fleet health sweep on [Default].
func RecordHealthSweep(dur time.Duration) {
	if r := Default(); r != nil {
		r.healthSweepDuration.Observe(dur.Seconds())
	}
}

// RecordHealthCoordination increments looking_glass_health_coordination_total on [Default].
func RecordHealthCoordination(op, result string) {
	if r := Default(); r != nil {
		r.healthCoordination.WithLabelValues(op, result).Inc()
	}
}

// RecordRPCCacheRequest records an RPC response cache lookup on [Default].
func RecordRPCCacheRequest(op, result string, entryBytes int) {
	if r := Default(); r != nil {
		r.rpcCacheRequests.WithLabelValues(op, result).Inc()
		if entryBytes > 0 {
			r.rpcCacheEntryBytes.WithLabelValues(op).Observe(float64(entryBytes))
		}
	}
}

// RecordRPCCacheWrite records an RPC response cache write attempt on [Default].
func RecordRPCCacheWrite(op, result string, entryBytes int) {
	if r := Default(); r != nil {
		r.rpcCacheWrites.WithLabelValues(op, result).Inc()
		if entryBytes > 0 {
			r.rpcCacheEntryBytes.WithLabelValues(op).Observe(float64(entryBytes))
		}
	}
}

// RecordRPCCacheStreamOverflow increments looking_glass_rpc_cache_stream_overflow_total on [Default].
func RecordRPCCacheStreamOverflow(op string) {
	if r := Default(); r != nil {
		r.rpcCacheStreamOverflow.WithLabelValues(op).Inc()
	}
}

// SetRPCCacheTTL sets the configured RPC response cache TTL gauge on [Default].
func SetRPCCacheTTL(ttl time.Duration) {
	if r := Default(); r != nil {
		r.rpcCacheTTLSeconds.Set(ttl.Seconds())
	}
}

// RecordRedisCommand records a Redis command or pipeline execution on r.
func (r *Registry) RecordRedisCommand(cmd, result string, dur time.Duration) {
	if r == nil {
		return
	}
	norm := NormalizeRedisCommand(cmd)
	r.redisCommands.WithLabelValues(norm, result).Inc()
	r.redisCommandDuration.WithLabelValues(norm).Observe(dur.Seconds())
}

// RecordBMPConnection increments looking_glass_bmp_connections_total on [Default].
func RecordBMPConnection(result string) {
	if r := Default(); r != nil {
		r.bmpConnections.WithLabelValues(result).Inc()
	}
}

// RecordBMPSessionReplacement increments looking_glass_bmp_session_replacements_total on [Default].
func RecordBMPSessionReplacement(router string) {
	if r := Default(); r != nil {
		r.bmpSessionReplacements.WithLabelValues(router).Inc()
	}
}

// RecordBMPSessionDisconnect increments looking_glass_bmp_session_disconnects_total on [Default].
func RecordBMPSessionDisconnect(router, reason string) {
	if r := Default(); r != nil {
		r.bmpSessionDisconnects.WithLabelValues(router, reason).Inc()
	}
}

// RecordBMPMessage records a received BMP message and frame size on [Default].
func RecordBMPMessage(router, msgType string, frameBytes int) {
	if r := Default(); r != nil {
		r.bmpMessages.WithLabelValues(router, msgType).Inc()
		if frameBytes > 0 {
			r.bmpBytesReceived.WithLabelValues(router).Add(float64(frameBytes))
		}
	}
}

// RecordBMPDecodeError increments looking_glass_bmp_decode_errors_total on [Default].
func RecordBMPDecodeError(router, stage string) {
	if r := Default(); r != nil {
		r.bmpDecodeErrors.WithLabelValues(router, stage).Inc()
	}
}

// RecordBMPRouteMutations adds n to looking_glass_bmp_route_mutations_total on [Default].
func RecordBMPRouteMutations(router, table, action, policy string, n int) {
	if r := Default(); r != nil && n > 0 {
		r.bmpRouteMutations.WithLabelValues(router, table, action, policy).Add(float64(n))
	}
}

// RecordBMPEoR increments looking_glass_bmp_eor_total on [Default].
func RecordBMPEoR(router string) {
	if r := Default(); r != nil {
		r.bmpEoR.WithLabelValues(router).Inc()
	}
}

// RecordBMPPeerEvent increments looking_glass_bmp_peer_events_total on [Default].
func RecordBMPPeerEvent(router, event string) {
	if r := Default(); r != nil {
		r.bmpPeerEvents.WithLabelValues(router, event).Inc()
	}
}

// RecordBMPFlush records a BMP Redis RIB flush batch on [Default].
func RecordBMPFlush(router, result string, batchSize int, dur time.Duration) {
	if r := Default(); r != nil {
		r.bmpFlushBatches.WithLabelValues(router, result).Inc()
		if batchSize > 0 {
			r.bmpFlushBatchSize.WithLabelValues(router).Observe(float64(batchSize))
		}
		r.bmpFlushDuration.WithLabelValues(router).Observe(dur.Seconds())
	}
}

// RecordBMPHeartbeat increments looking_glass_bmp_heartbeats_total on [Default].
func RecordBMPHeartbeat(router, result string) {
	if r := Default(); r != nil {
		r.bmpHeartbeats.WithLabelValues(router, result).Inc()
	}
}

// RecordBMPReconciliation records a BMP stale-peer reconciliation run on [Default].
func RecordBMPReconciliation(router, trigger, result string) {
	if r := Default(); r != nil {
		r.bmpReconciliations.WithLabelValues(router, trigger, result).Inc()
	}
}

// RecordBMPStalePeersRemoved adds n to looking_glass_bmp_stale_peers_removed_total on [Default].
func RecordBMPStalePeersRemoved(router string, n int) {
	if r := Default(); r != nil && n > 0 {
		r.bmpStalePeersRemoved.WithLabelValues(router).Add(float64(n))
	}
}

// RecordBMPQuery records a BMP Redis datastore query on [Default].
func RecordBMPQuery(op, strategy, result string, dur time.Duration) {
	if r := Default(); r != nil {
		r.bmpQueries.WithLabelValues(op, strategy, result).Inc()
		r.bmpQueryDuration.WithLabelValues(op).Observe(dur.Seconds())
	}
}

// RecordCommunityDecode increments looking_glass_communities_decodes_total on [Default].
func RecordCommunityDecode(result string) {
	if r := Default(); r != nil {
		r.commDecodes.WithLabelValues(result).Inc()
	}
}

// RecordCommunityCacheLookup increments looking_glass_communities_cache_lookups_total on [Default].
func RecordCommunityCacheLookup(layer, result string) {
	if r := Default(); r != nil {
		r.commCacheLookups.WithLabelValues(layer, result).Inc()
	}
}

// RecordCommunityCacheEviction increments looking_glass_communities_cache_evictions_total on [Default].
func RecordCommunityCacheEviction(reason string) {
	if r := Default(); r != nil {
		r.commCacheEvictions.WithLabelValues(reason).Inc()
	}
}

// RecordCommunityExternalFetch records an external community definition fetch on [Default].
func RecordCommunityExternalFetch(source, result string, dur time.Duration, observeDuration bool) {
	if r := Default(); r != nil {
		r.commExternalFetches.WithLabelValues(source, result).Inc()
		if observeDuration {
			r.commExternalDur.WithLabelValues(source).Observe(dur.Seconds())
		}
	}
}

// RecordCommunitySSRFBlocked increments looking_glass_communities_ssrf_blocked_total on [Default].
func RecordCommunitySSRFBlocked(reason string) {
	if r := Default(); r != nil {
		r.commSSRFBlocked.WithLabelValues(reason).Inc()
	}
}

// RecordCommunityResolverLookup increments looking_glass_communities_resolver_lookups_total on [Default].
func RecordCommunityResolverLookup(backend, result string) {
	if r := Default(); r != nil {
		r.commResolverLookups.WithLabelValues(backend, result).Inc()
	}
}

// RecordCommunityReload increments looking_glass_communities_reloads_total on [Default].
func RecordCommunityReload(source, result string) {
	if r := Default(); r != nil {
		r.commReloads.WithLabelValues(source, result).Inc()
	}
}

// RecordCommunityReloadError increments looking_glass_communities_reload_errors_total on [Default].
func RecordCommunityReloadError(source, stage string) {
	if r := Default(); r != nil {
		r.commReloadErrors.WithLabelValues(source, stage).Inc()
	}
}

// RecordCommunityPublishRequest increments looking_glass_communities_publish_requests_total on [Default].
func RecordCommunityPublishRequest(code int) {
	if r := Default(); r != nil {
		r.commPublishRequests.WithLabelValues(strconv.Itoa(code)).Inc()
	}
}
