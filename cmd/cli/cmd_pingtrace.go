package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"connectrpc.com/connect/v2"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	"github.com/spf13/cobra"
)

// newPingCmd builds the `ping` subcommand.
func newPingCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ping <instance> <router> <target>",
		Short: "Run a ping from a router to a target",
		Long:  "Issue an ICMP echo from the chosen router to <target>. <target> may be an IPv4 or IPv6 address (or hostname, depending on the router template).",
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
			return execPing(streamCtx, client, routerID, args[2])
		},
	}
}

// execPing streams live PingStream output (falling back to unary Ping on legacy servers).
func execPing(ctx context.Context, client lookingglassconnect.LookingGlassServiceClient, routerID int64, target string) error {
	rawBuf := newBoundedRawBuffer(opts.Output == "json")
	var (
		liveStats     *pb.PingStats
		complete      *pb.PingStreamComplete
		emittedNDJSON bool
		ttyProgress   bool
	)
	ndjsonEnc := json.NewEncoder(os.Stdout)

	defer func() {
		if ttyProgress {
			clearTTYLine(os.Stderr)
		}
	}()

	err := streamWithRetry(
		ctx,
		func(c context.Context) (lookingglassconnect.LookingGlassServicePingStreamClientStream, error) {
			return client.PingStream(c, &pb.PingStreamRequest{
				RouterId: routerID,
				Target:   target,
				Mode:     cliStreamMode(),
			})
		},
		func(st lookingglassconnect.LookingGlassServicePingStreamClientStream, touch func()) (bool, error) {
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
				if s := msg.GetStats(); s != nil {
					liveStats = s
					switch opts.Output {
					case "ndjson":
						if werr := ndjsonEnc.Encode(s); werr != nil {
							return gotAny, werr
						}
						emittedNDJSON = true
						rawBuf.discard()
					case "pretty":
						if isTTY(os.Stderr) && !opts.Quiet {
							fmt.Fprintf(os.Stderr, "\rping: %d sent, %d received (%.0f%% loss, avg %.2f ms)\x1b[K",
								s.GetPacketsSent(), s.GetPacketsReceived(), s.GetLossPct(), s.GetRttAvgMs())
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
			resp, uerr := callWithRetry(ctx, &pb.PingRequest{
				RouterId: routerID,
				Target:   target,
			}, client.Ping)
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
		if complete.GetParsed() != nil {
			parsed = complete.GetParsed()
		}
		kind = complete.GetParserKind()
		status = complete.GetParseStatus()
	}
	if parsed == nil && liveStats != nil && status == pb.ParseStatus_PARSE_STATUS_OK {
		parsed = liveStats
	}
	if opts.Output == "ndjson" {
		if emittedNDJSON {
			return nil
		}
		return printParsedResult(rawBuf.string(), ts, parsed, kind, status)
	}
	return printParsedResult(rawBuf.string(), ts, parsed, kind, status)
}

// newTracerouteCmd builds the `traceroute` subcommand (alias `trace`).
func newTracerouteCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "traceroute <instance> <router> <target>",
		Aliases: []string{"trace"},
		Short:   "Run a traceroute from a router to a target",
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
			return execTraceroute(streamCtx, client, routerID, args[2])
		},
	}
}

// execTraceroute streams live TracerouteStream output (falling back to unary Traceroute on legacy servers).
func execTraceroute(ctx context.Context, client lookingglassconnect.LookingGlassServiceClient, routerID int64, target string) error {
	rawBuf := newBoundedRawBuffer(opts.Output == "json")
	var (
		hops          []*pb.TracerouteHop
		pendingHop    *pb.TracerouteHop
		complete      *pb.TracerouteStreamComplete
		printedHeader bool
		emittedLive   int
		emittedNDJSON bool
	)
	ndjsonEnc := json.NewEncoder(os.Stdout)

	flushHop := func() error {
		if pendingHop == nil {
			return nil
		}
		h := pendingHop
		pendingHop = nil
		switch opts.Output {
		case "raw":
		case "ndjson":
			if err := ndjsonEnc.Encode(h); err != nil {
				return err
			}
			emittedNDJSON = true
			rawBuf.discard()
		case "pretty":
			if !printedHeader {
				printTracerouteLiveHeader(os.Stdout)
				printedHeader = true
			}
			printTracerouteHopLive(os.Stdout, h)
			emittedLive++
			rawBuf.discard()
		default:
			hops = append(hops, h)
		}
		return nil
	}

	err := streamWithRetry(
		ctx,
		func(c context.Context) (lookingglassconnect.LookingGlassServiceTracerouteStreamClientStream, error) {
			return client.TracerouteStream(c, &pb.TracerouteStreamRequest{
				RouterId: routerID,
				Target:   target,
				Mode:     cliStreamMode(),
			})
		},
		func(st lookingglassconnect.LookingGlassServiceTracerouteStreamClientStream, touch func()) (bool, error) {
			gotAny := false
			for {
				msg, rerr := st.Receive()
				if rerr != nil {
					if errors.Is(rerr, io.EOF) {
						if ferr := flushHop(); ferr != nil {
							return gotAny, ferr
						}
						return gotAny, io.EOF
					}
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
				if h := msg.GetHop(); h != nil {
					if pendingHop != nil && h.GetTtl() != 0 && pendingHop.GetTtl() == h.GetTtl() {
						pendingHop.Probes = append(pendingHop.Probes, h.GetProbes()...)
					} else {
						if ferr := flushHop(); ferr != nil {
							return gotAny, ferr
						}
						pendingHop = &pb.TracerouteHop{
							Ttl:    h.GetTtl(),
							Probes: append([]*pb.TracerouteProbe(nil), h.GetProbes()...),
						}
					}
				}
				if comp := msg.GetComplete(); comp != nil {
					if ferr := flushHop(); ferr != nil {
						return gotAny, ferr
					}
					complete = comp
				}
			}
		},
	)
	if err != nil {
		if connect.CodeOf(err) == connect.CodeUnimplemented {
			resp, uerr := callWithRetry(ctx, &pb.TracerouteRequest{
				RouterId: routerID,
				Target:   target,
			}, client.Traceroute)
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
		if complete.GetParsed() != nil {
			parsed = complete.GetParsed()
		}
		kind = complete.GetParserKind()
		status = complete.GetParseStatus()
	}
	if opts.Output == "pretty" && emittedLive > 0 {
		printPrettyFooter(ts, kind)
		return nil
	}
	if opts.Output == "ndjson" && emittedNDJSON {
		return nil
	}
	if parsed == nil && len(hops) > 0 && status == pb.ParseStatus_PARSE_STATUS_OK {
		parsed = &pb.TracerouteParsed{Hops: hops}
	}
	return printParsedResult(rawBuf.string(), ts, parsed, kind, status)
}
