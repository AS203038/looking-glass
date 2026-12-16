package parse

import (
	"strings"
	"testing"
)

func isAddrChar(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') || b == ':' || b == '.'
}

// FuzzParseLinuxPing verifies that parseLinuxPing never panics and enforces address character/colon invariants.
func FuzzParseLinuxPing(f *testing.F) {
	seeds := []string{
		linuxPingIPv4Sample,
		linuxPingLossSample,
		linuxPingIPv6Sample,
		"PING google.com(lh-in-x64.1e100.net (2a00:1450:4010:c01::64)) from 2a0d:bbc0:100:4::1 : 72 data bytes\n80 bytes from lh-in-x64.1e100.net (2a00:1450:4010:c01::64): icmp_seq=1 ttl=111 time=7.53 ms\n1 packets transmitted, 1 received, 0% packet loss\nrtt min/avg/max/mdev = 7.530/7.530/7.530/0.000 ms\n",
		"PING 2a00:1450:4010:c03::65(2a00:1450:4010:c03::65) from 2a0d:bbc0:100:4:: : 72 data bytes\n1 packets transmitted, 0 received, 100% packet loss\n",
		"PING 1.1.1.1 (1.1.1.1) from 10.0.0.1: 56(84) bytes of data.\n1 packets transmitted, 1 received, 0% packet loss\n",
		"invalid random text",
		"",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		stats := parseLinuxPing([]byte(input))
		if stats == nil {
			return
		}
		if strings.HasSuffix(stats.Source, ":") && !strings.HasSuffix(stats.Source, "::") {
			t.Errorf("Source %q ends with a single trailing colon", stats.Source)
		}
		for i := 0; i < len(stats.Target); i++ {
			if !isAddrChar(stats.Target[i]) {
				t.Errorf("Target %q contains non-address byte %q", stats.Target, stats.Target[i])
			}
		}
		for i := 0; i < len(stats.Source); i++ {
			if !isAddrChar(stats.Source[i]) {
				t.Errorf("Source %q contains non-address byte %q", stats.Source, stats.Source[i])
			}
		}
	})
}

// FuzzParseLinuxTraceroute verifies that parseLinuxTraceroute never panics under any string input.
func FuzzParseLinuxTraceroute(f *testing.F) {
	seeds := []string{
		linuxTracerouteSample,
		"invalid random text",
		"",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input string) {
		_ = parseLinuxTraceroute([]byte(input))
	})
}
