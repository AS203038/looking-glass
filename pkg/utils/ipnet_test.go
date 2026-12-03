package utils

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/AS203038/looking-glass/pkg/errs"
	yaml "gopkg.in/yaml.v2"
)

// TestNewIPNETValid verifies that valid IP and CIDR prefix strings are parsed correctly.
func TestNewIPNETValid(t *testing.T) {
	cases := []struct {
		input  string
		ip     string
		cidr   string
		family IPFamily
	}{
		{"1.1.1.1", "1.1.1.1", "32", IPv4},
		{"192.168.0.1/24", "192.168.0.1", "24", IPv4},
		{"2001:db8::1", "2001:db8::1", "128", IPv6},
		{"2001:db8::1/64", "2001:db8::1", "64", IPv6},
		{"0.0.0.0", "0.0.0.0", "32", IPv4},
		{"::", "::", "128", IPv6},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			got, err := NewIPNET(tc.input)
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.input, err)
			}
			if got.IP != tc.ip {
				t.Errorf("IP = %q, want %q", got.IP, tc.ip)
			}
			if got.CIDR != tc.cidr {
				t.Errorf("CIDR = %q, want %q", got.CIDR, tc.cidr)
			}
			if got.Family != tc.family {
				t.Errorf("Family = %q, want %q", got.Family, tc.family)
			}
		})
	}
}

// TestNewIPNETInvalid verifies that invalid inputs return the correct sentinel errors.
func TestNewIPNETInvalid(t *testing.T) {
	cases := []struct {
		input       string
		expectedErr error
	}{
		{"", errs.IPInvalid},
		{"invalid", errs.IPInvalid},
		{"999.999.999.999", errs.IPInvalid},
		{"1.1.1.1/abc", errs.NetInvalid},
		{"1.1.1.1/33", errs.NetInvalid},
		{"2001:db8::1/129", errs.NetInvalid},
		{"1.1.1.1/", errs.NetInvalid},
		{"/128", errs.NetInvalid},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			_, err := NewIPNET(tc.input)
			if !errors.Is(err, tc.expectedErr) {
				t.Errorf("got error %v, want %v", err, tc.expectedErr)
			}
		})
	}
}

// TestIPNetHelpers verifies the helper methods of IPNet.
func TestIPNetHelpers(t *testing.T) {
	ip4, _ := NewIPNET("192.168.1.1/24")
	if !ip4.IsIPv4() {
		t.Errorf("expected IsIPv4() to be true")
	}
	if ip4.IsIPv6() {
		t.Errorf("expected IsIPv6() to be false")
	}
	if ip4.FamilyString() != "ipv4" {
		t.Errorf("FamilyString() = %q, want ipv4", ip4.FamilyString())
	}
	if ip4.String() != "192.168.1.1/24" {
		t.Errorf("String() = %q, want 192.168.1.1/24", ip4.String())
	}

	pfx4 := ip4.ToPrefix()
	if !pfx4.IsValid() || pfx4.String() != "192.168.1.1/24" || pfx4.Masked().String() != "192.168.1.0/24" {
		t.Errorf("ToPrefix() = %v (valid=%v), want 192.168.1.1/24 (masked 192.168.1.0/24)", pfx4, pfx4.IsValid())
	}

	addr4 := ip4.ToAddr()
	if !addr4.IsValid() || !addr4.Is4() || addr4.String() != "192.168.1.1" {
		t.Errorf("ToAddr() = %v (valid=%v, is4=%v), want 192.168.1.1", addr4, addr4.IsValid(), addr4.Is4())
	}

	ip6, _ := NewIPNET("2001:db8::1/64")
	if !ip6.IsIPv6() {
		t.Errorf("expected IsIPv6() to be true")
	}
	if ip6.IsIPv4() {
		t.Errorf("expected IsIPv4() to be false")
	}
	pfx6 := ip6.ToPrefix()
	if !pfx6.IsValid() || pfx6.String() != "2001:db8::1/64" || pfx6.Masked().String() != "2001:db8::/64" {
		t.Errorf("ip6.ToPrefix() = %v (valid=%v), want 2001:db8::1/64 (masked 2001:db8::/64)", pfx6, pfx6.IsValid())
	}
	addr6 := ip6.ToAddr()
	if !addr6.IsValid() || !addr6.Is6() || addr6.String() != "2001:db8::1" {
		t.Errorf("ip6.ToAddr() = %v (valid=%v, is6=%v), want 2001:db8::1", addr6, addr6.IsValid(), addr6.Is6())
	}
}

