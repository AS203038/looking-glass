package bmp

import (
	"encoding/binary"
	"testing"
)

// TestParseBMPCommonHeader verifies ParseBMPCommonHeader correctly parses 6-byte common headers.
func TestParseBMPCommonHeader(t *testing.T) {
	data := []byte{3, 0, 0, 0, 50, 0}
	version, length, msgType, err := ParseBMPCommonHeader(data)
	if err != nil {
		t.Fatalf("unexpected error parsing common header: %v", err)
	}
	if version != 3 || length != 50 || msgType != 0 {
		t.Errorf("unexpected values: version=%d, length=%d, type=%d", version, length, msgType)
	}

	_, _, _, err = ParseBMPCommonHeader(data[:3])
	if err == nil {
		t.Errorf("expected error for truncated header")
	}
}

// TestParsePerPeerHeader verifies ParsePerPeerHeader correctly decodes the metadata about a BGP peer.
func TestParsePerPeerHeader(t *testing.T) {
	data := make([]byte, bmpPerPeerHeaderLen)
	data[0] = 1
	data[1] = 0x00
	data[22] = 192
	data[23] = 0
	data[24] = 2
	data[25] = 1
	binary.BigEndian.PutUint32(data[26:30], 65001)

	h, err := ParsePerPeerHeader(data)
	if err != nil {
		t.Fatalf("unexpected error parsing per-peer header: %v", err)
	}
	if h.PeerType != 1 || h.PeerAddress != "192.0.2.1" || h.PeerAS != 65001 {
		t.Errorf("unexpected values: type=%d, addr=%s, AS=%d", h.PeerType, h.PeerAddress, h.PeerAS)
	}
	if h.IsIPv6() {
		t.Errorf("expected IsIPv6 to be false")
	}

	data[1] = 0x80
	copy(data[10:26], []byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})
	h6, err := ParsePerPeerHeader(data)
	if err != nil {
		t.Fatalf("unexpected error parsing IPv6 per-peer header: %v", err)
	}
	if h6.PeerAddress != "2001:db8::1" {
		t.Errorf("unexpected IPv6 address: %s", h6.PeerAddress)
	}
	if !h6.IsIPv6() {
		t.Errorf("expected IsIPv6 to be true")
	}

	_, err = ParsePerPeerHeader(data[:10])
	if err == nil {
		t.Errorf("expected error for truncated peer header")
	}
}

// TestParseBGPUpdate verifies ParseBGPUpdate decodes BGP update messages without attributes.
func TestParseBGPUpdate(t *testing.T) {
	data := []byte{0, 0, 0, 0}
	up, err := ParseBGPUpdate(data)
	if err != nil {
		t.Fatalf("unexpected error parsing empty update: %v", err)
	}
	if len(up.AnnouncedPrefixes) != 0 || len(up.WithdrawnPrefixes) != 0 {
		t.Errorf("expected empty slices, got: %+v", up)
	}

	data2 := []byte{
		0, 0,
		0, 0,
		24, 192, 0, 2,
	}
	up2, err := ParseBGPUpdate(data2)
	if err != nil {
		t.Fatalf("unexpected error parsing simple announcements: %v", err)
	}
	if len(up2.AnnouncedPrefixes) != 1 || up2.AnnouncedPrefixes[0] != "192.0.2.0/24" {
		t.Errorf("unexpected announced prefixes: %v", up2.AnnouncedPrefixes)
	}

	_, err = ParseBGPUpdate([]byte{0})
	if err == nil {
		t.Errorf("expected error for truncated update")
	}
}

