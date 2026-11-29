package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

// ANSI colour escape sequences emitted to the terminal.
const (
	ansiReset  = "\x1b[0m"
	ansiGreen  = "\x1b[32m"
	ansiRed    = "\x1b[31m"
	ansiYellow = "\x1b[33m"
	ansiCyan   = "\x1b[36m"
	ansiDim    = "\x1b[2m"
	ansiBold   = "\x1b[1m"
)

// HTML-tag sentinels recognised by [colorTabWriter]. They are zero-width
// to [text/tabwriter] under [tabwriter.FilterHTML] and are substituted
// with their ANSI equivalents at flush time.
const (
	cReset  = "<c:reset>"
	cGreen  = "<c:green>"
	cRed    = "<c:red>"
	cYellow = "<c:yellow>"
	cCyan   = "<c:cyan>"
	cDim    = "<c:dim>"
	cBold   = "<c:bold>"
)

// isTTY reports whether f is an interactive terminal.
func isTTY(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

// isColorEnabled reports whether pretty output should emit ANSI colour.
func isColorEnabled() bool {
	if opts.ForceColor {
		return true
	}
	if opts.NoColor {
		return false
	}
	return isTTY(os.Stdout)
}

// colorize wraps s with ANSI escape code and reset when colour is enabled.
// It is intended for output that bypasses [colorTabWriter].
func colorize(s, code string) string {
	if !isColorEnabled() {
		return s
	}
	return code + s + ansiReset
}

// colorTabWriter is a [text/tabwriter] that accepts the c* HTML-tag
// colour sentinels in its input. Column widths are computed treating the
// sentinels as zero width; ANSI escapes are substituted only after Flush
// so they never inflate column padding.
type colorTabWriter struct {
	buf *bytes.Buffer
	tw  *tabwriter.Writer
	out io.Writer
}

// newTabWriter returns a [colorTabWriter] writing to out.
func newTabWriter(out io.Writer) *colorTabWriter {
	buf := new(bytes.Buffer)
	return &colorTabWriter{
		buf: buf,
		tw:  tabwriter.NewWriter(buf, 0, 0, 2, ' ', tabwriter.FilterHTML),
		out: out,
	}
}

// Write forwards p to the underlying [tabwriter.Writer].
func (w *colorTabWriter) Write(p []byte) (int, error) {
	return w.tw.Write(p)
}

var (
	colorReplacer = strings.NewReplacer(
		cReset, ansiReset,
		cGreen, ansiGreen,
		cRed, ansiRed,
		cYellow, ansiYellow,
		cCyan, ansiCyan,
		cDim, ansiDim,
		cBold, ansiBold,
	)
	stripColorReplacer = strings.NewReplacer(
		cReset, "",
		cGreen, "",
		cRed, "",
		cYellow, "",
		cCyan, "",
		cDim, "",
		cBold, "",
	)
)

// Flush finalises the table, substitutes colour sentinels for their ANSI
// equivalents (or strips them when colour is disabled), and writes the
// result to the configured output.
func (w *colorTabWriter) Flush() error {
	if err := w.tw.Flush(); err != nil {
		return err
	}
	r := stripColorReplacer
	if isColorEnabled() {
		r = colorReplacer
	}
	_, err := r.WriteString(w.out, w.buf.String())
	w.buf.Reset()
	return err
}

// opResult is the canonical JSON shape emitted for ping/traceroute/bgp queries.
type opResult struct {
	Result    string `json:"result"`
	Timestamp string `json:"timestamp"`
	// Parsed is the structured payload, when populated.
	Parsed any `json:"parsed,omitempty"`
	// ParserKind is the symbolic provenance label.
	ParserKind string `json:"parser_kind,omitempty"`
	// ParseStatus is the symbolic parse outcome.
	ParseStatus string `json:"parse_status,omitempty"`
}

// parserKindLabel maps a [pb.ParserKind] to its short string form.
func parserKindLabel(k pb.ParserKind) string {
	switch k {
	case pb.ParserKind_PARSER_KIND_TEXTFSM:
		return "textfsm"
	case pb.ParserKind_PARSER_KIND_NATIVE_JSON:
		return "native_json"
	case pb.ParserKind_PARSER_KIND_BUILTIN:
		return "builtin"
	default:
		return ""
	}
}

// parseStatusLabel maps a [pb.ParseStatus] to its short string form.
func parseStatusLabel(s pb.ParseStatus) string {
	switch s {
	case pb.ParseStatus_PARSE_STATUS_OK:
		return "ok"
	case pb.ParseStatus_PARSE_STATUS_DISABLED:
		return "disabled"
	case pb.ParseStatus_PARSE_STATUS_TEMPLATE_MISSING:
		return "template_missing"
	case pb.ParseStatus_PARSE_STATUS_PARSE_FAILED:
		return "parse_failed"
	default:
		return ""
	}
}

// cliFallbackMaxRawBytes caps raw stdout fallback buffering in pretty/ndjson
// modes so multi-hundred-MiB BGP dumps do not duplicate structured memory.
const cliFallbackMaxRawBytes = 4 * 1024 * 1024

type boundedRawBuffer struct {
	unbounded bool
	discarded bool
	truncated bool
	buf       bytes.Buffer
}

func newBoundedRawBuffer(unbounded bool) *boundedRawBuffer {
	return &boundedRawBuffer{unbounded: unbounded}
}

func (b *boundedRawBuffer) write(p []byte) {
	if b.discarded || len(p) == 0 {
		return
	}
	if b.unbounded {
		b.buf.Write(p)
		return
	}
	if b.truncated {
		return
	}
	rem := cliFallbackMaxRawBytes - b.buf.Len()
	if rem <= 0 {
		b.truncated = true
		return
	}
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return
	}
	b.buf.Write(p)
}

