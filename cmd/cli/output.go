package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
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

// isColorEnabled reports whether pretty output should emit ANSI colour on stdout.
func isColorEnabled() bool {
	if opts.ForceColor {
		return true
	}
	if opts.NoColor {
		return false
	}
	return isTTY(os.Stdout)
}

// isStderrColorEnabled reports whether diagnostic/spinner output on stderr should emit ANSI colour.
func isStderrColorEnabled() bool {
	if opts.ForceColor {
		return true
	}
	if opts.NoColor {
		return false
	}
	return isTTY(os.Stderr)
}

// colorize wraps s with ANSI escape code and reset when colour is enabled on stdout.
// It is intended for output that bypasses [colorTabWriter].
func colorize(s, code string) string {
	if !isColorEnabled() {
		return s
	}
	return code + s + ansiReset
}

// colorizeStderr wraps s with ANSI escape code and reset when colour is enabled on stderr.
func colorizeStderr(s, code string) string {
	if !isStderrColorEnabled() {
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
	ansiOSCRe = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiDCSRe = regexp.MustCompile(`\x1b[PX^_][\s\S]*?(?:\x1b\\|$)`)
	ansiCSIRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiESCRe = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

// sanitizeTerminalRaw removes ANSI/VT escape sequences (OSC, DCS/PM/APC/SOS,
// CSI, 2-byte ESC sequences, and C0/C1 control characters other than \t, \n, \r)
// from untrusted terminal text.
func sanitizeTerminalRaw(s string) string {
	s = ansiOSCRe.ReplaceAllString(s, "")
	s = ansiDCSRe.ReplaceAllString(s, "")
	s = ansiCSIRe.ReplaceAllString(s, "")
	s = ansiESCRe.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return r
		}
		if r == 0x1b || r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return -1
		}
		return r
	}, s)
}

// sanitizeTableCell removes terminal escape sequences, control characters,
// line breaks, and internal colour sentinels from untrusted table/pretty values.
func sanitizeTableCell(s string) string {
	s = sanitizeTerminalRaw(s)
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return stripColorReplacer.Replace(s)
}

// writeRawToStdout writes raw router output to os.Stdout, stripping terminal
// escape sequences when stdout is an interactive TTY while preserving piped
// output verbatim.
func writeRawToStdout(chunk []byte) error {
	if isTTY(os.Stdout) {
		_, err := io.WriteString(os.Stdout, sanitizeTerminalRaw(string(chunk)))
		return err
	}
	_, err := os.Stdout.Write(chunk)
	return err
}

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
func printPrettyFooter(ts time.Time, kind pb.ParserKind, elapsed ...time.Duration) {
	if opts.Quiet {
		return
	}
	label := parserKindLabel(kind)
	if label == "" {
		label = "unknown"
	}
	var parts []string
	if !ts.IsZero() {
		parts = append(parts, fmt.Sprintf("ts: %s", ts.Format(time.RFC3339)))
	}
	parts = append(parts, fmt.Sprintf("parser: %s", label))
	if len(elapsed) > 0 && elapsed[0] > 0 {
		parts = append(parts, fmtElapsed(elapsed[0]))
	}
	msg := strings.Join(parts, " · ")
	if isStderrColorEnabled() {
		msg = ansiDim + msg + ansiReset
	}
	fmt.Fprintln(os.Stderr, msg)
}

// printRouterBanner prints a styled section header for multi-router pretty output.
func printRouterBanner(w io.Writer, rt *pb.Router) {
	title := sanitizeTableCell(rt.GetName())
	if title == "" {
		title = fmt.Sprintf("router-%d", rt.GetId())
	}
	if loc := sanitizeTableCell(rt.GetLocation()); loc != "" {
		title = fmt.Sprintf("%s (%s)", title, loc)
	}
	line := fmt.Sprintf("━━ %s ━━", title)
	fmt.Fprintln(w, colorize(line, ansiBold+ansiCyan))
}

