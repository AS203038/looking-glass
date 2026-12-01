package bmp

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
)

const (
	// BMPVersion is the supported BMP protocol version (RFC 7854).
	BMPVersion uint8 = 3

	// bmpCommonHeaderLen is the length of the Common Header (RFC 7854).
	bmpCommonHeaderLen = 6

	// bmpPerPeerHeaderLen is the length of the Per-Peer Header (RFC 7854).
	bmpPerPeerHeaderLen = 42
)

// BMP message types (RFC 7854 / RFC 7854 §4).
const (
	BMPMsgTypeRouteMonitoring uint8 = 0
	BMPMsgTypeStatsReport     uint8 = 1
	BMPMsgTypePeerDown        uint8 = 2
	BMPMsgTypePeerUp          uint8 = 3
	BMPMsgTypeInitiation      uint8 = 4
	BMPMsgTypeTermination     uint8 = 5
	BMPMsgTypeRouteMirroring  uint8 = 6
)

// BMP Peer Types (RFC 7854 / RFC 9069).
const (
	BMPPeerTypeGlobal uint8 = 0
	BMPPeerTypeRD     uint8 = 1
	BMPPeerTypeLocal  uint8 = 2
	BMPPeerTypeLocRIB uint8 = 3
)

// BMP Per-Peer Header Flags (RFC 7854 / RFC 8671 / RFC 9069).
const (
	BMPFlagIPv6           uint8 = 0x80
	BMPFlagPostPolicy     uint8 = 0x40
	BMPFlag2ByteASN       uint8 = 0x20
	BMPFlagAdjRIBOut      uint8 = 0x10
	BMPFlagLocRIBFiltered uint8 = 0x80
)

// BMP Information TLV types (RFC 7854 §4.4 / RFC 9069).
const (
	BMPInfoTLVString       uint16 = 0
	BMPInfoTLVSysDescr     uint16 = 1
	BMPInfoTLVSysName      uint16 = 2
	BMPInfoTLVVRFTableName uint16 = 3
)

// BMP Termination TLV types and reason codes (RFC 7854 §4.5).
const (
	BMPTermTLVString uint16 = 0
	BMPTermTLVReason uint16 = 1

	BMPTermReasonAdminClose     uint16 = 0
	BMPTermReasonUnspecified    uint16 = 1
	BMPTermReasonOutOfResources uint16 = 2
	BMPTermReasonRedundantConn  uint16 = 3
	BMPTermReasonPermClosed     uint16 = 4
)

// BMP Peer Down reason codes (RFC 7854 §4.9 / RFC 9069).
const (
	BMPPeerDownLocalNotification  uint8 = 1
	BMPPeerDownLocalFSM           uint8 = 2
	BMPPeerDownRemoteNotification uint8 = 3
	BMPPeerDownRemoteNoData       uint8 = 4
	BMPPeerDownDeconfigured       uint8 = 5
	BMPPeerDownLocalTLV           uint8 = 6
)

// BMP Stats Report stat types (RFC 7854 §4.8 / RFC 8671 / RFC 9069).
const (
	BMPStatRejectedPrefixes       uint16 = 0
	BMPStatDupPrefixAdv           uint16 = 1
	BMPStatDupWithdraws           uint16 = 2
	BMPStatInvalidClusterList     uint16 = 3
	BMPStatInvalidASPathLoop      uint16 = 4
	BMPStatInvalidOriginatorID    uint16 = 5
	BMPStatInvalidASConfedLoop    uint16 = 6
	BMPStatAdjRIBInRoutes         uint16 = 7
	BMPStatLocRIBRoutes           uint16 = 8
	BMPStatAdjRIBInAFIRoutes      uint16 = 9
	BMPStatLocRIBAFIRoutes        uint16 = 10
	BMPStatUpdatesTreatWithdraw   uint16 = 11
	BMPStatPrefixesTreatWithdraw  uint16 = 12
	BMPStatDupUpdates             uint16 = 13
	BMPStatAdjRIBOutPreRoutes     uint16 = 14
	BMPStatAdjRIBOutPostRoutes    uint16 = 15
	BMPStatAdjRIBOutPreAFIRoutes  uint16 = 16
	BMPStatAdjRIBOutPostAFIRoutes uint16 = 17
)

