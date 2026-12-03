package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AS203038/looking-glass/pkg/routers/parse"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

// captureStdout returns what fn writes to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPrintTraceroutePrettyLostFirstProbe(t *testing.T) {
	out := ` 1  * rtr-a.example (192.0.2.1)  3.284 ms  1.683 ms
 2  * * 192.0.2.5  0.390 ms
`
	r := parse.TextFSMParser{}.Parse(parse.OpTraceroute, []byte(out), parse.Config{Template: "juniper_junos_traceroute"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	got := captureStdout(t, func() { printTraceroutePretty(r.Payload.(*pb.TracerouteParsed)) })
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want header and 2 hops:\n%s", len(lines), got)
	}
	// The host and address come from the first probe that answered.
	for i, want := range [][]string{{"1", "rtr-a.example", "192.0.2.1"}, {"2", "—", "192.0.2.5"}} {
		if f := strings.Fields(lines[i+1]); len(f) < 3 || !slices.Equal(f[:3], want) {
			t.Errorf("hop %d = %q, want TTL, HOST, IP %q", i+1, lines[i+1], want)
		}
	}
}

// A reply can have an RTT of 0: Cisco IOS prints "0 msec" for a near hop.
func TestPrintTraceroutePrettyZeroRTTReply(t *testing.T) {
	out := `  1 10.0.0.254 0 msec 0 msec 0 msec
  2 * * *
`
	r := parse.TextFSMParser{}.Parse(parse.OpTraceroute, []byte(out), parse.Config{Template: "cisco_ios_traceroute"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	got := captureStdout(t, func() { printTraceroutePretty(r.Payload.(*pb.TracerouteParsed)) })
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want header and 2 hops:\n%s", len(lines), got)
	}
	if f := strings.Fields(lines[1]); len(f) < 5 || !slices.Equal(f[:5], []string{"1", "—", "10.0.0.254", "0.0", "ms"}) {
		t.Errorf("hop 1 = %q, want the RTT of the reply from 10.0.0.254 as 0.0 ms", lines[1])
	}
	if f := strings.Fields(lines[2]); !slices.Equal(f, []string{"2", "—", "*", "*"}) {
		t.Errorf("hop 2 = %q, want a lost probe as *", lines[2])
	}
}

// A state with a reason has the color of the state without the reason.
func TestPrintBGPSummaryPrettyStateColor(t *testing.T) {
	old := opts.ForceColor
	opts.ForceColor = true
	defer func() { opts.ForceColor = old }()

	for _, tc := range []struct{ state, color string }{
		{"established", ansiGreen},
		{"idle", ansiYellow},
		{"idle (removal in progress)", ansiYellow},
		{"idle(noif)", ansiYellow},
		{"connect", ansiYellow},
		{"active", ansiRed},
	} {
		s := &pb.BGPSummaryParsed{Peers: []*pb.BGPPeer{{PeerIp: "192.0.2.1", State: tc.state}}}
		got := captureStdout(t, func() { printBGPSummaryPretty(s) })
		if want := tc.color + tc.state + ansiReset; !strings.Contains(got, want) {
			t.Errorf("state %q: output has no %q:\n%q", tc.state, want, got)
		}
	}
}

// TestLevenshteinAndBGPPathsPretty verifies levenshtein distances, colorTabWriter stripping/coloring, and printBGPPathsPretty formatting.
func TestLevenshteinAndBGPPathsPretty(t *testing.T) {
	if got := levenshtein("kitten", "sitting"); got != 3 {
		t.Errorf("levenshtein(kitten, sitting) = %d, want 3", got)
	}
	if got := levenshtein("", "abc"); got != 3 || levenshtein("abc", "") != 3 {
		t.Errorf("levenshtein empty check failed")
	}

	paths := &pb.BGPPaths{
		Paths: []*pb.BGPPath{
			{
				Best:             true,
				Prefix:           "192.0.2.0/24",
				Nexthop:          "192.0.2.1",
				Med:              10,
				LocalPref:        100,
				AsPath:           []uint32{65001, 203038},
				PeerAsn:          65001,
				PeerIp:           "192.0.2.1",
				Communities:      []string{"65001:100"},
				LargeCommunities: []string{"65001:100:1"},
			},
		},
	}

	oldNoColor := opts.NoColor
	opts.NoColor = true
	defer func() { opts.NoColor = oldNoColor }()

	got := captureStdout(t, func() { printBGPPathsPretty(paths) })
	if strings.Contains(got, "\x1b[") {
		t.Errorf("expected ANSI escapes stripped when NoColor=true, got %q", got)
	}
	if !strings.Contains(got, "65001 203038") || !strings.Contains(got, "65001:100 65001:100:1") {
		t.Errorf("unexpected printBGPPathsPretty output: %q", got)
	}
}

func TestPrintBGPPathsPrettyDecodedAndRawFlag(t *testing.T) {
	paths := &pb.BGPPaths{
		Paths: []*pb.BGPPath{
			{
				Best:             true,
				Prefix:           "203.0.113.0/24",
				Nexthop:          "192.0.2.1",
				Communities:      []string{"65535:666", "64499:10"},
				LargeCommunities: []string{"203038:1:100"},
			},
		},
		CommunityMetadata: map[string]*pb.BGPCommunityMeta{
			"65535:666": {
				Raw:          "65535:666",
				Name:         "BLACKHOLE",
				DisplayLabel: "BLACKHOLE",
				Category:     pb.CommunityCategory_COMMUNITY_CATEGORY_ACTION,
			},
			"203038:1:100": {
				Raw:          "203038:1:100",
				Name:         "IX-LOC",
				DisplayLabel: "IX Frankfurt",
				Category:     pb.CommunityCategory_COMMUNITY_CATEGORY_INFORMATIONAL,
			},
		},
	}

	oldNoColor := opts.NoColor
	oldRaw := opts.RawCommunities
	opts.NoColor = true
	opts.RawCommunities = false
	defer func() {
		opts.NoColor = oldNoColor
		opts.RawCommunities = oldRaw
	}()

	decodedOut := captureStdout(t, func() { printBGPPathsPretty(paths) })
	if !strings.Contains(decodedOut, "BLACKHOLE, 64499:10, IX Frankfurt") {
		t.Errorf("expected decoded labels + raw unknown fallback, got:\n%s", decodedOut)
	}

	opts.RawCommunities = true
	rawOut := captureStdout(t, func() { printBGPPathsPretty(paths) })
	if !strings.Contains(rawOut, "65535:666 64499:10 203038:1:100") {
		t.Errorf("expected raw numbers when --raw-communities is set, got:\n%s", rawOut)
	}
}

func TestPrintTraceroutePrettyCollapsesTrailingTimeouts(t *testing.T) {
	oldNoColor := opts.NoColor
	opts.NoColor = true
	defer func() { opts.NoColor = oldNoColor }()

	tp := &pb.TracerouteParsed{
		Target: "198.51.100.1",
		Hops: []*pb.TracerouteHop{
			{Ttl: 1, Probes: []*pb.TracerouteProbe{{Ip: "192.0.2.1", RttMs: 1.5}}},
			{Ttl: 2, Probes: []*pb.TracerouteProbe{{RttMs: 0}, {RttMs: 0}, {RttMs: 0}}},
			{Ttl: 3, Probes: []*pb.TracerouteProbe{{RttMs: 0}, {RttMs: 0}, {RttMs: 0}}},
			{Ttl: 4, Probes: []*pb.TracerouteProbe{{RttMs: 0}, {RttMs: 0}, {RttMs: 0}}},
		},
	}

	got := captureStdout(t, func() { printTraceroutePretty(tp) })
	if !strings.Contains(got, "2–4") || !strings.Contains(got, "3 timed-out hops") {
		t.Errorf("expected collapsed trailing timeouts, got:\n%s", got)
	}
}

func TestPrintBGPSummaryPrettyOptionalColumnsAndBreakdown(t *testing.T) {
	oldNoColor := opts.NoColor
	opts.NoColor = true
	defer func() { opts.NoColor = oldNoColor }()

	summary := &pb.BGPSummaryParsed{
		LocalAsn: 203038,
		RouterId: "192.0.2.254",
		Peers: []*pb.BGPPeer{
			{
				PeerIp:           "192.0.2.1",
				PeerAsn:          65001,
				Description:      "Transit-A",
				State:            "established",
				UptimeSeconds:    3665,
				PrefixesReceived: 900000,
				PrefixesAccepted: 895000,
				PrefixesSent:     10,
			},
			{
				PeerIp:      "192.0.2.2",
				PeerAsn:     65002,
				State:       "idle",
				StateDetail: "admin down",
			},
		},
	}

	got := captureStdout(t, func() { printBGPSummaryPretty(summary) })
	for _, want := range []string{"DESC", "PFX_ACC", "Transit-A", "895000", "admin down", "2 peer(s) · 1 established, 1 down"} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in summary output:\n%s", want, got)
		}
	}
}

