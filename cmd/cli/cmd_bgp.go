package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	"github.com/spf13/cobra"
)

// newBGPCmd builds the `bgp` parent command.
func newBGPCmd() *cobra.Command {
	bgp := &cobra.Command{
		Use:   "bgp",
		Short: "BGP query commands (route, community, aspath, summary, peer-routes)",
		Example: strings.Trim(`
  lg-cli bgp summary as203038 rt1.sto1 --down
  lg-cli bgp route as203038 rt1.sto1 8.8.8.0/24 --best-only
  lg-cli bgp community as203038 all 65535:666
`, "\n"),
	}
	bgp.AddCommand(
		newBGPSummaryCmd(),
		newBGPRouteCmd(),
		newBGPCommunityCmd(),
		newBGPASPathCmd(),
		newBGPPeerRoutesCmd(),
	)
	return bgp
}

type bgpSummaryFilter struct {
	query           string
	establishedOnly bool
	downOnly        bool
}

func (f bgpSummaryFilter) matches(p *pb.BGPPeer) bool {
	if f.establishedOnly || f.downOnly {
		base, _, _ := strings.Cut(p.GetState(), "(")
		isEst := strings.EqualFold(strings.TrimSpace(base), "established")
		if f.establishedOnly && !isEst {
			return false
		}
		if f.downOnly && isEst {
			return false
		}
	}
	q := strings.ToLower(strings.TrimSpace(f.query))
	if q == "" {
		return true
	}
	return strings.Contains(strings.ToLower(p.GetPeerIp()), q) ||
		strings.Contains(strconv.FormatUint(uint64(p.GetPeerAsn()), 10), q) ||
		strings.Contains(strings.ToLower(p.GetDescription()), q) ||
		strings.Contains(strings.ToLower(p.GetState()), q) ||
		strings.Contains(strings.ToLower(p.GetStateDetail()), q)
}

func filterBGPPeers(peers []*pb.BGPPeer, f bgpSummaryFilter) []*pb.BGPPeer {
	if f.query == "" && !f.establishedOnly && !f.downOnly {
		return peers
	}
	out := make([]*pb.BGPPeer, 0, len(peers))
	for _, p := range peers {
		if f.matches(p) {
			out = append(out, p)
		}
	}
	return out
}

type bgpPathFilter struct {
	query    string
	bestOnly bool
}

func (f bgpPathFilter) matches(p *pb.BGPPath, meta map[string]*pb.BGPCommunityMeta) bool {
	if f.bestOnly && !p.GetBest() {
		return false
	}
	q := strings.ToLower(strings.TrimSpace(f.query))
	if q == "" {
		return true
	}
	if strings.Contains(strings.ToLower(p.GetPrefix()), q) ||
		strings.Contains(strings.ToLower(p.GetNexthop()), q) ||
		strings.Contains(strings.ToLower(p.GetPeerIp()), q) ||
		(p.GetPeerAsn() != 0 && strings.Contains(strconv.FormatUint(uint64(p.GetPeerAsn()), 10), q)) {
		return true
	}
	for _, asn := range p.GetAsPath() {
		if strings.Contains(strconv.FormatUint(uint64(asn), 10), q) {
			return true
		}
	}
	for _, c := range append(append([]string(nil), p.GetCommunities()...), p.GetLargeCommunities()...) {
		if strings.Contains(strings.ToLower(c), q) {
			return true
		}
		if meta != nil {
			if m := meta[c]; m != nil {
				if strings.Contains(strings.ToLower(m.GetDisplayLabel()), q) ||
					strings.Contains(strings.ToLower(m.GetName()), q) {
					return true
				}
			}
		}
	}
	return false
}

func filterBGPPaths(paths []*pb.BGPPath, meta map[string]*pb.BGPCommunityMeta, f bgpPathFilter) []*pb.BGPPath {
	if f.query == "" && !f.bestOnly {
		return paths
	}
	out := make([]*pb.BGPPath, 0, len(paths))
	for _, p := range paths {
		if f.matches(p, meta) {
			out = append(out, p)
		}
	}
	return out
}

// newBGPSummaryCmd builds the `bgp summary` subcommand.
func newBGPSummaryCmd() *cobra.Command {
	var filter bgpSummaryFilter

	cmd := &cobra.Command{
		Use:   "summary [<instance>] <router>",
		Short: "Show BGP neighbour summary on one or more routers",
		Example: strings.Trim(`
  lg-cli bgp summary as203038 rt1.sto1
  lg-cli bgp summary as203038 rt1.sto1 --down
  lg-cli -i as203038 bgp summary all --filter 174
`, "\n"),
		Args:              cobra.RangeArgs(1, 2),
		ValidArgsFunction: completeInstanceAndRouter(false),
		RunE: func(cmd *cobra.Command, args []string) error {
			if filter.establishedOnly && filter.downOnly {
				return fmt.Errorf("--established and --down are mutually exclusive")
			}
			instanceArg, rest, err := resolveInstanceArg(args, 1)
			if err != nil {
				return err
			}
			routerArg := rest[0]

			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, instanceArg)
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			targets, err := resolveRouters(resolveCtx, client, lg.URL, routerArg)
			resolveCancel()
			if err != nil {
				return err
			}

			streamCtx, streamCancel := streamBaseContext()
			defer streamCancel()
			if len(targets) == 1 {
				return execBGPSummaryFiltered(streamCtx, client, targets[0].GetId(), filter)
			}
			return execMultiRouter(streamCtx, targets, func(c context.Context, rt *pb.Router) collectedOpResult {
				return fetchBGPSummaryResult(c, client, rt.GetId(), filter)
			})
		},
	}

	cmd.Flags().StringVar(&filter.query, "filter", "", "filter peers by IP, ASN, description, or state")
	cmd.Flags().BoolVar(&filter.establishedOnly, "established", false, "show only established BGP sessions")
	cmd.Flags().BoolVar(&filter.downOnly, "down", false, "show only non-established BGP sessions")
	return cmd
}

