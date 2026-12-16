package parse

import (
	"slices"
	"testing"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

const linuxPingIPv4Sample = `PING 1.1.1.1 (1.1.1.1) from 10.0.0.1 : 56(84) bytes of data.
64 bytes from 1.1.1.1: icmp_seq=1 ttl=58 time=2.10 ms
64 bytes from 1.1.1.1: icmp_seq=2 ttl=58 time=2.05 ms
64 bytes from 1.1.1.1: icmp_seq=3 ttl=58 time=2.34 ms
64 bytes from 1.1.1.1: icmp_seq=4 ttl=58 time=2.12 ms
64 bytes from 1.1.1.1: icmp_seq=5 ttl=58 time=2.08 ms

--- 1.1.1.1 ping statistics ---
5 packets transmitted, 5 received, 0% packet loss, time 4006ms
rtt min/avg/max/mdev = 2.052/2.138/2.340/0.106 ms
`

const linuxPingLossSample = `PING 10.255.255.1 (10.255.255.1) from 10.0.0.1 : 56(84) bytes of data.

--- 10.255.255.1 ping statistics ---
5 packets transmitted, 0 received, 100% packet loss, time 4081ms
`

const linuxPingIPv6Sample = `PING 2606:4700:4700::1111(2606:4700:4700::1111) from 2001:db8::1 : 56 data bytes
64 bytes from 2606:4700:4700::1111: icmp_seq=1 ttl=58 time=2.10 ms

--- 2606:4700:4700::1111 ping statistics ---
5 packets transmitted, 5 received, 0% packet loss, time 4006ms
rtt min/avg/max/mdev = 2.052/2.138/2.340/0.106 ms
`

// TestParseLinuxPingIPv4 verifies the IPv4 ping happy path.
func TestParseLinuxPingIPv4(t *testing.T) {
	s := parseLinuxPing([]byte(linuxPingIPv4Sample))
	if s == nil {
		t.Fatal("parseLinuxPing returned nil for a healthy sample")
	}
	if s.Target != "1.1.1.1" {
		t.Errorf("Target = %q, want 1.1.1.1", s.Target)
	}
	if s.Source != "10.0.0.1" {
		t.Errorf("Source = %q, want 10.0.0.1", s.Source)
	}
	if s.PacketsSent != 5 || s.PacketsReceived != 5 {
		t.Errorf("packets: sent=%d recv=%d, want 5/5", s.PacketsSent, s.PacketsReceived)
	}
	if s.LossPct != 0 {
		t.Errorf("LossPct = %v, want 0", s.LossPct)
	}
	if s.RttMinMs == 0 || s.RttAvgMs == 0 || s.RttMaxMs == 0 || s.RttMdevMs == 0 {
		t.Errorf("RTT fields not parsed: min=%v avg=%v max=%v mdev=%v",
			s.RttMinMs, s.RttAvgMs, s.RttMaxMs, s.RttMdevMs)
	}
}

// TestParseLinuxPing100PctLoss verifies the no-replies path.
func TestParseLinuxPing100PctLoss(t *testing.T) {
	s := parseLinuxPing([]byte(linuxPingLossSample))
	if s == nil {
		t.Fatal("parseLinuxPing returned nil for a 100% loss sample")
	}
	if s.PacketsSent != 5 || s.PacketsReceived != 0 {
		t.Errorf("packets: sent=%d recv=%d, want 5/0", s.PacketsSent, s.PacketsReceived)
	}
	if s.LossPct != 100 {
		t.Errorf("LossPct = %v, want 100", s.LossPct)
	}
	if s.RttAvgMs != 0 {
		t.Errorf("RttAvgMs = %v, want 0 on no-reply sample", s.RttAvgMs)
	}
}

// TestParseLinuxPingIPv6 verifies the IPv6 header variant.
func TestParseLinuxPingIPv6(t *testing.T) {
	s := parseLinuxPing([]byte(linuxPingIPv6Sample))
	if s == nil {
		t.Fatal("parseLinuxPing returned nil for v6 sample")
	}
	if s.Target != "2606:4700:4700::1111" {
		t.Errorf("Target = %q, want 2606:4700:4700::1111", s.Target)
	}
	if s.Source != "2001:db8::1" {
		t.Errorf("Source = %q, want 2001:db8::1", s.Source)
	}
	if s.PacketsReceived != 5 {
		t.Errorf("PacketsReceived = %d, want 5", s.PacketsReceived)
	}
}

// TestParseLinuxPingIPv6Variants verifies nested rDNS headers, unspaced hostnames, trailing :: sources, colon-attached sources, and duplicate clauses.
func TestParseLinuxPingIPv6Variants(t *testing.T) {
	t.Run("nested_rdns_stream_and_batch", func(t *testing.T) {
		const out = `PING google.com(lh-in-x64.1e100.net (2a00:1450:4010:c01::64)) from 2a0d:bbc0:100:4::1 : 72 data bytes
80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=1 ttl=111 time=7.53 ms
80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=2 ttl=111 time=7.58 ms

--- google.com ping statistics ---
2 packets transmitted, 2 received, 0% packet loss, time 10ms
rtt min/avg/max/mdev = 7.530/7.555/7.580/0.025 ms
`
		s := parseLinuxPing([]byte(out))
		if s == nil {
			t.Fatal("parseLinuxPing returned nil")
		}
		if s.Target != "2a00:1450:4010:c01::64" || s.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("target/source = %q / %q", s.Target, s.Source)
		}
		if s.PacketsSent != 2 || s.PacketsReceived != 2 || s.RttAvgMs != float32(7.555) {
			t.Errorf("stats = %+v", s)
		}

		st := BuiltinParser{}.NewStream(OpPing, Config{})
		defer st.Close()
		var live []*pb.PingStats
		emit := func(ev StreamEvent) error {
			if ev.Ping != nil {
				live = append(live, ev.Ping)
			}
			return nil
		}
		if err := st.Feed([]byte(out), emit); err != nil {
			t.Fatal(err)
		}
		res, err := st.Finish(emit)
		if err != nil || res.Status != pb.ParseStatus_PARSE_STATUS_OK {
			t.Fatalf("Finish = %+v, err=%v", res, err)
		}
		if len(live) != 2 {
			t.Fatalf("live count = %d, want 2", len(live))
		}
		if live[1].Target != "2a00:1450:4010:c01::64" || live[1].Source != "2a0d:bbc0:100:4::1" {
			t.Errorf("live[1] = %+v", live[1])
		}
	})

	t.Run("hostname_no_space", func(t *testing.T) {
		const out = `PING google.com(2a00:1450:4010:c01::64) from 2a0d:bbc0:100:4::1 : 72 data bytes
--- google.com ping statistics ---
1 packets transmitted, 1 received, 0% packet loss, time 0ms
rtt min/avg/max/mdev = 1.000/1.000/1.000/0.000 ms
`
		s := parseLinuxPing([]byte(out))
		if s == nil || s.Target != "2a00:1450:4010:c01::64" || s.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("stats = %+v", s)
		}
	})

	t.Run("spaced_header", func(t *testing.T) {
		const out = `PING 2a00:1450:4010:c03::65 (2a00:1450:4010:c03::65) from 2a0d:bbc0:100:4::1 : 56 data bytes
--- 2a00:1450:4010:c03::65 ping statistics ---
1 packets transmitted, 1 received, 0% packet loss, time 0ms
`
		s := parseLinuxPing([]byte(out))
		if s == nil || s.Target != "2a00:1450:4010:c03::65" || s.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("stats = %+v", s)
		}
	})

	t.Run("trailing_double_colon_source", func(t *testing.T) {
		const out = `PING 2a00:1450:4010:c03::65(2a00:1450:4010:c03::65) from 2a0d:bbc0:100:4:: : 72 data bytes
--- 2a00:1450:4010:c03::65 ping statistics ---
1 packets transmitted, 0 received, 100% packet loss, time 0ms
`
		s := parseLinuxPing([]byte(out))
		if s == nil || s.Target != "2a00:1450:4010:c03::65" || s.Source != "2a0d:bbc0:100:4::" {
			t.Fatalf("stats = %+v", s)
		}
	})

	t.Run("colon_attached_sources", func(t *testing.T) {
		const out4 = `PING 1.1.1.1 (1.1.1.1) from 10.0.0.1: 56(84) bytes of data.
--- 1.1.1.1 ping statistics ---
1 packets transmitted, 1 received, 0% packet loss, time 0ms
`
		s4 := parseLinuxPing([]byte(out4))
		if s4 == nil || s4.Target != "1.1.1.1" || s4.Source != "10.0.0.1" {
			t.Fatalf("v4 stats = %+v", s4)
		}

		const out6 = `PING 2a00:1450:4010:c03::65(2a00:1450:4010:c03::65) from 2a0d:bbc0:100:4::1: 72 data bytes
--- 2a00:1450:4010:c03::65 ping statistics ---
1 packets transmitted, 1 received, 0% packet loss, time 0ms
`
		s6 := parseLinuxPing([]byte(out6))
		if s6 == nil || s6.Target != "2a00:1450:4010:c03::65" || s6.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("v6 stats = %+v", s6)
		}
	})

	t.Run("duplicates_clause", func(t *testing.T) {
		const out = `PING 2001:db8::1(2001:db8::1) from 2a0d:bbc0:100:4::1 : 72 data bytes
--- 2001:db8::1 ping statistics ---
2 packets transmitted, 2 received, +1 duplicates, 0% packet loss, time 10ms
`
		s := parseLinuxPing([]byte(out))
		if s == nil || s.PacketsSent != 2 || s.PacketsReceived != 2 || s.LossPct != 0 {
			t.Fatalf("stats = %+v", s)
		}
	})
}

