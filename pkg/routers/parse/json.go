package parse

import (
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

// JSONParser is the [Parser] backed by vendor-native JSON output.
// The schema selector (Config.Schema) chooses the input shape:
// "frr_bgp_route_v1" for FRR route/community/aspath/peer-routes lookups, and
// "frr_bgp_summary_v1" for FRR summary lookups.
type JSONParser struct{}

// Name implements [Parser].
func (JSONParser) Name() string { return "native_json" }

// NewStream implements [Parser] by returning a streaming FRR JSON parser for op.
func (p JSONParser) NewStream(op Op, cfg Config) Stream {
	parseLog.Debug("parser stream start",
		slog.String("parser", "native_json"),
		slog.String("op", string(op)),
		slog.String("schema", cfg.Schema))
	switch {
	case isBGPPathOp(op):
		return newFRRJSONStream(func(dec *json.Decoder, pushEvent func(StreamEvent) bool) Result {
			return streamFRRBGPPaths(dec, op, cfg, pushEvent)
		})
	case op == OpBGPSummary:
		return newFRRJSONStream(func(dec *json.Decoder, pushEvent func(StreamEvent) bool) Result {
			return streamFRRBGPSummary(dec, op, cfg, pushEvent)
		})
	default:
		parseLog.Warn("native_json parser has no handler",
			slog.String("op", string(op)),
			slog.String("schema", cfg.Schema))
		return &staticResultStream{res: Missing(pb.ParserKind_PARSER_KIND_NATIVE_JSON)}
	}
}

// Parse implements [Parser] by collecting the streaming parser result for legacy unary callers.
func (p JSONParser) Parse(op Op, raw []byte, cfg Config) Result {
	return CollectAll(p, op, raw, cfg)
}

type jsonStep struct {
	ev       *StreamEvent
	needMore bool
	done     bool
	res      Result
}

type jsonChunkReader struct {
	inCh    <-chan []byte
	outCh   chan<- jsonStep
	closed  <-chan struct{}
	flushFn func() bool
	cur     []byte
	started bool
	eof     bool
}

func (r *jsonChunkReader) Read(p []byte) (int, error) {
	for len(r.cur) == 0 {
		if r.eof {
			return 0, io.EOF
		}
		if r.flushFn != nil {
			if !r.flushFn() {
				return 0, io.ErrClosedPipe
			}
		}
		if r.started {
			select {
			case r.outCh <- jsonStep{needMore: true}:
			case <-r.closed:
				return 0, io.ErrClosedPipe
			}
		}
		r.started = true
		select {
		case b, ok := <-r.inCh:
			if !ok {
				r.eof = true
				return 0, io.EOF
			}
			r.cur = b
		case <-r.closed:
			return 0, io.ErrClosedPipe
		}
	}
	n := copy(p, r.cur)
	r.cur = r.cur[n:]
	return n, nil
}

type frrJSONStream struct {
	inCh      chan []byte
	outCh     chan jsonStep
	closed    chan struct{}
	closeOnce sync.Once
	inOnce    sync.Once
	wg        sync.WaitGroup
	done      bool
	finalRes  Result
}

func newFRRJSONStream(run func(dec *json.Decoder, pushEvent func(StreamEvent) bool) Result) *frrJSONStream {
	s := &frrJSONStream{
		inCh:   make(chan []byte),
		outCh:  make(chan jsonStep),
		closed: make(chan struct{}),
	}
	var flushHook func() bool
	r := &jsonChunkReader{
		inCh:   s.inCh,
		outCh:  s.outCh,
		closed: s.closed,
		flushFn: func() bool {
			if flushHook != nil {
				return flushHook()
			}
			return true
		},
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		var (
			pendingPaths []*pb.BGPPath
			pendingPeers []*pb.BGPPeer
			pendingASN   uint32
			pendingRID   string
			hasPending   bool
			emittedFirst bool
		)
		emitNow := func(ev StreamEvent) bool {
			select {
			case s.outCh <- jsonStep{ev: &ev}:
				return true
			case <-s.closed:
				return false
			}
		}
		flushPending := func() bool {
			if !hasPending && len(pendingPaths) == 0 && len(pendingPeers) == 0 {
				return true
			}
			if len(pendingPaths) > 0 || len(pendingPeers) > 0 {
				emittedFirst = true
			}
			ev := StreamEvent{
				Paths:    pendingPaths,
				Peers:    pendingPeers,
				LocalASN: pendingASN,
				RouterID: pendingRID,
			}
			pendingPaths = nil
			pendingPeers = nil
			pendingASN = 0
			pendingRID = ""
			hasPending = false
			return emitNow(ev)
		}
		flushHook = func() bool {
			if !emittedFirst {
				return flushPending()
			}
			return true
		}

		pushEvent := func(ev StreamEvent) bool {
			if len(ev.Paths) > 0 {
				pendingPaths = append(pendingPaths, ev.Paths...)
				hasPending = true
				if len(pendingPaths) >= DefaultStreamBatchSize {
					if !flushPending() {
						return false
					}
				}
			}
			if len(ev.Peers) > 0 {
				pendingPeers = append(pendingPeers, ev.Peers...)
				hasPending = true
			}
			if ev.LocalASN != 0 {
				pendingASN = ev.LocalASN
				hasPending = true
			}
			if ev.RouterID != "" {
				pendingRID = ev.RouterID
				hasPending = true
			}
			if len(pendingPeers) >= DefaultStreamBatchSize {
				return flushPending()
			}
			return true
		}

		dec := json.NewDecoder(r)
		res := run(dec, pushEvent)
		if !flushPending() {
			return
		}
		select {
		case s.outCh <- jsonStep{done: true, res: res}:
		case <-s.closed:
		}
	}()
	return s
}

func (s *frrJSONStream) isClosed() bool {
	select {
	case <-s.closed:
		return true
	default:
		return false
	}
}

func (s *frrJSONStream) Feed(chunk []byte, emit func(StreamEvent) error) error {
	if s.done || s.isClosed() || len(chunk) == 0 {
		return nil
	}
	select {
	case s.inCh <- chunk:
	case <-s.closed:
		return nil
	}
	for {
		select {
		case step := <-s.outCh:
			if step.ev != nil {
				if err := emit(*step.ev); err != nil {
					s.Close()
					return err
				}
			}
			if step.needMore {
				return nil
			}
			if step.done {
				s.done = true
				s.finalRes = step.res
				return nil
			}
		case <-s.closed:
			return nil
		}
	}
}

func (s *frrJSONStream) Finish(emit func(StreamEvent) error) (Result, error) {
	if s.done {
		return s.finalRes, nil
	}
	if s.isClosed() {
		return Failed(pb.ParserKind_PARSER_KIND_NATIVE_JSON), nil
	}
	s.inOnce.Do(func() { close(s.inCh) })
	for {
		select {
		case step := <-s.outCh:
			if step.ev != nil {
				if err := emit(*step.ev); err != nil {
					s.Close()
					return Result{}, err
				}
			}
			if step.done {
				s.done = true
				s.finalRes = step.res
				return s.finalRes, nil
			}
		case <-s.closed:
			return Failed(pb.ParserKind_PARSER_KIND_NATIVE_JSON), nil
		}
	}
}

func (s *frrJSONStream) Close() {
	s.closeOnce.Do(func() { close(s.closed) })
	s.wg.Wait()
}

func skipJSONValue(dec *json.Decoder) error {
	var raw json.RawMessage
	return dec.Decode(&raw)
}

func streamFRRBGPPaths(dec *json.Decoder, op Op, cfg Config, pushEvent func(StreamEvent) bool) Result {
	decodedAny := false
	parsedAnyObj := false
	totalPaths := 0

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		delim, ok := tok.(json.Delim)
		if !ok || delim != '{' {
			continue
		}
		parsedAnyObj = true

		var (
			matchedEnv    bool
			sawRoutesKey  bool
			singlePrefix  string
			pendingSingle []frrBGPPath
		)
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				goto done
			}
			key, ok := kTok.(string)
			if !ok {
				goto done
			}
			switch key {
			case "routes":
				vTok, err := dec.Token()
				if err != nil {
					goto done
				}
				if vTok == nil {
					continue
				}
				d, ok := vTok.(json.Delim)
				if !ok || d != '{' {
					goto done
				}
				sawRoutesKey = true
				matchedEnv = true
				decodedAny = true
				for dec.More() {
					pTok, err := dec.Token()
					if err != nil {
						goto done
					}
					prefix, ok := pTok.(string)
					if !ok {
						goto done
					}
					arrTok, err := dec.Token()
					if err != nil {
						goto done
					}
					if arrTok == nil {
						continue
					}
					ad, ok := arrTok.(json.Delim)
					if !ok || ad != '[' {
						goto done
					}
					for dec.More() {
						var p frrBGPPath
						if err := dec.Decode(&p); err != nil {
							goto done
						}
						totalPaths++
						if !pushEvent(StreamEvent{Paths: []*pb.BGPPath{projectFRRPath(prefix, p)}}) {
							goto done
						}
					}
					if _, err := dec.Token(); err != nil { // closing ']'
						goto done
					}
				}
				if _, err := dec.Token(); err != nil { // closing '}'
					goto done
				}
			case "prefix", "network":
				var s string
				if err := dec.Decode(&s); err != nil {
					goto done
				}
				if singlePrefix == "" {
					singlePrefix = s
				}
				if singlePrefix != "" && len(pendingSingle) > 0 {
					matchedEnv = true
					decodedAny = true
					for _, p := range pendingSingle {
						totalPaths++
						if !pushEvent(StreamEvent{Paths: []*pb.BGPPath{projectFRRPath(singlePrefix, p)}}) {
							goto done
						}
					}
					pendingSingle = nil
				}
			case "paths":
				arrTok, err := dec.Token()
				if err != nil {
					goto done
				}
				if arrTok == nil {
					continue
				}
				ad, ok := arrTok.(json.Delim)
				if !ok || ad != '[' {
					goto done
				}
				for dec.More() {
					var p frrBGPPath
					if err := dec.Decode(&p); err != nil {
						goto done
					}
					if singlePrefix != "" {
						matchedEnv = true
						decodedAny = true
						totalPaths++
						if !pushEvent(StreamEvent{Paths: []*pb.BGPPath{projectFRRPath(singlePrefix, p)}}) {
							goto done
						}
					} else {
						pendingSingle = append(pendingSingle, p)
					}
				}
				if _, err := dec.Token(); err != nil { // closing ']'
					goto done
				}
			default:
				if err := skipJSONValue(dec); err != nil {
					goto done
				}
			}
		}
		if _, err := dec.Token(); err != nil { // closing top-level '}'
			goto done
		}
		if !matchedEnv && !sawRoutesKey {
			parseLog.Warn("frr bgp json: neither routes-map nor single-prefix envelope matched")
		}
	}