func (b *boundedRawBuffer) discard() {
	if b.unbounded || b.discarded {
		return
	}
	b.discarded = true
	b.buf.Reset()
}

func (b *boundedRawBuffer) string() string {
	return b.buf.String()
}

// clearTTYLine erases the current TTY status line on w.
func clearTTYLine(w *os.File) {
	if isTTY(w) {
		fmt.Fprint(w, "\r\x1b[K")
	}
}

// printPrettyFooter prints the trailing parser/timestamp footer to stderr unless --quiet is set.
func printPrettyFooter(ts time.Time, kind pb.ParserKind) {
	if opts.Quiet {
		return
	}
	label := parserKindLabel(kind)
	if label == "" {
		label = "unknown"
	}
	if !ts.IsZero() {
		fmt.Fprintln(os.Stderr, colorize(
			fmt.Sprintf("ts: %s · parser: %s", ts.Format(time.RFC3339), label), ansiDim,
		))
	} else {
		fmt.Fprintln(os.Stderr, colorize(
			fmt.Sprintf("parser: %s", label), ansiDim,
		))
	}
}

// printOpResult writes the result of a single-router operation
// according to the global --output mode.
func printOpResult(result string, ts time.Time) error {
	switch opts.Output {
	case "raw":
		_, err := io.WriteString(os.Stdout, result)
		return err
	case "json", "ndjson":
		return json.NewEncoder(os.Stdout).Encode(opResult{
			Result:    result,
			Timestamp: ts.Format(time.RFC3339),
		})
	default:
		if _, err := io.WriteString(os.Stdout, result); err != nil {
			return err
		}
		if len(result) == 0 || result[len(result)-1] != '\n' {
			fmt.Fprintln(os.Stdout)
		}
		if !opts.Quiet {
			fmt.Fprintln(os.Stderr, colorize(
				fmt.Sprintf("ts: %s", ts.Format(time.RFC3339)), ansiDim,
			))
		}
		return nil
	}
}

