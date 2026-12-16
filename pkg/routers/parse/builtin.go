package parse

import (
	"bytes"
	"log/slog"
	"regexp"
	"strconv"
	"strings"

	"github.com/AS203038/looking-glass/pkg/logging"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"google.golang.org/protobuf/proto"
)

// parseLog is the component-tagged logger shared by every parser in this
// package.
var parseLog = logging.Component("parse")

// BuiltinParser is the [Parser] for Linux iputils ping and
// traceroute output (used by FRRouting).
type BuiltinParser struct{}

// Name implements [Parser].
func (BuiltinParser) Name() string { return "builtin" }

// Parse implements [Parser] by collecting the streaming parser result.
func (p BuiltinParser) Parse(op Op, raw []byte, cfg Config) Result {
	return CollectAll(p, op, raw, cfg)
}

// NewStream implements [Parser] by returning a streaming adapter for Linux
// iputils ping and traceroute output.
func (BuiltinParser) NewStream(op Op, _ Config) Stream {
	switch op {
	case OpPing, OpTraceroute:
		return &builtinStream{op: op}
	default:
		parseLog.Warn("builtin parser has no handler",
			slog.String("op", string(op)))
		return &staticResultStream{res: Failed(pb.ParserKind_PARSER_KIND_BUILTIN)}
	}
}

// builtinStream incrementally parses Linux iputils ping and traceroute output.
type builtinStream struct {
	op             Op
	buf            []byte
	lineBuf        []byte
	totalBytes     int
	newlines       int
	overflow       bool
	pingHeaderSeen bool
	pingAcc        pingAccumulator
	trHeaderSeen   bool
	trTarget       string
	trSource       string
	trHops         []*pb.TracerouteHop
}

// Feed implements [Stream] by buffering chunk into complete lines and emitting
// live ping snapshots or traceroute hops as each line finishes.
func (s *builtinStream) Feed(chunk []byte, emit func(StreamEvent) error) error {
	if s.overflow || len(chunk) == 0 {
		return nil
	}
	if s.totalBytes+len(chunk) > 16384 {
		s.overflow = true
		s.buf = nil
		s.lineBuf = nil
		s.trHops = nil
		return nil
	}
	s.totalBytes += len(chunk)
	if s.op == OpPing {
		s.buf = append(s.buf, chunk...)
	}

	s.lineBuf = append(s.lineBuf, chunk...)
	for {
		nl := bytes.IndexByte(s.lineBuf, '\n')
		if nl < 0 {
			if len(s.lineBuf) > 512 {
				s.overflow = true
				s.buf = nil
				s.lineBuf = nil
				s.trHops = nil
			}
			return nil
		}
		s.newlines++
		if s.newlines > 128 || nl > 512 {
			s.overflow = true
			s.buf = nil
			s.lineBuf = nil
			s.trHops = nil
			return nil
		}
		line := string(s.lineBuf[:nl])
		rem := copy(s.lineBuf, s.lineBuf[nl+1:])
		s.lineBuf = s.lineBuf[:rem]

		if err := s.processLine(line, emit); err != nil {
			return err
		}
	}
}

// processLine parses one complete ping or traceroute output line and emits any live event.
func (s *builtinStream) processLine(line string, emit func(StreamEvent) error) error {
	switch s.op {
	case OpPing:
		if !s.pingHeaderSeen && strings.Contains(line, "PING") {
			if target, source, ok := parseLinuxPingHeader(line); ok {
				s.pingAcc.setMeta(target, source)
				s.pingHeaderSeen = true
				return nil
			}
		}
		if m := pingReplyRE.FindStringSubmatch(line); len(m) == 3 {
			var seq uint32
			hasSeq := false
			if v, err := strconv.ParseUint(m[1], 10, 32); err == nil {
				seq = uint32(v)
				hasSeq = true
			}
			rtt, err := strconv.ParseFloat(m[2], 64)
			if err == nil {
				s.pingAcc.addProbe(seq, hasSeq, rtt)
				if emit != nil {
					return emit(StreamEvent{Ping: s.pingAcc.snapshot()})
				}
			}
		}
	case OpTraceroute:
		if !s.trHeaderSeen && strings.Contains(line, "traceroute to") {
			if m := tracerouteHeaderRE.FindStringSubmatch(line); len(m) >= 2 {
				s.trTarget = m[1]
				if len(m) > 2 && m[2] != "" {
					s.trSource = m[2]
				}
				s.trHeaderSeen = true
				return nil
			}
		}
		if !s.trHeaderSeen {
			return nil
		}
		if hop := parseLinuxTracerouteHopLine(line); hop != nil {
			s.trHops = append(s.trHops, hop)
			if emit != nil {
				return emit(StreamEvent{
					Hops:   []*pb.TracerouteHop{hop},
					Target: s.trTarget,
					Source: s.trSource,
				})
			}
		}
	}
	return nil
}

