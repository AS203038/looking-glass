package parse

import (
	"bufio"
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	gotextfsm "github.com/sirikothe/gotextfsm"
	"google.golang.org/protobuf/proto"
)

//go:embed all:textfsm
var templates embed.FS

// errTemplateMissing is returned when no template body can be located.
var errTemplateMissing = errors.New("textfsm template not found")

// templateCache memoises parsed TextFSM bodies keyed by template name.
var templateCache sync.Map

// resolveTemplate returns the parsed TextFSM for the named template,
// consulting the operator overlay first and the embedded asset set second.
// Parsed templates are cached for the lifetime of the process.
func resolveTemplate(name string) (gotextfsm.TextFSM, error) {
	if name == "" {
		return gotextfsm.TextFSM{}, errTemplateMissing
	}
	if cached, ok := templateCache.Load(name); ok {
		return parseCopy(cached.(gotextfsm.TextFSM)), nil
	}
	body, err := readTemplateBody(name)
	if err != nil {
		return gotextfsm.TextFSM{}, err
	}
	tpl := gotextfsm.TextFSM{}
	if err := tpl.ParseString(body); err != nil {
		return gotextfsm.TextFSM{}, fmt.Errorf("textfsm template %q parse: %w", name, err)
	}
	templateCache.Store(name, tpl)
	return parseCopy(tpl), nil
}

// parseCopy gives tpl its own Values and States maps so concurrent or incremental
// parses never race or panic after reaching End.
func parseCopy(tpl gotextfsm.TextFSM) gotextfsm.TextFSM {
	tpl.Values = maps.Clone(tpl.Values)
	tpl.States = maps.Clone(tpl.States)
	if tpl.States == nil {
		tpl.States = make(map[string]gotextfsm.TextFSMState)
	}
	if _, ok := tpl.States["End"]; !ok {
		tpl.States["End"] = gotextfsm.TextFSMState{}
	}
	return tpl
}

func templateUsesFillup(tpl gotextfsm.TextFSM) bool {
	for _, v := range tpl.Values {
		if slices.Contains(v.Options, "Fillup") {
			return true
		}
	}
	return false
}