// printParsedResult is the structured-aware variant of [printOpResult].
// When parsed is nil it degrades to [printOpResult]'s behaviour.
func printParsedResult(result string, ts time.Time, parsed any, kind pb.ParserKind, status pb.ParseStatus) error {
	switch opts.Output {
	case "raw":
		_, err := io.WriteString(os.Stdout, result)
		return err
	case "json":
		return json.NewEncoder(os.Stdout).Encode(opResult{
			Result:      result,
			Timestamp:   ts.Format(time.RFC3339),
			Parsed:      parsed,
			ParserKind:  parserKindLabel(kind),
			ParseStatus: parseStatusLabel(status),
		})
	case "ndjson":
		enc := json.NewEncoder(os.Stdout)
		if parsed == nil || status != pb.ParseStatus_PARSE_STATUS_OK {
			return enc.Encode(opResult{
				Result:      result,
				Timestamp:   ts.Format(time.RFC3339),
				ParserKind:  parserKindLabel(kind),
				ParseStatus: parseStatusLabel(status),
			})
		}
		switch p := parsed.(type) {
		case *pb.PingStats:
			return enc.Encode(p)
		case *pb.TracerouteParsed:
			for _, h := range p.GetHops() {
				if err := enc.Encode(h); err != nil {
					return err
				}
			}
			return nil
		case *pb.BGPSummaryParsed:
			for _, peer := range p.GetPeers() {
				if err := enc.Encode(peer); err != nil {
					return err
				}
			}
			return nil
		case *pb.BGPPaths:
			for _, path := range p.GetPaths() {
				if err := enc.Encode(path); err != nil {
					return err
				}
			}
			return nil
		default:
			return enc.Encode(opResult{
				Result:      result,
				Timestamp:   ts.Format(time.RFC3339),
				Parsed:      parsed,
				ParserKind:  parserKindLabel(kind),
				ParseStatus: parseStatusLabel(status),
			})
		}
	default:
		if parsed == nil || status != pb.ParseStatus_PARSE_STATUS_OK {
			return printOpResult(result, ts)
		}
		switch p := parsed.(type) {
		case *pb.PingStats:
			printPingPretty(p)
		case *pb.TracerouteParsed:
			printTraceroutePretty(p)
		case *pb.BGPSummaryParsed:
			printBGPSummaryPretty(p)
		case *pb.BGPPaths:
			printBGPPathsPretty(p)
		default:
			return printOpResult(result, ts)
		}
		printPrettyFooter(ts, kind)
		return nil
	}
}

// printPingPretty renders a [pb.PingStats] as a compact stat block.
func printPingPretty(s *pb.PingStats) {
	w := newTabWriter(os.Stdout)
	if s.GetTarget() != "" {
		fmt.Fprintf(w, "target:\t%s\n", s.GetTarget())
	}
	if s.GetSource() != "" {
		fmt.Fprintf(w, "source:\t%s\n", s.GetSource())
	}
	lossColor := cGreen
	if s.GetLossPct() >= 50 {
		lossColor = cRed
	} else if s.GetLossPct() > 0 {
		lossColor = cYellow
	}
	lossStr := fmt.Sprintf("%s%.0f%%%s", lossColor, s.GetLossPct(), cReset)
	fmt.Fprintf(w, "packets:\t%d sent, %d received, %s loss\n",
		s.GetPacketsSent(), s.GetPacketsReceived(), lossStr)
	if s.GetRttAvgMs() > 0 || s.GetRttMaxMs() > 0 {
		fmt.Fprintf(w, "rtt min/avg/max:\t%.2f / %.2f / %.2f ms",
			s.GetRttMinMs(), s.GetRttAvgMs(), s.GetRttMaxMs())
		if s.GetRttMdevMs() > 0 {
			fmt.Fprintf(w, "  (mdev %.2f)", s.GetRttMdevMs())
		}
		fmt.Fprintln(w)
	}
	w.Flush()
}

type tracerouteBranch struct {
	ip         string
	hostname   string
	asn        uint32
	mplsLabels []*pb.MPLSLabel
	mtu        uint32
	rtts       []string
}

func formatMPLSLabelsWire(labels []*pb.MPLSLabel) string {
	if len(labels) == 0 {
		return ""
	}
	parts := make([]string, 0, len(labels))
	for _, l := range labels {
		sBit := 0
		if l.GetBottomOfStack() {
			sBit = 1
		}
		parts = append(parts, fmt.Sprintf("L=%d,E=%d,S=%d,T=%d", l.GetLabel(), l.GetExp(), sBit, l.GetTtl()))
	}
	return "<MPLS:" + strings.Join(parts, "/") + ">"
}