// TestParseLinuxPingEmpty verifies that empty or non-ping input
// returns nil.
func TestParseLinuxPingEmpty(t *testing.T) {
	if s := parseLinuxPing([]byte("")); s != nil {
		t.Errorf("empty input parsed to %+v, want nil", s)
	}
	if s := parseLinuxPing([]byte("traceroute to 1.1.1.1\n")); s != nil {
		t.Errorf("traceroute input parsed to %+v, want nil", s)
	}
}

const linuxTracerouteSample = `traceroute to 1.1.1.1 (1.1.1.1) from 10.0.0.1, 30 hops max, 60 byte packets
 1  gw.example.com (10.0.0.254)  0.234 ms
 2  *
 3  one.one.one.one (1.1.1.1)  10.123 ms
`

const frrTracerouteSample = `traceroute to 1.1.1.1 (1.1.1.1), 30 hops max, 65000 byte packets
 1  * F=1500
 2  172.68.180.37 (172.68.180.37) '-5'  0.885 ms
 3  one.one.one.one (1.1.1.1) '-6'  0.867 ms
`

const frrTracerouteMixedSample = `traceroute to 31.13.72.36 (31.13.72.36), 30 hops max, 65000 byte packets
 1  * F=1500
 2  ae1-358.kis-dlr.obe.net (195.128.254.29)  0.225 ms
 3  163.77.146.54 (163.77.146.54)  0.352 ms
 4  *
 5  psw03.arn2.tfbnw.net (74.119.79.149)  0.211 ms
 6  *
 7  edge-star-mini-shv-01-arn2.facebook.com (31.13.72.36)  0.204 ms
`

