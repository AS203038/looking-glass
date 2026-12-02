package utils

import (
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/AS203038/looking-glass/pkg/errs"
)

// FuzzSanitizeASPathRegex verifies that SanitizeASPathRegex never panics and asserts output correctness.
func FuzzSanitizeASPathRegex(f *testing.F) {
	seeds := []string{
		"203038",
		"_203038",
		"203038_",
		"_203038_",
		"203038$",
		"_203038$",
		"1",
		"",
		"1234567890123456789012345678901",
		`1';reload;'`,
		`1'$(id)'`,
		"1'`id`'",
		`1|nc evil 9`,
	}
	for _, seed := range seeds {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, aspath string) {
		got, err := SanitizeASPathRegex(aspath)
		if err == nil {
			// Assert correctness of successful sanitization
			if len(got) == 0 {
				t.Errorf("SanitizeASPathRegex(%q) returned empty string with no error", aspath)
			}
			if got[0] != '_' && got[0] != '^' {
				t.Errorf("SanitizeASPathRegex(%q) = %q; expected leading '_' or '^'", aspath, got)
			}
			last := got[len(got)-1]
			if last != '_' && last != '$' {
				t.Errorf("SanitizeASPathRegex(%q) = %q; expected trailing '_' or '$'", aspath, got)
			}
		} else {
			// If validation failed, ensure the input violated the specifications
			if len(aspath) == 0 {
				if !errors.Is(err, errs.ASPathEmpty) {
					t.Errorf("expected ASPathEmpty, got %v", err)
				}
			} else if len(aspath) > 30 {
				if !errors.Is(err, errs.ASPathTooLong) {
					t.Errorf("expected ASPathTooLong, got %v", err)
				}
			} else {
				if !errors.Is(err, errs.ASPathMalformed) {
					t.Errorf("expected ASPathMalformed, got %v", err)
				}
			}
		}
	})
}

// FuzzSanitizeBGPCommunity verifies that SanitizeBGPCommunity never panics and asserts contract correctness.
func FuzzSanitizeBGPCommunity(f *testing.F) {
	f.Add(int32(0), int32(0))
	f.Add(int32(65000), int32(100))
	f.Add(int32(-1), int32(0))
	f.Add(int32(65536), int32(65536))

	f.Fuzz(func(t *testing.T, asn, value int32) {
		got, err := SanitizeBGPCommunity(asn, value)
		outOfRange := asn < 0 || asn > 0xFFFF || value < 0 || value > 0xFFFF

		if outOfRange {
			if !errors.Is(err, errs.CommunityMalformed) {
				t.Errorf("expected CommunityMalformed error for asn=%d value=%d, got %v", asn, value, err)
			}
		} else {
			if err != nil {
				t.Errorf("unexpected error for valid range asn=%d value=%d: %v", asn, value, err)
			}
			// Assert format correctness
			parts := strings.Split(got, ":")
			if len(parts) != 2 {
				t.Fatalf("expected 2 parts split by colon, got %q", got)
			}
			parsedASN, err1 := strconv.ParseInt(parts[0], 10, 32)
			parsedVal, err2 := strconv.ParseInt(parts[1], 10, 32)
			if err1 != nil || err2 != nil {
				t.Fatalf("failed to parse integers from %q", got)
			}
			if int32(parsedASN) != asn || int32(parsedVal) != value {
				t.Errorf("mismatch: got asn=%d val=%d, want asn=%d val=%d", parsedASN, parsedVal, asn, value)
			}
		}
	})
}

// FuzzSanitizeBGPLargeCommunity verifies that SanitizeBGPLargeCommunity never panics and asserts correctness.
func FuzzSanitizeBGPLargeCommunity(f *testing.F) {
	f.Add(uint32(0), uint32(0), uint32(0))
	f.Add(uint32(65000), uint32(100), uint32(200))
	f.Add(uint32(4294967295), uint32(4294967295), uint32(4294967295))

	f.Fuzz(func(t *testing.T, global, local1, local2 uint32) {
		got := SanitizeBGPLargeCommunity(global, local1, local2)

		// Assert correctness: split parts must match inputs exactly
		parts := strings.Split(got, ":")
		if len(parts) != 3 {
			t.Fatalf("expected 3 parts split by colon, got %q", got)
		}
		parsedG, err1 := strconv.ParseUint(parts[0], 10, 32)
		parsedL1, err2 := strconv.ParseUint(parts[1], 10, 32)
		parsedL2, err3 := strconv.ParseUint(parts[2], 10, 32)
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatalf("failed to parse large community uints from %q", got)
		}
		if uint32(parsedG) != global || uint32(parsedL1) != local1 || uint32(parsedL2) != local2 {
			t.Errorf("mismatch: got %d:%d:%d, want %d:%d:%d", parsedG, parsedL1, parsedL2, global, local1, local2)
		}
	})
}