// TestHelperParsers verifies sub-parsers like AS path, communities, and MP_REACH/UNREACH NLRI.
func TestHelperParsers(t *testing.T) {
	asSeq4 := []byte{2, 2, 0, 0, 0, 100, 0, 0, 0, 101}
	path4 := parseASPath(asSeq4)
	if len(path4) != 2 || path4[0] != 100 || path4[1] != 101 {
		t.Errorf("unexpected 4-byte AS path: %v", path4)
	}

	asSeq2 := []byte{2, 2, 0, 100, 0, 101}
	path2 := parseASPath(asSeq2)
	if len(path2) != 2 || path2[0] != 100 || path2[1] != 101 {
		t.Errorf("unexpected 2-byte AS path: %v", path2)
	}

	commData := []byte{0, 100, 0, 200}
	comms := parseCommunities(commData)
	if len(comms) != 1 || comms[0] != "100:200" {
		t.Errorf("unexpected communities: %v", comms)
	}

	lcommData := []byte{0, 0, 0, 100, 0, 0, 0, 200, 0, 0, 1, 0}
	lcomms := parseLargeCommunities(lcommData)
	if len(lcomms) != 1 || lcomms[0] != "100:200:256" {
		t.Errorf("unexpected large communities: %v", lcomms)
	}

	nh := parseNextHop([]byte{192, 0, 2, 1})
	if nh != "192.0.2.1" {
		t.Errorf("unexpected next hop: %s", nh)
	}

	v6NextHop := []byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}
	mpReach := append([]byte{0, 2, 1, 16}, v6NextHop...)
	mpReach = append(mpReach, 0)
	mpReach = append(mpReach, 64, 0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0)
	nh, prefixes, err := parseMPReachNLRI(mpReach)
	if err != nil {
		t.Fatalf("parseMPReachNLRI failed: %v", err)
	}
	if nh != "2001:db8::1" || len(prefixes) != 1 || prefixes[0] != "2001:db8::/64" {
		t.Errorf("unexpected MP_REACH: nh=%s, prefixes=%v", nh, prefixes)
	}

	mpUnreach := []byte{0, 2, 1}
	mpUnreach = append(mpUnreach, 64, 0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0)
	prefixes, err = parseMPUnreachNLRI(mpUnreach)
	if err != nil {
		t.Fatalf("parseMPUnreachNLRI failed: %v", err)
	}
	if len(prefixes) != 1 || prefixes[0] != "2001:db8::/64" {
		t.Errorf("unexpected MP_UNREACH: %v", prefixes)
	}
}

// TestIPContainsHelper verifies ipContains correctly reports containment of IP/prefix.
func TestIPContainsHelper(t *testing.T) {
	if !ipContains("192.0.2.0/24", "192.0.2.1") {
		t.Errorf("expected 192.0.2.0/24 to contain 192.0.2.1")
	}
	if !ipContains("192.0.2.0/24", "192.0.2.128/25") {
		t.Errorf("expected 192.0.2.0/24 to contain 192.0.2.128/25")
	}
	if !ipContains("::ffff:192.0.2.0/120", "::ffff:192.0.2.1") {
		t.Errorf("expected ::ffff:192.0.2.0/120 to contain ::ffff:192.0.2.1")
	}
	if ipContains("192.0.2.0/24", "198.51.100.1") {
		t.Errorf("expected 192.0.2.0/24 NOT to contain 198.51.100.1")
	}
	if ipContains("192.0.2.0/24", "::ffff:192.0.2.1") {
		t.Errorf("expected IPv4 192.0.2.0/24 NOT to contain IPv4-mapped IPv6 ::ffff:192.0.2.1")
	}
	if ipContains("192.0.2.0/24", "::ffff:192.0.2.0/120") {
		t.Errorf("expected IPv4 192.0.2.0/24 NOT to contain IPv4-mapped IPv6 ::ffff:192.0.2.0/120")
	}
	if ipContains("::ffff:192.0.2.0/120", "192.0.2.1") {
		t.Errorf("expected IPv4-mapped IPv6 ::ffff:192.0.2.0/120 NOT to contain IPv4 192.0.2.1")
	}
	if ipContains("192.0.2.0/24", "192.0.0.0/16") {
		t.Errorf("expected 192.0.2.0/24 NOT to contain less-specific 192.0.0.0/16")
	}
	if ipContains("192.0.2.0/24", "192.0.2") {
		t.Errorf("expected 192.0.2.0/24 NOT to match malformed non-IP string 192.0.2")
	}
	if ipContains("invalid", "1.1.1.1") {
		t.Errorf("invalid CIDR should not contain anything")
	}
}