// TestNewIPNetFromProtobuf verifies protobuf conversion and hostname resolution.
func TestNewIPNetFromProtobuf(t *testing.T) {
	// 1. Literal IP
	ip, err := NewIPNetFromProtobuf("1.1.1.1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ip.IP != "1.1.1.1" {
		t.Errorf("got IP %q, want 1.1.1.1", ip.IP)
	}

	// 2. DNS Resolution of localhost
	ipDNS, err := NewIPNetFromProtobuf("localhost")
	if err != nil {
		t.Fatalf("unexpected error resolving localhost: %v", err)
	}
	if ipDNS.IP != "127.0.0.1" && ipDNS.IP != "::1" {
		t.Errorf("unexpected resolved IP for localhost: %q", ipDNS.IP)
	}

	// 3. Invalid Hostname / Empty Input
	_, err = NewIPNetFromProtobuf("")
	if !errors.Is(err, errs.IPInvalid) {
		t.Errorf("expected IPInvalid, got %v", err)
	}

	_, err = NewIPNetFromProtobuf("non-existent-hostname-xyz.invalid")
	if err == nil {
		t.Errorf("expected error for non-existent hostname")
	}
}

// TestIPNetUnmarshalYAML verifies unmarshaling an IPNet from a YAML document.
func TestIPNetUnmarshalYAML(t *testing.T) {
	type Config struct {
		IP *IPNet `yaml:"ip"`
	}

	yamlDoc := `ip: "192.168.1.1/24"`
	var cfg Config
	err := yaml.Unmarshal([]byte(yamlDoc), &cfg)
	if err != nil {
		t.Fatalf("failed to unmarshal yaml: %v", err)
	}

	if cfg.IP == nil {
		t.Fatalf("unmarshaled IP is nil")
	}

	if cfg.IP.IP != "192.168.1.1" || cfg.IP.CIDR != "24" || cfg.IP.Family != IPv4 {
		t.Errorf("unmarshaled IP mismatch: got %+v", cfg.IP)
	}

	// Test unmarshaling error on invalid IP
	invalidYamlDoc := `ip: "invalid-ip-net"`
	var cfgInvalid Config
	err = yaml.Unmarshal([]byte(invalidYamlDoc), &cfgInvalid)
	if err == nil {
		t.Errorf("expected error unmarshaling invalid IPNet")
	}
}