// BMPMessage represents a parsed BMP message.
type BMPMessage struct {
	Version uint8
	Length  uint32
	Type    uint8
	Peer    *PerPeerHeader
	Payload []byte
}

// PerPeerHeader represents the metadata about a BGP peer (or Loc-RIB instance).
type PerPeerHeader struct {
	PeerType          uint8
	Flags             uint8
	PeerDistinguisher [8]byte
	PeerAddress       string
	PeerAS            uint32
	PeerBGPID         string
	TimestampSec      uint32
	TimestampMicro    uint32
}

// IsLocRIB reports whether this Per-Peer Header describes a Loc-RIB instance (RFC 9069).
func (h *PerPeerHeader) IsLocRIB() bool {
	return h != nil && h.PeerType == BMPPeerTypeLocRIB
}

// IsIPv6 reports whether the BGP peer is IPv6 (always false for Loc-RIB where bit 0x80 is F).
func (h *PerPeerHeader) IsIPv6() bool {
	return h != nil && !h.IsLocRIB() && (h.Flags&BMPFlagIPv6) != 0
}

// IsPostPolicy reports whether the message reflects post-policy routes (L flag).
func (h *PerPeerHeader) IsPostPolicy() bool {
	return h != nil && !h.IsLocRIB() && (h.Flags&BMPFlagPostPolicy) != 0
}

// Is2ByteASN reports whether the BGP UPDATE uses 2-byte ASNs in AS_PATH (A flag).
func (h *PerPeerHeader) Is2ByteASN() bool {
	return h != nil && !h.IsLocRIB() && (h.Flags&BMPFlag2ByteASN) != 0
}

// IsAdjRIBOut reports whether the message describes Adj-RIB-Out (O flag, RFC 8671).
func (h *PerPeerHeader) IsAdjRIBOut() bool {
	return h != nil && !h.IsLocRIB() && (h.Flags&BMPFlagAdjRIBOut) != 0
}

// IsFiltered reports whether a Loc-RIB feed is filtered (F flag, RFC 9069).
func (h *PerPeerHeader) IsFiltered() bool {
	return h != nil && h.IsLocRIB() && (h.Flags&BMPFlagLocRIBFiltered) != 0
}

// RDString formats PeerDistinguisher in RFC 4364 notation, or returns "" when all zero.
func (h *PerPeerHeader) RDString() string {
	if h == nil {
		return ""
	}
	var zero [8]byte
	if h.PeerDistinguisher == zero {
		return ""
	}
	rd := h.PeerDistinguisher
	rdType := binary.BigEndian.Uint16(rd[0:2])
	switch rdType {
	case 0:
		asn := binary.BigEndian.Uint16(rd[2:4])
		val := binary.BigEndian.Uint32(rd[4:8])
		return fmt.Sprintf("%d:%d", asn, val)
	case 1:
		var ip [4]byte
		copy(ip[:], rd[2:6])
		val := binary.BigEndian.Uint16(rd[6:8])
		return fmt.Sprintf("%s:%d", netip.AddrFrom4(ip).String(), val)
	case 2:
		asn := binary.BigEndian.Uint32(rd[2:6])
		val := binary.BigEndian.Uint16(rd[6:8])
		return fmt.Sprintf("%d:%d", asn, val)
	default:
		return hex.EncodeToString(rd[:])
	}
}

// PeerKey returns the canonical storage key for this peer (incorporating non-zero RD or Loc-RIB).
func (h *PerPeerHeader) PeerKey() string {
	if h == nil {
		return ""
	}
	rd := h.RDString()
	if h.IsLocRIB() {
		if rd != "" {
			return "locrib@" + rd
		}
		return "locrib"
	}
	if rd != "" {
		return h.PeerAddress + "@" + rd
	}
	return h.PeerAddress
}

// Timestamp returns the Per-Peer Header timestamp as a Go time.Time.
func (h *PerPeerHeader) Timestamp() time.Time {
	if h == nil || (h.TimestampSec == 0 && h.TimestampMicro == 0) {
		return time.Time{}
	}
	return time.Unix(int64(h.TimestampSec), int64(h.TimestampMicro)*1000)
}

