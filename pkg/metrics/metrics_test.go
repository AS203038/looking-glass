package metrics

import (
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// gatherMap collects all current metric family names from reg for quick lookup.
func gatherMap(t *testing.T, reg *Registry) map[string]int {
	t.Helper()
	fams, err := reg.Gatherer().Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	out := make(map[string]int, len(fams))
	for _, mf := range fams {
		out[mf.GetName()] = len(mf.GetMetric())
	}
	return out
}

// TestRegistryOptionsAndDefaults verifies registry construction with and without GoRuntime and global Default swapping.
func TestRegistryOptionsAndDefaults(t *testing.T) {
	regNoGo := New(Options{GoRuntime: false, PerPeerBMP: false, Version: ""})
	if regNoGo.PerPeerBMP() {
		t.Fatalf("PerPeerBMP() = true, want false")
	}
	if regNoGo.Registerer() == nil || regNoGo.Gatherer() == nil {
		t.Fatalf("Registerer/Gatherer must not be nil on non-nil Registry")
	}
	famsNoGo := gatherMap(t, regNoGo)
	if _, ok := famsNoGo["go_goroutines"]; ok {
		t.Fatalf("expected go_goroutines to be absent when GoRuntime=false")
	}
	if _, ok := famsNoGo["looking_glass_build_info"]; !ok {
		t.Fatalf("expected looking_glass_build_info")
	}

	regGo := New(Options{GoRuntime: true, PerPeerBMP: true, Version: "1.2.3+abc"})
	if !regGo.PerPeerBMP() {
		t.Fatalf("PerPeerBMP() = false, want true")
	}
	famsGo := gatherMap(t, regGo)
	if _, ok := famsGo["go_goroutines"]; !ok {
		t.Fatalf("expected go_goroutines when GoRuntime=true")
	}

	// Verify Handler() caches via sync.Once without double-registration panics.
	h1 := regGo.Handler()
	h2 := regGo.Handler()
	if h1 == nil || h2 == nil {
		t.Fatalf("Handler() returned nil")
	}
	rec := httptest.NewRecorder()
	h1.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("Handler GET status = %d, want 200", rec.Code)
	}

	prev := SetDefault(regGo)
	defer SetDefault(prev)
	if Default() != regGo {
		t.Fatalf("Default() did not return installed registry")
	}
	if old := SetDefault(prev); old != regGo {
		t.Fatalf("SetDefault did not return previous registry")
	}
}