func execBGPSummary(ctx context.Context, client lookingglassconnect.LookingGlassServiceClient, routerID int64) error {
	return execBGPSummaryFiltered(ctx, client, routerID, bgpSummaryFilter{})
}

func fetchBGPSummaryResult(
	ctx context.Context,
	client lookingglassconnect.LookingGlassServiceClient,
	routerID int64,
	filter bgpSummaryFilter,
) collectedOpResult {
	rawBuf := newBoundedRawBuffer(opts.Output == "json")
	var (
		peers    []*pb.BGPPeer
		complete *pb.BGPSummaryStreamComplete
	)
	err := streamWithRetry(
		ctx,
		func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPSummaryStreamClientStream, error) {
			return client.BGPSummaryStream(c, &pb.BGPSummaryStreamRequest{
				RouterId: routerID,
				Mode:     cliStreamMode(),
			})
		},
		func(st lookingglassconnect.LookingGlassServiceBGPSummaryStreamClientStream, touch func()) (bool, error) {
			gotAny := false
			for {
				msg, rerr := st.Receive()
				if rerr != nil {
					return gotAny, rerr
				}
				touch()
				gotAny = true
				if c := msg.GetChunk(); len(c) > 0 {
					rawBuf.write(c)
				}
				if p := msg.GetPeers(); p != nil {
					batch := p.GetPeers()
					if len(batch) > 0 && opts.Output != "json" {
						rawBuf.discard()
					}
					peers = append(peers, batch...)
				}
				if comp := msg.GetComplete(); comp != nil {
					complete = comp
				}
			}
		},
	)
	if err != nil {
		if connect.CodeOf(err) == connect.CodeUnimplemented {
			resp, uerr := callWithRetry(ctx, &pb.BGPSummaryRequest{
				RouterId: routerID,
			}, client.BGPSummary)
			if uerr != nil {
				return collectedOpResult{Err: uerr}
			}
			var parsed any
			if resp.GetParsed() != nil {
				p := resp.GetParsed()
				p.Peers = filterBGPPeers(p.GetPeers(), filter)
				parsed = p
			}
			return collectedOpResult{
				Raw:         string(resp.GetResult()),
				Timestamp:   resp.GetTimestamp().AsTime(),
				Parsed:      parsed,
				ParserKind:  resp.GetParserKind(),
				ParseStatus: resp.GetParseStatus(),
			}
		}
		return collectedOpResult{Err: err}
	}
	var (
		ts     time.Time
		parsed any
		kind   pb.ParserKind
		status pb.ParseStatus
	)
	if complete != nil {
		if complete.GetTimestamp() != nil {
			ts = complete.GetTimestamp().AsTime()
		}
		kind = complete.GetParserKind()
		status = complete.GetParseStatus()
		if status == pb.ParseStatus_PARSE_STATUS_OK {
			parsed = &pb.BGPSummaryParsed{
				LocalAsn: complete.GetLocalAsn(),
				RouterId: complete.GetRouterId(),
				Peers:    filterBGPPeers(peers, filter),
			}
		}
	}
	return collectedOpResult{
		Raw:         rawBuf.string(),
		Timestamp:   ts,
		Parsed:      parsed,
		ParserKind:  kind,
		ParseStatus: status,
	}
}