// ParseBMPCommonHeader parses the first 6 bytes of a BMP message.
func ParseBMPCommonHeader(data []byte) (uint8, uint32, uint8, error) {
	if len(data) < bmpCommonHeaderLen {
		return 0, 0, 0, errors.New("truncated BMP common header")
	}
	version := data[0]
	length := binary.BigEndian.Uint32(data[1:5])
	msgType := data[5]
	return version, length, msgType, nil
}

// ParsePerPeerHeader parses the 42-byte Per-Peer Header.
func ParsePerPeerHeader(data []byte) (*PerPeerHeader, error) {
	if len(data) < bmpPerPeerHeaderLen {
		return nil, errors.New("truncated Per-Peer Header")
	}
	h := &PerPeerHeader{}
	h.PeerType = data[0]
	h.Flags = data[1]
	copy(h.PeerDistinguisher[:], data[2:10])

	if h.IsIPv6() {
		var addr [16]byte
		copy(addr[:], data[10:26])
		h.PeerAddress = netip.AddrFrom16(addr).Unmap().String()
	} else {
		var addr [4]byte
		copy(addr[:], data[22:26])
		h.PeerAddress = netip.AddrFrom4(addr).String()
	}

	h.PeerAS = binary.BigEndian.Uint32(data[26:30])
	var bgpID [4]byte
	copy(bgpID[:], data[30:34])
	h.PeerBGPID = netip.AddrFrom4(bgpID).String()
	h.TimestampSec = binary.BigEndian.Uint32(data[34:38])
	h.TimestampMicro = binary.BigEndian.Uint32(data[38:42])

	return h, nil
}

// InformationTLV represents a BMP Type/Length/Value entry (2-byte type, 2-byte length).
type InformationTLV struct {
	Type  uint16
	Value []byte
}

// ParseInformationTLVs decodes a sequence of BMP Information TLVs.
func ParseInformationTLVs(data []byte) ([]InformationTLV, error) {
	var tlvs []InformationTLV
	offset := 0
	for offset < len(data) {
		if len(data)-offset < 4 {
			return nil, errors.New("truncated BMP Information TLV header")
		}
		t := binary.BigEndian.Uint16(data[offset : offset+2])
		l := int(binary.BigEndian.Uint16(data[offset+2 : offset+4]))
		offset += 4
		if len(data)-offset < l {
			return nil, errors.New("truncated BMP Information TLV value")
		}
		tlvs = append(tlvs, InformationTLV{
			Type:  t,
			Value: data[offset : offset+l],
		})
		offset += l
	}
	return tlvs, nil
}

// InitiationMessage represents a decoded BMP Initiation message (type 4).
type InitiationMessage struct {
	SysName       string
	SysDescr      string
	Strings       []string
	VRFTableNames []string
	TLVs          []InformationTLV
}

// ParseInitiationMessage decodes a BMP Initiation payload.
func ParseInitiationMessage(payload []byte) (*InitiationMessage, error) {
	tlvs, err := ParseInformationTLVs(payload)
	if err != nil {
		return nil, err
	}
	msg := &InitiationMessage{TLVs: tlvs}
	for _, tlv := range tlvs {
		s := strings.TrimSpace(string(tlv.Value))
		switch tlv.Type {
		case BMPInfoTLVString:
			if s != "" {
				msg.Strings = append(msg.Strings, s)
			}
		case BMPInfoTLVSysDescr:
			if msg.SysDescr == "" {
				msg.SysDescr = s
			}
		case BMPInfoTLVSysName:
			if msg.SysName == "" {
				msg.SysName = s
			}
		case BMPInfoTLVVRFTableName:
			if s != "" {
				msg.VRFTableNames = append(msg.VRFTableNames, s)
			}
		}
	}
	return msg, nil
}

// TerminationMessage represents a decoded BMP Termination message (type 5).
type TerminationMessage struct {
	Reason     uint16
	HasReason  bool
	ReasonText string
	Strings    []string
	TLVs       []InformationTLV
}

