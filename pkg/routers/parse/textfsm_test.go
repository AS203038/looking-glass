package parse

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"google.golang.org/protobuf/proto"
)

// TestTextFSMParserName verifies the TextFSMParser's name method.
func TestTextFSMParserName(t *testing.T) {
	p := TextFSMParser{}
	if p.Name() != "textfsm" {
		t.Errorf("expected textfsm, got %q", p.Name())
	}
}

// TestTextFSMTemplatesLoad asserts that every bundled `.textfsm`
// template parses successfully via [resolveTemplate].
func TestTextFSMTemplatesLoad(t *testing.T) {
	files, err := templates.ReadDir("textfsm")
	if err != nil {
		t.Fatalf("read embedded textfsm dir: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no embedded textfsm templates found — packaging defect")
	}
	for _, f := range files {
		name := f.Name()
		// Trim extension to feed [resolveTemplate].
		base := name
		for _, ext := range []string{".textfsm", ".tfsm"} {
			if l := len(ext); len(base) > l && base[len(base)-l:] == ext {
				base = base[:len(base)-l]
				break
			}
		}
		t.Run(name, func(t *testing.T) {
			if _, err := resolveTemplate(base); err != nil {
				t.Errorf("template %q failed to load: %v", name, err)
			}
		})
	}
}

// TestTextFSMParserMissing covers the template-missing error path.
func TestTextFSMParserMissing(t *testing.T) {
	r := TextFSMParser{}.Parse(OpPing, []byte("anything"),
		Config{Template: "does_not_exist"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_TEMPLATE_MISSING {
		t.Errorf("Status = %v, want TEMPLATE_MISSING", r.Status)
	}
	if r.Kind != pb.ParserKind_PARSER_KIND_TEXTFSM {
		t.Errorf("Kind = %v, want TEXTFSM", r.Kind)
	}
}

// TestTextFSMParserAristaPing verifies the Arista ping template
// against the shared iputils ping sample.
func TestTextFSMParserAristaPing(t *testing.T) {
	r := TextFSMParser{}.Parse(OpPing, []byte(linuxPingIPv4Sample),
		Config{Template: "arista_eos_ping"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	stats, ok := r.Payload.(*pb.PingStats)
	if !ok {
		t.Fatalf("Payload type = %T, want *pb.PingStats", r.Payload)
	}
	if stats.Target != "1.1.1.1" || stats.PacketsSent != 5 || stats.PacketsReceived != 5 {
		t.Errorf("stats: %+v", stats)
	}
}

// TestTextFSMParserAristaPingIPv6 verifies IPv6 target, source, reply streaming, and summary parsing for Arista EOS ping output.
func TestTextFSMParserAristaPingIPv6(t *testing.T) {
	t.Run("literal_target", func(t *testing.T) {
		const out = `PING 2a00:1450:4010:c03::65(2a00:1450:4010:c03::65) from 2a0d:bbc0:100:4::1 : 72 data bytes
80 bytes from 2a00:1450:4010:c03::65: icmp_seq=1 ttl=58 time=10.12 ms
80 bytes from 2a00:1450:4010:c03::65: icmp_seq=2 ttl=58 time=10.15 ms
80 bytes from 2a00:1450:4010:c03::65: icmp_seq=3 ttl=58 time=10.19 ms
80 bytes from 2a00:1450:4010:c03::65: icmp_seq=4 ttl=58 time=10.14 ms
80 bytes from 2a00:1450:4010:c03::65: icmp_seq=5 ttl=58 time=10.15 ms

--- 2a00:1450:4010:c03::65 ping statistics ---
5 packets transmitted, 5 received, 0% packet loss, time 4005ms
rtt min/avg/max/mdev = 10.120/10.150/10.190/0.070 ms
`
		got := mustParseAll(t, "arista_eos_ping", out)
		if got.Ping.Target != "2a00:1450:4010:c03::65" || got.Ping.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("target/source = %q / %q, want 2a00:1450:4010:c03::65 / 2a0d:bbc0:100:4::1", got.Ping.Target, got.Ping.Source)
		}
		if got.Ping.PacketsSent != 5 || got.Ping.PacketsReceived != 5 || got.Ping.LossPct != 0 {
			t.Errorf("packets/loss = %+v", got.Ping)
		}
	})

	t.Run("hostname_nested_rdns_stream_and_parse", func(t *testing.T) {
		const out = `PING google.com(lh-in-x64.1e100.net (2a00:1450:4010:c01::64)) from 2a0d:bbc0:100:4::1 : 72 data bytes
80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=1 ttl=111 time=7.53 ms
80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=2 ttl=111 time=7.53 ms
80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=3 ttl=111 time=7.58 ms
80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=4 ttl=111 time=7.51 ms
80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=5 ttl=111 time=7.58 ms

--- google.com ping statistics ---
5 packets transmitted, 5 received, 0% packet loss, time 32ms
rtt min/avg/max/mdev = 7.515/7.549/7.582/0.027 ms, ipg/ewma 8.002/7.541 ms
`
		got := mustParseAll(t, "arista_eos_ping", out)
		if got.Ping.Target != "2a00:1450:4010:c01::64" || got.Ping.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("Parse target/source = %q / %q", got.Ping.Target, got.Ping.Source)
		}
		if got.Ping.PacketsSent != 5 || got.Ping.PacketsReceived != 5 || got.Ping.LossPct != 0 ||
			got.Ping.RttMinMs != float32(7.515) || got.Ping.RttAvgMs != float32(7.549) ||
			got.Ping.RttMaxMs != float32(7.582) || got.Ping.RttMdevMs != float32(0.027) {
			t.Errorf("Parse stats = %+v", got.Ping)
		}

		st := TextFSMParser{}.NewStream(OpPing, Config{Template: "arista_eos_ping"})
		defer st.Close()
		var live []*pb.PingStats
		emit := func(ev StreamEvent) error {
			if ev.Ping != nil {
				live = append(live, ev.Ping)
			}
			return nil
		}
		for _, line := range strings.SplitAfter(out, "\n") {
			if line == "" {
				continue
			}
			if err := st.Feed([]byte(line), emit); err != nil {
				t.Fatal(err)
			}
		}
		res, err := st.Finish(emit)
		if err != nil || res.Status != pb.ParseStatus_PARSE_STATUS_OK {
			t.Fatalf("Finish = %+v, err=%v", res, err)
		}
		if len(live) != 5 {
			t.Fatalf("live ping count = %d, want 5", len(live))
		}
		for i, snap := range live {
			if snap.Target != "2a00:1450:4010:c01::64" || snap.Source != "2a0d:bbc0:100:4::1" || snap.PacketsReceived != uint32(i+1) {
				t.Errorf("live[%d] = %+v", i, snap)
			}
		}
		final := res.Payload.(*pb.PingStats)
		if final.Target != "2a00:1450:4010:c01::64" || final.Source != "2a0d:bbc0:100:4::1" ||
			final.RttMinMs != float32(7.515) || final.RttAvgMs != float32(7.549) ||
			final.RttMaxMs != float32(7.582) || final.RttMdevMs != float32(0.027) {
			t.Errorf("stream final stats = %+v", final)
		}
	})

	t.Run("ip_with_nested_rdns", func(t *testing.T) {
		const out = `PING 2a00:1450:4010:c01::64(lh-in-x64.1e100.net (2a00:1450:4010:c01::64)) from 2a0d:bbc0:100:4::1 : 72 data bytes
80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=1 ttl=111 time=7.53 ms

--- 2a00:1450:4010:c01::64 ping statistics ---
1 packets transmitted, 1 received, 0% packet loss, time 0ms
rtt min/avg/max/mdev = 7.530/7.530/7.530/0.000 ms
`
		got := mustParseAll(t, "arista_eos_ping", out)
		if got.Ping.Target != "2a00:1450:4010:c01::64" || got.Ping.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("target/source = %q / %q", got.Ping.Target, got.Ping.Source)
		}
	})

	t.Run("spaced_header_with_interface", func(t *testing.T) {
		const out = `PING 2a00:1450:4010:c03::65 (2a00:1450:4010:c03::65) from 2a0d:bbc0:100:4::1 eth0: 56 data bytes
64 bytes from 2a00:1450:4010:c03::65: icmp_seq=1 ttl=58 time=1.00 ms

--- 2a00:1450:4010:c03::65 ping statistics ---
1 packets transmitted, 1 received, 0% packet loss, time 0ms
rtt min/avg/max/mdev = 1.000/1.000/1.000/0.000 ms
`
		got := mustParseAll(t, "arista_eos_ping", out)
		if got.Ping.Target != "2a00:1450:4010:c03::65" || got.Ping.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("target/source = %q / %q", got.Ping.Target, got.Ping.Source)
		}
	})

	t.Run("trailing_double_colon_and_colon_attached_sources", func(t *testing.T) {
		const outTrailing = `PING 2a00:1450:4010:c03::65(2a00:1450:4010:c03::65) from 2a0d:bbc0:100:4:: : 72 data bytes
--- 2a00:1450:4010:c03::65 ping statistics ---
1 packets transmitted, 0 received, 100% packet loss, time 0ms
`
		gotTrailing := mustParseAll(t, "arista_eos_ping", outTrailing)
		if gotTrailing.Ping.Target != "2a00:1450:4010:c03::65" || gotTrailing.Ping.Source != "2a0d:bbc0:100:4::" {
			t.Fatalf("trailing :: target/source = %q / %q", gotTrailing.Ping.Target, gotTrailing.Ping.Source)
		}

		const outAttached6 = `PING 2a00:1450:4010:c03::65(2a00:1450:4010:c03::65) from 2a0d:bbc0:100:4::1: 72 data bytes
--- 2a00:1450:4010:c03::65 ping statistics ---
1 packets transmitted, 0 received, 100% packet loss, time 0ms
`
		gotAttached6 := mustParseAll(t, "arista_eos_ping", outAttached6)
		if gotAttached6.Ping.Target != "2a00:1450:4010:c03::65" || gotAttached6.Ping.Source != "2a0d:bbc0:100:4::1" {
			t.Fatalf("attached v6 target/source = %q / %q", gotAttached6.Ping.Target, gotAttached6.Ping.Source)
		}

		const outAttached4 = `PING 1.1.1.1 (1.1.1.1) from 10.0.0.1: 56(84) bytes of data.
--- 1.1.1.1 ping statistics ---
1 packets transmitted, 0 received, 100% packet loss, time 0ms
`
		gotAttached4 := mustParseAll(t, "arista_eos_ping", outAttached4)
		if gotAttached4.Ping.Target != "1.1.1.1" || gotAttached4.Ping.Source != "10.0.0.1" {
			t.Fatalf("attached v4 target/source = %q / %q", gotAttached4.Ping.Target, gotAttached4.Ping.Source)
		}
	})

	t.Run("ipv6_loss_with_errors", func(t *testing.T) {
		const out = `PING 2001:db8::1(2001:db8::1) from 2a0d:bbc0:100:4::1 : 72 data bytes

--- 2001:db8::1 ping statistics ---
5 packets transmitted, 0 received, +5 errors, 100% packet loss, time 4000ms
`
		got := mustParseAll(t, "arista_eos_ping", out)
		if got.Ping.Target != "2001:db8::1" || got.Ping.Source != "2a0d:bbc0:100:4::1" ||
			got.Ping.PacketsSent != 5 || got.Ping.PacketsReceived != 0 || got.Ping.LossPct != 100 {
			t.Fatalf("loss stats = %+v", got.Ping)
		}
	})
}

const ciscoIOSPingSample = `Type escape sequence to abort.
Sending 5, 100-byte ICMP Echos to 1.1.1.1, timeout is 2 seconds:
Packet sent with a source address of 10.0.0.1
!!!!!
Success rate is 100 percent (5/5), round-trip min/avg/max = 1/2/4 ms
`

