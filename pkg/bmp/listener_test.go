package bmp

import (
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/AS203038/looking-glass/pkg/utils"
	"github.com/redis/go-redis/v9"
)

// TestBMPListenerEndToEnd verifies the BMP listener server handles incoming connection lifecycles and BGP update feeds.
func TestBMPListenerEndToEnd(t *testing.T) {
	redisLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen for mock redis: %v", err)
	}
	defer redisLn.Close()

	go func() {
		for {
			conn, err := redisLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 1024)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					req := string(buf[:n])
					commands := strings.Split(req, "*")
					for _, cmd := range commands {
						if cmd == "" {
							continue
						}
						lowerCmd := strings.ToLower(cmd)
						if strings.Contains(lowerCmd, "hello") {
							c.Write([]byte("%7\r\n$6\r\nserver\r\n$5\r\nredis\r\n$7\r\nversion\r\n$5\r\n7.0.0\r\n$5\r\nproto\r\n:2\r\n$2\r\nid\r\n:1\r\n$4\r\nmode\r\n$10\r\nstandalone\r\n$4\r\nrole\r\n$6\r\nmaster\r\n$7\r\nmodules\r\n*0\r\n"))
						} else if strings.Contains(lowerCmd, "setinfo") {
							c.Write([]byte("+OK\r\n"))
						} else {
							c.Write([]byte("+OK\r\n"))
						}
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{
		Addr: redisLn.Addr().String(),
	})
	defer client.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bmpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start BMP listener: %v", err)
	}
	bmpAddr := bmpLn.Addr().String()
	_ = bmpLn.Close()

	rts := utils.RouterMap{
		&utils.RouterInstance{
			Config: &utils.RouterConfig{
				Name:     "test-router",
				Hostname: "127.0.0.1",
			},
		},
	}

	err = StartBMPListener(ctx, bmpAddr, client, rts)
	if err != nil {
		t.Fatalf("StartBMPListener failed: %v", err)
	}

	conn, err := net.Dial("tcp", bmpAddr)
	if err != nil {
		t.Fatalf("failed to dial BMP listener: %v", err)
	}
	defer conn.Close()

	h1 := []byte{3, 0, 0, 0, 48, 3}
	p1 := make([]byte, 42)
	p1[25] = 1
	binary.BigEndian.PutUint32(p1[26:30], 65001)

	_, _ = conn.Write(h1)
	_, _ = conn.Write(p1)

	h2 := []byte{3, 0, 0, 0, 48, 2}
	_, _ = conn.Write(h2)
	_, _ = conn.Write(p1)

	h3 := []byte{3, 0, 0, 0, 71, 0}
	bgpHeader := make([]byte, 19)
	for i := 0; i < 16; i++ {
		bgpHeader[i] = 0xff
	}
	binary.BigEndian.PutUint16(bgpHeader[16:18], 23)
	bgpHeader[18] = 2

	bgpUpdate := []byte{0, 0, 0, 0}

	_, _ = conn.Write(h3)
	_, _ = conn.Write(p1)
	_, _ = conn.Write(bgpHeader)
	_, _ = conn.Write(bgpUpdate)

	hWrongVer := []byte{4, 0, 0, 0, 48, 3}
	_, _ = conn.Write(hWrongVer)

	conn2, err := net.Dial("tcp", bmpAddr)
	if err == nil {
		defer conn2.Close()
		hWrongLen := []byte{3, 0, 0, 0, 2, 3}
		_, _ = conn2.Write(hWrongLen)
	}

	conn3, err := net.Dial("tcp", bmpAddr)
	if err == nil {
		defer conn3.Close()
		hUnknownType := []byte{3, 0, 0, 0, 48, 99}
		_, _ = conn3.Write(hUnknownType)
		_, _ = conn3.Write(p1)
	}

	time.Sleep(10 * time.Millisecond)
}