// FuzzNewIPNET verifies that NewIPNET never panics and asserts strict output correctness
// and address-family preservation (preventing IPv4<->IPv6 cross-encoding).
func FuzzNewIPNET(f *testing.F) {
	f.Add("1.1.1.1")
	f.Add("192.168.0.1/24")
	f.Add("2001:db8::1")
	f.Add("2001:db8::1/64")
	f.Add("2001:0db8:0000::0001/64")
	f.Add("::ffff:1.1.1.1")
	f.Add("::ffff:0101:0101")
	f.Add("::ffff:192.0.2.1/128")
	f.Add("::1.1.1.1")
	f.Add("0:0:0:0:0:0:0:0")
	f.Add("invalid")
	f.Add("")

	f.Fuzz(func(t *testing.T, input string) {
		got, err := NewIPNET(input)
		if err == nil {
			// Assert struct correctness on successful parses via netip
			addr, perr := netip.ParseAddr(got.IP)
			if perr != nil {
				t.Fatalf("NewIPNET(%q) returned unparseable netip IP %q: %v", input, got.IP, perr)
			}

			inputHost, _, _ := strings.Cut(input, "/")
			inputHasColon := strings.Contains(inputHost, ":")

			if got.Family == IPv4 {
				if !addr.Is4() || addr.Is6() || strings.Contains(got.IP, ":") || inputHasColon {
					t.Errorf("NewIPNET(%q) cross-encoded IPv6 as IPv4: %+v", input, got)
				}
			} else if got.Family == IPv6 {
				if !addr.Is6() || addr.Is4() || !strings.Contains(got.IP, ":") || !inputHasColon {
					t.Errorf("NewIPNET(%q) cross-encoded IPv4 as IPv6: %+v", input, got)
				}
			} else {
				t.Fatalf("unexpected IP family: %q", got.Family)
			}

			cidrVal, err := strconv.Atoi(got.CIDR)
			if err != nil {
				t.Fatalf("CIDR prefix is not a valid integer: %q", got.CIDR)
			}

			if got.Family == IPv4 {
				if cidrVal < 0 || cidrVal > 32 {
					t.Errorf("IPv4 CIDR %d out of bounds (0..32)", cidrVal)
				}
			} else {
				if cidrVal < 0 || cidrVal > 128 {
					t.Errorf("IPv6 CIDR %d out of bounds (0..128)", cidrVal)
				}
			}

			// Ensure fallback CIDR works when input has no slash
			if !strings.Contains(input, "/") {
				if got.Family == IPv4 && got.CIDR != "32" {
					t.Errorf("expected CIDR 32 for IPv4 input without slash, got %q", got.CIDR)
				}
				if got.Family == IPv6 && got.CIDR != "128" {
					t.Errorf("expected CIDR 128 for IPv6 input without slash, got %q", got.CIDR)
				}
			}

			// Ensure canonical round-trip is idempotent.
			again, rerr := NewIPNET(got.String())
			if rerr != nil {
				t.Fatalf("round-trip NewIPNET(%q) failed: %v", got.String(), rerr)
			}
			if again.IP != got.IP || again.CIDR != got.CIDR || again.Family != got.Family {
				t.Errorf("round-trip mismatch for %q: %+v != %+v", input, again, got)
			}
		}
	})
}

// FuzzSanitizePeerIP verifies that an accepted peer address is safe unquoted in a router command and has an interface only when it is link-local.
func FuzzSanitizePeerIP(f *testing.F) {
	for _, seed := range []string{
		"192.0.2.1",
		"2001:db8::1",
		"fe80::1%et-0/0/1:0.0",
		"fe80::1%et-0/0/1;reload",
		"fe80::1%a b",
		"fe80::1%",
		"2001:db8::1%eth0",
		"192.0.2.1%eth0",
		"::ffff:169.254.1.2%eth0",
		"fe80::1%" + strings.Repeat("a", 64),
		"fe80::1%" + strings.Repeat("a", 65),
		"",
	} {
		f.Add(seed)
	}
	const safe = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ.:%_/-"
	f.Fuzz(func(t *testing.T, ip string) {
		a, err := SanitizePeerIP(ip)
		if err != nil {
			if !errors.Is(err, errs.IPInvalid) {
				t.Errorf("SanitizePeerIP(%q) error %v, want %v", ip, err, errs.IPInvalid)
			}
			return
		}
		if s := a.String(); strings.ContainsFunc(s, func(r rune) bool { return !strings.ContainsRune(safe, r) }) {
			t.Errorf("SanitizePeerIP(%q) = %q, has a character that is not safe in a router command", ip, s)
		}
		if a.Zone() != "" && (!a.Is6() || a.Is4In6() || !a.IsLinkLocalUnicast()) {
			t.Errorf("SanitizePeerIP(%q) = %v, an interface on an address that is not link-local", ip, a)
		}
		if len(a.Zone()) > 64 {
			t.Errorf("SanitizePeerIP(%q) = %v, an interface above 64 characters", ip, a)
		}
	})
}
