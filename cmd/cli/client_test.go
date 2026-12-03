package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	"go.f0o.dev/version-intercept/router"
	routerconnect "go.f0o.dev/version-intercept/router/connect"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type mockCLIService struct {
	lookingglassconnect.UnimplementedLookingGlassServiceHandler
	mu          sync.Mutex
	calls       []string
	apiVersions []string
	streamModes []pb.StreamMode
}

func (m *mockCLIService) record(ctx context.Context, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, name)
	if v, ok := router.NegotiatedVersion(ctx); ok {
		m.apiVersions = append(m.apiVersions, v.String())
	}
}

func (m *mockCLIService) recordMode(mode pb.StreamMode) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.streamModes = append(m.streamModes, mode)
}

func (m *mockCLIService) GetInfo(ctx context.Context, _ *emptypb.Empty) (*pb.GetInfoResponse, error) {
	m.record(ctx, "GetInfo")
	return &pb.GetInfoResponse{Hostname: "lg-test", Version: "v1.0.0"}, nil
}

func (m *mockCLIService) Ping(ctx context.Context, _ *pb.PingRequest) (*pb.PingResponse, error) {
	m.record(ctx, "Ping")
	return &pb.PingResponse{
		Result:      []byte("unary-ping\n"),
		Timestamp:   timestamppb.Now(),
		ParseStatus: pb.ParseStatus_PARSE_STATUS_DISABLED,
	}, nil
}

func (m *mockCLIService) PingStream(ctx context.Context, req *pb.PingStreamRequest, stream lookingglassconnect.LookingGlassServicePingStreamServerStream) error {
	m.record(ctx, "PingStream")
	m.recordMode(req.GetMode())
	if err := stream.Send(&pb.PingStreamResponse{
		Event: &pb.PingStreamResponse_Chunk{Chunk: []byte("chunk1\n")},
	}); err != nil {
		return err
	}
	if err := stream.Send(&pb.PingStreamResponse{
		Event: &pb.PingStreamResponse_Chunk{Chunk: []byte("chunk2\n")},
	}); err != nil {
		return err
	}
	return stream.Send(&pb.PingStreamResponse{
		Event: &pb.PingStreamResponse_Complete{
			Complete: &pb.PingStreamComplete{
				Timestamp:   timestamppb.Now(),
				Parsed:      &pb.PingStats{Target: req.GetTarget(), PacketsSent: 2, PacketsReceived: 2},
				ParserKind:  pb.ParserKind_PARSER_KIND_BUILTIN,
				ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
			},
		},
	})
}

func (m *mockCLIService) TracerouteStream(ctx context.Context, req *pb.TracerouteStreamRequest, stream lookingglassconnect.LookingGlassServiceTracerouteStreamServerStream) error {
	m.record(ctx, "TracerouteStream")
	m.recordMode(req.GetMode())
	for _, h := range []*pb.TracerouteHop{
		{Ttl: 1, Probes: []*pb.TracerouteProbe{{Ip: "10.0.0.1", RttMs: 1.0}}},
		{Ttl: 1, Probes: []*pb.TracerouteProbe{{Ip: "10.0.0.1", RttMs: 1.2}}},
		{Ttl: 2, Probes: []*pb.TracerouteProbe{{Ip: "192.0.2.1", Hostname: "dst.example", RttMs: 2.5}}},
	} {
		if err := stream.Send(&pb.TracerouteStreamResponse{
			Event: &pb.TracerouteStreamResponse_Hop{Hop: h},
		}); err != nil {
			return err
		}
	}
	return stream.Send(&pb.TracerouteStreamResponse{
		Event: &pb.TracerouteStreamResponse_Complete{
			Complete: &pb.TracerouteStreamComplete{
				Timestamp:   timestamppb.Now(),
				ParserKind:  pb.ParserKind_PARSER_KIND_BUILTIN,
				ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
			},
		},
	})
}