// printOpResult writes the result of a single-router operation
// according to the global --output mode.
func printOpResult(result string, ts time.Time) error {
	switch opts.Output {
	case "raw":
		return writeRawToStdout([]byte(result))
	case "json", "ndjson":
		return json.NewEncoder(os.Stdout).Encode(opResult{
			Result:    result,
			Timestamp: ts.Format(time.RFC3339),
		})
	default:
		out := result
		if isTTY(os.Stdout) {
			out = sanitizeTerminalRaw(result)
		}
		if _, err := io.WriteString(os.Stdout, out); err != nil {
			return err
		}
		if len(out) == 0 || out[len(out)-1] != '\n' {
			fmt.Fprintln(os.Stdout)
		}
		if !opts.Quiet {
			fmt.Fprintln(os.Stderr, colorizeStderr(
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
		return writeRawToStdout([]byte(result))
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
		fmt.Fprintf(w, "%starget:%s\t%s\n", cBold, cReset, sanitizeTableCell(s.GetTarget()))
	}
	if s.GetSource() != "" {
		fmt.Fprintf(w, "%ssource:%s\t%s\n", cBold, cReset, sanitizeTableCell(s.GetSource()))
	}
	lossColor := cGreen
	lossGlyph := "✓"
	if s.GetLossPct() >= 100 {
		lossColor = cRed
		lossGlyph = "✗"
	} else if s.GetLossPct() >= 50 {
		lossColor = cRed
		lossGlyph = "▲"
	} else if s.GetLossPct() > 0 {
		lossColor = cYellow
		lossGlyph = "▲"
	}
	lossStr := fmt.Sprintf("%s%s %.0f%%%s", lossColor, lossGlyph, s.GetLossPct(), cReset)
	fmt.Fprintf(w, "%spackets:%s\t%d sent, %d received, %s loss\n",
		cBold, cReset, s.GetPacketsSent(), s.GetPacketsReceived(), lossStr)
	if s.GetRttAvgMs() > 0 || s.GetRttMaxMs() > 0 {
		minStr := fmt.Sprintf("%s%.2f%s", rttColor(float64(s.GetRttMinMs())), s.GetRttMinMs(), cReset)
		avgStr := fmt.Sprintf("%s%.2f%s", rttColor(float64(s.GetRttAvgMs())), s.GetRttAvgMs(), cReset)
		maxStr := fmt.Sprintf("%s%.2f%s", rttColor(float64(s.GetRttMaxMs())), s.GetRttMaxMs(), cReset)
		fmt.Fprintf(w, "%srtt min/avg/max:%s\t%s / %s / %s ms",
			cBold, cReset, minStr, avgStr, maxStr)
		if s.GetRttMdevMs() > 0 {
			fmt.Fprintf(w, "  %s(mdev %.2f)%s", cDim, s.GetRttMdevMs(), cReset)
		}
		fmt.Fprintln(w)
		if s.GetRttMaxMs() > s.GetRttMinMs() {
			bar := formatPingRangeBar(float64(s.GetRttMinMs()), float64(s.GetRttAvgMs()), float64(s.GetRttMaxMs()))
			fmt.Fprintf(w, "%srange:%s\t%s\n", cBold, cReset, bar)
		}
	}
	w.Flush()
}

func formatPingRangeBar(minMs, avgMs, maxMs float64) string {
	const width = 16
	pos := 0
	if span := maxMs - minMs; span > 0 {
		pos = int(((avgMs - minMs) / span) * float64(width-1))
		if pos < 0 {
			pos = 0
		}
		if pos >= width {
			pos = width - 1
		}
	}
	var b strings.Builder
	b.WriteString(cDim)
	b.WriteByte('[')
	for i := 0; i < width; i++ {
		if i == pos {
			b.WriteString(cReset)
			b.WriteString(rttColor(avgMs))
			b.WriteRune('●')
			b.WriteString(cReset)
			b.WriteString(cDim)
		} else {
			b.WriteRune('━')
		}
	}
	b.WriteByte(']')
	b.WriteString(cReset)
	return fmt.Sprintf("%.2f %s %.2f ms", minMs, b.String(), maxMs)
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
		ip := sanitizeTableCell(p.GetIp())
		host := sanitizeTableCell(p.GetHostname())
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
			safeAnns := make([]string, len(anns))
			for i, a := range anns {
				safeAnns[i] = sanitizeTableCell(a)
			}
			rttStr += " " + strings.Join(safeAnns, " ")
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

func printTracerouteLiveHeader(w io.Writer, target ...string) {
	if len(target) > 0 && target[0] != "" {
		fmt.Fprintf(w, "%s %s\n", colorize("target:", ansiBold), sanitizeTableCell(target[0]))
	}
	fmt.Fprintln(w, colorize(fmt.Sprintf("%-3s  %-36s  %-15s  %s", "TTL", "HOST", "IP", "RTT"), ansiBold))
}

func styleTracerouteRTTs(rtts string) string {
	if rtts == "" || strings.HasPrefix(rtts, "*") {
		return cDim + rtts + cReset
	}
	// Colorize individual "X.Y ms" tokens and ICMP annotations.
	parts := strings.Split(rtts, "  ")
	for i, part := range parts {
		if part == "*" {
			parts[i] = cDim + "*" + cReset
			continue
		}
		if strings.HasSuffix(part, " ms") {
			if ms, err := strconv.ParseFloat(strings.TrimSuffix(part, " ms"), 64); err == nil {
				parts[i] = rttColor(ms) + part + cReset
				continue
			}
		}
		// Probe with annotation like "4.6 ms !H"
		if idx := strings.Index(part, " ms "); idx > 0 {
			rttPart := part[:idx+3]
			annPart := sanitizeTableCell(part[idx+4:])
			if ms, err := strconv.ParseFloat(part[:idx], 64); err == nil {
				rttPart = rttColor(ms) + rttPart + cReset
			}
			parts[i] = rttPart + " " + cRed + annPart + cReset
		}
	}
	return strings.Join(parts, "  ")
}

func isHopAllTimeout(hop *pb.TracerouteHop) bool {
	branches, _, _ := groupTracerouteHopBranches(hop)
	return len(branches) == 0
}

func printTracerouteHopLive(w io.Writer, hop *pb.TracerouteHop) {
	for _, r := range formatTracerouteRows(hop) {
		host := r.host
		ip := r.ip
		rtts := r.rtts
		meta := r.meta
		if isColorEnabled() {
			if host == "—" {
				host = colorize(host, ansiDim)
			}
			if ip == "*" {
				ip = colorize(ip, ansiDim)
			}
			rtts = colorReplacer.Replace(styleTracerouteRTTs(rtts))
			if meta != "" {
				meta = colorize(meta, ansiCyan)
			}
		}
		if meta != "" {
			fmt.Fprintf(w, "%3s  %-36s  %-15s  %s  %s\n", r.ttl, host, ip, rtts, meta)
		} else {
			fmt.Fprintf(w, "%3s  %-36s  %-15s  %s\n", r.ttl, host, ip, rtts)
		}
	}
}

// printTraceroutePretty renders a [pb.TracerouteParsed] as a hop table.
func printTraceroutePretty(tp *pb.TracerouteParsed) {
	if tp.GetTarget() != "" || tp.GetSource() != "" {
		if tp.GetTarget() != "" {
			fmt.Fprintf(os.Stdout, "%s %s", colorize("target:", ansiBold), sanitizeTableCell(tp.GetTarget()))
		}
		if tp.GetSource() != "" {
			if tp.GetTarget() != "" {
				fmt.Fprint(os.Stdout, "  ")
			}
			fmt.Fprintf(os.Stdout, "%s %s", colorize("source:", ansiBold), sanitizeTableCell(tp.GetSource()))
		}
		fmt.Fprintln(os.Stdout)
	}

	hops := tp.GetHops()
	trailingTimeouts := 0
	for i := len(hops) - 1; i >= 0; i-- {
		if isHopAllTimeout(hops[i]) {
			trailingTimeouts++
		} else {
			break
		}
	}
	visibleHops := hops
	var collapsed []*pb.TracerouteHop
	if trailingTimeouts >= 3 {
		cutoff := len(hops) - trailingTimeouts
		visibleHops = hops[:cutoff]
		collapsed = hops[cutoff:]
	}

	hasMeta := false
	for _, hop := range visibleHops {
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
	for _, hop := range visibleHops {
		for _, r := range formatTracerouteRows(hop) {
			hostCol := r.host
			if hostCol == "—" {
				hostCol = cDim + hostCol + cReset
			}
			ipCol := r.ip
			if ipCol == "*" {
				ipCol = cDim + ipCol + cReset
			}
			rttCol := styleTracerouteRTTs(r.rtts)
			metaCol := r.meta
			if metaCol != "" {
				metaCol = cCyan + metaCol + cReset
			}
			if hasMeta {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.ttl, hostCol, ipCol, rttCol, metaCol)
			} else {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.ttl, hostCol, ipCol, rttCol)
			}
		}
	}
	if len(collapsed) > 0 {
		firstTTL := collapsed[0].GetTtl()
		lastTTL := collapsed[len(collapsed)-1].GetTtl()
		ttlRange := fmt.Sprintf("%s%d–%d%s", cDim, firstTTL, lastTTL, cReset)
		summary := fmt.Sprintf("%s%d timed-out hops%s", cDim, len(collapsed), cReset)
		if hasMeta {
			fmt.Fprintf(w, "%s\t%s—%s\t%s*%s\t%s\t\n", ttlRange, cDim, cReset, cDim, cReset, summary)
		} else {
			fmt.Fprintf(w, "%s\t%s—%s\t%s*%s\t%s\n", ttlRange, cDim, cReset, cDim, cReset, summary)
		}
	}
	w.Flush()
}

// printBGPSummaryPretty renders a [pb.BGPSummaryParsed] as a peer table.
func printBGPSummaryPretty(s *pb.BGPSummaryParsed) {
	if s.GetLocalAsn() != 0 || s.GetRouterId() != "" {
		if s.GetLocalAsn() != 0 {
			fmt.Fprintf(os.Stdout, "%s %d", colorize("local AS:", ansiBold), s.GetLocalAsn())
		}
		if s.GetRouterId() != "" {
			if s.GetLocalAsn() != 0 {
				fmt.Fprint(os.Stdout, "  ")
			}
			fmt.Fprintf(os.Stdout, "%s %s", colorize("router-id:", ansiBold), sanitizeTableCell(s.GetRouterId()))
		}
		fmt.Fprintln(os.Stdout)
	}
	peers := s.GetPeers()
	hasDesc := false
	hasAccepted := false
	establishedCount := 0
	for _, p := range peers {
		if p.GetDescription() != "" {
			hasDesc = true
		}
		if p.GetPrefixesAccepted() > 0 {
			hasAccepted = true
		}
		base, _, _ := strings.Cut(p.GetState(), "(")
		if strings.EqualFold(strings.TrimSpace(base), "established") {
			establishedCount++
		}
	}

	w := newTabWriter(os.Stdout)
	var header []string
	if hasDesc {
		header = append(header, "DESC")
	}
	header = append(header, "PEER", "ASN", "AF", "STATE", "UPTIME", "PFX_IN")
	if hasAccepted {
		header = append(header, "PFX_ACC")
	}
	header = append(header, "PFX_OUT")
	fmt.Fprintln(w, cBold+strings.Join(header, "\t")+cReset)

	for _, p := range peers {
		state := sanitizeTableCell(p.GetState())
		var sColor string
		// A state can have a reason, for example "idle (removal in progress)" or "idle(noif)": only the state selects the color.
		base, _, _ := strings.Cut(state, "(")
		switch strings.ToLower(strings.TrimSpace(base)) {
		case "established":
			sColor = cGreen
		case "idle", "connect":
			sColor = cYellow
		default:
			sColor = cRed
		}
		stateCell := sColor + state + cReset
		if detail := sanitizeTableCell(p.GetStateDetail()); detail != "" {
			stateCell += " " + cDim + detail + cReset
		}
		af := sanitizeTableCell(strings.TrimSuffix(p.GetAddressFamily(), "-unicast"))
		if af == "" {
			af = "—"
		}
		var row []string
		if hasDesc {
			desc := sanitizeTableCell(p.GetDescription())
			if desc == "" {
				desc = "—"
			}
			row = append(row, cDim+desc+cReset)
		}
		row = append(row,
			sanitizeTableCell(p.GetPeerIp()),
			strconv.FormatUint(uint64(p.GetPeerAsn()), 10),
			af,
			stateCell,
			fmtDuration(p.GetUptimeSeconds()),
			strconv.FormatUint(p.GetPrefixesReceived(), 10),
		)
		if hasAccepted {
			row = append(row, strconv.FormatUint(p.GetPrefixesAccepted(), 10))
		}
		row = append(row, strconv.FormatUint(p.GetPrefixesSent(), 10))
		fmt.Fprintln(w, strings.Join(row, "\t"))
	}
	w.Flush()
	if len(peers) > 0 {
		downCount := len(peers) - establishedCount
		estStr := colorize(fmt.Sprintf("%d established", establishedCount), ansiGreen)
		downStr := fmt.Sprintf("%d down", downCount)
		if downCount > 0 {
			downStr = colorize(downStr, ansiYellow)
		}
		fmt.Fprintf(os.Stdout, "%d peer(s) · %s, %s\n", len(peers), estStr, downStr)
	} else {
		fmt.Fprintf(os.Stdout, "0 peer(s)\n")
	}
}

func shortBGPOrigin(origin string) string {
	switch strings.ToLower(origin) {
	case "igp":
		return "i"
	case "egp":
		return "e"
	case "incomplete":
		return "?"
	default:
		if origin == "" {
			return "—"
		}
		return sanitizeTableCell(origin)
	}
}

// printBGPPathsPretty renders a [pb.BGPPaths] as a paths table.
func printBGPPathsPretty(paths *pb.BGPPaths) {
	rows := paths.GetPaths()
	hasOrigin := false
	hasAge := false
	bestCount := 0
	for _, p := range rows {
		if p.GetOrigin() != "" {
			hasOrigin = true
		}
		if p.GetAgeSeconds() > 0 {
			hasAge = true
		}
		if p.GetBest() {
			bestCount++
		}
	}

	w := newTabWriter(os.Stdout)
	var header []string
	header = append(header, "BEST", "PREFIX", "NEXTHOP", "MED", "LOCPREF")
	if hasOrigin {
		header = append(header, "ORG")
	}
	header = append(header, "AS_PATH", "PEER")
	if hasAge {
		header = append(header, "AGE")
	}
	header = append(header, "COMMUNITIES")
	fmt.Fprintln(w, cBold+strings.Join(header, "\t")+cReset)

	for _, p := range rows {
		best := " "
		prefix := sanitizeTableCell(p.GetPrefix())
		if p.GetBest() {
			best = cGreen + ">" + cReset
			prefix = cBold + prefix + cReset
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
			peer = fmt.Sprintf("AS%d %s", p.GetPeerAsn(), sanitizeTableCell(p.GetPeerIp()))
		}
		comms := make([]string, 0, len(p.GetCommunities())+len(p.GetLargeCommunities()))
		comms = append(comms, p.GetCommunities()...)
		comms = append(comms, p.GetLargeCommunities()...)
		commsStr := formatCommunitiesPretty(comms, paths.GetCommunityMetadata(), opts.RawCommunities)

		var cols []string
		cols = append(cols, best, prefix, sanitizeTableCell(p.GetNexthop()), med, locPref)
		if hasOrigin {
			cols = append(cols, shortBGPOrigin(p.GetOrigin()))
		}
		cols = append(cols, asPath, peer)
		if hasAge {
			cols = append(cols, fmtDuration(p.GetAgeSeconds()))
		}
		cols = append(cols, commsStr)
		fmt.Fprintln(w, strings.Join(cols, "\t"))
	}
	w.Flush()
	if bestCount > 0 {
		fmt.Fprintf(os.Stdout, "%d path(s) · %d best\n", len(rows), bestCount)
	} else {
		fmt.Fprintf(os.Stdout, "%d path(s)\n", len(rows))
	}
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
		safeRaw := sanitizeTableCell(c)
		if !rawCommunities && meta != nil {
			if m, ok := meta[c]; ok && m != nil {
				label := sanitizeTableCell(m.GetDisplayLabel())
				if label == "" {
					label = sanitizeTableCell(m.GetName())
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
		parts = append(parts, safeRaw)
	}
	if hasDecoded {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts, " ")
}

// rttColor returns an ANSI sentinel colour according to RTT latency thresholds.
func rttColor(ms float64) string {
	switch {
	case ms >= 150:
		return cRed
	case ms >= 50:
		return cYellow
	default:
		return cGreen
	}
}

// fmtElapsed formats a query duration compactly (e.g. "420ms", "2.3s", "1m12s").
func fmtElapsed(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	m := int(d / time.Minute)
	s := int((d % time.Minute) / time.Second)
	return fmt.Sprintf("%dm%02ds", m, s)
}

// fmtRelativeTime formats t relative to now (e.g. "12s ago", "3m ago", "2h ago").
func fmtRelativeTime(t time.Time) string {
	return fmtRelativeTimeFrom(t, time.Now())
}

func fmtRelativeTimeFrom(t, now time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < 5*time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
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