// TestIPNetCanonicalizationAndPublicValidation verifies RFC 5952 canonicalization,
// non-public IP range blocking, and publicOnly DNS/target rejection.
func TestIPNetCanonicalizationAndPublicValidation(t *testing.T) {
	canonCases := []struct {
		in   string
		want string
	}{
		{"2001:0db8:0000::0001/64", "2001:db8::1/64"},
		{"2001:0DB8:0000:0000::0001", "2001:db8::1/128"},
		{"1.1.1.1/8", "1.1.1.1/8"},
	}
	for _, tc := range canonCases {
		got, err := NewIPNET(tc.in)
		if err != nil {
			t.Fatalf("NewIPNET(%q): %v", tc.in, err)
		}
		if got.String() != tc.want {
			t.Errorf("NewIPNET(%q).String() = %q, want %q", tc.in, got.String(), tc.want)
		}
	}

	blocked := []string{
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"127.0.0.1",
		"169.254.169.254",
		"100.64.0.1",
		"224.0.0.1",
		"255.255.255.255",
		"0.0.0.0",
		"0.1.2.3",
		"240.0.0.1",
		"198.18.0.1",
		"192.0.0.1",
		"::",
		"::1",
		"fe80::1",
		"fc00::1",
		"fd12::1",
		"ff02::1",
		"64:ff9b::10.0.0.1",
		"::ffff:10.0.0.1",
	}
	for _, raw := range blocked {
		addr, err := netip.ParseAddr(raw)
		if err != nil {
			t.Fatalf("ParseAddr(%q): %v", raw, err)
		}
		if !IsNonPublicIP(addr) {
			t.Errorf("IsNonPublicIP(%q) = false, want true", raw)
		}
		if _, err := NewIPNetFromProtobufContext(context.Background(), raw, true); !errors.Is(err, errs.IPInvalid) {
			t.Errorf("NewIPNetFromProtobufContext(%q, publicOnly=true) err = %v, want errs.IPInvalid", raw, err)
		}
	}

	if _, err := NewIPNetFromProtobufContext(context.Background(), "localhost", true); !errors.Is(err, errs.IPInvalid) {
		t.Errorf("NewIPNetFromProtobufContext(\"localhost\", publicOnly=true) err = %v, want errs.IPInvalid", err)
	}

	public := []string{"1.1.1.1", "8.8.8.8", "192.0.2.1", "2606:4700:4700::1111"}
	for _, raw := range public {
		addr := netip.MustParseAddr(raw)
		if IsNonPublicIP(addr) {
			t.Errorf("IsNonPublicIP(%q) = true, want false", raw)
		}
		if _, err := NewIPNetFromProtobufContext(context.Background(), raw, true); err != nil {
			t.Errorf("NewIPNetFromProtobufContext(%q, publicOnly=true) err = %v, want nil", raw, err)
		}
	}
}