func (m *mockCLIService) BGPSummaryStream(ctx context.Context, req *pb.BGPSummaryStreamRequest, stream lookingglassconnect.LookingGlassServiceBGPSummaryStreamServerStream) error {
	m.record(ctx, "BGPSummaryStream")
	m.recordMode(req.GetMode())
	if err := stream.Send(&pb.BGPSummaryStreamResponse{
		Event: &pb.BGPSummaryStreamResponse_Peers{
			Peers: &pb.BGPPeers{Peers: []*pb.BGPPeer{{PeerIp: "192.0.2.1", PeerAsn: 65001, State: "established"}}},
		},
	}); err != nil {
		return err
	}
	return stream.Send(&pb.BGPSummaryStreamResponse{
		Event: &pb.BGPSummaryStreamResponse_Complete{
			Complete: &pb.BGPSummaryStreamComplete{
				Timestamp:   timestamppb.Now(),
				LocalAsn:    203038,
				RouterId:    "1.1.1.1",
				ParserKind:  pb.ParserKind_PARSER_KIND_NATIVE_JSON,
				ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
			},
		},
	})
}

func (m *mockCLIService) BGPRouteStream(ctx context.Context, req *pb.BGPRouteStreamRequest, stream lookingglassconnect.LookingGlassServiceBGPRouteStreamServerStream) error {
	m.record(ctx, "BGPRouteStream")
	m.recordMode(req.GetMode())
	if err := stream.Send(&pb.BGPRouteStreamResponse{
		Event: &pb.BGPRouteStreamResponse_Paths{
			Paths: &pb.BGPPaths{Paths: []*pb.BGPPath{{Best: true, Prefix: req.GetTarget(), Nexthop: "192.0.2.1"}}},
		},
	}); err != nil {
		return err
	}
	return stream.Send(&pb.BGPRouteStreamResponse{
		Event: &pb.BGPRouteStreamResponse_Complete{
			Complete: &pb.StreamComplete{
				Timestamp:   timestamppb.Now(),
				ParserKind:  pb.ParserKind_PARSER_KIND_NATIVE_JSON,
				ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
			},
		},
	})
}

func (m *mockCLIService) BGPPeerRoutes(ctx context.Context, req *pb.BGPPeerRoutesRequest) (*pb.BGPPeerRoutesResponse, error) {
	m.record(ctx, "BGPPeerRoutes")
	return &pb.BGPPeerRoutesResponse{
		Result:      []byte("unary-peer-routes\n"),
		Timestamp:   timestamppb.Now(),
		ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
		Parsed: &pb.BGPPaths{
			Paths: []*pb.BGPPath{{Prefix: "192.0.2.0/24", Nexthop: req.GetPeerIp()}},
		},
	}, nil
}

