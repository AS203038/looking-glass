package bmp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
)

const (
	bgpHeaderLen = 19

	// BGP message types (RFC 4271).
	BGPMsgOpen         uint8 = 1
	BGPMsgUpdate       uint8 = 2
	BGPMsgNotification uint8 = 3
	BGPMsgKeepalive    uint8 = 4
	BGPMsgRouteRefresh uint8 = 5

	// BGP AFI/SAFI numbers.
	AFIIPv4     uint16 = 1
	AFIIPv6     uint16 = 2
	SAFIUnicast uint8  = 1

	// BGP Path Attribute type codes.
	bgpAttrOrigin           uint8 = 1
	bgpAttrASPath           uint8 = 2
	bgpAttrNextHop          uint8 = 3
	bgpAttrMED              uint8 = 4
	bgpAttrLocalPref        uint8 = 5
	bgpAttrCommunities      uint8 = 8
	bgpAttrMPReachNLRI      uint8 = 14
	bgpAttrMPUnreachNLRI    uint8 = 15
	bgpAttrAS4Path          uint8 = 17
	bgpAttrLargeCommunities uint8 = 32

	// AS_PATH segment types (RFC 4271 / RFC 5065).
	asSegSet            uint8 = 1
	asSegSequence       uint8 = 2
	asSegConfedSequence uint8 = 3
	asSegConfedSet      uint8 = 4

	// BGP Capability codes (RFC 5492).
	bgpCapMultiprotocol   uint8 = 1
	bgpCapExtendedNextHop uint8 = 5
	bgpCapFourOctetASN    uint8 = 65
	bgpCapAddPath         uint8 = 69
)

// AFISAFI identifies a BGP Address Family Identifier and Subsequent AFI pair.
type AFISAFI struct {
	AFI  uint16
	SAFI uint8
}

// String returns the canonical family label (e.g. "ipv4-unicast", "ipv6-unicast").
func (a AFISAFI) String() string {
	switch {
	case a.AFI == AFIIPv4 && a.SAFI == SAFIUnicast:
		return "ipv4-unicast"
	case a.AFI == AFIIPv6 && a.SAFI == SAFIUnicast:
		return "ipv6-unicast"
	default:
		return fmt.Sprintf("afi-%d-safi-%d", a.AFI, a.SAFI)
	}
}

// BGPMessage represents a framed BGP-4 message (RFC 4271 / RFC 8654).
type BGPMessage struct {
	Length uint16
	Type   uint8
	Body   []byte
}

// BGPOpen represents a decoded BGP OPEN message.
type BGPOpen struct {
	Version         uint8
	MyAS            uint16
	ASN             uint32
	HoldTime        uint16
	BGPID           string
	FourByteASN     bool
	Multiproc       []AFISAFI
	AddPath         map[AFISAFI]uint8
	ExtendedNextHop bool
}

// BGPNotification represents a decoded BGP NOTIFICATION message.
type BGPNotification struct {
	ErrorCode    uint8
	ErrorSubcode uint8
	Data         []byte
}

// String formats the BGP NOTIFICATION error code and subcode into a readable string.
func (n *BGPNotification) String() string {
	if n == nil {
		return ""
	}
	codeName := bgpErrorCodeName(n.ErrorCode)
	subName := bgpErrorSubcodeName(n.ErrorCode, n.ErrorSubcode)
	if subName != "" {
		return fmt.Sprintf("%s (%d): %s (%d)", codeName, n.ErrorCode, subName, n.ErrorSubcode)
	}
	return fmt.Sprintf("%s (%d) subcode %d", codeName, n.ErrorCode, n.ErrorSubcode)
}

func bgpErrorCodeName(code uint8) string {
	switch code {
	case 1:
		return "Message Header Error"
	case 2:
		return "OPEN Message Error"
	case 3:
		return "UPDATE Message Error"
	case 4:
		return "Hold Timer Expired"
	case 5:
		return "Finite State Machine Error"
	case 6:
		return "Cease"
	case 7:
		return "ROUTE-REFRESH Message Error"
	default:
		return "Unknown Error"
	}
}

