// Package parse converts raw, vendor-formatted command output into
// the typed `parsed` payloads carried on every operation response.
//
// The package exposes a [Parser] interface and three concrete
// implementations: [RawParser] (no parsing), [TextFSMParser]
// (gotextfsm against plain CLI output), and [JSONParser] (vendor-
// native JSON). [BuiltinParser] in builtin.go is a small hand-rolled
// parser covering Linux iputils ping and traceroute.
//
// Parsers always return a [Result] envelope; they never return a Go
// error. Parse failures are reported via Result.Status so the gRPC
// layer always has an unambiguous "send raw + status" path.
package parse

import (
	"math"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"google.golang.org/protobuf/proto"
)

// Op identifies the operation being parsed.
type Op string

// Operation identifiers; mirror the YAML template keys.
const (
	OpPing                    Op = "ping"
	OpTraceroute              Op = "traceroute"
	OpBGPRoute                Op = "bgp.route"
	OpBGPCommunity            Op = "bgp.community"
	OpBGPLargeCommunity       Op = "bgp.largecommunity"
	OpBGPASPath               Op = "bgp.aspath"
	OpBGPSummary              Op = "bgp.summary"
	OpBGPPeerRoutesReceived   Op = "bgp.peer_routes.received"
	OpBGPPeerRoutesAccepted   Op = "bgp.peer_routes.accepted"
	OpBGPPeerRoutesRejected   Op = "bgp.peer_routes.rejected"
	OpBGPPeerRoutesAdvertised Op = "bgp.peer_routes.advertised"
)

// Result is the envelope returned by every [Parser.Parse] call.
type Result struct {
	// Payload is the typed *Parsed message for the operation, or
	// nil when parsing was skipped or failed. The concrete type
	// depends on Op:
	//
	//   OpPing             → *pb.PingStats
	//   OpTraceroute       → *pb.TracerouteParsed
	//   OpBGPSummary       → *pb.BGPSummaryParsed
	//   OpBGPRoute,
	//   OpBGPCommunity,
	//   OpBGPLargeCommunity,
	//   OpBGPASPath,
	//   OpBGPPeerRoutesReceived,
	//   OpBGPPeerRoutesAccepted,
	//   OpBGPPeerRoutesRejected,
	//   OpBGPPeerRoutesAdvertised → *pb.BGPPaths
	Payload proto.Message
	// Kind names the parser pipe that produced Payload.
	Kind pb.ParserKind
	// Status reports the outcome of the parser attempt.
	Status pb.ParseStatus
}

// Disabled returns a [Result] with status PARSE_STATUS_DISABLED and
// no payload, used when no parser is configured for the operation.
func Disabled() Result {
	return Result{
		Payload: nil,
		Kind:    pb.ParserKind_PARSER_KIND_UNSPECIFIED,
		Status:  pb.ParseStatus_PARSE_STATUS_DISABLED,
	}
}

// Failed returns a [Result] with status PARSE_STATUS_PARSE_FAILED
// and no payload, preserving kind so clients can identify which
// parser failed.
func Failed(kind pb.ParserKind) Result {
	return Result{
		Payload: nil,
		Kind:    kind,
		Status:  pb.ParseStatus_PARSE_STATUS_PARSE_FAILED,
	}
}

// Missing returns a [Result] with status
// PARSE_STATUS_TEMPLATE_MISSING and no payload, used when a parser
// was configured but its template or schema could not be located.
func Missing(kind pb.ParserKind) Result {
	return Result{
		Payload: nil,
		Kind:    kind,
		Status:  pb.ParseStatus_PARSE_STATUS_TEMPLATE_MISSING,
	}
}

// OK returns a [Result] with status PARSE_STATUS_OK wrapping a
// successful payload of the given kind.
func OK(kind pb.ParserKind, payload proto.Message) Result {
	return Result{
		Payload: payload,
		Kind:    kind,
		Status:  pb.ParseStatus_PARSE_STATUS_OK,
	}
}

// DefaultStreamBatchSize is the maximum number of structured BGP rows
// buffered before a [Stream] flushes a [StreamEvent] batch.
const DefaultStreamBatchSize = 500

// StreamEvent carries incremental structured output produced while a command
// is running or upon command completion.
type StreamEvent struct {
	Ping     *pb.PingStats
	Hops     []*pb.TracerouteHop
	Target   string
	Source   string
	Paths    []*pb.BGPPath
	Peers    []*pb.BGPPeer
	LocalASN uint32
	RouterID string
}

// pingAccumulator tracks incremental ICMP echo replies and derives live
// [pb.PingStats] snapshots before the command prints its final summary line.
type pingAccumulator struct {
	target   string
	source   string
	received uint32
	maxSeq   uint32
	hasSeq   bool
	zeroSeq  bool
	minRTT   float64
	maxRTT   float64
	sumRTT   float64
	sumSqRTT float64
}

// setMeta records the first non-empty target and source observed in header or reply lines.
func (a *pingAccumulator) setMeta(target, source string) {
	if a.target == "" && target != "" {
		a.target = target
	}
	if a.source == "" && source != "" {
		a.source = source
	}
}

// addProbe folds a single echo reply's sequence number and RTT into running stats.
func (a *pingAccumulator) addProbe(seq uint32, hasSeq bool, rttMs float64) {
	if a.received == 0 {
		a.minRTT = rttMs
		a.maxRTT = rttMs
	} else {
		if rttMs < a.minRTT {
			a.minRTT = rttMs
		}
		if rttMs > a.maxRTT {
			a.maxRTT = rttMs
		}
	}
	a.received++
	a.sumRTT += rttMs
	a.sumSqRTT += rttMs * rttMs
	if hasSeq {
		if !a.hasSeq || seq > a.maxSeq {
			a.maxSeq = seq
		}
		if seq == 0 {
			a.zeroSeq = true
		}
		a.hasSeq = true
	}
}