// TestCLIServiceAutoPinAndStreaming verifies autopin attaches Api-Version: lookingglass 1.1,
// --api-version overrides it, raw streaming writes chunks live, and 1.0 servers fall back to unary.
func TestCLIServiceAutoPinAndStreaming(t *testing.T) {
	svc := &mockCLIService{}
	srv := connect.NewServer(routerconnect.VersioningInterceptor())
	lookingglassconnect.RegisterLookingGlassServiceHandler(srv, svc)
	svcMux := http.NewServeMux()
	connecthttp.Mount(svcMux, srv)

	vr := router.New("lookingglass")
	v10 := router.MustParseVersion("1.0")
	v11 := router.MustParseVersion("1.1")
	vr.Register(v10, router.Range{Min: v10, Max: v10}, svcMux)
	vr.Register(v11, router.Range{Min: v11}, svcMux)

	ts := httptest.NewServer(vr)
	defer ts.Close()

	oldOutput := opts.Output
	oldAPI := opts.APIVersion
	t.Cleanup(func() {
		opts.Output = oldOutput
		opts.APIVersion = oldAPI
	})

	// 1. Default auto-pin hits 1.1 PingStream and writes raw chunks to stdout.
	opts.Output = "raw"
	opts.APIVersion = ""
	cli := newClient(&LookingGlass{Name: "test", URL: ts.URL})
	gotRaw := captureStdout(t, func() {
		if err := execPing(context.Background(), cli, 1, "192.0.2.1"); err != nil {
			t.Fatalf("execPing 1.1 raw: %v", err)
		}
	})
	if gotRaw != "chunk1\nchunk2\n" {
		t.Errorf("got raw stdout %q, want %q", gotRaw, "chunk1\nchunk2\n")
	}

	// 2. Pinning --api-version 1.0 causes PingStream to return CodeUnimplemented and fall back to Ping.
	opts.Output = "raw"
	opts.APIVersion = "1.0"
	cli10 := newClient(&LookingGlass{Name: "test10", URL: ts.URL})
	gotFallback := captureStdout(t, func() {
		if err := execPing(context.Background(), cli10, 1, "192.0.2.1"); err != nil {
			t.Fatalf("execPing 1.0 fallback: %v", err)
		}
	})
	if gotFallback != "unary-ping\n" {
		t.Errorf("got fallback stdout %q, want %q", gotFallback, "unary-ping\n")
	}

	svc.mu.Lock()
	calls := append([]string(nil), svc.calls...)
	versions := append([]string(nil), svc.apiVersions...)
	svc.mu.Unlock()
	if strings.Join(calls, ",") != "PingStream,Ping" {
		t.Errorf("recorded calls = %v, want [PingStream Ping]", calls)
	}
	if strings.Join(versions, ",") != "1.1,1.0" {
		t.Errorf("negotiated versions = %v, want [1.1 1.0]", versions)
	}

	// 3. Verify legacy non-version-intercept server returning CodeUnimplemented on *Stream triggers fallback.
	legacyHandler := connect.NewServer()
	lookingglassconnect.RegisterLookingGlassServiceHandler(legacyHandler, legacyOnlyService{svc: svc})
	legacyMux := http.NewServeMux()
	connecthttp.Mount(legacyMux, legacyHandler)
	legacySrv := httptest.NewServer(legacyMux)
	defer legacySrv.Close()

	opts.Output = "raw"
	opts.APIVersion = ""
	legacyCli := newClient(&LookingGlass{Name: "legacy", URL: legacySrv.URL})
	gotLegacy := captureStdout(t, func() {
		if err := execPing(context.Background(), legacyCli, 1, "192.0.2.1"); err != nil {
			t.Fatalf("execPing legacy fallback: %v", err)
		}
	})
	if gotLegacy != "unary-ping\n" {
		t.Errorf("legacy fallback stdout = %q, want %q", gotLegacy, "unary-ping\n")
	}
}

type legacyOnlyService struct {
	lookingglassconnect.UnimplementedLookingGlassServiceHandler
	svc *mockCLIService
}

func (l legacyOnlyService) Ping(ctx context.Context, req *pb.PingRequest) (*pb.PingResponse, error) {
	return l.svc.Ping(ctx, req)
}