done:
	if !parsedAnyObj {
		parseLog.Warn("frr bgp json: no top-level JSON objects found")
		return Failed(pb.ParserKind_PARSER_KIND_NATIVE_JSON)
	}
	if !decodedAny {
		return Failed(pb.ParserKind_PARSER_KIND_NATIVE_JSON)
	}
	parseLog.Debug("parser ok",
		slog.String("parser", "native_json"),
		slog.String("op", string(op)),
		slog.String("schema", cfg.Schema),
		slog.Int("paths", totalPaths))
	return OK(pb.ParserKind_PARSER_KIND_NATIVE_JSON, nil)
}

func decodeFRRSummaryPeers(dec *json.Decoder, fixedLabel string, pushEvent func(StreamEvent) bool, totalPeers *int) (bool, bool) {
	pTok, err := dec.Token()
	if err != nil {
		return false, false
	}
	if pTok == nil {
		return false, true
	}
	pd, ok := pTok.(json.Delim)
	if !ok || pd != '{' {
		return false, false
	}
	for dec.More() {
		ipTok, err := dec.Token()
		if err != nil {
			return false, false
		}
		ip, ok := ipTok.(string)
		if !ok {
			return false, false
		}
		var p frrBGPSummaryPeer
		if err := dec.Decode(&p); err != nil {
			return false, false
		}
		label := fixedLabel
		if label == "" {
			label = peerAFILabel(ip)
		}
		*totalPeers++
		if !pushEvent(StreamEvent{Peers: []*pb.BGPPeer{{
			PeerIp:           ip,
			PeerAsn:          p.RemoteAs,
			Description:      p.Description,
			State:            strings.ToLower(p.State),
			UptimeSeconds:    p.PeerUptimeMsec / 1000,
			PrefixesReceived: p.PfxRcd,
			PrefixesAccepted: p.PfxRcd,
			PrefixesSent:     p.PfxSnt,
			AddressFamily:    label,
		}}}) {
			return false, false
		}
	}
	if _, err := dec.Token(); err != nil { // closing peers '}'
		return false, false
	}
	return true, true
}