func execBGPSummaryFiltered(
	ctx context.Context,
	client lookingglassconnect.LookingGlassServiceClient,
	routerID int64,
	filter bgpSummaryFilter,
) error {
	rawBuf := newBoundedRawBuffer(opts.Output == "json")
	var (
		peers         []*pb.BGPPeer
		complete      *pb.BGPSummaryStreamComplete
		emittedNDJSON bool
		peerCount     int
	)
	ndjsonEnc := json.NewEncoder(os.Stdout)

	spin := newSpinner("Querying BGP summary…")
	defer spin.Stop()

	err := streamWithRetry(
		ctx,
		func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPSummaryStreamClientStream, error) {
			return client.BGPSummaryStream(c, &pb.BGPSummaryStreamRequest{
				RouterId: routerID,
				Mode:     cliStreamMode(),
			})
		},
		func(st lookingglassconnect.LookingGlassServiceBGPSummaryStreamClientStream, touch func()) (bool, error) {
			gotAny := false
			for {
				msg, rerr := st.Receive()
				if rerr != nil {
					return gotAny, rerr
				}
				touch()
				gotAny = true
				if c := msg.GetChunk(); len(c) > 0 {
					if opts.Output == "raw" {
						spin.Stop()
						if _, werr := os.Stdout.Write(c); werr != nil {
							return gotAny, werr
						}
					} else {
						rawBuf.write(c)
					}
				}
				if p := msg.GetPeers(); p != nil {
					batch := p.GetPeers()
					if len(batch) > 0 {
						rawBuf.discard()
					}
					peerCount += len(batch)
					if opts.Output == "ndjson" {
						for _, peer := range filterBGPPeers(batch, filter) {
							if werr := ndjsonEnc.Encode(peer); werr != nil {
								return gotAny, werr
							}
							emittedNDJSON = true
						}
					} else {
						peers = append(peers, batch...)
						spin.Update(fmt.Sprintf("Streaming BGP summary… %d peers", peerCount))
					}
				}
				if comp := msg.GetComplete(); comp != nil {
					complete = comp
				}
			}
		},
	)
	spin.Stop()
	if err != nil {
		if connect.CodeOf(err) == connect.CodeUnimplemented {
			resp, uerr := callWithRetry(ctx, &pb.BGPSummaryRequest{
				RouterId: routerID,
			}, client.BGPSummary)
			if uerr != nil {
				return uerr
			}
			var parsed any
			if resp.GetParsed() != nil {
				p := resp.GetParsed()
				p.Peers = filterBGPPeers(p.GetPeers(), filter)
				parsed = p
			}
			return printParsedResult(
				string(resp.GetResult()), resp.GetTimestamp().AsTime(),
				parsed, resp.GetParserKind(), resp.GetParseStatus())
		}
		return err
	}
	if opts.Output == "raw" {
		return nil
	}
	if opts.Output == "ndjson" && emittedNDJSON {
		return nil
	}
	var (
		ts     time.Time
		parsed any
		kind   pb.ParserKind
		status pb.ParseStatus
	)
	if complete != nil {
		if complete.GetTimestamp() != nil {
			ts = complete.GetTimestamp().AsTime()
		}
		kind = complete.GetParserKind()
		status = complete.GetParseStatus()
		if status == pb.ParseStatus_PARSE_STATUS_OK {
			parsed = &pb.BGPSummaryParsed{
				LocalAsn: complete.GetLocalAsn(),
				RouterId: complete.GetRouterId(),
				Peers:    filterBGPPeers(peers, filter),
			}
		}
	}
	return printParsedResult(rawBuf.string(), ts, parsed, kind, status)
}

type bgpPathsStreamMsg interface {
	GetChunk() []byte
	GetPaths() *pb.BGPPaths
	GetComplete() *pb.StreamComplete
}

type bgpPathsStreamClient[M bgpPathsStreamMsg] interface {
	Close() error
	Receive() (M, error)
}

func fetchBGPPathsResult[S bgpPathsStreamClient[M], M bgpPathsStreamMsg](
	ctx context.Context,
	open func(context.Context) (S, error),
	fallback func() collectedOpResult,
	filter bgpPathFilter,
) collectedOpResult {
	rawBuf := newBoundedRawBuffer(opts.Output == "json")
	var (
		allPaths []*pb.BGPPath
		allMeta  map[string]*pb.BGPCommunityMeta
		complete *pb.StreamComplete
	)
	err := streamWithRetry(ctx, open, func(st S, touch func()) (bool, error) {
		gotAny := false
		for {
			msg, rerr := st.Receive()
			if rerr != nil {
				return gotAny, rerr
			}
			touch()
			gotAny = true
			if c := msg.GetChunk(); len(c) > 0 {
				rawBuf.write(c)
			}
			if p := msg.GetPaths(); p != nil {
				batch := p.GetPaths()
				if len(batch) > 0 && opts.Output != "json" {
					rawBuf.discard()
				}
				allPaths = append(allPaths, batch...)
				for k, v := range p.GetCommunityMetadata() {
					if allMeta == nil {
						allMeta = make(map[string]*pb.BGPCommunityMeta)
					}
					allMeta[k] = v
				}
			}
			if comp := msg.GetComplete(); comp != nil {
				complete = comp
			}
		}
	})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeUnimplemented && fallback != nil {
			res := fallback()
			if p, ok := res.Parsed.(*pb.BGPPaths); ok && p != nil {
				p.Paths = filterBGPPaths(p.GetPaths(), p.GetCommunityMetadata(), filter)
			}
			return res
		}
		return collectedOpResult{Err: err}
	}
	var (
		ts     time.Time
		parsed any
		kind   pb.ParserKind
		status pb.ParseStatus
	)
	if complete != nil {
		if complete.GetTimestamp() != nil {
			ts = complete.GetTimestamp().AsTime()
		}
		kind = complete.GetParserKind()
		status = complete.GetParseStatus()
		if status == pb.ParseStatus_PARSE_STATUS_OK {
			parsed = &pb.BGPPaths{
				Paths:             filterBGPPaths(allPaths, allMeta, filter),
				CommunityMetadata: allMeta,
			}
		}
	}
	return collectedOpResult{
		Raw:         rawBuf.string(),
		Timestamp:   ts,
		Parsed:      parsed,
		ParserKind:  kind,
		ParseStatus: status,
	}
}

