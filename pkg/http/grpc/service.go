package grpc

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"math"
	"os"
	"strconv"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/AS203038/looking-glass/pkg/bmp"
	"github.com/AS203038/looking-glass/pkg/errs"
	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/AS203038/looking-glass/pkg/routers/parse"
	"github.com/AS203038/looking-glass/pkg/utils"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	"google.golang.org/protobuf/proto"
	emptypb "google.golang.org/protobuf/types/known/emptypb"
	timestamppb "google.golang.org/protobuf/types/known/timestamppb"
)

// rpcLog is the component-tagged logger used by every RPC handler.
var rpcLog = logging.Component("rpc")

// rpcLogTag builds the slog attributes describing one RPC invocation.
func rpcLogTag(op string, routerID int64, ri *utils.RouterInstance) []slog.Attr {
	attrs := []slog.Attr{
		slog.String("op", op),
		slog.Int64("router_id", routerID),
	}
	if ri != nil && ri.Config != nil {
		attrs = append(attrs,
			slog.String("router", ri.Config.Name),
			slog.String("type", ri.Config.Type))
	}
	return attrs
}

func routerTransport(ri *utils.RouterInstance) string {
	if ri != nil {
		if nr, ok := ri.Router.(utils.NetconfRouter); ok && nr.Netconf() != nil {
			return "netconf"
		}
	}
	return "ssh"
}

func routerTypeName(ri *utils.RouterInstance) string {
	if ri != nil && ri.Config != nil && ri.Config.Type != "" {
		return ri.Config.Type
	}
	return "unknown"
}

func streamModeLabel(mode pb.StreamMode) string {
	switch mode {
	case pb.StreamMode_STREAM_MODE_RAW_ONLY:
		return "raw_only"
	case pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED:
		return "prefer_structured"
	default:
		return "unspecified"
	}
}

func streamRPCOp(op parse.Op) string {
	switch op {
	case parse.OpPing:
		return "PingStream"
	case parse.OpTraceroute:
		return "TracerouteStream"
	case parse.OpBGPSummary:
		return "BGPSummaryStream"
	case parse.OpBGPRoute:
		return "BGPRouteStream"
	case parse.OpBGPCommunity:
		return "BGPCommunityStream"
	case parse.OpBGPLargeCommunity:
		return "BGPLargeCommunityStream"
	case parse.OpBGPASPath:
		return "BGPASPathStream"
	default:
		return "BGPPeerRoutesStream"
	}
}

func tagOpRouter(tag []slog.Attr) (op, router string) {
	router = "<unknown>"
	for _, a := range tag {
		switch a.Key {
		case "op":
			op = a.Value.String()
		case "router":
			if s := a.Value.String(); s != "" {
				router = s
			}
		}
	}
	return op, router
}

// logRPCError emits one structured WARN event describing a failed RPC.
func logRPCError(tag []slog.Attr, stage string, err error) {
	logRPCErrorSource(tag, "none", stage, time.Time{}, err)
}

func logRPCErrorSource(tag []slog.Attr, source, stage string, start time.Time, err error) {
	op, router := tagOpRouter(tag)
	var dur time.Duration
	if !start.IsZero() {
		dur = time.Since(start)
	}
	metrics.RecordRPCRouterError(op, router, stage)
	metrics.RecordRPCRouterRequest(op, router, source, "error", dur, 0)
	attrs := make([]slog.Attr, 0, len(tag)+2)
	attrs = append(attrs, tag...)
	attrs = append(attrs, slog.String("stage", stage), slog.Any("err", err))
	rpcLog.LogAttrs(context.Background(), slog.LevelWarn, "rpc failed", attrs...)
}

// logRPCStart emits a DEBUG event at the top of a successful RPC handler.
func logRPCStart(tag []slog.Attr) {
	rpcLog.LogAttrs(context.Background(), slog.LevelDebug, "rpc start", tag...)
}

// logRPCOK emits an INFO event summarising a successful RPC.
func logRPCOK(tag []slog.Attr, source string, start time.Time, raw []byte, pr parse.Result) {
	op, router := tagOpRouter(tag)
	dur := time.Since(start)
	metrics.RecordRPCRouterRequest(op, router, source, "ok", dur, len(raw))
	attrs := make([]slog.Attr, 0, len(tag)+4)
	attrs = append(attrs, tag...)
	attrs = append(attrs,
		slog.Duration("duration", dur),
		slog.Int("result_bytes", len(raw)),
		slog.String("parser_kind", pr.Kind.String()),
		slog.String("parse_status", pr.Status.String()))
	rpcLog.LogAttrs(context.Background(), slog.LevelInfo, "rpc ok", attrs...)
}

// logRPCMetaStart emits a DEBUG event at the top of a metadata RPC
// handler (one with no router context, like GetInfo or GetRouters).
func logRPCMetaStart(op string, extra ...slog.Attr) {
	attrs := make([]slog.Attr, 0, len(extra)+1)
	attrs = append(attrs, slog.String("op", op))
	attrs = append(attrs, extra...)
	rpcLog.LogAttrs(context.Background(), slog.LevelDebug, "rpc start", attrs...)
}

// logRPCMetaOK emits an INFO event summarising a successful metadata
// RPC. Metadata RPCs have no parser kind / status, so those fields are
// deliberately absent here.
func logRPCMetaOK(op string, start time.Time, extra ...slog.Attr) {
	attrs := make([]slog.Attr, 0, len(extra)+2)
	attrs = append(attrs, slog.String("op", op),
		slog.Duration("duration", time.Since(start)))
	attrs = append(attrs, extra...)
	rpcLog.LogAttrs(context.Background(), slog.LevelInfo, "rpc ok", attrs...)
}

// lookupParser returns the configured non-raw parser and config for op.
func lookupParser(ri *utils.RouterInstance, op parse.Op) (parse.Parser, parse.Config, bool) {
	type parserAware interface {
		Parser(op string) (parse.Parser, parse.Config)
	}
	pa, ok := ri.Router.(parserAware)
	if !ok {
		return parse.RawParser{}, parse.Config{}, false
	}
	p, cfg := pa.Parser(string(op))
	if p == nil {
		return parse.RawParser{}, parse.Config{}, false
	}
	if _, isRaw := p.(parse.RawParser); isRaw {
		return p, cfg, false
	}
	return p, cfg, true
}

// runParser invokes the vendor-template-declared parser for op against
// raw; falls back to [parse.Disabled] when the router exposes no parser.
func runParser(ri *utils.RouterInstance, op parse.Op, raw []byte) parse.Result {
	p, cfg, ok := lookupParser(ri, op)
	start := time.Now()
	var res parse.Result
	if !ok {
		res = parse.Disabled()
	} else {
		res = p.Parse(op, raw, cfg)
	}
	metrics.RecordParse(routerTypeName(ri), string(op), res.Kind.String(), res.Status.String(), time.Since(start), len(raw))
	return res
}

// joinSSH concatenates per-command stdout strings into the wire `result` bytes.
func joinSSH(parts []string) []byte {
	if len(parts) == 0 {
		return nil
	}
	total := len(parts) - 1
	for _, p := range parts {
		total += len(p)
	}
	buf := make([]byte, 0, total)
	for i, p := range parts {
		if i > 0 {
			buf = append(buf, '\n')
		}
		buf = append(buf, p...)
	}
	return buf
}

// bmpRoutesToProto converts BMP route records into preallocated protobuf BGPPath messages.
func bmpRoutesToProto(routes []bmp.RouteInfo) []*pb.BGPPath {
	now := time.Now().Unix()
	pbPaths := make([]*pb.BGPPath, 0, len(routes))
	for _, r := range routes {
		var age uint64
		if r.Timestamp > 0 && now > r.Timestamp {
			age = uint64(now - r.Timestamp)
		}
		pbPaths = append(pbPaths, &pb.BGPPath{
			Prefix:           r.Prefix,
			AsPath:           r.ASPath,
			Nexthop:          r.NextHop,
			Origin:           r.Origin,
			Med:              r.MED,
			LocalPref:        r.LocalPref,
			Communities:      r.Communities,
			LargeCommunities: r.LargeCommunities,
			Best:             r.Bestpath,
			PeerAsn:          r.PeerASN,
			PeerIp:           r.PeerIP,
			AgeSeconds:       age,
		})
	}
	return pbPaths
}

func bmpPeersToProto(peers []bmp.PeerInfo) []*pb.BGPPeer {
	pbPeers := make([]*pb.BGPPeer, 0, len(peers))
	for _, p := range peers {
		pbPeers = append(pbPeers, &pb.BGPPeer{
			PeerIp:           p.IP,
			PeerAsn:          p.ASN,
			Description:      p.Description,
			State:            p.State,
			StateDetail:      p.StateDetail,
			UptimeSeconds:    p.UptimeSeconds,
			PrefixesReceived: p.PrefixesReceived,
			PrefixesAccepted: p.PrefixesAccepted,
			PrefixesSent:     p.PrefixesSent,
			AddressFamily:    p.AddressFamily,
		})
	}
	return pbPeers
}

// nowPB returns the current server time as a *timestamppb.Timestamp.
func nowPB() *timestamppb.Timestamp {
	ts := time.Now()
	return &timestamppb.Timestamp{
		Seconds: ts.Unix(),
		Nanos:   int32(ts.Nanosecond()),
	}
}

// markCacheHit labels the in-flight RPC response with an X-Cache: HIT
// header. It is a no-op when ctx carries no server [connect.CallInfo], which
// happens only when a handler is invoked outside a connect.Server.
func markCacheHit(ctx context.Context) {
	if info, ok := connect.CallInfoForServerContext(ctx); ok {
		info.ResponseHeader().Set("X-Cache", "HIT")
	}
}

// LookingGlassService is the ConnectRPC implementation of the
// LookingGlassService protobuf service.
type LookingGlassService struct {
	lookingglassconnect.UnimplementedLookingGlassServiceHandler
	// ctx is the server-lifetime context.
	ctx context.Context
	// rts is the immutable router catalogue populated at startup.
	rts utils.RouterMap
}

var _ lookingglassconnect.LookingGlassServiceHandler = (*LookingGlassService)(nil)

// NewLookingGlassService constructs the [LookingGlassService] handler
// bound to ctx and the supplied router catalogue.
func NewLookingGlassService(ctx context.Context, rts utils.RouterMap) lookingglassconnect.LookingGlassServiceHandler {
	return &LookingGlassService{
		ctx: ctx,
		rts: rts,
	}
}

// GetInfo returns the server's hostname and version string.
func (s *LookingGlassService) GetInfo(ctx context.Context, req *emptypb.Empty) (*pb.GetInfoResponse, error) {
	start := time.Now()
	logRPCMetaStart("GetInfo")
	h, err := os.Hostname()
	if err != nil {
		h = "unknown"
	}
	version := utils.Version()
	logRPCMetaOK("GetInfo", start,
		slog.String("hostname", h),
		slog.String("version", version))
	return &pb.GetInfoResponse{
		Hostname: h,
		Version:  version,
	}, nil
}

// maxRoutersPageSize caps the maximum page size accepted by GetRouters.
// Matches cmd/cli/client.go's pageSize (1024).
const maxRoutersPageSize uint32 = 1024