func bgpErrorSubcodeName(code, sub uint8) string {
	switch code {
	case 1:
		switch sub {
		case 1:
			return "Connection Not Synchronized"
		case 2:
			return "Bad Message Length"
		case 3:
			return "Bad Message Type"
		}
	case 2:
		switch sub {
		case 1:
			return "Unsupported Version Number"
		case 2:
			return "Bad Peer AS"
		case 3:
			return "Bad BGP Identifier"
		case 4:
			return "Unsupported Optional Parameter"
		case 6:
			return "Unacceptable Hold Time"
		case 7:
			return "Unsupported Capability"
		}
	case 3:
		switch sub {
		case 1:
			return "Malformed Attribute List"
		case 2:
			return "Unrecognized Well-known Attribute"
		case 3:
			return "Missing Well-known Attribute"
		case 4:
			return "Attribute Flags Error"
		case 5:
			return "Attribute Length Error"
		case 6:
			return "Invalid ORIGIN Attribute"
		case 8:
			return "Invalid NEXT_HOP Attribute"
		case 9:
			return "Optional Attribute Error"
		case 10:
			return "Invalid Network Field"
		case 11:
			return "Malformed AS_PATH"
		}
	case 6:
		switch sub {
		case 1:
			return "Maximum Number of Prefixes Reached"
		case 2:
			return "Administrative Shutdown"
		case 3:
			return "Peer De-configured"
		case 4:
			return "Administrative Reset"
		case 5:
			return "Connection Rejected"
		case 6:
			return "Other Configuration Change"
		case 7:
			return "Connection Collision Resolution"
		case 8:
			return "Out of Resources"
		}
	}
	return ""
}

// NLRI represents a single announced or withdrawn prefix with optional ADD-PATH ID and family next-hop.
type NLRI struct {
	Prefix    string
	PathID    uint32
	HasPathID bool
	NextHop   string
	AFI       uint16
	SAFI      uint8
}

// BGPUpdateOptions controls BGP UPDATE decoding for a specific BMP peer session.
type BGPUpdateOptions struct {
	TwoByteASN bool
	AddPath    map[AFISAFI]bool
}

// BGPUpdate holds the parsed elements of a BGP Update message.
type BGPUpdate struct {
	AnnouncedPrefixes []string
	WithdrawnPrefixes []string
	Announced         []NLRI
	Withdrawn         []NLRI
	ASPath            []uint32
	NextHop           string
	Origin            string
	MED               uint32
	HasMED            bool
	LocalPref         uint32
	HasLocalPref      bool
	Communities       []string
	LargeCommunities  []string
	EndOfRIB          []AFISAFI
	IsEoR             bool
}

// ParseBGPMessage validates and extracts one BGP-4 message from data, returning the message and bytes consumed.
func ParseBGPMessage(data []byte) (*BGPMessage, int, error) {
	if len(data) < bgpHeaderLen {
		return nil, 0, errors.New("truncated BGP message header")
	}
	for i := 0; i < 16; i++ {
		if data[i] != 0xff {
			return nil, 0, errors.New("invalid BGP synchronization marker")
		}
	}
	msgLen := binary.BigEndian.Uint16(data[16:18])
	if msgLen < bgpHeaderLen {
		return nil, 0, fmt.Errorf("invalid BGP message length %d", msgLen)
	}
	if int(msgLen) > len(data) {
		return nil, 0, errors.New("truncated BGP message payload")
	}
	return &BGPMessage{
		Length: msgLen,
		Type:   data[18],
		Body:   data[bgpHeaderLen:msgLen],
	}, int(msgLen), nil
}