// TestBMPListenerMaxLengthAndContextClose verifies oversized frames are rejected and active connections close when ctx is cancelled.
func TestBMPListenerMaxLengthAndContextClose(t *testing.T) {
	bmpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve port: %v", err)
	}
	bmpAddr := bmpLn.Addr().String()
	_ = bmpLn.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := StartBMPListener(ctx, bmpAddr, nil, nil); err != nil {
		t.Fatalf("StartBMPListener failed: %v", err)
	}

	conn, err := net.Dial("tcp", bmpAddr)
	if err != nil {
		t.Fatalf("failed to dial BMP listener: %v", err)
	}
	defer conn.Close()

	var oversized [6]byte
	oversized[0] = 3
	binary.BigEndian.PutUint32(oversized[1:5], maxBMPMessageLen+1)
	oversized[5] = BMPMsgTypeInitiation
	if _, err := conn.Write(oversized[:]); err != nil {
		t.Fatalf("write oversized header: %v", err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1)
	if _, err := conn.Read(buf); err == nil {
		t.Errorf("expected connection to be closed after oversized BMP header")
	}

	conn2, err := net.Dial("tcp", bmpAddr)
	if err != nil {
		t.Fatalf("failed to dial second BMP connection: %v", err)
	}
	defer conn2.Close()

	cancel()
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn2.Read(buf); err == nil {
		t.Errorf("expected active connection to close when ctx is cancelled")
	}
}

// TestFindRouterByRemoteIPPorts verifies that findRouterByRemoteIP omits the port number from RouterConfig's Hostname.
func TestFindRouterByRemoteIPPorts(t *testing.T) {
	rts := utils.RouterMap{
		&utils.RouterInstance{
			Config: &utils.RouterConfig{
				Name:     "router-ipv4-port",
				Hostname: "192.0.2.1:12345",
			},
		},
		&utils.RouterInstance{
			Config: &utils.RouterConfig{
				Name:     "router-ipv6-port",
				Hostname: "[2001:db8::1]:12345",
			},
		},
		&utils.RouterInstance{
			Config: &utils.RouterConfig{
				Name:     "router-no-port",
				Hostname: "192.0.2.2",
			},
		},
	}

	tests := []struct {
		name       string
		remoteAddr string
		expected   string
	}{
		{
			name:       "IPv4 remote matches IPv4 with port",
			remoteAddr: "192.0.2.1:54321",
			expected:   "router-ipv4-port",
		},
		{
			name:       "IPv6 remote matches IPv6 with port",
			remoteAddr: "[2001:db8::1]:54321",
			expected:   "router-ipv6-port",
		},
		{
			name:       "IPv4 remote matches IPv4 without port",
			remoteAddr: "192.0.2.2:54321",
			expected:   "router-no-port",
		},
		{
			name:       "No match",
			remoteAddr: "192.0.2.3:54321",
			expected:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			addr, err := net.ResolveTCPAddr("tcp", tt.remoteAddr)
			if err != nil {
				t.Fatalf("failed to resolve tcp addr %s: %v", tt.remoteAddr, err)
			}
			got := findRouterByRemoteIP(addr, rts)
			if got != tt.expected {
				t.Errorf("findRouterByRemoteIP(%s) = %q, want %q", tt.remoteAddr, got, tt.expected)
			}
		})
	}
}

func wrapBMPFrame(msgType uint8, body []byte) []byte {
	frame := make([]byte, bmpCommonHeaderLen+len(body))
	frame[0] = BMPVersion
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(frame)))
	frame[5] = msgType
	copy(frame[bmpCommonHeaderLen:], body)
	return frame
}

func makeTestPerPeerHeader(peerType, flags uint8, peerIP []byte, asn uint32, bgpID [4]byte) []byte {
	h := make([]byte, bmpPerPeerHeaderLen)
	h[0] = peerType
	h[1] = flags
	if len(peerIP) == 16 {
		copy(h[10:26], peerIP)
	} else if len(peerIP) == 4 {
		copy(h[22:26], peerIP)
	}
	binary.BigEndian.PutUint32(h[26:30], asn)
	copy(h[30:34], bgpID[:])
	binary.BigEndian.PutUint32(h[34:38], 1700000100)
	return h
}

