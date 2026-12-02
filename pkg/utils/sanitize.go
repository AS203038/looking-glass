package utils

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"github.com/AS203038/looking-glass/pkg/errs"
)

// saneASPathRegex matches an optional leading literal "^" followed by a
// non-empty run of ASCII digits and underscores, optionally terminated by
// a single literal "$".
var saneASPathRegex = regexp.MustCompile(`^\^?[0-9_]+\$?$`)

// SanitizeASPathRegex validates an AS-path regex and returns it with
// a leading "_" (or preserving an existing "^") and a trailing "_" or "$"
// anchor. Returns [errs.ASPathEmpty], [errs.ASPathTooLong], or
// [errs.ASPathMalformed] on invalid input.
func SanitizeASPathRegex(aspath string) (string, error) {
	if len(aspath) == 0 {
		return "", errs.ASPathEmpty
	}
	if len(aspath) > 30 {
		return "", errs.ASPathTooLong
	}
	if !saneASPathRegex.MatchString(aspath) || strings.IndexAny(aspath, "0123456789") < 0 {
		return "", errs.ASPathMalformed
	}
	if aspath[0] != '_' && aspath[0] != '^' {
		aspath = "_" + aspath
	}
	if aspath[len(aspath)-1] != '_' && aspath[len(aspath)-1] != '$' {
		aspath = aspath + "$"
	}
	return aspath, nil
}

// SanitizeBGPCommunity returns the canonical "ASN:VALUE" string for
// the RFC 1997 standard community (asn, value). Both fields must be
// in 0..65535. Returns [errs.CommunityMalformed] on any range failure.
func SanitizeBGPCommunity(asn, value int32) (string, error) {
	if asn < 0 || asn > 0xFFFF {
		return "", errs.CommunityMalformed
	}
	if value < 0 || value > 0xFFFF {
		return "", errs.CommunityMalformed
	}
	return strconv.FormatInt(int64(asn), 10) + ":" +
		strconv.FormatInt(int64(value), 10), nil
}

// SanitizeBGPLargeCommunity returns the canonical
// "GLOBAL:LOCAL1:LOCAL2" string for the RFC 8092 large community
// (global, local1, local2).
func SanitizeBGPLargeCommunity(global, local1, local2 uint32) string {
	return strconv.FormatUint(uint64(global), 10) + ":" +
		strconv.FormatUint(uint64(local1), 10) + ":" +
		strconv.FormatUint(uint64(local2), 10)
}

// sanePeerNameRegex matches an administrative peer or protocol name starting with
// an alphanumeric character (disallowing leading '-' option-like names).
var sanePeerNameRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// SanitizeBGPPeerName validates a BGP peer/protocol name and returns it.
// Returns [errs.PeerNameMalformed] on failure.
func SanitizeBGPPeerName(name string) (string, error) {
	if len(name) == 0 {
		return "", errs.PeerNameMalformed
	}
	if len(name) > 64 {
		return "", errs.PeerNameMalformed
	}
	if !sanePeerNameRegex.MatchString(name) {
		return "", errs.PeerNameMalformed
	}
	return name, nil
}

// sanePeerZoneRegex matches the interface of a link-local peer, for example "et-0/0/1:0.0". The router command gets it unquoted.
var sanePeerZoneRegex = regexp.MustCompile(`^[a-zA-Z0-9._:/-]{1,64}$`)

// SanitizePeerIP validates a BGP peer address. Only an IPv6 link-local address can have an interface, as in "fe80::1%et-0/0/1:0.0".
// Returns [errs.IPInvalid] on failure.
func SanitizePeerIP(ip string) (netip.Addr, error) {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return netip.Addr{}, errs.IPInvalid
	}
	if z := a.Zone(); z != "" && (a.Is4In6() || !a.IsLinkLocalUnicast() || !sanePeerZoneRegex.MatchString(z)) {
		return netip.Addr{}, errs.IPInvalid
	}
	return a, nil
}