// TestHelperParsersErrors verifies sub-parser error-handling for truncated or malformed inputs.
func TestHelperParsersErrors(t *testing.T) {
	_, _, err := parsePrefix([]byte{8}, false)
	if err == nil {
		t.Errorf("expected error for truncated prefix")
	}
	_, _, err = parsePrefix([]byte{}, false)
	if err == nil {
		t.Errorf("expected error for empty prefix")
	}
	_, _, err = parsePrefix([]byte{33, 192, 0, 2, 0, 0}, false)
	if err == nil {
		t.Errorf("expected error for IPv4 prefix length > 32")
	}
	_, _, err = parsePrefix([]byte{129, 0x20, 0x01}, true)
	if err == nil {
		t.Errorf("expected error for IPv6 prefix length > 128")
	}

	asns := parseASPath([]byte{2, 1})
	if len(asns) != 0 {
		t.Errorf("expected 0 asns, got %v", asns)
	}
	asns = parseASPath([]byte{2})
	if len(asns) != 0 {
		t.Errorf("expected 0 asns, got %v", asns)
	}

	comms := parseCommunities([]byte{0, 100})
	if len(comms) != 0 {
		t.Errorf("expected 0 comms, got %v", comms)
	}

	lcomms := parseLargeCommunities([]byte{0, 0, 0, 100})
	if len(lcomms) != 0 {
		t.Errorf("expected 0 large comms, got %v", lcomms)
	}

	nh := parseNextHop([]byte{127, 0, 0})
	if nh != "" {
		t.Errorf("expected empty next hop, got %s", nh)
	}

	_, _, err = parseMPReachNLRI([]byte{0, 2, 1})
	if err == nil {
		t.Errorf("expected error for truncated MP_REACH")
	}
	_, _, err = parseMPReachNLRI([]byte{0, 2, 1, 16})
	if err == nil {
		t.Errorf("expected error for truncated next hop bytes")
	}

	_, err = parseMPUnreachNLRI([]byte{0, 2})
	if err == nil {
		t.Errorf("expected error for truncated MP_UNREACH")
	}
}

// TestParsePathAttributesErrors verifies path attributes parser error-handling.
func TestParsePathAttributesErrors(t *testing.T) {
	_, err := parsePathAttributes([]byte{0})
	if err == nil {
		t.Errorf("expected error for truncated header")
	}

	_, err = parsePathAttributes([]byte{0x10, 1})
	if err == nil {
		t.Errorf("expected error for truncated extended length")
	}

	_, err = parsePathAttributes([]byte{0x00, 1, 10, 0})
	if err == nil {
		t.Errorf("expected error for truncated value")
	}

	attrs, err := parsePathAttributes([]byte{0x10, 1, 0, 2, 9, 9})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(attrs) != 1 || len(attrs[0].Value) != 2 {
		t.Errorf("unexpected attributes parsed: %+v", attrs)
	}
}