// TestNewIPNETPreservesAddressFamily guards against net.IP.String() cross-encoding
// IPv6 addresses (such as IPv4-mapped ::ffff:a.b.c.d or IPv4-compatible ::a.b.c.d)
// as IPv4 or vice versa.
func TestNewIPNETPreservesAddressFamily(t *testing.T) {
	cases := []struct {
		input      string
		wantIP     string
		wantCIDR   string
		wantFamily IPFamily
		wantIPv4   bool
	}{
		// IPv4-mapped IPv6 (dotted & hex forms) must stay IPv6 and never become bare IPv4.
		{"::ffff:1.1.1.1", "::ffff:1.1.1.1", "128", IPv6, false},
		{"::ffff:192.0.2.1/128", "::ffff:192.0.2.1", "128", IPv6, false},
		{"::ffff:192.0.2.0/120", "::ffff:192.0.2.0", "120", IPv6, false},
		{"::ffff:0101:0101", "::ffff:1.1.1.1", "128", IPv6, false},
		{"0000:0000:0000:0000:0000:ffff:0101:0101", "::ffff:1.1.1.1", "128", IPv6, false},
		{"::ffff:c000:0201/128", "::ffff:192.0.2.1", "128", IPv6, false},
		// Deprecated IPv4-compatible IPv6 must stay IPv6 and never become bare IPv4.
		{"::1.1.1.1", "::101:101", "128", IPv6, false},
		{"::192.0.2.1/128", "::c000:201", "128", IPv6, false},
		// Unspecified/loopback IPv6 stay IPv6.
		{"::", "::", "128", IPv6, false},
		{"0:0:0:0:0:0:0:0", "::", "128", IPv6, false},
		{"::1", "::1", "128", IPv6, false},
		// Pure IPv4 stays 4-byte IPv4 without colons.
		{"0.0.0.0", "0.0.0.0", "32", IPv4, true},
		{"1.1.1.1", "1.1.1.1", "32", IPv4, true},
		{"192.0.2.1/24", "192.0.2.1", "24", IPv4, true},
		{"255.255.255.255", "255.255.255.255", "32", IPv4, true},
	}

	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			got, err := NewIPNET(tc.input)
			if err != nil {
				t.Fatalf("NewIPNET(%q) err = %v", tc.input, err)
			}
			if got.IP != tc.wantIP || got.CIDR != tc.wantCIDR || got.Family != tc.wantFamily {
				t.Fatalf("NewIPNET(%q) = %+v, want IP=%q CIDR=%q Family=%q",
					tc.input, got, tc.wantIP, tc.wantCIDR, tc.wantFamily)
			}
			addr, err := netip.ParseAddr(got.IP)
			if err != nil {
				t.Fatalf("netip.ParseAddr(%q): %v", got.IP, err)
			}
			if tc.wantIPv4 {
				if !addr.Is4() || addr.Is6() || strings.Contains(got.IP, ":") {
					t.Errorf("IPv4 %q cross-encoded: addr.Is4=%v addr.Is6=%v ip=%q", tc.input, addr.Is4(), addr.Is6(), got.IP)
				}
				toAddr := got.ToAddr()
				if !toAddr.IsValid() || !toAddr.Is4() || toAddr.BitLen() != 32 {
					t.Errorf("IPv4 %q ToAddr = %v (valid=%v, is4=%v, bits=%d), want 32-bit IPv4", tc.input, toAddr, toAddr.IsValid(), toAddr.Is4(), toAddr.BitLen())
				}
				toPfx := got.ToPrefix()
				if !toPfx.IsValid() || toPfx.Addr() != toAddr || toPfx.String() != got.String() {
					t.Errorf("IPv4 %q ToPrefix = %v (valid=%v), want %q", tc.input, toPfx, toPfx.IsValid(), got.String())
				}
			} else {
				if !addr.Is6() || addr.Is4() || !strings.Contains(got.IP, ":") {
					t.Errorf("IPv6 %q cross-encoded: addr.Is6=%v addr.Is4=%v ip=%q", tc.input, addr.Is6(), addr.Is4(), got.IP)
				}
				toAddr := got.ToAddr()
				if !toAddr.IsValid() || !toAddr.Is6() || toAddr.BitLen() != 128 {
					t.Errorf("IPv6 %q ToAddr = %v (valid=%v, is6=%v, bits=%d), want 128-bit IPv6", tc.input, toAddr, toAddr.IsValid(), toAddr.Is6(), toAddr.BitLen())
				}
				toPfx := got.ToPrefix()
				if !toPfx.IsValid() || toPfx.Addr() != toAddr || toPfx.String() != got.String() {
					t.Errorf("IPv6 %q ToPrefix = %v (valid=%v), want %q", tc.input, toPfx, toPfx.IsValid(), got.String())
				}
			}

			// Canonical round-trip must be idempotent.
			again, err := NewIPNET(got.String())
			if err != nil {
				t.Fatalf("round-trip NewIPNET(%q): %v", got.String(), err)
			}
			if again.IP != got.IP || again.CIDR != got.CIDR || again.Family != got.Family {
				t.Errorf("round-trip mismatch: %+v != %+v", again, got)
			}
		})
	}

	// IPv4-mapped IPv6 addresses (even mapping public IPv4s) are blocked as non-public.
	for _, mapped := range []string{"::ffff:1.1.1.1", "::ffff:0101:0101"} {
		addr := netip.MustParseAddr(mapped)
		if !IsNonPublicIP(addr) {
			t.Errorf("IsNonPublicIP(%q) = false, want true", mapped)
		}
		if _, err := NewIPNetFromProtobufContext(context.Background(), mapped, true); !errors.Is(err, errs.IPInvalid) {
			t.Errorf("NewIPNetFromProtobufContext(%q, publicOnly=true) err = %v, want errs.IPInvalid", mapped, err)
		}
	}
}