func decodeFRRSummaryAFIDecoder(dec *json.Decoder, fixedLabel string, pushEvent func(StreamEvent) bool, totalPeers *int) (bool, bool) {
	vTok, err := dec.Token()
	if err != nil {
		return false, false
	}
	if vTok == nil {
		return false, true
	}
	d, ok := vTok.(json.Delim)
	if !ok || d != '{' {
		return false, false
	}
	for dec.More() {
		kTok, err := dec.Token()
		if err != nil {
			return false, false
		}
		key, ok := kTok.(string)
		if !ok {
			return false, false
		}
		switch key {
		case "routerId":
			var rid string
			if err := dec.Decode(&rid); err != nil {
				return false, false
			}
			if rid != "" && !pushEvent(StreamEvent{RouterID: rid}) {
				return true, false
			}
		case "as":
			var asn uint32
			if err := dec.Decode(&asn); err != nil {
				return false, false
			}
			if asn != 0 && !pushEvent(StreamEvent{LocalASN: asn}) {
				return true, false
			}
		case "peers":
			if _, ok := decodeFRRSummaryPeers(dec, fixedLabel, pushEvent, totalPeers); !ok {
				return true, false
			}
		default:
			if err := skipJSONValue(dec); err != nil {
				return false, false
			}
		}
	}
	if _, err := dec.Token(); err != nil { // closing AFI '}'
		return false, false
	}
	return true, true
}