// TestParseBGPUpdateWithAttributes verifies ParseBGPUpdate parses AS path, community, and large community attributes.
func TestParseBGPUpdateWithAttributes(t *testing.T) {
	asAttr := []byte{0x40, 2, 6, 2, 1, 0, 0, 0, 100}
	commAttr := []byte{0x40, 8, 4, 0, 100, 0, 200}
	lcommAttr := []byte{0x40, 32, 12, 0, 0, 0, 100, 0, 0, 0, 200, 0, 0, 1, 0}

	attrs := append(asAttr, commAttr...)
	attrs = append(attrs, lcommAttr...)

	totalAttrsLen := len(attrs)

	data := make([]byte, 4+totalAttrsLen)
	binary.BigEndian.PutUint16(data[2:4], uint16(totalAttrsLen))
	copy(data[4:], attrs)

	update, err := ParseBGPUpdate(data)
	if err != nil {
		t.Fatalf("failed to parse BGP Update: %v", err)
	}

	if len(update.ASPath) != 1 || update.ASPath[0] != 100 {
		t.Errorf("expected ASPath [100], got %v", update.ASPath)
	}
	if len(update.Communities) != 1 || update.Communities[0] != "100:200" {
		t.Errorf("expected community 100:200, got %v", update.Communities)
	}
	if len(update.LargeCommunities) != 1 || update.LargeCommunities[0] != "100:200:256" {
		t.Errorf("expected large community 100:200:256, got %v", update.LargeCommunities)
	}
}

// TestParseBGPUpdateWithWithdrawnAndUnreach verifies ParseBGPUpdate parses standard withdrawn prefixes and MP_UNREACH attributes.
func TestParseBGPUpdateWithWithdrawnAndUnreach(t *testing.T) {
	withdrawn := []byte{24, 198, 51, 100}
	unreachAttr := []byte{0x80, 15, 12, 0, 2, 1, 64, 0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0}

	data := make([]byte, 4+len(withdrawn)+len(unreachAttr))
	binary.BigEndian.PutUint16(data[0:2], uint16(len(withdrawn)))
	copy(data[2:2+len(withdrawn)], withdrawn)

	offset := 2 + len(withdrawn)
	binary.BigEndian.PutUint16(data[offset:offset+2], uint16(len(unreachAttr)))
	copy(data[offset+2:], unreachAttr)

	update, err := ParseBGPUpdate(data)
	if err != nil {
		t.Fatalf("failed to parse BGP Update: %v", err)
	}

	if len(update.WithdrawnPrefixes) != 2 { // IPv4 withdrawal + IPv6 unreach withdrawal = 2 withdrawn prefixes
		t.Errorf("expected 2 withdrawn prefixes, got %d: %v", len(update.WithdrawnPrefixes), update.WithdrawnPrefixes)
	}
}

// TestParseBGPUpdateMalformed verifies ParseBGPUpdate's resilience to malformed path attributes or truncated NLRI.
func TestParseBGPUpdateMalformed(t *testing.T) {
	data := []byte{0, 0, 0, 10, 0, 1}
	_, _ = ParseBGPUpdate(data)

	data2 := []byte{0, 0, 0, 0, 24, 192}
	_, _ = ParseBGPUpdate(data2)
}

func makeBMPInfoTLV(tlvType uint16, val []byte) []byte {
	out := make([]byte, 4+len(val))
	binary.BigEndian.PutUint16(out[0:2], tlvType)
	binary.BigEndian.PutUint16(out[2:4], uint16(len(val)))
	copy(out[4:], val)
	return out
}

