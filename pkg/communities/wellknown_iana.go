package communities

import (
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

// WellKnownIANADocument returns a compiled draft-10 document containing the
// standard IANA Well-Known BGP Communities (RFC 1997, RFC 3765, RFC 7611,
// RFC 7999, RFC 8326, RFC 9026, RFC 9494).
func WellKnownIANADocument() *CompiledDocument {
	doc := &Document{
		AutonomousSystemID: 65535,
		URI:                "https://www.iana.org/assignments/bgp-well-known-communities/bgp-well-known-communities.xhtml",
		Description:        "IANA BGP Well-Known Communities",
		Contact: []Contact{
			{
				EmailAddress: "iana@iana.org",
				Organization: "IANA",
			},
		},
		Regular: []RegularCommunity{
			wkRegular("GRACEFUL_SHUTDOWN", CategoryAction, "Signals that a BGP session or router is undergoing graceful shutdown; peers should lower preference (RFC 8326).", 0),
			wkRegular("ACCEPT_OWN", CategoryAction, "Allows a BGP speaker to accept routes originated by itself in route-reflector or L3VPN topologies (RFC 7611).", 1),
			wkRegular("ROUTE_FILTER_TRANSLATED_v4", CategoryInformational, "IPv4 translated route filtering community (IANA).", 2),
			wkRegular("ROUTE_FILTER_v4", CategoryInformational, "IPv4 route filtering community (IANA).", 3),
			wkRegular("ROUTE_FILTER_TRANSLATED_v6", CategoryInformational, "IPv6 translated route filtering community (IANA).", 4),
			wkRegular("ROUTE_FILTER_v6", CategoryInformational, "IPv6 route filtering community (IANA).", 5),
			wkRegular("LLGR_STALE", CategoryInformational, "Marks a route as stale under Long-Lived Graceful Restart procedures (RFC 9494).", 6),
			wkRegular("NO_LLGR", CategoryAction, "Instructs peers not to apply Long-Lived Graceful Restart retention to this route (RFC 9494).", 7),
			wkRegular("ACCEPT_OWN_NEXTHOP", CategoryAction, "Accept own nexthop community (IANA).", 8),
			wkRegular("STANDBY_PE", CategoryInformational, "Indicates a standby PE router in multicast VPN / EVPN deployments (RFC 9026).", 9),
			wkRegular("BLACKHOLE", CategoryAction, "Requests the receiving network to discard traffic destined to this prefix for DDoS mitigation (RFC 7999).", 666),
			wkRegular("NO_EXPORT", CategoryAction, "Do not advertise this route outside the local AS or confederation (RFC 1997).", 65281),
			wkRegular("NO_ADVERTISE", CategoryAction, "Do not advertise this route to any BGP peer, iBGP or eBGP (RFC 1997).", 65282),
			wkRegular("NO_EXPORT_SUBCONFED", CategoryAction, "Do not advertise this route to external BGP peers or other sub-confederations (RFC 1997).", 65283),
			wkRegular("NOPEER", CategoryAction, "Do not advertise this route across bilateral eBGP peering links (RFC 3765).", 65284),
		},
	}

	cd, _ := CompileDocument(doc, CompileOptions{
		SourceKind: pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN,
		SourceURI:  doc.URI,
	})
	return cd
}

func wkRegular(name, category, description string, value uint32) RegularCommunity {
	return RegularCommunity{
		Name:        name,
		Category:    category,
		Description: description,
		GlobalAdmin: 65535,
		LocalAdmin: LocalAdmin{
			Format: FormatDecimal,
			Field: []Field{
				{
					Name:        "Value",
					Pattern:     itoaUint32(value),
					Description: name,
				},
			},
		},
	}
}

func itoaUint32(v uint32) string {
	if v == 0 {
		return "0"
	}
	var buf [10]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