// GetRouters returns one page of the router catalogue. Defaults: limit=10, page=1.
func (s *LookingGlassService) GetRouters(ctx context.Context, req *pb.GetRoutersRequest) (*pb.GetRoutersResponse, error) {
	tStart := time.Now()
	var ret []*pb.Router
	lim := req.GetLimit()
	page := req.GetPageToken()
	total := uint64(len(s.rts))
	logRPCMetaStart("GetRouters",
		slog.Uint64("limit", uint64(lim)),
		slog.Uint64("page", uint64(page)),
		slog.Uint64("total", total))
	if lim == 0 {
		lim = 10
	}
	if lim > maxRoutersPageSize {
		lim = maxRoutersPageSize
	}
	if page == 0 {
		page = 1
	}
	start := (uint64(page) - 1) * uint64(lim)
	if start >= total {
		logRPCMetaOK("GetRouters", tStart,
			slog.Int("returned", 0),
			slog.Uint64("total", total),
			slog.Uint64("next_page", 0))
		return &pb.GetRoutersResponse{}, nil
	}
	end := start + uint64(lim)
	if end > total {
		end = total
	}
	ret = make([]*pb.Router, 0, int(end-start))
	for k, v := range s.rts[start:end] {
		healthy, checked := v.HealthCheck.Snapshot()
		ret = append(ret, &pb.Router{
			Name:     v.Config.Name,
			Location: v.Config.Location,
			Id:       int64(start) + int64(k) + 1,
			Health: &pb.RouterHealth{
				Healthy: healthy,
				Timestamp: &timestamppb.Timestamp{
					Seconds: checked.Unix(),
					Nanos:   int32(checked.Nanosecond()),
				},
			},
			BmpActive: bmp.IsBMPActive(ctx, rpcCacheClient, v.Config.Name),
		})
	}
	var nextPage uint32
	if end < total && page < math.MaxUint32 {
		nextPage = page + 1
	}
	logRPCMetaOK("GetRouters", tStart,
		slog.Int("returned", len(ret)),
		slog.Uint64("total", total),
		slog.Uint64("next_page", uint64(nextPage)))
	return &pb.GetRoutersResponse{
		Routers:  ret,
		NextPage: nextPage,
	}, nil
}

// Ping executes the ping command sequence against the requested router.
func (s *LookingGlassService) Ping(ctx context.Context, req *pb.PingRequest) (*pb.PingResponse, error) {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("Ping", rt, nil), "router_lookup", errs.UnknownRouter)
		return nil, errs.UnknownRouter
	}
	tag := rpcLogTag("Ping", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	target, err := utils.NewIPNetFromProtobufContext(ctx, req.GetTarget(), true)
	if err != nil {
		logRPCError(tag, "parse_target", err)
		return nil, errs.IPInvalid
	}
	key := pingCacheKey(rt, target.IP)
	var cached pb.PingResponse
	if rpcCacheGet(ctx, key, &cached) {
		markCacheHit(ctx)
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return &cached, nil
	}
	ret, err := ri.Ping(ctx, target)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "ping_exec", start, err)
		return nil, execError(err)
	}
	raw := joinSSH(ret)
	pr := runParser(ri, parse.OpPing, raw)
	resp := &pb.PingResponse{
		Result:      raw,
		Timestamp:   nowPB(),
		ParserKind:  pr.Kind,
		ParseStatus: pr.Status,
	}
	if ps, ok := pr.Payload.(*pb.PingStats); ok {
		resp.Parsed = ps
	}
	rpcCacheSet(ctx, key, resp)
	logRPCOK(tag, routerTransport(ri), start, raw, pr)
	return resp, nil
}

// Traceroute executes the traceroute command sequence against the requested router.
func (s *LookingGlassService) Traceroute(ctx context.Context, req *pb.TracerouteRequest) (*pb.TracerouteResponse, error) {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("Traceroute", rt, nil), "router_lookup", errs.UnknownRouter)
		return nil, errs.UnknownRouter
	}
	tag := rpcLogTag("Traceroute", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	target, err := utils.NewIPNetFromProtobufContext(ctx, req.GetTarget(), true)
	if err != nil {
		logRPCError(tag, "parse_target", err)
		return nil, errs.IPInvalid
	}
	key := tracerouteCacheKey(rt, target.IP)
	var cached pb.TracerouteResponse
	if rpcCacheGet(ctx, key, &cached) {
		markCacheHit(ctx)
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return &cached, nil
	}
	ret, err := ri.Traceroute(ctx, target)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "traceroute_exec", start, err)
		return nil, execError(err)
	}
	raw := joinSSH(ret)
	pr := runParser(ri, parse.OpTraceroute, raw)
	resp := &pb.TracerouteResponse{
		Result:      raw,
		Timestamp:   nowPB(),
		ParserKind:  pr.Kind,
		ParseStatus: pr.Status,
	}
	if tp, ok := pr.Payload.(*pb.TracerouteParsed); ok {
		resp.Parsed = tp
	}
	rpcCacheSet(ctx, key, resp)
	logRPCOK(tag, routerTransport(ri), start, raw, pr)
	return resp, nil
}

// BGPSummary executes the neighbour-summary command sequence against the requested router.
func (s *LookingGlassService) BGPSummary(ctx context.Context, req *pb.BGPSummaryRequest) (*pb.BGPSummaryResponse, error) {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPSummary", rt, nil), "router_lookup", errs.UnknownRouter)
		return nil, errs.UnknownRouter
	}
	tag := rpcLogTag("BGPSummary", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	key := bgpSummaryCacheKey(rt)
	var cached pb.BGPSummaryResponse
	if rpcCacheGet(ctx, key, &cached) {
		markCacheHit(ctx)
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return &cached, nil
	}

	// Try BMP first
	if bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name) {
		peers, err := bmp.GetBMPPeers(ctx, rpcCacheClient, ri.Config.Name)
		if err != nil {
			logRPCErrorSource(tag, "bmp", "bgp_summary_bmp_get", start, err)
			return nil, connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}
		var localASN uint32
		var routerID string
		if sess, serr := bmp.GetBMPRouterSession(ctx, rpcCacheClient, ri.Config.Name); serr == nil && sess != nil {
			localASN = sess.LocalASN
			routerID = sess.RouterID
		}
		pbPeers := bmpPeersToProto(peers)
		resp := &pb.BGPSummaryResponse{
			Result:    []byte("Served from stateless BMP Redis store\n"),
			Timestamp: nowPB(),
			Parsed: &pb.BGPSummaryParsed{
				LocalAsn: localASN,
				RouterId: routerID,
				Peers:    pbPeers,
			},
			ParserKind:  pb.ParserKind_PARSER_KIND_BUILTIN,
			ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
		}
		rpcCacheSet(ctx, key, resp)
		logRPCOK(tag, "bmp", start, resp.Result, parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return resp, nil
	}

	ret, err := ri.BGPSummary(ctx)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "bgp_summary_exec", start, err)
		return nil, execError(err)
	}
	raw := joinSSH(ret)
	pr := runParser(ri, parse.OpBGPSummary, raw)
	resp := &pb.BGPSummaryResponse{
		Result:      raw,
		Timestamp:   nowPB(),
		ParserKind:  pr.Kind,
		ParseStatus: pr.Status,
	}
	if bs, ok := pr.Payload.(*pb.BGPSummaryParsed); ok {
		resp.Parsed = bs
	}
	rpcCacheSet(ctx, key, resp)
	logRPCOK(tag, routerTransport(ri), start, raw, pr)
	return resp, nil
}

// BGPRoute executes the bgp.route command sequence against the requested router.
func (s *LookingGlassService) BGPRoute(ctx context.Context, req *pb.BGPRouteRequest) (*pb.BGPRouteResponse, error) {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPRoute", rt, nil), "router_lookup", errs.UnknownRouter)
		return nil, errs.UnknownRouter
	}
	tag := rpcLogTag("BGPRoute", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	target, err := utils.NewIPNetFromProtobufContext(ctx, req.GetTarget(), false)
	if err != nil {
		logRPCError(tag, "parse_target", err)
		return nil, errs.IPInvalid
	}
	key := bgpRouteCacheKey(rt, target.String())
	var cached pb.BGPRouteResponse
	if rpcCacheGet(ctx, key, &cached) {
		markCacheHit(ctx)
		enrichBGPPaths(ctx, cached.GetParsed())
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return &cached, nil
	}

	// Try BMP first
	if bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name) {
		routes, err := bmp.FindBMPRoutesByPrefix(ctx, rpcCacheClient, ri.Config.Name, target.String())
		if err != nil {
			logRPCErrorSource(tag, "bmp", "bgp_route_bmp_get", start, err)
			return nil, connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}
		pbPaths := bmpRoutesToProto(routes)
		resp := &pb.BGPRouteResponse{
			Result:    []byte("Served from stateless BMP Redis store\n"),
			Timestamp: nowPB(),
			Parsed: &pb.BGPPaths{
				Paths: pbPaths,
			},
			ParserKind:  pb.ParserKind_PARSER_KIND_BUILTIN,
			ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
		}
		rpcCacheSet(ctx, key, resp)
		enrichBGPPaths(ctx, resp.Parsed)
		logRPCOK(tag, "bmp", start, resp.Result, parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return resp, nil
	}

	ret, err := ri.BGPRoute(ctx, target)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "bgp_route_exec", start, err)
		return nil, execError(err)
	}
	raw := joinSSH(ret)
	pr := runParser(ri, parse.OpBGPRoute, raw)
	resp := &pb.BGPRouteResponse{
		Result:      raw,
		Timestamp:   nowPB(),
		ParserKind:  pr.Kind,
		ParseStatus: pr.Status,
	}
	if bp, ok := pr.Payload.(*pb.BGPPaths); ok {
		resp.Parsed = bp
	}
	rpcCacheSet(ctx, key, resp)
	enrichBGPPaths(ctx, resp.Parsed)
	logRPCOK(tag, routerTransport(ri), start, raw, pr)
	return resp, nil
}