func peerAFILabel(ip string) string {
	switch {
	case strings.Contains(ip, ":"):
		return "ipv6-unicast"
	case strings.Contains(ip, "."):
		return "ipv4-unicast"
	default:
		return ""
	}
}

func streamFRRBGPSummary(dec *json.Decoder, op Op, cfg Config, pushEvent func(StreamEvent) bool) Result {
	decodedAny := false
	parsedAnyObj := false
	totalPeers := 0

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		delim, ok := tok.(json.Delim)
		if !ok || delim != '{' {
			continue
		}
		parsedAnyObj = true

		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				goto done
			}
			key, ok := kTok.(string)
			if !ok {
				goto done
			}
			switch key {
			case "ipv4Unicast":
				matched, ok := decodeFRRSummaryAFIDecoder(dec, "ipv4-unicast", pushEvent, &totalPeers)
				if !ok {
					goto done
				}
				if matched {
					decodedAny = true
				}
			case "ipv6Unicast":
				matched, ok := decodeFRRSummaryAFIDecoder(dec, "ipv6-unicast", pushEvent, &totalPeers)
				if !ok {
					goto done
				}
				if matched {
					decodedAny = true
				}
			case "routerId":
				var rid string
				if err := dec.Decode(&rid); err != nil {
					goto done
				}
				if rid != "" && !pushEvent(StreamEvent{RouterID: rid}) {
					goto done
				}
			case "as":
				var asn uint32
				if err := dec.Decode(&asn); err != nil {
					goto done
				}
				if asn != 0 && !pushEvent(StreamEvent{LocalASN: asn}) {
					goto done
				}
			case "peers":
				matched, ok := decodeFRRSummaryPeers(dec, "", pushEvent, &totalPeers)
				if !ok {
					goto done
				}
				if matched {
					decodedAny = true
				}
			default:
				if err := skipJSONValue(dec); err != nil {
					goto done
				}
			}
		}
		if _, err := dec.Token(); err != nil {
			goto done
		}
	}

