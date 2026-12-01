package bmp

import (
	"encoding/binary"
	"testing"
)

func buildBGPWireMessage(msgType uint8, body []byte) []byte {
	msg := make([]byte, bgpHeaderLen+len(body))
	for i := 0; i < 16; i++ {
		msg[i] = 0xff
	}
	binary.BigEndian.PutUint16(msg[16:18], uint16(len(msg)))
	msg[18] = msgType
	copy(msg[19:], body)
	return msg
}

func TestParseBGPMessageAndMarkerValidation(t *testing.T) {
	wire := buildBGPWireMessage(BGPMsgKeepalive, nil)
	msg, n, err := ParseBGPMessage(wire)
	if err != nil {
		t.Fatalf("ParseBGPMessage keepalive: %v", err)
	}
	if n != 19 || msg.Type != BGPMsgKeepalive || len(msg.Body) != 0 {
		t.Fatalf("unexpected message: %+v n=%d", msg, n)
	}

	// Extended BGP message > 4096 bytes (RFC 8654).
	bigBody := make([]byte, 5000)
	bigWire := buildBGPWireMessage(BGPMsgUpdate, bigBody)
	msg, n, err = ParseBGPMessage(bigWire)
	if err != nil || n != 5019 || len(msg.Body) != 5000 {
		t.Fatalf("RFC 8654 extended message failed: err=%v n=%d len=%d", err, n, len(msg.Body))
	}

	// Corrupted synchronization marker.
	badMarker := append([]byte(nil), wire...)
	badMarker[5] = 0xfe
	if _, _, err := ParseBGPMessage(badMarker); err == nil {
		t.Errorf("expected error for invalid BGP marker")
	}

	// Invalid length < 19.
	badLen := append([]byte(nil), wire...)
	binary.BigEndian.PutUint16(badLen[16:18], 18)
	if _, _, err := ParseBGPMessage(badLen); err == nil {
		t.Errorf("expected error for length < 19")
	}

	// Truncated payload.
	trunc := append([]byte(nil), wire...)
	binary.BigEndian.PutUint16(trunc[16:18], 30)
	if _, _, err := ParseBGPMessage(trunc); err == nil {
		t.Errorf("expected error for truncated BGP message")
	}
}

func TestParseBGPOpenAndExtendedOpen(t *testing.T) {
	caps := []byte{
		// Cap 1: IPv4 Unicast
		1, 4, 0, 1, 0, 1,
		// Cap 1: IPv6 Unicast
		1, 4, 0, 2, 0, 1,
		// Cap 5: Extended Next Hop (IPv4/Unicast -> IPv6)
		5, 6, 0, 1, 0, 1, 0, 2,
		// Cap 65: 4-byte ASN 203038
		65, 4, 0, 0x03, 0x19, 0x1e,
		// Cap 69: ADD-PATH IPv4 Unicast both (3), IPv6 Unicast send (2)
		69, 8, 0, 1, 1, 3, 0, 2, 1, 2,
	}
	param := append([]byte{2, byte(len(caps))}, caps...)
	openBody := []byte{
		4,
		0x5b, 0xa0, // MyAS 23456
		0, 90, // HoldTime
		192, 0, 2, 1, // BGP ID
		byte(len(param)),
	}
	openBody = append(openBody, param...)

	open, err := ParseBGPOpen(openBody)
	if err != nil {
		t.Fatalf("ParseBGPOpen: %v", err)
	}
	if open.Version != 4 || open.ASN != 203038 || !open.FourByteASN || open.BGPID != "192.0.2.1" || !open.ExtendedNextHop {
		t.Fatalf("unexpected BGPOpen: %+v", open)
	}
	if len(open.Multiproc) != 2 {
		t.Fatalf("expected 2 multiproc families, got %+v", open.Multiproc)
	}
	if open.AddPath[AFISAFI{AFIIPv4, SAFIUnicast}] != 3 || open.AddPath[AFISAFI{AFIIPv6, SAFIUnicast}] != 2 {
		t.Fatalf("unexpected AddPath caps: %+v", open.AddPath)
	}

	// RFC 9072 Extended Optional Parameters.
	extParam := make([]byte, 3+len(caps))
	extParam[0] = 2
	binary.BigEndian.PutUint16(extParam[1:3], uint16(len(caps)))
	copy(extParam[3:], caps)

	extBody := []byte{
		4,
		0x5b, 0xa0,
		0, 90,
		198, 51, 100, 1,
		255, // non-zero indicates extended parameters follow
		255, // RFC 9072 extended marker
	}
	var extLen [2]byte
	binary.BigEndian.PutUint16(extLen[:], uint16(len(extParam)))
	extBody = append(extBody, extLen[:]...)
	extBody = append(extBody, extParam...)

	extOpen, err := ParseBGPOpen(extBody)
	if err != nil {
		t.Fatalf("ParseBGPOpen RFC 9072: %v", err)
	}
	if extOpen.ASN != 203038 || extOpen.BGPID != "198.51.100.1" || len(extOpen.Multiproc) != 2 {
		t.Fatalf("unexpected RFC 9072 BGPOpen: %+v", extOpen)
	}
}