// BGPPeerRoutes executes peer-specific routing lookups.
func (s *LookingGlassService) BGPPeerRoutes(ctx context.Context, req *pb.BGPPeerRoutesRequest) (*pb.BGPPeerRoutesResponse, error) {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPPeerRoutes", rt, nil), "router_lookup", errs.UnknownRouter)
		return nil, errs.UnknownRouter
	}
	tag := rpcLogTag("BGPPeerRoutes", rt, ri)
	start := time.Now()
	logRPCStart(tag)

	peerIP := req.GetPeerIp()
	peerName := req.GetPeerName()

	// Sanitize inputs
	var err error
	if peerName != "" {
		peerName, err = utils.SanitizeBGPPeerName(peerName)
		if err != nil {
			logRPCError(tag, "sanitize_peer_name", err)
			return nil, err
		}
	}
	var scopedPeer bool
	if peerIP != "" {
		addr, err := utils.SanitizePeerIP(peerIP)
		if err != nil {
			logRPCError(tag, "sanitize_peer_ip", err)
			return nil, err
		}
		peerIP = addr.String()
		scopedPeer = addr.Zone() != ""
	}

	qTypeStr := ""
	switch req.GetQueryType() {
	case pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED:
		qTypeStr = "received"
	case pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ACCEPTED:
		qTypeStr = "accepted"
	case pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_REJECTED:
		qTypeStr = "rejected"
	case pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ADVERTISED:
		qTypeStr = "advertised"
	default:
		cerr := connect.NewError(connect.CodeInvalidArgument, "unsupported query type")
		logRPCError(tag, "query_type", cerr)
		return nil, cerr
	}

	limit := int64(req.GetLimit())
	if limit <= 0 {
		limit = 50
	}
	var cursor uint64
	if req.GetPageToken() != "" {
		c, err := strconv.ParseUint(req.GetPageToken(), 10, 64)
		if err == nil {
			cursor = c
		}
	}

	useBMP := !scopedPeer && bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name)
	var key string
	if useBMP {
		key = bgpPeerRoutesBMPCacheKey(rt, peerIP, peerName, qTypeStr, cursor, limit)
	} else {
		key = bgpPeerRoutesSSHCacheKey(rt, peerIP, peerName, qTypeStr)
	}
	var cached pb.BGPPeerRoutesResponse
	if rpcCacheGet(ctx, key, &cached) {
		markCacheHit(ctx)
		enrichBGPPaths(ctx, cached.GetParsed())
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return &cached, nil
	}

	// Try BMP first. BMP keys a peer by its address only, so it cannot select the interface of a scoped peer.
	if useBMP {
		resolvedIP := bmp.ResolveBMPPeerKey(ctx, rpcCacheClient, ri.Config.Name, peerIP, peerName)

		if resolvedIP == "" {
			logRPCErrorSource(tag, "bmp", "peer_routes_bmp_no_ip", start, errors.New("unresolved peer IP under BMP mode"))
			return nil, connect.NewError(connect.CodeInvalidArgument, "peer IP must be provided or resolvable under BMP mode")
		}

		routes, nextCursor, err := bmp.GetBMPPeerRoutesPaginated(ctx, rpcCacheClient, ri.Config.Name, resolvedIP, qTypeStr, cursor, limit)
		if err != nil {
			logRPCErrorSource(tag, "bmp", "peer_routes_bmp_get", start, err)
			return nil, connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}

		nextPageToken := ""
		if nextCursor != 0 {
			nextPageToken = strconv.FormatUint(nextCursor, 10)
		}
		resp := &pb.BGPPeerRoutesResponse{
			Result:    []byte("Served from stateless BMP Redis store\n"),
			Timestamp: nowPB(),
			Parsed: &pb.BGPPaths{
				Paths: bmpRoutesToProto(routes),
			},
			ParserKind:    pb.ParserKind_PARSER_KIND_BUILTIN,
			ParseStatus:   pb.ParseStatus_PARSE_STATUS_OK,
			NextPageToken: nextPageToken,
		}
		rpcCacheSet(ctx, key, resp)
		enrichBGPPaths(ctx, resp.Parsed)
		logRPCOK(tag, "bmp", start, resp.Result, parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return resp, nil
	}

	// Fallback to SSH Template execution
	ret, err := ri.BGPPeerRoutes(ctx, peerIP, peerName, qTypeStr)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "peer_routes_exec", start, err)
		return nil, execError(err)
	}
	raw := joinSSH(ret)
	opName := parse.OpBGPPeerRoutesReceived
	switch qTypeStr {
	case "accepted":
		opName = parse.OpBGPPeerRoutesAccepted
	case "rejected":
		opName = parse.OpBGPPeerRoutesRejected
	case "advertised":
		opName = parse.OpBGPPeerRoutesAdvertised
	}

	pr := runParser(ri, opName, raw)
	resp := &pb.BGPPeerRoutesResponse{
		Result:      raw,
		Timestamp:   nowPB(),
		ParserKind:  pr.Kind,
		ParseStatus: pr.Status,
	}
	if bp, ok := pr.Payload.(*pb.BGPPaths); ok {
		resp.Parsed = bp
	}
	rpcCacheSet(ctx, key, resp)
	enrichBGPPaths(ctx, resp.Parsed)
	logRPCOK(tag, routerTransport(ri), start, raw, pr)
	return resp, nil
}

// BGPCommunity executes the bgp.community command sequence against the requested router.
func (s *LookingGlassService) BGPCommunity(ctx context.Context, req *pb.BGPCommunityRequest) (*pb.BGPCommunityResponse, error) {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPCommunity", rt, nil), "router_lookup", errs.UnknownRouter)
		return nil, errs.UnknownRouter
	}
	tag := rpcLogTag("BGPCommunity", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	community := req.GetCommunity()
	if community == nil {
		logRPCError(tag, "community_nil", errs.OperationUnknown)
		return nil, errs.OperationUnknown
	}
	commStr, err := utils.SanitizeBGPCommunity(community.GetAsn(), community.GetValue())
	if err != nil {
		logRPCError(tag, "sanitize_community", err)
		return nil, err
	}
	key := bgpCommunityCacheKey(rt, commStr)
	var cached pb.BGPCommunityResponse
	if rpcCacheGet(ctx, key, &cached) {
		markCacheHit(ctx)
		enrichBGPPaths(ctx, cached.GetParsed())
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return &cached, nil
	}

	// Try BMP first
	if bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name) {
		routes, err := bmp.FindBMPRoutesByCommunity(ctx, rpcCacheClient, ri.Config.Name, commStr)
		if err != nil {
			logRPCErrorSource(tag, "bmp", "bgp_community_bmp_get", start, err)
			return nil, connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}
		pbPaths := bmpRoutesToProto(routes)
		resp := &pb.BGPCommunityResponse{
			Result:    []byte("Served from stateless BMP Redis store\n"),
			Timestamp: nowPB(),
			Parsed: &pb.BGPPaths{
				Paths: pbPaths,
			},
			ParserKind:  pb.ParserKind_PARSER_KIND_BUILTIN,
			ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
		}
		rpcCacheSet(ctx, key, resp)
		enrichBGPPaths(ctx, resp.Parsed)
		logRPCOK(tag, "bmp", start, resp.Result, parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return resp, nil
	}

	ret, err := ri.BGPCommunity(ctx, commStr)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "bgp_community_exec", start, err)
		return nil, execError(err)
	}
	raw := joinSSH(ret)
	pr := runParser(ri, parse.OpBGPCommunity, raw)
	resp := &pb.BGPCommunityResponse{
		Result:      raw,
		Timestamp:   nowPB(),
		ParserKind:  pr.Kind,
		ParseStatus: pr.Status,
	}
	if bp, ok := pr.Payload.(*pb.BGPPaths); ok {
		resp.Parsed = bp
	}
	rpcCacheSet(ctx, key, resp)
	enrichBGPPaths(ctx, resp.Parsed)
	logRPCOK(tag, routerTransport(ri), start, raw, pr)
	return resp, nil
}

// BGPLargeCommunity executes the bgp.largecommunity command sequence against the requested router.
func (s *LookingGlassService) BGPLargeCommunity(ctx context.Context, req *pb.BGPLargeCommunityRequest) (*pb.BGPLargeCommunityResponse, error) {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPLargeCommunity", rt, nil), "router_lookup", errs.UnknownRouter)
		return nil, errs.UnknownRouter
	}
	tag := rpcLogTag("BGPLargeCommunity", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	community := req.GetCommunity()
	if community == nil {
		logRPCError(tag, "community_nil", errs.OperationUnknown)
		return nil, errs.OperationUnknown
	}
	lc := utils.SanitizeBGPLargeCommunity(
		community.GetGlobalAdmin(),
		community.GetLocalData1(),
		community.GetLocalData2())
	key := bgpLargeCommunityCacheKey(rt, lc)
	var cached pb.BGPLargeCommunityResponse
	if rpcCacheGet(ctx, key, &cached) {
		markCacheHit(ctx)
		enrichBGPPaths(ctx, cached.GetParsed())
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return &cached, nil
	}

	// Try BMP first
	if bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name) {
		routes, err := bmp.FindBMPRoutesByLargeCommunity(ctx, rpcCacheClient, ri.Config.Name, lc)
		if err != nil {
			logRPCErrorSource(tag, "bmp", "bgp_largecommunity_bmp_get", start, err)
			return nil, connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}
		pbPaths := bmpRoutesToProto(routes)
		resp := &pb.BGPLargeCommunityResponse{
			Result:    []byte("Served from stateless BMP Redis store\n"),
			Timestamp: nowPB(),
			Parsed: &pb.BGPPaths{
				Paths: pbPaths,
			},
			ParserKind:  pb.ParserKind_PARSER_KIND_BUILTIN,
			ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
		}
		rpcCacheSet(ctx, key, resp)
		enrichBGPPaths(ctx, resp.Parsed)
		logRPCOK(tag, "bmp", start, resp.Result, parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return resp, nil
	}

	ret, err := ri.BGPLargeCommunity(ctx, lc)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "bgp_largecommunity_exec", start, err)
		return nil, execError(err)
	}
	raw := joinSSH(ret)
	pr := runParser(ri, parse.OpBGPLargeCommunity, raw)
	resp := &pb.BGPLargeCommunityResponse{
		Result:      raw,
		Timestamp:   nowPB(),
		ParserKind:  pr.Kind,
		ParseStatus: pr.Status,
	}
	if bp, ok := pr.Payload.(*pb.BGPPaths); ok {
		resp.Parsed = bp
	}
	rpcCacheSet(ctx, key, resp)
	enrichBGPPaths(ctx, resp.Parsed)
	logRPCOK(tag, routerTransport(ri), start, raw, pr)
	return resp, nil
}

// BGPASPath executes the bgp.aspath command sequence against the requested router.
func (s *LookingGlassService) BGPASPath(ctx context.Context, req *pb.BGPASPathRequest) (*pb.BGPASPathResponse, error) {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPASPath", rt, nil), "router_lookup", errs.UnknownRouter)
		return nil, errs.UnknownRouter
	}
	tag := rpcLogTag("BGPASPath", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	aspath, err := utils.SanitizeASPathRegex(req.GetPattern())
	if err != nil {
		logRPCError(tag, "sanitize_aspath", err)
		return nil, err
	}
	key := bgpASPathCacheKey(rt, aspath)
	var cached pb.BGPASPathResponse
	if rpcCacheGet(ctx, key, &cached) {
		markCacheHit(ctx)
		enrichBGPPaths(ctx, cached.GetParsed())
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return &cached, nil
	}

	// Try BMP first
	if bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name) {
		routes, err := bmp.FindBMPRoutesByASPath(ctx, rpcCacheClient, ri.Config.Name, aspath)
		if err != nil {
			logRPCErrorSource(tag, "bmp", "bgp_aspath_bmp_get", start, err)
			return nil, connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}
		pbPaths := bmpRoutesToProto(routes)
		resp := &pb.BGPASPathResponse{
			Result:    []byte("Served from stateless BMP Redis store\n"),
			Timestamp: nowPB(),
			Parsed: &pb.BGPPaths{
				Paths: pbPaths,
			},
			ParserKind:  pb.ParserKind_PARSER_KIND_BUILTIN,
			ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
		}
		rpcCacheSet(ctx, key, resp)
		enrichBGPPaths(ctx, resp.Parsed)
		logRPCOK(tag, "bmp", start, resp.Result, parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return resp, nil
	}

	ret, err := ri.BGPASPath(ctx, aspath)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "bgp_aspath_exec", start, err)
		return nil, execError(err)
	}
	raw := joinSSH(ret)
	pr := runParser(ri, parse.OpBGPASPath, raw)
	resp := &pb.BGPASPathResponse{
		Result:      raw,
		Timestamp:   nowPB(),
		ParserKind:  pr.Kind,
		ParseStatus: pr.Status,
	}
	if bp, ok := pr.Payload.(*pb.BGPPaths); ok {
		resp.Parsed = bp
	}
	rpcCacheSet(ctx, key, resp)
	enrichBGPPaths(ctx, resp.Parsed)
	logRPCOK(tag, routerTransport(ri), start, raw, pr)
	return resp, nil
}

const (
	streamRawChunkSize   = 32 * 1024
	streamProtoBatchSize = 500
	bmpStoreBanner       = "Served from stateless BMP Redis store\n"
)

// setStreamHeaders disables upstream proxy buffering on streaming RPCs.
func setStreamHeaders(ctx context.Context) {
	if info, ok := connect.CallInfoForServerContext(ctx); ok {
		info.ResponseHeader().Set("X-Accel-Buffering", "no")
		info.ResponseHeader().Set("Cache-Control", "no-cache")
	}
}