done:
	if !parsedAnyObj {
		parseLog.Warn("frr bgp summary json: no top-level JSON objects found")
		return Failed(pb.ParserKind_PARSER_KIND_NATIVE_JSON)
	}
	if !decodedAny {
		return Failed(pb.ParserKind_PARSER_KIND_NATIVE_JSON)
	}
	parseLog.Debug("parser ok",
		slog.String("parser", "native_json"),
		slog.String("op", string(op)),
		slog.String("schema", cfg.Schema),
		slog.Int("peers", totalPeers))
	return OK(pb.ParserKind_PARSER_KIND_NATIVE_JSON, nil)
}

// frrBGPRoutesEnvelope is the multi-prefix "routes" map shape used
// by FRR's community / large-community / aspath / full-table queries.
type frrBGPRoutesEnvelope struct {
	VrfName  string                  `json:"vrfName"`
	RouterID string                  `json:"routerId"`
	Routes   map[string][]frrBGPPath `json:"routes"`
}

// frrBGPPath is one path entry in an FRR BGP JSON response.
type frrBGPPath struct {
	Valid bool `json:"valid"`
	// Bestpath accepts both the bare-bool and the {"overall": bool}
	// forms FRR emits across versions; extracted via frrBestpath.
	Bestpath json.RawMessage `json:"bestpath"`
	Med      uint32          `json:"med"`
	Metric   uint32          `json:"metric"`
	LocPrf   uint32          `json:"locPrf"`
	// ASPath holds FRR's AS-path under the "aspath" key; Path holds
	// the v9.x+ alternative "path" key. Both are extracted via
	// extractFRRASPathString to handle string and object forms.
	ASPath   json.RawMessage  `json:"aspath"`
	Path     json.RawMessage  `json:"path"`
	Origin   string           `json:"origin"`
	Comm     *frrBGPStringObj `json:"community,omitempty"`
	LargeC   *frrBGPStringObj `json:"largeCommunity,omitempty"`
	Nexthops []frrBGPNexthop  `json:"nexthops"`
	Peer     *frrBGPPeerRef   `json:"peer,omitempty"`
	// PeerID is the path-level peer id used by single-prefix detail
	// when the nested Peer object is absent.
	PeerID     string            `json:"peerId"`
	Uptime     string            `json:"uptime"`
	LastUpdate *frrBGPLastUpdate `json:"lastUpdate,omitempty"`
}

func firstNonSpace(b []byte) byte {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\r', '\n':
		default:
			return c
		}
	}
	return 0
}

// frrBestpath extracts the boolean best-path flag from FRR's
// dual-shape bestpath field. Accepts a bare bool, the object
// {"overall": bool}, or a missing field (returns false).
func frrBestpath(raw json.RawMessage) bool {
	switch firstNonSpace(raw) {
	case 't', 'f':
		var b bool
		if err := json.Unmarshal(raw, &b); err == nil {
			return b
		}
	case '{':
		var obj struct {
			Overall bool `json:"overall"`
		}
		if err := json.Unmarshal(raw, &obj); err == nil {
			return obj.Overall
		}
	}
	return false
}