func execBGPPathsStream[S bgpPathsStreamClient[M], M bgpPathsStreamMsg](
	ctx context.Context,
	open func(context.Context) (S, error),
	fallback func() error,
) error {
	return execBGPPathsStreamFiltered(ctx, open, fallback, bgpPathFilter{})
}

func execBGPPathsStreamFiltered[S bgpPathsStreamClient[M], M bgpPathsStreamMsg](
	ctx context.Context,
	open func(context.Context) (S, error),
	fallback func() error,
	filter bgpPathFilter,
) error {
	rawBuf := newBoundedRawBuffer(opts.Output == "json")
	var (
		allPaths      []*pb.BGPPath
		allMeta       map[string]*pb.BGPCommunityMeta
		complete      *pb.StreamComplete
		emittedNDJSON bool
		pathCount     int
	)
	ndjsonEnc := json.NewEncoder(os.Stdout)

	spin := newSpinner("Querying BGP paths…")
	defer spin.Stop()

	err := streamWithRetry(ctx, open, func(st S, touch func()) (bool, error) {
		gotAny := false
		for {
			msg, rerr := st.Receive()
			if rerr != nil {
				return gotAny, rerr
			}
			touch()
			gotAny = true
			if c := msg.GetChunk(); len(c) > 0 {
				if opts.Output == "raw" {
					spin.Stop()
					if _, werr := os.Stdout.Write(c); werr != nil {
						return gotAny, werr
					}
				} else {
					rawBuf.write(c)
				}
			}
			if p := msg.GetPaths(); p != nil {
				batch := p.GetPaths()
				if len(batch) > 0 {
					rawBuf.discard()
				}
				pathCount += len(batch)
				if opts.Output == "ndjson" {
					for _, path := range filterBGPPaths(batch, p.GetCommunityMetadata(), filter) {
						if werr := ndjsonEnc.Encode(path); werr != nil {
							return gotAny, werr
						}
						emittedNDJSON = true
					}
				} else {
					allPaths = append(allPaths, batch...)
					if opts.Output != "raw" {
						for k, v := range p.GetCommunityMetadata() {
							if allMeta == nil {
								allMeta = make(map[string]*pb.BGPCommunityMeta)
							}
							allMeta[k] = v
						}
					}
					spin.Update(fmt.Sprintf("Streaming BGP paths… %d paths", pathCount))
				}
			}
			if comp := msg.GetComplete(); comp != nil {
				complete = comp
			}
		}
	})
	spin.Stop()
	if err != nil {
		if connect.CodeOf(err) == connect.CodeUnimplemented && fallback != nil {
			return fallback()
		}
		return err
	}
	if opts.Output == "raw" {
		return nil
	}
	if opts.Output == "ndjson" && emittedNDJSON {
		return nil
	}
	var (
		ts     time.Time
		parsed any
		kind   pb.ParserKind
		status pb.ParseStatus
	)
	if complete != nil {
		if complete.GetTimestamp() != nil {
			ts = complete.GetTimestamp().AsTime()
		}
		kind = complete.GetParserKind()
		status = complete.GetParseStatus()
		if status == pb.ParseStatus_PARSE_STATUS_OK {
			parsed = &pb.BGPPaths{
				Paths:             filterBGPPaths(allPaths, allMeta, filter),
				CommunityMetadata: allMeta,
			}
		}
	}
	return printParsedResult(rawBuf.string(), ts, parsed, kind, status)
}

func addBGPPathFilterFlags(cmd *cobra.Command, f *bgpPathFilter) {
	cmd.Flags().StringVar(&f.query, "filter", "", "filter paths by prefix, next-hop, ASN, or community")
	cmd.Flags().BoolVar(&f.bestOnly, "best-only", false, "show only best BGP paths")
}

