package utils

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/AS203038/looking-glass/pkg/errs"
	"github.com/AS203038/looking-glass/pkg/metrics"
)

// dnsLookupTimeout bounds server-side DNS resolution of client target hostnames.
var dnsLookupTimeout = 3 * time.Second

// lookupNetIP is the package-level DNS resolver hook used by NewIPNetFromProtobufContext.
var lookupNetIP = net.DefaultResolver.LookupNetIP

// nonPublicPrefixes lists reserved/special-purpose IPv4 and IPv6 ranges omitted
// from diagnostic targets and outbound community fetches (alongside stdlib
// loopback, RFC 1918/4193 private, link-local, multicast, and unspecified).
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // RFC 1122 "this network" / unspecified
	netip.MustParsePrefix("100.64.0.0/10"), // RFC 6598 CGNAT / shared address space
	netip.MustParsePrefix("192.0.0.0/24"),  // RFC 6890 IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // RFC 2544 benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),   // RFC 1112 reserved & 255.255.255.255/32 broadcast
	netip.MustParsePrefix("64:ff9b::/96"),  // RFC 6052 well-known NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),    // RFC 6666 discard-only
	netip.MustParsePrefix("2001:2::/48"), // RFC 5180 benchmarking
}

// IsNonPublicIP reports whether addr is invalid, IPv4-mapped IPv6 (::ffff:0:0/96),
// unspecified, loopback, private (RFC 1918 / RFC 4193 ULA), link-local, CGNAT,
// multicast, broadcast, or reserved.
func IsNonPublicIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Is4In6() {
		return true
	}
	if addr.IsUnspecified() ||
		addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() {
		return true
	}
	for _, pfx := range nonPublicPrefixes {
		if pfx.Contains(addr) {
			return true
		}
	}
	return false
}

// ValidatePublicTarget rejects nil or non-public IP targets for diagnostic operations.
func ValidatePublicTarget(ip *IPNet) error {
	if ip == nil {
		return errs.IPInvalid
	}
	addr, err := netip.ParseAddr(ip.IP)
	if err != nil || IsNonPublicIP(addr) {
		return errs.IPInvalid
	}
	return nil
}

// IPFamily enumerates the IP address families supported by the router templates.
type IPFamily string

// Supported [IPFamily] values.
const (
	// IPv4 marks an IPv4 address or prefix.
	IPv4 IPFamily = "ipv4"
	// IPv6 marks an IPv6 address or prefix.
	IPv6 IPFamily = "ipv6"
)

// IPNet is the validated, parsed representation of an IP address or CIDR prefix.
type IPNet struct {
	// IP is the host portion in canonical (un-bracketed) form.
	IP string
	// CIDR is the prefix-length portion (without the leading "/").
	CIDR string
	// Family is the detected address family.
	Family IPFamily
}

// IsIPv4 reports whether the address is in the IPv4 family.
func (ip *IPNet) IsIPv4() bool {
	return ip.Family == IPv4
}

// IsIPv6 reports whether the address is in the IPv6 family.
func (ip *IPNet) IsIPv6() bool {
	return ip.Family == IPv6
}

// FamilyString returns the family as its string form ("ipv4" or "ipv6").
func (ip *IPNet) FamilyString() string {
	return string(ip.Family)
}

// String renders the address in canonical "IP/CIDR" form.
func (ip *IPNet) String() string {
	return ip.IP + "/" + ip.CIDR
}

// ToPrefix returns the address as a [netip.Prefix], preserving host bits and address family.
// Callers needing the canonical network prefix should call Masked() on the returned prefix.
// Returns the zero Prefix if ip is nil or invalid.
func (ip *IPNet) ToPrefix() netip.Prefix {
	if ip == nil {
		return netip.Prefix{}
	}
	pfx, err := netip.ParsePrefix(ip.String())
	if err != nil {
		return netip.Prefix{}
	}
	return pfx
}

// ToAddr returns the host portion as a [netip.Addr], preserving address family.
// Returns the zero Addr if ip is nil or invalid.
func (ip *IPNet) ToAddr() netip.Addr {
	if ip == nil {
		return netip.Addr{}
	}
	addr, err := netip.ParseAddr(ip.IP)
	if err != nil {
		return netip.Addr{}
	}
	return addr
}