func groupTracerouteHopBranches(hop *pb.TracerouteHop) (branches []tracerouteBranch, lostCount int, hopMTU uint32) {
	probes := hop.GetProbes()
	var (
		lastIP, lastHost string
		lastASN          uint32
		lastMPLS         []*pb.MPLSLabel
		indexByKey       = make(map[string]int, len(probes))
	)
	for _, p := range probes {
		if p.GetIp() == "" && p.GetHostname() == "" && p.GetRttMs() <= 0 {
			lostCount++
			if p.GetMtu() > 0 && hopMTU == 0 {
				hopMTU = p.GetMtu()
			}
			continue
		}
		ip := p.GetIp()
		host := p.GetHostname()
		asn := p.GetAsn()
		mpls := p.GetMplsLabels()
		if ip == "" && host == "" {
			ip = lastIP
			host = lastHost
			if asn == 0 {
				asn = lastASN
			}
			if len(mpls) == 0 {
				mpls = lastMPLS
			}
		} else {
			lastIP = ip
			lastHost = host
			lastASN = asn
			lastMPLS = mpls
		}
		rttStr := fmt.Sprintf("%.1f ms", p.GetRttMs())
		if anns := p.GetAnnotations(); len(anns) > 0 {
			rttStr += " " + strings.Join(anns, " ")
		}
		mplsKey := formatMPLSLabelsWire(mpls)
		key := ip + "|" + host + "|" + strconv.FormatUint(uint64(asn), 10) + "|" + mplsKey
		if idx, ok := indexByKey[key]; ok {
			branches[idx].rtts = append(branches[idx].rtts, rttStr)
			if branches[idx].mtu == 0 && p.GetMtu() > 0 {
				branches[idx].mtu = p.GetMtu()
			}
		} else {
			indexByKey[key] = len(branches)
			branches = append(branches, tracerouteBranch{
				ip:         ip,
				hostname:   host,
				asn:        asn,
				mplsLabels: mpls,
				mtu:        p.GetMtu(),
				rtts:       []string{rttStr},
			})
		}
	}
	return branches, lostCount, hopMTU
}

func formatBranchMeta(b tracerouteBranch) string {
	var extras []string
	if b.asn > 0 {
		extras = append(extras, fmt.Sprintf("[AS %d]", b.asn))
	}
	if m := formatMPLSLabelsWire(b.mplsLabels); m != "" {
		extras = append(extras, m)
	}
	if b.mtu > 0 {
		extras = append(extras, fmt.Sprintf("[MTU %d]", b.mtu))
	}
	return strings.Join(extras, " ")
}

type tracerouteRow struct {
	ttl  string
	host string
	ip   string
	rtts string
	meta string
}

func formatTracerouteRows(hop *pb.TracerouteHop) []tracerouteRow {
	ttlStr := strconv.FormatUint(uint64(hop.GetTtl()), 10)
	branches, lostCount, hopMTU := groupTracerouteHopBranches(hop)
	if len(branches) == 0 {
		meta := ""
		if hopMTU > 0 {
			meta = fmt.Sprintf("[MTU %d]", hopMTU)
		}
		stars := "*"
		if lostCount > 1 {
			stars = strings.TrimSpace(strings.Repeat("*  ", lostCount))
		}
		return []tracerouteRow{{ttl: ttlStr, host: "—", ip: "*", rtts: stars, meta: meta}}
	}
	rows := make([]tracerouteRow, 0, len(branches))
	for i, b := range branches {
		hostCol := "—"
		if b.hostname != "" {
			hostCol = b.hostname
		}
		ipCol := "*"
		if b.ip != "" {
			ipCol = b.ip
		}
		rttCol := strings.Join(b.rtts, "  ")
		if i == 0 && lostCount > 0 {
			rttCol += strings.Repeat("  *", lostCount)
		}
		ttlCol := ""
		if i == 0 {
			ttlCol = ttlStr
		}
		rows = append(rows, tracerouteRow{
			ttl:  ttlCol,
			host: hostCol,
			ip:   ipCol,
			rtts: rttCol,
			meta: formatBranchMeta(b),
		})
	}
	return rows
}