func sendRawChunked(raw []byte, send func([]byte) error) error {
	for start := 0; start < len(raw); start += streamRawChunkSize {
		end := start + streamRawChunkSize
		if end > len(raw) {
			end = len(raw)
		}
		if err := send(raw[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func sendBGPPathBatches(ctx context.Context, paths []*pb.BGPPath, seenMeta map[string]struct{}, send func(*pb.BGPPaths) error) error {
	for start := 0; start < len(paths); start += streamProtoBatchSize {
		end := start + streamProtoBatchSize
		if end > len(paths) {
			end = len(paths)
		}
		batch := &pb.BGPPaths{Paths: paths[start:end]}
		enrichBGPPathsStream(ctx, batch, seenMeta)
		if err := send(batch); err != nil {
			return err
		}
	}
	return nil
}

func sendBGPPeerBatches(peers []*pb.BGPPeer, send func(*pb.BGPPeers) error) error {
	for start := 0; start < len(peers); start += streamProtoBatchSize {
		end := start + streamProtoBatchSize
		if end > len(peers) {
			end = len(peers)
		}
		if err := send(&pb.BGPPeers{Peers: peers[start:end]}); err != nil {
			return err
		}
	}
	return nil
}

func mergeParseStatus(prev, next pb.ParseStatus) pb.ParseStatus {
	if prev == pb.ParseStatus_PARSE_STATUS_OK || next == pb.ParseStatus_PARSE_STATUS_OK {
		return pb.ParseStatus_PARSE_STATUS_OK
	}
	if prev == pb.ParseStatus_PARSE_STATUS_TEMPLATE_MISSING || next == pb.ParseStatus_PARSE_STATUS_TEMPLATE_MISSING {
		return pb.ParseStatus_PARSE_STATUS_TEMPLATE_MISSING
	}
	if prev == pb.ParseStatus_PARSE_STATUS_PARSE_FAILED || next == pb.ParseStatus_PARSE_STATUS_PARSE_FAILED {
		return pb.ParseStatus_PARSE_STATUS_PARSE_FAILED
	}
	return pb.ParseStatus_PARSE_STATUS_DISABLED
}

type streamCacheBuf struct {
	op       string
	buf      bytes.Buffer
	overflow bool
	enabled  bool
}

func (c *streamCacheBuf) writeSeparator() {
	if !c.enabled || c.overflow || c.buf.Len() == 0 {
		return
	}
	if rpcCacheMaxBytes > 0 && c.buf.Len()+1 > rpcCacheMaxBytes {
		c.overflow = true
		c.buf.Reset()
		metrics.RecordRPCCacheStreamOverflow(c.op)
		return
	}
	c.buf.WriteByte('\n')
}

func (c *streamCacheBuf) writeChunk(chunk []byte) {
	if !c.enabled || c.overflow || len(chunk) == 0 {
		return
	}
	if rpcCacheMaxBytes > 0 && c.buf.Len()+len(chunk) > rpcCacheMaxBytes {
		c.overflow = true
		c.buf.Reset()
		metrics.RecordRPCCacheStreamOverflow(c.op)
		return
	}
	c.buf.Write(chunk)
}

func (c *streamCacheBuf) bytes() ([]byte, bool) {
	if !c.enabled || c.overflow {
		return nil, false
	}
	return c.buf.Bytes(), true
}

// streamFallbackMaxRawBytes caps how much raw router stdout is retained
// in memory under STREAM_MODE_PREFER_STRUCTURED before the first structured
// event arrives so parse failures / router errors can still fall back to raw.
const streamFallbackMaxRawBytes = 4 * 1024 * 1024

func shouldSendCachedRaw(mode pb.StreamMode, status pb.ParseStatus) bool {
	return mode != pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED || status != pb.ParseStatus_PARSE_STATUS_OK
}

func shouldSendCachedStructured(mode pb.StreamMode) bool {
	return mode != pb.StreamMode_STREAM_MODE_RAW_ONLY
}

func streamCacheGet(ctx context.Context, key string, mode pb.StreamMode, dst proto.Message) bool {
	if key == "" {
		return false
	}
	if rpcCacheGet(ctx, key, dst) {
		return true
	}
	if mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
		return rpcCacheGet(ctx, key+":raw", dst)
	}
	return false
}

func streamCacheSet(ctx context.Context, key string, mode pb.StreamMode, msg proto.Message) {
	if key == "" {
		return
	}
	if mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
		rpcCacheSet(ctx, key+":raw", msg)
		return
	}
	rpcCacheSet(ctx, key, msg)
}

func streamExecParsed(
	ri *utils.RouterInstance,
	op parse.Op,
	mode pb.StreamMode,
	execFn func(onChunk func(cmdIndex int, chunk []byte) error) error,
	sendChunk func([]byte) error,
	onEvent func(parse.StreamEvent, bool) error,
) (raw []byte, cacheable bool, finalKind pb.ParserKind, finalStatus pb.ParseStatus, finalPayload proto.Message, err error) {
	rpcOp := streamRPCOp(op)
	parser, cfg, needsParse := lookupParser(ri, op)
	cacheBuf := streamCacheBuf{op: rpcOp, enabled: rpcCacheClient != nil}
	if mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
		needsParse = false
	}
	preferStructured := mode == pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED && needsParse
	var fallbackBuf []byte
	emittedStructured := false

	var active parse.Stream
	curCmd := -1
	finalStatus = pb.ParseStatus_PARSE_STATUS_DISABLED
	var parseDur time.Duration
	var parseBytes int

	defer func() {
		if active != nil {
			active.Close()
			active = nil
		}
	}()

	emit := func(ev parse.StreamEvent) error {
		if preferStructured && !emittedStructured &&
			(ev.Ping != nil || len(ev.Hops) > 0 || len(ev.Peers) > 0 || len(ev.Paths) > 0) {
			emittedStructured = true
			fallbackBuf = nil
		}
		if onEvent == nil {
			return nil
		}
		return onEvent(ev, !cacheBuf.overflow)
	}

	openCmd := func() {
		if needsParse {
			active = parser.NewStream(op, cfg)
		}
	}

	finishCmd := func() error {
		if active == nil {
			return nil
		}
		st := active
		active = nil
		defer st.Close()
		t0 := time.Now()
		res, ferr := st.Finish(emit)
		parseDur += time.Since(t0)
		if ferr != nil {
			return ferr
		}
		if res.Kind != pb.ParserKind_PARSER_KIND_UNSPECIFIED {
			finalKind = res.Kind
		}
		finalStatus = mergeParseStatus(finalStatus, res.Status)
		if res.Status == pb.ParseStatus_PARSE_STATUS_OK && res.Payload != nil {
			finalPayload = res.Payload
		}
		return nil
	}

	err = execFn(func(cmdIndex int, chunk []byte) error {
		if curCmd < 0 {
			openCmd()
		} else if cmdIndex != curCmd {
			cacheBuf.writeSeparator()
			if preferStructured && !emittedStructured && len(fallbackBuf) > 0 && len(fallbackBuf) < streamFallbackMaxRawBytes {
				fallbackBuf = append(fallbackBuf, '\n')
			}
			if ferr := finishCmd(); ferr != nil {
				return ferr
			}
			openCmd()
		}
		curCmd = cmdIndex
		cacheBuf.writeChunk(chunk)
		if len(chunk) > 0 {
			if preferStructured {
				if !emittedStructured && len(fallbackBuf) < streamFallbackMaxRawBytes {
					rem := streamFallbackMaxRawBytes - len(fallbackBuf)
					if len(chunk) > rem {
						fallbackBuf = append(fallbackBuf, chunk[:rem]...)
					} else {
						fallbackBuf = append(fallbackBuf, chunk...)
					}
				}
			} else if serr := sendChunk(chunk); serr != nil {
				return serr
			}
		}
		if active != nil && len(chunk) > 0 {
			parseBytes += len(chunk)
			t0 := time.Now()
			feedErr := active.Feed(chunk, emit)
			parseDur += time.Since(t0)
			if feedErr != nil {
				return feedErr
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, finalKind, finalStatus, nil, err
	}
	if needsParse {
		if active == nil {
			openCmd()
		}
		if ferr := finishCmd(); ferr != nil {
			return nil, false, finalKind, finalStatus, nil, ferr
		}
	}
	metrics.RecordParse(routerTypeName(ri), string(op), finalKind.String(), finalStatus.String(), parseDur, parseBytes)
	if preferStructured && finalStatus != pb.ParseStatus_PARSE_STATUS_OK && len(fallbackBuf) > 0 {
		metrics.RecordRPCStreamFallbackRaw(rpcOp, ri.Config.Name)
		if serr := sendRawChunked(fallbackBuf, sendChunk); serr != nil {
			return nil, false, finalKind, finalStatus, nil, serr
		}
	}
	raw, cacheable = cacheBuf.bytes()
	return raw, cacheable, finalKind, finalStatus, finalPayload, nil
}

// PingStream streams live ping stdout chunks and a terminal PingStats summary.
func (s *LookingGlassService) PingStream(ctx context.Context, req *pb.PingStreamRequest, stream lookingglassconnect.LookingGlassServicePingStreamServerStream) error {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("PingStream", rt, nil), "router_lookup", errs.UnknownRouter)
		return errs.UnknownRouter
	}
	tag := rpcLogTag("PingStream", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	target, err := utils.NewIPNetFromProtobufContext(ctx, req.GetTarget(), true)
	if err != nil {
		logRPCError(tag, "parse_target", err)
		return errs.IPInvalid
	}

	setStreamHeaders(ctx)
	mode := req.GetMode()
	metrics.RecordRPCStreamMode("PingStream", streamModeLabel(mode))
	key := pingCacheKey(rt, target.IP)
	var cached pb.PingResponse
	if streamCacheGet(ctx, key, mode, &cached) {
		markCacheHit(ctx)
		if shouldSendCachedRaw(mode, cached.GetParseStatus()) {
			if err := sendRawChunked(cached.GetResult(), func(chunk []byte) error {
				if err := stream.Send(&pb.PingStreamResponse{
					Event: &pb.PingStreamResponse_Chunk{Chunk: chunk},
				}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("PingStream", "chunk")
				return nil
			}); err != nil {
				logRPCErrorSource(tag, "cache", "stream_send", start, err)
				return err
			}
		}
		ts := cached.GetTimestamp()
		if ts == nil {
			ts = nowPB()
		}
		var (
			parsed     *pb.PingStats
			kind       pb.ParserKind
			parseStats = pb.ParseStatus_PARSE_STATUS_DISABLED
		)
		if shouldSendCachedStructured(mode) {
			parsed = cached.GetParsed()
			kind = cached.GetParserKind()
			parseStats = cached.GetParseStatus()
		}
		if err := stream.Send(&pb.PingStreamResponse{
			Event: &pb.PingStreamResponse_Complete{
				Complete: &pb.PingStreamComplete{
					Timestamp:   ts,
					Parsed:      parsed,
					ParserKind:  kind,
					ParseStatus: parseStats,
				},
			},
		}); err != nil {
			logRPCErrorSource(tag, "cache", "stream_send", start, err)
			return err
		}
		metrics.RecordRPCStreamMessage("PingStream", "complete")
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return nil
	}

	raw, cacheable, kind, status, payload, err := streamExecParsed(
		ri,
		parse.OpPing,
		mode,
		func(onChunk func(int, []byte) error) error {
			return ri.PingStream(ctx, target, onChunk)
		},
		func(chunk []byte) error {
			if err := stream.Send(&pb.PingStreamResponse{
				Event: &pb.PingStreamResponse_Chunk{Chunk: chunk},
			}); err != nil {
				return err
			}
			metrics.RecordRPCStreamMessage("PingStream", "chunk")
			return nil
		},
		func(ev parse.StreamEvent, _ bool) error {
			if ev.Ping == nil {
				return nil
			}
			if err := stream.Send(&pb.PingStreamResponse{
				Event: &pb.PingStreamResponse_Stats{Stats: ev.Ping},
			}); err != nil {
				return err
			}
			metrics.RecordRPCStreamMessage("PingStream", "stats")
			return nil
		},
	)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "ping_stream_exec", start, err)
		return execError(err)
	}

	var stats *pb.PingStats
	if ps, ok := payload.(*pb.PingStats); ok {
		stats = ps
	}
	ts := nowPB()
	if err := stream.Send(&pb.PingStreamResponse{
		Event: &pb.PingStreamResponse_Complete{
			Complete: &pb.PingStreamComplete{
				Timestamp:   ts,
				Parsed:      stats,
				ParserKind:  kind,
				ParseStatus: status,
			},
		},
	}); err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "stream_send", start, err)
		return err
	}
	metrics.RecordRPCStreamMessage("PingStream", "complete")
	if cacheable {
		streamCacheSet(ctx, key, mode, &pb.PingResponse{
			Result:      raw,
			Timestamp:   ts,
			Parsed:      stats,
			ParserKind:  kind,
			ParseStatus: status,
		})
	}
	logRPCOK(tag, routerTransport(ri), start, raw, parse.Result{Kind: kind, Status: status})
	return nil
}