// TestNilSafetyAndDisabledDefault verifies that nil receivers and nil Default() safely no-op across all helpers.
func TestNilSafetyAndDisabledDefault(t *testing.T) {
	var nilReg *Registry
	if nilReg.Registerer() != nil || nilReg.Gatherer() != nil || nilReg.PerPeerBMP() {
		t.Fatalf("nil Registry getters must return nil/false")
	}
	rec := httptest.NewRecorder()
	nilReg.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nil Registry Handler status = %d, want 404", rec.Code)
	}
	nilReg.SetRuntimeInfo(4, 0)
	nilReg.SetFeatureEnabled("grpc", true)
	nilReg.SetRoutersConfigured(2)
	nilReg.IncRoutersDropped("unknown_type", 1)
	nilReg.SetRouterTemplatesLoaded(1, 2, 3)
	nilReg.ObserveLog("server", slog.LevelInfo)
	nilReg.IncHTTPInFlight("other")
	nilReg.DecHTTPInFlight("other")
	nilReg.RecordHTTPRequest("other", http.MethodGet, 200, time.Millisecond, 10)
	nilReg.RecordHTTPEtagNotModified("other")
	nilReg.RecordRedisCommand("get", "ok", time.Millisecond)

	if err := RegisterRouterCollector(nil, nil); err != nil {
		t.Fatalf("RegisterRouterCollector(nil) err = %v", err)
	}
	if err := RegisterSSHPoolCollector(nil, nil); err != nil {
		t.Fatalf("RegisterSSHPoolCollector(nil) err = %v", err)
	}
	if err := RegisterRedisPoolCollector(nil, nil); err != nil {
		t.Fatalf("RegisterRedisPoolCollector(nil) err = %v", err)
	}
	if err := RegisterBMPCollector(nil, nil); err != nil {
		t.Fatalf("RegisterBMPCollector(nil) err = %v", err)
	}
	if err := RegisterCommunitiesCollector(nil, nil); err != nil {
		t.Fatalf("RegisterCommunitiesCollector(nil) err = %v", err)
	}

	prev := SetDefault(nil)
	defer SetDefault(prev)
	RecordTemplateRenderError("junos", "ping", "err")
	IncRPCInFlight("Ping", false)
	DecRPCInFlight("Ping", false)
	RecordRPCRequest("Ping", false, "ok", "1.1", false, time.Millisecond)
	RecordRPCRouterRequest("ping", "r1", "ssh", "ok", time.Millisecond, 128)
	RecordRPCRouterError("ping", "r1", "exec")
	RecordRPCStreamMode("ping", "STREAM_MODE_UNSPECIFIED")
	RecordRPCStreamFallbackRaw("bgp_route", "r1")
	RecordRPCStreamMessage("ping", "raw")
	RecordParse("junos", "ping", "textfsm", "ok", time.Millisecond, 64)
	RecordDNSLookup("ok", time.Millisecond)
	RecordTargetRejected("invalid_ip")
	RecordSSHPoolCheckout("r1", "hit")
	RecordSSHPoolRecycle("r1", "returned")
	RecordSSHKeepalive("r1", "idle", "ok")
	RecordSSHDial("r1", "pooled", "ok", time.Millisecond)
	RecordSSHAuthError("r1", "key_read")
	SetSSHCertValidBefore("r1", 1700000000)
	RecordSSHCertWarning("r1", "expiring_soon")
	RecordSSHCommand("r1", "buffered", "ok", time.Millisecond, 10)
	RecordStreamWatchdogTimeout("r1", "ssh", "idle")
	RecordNetconfSession("r1", "ok", time.Millisecond)
	RecordNetconfRPC("r1", "buffered", "ok", time.Millisecond, 10)
	RecordHealthProbe("r1", "local", "ssh", "ok", time.Millisecond, true)
	RecordHealthTransition("r1", "healthy")
	RecordHealthSweep(time.Millisecond)
	RecordHealthCoordination("lock", "acquired")
	RecordRPCCacheRequest("ping", "hit", 100)
	RecordRPCCacheWrite("ping", "ok", 100)
	RecordRPCCacheStreamOverflow("bgp_route")
	SetRPCCacheTTL(time.Minute)
	RecordBMPConnection("accepted")
	RecordBMPSessionReplacement("r1")
	RecordBMPSessionDisconnect("r1", "eof")
	RecordBMPMessage("r1", "route_monitoring", 64)
	RecordBMPDecodeError("r1", "header")
	RecordBMPRouteMutations("r1", "adj_rib_in", "announce", "pre_policy", 2)
	RecordBMPEoR("r1")
	RecordBMPPeerEvent("r1", "peer_up")
	RecordBMPFlush("r1", "ok", 4, time.Millisecond)
	RecordBMPHeartbeat("r1", "ok")
	RecordBMPReconciliation("r1", "periodic", "ok")
	RecordBMPStalePeersRemoved("r1", 1)
	RecordBMPQuery("bgp_route", "exact", "hit", time.Millisecond)
	RecordCommunityDecode("hit")
	RecordCommunityCacheLookup("memory", "hit")
	RecordCommunityCacheEviction("lru")
	RecordCommunityExternalFetch("well_known_http", "ok", time.Millisecond, true)
	RecordCommunitySSRFBlocked("private_ip")
	RecordCommunityResolverLookup("peeringdb", "ok")
	RecordCommunityReload("local", "ok")
	RecordCommunityReloadError("local", "parse")
	RecordCommunityPublishRequest(http.StatusOK)
}