func TestPrintBGPPathsPrettyOptionalColumnsAndBestCount(t *testing.T) {
	oldNoColor := opts.NoColor
	opts.NoColor = true
	defer func() { opts.NoColor = oldNoColor }()

	paths := &pb.BGPPaths{
		Paths: []*pb.BGPPath{
			{
				Best:       true,
				Prefix:     "203.0.113.0/24",
				Nexthop:    "192.0.2.1",
				Origin:     "igp",
				AgeSeconds: 120,
				AsPath:     []uint32{65001},
			},
			{
				Best:    false,
				Prefix:  "203.0.113.0/24",
				Nexthop: "192.0.2.2",
				Origin:  "incomplete",
				AsPath:  []uint32{65002},
			},
		},
	}

	got := captureStdout(t, func() { printBGPPathsPretty(paths) })
	for _, want := range []string{"ORG", "AGE", "2m00s", "2 path(s) · 1 best"} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in paths output:\n%s", want, got)
		}
	}
}

func TestFmtRelativeTimeAndElapsed(t *testing.T) {
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if got := fmtRelativeTimeFrom(now.Add(-2*time.Second), now); got != "just now" {
		t.Errorf("2s ago = %q, want just now", got)
	}
	if got := fmtRelativeTimeFrom(now.Add(-45*time.Second), now); got != "45s ago" {
		t.Errorf("45s ago = %q, want 45s ago", got)
	}
	if got := fmtRelativeTimeFrom(now.Add(-5*time.Minute), now); got != "5m ago" {
		t.Errorf("5m ago = %q, want 5m ago", got)
	}
	if got := fmtRelativeTimeFrom(now.Add(-3*time.Hour), now); got != "3h ago" {
		t.Errorf("3h ago = %q, want 3h ago", got)
	}
	if got := fmtElapsed(420 * time.Millisecond); got != "420ms" {
		t.Errorf("420ms = %q", got)
	}
	if got := fmtElapsed(2500 * time.Millisecond); got != "2.5s" {
		t.Errorf("2.5s = %q", got)
	}
	if got := fmtElapsed(75 * time.Second); got != "1m15s" {
		t.Errorf("75s = %q", got)
	}
}