func TestNewIPNETNoCrossFamilyEncoding(t *testing.T) {
	t.Run("positive/pure_ipv4", func(t *testing.T) {
		cases := []struct {
			input  string
			wantIP string
		}{
			{input: "1.1.1.1", wantIP: "1.1.1.1"},
			{input: "192.0.2.1/24", wantIP: "192.0.2.1"},
			{input: "0.0.0.0", wantIP: "0.0.0.0"},
			{input: "255.255.255.255", wantIP: "255.255.255.255"},
		}
		for _, tc := range cases {
			got, err := NewIPNET(tc.input)
			if err != nil {
				t.Fatalf("NewIPNET(%q) unexpected error: %v", tc.input, err)
			}
			if !got.IsIPv4() || got.IsIPv6() {
				t.Errorf("NewIPNET(%q) family = %v, want IPv4 only", tc.input, got.Family)
			}
			if got.IP != tc.wantIP {
				t.Errorf("NewIPNET(%q).IP = %q, want %q", tc.input, got.IP, tc.wantIP)
			}
			if strings.Contains(got.IP, ":") || strings.Contains(got.IP, "::ffff:") {
				t.Errorf("NewIPNET(%q).IP = %q unexpectedly contains IPv6 notation", tc.input, got.IP)
			}
			toAddr := got.ToAddr()
			if !toAddr.IsValid() || !toAddr.Is4() || toAddr.BitLen() != 32 {
				t.Errorf("NewIPNET(%q).ToAddr() = %v (valid=%v, is4=%v, bits=%d), want 32-bit IPv4", tc.input, toAddr, toAddr.IsValid(), toAddr.Is4(), toAddr.BitLen())
			}
			toPfx := got.ToPrefix()
			if !toPfx.IsValid() || toPfx.Addr() != toAddr || toPfx.String() != got.String() {
				t.Errorf("NewIPNET(%q).ToPrefix() = %v (valid=%v), want %q", tc.input, toPfx, toPfx.IsValid(), got.String())
			}
		}
	})

	t.Run("positive/ipv6_and_mapped", func(t *testing.T) {
		cases := []struct {
			input  string
			wantIP string
		}{
			{input: "::ffff:1.1.1.1", wantIP: "::ffff:1.1.1.1"},
			{input: "::ffff:0101:0101", wantIP: "::ffff:1.1.1.1"},
			{input: "0000:0000:0000:0000:0000:ffff:0101:0101", wantIP: "::ffff:1.1.1.1"},
			{input: "::ffff:192.0.2.1/128", wantIP: "::ffff:192.0.2.1"},
			{input: "::ffff:192.0.2.0/120", wantIP: "::ffff:192.0.2.0"},
			{input: "::1.1.1.1", wantIP: "::101:101"},
			{input: "::192.0.2.1/128", wantIP: "::c000:201"},
			{input: "2001:0DB8:0000:0000::0001/64", wantIP: "2001:db8::1"},
			{input: "0:0:0:0:0:0:0:0", wantIP: "::"},
		}
		for _, tc := range cases {
			got, err := NewIPNET(tc.input)
			if err != nil {
				t.Fatalf("NewIPNET(%q) unexpected error: %v", tc.input, err)
			}
			if !got.IsIPv6() || got.IsIPv4() {
				t.Errorf("NewIPNET(%q) family = %v, want IPv6 only", tc.input, got.Family)
			}
			if got.IP != tc.wantIP {
				t.Errorf("NewIPNET(%q).IP = %q, want %q", tc.input, got.IP, tc.wantIP)
			}
			if !strings.Contains(got.IP, ":") {
				t.Errorf("NewIPNET(%q).IP = %q lost IPv6 colon notation", tc.input, got.IP)
			}
			toAddr := got.ToAddr()
			if !toAddr.IsValid() || !toAddr.Is6() || toAddr.BitLen() != 128 {
				t.Errorf("NewIPNET(%q).ToAddr() = %v (valid=%v, is6=%v, bits=%d), want 128-bit IPv6", tc.input, toAddr, toAddr.IsValid(), toAddr.Is6(), toAddr.BitLen())
			}
			toPfx := got.ToPrefix()
			if !toPfx.IsValid() || toPfx.Addr() != toAddr || toPfx.String() != got.String() {
				t.Errorf("NewIPNET(%q).ToPrefix() = %v (valid=%v), want %q", tc.input, toPfx, toPfx.IsValid(), got.String())
			}
			again, err := NewIPNET(got.String())
			if err != nil {
				t.Fatalf("NewIPNET(%q) round-trip unexpected error: %v", got.String(), err)
			}
			if *again != *got {
				t.Errorf("NewIPNET(%q) round-trip mismatch: %+v != %+v", tc.input, again, got)
			}
		}
	})

	t.Run("positive/stdlib_netip_quirk_contrast", func(t *testing.T) {
		const ipv4 = "1.1.1.1"
		const mapped = "::ffff:1.1.1.1"

		// Reproduce golang/go#37921 in stdlib net.IP: ParseIP makes IPv4 and IPv4-mapped IPv6 indistinguishable.
		stdV4 := net.ParseIP(ipv4)
		stdMapped := net.ParseIP(mapped)
		if !stdV4.Equal(stdMapped) {
			t.Fatalf("net.ParseIP(%q).Equal(net.ParseIP(%q)) = false, expected stdlib #37921 equality", ipv4, mapped)
		}
		if len(stdV4) != net.IPv6len {
			t.Fatalf("len(net.ParseIP(%q)) = %d, expected stdlib #37921 16-byte slice", ipv4, len(stdV4))
		}
		if stdMapped.To4() == nil {
			t.Fatalf("net.ParseIP(%q).To4() = nil, expected stdlib #37921 non-nil", mapped)
		}
		if gotStdlib := stdMapped.String(); gotStdlib != ipv4 {
			t.Fatalf("net.ParseIP(%q).String() = %q, expected stdlib IPv4 quirk %q", mapped, gotStdlib, ipv4)
		}
		if sliceAddr, ok := netip.AddrFromSlice(stdV4); !ok || !sliceAddr.Is4In6() {
			t.Fatalf("netip.AddrFromSlice(net.ParseIP(%q)) = (%v, %v), expected Is4In6()=true under #37921", ipv4, sliceAddr, ok)
		}

		v4, err := NewIPNET(ipv4)
		if err != nil {
			t.Fatalf("NewIPNET(%q) unexpected error: %v", ipv4, err)
		}
		v6, err := NewIPNET(mapped)
		if err != nil {
			t.Fatalf("NewIPNET(%q) unexpected error: %v", mapped, err)
		}
		if v4.Family != IPv4 || v4.IP != ipv4 || v4.CIDR != "32" {
			t.Errorf("NewIPNET(%q) = %+v, want Family=IPv4 IP=%q CIDR=32", ipv4, v4, ipv4)
		}
		if v6.Family != IPv6 || v6.IP != mapped || v6.CIDR != "128" {
			t.Errorf("NewIPNET(%q) = %+v, want Family=IPv6 IP=%q CIDR=128", mapped, v6, mapped)
		}
		if *v4 == *v6 {
			t.Errorf("NewIPNET(%q) and NewIPNET(%q) collapsed to equal values: %+v", ipv4, mapped, v4)
		}
		if (*IPNet)(nil).ToPrefix().IsValid() {
			t.Errorf("(*IPNet)(nil).ToPrefix().IsValid() = true, want false")
		}
		if (*IPNet)(nil).ToAddr().IsValid() {
			t.Errorf("(*IPNet)(nil).ToAddr().IsValid() = true, want false")
		}
	})

	t.Run("negative/cross_family_and_malformed", func(t *testing.T) {
		netInvalidCases := []string{
			"1.1.1.1/64",
			"1.1.1.1/128",
			"::ffff:1.1.1.1/129",
			"1.1.1.1/024",
			"2001:db8::1/064",
			"fe80::1%eth0/64",
		}
		for _, input := range netInvalidCases {
			got, err := NewIPNET(input)
			if !errors.Is(err, errs.NetInvalid) {
				t.Errorf("NewIPNET(%q) = (%+v, %v), want errs.NetInvalid", input, got, err)
			}
		}

		ipInvalidCases := []string{
			"[::ffff:1.1.1.1]",
			"[2001:db8::1]",
			"::ffff:1.1.1.1%eth0",
			"fe80::1%eth0",
			"010.0.0.1",
			"::ffff:999.1.1.1",
		}
		for _, input := range ipInvalidCases {
			got, err := NewIPNET(input)
			if !errors.Is(err, errs.IPInvalid) {
				t.Errorf("NewIPNET(%q) = (%+v, %v), want errs.IPInvalid", input, got, err)
			}
		}
	})

	t.Run("negative/mapped_ipv6_rejected_for_public_targets", func(t *testing.T) {
		for _, target := range []string{"::ffff:1.1.1.1", "::ffff:0101:0101", "::ffff:8.8.8.8/128", "0:0:0:0:0:ffff:1.1.1.1"} {
			parsed, err := NewIPNET(target)
			if err != nil {
				t.Fatalf("NewIPNET(%q) unexpected error: %v", target, err)
			}
			if err := ValidatePublicTarget(parsed); !errors.Is(err, errs.IPInvalid) {
				t.Errorf("ValidatePublicTarget(%q) err = %v, want errs.IPInvalid", target, err)
			}
			if _, err := NewIPNetFromProtobufContext(context.Background(), target, true); !errors.Is(err, errs.IPInvalid) {
				t.Errorf("NewIPNetFromProtobufContext(%q, publicOnly=true) err = %v, want errs.IPInvalid", target, err)
			}
		}
	})
}