// newBGPPeerRoutesCmd builds the `bgp peer-routes` subcommand.
func newBGPPeerRoutesCmd() *cobra.Command {
	var (
		qType    string
		peerName string
		filter   bgpPathFilter
	)

	cmd := &cobra.Command{
		Use:   "peer-routes [<instance>] <router> <peer_ip>",
		Short: "Show BGP routes on a per-peer session basis (received, accepted, rejected, advertised)",
		Example: strings.Trim(`
  lg-cli bgp peer-routes as203038 rt1.sto1 192.0.2.1 --type=received
  lg-cli bgp peer-routes as203038 rt1.sto1 192.0.2.1 -t accepted -n peer_100 --best-only
`, "\n"),
		Args:              cobra.RangeArgs(2, 3),
		ValidArgsFunction: completeInstanceAndRouter(true),
		RunE: func(cmd *cobra.Command, args []string) error {
			instanceArg, rest, err := resolveInstanceArg(args, 2)
			if err != nil {
				return err
			}
			routerArg, peerIP := rest[0], rest[1]

			var qt pb.PeerRouteQueryType
			switch strings.ToLower(qType) {
			case "received":
				qt = pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED
			case "accepted":
				qt = pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ACCEPTED
			case "rejected":
				qt = pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_REJECTED
			case "advertised":
				qt = pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ADVERTISED
			default:
				return fmt.Errorf("unsupported query type: %s (must be received, accepted, rejected, or advertised)", qType)
			}

			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, instanceArg)
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			targets, err := resolveRouters(resolveCtx, client, lg.URL, routerArg)
			resolveCancel()
			if err != nil {
				return err
			}

			unaryFallback := func(c context.Context, routerID int64) (*pb.BGPPeerRoutesResponse, *pb.BGPPaths, error) {
				var (
					first     *pb.BGPPeerRoutesResponse
					allPaths  []*pb.BGPPath
					allMeta   map[string]*pb.BGPCommunityMeta
					pageToken string
				)
				for {
					resp, uerr := callWithRetry(c, &pb.BGPPeerRoutesRequest{
						RouterId:  routerID,
						PeerIp:    peerIP,
						PeerName:  peerName,
						QueryType: qt,
						Limit:     2000,
						PageToken: pageToken,
					}, client.BGPPeerRoutes)
					if uerr != nil {
						return nil, nil, uerr
					}
					if first == nil {
						first = resp
					}
					if resp.GetParsed() != nil {
						allPaths = append(allPaths, resp.GetParsed().GetPaths()...)
						for k, v := range resp.GetParsed().GetCommunityMetadata() {
							if allMeta == nil {
								allMeta = make(map[string]*pb.BGPCommunityMeta)
							}
							allMeta[k] = v
						}
					}
					next := resp.GetNextPageToken()
					if next == "" || next == pageToken {
						break
					}
					pageToken = next
				}
				var parsed *pb.BGPPaths
				if first.GetParsed() != nil {
					parsed = &pb.BGPPaths{
						Paths:             filterBGPPaths(allPaths, allMeta, filter),
						CommunityMetadata: allMeta,
					}
				}
				return first, parsed, nil
			}

			streamCtx, streamCancel := streamBaseContext()
			defer streamCancel()
			if len(targets) == 1 {
				routerID := targets[0].GetId()
				return execBGPPathsStreamFiltered(
					streamCtx,
					func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPPeerRoutesStreamClientStream, error) {
						return client.BGPPeerRoutesStream(c, &pb.BGPPeerRoutesStreamRequest{
							RouterId:  routerID,
							PeerIp:    peerIP,
							PeerName:  peerName,
							QueryType: qt,
							Mode:      cliStreamMode(),
						})
					},
					func() error {
						first, parsed, uerr := unaryFallback(streamCtx, routerID)
						if uerr != nil {
							return uerr
						}
						var parsedAny any
						if parsed != nil {
							parsedAny = parsed
						}
						return printParsedResult(
							string(first.GetResult()), first.GetTimestamp().AsTime(),
							parsedAny, first.GetParserKind(), first.GetParseStatus())
					},
					filter,
				)
			}
			return execMultiRouter(streamCtx, targets, func(c context.Context, rt *pb.Router) collectedOpResult {
				routerID := rt.GetId()
				return fetchBGPPathsResult(
					c,
					func(sc context.Context) (lookingglassconnect.LookingGlassServiceBGPPeerRoutesStreamClientStream, error) {
						return client.BGPPeerRoutesStream(sc, &pb.BGPPeerRoutesStreamRequest{
							RouterId:  routerID,
							PeerIp:    peerIP,
							PeerName:  peerName,
							QueryType: qt,
							Mode:      cliStreamMode(),
						})
					},
					func() collectedOpResult {
						first, parsed, uerr := unaryFallback(c, routerID)
						if uerr != nil {
							return collectedOpResult{Err: uerr}
						}
						var parsedAny any
						if parsed != nil {
							parsedAny = parsed
						}
						return collectedOpResult{
							Raw:         string(first.GetResult()),
							Timestamp:   first.GetTimestamp().AsTime(),
							Parsed:      parsedAny,
							ParserKind:  first.GetParserKind(),
							ParseStatus: first.GetParseStatus(),
						}
					},
					filter,
				)
			})
		},
	}

	cmd.Flags().StringVarP(&qType, "type", "t", "received", "Peer route query type (received, accepted, rejected, advertised)")
	cmd.Flags().StringVarP(&peerName, "name", "n", "", "Administrative peer session name (used for name-based routers like BIRD)")
	addBGPPathFilterFlags(cmd, &filter)
	_ = cmd.RegisterFlagCompletionFunc("type", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{"received", "accepted", "rejected", "advertised"}, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

// newBGPRouteCmd builds the `bgp route` subcommand.
func newBGPRouteCmd() *cobra.Command {
	var filter bgpPathFilter

	cmd := &cobra.Command{
		Use:   "route [<instance>] <router> <prefix>",
		Short: "Look up a BGP route by prefix",
		Long:  "Look up the BGP route(s) for <prefix> on the chosen router(s). <prefix> can be an IPv4 or IPv6 address or CIDR (e.g. 8.8.8.0/24, 2001:db8::/32).",
		Example: strings.Trim(`
  lg-cli bgp route as203038 rt1.sto1 8.8.8.0/24
  lg-cli bgp route as203038 all 1.1.1.0/24 --best-only
`, "\n"),
		Args:              cobra.RangeArgs(2, 3),
		ValidArgsFunction: completeInstanceAndRouter(true),
		RunE: func(cmd *cobra.Command, args []string) error {
			instanceArg, rest, err := resolveInstanceArg(args, 2)
			if err != nil {
				return err
			}
			routerArg, prefix := rest[0], rest[1]

			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, instanceArg)
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			targets, err := resolveRouters(resolveCtx, client, lg.URL, routerArg)
			resolveCancel()
			if err != nil {
				return err
			}

			streamCtx, streamCancel := streamBaseContext()
			defer streamCancel()
			if len(targets) == 1 {
				routerID := targets[0].GetId()
				return execBGPPathsStreamFiltered(
					streamCtx,
					func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPRouteStreamClientStream, error) {
						return client.BGPRouteStream(c, &pb.BGPRouteStreamRequest{
							RouterId: routerID,
							Target:   prefix,
							Mode:     cliStreamMode(),
						})
					},
					func() error {
						resp, uerr := callWithRetry(streamCtx, &pb.BGPRouteRequest{
							RouterId: routerID,
							Target:   prefix,
						}, client.BGPRoute)
						if uerr != nil {
							return uerr
						}
						var parsed any
						if resp.GetParsed() != nil {
							p := resp.GetParsed()
							p.Paths = filterBGPPaths(p.GetPaths(), p.GetCommunityMetadata(), filter)
							parsed = p
						}
						return printParsedResult(
							string(resp.GetResult()), resp.GetTimestamp().AsTime(),
							parsed, resp.GetParserKind(), resp.GetParseStatus())
					},
					filter,
				)
			}
			return execMultiRouter(streamCtx, targets, func(c context.Context, rt *pb.Router) collectedOpResult {
				routerID := rt.GetId()
				return fetchBGPPathsResult(
					c,
					func(sc context.Context) (lookingglassconnect.LookingGlassServiceBGPRouteStreamClientStream, error) {
						return client.BGPRouteStream(sc, &pb.BGPRouteStreamRequest{
							RouterId: routerID,
							Target:   prefix,
							Mode:     cliStreamMode(),
						})
					},
					func() collectedOpResult {
						resp, uerr := callWithRetry(c, &pb.BGPRouteRequest{
							RouterId: routerID,
							Target:   prefix,
						}, client.BGPRoute)
						if uerr != nil {
							return collectedOpResult{Err: uerr}
						}
						var parsed any
						if resp.GetParsed() != nil {
							parsed = resp.GetParsed()
						}
						return collectedOpResult{
							Raw:         string(resp.GetResult()),
							Timestamp:   resp.GetTimestamp().AsTime(),
							Parsed:      parsed,
							ParserKind:  resp.GetParserKind(),
							ParseStatus: resp.GetParseStatus(),
						}
					},
					filter,
				)
			})
		},
	}

	addBGPPathFilterFlags(cmd, &filter)
	return cmd
}