// ParseBGPOpen decodes a BGP OPEN message body (including RFC 9072 Extended Optional Parameters).
func ParseBGPOpen(body []byte) (*BGPOpen, error) {
	if len(body) < 10 {
		return nil, errors.New("truncated BGP OPEN body")
	}
	open := &BGPOpen{
		Version:  body[0],
		MyAS:     binary.BigEndian.Uint16(body[1:3]),
		HoldTime: binary.BigEndian.Uint16(body[3:5]),
		AddPath:  make(map[AFISAFI]uint8),
	}
	var bgpID [4]byte
	copy(bgpID[:], body[5:9])
	open.BGPID = netip.AddrFrom4(bgpID).String()

	optLen := int(body[9])
	params := body[10:]

	if optLen > 0 {
		if len(params) >= 3 && params[0] == 255 {
			// RFC 9072 Extended Optional Parameters Length.
			extLen := int(binary.BigEndian.Uint16(params[1:3]))
			params = params[3:]
			if len(params) < extLen {
				return nil, errors.New("truncated extended BGP OPEN optional parameters")
			}
			params = params[:extLen]
			for offset := 0; offset < len(params); {
				if len(params)-offset < 3 {
					return nil, errors.New("truncated extended BGP OPEN parameter header")
				}
				pType := params[offset]
				pLen := int(binary.BigEndian.Uint16(params[offset+1 : offset+3]))
				offset += 3
				if len(params)-offset < pLen {
					return nil, errors.New("truncated extended BGP OPEN parameter value")
				}
				if pType == 2 {
					if err := parseBGPCapabilities(params[offset:offset+pLen], open); err != nil {
						return nil, err
					}
				}
				offset += pLen
			}
		} else {
			if len(params) < optLen {
				return nil, errors.New("truncated BGP OPEN optional parameters")
			}
			params = params[:optLen]
			for offset := 0; offset < len(params); {
				if len(params)-offset < 2 {
					return nil, errors.New("truncated BGP OPEN parameter header")
				}
				pType := params[offset]
				pLen := int(params[offset+1])
				offset += 2
				if len(params)-offset < pLen {
					return nil, errors.New("truncated BGP OPEN parameter value")
				}
				if pType == 2 {
					if err := parseBGPCapabilities(params[offset:offset+pLen], open); err != nil {
						return nil, err
					}
				}
				offset += pLen
			}
		}
	}

	if !open.FourByteASN {
		open.ASN = uint32(open.MyAS)
	}
	return open, nil
}

func parseBGPCapabilities(data []byte, open *BGPOpen) error {
	for offset := 0; offset < len(data); {
		if len(data)-offset < 2 {
			return errors.New("truncated BGP capability header")
		}
		capCode := data[offset]
		capLen := int(data[offset+1])
		offset += 2
		if len(data)-offset < capLen {
			return errors.New("truncated BGP capability value")
		}
		val := data[offset : offset+capLen]
		offset += capLen

		switch capCode {
		case bgpCapMultiprotocol:
			if len(val) == 4 {
				afi := binary.BigEndian.Uint16(val[0:2])
				safi := val[3]
				open.Multiproc = append(open.Multiproc, AFISAFI{AFI: afi, SAFI: safi})
			}
		case bgpCapExtendedNextHop:
			if len(val) >= 6 && len(val)%6 == 0 {
				open.ExtendedNextHop = true
			}
		case bgpCapFourOctetASN:
			if len(val) == 4 {
				open.ASN = binary.BigEndian.Uint32(val)
				open.FourByteASN = true
			}
		case bgpCapAddPath:
			for i := 0; i+4 <= len(val); i += 4 {
				afi := binary.BigEndian.Uint16(val[i : i+2])
				safi := val[i+2]
				sr := val[i+3]
				open.AddPath[AFISAFI{AFI: afi, SAFI: safi}] = sr
			}
		}
	}
	return nil
}

// ParseBGPNotification decodes a BGP NOTIFICATION message body.
func ParseBGPNotification(body []byte) (*BGPNotification, error) {
	if len(body) < 2 {
		return nil, errors.New("truncated BGP NOTIFICATION body")
	}
	var data []byte
	if len(body) > 2 {
		data = append([]byte(nil), body[2:]...)
	}
	return &BGPNotification{
		ErrorCode:    body[0],
		ErrorSubcode: body[1],
		Data:         data,
	}, nil
}

// ParseBGPUpdate parses a raw BGP Update payload using inferred ASN width and no ADD-PATH.
func ParseBGPUpdate(data []byte) (*BGPUpdate, error) {
	return parseBGPUpdate(data, BGPUpdateOptions{}, true)
}