// TracerouteStream streams live traceroute stdout chunks and a terminal TracerouteParsed summary.
func (s *LookingGlassService) TracerouteStream(ctx context.Context, req *pb.TracerouteStreamRequest, stream lookingglassconnect.LookingGlassServiceTracerouteStreamServerStream) error {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("TracerouteStream", rt, nil), "router_lookup", errs.UnknownRouter)
		return errs.UnknownRouter
	}
	tag := rpcLogTag("TracerouteStream", rt, ri)
	start := time.Now()
	logRPCStart(tag)
	target, err := utils.NewIPNetFromProtobufContext(ctx, req.GetTarget(), true)
	if err != nil {
		logRPCError(tag, "parse_target", err)
		return errs.IPInvalid
	}

	setStreamHeaders(ctx)
	mode := req.GetMode()
	metrics.RecordRPCStreamMode("TracerouteStream", streamModeLabel(mode))
	key := tracerouteCacheKey(rt, target.IP)
	var cached pb.TracerouteResponse
	if streamCacheGet(ctx, key, mode, &cached) {
		markCacheHit(ctx)
		if shouldSendCachedRaw(mode, cached.GetParseStatus()) {
			if err := sendRawChunked(cached.GetResult(), func(chunk []byte) error {
				if err := stream.Send(&pb.TracerouteStreamResponse{
					Event: &pb.TracerouteStreamResponse_Chunk{Chunk: chunk},
				}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("TracerouteStream", "chunk")
				return nil
			}); err != nil {
				logRPCErrorSource(tag, "cache", "stream_send", start, err)
				return err
			}
		}
		var (
			parsed     *pb.TracerouteParsed
			kind       pb.ParserKind
			parseStats = pb.ParseStatus_PARSE_STATUS_DISABLED
		)
		if shouldSendCachedStructured(mode) {
			for _, hop := range cached.GetParsed().GetHops() {
				if err := stream.Send(&pb.TracerouteStreamResponse{
					Event: &pb.TracerouteStreamResponse_Hop{Hop: hop},
				}); err != nil {
					logRPCErrorSource(tag, "cache", "stream_send", start, err)
					return err
				}
				metrics.RecordRPCStreamMessage("TracerouteStream", "hop")
			}
			parsed = cached.GetParsed()
			kind = cached.GetParserKind()
			parseStats = cached.GetParseStatus()
		}
		ts := cached.GetTimestamp()
		if ts == nil {
			ts = nowPB()
		}
		if err := stream.Send(&pb.TracerouteStreamResponse{
			Event: &pb.TracerouteStreamResponse_Complete{
				Complete: &pb.TracerouteStreamComplete{
					Timestamp:   ts,
					Parsed:      parsed,
					ParserKind:  kind,
					ParseStatus: parseStats,
				},
			},
		}); err != nil {
			logRPCErrorSource(tag, "cache", "stream_send", start, err)
			return err
		}
		metrics.RecordRPCStreamMessage("TracerouteStream", "complete")
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return nil
	}

	raw, cacheable, kind, status, payload, err := streamExecParsed(
		ri,
		parse.OpTraceroute,
		mode,
		func(onChunk func(int, []byte) error) error {
			return ri.TracerouteStream(ctx, target, onChunk)
		},
		func(chunk []byte) error {
			if err := stream.Send(&pb.TracerouteStreamResponse{
				Event: &pb.TracerouteStreamResponse_Chunk{Chunk: chunk},
			}); err != nil {
				return err
			}
			metrics.RecordRPCStreamMessage("TracerouteStream", "chunk")
			return nil
		},
		func(ev parse.StreamEvent, _ bool) error {
			for _, hop := range ev.Hops {
				if err := stream.Send(&pb.TracerouteStreamResponse{
					Event: &pb.TracerouteStreamResponse_Hop{Hop: hop},
				}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("TracerouteStream", "hop")
			}
			return nil
		},
	)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "traceroute_stream_exec", start, err)
		return execError(err)
	}

	var parsed *pb.TracerouteParsed
	if tp, ok := payload.(*pb.TracerouteParsed); ok {
		parsed = tp
	}
	ts := nowPB()
	if err := stream.Send(&pb.TracerouteStreamResponse{
		Event: &pb.TracerouteStreamResponse_Complete{
			Complete: &pb.TracerouteStreamComplete{
				Timestamp:   ts,
				Parsed:      parsed,
				ParserKind:  kind,
				ParseStatus: status,
			},
		},
	}); err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "stream_send", start, err)
		return err
	}
	metrics.RecordRPCStreamMessage("TracerouteStream", "complete")
	if cacheable {
		streamCacheSet(ctx, key, mode, &pb.TracerouteResponse{
			Result:      raw,
			Timestamp:   ts,
			Parsed:      parsed,
			ParserKind:  kind,
			ParseStatus: status,
		})
	}
	logRPCOK(tag, routerTransport(ri), start, raw, parse.Result{Kind: kind, Status: status})
	return nil
}

// BGPSummaryStream streams BGP neighbour summary chunks and batched BGPPeer rows.
func (s *LookingGlassService) BGPSummaryStream(ctx context.Context, req *pb.BGPSummaryStreamRequest, stream lookingglassconnect.LookingGlassServiceBGPSummaryStreamServerStream) error {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPSummaryStream", rt, nil), "router_lookup", errs.UnknownRouter)
		return errs.UnknownRouter
	}
	tag := rpcLogTag("BGPSummaryStream", rt, ri)
	start := time.Now()
	logRPCStart(tag)

	setStreamHeaders(ctx)
	mode := req.GetMode()
	metrics.RecordRPCStreamMode("BGPSummaryStream", streamModeLabel(mode))
	key := bgpSummaryCacheKey(rt)
	var cached pb.BGPSummaryResponse
	if streamCacheGet(ctx, key, mode, &cached) {
		markCacheHit(ctx)
		if shouldSendCachedRaw(mode, cached.GetParseStatus()) {
			if err := sendRawChunked(cached.GetResult(), func(chunk []byte) error {
				if err := stream.Send(&pb.BGPSummaryStreamResponse{
					Event: &pb.BGPSummaryStreamResponse_Chunk{Chunk: chunk},
				}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("BGPSummaryStream", "chunk")
				return nil
			}); err != nil {
				logRPCErrorSource(tag, "cache", "stream_send", start, err)
				return err
			}
		}
		var (
			localASN   uint32
			routerID   string
			kind       pb.ParserKind
			parseStats = pb.ParseStatus_PARSE_STATUS_DISABLED
		)
		if shouldSendCachedStructured(mode) {
			if err := sendBGPPeerBatches(cached.GetParsed().GetPeers(), func(peers *pb.BGPPeers) error {
				if err := stream.Send(&pb.BGPSummaryStreamResponse{
					Event: &pb.BGPSummaryStreamResponse_Peers{Peers: peers},
				}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("BGPSummaryStream", "peers")
				return nil
			}); err != nil {
				logRPCErrorSource(tag, "cache", "stream_send", start, err)
				return err
			}
			localASN = cached.GetParsed().GetLocalAsn()
			routerID = cached.GetParsed().GetRouterId()
			kind = cached.GetParserKind()
			parseStats = cached.GetParseStatus()
		}
		ts := cached.GetTimestamp()
		if ts == nil {
			ts = nowPB()
		}
		if err := stream.Send(&pb.BGPSummaryStreamResponse{
			Event: &pb.BGPSummaryStreamResponse_Complete{
				Complete: &pb.BGPSummaryStreamComplete{
					Timestamp:   ts,
					LocalAsn:    localASN,
					RouterId:    routerID,
					ParserKind:  kind,
					ParseStatus: parseStats,
				},
			},
		}); err != nil {
			logRPCErrorSource(tag, "cache", "stream_send", start, err)
			return err
		}
		metrics.RecordRPCStreamMessage("BGPSummaryStream", "complete")
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return nil
	}

	if bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name) {
		if mode != pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED {
			if err := stream.Send(&pb.BGPSummaryStreamResponse{
				Event: &pb.BGPSummaryStreamResponse_Chunk{Chunk: []byte(bmpStoreBanner)},
			}); err != nil {
				logRPCErrorSource(tag, "bmp", "stream_send", start, err)
				return err
			}
			metrics.RecordRPCStreamMessage("BGPSummaryStream", "chunk")
		}
		var (
			allPeers      []*pb.BGPPeer
			cacheOverflow bool
		)
		var localASN uint32
		var routerID string
		if sess, serr := bmp.GetBMPRouterSession(ctx, rpcCacheClient, ri.Config.Name); serr == nil && sess != nil {
			localASN = sess.LocalASN
			routerID = sess.RouterID
		}
		if err := bmp.StreamBMPPeers(ctx, rpcCacheClient, ri.Config.Name, func(batch []bmp.PeerInfo) error {
			if mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
				return nil
			}
			pbPeers := bmpPeersToProto(batch)
			if rpcCacheClient != nil && !cacheOverflow {
				allPeers = append(allPeers, pbPeers...)
				if rpcCacheMaxBytes > 0 && len(allPeers)*256 > rpcCacheMaxBytes {
					cacheOverflow = true
					allPeers = nil
					metrics.RecordRPCCacheStreamOverflow("BGPSummaryStream")
				}
			}
			return sendBGPPeerBatches(pbPeers, func(peers *pb.BGPPeers) error {
				if err := stream.Send(&pb.BGPSummaryStreamResponse{
					Event: &pb.BGPSummaryStreamResponse_Peers{Peers: peers},
				}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("BGPSummaryStream", "peers")
				return nil
			})
		}); err != nil {
			logRPCErrorSource(tag, "bmp", "bgp_summary_stream_bmp_get", start, err)
			return connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}
		ts := nowPB()
		kind := pb.ParserKind_PARSER_KIND_BUILTIN
		parseStats := pb.ParseStatus_PARSE_STATUS_OK
		if mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
			kind = pb.ParserKind_PARSER_KIND_UNSPECIFIED
			parseStats = pb.ParseStatus_PARSE_STATUS_DISABLED
			localASN = 0
			routerID = ""
		}
		if err := stream.Send(&pb.BGPSummaryStreamResponse{
			Event: &pb.BGPSummaryStreamResponse_Complete{
				Complete: &pb.BGPSummaryStreamComplete{
					Timestamp:   ts,
					LocalAsn:    localASN,
					RouterId:    routerID,
					ParserKind:  kind,
					ParseStatus: parseStats,
				},
			},
		}); err != nil {
			logRPCErrorSource(tag, "bmp", "stream_send", start, err)
			return err
		}
		metrics.RecordRPCStreamMessage("BGPSummaryStream", "complete")
		if !cacheOverflow && mode != pb.StreamMode_STREAM_MODE_RAW_ONLY {
			rpcCacheSet(ctx, key, &pb.BGPSummaryResponse{
				Result:    []byte(bmpStoreBanner),
				Timestamp: ts,
				Parsed: &pb.BGPSummaryParsed{
					LocalAsn: localASN,
					RouterId: routerID,
					Peers:    allPeers,
				},
				ParserKind:  pb.ParserKind_PARSER_KIND_BUILTIN,
				ParseStatus: pb.ParseStatus_PARSE_STATUS_OK,
			})
		}
		logRPCOK(tag, "bmp", start, []byte(bmpStoreBanner), parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return nil
	}

	var (
		cachedPeers   []*pb.BGPPeer
		cacheOverflow bool
		localASN      uint32
		routerID      string
	)
	raw, cacheable, kind, status, _, err := streamExecParsed(
		ri,
		parse.OpBGPSummary,
		mode,
		func(onChunk func(int, []byte) error) error {
			return ri.BGPSummaryStream(ctx, onChunk)
		},
		func(chunk []byte) error {
			if err := stream.Send(&pb.BGPSummaryStreamResponse{
				Event: &pb.BGPSummaryStreamResponse_Chunk{Chunk: chunk},
			}); err != nil {
				return err
			}
			metrics.RecordRPCStreamMessage("BGPSummaryStream", "chunk")
			return nil
		},
		func(ev parse.StreamEvent, canCache bool) error {
			if localASN == 0 && ev.LocalASN != 0 {
				localASN = ev.LocalASN
			}
			if routerID == "" && ev.RouterID != "" {
				routerID = ev.RouterID
			}
			if len(ev.Peers) == 0 {
				return nil
			}
			if rpcCacheClient != nil && canCache && !cacheOverflow {
				cachedPeers = append(cachedPeers, ev.Peers...)
				if rpcCacheMaxBytes > 0 && len(cachedPeers)*256 > rpcCacheMaxBytes {
					cacheOverflow = true
					cachedPeers = nil
					metrics.RecordRPCCacheStreamOverflow("BGPSummaryStream")
				}
			} else if !canCache {
				cacheOverflow = true
				cachedPeers = nil
			}
			return sendBGPPeerBatches(ev.Peers, func(peers *pb.BGPPeers) error {
				if err := stream.Send(&pb.BGPSummaryStreamResponse{
					Event: &pb.BGPSummaryStreamResponse_Peers{Peers: peers},
				}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("BGPSummaryStream", "peers")
				return nil
			})
		},
	)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "bgp_summary_stream_exec", start, err)
		return execError(err)
	}

	ts := nowPB()
	if err := stream.Send(&pb.BGPSummaryStreamResponse{
		Event: &pb.BGPSummaryStreamResponse_Complete{
			Complete: &pb.BGPSummaryStreamComplete{
				Timestamp:   ts,
				LocalAsn:    localASN,
				RouterId:    routerID,
				ParserKind:  kind,
				ParseStatus: status,
			},
		},
	}); err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "stream_send", start, err)
		return err
	}
	metrics.RecordRPCStreamMessage("BGPSummaryStream", "complete")
	if cacheable && !cacheOverflow {
		var parsed *pb.BGPSummaryParsed
		if status == pb.ParseStatus_PARSE_STATUS_OK {
			parsed = &pb.BGPSummaryParsed{
				LocalAsn: localASN,
				RouterId: routerID,
				Peers:    cachedPeers,
			}
		}
		streamCacheSet(ctx, key, mode, &pb.BGPSummaryResponse{
			Result:      raw,
			Timestamp:   ts,
			Parsed:      parsed,
			ParserKind:  kind,
			ParseStatus: status,
		})
	}
	logRPCOK(tag, routerTransport(ri), start, raw, parse.Result{Kind: kind, Status: status})
	return nil
}