// TestParseLinuxTraceroute verifies parsing of resolved, timeout,
// and destination hops.
func TestParseLinuxTraceroute(t *testing.T) {
	tp := parseLinuxTraceroute([]byte(linuxTracerouteSample))
	if tp == nil {
		t.Fatal("parseLinuxTraceroute returned nil")
	}
	if tp.Target != "1.1.1.1" {
		t.Errorf("Target = %q, want 1.1.1.1", tp.Target)
	}
	if tp.Source != "10.0.0.1" {
		t.Errorf("Source = %q, want 10.0.0.1", tp.Source)
	}
	if got := len(tp.Hops); got != 3 {
		t.Fatalf("len(Hops) = %d, want 3", got)
	}
	// Hop 1: resolved
	if tp.Hops[0].Ttl != 1 || len(tp.Hops[0].Probes) != 1 ||
		tp.Hops[0].Probes[0].Ip != "10.0.0.254" ||
		tp.Hops[0].Probes[0].Hostname != "gw.example.com" {
		t.Errorf("hop 1: %+v", tp.Hops[0])
	}
	// Hop 2: timeout (one synthetic empty probe)
	if tp.Hops[1].Ttl != 2 || len(tp.Hops[1].Probes) != 1 ||
		tp.Hops[1].Probes[0].Ip != "" || tp.Hops[1].Probes[0].RttMs != 0 {
		t.Errorf("hop 2 (timeout): %+v", tp.Hops[1])
	}
	// Hop 3: destination
	if tp.Hops[2].Ttl != 3 || tp.Hops[2].Probes[0].Ip != "1.1.1.1" ||
		tp.Hops[2].Probes[0].RttMs == 0 {
		t.Errorf("hop 3: %+v", tp.Hops[2])
	}
}