// ParseBGPUpdateWithOptions parses a raw BGP Update payload using explicit session options.
func ParseBGPUpdateWithOptions(data []byte, opts BGPUpdateOptions) (*BGPUpdate, error) {
	return parseBGPUpdate(data, opts, false)
}

func parseBGPUpdate(data []byte, opts BGPUpdateOptions, inferASPath bool) (*BGPUpdate, error) {
	if len(data) < 2 {
		return nil, errors.New("truncated BGP Update header")
	}
	update := &BGPUpdate{}

	withdrawnLen := int(binary.BigEndian.Uint16(data[0:2]))
	if len(data) < 2+withdrawnLen+2 {
		return nil, errors.New("truncated withdrawn routes block")
	}

	v4Family := AFISAFI{AFI: AFIIPv4, SAFI: SAFIUnicast}
	v4AddPath := opts.AddPath != nil && opts.AddPath[v4Family]

	offset := 2
	endWithdrawn := offset + withdrawnLen
	withdrawnNLRIs, err := parseNLRIs(data[offset:endWithdrawn], false, v4AddPath, v4Family)
	if err != nil {
		return nil, fmt.Errorf("withdrawn routes: %w", err)
	}
	for _, n := range withdrawnNLRIs {
		update.Withdrawn = append(update.Withdrawn, n)
		update.WithdrawnPrefixes = append(update.WithdrawnPrefixes, n.Prefix)
	}

	offset = endWithdrawn
	attrsLen := int(binary.BigEndian.Uint16(data[offset : offset+2]))
	offset += 2
	if len(data) < offset+attrsLen {
		return nil, errors.New("truncated path attributes block")
	}
	endAttrs := offset + attrsLen
	attrs, err := parsePathAttributes(data[offset:endAttrs])
	if err != nil {
		return nil, fmt.Errorf("path attributes: %w", err)
	}

	var (
		ipv4NextHop string
		mpNextHop   string
		as2Segments []asPathSegment
		as4Segments []asPathSegment
		hasASPath   bool
		hasAS4Path  bool
	)

	for _, attr := range attrs {
		switch attr.Type {
		case bgpAttrOrigin:
			if len(attr.Value) != 1 {
				return nil, errors.New("invalid ORIGIN attribute length")
			}
			switch attr.Value[0] {
			case 0:
				update.Origin = "igp"
			case 1:
				update.Origin = "egp"
			case 2:
				update.Origin = "incomplete"
			}
		case bgpAttrASPath:
			hasASPath = true
			if inferASPath {
				as2Segments = parseASPathSegmentsInferred(attr.Value)
			} else if opts.TwoByteASN {
				segs, serr := parseASPathSegments(attr.Value, 2)
				if serr != nil {
					return nil, fmt.Errorf("AS_PATH: %w", serr)
				}
				as2Segments = segs
			} else {
				segs, serr := parseASPathSegments(attr.Value, 4)
				if serr != nil {
					return nil, fmt.Errorf("AS_PATH: %w", serr)
				}
				as2Segments = segs
			}
		case bgpAttrNextHop:
			if len(attr.Value) != 4 {
				return nil, errors.New("invalid NEXT_HOP attribute length")
			}
			ipv4NextHop = parseNextHop(attr.Value)
		case bgpAttrMED:
			if len(attr.Value) != 4 {
				return nil, errors.New("invalid MED attribute length")
			}
			update.MED = binary.BigEndian.Uint32(attr.Value)
			update.HasMED = true
		case bgpAttrLocalPref:
			if len(attr.Value) != 4 {
				return nil, errors.New("invalid LOCAL_PREF attribute length")
			}
			update.LocalPref = binary.BigEndian.Uint32(attr.Value)
			update.HasLocalPref = true
		case bgpAttrCommunities:
			if len(attr.Value)%4 != 0 {
				return nil, errors.New("invalid COMMUNITIES attribute length")
			}
			update.Communities = parseCommunities(attr.Value)
		case bgpAttrLargeCommunities:
			if len(attr.Value)%12 != 0 {
				return nil, errors.New("invalid LARGE_COMMUNITIES attribute length")
			}
			update.LargeCommunities = parseLargeCommunities(attr.Value)
		case bgpAttrAS4Path:
			segs, serr := parseASPathSegments(attr.Value, 4)
			if serr != nil {
				return nil, fmt.Errorf("AS4_PATH: %w", serr)
			}
			as4Segments = segs
			hasAS4Path = true
		case bgpAttrMPReachNLRI:
			nh, nlris, _, merr := parseMPReachNLRIWithOptions(attr.Value, opts.AddPath)
			if merr != nil {
				return nil, fmt.Errorf("MP_REACH_NLRI: %w", merr)
			}
			if nh != "" && mpNextHop == "" {
				mpNextHop = nh
			}
			for _, n := range nlris {
				update.Announced = append(update.Announced, n)
				update.AnnouncedPrefixes = append(update.AnnouncedPrefixes, n.Prefix)
			}
		case bgpAttrMPUnreachNLRI:
			nlris, fam, eor, uerr := parseMPUnreachNLRIWithOptions(attr.Value, opts.AddPath)
			if uerr != nil {
				return nil, fmt.Errorf("MP_UNREACH_NLRI: %w", uerr)
			}
			if eor {
				update.EndOfRIB = append(update.EndOfRIB, fam)
				update.IsEoR = true
			}
			for _, n := range nlris {
				update.Withdrawn = append(update.Withdrawn, n)
				update.WithdrawnPrefixes = append(update.WithdrawnPrefixes, n.Prefix)
			}
		}
	}

	if hasASPath {
		if opts.TwoByteASN && hasAS4Path {
			update.ASPath = flattenASPathSegments(mergeAS4Path(as2Segments, as4Segments))
		} else {
			update.ASPath = flattenASPathSegments(as2Segments)
		}
	} else if hasAS4Path {
		update.ASPath = flattenASPathSegments(as4Segments)
	}

	offset = endAttrs
	v4Announced, err := parseNLRIs(data[offset:], false, v4AddPath, v4Family)
	if err != nil {
		return nil, fmt.Errorf("announced NLRI: %w", err)
	}
	for _, n := range v4Announced {
		n.NextHop = ipv4NextHop
		update.Announced = append(update.Announced, n)
		update.AnnouncedPrefixes = append(update.AnnouncedPrefixes, n.Prefix)
	}

	if ipv4NextHop != "" {
		update.NextHop = ipv4NextHop
	} else if mpNextHop != "" {
		update.NextHop = mpNextHop
	}

	// RFC 4724 IPv4 Unicast End-of-RIB marker: 4 zero bytes (no withdrawn, no attrs, no NLRI).
	if withdrawnLen == 0 && attrsLen == 0 && len(data) == 4 {
		update.EndOfRIB = append(update.EndOfRIB, v4Family)
		update.IsEoR = true
	}

	return update, nil
}