func TestCLIStreamModesAndNDJSONAndLiveTraceroute(t *testing.T) {
	svc := &mockCLIService{}
	srv := connect.NewServer(routerconnect.VersioningInterceptor())
	lookingglassconnect.RegisterLookingGlassServiceHandler(srv, svc)
	svcMux := http.NewServeMux()
	connecthttp.Mount(svcMux, srv)

	vr := router.New("lookingglass")
	v11 := router.MustParseVersion("1.1")
	vr.Register(v11, router.Range{Min: v11}, svcMux)
	ts := httptest.NewServer(vr)
	defer ts.Close()

	oldOutput := opts.Output
	oldAPI := opts.APIVersion
	oldQuiet := opts.Quiet
	oldNoColor := opts.NoColor
	t.Cleanup(func() {
		opts.Output = oldOutput
		opts.APIVersion = oldAPI
		opts.Quiet = oldQuiet
		opts.NoColor = oldNoColor
	})
	opts.APIVersion = ""
	opts.Quiet = true
	opts.NoColor = true
	cli := newClient(&LookingGlass{Name: "test", URL: ts.URL})

	// 1. cliStreamMode mapping across output formats.
	opts.Output = "raw"
	if got := cliStreamMode(); got != pb.StreamMode_STREAM_MODE_RAW_ONLY {
		t.Errorf("raw -> %v, want RAW_ONLY", got)
	}
	for _, fmtOut := range []string{"json", "pretty", "ndjson"} {
		opts.Output = fmtOut
		if got := cliStreamMode(); got != pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED {
			t.Errorf("%s -> %v, want PREFER_STRUCTURED", fmtOut, got)
		}
	}
	opts.Output = "ndjson"

	// 2. ndjson streaming across Ping, Traceroute, BGPSummary, and BGPRoute.
	ndPing := captureStdout(t, func() {
		if err := execPing(context.Background(), cli, 1, "192.0.2.1"); err != nil {
			t.Fatalf("execPing ndjson: %v", err)
		}
	})
	var pingObj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(ndPing)), &pingObj); err != nil {
		t.Fatalf("invalid ping ndjson %q: %v", ndPing, err)
	}

	ndTrace := captureStdout(t, func() {
		if err := execTraceroute(context.Background(), cli, 1, "192.0.2.1"); err != nil {
			t.Fatalf("execTraceroute ndjson: %v", err)
		}
	})
	traceLines := strings.Split(strings.TrimSpace(ndTrace), "\n")
	if len(traceLines) != 2 {
		t.Fatalf("expected 2 merged hop NDJSON lines, got %d: %q", len(traceLines), ndTrace)
	}
	for _, line := range traceLines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("invalid hop ndjson %q: %v", line, err)
		}
	}

	ndSummary := captureStdout(t, func() {
		if err := execBGPSummary(context.Background(), cli, 1); err != nil {
			t.Fatalf("execBGPSummary ndjson: %v", err)
		}
	})
	var peerObj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(ndSummary)), &peerObj); err != nil {
		t.Fatalf("invalid summary ndjson %q: %v", ndSummary, err)
	}

	ndRoute := captureStdout(t, func() {
		err := execBGPPathsStream(
			context.Background(),
			func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPRouteStreamClientStream, error) {
				return cli.BGPRouteStream(c, &pb.BGPRouteStreamRequest{RouterId: 1, Target: "192.0.2.0/24", Mode: cliStreamMode()})
			},
			nil,
		)
		if err != nil {
			t.Fatalf("execBGPPathsStream ndjson: %v", err)
		}
	})
	var pathObj map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(ndRoute)), &pathObj); err != nil {
		t.Fatalf("invalid route ndjson %q: %v", ndRoute, err)
	}

	// 3. Live Traceroute pretty streaming merges consecutive same-TTL probes.
	opts.Output = "pretty"
	prettyTrace := captureStdout(t, func() {
		if err := execTraceroute(context.Background(), cli, 1, "192.0.2.1"); err != nil {
			t.Fatalf("execTraceroute pretty: %v", err)
		}
	})
	lines := strings.Split(strings.TrimSpace(prettyTrace), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected header + 2 hop lines, got %d:\n%s", len(lines), prettyTrace)
	}
	if !strings.Contains(lines[1], "1.0 ms  1.2 ms") || !strings.Contains(lines[2], "dst.example") {
		t.Errorf("unexpected live traceroute pretty output:\n%s", prettyTrace)
	}

	svc.mu.Lock()
	modes := append([]pb.StreamMode(nil), svc.streamModes...)
	svc.mu.Unlock()
	for i, m := range modes {
		if m != pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED {
			t.Errorf("streamModes[%d] = %v, want PREFER_STRUCTURED", i, m)
		}
	}
}

type dummyStream struct {
	closeCalls int
}

func (d *dummyStream) Close() error {
	d.closeCalls++
	return nil
}