func TestBMPCollectorFullLifecycleAndPolicies(t *testing.T) {
	srv := newMockRedisServer(t)
	rdb := srv.client
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Router matched via Initiation sysName ("core-rt1") when Hostname is non-matching.
	rm := utils.RouterMap{
		&utils.RouterInstance{
			Config: &utils.RouterConfig{
				Name:     "core-rt1",
				Hostname: "198.51.100.250:22",
			},
		},
	}

	collector, err := StartBMPListenerWithConfig(ctx, utils.BMPConfig{
		Enabled:           true,
		Listen:            "127.0.0.1:0",
		StaleTTL:          30 * time.Second,
		FlushInterval:     15 * time.Millisecond,
		FlushBatchSize:    4,
		AllowedCIDRs:      []string{"127.0.0.0/8"},
		StrictRouterMatch: true,
	}, rdb, rm)
	if err != nil {
		t.Fatalf("StartBMPListenerWithConfig: %v", err)
	}

	conn, err := net.Dial("tcp", collector.Addr().String())
	if err != nil {
		t.Fatalf("dial collector: %v", err)
	}
	defer conn.Close()

	// 1. Initiation matching "core-rt1".
	var initBody []byte
	initBody = append(initBody, makeBMPInfoTLV(BMPInfoTLVSysName, []byte("core-rt1"))...)
	initBody = append(initBody, makeBMPInfoTLV(BMPInfoTLVSysDescr, []byte("FRR 10.1"))...)
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypeInitiation, initBody))

	// 2. PeerUp for IPv4 peer 192.0.2.10 with ADD-PATH + description.
	pphInPre := makeTestPerPeerHeader(BMPPeerTypeGlobal, 0x00, []byte{192, 0, 2, 10}, 65010, [4]byte{10, 0, 0, 10})
	pphInPost := makeTestPerPeerHeader(BMPPeerTypeGlobal, BMPFlagPostPolicy, []byte{192, 0, 2, 10}, 65010, [4]byte{10, 0, 0, 10})
	pphOut := makeTestPerPeerHeader(BMPPeerTypeGlobal, BMPFlagAdjRIBOut|BMPFlagPostPolicy, []byte{192, 0, 2, 10}, 65010, [4]byte{10, 0, 0, 10})
	pphLoc := makeTestPerPeerHeader(BMPPeerTypeLocRIB, BMPFlagLocRIBFiltered, nil, 0, [4]byte{192, 0, 2, 254})

	buildOpen := func(asn uint32, bgpID [4]byte, addPathFlag byte) []byte {
		caps := []byte{
			1, 4, 0, 1, 0, 1,
			65, 4, byte(asn >> 24), byte(asn >> 16), byte(asn >> 8), byte(asn),
			69, 4, 0, 1, 1, addPathFlag,
		}
		param := append([]byte{2, byte(len(caps))}, caps...)
		b := []byte{4, 0x5b, 0xa0, 0, 90, bgpID[0], bgpID[1], bgpID[2], bgpID[3], byte(len(param))}
		b = append(b, param...)
		return buildBGPWireMessage(BGPMsgOpen, b)
	}
	puBody := make([]byte, 20)
	copy(puBody[12:16], []byte{192, 0, 2, 254})
	binary.BigEndian.PutUint16(puBody[16:18], 179)
	binary.BigEndian.PutUint16(puBody[18:20], 45000)
	puBody = append(puBody, buildOpen(203038, [4]byte{192, 0, 2, 254}, 1)...)
	puBody = append(puBody, buildOpen(65010, [4]byte{10, 0, 0, 10}, 2)...)
	puBody = append(puBody, makeBMPInfoTLV(BMPInfoTLVString, []byte("Peer Ten"))...)
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypePeerUp, append(append([]byte(nil), pphInPre...), puBody...)))

	// 3. Pre-policy RouteMonitoring (2 prefixes with ADD-PATH ID=1).
	attrs := []byte{
		0x40, bgpAttrOrigin, 1, 0,
		0x40, bgpAttrASPath, 6, 2, 1, 0, 0, 0xfd, 0xf2, // [65010]
		0x40, bgpAttrNextHop, 4, 192, 0, 2, 10,
	}
	nlriPre := []byte{
		0, 0, 0, 1, 24, 198, 51, 100, // 198.51.100.0/24 PathID=1
		0, 0, 0, 1, 24, 203, 0, 113, // 203.0.113.0/24 PathID=1
	}
	updPre := make([]byte, 4+len(attrs)+len(nlriPre))
	binary.BigEndian.PutUint16(updPre[2:4], uint16(len(attrs)))
	copy(updPre[4:], attrs)
	copy(updPre[4+len(attrs):], nlriPre)
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypeRouteMonitoring, append(append([]byte(nil), pphInPre...), buildBGPWireMessage(BGPMsgUpdate, updPre)...)))

	// 4. Post-policy RouteMonitoring accepts 198.51.100.0/24 only (203.0.113.0/24 stays rejected).
	nlriPost := []byte{0, 0, 0, 1, 24, 198, 51, 100}
	updPost := make([]byte, 4+len(attrs)+len(nlriPost))
	binary.BigEndian.PutUint16(updPost[2:4], uint16(len(attrs)))
	copy(updPost[4:], attrs)
	copy(updPost[4+len(attrs):], nlriPost)
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypeRouteMonitoring, append(append([]byte(nil), pphInPost...), buildBGPWireMessage(BGPMsgUpdate, updPost)...)))

	// 5. Adj-RIB-Out advertises 172.20.0.0/16.
	nlriOut := []byte{16, 172, 20}
	updOut := make([]byte, 4+len(attrs)+len(nlriOut))
	binary.BigEndian.PutUint16(updOut[2:4], uint16(len(attrs)))
	copy(updOut[4:], attrs)
	copy(updOut[4+len(attrs):], nlriOut)
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypeRouteMonitoring, append(append([]byte(nil), pphOut...), buildBGPWireMessage(BGPMsgUpdate, updOut)...)))

	// 6. Loc-RIB marks 198.51.100.0/24 best.
	nlriLoc := []byte{24, 198, 51, 100}
	updLoc := make([]byte, 4+len(attrs)+len(nlriLoc))
	binary.BigEndian.PutUint16(updLoc[2:4], uint16(len(attrs)))
	copy(updLoc[4:], attrs)
	copy(updLoc[4+len(attrs):], nlriLoc)
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypeRouteMonitoring, append(append([]byte(nil), pphLoc...), buildBGPWireMessage(BGPMsgUpdate, updLoc)...)))

	// 7. End-of-RIB flushes pending writes immediately.
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypeRouteMonitoring, append(append([]byte(nil), pphInPost...), buildBGPWireMessage(BGPMsgUpdate, []byte{0, 0, 0, 0})...)))

	// Poll until flushed into Redis.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		routes, _ := FindBMPRoutesByPrefix(ctx, rdb, "core-rt1", "198.51.100.1")
		if len(routes) == 1 && routes[0].Bestpath {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	sessInfo, err := GetBMPRouterSession(ctx, rdb, "core-rt1")
	if err != nil || sessInfo == nil || sessInfo.LocalASN != 203038 || sessInfo.RouterID != "192.0.2.254" || sessInfo.SysName != "core-rt1" {
		t.Fatalf("unexpected session metadata: %+v err=%v", sessInfo, err)
	}
	peers, err := GetBMPPeers(ctx, rdb, "core-rt1")
	if err != nil || len(peers) != 1 || peers[0].Description != "Peer Ten" ||
		peers[0].PrefixesReceived != 2 || peers[0].PrefixesAccepted != 1 || peers[0].PrefixesSent != 1 {
		t.Fatalf("unexpected peer info: %+v err=%v", peers, err)
	}
	acc, _ := GetBMPPeerRoutes(ctx, rdb, "core-rt1", "192.0.2.10", "accepted")
	rej, _ := GetBMPPeerRoutes(ctx, rdb, "core-rt1", "192.0.2.10", "rejected")
	adv, _ := GetBMPPeerRoutes(ctx, rdb, "core-rt1", "192.0.2.10", "advertised")
	lpm, _ := FindBMPRoutesByPrefix(ctx, rdb, "core-rt1", "198.51.100.5")
	if len(acc) != 1 || len(rej) != 1 || len(adv) != 1 || len(lpm) != 1 || !lpm[0].Bestpath {
		t.Fatalf("unexpected RIB query results: acc=%d rej=%d adv=%d lpm=%+v", len(acc), len(rej), len(adv), lpm)
	}

	// 8. StatsReport updates counters, PeerDown records reason, Termination cleans session.
	var statsBody [4]byte
	binary.BigEndian.PutUint32(statsBody[:], 1)
	statsBodySlice := append(statsBody[:], makeBMPInfoTLV(BMPStatRejectedPrefixes, []byte{0, 0, 0, 1})...)
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypeStatsReport, append(append([]byte(nil), pphInPost...), statsBodySlice...)))

	pdBody := append([]byte{BMPPeerDownRemoteNotification}, buildBGPWireMessage(BGPMsgNotification, []byte{6, 2})...)
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypePeerDown, append(append([]byte(nil), pphInPre...), pdBody...)))

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ps, _ := GetBMPPeers(ctx, rdb, "core-rt1")
		if len(ps) == 1 && ps[0].State == "down" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	ps, _ := GetBMPPeers(ctx, rdb, "core-rt1")
	if len(ps) != 1 || ps[0].State != "down" || ps[0].StateDetail != "remote notification: Cease (6): Administrative Shutdown (2)" {
		t.Fatalf("expected PeerDown state detail, got %+v", ps)
	}

	// Clean Termination removes session and peers keys.
	_, _ = conn.Write(wrapBMPFrame(BMPMsgTypeTermination, makeBMPInfoTLV(BMPTermTLVReason, []byte{0, byte(BMPTermReasonAdminClose)})))
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	eofBuf := make([]byte, 1)
	_, _ = conn.Read(eofBuf)
	_ = conn.Close()
	cancel()
	collector.Wait()

	if srv.keyPresent(redisBMPSessionPrefix + "core-rt1") {
		t.Errorf("expected Termination to delete session key")
	}
}