// ParseTerminationMessage decodes a BMP Termination payload.
func ParseTerminationMessage(payload []byte) (*TerminationMessage, error) {
	tlvs, err := ParseInformationTLVs(payload)
	if err != nil {
		return nil, err
	}
	msg := &TerminationMessage{TLVs: tlvs}
	for _, tlv := range tlvs {
		switch tlv.Type {
		case BMPTermTLVString:
			if s := strings.TrimSpace(string(tlv.Value)); s != "" {
				msg.Strings = append(msg.Strings, s)
			}
		case BMPTermTLVReason:
			if len(tlv.Value) >= 2 {
				msg.Reason = binary.BigEndian.Uint16(tlv.Value[0:2])
				msg.HasReason = true
				msg.ReasonText = terminationReasonString(msg.Reason)
			}
		}
	}
	return msg, nil
}

func terminationReasonString(reason uint16) string {
	switch reason {
	case BMPTermReasonAdminClose:
		return "administratively closed"
	case BMPTermReasonUnspecified:
		return "unspecified"
	case BMPTermReasonOutOfResources:
		return "out of resources"
	case BMPTermReasonRedundantConn:
		return "redundant connection"
	case BMPTermReasonPermClosed:
		return "permanently administratively closed"
	default:
		return fmt.Sprintf("unknown (%d)", reason)
	}
}

// PeerUpMessage represents a decoded BMP Peer Up Notification body (type 3, after Per-Peer Header).
type PeerUpMessage struct {
	LocalAddress string
	LocalPort    uint16
	RemotePort   uint16
	SentOpen     *BGPOpen
	ReceivedOpen *BGPOpen
	Information  []InformationTLV
	Description  string
}