type bgpPathsStreamSpec struct {
	op         string
	parseOp    parse.Op
	mode       pb.StreamMode
	cacheKey   string
	bmpStage   string
	execStage  string
	bmpStream  func(ctx context.Context, routerName string, onBatch func([]bmp.RouteInfo) error) error
	execStream func(ctx context.Context, ri *utils.RouterInstance, onChunk func(int, []byte) error) error
	sendChunk  func([]byte) error
	sendPaths  func(*pb.BGPPaths) error
	sendDone   func(*pb.StreamComplete) error
	newCached  func() proto.Message
	readCached func(proto.Message) (raw []byte, ts *timestamppb.Timestamp, parsed *pb.BGPPaths, kind pb.ParserKind, status pb.ParseStatus)
	makeCached func(raw []byte, ts *timestamppb.Timestamp, parsed *pb.BGPPaths, kind pb.ParserKind, status pb.ParseStatus) proto.Message
}

func (s *LookingGlassService) runBGPPathsStream(ctx context.Context, rt int64, ri *utils.RouterInstance, sp bgpPathsStreamSpec) error {
	tag := rpcLogTag(sp.op, rt, ri)
	start := time.Now()
	logRPCStart(tag)

	setStreamHeaders(ctx)
	metrics.RecordRPCStreamMode(sp.op, streamModeLabel(sp.mode))
	sendChunk := func(b []byte) error {
		if err := sp.sendChunk(b); err != nil {
			return err
		}
		metrics.RecordRPCStreamMessage(sp.op, "chunk")
		return nil
	}
	sendPaths := func(p *pb.BGPPaths) error {
		if err := sp.sendPaths(p); err != nil {
			return err
		}
		metrics.RecordRPCStreamMessage(sp.op, "paths")
		return nil
	}
	sendDone := func(c *pb.StreamComplete) error {
		if err := sp.sendDone(c); err != nil {
			return err
		}
		metrics.RecordRPCStreamMessage(sp.op, "complete")
		return nil
	}

	seenMeta := make(map[string]struct{})
	if sp.cacheKey != "" && sp.newCached != nil {
		cached := sp.newCached()
		if streamCacheGet(ctx, sp.cacheKey, sp.mode, cached) {
			markCacheHit(ctx)
			raw, ts, parsed, kind, status := sp.readCached(cached)
			if shouldSendCachedRaw(sp.mode, status) {
				if err := sendRawChunked(raw, sendChunk); err != nil {
					logRPCErrorSource(tag, "cache", "stream_send", start, err)
					return err
				}
			}
			var (
				outKind   pb.ParserKind
				outStatus = pb.ParseStatus_PARSE_STATUS_DISABLED
			)
			if shouldSendCachedStructured(sp.mode) {
				if err := sendBGPPathBatches(ctx, parsed.GetPaths(), seenMeta, sendPaths); err != nil {
					logRPCErrorSource(tag, "cache", "stream_send", start, err)
					return err
				}
				outKind = kind
				outStatus = status
			}
			if ts == nil {
				ts = nowPB()
			}
			if err := sendDone(&pb.StreamComplete{
				Timestamp:   ts,
				ParserKind:  outKind,
				ParseStatus: outStatus,
			}); err != nil {
				logRPCErrorSource(tag, "cache", "stream_send", start, err)
				return err
			}
			logRPCOK(tag, "cache", start, raw, parse.Result{Kind: kind, Status: status})
			return nil
		}
	}

	if sp.bmpStream != nil && bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name) {
		if sp.mode != pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED {
			if err := sendChunk([]byte(bmpStoreBanner)); err != nil {
				logRPCErrorSource(tag, "bmp", "stream_send", start, err)
				return err
			}
		}
		var allPaths []*pb.BGPPath
		cacheOverflow := false
		if err := sp.bmpStream(ctx, ri.Config.Name, func(batch []bmp.RouteInfo) error {
			if sp.mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
				return nil
			}
			pbPaths := bmpRoutesToProto(batch)
			if rpcCacheClient != nil && sp.cacheKey != "" && !cacheOverflow {
				allPaths = append(allPaths, pbPaths...)
				if rpcCacheMaxBytes > 0 && len(allPaths)*256 > rpcCacheMaxBytes {
					cacheOverflow = true
					allPaths = nil
					metrics.RecordRPCCacheStreamOverflow(sp.op)
				}
			}
			return sendBGPPathBatches(ctx, pbPaths, seenMeta, sendPaths)
		}); err != nil {
			logRPCErrorSource(tag, "bmp", sp.bmpStage, start, err)
			return connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}
		ts := nowPB()
		kind := pb.ParserKind_PARSER_KIND_BUILTIN
		status := pb.ParseStatus_PARSE_STATUS_OK
		if sp.mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
			kind = pb.ParserKind_PARSER_KIND_UNSPECIFIED
			status = pb.ParseStatus_PARSE_STATUS_DISABLED
		}
		if err := sendDone(&pb.StreamComplete{
			Timestamp:   ts,
			ParserKind:  kind,
			ParseStatus: status,
		}); err != nil {
			logRPCErrorSource(tag, "bmp", "stream_send", start, err)
			return err
		}
		if sp.cacheKey != "" && !cacheOverflow && sp.makeCached != nil && sp.mode != pb.StreamMode_STREAM_MODE_RAW_ONLY {
			rpcCacheSet(ctx, sp.cacheKey, sp.makeCached(
				[]byte(bmpStoreBanner),
				ts,
				&pb.BGPPaths{Paths: allPaths},
				pb.ParserKind_PARSER_KIND_BUILTIN,
				pb.ParseStatus_PARSE_STATUS_OK,
			))
		}
		logRPCOK(tag, "bmp", start, []byte(bmpStoreBanner), parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return nil
	}

	var (
		allPaths      []*pb.BGPPath
		cacheOverflow bool
	)
	raw, cacheable, kind, status, _, err := streamExecParsed(
		ri,
		sp.parseOp,
		sp.mode,
		func(onChunk func(int, []byte) error) error {
			return sp.execStream(ctx, ri, onChunk)
		},
		sendChunk,
		func(ev parse.StreamEvent, canCache bool) error {
			if len(ev.Paths) == 0 {
				return nil
			}
			if rpcCacheClient != nil && sp.cacheKey != "" && canCache && !cacheOverflow {
				allPaths = append(allPaths, ev.Paths...)
				if rpcCacheMaxBytes > 0 && len(allPaths)*256 > rpcCacheMaxBytes {
					cacheOverflow = true
					allPaths = nil
					metrics.RecordRPCCacheStreamOverflow(sp.op)
				}
			} else if !canCache {
				cacheOverflow = true
				allPaths = nil
			}
			return sendBGPPathBatches(ctx, ev.Paths, seenMeta, sendPaths)
		},
	)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), sp.execStage, start, err)
		return execError(err)
	}

	ts := nowPB()
	if err := sendDone(&pb.StreamComplete{
		Timestamp:   ts,
		ParserKind:  kind,
		ParseStatus: status,
	}); err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "stream_send", start, err)
		return err
	}
	if cacheable && !cacheOverflow && sp.cacheKey != "" && sp.makeCached != nil {
		var parsed *pb.BGPPaths
		if status == pb.ParseStatus_PARSE_STATUS_OK {
			parsed = &pb.BGPPaths{Paths: allPaths}
		}
		streamCacheSet(ctx, sp.cacheKey, sp.mode, sp.makeCached(raw, ts, parsed, kind, status))
	}
	logRPCOK(tag, routerTransport(ri), start, raw, parse.Result{Kind: kind, Status: status})
	return nil
}