func TestPerPeerHeaderFlagsAndLocRIB(t *testing.T) {
	// Global peer with Post-Policy (0x40), 2-Byte ASN (0x20), Adj-RIB-Out (0x10), IPv6 (0x80), Type 1 RD.
	data := make([]byte, bmpPerPeerHeaderLen)
	data[0] = BMPPeerTypeRD
	data[1] = BMPFlagIPv6 | BMPFlagPostPolicy | BMPFlag2ByteASN | BMPFlagAdjRIBOut
	binary.BigEndian.PutUint16(data[2:4], 1)
	copy(data[4:8], []byte{192, 0, 2, 1})
	binary.BigEndian.PutUint16(data[8:10], 100)
	copy(data[10:26], []byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2})
	binary.BigEndian.PutUint32(data[26:30], 65002)
	copy(data[30:34], []byte{1, 1, 1, 1})
	binary.BigEndian.PutUint32(data[34:38], 1700000000)
	binary.BigEndian.PutUint32(data[38:42], 500000)

	h, err := ParsePerPeerHeader(data)
	if err != nil {
		t.Fatalf("ParsePerPeerHeader RD: %v", err)
	}
	if !h.IsIPv6() || !h.IsPostPolicy() || !h.Is2ByteASN() || !h.IsAdjRIBOut() || h.IsLocRIB() || h.IsFiltered() {
		t.Fatalf("unexpected flags on RD peer: %+v", h)
	}
	if h.RDString() != "192.0.2.1:100" || h.PeerKey() != "2001:db8::2@192.0.2.1:100" {
		t.Fatalf("unexpected RD/PeerKey: rd=%q key=%q", h.RDString(), h.PeerKey())
	}
	if h.Timestamp().Unix() != 1700000000 {
		t.Fatalf("unexpected timestamp: %v", h.Timestamp())
	}

	// Loc-RIB peer (PeerType=3) with F flag (0x80) and zero peer address must NOT be treated as IPv6.
	loc := make([]byte, bmpPerPeerHeaderLen)
	loc[0] = BMPPeerTypeLocRIB
	loc[1] = BMPFlagLocRIBFiltered
	binary.BigEndian.PutUint16(loc[2:4], 0)
	binary.BigEndian.PutUint16(loc[4:6], 65000)
	binary.BigEndian.PutUint32(loc[6:10], 10)
	hLoc, err := ParsePerPeerHeader(loc)
	if err != nil {
		t.Fatalf("ParsePerPeerHeader Loc-RIB: %v", err)
	}
	if !hLoc.IsLocRIB() || !hLoc.IsFiltered() || hLoc.IsIPv6() || hLoc.IsPostPolicy() || hLoc.IsAdjRIBOut() {
		t.Fatalf("unexpected Loc-RIB flags: %+v", hLoc)
	}
	if hLoc.PeerAddress != "0.0.0.0" || hLoc.PeerKey() != "locrib@65000:10" {
		t.Fatalf("unexpected Loc-RIB addr/key: addr=%q key=%q", hLoc.PeerAddress, hLoc.PeerKey())
	}
}