func parseNLRIs(data []byte, isIPv6 bool, addPath bool, fam AFISAFI) ([]NLRI, error) {
	if len(data) == 0 {
		return nil, nil
	}
	nlris := make([]NLRI, 0, 4)
	offset := 0
	for offset < len(data) {
		var pathID uint32
		if addPath {
			if len(data)-offset < 4 {
				return nil, errors.New("truncated ADD-PATH identifier")
			}
			pathID = binary.BigEndian.Uint32(data[offset : offset+4])
			offset += 4
		}
		prefix, read, err := parsePrefix(data[offset:], isIPv6)
		if err != nil {
			return nil, err
		}
		nlris = append(nlris, NLRI{
			Prefix:    prefix,
			PathID:    pathID,
			HasPathID: addPath,
			AFI:       fam.AFI,
			SAFI:      fam.SAFI,
		})
		offset += read
	}
	return nlris, nil
}

// parsePrefix extracts an IPNet prefix in canonical masked "IP/Length" format.
func parsePrefix(data []byte, isIPv6 bool) (string, int, error) {
	if len(data) == 0 {
		return "", 0, errors.New("empty prefix")
	}
	length := int(data[0])
	maxBits := 32
	if isIPv6 {
		maxBits = 128
	}
	if length > maxBits {
		return "", 0, errors.New("invalid prefix length")
	}
	bytesLen := (length + 7) / 8
	if len(data) < 1+bytesLen {
		return "", 0, errors.New("truncated prefix payload")
	}
	var pfx netip.Prefix
	if isIPv6 {
		var ipBytes [16]byte
		copy(ipBytes[:], data[1:1+bytesLen])
		pfx = netip.PrefixFrom(netip.AddrFrom16(ipBytes), length).Masked()
	} else {
		var ipBytes [4]byte
		copy(ipBytes[:], data[1:1+bytesLen])
		pfx = netip.PrefixFrom(netip.AddrFrom4(ipBytes), length).Masked()
	}
	return pfx.String(), 1 + bytesLen, nil
}