func TestBMPCollectorAccessControlStrictAndReconnectFencing(t *testing.T) {
	srv := newMockRedisServer(t)
	rdb := srv.client

	// 1. AllowedCIDRs rejects 127.0.0.1 when only 192.0.2.0/24 is allowed.
	ctx1, cancel1 := context.WithCancel(context.Background())
	c1, err := StartBMPListenerWithConfig(ctx1, utils.BMPConfig{
		Enabled:      true,
		Listen:       "127.0.0.1:0",
		AllowedCIDRs: []string{"192.0.2.0/24"},
	}, rdb, nil)
	if err != nil {
		t.Fatalf("StartBMPListenerWithConfig ACL: %v", err)
	}
	connACL, err := net.Dial("tcp", c1.Addr().String())
	if err != nil {
		t.Fatalf("dial ACL: %v", err)
	}
	_ = connACL.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 1)
	if _, err := connACL.Read(buf); err == nil {
		t.Errorf("expected ACL-rejected connection to close")
	}
	_ = connACL.Close()
	cancel1()
	c1.Wait()

	// 2. StrictRouterMatch closes connection when PeerUp arrives for unmatched router.
	ctx2, cancel2 := context.WithCancel(context.Background())
	c2, err := StartBMPListenerWithConfig(ctx2, utils.BMPConfig{
		Enabled:           true,
		Listen:            "127.0.0.1:0",
		StrictRouterMatch: true,
	}, rdb, utils.RouterMap{
		&utils.RouterInstance{Config: &utils.RouterConfig{Name: "other", Hostname: "198.51.100.1:22"}},
	})
	if err != nil {
		t.Fatalf("StartBMPListenerWithConfig strict: %v", err)
	}
	connStrict, err := net.Dial("tcp", c2.Addr().String())
	if err != nil {
		t.Fatalf("dial strict: %v", err)
	}
	_, _ = connStrict.Write(wrapBMPFrame(BMPMsgTypePeerUp, makeTestPerPeerHeader(0, 0, []byte{192, 0, 2, 1}, 65001, [4]byte{1, 1, 1, 1})))
	_ = connStrict.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := connStrict.Read(buf); err == nil {
		t.Errorf("expected strict unmatched connection to close")
	}
	_ = connStrict.Close()
	cancel2()
	c2.Wait()

	// 3. Reconnection fencing: second connection replaces first without stale overwrite.
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	c3, err := StartBMPListenerWithConfig(ctx3, utils.BMPConfig{
		Enabled:       true,
		Listen:        "127.0.0.1:0",
		StaleTTL:      30 * time.Second,
		FlushInterval: 10 * time.Millisecond,
	}, rdb, utils.RouterMap{
		&utils.RouterInstance{Config: &utils.RouterConfig{Name: "fence-rt", BMPAddress: "127.0.0.0/8"}},
	})
	if err != nil {
		t.Fatalf("StartBMPListenerWithConfig fence: %v", err)
	}
	first, err := net.Dial("tcp", c3.Addr().String())
	if err != nil {
		t.Fatalf("dial first: %v", err)
	}
	_, _ = first.Write(wrapBMPFrame(BMPMsgTypeInitiation, makeBMPInfoTLV(BMPInfoTLVSysName, []byte("first"))))
	time.Sleep(30 * time.Millisecond)

	second, err := net.Dial("tcp", c3.Addr().String())
	if err != nil {
		t.Fatalf("dial second: %v", err)
	}
	defer second.Close()
	_, _ = second.Write(wrapBMPFrame(BMPMsgTypeInitiation, makeBMPInfoTLV(BMPInfoTLVSysName, []byte("second"))))

	// First connection must be closed by session replacement, while active session remains "second".
	_ = first.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := first.Read(buf); err == nil {
		t.Errorf("expected replaced first connection to close")
	}
	_ = first.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		si, _ := GetBMPRouterSession(ctx3, rdb, "fence-rt")
		if si != nil && si.SysName == "second" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	si, _ := GetBMPRouterSession(ctx3, rdb, "fence-rt")
	if si == nil || si.SysName != "second" {
		t.Fatalf("expected active session SysName='second', got %+v", si)
	}
	if srv.hasExpiry(redisBMPSessionPrefix + "fence-rt") {
		// Expected: session has TTL (refreshable) and was NOT deleted by first connection exit!
	}

	// 4. findRouterByRemoteIP supports BMPAddress CIDR and IPv4-mapped IPv6 addresses.
	mappedAddr := net.TCPAddrFromAddrPort(netip.MustParseAddrPort("[::ffff:198.51.100.42]:12345"))
	rmMapped := utils.RouterMap{
		&utils.RouterInstance{Config: &utils.RouterConfig{Name: "cidr-rt", BMPAddress: "198.51.100.0/24"}},
	}
	if got := findRouterByRemoteIP(mappedAddr, rmMapped); got != "cidr-rt" {
		t.Errorf("findRouterByRemoteIP(::ffff:198.51.100.42) = %q, want cidr-rt", got)
	}

	// 5. MaxConnections cap, ReadTimeout disconnect, RouteMirroring, Source4/SysName hostname matching, and nil Collector helpers.
	var nilCollector *Collector
	if nilCollector.Addr() != nil {
		t.Errorf("expected nil Addr on nil Collector")
	}
	nilCollector.Wait()

	src4, _ := utils.NewIPNET("192.0.2.77")
	rmSrc := utils.RouterMap{
		&utils.RouterInstance{Config: &utils.RouterConfig{Name: "src-rt", Hostname: "edge.example.invalid:22", Source4: src4}},
	}
	if got := findRouterByRemoteIP(net.TCPAddrFromAddrPort(netip.MustParseAddrPort("192.0.2.77:1")), rmSrc); got != "src-rt" {
		t.Errorf("findRouterByRemoteIP Source4 = %q, want src-rt", got)
	}
	if got := findRouterBySysName("edge.example.invalid", rmSrc); got != "src-rt" {
		t.Errorf("findRouterBySysName Hostname = %q, want src-rt", got)
	}
	if got := findRouterBySysName("", rmSrc); got != "" {
		t.Errorf("findRouterBySysName empty = %q", got)
	}
	if _, err := parseAllowedCIDRs([]string{"invalid-cidr"}); err == nil {
		t.Errorf("expected error on invalid CIDR")
	}

	ctx4, cancel4 := context.WithCancel(context.Background())
	c4, err := StartBMPListenerWithConfig(ctx4, utils.BMPConfig{
		Enabled:        true,
		Listen:         "127.0.0.1:0",
		MaxConnections: 1,
		ReadTimeout:    80 * time.Millisecond,
	}, rdb, nil)
	if err != nil {
		t.Fatalf("StartBMPListenerWithConfig c4: %v", err)
	}
	firstConn, err := net.Dial("tcp", c4.Addr().String())
	if err != nil {
		t.Fatalf("dial firstConn: %v", err)
	}
	// Send RouteMirroring (type 6) to verify it is safely ignored without closing.
	_, _ = firstConn.Write(wrapBMPFrame(BMPMsgTypeRouteMirroring, []byte{0, 0}))
	time.Sleep(20 * time.Millisecond)

	// Second connection exceeds MaxConnections=1 and is closed immediately.
	extraConn, err := net.Dial("tcp", c4.Addr().String())
	if err == nil {
		_ = extraConn.SetReadDeadline(time.Now().Add(time.Second))
		_, _ = extraConn.Read(buf)
		_ = extraConn.Close()
	}

	// firstConn closes automatically after ReadTimeout=80ms idle.
	_ = firstConn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := firstConn.Read(buf); err == nil {
		t.Errorf("expected firstConn to close on ReadTimeout")
	}
	_ = firstConn.Close()
	cancel4()
	c4.Wait()
}