// TestNormalizers verifies bounded label normalization across all normalizer functions.
func TestNormalizers(t *testing.T) {
	t.Parallel()
	routeCases := map[string]string{
		"/lookingglass.v0.LookingGlassService/Ping": "rpc",
		"/grpc.health.v1.Health/Check":              "grpc_health",
		"/_app/env.js":                              "env_js",
		"/site.webmanifest":                         "manifest",
		"/.well-known/security.txt":                 "security_txt",
		"/.well-known/bgp-communities.json":         "communities_publish",
		"/":                                         "webui_asset",
		"/_app/immutable/entry/app.js":              "webui_asset",
		"/favicon.ico":                              "webui_asset",
		"/random/unmatched/404":                     "other",
	}
	for in, want := range routeCases {
		if got := NormalizeHTTPRoute(in); got != want {
			t.Errorf("NormalizeHTTPRoute(%q) = %q, want %q", in, got, want)
		}
	}

	methodCases := map[string]string{
		"get":     "GET",
		"POST":    "POST",
		" head ":  "HEAD",
		"options": "OPTIONS",
		"DELETE":  "OTHER",
	}
	for in, want := range methodCases {
		if got := NormalizeHTTPMethod(in); got != want {
			t.Errorf("NormalizeHTTPMethod(%q) = %q, want %q", in, got, want)
		}
	}

	redisCases := map[string]string{
		"GET":      "get",
		" hscan ":  "hscan",
		"pipeline": "pipeline",
		"FLUSHALL": "other",
	}
	for in, want := range redisCases {
		if got := NormalizeRedisCommand(in); got != want {
			t.Errorf("NormalizeRedisCommand(%q) = %q, want %q", in, got, want)
		}
	}

	compCases := map[string]string{
		"server": "server",
		" HTTP ": "http",
		"bmp":    "bmp",
		"bogus":  "other",
	}
	for in, want := range compCases {
		if got := NormalizeLogComponent(in); got != want {
			t.Errorf("NormalizeLogComponent(%q) = %q, want %q", in, got, want)
		}
	}

	verCases := map[string]string{
		"":                 "unspecified",
		"1.0":              "1.0",
		"v=1.1":            "other",
		"lookingglass 1.1": "1.1",
		"2.0":              "other",
	}
	for in, want := range verCases {
		if got := NormalizeAPIVersion(in); got != want {
			t.Errorf("NormalizeAPIVersion(%q) = %q, want %q", in, got, want)
		}
	}

	if got := slogLevelLabel(slog.LevelDebug); got != "debug" {
		t.Errorf("slogLevelLabel(Debug) = %q", got)
	}
	if got := slogLevelLabel(slog.LevelInfo); got != "info" {
		t.Errorf("slogLevelLabel(Info) = %q", got)
	}
	if got := slogLevelLabel(slog.LevelWarn); got != "warn" {
		t.Errorf("slogLevelLabel(Warn) = %q", got)
	}
	if got := slogLevelLabel(slog.LevelError); got != "error" {
		t.Errorf("slogLevelLabel(Error) = %q", got)
	}

	// Verify promSlogLogger nil/non-nil branch.
	promSlogLogger{log: nil}.Println("ignored")
}