func TestParseBGPUpdateProductionFeatures(t *testing.T) {
	// 1. Mixed IPv4 + IPv6 UPDATE with Origin, MED, LocalPref, multi-segment AS_PATH, and distinct next hops.
	var attrs []byte
	// ORIGIN = igp (0)
	attrs = append(attrs, 0x40, bgpAttrOrigin, 1, 0)
	// AS_PATH: AS_SEQUENCE [65001, 65002] + AS_SET [65003] (4-byte ASNs)
	attrs = append(attrs, 0x40, bgpAttrASPath, 16,
		2, 2, 0, 0, 0xfd, 0xe9, 0, 0, 0xfd, 0xea,
		1, 1, 0, 0, 0xfd, 0xeb,
	)
	// NEXT_HOP = 192.0.2.254
	attrs = append(attrs, 0x40, bgpAttrNextHop, 4, 192, 0, 2, 254)
	// MED = 150
	attrs = append(attrs, 0x80, bgpAttrMED, 4, 0, 0, 0, 150)
	// LOCAL_PREF = 250
	attrs = append(attrs, 0x40, bgpAttrLocalPref, 4, 0, 0, 0, 250)
	// MP_REACH_NLRI IPv6 Unicast with RFC 2545 32-byte global(::)+link-local(fe80::1) next hop and 2001:db8:1::/48
	var mpReach []byte
	mpReach = append(mpReach, 0, 2, 1, 32)
	mpReach = append(mpReach, make([]byte, 16)...) // unspecified global :: -> fallback to link-local
	mpReach = append(mpReach, 0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1)
	mpReach = append(mpReach, 0) // reserved
	mpReach = append(mpReach, 48, 0x20, 0x01, 0x0d, 0xb8, 0x00, 0x01)
	attrs = append(attrs, 0x90, bgpAttrMPReachNLRI, 0, byte(len(mpReach)))
	attrs = append(attrs, mpReach...)

	// IPv4 unmasked NLRI 192.0.2.129/24 -> canonical 192.0.2.0/24
	v4NLRI := []byte{24, 192, 0, 2}

	payload := make([]byte, 4+len(attrs)+len(v4NLRI))
	binary.BigEndian.PutUint16(payload[2:4], uint16(len(attrs)))
	copy(payload[4:], attrs)
	copy(payload[4+len(attrs):], v4NLRI)

	up, err := ParseBGPUpdateWithOptions(payload, BGPUpdateOptions{TwoByteASN: false})
	if err != nil {
		t.Fatalf("ParseBGPUpdateWithOptions: %v", err)
	}
	if up.Origin != "igp" || !up.HasMED || up.MED != 150 || !up.HasLocalPref || up.LocalPref != 250 {
		t.Fatalf("unexpected origin/med/lp: %+v", up)
	}
	if len(up.ASPath) != 3 || up.ASPath[0] != 65001 || up.ASPath[1] != 65002 || up.ASPath[2] != 65003 {
		t.Fatalf("unexpected ASPath: %v", up.ASPath)
	}
	if len(up.Announced) != 2 {
		t.Fatalf("expected 2 NLRI (v6 + v4), got %+v", up.Announced)
	}
	if up.Announced[0].Prefix != "2001:db8:1::/48" || up.Announced[0].NextHop != "fe80::1" {
		t.Errorf("unexpected IPv6 NLRI: %+v", up.Announced[0])
	}
	if up.Announced[1].Prefix != "192.0.2.0/24" || up.Announced[1].NextHop != "192.0.2.254" {
		t.Errorf("unexpected IPv4 NLRI: %+v", up.Announced[1])
	}

	// 2. RFC 6793 AS4_PATH merging when TwoByteASN=true.
	as2Attrs := []byte{
		// AS_PATH (2-byte): [65001, 23456, 23456]
		0x40, bgpAttrASPath, 8, 2, 3, 0xfd, 0xe9, 0x5b, 0xa0, 0x5b, 0xa0,
		// AS4_PATH (4-byte): [203038, 4200000001]
		0xc0, bgpAttrAS4Path, 10, 2, 2, 0x00, 0x03, 0x19, 0x1e, 0xfa, 0x56, 0xea, 0x01,
	}
	as2Pkt := make([]byte, 4+len(as2Attrs))
	binary.BigEndian.PutUint16(as2Pkt[2:4], uint16(len(as2Attrs)))
	copy(as2Pkt[4:], as2Attrs)
	upAS4, err := ParseBGPUpdateWithOptions(as2Pkt, BGPUpdateOptions{TwoByteASN: true})
	if err != nil {
		t.Fatalf("AS4_PATH merge: %v", err)
	}
	if len(upAS4.ASPath) != 3 || upAS4.ASPath[0] != 65001 || upAS4.ASPath[1] != 203038 || upAS4.ASPath[2] != 4200000001 {
		t.Fatalf("unexpected merged ASPath: %v", upAS4.ASPath)
	}

	// 3. RFC 7911 ADD-PATH + RFC 8950 Extended Next Hop (IPv4 NLRI with IPv6 next hop).
	var extNH []byte
	extNH = append(extNH, 0, 1, 1, 16) // AFI=1, SAFI=1, NH len=16
	extNH = append(extNH, 0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 9)
	extNH = append(extNH, 0)                         // reserved
	extNH = append(extNH, 0, 0, 0, 42, 24, 10, 0, 1) // PathID=42, 10.0.1.0/24

	apAttrs := append([]byte{0x80, bgpAttrMPReachNLRI, byte(len(extNH))}, extNH...)
	apWithdrawn := []byte{0, 0, 0, 7, 24, 198, 51, 100} // PathID=7, 198.51.100.0/24
	apPkt := make([]byte, 2+len(apWithdrawn)+2+len(apAttrs))
	binary.BigEndian.PutUint16(apPkt[0:2], uint16(len(apWithdrawn)))
	copy(apPkt[2:], apWithdrawn)
	binary.BigEndian.PutUint16(apPkt[2+len(apWithdrawn):4+len(apWithdrawn)], uint16(len(apAttrs)))
	copy(apPkt[4+len(apWithdrawn):], apAttrs)

	upAP, err := ParseBGPUpdateWithOptions(apPkt, BGPUpdateOptions{
		AddPath: map[AFISAFI]bool{{AFIIPv4, SAFIUnicast}: true},
	})
	if err != nil {
		t.Fatalf("ADD-PATH + RFC 8950: %v", err)
	}
	if len(upAP.Withdrawn) != 1 || !upAP.Withdrawn[0].HasPathID || upAP.Withdrawn[0].PathID != 7 || upAP.Withdrawn[0].Prefix != "198.51.100.0/24" {
		t.Fatalf("unexpected ADD-PATH withdrawn: %+v", upAP.Withdrawn)
	}
	if len(upAP.Announced) != 1 || !upAP.Announced[0].HasPathID || upAP.Announced[0].PathID != 42 || upAP.Announced[0].NextHop != "2001:db8::9" {
		t.Fatalf("unexpected ADD-PATH announced: %+v", upAP.Announced)
	}

	// 4. End-of-RIB detection: IPv4 and MP_UNREACH IPv6.
	eorV4, err := ParseBGPUpdateWithOptions([]byte{0, 0, 0, 0}, BGPUpdateOptions{})
	if err != nil || !eorV4.IsEoR || len(eorV4.EndOfRIB) != 1 || eorV4.EndOfRIB[0] != (AFISAFI{AFIIPv4, SAFIUnicast}) {
		t.Fatalf("IPv4 EoR failed: err=%v up=%+v", err, eorV4)
	}
	eorV6Pkt := []byte{0, 0, 0, 6, 0x80, bgpAttrMPUnreachNLRI, 3, 0, 2, 1}
	eorV6, err := ParseBGPUpdateWithOptions(eorV6Pkt, BGPUpdateOptions{})
	if err != nil || !eorV6.IsEoR || len(eorV6.EndOfRIB) != 1 || eorV6.EndOfRIB[0] != (AFISAFI{AFIIPv6, SAFIUnicast}) {
		t.Fatalf("IPv6 EoR failed: err=%v up=%+v", err, eorV6)
	}

	// 5. Non-unicast AFI/SAFI (VPNv4 AFI=1, SAFI=128) is safely ignored without injecting prefixes.
	vpnMP := []byte{0, 1, 128, 12, 0, 0, 0, 0, 0, 0, 0, 0, 192, 0, 2, 1, 0, 88, 0, 1, 2, 3}
	vpnAttrs := append([]byte{0x80, bgpAttrMPReachNLRI, byte(len(vpnMP))}, vpnMP...)
	vpnPkt := make([]byte, 4+len(vpnAttrs))
	binary.BigEndian.PutUint16(vpnPkt[2:4], uint16(len(vpnAttrs)))
	copy(vpnPkt[4:], vpnAttrs)
	upVPN, err := ParseBGPUpdateWithOptions(vpnPkt, BGPUpdateOptions{})
	if err != nil || len(upVPN.Announced) != 0 {
		t.Fatalf("non-unicast VPNv4 should be ignored cleanly: err=%v announced=%+v", err, upVPN.Announced)
	}

	// 6. Unmasked prefix canonicalization (192.0.3.0/23 -> 192.0.2.0/23).
	pfx, _, err := parsePrefix([]byte{23, 192, 0, 3}, false)
	if err != nil || pfx != "192.0.2.0/23" {
		t.Fatalf("expected masked prefix 192.0.2.0/23, got %q err=%v", pfx, err)
	}

	// 7. Malformed attribute/NLRI returns error.
	if _, err := ParseBGPUpdateWithOptions([]byte{0, 0, 0, 3, 0x40, bgpAttrOrigin, 0}, BGPUpdateOptions{}); err == nil {
		t.Errorf("expected error for invalid ORIGIN length")
	}
	if _, err := ParseBGPUpdateWithOptions([]byte{0, 0, 0, 0, 24, 192}, BGPUpdateOptions{}); err == nil {
		t.Errorf("expected error for truncated NLRI")
	}
}