func TestTerminalSanitizationAndIndexSizeCap(t *testing.T) {
	// 1. Strip CSI, OSC 52, C1 controls, and color sentinels in terminal/table sanitization.
	dirty := "\x1b[31mevil\x1b[0m\x1b]52;c;dGVzdA==\x07\u009b2J<c:red>spoof<c:reset>"
	if got := sanitizeTerminalRaw(dirty); strings.ContainsAny(got, "\x1b\x07\u009b") || strings.Contains(got, "dGVzdA==") {
		t.Errorf("sanitizeTerminalRaw did not strip escapes/OSC: %q", got)
	}
	if got := sanitizeTableCell(dirty + "\nnext"); strings.Contains(got, "<c:") || strings.Contains(got, "\n") || strings.ContainsAny(got, "\x1b\u009b") {
		t.Errorf("sanitizeTableCell did not neutralize sentinels/newlines: %q", got)
	}

	oldNoColor := opts.NoColor
	opts.NoColor = true
	defer func() { opts.NoColor = oldNoColor }()

	// Pretty formatters strip injected escape sequences from router/peer/community/hop fields.
	outSummary := captureStdout(t, func() {
		printBGPSummaryPretty(&pb.BGPSummaryParsed{
			Peers: []*pb.BGPPeer{{
				PeerIp:      "192.0.2.1",
				Description: "\x1b]0;pwned\x07Transit\x1b[31mA",
				State:       "established",
			}},
		})
	})
	if strings.ContainsAny(outSummary, "\x1b\x07") || strings.Contains(outSummary, "pwned") {
		t.Errorf("printBGPSummaryPretty leaked escape/OSC: %q", outSummary)
	}
	if !strings.Contains(outSummary, "TransitA") {
		t.Errorf("printBGPSummaryPretty lost visible text: %q", outSummary)
	}

	outTrace := captureStdout(t, func() {
		printTraceroutePretty(&pb.TracerouteParsed{
			Hops: []*pb.TracerouteHop{{
				Ttl: 1,
				Probes: []*pb.TracerouteProbe{{
					Hostname: "\u009b31mhop-a\x1b[0m",
					Ip:       "192.0.2.1",
					RttMs:    1.2,
				}},
			}},
		})
	})
	if strings.ContainsAny(outTrace, "\x1b\u009b") || !strings.Contains(outTrace, "hop-a") {
		t.Errorf("printTraceroutePretty unexpected output: %q", outTrace)
	}

	// 2. Oversized public_index.yaml body is rejected by fetchIndex.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(strings.Repeat("a", maxIndexBytes+64)))
	}))
	defer srv.Close()

	oldIndexURL := opts.IndexURL
	oldUpdate := opts.Update
	opts.IndexURL = srv.URL
	opts.Update = true
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	defer func() {
		opts.IndexURL = oldIndexURL
		opts.Update = oldUpdate
	}()

	if _, err := fetchIndex(context.Background()); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("oversized fetchIndex err = %v, want size cap error", err)
	}
}