// TestTextFSMParserCiscoIOSPing exercises the Cisco success-rate
// ping format (no loss_pct capture; loss_pct is left zero).
func TestTextFSMParserCiscoIOSPing(t *testing.T) {
	r := TextFSMParser{}.Parse(OpPing, []byte(ciscoIOSPingSample),
		Config{Template: "cisco_ios_ping"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	stats, ok := r.Payload.(*pb.PingStats)
	if !ok {
		t.Fatalf("Payload type = %T, want *pb.PingStats", r.Payload)
	}
	if stats.Target != "1.1.1.1" || stats.Source != "10.0.0.1" {
		t.Errorf("target/source: %+v", stats)
	}
	if stats.PacketsSent != 5 || stats.PacketsReceived != 5 {
		t.Errorf("packets sent=%d recv=%d, want 5/5",
			stats.PacketsSent, stats.PacketsReceived)
	}
	if stats.RttMinMs != 1 || stats.RttAvgMs != 2 || stats.RttMaxMs != 4 {
		t.Errorf("rtt: %+v", stats)
	}
}

const ciscoIOSTracerouteSample = `Type escape sequence to abort.
Tracing the route to one.one.one.one (1.1.1.1)
VRF info: (vrf in name/id, vrf out name/id)
  1 10.0.0.254 0 msec 0 msec 0 msec
  2 192.0.2.1 [AS 64500] 1 msec 1 msec *
  3 * * *
  4 one.one.one.one (1.1.1.1) 8 msec 8 msec 8 msec
`

// TestTextFSMParserCiscoIOSTraceroute covers the multi-probe-per-line
// shape with mixed responses and timeouts.
func TestTextFSMParserCiscoIOSTraceroute(t *testing.T) {
	r := TextFSMParser{}.Parse(OpTraceroute, []byte(ciscoIOSTracerouteSample),
		Config{Template: "cisco_ios_traceroute"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	tp, ok := r.Payload.(*pb.TracerouteParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if tp.Target != "1.1.1.1" {
		t.Errorf("Target = %q, want 1.1.1.1", tp.Target)
	}
	if got := len(tp.Hops); got != 4 {
		t.Fatalf("len(Hops) = %d, want 4", got)
	}
	// Hop 1 — three resolved probes, same IP. The sample's RTTs
	// are all "0 msec" (the first hop's transmit-to-LAN latency
	// rounds down on a Cisco); we check that none of those three
	// slots was trimmed by the projector's empty-slot logic.
	if got := len(tp.Hops[0].Probes); got != 3 {
		t.Errorf("hop1: probes = %d, want 3", got)
	}
	if tp.Hops[0].Probes[0].Ip != "10.0.0.254" {
		t.Errorf("hop1 probe0: %+v", tp.Hops[0].Probes[0])
	}

	// Hop 2 — two probes (the third was a timeout slot and
	// trimmed). Carries an [AS 64500] annotation in slot 1.
	if got := len(tp.Hops[1].Probes); got != 2 {
		t.Errorf("hop2: probes = %d, want 2 (trailing timeout trimmed)", got)
	}
	if tp.Hops[1].Probes[0].Asn != 64500 {
		t.Errorf("hop2 probe0 asn = %d, want 64500", tp.Hops[1].Probes[0].Asn)
	}
	// Hop 3 — pure star; one synthetic empty probe.
	if got := len(tp.Hops[2].Probes); got != 1 {
		t.Errorf("hop3: probes = %d, want 1 (synthetic empty)", got)
	}
	if tp.Hops[2].Probes[0].Ip != "" || tp.Hops[2].Probes[0].RttMs != 0 {
		t.Errorf("hop3 probe0 should be empty: %+v", tp.Hops[2].Probes[0])
	}
	// Hop 4 — three resolved probes for the destination.
	if got := len(tp.Hops[3].Probes); got != 3 {
		t.Errorf("hop4: probes = %d, want 3", got)
	}
	if tp.Hops[3].Probes[0].Ip != "1.1.1.1" ||
		tp.Hops[3].Probes[0].Hostname != "one.one.one.one" {
		t.Errorf("hop4 probe0: %+v", tp.Hops[3].Probes[0])
	}
}

const juniperPingSample = `PING 1.1.1.1 (1.1.1.1): 56 data bytes
!!!!!
--- 1.1.1.1 ping statistics ---
5 packets transmitted, 5 packets received, 0% packet loss
round-trip min/avg/max/stddev = 1.234/2.345/3.456/0.789 ms
`

func TestTextFSMParserJuniperPing(t *testing.T) {
	r := TextFSMParser{}.Parse(OpPing, []byte(juniperPingSample),
		Config{Template: "juniper_junos_ping"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	stats, ok := r.Payload.(*pb.PingStats)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if stats.Target != "1.1.1.1" {
		t.Errorf("Target = %q, want 1.1.1.1", stats.Target)
	}
	if stats.PacketsSent != 5 || stats.PacketsReceived != 5 {
		t.Errorf("packets sent=%d recv=%d, want 5/5",
			stats.PacketsSent, stats.PacketsReceived)
	}
	if stats.LossPct != 0 {
		t.Errorf("LossPct = %f, want 0", stats.LossPct)
	}
	if stats.RttAvgMs < 2.34 || stats.RttAvgMs > 2.35 {
		t.Errorf("RttAvgMs = %f, want ~2.345", stats.RttAvgMs)
	}
}

// TestTextFSMParserJuniperPingIPv6 verifies Junos PING6 headers, comma-delimited replies, std-dev summaries, and 100% loss.
func TestTextFSMParserJuniperPingIPv6(t *testing.T) {
	t.Run("rapid", func(t *testing.T) {
		const out = `PING6(56=40+8+8 bytes) 2001:db8::1 --> 2606:4700:4700::1111
!!!!!
--- 2606:4700:4700::1111 ping6 statistics ---
5 packets transmitted, 5 packets received, 0% packet loss
round-trip min/avg/max/std-dev = 1.234/2.345/3.456/0.789 ms
`
		got := mustParseAll(t, "juniper_junos_ping", out)
		if got.Ping.Target != "2606:4700:4700::1111" || got.Ping.Source != "2001:db8::1" {
			t.Fatalf("target/source = %q / %q", got.Ping.Target, got.Ping.Source)
		}
		if got.Ping.PacketsSent != 5 || got.Ping.PacketsReceived != 5 || got.Ping.LossPct != 0 ||
			got.Ping.RttMdevMs != float32(0.789) {
			t.Errorf("stats = %+v", got.Ping)
		}
	})

	t.Run("non_rapid_streaming", func(t *testing.T) {
		const out = `PING6(56=40+8+8 bytes) 2001:db8::1 --> 2606:4700:4700::1111
16 bytes from 2606:4700:4700::1111, icmp_seq=0 hlim=58 time=1.234 ms
16 bytes from 2606:4700:4700::1111, icmp_seq=1 hlim=58 time=2.345 ms

--- 2606:4700:4700::1111 ping6 statistics ---
2 packets transmitted, 2 packets received, 0% packet loss
round-trip min/avg/max/std-dev = 1.234/1.790/2.345/0.556 ms
`
		st := TextFSMParser{}.NewStream(OpPing, Config{Template: "juniper_junos_ping"})
		defer st.Close()
		var live []*pb.PingStats
		emit := func(ev StreamEvent) error {
			if ev.Ping != nil {
				live = append(live, ev.Ping)
			}
			return nil
		}
		for _, line := range strings.SplitAfter(out, "\n") {
			if line == "" {
				continue
			}
			if err := st.Feed([]byte(line), emit); err != nil {
				t.Fatal(err)
			}
		}
		res, err := st.Finish(emit)
		if err != nil || res.Status != pb.ParseStatus_PARSE_STATUS_OK {
			t.Fatalf("Finish = %+v, err=%v", res, err)
		}
		if len(live) != 2 {
			t.Fatalf("live count = %d, want 2", len(live))
		}
		final := res.Payload.(*pb.PingStats)
		if final.Target != "2606:4700:4700::1111" || final.Source != "2001:db8::1" ||
			final.PacketsSent != 2 || final.PacketsReceived != 2 || final.RttMdevMs != float32(0.556) {
			t.Errorf("final stats = %+v", final)
		}
	})

	t.Run("loss", func(t *testing.T) {
		const out = `PING6(56=40+8+8 bytes) 2001:db8::1 --> 2001:db8::2

--- 2001:db8::2 ping6 statistics ---
5 packets transmitted, 0 packets received, 100% packet loss
`
		got := mustParseAll(t, "juniper_junos_ping", out)
		if got.Ping.Target != "2001:db8::2" || got.Ping.Source != "2001:db8::1" ||
			got.Ping.PacketsSent != 5 || got.Ping.PacketsReceived != 0 || got.Ping.LossPct != 100 {
			t.Fatalf("loss stats = %+v", got.Ping)
		}
	})
}

const juniperTracerouteSample = `traceroute to 1.1.1.1 (1.1.1.1), 30 hops max, 40 byte packets
 1  gw.example.com (10.0.0.254)  0.234 ms  0.222 ms  0.211 ms
 2  192.0.2.1  1.123 ms  1.234 ms  1.345 ms
 3  * * *
 4  one.one.one.one (1.1.1.1)  8.123 ms  8.234 ms  8.345 ms
`

// juniperTracerouteLostProbeSamples have lost probes next to answers, IPv6 hops, annotations and output without the header line.
var juniperTracerouteLostProbeSamples = []struct {
	name, out, target, source string
	hops                      []string
}{
	{
		name: "ipv4 without header",
		out: ` 1  * rtr-a.example (192.0.2.1)  3.284 ms  1.683 ms
 2  rtr-b.example (192.0.2.5)  0.610 ms *  0.390 ms
 3  rtr-c.example (192.0.2.9)  0.627 ms  0.565 ms *
 4  * * *
`,
		hops: []string{
			"1: rtr-a.example 192.0.2.1 /0 192.0.2.1/3.284 /1.683",
			"2: rtr-b.example 192.0.2.5 192.0.2.5/0.61 /0 /0.39",
			"3: rtr-c.example 192.0.2.9 192.0.2.9/0.627 /0.565",
			"4: - - /0",
		},
	},
	{
		name: "address only after lost probes",
		out: ` 1  * 192.0.2.1  3.284 ms  1.683 ms
 2  * * 192.0.2.5  0.390 ms
 3  * 2001:db8::9  0.627 ms  *
`,
		hops: []string{
			"1:  192.0.2.1 /0 192.0.2.1/3.284 /1.683",
			"2:  192.0.2.5 /0 /0 192.0.2.5/0.39",
			"3:  2001:db8::9 /0 2001:db8::9/0.627",
		},
	},
	{
		name: "ipv6",
		out: `traceroute to 2001:db8::29 (2001:db8::29), 30 hops max, 80 byte packets
 1  2001:db8::1 (2001:db8::1)  1.294 ms  0.586 ms  0.414 ms
 2  2001:db8::29 (2001:db8::29)  0.616 ms  0.645 ms  0.567 ms
`,
		target: "2001:db8::29",
		hops: []string{
			"1: 2001:db8::1 2001:db8::1 2001:db8::1/1.294 /0.586 /0.414",
			"2: 2001:db8::29 2001:db8::29 2001:db8::29/0.616 /0.645 /0.567",
		},
	},
	{
		name: "traceroute6 with source",
		out: `traceroute6 to 2001:db8::29 (2001:db8::29) from 2001:db8::2, 64 hops max, 12 byte packets
 1  2001:db8::1 (2001:db8::1)  1.294 ms  0.586 ms  0.414 ms
`,
		target: "2001:db8::29",
		source: "2001:db8::2",
		hops:   []string{"1: 2001:db8::1 2001:db8::1 2001:db8::1/1.294 /0.586 /0.414"},
	},
	{
		name: "annotations",
		out: `traceroute to 192.0.2.9 (192.0.2.9) from 192.0.2.2, 30 hops max, 40 byte packets
 1  rtr-a.example (192.0.2.1)  0.571 ms !N  0.547 ms !N  0.532 ms !N
 2  192.0.2.5  1.1 ms !H *  0.9 ms !H
 3  * rtr-c.example (192.0.2.9)  2.1 ms !X  2.2 ms !X
`,
		target: "192.0.2.9",
		source: "192.0.2.2",
		hops: []string{
			"1: rtr-a.example 192.0.2.1 192.0.2.1/0.571 /0.547 /0.532",
			"2:  192.0.2.5 192.0.2.5/1.1 /0 /0.9",
			"3: rtr-c.example 192.0.2.9 /0 192.0.2.9/2.1 /2.2",
		},
	},
	{
		name: "another router answers a later probe",
		out: ` 1  rtr-a.example (192.0.2.1)  0.610 ms  rtr-b.example (192.0.2.5)  0.7 ms  0.390 ms
 2  192.0.2.9  1.1 ms  *  192.0.2.13  0.9 ms !H
 3  * rtr-c.example (192.0.2.17)  2.1 ms  192.0.2.21 (192.0.2.21)  2.2 ms
`,
		hops: []string{
			"1: rtr-a.example 192.0.2.1 192.0.2.1/0.61 192.0.2.5/0.7 /0.39",
			"2:  192.0.2.9 192.0.2.9/1.1 /0 192.0.2.13/0.9",
			"3: rtr-c.example 192.0.2.17 /0 192.0.2.17/2.1 192.0.2.21/2.2",
		},
	},
	{
		name: "inline MPLS labels",
		out: `traceroute to 192.0.2.50 (192.0.2.50), 255 hops max, 60 byte packets
 1  192.0.2.60 (192.0.2.60)  13.565 ms  11.696 ms  11.448 ms
 2  192.0.2.61 (192.0.2.61) <MPLS:L=17,E=0,S=0,T=1/L=16,E=0,S=1,T=1>  34.034 ms  31.538 ms  27.697 ms
 3  * 192.0.2.62 <MPLS:L=299776,E=0,S=1,T=2>  23.174 ms  192.0.2.66 (192.0.2.66) <MPLS:L=16,E=0,S=1,T=1>  21.009 ms
`,
		target: "192.0.2.50",
		hops: []string{
			"1: 192.0.2.60 192.0.2.60 192.0.2.60/13.565 /11.696 /11.448",
			"2: 192.0.2.61 192.0.2.61 192.0.2.61/34.034 /31.538 /27.697",
			"3:  192.0.2.62 /0 192.0.2.62/23.174 192.0.2.66/21.009",
		},
	},
	{
		// Forms from the Junos documentation sample of traceroute as-number-lookup.
		name: "AS number lookup",
		out: `traceroute to 192.0.2.70 (192.0.2.70), 30 hops max, 40 byte packets
 1  192.0.2.1 (192.0.2.1)  0.779 ms  0.728 ms  0.562 ms
 2  192.0.2.6 (192.0.2.6) [AS  64500]  0.657 ms  0.611 ms  0.617 ms
 3  192.0.2.70 (192.0.2.70) [AS  64501, 64502, 64503]  0.880 ms  0.808 ms  0.774 ms
 4  2001:db8::10 (2001:db8::10) [AS 64504] 0.657 ms  *  2001:db8::11 [AS 64505]  17.319 ms
`,
		target: "192.0.2.70",
		hops: []string{
			"1: 192.0.2.1 192.0.2.1 192.0.2.1/0.779 /0.728 /0.562",
			"2: 192.0.2.6 192.0.2.6 192.0.2.6/0.657 /0.611 /0.617",
			"3: 192.0.2.70 192.0.2.70 192.0.2.70/0.88 /0.808 /0.774",
			"4: 2001:db8::10 2001:db8::10 2001:db8::10/0.657 /0 2001:db8::11/17.319",
		},
	},
	{
		// Form from the Junos documentation sample of an IPv6 traceroute in an OSPF multiarea adjacency.
		name: "space before the closing parenthesis",
		out: `traceroute6 to 2001:db8:9009::6 (2001:db8:9009::6 ) from 2001:db8:9009:1::1 , 64 hops max, 12 byte packets
 1  2001:db8:9009:1::2 (2001:db8:9009:1::2 )  1.361 ms  1.166 ms  1.117 ms
 2  * 2001:db8:9009::6 (2001:db8:9009::6 ) [AS 64500]  1.578 ms  rtr-b.example (2001:db8:9009::7 )  1.484 ms
`,
		target: "2001:db8:9009::6",
		source: "2001:db8:9009:1::1",
		hops: []string{
			"1: 2001:db8:9009:1::2 2001:db8:9009:1::2 2001:db8:9009:1::2/1.361 /1.166 /1.117",
			"2: 2001:db8:9009::6 2001:db8:9009::6 /0 2001:db8:9009::6/1.578 2001:db8:9009::7/1.484",
		},
	},
}

// TestTextFSMParserJuniperTracerouteUnknownHopLine verifies that a hop line in an unknown shape fails the parse
// and does not give a hop with only the probes before the unknown text.
func TestTextFSMParserJuniperTracerouteUnknownHopLine(t *testing.T) {
	for name, line := range map[string]string{
		"text after the probes":                   " 2  192.0.2.5  1.1 ms  0.9 ms  1.0 ms  extra\n",
		"fourth probe":                            " 2  192.0.2.5  1.1 ms  0.9 ms  1.0 ms  1.2 ms\n",
		"rtt without unit":                        " 2  192.0.2.5  1.1 ms  0.9\n",
		"first probe has no address":              " 2  0.9 ms  1.0 ms  1.1 ms\n",
		"no address after a lost probe":           " 2  *  0.9 ms\n",
		"no address after two lost probes":        " 2  *  *  0.9 ms\n",
		"annotated reply without address":         " 2  *  0.9 ms !N\n",
		"later address does not excuse the first": " 2  *  0.9 ms  192.0.2.5  1.1 ms\n",
	} {
		t.Run(name, func(t *testing.T) {
			out := " 1  192.0.2.1  0.5 ms  0.4 ms  0.3 ms\n" + line
			r := TextFSMParser{}.Parse(OpTraceroute, []byte(out), Config{Template: "juniper_junos_traceroute"})
			if r.Status != pb.ParseStatus_PARSE_STATUS_PARSE_FAILED {
				t.Errorf("Status = %v, want PARSE_FAILED (payload %v)", r.Status, r.Payload)
			}
		})
	}
}

func TestTextFSMParserJuniperTracerouteLostProbes(t *testing.T) {
	for _, tc := range juniperTracerouteLostProbeSamples {
		t.Run(tc.name, func(t *testing.T) {
			r := TextFSMParser{}.Parse(OpTraceroute, []byte(tc.out), Config{Template: "juniper_junos_traceroute"})
			if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
				t.Fatalf("Status = %v, want OK", r.Status)
			}
			tp := r.Payload.(*pb.TracerouteParsed)
			if tp.Target != tc.target || tp.Source != tc.source {
				t.Errorf("target %q source %q, want %q %q", tp.Target, tp.Source, tc.target, tc.source)
			}
			// Each hop: TTL, host and address of the first probe that answered, then ip/rtt per probe.
			var got []string
			for _, h := range tp.Hops {
				host, ip := "-", "-"
				var probes []string
				for _, p := range h.Probes {
					if ip == "-" && p.Ip != "" {
						host, ip = p.Hostname, p.Ip
					}
					probes = append(probes, fmt.Sprintf("%s/%g", p.Ip, p.RttMs))
				}
				got = append(got, fmt.Sprintf("%d: %s %s %s", h.Ttl, host, ip, strings.Join(probes, " ")))
			}
			if !slices.Equal(got, tc.hops) {
				t.Errorf("hops:\n got %q\nwant %q", got, tc.hops)
			}
		})
	}
}

// TestTextFSMParserJuniperTracerouteASN verifies that a probe gets the AS of its annotation, and an AS list gives ASN 0.
func TestTextFSMParserJuniperTracerouteASN(t *testing.T) {
	const out = `traceroute to 192.0.2.70 (192.0.2.70), 30 hops max, 40 byte packets
 1  192.0.2.1 (192.0.2.1)  0.779 ms  0.728 ms  0.562 ms
 2  192.0.2.6 (192.0.2.6) [AS  64500]  0.657 ms  0.611 ms  0.617 ms
 3  192.0.2.70 (192.0.2.70) [AS  64501, 64502, 64503]  0.880 ms  0.808 ms  0.774 ms
 4  2001:db8::10 (2001:db8::10) [AS 64504] 0.657 ms  *  2001:db8::11 [AS 64505]  17.319 ms
 5  * 2001:db8::12 (2001:db8::12 ) [AS 64506]  1.578 ms  rtr-b.example (2001:db8::13 )  1.484 ms
 6  192.0.2.7 (192.0.2.7) <MPLS:L=16,E=0,S=1,T=1> [AS 64507]  1.1 ms  192.0.2.8 [AS 64508] <MPLS:L=17,E=0,S=1,T=1>  1.2 ms  192.0.2.9 [AS 64509, 64510]  1.3 ms
`
	r := TextFSMParser{}.Parse(OpTraceroute, []byte(out), Config{Template: "juniper_junos_traceroute"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	var got [][]uint32
	for _, h := range r.Payload.(*pb.TracerouteParsed).Hops {
		var asns []uint32
		for _, p := range h.Probes {
			asns = append(asns, p.Asn)
		}
		got = append(got, asns)
	}
	want := [][]uint32{{0, 0, 0}, {64500, 0, 0}, {0, 0, 0}, {64504, 0, 64505}, {0, 64506, 0}, {64507, 64508, 0}}
	if !slices.EqualFunc(got, want, slices.Equal[[]uint32]) {
		t.Errorf("probe ASNs:\n got %v\nwant %v", got, want)
	}
}

func TestTextFSMParserJuniperTraceroute(t *testing.T) {
	r := TextFSMParser{}.Parse(OpTraceroute, []byte(juniperTracerouteSample),
		Config{Template: "juniper_junos_traceroute"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	tp, ok := r.Payload.(*pb.TracerouteParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if tp.Target != "1.1.1.1" {
		t.Errorf("Target = %q, want 1.1.1.1", tp.Target)
	}
	if got := len(tp.Hops); got != 4 {
		t.Fatalf("len(Hops) = %d, want 4", got)
	}
	if got := len(tp.Hops[0].Probes); got != 3 {
		t.Errorf("hop1: probes = %d, want 3", got)
	}
	if tp.Hops[0].Probes[0].Hostname != "gw.example.com" ||
		tp.Hops[0].Probes[0].Ip != "10.0.0.254" {
		t.Errorf("hop1 probe0: %+v", tp.Hops[0].Probes[0])
	}
	// Hop 3 — pure star, single synthetic empty probe.
	if got := len(tp.Hops[2].Probes); got != 1 {
		t.Errorf("hop3: probes = %d, want 1", got)
	}
	if tp.Hops[2].Probes[0].Ip != "" {
		t.Errorf("hop3 probe0 should be empty: %+v", tp.Hops[2].Probes[0])
	}
	// Hop 4 — destination with resolved hostname.
	if tp.Hops[3].Probes[0].Hostname != "one.one.one.one" {
		t.Errorf("hop4 probe0: %+v", tp.Hops[3].Probes[0])
	}
}

func TestTextFSMParserAristaEOSTraceroute(t *testing.T) {
	const out = `traceroute to 20.112.250.133 (20.112.250.133) from 192.0.2.1, 30 hops max, 60 byte packets
 7  195.128.254.12 (195.128.254.12)  1.445 ms  1.434 ms  1.443 ms
 8  * * *
 9  51.10.41.29 (51.10.41.29)  5.231 ms 51.10.40.235 (51.10.40.235)  5.471 ms  4.760 ms
10  104.44.23.31 (104.44.23.31) <MPLS:L=24399,E=1,S=0,T=1/L=19237,E=1,S=1,T=1>  5.489 ms 104.44.23.15 (104.44.23.15) <MPLS:L=24196,E=1,S=0,T=1/L=23868,E=1,S=1,T=1>  5.617 ms 104.44.23.31 (104.44.23.31) <MPLS:L=24399,E=1,S=0,T=1/L=19237,E=1,S=1,T=1>  5.573 ms
11  13.106.164.77 (13.106.164.77) <MPLS:L=79413,E=1,S=0,T=1/L=23864,E=1,S=1,T=1>  845.968 ms * 13.106.164.77 (13.106.164.77) <MPLS:L=79413,E=1,S=0,T=1/L=23870,E=1,S=1,T=1>  878.090 ms
12  * 51.10.36.60 (51.10.36.60)  4.657 ms 51.10.36.42 (51.10.36.42)  4.633 ms
13  * 51.10.13.2 (51.10.13.2)  6.386 ms *
14  2001:db8::1 (2001:db8::1)  1.200 ms  1.300 ms  1.400 ms
`
	r := TextFSMParser{}.Parse(OpTraceroute, []byte(out), Config{Template: "arista_eos_traceroute"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	tp := r.Payload.(*pb.TracerouteParsed)
	if tp.Target != "20.112.250.133" || tp.Source != "192.0.2.1" {
		t.Errorf("target=%q source=%q, want 20.112.250.133 / 192.0.2.1", tp.Target, tp.Source)
	}
	var got []string
	for _, h := range tp.Hops {
		var probes []string
		for _, p := range h.Probes {
			probes = append(probes, fmt.Sprintf("%s/%g", p.Ip, p.RttMs))
		}
		got = append(got, fmt.Sprintf("%d:%s", h.Ttl, strings.Join(probes, ",")))
	}
	want := []string{
		"7:195.128.254.12/1.445,/1.434,/1.443",
		"8:/0",
		"9:51.10.41.29/5.231,51.10.40.235/5.471,/4.76",
		"10:104.44.23.31/5.489,104.44.23.15/5.617,104.44.23.31/5.573",
		"11:13.106.164.77/845.968,/0,13.106.164.77/878.09",
		"12:/0,51.10.36.60/4.657,51.10.36.42/4.633",
		"13:/0,51.10.13.2/6.386",
		"14:2001:db8::1/1.2,/1.3,/1.4",
	}
	if !slices.Equal(got, want) {
		t.Errorf("hops:\n got %v\nwant %v", got, want)
	}
	// Verify MPLS stack extraction on hop 10 (index 3) and hop 11 (index 4).
	hop10p0 := tp.Hops[3].Probes[0].MplsLabels
	if len(hop10p0) != 2 || hop10p0[0].Label != 24399 || hop10p0[0].Exp != 1 || hop10p0[0].BottomOfStack || hop10p0[0].Ttl != 1 ||
		hop10p0[1].Label != 19237 || !hop10p0[1].BottomOfStack {
		t.Errorf("hop 10 probe 0 MplsLabels = %+v", hop10p0)
	}
	hop10p1 := tp.Hops[3].Probes[1].MplsLabels
	if len(hop10p1) != 2 || hop10p1[0].Label != 24196 || hop10p1[1].Label != 23868 {
		t.Errorf("hop 10 probe 1 MplsLabels = %+v", hop10p1)
	}
	hop11p2 := tp.Hops[4].Probes[2].MplsLabels
	if len(hop11p2) != 2 || hop11p2[0].Label != 79413 || hop11p2[1].Label != 23870 {
		t.Errorf("hop 11 probe 2 MplsLabels = %+v", hop11p2)
	}
}

const nokiaPingSample = `PING 1.1.1.1 56 data bytes
64 bytes from 1.1.1.1: icmp_seq=1 ttl=58 time=2.04ms.
64 bytes from 1.1.1.1: icmp_seq=2 ttl=58 time=2.10ms.
64 bytes from 1.1.1.1: icmp_seq=3 ttl=58 time=2.06ms.
64 bytes from 1.1.1.1: icmp_seq=4 ttl=58 time=2.05ms.
64 bytes from 1.1.1.1: icmp_seq=5 ttl=58 time=2.07ms.

---- 1.1.1.1 PING Statistics ----
5 packets transmitted, 5 packets received, 0.00% packet loss
round-trip min = 1.987ms, avg = 2.123ms, max = 2.456ms, stddev = 0.156ms
`

func TestTextFSMParserNokiaPing(t *testing.T) {
	r := TextFSMParser{}.Parse(OpPing, []byte(nokiaPingSample),
		Config{Template: "nokia_sros_ping"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	stats, ok := r.Payload.(*pb.PingStats)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if stats.Target != "1.1.1.1" {
		t.Errorf("Target = %q, want 1.1.1.1", stats.Target)
	}
	if stats.PacketsSent != 5 || stats.PacketsReceived != 5 {
		t.Errorf("packets sent=%d recv=%d", stats.PacketsSent, stats.PacketsReceived)
	}
	if stats.RttMinMs < 1.98 || stats.RttMinMs > 1.99 {
		t.Errorf("RttMinMs = %f, want ~1.987", stats.RttMinMs)
	}
	if stats.RttMdevMs < 0.15 || stats.RttMdevMs > 0.16 {
		t.Errorf("RttMdevMs = %f, want ~0.156", stats.RttMdevMs)
	}
}

// TestTextFSMParserNokiaPingIPv6 verifies Nokia SR OS IPv6 ping reply streaming without trailing responder colons and summary stats.
func TestTextFSMParserNokiaPingIPv6(t *testing.T) {
	const out = `PING 2606:4700:4700::1111 56 data bytes
64 bytes from 2606:4700:4700::1111 icmp_seq=1 hlim=58 time=2.04ms.
64 bytes from 2606:4700:4700::1111 icmp_seq=2 hlim=58 time=2.10ms.

---- 2606:4700:4700::1111 PING Statistics ----
2 packets transmitted, 2 packets received, 0.00% packet loss
round-trip min = 2.040ms, avg = 2.070ms, max = 2.100ms, stddev = 0.030ms
`
	st := TextFSMParser{}.NewStream(OpPing, Config{Template: "nokia_sros_ping"})
	defer st.Close()
	var live []*pb.PingStats
	emit := func(ev StreamEvent) error {
		if ev.Ping != nil {
			live = append(live, ev.Ping)
		}
		return nil
	}
	for _, line := range strings.SplitAfter(out, "\n") {
		if line == "" {
			continue
		}
		if err := st.Feed([]byte(line), emit); err != nil {
			t.Fatal(err)
		}
	}
	res, err := st.Finish(emit)
	if err != nil || res.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Finish = %+v, err=%v", res, err)
	}
	if len(live) != 2 {
		t.Fatalf("live count = %d, want 2", len(live))
	}
	final := res.Payload.(*pb.PingStats)
	if final.Target != "2606:4700:4700::1111" || final.PacketsSent != 2 || final.PacketsReceived != 2 ||
		final.RttMinMs != float32(2.040) || final.RttAvgMs != float32(2.070) ||
		final.RttMaxMs != float32(2.100) || final.RttMdevMs != float32(0.030) {
		t.Errorf("final stats = %+v", final)
	}
}

const nokiaTracerouteSample = `traceroute to 1.1.1.1, 30 hops max, 40 byte packets
 1  10.0.0.254 (10.0.0.254)  0.234 ms  0.222 ms  0.211 ms
 2  one.one.one.one (1.1.1.1)  8 ms  8 ms  8 ms
 3  * * *
`

// nokiaTracerouteMDSamples are in the MD-CLI format: a source address, a lost probe as "0.0.0.0  *" and an IPv6 hop.
var nokiaTracerouteMDSamples = []struct {
	name, out, target, source string
	hops                      []string // "ttl: hostname=ip/rtt ..."; a probe without a hostname has no "hostname="
}{
	{
		name: "ipv4",
		out: `traceroute to 203.0.113.9 from 192.0.2.7, 30 hops max, 40 byte packets
  1  192.0.2.1 (192.0.2.1)    0.538 ms  0.682 ms  0.514 ms 
  2  0.0.0.0  *  
  2  198.51.100.1 (198.51.100.1)    0.552 ms  0.453 ms
  3  0.0.0.0  * * *  
`,
		target: "203.0.113.9",
		source: "192.0.2.7",
		hops: []string{
			"1: 192.0.2.1=192.0.2.1/0.538 /0.682 /0.514",
			"2: /0 198.51.100.1=198.51.100.1/0.552 /0.453",
			"3: /0",
		},
	},
	{
		name: "ipv6",
		out: `traceroute to 2001:db8::9 from 2001:db8::7, 30 hops max, 60 byte packets
  1  2001:db8::1 (2001:db8::1)    0.546 ms  0.519 ms  0.668 ms 
  2  2001:db8::9 (2001:db8::9)    0.612 ms  0.526 ms  0.499 ms
`,
		target: "2001:db8::9",
		source: "2001:db8::7",
		hops: []string{
			"1: 2001:db8::1=2001:db8::1/0.546 /0.519 /0.668",
			"2: 2001:db8::9=2001:db8::9/0.612 /0.526 /0.499",
		},
	},
	{
		name: "annotations",
		out: `traceroute to 203.0.113.123 from 192.0.2.7, 30 hops max, 40 byte packets
  1  0.0.0.0  * * *  
  2  0.0.0.0  * *  
  2  192.0.2.1 (192.0.2.1)    863 ms !H
  3  198.51.100.1 (198.51.100.1)    0.571 ms !N  0.547 ms !N  0.532 ms !N
`,
		target: "203.0.113.123",
		source: "192.0.2.7",
		hops: []string{
			"1: /0",
			"2: /0 192.0.2.1=192.0.2.1/863",
			"3: 198.51.100.1=198.51.100.1/0.571 /0.547 /0.532",
		},
	},
}

func TestTextFSMParserNokiaTracerouteMD(t *testing.T) {
	for _, tc := range nokiaTracerouteMDSamples {
		t.Run(tc.name, func(t *testing.T) {
			r := TextFSMParser{}.Parse(OpTraceroute, []byte(tc.out), Config{Template: "nokia_sros_traceroute"})
			if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
				t.Fatalf("Status = %v, want OK", r.Status)
			}
			tp := r.Payload.(*pb.TracerouteParsed)
			if tp.Target != tc.target || tp.Source != tc.source {
				t.Errorf("target %q source %q, want %q %q", tp.Target, tp.Source, tc.target, tc.source)
			}
			var got []string
			for _, h := range tp.Hops {
				var probes []string
				for _, p := range h.Probes {
					probe := fmt.Sprintf("%s/%g", p.Ip, p.RttMs)
					if p.Hostname != "" {
						probe = p.Hostname + "=" + probe
					}
					probes = append(probes, probe)
				}
				got = append(got, fmt.Sprintf("%d: %s", h.Ttl, strings.Join(probes, " ")))
			}
			if !slices.Equal(got, tc.hops) {
				t.Errorf("hops:\n got %q\nwant %q", got, tc.hops)
			}
		})
	}
}

func TestTextFSMParserNokiaTraceroute(t *testing.T) {
	r := TextFSMParser{}.Parse(OpTraceroute, []byte(nokiaTracerouteSample),
		Config{Template: "nokia_sros_traceroute"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	tp, ok := r.Payload.(*pb.TracerouteParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if tp.Target != "1.1.1.1" {
		t.Errorf("Target = %q, want 1.1.1.1", tp.Target)
	}
	if got := len(tp.Hops); got != 3 {
		t.Fatalf("len(Hops) = %d, want 3", got)
	}
	if got := len(tp.Hops[0].Probes); got != 3 {
		t.Errorf("hop1: probes = %d, want 3", got)
	}
	if tp.Hops[1].Probes[0].Hostname != "one.one.one.one" {
		t.Errorf("hop2 probe0 hostname: %+v", tp.Hops[1].Probes[0])
	}
	if got := len(tp.Hops[2].Probes); got != 1 {
		t.Errorf("hop3 (star): probes = %d, want 1", got)
	}
}

// RouterOS prints millisecond+microsecond durations and wraps the summary
// line at column 80, so max-rtt lands on a continuation line.
const mikrotikPingSample = "  SEQ HOST                                     SIZE TTL TIME       STATUS\n" +
	"    0 1.1.1.1                                    56  58 1ms204us  echo reply\n" +
	"    1 1.1.1.1                                    56  58 1ms882us  echo reply\n" +
	"    2 1.1.1.1                                    56  58 2ms104us  echo reply\n" +
	"    3 1.1.1.1                                    56  58 3ms560us  echo reply\n" +
	"    4 1.1.1.1                                    56  58 4ms200us  echo reply\n" +
	"    sent=5 received=5 packet-loss=0% min-rtt=1ms204us avg-rtt=2ms100us\n" +
	"      max-rtt=4ms200us \n"

// TestTextFSMParserMikroTikPing verifies the RouterOS ping template
// projects the wrapped summary line into PingStats.
func TestTextFSMParserMikroTikPing(t *testing.T) {
	r := TextFSMParser{}.Parse(OpPing, []byte(mikrotikPingSample),
		Config{Template: "mikrotik_routeros_ping"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	stats, ok := r.Payload.(*pb.PingStats)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if stats.PacketsSent != 5 || stats.PacketsReceived != 5 {
		t.Errorf("packets sent=%d recv=%d", stats.PacketsSent, stats.PacketsReceived)
	}
	if stats.LossPct != 0 {
		t.Errorf("LossPct = %f, want 0", stats.LossPct)
	}
	if stats.RttMinMs != 1.204 || stats.RttAvgMs != 2.1 || stats.RttMaxMs != 4.2 {
		t.Errorf("rtt: min=%f avg=%f max=%f",
			stats.RttMinMs, stats.RttAvgMs, stats.RttMaxMs)
	}
}

const mikrotikTracerouteSample = `target=1.1.1.1
ttl=1;address=10.0.0.254;rtt=0.2
ttl=2;address=192.0.2.1;rtt=1.1
ttl=3;address=;rtt=
ttl=4;address=1.1.1.1;rtt=8.0
`

// TestTextFSMParserMikroTikTraceroute verifies the RouterOS traceroute
// template emits one probe per hop and keeps timed-out hops (empty IP).
func TestTextFSMParserMikroTikTraceroute(t *testing.T) {
	r := TextFSMParser{}.Parse(OpTraceroute, []byte(mikrotikTracerouteSample),
		Config{Template: "mikrotik_routeros_traceroute"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	tp, ok := r.Payload.(*pb.TracerouteParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	// Hop 3 timed out: the row is kept with an empty IP and no RTT.
	if got := len(tp.Hops); got != 4 {
		t.Fatalf("len(Hops) = %d, want 4", got)
	}
	// Each hop has one probe (RouterOS single-AVG convention).
	if got := len(tp.Hops[0].Probes); got != 1 {
		t.Errorf("hop1: probes = %d, want 1", got)
	}
	if tp.Hops[0].Probes[0].Ip != "10.0.0.254" {
		t.Errorf("hop1 probe0 ip: %+v", tp.Hops[0].Probes[0])
	}
	if tp.Hops[1].Probes[0].Ip != "192.0.2.1" {
		t.Errorf("hop2 probe0 ip: %+v", tp.Hops[1].Probes[0])
	}
	if tp.Hops[2].Ttl != 3 || tp.Hops[2].Probes[0].Ip != "" || tp.Hops[2].Probes[0].RttMs != 0 {
		t.Errorf("hop3 (timeout): %+v", tp.Hops[2])
	}
	// Hop 4 — destination probe carries the destination IP.
	if tp.Hops[3].Ttl != 4 {
		t.Errorf("hop4 ttl = %d, want 4", tp.Hops[3].Ttl)
	}
	if tp.Hops[3].Probes[0].Ip != "1.1.1.1" {
		t.Errorf("hop4 probe0 ip: %+v", tp.Hops[3].Probes[0])
	}
}

const aristaBGPPathsSample = `BGP routing table entry for 1.1.1.0/24
 Paths: (2 available, best #1)
 Advertised to peers:
  65001 65002
    fe80::1 from fe80::1 (10.0.0.2)
      Origin IGP, metric 0, localpref 100, weight 0, valid, external, best
      Community: 65000:100 65000:200
      Large Community: 214503:8:3607
      Last update: 1d02h ago
`

func TestTextFSMParserAristaBGPPaths(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPRoute, []byte(aristaBGPPathsSample),
		Config{Template: "arista_eos_show_bgp_paths"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(paths.Paths); got != 1 {
		t.Fatalf("len(Paths) = %d, want 1", got)
	}
	p := paths.Paths[0]
	if p.Prefix != "1.1.1.0/24" {
		t.Errorf("Prefix = %q", p.Prefix)
	}
	if got, want := p.AsPath, []uint32{65001, 65002}; !equalU32(got, want) {
		t.Errorf("AsPath = %v, want %v", got, want)
	}
	if p.Origin != "igp" {
		t.Errorf("Origin = %q, want igp", p.Origin)
	}
	if p.Med != 0 || p.LocalPref != 100 {
		t.Errorf("Med=%d LocalPref=%d, want 0/100", p.Med, p.LocalPref)
	}
	if !p.Best {
		t.Errorf("Best=false, want true")
	}
	if got, want := p.Communities, []string{"65000:100", "65000:200"}; !equalStr(got, want) {
		t.Errorf("Communities = %v, want %v", got, want)
	}
	if got, want := p.LargeCommunities, []string{"214503:8:3607"}; !equalStr(got, want) {
		t.Errorf("LargeCommunities = %v, want %v", got, want)
	}
	if p.AgeSeconds == 0 {
		t.Errorf("AgeSeconds = 0, want non-zero (1d02h ≈ 93600s)")
	}
}

const aristaBGPPathsModernSample = `BGP routing table entry for 43.157.192.0/18
 Paths: 1 available
  3399 5511 7713 132203
    195.128.254.232 from 195.128.254.232 (195.128.255.252)
      Origin IGP, metric 0, localpref 100, IGP metric 0, weight 0, tag 0
      Received 2d19h ago, valid, external, best
      Community: 1:2 62:2 852:62
      Extended Community: Link-Bandwidth-AS:3399:12.5 Bps
      Large Community: 214503:1:2 214503:2:2
      Rx SAFI: Unicast
`

func TestTextFSMParserAristaBGPPathsModern(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPRoute, []byte(aristaBGPPathsModernSample),
		Config{Template: "arista_eos_show_bgp_paths"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(paths.Paths); got != 1 {
		t.Fatalf("len(Paths) = %d, want 1", got)
	}
	p := paths.Paths[0]
	if p.Prefix != "43.157.192.0/18" {
		t.Errorf("Prefix = %q", p.Prefix)
	}
	if got, want := p.AsPath, []uint32{3399, 5511, 7713, 132203}; !equalU32(got, want) {
		t.Errorf("AsPath = %v, want %v", got, want)
	}
	if p.Origin != "igp" {
		t.Errorf("Origin = %q, want igp", p.Origin)
	}
	if p.Med != 0 || p.LocalPref != 100 {
		t.Errorf("Med=%d LocalPref=%d, want 0/100", p.Med, p.LocalPref)
	}
	if !p.Best {
		t.Errorf("Best=false, want true (captured from `Received … ago, …, best`)")
	}
	if got, want := p.Communities, []string{"1:2", "62:2", "852:62"}; !equalStr(got, want) {
		t.Errorf("Communities = %v, want %v", got, want)
	}
	if got, want := p.LargeCommunities, []string{"214503:1:2", "214503:2:2"}; !equalStr(got, want) {
		t.Errorf("LargeCommunities = %v, want %v", got, want)
	}
	if p.AgeSeconds == 0 {
		t.Errorf("AgeSeconds = 0, want non-zero (2d19h ≈ 240000s)")
	}
}

const aristaBGPPathsAggregatedSample = `BGP routing table information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503
BGP routing table entry for 1.1.1.0/24
 Paths: 2 available
  13335 (aggregated by 13335 10.34.48.128)
    185.1.215.60 from 185.1.215.60 (172.68.180.34)
      Origin IGP, metric 0, localpref 200, IGP metric 0, weight 0, tag 0
      Received 22d08h ago, valid, external, best
      Community: 13335:10128
      Extended Community: Link-Bandwidth-AS:13335:50.0 Bps
      Large Community: 214503:1:3 214503:2:2 214503:3:14 214503:5:13335 214503:7:2 214503:8:3607
      Rx SAFI: Unicast
  3399 13335 (aggregated by 13335 10.34.48.128)
    195.128.254.232 from 195.128.254.232 (195.128.255.252)
      Origin IGP, metric 0, localpref 100, IGP metric 0, weight 0, tag 0
      Received 3d20h ago, valid, external
      Community: 3399:200 3399:201 3399:500 3399:600 3399:702 3399:2027 13335:10128
      Extended Community: Link-Bandwidth-AS:3399:12.5 Bps
      Large Community: 214503:1:2 214503:2:2 214503:3:14 214503:5:3399 214503:7:2
      Rx SAFI: Unicast
`

func TestTextFSMParserAristaBGPPathsAggregated(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPRoute, []byte(aristaBGPPathsAggregatedSample),
		Config{Template: "arista_eos_show_bgp_paths"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T, want *pb.BGPPaths", r.Payload)
	}
	if got := len(paths.Paths); got != 2 {
		t.Fatalf("len(Paths) = %d, want 2", got)
	}
	// ---- Path 0: best, single-ASN AS-path from the aggregator ----
	p0 := paths.Paths[0]
	if p0.Prefix != "1.1.1.0/24" {
		t.Errorf("path0 Prefix = %q, want 1.1.1.0/24", p0.Prefix)
	}
	// THE REGRESSION ASSERTION — AS-path must not be empty even
	// though the bare-ASN line carried an `(aggregated by …)`
	// trailing annotation.
	if got, want := p0.AsPath, []uint32{13335}; !equalU32(got, want) {
		t.Errorf("path0 AsPath = %v, want %v", got, want)
	}
	if p0.Origin != "igp" {
		t.Errorf("path0 Origin = %q, want igp", p0.Origin)
	}
	if p0.LocalPref != 200 {
		t.Errorf("path0 LocalPref = %d, want 200", p0.LocalPref)
	}
	if !p0.Best {
		t.Errorf("path0 Best = false, want true (`Received … ago, …, best`)")
	}
	if p0.Nexthop != "185.1.215.60" {
		t.Errorf("path0 Nexthop = %q, want 185.1.215.60", p0.Nexthop)
	}
	if got, want := p0.Communities, []string{"13335:10128"}; !equalStr(got, want) {
		t.Errorf("path0 Communities = %v, want %v", got, want)
	}
	if got, want := p0.LargeCommunities, []string{
		"214503:1:3", "214503:2:2", "214503:3:14",
		"214503:5:13335", "214503:7:2", "214503:8:3607",
	}; !equalStr(got, want) {
		t.Errorf("path0 LargeCommunities = %v, want %v", got, want)
	}
	if p0.AgeSeconds == 0 {
		t.Errorf("path0 AgeSeconds = 0, want non-zero (22d08h ≈ 1929600s)")
	}
	// ---- Path 1: non-best, two-ASN AS-path through transit ----
	p1 := paths.Paths[1]
	if p1.Prefix != "1.1.1.0/24" {
		t.Errorf("path1 Prefix = %q, want 1.1.1.0/24 (Filldown)", p1.Prefix)
	}
	// Second regression assertion — multi-ASN AS-path also survives
	// the aggregator-annotation suffix.
	if got, want := p1.AsPath, []uint32{3399, 13335}; !equalU32(got, want) {
		t.Errorf("path1 AsPath = %v, want %v", got, want)
	}
	if p1.LocalPref != 100 {
		t.Errorf("path1 LocalPref = %d, want 100", p1.LocalPref)
	}
	if p1.Best {
		t.Errorf("path1 Best = true, want false (Received line lacked `best`)")
	}
	if p1.Nexthop != "195.128.254.232" {
		t.Errorf("path1 Nexthop = %q, want 195.128.254.232", p1.Nexthop)
	}
	if got, want := p1.Communities, []string{
		"3399:200", "3399:201", "3399:500", "3399:600",
		"3399:702", "3399:2027", "13335:10128",
	}; !equalStr(got, want) {
		t.Errorf("path1 Communities = %v, want %v", got, want)
	}
}

const aristaBGPPathsIPv6AdvertisedSample = `BGP routing table information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503
Update wait-install is disabled
BGP routing table entry for 2a0a:3507:1::/48
 Paths: 1 available
  214503 214503 214503
    2a07:5cc0:3399:4a::1 from fd00:100:64::1 (185.243.23.254)
      Origin IGP, metric 1, localpref -, IGP metric -, weight -, tag 0
      Received 00:25:28 ago, valid, internal, best, AS Origin valid
      Rx SAFI: Unicast
BGP routing table entry for 2a0d:bbc0:1::/48
 Paths: 1 available
  214503 214503 214503
    2a07:5cc0:3399:4a::1 from fd00:100:64::1 (185.243.23.254)
      Origin IGP, metric 1, localpref -, IGP metric -, weight -, tag 0
      Received 00:25:28 ago, valid, internal, best, AS Origin valid
      Rx SAFI: Unicast
BGP routing table entry for 2a0d:bbc1::/48
 Paths: 1 available
  214503 214503 214503
    2a07:5cc0:3399:4a::1 from fd00:100:64::1 (185.243.23.254)
      Origin IGP, metric 1, localpref -, IGP metric -, weight -, tag 0
      Received 00:25:28 ago, valid, internal, best, AS Origin valid
      Rx SAFI: Unicast
BGP routing table entry for 2a0d:bbc7::/48
 Paths: 1 available
  214503 214503 214503
    2a07:5cc0:3399:4a::1 from fd00:100:64::1 (185.243.23.254)
      Origin IGP, metric 1, localpref -, IGP metric -, weight -, tag 0
      Received 00:25:28 ago, valid, internal, best, AS Origin valid
      Rx SAFI: Unicast
BGP routing table entry for 2a0d:bbc7:1::/48
 Paths: 1 available
  214503 214503 214503
    2a07:5cc0:3399:4a::1 from - (0.0.0.0)
      Origin IGP, metric 1, localpref -, IGP metric -, weight -, tag 0
      Received 19d22h ago, valid, local, best, local-aggregate, AS Origin not validated
      Rx SAFI: Unicast
      1 Contributing routes:
        2a0d:bbc7:1::/64   Proto: Connected     Origin: IGP          AS Path: Local
`

const aristaBGPPathsIPv6RejectedSample = `BGP routing table information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503
BGP routing table entry for 2a14:c380:1200::/40
 Paths: 1 available
  3399 203861
    2a07:5cc0:3399:4a:: from 2a07:5cc0:3399:4a:: (195.128.255.252)
      Origin INCOMPLETE, metric -, localpref -, IGP metric 0, weight -, tag 0
      Received 24d19h ago, invalid, external, AS Origin invalid
      Community: 0:300 3399:300 3399:500 3399:602 3399:701 3399:2057
      Rx SAFI: Unicast
`

const aristaBGPPathsDashMetricSample = `BGP routing table information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503
BGP routing table entry for 2001:db8:1::/48
 Paths: 1 available
  3399 64512
    2a07:5cc0:3399:4a:: from 2a07:5cc0:3399:4a:: (195.128.255.252)
      Origin INCOMPLETE, metric -, localpref 100, IGP metric 0, weight 0, tag 0
      Received 1d00h ago, valid, external
      Rx SAFI: Unicast
`

// TestTextFSMParserAristaBGPPathsIPv6PeerRoutes verifies IPv6 peer-route outputs including local-aggregate `from -` and `-` metric/localpref fields.
func TestTextFSMParserAristaBGPPathsIPv6PeerRoutes(t *testing.T) {
	t.Run("advertised", func(t *testing.T) {
		r := TextFSMParser{}.Parse(OpBGPPeerRoutesAdvertised, []byte(aristaBGPPathsIPv6AdvertisedSample),
			Config{Template: "arista_eos_show_bgp_paths"})
		if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
			t.Fatalf("Status = %v, want OK", r.Status)
		}
		paths, ok := r.Payload.(*pb.BGPPaths)
		if !ok {
			t.Fatalf("Payload type = %T, want *pb.BGPPaths", r.Payload)
		}
		if got := len(paths.Paths); got != 5 {
			t.Fatalf("len(Paths) = %d, want 5", got)
		}
		p0 := paths.Paths[0]
		if p0.Prefix != "2a0a:3507:1::/48" || p0.PeerIp != "fd00:100:64::1" || p0.AgeSeconds != 1528 || !p0.Best {
			t.Errorf("path0 = %+v, want 2a0a:3507:1::/48 from fd00:100:64::1 best age=1528", p0)
		}
		p4 := paths.Paths[4]
		if p4.Prefix != "2a0d:bbc7:1::/48" {
			t.Errorf("path4 Prefix = %q, want 2a0d:bbc7:1::/48", p4.Prefix)
		}
		if p4.PeerIp != "" {
			t.Errorf("path4 PeerIp = %q, want empty", p4.PeerIp)
		}
		if p4.Nexthop != "2a07:5cc0:3399:4a::1" {
			t.Errorf("path4 Nexthop = %q, want 2a07:5cc0:3399:4a::1", p4.Nexthop)
		}
		if got, want := p4.AsPath, []uint32{214503, 214503, 214503}; !equalU32(got, want) {
			t.Errorf("path4 AsPath = %v, want %v", got, want)
		}
		if p4.Origin != "igp" || p4.Med != 1 || p4.LocalPref != 0 || !p4.Best || p4.AgeSeconds != 1720800 {
			t.Errorf("path4 = %+v, want origin=igp med=1 local_pref=0 best=true age=1720800", p4)
		}
	})

	t.Run("rejected", func(t *testing.T) {
		r := TextFSMParser{}.Parse(OpBGPPeerRoutesRejected, []byte(aristaBGPPathsIPv6RejectedSample),
			Config{Template: "arista_eos_show_bgp_paths"})
		if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
			t.Fatalf("Status = %v, want OK", r.Status)
		}
		paths, ok := r.Payload.(*pb.BGPPaths)
		if !ok {
			t.Fatalf("Payload type = %T, want *pb.BGPPaths", r.Payload)
		}
		if got := len(paths.Paths); got != 1 {
			t.Fatalf("len(Paths) = %d, want 1", got)
		}
		p := paths.Paths[0]
		if p.Prefix != "2a14:c380:1200::/40" || p.Nexthop != "2a07:5cc0:3399:4a::" || p.PeerIp != "2a07:5cc0:3399:4a::" {
			t.Errorf("unexpected prefix/nh/peer: %+v", p)
		}
		if got, want := p.AsPath, []uint32{3399, 203861}; !equalU32(got, want) {
			t.Errorf("AsPath = %v, want %v", got, want)
		}
		if p.Origin != "incomplete" || p.Med != 0 || p.LocalPref != 0 || p.Best || p.AgeSeconds != 2142000 {
			t.Errorf("unexpected attributes: %+v", p)
		}
		wantComms := []string{"0:300", "3399:300", "3399:500", "3399:602", "3399:701", "3399:2057"}
		if !equalStr(p.Communities, wantComms) {
			t.Errorf("Communities = %v, want %v", p.Communities, wantComms)
		}
	})

	t.Run("dash_metric_numeric_localpref", func(t *testing.T) {
		r := TextFSMParser{}.Parse(OpBGPPeerRoutesReceived, []byte(aristaBGPPathsDashMetricSample),
			Config{Template: "arista_eos_show_bgp_paths"})
		if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
			t.Fatalf("Status = %v, want OK", r.Status)
		}
		paths, ok := r.Payload.(*pb.BGPPaths)
		if !ok || len(paths.Paths) != 1 {
			t.Fatalf("unexpected payload: %+v", r.Payload)
		}
		p := paths.Paths[0]
		if p.Med != 0 || p.LocalPref != 100 || p.Origin != "incomplete" {
			t.Errorf("Med=%d LocalPref=%d Origin=%q, want 0/100/incomplete", p.Med, p.LocalPref, p.Origin)
		}
	})
}

const aristaBGPTableSample = `BGP routing table information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503
Route status codes: s - suppressed, * - valid, > - active, E - ECMP head, e - ECMP
                    S - Stale, c - Contributing to ECMP, b - backup, L - labeled-unicast
                    % - Pending BGP convergence
Origin codes: i - IGP, e - EGP, ? - incomplete
RPKI Origin Validation codes: V - valid, I - invalid, U - unknown
AS Path Attributes: Or-ID - Originator ID, C-LST - Cluster List, LL Nexthop - Link Local Nexthop

          Network                Next Hop              Metric  AIGP       LocPref Weight  Path
 * >      45.141.108.0/22        195.128.254.232       0       -          100     0       3399 i
 * >      93.164.128.0/19        195.128.254.232       0       -          100     0       3399 i
 * >      178.132.72.0/21        195.128.254.232       0       -          100     0       3399 i
 * >      185.86.104.0/22        195.128.254.232       0       -          100     0       3399 i
 * >      185.147.236.0/22       195.128.254.232       0       -          100     0       3399 i
 * >      185.242.228.0/22       195.128.254.232       0       -          100     0       3399 i
 * >      192.36.22.0/24         195.128.254.232       0       -          100     0       3399 i
 * >      192.36.208.0/24        195.128.254.232       0       -          100     0       3399 i
 * >      192.165.178.0/23       195.128.254.232       0       -          100     0       3399 i
 * >      193.178.129.0/24       195.128.254.232       0       -          100     0       3399 i
 * >      193.180.23.0/24        195.128.254.232       0       -          100     0       3399 i
 * >      193.180.96.0/22        195.128.254.232       0       -          100     0       3399 i
 * >      193.180.164.0/23       195.128.254.232       0       -          100     0       3399 i
 * >      193.181.248.0/22       195.128.254.232       0       -          100     0       3399 i
 * >      193.183.68.0/23        195.128.254.232       0       -          100     0       3399 i
 * >      193.183.116.0/24       195.128.254.232       0       -          100     0       3399 i
 * >      193.183.132.0/23       195.128.254.232       0       -          100     0       3399 i
 * >      194.14.188.0/23        195.128.254.232       0       -          100     0       3399 i
 * >      194.32.144.0/23        195.128.254.232       0       -          100     0       3399 i
 * >      194.68.170.0/23        195.128.254.232       0       -          100     0       3399 i
 * >      194.68.220.0/23        195.128.254.232       0       -          100     0       3399 i
 * >      194.71.216.0/23        195.128.254.232       0       -          100     0       3399 i
 * >      194.103.80.0/22        195.128.254.232       0       -          100     0       3399 i
 * >      194.132.40.0/22        195.128.254.232       0       -          100     0       3399 i
 * >      195.128.240.0/23       195.128.254.232       0       -          100     0       3399 i
 * >      195.128.254.0/23       195.128.254.232       0       -          100     0       3399 i
`

// TestTextFSMParserAristaBGPTable verifies parsing of the EOS RIB
// table form emitted by `show ip bgp regexp`.
func TestTextFSMParserAristaBGPTable(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPASPath, []byte(aristaBGPTableSample),
		Config{Template: "arista_eos_show_bgp_table"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T, want *pb.BGPPaths", r.Payload)
	}
	// Regression assertion — the bug today produces zero paths.
	if got := len(paths.Paths); got != 26 {
		t.Fatalf("len(Paths) = %d, want 26 (real rows; "+
			"trailing Filldown residue should be filtered)", got)
	}
	// ---- Path 0: first row, fully populated ----
	p0 := paths.Paths[0]
	if p0.Prefix != "45.141.108.0/22" {
		t.Errorf("path0 Prefix = %q, want 45.141.108.0/22", p0.Prefix)
	}
	if p0.Nexthop != "195.128.254.232" {
		t.Errorf("path0 Nexthop = %q, want 195.128.254.232", p0.Nexthop)
	}
	if got, want := p0.AsPath, []uint32{3399}; !equalU32(got, want) {
		t.Errorf("path0 AsPath = %v, want %v", got, want)
	}
	if !p0.Best {
		t.Errorf("path0 Best = false, want true (`>` glyph present)")
	}
	if p0.LocalPref != 100 {
		t.Errorf("path0 LocalPref = %d, want 100", p0.LocalPref)
	}
	if p0.Med != 0 {
		t.Errorf("path0 Med = %d, want 0", p0.Med)
	}
	// `i` lower-cased by tfsmBGPPathsResult's strings.ToLower
	// call; stays as the single-letter EOS origin code (no IANA
	// expansion in scope today).
	if p0.Origin != "i" {
		t.Errorf("path0 Origin = %q, want %q", p0.Origin, "i")
	}
	// ---- Spot-check a longer-prefix row mid-table ----
	var p13 *pb.BGPPath
	for _, p := range paths.Paths {
		if p.Prefix == "193.180.164.0/23" {
			p13 = p
			break
		}
	}
	if p13 == nil {
		t.Fatalf("expected to find 193.180.164.0/23 row in parsed paths")
	}
	if got, want := p13.AsPath, []uint32{3399}; !equalU32(got, want) {
		t.Errorf("193.180.164.0/23 AsPath = %v, want %v", got, want)
	}
	if !p13.Best {
		t.Errorf("193.180.164.0/23 Best = false, want true")
	}
	// ---- Last row: alignment-drift canary ----
	last := paths.Paths[len(paths.Paths)-1]
	if last.Prefix != "195.128.254.0/23" {
		t.Errorf("last Prefix = %q, want 195.128.254.0/23", last.Prefix)
	}
	if got, want := last.AsPath, []uint32{3399}; !equalU32(got, want) {
		t.Errorf("last AsPath = %v, want %v", got, want)
	}
}

const ciscoBGPPathsSample = `BGP routing table entry for 1.1.1.0/24, version 5
  Paths: (1 available, best #1, table default)
  Advertised to update-groups:
     1
  Refresh Epoch 1
  65001 65002
    10.0.0.2 from 10.0.0.2 (10.0.0.2)
      Origin IGP, metric 0, localpref 100, valid, external, best
      Community: 65000:100 65000:200
      Large-Community: 214503:8:3607
      rx pathid: 0, tx pathid: 0x0
      Updated on Aug 25 2025 16:00:00 UTC
`

func TestTextFSMParserCiscoIOSBGPPaths(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPRoute, []byte(ciscoBGPPathsSample),
		Config{Template: "cisco_ios_show_bgp_paths"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(paths.Paths); got != 1 {
		t.Fatalf("len(Paths) = %d, want 1", got)
	}
	p := paths.Paths[0]
	if p.Prefix != "1.1.1.0/24" {
		t.Errorf("Prefix = %q", p.Prefix)
	}
	if got, want := p.AsPath, []uint32{65001, 65002}; !equalU32(got, want) {
		t.Errorf("AsPath = %v, want %v", got, want)
	}
	if p.Origin != "igp" {
		t.Errorf("Origin = %q, want igp", p.Origin)
	}
	if !p.Best {
		t.Errorf("Best=false, want true")
	}
	if got, want := p.Communities, []string{"65000:100", "65000:200"}; !equalStr(got, want) {
		t.Errorf("Communities = %v, want %v", got, want)
	}
	if got, want := p.LargeCommunities, []string{"214503:8:3607"}; !equalStr(got, want) {
		t.Errorf("LargeCommunities = %v, want %v", got, want)
	}
	// "Updated on" is a timestamp, not an age.
	if p.AgeSeconds != 0 {
		t.Errorf("AgeSeconds = %d, want 0", p.AgeSeconds)
	}
}

func TestAgeSecondsRejectsNonAges(t *testing.T) {
	for in, want := range map[string]uint64{
		"32w6d 9:04:08":     32*7*86400 + 6*86400 + 9*3600 + 4*60 + 8,
		"1d 2:00:00":        86400 + 2*3600,
		"Aug 25 2025 16:00": 0,
		"20250825 16:00:00": 0,
		"5:55":              5*60 + 55,
		"1:02:03":           3600 + 2*60 + 3,
		"foo:55":            0,
		"5:foo":             0,
		"1d 5:foo":          0,
		"1:foo:00":          0,
		":55":               0,
		"1:60":              0,
		"1:60:00":           0,
		"1:02:60":           0,
		"1d 1:60":           0,
		"90:00":             90 * 60,
		"100:59:59":         100*3600 + 59*60 + 59,
	} {
		if got := ageSeconds(in); got != want {
			t.Errorf("ageSeconds(%q) = %d, want %d", in, got, want)
		}
	}
}

const juniperBGPPathsSample = `inet.0: 1000 destinations, 2000 routes (1000 active, 0 holddown, 0 hidden)
1.1.1.0/24 (2 entries, 1 announced)
        *BGP    Preference: 170/-101
                Next hop type: Router, Next hop index: 1234
                Source: 10.0.0.2
                Next hop: 10.0.0.2 via xe-0/0/0.0, selected
                State: <Active Ext>
                Local AS: 65000 Peer AS: 65001
                Age: 1d 2:00:00     Metric: 0
                AS path: 65001 65002 I
                Communities: 65000:100 65000:200
                Large Communities: 214503:8:3607
                Accepted
                Localpref: 100
                Router ID: 10.0.0.2
`

func TestTextFSMParserJuniperBGPPaths(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPRoute, []byte(juniperBGPPathsSample),
		Config{Template: "juniper_junos_show_route_bgp"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(paths.Paths); got != 1 {
		t.Fatalf("len(Paths) = %d, want 1", got)
	}
	p := paths.Paths[0]
	if p.Prefix != "1.1.1.0/24" {
		t.Errorf("Prefix = %q", p.Prefix)
	}
	if got, want := p.AsPath, []uint32{65001, 65002}; !equalU32(got, want) {
		t.Errorf("AsPath = %v, want %v", got, want)
	}
	// Origin in JunOS: I/E/?. Lowercased on the wire.
	if p.Origin != "i" {
		t.Errorf("Origin = %q, want i", p.Origin)
	}
	if !p.Best {
		t.Errorf("Best=false, want true (`*BGP` marker)")
	}
	if p.PeerAsn != 65001 {
		t.Errorf("PeerAsn = %d, want 65001", p.PeerAsn)
	}
	if p.LocalPref != 100 {
		t.Errorf("LocalPref = %d, want 100", p.LocalPref)
	}
	if got, want := p.Communities, []string{"65000:100", "65000:200"}; !equalStr(got, want) {
		t.Errorf("Communities = %v, want %v", got, want)
	}
}

const nokiaBGPRoutesSample = `===============================================================================
BGP Router ID:10.0.0.1        AS:65000       Local AS:65000
BGP RIB-In Entries
-------------------------------------------------------------------------------
Network        : 1.1.1.0/24
Nexthop        : 10.0.0.2
From           : 10.0.0.2
Res. Nexthop   : 10.0.0.2
Local Pref.    : 100                    Interface Name : to-peer
Aggregator AS  : None                   Aggregator     : None
Atomic Aggr.   : Not Atomic             MED            : 0
AIGP Metric    : None
Connector      :
Community      : 65000:100 65000:200
Large Community: 214503:8:3607
Cluster        : No Cluster Members
Originator Id  : None                   Peer Router Id : 10.0.0.2
IPv4 Label     : N/A
Flags          : Used Valid Best IGP
Route Source   : External
AS-Path        : 65001 65002
Peer AS        : 65001
Age            : 1d02h00m00s
-------------------------------------------------------------------------------
`

func TestTextFSMParserNokiaBGPRoutes(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPRoute, []byte(nokiaBGPRoutesSample),
		Config{Template: "nokia_sros_show_bgp_routes"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(paths.Paths); got != 1 {
		t.Fatalf("len(Paths) = %d, want 1", got)
	}
	p := paths.Paths[0]
	if p.Prefix != "1.1.1.0/24" {
		t.Errorf("Prefix = %q", p.Prefix)
	}
	if got, want := p.AsPath, []uint32{65001, 65002}; !equalU32(got, want) {
		t.Errorf("AsPath = %v, want %v", got, want)
	}
	if !p.Best {
		t.Errorf("Best=false, want true (Flags carries `Best`)")
	}
	if p.LocalPref != 100 {
		t.Errorf("LocalPref = %d, want 100", p.LocalPref)
	}
	if p.PeerAsn != 65001 {
		t.Errorf("PeerAsn = %d, want 65001", p.PeerAsn)
	}
	if got, want := p.Communities, []string{"65000:100", "65000:200"}; !equalStr(got, want) {
		t.Errorf("Communities = %v, want %v", got, want)
	}
	if p.AgeSeconds == 0 {
		t.Errorf("AgeSeconds = 0, want non-zero (1d02h00m00s ≈ 93600s)")
	}
}

const mikrotikBGPAdvSample = `   peer=peer1 dst=1.1.1.0/24
     afi=ipv4 nexthop=10.0.0.2 origin=0 as-path=sequence 65001 65002
`

// TestTextFSMParserMikroTikBGPAdvertisements verifies the RouterOS
// advertisements template projects prefix, next-hop, and AS-path.
func TestTextFSMParserMikroTikBGPAdvertisements(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPRoute, []byte(mikrotikBGPAdvSample),
		Config{Template: "mikrotik_routeros_show_bgp_advertisements"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(paths.Paths); got != 1 {
		t.Fatalf("len(Paths) = %d, want 1", got)
	}
	p := paths.Paths[0]
	if p.Prefix != "1.1.1.0/24" {
		t.Errorf("Prefix = %q", p.Prefix)
	}
	if p.Nexthop != "10.0.0.2" {
		t.Errorf("Nexthop = %q, want 10.0.0.2", p.Nexthop)
	}
	// AS-path is comma-separated in RouterOS; projector splits.
	if got, want := p.AsPath, []uint32{65001, 65002}; !equalU32(got, want) {
		t.Errorf("AsPath = %v, want %v", got, want)
	}
	// RouterOS prints the numeric ORIGIN code (0 = igp); the template
	// passes it through unchanged.
	if p.Origin != "0" {
		t.Errorf("Origin = %q, want 0", p.Origin)
	}
	// The template rules reference neither `best` nor `communities`, so
	// those columns stay unset.
	if p.Best {
		t.Errorf("Best=true, want false (column not captured by the template)")
	}
	if got := len(p.Communities); got != 0 {
		t.Errorf("Communities = %v, want none (column not captured)", got)
	}
}

const mikrotikBGPRoutesSample = ` Flags: X - DISABLED, F - FILTERED, U - UNREACHABLE, A - ACTIVE; c - CONNECT, s - STATIC, r - RIP, b - BGP, n - BGP-NET, o - OSPF, i - ISIS, d - DHCP, v - VPN, m - MODEM, a - LDP-ADDRESS, l - LDP-MAPPING, g - SLAAC, y - BGP-MPLS-VPN, e - EVPN
        H - HW-OFFLOADED; + - ECMP, B - BLACKHOLE
 Ab afi=ipv4 contribution=active dst-address=1.1.1.0/24 routing-table=main gateway=10.0.0.1 immediate-gw=10.0.0.1 distance=20 scope=40 target-scope=10 belongs-to="bgp-IPv4-10.0.0.1"
    rpki=unknown bgp.session=peer1 .as-path="65001,65002" .communities=65000:100,65000:200 .large-communities=214503:8:3607 .origin=igp debug.fwp-ptr=0x00000001 
`

func TestTextFSMParserMikroTikBGPRoutes(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPRoute, []byte(mikrotikBGPRoutesSample),
		Config{Template: "mikrotik_routeros_show_bgp_routes"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(paths.Paths); got != 1 {
		t.Fatalf("len(Paths) = %d, want 1", got)
	}
	p := paths.Paths[0]
	if p.Prefix != "1.1.1.0/24" {
		t.Errorf("Prefix = %q", p.Prefix)
	}
	if p.Nexthop != "10.0.0.1" {
		t.Errorf("Nexthop = %q", p.Nexthop)
	}
	if got, want := p.AsPath, []uint32{65001, 65002}; !equalU32(got, want) {
		t.Errorf("AsPath = %v, want %v", got, want)
	}
	if p.Origin != "igp" {
		t.Errorf("Origin = %q, want igp", p.Origin)
	}
	if got, want := p.LargeCommunities, []string{"214503:8:3607"}; !equalStr(got, want) {
		t.Errorf("LargeCommunities = %v, want %v", got, want)
	}
}

const aristaBGPSummarySample = `BGP summary information for VRF default
Router identifier 10.0.0.1, local AS number 65000
Neighbor        V AS           MsgRcvd MsgSent  InQ OutQ  Up/Down State  PfxRcd PfxAcc
  10.0.0.2      4 65001            123     124    0    0 1d02h  Estab   100    100
  10.0.0.3      4 65002              0       0    0    0 never  Idle      0      0
  fe80::1       4 65003               5      10    0    0 00:01:00 OpenSent
`

func TestTextFSMParserAristaBGPSummary(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(aristaBGPSummarySample),
		Config{Template: "arista_eos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s, ok := r.Payload.(*pb.BGPSummaryParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if s.LocalAsn != 65000 || s.RouterId != "10.0.0.1" {
		t.Errorf("local_asn=%d router_id=%q", s.LocalAsn, s.RouterId)
	}
	if got := len(s.Peers); got != 3 {
		t.Fatalf("len(Peers) = %d, want 3", got)
	}
	// Peer 1: Established → "estab" → projector → "established".
	if s.Peers[0].State != "established" {
		t.Errorf("peer0 state = %q, want established", s.Peers[0].State)
	}
	if s.Peers[0].PrefixesReceived != 100 {
		t.Errorf("peer0 pfxrecv = %d, want 100", s.Peers[0].PrefixesReceived)
	}
	// Peer 2: Idle stays lowercased.
	if s.Peers[1].State != "idle" {
		t.Errorf("peer1 state = %q, want idle", s.Peers[1].State)
	}
	// Peer 3: OpenSent stays lowercased.
	if s.Peers[2].State != "opensent" {
		t.Errorf("peer2 state = %q, want opensent", s.Peers[2].State)
	}
	// Legacy shape has no Description column; the optional
	// description-capture group on the row pattern must not have
	// accidentally swallowed leading row indent. All three peers
	// should have empty descriptions.
	for i, p := range s.Peers {
		if p.Description != "" {
			t.Errorf("legacy peer%d Description = %q, want empty", i, p.Description)
		}
	}
}

const aristaBGPSummaryModernSample = `BGP summary information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503
Neighbor Status Codes: m - Under maintenance
  Description              Neighbor         V AS           MsgRcvd   MsgSent  InQ OutQ  Up/Down State   PfxRcd PfxAcc
  SONIX Route Servers      185.1.215.1      4 61229        3631089    120410    0    0   22d08h Estab   102543 102543
  no ack hosting network   185.1.215.48     4 30893              0     17373    0    0   35d21h OpenSent
  STHIX Route Servers      192.121.80.1     4 57151              0         0    0    0   35d21h Idle(NoIf)

BGP summary information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503
Neighbor Status Codes: m - Under maintenance
  Description              Neighbor         V AS           MsgRcvd   MsgSent  InQ OutQ  Up/Down State   PfxRcd PfxAcc
  NORDUnet                 2001:7f8:117::2603:1 4 2603           93112    104145    0    0   22d08h Estab   279    279
  Hurricane Electric       2001:7f8:117::6939:1 4 6939         7795704    120136    0    0   16d08h Estab   235779 235779
  IBGP-rt2                 fd00:3:191e:1:2::1 4 203038             0         0    0    0   35d21h Idle(NoIf)
`

func TestTextFSMParserAristaBGPSummaryModern(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(aristaBGPSummaryModernSample),
		Config{Template: "arista_eos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s, ok := r.Payload.(*pb.BGPSummaryParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if s.LocalAsn != 214503 || s.RouterId != "0.0.0.4" {
		t.Errorf("local_asn=%d router_id=%q", s.LocalAsn, s.RouterId)
	}
	// Expect six peers total across the two back-to-back VRF blocks.
	if got := len(s.Peers); got != 6 {
		t.Fatalf("len(Peers) = %d, want 6", got)
	}
	// v4 block — peer 0 is Established with description containing spaces.
	if s.Peers[0].PeerIp != "185.1.215.1" {
		t.Errorf("peer0 ip = %q, want 185.1.215.1", s.Peers[0].PeerIp)
	}
	if s.Peers[0].State != "established" {
		t.Errorf("peer0 state = %q, want established", s.Peers[0].State)
	}
	if s.Peers[0].PrefixesReceived != 102543 || s.Peers[0].PrefixesAccepted != 102543 {
		t.Errorf("peer0 pfx recv/acc = %d/%d, want 102543/102543",
			s.Peers[0].PrefixesReceived, s.Peers[0].PrefixesAccepted)
	}
	// Peer 1: OpenSent (non-Established, no pfx counts).
	if s.Peers[1].State != "opensent" {
		t.Errorf("peer1 state = %q, want opensent", s.Peers[1].State)
	}
	// Peer 2: Idle(NoIf) — inline-paren qualifier preserved by the
	// projector's lowercasing pass.
	if s.Peers[2].State != "idle(noif)" {
		t.Errorf("peer2 state = %q, want idle(noif)", s.Peers[2].State)
	}
	// v6 block — peer 3 is the first v6 peer.
	if s.Peers[3].PeerIp != "2001:7f8:117::2603:1" {
		t.Errorf("peer3 ip = %q, want 2001:7f8:117::2603:1", s.Peers[3].PeerIp)
	}
	if s.Peers[3].State != "established" {
		t.Errorf("peer3 state = %q, want established", s.Peers[3].State)
	}
	if s.Peers[3].PrefixesReceived != 279 {
		t.Errorf("peer3 pfxrecv = %d, want 279", s.Peers[3].PrefixesReceived)
	}
	// Peer 5: v6 Idle(NoIf).
	if s.Peers[5].State != "idle(noif)" {
		t.Errorf("peer5 state = %q, want idle(noif)", s.Peers[5].State)
	}
	// Description column — the live-box paste exercises every
	// shape we care about:
	//   * Multi-token, single internal spaces (`SONIX Route Servers`).
	//   * Multi-token, multiple internal spaces ("no ack hosting
	//     network") — the lazy-match canary; if the regex switched
	//     to greedy or anchored on `\s+` the trailing space would
	//     bleed into peer_ip.
	//   * Single-token survives the v4→v6 Start re-transition
	//     (`NORDUnet`, `IBGP-rt2`).
	wantDesc := []string{
		"SONIX Route Servers",
		"no ack hosting network",
		"STHIX Route Servers",
		"NORDUnet",
		"Hurricane Electric",
		"IBGP-rt2",
	}
	for i, want := range wantDesc {
		if s.Peers[i].Description != want {
			t.Errorf("peer%d Description = %q, want %q",
				i, s.Peers[i].Description, want)
		}
	}
}

const ciscoBGPSummarySample = `BGP router identifier 10.0.0.1, local AS number 65000
BGP table version is 100, main routing table version 100
100 network entries using 12345 bytes of memory

Neighbor        V           AS MsgRcvd MsgSent   TblVer  InQ OutQ Up/Down  State/PfxRcd
10.0.0.2        4        65001     123     124      100    0    0 1d02h        100
10.0.0.3        4        65002       0       0        1    0    0 never        Idle
2001:db8::2     4        65003     234     235      100    0    0 00:01:00 OpenSent
`

func TestTextFSMParserCiscoIOSBGPSummary(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(ciscoBGPSummarySample),
		Config{Template: "cisco_ios_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s, ok := r.Payload.(*pb.BGPSummaryParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if s.LocalAsn != 65000 {
		t.Errorf("local_asn = %d", s.LocalAsn)
	}
	if got := len(s.Peers); got != 3 {
		t.Fatalf("len(Peers) = %d, want 3", got)
	}
	// Peer 1: trailing "100" was captured into `state` slot; the
	// projector recognises it as numeric, moves it to
	// prefixes_received, and synthesises state="established".
	if s.Peers[0].State != "established" {
		t.Errorf("peer0 state = %q, want established", s.Peers[0].State)
	}
	if s.Peers[0].PrefixesReceived != 100 {
		t.Errorf("peer0 pfxrecv = %d, want 100", s.Peers[0].PrefixesReceived)
	}
	// Peer 2 & 3: non-Established keywords lowercased.
	if s.Peers[1].State != "idle" {
		t.Errorf("peer1 state = %q, want idle", s.Peers[1].State)
	}
	if s.Peers[2].State != "opensent" {
		t.Errorf("peer2 state = %q, want opensent", s.Peers[2].State)
	}
}

const juniperBGPSummarySample = `Threading mode: BGP I/O
Groups: 2 Peers: 3 Down peers: 0
Table          Tot Paths  Act Paths Suppressed    History Damp State    Pending
inet.0
                   1000        500          0          0          0          0
Peer                     AS      InPkt     OutPkt    OutQ   Flaps Last Up/Dwn State|#Active/Received/Accepted/Damped...
10.0.0.2              65001       1234       1235       0       0     1d2h Establ
  inet.0: 500/1000/500/0
10.0.0.3              65002          0          0       0       0    never Active
2001:db8::2           65003        234        235       0       0  0:01:00 Establ
  inet6.0: 100/200/100/0
`

func TestTextFSMParserJuniperBGPSummary(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(juniperBGPSummarySample),
		Config{Template: "juniper_junos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s, ok := r.Payload.(*pb.BGPSummaryParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(s.Peers); got != 3 {
		t.Fatalf("len(Peers) = %d, want 3", got)
	}
	// Peer 1: Established → prefix counts captured from inet.0 line.
	if s.Peers[0].State != "established" {
		t.Errorf("peer0 state = %q, want established", s.Peers[0].State)
	}
	if s.Peers[0].PrefixesAccepted != 500 || s.Peers[0].PrefixesReceived != 1000 {
		t.Errorf("peer0 pfxacc=%d pfxrecv=%d",
			s.Peers[0].PrefixesAccepted, s.Peers[0].PrefixesReceived)
	}
	if s.Peers[0].AddressFamily != "inet.0" {
		t.Errorf("peer0 afi = %q", s.Peers[0].AddressFamily)
	}
	// Peer 2: Active (non-Established) — Record fires on the row line.
	if s.Peers[1].State != "active" {
		t.Errorf("peer1 state = %q, want active", s.Peers[1].State)
	}
	if s.Peers[1].PeerAsn != 65002 {
		t.Errorf("peer1 asn = %d", s.Peers[1].PeerAsn)
	}
	// Peer 3: Established v6.
	if s.Peers[2].State != "established" {
		t.Errorf("peer2 state = %q, want established", s.Peers[2].State)
	}
	if s.Peers[2].AddressFamily != "inet6.0" {
		t.Errorf("peer2 afi = %q", s.Peers[2].AddressFamily)
	}
}

// TestTextFSMParserConcurrent verifies that parallel parses through one cached template give the same result as a serial parse.
func TestTextFSMParserConcurrent(t *testing.T) {
	cfg := Config{Template: "juniper_junos_show_bgp_summary"}
	inputs := []string{juniperBGPSummarySample, strings.ReplaceAll(juniperBGPSummarySample, "10.0.0.", "192.0.2.")}
	want := make([]Result, len(inputs))
	for i, in := range inputs {
		want[i] = TextFSMParser{}.Parse(OpBGPSummary, []byte(in), cfg)
		s, ok := want[i].Payload.(*pb.BGPSummaryParsed)
		if want[i].Status != pb.ParseStatus_PARSE_STATUS_OK || !ok || len(s.Peers) != 3 {
			t.Fatalf("serial input %d: status %v, payload %v, want OK with 3 peers", i, want[i].Status, want[i].Payload)
		}
	}
	if proto.Equal(want[0].Payload, want[1].Payload) {
		t.Fatal("serial results are equal, want a different result per input")
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for n := range 50 {
				i := (g + n) % len(inputs)
				got := TextFSMParser{}.Parse(OpBGPSummary, []byte(inputs[i]), cfg)
				if got.Status != want[i].Status || !proto.Equal(got.Payload, want[i].Payload) {
					t.Errorf("input %d: got %v, want %v", i, got.Payload, want[i].Payload)
					return
				}
			}
		})
	}
	wg.Wait()
}

// juniperBGPSummaryLongUptimeSample has the Junos uptime formats, an idle reason with spaces, several families on one peer and a peer in a routing instance.
const juniperBGPSummaryLongUptimeSample = `Threading mode: BGP I/O
Default eBGP mode: advertise - reject-always, receive - accept
Groups: 3 Peers: 4 Down peers: 2
Table          Tot Paths  Act Paths Suppressed    History Damp State    Pending
inet.0
                3314432    1326158          0          0          0          0
Peer                     AS      InPkt     OutPkt    OutQ   Flaps Last Up/Dwn State|#Active/Received/Accepted/Damped...
192.0.2.66                5          0          0       0       0 32w6d 9:04:08 Connect
192.0.2.67            64502          0          0       0       0        1:02 Idle (Removal in progress)
192.0.2.3             64500    3318074      12206       0      87 3d 20:55:15 Establ
  inet.0: 386317/1186613/1186600/0
  inet6.0: 0/265834/0/0
  bgp.l3vpn.0: 0/6/0/0
  CUSTOMER-A.inet.0: 0/2/0/0
2001:db8::3           64500       7956       7977       0      71 2d 13:07:00 Establ
  inet6.0: 3/40/30/0
198.51.100.54         64501    1249300       8020       0       0        5:55 Establ
  CUSTOMER-B.inet.0: 0/1322670/7/0
`

func TestTextFSMParserJuniperBGPSummaryLongUptime(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(juniperBGPSummaryLongUptimeSample),
		Config{Template: "juniper_junos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s := r.Payload.(*pb.BGPSummaryParsed)
	type row struct {
		ip, af, state          string
		uptime, recv, accepted uint64
	}
	want := []row{
		{"192.0.2.66", "", "connect", 32*7*86400 + 6*86400 + 9*3600 + 4*60 + 8, 0, 0},
		{"192.0.2.67", "", "idle (removal in progress)", 62, 0, 0},
		{"192.0.2.3", "inet.0", "established", 3*86400 + 20*3600 + 55*60 + 15, 1186613, 1186600},
		{"192.0.2.3", "inet6.0", "established", 3*86400 + 20*3600 + 55*60 + 15, 265834, 0},
		{"192.0.2.3", "bgp.l3vpn.0", "established", 3*86400 + 20*3600 + 55*60 + 15, 6, 0},
		{"192.0.2.3", "CUSTOMER-A.inet.0", "established", 3*86400 + 20*3600 + 55*60 + 15, 2, 0},
		{"2001:db8::3", "inet6.0", "established", 2*86400 + 13*3600 + 7*60, 40, 30},
		{"198.51.100.54", "CUSTOMER-B.inet.0", "established", 5*60 + 55, 1322670, 7},
	}
	var got []row
	for _, p := range s.Peers {
		got = append(got, row{p.PeerIp, p.AddressFamily, p.State, p.UptimeSeconds, p.PrefixesReceived, p.PrefixesAccepted})
	}
	if !slices.Equal(got, want) {
		t.Errorf("peers:\n got %+v\nwant %+v", got, want)
	}
}

// The template takes any whitespace between the duration and the clock, so a tab must also give the full age.
func TestTextFSMParserJuniperBGPSummaryTabUptime(t *testing.T) {
	sample := strings.Replace(juniperBGPSummaryLongUptimeSample, "32w6d 9:04:08", "32w6d\t9:04:08", 1)
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(sample), Config{Template: "juniper_junos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	p := r.Payload.(*pb.BGPSummaryParsed).Peers[0]
	if want := uint64(32*7*86400 + 6*86400 + 9*3600 + 4*60 + 8); p.PeerIp != "192.0.2.66" || p.UptimeSeconds != want {
		t.Errorf("peer %s uptime = %d, want 192.0.2.66 %d", p.PeerIp, p.UptimeSeconds, want)
	}
}

// juniperBGPSummaryScopedPeerSample has a link-local IPv6 peer with its interface scope after another peer.
const juniperBGPSummaryScopedPeerSample = `Peer                     AS      InPkt     OutPkt    OutQ   Flaps Last Up/Dwn State|#Active/Received/Accepted/Damped...
192.0.2.3             64500       3318      12206       0       0     1:23:45 Establ
  inet.0: 2/2/2/0
fe80::5a86:70ff:fe78:e0d5%et-0/0/1:0.0       65001         10         12       0       0        4:01 Establ
  inet6.0: 5/6/6/0
`

func TestTextFSMParserJuniperBGPSummaryScopedPeer(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(juniperBGPSummaryScopedPeerSample),
		Config{Template: "juniper_junos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s := r.Payload.(*pb.BGPSummaryParsed)
	type row struct {
		ip, af, state          string
		uptime, recv, accepted uint64
	}
	want := []row{
		{"192.0.2.3", "inet.0", "established", 3600 + 23*60 + 45, 2, 2},
		{"fe80::5a86:70ff:fe78:e0d5%et-0/0/1:0.0", "inet6.0", "established", 4*60 + 1, 6, 6},
	}
	var got []row
	for _, p := range s.Peers {
		got = append(got, row{p.PeerIp, p.AddressFamily, p.State, p.UptimeSeconds, p.PrefixesReceived, p.PrefixesAccepted})
	}
	if !slices.Equal(got, want) {
		t.Errorf("peers:\n got %+v\nwant %+v", got, want)
	}
}

// juniperBGPSummaryPeerFormsSample has a peer with an AS number in asdot notation and an idle reason that holds a slash.
const juniperBGPSummaryPeerFormsSample = `Peer                     AS      InPkt     OutPkt    OutQ   Flaps Last Up/Dwn State|#Active/Received/Damped...
192.0.2.6             65002         87         90       0       3           3 Active
192.0.2.8              1.10         10         12       0       0        4:01 Establ
  inet.0: 5/6/6/0
192.0.2.10            65002          5          5       0       0        1:00 Idle (Peer/AS mismatch)
`

func TestTextFSMParserJuniperBGPSummaryPeerForms(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(juniperBGPSummaryPeerFormsSample),
		Config{Template: "juniper_junos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	type row struct {
		ip, af, state  string
		asn            uint32
		recv, accepted uint64
	}
	want := []row{
		{"192.0.2.6", "", "active", 65002, 0, 0},
		{"192.0.2.8", "inet.0", "established", 65536 + 10, 6, 6},
		{"192.0.2.10", "", "idle (peer/as mismatch)", 65002, 0, 0},
	}
	var got []row
	for _, p := range r.Payload.(*pb.BGPSummaryParsed).Peers {
		got = append(got, row{p.PeerIp, p.AddressFamily, p.State, p.PeerAsn, p.PrefixesReceived, p.PrefixesAccepted})
	}
	if !slices.Equal(got, want) {
		t.Errorf("peers:\n got %+v\nwant %+v", got, want)
	}
}

// TestTextFSMParserJuniperBGPSummaryThreeCounterFamilyLine verifies that a family line with Active/Received/Damped
// on the line after an Establ peer gives a record.
func TestTextFSMParserJuniperBGPSummaryThreeCounterFamilyLine(t *testing.T) {
	const out = `Peer                     AS      InPkt     OutPkt    OutQ   Flaps Last Up/Dwn State|#Active/Received/Damped...
192.168.40.4            200        108        110       0       0     9:00:16 Establ
  VPN-AB.inet.0: 1/3/0
192.0.2.3             64500       3318      12206       0       0     1:23:45 Establ
  inet.0: 2/2/2/0
`
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(out), Config{Template: "juniper_junos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	type row struct {
		ip, af         string
		recv, accepted uint64
	}
	want := []row{{"192.168.40.4", "VPN-AB.inet.0", 3, 0}, {"192.0.2.3", "inet.0", 2, 2}}
	var got []row
	for _, p := range r.Payload.(*pb.BGPSummaryParsed).Peers {
		got = append(got, row{p.PeerIp, p.AddressFamily, p.PrefixesReceived, p.PrefixesAccepted})
	}
	if !slices.Equal(got, want) {
		t.Errorf("peers:\n got %+v\nwant %+v", got, want)
	}
}

// TestTextFSMParserJuniperBGPSummaryUnknownPeerLine verifies that a peer line in an unknown shape fails the parse
// and does not give a record of the previous peer.
func TestTextFSMParserJuniperBGPSummaryUnknownPeerLine(t *testing.T) {
	const head = `Peer                     AS      InPkt     OutPkt    OutQ   Flaps Last Up/Dwn State|#Active/Received/Accepted/Damped...
192.0.2.3             64500       3318      12206       0       0     1:23:45 Establ
  inet.0: 2/2/2/0
`
	for name, line := range map[string]string{
		"not established":    "198.51.100.9+179      64510          0          0       0       0        1:00 Active\n",
		"established":        "198.51.100.9+179      64510         10         10       0       0        1:00 Establ\n  inet.0: 1/1/1/0\n",
		"family line":        "198.51.100.9          64510         10         10       0       0        1:00 Establ\n  inet.0: 1/1/1/0/0\n",
		"missing column":     "198.51.100.9          64510         10         10       0        1:00 Establ\n  inet.0: 1/1/1/0\n",
		"family counts":      "198.51.100.9          64510         10         10       0       0        1:00 Establ\n  inet.0: 1/1/x/0\n",
		"asdot missing":      "198.51.100.9           1.10         10         10       0        1:00 Establ\n  inet.0: 1/1/1/0\n",
		"one counter group":  "198.51.100.9          64510         10         10       0       0        1:00 0/2/0\n",
		"two counter groups": "198.51.100.9          64510         10         10       0       0        1:00 8/10/10/2 2/4/4/0\n",
		"table on the line":  "198.51.100.9          64510         10         10       0       0        1:00 Establ VPN-AB.inet.0: 2/4/0\n",
	} {
		t.Run(name, func(t *testing.T) {
			r := TextFSMParser{}.Parse(OpBGPSummary, []byte(head+line),
				Config{Template: "juniper_junos_show_bgp_summary"})
			if r.Status != pb.ParseStatus_PARSE_STATUS_PARSE_FAILED {
				t.Errorf("Status = %v, want PARSE_FAILED (payload %v)", r.Status, r.Payload)
			}
		})
	}
}

const nokiaBGPSummarySample = `===============================================================================
BGP Summary
Legend : D - Dynamic Neighbor
Neighbor
Description
               AS PktRcvd InQ  Up/Down   State|Rcv/Act/Sent (Addr Family)
                  PktSent OutQ
-------------------------------------------------------------------------------
10.0.0.2
             65001    1234   0 1d02h00m  500/450/600 (IPv4)
                      1235   0
10.0.0.3
             65002       0   0 00h00m00s Active
                          0   0
2001:db8::2
             65003     234   0 00h01m00s 100/95/200 (IPv6)
                       235   0
`

func TestTextFSMParserNokiaBGPSummary(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(nokiaBGPSummarySample),
		Config{Template: "nokia_sros_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s, ok := r.Payload.(*pb.BGPSummaryParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(s.Peers); got != 3 {
		t.Fatalf("len(Peers) = %d, want 3", got)
	}
	// Peer 1: v4 Established with Rcv/Act/Sent triplet captured.
	if s.Peers[0].State != "established" {
		t.Errorf("peer0 state = %q, want established", s.Peers[0].State)
	}
	if s.Peers[0].PrefixesReceived != 500 ||
		s.Peers[0].PrefixesAccepted != 450 ||
		s.Peers[0].PrefixesSent != 600 {
		t.Errorf("peer0 pfx recv/acc/sent = %d/%d/%d",
			s.Peers[0].PrefixesReceived,
			s.Peers[0].PrefixesAccepted,
			s.Peers[0].PrefixesSent)
	}
	if s.Peers[0].AddressFamily != "IPv4" {
		t.Errorf("peer0 afi = %q", s.Peers[0].AddressFamily)
	}
	// Peer 2: Active (non-Established).
	if s.Peers[1].State != "active" {
		t.Errorf("peer1 state = %q, want active", s.Peers[1].State)
	}
	// Peer 3: v6 Established.
	if s.Peers[2].State != "established" {
		t.Errorf("peer2 state = %q, want established", s.Peers[2].State)
	}
	if s.Peers[2].AddressFamily != "IPv6" {
		t.Errorf("peer2 afi = %q", s.Peers[2].AddressFamily)
	}
}

// nokiaBGPSummaryRealSample has the SR OS header, descriptions, dynamic peers, an idle reason and several families on one peer.
const nokiaBGPSummaryRealSample = `===============================================================================
 BGP Router ID:192.0.2.7       AS:64500       Local AS:64501
===============================================================================
BGP Admin State         : Up          BGP Oper State              : Up
Total Peer Groups       : 3           Total Peers                 : 5

===============================================================================
BGP Summary
===============================================================================
Legend : D - Dynamic Neighbor
===============================================================================
Neighbor
Description
                   AS PktRcvd InQ  Up/Down   State|Rcv/Act/Sent (Addr Family)
                      PktSent OutQ
-------------------------------------------------------------------------------
198.51.100.2
AS64510 - IPv4 - IX Location A
                64510       0    0 60d00h10m Connect
                            0    0
198.51.100.33
AS64511 - IPv4 - IX Location A
                64511       0    0 06d09h16m Idle (Shutdown)
                            0    0
198.51.100.201(D)
                64512  157901    0 01d04h15m 992882/173/1317407 (IPv4)
                       856004    0
192.0.2.172
                64500   28760    0 08d16h22m 0/0/0 (IPv4)
                        25210    0           15/0/4 (VpnIPv4)
                                             8/0/3 (VpnIPv6)
                                             0/0/0 (FlowVpnIPv4)
2001:db8::31(D)
                64500  400734    0 08h20m22s 0/0/14 (IPv6)
                       409853    0
`

func TestTextFSMParserNokiaBGPSummaryReal(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(nokiaBGPSummaryRealSample),
		Config{Template: "nokia_sros_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s := r.Payload.(*pb.BGPSummaryParsed)
	if s.LocalAsn != 64500 || s.RouterId != "192.0.2.7" {
		t.Errorf("local asn %d, router id %q, want 64500, 192.0.2.7", s.LocalAsn, s.RouterId)
	}
	type row struct {
		ip, af, state   string
		asn             uint32
		uptime          uint64
		recv, act, sent uint64
	}
	want := []row{
		{"198.51.100.2", "", "connect", 64510, 60*86400 + 10*60, 0, 0, 0},
		{"198.51.100.33", "", "idle (shutdown)", 64511, 6*86400 + 9*3600 + 16*60, 0, 0, 0},
		{"198.51.100.201", "IPv4", "established", 64512, 86400 + 4*3600 + 15*60, 992882, 173, 1317407},
		{"192.0.2.172", "IPv4", "established", 64500, 8*86400 + 16*3600 + 22*60, 0, 0, 0},
		{"192.0.2.172", "VpnIPv4", "established", 64500, 8*86400 + 16*3600 + 22*60, 15, 0, 4},
		{"192.0.2.172", "VpnIPv6", "established", 64500, 8*86400 + 16*3600 + 22*60, 8, 0, 3},
		{"192.0.2.172", "FlowVpnIPv4", "established", 64500, 8*86400 + 16*3600 + 22*60, 0, 0, 0},
		{"2001:db8::31", "IPv6", "established", 64500, 8*3600 + 20*60 + 22, 0, 0, 14},
	}
	var got []row
	for _, p := range s.Peers {
		got = append(got, row{p.PeerIp, p.AddressFamily, p.State, p.PeerAsn, p.UptimeSeconds,
			p.PrefixesReceived, p.PrefixesAccepted, p.PrefixesSent})
	}
	if !slices.Equal(got, want) {
		t.Errorf("peers:\n got %+v\nwant %+v", got, want)
	}
}

const mikrotikBGPSummarySample = ` Flags: E - ESTABLISHED
 0 E name="peer1" instance=bgp-instance-1 remote.address=10.0.0.2
     .as=65001 .id=10.0.0.2 .capabilities=mp,rr,gr,as4,err .afi=ipv4
     .hold-time=4m .messages=12345 .bytes=234567 .eor=ipv4
     local.address=10.0.0.1 .as=65000 .id=10.0.0.1
     .cluster-id=10.0.0.1 .capabilities=mp,rr,enhe,gr,as4 .afi=ipv4
     .messages=1000 .bytes=20000 .eor="" output.procid=20 .filter-chain=bgp_out
     .network=bgp-networks input.procid=20 .filter=bgp_in ebgp hold-time=3m
     keepalive-time=1m uptime=1d2h3m4s last-started=2026-10-23 12:00:00
     prefix-count=500 
 1 name="peer2" instance=bgp-instance-1 remote.address=10.0.0.3
     .as=65002 .id=0.0.0.0 .capabilities=mp,rr,as4 .afi=ipv4
     .hold-time=4m .messages=0 .bytes=0 .eor=""
     local.address=10.0.0.1 .as=65000 .id=10.0.0.1
     .cluster-id=10.0.0.1 .capabilities=mp,rr,enhe,gr,as4 .afi=ipv4
     .messages=0 .bytes=0 .eor="" output.procid=20 .filter-chain=bgp_out
     .network=bgp-networks input.procid=20 .filter=bgp_in ebgp hold-time=3m
     keepalive-time=1m uptime=0s
     prefix-count=0 
`

// TestTextFSMParserMikroTikBGPSession verifies the RouterOS session
// template projects peer state, ASN, and prefix counters.
func TestTextFSMParserMikroTikBGPSummary(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(mikrotikBGPSummarySample),
		Config{Template: "mikrotik_routeros_show_bgp_session"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", r.Status)
	}
	s, ok := r.Payload.(*pb.BGPSummaryParsed)
	if !ok {
		t.Fatalf("Payload type = %T", r.Payload)
	}
	if got := len(s.Peers); got != 2 {
		t.Fatalf("len(Peers) = %d, want 2", got)
	}
	// Peer 1: `E` flag → projector → "established".
	if s.Peers[0].State != "established" {
		t.Errorf("peer0 state = %q, want established", s.Peers[0].State)
	}
	if s.Peers[0].PeerIp != "10.0.0.2" {
		t.Errorf("peer0 ip = %q, want 10.0.0.2", s.Peers[0].PeerIp)
	}
	if s.Peers[0].PeerAsn != 65001 {
		t.Errorf("peer0 asn = %d, want 65001", s.Peers[0].PeerAsn)
	}
	if s.Peers[0].Description != "peer1" {
		t.Errorf("peer0 description = %q, want peer1", s.Peers[0].Description)
	}
	if s.Peers[0].PrefixesReceived != 500 {
		t.Errorf("peer0 pfx recv = %d, want 500", s.Peers[0].PrefixesReceived)
	}
	if s.Peers[0].UptimeSeconds != 93784 {
		t.Errorf("peer0 uptime = %d, want 93784 (1d2h3m4s)", s.Peers[0].UptimeSeconds)
	}
	// Peer 2: no `E` flag → state empty.
	if s.Peers[1].State != "" {
		t.Errorf("peer1 state = %q, want empty", s.Peers[1].State)
	}
	if s.Peers[1].PeerIp != "10.0.0.3" {
		t.Errorf("peer1 ip = %q, want 10.0.0.3", s.Peers[1].PeerIp)
	}
	if s.Peers[1].PeerAsn != 65002 {
		t.Errorf("peer1 asn = %d, want 65002", s.Peers[1].PeerAsn)
	}
	if s.Peers[1].Description != "peer2" {
		t.Errorf("peer1 description = %q, want peer2", s.Peers[1].Description)
	}
}

const aristaBGPPathsEmptySample = `BGP routing table information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503

BGP routing table information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503

`

// TestTextFSMParserAristaBGPPathsEmpty asserts that a zero-match
// BGP lookup returns OK with an empty paths slice.
func TestTextFSMParserAristaBGPPathsEmpty(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPCommunity, []byte(aristaBGPPathsEmptySample),
		Config{Template: "arista_eos_show_bgp_paths"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK (zero-match BGP lookup must not flip to PARSE_FAILED)", r.Status)
	}
	if r.Kind != pb.ParserKind_PARSER_KIND_TEXTFSM {
		t.Errorf("Kind = %v, want TEXTFSM", r.Kind)
	}
	paths, ok := r.Payload.(*pb.BGPPaths)
	if !ok {
		t.Fatalf("Payload type = %T, want *pb.BGPPaths", r.Payload)
	}
	if got := len(paths.Paths); got != 0 {
		t.Errorf("len(Paths) = %d, want 0 (this sample has no per-path blocks)", got)
	}
}

const aristaBGPSummaryEmptySample = `BGP summary information for VRF PROUD-BEAVER
Router identifier 0.0.0.4, local AS number 214503
Neighbor Status Codes: m - Under maintenance
  Description              Neighbor         V AS           MsgRcvd   MsgSent  InQ OutQ  Up/Down State   PfxRcd PfxAcc

`

// TestTextFSMParserAristaBGPSummaryEmpty asserts that a header-only
// summary returns OK with an empty peers slice.
func TestTextFSMParserAristaBGPSummaryEmpty(t *testing.T) {
	r := TextFSMParser{}.Parse(OpBGPSummary, []byte(aristaBGPSummaryEmptySample),
		Config{Template: "arista_eos_show_bgp_summary"})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK (zero-peer summary must not flip to PARSE_FAILED)", r.Status)
	}
	if r.Kind != pb.ParserKind_PARSER_KIND_TEXTFSM {
		t.Errorf("Kind = %v, want TEXTFSM", r.Kind)
	}
	summary, ok := r.Payload.(*pb.BGPSummaryParsed)
	if !ok {
		t.Fatalf("Payload type = %T, want *pb.BGPSummaryParsed", r.Payload)
	}
	if got := len(summary.Peers); got != 0 {
		t.Errorf("len(Peers) = %d, want 0", got)
	}
}

// equalU32 reports whether two []uint32 slices are equal.
func equalU32(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// equalStr reports whether two []string slices are equal.
func equalStr(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTextFSMStreamIncrementalMidCommand(t *testing.T) {
	p := TextFSMParser{}
	st := p.NewStream(OpBGPRoute, Config{Template: "arista_eos_show_bgp_paths"})
	defer st.Close()

	var events []StreamEvent
	emit := func(ev StreamEvent) error {
		events = append(events, ev)
		return nil
	}

	part1 := "BGP routing table entry for 192.0.2.0/24\n" +
		" Paths: (1 available, best #1)\n" +
		"  65001\n" +
		"    10.0.0.1 from 10.0.0.1 (10.0.0.1)\n" +
		"      Origin IGP, metric 0, localpref 100, weight 0, valid, external, best\n" +
		"      Last update: 1d02h ago\n"
	part2 := "BGP routing table entry for 198.51.100.0/24\n" +
		" Paths: (1 available, best #1)\n" +
		"  65002\n" +
		"    10.0.0.2 from 10.0.0.2 (10.0.0.2)\n" +
		"      Origin IGP, metric 0, localpref 100, weight 0, valid, external\n" +
		"      Last update: 2d01h ago\n"

	// Split mid-line across two Feed calls and verify record 1 emits before part2 or Finish.
	mid := len(part1) / 2
	if err := st.Feed([]byte(part1[:mid]), emit); err != nil {
		t.Fatalf("Feed part1[:mid]: %v", err)
	}
	if err := st.Feed([]byte(part1[mid:]), emit); err != nil {
		t.Fatalf("Feed part1[mid:]: %v", err)
	}
	if len(events) != 1 || len(events[0].Paths) != 1 || events[0].Paths[0].GetPrefix() != "192.0.2.0/24" {
		t.Fatalf("expected 1 path emitted mid-command before part2, got %+v", events)
	}

	if err := st.Feed([]byte(part2), emit); err != nil {
		t.Fatalf("Feed part2: %v", err)
	}
	res, err := st.Finish(emit)
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if res.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("Status = %v, want OK", res.Status)
	}
	var streamed []*pb.BGPPath
	for _, ev := range events {
		streamed = append(streamed, ev.Paths...)
	}
	if len(streamed) != 2 || streamed[1].GetPrefix() != "198.51.100.0/24" {
		t.Fatalf("streamed paths = %+v, want 2 paths", streamed)
	}

	unary := p.Parse(OpBGPRoute, []byte(part1+part2), Config{Template: "arista_eos_show_bgp_paths"})
	if unary.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("unary Status = %v, want OK", unary.Status)
	}
	uPaths := unary.Payload.(*pb.BGPPaths).GetPaths()
	if len(uPaths) != len(streamed) {
		t.Fatalf("unary paths = %d, streamed = %d", len(uPaths), len(streamed))
	}
	for i := range streamed {
		if !proto.Equal(streamed[i], uPaths[i]) {
			t.Errorf("path[%d] mismatch:\nstreamed=%+v\nunary=%+v", i, streamed[i], uPaths[i])
		}
	}
}

func TestTextFSMStreamFillupFallback(t *testing.T) {
	tmp := t.TempDir()
	tfsmDir := filepath.Join(tmp, "textfsm")
	if err := os.MkdirAll(tfsmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tplBody := `Value prefix ([0-9.]+/\d+)
Value Fillup nexthop ([0-9.]+)

Start
  ^P\s+${prefix} -> Record
  ^NH\s+${nexthop}

EOF
`
	const tplName = "test_fillup_overlay"
	if err := os.WriteFile(filepath.Join(tfsmDir, tplName+".textfsm"), []byte(tplBody), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROUTER_DIR", tmp)
	templateCache.Delete(tplName)
	t.Cleanup(func() { templateCache.Delete(tplName) })

	st := TextFSMParser{}.NewStream(OpBGPRoute, Config{Template: tplName})
	defer st.Close()

	var midCount, totalCount int
	var emitted []*pb.BGPPath
	emit := func(ev StreamEvent) error {
		totalCount += len(ev.Paths)
		emitted = append(emitted, ev.Paths...)
		return nil
	}
	if err := st.Feed([]byte("P 192.0.2.0/24\n"), emit); err != nil {
		t.Fatal(err)
	}
	midCount = totalCount
	if midCount != 0 {
		t.Fatalf("expected 0 mid-stream emissions for Fillup template, got %d", midCount)
	}
	if err := st.Feed([]byte("NH 10.0.0.9\n"), emit); err != nil {
		t.Fatal(err)
	}
	res, err := st.Finish(emit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != pb.ParseStatus_PARSE_STATUS_OK || len(emitted) != 1 || emitted[0].GetNexthop() != "10.0.0.9" {
		t.Fatalf("Fillup fallback got res=%v paths=%+v", res, emitted)
	}
}

func TestTextFSMStreamMidStreamError(t *testing.T) {
	st := TextFSMParser{}.NewStream(OpBGPSummary, Config{Template: "juniper_junos_show_bgp_summary"})
	defer st.Close()

	emit := func(StreamEvent) error { return nil }
	chunk := "Groups: 1 Peers: 1 Down peers: 0\nPeer                     AS      InPkt     OutPkt    OutQ   Flaps Last Up/Dwn State|#Active/Received/Accepted/Damped...\n10.0.0.2              65001          1          1       0       0       1d02h Establ\n  inet.0: 1/2/1/0\n198.51.100.9+179      64510         10         10       0       0        1:00 Establ.\n"
	if err := st.Feed([]byte(chunk), emit); err != nil {
		t.Fatal(err)
	}
	res, err := st.Finish(emit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != pb.ParseStatus_PARSE_STATUS_PARSE_FAILED {
		t.Fatalf("Status = %v, want PARSE_FAILED on mid-stream TextFSM Error rule", res.Status)
	}
}

// TestTextFSMStreamPingAndTraceroute verifies incremental live stats/hops are emitted during Feed before Finish.
func TestTextFSMStreamPingAndTraceroute(t *testing.T) {
	t.Run("arista_eos_ping", func(t *testing.T) {
		st := TextFSMParser{}.NewStream(OpPing, Config{Template: "arista_eos_ping"})
		defer st.Close()

		var live []*pb.PingStats
		emit := func(ev StreamEvent) error {
			if ev.Ping != nil {
				live = append(live, ev.Ping)
			}
			return nil
		}
		if err := st.Feed([]byte("PING 1.1.1.1 (1.1.1.1) from 10.0.0.1 : 56(84) bytes of data.\n"), emit); err != nil {
			t.Fatal(err)
		}
		if len(live) != 0 {
			t.Fatalf("expected 0 stats after header only, got %d", len(live))
		}
		if err := st.Feed([]byte("64 bytes from 1.1.1.1: icmp_seq=1 ttl=58 time=2.00 ms\n"), emit); err != nil {
			t.Fatal(err)
		}
		if len(live) != 1 || live[0].PacketsReceived != 1 || live[0].Target != "1.1.1.1" || live[0].Source != "10.0.0.1" {
			t.Fatalf("live after reply 1 = %+v", live)
		}
		if err := st.Feed([]byte("64 bytes from 1.1.1.1: icmp_seq=3 ttl=58 time=4.00 ms\n"), emit); err != nil {
			t.Fatal(err)
		}
		if len(live) != 2 || live[1].PacketsSent != 3 || live[1].PacketsReceived != 2 || live[1].RttAvgMs != 3 {
			t.Fatalf("live after reply 2 = %+v", live)
		}
		if err := st.Feed([]byte("3 packets transmitted, 2 received, 33.3% packet loss\nrtt min/avg/max/mdev = 2.0/3.0/4.0/1.0 ms\n"), emit); err != nil {
			t.Fatal(err)
		}
		res, err := st.Finish(emit)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != pb.ParseStatus_PARSE_STATUS_OK {
			t.Fatalf("Status = %v, want OK", res.Status)
		}
		if len(live) != 2 {
			t.Fatalf("expected 2 live reply events (no duplicate summary event), got %d", len(live))
		}
		stats, ok := res.Payload.(*pb.PingStats)
		if !ok || stats.PacketsSent != 3 || stats.PacketsReceived != 2 || stats.RttMdevMs != 1 {
			t.Fatalf("final stats = %+v", res.Payload)
		}
	})

	t.Run("line_buffer_overflow", func(t *testing.T) {
		st := TextFSMParser{}.NewStream(OpBGPRoute, Config{Template: "arista_eos_show_bgp_paths"})
		defer st.Close()

		if err := st.Feed([]byte(strings.Repeat("a", 4*1024*1024+1)), nil); err != nil {
			t.Fatal(err)
		}
		res, err := st.Finish(nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != pb.ParseStatus_PARSE_STATUS_PARSE_FAILED {
			t.Fatalf("Status = %v, want PARSE_FAILED on oversized newline-free line", res.Status)
		}
	})

	t.Run("mikrotik_routeros_ping", func(t *testing.T) {
		st := TextFSMParser{}.NewStream(OpPing, Config{Template: "mikrotik_routeros_ping"})
		defer st.Close()

		var live []*pb.PingStats
		emit := func(ev StreamEvent) error {
			if ev.Ping != nil {
				live = append(live, ev.Ping)
			}
			return nil
		}
		if err := st.Feed([]byte("  SEQ HOST                                     SIZE TTL TIME       STATUS\n    0 1.1.1.1                                    56  58 1ms500us  echo reply\n"), emit); err != nil {
			t.Fatal(err)
		}
		if len(live) != 1 || live[0].PacketsSent != 1 || live[0].PacketsReceived != 1 || live[0].RttMinMs != 1.5 {
			t.Fatalf("mikrotik live after seq 0 = %+v", live)
		}
		if err := st.Feed([]byte("    sent=1 received=1 packet-loss=0% min-rtt=1ms500us avg-rtt=1ms500us\n      max-rtt=1ms500us \n"), emit); err != nil {
			t.Fatal(err)
		}
		res, err := st.Finish(emit)
		if err != nil {
			t.Fatal(err)
		}
		if res.Status != pb.ParseStatus_PARSE_STATUS_OK {
			t.Fatalf("Status = %v, want OK", res.Status)
		}
	})

	t.Run("arista_eos_traceroute", func(t *testing.T) {
		st := TextFSMParser{}.NewStream(OpTraceroute, Config{Template: "arista_eos_traceroute"})
		defer st.Close()

		var hops []*pb.TracerouteHop
		emit := func(ev StreamEvent) error {
			hops = append(hops, ev.Hops...)
			return nil
		}
		if err := st.Feed([]byte("traceroute to 1.1.1.1 (1.1.1.1) from 10.0.0.1\n 1  gw (10.0.0.254)  0.5 ms\n"), emit); err != nil {
			t.Fatal(err)
		}
		if len(hops) != 1 || hops[0].Ttl != 1 || len(hops[0].Probes) != 1 || hops[0].Probes[0].Ip != "10.0.0.254" {
			t.Fatalf("mid-stream hop 1 = %+v", hops)
		}
		if err := st.Feed([]byte(" 2  *\n"), emit); err != nil {
			t.Fatal(err)
		}
		if len(hops) != 2 || hops[1].Ttl != 2 || len(hops[1].Probes) != 1 || hops[1].Probes[0].Ip != "" {
			t.Fatalf("mid-stream hop 2 = %+v", hops)
		}
		res, err := st.Finish(emit)
		if err != nil {
			t.Fatal(err)
		}
		tp, ok := res.Payload.(*pb.TracerouteParsed)
		if res.Status != pb.ParseStatus_PARSE_STATUS_OK || !ok || len(tp.Hops) != 2 || tp.Target != "1.1.1.1" || tp.Source != "10.0.0.1" {
			t.Fatalf("final traceroute = %+v (status %v)", res.Payload, res.Status)
		}
	})

	t.Run("nokia_sros_traceroute_ttl_merge", func(t *testing.T) {
		st := TextFSMParser{}.NewStream(OpTraceroute, Config{Template: "nokia_sros_traceroute"})
		defer st.Close()

		var emitted []*pb.TracerouteHop
		emit := func(ev StreamEvent) error {
			emitted = append(emitted, ev.Hops...)
			return nil
		}
		chunk := "traceroute to 1.1.1.1 from 10.0.0.1, 30 hops max\n" +
			"  1  10.0.0.254  1.0 ms  *  *\n" +
			"  1  gw2 (10.0.0.253)  2.0 ms  3.0 ms\n"
		if err := st.Feed([]byte(chunk), emit); err != nil {
			t.Fatal(err)
		}
		if len(emitted) != 1 || len(emitted[0].Probes) != 3 {
			t.Fatalf("expected merged TTL 1 hop with 3 probes, got %+v", emitted)
		}
		res, err := st.Finish(emit)
		if err != nil {
			t.Fatal(err)
		}
		tp := res.Payload.(*pb.TracerouteParsed)
		if len(tp.Hops) != 1 || len(tp.Hops[0].Probes) != 3 {
			t.Fatalf("final merged hops = %+v", tp.Hops)
		}
	})
}

// TestTextFSMStreamBatchingAfterFirstRow verifies immediate first-row emission followed by DefaultStreamBatchSize batching.
func TestTextFSMStreamBatchingAfterFirstRow(t *testing.T) {
	st := TextFSMParser{}.NewStream(OpBGPRoute, Config{Template: "arista_eos_show_bgp_paths"})
	defer st.Close()

	var batches []int
	total := 0
	emit := func(ev StreamEvent) error {
		if len(ev.Paths) > 0 {
			batches = append(batches, len(ev.Paths))
			total += len(ev.Paths)
		}
		return nil
	}

	makeEntry := func(i int) string {
		return fmt.Sprintf(
			"BGP routing table entry for 10.%d.%d.0/24\n Paths: (1 available, best #1)\n  65001\n    10.0.0.1 from 10.0.0.1 (10.0.0.1)\n      Origin IGP, metric 0, localpref 100, weight 0, valid, external\n      Last update: 1d02h ago\n",
			(i>>8)&0xff, i&0xff,
		)
	}

	if err := st.Feed([]byte(makeEntry(0)), emit); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0] != 1 {
		t.Fatalf("expected immediate first batch of 1 path, got %v", batches)
	}

	// Feeding small chunks of 10 paths at a time must buffer until DefaultStreamBatchSize (500).
	for base := 1; base < 510; base += 10 {
		var sb strings.Builder
		for j := 0; j < 10; j++ {
			sb.WriteString(makeEntry(base + j))
		}
		if err := st.Feed([]byte(sb.String()), emit); err != nil {
			t.Fatal(err)
		}
	}
	if len(batches) != 2 || batches[1] != DefaultStreamBatchSize {
		t.Fatalf("expected second batch of %d paths before Finish, got %v", DefaultStreamBatchSize, batches)
	}
	res, err := st.Finish(emit)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != pb.ParseStatus_PARSE_STATUS_OK || total != 511 || len(batches) != 3 || batches[2] != 10 {
		t.Fatalf("unexpected final batches=%v total=%d res=%+v", batches, total, res)
	}
}

type parsedTestResult struct {
	Ping       *pb.PingStats
	Traceroute *pb.TracerouteParsed
	BgpSummary *pb.BGPSummaryParsed
	BgpPaths   *pb.BGPPaths
}

func mustParseAll(t *testing.T, tmpl, out string) parsedTestResult {
	t.Helper()
	var op Op
	switch {
	case strings.HasSuffix(tmpl, "_ping"):
		op = OpPing
	case strings.HasSuffix(tmpl, "_traceroute"):
		op = OpTraceroute
	case strings.HasSuffix(tmpl, "_summary"), strings.HasSuffix(tmpl, "_protocols"), strings.HasSuffix(tmpl, "_session"):
		op = OpBGPSummary
	default:
		op = OpBGPRoute
	}
	r := TextFSMParser{}.Parse(op, []byte(out), Config{Template: tmpl})
	if r.Status != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("%s (%s): Parse status = %v, want OK", tmpl, op, r.Status)
	}
	var res parsedTestResult
	switch p := r.Payload.(type) {
	case *pb.PingStats:
		res.Ping = p
	case *pb.TracerouteParsed:
		res.Traceroute = p
	case *pb.BGPSummaryParsed:
		res.BgpSummary = p
	case *pb.BGPPaths:
		res.BgpPaths = p
	default:
		t.Fatalf("%s (%s): unexpected payload type %T", tmpl, op, r.Payload)
	}
	return res
}

func TestTemplateAuditRegressions_TracerouteAndPing(t *testing.T) {
	t.Run("cisco_ios_traceroute_mpls_ecmp_stars_ipv6", func(t *testing.T) {
		const out = `Tracing the route to 2001:db8::1

  1 2001:db8:1::1 [MPLS: Label 24001 Exp 0] 2 msec 1 msec 3 msec
  2 * 198.51.100.1 [AS 65001] 4 msec !H 198.51.100.2 5 msec
    198.51.100.3 6 msec !N
`
		got := mustParseAll(t, "cisco_ios_traceroute", out)
		tp := got.Traceroute
		if tp == nil || tp.Target != "2001:db8::1" || len(tp.Hops) != 2 {
			t.Fatalf("unexpected traceroute: %+v", tp)
		}
		if tp.Hops[0].Ttl != 1 || len(tp.Hops[0].Probes) != 3 || tp.Hops[0].Probes[0].Ip != "2001:db8:1::1" || tp.Hops[0].Probes[2].RttMs != 3 {
			t.Fatalf("unexpected hop 1: %+v", tp.Hops[0])
		}
		if m := tp.Hops[0].Probes[0].MplsLabels; len(m) != 1 || m[0].Label != 24001 || m[0].Exp != 0 || !m[0].BottomOfStack {
			t.Errorf("expected Cisco [MPLS: Label 24001 Exp 0], got %+v", m)
		}
		if tp.Hops[1].Ttl != 2 || len(tp.Hops[1].Probes) != 4 {
			t.Fatalf("unexpected hop 2 probes count (%d): %+v", len(tp.Hops[1].Probes), tp.Hops[1])
		}
		if tp.Hops[1].Probes[0].Ip != "" || tp.Hops[1].Probes[0].RttMs != 0 {
			t.Errorf("expected leading * probe on hop 2, got %+v", tp.Hops[1].Probes[0])
		}
		if tp.Hops[1].Probes[1].Ip != "198.51.100.1" || tp.Hops[1].Probes[1].Asn != 65001 || tp.Hops[1].Probes[1].RttMs != 4 ||
			!slices.Equal(tp.Hops[1].Probes[1].Annotations, []string{"!H"}) {
			t.Errorf("unexpected hop 2 probe 2: %+v", tp.Hops[1].Probes[1])
		}
		if tp.Hops[1].Probes[2].Ip != "198.51.100.2" || tp.Hops[1].Probes[2].RttMs != 5 {
			t.Errorf("unexpected hop 2 probe 3: %+v", tp.Hops[1].Probes[2])
		}
		if tp.Hops[1].Probes[3].Ip != "198.51.100.3" || tp.Hops[1].Probes[3].RttMs != 6 ||
			!slices.Equal(tp.Hops[1].Probes[3].Annotations, []string{"!N"}) {
			t.Errorf("unexpected hop 2 probe 4: %+v", tp.Hops[1].Probes[3])
		}
	})

	t.Run("nokia_sros_traceroute_ecmp_stars_mpls", func(t *testing.T) {
		const out = `traceroute to 20.112.250.133, 30 hops max, 40 byte packets
  1  core-1.example (192.0.2.1) <MPLS:L=24399,E=1,S=1,T=1>  1.10 ms  1.20 ms  1.30 ms
  2  * edge-a (198.51.100.1)  4.50 ms edge-b (198.51.100.2)  4.80 ms
  3  edge-c (198.51.100.3)  5.10 ms * *
`
		got := mustParseAll(t, "nokia_sros_traceroute", out)
		tp := got.Traceroute
		if tp == nil || len(tp.Hops) != 3 {
			t.Fatalf("unexpected nokia traceroute: %+v", tp)
		}
		if len(tp.Hops[0].Probes) != 3 || tp.Hops[0].Probes[0].Hostname != "core-1.example" || tp.Hops[0].Probes[2].RttMs != 1.30 {
			t.Errorf("unexpected hop 1: %+v", tp.Hops[0])
		}
		if m := tp.Hops[0].Probes[0].MplsLabels; len(m) != 1 || m[0].Label != 24399 || m[0].Exp != 1 || !m[0].BottomOfStack || m[0].Ttl != 1 {
			t.Errorf("expected Nokia MPLS label 24399, got %+v", m)
		}
		if len(tp.Hops[1].Probes) != 3 || tp.Hops[1].Probes[0].Ip != "" || tp.Hops[1].Probes[1].Ip != "198.51.100.1" || tp.Hops[1].Probes[2].Ip != "198.51.100.2" {
			t.Errorf("unexpected hop 2: %+v", tp.Hops[1])
		}
		if len(tp.Hops[2].Probes) != 1 || tp.Hops[2].Probes[0].Ip != "198.51.100.3" || tp.Hops[2].Probes[0].RttMs != 5.10 {
			t.Errorf("unexpected hop 3: %+v", tp.Hops[2])
		}
	})

	t.Run("cisco_ios_ping_derived_loss", func(t *testing.T) {
		const out0 = `Sending 5, 100-byte ICMP Echos to 192.0.2.1, timeout is 2 seconds:
.....
Success rate is 0 percent (0/5)
`
		got0 := mustParseAll(t, "cisco_ios_ping", out0)
		if got0.Ping == nil || got0.Ping.PacketsSent != 5 || got0.Ping.PacketsReceived != 0 || got0.Ping.LossPct != 100 {
			t.Fatalf("unexpected 0/5 ping: %+v", got0.Ping)
		}

		const out40 = `Sending 5, 100-byte ICMP Echos to 192.0.2.1, timeout is 2 seconds:
!..!
Success rate is 60 percent (3/5), round-trip min/avg/max = 1/2/3 ms
`
		got40 := mustParseAll(t, "cisco_ios_ping", out40)
		if got40.Ping == nil || got40.Ping.PacketsSent != 5 || got40.Ping.PacketsReceived != 3 || got40.Ping.LossPct != 40 {
			t.Fatalf("unexpected 3/5 ping: %+v", got40.Ping)
		}
	})

	t.Run("arista_eos_ping_errors_clause", func(t *testing.T) {
		const out = `PING 192.0.2.1 (192.0.2.1) from 198.51.100.1 : 72(100) bytes of data.

--- 192.0.2.1 ping statistics ---
5 packets transmitted, 0 received, +5 errors, 100% packet loss, time 4000ms
`
		got := mustParseAll(t, "arista_eos_ping", out)
		if got.Ping == nil || got.Ping.Target != "192.0.2.1" || got.Ping.Source != "198.51.100.1" || got.Ping.PacketsSent != 5 || got.Ping.PacketsReceived != 0 || got.Ping.LossPct != 100 {
			t.Fatalf("unexpected arista ping: %+v", got.Ping)
		}
	})

	t.Run("mikrotik_routeros_ping_loss_us_singleline", func(t *testing.T) {
		const outLoss = `  SEQ HOST                                     SIZE TTL TIME       STATUS
    0 192.0.2.1                                                  timeout
    1 192.0.2.1                                                  timeout
    sent=2 received=0 packet-loss=100%
`
		gotLoss := mustParseAll(t, "mikrotik_routeros_ping", outLoss)
		if gotLoss.Ping == nil || gotLoss.Ping.PacketsSent != 2 || gotLoss.Ping.PacketsReceived != 0 || gotLoss.Ping.LossPct != 100 {
			t.Fatalf("unexpected mikrotik 100%% loss ping: %+v", gotLoss.Ping)
		}

		const outSingle = `  SEQ HOST                                     SIZE TTL TIME       STATUS
    0 192.0.2.1                                  56  64 450us
    sent=1 received=1 packet-loss=0% min-rtt=0ms450us avg-rtt=0ms450us max-rtt=0ms450us
`
		gotSingle := mustParseAll(t, "mikrotik_routeros_ping", outSingle)
		if gotSingle.Ping == nil || gotSingle.Ping.Target != "192.0.2.1" || gotSingle.Ping.PacketsSent != 1 || gotSingle.Ping.PacketsReceived != 1 || gotSingle.Ping.RttAvgMs != 0.45 {
			t.Fatalf("unexpected mikrotik single-line us ping: %+v", gotSingle.Ping)
		}
	})
}

func TestTemplateAuditRegressions_BIRDAndArista(t *testing.T) {
	t.Run("bird_show_route_multiprefix_ecmp_tuples", func(t *testing.T) {
		const out = `Table master4:
192.0.2.0/24         unicast [peer_a 12:00:00] * (100) [AS65001i]
	via 198.51.100.1 on eth0
	Type: BGP univ
	BGP.origin: IGP
	BGP.as_path: 65001
	BGP.next_hop: 198.51.100.1
	BGP.med: 20
	BGP.local_pref: 150
	BGP.community: (65000,100) (65000, 200)
                     unicast [peer_b 12:00:00] (100) [i]
	via 198.51.100.2 on eth0
	Type: BGP univ
	BGP.origin: IGP
	BGP.as_path:
	BGP.next_hop: 198.51.100.2
	BGP.local_pref: 100
198.51.100.0/24      unicast [peer_c 12:00:00] * (100) [AS65002i]
	via 203.0.113.1 on eth0
	Type: BGP univ
	BGP.origin: EGP
	BGP.as_path: 65002
	BGP.next_hop: 203.0.113.1
	BGP.large_community: (203038, 1, 100)
`
		got := mustParseAll(t, "bird_show_route", out)
		if got.BgpPaths == nil || len(got.BgpPaths.Paths) != 3 {
			t.Fatalf("expected 3 paths, got %+v", got.BgpPaths)
		}
		p0, p1, p2 := got.BgpPaths.Paths[0], got.BgpPaths.Paths[1], got.BgpPaths.Paths[2]
		if p0.Prefix != "192.0.2.0/24" || !p0.Best || p0.Med != 20 || p0.LocalPref != 150 || !equalStr(p0.Communities, []string{"65000:100", "65000:200"}) {
			t.Errorf("unexpected p0: %+v", p0)
		}
		if p1.Prefix != "192.0.2.0/24" || p1.Best || p1.Nexthop != "198.51.100.2" || len(p1.AsPath) != 0 {
			t.Errorf("unexpected p1 (ECMP without prefix repeat): %+v", p1)
		}
		if p2.Prefix != "198.51.100.0/24" || p2.Origin != "egp" || !equalStr(p2.LargeCommunities, []string{"203038:1:100"}) {
			t.Errorf("unexpected p2 (prefix must not be overwritten): %+v", p2)
		}
	})

	t.Run("bird_show_protocols_names_bird2_down", func(t *testing.T) {
		const out = `Name       Proto      Table      State  Since         Info
device1    Device     ---        up     2024-01-01
peer-a.v4  BGP        ---        up     2024-01-01    Established
  BGP state:          Established
    Neighbor address: 192.0.2.1
    Neighbor AS:      65001
    Routes:         10 imported, 2 filtered, 5 exported, 8 preferred
peer-b.v6  BGP        ---        start  2024-01-02    Idle
  BGP state:          Idle
    Neighbor address: 2001:db8::2
    Neighbor AS:      65002
`
		got := mustParseAll(t, "bird_show_protocols", out)
		if got.BgpSummary == nil || len(got.BgpSummary.Peers) != 2 {
			t.Fatalf("expected 2 BGP peers (ignoring device1), got %+v", got.BgpSummary)
		}
		p0, p1 := got.BgpSummary.Peers[0], got.BgpSummary.Peers[1]
		if p0.Description != "peer-a.v4" || p0.State != "established" || p0.PrefixesReceived != 10 || p0.PrefixesAccepted != 8 || p0.PrefixesSent != 5 {
			t.Errorf("unexpected p0: %+v", p0)
		}
		if p1.Description != "peer-b.v6" || p1.State != "idle" || p1.PeerIp != "2001:db8::2" || p1.PeerAsn != 65002 {
			t.Errorf("unexpected p1 (idle without Routes:): %+v", p1)
		}
	})

	t.Run("arista_eos_show_bgp_paths_single_record_local_set_named_comm", func(t *testing.T) {
		const out = `BGP routing table information for VRF default
Router identifier 192.0.2.1, local AS number 203038
BGP routing table entry for 203.0.113.0/24
 Paths: 2 available
  65001 {65002 65003}
    198.51.100.1 from 198.51.100.1 (198.51.100.1)
      Origin IGP, metric 10, localpref 100, IGP metric 0, weight 0, tag 0
      Received 00:05:00 ago, valid, external, best
      Community: 65000:100 no-export
      Rx SAFI: Unicast
      Last update: 00:05:00 ago
  Local
    0.0.0.0 from 0.0.0.0 (192.0.2.1)
      Origin IGP, metric 0, localpref 100, weight 32768, valid, local, best
`
		got := mustParseAll(t, "arista_eos_show_bgp_paths", out)
		if got.BgpPaths == nil || len(got.BgpPaths.Paths) != 2 {
			t.Fatalf("expected exactly 2 paths (no double record on Rx SAFI + Last update), got %d: %+v", len(got.BgpPaths.GetPaths()), got.BgpPaths)
		}
		p0, p1 := got.BgpPaths.Paths[0], got.BgpPaths.Paths[1]
		if !equalU32(p0.AsPath, []uint32{65001, 65002, 65003}) || !equalStr(p0.Communities, []string{"65000:100", "no-export"}) || !p0.Best {
			t.Errorf("unexpected p0: %+v", p0)
		}
		if len(p1.AsPath) != 0 || !p1.Best || p1.Nexthop != "0.0.0.0" {
			t.Errorf("unexpected Local p1 without Rx SAFI/Last update: %+v", p1)
		}
	})

	t.Run("arista_eos_show_bgp_table_filldown_and_wrapped_ipv6", func(t *testing.T) {
		const out = `BGP routing table information for VRF default
Router identifier 192.0.2.1, local AS number 203038
          Network                Next Hop              Metric  AIGP       LocPref Weight  Path
 * >      192.0.2.0/24           198.51.100.1          0       -          100     0       65001 i
 *                               198.51.100.2          10      -          90      0       65002 e
 * >      2001:db8:abcd:ef01::/64
                                 2001:db8::1           0       -          100     0       65003 ?
`
		got := mustParseAll(t, "arista_eos_show_bgp_table", out)
		if got.BgpPaths == nil || len(got.BgpPaths.Paths) != 3 {
			t.Fatalf("expected 3 paths, got %+v", got.BgpPaths)
		}
		if got.BgpPaths.Paths[1].Prefix != "192.0.2.0/24" || got.BgpPaths.Paths[1].Best || got.BgpPaths.Paths[1].Nexthop != "198.51.100.2" {
			t.Errorf("unexpected alternate path: %+v", got.BgpPaths.Paths[1])
		}
		if got.BgpPaths.Paths[2].Prefix != "2001:db8:abcd:ef01::/64" || !got.BgpPaths.Paths[2].Best || got.BgpPaths.Paths[2].Nexthop != "2001:db8::1" || got.BgpPaths.Paths[2].Origin != "?" {
			t.Errorf("unexpected wrapped IPv6 path: %+v", got.BgpPaths.Paths[2])
		}
	})

	t.Run("arista_and_cisco_bgp_summary_wrapped_ipv6_and_paren_state", func(t *testing.T) {
		const aristaOut = `BGP summary information for VRF default
Router identifier 192.0.2.1, local AS number 203038
Neighbor        V AS           MsgRcvd   MsgSent  InQ OutQ  Up/Down State   PfxRcd  PfxAcc
2001:db8:abcd:ef01::1
                4 65001            100       120    0    0 01:02:03 Idle (No route) 0      0
`
		gotArista := mustParseAll(t, "arista_eos_show_bgp_summary", aristaOut)
		if gotArista.BgpSummary == nil || len(gotArista.BgpSummary.Peers) != 1 {
			t.Fatalf("arista: expected 1 wrapped peer, got %+v", gotArista.BgpSummary)
		}
		pa := gotArista.BgpSummary.Peers[0]
		if pa.PeerIp != "2001:db8:abcd:ef01::1" || pa.PeerAsn != 65001 || pa.State != "idle (no route)" {
			t.Errorf("arista: unexpected peer: %+v", pa)
		}

		const ciscoOut = `BGP router identifier 192.0.2.1, local AS number 203038
Neighbor        V           AS MsgRcvd MsgSent   TblVer  InQ OutQ Up/Down  State/PfxRcd
2001:db8:abcd:ef01::1
                4        65001     100     120        1    0    0 01:02:03 Idle (Admin)
`
		gotCisco := mustParseAll(t, "cisco_ios_show_bgp_summary", ciscoOut)
		if gotCisco.BgpSummary == nil || len(gotCisco.BgpSummary.Peers) != 1 {
			t.Fatalf("cisco: expected 1 wrapped peer, got %+v", gotCisco.BgpSummary)
		}
		pc := gotCisco.BgpSummary.Peers[0]
		if pc.PeerIp != "2001:db8:abcd:ef01::1" || pc.PeerAsn != 65001 || pc.State != "idle (admin)" {
			t.Errorf("cisco: unexpected peer: %+v", pc)
		}
	})
}

func TestTemplateAuditRegressions_CiscoJunOSNokiaMikroTik(t *testing.T) {
	t.Run("cisco_ios_show_bgp_paths_metric_local_flags_no_update", func(t *testing.T) {
		const out = `BGP routing table entry for 192.0.2.0/24, version 10
Paths: (2 available, best #1, table default)
  Advertised to update-groups:
     1
  Refresh Epoch 1
  65001
    198.51.100.1 (metric 10) from 198.51.100.1 (198.51.100.1)
      Origin IGP, metric 5, localpref 100, valid, external, best, multipath
      Community: 65000:100 no-export
      rx pathid: 0, tx pathid: 0x0
      Updated on Jan 1 2024 00:00:00 UTC
  Local
    0.0.0.0 from 0.0.0.0 (192.0.2.1)
      Origin IGP, localpref 100, weight 32768, valid, sourced, local, best
`
		got := mustParseAll(t, "cisco_ios_show_bgp_paths", out)
		if got.BgpPaths == nil || len(got.BgpPaths.Paths) != 2 {
			t.Fatalf("expected 2 paths, got %+v", got.BgpPaths)
		}
		p0, p1 := got.BgpPaths.Paths[0], got.BgpPaths.Paths[1]
		if p0.Nexthop != "198.51.100.1" || p0.PeerIp != "198.51.100.1" || !p0.Best || !equalStr(p0.Communities, []string{"65000:100", "no-export"}) {
			t.Errorf("unexpected cisco p0: %+v", p0)
		}
		if len(p1.AsPath) != 0 || !p1.Best || p1.Nexthop != "0.0.0.0" {
			t.Errorf("unexpected cisco Local p1: %+v", p1)
		}
	})

	t.Run("juniper_junos_show_route_bgp_no_localpref_empty_aspath_asset", func(t *testing.T) {
		const out = `inet.0: 10 destinations, 10 routes (10 active, 0 holddown, 0 hidden)
192.0.2.0/24 (2 entries, 1 announced)
     *BGP    Preference: 170/-101
             Next hop type: Indirect
             Next hop: 198.51.100.1 via et-0/0/0.0, selected
             Protocol next hop: 198.51.100.1
             State: <Active Int Ext>
             Peer AS: 65001
             Age: 10:00 	Metric: 5
             AS path: I
             Communities: 65000:100 no-export
      BGP    Preference: 170/-101
             Next hop: 198.51.100.2 via et-0/0/1.0
             State: <Int Ext>
             Peer AS: 65002
             Age: 05:00
             Localpref: 200
             AS path: 65002 {65003} I (Originator)
`
		got := mustParseAll(t, "juniper_junos_show_route_bgp", out)
		if got.BgpPaths == nil || len(got.BgpPaths.Paths) != 2 {
			t.Fatalf("expected 2 junos paths, got %+v", got.BgpPaths)
		}
		p0, p1 := got.BgpPaths.Paths[0], got.BgpPaths.Paths[1]
		if !p0.Best || len(p0.AsPath) != 0 || p0.Origin != "i" || p0.Med != 5 || !equalStr(p0.Communities, []string{"65000:100", "no-export"}) {
			t.Errorf("unexpected junos p0 without Localpref: %+v", p0)
		}
		if p1.Best || p1.LocalPref != 200 || !equalU32(p1.AsPath, []uint32{65002, 65003}) || p1.Origin != "i" {
			t.Errorf("unexpected junos p1 with AS-set + Originator: %+v", p1)
		}
	})

	t.Run("nokia_sros_show_bgp_routes_and_summary", func(t *testing.T) {
		const routesOut = `===============================================================================
BGP Router ID:192.0.2.1        AS:203038      Local AS:203038
===============================================================================
-------------------------------------------------------------------------------
Network        : 192.0.2.0/24                   Nexthop         : 198.51.100.1
Peer           : 198.51.100.1
From           : 198.51.100.1
Origin IGP     : IGP                            Local Pref.     : 100
MED            : 50
AS-Path        : No As-Path
Community      : No Community Members
Flags          : Used  Valid  Best  IGP
-------------------------------------------------------------------------------
`
		gotRoutes := mustParseAll(t, "nokia_sros_show_bgp_routes", routesOut)
		if gotRoutes.BgpPaths == nil || len(gotRoutes.BgpPaths.Paths) != 1 {
			t.Fatalf("expected 1 nokia route without Age :, got %+v", gotRoutes.BgpPaths)
		}
		rp := gotRoutes.BgpPaths.Paths[0]
		if rp.Prefix != "192.0.2.0/24" || !rp.Best || rp.Med != 50 || len(rp.AsPath) != 0 || len(rp.Communities) != 0 {
			t.Errorf("unexpected nokia route: %+v", rp)
		}

		const summaryOut = `===============================================================================
BGP Neighbor Summary
===============================================================================
Neighbor
Description
                   AS PktRcvd InQ  Up/Down   State|Rcv/Act/Sent (Addr Family)
                      PktSent OutQ
-------------------------------------------------------------------------------
fe80::1%eth0
                65535.1   100    0 00h05m00s 10/8/5 (IPv6)
                          120    0
-------------------------------------------------------------------------------
`
		gotSum := mustParseAll(t, "nokia_sros_show_bgp_summary", summaryOut)
		if gotSum.BgpSummary == nil || len(gotSum.BgpSummary.Peers) != 1 {
			t.Fatalf("expected 1 nokia summary peer, got %+v", gotSum.BgpSummary)
		}
		sp := gotSum.BgpSummary.Peers[0]
		if sp.PeerIp != "fe80::1%eth0" || sp.PeerAsn != 4294901761 || sp.State != "established" || sp.AddressFamily != "IPv6" {
			t.Errorf("unexpected nokia scoped-IPv6/asdot peer: %+v", sp)
		}
	})

	t.Run("mikrotik_routeros_session_routes_advertisements", func(t *testing.T) {
		const sessionOut = `Flags: E - established
 0   name="IX Peer"
     remote.address=192.0.2.10 .as=65001
     local.address=198.51.100.1 .as=203038
     state=idle
`
		gotSess := mustParseAll(t, "mikrotik_routeros_show_bgp_session", sessionOut)
		if gotSess.BgpSummary == nil || len(gotSess.BgpSummary.Peers) != 1 {
			t.Fatalf("expected 1 idle mikrotik session, got %+v", gotSess.BgpSummary)
		}
		sp := gotSess.BgpSummary.Peers[0]
		if sp.Description != "IX Peer" || sp.PeerIp != "192.0.2.10" || sp.PeerAsn != 65001 || sp.State != "idle" {
			t.Errorf("unexpected mikrotik idle session: %+v", sp)
		}

		const routesOut = `Flags: b - bgp, A - active
 0 Ab dst-address=192.0.2.0/24 gateway=198.51.100.1 immediate-gw=198.51.100.1
      belongs-to="bgp-IP-198.51.100.1"
      bgp.peer-cache-id=*1 .as-path="65001,65002" .local-pref=150 .origin=igp
      .communities=65000:100,no-export
`
		gotRoutes := mustParseAll(t, "mikrotik_routeros_show_bgp_routes", routesOut)
		if gotRoutes.BgpPaths == nil || len(gotRoutes.BgpPaths.Paths) != 1 {
			t.Fatalf("expected 1 mikrotik route, got %+v", gotRoutes.BgpPaths)
		}
		rp := gotRoutes.BgpPaths.Paths[0]
		if !rp.Best || rp.LocalPref != 150 || !equalU32(rp.AsPath, []uint32{65001, 65002}) || !equalStr(rp.Communities, []string{"65000:100", "no-export"}) {
			t.Errorf("unexpected mikrotik route: %+v", rp)
		}

		const advOut = ` 0 peer=peer1-1 dst=203.0.113.0/24 afi=ip4 local-pref=100 med=20
   nexthop=198.51.100.1 origin=0 communities=65000:100 large-communities=203038:1:100
`
		gotAdv := mustParseAll(t, "mikrotik_routeros_show_bgp_advertisements", advOut)
		if gotAdv.BgpPaths == nil || len(gotAdv.BgpPaths.Paths) != 1 {
			t.Fatalf("expected 1 mikrotik advertisement without as-path, got %+v", gotAdv.BgpPaths)
		}
		ap := gotAdv.BgpPaths.Paths[0]
		if ap.Prefix != "203.0.113.0/24" || ap.LocalPref != 100 || ap.Med != 20 || len(ap.AsPath) != 0 || !equalStr(ap.Communities, []string{"65000:100"}) || !equalStr(ap.LargeCommunities, []string{"203038:1:100"}) {
			t.Errorf("unexpected mikrotik advertisement: %+v", ap)
		}
	})
}