// frrBGPStringObj is the {"string": "..."} wrapper FRR uses for
// community / large-community / aspath values.
type frrBGPStringObj struct {
	String string `json:"string"`
}

// frrBGPASPathObject is FRR's v9.x+ aspath object form.
type frrBGPASPathObject struct {
	String string `json:"string"`
	Length uint32 `json:"length"`
}

// frrBGPNexthop is one nexthop entry on an [frrBGPPath].
type frrBGPNexthop struct {
	IP  string `json:"ip"`
	AFI string `json:"afi"`
}

// frrBGPPeerRef is the nested peer reference on an [frrBGPPath].
type frrBGPPeerRef struct {
	PeerID string `json:"peerId"`
	ASN    uint32 `json:"asn"`
}

// frrBGPLastUpdate is the v9.x+ replacement for the path-level
// Uptime field; String carries the compact duration text.
type frrBGPLastUpdate struct {
	Epoch  json.Number `json:"epoch"`
	String string      `json:"string"`
}

// tryFRRSinglePrefixJSON decodes the {prefix, paths: []} envelope
// shape and appends every path onto paths. Returns true on success.
func tryFRRSinglePrefixJSON(chunk []byte, paths *pb.BGPPaths) bool {
	var entry struct {
		Prefix  string       `json:"prefix"`
		Paths   []frrBGPPath `json:"paths"`
		Network string       `json:"network"`
	}
	if err := json.Unmarshal(chunk, &entry); err != nil {
		return false
	}
	prefix := entry.Prefix
	if prefix == "" {
		prefix = entry.Network
	}
	if prefix == "" || len(entry.Paths) == 0 {
		return false
	}
	for _, p := range entry.Paths {
		paths.Paths = append(paths.Paths, projectFRRPath(prefix, p))
	}
	return true
}

// extractFRRASPathString returns the AS-path string from raw,
// accepting both the bare-string and {"string": "..."} forms.
func extractFRRASPathString(raw json.RawMessage) string {
	switch firstNonSpace(raw) {
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s
		}
	case '{':
		var obj frrBGPASPathObject
		if err := json.Unmarshal(raw, &obj); err == nil {
			return obj.String
		}
	}
	return ""
}

// projectFRRPath maps an [frrBGPPath] onto the wire [pb.BGPPath].
func projectFRRPath(prefix string, p frrBGPPath) *pb.BGPPath {
	out := &pb.BGPPath{
		Prefix:    prefix,
		Origin:    strings.ToLower(p.Origin),
		LocalPref: p.LocPrf,
		Best:      frrBestpath(p.Bestpath),
	}
	if p.Med != 0 {
		out.Med = p.Med
	} else {
		out.Med = p.Metric
	}
	if len(p.Nexthops) > 0 {
		out.Nexthop = p.Nexthops[0].IP
	}
	if p.Peer != nil {
		out.PeerIp = p.Peer.PeerID
		out.PeerAsn = p.Peer.ASN
	} else if p.PeerID != "" {
		out.PeerIp = p.PeerID
	}
	asPathStr := extractFRRASPathString(p.ASPath)
	if asPathStr == "" {
		asPathStr = extractFRRASPathString(p.Path)
	}
	if asPathStr != "" {
		for _, tok := range strings.Fields(asPathStr) {
			var asn uint32
			for _, r := range tok {
				if r < '0' || r > '9' {
					asn = 0
					break
				}
				asn = asn*10 + uint32(r-'0')
			}
			if asn != 0 {
				out.AsPath = append(out.AsPath, asn)
			}
		}
	}
	if p.Comm != nil && p.Comm.String != "" {
		out.Communities = strings.Fields(p.Comm.String)
	}
	if p.LargeC != nil && p.LargeC.String != "" {
		out.LargeCommunities = strings.Fields(p.LargeC.String)
	}
	uptime := p.Uptime
	if uptime == "" && p.LastUpdate != nil {
		uptime = p.LastUpdate.String
	}
	if uptime != "" {
		out.AgeSeconds = parseFRRDuration(uptime)
	}
	return out
}

