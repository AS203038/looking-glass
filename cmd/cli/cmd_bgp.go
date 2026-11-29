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

// newBGPSummaryCmd builds the `bgp summary` subcommand.
func newBGPSummaryCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "summary <instance> <router>",
		Short: "Show BGP neighbour summary on a router",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, args[0])
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			routerID, err := resolveRouter(resolveCtx, client, lg.URL, args[1], false)
			resolveCancel()
			if err != nil {
				return err
			}

			streamCtx, streamCancel := streamBaseContext()
			defer streamCancel()
			return execBGPSummary(streamCtx, client, routerID)
		},
	}
}

func execBGPSummary(ctx context.Context, client lookingglassconnect.LookingGlassServiceClient, routerID int64) error {
	rawBuf := newBoundedRawBuffer(opts.Output == "json")
	var (
		peers         []*pb.BGPPeer
		complete      *pb.BGPSummaryStreamComplete
		emittedNDJSON bool
		ttyProgress   bool
		lastProgress  time.Time
		peerCount     int
	)
	ndjsonEnc := json.NewEncoder(os.Stdout)

	defer func() {
		if ttyProgress {
			clearTTYLine(os.Stderr)
		}
	}()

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
						for _, peer := range batch {
							if werr := ndjsonEnc.Encode(peer); werr != nil {
								return gotAny, werr
							}
							emittedNDJSON = true
						}
					} else {
						peers = append(peers, batch...)
						if opts.Output == "pretty" && isTTY(os.Stderr) && !opts.Quiet &&
							(lastProgress.IsZero() || time.Since(lastProgress) >= 100*time.Millisecond) {
							fmt.Fprintf(os.Stderr, "\rStreaming… %d peers\x1b[K", peerCount)
							lastProgress = time.Now()
							ttyProgress = true
						}
					}
				}
				if comp := msg.GetComplete(); comp != nil {
					complete = comp
				}
			}
		},
	)
	if ttyProgress {
		clearTTYLine(os.Stderr)
		ttyProgress = false
	}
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
				parsed = resp.GetParsed()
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
				Peers:    peers,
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

func execBGPPathsStream[S bgpPathsStreamClient[M], M bgpPathsStreamMsg](
	ctx context.Context,
	open func(context.Context) (S, error),
	fallback func() error,
) error {
	rawBuf := newBoundedRawBuffer(opts.Output == "json")
	var (
		allPaths      []*pb.BGPPath
		allMeta       map[string]*pb.BGPCommunityMeta
		complete      *pb.StreamComplete
		emittedNDJSON bool
		ttyProgress   bool
		lastProgress  time.Time
		pathCount     int
	)
	ndjsonEnc := json.NewEncoder(os.Stdout)

	defer func() {
		if ttyProgress {
			clearTTYLine(os.Stderr)
		}
	}()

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
					for _, path := range batch {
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
					if opts.Output == "pretty" && isTTY(os.Stderr) && !opts.Quiet &&
						(lastProgress.IsZero() || time.Since(lastProgress) >= 100*time.Millisecond) {
						fmt.Fprintf(os.Stderr, "\rStreaming… %d paths\x1b[K", pathCount)
						lastProgress = time.Now()
						ttyProgress = true
					}
				}
			}
			if comp := msg.GetComplete(); comp != nil {
				complete = comp
			}
		}
	})
	if ttyProgress {
		clearTTYLine(os.Stderr)
		ttyProgress = false
	}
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
				Paths:             allPaths,
				CommunityMetadata: allMeta,
			}
		}
	}
	return printParsedResult(rawBuf.string(), ts, parsed, kind, status)
}

// newBGPPeerRoutesCmd builds the `bgp peer-routes` subcommand.
func newBGPPeerRoutesCmd() *cobra.Command {
	var qType string
	var peerName string

	cmd := &cobra.Command{
		Use:   "peer-routes <instance> <router> <peer_ip>",
		Short: "Show BGP routes on a per-peer session basis (received, accepted, rejected, advertised)",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, args[0])
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			routerID, err := resolveRouter(resolveCtx, client, lg.URL, args[1], false)
			resolveCancel()
			if err != nil {
				return err
			}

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

			streamCtx, streamCancel := streamBaseContext()
			defer streamCancel()
			return execBGPPathsStream(
				streamCtx,
				func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPPeerRoutesStreamClientStream, error) {
					return client.BGPPeerRoutesStream(c, &pb.BGPPeerRoutesStreamRequest{
						RouterId:  routerID,
						PeerIp:    args[2],
						PeerName:  peerName,
						QueryType: qt,
						Mode:      cliStreamMode(),
					})
				},
				func() error {
					var (
						first     *pb.BGPPeerRoutesResponse
						allPaths  []*pb.BGPPath
						allMeta   map[string]*pb.BGPCommunityMeta
						pageToken string
					)
					for {
						resp, err := callWithRetry(streamCtx, &pb.BGPPeerRoutesRequest{
							RouterId:  routerID,
							PeerIp:    args[2],
							PeerName:  peerName,
							QueryType: qt,
							Limit:     2000,
							PageToken: pageToken,
						}, client.BGPPeerRoutes)
						if err != nil {
							return err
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
					var parsed any
					if first.GetParsed() != nil {
						parsed = &pb.BGPPaths{
							Paths:             allPaths,
							CommunityMetadata: allMeta,
						}
					}
					return printParsedResult(
						string(first.GetResult()), first.GetTimestamp().AsTime(),
						parsed, first.GetParserKind(), first.GetParseStatus())
				},
			)
		},
	}

	cmd.Flags().StringVarP(&qType, "type", "t", "received", "Peer route query type (received, accepted, rejected, advertised)")
	cmd.Flags().StringVarP(&peerName, "name", "n", "", "Administrative peer session name (used for name-based routers like BIRD)")
	return cmd
}