func printTracerouteLiveHeader(w io.Writer) {
	fmt.Fprintln(w, colorize(fmt.Sprintf("%-3s  %-36s  %-15s  %s", "TTL", "HOST", "IP", "RTT"), ansiBold))
}

func printTracerouteHopLive(w io.Writer, hop *pb.TracerouteHop) {
	for _, r := range formatTracerouteRows(hop) {
		if r.meta != "" {
			fmt.Fprintf(w, "%3s  %-36s  %-15s  %s  %s\n", r.ttl, r.host, r.ip, r.rtts, r.meta)
		} else {
			fmt.Fprintf(w, "%3s  %-36s  %-15s  %s\n", r.ttl, r.host, r.ip, r.rtts)
		}
	}
}

// printTraceroutePretty renders a [pb.TracerouteParsed] as a hop table.
func printTraceroutePretty(tp *pb.TracerouteParsed) {
	if tp.GetTarget() != "" || tp.GetSource() != "" {
		if tp.GetTarget() != "" {
			fmt.Fprintf(os.Stdout, "target: %s", tp.GetTarget())
		}
		if tp.GetSource() != "" {
			fmt.Fprintf(os.Stdout, "  source: %s", tp.GetSource())
		}
		fmt.Fprintln(os.Stdout)
	}
	hasMeta := false
	for _, hop := range tp.GetHops() {
		for _, r := range formatTracerouteRows(hop) {
			if r.meta != "" {
				hasMeta = true
				break
			}
		}
		if hasMeta {
			break
		}
	}
	w := newTabWriter(os.Stdout)
	if hasMeta {
		fmt.Fprintln(w, cBold+"TTL\tHOST\tIP\tRTT\tINFO"+cReset)
	} else {
		fmt.Fprintln(w, cBold+"TTL\tHOST\tIP\tRTT"+cReset)
	}
	for _, hop := range tp.GetHops() {
		for _, r := range formatTracerouteRows(hop) {
			if hasMeta {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ttl, r.host, r.ip, r.rtts, r.meta)
			} else {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ttl, r.host, r.ip, r.rtts)
			}
		}
	}
	w.Flush()
}

// printBGPSummaryPretty renders a [pb.BGPSummaryParsed] as a peer table.
func printBGPSummaryPretty(s *pb.BGPSummaryParsed) {
	if s.GetLocalAsn() != 0 || s.GetRouterId() != "" {
		if s.GetLocalAsn() != 0 {
			fmt.Fprintf(os.Stdout, "local AS: %d", s.GetLocalAsn())
		}
		if s.GetRouterId() != "" {
			fmt.Fprintf(os.Stdout, "  router-id: %s", s.GetRouterId())
		}
		fmt.Fprintln(os.Stdout)
	}
	w := newTabWriter(os.Stdout)
	fmt.Fprintln(w, cBold+"PEER\tASN\tAF\tSTATE\tUPTIME\tPFX_IN\tPFX_OUT"+cReset)
	for _, p := range s.GetPeers() {
		state := p.GetState()
		var sColor string
		// A state can have a reason, for example "idle (removal in progress)" or "idle(noif)": only the state selects the color.
		base, _, _ := strings.Cut(state, "(")
		switch strings.TrimSpace(base) {
		case "established":
			sColor = cGreen
		case "idle", "connect":
			sColor = cYellow
		default:
			sColor = cRed
		}
		af := strings.TrimSuffix(p.GetAddressFamily(), "-unicast")
		if af == "" {
			af = "—"
		}
		fmt.Fprintf(w, "%s\t%d\t%s\t%s%s%s\t%s\t%d\t%d\n",
			p.GetPeerIp(), p.GetPeerAsn(), af,
			sColor, state, cReset,
			fmtDuration(p.GetUptimeSeconds()),
			p.GetPrefixesReceived(), p.GetPrefixesSent())
	}
	w.Flush()
	fmt.Fprintf(os.Stdout, "%d peer(s)\n", len(s.GetPeers()))
}