// snapshot computes a point-in-time [pb.PingStats] view from accumulated replies.
func (a *pingAccumulator) snapshot() *pb.PingStats {
	sent := a.received
	if a.hasSeq {
		expected := a.maxSeq
		if a.zeroSeq {
			expected = a.maxSeq + 1
		}
		if expected > sent {
			sent = expected
		}
	}
	var lossPct float32
	if sent > 0 && sent > a.received {
		lossPct = float32(sent-a.received) / float32(sent) * 100
	}
	var avg, mdev float64
	if a.received > 0 {
		n := float64(a.received)
		avg = a.sumRTT / n
		variance := a.sumSqRTT/n - avg*avg
		if variance > 0 {
			mdev = math.Sqrt(variance)
		}
	}
	return &pb.PingStats{
		Target:          a.target,
		Source:          a.source,
		PacketsSent:     sent,
		PacketsReceived: a.received,
		LossPct:         lossPct,
		RttMinMs:        float32(a.minRTT),
		RttAvgMs:        float32(avg),
		RttMaxMs:        float32(a.maxRTT),
		RttMdevMs:       float32(mdev),
	}
}

// Stream incrementally parses raw router output chunks and emits structured
// [StreamEvent] batches as soon as complete records or JSON entries arrive.
// Feed and Finish only return a non-nil Go error when emit returns an error;
// parser failures and missing templates are surfaced via Result.Status.
type Stream interface {
	Feed(chunk []byte, emit func(StreamEvent) error) error
	Finish(emit func(StreamEvent) error) (Result, error)
	Close()
}

// Parser converts raw command output into a typed payload. A single
// instance may serve every operation in a vendor template;
// implementations route on op and consume cfg for parser-private
// settings. NewStream is the primary streaming execution path; Parse
// runs the stream in batch mode via [CollectAll] for legacy unary callers.
// Parse must never return a Go error: failures are reported via Result.Status.
type Parser interface {
	// Name returns a stable, human-readable identifier for the parser.
	Name() string
	// NewStream creates an incremental [Stream] parser for op and cfg.
	NewStream(op Op, cfg Config) Stream
	// Parse runs the parser against raw and returns a [Result].
	Parse(op Op, raw []byte, cfg Config) Result
}

// isBGPPathOp reports whether op produces [pb.BGPPaths].
func isBGPPathOp(op Op) bool {
	switch op {
	case OpBGPRoute, OpBGPCommunity, OpBGPLargeCommunity, OpBGPASPath,
		OpBGPPeerRoutesReceived, OpBGPPeerRoutesAccepted,
		OpBGPPeerRoutesRejected, OpBGPPeerRoutesAdvertised:
		return true
	default:
		return false
	}
}

// CollectAll executes p in streaming mode against raw and collects every
// emitted [StreamEvent] into the unary [Result] payload.
func CollectAll(p Parser, op Op, raw []byte, cfg Config) Result {
	st := p.NewStream(op, cfg)
	defer st.Close()

	var (
		paths    []*pb.BGPPath
		peers    []*pb.BGPPeer
		localASN uint32
		routerID string
	)
	emit := func(ev StreamEvent) error {
		if len(ev.Paths) > 0 {
			paths = append(paths, ev.Paths...)
		}
		if len(ev.Peers) > 0 {
			peers = append(peers, ev.Peers...)
		}
		if localASN == 0 && ev.LocalASN != 0 {
			localASN = ev.LocalASN
		}
		if routerID == "" && ev.RouterID != "" {
			routerID = ev.RouterID
		}
		return nil
	}
	_ = st.Feed(raw, emit)
	res, _ := st.Finish(emit)
	if res.Status == pb.ParseStatus_PARSE_STATUS_OK && res.Payload == nil {
		switch {
		case op == OpBGPSummary:
			res.Payload = &pb.BGPSummaryParsed{
				LocalAsn: localASN,
				RouterId: routerID,
				Peers:    peers,
			}
		case isBGPPathOp(op):
			res.Payload = &pb.BGPPaths{Paths: paths}
		}
	}
	return res
}

type staticResultStream struct {
	res Result
}

func (*staticResultStream) Feed([]byte, func(StreamEvent) error) error { return nil }
func (s *staticResultStream) Finish(func(StreamEvent) error) (Result, error) {
	return s.res, nil
}
func (*staticResultStream) Close() {}

// Config carries parser-private settings supplied by the YAML
// template. Unused fields are left zero-valued.
type Config struct {
	// Template names the TextFSM template asset, relative to the
	// `textfsm/` directory (used by [TextFSMParser]).
	Template string
	// Schema names the JSON schema selector (used by [JSONParser]).
	Schema string
}

// RawParser is the no-op [Parser] returning [Disabled] for every
// invocation.
type RawParser struct{}

// Name implements [Parser].
func (RawParser) Name() string { return "raw" }

// NewStream implements [Parser] by returning a no-op stream yielding [Disabled].
func (RawParser) NewStream(_ Op, _ Config) Stream {
	return &staticResultStream{res: Disabled()}
}

// Parse implements [Parser] by returning [Disabled] unconditionally.
func (r RawParser) Parse(op Op, raw []byte, cfg Config) Result {
	return CollectAll(r, op, raw, cfg)
}