// PathAttribute describes one attribute TLV in a BGP update.
type PathAttribute struct {
	Flags uint8
	Type  uint8
	Value []byte
}

// parsePathAttributes extracts attribute TLV structures.
func parsePathAttributes(data []byte) ([]PathAttribute, error) {
	attrs := make([]PathAttribute, 0, 8)
	offset := 0
	for offset < len(data) {
		if len(data)-offset < 2 {
			return nil, errors.New("truncated attribute header")
		}
		flags := data[offset]
		typeCode := data[offset+1]
		offset += 2
		length := 0
		if flags&0x10 != 0 { // Extended length (2 bytes length)
			if len(data)-offset < 2 {
				return nil, errors.New("truncated extended attribute length")
			}
			length = int(binary.BigEndian.Uint16(data[offset : offset+2]))
			offset += 2
		} else {
			if len(data)-offset < 1 {
				return nil, errors.New("truncated attribute length")
			}
			length = int(data[offset])
			offset += 1
		}
		if len(data)-offset < length {
			return nil, errors.New("truncated attribute value")
		}
		attrs = append(attrs, PathAttribute{
			Flags: flags,
			Type:  typeCode,
			Value: data[offset : offset+length],
		})
		offset += length
	}
	return attrs, nil
}

type asPathSegment struct {
	Type uint8
	ASNs []uint32
}

func parseASPathSegments(value []byte, asnSize int) ([]asPathSegment, error) {
	if asnSize != 2 && asnSize != 4 {
		return nil, fmt.Errorf("invalid ASN width %d", asnSize)
	}
	segs := make([]asPathSegment, 0, 2)
	offset := 0
	for offset < len(value) {
		if len(value)-offset < 2 {
			return nil, errors.New("truncated AS_PATH segment header")
		}
		segType := value[offset]
		segLen := int(value[offset+1])
		offset += 2
		if segType < asSegSet || segType > asSegConfedSet {
			return nil, fmt.Errorf("invalid AS_PATH segment type %d", segType)
		}
		need := segLen * asnSize
		if len(value)-offset < need {
			return nil, errors.New("truncated AS_PATH segment data")
		}
		asns := make([]uint32, segLen)
		for i := 0; i < segLen; i++ {
			if asnSize == 4 {
				asns[i] = binary.BigEndian.Uint32(value[offset : offset+4])
			} else {
				asns[i] = uint32(binary.BigEndian.Uint16(value[offset : offset+2]))
			}
			offset += asnSize
		}
		segs = append(segs, asPathSegment{Type: segType, ASNs: asns})
	}
	return segs, nil
}

func parseASPathSegmentsInferred(value []byte) []asPathSegment {
	if len(value) == 0 {
		return nil
	}
	if segs4, err := parseASPathSegments(value, 4); err == nil {
		return segs4
	}
	if segs2, err := parseASPathSegments(value, 2); err == nil {
		return segs2
	}
	return nil
}

func flattenASPathSegments(segs []asPathSegment) []uint32 {
	var total int
	for _, s := range segs {
		switch s.Type {
		case asSegSequence, asSegSet:
			total += len(s.ASNs)
		}
	}
	if total == 0 {
		return nil
	}
	out := make([]uint32, 0, total)
	for _, s := range segs {
		if s.Type == asSegSequence || s.Type == asSegSet {
			out = append(out, s.ASNs...)
		}
	}
	return out
}

func asPathHopCount(segs []asPathSegment) int {
	hops := 0
	for _, s := range segs {
		switch s.Type {
		case asSegSequence:
			hops += len(s.ASNs)
		case asSegSet:
			if len(s.ASNs) > 0 {
				hops++
			}
		}
	}
	return hops
}