// printBGPPathsPretty renders a [pb.BGPPaths] as a paths table.
func printBGPPathsPretty(paths *pb.BGPPaths) {
	w := newTabWriter(os.Stdout)
	fmt.Fprintln(w, cBold+"BEST\tPREFIX\tNEXTHOP\tMED\tLOCPREF\tAS_PATH\tPEER\tCOMMUNITIES"+cReset)
	for _, p := range paths.GetPaths() {
		best := " "
		if p.GetBest() {
			best = cGreen + ">" + cReset
		}
		var asBuf strings.Builder
		for i, a := range p.GetAsPath() {
			if i > 0 {
				asBuf.WriteByte(' ')
			}
			asBuf.WriteString(strconv.FormatUint(uint64(a), 10))
		}
		asPath := asBuf.String()
		if asPath == "" {
			asPath = "—"
		}
		med := "—"
		if p.GetMed() != 0 {
			med = fmt.Sprintf("%d", p.GetMed())
		}
		locPref := "—"
		if p.GetLocalPref() != 0 {
			locPref = fmt.Sprintf("%d", p.GetLocalPref())
		}
		peer := "—"
		if p.GetPeerAsn() != 0 || p.GetPeerIp() != "" {
			peer = fmt.Sprintf("AS%d %s", p.GetPeerAsn(), p.GetPeerIp())
		}
		comms := make([]string, 0, len(p.GetCommunities())+len(p.GetLargeCommunities()))
		comms = append(comms, p.GetCommunities()...)
		comms = append(comms, p.GetLargeCommunities()...)
		commsStr := formatCommunitiesPretty(comms, paths.GetCommunityMetadata(), opts.RawCommunities)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			best, p.GetPrefix(), p.GetNexthop(), med, locPref, asPath, peer, commsStr)
	}
	w.Flush()
	fmt.Fprintf(os.Stdout, "%d path(s)\n", len(paths.GetPaths()))
}

// formatCommunitiesPretty renders communities using decoded labels when available
// and rawCommunities is false; unknown communities stay raw numeric.
func formatCommunitiesPretty(comms []string, meta map[string]*pb.BGPCommunityMeta, rawCommunities bool) string {
	if len(comms) == 0 {
		return "—"
	}
	parts := make([]string, 0, len(comms))
	hasDecoded := false
	for _, c := range comms {
		if !rawCommunities && meta != nil {
			if m, ok := meta[c]; ok && m != nil {
				label := m.GetDisplayLabel()
				if label == "" {
					label = m.GetName()
				}
				if label != "" {
					hasDecoded = true
					switch {
					case m.GetRaw() == "65535:666" || m.GetName() == "BLACKHOLE":
						parts = append(parts, cRed+label+cReset)
					case m.GetCategory() == pb.CommunityCategory_COMMUNITY_CATEGORY_ACTION:
						parts = append(parts, cYellow+label+cReset)
					case m.GetCategory() == pb.CommunityCategory_COMMUNITY_CATEGORY_INFORMATIONAL:
						parts = append(parts, cCyan+label+cReset)
					default:
						parts = append(parts, label)
					}
					continue
				}
			}
		}
		parts = append(parts, c)
	}
	if hasDecoded {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts, " ")
}

// fmtDuration renders a seconds count as a compact "1d02h"/"2h05m"/"30m"/"45s" string.
func fmtDuration(sec uint64) string {
	if sec == 0 {
		return "—"
	}
	d := sec / 86400
	h := (sec % 86400) / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	switch {
	case d > 0:
		return fmt.Sprintf("%dd%02dh", d, h)
	case h > 0:
		return fmt.Sprintf("%dh%02dm", h, m)
	case m > 0:
		return fmt.Sprintf("%dm%02ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

// printJSON writes v as indented JSON to stdout.
func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