// TestRecordersAndCollectors verifies every registry recorder helper and scrape-time collector emits valid samples.
func TestRecordersAndCollectors(t *testing.T) {
	reg := New(Options{GoRuntime: false, PerPeerBMP: true, Version: "2.0.0"})
	prev := SetDefault(reg)
	defer SetDefault(prev)

	reg.SetRuntimeInfo(8, math.MaxInt64)
	reg.SetRuntimeInfo(4, 1<<30)
	reg.SetFeatureEnabled("grpc", true)
	reg.SetFeatureEnabled("bmp", false)
	reg.SetRoutersConfigured(2)
	reg.IncRoutersDropped("unknown_type", 1)
	reg.IncRoutersDropped("empty_hostname", 0)
	reg.SetRouterTemplatesLoaded(10, 1, 2)
	reg.ObserveLog("metrics", slog.LevelWarn)
	reg.IncHTTPInFlight("rpc")
	reg.DecHTTPInFlight("rpc")
	reg.RecordHTTPRequest("rpc", http.MethodPost, 0, 10*time.Millisecond, 256)
	reg.RecordHTTPEtagNotModified("webui_asset")
	reg.RecordRedisCommand("get", "ok", 2*time.Millisecond)

	RecordTemplateRenderError("junos", "ping", "tpl_err")
	IncRPCInFlight("Ping", false)
	RecordRPCRequest("Ping", false, "ok", "1.1", false, 5*time.Millisecond)
	RecordRPCRequest("Ping", true, "internal", "1.0", true, 5*time.Millisecond)
	DecRPCInFlight("Ping", false)
	RecordRPCRouterRequest("ping", "r1", "ssh", "ok", 4*time.Millisecond, 64)
	RecordRPCRouterError("ping", "r1", "exec")
	RecordRPCStreamMode("bgp_route", "STREAM_MODE_RAW")
	RecordRPCStreamFallbackRaw("bgp_route", "r1")
	RecordRPCStreamMessage("ping", "raw")
	RecordParse("junos", "ping", "textfsm", "ok", time.Millisecond, 64)
	RecordDNSLookup("ok", time.Millisecond)
	RecordTargetRejected("invalid_target")
	RecordSSHPoolCheckout("r1", "hit")
	RecordSSHPoolRecycle("r1", "returned")
	RecordSSHKeepalive("r1", "idle", "ok")
	RecordSSHDial("r1", "pooled", "ok", 3*time.Millisecond)
	RecordSSHAuthError("r1", "cert_load")
	SetSSHCertValidBefore("r1", 1700000000)
	RecordSSHCertWarning("r1", "expired")
	RecordSSHCommand("r1", "buffered", "ok", 10*time.Millisecond, 128)
	RecordStreamWatchdogTimeout("r1", "ssh", "idle")
	RecordNetconfSession("r1", "ok", 15*time.Millisecond)
	RecordNetconfRPC("r1", "stream", "ok", 20*time.Millisecond, 512)
	RecordHealthProbe("r1", "local", "ssh", "ok", 8*time.Millisecond, true)
	RecordHealthProbe("r1", "redis", "skip", "healthy", 0, false)
	RecordHealthTransition("r1", "healthy")
	RecordHealthSweep(100 * time.Millisecond)
	RecordHealthCoordination("lock", "acquired")
	RecordRPCCacheRequest("ping", "miss", 0)
	RecordRPCCacheWrite("ping", "ok", 256)
	RecordRPCCacheStreamOverflow("bgp_route")
	SetRPCCacheTTL(time.Minute)
	RecordBMPConnection("accepted")
	RecordBMPSessionReplacement("r1")
	RecordBMPSessionDisconnect("r1", "eof")
	RecordBMPMessage("r1", "route_monitoring", 64)
	RecordBMPDecodeError("r1", "header")
	RecordBMPRouteMutations("r1", "adj_rib_in", "announce", "pre_policy", 3)
	RecordBMPEoR("r1")
	RecordBMPPeerEvent("r1", "peer_up")
	RecordBMPFlush("r1", "ok", 3, 2*time.Millisecond)
	RecordBMPHeartbeat("r1", "ok")
	RecordBMPReconciliation("r1", "periodic", "ok")
	RecordBMPStalePeersRemoved("r1", 2)
	RecordBMPQuery("bgp_route", "exact", "hit", time.Millisecond)
	RecordCommunityDecode("hit")
	RecordCommunityCacheLookup("memory", "hit")
	RecordCommunityCacheEviction("expired")
	RecordCommunityExternalFetch("rpki_cdr", "ok", 10*time.Millisecond, true)
	RecordCommunityExternalFetch("well_known_http", "ssrf_blocked", 0, false)
	RecordCommunitySSRFBlocked("private_ip")
	RecordCommunityResolverLookup("rdap", "not_found")
	RecordCommunityReload("local", "ok")
	RecordCommunityReloadError("local", "read")
	RecordCommunityPublishRequest(http.StatusOK)

	now := time.Now()
	if err := RegisterRouterCollector(reg, func() []RouterSnapshot {
		return []RouterSnapshot{
			{Router: "r1", Type: "junos", Location: "fra", Transport: "ssh", HasSSH: true, HostKeyMode: "host_key", Healthy: true, LastChecked: now},
			{Router: "r1", Type: "junos", Location: "fra", Transport: "ssh", HasSSH: true, HostKeyMode: "host_key", Healthy: false}, // duplicate skipped
			{Router: "r2", Type: "arista", Location: "ams", Transport: "netconf", HasSSH: false, HostKeyMode: "insecure", Healthy: false},
		}
	}); err != nil {
		t.Fatalf("RegisterRouterCollector: %v", err)
	}
	if err := RegisterSSHPoolCollector(reg, func() []SSHPoolSnapshot {
		return []SSHPoolSnapshot{
			{Router: "r1", MaxSize: 5, InUse: 1, Idle: 2},
			{Router: "r1", MaxSize: 5, InUse: 0, Idle: 1}, // aggregated
		}
	}); err != nil {
		t.Fatalf("RegisterSSHPoolCollector: %v", err)
	}
	if err := RegisterRedisPoolCollector(reg, func() RedisPoolSnapshot {
		return RedisPoolSnapshot{Hits: 10, Misses: 2, Timeouts: 1, TotalConns: 3, IdleConns: 2, StaleConns: 0}
	}); err != nil {
		t.Fatalf("RegisterRedisPoolCollector: %v", err)
	}
	if err := RegisterBMPCollector(reg, func() BMPSnapshot {
		return BMPSnapshot{
			ActiveConnections: 2,
			MaxConnections:    256,
			QueueCapacity:     1024,
			Sessions: []BMPSessionSnapshot{
				{Router: "r1", Matched: true, ConnectedAt: 100, PeersEstablished: 1, QueueLen: 2, ReceivedPrefixes: 10, AcceptedPrefixes: 9, SentPrefixes: 5, LocRIBPrefixes: 4},
				{Router: "r1", Matched: true, ConnectedAt: 200, PeersEstablished: 1, QueueLen: 1, ReceivedPrefixes: 3, AcceptedPrefixes: 2, SentPrefixes: 1, LocRIBPrefixes: 1},
			},
			Peers: []BMPPeerSnapshot{
				{Router: "r1", PeerIP: "192.0.2.1", PeerASN: 64512, Up: true, ReceivedPrefixes: 10, AcceptedPrefixes: 9, SentPrefixes: 5},
				{Router: "r1", PeerIP: "192.0.2.1", PeerASN: 64512, Up: true}, // duplicate skipped
				{Router: "r1", PeerIP: "192.0.2.2", PeerASN: 64513, Up: false},
			},
		}
	}); err != nil {
		t.Fatalf("RegisterBMPCollector: %v", err)
	}
	if err := RegisterCommunitiesCollector(reg, func() CommunitiesSnapshot {
		return CommunitiesSnapshot{
			LocalDocuments: 2, LocalRules: 10,
			IANADocuments: 1, IANARules: 5,
			CDRIndexASNs: 3, CDRIndexURLs: 4,
			ExtCachePositive: 2, ExtCacheNegative: 1, ExtCacheExpired: 0,
			ExtFetchesInFlight: 1,
		}
	}); err != nil {
		t.Fatalf("RegisterCommunitiesCollector: %v", err)
	}

	fams := gatherMap(t, reg)
	if fams["looking_glass_router_info"] != 2 {
		t.Fatalf("router_info series count = %d, want 2 (duplicate dropped)", fams["looking_glass_router_info"])
	}
	if fams["looking_glass_ssh_pool_max_size"] != 1 {
		t.Fatalf("ssh_pool_max_size series count = %d, want 1 (aggregated)", fams["looking_glass_ssh_pool_max_size"])
	}
	if fams["looking_glass_bmp_peer_up"] != 2 {
		t.Fatalf("bmp_peer_up series count = %d, want 2 (duplicate peer skipped)", fams["looking_glass_bmp_peer_up"])
	}
}