func TestBMPInitiationTerminationPeerUpDownStats(t *testing.T) {
	// 1. Initiation
	var initPayload []byte
	initPayload = append(initPayload, makeBMPInfoTLV(BMPInfoTLVSysName, []byte("rt1.sto1.example"))...)
	initPayload = append(initPayload, makeBMPInfoTLV(BMPInfoTLVSysDescr, []byte("FRRouting 10.0"))...)
	initPayload = append(initPayload, makeBMPInfoTLV(BMPInfoTLVString, []byte("hello"))...)
	initPayload = append(initPayload, makeBMPInfoTLV(BMPInfoTLVVRFTableName, []byte("default"))...)
	initMsg, err := ParseInitiationMessage(initPayload)
	if err != nil {
		t.Fatalf("ParseInitiationMessage: %v", err)
	}
	if initMsg.SysName != "rt1.sto1.example" || initMsg.SysDescr != "FRRouting 10.0" ||
		len(initMsg.Strings) != 1 || len(initMsg.VRFTableNames) != 1 {
		t.Fatalf("unexpected InitiationMessage: %+v", initMsg)
	}

	// 2. Termination
	var termPayload []byte
	termPayload = append(termPayload, makeBMPInfoTLV(BMPTermTLVReason, []byte{0, byte(BMPTermReasonAdminClose)})...)
	termPayload = append(termPayload, makeBMPInfoTLV(BMPTermTLVString, []byte("maintenance"))...)
	termMsg, err := ParseTerminationMessage(termPayload)
	if err != nil {
		t.Fatalf("ParseTerminationMessage: %v", err)
	}
	if !termMsg.HasReason || termMsg.Reason != BMPTermReasonAdminClose || termMsg.ReasonText != "administratively closed" {
		t.Fatalf("unexpected TerminationMessage: %+v", termMsg)
	}

	// 3. PeerUp with Sent + Received OPENs and ADD-PATH + TLV description.
	peerHdr := &PerPeerHeader{Flags: 0x00, PeerAddress: "192.0.2.1", PeerAS: 65001}
	sentCaps := []byte{
		1, 4, 0, 1, 0, 1,
		65, 4, 0, 0x03, 0x19, 0x1e, // 203038
		69, 4, 0, 1, 1, 1, // rx ADD-PATH IPv4
	}
	recvCaps := []byte{
		1, 4, 0, 1, 0, 1,
		65, 4, 0, 0, 0xfd, 0xe9, // 65001
		69, 4, 0, 1, 1, 2, // tx ADD-PATH IPv4
	}
	buildOpen := func(bgpID [4]byte, caps []byte) []byte {
		param := append([]byte{2, byte(len(caps))}, caps...)
		body := []byte{4, 0x5b, 0xa0, 0, 90, bgpID[0], bgpID[1], bgpID[2], bgpID[3], byte(len(param))}
		body = append(body, param...)
		return buildBGPWireMessage(BGPMsgOpen, body)
	}
	peerUpBody := make([]byte, 20)
	copy(peerUpBody[12:16], []byte{192, 0, 2, 254})
	binary.BigEndian.PutUint16(peerUpBody[16:18], 179)
	binary.BigEndian.PutUint16(peerUpBody[18:20], 54321)
	peerUpBody = append(peerUpBody, buildOpen([4]byte{192, 0, 2, 254}, sentCaps)...)
	peerUpBody = append(peerUpBody, buildOpen([4]byte{192, 0, 2, 1}, recvCaps)...)
	peerUpBody = append(peerUpBody, makeBMPInfoTLV(BMPInfoTLVString, []byte("IXP RS1"))...)

	pu, err := ParsePeerUpMessage(peerHdr, peerUpBody)
	if err != nil {
		t.Fatalf("ParsePeerUpMessage: %v", err)
	}
	if pu.LocalAddress != "192.0.2.254" || pu.Description != "IXP RS1" ||
		pu.SentOpen.ASN != 203038 || pu.ReceivedOpen.ASN != 65001 {
		t.Fatalf("unexpected PeerUpMessage: %+v", pu)
	}
	if ap := pu.AddPathIn(); !ap[AFISAFI{AFIIPv4, SAFIUnicast}] {
		t.Fatalf("expected AddPathIn for IPv4 Unicast, got %+v", ap)
	}
	if len(pu.NegotiatedFamilies()) != 1 || pu.NegotiatedFamilies()[0].String() != "ipv4-unicast" {
		t.Fatalf("unexpected negotiated families: %+v", pu.NegotiatedFamilies())
	}

	// 4. PeerDown (Notification, FSM, TLV).
	notif := buildBGPWireMessage(BGPMsgNotification, []byte{6, 4})
	pdNotif, err := ParsePeerDownMessage(append([]byte{BMPPeerDownRemoteNotification}, notif...))
	if err != nil || pdNotif.Notification == nil || pdNotif.ReasonText != "remote notification: Cease (6): Administrative Reset (4)" {
		t.Fatalf("PeerDown notification failed: err=%v msg=%+v", err, pdNotif)
	}
	pdFSM, err := ParsePeerDownMessage([]byte{BMPPeerDownLocalFSM, 0, 12})
	if err != nil || !pdFSM.HasFSMEvent || pdFSM.FSMEvent != 12 {
		t.Fatalf("PeerDown FSM failed: err=%v msg=%+v", err, pdFSM)
	}
	pdTLV, err := ParsePeerDownMessage(append([]byte{BMPPeerDownLocalTLV}, makeBMPInfoTLV(BMPInfoTLVString, []byte("bgp hold expired"))...))
	if err != nil || pdTLV.ReasonText != "bgp hold expired" {
		t.Fatalf("PeerDown TLV failed: err=%v msg=%+v", err, pdTLV)
	}

	// 5. StatsReport.
	var statsBody [4]byte
	binary.BigEndian.PutUint32(statsBody[:], 3)
	sb := statsBody[:]
	sb = append(sb, makeBMPInfoTLV(BMPStatRejectedPrefixes, []byte{0, 0, 0, 15})...)
	var g8 [8]byte
	binary.BigEndian.PutUint64(g8[:], 950000)
	sb = append(sb, makeBMPInfoTLV(BMPStatAdjRIBInRoutes, g8[:])...)
	binary.BigEndian.PutUint64(g8[:], 120000)
	sb = append(sb, makeBMPInfoTLV(BMPStatAdjRIBOutPostRoutes, g8[:])...)

	sr, err := ParseStatsReport(sb)
	if err != nil {
		t.Fatalf("ParseStatsReport: %v", err)
	}
	if !sr.HasRejected || sr.RejectedPrefixes != 15 || !sr.HasAdjRIBIn || sr.AdjRIBInRoutes != 950000 || !sr.HasAdjRIBOutPost || sr.AdjRIBOutPostRoutes != 120000 {
		t.Fatalf("unexpected StatsReport: %+v", sr)
	}

	// Additional coverage for termination reasons, RD types, per-AFI stats, and AddPathOut.
	for _, r := range []uint16{BMPTermReasonAdminClose, BMPTermReasonUnspecified, BMPTermReasonOutOfResources, BMPTermReasonRedundantConn, BMPTermReasonPermClosed, 99} {
		if terminationReasonString(r) == "" {
			t.Errorf("empty terminationReasonString for %d", r)
		}
	}
	rd2 := PerPeerHeader{PeerType: BMPPeerTypeRD, PeerAddress: "192.0.2.5", PeerDistinguisher: [8]byte{0, 2, 0, 3, 0x19, 0x1e, 0, 7}}
	if rd2.RDString() != "203038:7" {
		t.Errorf("Type 2 RDString = %q, want 203038:7", rd2.RDString())
	}
	rdHex := PerPeerHeader{PeerType: BMPPeerTypeRD, PeerAddress: "192.0.2.5", PeerDistinguisher: [8]byte{0, 9, 1, 2, 3, 4, 5, 6}}
	if rdHex.RDString() != "0009010203040506" {
		t.Errorf("unknown RDString = %q", rdHex.RDString())
	}
	if !(&PerPeerHeader{}).Timestamp().IsZero() {
		t.Errorf("expected zero Timestamp")
	}

	if out := pu.AddPathOut(); out != nil {
		t.Errorf("expected nil AddPathOut when send/recv inverted, got %+v", out)
	}
	pu.SentOpen.AddPath[AFISAFI{AFIIPv4, SAFIUnicast}] = 3
	pu.ReceivedOpen.AddPath[AFISAFI{AFIIPv4, SAFIUnicast}] = 3
	if out := pu.AddPathOut(); !out[AFISAFI{AFIIPv4, SAFIUnicast}] {
		t.Errorf("expected AddPathOut enabled for IPv4 Unicast")
	}

	var afiStat [11]byte
	binary.BigEndian.PutUint16(afiStat[0:2], AFIIPv6)
	afiStat[2] = SAFIUnicast
	binary.BigEndian.PutUint64(afiStat[3:11], 42)
	var cntBuf [4]byte
	binary.BigEndian.PutUint32(cntBuf[:], 2)
	srAFI := append(cntBuf[:], makeBMPInfoTLV(BMPStatAdjRIBInAFIRoutes, afiStat[:])...)
	srAFI = append(srAFI, makeBMPInfoTLV(BMPStatLocRIBRoutes, g8[:])...)
	parsedSRAFI, err := ParseStatsReport(srAFI)
	if err != nil || !parsedSRAFI.HasLocRIB || len(parsedSRAFI.Stats) != 2 || !parsedSRAFI.Stats[0].HasAFI || parsedSRAFI.Stats[0].Counter != 42 {
		t.Fatalf("ParseStatsReport AFI failed: err=%v sr=%+v", err, parsedSRAFI)
	}
}