// UnmarshalYAML decodes an [IPNet] from a YAML scalar via [NewIPNET].
func (ip *IPNet) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var tmp string
	if err := unmarshal(&tmp); err != nil {
		return err
	}
	i, err := NewIPNET(tmp)
	if err != nil {
		return err
	}
	ip.IP = i.IP
	ip.CIDR = i.CIDR
	ip.Family = i.Family
	return nil
}

// NewIPNET parses a textual IP address or CIDR prefix into a canonical [IPNet].
// Host bits in CIDR prefixes are preserved while the address and prefix length
// are canonicalized (RFC 5952 IPv6, decimal IPv4) using [net/netip] rather than
// [net.IP.String], so IPv4-mapped (::ffff:a.b.c.d) and IPv4-compatible (::a.b.c.d)
// IPv6 addresses remain IPv6 and never cross-encode as IPv4 (and vice versa).
// Returns [errs.IPInvalid] or [errs.NetInvalid] for malformed input.
func NewIPNET(ip string) (*IPNet, error) {
	if strings.Contains(ip, "/") {
		pfx, err := netip.ParsePrefix(ip)
		if err != nil || pfx.Addr().Zone() != "" {
			return nil, errs.NetInvalid
		}
		addr := pfx.Addr()
		fam := IPv6
		if addr.Is4() {
			fam = IPv4
		}
		return &IPNet{
			IP:     addr.String(),
			CIDR:   strconv.Itoa(pfx.Bits()),
			Family: fam,
		}, nil
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil || addr.Zone() != "" {
		return nil, errs.IPInvalid
	}
	if addr.Is4() {
		return &IPNet{
			IP:     addr.String(),
			CIDR:   "32",
			Family: IPv4,
		}, nil
	}
	return &IPNet{
		IP:     addr.String(),
		CIDR:   "128",
		Family: IPv6,
	}, nil
}

// isValidLookupHostname performs basic syntax validation on a client-supplied
// target before server-side DNS resolution.
func isValidLookupHostname(s string) bool {
	if s == "" || len(s) > 253 || strings.HasPrefix(s, "-") || strings.HasSuffix(s, "-") || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

// NewIPNetFromProtobufContext parses target as a literal IP/CIDR or, failing that,
// resolves it on the server with a bounded timeout and returns the first address.
// When publicOnly is true, non-public literals and DNS answers resolving to any
// non-public address are rejected with [errs.IPInvalid].
func NewIPNetFromProtobufContext(ctx context.Context, target string, publicOnly bool) (*IPNet, error) {
	if len(target) == 0 {
		metrics.RecordTargetRejected("empty")
		return nil, errs.IPInvalid
	}
	if ret, err := NewIPNET(target); err == nil {
		if publicOnly {
			if err := ValidatePublicTarget(ret); err != nil {
				metrics.RecordTargetRejected("non_public_ip")
				return nil, err
			}
		}
		return ret, nil
	}
	if !isValidLookupHostname(target) {
		metrics.RecordTargetRejected("invalid_syntax")
		return nil, errs.IPInvalid
	}
	dnsCtx, cancel := context.WithTimeout(ctx, dnsLookupTimeout)
	defer cancel()
	dnsStart := time.Now()
	addrs, err := lookupNetIP(dnsCtx, "ip", target)
	dnsDur := time.Since(dnsStart)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(dnsCtx.Err(), context.DeadlineExceeded) {
			metrics.RecordDNSLookup("timeout", dnsDur)
		} else {
			metrics.RecordDNSLookup("error", dnsDur)
		}
		return nil, err
	}
	if len(addrs) == 0 {
		metrics.RecordDNSLookup("empty", dnsDur)
		return nil, errs.IPInvalid
	}
	for i, a := range addrs {
		// Go's LookupNetIP wraps LookupIP ([]net.IP) with AddrFromSlice, so
		// cgo-resolved IPv4 addresses arrive as 4-in-6 (::ffff:a.b.c.d).
		a = a.Unmap()
		if publicOnly && IsNonPublicIP(a) {
			metrics.RecordDNSLookup("non_public_rejected", dnsDur)
			metrics.RecordTargetRejected("non_public_ip")
			return nil, errs.IPInvalid
		}
		addrs[i] = a
	}
	metrics.RecordDNSLookup("ok", dnsDur)
	return NewIPNET(addrs[0].String())
}

// NewIPNetFromProtobuf parses target as a literal IP/CIDR or, failing that,
// resolves it as a hostname via DNS and returns the first address.
func NewIPNetFromProtobuf(target string) (*IPNet, error) {
	return NewIPNetFromProtobufContext(context.Background(), target, false)
}