// TestParseLinuxTracerouteFRRDecorations verifies parsing of FRR's
// `-e --back --mtu` decorated output.
func TestParseLinuxTracerouteFRRDecorations(t *testing.T) {
	tp := parseLinuxTraceroute([]byte(frrTracerouteSample))
	if tp == nil {
		t.Fatal("parseLinuxTraceroute returned nil")
	}
	if tp.Target != "1.1.1.1" {
		t.Errorf("Target = %q, want 1.1.1.1", tp.Target)
	}
	if got := len(tp.Hops); got != 3 {
		t.Fatalf("len(Hops) = %d, want 3", got)
	}
	// Hop 1: "* F=1500" → one synthetic timeout probe, no IP, MTU=1500.
	if tp.Hops[0].Ttl != 1 || len(tp.Hops[0].Probes) != 1 ||
		tp.Hops[0].Probes[0].Ip != "" || tp.Hops[0].Probes[0].Mtu != 1500 {
		t.Errorf("hop 1 (timeout+F): %+v", tp.Hops[0])
	}
	// Hop 2: back-path "'-5'" between (IP) and "0.885 ms" must
	// not break the probe match.
	if tp.Hops[1].Ttl != 2 || len(tp.Hops[1].Probes) != 1 ||
		tp.Hops[1].Probes[0].Ip != "172.68.180.37" ||
		tp.Hops[1].Probes[0].Hostname != "172.68.180.37" ||
		tp.Hops[1].Probes[0].RttMs == 0 {
		t.Errorf("hop 2 (back-path): %+v", tp.Hops[1])
	}
	// Hop 3: same shape, real reverse-DNS name.
	if tp.Hops[2].Ttl != 3 || tp.Hops[2].Probes[0].Hostname != "one.one.one.one" ||
		tp.Hops[2].Probes[0].Ip != "1.1.1.1" || tp.Hops[2].Probes[0].RttMs == 0 {
		t.Errorf("hop 3: %+v", tp.Hops[2])
	}
}

// TestParseLinuxTracerouteFRRMixed verifies parsing of FRR output
// mixing decorated and undecorated hops with scattered timeouts.
func TestParseLinuxTracerouteFRRMixed(t *testing.T) {
	tp := parseLinuxTraceroute([]byte(frrTracerouteMixedSample))
	if tp == nil {
		t.Fatal("parseLinuxTraceroute returned nil")
	}
	if got := len(tp.Hops); got != 7 {
		t.Fatalf("len(Hops) = %d, want 7", got)
	}
	// Hop 1: "* F=1500"
	if tp.Hops[0].Probes[0].Ip != "" {
		t.Errorf("hop 1: %+v", tp.Hops[0])
	}
	// Hop 2: resolved
	if tp.Hops[1].Probes[0].Ip != "195.128.254.29" {
		t.Errorf("hop 2: %+v", tp.Hops[1])
	}
	// Hop 4: pure star
	if len(tp.Hops[3].Probes) != 1 || tp.Hops[3].Probes[0].Ip != "" ||
		tp.Hops[3].Probes[0].RttMs != 0 {
		t.Errorf("hop 4 (star): %+v", tp.Hops[3])
	}
	// Hop 7: destination
	if tp.Hops[6].Probes[0].Hostname != "edge-star-mini-shv-01-arn2.facebook.com" {
		t.Errorf("hop 7: %+v", tp.Hops[6])
	}
}

// TestBuiltinParserDispatch verifies the Parse() dispatch fan-out
// and the kind/status projection.
func TestBuiltinParserDispatch(t *testing.T) {
	p := BuiltinParser{}
	if p.Name() != "builtin" {
		t.Fatalf("Name = %q", p.Name())
	}

	r := p.Parse(OpPing, []byte(linuxPingIPv4Sample), Config{})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK ||
		r.Kind != pb.ParserKind_PARSER_KIND_BUILTIN || r.Payload == nil {
		t.Errorf("ping OK: %+v", r)
	}

	r = p.Parse(OpPing, []byte(""), Config{})
	if r.Status != pb.ParseStatus_PARSE_STATUS_PARSE_FAILED || r.Payload != nil {
		t.Errorf("ping empty should fail: %+v", r)
	}

	r = p.Parse(OpTraceroute, []byte(linuxTracerouteSample), Config{})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK || r.Payload == nil {
		t.Errorf("traceroute OK: %+v", r)
	}

	r = p.Parse(OpBGPRoute, []byte("anything"), Config{})
	if r.Status != pb.ParseStatus_PARSE_STATUS_PARSE_FAILED {
		t.Errorf("builtin should not handle bgp.route: %+v", r)
	}
}

