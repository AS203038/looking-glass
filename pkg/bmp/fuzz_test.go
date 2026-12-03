package bmp

import "testing"

func FuzzParseBMPFrame(f *testing.F) {
	f.Add([]byte{3, 0, 0, 0, 6, 4})
	f.Add(wrapBMPFrame(BMPMsgTypeInitiation, makeBMPInfoTLV(BMPInfoTLVSysName, []byte("rt1"))))
	f.Add(wrapBMPFrame(BMPMsgTypeTermination, makeBMPInfoTLV(BMPTermTLVReason, []byte{0, 0})))
	f.Add(wrapBMPFrame(BMPMsgTypePeerDown, append(makeTestPerPeerHeader(0, 0, []byte{192, 0, 2, 1}, 65001, [4]byte{1, 1, 1, 1}), BMPPeerDownRemoteNoData)))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < bmpCommonHeaderLen {
			return
		}
		_, length, msgType, err := ParseBMPCommonHeader(data)
		if err != nil || length < bmpCommonHeaderLen || int(length) > len(data) {
			return
		}
		payload := data[bmpCommonHeaderLen:length]
		switch msgType {
		case BMPMsgTypeInitiation:
			_, _ = ParseInitiationMessage(payload)
		case BMPMsgTypeTermination:
			_, _ = ParseTerminationMessage(payload)
		case BMPMsgTypeStatsReport:
			if len(payload) >= bmpPerPeerHeaderLen {
				_, _ = ParsePerPeerHeader(payload[:bmpPerPeerHeaderLen])
				_, _ = ParseStatsReport(payload[bmpPerPeerHeaderLen:])
			}
		case BMPMsgTypePeerDown:
			if len(payload) >= bmpPerPeerHeaderLen {
				_, _ = ParsePerPeerHeader(payload[:bmpPerPeerHeaderLen])
				_, _ = ParsePeerDownMessage(payload[bmpPerPeerHeaderLen:])
			}
		case BMPMsgTypePeerUp:
			if len(payload) >= bmpPerPeerHeaderLen {
				p, perr := ParsePerPeerHeader(payload[:bmpPerPeerHeaderLen])
				if perr == nil {
					_, _ = ParsePeerUpMessage(p, payload[bmpPerPeerHeaderLen:])
				}
			}
		case BMPMsgTypeRouteMonitoring:
			if len(payload) >= bmpPerPeerHeaderLen {
				p, perr := ParsePerPeerHeader(payload[:bmpPerPeerHeaderLen])
				if perr == nil {
					bgpMsg, _, berr := ParseBGPMessage(payload[bmpPerPeerHeaderLen:])
					if berr == nil && bgpMsg.Type == BGPMsgUpdate {
						_, _ = ParseBGPUpdateWithOptions(bgpMsg.Body, BGPUpdateOptions{TwoByteASN: p.Is2ByteASN()})
					}
				}
			}
		}
	})
}

func FuzzParseBGPUpdate(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte{0, 0, 0, 0, 24, 192, 0, 2})
	f.Add([]byte{0, 4, 24, 198, 51, 100, 0, 6, 0x40, 2, 6, 2, 1, 0, 0, 0, 100})

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseBGPUpdate(data)
		_, _ = ParseBGPUpdateWithOptions(data, BGPUpdateOptions{
			TwoByteASN: true,
			AddPath: map[AFISAFI]bool{
				{AFIIPv4, SAFIUnicast}: true,
				{AFIIPv6, SAFIUnicast}: true,
			},
		})
	})
}

func FuzzParseBGPOpen(f *testing.F) {
	f.Add([]byte{4, 0xfd, 0xe9, 0, 90, 192, 0, 2, 1, 0})
	f.Add([]byte{4, 0x5b, 0xa0, 0, 90, 192, 0, 2, 1, 8, 2, 6, 65, 4, 0, 3, 0x19, 0x1e})

	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseBGPOpen(data)
	})
}