// newBGPRouteCmd builds the `bgp route` subcommand.
func newBGPRouteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "route <instance> <router> <prefix>",
		Short: "Look up a BGP route by prefix",
		Long:  "Look up the BGP route(s) for <prefix> on the chosen router. <prefix> can be an IPv4 or IPv6 address or CIDR (e.g. 8.8.8.0/24, 2001:db8::/32).",
		Args:  cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, args[0])
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			routerID, err := resolveRouter(resolveCtx, client, lg.URL, args[1], false)
			resolveCancel()
			if err != nil {
				return err
			}

			streamCtx, streamCancel := streamBaseContext()
			defer streamCancel()
			return execBGPPathsStream(
				streamCtx,
				func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPRouteStreamClientStream, error) {
					return client.BGPRouteStream(c, &pb.BGPRouteStreamRequest{
						RouterId: routerID,
						Target:   args[2],
						Mode:     cliStreamMode(),
					})
				},
				func() error {
					resp, err := callWithRetry(streamCtx, &pb.BGPRouteRequest{
						RouterId: routerID,
						Target:   args[2],
					}, client.BGPRoute)
					if err != nil {
						return err
					}
					var parsed any
					if resp.GetParsed() != nil {
						parsed = resp.GetParsed()
					}
					return printParsedResult(
						string(resp.GetResult()), resp.GetTimestamp().AsTime(),
						parsed, resp.GetParserKind(), resp.GetParseStatus())
				},
			)
		},
	}
}

// newBGPCommunityCmd builds the `bgp community` subcommand.
func newBGPCommunityCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "community <instance> <router> <community>",
		Short: "Look up BGP routes by community",
		Long: strings.TrimSpace(`
Look up BGP routes tagged with <community>. The format is auto-detected
from the number of colon-separated fields:

  ASN:VALUE                 — standard community (RFC 1997)
  GLOBAL:LOCAL1:LOCAL2      — large community  (RFC 8092)

Examples:
  lg-cli bgp community as203038 1 65000:100
  lg-cli bgp community as203038 1 214503:8:3607
`),
		Args: cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, args[0])
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			routerID, err := resolveRouter(resolveCtx, client, lg.URL, args[1], false)
			resolveCancel()
			if err != nil {
				return err
			}

			parts := strings.Split(args[2], ":")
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
				return execBGPPathsStream(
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
						resp, err := callWithRetry(streamCtx, &pb.BGPCommunityRequest{
							RouterId: routerID,
							Community: &pb.BGPCommunity{
								Asn:   int32(asn),
								Value: int32(val),
							},
						}, client.BGPCommunity)
						if err != nil {
							return err
						}
						var parsed any
						if resp.GetParsed() != nil {
							parsed = resp.GetParsed()
						}
						return printParsedResult(
							string(resp.GetResult()), resp.GetTimestamp().AsTime(),
							parsed, resp.GetParserKind(), resp.GetParseStatus())
					},
				)

			case 3:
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
				return execBGPPathsStream(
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
						resp, err := callWithRetry(streamCtx, &pb.BGPLargeCommunityRequest{
							RouterId: routerID,
							Community: &pb.BGPLargeCommunity{
								GlobalAdmin: uint32(global),
								LocalData1:  uint32(local1),
								LocalData2:  uint32(local2),
							},
						}, client.BGPLargeCommunity)
						if err != nil {
							return err
						}
						var parsed any
						if resp.GetParsed() != nil {
							parsed = resp.GetParsed()
						}
						return printParsedResult(
							string(resp.GetResult()), resp.GetTimestamp().AsTime(),
							parsed, resp.GetParserKind(), resp.GetParseStatus())
					},
				)

			default:
				return fmt.Errorf(
					"invalid community %q: expected ASN:VALUE (standard) or GLOBAL:LOCAL1:LOCAL2 (large)",
					args[2])
			}
		},
	}
}

// newBGPASPathCmd builds the `bgp aspath` subcommand (alias `as-path`).
func newBGPASPathCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "aspath <instance> <router> <regex>",
		Aliases: []string{"as-path"},
		Short:   "Look up BGP routes matching an AS-path regex",
		Long:    "Filter BGP routes by AS-path. <regex> uses the router-native regex syntax (vendor-specific).",
		Args:    cobra.ExactArgs(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			resolveCtx, resolveCancel := cmdContext()
			lg, err := resolveInstance(resolveCtx, args[0])
			if err != nil {
				resolveCancel()
				return err
			}
			client := newClient(lg)
			routerID, err := resolveRouter(resolveCtx, client, lg.URL, args[1], false)
			resolveCancel()
			if err != nil {
				return err
			}

			streamCtx, streamCancel := streamBaseContext()
			defer streamCancel()
			return execBGPPathsStream(
				streamCtx,
				func(c context.Context) (lookingglassconnect.LookingGlassServiceBGPASPathStreamClientStream, error) {
					return client.BGPASPathStream(c, &pb.BGPASPathStreamRequest{
						RouterId: routerID,
						Pattern:  args[2],
						Mode:     cliStreamMode(),
					})
				},
				func() error {
					resp, err := callWithRetry(streamCtx, &pb.BGPASPathRequest{
						RouterId: routerID,
						Pattern:  args[2],
					}, client.BGPASPath)
					if err != nil {
						return err
					}
					var parsed any
					if resp.GetParsed() != nil {
						parsed = resp.GetParsed()
					}
					return printParsedResult(
						string(resp.GetResult()), resp.GetTimestamp().AsTime(),
						parsed, resp.GetParserKind(), resp.GetParseStatus())
				},
			)
		},
	}
}