// BGPRouteStream streams BGP route lookup chunks and batched BGPPath rows.
func (s *LookingGlassService) BGPRouteStream(ctx context.Context, req *pb.BGPRouteStreamRequest, stream lookingglassconnect.LookingGlassServiceBGPRouteStreamServerStream) error {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPRouteStream", rt, nil), "router_lookup", errs.UnknownRouter)
		return errs.UnknownRouter
	}
	target, err := utils.NewIPNetFromProtobufContext(ctx, req.GetTarget(), false)
	if err != nil {
		logRPCError(rpcLogTag("BGPRouteStream", rt, ri), "parse_target", err)
		return errs.IPInvalid
	}
	return s.runBGPPathsStream(ctx, rt, ri, bgpPathsStreamSpec{
		op:        "BGPRouteStream",
		parseOp:   parse.OpBGPRoute,
		mode:      req.GetMode(),
		cacheKey:  bgpRouteCacheKey(rt, target.String()),
		bmpStage:  "bgp_route_stream_bmp_get",
		execStage: "bgp_route_stream_exec",
		bmpStream: func(ctx context.Context, name string, onBatch func([]bmp.RouteInfo) error) error {
			return bmp.StreamBMPRoutesByPrefix(ctx, rpcCacheClient, name, target.String(), onBatch)
		},
		execStream: func(ctx context.Context, ri *utils.RouterInstance, onChunk func(int, []byte) error) error {
			return ri.BGPRouteStream(ctx, target, onChunk)
		},
		sendChunk: func(b []byte) error {
			return stream.Send(&pb.BGPRouteStreamResponse{Event: &pb.BGPRouteStreamResponse_Chunk{Chunk: b}})
		},
		sendPaths: func(p *pb.BGPPaths) error {
			return stream.Send(&pb.BGPRouteStreamResponse{Event: &pb.BGPRouteStreamResponse_Paths{Paths: p}})
		},
		sendDone: func(c *pb.StreamComplete) error {
			return stream.Send(&pb.BGPRouteStreamResponse{Event: &pb.BGPRouteStreamResponse_Complete{Complete: c}})
		},
		newCached: func() proto.Message { return &pb.BGPRouteResponse{} },
		readCached: func(m proto.Message) ([]byte, *timestamppb.Timestamp, *pb.BGPPaths, pb.ParserKind, pb.ParseStatus) {
			r := m.(*pb.BGPRouteResponse)
			return r.GetResult(), r.GetTimestamp(), r.GetParsed(), r.GetParserKind(), r.GetParseStatus()
		},
		makeCached: func(raw []byte, ts *timestamppb.Timestamp, parsed *pb.BGPPaths, kind pb.ParserKind, status pb.ParseStatus) proto.Message {
			return &pb.BGPRouteResponse{Result: raw, Timestamp: ts, Parsed: parsed, ParserKind: kind, ParseStatus: status}
		},
	})
}

// BGPCommunityStream streams standard-community route lookup chunks and batched BGPPath rows.
func (s *LookingGlassService) BGPCommunityStream(ctx context.Context, req *pb.BGPCommunityStreamRequest, stream lookingglassconnect.LookingGlassServiceBGPCommunityStreamServerStream) error {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPCommunityStream", rt, nil), "router_lookup", errs.UnknownRouter)
		return errs.UnknownRouter
	}
	tag := rpcLogTag("BGPCommunityStream", rt, ri)
	community := req.GetCommunity()
	if community == nil {
		logRPCError(tag, "community_nil", errs.OperationUnknown)
		return errs.OperationUnknown
	}
	commStr, err := utils.SanitizeBGPCommunity(community.GetAsn(), community.GetValue())
	if err != nil {
		logRPCError(tag, "sanitize_community", err)
		return err
	}
	return s.runBGPPathsStream(ctx, rt, ri, bgpPathsStreamSpec{
		op:        "BGPCommunityStream",
		parseOp:   parse.OpBGPCommunity,
		mode:      req.GetMode(),
		cacheKey:  bgpCommunityCacheKey(rt, commStr),
		bmpStage:  "bgp_community_stream_bmp_get",
		execStage: "bgp_community_stream_exec",
		bmpStream: func(ctx context.Context, name string, onBatch func([]bmp.RouteInfo) error) error {
			return bmp.StreamBMPRoutesByCommunity(ctx, rpcCacheClient, name, commStr, onBatch)
		},
		execStream: func(ctx context.Context, ri *utils.RouterInstance, onChunk func(int, []byte) error) error {
			return ri.BGPCommunityStream(ctx, commStr, onChunk)
		},
		sendChunk: func(b []byte) error {
			return stream.Send(&pb.BGPCommunityStreamResponse{Event: &pb.BGPCommunityStreamResponse_Chunk{Chunk: b}})
		},
		sendPaths: func(p *pb.BGPPaths) error {
			return stream.Send(&pb.BGPCommunityStreamResponse{Event: &pb.BGPCommunityStreamResponse_Paths{Paths: p}})
		},
		sendDone: func(c *pb.StreamComplete) error {
			return stream.Send(&pb.BGPCommunityStreamResponse{Event: &pb.BGPCommunityStreamResponse_Complete{Complete: c}})
		},
		newCached: func() proto.Message { return &pb.BGPCommunityResponse{} },
		readCached: func(m proto.Message) ([]byte, *timestamppb.Timestamp, *pb.BGPPaths, pb.ParserKind, pb.ParseStatus) {
			r := m.(*pb.BGPCommunityResponse)
			return r.GetResult(), r.GetTimestamp(), r.GetParsed(), r.GetParserKind(), r.GetParseStatus()
		},
		makeCached: func(raw []byte, ts *timestamppb.Timestamp, parsed *pb.BGPPaths, kind pb.ParserKind, status pb.ParseStatus) proto.Message {
			return &pb.BGPCommunityResponse{Result: raw, Timestamp: ts, Parsed: parsed, ParserKind: kind, ParseStatus: status}
		},
	})
}

// BGPLargeCommunityStream streams large-community route lookup chunks and batched BGPPath rows.
func (s *LookingGlassService) BGPLargeCommunityStream(ctx context.Context, req *pb.BGPLargeCommunityStreamRequest, stream lookingglassconnect.LookingGlassServiceBGPLargeCommunityStreamServerStream) error {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPLargeCommunityStream", rt, nil), "router_lookup", errs.UnknownRouter)
		return errs.UnknownRouter
	}
	tag := rpcLogTag("BGPLargeCommunityStream", rt, ri)
	community := req.GetCommunity()
	if community == nil {
		logRPCError(tag, "community_nil", errs.OperationUnknown)
		return errs.OperationUnknown
	}
	lc := utils.SanitizeBGPLargeCommunity(
		community.GetGlobalAdmin(),
		community.GetLocalData1(),
		community.GetLocalData2())
	return s.runBGPPathsStream(ctx, rt, ri, bgpPathsStreamSpec{
		op:        "BGPLargeCommunityStream",
		parseOp:   parse.OpBGPLargeCommunity,
		mode:      req.GetMode(),
		cacheKey:  bgpLargeCommunityCacheKey(rt, lc),
		bmpStage:  "bgp_largecommunity_stream_bmp_get",
		execStage: "bgp_largecommunity_stream_exec",
		bmpStream: func(ctx context.Context, name string, onBatch func([]bmp.RouteInfo) error) error {
			return bmp.StreamBMPRoutesByLargeCommunity(ctx, rpcCacheClient, name, lc, onBatch)
		},
		execStream: func(ctx context.Context, ri *utils.RouterInstance, onChunk func(int, []byte) error) error {
			return ri.BGPLargeCommunityStream(ctx, lc, onChunk)
		},
		sendChunk: func(b []byte) error {
			return stream.Send(&pb.BGPLargeCommunityStreamResponse{Event: &pb.BGPLargeCommunityStreamResponse_Chunk{Chunk: b}})
		},
		sendPaths: func(p *pb.BGPPaths) error {
			return stream.Send(&pb.BGPLargeCommunityStreamResponse{Event: &pb.BGPLargeCommunityStreamResponse_Paths{Paths: p}})
		},
		sendDone: func(c *pb.StreamComplete) error {
			return stream.Send(&pb.BGPLargeCommunityStreamResponse{Event: &pb.BGPLargeCommunityStreamResponse_Complete{Complete: c}})
		},
		newCached: func() proto.Message { return &pb.BGPLargeCommunityResponse{} },
		readCached: func(m proto.Message) ([]byte, *timestamppb.Timestamp, *pb.BGPPaths, pb.ParserKind, pb.ParseStatus) {
			r := m.(*pb.BGPLargeCommunityResponse)
			return r.GetResult(), r.GetTimestamp(), r.GetParsed(), r.GetParserKind(), r.GetParseStatus()
		},
		makeCached: func(raw []byte, ts *timestamppb.Timestamp, parsed *pb.BGPPaths, kind pb.ParserKind, status pb.ParseStatus) proto.Message {
			return &pb.BGPLargeCommunityResponse{Result: raw, Timestamp: ts, Parsed: parsed, ParserKind: kind, ParseStatus: status}
		},
	})
}

// BGPASPathStream streams AS-path regex route lookup chunks and batched BGPPath rows.
func (s *LookingGlassService) BGPASPathStream(ctx context.Context, req *pb.BGPASPathStreamRequest, stream lookingglassconnect.LookingGlassServiceBGPASPathStreamServerStream) error {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPASPathStream", rt, nil), "router_lookup", errs.UnknownRouter)
		return errs.UnknownRouter
	}
	aspath, err := utils.SanitizeASPathRegex(req.GetPattern())
	if err != nil {
		logRPCError(rpcLogTag("BGPASPathStream", rt, ri), "sanitize_aspath", err)
		return err
	}
	return s.runBGPPathsStream(ctx, rt, ri, bgpPathsStreamSpec{
		op:        "BGPASPathStream",
		parseOp:   parse.OpBGPASPath,
		mode:      req.GetMode(),
		cacheKey:  bgpASPathCacheKey(rt, aspath),
		bmpStage:  "bgp_aspath_stream_bmp_get",
		execStage: "bgp_aspath_stream_exec",
		bmpStream: func(ctx context.Context, name string, onBatch func([]bmp.RouteInfo) error) error {
			return bmp.StreamBMPRoutesByASPath(ctx, rpcCacheClient, name, aspath, onBatch)
		},
		execStream: func(ctx context.Context, ri *utils.RouterInstance, onChunk func(int, []byte) error) error {
			return ri.BGPASPathStream(ctx, aspath, onChunk)
		},
		sendChunk: func(b []byte) error {
			return stream.Send(&pb.BGPASPathStreamResponse{Event: &pb.BGPASPathStreamResponse_Chunk{Chunk: b}})
		},
		sendPaths: func(p *pb.BGPPaths) error {
			return stream.Send(&pb.BGPASPathStreamResponse{Event: &pb.BGPASPathStreamResponse_Paths{Paths: p}})
		},
		sendDone: func(c *pb.StreamComplete) error {
			return stream.Send(&pb.BGPASPathStreamResponse{Event: &pb.BGPASPathStreamResponse_Complete{Complete: c}})
		},
		newCached: func() proto.Message { return &pb.BGPASPathResponse{} },
		readCached: func(m proto.Message) ([]byte, *timestamppb.Timestamp, *pb.BGPPaths, pb.ParserKind, pb.ParseStatus) {
			r := m.(*pb.BGPASPathResponse)
			return r.GetResult(), r.GetTimestamp(), r.GetParsed(), r.GetParserKind(), r.GetParseStatus()
		},
		makeCached: func(raw []byte, ts *timestamppb.Timestamp, parsed *pb.BGPPaths, kind pb.ParserKind, status pb.ParseStatus) proto.Message {
			return &pb.BGPASPathResponse{Result: raw, Timestamp: ts, Parsed: parsed, ParserKind: kind, ParseStatus: status}
		},
	})
}