func TestStreamWithRetrySlidingIdleTimeout(t *testing.T) {
	oldTimeout := opts.Timeout
	t.Cleanup(func() { opts.Timeout = oldTimeout })

	// 1. 3 frames spaced 40ms apart (120ms total) succeed under 80ms idle timeout.
	opts.Timeout = 80 * time.Millisecond
	err := streamWithRetry(
		context.Background(),
		func(_ context.Context) (*dummyStream, error) { return &dummyStream{}, nil },
		func(_ *dummyStream, touch func()) (bool, error) {
			for range 3 {
				time.Sleep(40 * time.Millisecond)
				touch()
			}
			return true, nil
		},
	)
	if err != nil {
		t.Fatalf("sliding idle timeout failed unexpectedly: %v", err)
	}

	// 2. Stalled stream exceeds 60ms idle timeout and returns idle timeout error.
	opts.Timeout = 60 * time.Millisecond
	var attemptCtx context.Context
	err = streamWithRetry(
		context.Background(),
		func(c context.Context) (*dummyStream, error) {
			attemptCtx = c
			return &dummyStream{}, nil
		},
		func(_ *dummyStream, _ func()) (bool, error) {
			<-attemptCtx.Done()
			return false, attemptCtx.Err()
		},
	)
	if err == nil || !strings.Contains(err.Error(), "stream idle timeout") {
		t.Fatalf("stalled stream err = %v, want stream idle timeout", err)
	}
}

func TestTracerouteRowsECMPAndMPLS(t *testing.T) {
	hop := &pb.TracerouteHop{
		Ttl: 12,
		Probes: []*pb.TracerouteProbe{
			{
				Ip:       "51.10.39.140",
				Hostname: "51.10.39.140",
				RttMs:    5.678,
				MplsLabels: []*pb.MPLSLabel{
					{Label: 23868, Exp: 1, BottomOfStack: true, Ttl: 1},
				},
			},
			{
				Ip:          "51.10.36.40",
				Hostname:    "51.10.36.40",
				RttMs:       4.642,
				Asn:         8075,
				Annotations: []string{"!H"},
			},
			{
				Ip:       "51.10.27.44",
				Hostname: "51.10.27.44",
				RttMs:    106.666,
				MplsLabels: []*pb.MPLSLabel{
					{Label: 23868, Exp: 1, BottomOfStack: true, Ttl: 1},
				},
			},
		},
	}
	rows := formatTracerouteRows(hop)
	if len(rows) != 3 {
		t.Fatalf("expected 3 ECMP branch rows, got %d: %+v", len(rows), rows)
	}
	if rows[0].ttl != "12" || rows[0].host != "51.10.39.140" || rows[0].ip != "51.10.39.140" || rows[0].meta != "<MPLS:L=23868,E=1,S=1,T=1>" || rows[0].rtts != "5.7 ms" {
		t.Errorf("row 0 = %+v", rows[0])
	}
	if rows[1].ttl != "" || rows[1].ip != "51.10.36.40" || rows[1].meta != "[AS 8075]" || rows[1].rtts != "4.6 ms !H" {
		t.Errorf("row 1 = %+v", rows[1])
	}
	if rows[2].ttl != "" || rows[2].ip != "51.10.27.44" || rows[2].meta != "<MPLS:L=23868,E=1,S=1,T=1>" || rows[2].rtts != "106.7 ms" {
		t.Errorf("row 2 = %+v", rows[2])
	}
}

func (m *mockCLIService) GetRouters(ctx context.Context, _ *pb.GetRoutersRequest) (*pb.GetRoutersResponse, error) {
	m.record(ctx, "GetRouters")
	return &pb.GetRoutersResponse{
		Routers: []*pb.Router{
			{Id: 1, Name: "ams-01", Location: "Amsterdam", Health: &pb.RouterHealth{Healthy: true}},
			{Id: 2, Name: "fra-01", Location: "Frankfurt", Health: &pb.RouterHealth{Healthy: true}},
			{Id: 3, Name: "lon-01", Location: "London", Health: &pb.RouterHealth{Healthy: false}},
		},
		NextPage: 0,
	}, nil
}