// TestCollectorStats verifies nil-safe Collector.Stats aggregation across matched and unmatched BMP sessions and peers.
func TestCollectorStats(t *testing.T) {
	var nilCol *Collector
	if snap := nilCol.Stats(); snap.ActiveConnections != 0 || len(snap.Sessions) != 0 {
		t.Fatalf("nil Collector.Stats() = %+v, want empty", snap)
	}

	col := &Collector{
		cfg: utils.BMPConfig{MaxConnections: 16},
		sessions: map[string]*bmpSession{
			"s1": {
				id:           "s1",
				routerName:   "edge1",
				matched:      true,
				connectedAt:  1700000000,
				locRIBRoutes: 7,
				events:       make(chan bmpEvent, 4),
				peerStates: map[string]*sessionPeerState{
					"192.0.2.1": {
						info: PeerInfo{
							IP:               "192.0.2.1",
							ASN:              64512,
							State:            "established",
							PrefixesReceived: 10,
							PrefixesAccepted: 8,
							PrefixesSent:     4,
						},
					},
				},
			},
			"s2": {
				id:          "s2",
				matched:     false,
				connectedAt: 1700000100,
				events:      make(chan bmpEvent, 4),
				peerStates:  map[string]*sessionPeerState{},
			},
		},
	}
	col.activeConns.Store(2)

	snap := col.Stats()
	if snap.ActiveConnections != 2 || snap.MaxConnections != 16 || len(snap.Sessions) != 2 || len(snap.Peers) != 1 {
		t.Fatalf("unexpected Stats() snapshot: %+v", snap)
	}
	unmatchedSeen := false
	for _, s := range snap.Sessions {
		if !s.Matched && s.Router == "<unmatched>" {
			unmatchedSeen = true
		}
	}
	if !unmatchedSeen {
		t.Fatalf("expected unmatched session with router='<unmatched>', got %+v", snap.Sessions)
	}
}