func TestNewIPNetFromProtobufDNS4In6Unmap(t *testing.T) {
	origLookup := lookupNetIP
	t.Cleanup(func() { lookupNetIP = origLookup })

	t.Run("positive/cgo_4in6_public_ipv4", func(t *testing.T) {
		lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("::ffff:1.1.1.1")}, nil
		}
		got, err := NewIPNetFromProtobufContext(context.Background(), "one.one.one.one", true)
		if err != nil {
			t.Fatalf("NewIPNetFromProtobufContext(publicOnly=true) unexpected error: %v", err)
		}
		if got.Family != IPv4 || got.IP != "1.1.1.1" || got.CIDR != "32" {
			t.Errorf("got %+v, want Family=IPv4 IP=1.1.1.1 CIDR=32", got)
		}
	})

	t.Run("positive/cgo_4in6_localhost_non_public", func(t *testing.T) {
		lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("::ffff:127.0.0.1")}, nil
		}
		got, err := NewIPNetFromProtobufContext(context.Background(), "localhost", false)
		if err != nil {
			t.Fatalf("NewIPNetFromProtobufContext(publicOnly=false) unexpected error: %v", err)
		}
		if got.Family != IPv4 || got.IP != "127.0.0.1" || got.CIDR != "32" {
			t.Errorf("got %+v, want Family=IPv4 IP=127.0.0.1 CIDR=32", got)
		}
	})

	t.Run("negative/cgo_4in6_private_blocked", func(t *testing.T) {
		for _, mapped := range []string{"::ffff:127.0.0.1", "::ffff:10.0.0.1"} {
			addr := netip.MustParseAddr(mapped)
			lookupNetIP = func(context.Context, string, string) ([]netip.Addr, error) {
				return []netip.Addr{addr}, nil
			}
			got, err := NewIPNetFromProtobufContext(context.Background(), "internal.example", true)
			if !errors.Is(err, errs.IPInvalid) {
				t.Errorf("NewIPNetFromProtobufContext(%s, publicOnly=true) = (%+v, %v), want errs.IPInvalid", mapped, got, err)
			}
		}
	})

	t.Run("negative/literal_4in6_not_unmapped", func(t *testing.T) {
		if _, err := NewIPNetFromProtobufContext(context.Background(), "::ffff:1.1.1.1", true); !errors.Is(err, errs.IPInvalid) {
			t.Errorf("literal ::ffff:1.1.1.1 with publicOnly=true err = %v, want errs.IPInvalid", err)
		}
		got, err := NewIPNetFromProtobufContext(context.Background(), "::ffff:1.1.1.1", false)
		if err != nil {
			t.Fatalf("literal ::ffff:1.1.1.1 with publicOnly=false unexpected error: %v", err)
		}
		if got.Family != IPv6 || got.IP != "::ffff:1.1.1.1" || got.CIDR != "128" {
			t.Errorf("literal ::ffff:1.1.1.1 with publicOnly=false got %+v, want Family=IPv6 IP=::ffff:1.1.1.1 CIDR=128", got)
		}
	})
}