// Finish implements [Stream] by flushing any trailing line and producing the final parsed payload.
func (s *builtinStream) Finish(emit func(StreamEvent) error) (Result, error) {
	if s.overflow {
		return Failed(pb.ParserKind_PARSER_KIND_BUILTIN), nil
	}
	if len(s.lineBuf) > 0 {
		if len(s.lineBuf) > 512 {
			return Failed(pb.ParserKind_PARSER_KIND_BUILTIN), nil
		}
		if err := s.processLine(string(s.lineBuf), emit); err != nil {
			return Result{}, err
		}
		s.lineBuf = nil
	}
	parseLog.Debug("parser run",
		slog.String("parser", "builtin"),
		slog.String("op", string(s.op)),
		slog.Int("raw_bytes", s.totalBytes))
	switch s.op {
	case OpPing:
		stats := parseLinuxPing(s.buf)
		if stats == nil && s.pingAcc.received > 0 {
			stats = s.pingAcc.snapshot()
		}
		if stats == nil {
			return Failed(pb.ParserKind_PARSER_KIND_BUILTIN), nil
		}
		parseLog.Debug("parser ok",
			slog.String("parser", "builtin"),
			slog.String("op", string(s.op)))
		return OK(pb.ParserKind_PARSER_KIND_BUILTIN, proto.Message(stats)), nil
	case OpTraceroute:
		if !s.trHeaderSeen || len(s.trHops) == 0 {
			return Failed(pb.ParserKind_PARSER_KIND_BUILTIN), nil
		}
		tp := &pb.TracerouteParsed{
			Target: s.trTarget,
			Source: s.trSource,
			Hops:   s.trHops,
		}
		parseLog.Debug("parser ok",
			slog.String("parser", "builtin"),
			slog.String("op", string(s.op)),
			slog.Int("hops", len(tp.Hops)))
		return OK(pb.ParserKind_PARSER_KIND_BUILTIN, proto.Message(tp)), nil
	default:
		return Failed(pb.ParserKind_PARSER_KIND_BUILTIN), nil
	}
}

// Close implements [Stream] by releasing buffered ping and traceroute slices.
func (s *builtinStream) Close() {
	s.buf = nil
	s.lineBuf = nil
	s.trHops = nil
}

var (
	pingHeaderNestedRE = regexp.MustCompile(`(?m)^PING[ \t]+[^\s(]+[ \t]*\([^\s()]+[ \t]+\(([0-9a-fA-F:.]+)\)\)(?:[ \t]+from[ \t]+([0-9a-fA-F:.]*[0-9a-fA-F]|(?:[0-9a-fA-F]+:)+:|::)(?:[ \t]|,|:(?:[ \t]|\r?$)|\r?$))?`)
	pingHeaderRE       = regexp.MustCompile(`(?m)^PING[ \t]+[^\s(]+[ \t]*\(([0-9a-fA-F:.]+)\)(?:[ \t]+from[ \t]+([0-9a-fA-F:.]*[0-9a-fA-F]|(?:[0-9a-fA-F]+:)+:|::)(?:[ \t]|,|:(?:[ \t]|\r?$)|\r?$))?`)
	pingReplyRE        = regexp.MustCompile(`^\d+\s+bytes\s+from\s+\S+(?:\s+\([^)]+\))?:\s+icmp_(?:seq|req)=(\d+)\s+.*time=(\d+(?:\.\d+)?)\s*ms`)
	pingStatsRE        = regexp.MustCompile(`(?m)^(\d+)\s+packets transmitted,\s+(\d+)\s+received(?:,\s+(?:\+\d+\s+\w+,\s+)*(?:(\d+(?:\.\d+)?)%\s+packet loss))?`)
	pingRTTRE          = regexp.MustCompile(`(?m)^(?:rtt|round-trip)\s+min/avg/max/(?:mdev|stddev)\s+=\s+(\d+(?:\.\d+)?)/(\d+(?:\.\d+)?)/(\d+(?:\.\d+)?)/(\d+(?:\.\d+)?)\s+ms`)
)

