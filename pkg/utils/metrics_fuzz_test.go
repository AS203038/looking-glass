package utils

import (
	"net/netip"
	"strings"
	"testing"
	"unicode"
)

// FuzzValidateMetricsPath verifies that ValidateMetricsPath never panics and enforces all path safety invariants.
func FuzzValidateMetricsPath(f *testing.F) {
	f.Add("/metrics")
	f.Add("/prom/v1/metrics")
	f.Add("/_internal/metrics.txt")
	f.Add("")
	f.Add("metrics")
	f.Add("//metrics")
	f.Add("/metrics/../secret")
	f.Add("/metrics?foo=bar")
	f.Add("/metrics#frag")
	f.Add("/metrics\\evil")
	f.Add("/metrics\x00null")
	f.Add("/metrics\nnewline")
	f.Add("/metrics;drop table")

	f.Fuzz(func(t *testing.T, path string) {
		err := ValidateMetricsPath(path)

		bad := path == "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//")
		if !bad {
			for _, r := range path {
				if unicode.IsSpace(r) || r < 0x20 || r == 0x7f || r == '?' || r == '#' || r == '\\' {
					bad = true
					break
				}
			}
		}
		if !bad {
			for _, seg := range strings.Split(path, "/") {
				if seg == ".." {
					bad = true
					break
				}
			}
		}

		if bad && err == nil {
			t.Fatalf("expected error for invalid metrics path %q, got nil", path)
		}
		if !bad && err != nil {
			t.Fatalf("unexpected error for valid metrics path %q: %v", path, err)
		}
	})
}

// FuzzListenersOverlap verifies that ListenersOverlap never panics and obeys symmetry, zero-port, and port-disjointness invariants.
func FuzzListenersOverlap(f *testing.F) {
	f.Add("127.0.0.1:9090", ":8080")
	f.Add("127.0.0.1:9090", ":9090")
	f.Add("[::]:9090", "0.0.0.0:9090")
	f.Add("127.0.0.1:0", ":0")
	f.Add("", "")
	f.Add("not-a-host-port", ":9090")
	f.Add("localhost:9090", "LOCALHOST:9090")
	f.Add("127.0.0.1:9090\x00", ":9090")

	f.Fuzz(func(t *testing.T, a, b string) {
		ab := ListenersOverlap(a, b)
		ba := ListenersOverlap(b, a)
		if ab != ba {
			t.Fatalf("ListenersOverlap(%q, %q) = %v != ListenersOverlap(%q, %q) = %v", a, b, ab, b, a, ba)
		}

		ha, pa, oka := parseListenHostPort(a)
		hb, pb, okb := parseListenHostPort(b)
		if !oka || !okb || pa == 0 || pb == 0 || pa != pb {
			if ab {
				t.Fatalf("expected false for (%q, %q), got true", a, b)
			}
			return
		}

		_, wa := normalizeListenHost(ha)
		_, wb := normalizeListenHost(hb)
		if wa || wb {
			if !ab {
				t.Fatalf("expected wildcard overlap for (%q, %q), got false", a, b)
			}
		}

		if ipA, errA := netip.ParseAddr(ha); errA == nil {
			if ipB, errB := netip.ParseAddr(hb); errB == nil && ipA.Unmap() == ipB.Unmap() && !ab {
				t.Fatalf("expected equal IP overlap for (%q, %q), got false", a, b)
			}
		}
	})
}