func TestParseLinuxTracerouteMPLS(t *testing.T) {
	const out = `traceroute to 20.112.250.133 (20.112.250.133) from 192.0.2.1, 30 hops max, 60 byte packets
 10  104.44.23.31 (104.44.23.31) <MPLS:L=24399,E=1,S=0,T=1/L=19237,E=1,S=1,T=1>  5.489 ms
 11  * 51.10.36.60 (51.10.36.60) <MPLS:L=79413,E=1,S=0,T=1>  4.657 ms
 12  2001:db8::1 (2001:db8::1)  1.200 ms
`
	tp := parseLinuxTraceroute([]byte(out))
	if tp == nil || len(tp.Hops) != 3 {
		t.Fatalf("tp = %+v, want 3 hops", tp)
	}
	if tp.Hops[0].Probes[0].Ip != "104.44.23.31" || tp.Hops[0].Probes[0].RttMs < 5.4 {
		t.Errorf("hop 10 = %+v", tp.Hops[0])
	}
	if got := tp.Hops[0].Probes[0].MplsLabels; len(got) != 2 ||
		got[0].Label != 24399 || got[0].Exp != 1 || got[0].BottomOfStack || got[0].Ttl != 1 ||
		got[1].Label != 19237 || got[1].Exp != 1 || !got[1].BottomOfStack || got[1].Ttl != 1 {
		t.Errorf("hop 10 mpls = %+v", got)
	}
	if len(tp.Hops[1].Probes) != 2 || tp.Hops[1].Probes[0].Ip != "" ||
		tp.Hops[1].Probes[1].Ip != "51.10.36.60" || tp.Hops[1].Probes[1].RttMs < 4.6 {
		t.Errorf("hop 11 = %+v", tp.Hops[1])
	}
	if got := tp.Hops[1].Probes[1].MplsLabels; len(got) != 1 || got[0].Label != 79413 || got[0].BottomOfStack {
		t.Errorf("hop 11 mpls = %+v", got)
	}
	if tp.Hops[2].Probes[0].Ip != "2001:db8::1" || tp.Hops[2].Probes[0].Hostname != "2001:db8::1" {
		t.Errorf("hop 12 = %+v", tp.Hops[2])
	}
}

func TestParseLinuxTracerouteMultiProbeAndECMP(t *testing.T) {
	const out = `traceroute to 20.112.250.133 (20.112.250.133) from 192.0.2.1, 30 hops max, 60 byte packets
 7  195.128.254.12 (195.128.254.12)  1.445 ms  1.434 ms  1.443 ms
 8  * * *
 9  51.10.41.29 (51.10.41.29)  5.231 ms 51.10.40.235 (51.10.40.235)  5.471 ms  4.760 ms
10  * 51.10.36.60 (51.10.36.60)  4.657 ms 51.10.36.42 (51.10.36.42) [AS 65010]  4.633 ms !H
11  * 51.10.13.2 (51.10.13.2)  6.386 ms *
`
	tp := parseLinuxTraceroute([]byte(out))
	if tp == nil || len(tp.Hops) != 5 {
		t.Fatalf("tp = %+v, want 5 hops", tp)
	}
	hops := tp.Hops
	if len(hops[0].Probes) != 3 || hops[0].Probes[0].Ip != "195.128.254.12" || hops[0].Probes[2].RttMs != 1.443 {
		t.Errorf("hop 7 = %+v", hops[0])
	}
	if len(hops[1].Probes) != 3 || hops[1].Probes[0].Ip != "" || hops[1].Probes[2].Ip != "" {
		t.Errorf("hop 8 (* * *) = %+v", hops[1])
	}
	if len(hops[2].Probes) != 3 || hops[2].Probes[0].Ip != "51.10.41.29" || hops[2].Probes[1].Ip != "51.10.40.235" || hops[2].Probes[2].Ip != "51.10.40.235" {
		t.Errorf("hop 9 ECMP = %+v", hops[2])
	}
	if len(hops[3].Probes) != 3 || hops[3].Probes[0].Ip != "" || hops[3].Probes[1].Ip != "51.10.36.60" ||
		hops[3].Probes[2].Ip != "51.10.36.42" || hops[3].Probes[2].Asn != 65010 ||
		!slices.Equal(hops[3].Probes[2].Annotations, []string{"!H"}) {
		t.Errorf("hop 10 (* + ECMP) = %+v", hops[3])
	}
	if len(hops[4].Probes) != 3 || hops[4].Probes[0].Ip != "" || hops[4].Probes[1].Ip != "51.10.13.2" || hops[4].Probes[2].Ip != "" {
		t.Errorf("hop 11 (* host *) = %+v", hops[4])
	}
}