// newBGPCommunityCmd builds the `bgp community` subcommand.
func newBGPCommunityCmd() *cobra.Command {
	var filter bgpPathFilter

	cmd := &cobra.Command{
		Use:   "community [<instance>] <router> <community>",
		Short: "Look up BGP routes by community",
		Long: strings.TrimSpace(`
Look up BGP routes tagged with <community>. The format is auto-detected
from the number of colon-separated fields:

  ASN:VALUE                 — standard community (RFC 1997)
  GLOBAL:LOCAL1:LOCAL2      — large community  (RFC 8092)
`),
		Example: strings.Trim(`
  lg-cli bgp community as203038 rt1.sto1 65000:100
  lg-cli bgp community as203038 all 214503:8:3607
`, "\n"),
		Args:              cobra.RangeArgs(2, 3),
		ValidArgsFunction: completeInstanceAndRouter(true),
		RunE: func(cmd *cobra.Command, args []string) error {
			instanceArg, rest, err := resolveInstanceArg(args, 2)
			if err != nil {
				return err
			}
			routerArg, commArg := rest[0], rest[1]

			parts := strings.Split(commArg, ":")
			if len(parts) != 2 && len(parts) != 3 {
				return fmt.Errorf(
					"invalid community %q: expected ASN:VALUE (standard) or GLOBAL:LOCAL1:LOCAL2 (large)",
					commArg)
			}

			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, instanceArg)
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			targets, err := resolveRouters(resolveCtx, client, lg.URL, routerArg)
			resolveCancel()
			if err != nil {
				return err
			}

			switch len(parts) {
			case 2:
				asn, err := strconv.ParseInt(parts[0], 10, 32)
				if err != nil {
					return fmt.Errorf("invalid community ASN %q: %w", parts[0], err)
				}
				val, err := strconv.ParseInt(parts[1], 10, 32)
				if err != nil {
					return fmt.Errorf("invalid community value %q: %w", parts[1], err)
				}
				streamCtx, streamCancel := streamBaseContext()
				defer streamCancel()
				if len(targets) == 1 {
					routerID := targets[0].GetId()
					return execBGPPathsStreamFiltered(
						streamCtx,
						func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPCommunityStreamClientStream, error) {
							return client.BGPCommunityStream(c, &pb.BGPCommunityStreamRequest{
								RouterId: routerID,
								Community: &pb.BGPCommunity{
									Asn:   int32(asn),
									Value: int32(val),
								},
								Mode: cliStreamMode(),
							})
						},
						func() error {
							resp, uerr := callWithRetry(streamCtx, &pb.BGPCommunityRequest{
								RouterId: routerID,
								Community: &pb.BGPCommunity{
									Asn:   int32(asn),
									Value: int32(val),
								},
							}, client.BGPCommunity)
							if uerr != nil {
								return uerr
							}
							var parsed any
							if resp.GetParsed() != nil {
								p := resp.GetParsed()
								p.Paths = filterBGPPaths(p.GetPaths(), p.GetCommunityMetadata(), filter)
								parsed = p
							}
							return printParsedResult(
								string(resp.GetResult()), resp.GetTimestamp().AsTime(),
								parsed, resp.GetParserKind(), resp.GetParseStatus())
						},
						filter,
					)
				}
				return execMultiRouter(streamCtx, targets, func(c context.Context, rt *pb.Router) collectedOpResult {
					routerID := rt.GetId()
					return fetchBGPPathsResult(
						c,
						func(sc context.Context) (lookingglassconnect.LookingGlassServiceBGPCommunityStreamClientStream, error) {
							return client.BGPCommunityStream(sc, &pb.BGPCommunityStreamRequest{
								RouterId: routerID,
								Community: &pb.BGPCommunity{
									Asn:   int32(asn),
									Value: int32(val),
								},
								Mode: cliStreamMode(),
							})
						},
						func() collectedOpResult {
							resp, uerr := callWithRetry(c, &pb.BGPCommunityRequest{
								RouterId: routerID,
								Community: &pb.BGPCommunity{
									Asn:   int32(asn),
									Value: int32(val),
								},
							}, client.BGPCommunity)
							if uerr != nil {
								return collectedOpResult{Err: uerr}
							}
							var parsed any
							if resp.GetParsed() != nil {
								parsed = resp.GetParsed()
							}
							return collectedOpResult{
								Raw:         string(resp.GetResult()),
								Timestamp:   resp.GetTimestamp().AsTime(),
								Parsed:      parsed,
								ParserKind:  resp.GetParserKind(),
								ParseStatus: resp.GetParseStatus(),
							}
						},
						filter,
					)
				})

			default: // len(parts) == 3
				global, err := strconv.ParseUint(parts[0], 10, 32)
				if err != nil {
					return fmt.Errorf("invalid large-community global %q: %w", parts[0], err)
				}
				local1, err := strconv.ParseUint(parts[1], 10, 32)
				if err != nil {
					return fmt.Errorf("invalid large-community local1 %q: %w", parts[1], err)
				}
				local2, err := strconv.ParseUint(parts[2], 10, 32)
				if err != nil {
					return fmt.Errorf("invalid large-community local2 %q: %w", parts[2], err)
				}
				streamCtx, streamCancel := streamBaseContext()
				defer streamCancel()
				if len(targets) == 1 {
					routerID := targets[0].GetId()
					return execBGPPathsStreamFiltered(
						streamCtx,
						func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPLargeCommunityStreamClientStream, error) {
							return client.BGPLargeCommunityStream(c, &pb.BGPLargeCommunityStreamRequest{
								RouterId: routerID,
								Community: &pb.BGPLargeCommunity{
									GlobalAdmin: uint32(global),
									LocalData1:  uint32(local1),
									LocalData2:  uint32(local2),
								},
								Mode: cliStreamMode(),
							})
						},
						func() error {
							resp, uerr := callWithRetry(streamCtx, &pb.BGPLargeCommunityRequest{
								RouterId: routerID,
								Community: &pb.BGPLargeCommunity{
									GlobalAdmin: uint32(global),
									LocalData1:  uint32(local1),
									LocalData2:  uint32(local2),
								},
							}, client.BGPLargeCommunity)
							if uerr != nil {
								return uerr
							}
							var parsed any
							if resp.GetParsed() != nil {
								p := resp.GetParsed()
								p.Paths = filterBGPPaths(p.GetPaths(), p.GetCommunityMetadata(), filter)
								parsed = p
							}
							return printParsedResult(
								string(resp.GetResult()), resp.GetTimestamp().AsTime(),
								parsed, resp.GetParserKind(), resp.GetParseStatus())
						},
						filter,
					)
				}
				return execMultiRouter(streamCtx, targets, func(c context.Context, rt *pb.Router) collectedOpResult {
					routerID := rt.GetId()
					return fetchBGPPathsResult(
						c,
						func(sc context.Context) (lookingglassconnect.LookingGlassServiceBGPLargeCommunityStreamClientStream, error) {
							return client.BGPLargeCommunityStream(sc, &pb.BGPLargeCommunityStreamRequest{
								RouterId: routerID,
								Community: &pb.BGPLargeCommunity{
									GlobalAdmin: uint32(global),
									LocalData1:  uint32(local1),
									LocalData2:  uint32(local2),
								},
								Mode: cliStreamMode(),
							})
						},
						func() collectedOpResult {
							resp, uerr := callWithRetry(c, &pb.BGPLargeCommunityRequest{
								RouterId: routerID,
								Community: &pb.BGPLargeCommunity{
									GlobalAdmin: uint32(global),
									LocalData1:  uint32(local1),
									LocalData2:  uint32(local2),
								},
							}, client.BGPLargeCommunity)
							if uerr != nil {
								return collectedOpResult{Err: uerr}
							}
							var parsed any
							if resp.GetParsed() != nil {
								parsed = resp.GetParsed()
							}
							return collectedOpResult{
								Raw:         string(resp.GetResult()),
								Timestamp:   resp.GetTimestamp().AsTime(),
								Parsed:      parsed,
								ParserKind:  resp.GetParserKind(),
								ParseStatus: resp.GetParseStatus(),
							}
						},
						filter,
					)
				})
			}
		},
	}

	addBGPPathFilterFlags(cmd, &filter)
	return cmd
}