// mergeAS4Path combines a 2-byte AS_PATH with an RFC 6793 AS4_PATH attribute.
func mergeAS4Path(as2, as4 []asPathSegment) []asPathSegment {
	count2 := asPathHopCount(as2)
	count4 := asPathHopCount(as4)
	if count4 == 0 || count2 < count4 {
		return as2
	}
	keepHops := count2 - count4
	merged := make([]asPathSegment, 0, len(as2)+len(as4))
	for _, s := range as2 {
		if keepHops == 0 {
			break
		}
		switch s.Type {
		case asSegConfedSequence, asSegConfedSet:
			merged = append(merged, s)
		case asSegSet:
			if len(s.ASNs) > 0 {
				merged = append(merged, s)
				keepHops--
			}
		case asSegSequence:
			if len(s.ASNs) <= keepHops {
				merged = append(merged, s)
				keepHops -= len(s.ASNs)
			} else {
				merged = append(merged, asPathSegment{
					Type: asSegSequence,
					ASNs: append([]uint32(nil), s.ASNs[:keepHops]...),
				})
				keepHops = 0
			}
		}
	}
	for _, s := range as4 {
		if s.Type == asSegSequence || s.Type == asSegSet {
			merged = append(merged, s)
		}
	}
	return merged
}

// parseASPath decodes the ASNs from an AS_PATH attribute (inferring 4-byte vs 2-byte width).
func parseASPath(value []byte) []uint32 {
	return flattenASPathSegments(parseASPathSegmentsInferred(value))
}

// parseCommunities extracts RFC 1997 communities as "ASN:VALUE".
func parseCommunities(value []byte) []string {
	comms := make([]string, 0, len(value)/4)
	var buf [16]byte
	for i := 0; i+4 <= len(value); i += 4 {
		asn := binary.BigEndian.Uint16(value[i : i+2])
		val := binary.BigEndian.Uint16(value[i+2 : i+4])
		b := strconv.AppendUint(buf[:0], uint64(asn), 10)
		b = append(b, ':')
		b = strconv.AppendUint(b, uint64(val), 10)
		comms = append(comms, string(b))
	}
	return comms
}

// parseLargeCommunities extracts RFC 8092 communities as "Global:Local1:Local2".
func parseLargeCommunities(value []byte) []string {
	comms := make([]string, 0, len(value)/12)
	var buf [36]byte
	for i := 0; i+12 <= len(value); i += 12 {
		global := binary.BigEndian.Uint32(value[i : i+4])
		local1 := binary.BigEndian.Uint32(value[i+4 : i+8])
		local2 := binary.BigEndian.Uint32(value[i+8 : i+12])
		b := strconv.AppendUint(buf[:0], uint64(global), 10)
		b = append(b, ':')
		b = strconv.AppendUint(b, uint64(local1), 10)
		b = append(b, ':')
		b = strconv.AppendUint(b, uint64(local2), 10)
		comms = append(comms, string(b))
	}
	return comms
}

// parseNextHop decodes standard IPv4 next-hop.
func parseNextHop(value []byte) string {
	if len(value) == 4 {
		var addr [4]byte
		copy(addr[:], value)
		return netip.AddrFrom4(addr).String()
	}
	return ""
}

func decodeMPNextHop(afi uint16, safi uint8, nhBytes []byte) string {
	if safi != SAFIUnicast {
		return ""
	}
	switch afi {
	case AFIIPv4:
		switch len(nhBytes) {
		case 4:
			var addr [4]byte
			copy(addr[:], nhBytes)
			return netip.AddrFrom4(addr).String()
		case 16:
			// RFC 8950 Extended Next Hop (IPv4 NLRI with IPv6 next hop).
			var addr [16]byte
			copy(addr[:], nhBytes)
			return netip.AddrFrom16(addr).Unmap().String()
		case 32:
			var global [16]byte
			copy(global[:], nhBytes[:16])
			ga := netip.AddrFrom16(global).Unmap()
			if !ga.IsUnspecified() {
				return ga.String()
			}
			var ll [16]byte
			copy(ll[:], nhBytes[16:32])
			return netip.AddrFrom16(ll).Unmap().String()
		}
	case AFIIPv6:
		switch len(nhBytes) {
		case 16:
			var addr [16]byte
			copy(addr[:], nhBytes)
			return netip.AddrFrom16(addr).Unmap().String()
		case 32:
			// RFC 2545 global + link-local next hop pair.
			var global [16]byte
			copy(global[:], nhBytes[:16])
			ga := netip.AddrFrom16(global).Unmap()
			if !ga.IsUnspecified() {
				return ga.String()
			}
			var ll [16]byte
			copy(ll[:], nhBytes[16:32])
			return netip.AddrFrom16(ll).Unmap().String()
		}
	}
	return ""
}