// BGPPeerRoutesStream streams peer-specific routing lookup chunks and batched BGPPath rows.
func (s *LookingGlassService) BGPPeerRoutesStream(ctx context.Context, req *pb.BGPPeerRoutesStreamRequest, stream lookingglassconnect.LookingGlassServiceBGPPeerRoutesStreamServerStream) error {
	rt := req.GetRouterId()
	ri, ok := s.rts.GetByID(rt)
	if !ok {
		logRPCError(rpcLogTag("BGPPeerRoutesStream", rt, nil), "router_lookup", errs.UnknownRouter)
		return errs.UnknownRouter
	}
	tag := rpcLogTag("BGPPeerRoutesStream", rt, ri)
	start := time.Now()
	logRPCStart(tag)

	peerIP := req.GetPeerIp()
	peerName := req.GetPeerName()

	var err error
	if peerName != "" {
		peerName, err = utils.SanitizeBGPPeerName(peerName)
		if err != nil {
			logRPCError(tag, "sanitize_peer_name", err)
			return err
		}
	}
	var scopedPeer bool
	if peerIP != "" {
		addr, err := utils.SanitizePeerIP(peerIP)
		if err != nil {
			logRPCError(tag, "sanitize_peer_ip", err)
			return err
		}
		peerIP = addr.String()
		scopedPeer = addr.Zone() != ""
	}

	qTypeStr := ""
	switch req.GetQueryType() {
	case pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED:
		qTypeStr = "received"
	case pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ACCEPTED:
		qTypeStr = "accepted"
	case pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_REJECTED:
		qTypeStr = "rejected"
	case pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ADVERTISED:
		qTypeStr = "advertised"
	default:
		cerr := connect.NewError(connect.CodeInvalidArgument, "unsupported query type")
		logRPCError(tag, "query_type", cerr)
		return cerr
	}

	limit := int64(req.GetLimit())
	var cursor uint64
	if req.GetPageToken() != "" {
		if c, perr := strconv.ParseUint(req.GetPageToken(), 10, 64); perr == nil {
			cursor = c
		}
	}

	setStreamHeaders(ctx)
	mode := req.GetMode()
	metrics.RecordRPCStreamMode("BGPPeerRoutesStream", streamModeLabel(mode))
	seenMeta := make(map[string]struct{})
	useBMP := !scopedPeer && bmp.IsBMPActive(ctx, rpcCacheClient, ri.Config.Name)
	var cacheKey string
	if useBMP {
		cacheKey = bgpPeerRoutesBMPCacheKey(rt, peerIP, peerName, qTypeStr, cursor, limit)
	} else {
		cacheKey = bgpPeerRoutesSSHCacheKey(rt, peerIP, peerName, qTypeStr)
	}
	var cached pb.BGPPeerRoutesResponse
	if streamCacheGet(ctx, cacheKey, mode, &cached) {
		markCacheHit(ctx)
		if shouldSendCachedRaw(mode, cached.GetParseStatus()) {
			if err := sendRawChunked(cached.GetResult(), func(b []byte) error {
				if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{Event: &pb.BGPPeerRoutesStreamResponse_Chunk{Chunk: b}}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "chunk")
				return nil
			}); err != nil {
				logRPCErrorSource(tag, "cache", "stream_send", start, err)
				return err
			}
		}
		var (
			outKind   pb.ParserKind
			outStatus = pb.ParseStatus_PARSE_STATUS_DISABLED
		)
		if shouldSendCachedStructured(mode) {
			if err := sendBGPPathBatches(ctx, cached.GetParsed().GetPaths(), seenMeta, func(p *pb.BGPPaths) error {
				if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{Event: &pb.BGPPeerRoutesStreamResponse_Paths{Paths: p}}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "paths")
				return nil
			}); err != nil {
				logRPCErrorSource(tag, "cache", "stream_send", start, err)
				return err
			}
			outKind = cached.GetParserKind()
			outStatus = cached.GetParseStatus()
		}
		ts := cached.GetTimestamp()
		if ts == nil {
			ts = nowPB()
		}
		if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{
			Event: &pb.BGPPeerRoutesStreamResponse_Complete{
				Complete: &pb.StreamComplete{
					Timestamp:     ts,
					ParserKind:    outKind,
					ParseStatus:   outStatus,
					NextPageToken: cached.GetNextPageToken(),
				},
			},
		}); err != nil {
			logRPCErrorSource(tag, "cache", "stream_send", start, err)
			return err
		}
		metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "complete")
		logRPCOK(tag, "cache", start, cached.GetResult(), parse.Result{Kind: cached.GetParserKind(), Status: cached.GetParseStatus()})
		return nil
	}

	if useBMP {
		resolvedIP := bmp.ResolveBMPPeerKey(ctx, rpcCacheClient, ri.Config.Name, peerIP, peerName)
		if resolvedIP == "" {
			logRPCErrorSource(tag, "bmp", "peer_routes_bmp_no_ip", start, errors.New("unresolved peer IP under BMP mode"))
			return connect.NewError(connect.CodeInvalidArgument, "peer IP must be provided or resolvable under BMP mode")
		}

		if mode != pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED {
			if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{
				Event: &pb.BGPPeerRoutesStreamResponse_Chunk{Chunk: []byte(bmpStoreBanner)},
			}); err != nil {
				logRPCErrorSource(tag, "bmp", "stream_send", start, err)
				return err
			}
			metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "chunk")
		}

		var (
			allPaths      []*pb.BGPPath
			cacheOverflow bool
		)
		nextCursor, err := bmp.StreamBMPPeerRoutes(ctx, rpcCacheClient, ri.Config.Name, resolvedIP, qTypeStr, cursor, limit, func(batch []bmp.RouteInfo) error {
			if mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
				return nil
			}
			pbPaths := bmpRoutesToProto(batch)
			if rpcCacheClient != nil && cacheKey != "" && !cacheOverflow {
				allPaths = append(allPaths, pbPaths...)
				if rpcCacheMaxBytes > 0 && len(allPaths)*256 > rpcCacheMaxBytes {
					cacheOverflow = true
					allPaths = nil
					metrics.RecordRPCCacheStreamOverflow("BGPPeerRoutesStream")
				}
			}
			return sendBGPPathBatches(ctx, pbPaths, seenMeta, func(p *pb.BGPPaths) error {
				if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{Event: &pb.BGPPeerRoutesStreamResponse_Paths{Paths: p}}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "paths")
				return nil
			})
		})
		if err != nil {
			logRPCErrorSource(tag, "bmp", "peer_routes_stream_bmp_get", start, err)
			return connect.NewError(connect.CodeInternal, "BMP datastore lookup failed")
		}

		nextPageToken := ""
		if limit > 0 && nextCursor != 0 {
			nextPageToken = strconv.FormatUint(nextCursor, 10)
		}
		ts := nowPB()
		kind := pb.ParserKind_PARSER_KIND_BUILTIN
		status := pb.ParseStatus_PARSE_STATUS_OK
		if mode == pb.StreamMode_STREAM_MODE_RAW_ONLY {
			kind = pb.ParserKind_PARSER_KIND_UNSPECIFIED
			status = pb.ParseStatus_PARSE_STATUS_DISABLED
		}
		if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{
			Event: &pb.BGPPeerRoutesStreamResponse_Complete{
				Complete: &pb.StreamComplete{
					Timestamp:     ts,
					ParserKind:    kind,
					ParseStatus:   status,
					NextPageToken: nextPageToken,
				},
			},
		}); err != nil {
			logRPCErrorSource(tag, "bmp", "stream_send", start, err)
			return err
		}
		metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "complete")
		if cacheKey != "" && !cacheOverflow && mode != pb.StreamMode_STREAM_MODE_RAW_ONLY {
			rpcCacheSet(ctx, cacheKey, &pb.BGPPeerRoutesResponse{
				Result:        []byte(bmpStoreBanner),
				Timestamp:     ts,
				Parsed:        &pb.BGPPaths{Paths: allPaths},
				ParserKind:    pb.ParserKind_PARSER_KIND_BUILTIN,
				ParseStatus:   pb.ParseStatus_PARSE_STATUS_OK,
				NextPageToken: nextPageToken,
			})
		}
		logRPCOK(tag, "bmp", start, []byte(bmpStoreBanner), parse.Result{Kind: pb.ParserKind_PARSER_KIND_BUILTIN, Status: pb.ParseStatus_PARSE_STATUS_OK})
		return nil
	}

	opName := parse.OpBGPPeerRoutesReceived
	switch qTypeStr {
	case "accepted":
		opName = parse.OpBGPPeerRoutesAccepted
	case "rejected":
		opName = parse.OpBGPPeerRoutesRejected
	case "advertised":
		opName = parse.OpBGPPeerRoutesAdvertised
	}

	var (
		allPaths      []*pb.BGPPath
		cacheOverflow bool
	)
	raw, cacheable, kind, status, _, err := streamExecParsed(
		ri,
		opName,
		mode,
		func(onChunk func(int, []byte) error) error {
			return ri.BGPPeerRoutesStream(ctx, peerIP, peerName, qTypeStr, onChunk)
		},
		func(b []byte) error {
			if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{Event: &pb.BGPPeerRoutesStreamResponse_Chunk{Chunk: b}}); err != nil {
				return err
			}
			metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "chunk")
			return nil
		},
		func(ev parse.StreamEvent, canCache bool) error {
			if len(ev.Paths) == 0 {
				return nil
			}
			if rpcCacheClient != nil && cacheKey != "" && canCache && !cacheOverflow {
				allPaths = append(allPaths, ev.Paths...)
				if rpcCacheMaxBytes > 0 && len(allPaths)*256 > rpcCacheMaxBytes {
					cacheOverflow = true
					allPaths = nil
					metrics.RecordRPCCacheStreamOverflow("BGPPeerRoutesStream")
				}
			} else if !canCache {
				cacheOverflow = true
				allPaths = nil
			}
			return sendBGPPathBatches(ctx, ev.Paths, seenMeta, func(p *pb.BGPPaths) error {
				if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{Event: &pb.BGPPeerRoutesStreamResponse_Paths{Paths: p}}); err != nil {
					return err
				}
				metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "paths")
				return nil
			})
		},
	)
	if err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "peer_routes_stream_exec", start, err)
		return execError(err)
	}

	ts := nowPB()
	if err := stream.Send(&pb.BGPPeerRoutesStreamResponse{
		Event: &pb.BGPPeerRoutesStreamResponse_Complete{
			Complete: &pb.StreamComplete{
				Timestamp:   ts,
				ParserKind:  kind,
				ParseStatus: status,
			},
		},
	}); err != nil {
		logRPCErrorSource(tag, routerTransport(ri), "stream_send", start, err)
		return err
	}
	metrics.RecordRPCStreamMessage("BGPPeerRoutesStream", "complete")
	if cacheable && !cacheOverflow && cacheKey != "" {
		var parsed *pb.BGPPaths
		if status == pb.ParseStatus_PARSE_STATUS_OK {
			parsed = &pb.BGPPaths{Paths: allPaths}
		}
		streamCacheSet(ctx, cacheKey, mode, &pb.BGPPeerRoutesResponse{
			Result:      raw,
			Timestamp:   ts,
			Parsed:      parsed,
			ParserKind:  kind,
			ParseStatus: status,
		})
	}
	logRPCOK(tag, routerTransport(ri), start, raw, parse.Result{Kind: kind, Status: status})
	return nil
}