// parseLinuxPingHeader extracts target and optional source addresses from an iputils PING header.
func parseLinuxPingHeader(text string) (target, source string, ok bool) {
	if m := pingHeaderNestedRE.FindStringSubmatch(text); len(m) == 3 {
		return m[1], m[2], true
	}
	if m := pingHeaderRE.FindStringSubmatch(text); len(m) == 3 {
		return m[1], m[2], true
	}
	return "", "", false
}

// parseLinuxPing extracts a [pb.PingStats] from raw iputils ping
// output, or nil when no statistics block was found.
func parseLinuxPing(raw []byte) *pb.PingStats {
	if len(raw) > 16384 {
		return nil
	}
	text := string(raw)
	if strings.Count(text, "\n") > 128 {
		return nil
	}
	for line := range strings.SplitSeq(text, "\n") {
		if len(line) > 512 {
			return nil
		}
	}
	if !strings.Contains(text, "packets transmitted") {
		return nil
	}
	stats := &pb.PingStats{}

	hasHeader := strings.Contains(text, "PING")
	if hasHeader {
		if target, source, ok := parseLinuxPingHeader(text); ok {
			stats.Target = target
			if source != "" {
				stats.Source = source
			}
		}
	}

	m := pingStatsRE.FindStringSubmatch(text)
	if m == nil {
		return nil
	}
	if v, err := strconv.ParseUint(m[1], 10, 32); err == nil {
		stats.PacketsSent = uint32(v)
	}
	if v, err := strconv.ParseUint(m[2], 10, 32); err == nil {
		stats.PacketsReceived = uint32(v)
	}
	if m[3] != "" {
		if v, err := strconv.ParseFloat(m[3], 32); err == nil {
			stats.LossPct = float32(v)
		}
	} else if stats.PacketsSent > 0 {
		stats.LossPct = float32(stats.PacketsSent-stats.PacketsReceived) /
			float32(stats.PacketsSent) * 100
	}

	hasRTT := strings.Contains(text, "rtt") || strings.Contains(text, "round-trip")
	if hasRTT {
		if m := pingRTTRE.FindStringSubmatch(text); m != nil {
			if v, err := strconv.ParseFloat(m[1], 32); err == nil {
				stats.RttMinMs = float32(v)
			}
			if v, err := strconv.ParseFloat(m[2], 32); err == nil {
				stats.RttAvgMs = float32(v)
			}
			if v, err := strconv.ParseFloat(m[3], 32); err == nil {
				stats.RttMaxMs = float32(v)
			}
			if v, err := strconv.ParseFloat(m[4], 32); err == nil {
				stats.RttMdevMs = float32(v)
			}
		}
	}
	return stats
}

var (
	tracerouteHeaderRE = regexp.MustCompile(`(?m)^traceroute\s+to\s+\S+\s+\(([0-9a-fA-F:.]+)\)(?:\s+from\s+([0-9a-fA-F:.]+))?`)
	hopLineRE          = regexp.MustCompile(`^\s*(\d+)\s+(.*)$`)
	probeRE            = regexp.MustCompile(`(?:([\w.:\-]+)\s+\(([0-9a-fA-F:.]+)\)|((?:\d{1,3}\.){3}\d{1,3}|[0-9a-fA-F:]*:[0-9a-fA-F:.]*))((?:\s+'[^']*'|\s+F=\d+|\s+<MPLS:[^>]*>|\s+\[AS[^\]]*\]|\s+!\S*)*)\s+(\d+(?:\.\d+)?)\s+ms((?:\s+!\S+)*)|(\d+(?:\.\d+)?)\s+ms((?:\s+!\S+)*)|(\*)(?:\s+F=(\d+))?`)
	probeMTURE         = regexp.MustCompile(`\bF=(\d+)`)
)