// readTemplateBody locates a template body under `$ROUTER_DIR/textfsm/`
// (operator overlay) or the embedded asset set, trying `.textfsm` then
// `.tfsm`. Returns errTemplateMissing when neither source resolves.
func readTemplateBody(name string) (string, error) {
	if name == "" || strings.Contains(name, "..") || strings.ContainsAny(name, `/\`) || filepath.Base(name) != name {
		return "", fmt.Errorf("textfsm template %q: invalid template name", name)
	}
	rd := os.Getenv("ROUTER_DIR")
	if rd != "" {
		for _, ext := range []string{".textfsm", ".tfsm"} {
			p := filepath.Join(rd, "textfsm", name+ext)
			if data, err := os.ReadFile(p); err == nil {
				return string(data), nil
			}
		}
	}
	for _, ext := range []string{".textfsm", ".tfsm"} {
		p := "textfsm/" + name + ext
		if data, err := templates.ReadFile(p); err == nil {
			return string(data), nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("textfsm template %q: %w", name, err)
		}
	}
	return "", errTemplateMissing
}

// TextFSMParser is the [Parser] backed by the gotextfsm engine.
type TextFSMParser struct{}

// Name implements [Parser].
func (TextFSMParser) Name() string { return "textfsm" }

// NewStream implements [Parser] by returning an incremental TextFSM stream
// that feeds complete lines to gotextfsm and emits records mid-command unless
// the template declares a Fillup value.
func (p TextFSMParser) NewStream(op Op, cfg Config) Stream {
	parseLog.Debug("parser stream start",
		slog.String("parser", "textfsm"),
		slog.String("op", string(op)),
		slog.String("template", cfg.Template))
	switch {
	case op == OpPing, op == OpTraceroute, op == OpBGPSummary, isBGPPathOp(op):
	default:
		parseLog.Warn("textfsm parser has no projection",
			slog.String("op", string(op)))
		return &staticResultStream{res: Failed(pb.ParserKind_PARSER_KIND_TEXTFSM)}
	}
	tpl, err := resolveTemplate(cfg.Template)
	if err != nil {
		if errors.Is(err, errTemplateMissing) {
			parseLog.Warn("textfsm template missing",
				slog.String("op", string(op)),
				slog.String("template", cfg.Template))
			return &staticResultStream{res: Missing(pb.ParserKind_PARSER_KIND_TEXTFSM)}
		}
		parseLog.Error("textfsm template load failed",
			slog.String("op", string(op)),
			slog.String("template", cfg.Template),
			slog.Any("err", err))
		return &staticResultStream{res: Failed(pb.ParserKind_PARSER_KIND_TEXTFSM)}
	}
	out := gotextfsm.ParserOutput{}
	out.Reset(tpl)
	return &textfsmStream{
		op:        op,
		cfg:       cfg,
		tpl:       tpl,
		out:       out,
		hasFillup: templateUsesFillup(tpl),
	}
}

// Parse runs the configured TextFSM template via [CollectAll] for legacy unary callers.
func (p TextFSMParser) Parse(op Op, raw []byte, cfg Config) Result {
	return CollectAll(p, op, raw, cfg)
}

type textfsmStream struct {
	op           Op
	cfg          Config
	tpl          gotextfsm.TextFSM
	out          gotextfsm.ParserOutput
	lineBuf      []byte
	scanBuf      []byte
	hasFillup    bool
	failed       bool
	emittedMeta  bool
	emittedFirst bool
	localASN     uint32
	routerID     string
	totalPeers   int
	totalPaths   int
	pendingPeers []*pb.BGPPeer
	pendingPaths []*pb.BGPPath
	pingAcc      pingAccumulator
	pingSummary  *pb.PingStats
	trTarget     string
	trSource     string
	trHops       []*pb.TracerouteHop
}

func (s *textfsmStream) Feed(chunk []byte, emit func(StreamEvent) error) error {
	if s.failed || len(chunk) == 0 {
		return nil
	}
	s.lineBuf = append(s.lineBuf, chunk...)
	idx := bytes.LastIndexByte(s.lineBuf, '\n')
	if idx < 0 {
		if len(s.lineBuf) > 4*1024*1024 {
			parseLog.Error("textfsm line buffer exceeded 4 MiB",
				slog.String("op", string(s.op)),
				slog.String("template", s.cfg.Template))
			s.failed = true
			s.lineBuf = nil
		}
		return nil
	}
	if s.scanBuf == nil {
		s.scanBuf = make([]byte, 0, 64*1024)
	}
	scanner := bufio.NewScanner(bytes.NewReader(s.lineBuf[:idx+1]))
	scanner.Buffer(s.scanBuf, 4*1024*1024)
	if err := s.out.ParseTextScanner(scanner, s.tpl, false); err != nil {
		parseLog.Error("textfsm exec failed",
			slog.String("op", string(s.op)),
			slog.String("template", s.cfg.Template),
			slog.Any("err", err))
		s.failed = true
		s.lineBuf = nil
		return nil
	}
	rem := len(s.lineBuf) - (idx + 1)
	copy(s.lineBuf, s.lineBuf[idx+1:])
	s.lineBuf = s.lineBuf[:rem]

	if !s.hasFillup && (s.op == OpPing || s.op == OpTraceroute || s.op == OpBGPSummary || isBGPPathOp(s.op)) && len(s.out.Dict) > 0 {
		records := s.out.Dict
		err := s.emitRecords(records, emit)
		clear(records)
		s.out.Dict = s.out.Dict[:0]
		return err
	}
	return nil
}

func (s *textfsmStream) Finish(emit func(StreamEvent) error) (Result, error) {
	if s.failed {
		return Failed(pb.ParserKind_PARSER_KIND_TEXTFSM), nil
	}
	var err error
	if len(s.lineBuf) > 0 {
		if s.scanBuf == nil {
			s.scanBuf = make([]byte, 0, 64*1024)
		}
		scanner := bufio.NewScanner(bytes.NewReader(s.lineBuf))
		scanner.Buffer(s.scanBuf, 4*1024*1024)
		err = s.out.ParseTextScanner(scanner, s.tpl, true)
		s.lineBuf = nil
	} else {
		err = s.out.ParseTextString("", s.tpl, true)
	}
	if err != nil {
		parseLog.Error("textfsm exec failed",
			slog.String("op", string(s.op)),
			slog.String("template", s.cfg.Template),
			slog.Any("err", err))
		return Failed(pb.ParserKind_PARSER_KIND_TEXTFSM), nil
	}
	records := s.out.Dict
	switch s.op {
	case OpPing:
		s.out.Dict = nil
		if err := s.emitRecords(records, emit); err != nil {
			return Result{}, err
		}
		stats := s.pingSummary
		if stats == nil && s.pingAcc.received > 0 {
			stats = s.pingAcc.snapshot()
		}
		if stats == nil || (stats.PacketsSent == 0 && stats.PacketsReceived == 0 && stats.Target == "") {
			return Failed(pb.ParserKind_PARSER_KIND_TEXTFSM), nil
		}
		parseLog.Debug("parser ok",
			slog.String("parser", "textfsm"),
			slog.String("op", string(s.op)),
			slog.String("template", s.cfg.Template),
			slog.Uint64("sent", uint64(stats.PacketsSent)),
			slog.Uint64("received", uint64(stats.PacketsReceived)))
		return OK(pb.ParserKind_PARSER_KIND_TEXTFSM, proto.Message(stats)), nil
	case OpTraceroute:
		s.out.Dict = nil
		if err := s.emitRecords(records, emit); err != nil {
			return Result{}, err
		}
		if len(s.trHops) == 0 {
			return Failed(pb.ParserKind_PARSER_KIND_TEXTFSM), nil
		}
		parseLog.Debug("parser ok",
			slog.String("parser", "textfsm"),
			slog.String("op", string(s.op)),
			slog.String("template", s.cfg.Template),
			slog.Int("hops", len(s.trHops)))
		return OK(pb.ParserKind_PARSER_KIND_TEXTFSM, proto.Message(&pb.TracerouteParsed{
			Target: s.trTarget,
			Source: s.trSource,
			Hops:   s.trHops,
		})), nil
	case OpBGPSummary:
		s.out.Dict = nil
		if err := s.emitRecords(records, emit); err != nil {
			return Result{}, err
		}
		if err := s.flushPeers(emit, true); err != nil {
			return Result{}, err
		}
		if !s.emittedMeta && (s.localASN != 0 || s.routerID != "") {
			s.emittedMeta = true
			if err := emit(StreamEvent{LocalASN: s.localASN, RouterID: s.routerID}); err != nil {
				return Result{}, err
			}
		}
		parseLog.Debug("parser ok",
			slog.String("parser", "textfsm"),
			slog.String("op", string(s.op)),
			slog.String("template", s.cfg.Template),
			slog.Int("peers", s.totalPeers))
		return OK(pb.ParserKind_PARSER_KIND_TEXTFSM, nil), nil
	default:
		s.out.Dict = nil
		if err := s.emitRecords(records, emit); err != nil {
			return Result{}, err
		}
		if err := s.flushPaths(emit, true); err != nil {
			return Result{}, err
		}
		parseLog.Debug("parser ok",
			slog.String("parser", "textfsm"),
			slog.String("op", string(s.op)),
			slog.String("template", s.cfg.Template),
			slog.Int("paths", s.totalPaths))
		return OK(pb.ParserKind_PARSER_KIND_TEXTFSM, nil), nil
	}
}

func (s *textfsmStream) emitRecords(records []map[string]interface{}, emit func(StreamEvent) error) error {
	switch s.op {
	case OpPing:
		for _, rec := range records {
			target := recString(rec, "target")
			source := recString(rec, "source")
			s.pingAcc.setMeta(target, source)
			isSummary := recString(rec, "packets_sent") != "" ||
				recString(rec, "packets_received") != "" ||
				recString(rec, "rtt_avg_ms") != ""
			if isSummary {
				sent := recUint32(rec, "packets_sent")
				recv := recUint32(rec, "packets_received")
				stats := &pb.PingStats{
					Target:          target,
					Source:          source,
					PacketsSent:     sent,
					PacketsReceived: recv,
					LossPct:         derivePingLossPct(rec, sent, recv),
					RttMinMs:        recPingMillis(rec, "rtt_min_ms", "rtt_min_us"),
					RttAvgMs:        recPingMillis(rec, "rtt_avg_ms", "rtt_avg_us"),
					RttMaxMs:        recPingMillis(rec, "rtt_max_ms", "rtt_max_us"),
					RttMdevMs:       recFloat32(rec, "rtt_mdev_ms"),
				}
				if stats.Target == "" {
					stats.Target = s.pingAcc.target
				}
				if stats.Source == "" {
					stats.Source = s.pingAcc.source
				}
				if stats.PacketsSent != 0 || stats.PacketsReceived != 0 || stats.Target != "" {
					s.pingSummary = stats
				}
				continue
			}
			if recString(rec, "rtt_ms") != "" || recString(rec, "rtt_us") != "" || recString(rec, "seq") != "" {
				seqStr := recString(rec, "seq")
				var seq uint32
				hasSeq := false
				if seqStr != "" {
					if v, err := strconv.ParseUint(seqStr, 10, 32); err == nil {
						seq = uint32(v)
						hasSeq = true
					}
				}
				rttMs := float64(recFloat32(rec, "rtt_ms")) + float64(recFloat32(rec, "rtt_us"))/1000.0
				s.pingAcc.addProbe(seq, hasSeq, rttMs)
				if err := emit(StreamEvent{Ping: s.pingAcc.snapshot()}); err != nil {
					return err
				}
			}
		}
		return nil
	case OpTraceroute:
		var batch []*pb.TracerouteHop
		for _, rec := range records {
			if s.trTarget == "" {
				s.trTarget = recString(rec, "target")
			}
			if s.trSource == "" {
				s.trSource = recString(rec, "source")
			}
			ttl := recUint32(rec, "ttl")
			probes := projectProbes(rec)
			if len(probes) == 0 {
				probes = []*pb.TracerouteProbe{{}}
			}
			if ttl != 0 && len(s.trHops) > 0 && s.trHops[len(s.trHops)-1].Ttl == ttl {
				s.trHops[len(s.trHops)-1].Probes = append(s.trHops[len(s.trHops)-1].Probes, probes...)
			} else {
				s.trHops = append(s.trHops, &pb.TracerouteHop{Ttl: ttl, Probes: probes})
			}
			if ttl != 0 && len(batch) > 0 && batch[len(batch)-1].Ttl == ttl {
				batch[len(batch)-1].Probes = append(batch[len(batch)-1].Probes, probes...)
			} else {
				probesCopy := make([]*pb.TracerouteProbe, len(probes))
				copy(probesCopy, probes)
				batch = append(batch, &pb.TracerouteHop{Ttl: ttl, Probes: probesCopy})
			}
		}
		if len(batch) > 0 {
			return emit(StreamEvent{Hops: batch, Target: s.trTarget, Source: s.trSource})
		}
		return nil
	case OpBGPSummary:
		for _, rec := range records {
			if s.localASN == 0 {
				if asn := recUint32(rec, "local_asn"); asn != 0 {
					s.localASN = asn
				}
			}
			if s.routerID == "" {
				if rid := recString(rec, "router_id"); rid != "" {
					s.routerID = rid
				}
			}
			if peer := projectBGPPeerRecord(rec); peer != nil {
				s.pendingPeers = append(s.pendingPeers, peer)
				s.totalPeers++
			}
		}
		return s.flushPeers(emit, false)
	default:
		for _, rec := range records {
			if path := projectBGPPathRecord(rec); path != nil {
				s.pendingPaths = append(s.pendingPaths, path)
				s.totalPaths++
			}
		}
		return s.flushPaths(emit, false)
	}
}

func (s *textfsmStream) flushPeers(emit func(StreamEvent) error, final bool) error {
	for len(s.pendingPeers) >= DefaultStreamBatchSize || ((!s.emittedFirst || final) && len(s.pendingPeers) > 0) {
		end := min(len(s.pendingPeers), DefaultStreamBatchSize)
		batch := make([]*pb.BGPPeer, end)
		copy(batch, s.pendingPeers[:end])
		rem := copy(s.pendingPeers, s.pendingPeers[end:])
		s.pendingPeers = s.pendingPeers[:rem]
		s.emittedFirst = true
		ev := StreamEvent{Peers: batch}
		if !s.emittedMeta && (s.localASN != 0 || s.routerID != "") {
			ev.LocalASN = s.localASN
			ev.RouterID = s.routerID
			s.emittedMeta = true
		}
		if err := emit(ev); err != nil {
			return err
		}
	}
	return nil
}

func (s *textfsmStream) flushPaths(emit func(StreamEvent) error, final bool) error {
	for len(s.pendingPaths) >= DefaultStreamBatchSize || ((!s.emittedFirst || final) && len(s.pendingPaths) > 0) {
		end := min(len(s.pendingPaths), DefaultStreamBatchSize)
		batch := make([]*pb.BGPPath, end)
		copy(batch, s.pendingPaths[:end])
		rem := copy(s.pendingPaths, s.pendingPaths[end:])
		s.pendingPaths = s.pendingPaths[:rem]
		s.emittedFirst = true
		if err := emit(StreamEvent{Paths: batch}); err != nil {
			return err
		}
	}
	return nil
}

func (s *textfsmStream) Close() {
	s.lineBuf = nil
	s.scanBuf = nil
	s.out.Dict = nil
	s.pendingPeers = nil
	s.pendingPaths = nil
	s.pingSummary = nil
	s.trHops = nil
}

var upperColumns = map[string]string{
	"target":            "TARGET",
	"source":            "SOURCE",
	"packets_sent":      "PACKETS_SENT",
	"packets_received":  "PACKETS_RECEIVED",
	"loss_pct":          "LOSS_PCT",
	"rtt_min_ms":        "RTT_MIN_MS",
	"rtt_avg_ms":        "RTT_AVG_MS",
	"rtt_max_ms":        "RTT_MAX_MS",
	"rtt_mdev_ms":       "RTT_MDEV_MS",
	"ttl":               "TTL",
	"ip":                "IP",
	"hostname":          "HOSTNAME",
	"rtt_ms":            "RTT_MS",
	"asn":               "ASN",
	"meta":              "META",
	"ann":               "ANN",
	"mtu":               "MTU",
	"local_asn":         "LOCAL_ASN",
	"router_id":         "ROUTER_ID",
	"peer_ip":           "PEER_IP",
	"peer_asn":          "PEER_ASN",
	"description":       "DESCRIPTION",
	"state":             "STATE",
	"state_detail":      "STATE_DETAIL",
	"uptime":            "UPTIME",
	"prefixes_received": "PREFIXES_RECEIVED",
	"prefixes_accepted": "PREFIXES_ACCEPTED",
	"prefixes_sent":     "PREFIXES_SENT",
	"address_family":    "ADDRESS_FAMILY",
	"prefix":            "PREFIX",
	"nexthop":           "NEXTHOP",
	"as_path":           "AS_PATH",
	"origin":            "ORIGIN",
	"med":               "MED",
	"local_pref":        "LOCAL_PREF",
	"communities":       "COMMUNITIES",
	"large_communities": "LARGE_COMMUNITIES",
	"best":              "BEST",
	"age":               "AGE",
}

func upperColumn(name string) string {
	if u, ok := upperColumns[name]; ok {
		return u
	}
	return strings.ToUpper(name)
}

// recVal returns the value of the named column from rec, accepting the
// template's case or its upper-snake-case form. Returns nil if absent.
func recVal(rec map[string]interface{}, name string) interface{} {
	if v, ok := rec[name]; ok {
		return v
	}
	if v, ok := rec[upperColumn(name)]; ok {
		return v
	}
	return nil
}

// recString returns the named column as a single string. List-shaped
// columns return their first element; absent columns return "".
func recString(rec map[string]interface{}, name string) string {
	switch v := recVal(rec, name).(type) {
	case string:
		return v
	case []string:
		if len(v) > 0 {
			return v[0]
		}
	}
	return ""
}

// recStringList returns the named column as a string slice. A `Value List`
// column is returned as-is; a single string is split on whitespace/commas.
func recStringList(rec map[string]interface{}, name string) []string {
	switch v := recVal(rec, name).(type) {
	case []string:
		return v
	case string:
		if v == "" {
			return nil
		}
		return splitListToken(v)
	}
	return nil
}

// splitListToken splits a single token on whitespace and commas,
// dropping empty fragments.
func splitListToken(s string) []string {
	out := make([]string, 0, 4)
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	}) {
		if part != "" {
			out = append(out, part)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func splitASPathToken(s string) []string {
	out := make([]string, 0, 4)
	for _, part := range strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '{' || r == '}' || r == '(' || r == ')'
	}) {
		if part != "" {
			out = append(out, part)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// recCommunityList extracts communities or large communities, normalising
// BIRD tuple syntax `(65000, 100)` / `(203038, 1, 100)` into `65000:100`.
func recCommunityList(rec map[string]interface{}, name string) []string {
	switch v := recVal(rec, name).(type) {
	case []string:
		var out []string
		for _, item := range v {
			out = append(out, parseCommunityTokens(item)...)
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case string:
		if v == "" {
			return nil
		}
		return parseCommunityTokens(v)
	}
	return nil
}

func parseCommunityTokens(s string) []string {
	if !strings.ContainsRune(s, '(') {
		return splitListToken(s)
	}
	var out []string
	i := 0
	for i < len(s) {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '(' {
			end := strings.IndexByte(s[i+1:], ')')
			if end >= 0 {
				inner := s[i+1 : i+1+end]
				parts := strings.FieldsFunc(inner, func(r rune) bool {
					return r == ',' || r == ' ' || r == '\t'
				})
				if len(parts) >= 2 {
					out = append(out, strings.Join(parts, ":"))
				}
				i += end + 2
				continue
			}
		}
		j := i
		for j < len(s) && s[j] != ' ' && s[j] != '\t' && s[j] != ',' && s[j] != '(' {
			j++
		}
		if j > i {
			out = append(out, s[i:j])
		}
		i = j
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func derivePingLossPct(rec map[string]interface{}, sent, recv uint32) float32 {
	if recString(rec, "loss_pct") != "" {
		return recFloat32(rec, "loss_pct")
	}
	if sent > 0 && recv <= sent {
		return float32(sent-recv) / float32(sent) * 100
	}
	return 0
}

func recPingMillis(rec map[string]interface{}, msCol, usCol string) float32 {
	return recFloat32(rec, msCol) + recFloat32(rec, usCol)/1000.0
}

// recUint32 returns the named column parsed as a uint32, or 0 on miss/error.
func recUint32(rec map[string]interface{}, name string) uint32 {
	s := recString(rec, name)
	if s == "" {
		return 0
	}
	if v, err := strconv.ParseUint(s, 10, 32); err == nil {
		return uint32(v)
	}
	return 0
}

// recASN returns the named column as an AS number in asplain ("65546") or asdot ("1.10") notation, or 0 on miss/error.
func recASN(rec map[string]interface{}, name string) uint32 {
	hi, lo, dot := strings.Cut(recString(rec, name), ".")
	if !dot {
		return recUint32(rec, name)
	}
	h, errH := strconv.ParseUint(hi, 10, 16)
	l, errL := strconv.ParseUint(lo, 10, 16)
	if errH != nil || errL != nil {
		return 0
	}
	return uint32(h)<<16 | uint32(l)
}

// recUint64 returns the named column parsed as a uint64, or 0 on miss/error.
func recUint64(rec map[string]interface{}, name string) uint64 {
	s := recString(rec, name)
	if s == "" {
		return 0
	}
	if v, err := strconv.ParseUint(s, 10, 64); err == nil {
		return v
	}
	return 0
}

// recFloat32 returns the named column parsed as a float32, or 0 on miss/error.
func recFloat32(rec map[string]interface{}, name string) float32 {
	s := recString(rec, name)
	if s == "" {
		return 0
	}
	if v, err := strconv.ParseFloat(s, 32); err == nil {
		return float32(v)
	}
	return 0
}

// recBool returns the named column as a bool, recognising the
// vendor-specific best-path markers (`best`, `*`, `>`, `A`, …) plus
// the canonical `true`/`1`/`yes`/`y` tokens.
func recBool(rec map[string]interface{}, name string) bool {
	switch strings.ToLower(recString(rec, name)) {
	case "true", "1", "yes", "y",
		"*", "*bgp", ">", "a", "best":
		return true
	default:
		return false
	}
}

// recUint32List returns the named column as a []uint32, splitting any
// embedded whitespace/comma-separated tokens. Entries that fail to parse
// as decimals are dropped.
func recUint32List(rec map[string]interface{}, name string) []uint32 {
	return uint32ListFromVal(recVal(rec, name))
}

func uint32ListFromVal(val interface{}) []uint32 {
	var raw []string
	switch v := val.(type) {
	case []string:
		raw = v
	case string:
		if v != "" {
			raw = splitListToken(v)
		}
	}
	expanded := make([]string, 0, len(raw))
	for _, s := range raw {
		if strings.ContainsAny(s, " \t,{}()") {
			expanded = append(expanded, splitASPathToken(s)...)
		} else {
			expanded = append(expanded, s)
		}
	}
	out := make([]uint32, 0, len(expanded))
	for _, s := range expanded {
		if v, err := strconv.ParseUint(s, 10, 32); err == nil {
			out = append(out, uint32(v))
		}
	}
	return out
}

// recAgeSeconds returns the named column parsed as a seconds count, see [ageSeconds].
// Accepts `HH:MM:SS`, compound (`1d02h03m04s`, `1w`) and bare-integer
// forms. Returns 0 on any unrecognised input.
func recAgeSeconds(rec map[string]interface{}, name string) uint64 {
	return ageSeconds(strings.TrimSpace(recString(rec, name)))
}

// clockSeconds parses "M:SS" or "H:MM:SS". ok is false when a part is not a number or a part after the first is above 59.
func clockSeconds(s string) (uint64, bool) {
	first, rest, ok := strings.Cut(s, ":")
	if !ok {
		return 0, false
	}
	v0, err := strconv.ParseUint(first, 10, 64)
	if err != nil {
		return 0, false
	}
	second, third, hasThird := strings.Cut(rest, ":")
	if strings.Contains(third, ":") {
		return 0, false
	}
	v1, err := strconv.ParseUint(second, 10, 64)
	if err != nil || v1 > 59 {
		return 0, false
	}
	if !hasThird {
		return v0*60 + v1, true
	}
	v2, err := strconv.ParseUint(third, 10, 64)
	if err != nil || v2 > 59 {
		return 0, false
	}
	return (v0*60+v1)*60 + v2, true
}

// ageSeconds parses an age such as "1d2h", "0:01:00", Junos "5:55" (M:SS) or Junos "32w6d 9:04:08".
func ageSeconds(s string) uint64 {
	if s == "" {
		return 0
	}
	if i := strings.LastIndexFunc(s, unicode.IsSpace); i >= 0 {
		// Only a compound duration ("32w6d") comes before the whitespace; a date such as "Aug 25 2025 16" is not an age.
		d := strings.TrimSpace(s[:i])
		if strings.Trim(d, "0123456789wdhmsWDHMS") != "" || !strings.ContainsAny(d, "wdhmsWDHMS") {
			return 0
		}
		c, ok := clockSeconds(strings.TrimSpace(s[i:]))
		if !ok {
			return 0
		}
		return ageSeconds(d) + c
	}
	if strings.Contains(s, ":") {
		c, _ := clockSeconds(s)
		return c
	}
	var total uint64
	var cur uint64
	matched := false
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			cur = cur*10 + uint64(r-'0')
		case r == 'w' || r == 'W':
			total += cur * 7 * 86400
			cur = 0
			matched = true
		case r == 'd' || r == 'D':
			total += cur * 86400
			cur = 0
			matched = true
		case r == 'h' || r == 'H':
			total += cur * 3600
			cur = 0
			matched = true
		case r == 'm' || r == 'M':
			total += cur * 60
			cur = 0
			matched = true
		case r == 's' || r == 'S':
			total += cur
			cur = 0
			matched = true
		}
	}
	if matched {
		return total
	}
	if v, err := strconv.ParseUint(s, 10, 64); err == nil {
		return v
	}
	return 0
}

// tfsmPingResult projects a ping record list into [pb.PingStats].
func tfsmPingResult(records []map[string]interface{}) Result {
	if len(records) == 0 {
		return Failed(pb.ParserKind_PARSER_KIND_TEXTFSM)
	}
	rec := records[0]
	sent := recUint32(rec, "packets_sent")
	recv := recUint32(rec, "packets_received")
	stats := &pb.PingStats{
		Target:          recString(rec, "target"),
		Source:          recString(rec, "source"),
		PacketsSent:     sent,
		PacketsReceived: recv,
		LossPct:         derivePingLossPct(rec, sent, recv),
		RttMinMs:        recPingMillis(rec, "rtt_min_ms", "rtt_min_us"),
		RttAvgMs:        recPingMillis(rec, "rtt_avg_ms", "rtt_avg_us"),
		RttMaxMs:        recPingMillis(rec, "rtt_max_ms", "rtt_max_us"),
		RttMdevMs:       recFloat32(rec, "rtt_mdev_ms"),
	}
	if stats.PacketsSent == 0 && stats.PacketsReceived == 0 && stats.Target == "" {
		return Failed(pb.ParserKind_PARSER_KIND_TEXTFSM)
	}
	return OK(pb.ParserKind_PARSER_KIND_TEXTFSM, proto.Message(stats))
}

// tfsmTracerouteResult projects a traceroute record list into
// [pb.TracerouteParsed], coalescing records sharing the same TTL into a
// single hop with multiple probes. Empty hops produce a single synthetic
// empty probe so the UI can render a "no response" row.
func tfsmTracerouteResult(records []map[string]interface{}) Result {
	if len(records) == 0 {
		return Failed(pb.ParserKind_PARSER_KIND_TEXTFSM)
	}
	tp := &pb.TracerouteParsed{}
	tp.Target = recString(records[0], "target")
	tp.Source = recString(records[0], "source")
	var current *pb.TracerouteHop
	for _, rec := range records {
		ttl := recUint32(rec, "ttl")
		probes := projectProbes(rec)
		if len(probes) == 0 {
			probes = []*pb.TracerouteProbe{{}}
		}
		if ttl != 0 && current != nil && current.Ttl == ttl {
			current.Probes = append(current.Probes, probes...)
			continue
		}
		current = &pb.TracerouteHop{Ttl: ttl, Probes: probes}
		tp.Hops = append(tp.Hops, current)
	}
	if len(tp.Hops) == 0 {
		return Failed(pb.ParserKind_PARSER_KIND_TEXTFSM)
	}
	return OK(pb.ParserKind_PARSER_KIND_TEXTFSM, proto.Message(tp))
}

// projectProbes extracts one or more [pb.TracerouteProbe] entries from
// a single record. Numbered columns (`ip1`/`rtt_ms1`/…) take precedence
// over the single-probe `ip`/`rtt_ms`/… convention.
func projectProbes(rec map[string]interface{}) []*pb.TracerouteProbe {
	var probes []*pb.TracerouteProbe
	var rawRTTs []string
	sawNumbered := false
	for i := 1; i <= 9; i++ {
		suffix := strconv.Itoa(i)
		if !columnDeclared(rec, "ip"+suffix) &&
			!columnDeclared(rec, "rtt_ms"+suffix) &&
			!columnDeclared(rec, "hostname"+suffix) {
			break
		}
		sawNumbered = true
		rawRTT := recString(rec, "rtt_ms"+suffix)
		rawIP := recString(rec, "ip"+suffix)
		rawHost := recString(rec, "hostname"+suffix)
		rawRTTs = append(rawRTTs, rawRTT)
		asn := recUint32(rec, "asn"+suffix)
		metaASN, labels := parseProbeMeta(recString(rec, "meta"+suffix))
		if asn == 0 {
			asn = metaASN
		}
		anns := parseProbeAnnotations(recString(rec, "ann"+suffix))
		mtu := recUint32(rec, "mtu"+suffix)
		probes = append(probes, &pb.TracerouteProbe{
			Ip:          rawIP,
			Hostname:    rawHost,
			RttMs:       recFloat32(rec, "rtt_ms"+suffix),
			Asn:         asn,
			MplsLabels:  labels,
			Annotations: anns,
			Mtu:         mtu,
		})
	}
	if sawNumbered {
		// Trim trailing fully-empty slots so timeouts at the tail of a
		// hop don't materialise as synthetic empty probes.
		for len(probes) > 0 {
			n := len(probes) - 1
			last := probes[n]
			if last.Ip == "" && last.Hostname == "" && rawRTTs[n] == "" && last.Asn == 0 &&
				len(last.MplsLabels) == 0 && len(last.Annotations) == 0 && last.Mtu == 0 {
				probes = probes[:n]
				rawRTTs = rawRTTs[:n]
				continue
			}
			break
		}
		return probes
	}

	ip := recString(rec, "ip")
	host := recString(rec, "hostname")
	rtt := recFloat32(rec, "rtt_ms")
	asn := recUint32(rec, "asn")
	metaASN, labels := parseProbeMeta(recString(rec, "meta"))
	if asn == 0 {
		asn = metaASN
	}
	anns := parseProbeAnnotations(recString(rec, "ann"))
	mtu := recUint32(rec, "mtu")
	if ip == "" && host == "" && rtt == 0 && asn == 0 && len(labels) == 0 && len(anns) == 0 && mtu == 0 {
		return nil
	}
	return []*pb.TracerouteProbe{{
		Ip: ip, Hostname: host, RttMs: rtt, Asn: asn,
		MplsLabels: labels, Annotations: anns, Mtu: mtu,
	}}
}

// columnDeclared reports whether rec contains a key matching name, in
// either the exact-case or upper-snake-case form.
func columnDeclared(rec map[string]interface{}, name string) bool {
	if _, ok := rec[name]; ok {
		return true
	}
	if _, ok := rec[upperColumn(name)]; ok {
		return true
	}
	return false
}

func projectBGPPeerRecord(rec map[string]interface{}) *pb.BGPPeer {
	ip := recString(rec, "peer_ip")
	if ip == "" {
		return nil
	}
	state := strings.ToLower(recString(rec, "state"))
	pfxRecv := recUint64(rec, "prefixes_received")
	pfxAcc := recUint64(rec, "prefixes_accepted")
	pfxSent := recUint64(rec, "prefixes_sent")
	if state != "" && pfxRecv == 0 {
		if v, err := strconv.ParseUint(state, 10, 64); err == nil {
			pfxRecv = v
			state = "established"
		}
	}
	// A family line exists only for an established session, also with zero prefixes.
	if state == "" && (pfxRecv > 0 || pfxAcc > 0 || pfxSent > 0 || recString(rec, "address_family") != "") {
		state = "established"
	}
	switch state {
	case "estab", "establ", "e":
		state = "established"
	}
	return &pb.BGPPeer{
		PeerIp:           ip,
		PeerAsn:          recASN(rec, "peer_asn"),
		Description:      recString(rec, "description"),
		State:            state,
		StateDetail:      recString(rec, "state_detail"),
		UptimeSeconds:    recAgeSeconds(rec, "uptime"),
		PrefixesReceived: pfxRecv,
		PrefixesAccepted: pfxAcc,
		PrefixesSent:     pfxSent,
		AddressFamily:    recString(rec, "address_family"),
	}
}

// tfsmBGPSummaryResult projects a BGP-summary record list into
// [pb.BGPSummaryParsed]. The state column is normalised across vendor
// conventions (numeric prefix counts on Established sessions are migrated
// to prefixes_received, and vendor abbreviations are expanded). An empty
// peer list is reported as OK, not Failed.
func tfsmBGPSummaryResult(records []map[string]interface{}) Result {
	summary := &pb.BGPSummaryParsed{
		Peers: make([]*pb.BGPPeer, 0, len(records)),
	}
	if len(records) > 0 {
		summary.LocalAsn = recUint32(records[0], "local_asn")
		summary.RouterId = recString(records[0], "router_id")
	}
	for _, rec := range records {
		if peer := projectBGPPeerRecord(rec); peer != nil {
			summary.Peers = append(summary.Peers, peer)
		}
	}
	return OK(pb.ParserKind_PARSER_KIND_TEXTFSM, proto.Message(summary))
}

func projectBGPPathRecord(rec map[string]interface{}) *pb.BGPPath {
	nexthop := recString(rec, "nexthop")
	peerIP := recString(rec, "peer_ip")
	asPathVal := recVal(rec, "as_path")
	hasASPath := false
	switch v := asPathVal.(type) {
	case string:
		hasASPath = v != ""
	case []string:
		hasASPath = len(v) > 0
	}
	if nexthop == "" && peerIP == "" && !hasASPath {
		return nil
	}
	return &pb.BGPPath{
		Prefix:           recString(rec, "prefix"),
		Nexthop:          nexthop,
		AsPath:           uint32ListFromVal(asPathVal),
		Origin:           strings.ToLower(recString(rec, "origin")),
		Med:              recUint32(rec, "med"),
		LocalPref:        recUint32(rec, "local_pref"),
		Communities:      recCommunityList(rec, "communities"),
		LargeCommunities: recCommunityList(rec, "large_communities"),
		Best:             recBool(rec, "best"),
		PeerAsn:          recUint32(rec, "peer_asn"),
		PeerIp:           peerIP,
		AgeSeconds:       recAgeSeconds(rec, "age"),
	}
}

// tfsmBGPPathsResult projects a BGP-paths record list into [pb.BGPPaths].
// Records carrying no per-path discriminators (nexthop / peer_ip / as_path)
// are skipped to filter trailing Filldown-only residue. Empty path lists
// are reported as OK, not Failed.
func tfsmBGPPathsResult(records []map[string]interface{}) Result {
	paths := &pb.BGPPaths{
		Paths: make([]*pb.BGPPath, 0, len(records)),
	}
	for _, rec := range records {
		if path := projectBGPPathRecord(rec); path != nil {
			paths.Paths = append(paths.Paths, path)
		}
	}
	return OK(pb.ParserKind_PARSER_KIND_TEXTFSM, proto.Message(paths))
}