// newBGPASPathCmd builds the `bgp aspath` subcommand (alias `as-path`).
func newBGPASPathCmd() *cobra.Command {
	var filter bgpPathFilter

	cmd := &cobra.Command{
		Use:     "aspath [<instance>] <router> <regex>",
		Aliases: []string{"as-path"},
		Short:   "Look up BGP routes matching an AS-path regex",
		Long:    "Filter BGP routes by AS-path. <regex> uses the router-native regex syntax (vendor-specific).",
		Example: strings.Trim(`
  lg-cli bgp aspath as203038 rt1.sto1 _65000_
  lg-cli -i as203038 bgp aspath ams-01,fra-01 '^65000_'
`, "\n"),
		Args:              cobra.RangeArgs(2, 3),
		ValidArgsFunction: completeInstanceAndRouter(true),
		RunE: func(cmd *cobra.Command, args []string) error {
			instanceArg, rest, err := resolveInstanceArg(args, 2)
			if err != nil {
				return err
			}
			routerArg, pattern := rest[0], rest[1]

			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, instanceArg)
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			targets, err := resolveRouters(resolveCtx, client, lg.URL, routerArg)
			resolveCancel()
			if err != nil {
				return err
			}

			streamCtx, streamCancel := streamBaseContext()
			defer streamCancel()
			if len(targets) == 1 {
				routerID := targets[0].GetId()
				return execBGPPathsStreamFiltered(
					streamCtx,
					func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPASPathStreamClientStream, error) {
						return client.BGPASPathStream(c, &pb.BGPASPathStreamRequest{
							RouterId: routerID,
							Pattern:  pattern,
							Mode:     cliStreamMode(),
						})
					},
					func() error {
						resp, uerr := callWithRetry(streamCtx, &pb.BGPASPathRequest{
							RouterId: routerID,
							Pattern:  pattern,
						}, client.BGPASPath)
						if uerr != nil {
							return uerr
						}
						var parsed any
						if resp.GetParsed() != nil {
							p := resp.GetParsed()
							p.Paths = filterBGPPaths(p.GetPaths(), p.GetCommunityMetadata(), filter)
							parsed = p
						}
						return printParsedResult(
							string(resp.GetResult()), resp.GetTimestamp().AsTime(),
							parsed, resp.GetParserKind(), resp.GetParseStatus())
					},
					filter,
				)
			}
			return execMultiRouter(streamCtx, targets, func(c context.Context, rt *pb.Router) collectedOpResult {
				routerID := rt.GetId()
				return fetchBGPPathsResult(
					c,
					func(sc context.Context) (lookingglassconnect.LookingGlassServiceBGPASPathStreamClientStream, error) {
						return client.BGPASPathStream(sc, &pb.BGPASPathStreamRequest{
							RouterId: routerID,
							Pattern:  pattern,
							Mode:     cliStreamMode(),
						})
					},
					func() collectedOpResult {
						resp, uerr := callWithRetry(c, &pb.BGPASPathRequest{
							RouterId: routerID,
							Pattern:  pattern,
						}, client.BGPASPath)
						if uerr != nil {
							return collectedOpResult{Err: uerr}
						}
						var parsed any
						if resp.GetParsed() != nil {
							parsed = resp.GetParsed()
						}
						return collectedOpResult{
							Raw:         string(resp.GetResult()),
							Timestamp:   resp.GetTimestamp().AsTime(),
							Parsed:      parsed,
							ParserKind:  resp.GetParserKind(),
							ParseStatus: resp.GetParseStatus(),
						}
					},
					filter,
				)
			})
		},
	}

	addBGPPathFilterFlags(cmd, &filter)
	return cmd
}