// parseLinuxTraceroute extracts a [pb.TracerouteParsed] from raw
// iputils traceroute output, or nil when the header is missing.
func parseLinuxTraceroute(raw []byte) *pb.TracerouteParsed {
	if len(raw) > 16384 {
		return nil
	}
	text := string(raw)
	if strings.Count(text, "\n") > 128 {
		return nil
	}
	for line := range strings.SplitSeq(text, "\n") {
		if len(line) > 512 {
			return nil
		}
	}
	if !strings.Contains(text, "traceroute to") {
		return nil
	}
	tp := &pb.TracerouteParsed{}

	if m := tracerouteHeaderRE.FindStringSubmatch(text); len(m) >= 2 {
		tp.Target = m[1]
		if len(m) > 2 && m[2] != "" {
			tp.Source = m[2]
		}
	} else {
		return nil
	}

	for line := range strings.SplitSeq(text, "\n") {
		if len(line) > 2048 {
			continue
		}
		if hop := parseLinuxTracerouteHopLine(line); hop != nil {
			tp.Hops = append(tp.Hops, hop)
		}
	}

	if len(tp.Hops) == 0 {
		return nil
	}
	return tp
}

func parseLinuxTracerouteHopLine(line string) *pb.TracerouteHop {
	m := hopLineRE.FindStringSubmatch(line)
	if m == nil {
		return nil
	}
	ttl64, err := strconv.ParseUint(m[1], 10, 32)
	if err != nil {
		return nil
	}
	hop := &pb.TracerouteHop{Ttl: uint32(ttl64)}
	rest := m[2]
	hadResponder := false
	var lastIP, lastHostname string
	var lastASN uint32
	var lastMPLS []*pb.MPLSLabel
	for _, p := range probeRE.FindAllStringSubmatch(rest, -1) {
		switch {
		case p[5] != "":
			probe := &pb.TracerouteProbe{}
			if p[1] != "" {
				probe.Hostname = p[1]
				probe.Ip = p[2]
			} else {
				probe.Ip = p[3]
			}
			if v, err := strconv.ParseFloat(p[5], 32); err == nil {
				probe.RttMs = float32(v)
			}
			if p[4] != "" {
				probe.Asn, probe.MplsLabels = parseProbeMeta(p[4])
				if fm := probeMTURE.FindStringSubmatch(p[4]); len(fm) == 2 {
					if v, err := strconv.ParseUint(fm[1], 10, 32); err == nil {
						probe.Mtu = uint32(v)
					}
				}
				probe.Annotations = append(probe.Annotations, parseProbeAnnotations(p[4])...)
			}
			if p[6] != "" {
				probe.Annotations = append(probe.Annotations, parseProbeAnnotations(p[6])...)
			}
			hop.Probes = append(hop.Probes, probe)
			lastIP = probe.Ip
			lastHostname = probe.Hostname
			lastASN = probe.Asn
			lastMPLS = probe.MplsLabels
			hadResponder = true
		case p[7] != "":
			if !hadResponder {
				continue
			}
			probe := &pb.TracerouteProbe{
				Ip:          lastIP,
				Hostname:    lastHostname,
				Asn:         lastASN,
				MplsLabels:  cloneMPLSLabels(lastMPLS),
				Annotations: parseProbeAnnotations(p[8]),
			}
			if v, err := strconv.ParseFloat(p[7], 32); err == nil {
				probe.RttMs = float32(v)
			}
			hop.Probes = append(hop.Probes, probe)
		case p[9] == "*":
			probe := &pb.TracerouteProbe{}
			if p[10] != "" {
				if v, err := strconv.ParseUint(p[10], 10, 32); err == nil {
					probe.Mtu = uint32(v)
				}
			}
			hop.Probes = append(hop.Probes, probe)
		}
	}
	if len(hop.Probes) == 0 {
		hop.Probes = append(hop.Probes, &pb.TracerouteProbe{})
	}
	return hop
}