func TestParseBGPNotificationString(t *testing.T) {
	n, err := ParseBGPNotification([]byte{6, 2, 'b', 'y', 'e'})
	if err != nil {
		t.Fatalf("ParseBGPNotification: %v", err)
	}
	if got := n.String(); got != "Cease (6): Administrative Shutdown (2)" {
		t.Fatalf("Notification.String() = %q", got)
	}

	// Verify AFISAFI formatting, notification codes/subcodes, and MP next-hop variants.
	if got := (AFISAFI{AFIIPv4, SAFIUnicast}).String(); got != "ipv4-unicast" {
		t.Errorf("AFISAFI v4 = %q", got)
	}
	if got := (AFISAFI{AFIIPv6, SAFIUnicast}).String(); got != "ipv6-unicast" {
		t.Errorf("AFISAFI v6 = %q", got)
	}
	if got := (AFISAFI{1, 128}).String(); got != "afi-1-safi-128" {
		t.Errorf("AFISAFI custom = %q", got)
	}

	for _, pair := range [][2]uint8{
		{1, 1}, {1, 2}, {1, 3},
		{2, 1}, {2, 2}, {2, 3}, {2, 4}, {2, 6}, {2, 7},
		{3, 1}, {3, 2}, {3, 3}, {3, 4}, {3, 5}, {3, 6}, {3, 8}, {3, 9}, {3, 10}, {3, 11},
		{4, 0}, {5, 0}, {6, 1}, {6, 3}, {6, 5}, {6, 6}, {6, 7}, {6, 8}, {7, 0}, {99, 0},
	} {
		msg := (&BGPNotification{ErrorCode: pair[0], ErrorSubcode: pair[1]}).String()
		if msg == "" {
			t.Errorf("empty notification string for %v", pair)
		}
	}
	if got := (*BGPNotification)(nil).String(); got != "" {
		t.Errorf("nil BGPNotification.String() = %q", got)
	}

	if nh := decodeMPNextHop(AFIIPv4, SAFIUnicast, []byte{192, 0, 2, 1}); nh != "192.0.2.1" {
		t.Errorf("decodeMPNextHop v4 4-byte = %q", nh)
	}
	if nh := decodeMPNextHop(AFIIPv4, SAFIUnicast, append([]byte{0x20, 0x01, 0x0d, 0xb8}, make([]byte, 28)...)); nh != "2001:db8::" {
		t.Errorf("decodeMPNextHop v4 32-byte = %q", nh)
	}
	if nh := decodeMPNextHop(AFIIPv6, SAFIUnicast, append([]byte{0x20, 0x01, 0x0d, 0xb8}, make([]byte, 28)...)); nh != "2001:db8::" {
		t.Errorf("decodeMPNextHop v6 32-byte global = %q", nh)
	}
	if nh := decodeMPNextHop(1, 128, []byte{1, 2, 3, 4}); nh != "" {
		t.Errorf("decodeMPNextHop non-unicast = %q", nh)
	}
}