// parseMPReachNLRI decodes MP_REACH_NLRI for unicast families without ADD-PATH.
func parseMPReachNLRI(value []byte) (string, []string, error) {
	nh, nlris, _, err := parseMPReachNLRIWithOptions(value, nil)
	if err != nil {
		return "", nil, err
	}
	prefixes := make([]string, 0, len(nlris))
	for _, n := range nlris {
		prefixes = append(prefixes, n.Prefix)
	}
	return nh, prefixes, nil
}

func parseMPReachNLRIWithOptions(value []byte, addPath map[AFISAFI]bool) (string, []NLRI, AFISAFI, error) {
	if len(value) < 5 {
		return "", nil, AFISAFI{}, errors.New("truncated MP_REACH_NLRI")
	}
	afi := binary.BigEndian.Uint16(value[0:2])
	safi := value[2]
	fam := AFISAFI{AFI: afi, SAFI: safi}
	nextHopLen := int(value[3])
	if len(value) < 4+nextHopLen+1 {
		return "", nil, fam, errors.New("truncated MP_REACH_NLRI next hop")
	}
	if safi != SAFIUnicast || (afi != AFIIPv4 && afi != AFIIPv6) {
		// Non-unicast address families (VPNv4, EVPN, FlowSpec, etc.) are safely ignored.
		return "", nil, fam, nil
	}

	nextHopIP := decodeMPNextHop(afi, safi, value[4:4+nextHopLen])
	nlriOffset := 4 + nextHopLen + 1 // +1 reserved byte
	hasAddPath := addPath != nil && addPath[fam]
	nlris, err := parseNLRIs(value[nlriOffset:], afi == AFIIPv6, hasAddPath, fam)
	if err != nil {
		return "", nil, fam, err
	}
	for i := range nlris {
		nlris[i].NextHop = nextHopIP
	}
	return nextHopIP, nlris, fam, nil
}

// parseMPUnreachNLRI decodes MP_UNREACH_NLRI for unicast families without ADD-PATH.
func parseMPUnreachNLRI(value []byte) ([]string, error) {
	nlris, _, _, err := parseMPUnreachNLRIWithOptions(value, nil)
	if err != nil {
		return nil, err
	}
	prefixes := make([]string, 0, len(nlris))
	for _, n := range nlris {
		prefixes = append(prefixes, n.Prefix)
	}
	return prefixes, nil
}

func parseMPUnreachNLRIWithOptions(value []byte, addPath map[AFISAFI]bool) ([]NLRI, AFISAFI, bool, error) {
	if len(value) < 3 {
		return nil, AFISAFI{}, false, errors.New("truncated MP_UNREACH_NLRI")
	}
	afi := binary.BigEndian.Uint16(value[0:2])
	safi := value[2]
	fam := AFISAFI{AFI: afi, SAFI: safi}
	if len(value) == 3 {
		// RFC 4724 End-of-RIB marker for (AFI, SAFI).
		return nil, fam, true, nil
	}
	if safi != SAFIUnicast || (afi != AFIIPv4 && afi != AFIIPv6) {
		return nil, fam, false, nil
	}
	hasAddPath := addPath != nil && addPath[fam]
	nlris, err := parseNLRIs(value[3:], afi == AFIIPv6, hasAddPath, fam)
	if err != nil {
		return nil, fam, false, err
	}
	return nlris, fam, false, nil
}