// parseFRRDuration converts FRR's compact uptime strings ("1d02h",
// "00:01:30", "90") into a seconds count. Returns 0 on any
// unrecognised input.
func parseFRRDuration(s string) uint64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if strings.Count(s, ":") == 2 {
		var h, m, sec uint64
		_, err := fscanCount(s, &h, &m, &sec)
		if err == nil {
			return h*3600 + m*60 + sec
		}
	}
	var total, cur uint64
	matched := false
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			cur = cur*10 + uint64(r-'0')
		case r == 'w' || r == 'W':
			total += cur * 7 * 86400
			cur, matched = 0, true
		case r == 'd' || r == 'D':
			total += cur * 86400
			cur, matched = 0, true
		case r == 'h' || r == 'H':
			total += cur * 3600
			cur, matched = 0, true
		case r == 'm' || r == 'M':
			total += cur * 60
			cur, matched = 0, true
		case r == 's' || r == 'S':
			total += cur
			cur, matched = 0, true
		}
	}
	if matched {
		return total
	}
	var v uint64
	_, err := fscanCount(s, &v)
	if err == nil {
		return v
	}
	return 0
}

// fscanCount parses up to len(dsts) decimal integers from s,
// separated by ':' or whitespace, into the dst pointers. Returns
// the count consumed and a non-nil error if any field was missing.
func fscanCount(s string, dsts ...*uint64) (int, error) {
	consumed := 0
	idx := 0
	for _, dst := range dsts {
		for idx < len(s) && (s[idx] == ':' || s[idx] == ' ') {
			idx++
		}
		if idx >= len(s) {
			return consumed, errParseDuration
		}
		var v uint64
		start := idx
		for idx < len(s) && s[idx] >= '0' && s[idx] <= '9' {
			v = v*10 + uint64(s[idx]-'0')
			idx++
		}
		if start == idx {
			return consumed, errParseDuration
		}
		*dst = v
		consumed++
	}
	return consumed, nil
}

// errParseDuration is returned by fscanCount when an expected field
// is missing or non-numeric.
var errParseDuration = stringErr("parse duration")

// stringErr is a string-backed error type.
type stringErr string

// Error implements the error interface.
func (e stringErr) Error() string { return string(e) }

// splitJSONObjects splits raw into a slice of complete top-level
// JSON object chunks. Brace-counting is string- and escape-aware,
// so braces inside JSON strings never break the split.
func splitJSONObjects(raw []byte) [][]byte {
	var out [][]byte
	depth := 0
	start := -1
	inString := false
	escaped := false
	for i, b := range raw {
		if escaped {
			escaped = false
			continue
		}
		if b == '\\' && inString {
			escaped = true
			continue
		}
		if b == '"' {
			inString = !inString
			continue
		}
		if inString {
			continue
		}
		switch b {
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			depth--
			if depth == 0 && start >= 0 {
				out = append(out, raw[start:i+1])
				start = -1
			}
		}
	}
	return out
}

// frrBGPSummaryPeer is one peer row in an FRR BGP summary.
type frrBGPSummaryPeer struct {
	RemoteAs       uint32 `json:"remoteAs"`
	Description    string `json:"description"`
	State          string `json:"state"`
	PeerUptimeMsec uint64 `json:"peerUptimeMsec"`
	PfxRcd         uint64 `json:"pfxRcd"`
	PfxSnt         uint64 `json:"pfxSnt"`
}