func TestResolveInstanceArgAndCLIErrorHints(t *testing.T) {
	oldInst := opts.Instance
	t.Cleanup(func() { opts.Instance = oldInst })

	opts.Instance = ""
	inst, rest, err := resolveInstanceArg([]string{"as203038", "1", "8.8.8.8"}, 2)
	if err != nil || inst != "as203038" || len(rest) != 2 || rest[0] != "1" {
		t.Fatalf("positional resolveInstanceArg = (%q, %v, %v)", inst, rest, err)
	}

	if _, _, err := resolveInstanceArg([]string{"1", "8.8.8.8"}, 2); err == nil {
		t.Fatalf("expected missing instance error when opts.Instance is empty")
	}

	opts.Instance = "https://lg.example.net"
	inst, rest, err = resolveInstanceArg([]string{"1", "8.8.8.8"}, 2)
	if err != nil || inst != "https://lg.example.net" || len(rest) != 2 || rest[1] != "8.8.8.8" {
		t.Fatalf("flag resolveInstanceArg = (%q, %v, %v)", inst, rest, err)
	}

	unavail := connect.NewError(connect.CodeUnavailable, "connection refused")
	if got := formatCLIError(unavail); !strings.Contains(got, "verify the instance URL") {
		t.Errorf("CodeUnavailable hint missing: %q", got)
	}
	deadline := connect.NewError(connect.CodeDeadlineExceeded, "timed out")
	if got := formatCLIError(deadline); !strings.Contains(got, "--timeout") {
		t.Errorf("CodeDeadlineExceeded hint missing: %q", got)
	}
}

func TestResolveRoutersSingleCommaAndAll(t *testing.T) {
	svc := &mockCLIService{}
	srv := connect.NewServer()
	lookingglassconnect.RegisterLookingGlassServiceHandler(srv, svc)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, srv)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	cli := newClient(&LookingGlass{Name: "test", URL: ts.URL})

	// Numeric ID fast path
	r1, err := resolveRouters(context.Background(), cli, ts.URL, "1")
	if err != nil || len(r1) != 1 || r1[0].GetId() != 1 {
		t.Fatalf("resolveRouters(1) = %v, %v", r1, err)
	}

	// Comma-separated deduplication preserving order
	rList, err := resolveRouters(context.Background(), cli, ts.URL, "fra-01, 1, fra-01")
	if err != nil || len(rList) != 2 || rList[0].GetName() != "fra-01" || rList[1].GetName() != "ams-01" {
		t.Fatalf("resolveRouters(comma) = %v, %v", rList, err)
	}

	// "all" returns only healthy routers
	rAll, err := resolveRouters(context.Background(), cli, ts.URL, "all")
	if err != nil || len(rAll) != 2 {
		t.Fatalf("resolveRouters(all) = %v, %v (want 2 healthy)", rAll, err)
	}
}

func TestDynamicCompletionFromCache(t *testing.T) {
	tmpCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", tmpCache)

	lgCacheDir := filepath.Join(tmpCache, "looking-glass")
	if err := os.MkdirAll(lgCacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	indexYAML := "index:\n  - asn: \"203038\"\n    name: as203038\n    url: https://lg.example.net\n"
	if err := os.WriteFile(filepath.Join(lgCacheDir, "public_index.yaml"), []byte(indexYAML), 0644); err != nil {
		t.Fatal(err)
	}

	routersJSON, err := json.Marshal([]*pb.Router{
		{Id: 1, Name: "ams-01", Location: "Amsterdam", Health: &pb.RouterHealth{Healthy: true}},
		{Id: 2, Name: "fra-01", Location: "Frankfurt", Health: &pb.RouterHealth{Healthy: false}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte("https://lg.example.net"))
	if err := os.WriteFile(filepath.Join(lgCacheDir, fmt.Sprintf("routers_%x.json", hash)), routersJSON, 0644); err != nil {
		t.Fatal(err)
	}

	instComps, _ := completeInstances(nil, nil, "2030")
	if len(instComps) != 1 || !strings.HasPrefix(instComps[0], "as203038\t") {
		t.Fatalf("completeInstances = %v", instComps)
	}

	rtComps, _ := completeRouters("as203038", "")
	if len(rtComps) != 3 || !strings.HasPrefix(rtComps[0], "all\t") || !strings.Contains(rtComps[1], "ams-01") {
		t.Fatalf("completeRouters = %v", rtComps)
	}
}