// NegotiatedFamilies returns the address families enabled in the BGP session.
func (p *PeerUpMessage) NegotiatedFamilies() []AFISAFI {
	if p == nil {
		return nil
	}
	if p.SentOpen == nil || p.ReceivedOpen == nil {
		return nil
	}
	sent := p.SentOpen.Multiproc
	recv := p.ReceivedOpen.Multiproc
	if len(sent) == 0 && len(recv) == 0 {
		return []AFISAFI{{AFI: AFIIPv4, SAFI: SAFIUnicast}}
	}
	recvSet := make(map[AFISAFI]bool, len(recv))
	for _, f := range recv {
		recvSet[f] = true
	}
	out := make([]AFISAFI, 0, len(sent))
	seen := make(map[AFISAFI]bool, len(sent))
	for _, f := range sent {
		if recvSet[f] && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

// AddPathIn returns the AFI/SAFIs for which ADD-PATH is active on Adj-RIB-In (peer sends, router receives).
func (p *PeerUpMessage) AddPathIn() map[AFISAFI]bool {
	if p == nil || p.SentOpen == nil || p.ReceivedOpen == nil {
		return nil
	}
	res := make(map[AFISAFI]bool)
	for fam, sentSR := range p.SentOpen.AddPath {
		if recvSR, ok := p.ReceivedOpen.AddPath[fam]; ok {
			if (sentSR&0x01) != 0 && (recvSR&0x02) != 0 {
				res[fam] = true
			}
		}
	}
	if len(res) == 0 {
		return nil
	}
	return res
}

// AddPathOut returns the AFI/SAFIs for which ADD-PATH is active on Adj-RIB-Out (router sends, peer receives).
func (p *PeerUpMessage) AddPathOut() map[AFISAFI]bool {
	if p == nil || p.SentOpen == nil || p.ReceivedOpen == nil {
		return nil
	}
	res := make(map[AFISAFI]bool)
	for fam, sentSR := range p.SentOpen.AddPath {
		if recvSR, ok := p.ReceivedOpen.AddPath[fam]; ok {
			if (sentSR&0x02) != 0 && (recvSR&0x01) != 0 {
				res[fam] = true
			}
		}
	}
	if len(res) == 0 {
		return nil
	}
	return res
}

// ParsePeerUpMessage decodes a BMP Peer Up body (after the 42-byte Per-Peer Header).
func ParsePeerUpMessage(peer *PerPeerHeader, body []byte) (*PeerUpMessage, error) {
	if len(body) < 20 {
		return nil, errors.New("truncated BMP Peer Up message")
	}
	msg := &PeerUpMessage{
		LocalPort:  binary.BigEndian.Uint16(body[16:18]),
		RemotePort: binary.BigEndian.Uint16(body[18:20]),
	}
	if peer != nil && peer.IsIPv6() {
		var addr [16]byte
		copy(addr[:], body[0:16])
		msg.LocalAddress = netip.AddrFrom16(addr).Unmap().String()
	} else {
		var addr [4]byte
		copy(addr[:], body[12:16])
		msg.LocalAddress = netip.AddrFrom4(addr).String()
	}

	offset := 20
	sentMsg, n, err := ParseBGPMessage(body[offset:])
	if err != nil {
		return nil, fmt.Errorf("sent BGP OPEN: %w", err)
	}
	if sentMsg.Type != BGPMsgOpen {
		return nil, fmt.Errorf("expected sent BGP OPEN (type 1), got %d", sentMsg.Type)
	}
	msg.SentOpen, err = ParseBGPOpen(sentMsg.Body)
	if err != nil {
		return nil, fmt.Errorf("sent BGP OPEN body: %w", err)
	}
	offset += n

	recvMsg, n, err := ParseBGPMessage(body[offset:])
	if err != nil {
		return nil, fmt.Errorf("received BGP OPEN: %w", err)
	}
	if recvMsg.Type != BGPMsgOpen {
		return nil, fmt.Errorf("expected received BGP OPEN (type 1), got %d", recvMsg.Type)
	}
	msg.ReceivedOpen, err = ParseBGPOpen(recvMsg.Body)
	if err != nil {
		return nil, fmt.Errorf("received BGP OPEN body: %w", err)
	}
	offset += n

	if offset < len(body) {
		tlvs, err := ParseInformationTLVs(body[offset:])
		if err != nil {
			return nil, fmt.Errorf("peer up information TLVs: %w", err)
		}
		msg.Information = tlvs
		for _, tlv := range tlvs {
			if tlv.Type == BMPInfoTLVString || tlv.Type == BMPInfoTLVSysName || tlv.Type == BMPInfoTLVVRFTableName {
				if s := strings.TrimSpace(string(tlv.Value)); s != "" && msg.Description == "" {
					msg.Description = s
				}
			}
		}
	}

	return msg, nil
}

// PeerDownMessage represents a decoded BMP Peer Down Notification body (type 2).
type PeerDownMessage struct {
	Reason       uint8
	ReasonText   string
	Notification *BGPNotification
	FSMEvent     uint16
	HasFSMEvent  bool
	TLVs         []InformationTLV
}

// ParsePeerDownMessage decodes a BMP Peer Down body (after the 42-byte Per-Peer Header).
func ParsePeerDownMessage(body []byte) (*PeerDownMessage, error) {
	if len(body) < 1 {
		return nil, errors.New("truncated BMP Peer Down message")
	}
	msg := &PeerDownMessage{
		Reason: body[0],
	}
	rest := body[1:]
	switch msg.Reason {
	case BMPPeerDownLocalNotification, BMPPeerDownRemoteNotification:
		side := "local"
		if msg.Reason == BMPPeerDownRemoteNotification {
			side = "remote"
		}
		if len(rest) > 0 {
			bgpMsg, _, err := ParseBGPMessage(rest)
			if err == nil && bgpMsg.Type == BGPMsgNotification {
				notif, nerr := ParseBGPNotification(bgpMsg.Body)
				if nerr == nil {
					msg.Notification = notif
					msg.ReasonText = side + " notification: " + notif.String()
					return msg, nil
				}
			}
		}
		msg.ReasonText = side + " notification"
	case BMPPeerDownLocalFSM:
		if len(rest) >= 2 {
			msg.FSMEvent = binary.BigEndian.Uint16(rest[0:2])
			msg.HasFSMEvent = true
			msg.ReasonText = fmt.Sprintf("local FSM event %d", msg.FSMEvent)
		} else {
			msg.ReasonText = "local FSM event"
		}
	case BMPPeerDownRemoteNoData:
		msg.ReasonText = "remote closed without notification"
	case BMPPeerDownDeconfigured:
		msg.ReasonText = "peer de-configured"
	case BMPPeerDownLocalTLV:
		if len(rest) > 0 {
			if tlvs, err := ParseInformationTLVs(rest); err == nil {
				msg.TLVs = tlvs
				var parts []string
				for _, tlv := range tlvs {
					if s := strings.TrimSpace(string(tlv.Value)); s != "" {
						parts = append(parts, s)
					}
				}
				if len(parts) > 0 {
					msg.ReasonText = strings.Join(parts, "; ")
					return msg, nil
				}
			}
		}
		msg.ReasonText = "local TLV notification"
	default:
		msg.ReasonText = fmt.Sprintf("reason %d", msg.Reason)
	}
	return msg, nil
}

// StatCounter represents one parsed stat entry from a BMP Stats Report.
type StatCounter struct {
	Type    uint16
	AFI     uint16
	SAFI    uint8
	HasAFI  bool
	Counter uint64
}

// StatsReport represents a decoded BMP Stats Report body (type 1, after Per-Peer Header).
type StatsReport struct {
	Count               uint32
	Stats               []StatCounter
	HasRejected         bool
	RejectedPrefixes    uint64
	HasAdjRIBIn         bool
	AdjRIBInRoutes      uint64
	HasLocRIB           bool
	LocRIBRoutes        uint64
	HasAdjRIBOutPre     bool
	AdjRIBOutPreRoutes  uint64
	HasAdjRIBOutPost    bool
	AdjRIBOutPostRoutes uint64
}

// ParseStatsReport decodes a BMP Stats Report body (after the 42-byte Per-Peer Header).
func ParseStatsReport(body []byte) (*StatsReport, error) {
	if len(body) < 4 {
		return nil, errors.New("truncated BMP Stats Report")
	}
	count := binary.BigEndian.Uint32(body[0:4])
	report := &StatsReport{Count: count}
	offset := 4
	for i := uint32(0); i < count && offset < len(body); i++ {
		if len(body)-offset < 4 {
			return nil, errors.New("truncated BMP stat TLV header")
		}
		sType := binary.BigEndian.Uint16(body[offset : offset+2])
		sLen := int(binary.BigEndian.Uint16(body[offset+2 : offset+4]))
		offset += 4
		if len(body)-offset < sLen {
			return nil, errors.New("truncated BMP stat TLV value")
		}
		val := body[offset : offset+sLen]
		offset += sLen

		var entry StatCounter
		entry.Type = sType
		switch sType {
		case BMPStatRejectedPrefixes, BMPStatDupPrefixAdv, BMPStatDupWithdraws,
			BMPStatInvalidClusterList, BMPStatInvalidASPathLoop, BMPStatInvalidOriginatorID,
			BMPStatInvalidASConfedLoop, BMPStatUpdatesTreatWithdraw, BMPStatPrefixesTreatWithdraw,
			BMPStatDupUpdates:
			if len(val) == 4 {
				entry.Counter = uint64(binary.BigEndian.Uint32(val))
			} else if len(val) == 8 {
				entry.Counter = binary.BigEndian.Uint64(val)
			}
		case BMPStatAdjRIBInRoutes, BMPStatLocRIBRoutes, BMPStatAdjRIBOutPreRoutes, BMPStatAdjRIBOutPostRoutes:
			if len(val) == 8 {
				entry.Counter = binary.BigEndian.Uint64(val)
			} else if len(val) == 4 {
				entry.Counter = uint64(binary.BigEndian.Uint32(val))
			}
		case BMPStatAdjRIBInAFIRoutes, BMPStatLocRIBAFIRoutes, BMPStatAdjRIBOutPreAFIRoutes, BMPStatAdjRIBOutPostAFIRoutes:
			if len(val) == 11 {
				entry.HasAFI = true
				entry.AFI = binary.BigEndian.Uint16(val[0:2])
				entry.SAFI = val[2]
				entry.Counter = binary.BigEndian.Uint64(val[3:11])
			}
		}
		report.Stats = append(report.Stats, entry)

		switch sType {
		case BMPStatRejectedPrefixes:
			report.HasRejected = true
			report.RejectedPrefixes = entry.Counter
		case BMPStatAdjRIBInRoutes:
			report.HasAdjRIBIn = true
			report.AdjRIBInRoutes = entry.Counter
		case BMPStatLocRIBRoutes:
			report.HasLocRIB = true
			report.LocRIBRoutes = entry.Counter
		case BMPStatAdjRIBOutPreRoutes:
			report.HasAdjRIBOutPre = true
			report.AdjRIBOutPreRoutes = entry.Counter
		case BMPStatAdjRIBOutPostRoutes:
			report.HasAdjRIBOutPost = true
			report.AdjRIBOutPostRoutes = entry.Counter
		}
	}
	return report, nil
}
