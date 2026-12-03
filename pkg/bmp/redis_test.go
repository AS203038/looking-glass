package bmp

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AS203038/looking-glass/pkg/utils"
	"github.com/redis/go-redis/v9"
)

// TestBMPRedisOperations verifies standard BMP Redis peer, route, and index storage and lookup operations.
func TestBMPRedisOperations(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock redis: %v", err)
	}
	defer ln.Close()

	go func() {
		for {
			conn, err := ln.Accept()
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
						} else if strings.Contains(lowerCmd, "hgetall") {
							if strings.Contains(lowerCmd, "peers") {
								val := `{"peer_ip":"192.0.2.1","peer_asn":65001,"state":"established","uptime_seconds":1,"timestamp":123456}`
								c.Write([]byte(fmt.Sprintf("*2\r\n$9\r\n192.0.2.1\r\n$%d\r\n%s\r\n", len(val), val)))
							} else if strings.Contains(lowerCmd, "rib") {
								val := `{"prefix":"192.0.2.0/24","as_path":[65001],"next_hop":"192.0.2.1","communities":["65001:100"],"large_communities":["65001:100:10"]}`
								c.Write([]byte(fmt.Sprintf("*2\r\n$12\r\n192.0.2.0/24\r\n$%d\r\n%s\r\n", len(val), val)))
							} else {
								c.Write([]byte("*0\r\n"))
							}
						} else if strings.Contains(lowerCmd, "hmget") {
							c.Write([]byte("*2\r\n$-1\r\n$-1\r\n"))
						} else if strings.Contains(lowerCmd, "hget") {
							if strings.Contains(lowerCmd, "peers") {
								val := `{"peer_ip":"192.0.2.1","peer_asn":65001,"state":"established","uptime_seconds":1,"timestamp":123456}`
								c.Write([]byte(fmt.Sprintf("$%d\r\n%s\r\n", len(val), val)))
							} else {
								c.Write([]byte("$-1\r\n"))
							}
						} else if strings.Contains(lowerCmd, "hset") || strings.Contains(lowerCmd, "hdel") || strings.Contains(lowerCmd, "hlen") || strings.Contains(lowerCmd, "del") || strings.Contains(lowerCmd, "sadd") || strings.Contains(lowerCmd, "srem") {
							c.Write([]byte(":1\r\n"))
						} else if strings.Contains(lowerCmd, "hscan") {
							c.Write([]byte("*2\r\n$1\r\n0\r\n*0\r\n"))
						} else if strings.Contains(lowerCmd, "client") {
							c.Write([]byte("+OK\r\n"))
						} else if strings.Contains(lowerCmd, "ping") {
							c.Write([]byte("+PONG\r\n"))
						}
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{
		Addr: ln.Addr().String(),
	})
	defer client.Close()

	ctx := context.Background()

	err = UpdateBMPPeerStatus(ctx, client, "test-router", "192.0.2.1", 65001, "established", "1.1.1.1")
	if err != nil {
		t.Fatalf("failed to update peer status: %v", err)
	}

	peers, err := GetBMPPeers(ctx, client, "test-router")
	if err != nil {
		t.Fatalf("failed to get peers: %v", err)
	}
	if len(peers) == 0 {
		t.Errorf("expected peers to be returned")
	}

	up := &BGPUpdate{
		AnnouncedPrefixes: []string{"192.0.2.0/24"},
		WithdrawnPrefixes: []string{"198.51.100.0/24"},
		ASPath:            []uint32{65001},
		NextHop:           "192.0.2.1",
	}
	err = UpdateBMPRib(ctx, client, "test-router", "192.0.2.1", up)
	if err != nil {
		t.Fatalf("failed to update RIB: %v", err)
	}

	routes, err := GetBMPPeerRoutes(ctx, client, "test-router", "192.0.2.1", "received")
	if err != nil {
		t.Fatalf("failed to get peer routes: %v", err)
	}
	_ = routes

	_, err = GetBMPPeerRoutes(ctx, client, "test-router", "192.0.2.1", "rejected")
	if err != nil {
		t.Fatalf("failed to get rejected routes: %v", err)
	}
	_, err = GetBMPPeerRoutes(ctx, client, "test-router", "192.0.2.1", "advertised")
	if err != nil {
		t.Fatalf("failed to get advertised routes: %v", err)
	}

	_, err = FindBMPRoutesByPrefix(ctx, client, "test-router", "192.0.2.0/24")
	if err != nil {
		t.Fatalf("failed to find routes by prefix: %v", err)
	}

	scanRoutes, err := FindBMPRoutesByPrefix(ctx, client, "test-router", "192.0.2.1")
	if err != nil {
		t.Fatalf("failed prefix scan lookup: %v", err)
	}
	_ = scanRoutes

	active := IsBMPActive(ctx, client, "test-router")
	if !active {
		t.Errorf("expected BMP to report as active")
	}
}

// TestNilRedisBMP verifies all BMP Redis operations handle nil Redis client gracefully.
func TestNilRedisBMP(t *testing.T) {
	ctx := context.Background()
	_ = UpdateBMPPeerStatus(ctx, nil, "test", "1.1.1.1", 65000, "established", "1.1.1.1")
	_ = UpdateBMPRib(ctx, nil, "test", "1.1.1.1", &BGPUpdate{})
	_, _ = GetBMPPeers(ctx, nil, "test")
	_, _ = GetBMPPeerRoutes(ctx, nil, "test", "1.1.1.1", "received")
	_, _, _ = GetBMPPeerRoutesPaginated(ctx, nil, "test", "1.1.1.1", "received", 0, 50)
	_, _ = FindBMPRoutesByPrefix(ctx, nil, "test", "1.1.1.1")
	_ = IsBMPActive(ctx, nil, "test")
	_, _ = FindBMPRoutesByCommunity(ctx, nil, "test", "65000:100")
	_, _ = FindBMPRoutesByLargeCommunity(ctx, nil, "test", "65000:100:10")
	_, _ = FindBMPRoutesByASPath(ctx, nil, "test", "_65000_")
}

// TestBMPExtractASNs verifies extractASNsFromPattern correctly extracts and deduplicates ASNs from AS path regex.
func TestBMPExtractASNs(t *testing.T) {
	tests := []struct {
		pattern  string
		expected []uint32
	}{
		{"_65000_", []uint32{65000}},
		{"^65000 64512$", []uint32{65000, 64512}},
		{"_203038_65000_203038_", []uint32{203038, 65000}},
		{"invalid", nil},
	}
	for _, tc := range tests {
		got := extractASNsFromPattern(tc.pattern)
		if len(got) != len(tc.expected) {
			t.Errorf("extractASNsFromPattern(%q) returned %v, expected %v", tc.pattern, got, tc.expected)
			continue
		}
		for i := range got {
			if got[i] != tc.expected[i] {
				t.Errorf("extractASNsFromPattern(%q) returned %v, expected %v", tc.pattern, got, tc.expected)
				break
			}
		}
	}
}

// TestBMPMatchASPathRegex verifies matchASPathRegex correctly filters routes based on regex match on AS paths.
func TestBMPMatchASPathRegex(t *testing.T) {
	routes := []RouteInfo{
		{Prefix: "1.1.1.0/24", ASPath: []uint32{65000, 64512, 203038}},
		{Prefix: "2.2.2.0/24", ASPath: []uint32{65000}},
		{Prefix: "3.3.3.0/24", ASPath: []uint32{}},
	}

	tests := []struct {
		pattern string
		matches []string
	}{
		{"_65000_", []string{"1.1.1.0/24", "2.2.2.0/24"}},
		{"_203038$", []string{"1.1.1.0/24"}},
		{"^65000 64512", []string{"1.1.1.0/24"}},
		{"_64512_", []string{"1.1.1.0/24"}},
		{"_999_", nil},
	}

	for _, tc := range tests {
		matched, err := matchASPathRegex(tc.pattern, routes)
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", tc.pattern, err)
		}
		var got []string
		for _, r := range matched {
			got = append(got, r.Prefix)
		}
		if len(got) != len(tc.matches) {
			t.Errorf("matchASPathRegex(%q) matched %v, expected %v", tc.pattern, got, tc.matches)
			continue
		}
		for i := range got {
			if got[i] != tc.matches[i] {
				t.Errorf("matchASPathRegex(%q) matched %v, expected %v", tc.pattern, got, tc.matches)
				break
			}
		}
	}
}

// TestGenerateIPPrefixes verifies generateIPPrefixes correctly generates enclosing CIDR candidates for IPv4 and IPv6.
func TestGenerateIPPrefixes(t *testing.T) {
	v4Candidates := generateIPPrefixes("192.0.2.1")
	if len(v4Candidates) != 33 {
		t.Errorf("expected 33 IPv4 enclosing prefix candidates, got %d", len(v4Candidates))
	}
	if v4Candidates[0] != "192.0.2.1/32" || v4Candidates[32] != "0.0.0.0/0" {
		t.Errorf("unexpected IPv4 candidates bounds: [0]=%s, [32]=%s", v4Candidates[0], v4Candidates[32])
	}

	v6Candidates := generateIPPrefixes("2001:db8::1")
	if len(v6Candidates) != 129 {
		t.Errorf("expected 129 IPv6 enclosing prefix candidates, got %d", len(v6Candidates))
	}
	if v6Candidates[0] != "2001:db8::1/128" || v6Candidates[128] != "::/0" {
		t.Errorf("unexpected IPv6 candidates bounds: [0]=%s, [128]=%s", v6Candidates[0], v6Candidates[128])
	}

	invalid := generateIPPrefixes("invalid-ip")
	if invalid != nil {
		t.Errorf("expected nil candidates for invalid IP, got %v", invalid)
	}

	// Cross-family guard (golang/go#37921): IPv4-mapped IPv6 addresses must remain IPv6 and never emit IPv4 candidates.
	mappedCandidates := generateIPPrefixes("::ffff:1.1.1.1")
	if len(mappedCandidates) != 129 {
		t.Fatalf("expected 129 candidates for ::ffff:1.1.1.1, got %d", len(mappedCandidates))
	}
	if mappedCandidates[0] != "::ffff:1.1.1.1/128" || mappedCandidates[128] != "::/0" {
		t.Errorf("unexpected ::ffff:1.1.1.1 bounds: [0]=%s, [128]=%s", mappedCandidates[0], mappedCandidates[128])
	}
	for _, c := range mappedCandidates {
		if !strings.Contains(c, ":") {
			t.Errorf("candidate %q cross-encoded as IPv4 for ::ffff:1.1.1.1", c)
		}
	}

	mappedSlash24 := generateIPPrefixes("::ffff:1.1.1.1/24")
	if len(mappedSlash24) != 25 {
		t.Fatalf("expected 25 candidates for ::ffff:1.1.1.1/24, got %d", len(mappedSlash24))
	}
	if mappedSlash24[0] != "::/24" || mappedSlash24[24] != "::/0" {
		t.Errorf("unexpected ::ffff:1.1.1.1/24 bounds: [0]=%s, [24]=%s", mappedSlash24[0], mappedSlash24[24])
	}
	for _, c := range mappedSlash24 {
		if !strings.Contains(c, ":") || c == "1.1.1.0/24" || c == "0.0.0.0/0" {
			t.Errorf("candidate %q cross-encoded as IPv4 for ::ffff:1.1.1.1/24", c)
		}
	}
}

// TestFindRouterByRemoteIP verifies findRouterByRemoteIP matches remote address hostname or resolved DNS address with configuration.
func TestFindRouterByRemoteIP(t *testing.T) {
	rts := utils.RouterMap{
		&utils.RouterInstance{
			Config: &utils.RouterConfig{
				Name:     "localhost-test",
				Hostname: "127.0.0.1",
			},
		},
		&utils.RouterInstance{
			Config: &utils.RouterConfig{
				Name:     "dns-test",
				Hostname: "localhost",
			},
		},
		&utils.RouterInstance{
			Config: &utils.RouterConfig{
				Name:     "mismatch-test",
				Hostname: "198.51.100.1",
			},
		},
	}
	matched := findRouterByRemoteIP(net.TCPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:11019")), rts)
	if matched != "localhost-test" {
		t.Errorf("expected IP match to find 'localhost-test', got %q", matched)
	}

	rtsDns := utils.RouterMap{rts[1], rts[2]}
	matchedDns := findRouterByRemoteIP(net.TCPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:11019")), rtsDns)
	if matchedDns != "dns-test" {
		t.Errorf("expected DNS match to find 'dns-test', got %q", matchedDns)
	}

	rtsMismatch := utils.RouterMap{rts[2]}
	matchedMismatch := findRouterByRemoteIP(net.TCPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:11019")), rtsMismatch)
	if matchedMismatch != "" {
		t.Errorf("expected no match, got %q", matchedMismatch)
	}
}

// TestBMPReconciliation verifies BGP PeerUp triggers self-healing flush on existing RIB routes and index cleanup.
func TestBMPReconciliation(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock redis: %v", err)
	}
	defer ln.Close()

	var receivedDel, receivedHscan bool

	go func() {
		for {
			conn, err := ln.Accept()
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
						} else if strings.Contains(lowerCmd, "hscan") {
							receivedHscan = true
							c.Write([]byte("*2\r\n$1\r\n0\r\n*0\r\n"))
						} else if strings.Contains(lowerCmd, "hmget") {
							c.Write([]byte("*2\r\n$-1\r\n$-1\r\n"))
						} else if strings.Contains(lowerCmd, "hget") {
							c.Write([]byte("$-1\r\n"))
						} else if strings.Contains(lowerCmd, "hset") || strings.Contains(lowerCmd, "hdel") || strings.Contains(lowerCmd, "hlen") || strings.Contains(lowerCmd, "del") {
							if strings.Contains(lowerCmd, "del") {
								receivedDel = true
							}
							c.Write([]byte(":1\r\n"))
						} else if strings.Contains(lowerCmd, "client") {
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
		Addr: ln.Addr().String(),
	})
	defer client.Close()

	ctx := context.Background()
	err = UpdateBMPPeerStatus(ctx, client, "test-router", "192.0.2.1", 65001, "established", "1.1.1.1")
	if err != nil {
		t.Fatalf("failed to update peer status: %v", err)
	}

	if !receivedHscan {
		t.Errorf("expected HSCAN to be called for index cleanup")
	}
	if !receivedDel {
		t.Errorf("expected DEL to be called for peer RIB cleanup")
	}
}

// TestBMPRedisPaginationASPathAndBatching verifies multi-page HScan filtering, AS-path HScan fallback, and batched HMGet fetching.
func TestBMPRedisPaginationASPathAndBatching(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock redis: %v", err)
	}
	defer ln.Close()

	var hscanCalls, hmgetCalls atomic.Int32
	routeAccepted := `{"prefix":"192.0.2.0/24","as_path":[65001,203038],"next_hop":"192.0.2.1","accepted":true,"rejected":false}`
	routeRejected := `{"prefix":"198.51.100.0/24","as_path":[65002],"next_hop":"192.0.2.1","accepted":false,"rejected":true}`

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if !strings.HasPrefix(line, "*") {
						continue
					}
					n, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
					args := make([]string, 0, n)
					for i := 0; i < n; i++ {
						szLine, err := br.ReadString('\n')
						if err != nil {
							return
						}
						sz, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(szLine, "$")))
						argBuf := make([]byte, sz+2)
						if _, err := io.ReadFull(br, argBuf); err != nil {
							return
						}
						args = append(args, string(argBuf[:sz]))
					}
					if len(args) == 0 {
						continue
					}
					switch strings.ToLower(args[0]) {
					case "hello":
						c.Write([]byte("%7\r\n$6\r\nserver\r\n$5\r\nredis\r\n$7\r\nversion\r\n$5\r\n7.0.0\r\n$5\r\nproto\r\n:2\r\n$2\r\nid\r\n:1\r\n$4\r\nmode\r\n$10\r\nstandalone\r\n$4\r\nrole\r\n$6\r\nmaster\r\n$7\r\nmodules\r\n*0\r\n"))
					case "hgetall":
						peerJSON := `{"peer_ip":"192.0.2.1","peer_asn":65001,"state":"established"}`
						c.Write([]byte(fmt.Sprintf("*2\r\n$9\r\n192.0.2.1\r\n$%d\r\n%s\r\n", len(peerJSON), peerJSON)))
					case "sscan":
						m := "192.0.2.1|192.0.2.0/24"
						c.Write([]byte(fmt.Sprintf("*2\r\n$1\r\n0\r\n*1\r\n$%d\r\n%s\r\n", len(m), m)))
					case "smembers", "sinter":
						m := "192.0.2.1:192.0.2.0/24"
						c.Write([]byte(fmt.Sprintf("*1\r\n$%d\r\n%s\r\n", len(m), m)))
					case "hlen", "hset", "hdel", "sadd", "srem":
						c.Write([]byte(":1\r\n"))
					case "hget":
						c.Write([]byte("$-1\r\n"))
					case "hscan":
						hscanCalls.Add(1)
						cursor := "0"
						if len(args) > 2 {
							cursor = args[2]
						}
						if cursor == "0" {
							c.Write([]byte(fmt.Sprintf("*2\r\n$2\r\n42\r\n*2\r\n$12\r\n192.0.2.0/24\r\n$%d\r\n%s\r\n", len(routeAccepted), routeAccepted)))
						} else {
							c.Write([]byte(fmt.Sprintf("*2\r\n$1\r\n0\r\n*2\r\n$15\r\n198.51.100.0/24\r\n$%d\r\n%s\r\n", len(routeRejected), routeRejected)))
						}
					case "hmget":
						hmgetCalls.Add(1)
						fields := len(args) - 2
						if fields < 1 {
							fields = 1
						}
						var sb strings.Builder
						sb.WriteString(fmt.Sprintf("*%d\r\n", fields))
						sb.WriteString(fmt.Sprintf("$%d\r\n%s\r\n", len(routeAccepted), routeAccepted))
						for i := 1; i < fields; i++ {
							sb.WriteString("$-1\r\n")
						}
						c.Write([]byte(sb.String()))
					default:
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{Addr: ln.Addr().String()})
	defer client.Close()
	ctx := context.Background()

	// Filtered paginated lookup advances across an empty-match round.
	routes, nextCursor, err := GetBMPPeerRoutesPaginated(ctx, client, "rt1", "192.0.2.1", "rejected", 0, 10)
	if err != nil {
		t.Fatalf("GetBMPPeerRoutesPaginated failed: %v", err)
	}
	if len(routes) != 1 || routes[0].Prefix != "198.51.100.0/24" || nextCursor != 0 {
		t.Fatalf("unexpected paginated rejected routes: %+v, cursor=%d", routes, nextCursor)
	}
	if hscanCalls.Load() < 2 {
		t.Errorf("expected at least 2 HScan calls when skipping empty-match page, got %d", hscanCalls.Load())
	}

	// Pattern with no numeric ASNs streams via HScan.
	asRoutes, err := FindBMPRoutesByASPath(ctx, client, "rt1", ".*")
	if err != nil {
		t.Fatalf("FindBMPRoutesByASPath fallback failed: %v", err)
	}
	if len(asRoutes) != 1 || asRoutes[0].Prefix != "192.0.2.0/24" {
		t.Fatalf("unexpected ASPath fallback routes: %+v", asRoutes)
	}

	// >500 members are fetched in multiple HMGet batches.
	members := make([]string, 550)
	for i := range members {
		members[i] = fmt.Sprintf("192.0.2.1:10.0.%d.0/24", i)
	}
	batched, err := fetchRoutesFromIndexMembers(ctx, client, "rt1", members)
	if err != nil {
		t.Fatalf("fetchRoutesFromIndexMembers failed: %v", err)
	}
	if hmgetCalls.Load() != 2 || len(batched) != 2 {
		t.Errorf("expected 2 HMGet batches and 2 decoded routes, got hmgetCalls=%d len=%d", hmgetCalls.Load(), len(batched))
	}

	// Verify community, large-community, ASN-indexed ASPath lookups, and route overwrite/withdrawal index updates.
	upWithComms := &BGPUpdate{
		AnnouncedPrefixes: []string{"192.0.2.0/24"},
		WithdrawnPrefixes: []string{"198.51.100.0/24"},
		ASPath:            []uint32{65001, 203038},
		NextHop:           "192.0.2.1",
		Communities:       []string{"65001:100"},
		LargeCommunities:  []string{"65001:100:1"},
	}
	if err := UpdateBMPRib(ctx, client, "rt1", "192.0.2.1", upWithComms); err != nil {
		t.Fatalf("UpdateBMPRib with communities failed: %v", err)
	}
	if _, _, err := GetBMPPeerRoutesPaginated(ctx, client, "rt1", "192.0.2.1", "bestpath", 0, 10); err != nil {
		t.Fatalf("GetBMPPeerRoutesPaginated bestpath failed: %v", err)
	}
	if commRoutes, err := FindBMPRoutesByCommunity(ctx, client, "rt1", "65001:100"); err != nil || len(commRoutes) == 0 {
		t.Errorf("FindBMPRoutesByCommunity = (%v, %v), want non-empty", commRoutes, err)
	}
	if lcRoutes, err := FindBMPRoutesByLargeCommunity(ctx, client, "rt1", "65001:100:1"); err != nil || len(lcRoutes) == 0 {
		t.Errorf("FindBMPRoutesByLargeCommunity = (%v, %v), want non-empty", lcRoutes, err)
	}
	if asnRoutes, err := FindBMPRoutesByASPath(ctx, client, "rt1", "_65001_203038_"); err != nil || len(asnRoutes) == 0 {
		t.Errorf("FindBMPRoutesByASPath indexed = (%v, %v), want non-empty", asnRoutes, err)
	}
}

// TestStreamBMPRedis verifies batched BMP streaming iterators, cursor pagination, and early abort.
func TestStreamBMPRedis(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock redis: %v", err)
	}
	defer ln.Close()

	var peerScanCount atomic.Int32
	var ribScanCount atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					args, err := readMockRESPCommand(r)
					if err != nil {
						return
					}
					if len(args) == 0 {
						continue
					}
					cmd := strings.ToLower(args[0])
					switch cmd {
					case "hello":
						c.Write([]byte("%7\r\n$6\r\nserver\r\n$5\r\nredis\r\n$7\r\nversion\r\n$5\r\n7.0.0\r\n$5\r\nproto\r\n:2\r\n$2\r\nid\r\n:1\r\n$4\r\nmode\r\n$10\r\nstandalone\r\n$4\r\nrole\r\n$6\r\nmaster\r\n$7\r\nmodules\r\n*0\r\n"))
					case "client":
						c.Write([]byte("+OK\r\n"))
					case "hscan":
						key := ""
						cur := "0"
						if len(args) > 1 {
							key = args[1]
						}
						if len(args) > 2 {
							cur = args[2]
						}
						if strings.HasPrefix(key, redisBMPPeersPrefix) {
							peerScanCount.Add(1)
							p1 := `{"peer_ip":"192.0.2.1","peer_asn":65001,"state":"established"}`
							c.Write([]byte(fmt.Sprintf("*2\r\n$1\r\n0\r\n*2\r\n$9\r\n192.0.2.1\r\n$%d\r\n%s\r\n", len(p1), p1)))
						} else if strings.HasPrefix(key, redisBMPRibPrefix) {
							ribScanCount.Add(1)
							if cur == "0" {
								r1 := `{"prefix":"192.0.2.0/24","as_path":[65001],"next_hop":"192.0.2.1","accepted":true}`
								c.Write([]byte(fmt.Sprintf("*2\r\n$1\r\n7\r\n*2\r\n$12\r\n192.0.2.0/24\r\n$%d\r\n%s\r\n", len(r1), r1)))
							} else {
								r2 := `{"prefix":"198.51.100.0/24","as_path":[65002],"next_hop":"192.0.2.1","accepted":true}`
								c.Write([]byte(fmt.Sprintf("*2\r\n$1\r\n0\r\n*2\r\n$15\r\n198.51.100.0/24\r\n$%d\r\n%s\r\n", len(r2), r2)))
							}
						} else {
							c.Write([]byte("*2\r\n$1\r\n0\r\n*0\r\n"))
						}
					case "sscan":
						c.Write([]byte("*2\r\n$1\r\n0\r\n*2\r\n$22\r\n192.0.2.1|192.0.2.0/24\r\n$25\r\n192.0.2.1|198.51.100.0/24\r\n"))
					case "smembers", "sinter":
						c.Write([]byte("*2\r\n$22\r\n192.0.2.1:192.0.2.0/24\r\n$25\r\n192.0.2.1:198.51.100.0/24\r\n"))
					case "hmget":
						r1 := `{"prefix":"192.0.2.0/24","as_path":[65001],"next_hop":"192.0.2.1","accepted":true}`
						r2 := `{"prefix":"198.51.100.0/24","as_path":[65002],"next_hop":"192.0.2.1","accepted":true}`
						c.Write([]byte(fmt.Sprintf("*2\r\n$%d\r\n%s\r\n$%d\r\n%s\r\n", len(r1), r1, len(r2), r2)))
					case "hget":
						c.Write([]byte("$-1\r\n"))
					default:
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{Addr: ln.Addr().String()})
	defer client.Close()
	ctx := context.Background()

	var gotPeers []PeerInfo
	if err := StreamBMPPeers(ctx, client, "rt1", func(b []PeerInfo) error {
		gotPeers = append(gotPeers, b...)
		return nil
	}); err != nil || len(gotPeers) != 1 || peerScanCount.Load() == 0 {
		t.Fatalf("StreamBMPPeers = (%v, %+v, scans=%d)", err, gotPeers, peerScanCount.Load())
	}

	// Bounded page returns cursor 7 after 1 route.
	var page1 []RouteInfo
	nextCur, err := StreamBMPPeerRoutes(ctx, client, "rt1", "192.0.2.1", "received", 0, 1, func(b []RouteInfo) error {
		page1 = append(page1, b...)
		return nil
	})
	if err != nil || nextCur != 7 || len(page1) != 1 {
		t.Fatalf("bounded StreamBMPPeerRoutes = (cur=%d, err=%v, len=%d)", nextCur, err, len(page1))
	}

	// Unbounded (limit=0) streams all HScan pages until cursor 0.
	var full []RouteInfo
	nextCur, err = StreamBMPPeerRoutes(ctx, client, "rt1", "192.0.2.1", "received", 0, 0, func(b []RouteInfo) error {
		full = append(full, b...)
		return nil
	})
	if err != nil || nextCur != 0 || len(full) != 2 || ribScanCount.Load() < 3 {
		t.Fatalf("full StreamBMPPeerRoutes = (cur=%d, err=%v, len=%d)", nextCur, err, len(full))
	}

	// Early abort stops immediately and propagates callback error.
	stopErr := io.ErrUnexpectedEOF
	_, err = StreamBMPPeerRoutes(ctx, client, "rt1", "192.0.2.1", "received", 0, 0, func(_ []RouteInfo) error {
		return stopErr
	})
	if err != stopErr {
		t.Fatalf("expected stopErr, got %v", err)
	}

	var commBatches []RouteInfo
	if err := StreamBMPRoutesByCommunity(ctx, client, "rt1", "65001:100", func(b []RouteInfo) error {
		commBatches = append(commBatches, b...)
		return nil
	}); err != nil || len(commBatches) != 2 {
		t.Fatalf("StreamBMPRoutesByCommunity = (%v, len=%d)", err, len(commBatches))
	}

	var asBatches []RouteInfo
	if err := StreamBMPRoutesByASPath(ctx, client, "rt1", "_65001_", func(b []RouteInfo) error {
		asBatches = append(asBatches, b...)
		return nil
	}); err != nil || len(asBatches) != 1 || asBatches[0].Prefix != "192.0.2.0/24" {
		t.Fatalf("StreamBMPRoutesByASPath = (%v, %+v)", err, asBatches)
	}
}

func readMockRESPCommand(br *bufio.Reader) ([]string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "*") {
		return nil, nil
	}
	n, _ := strconv.Atoi(strings.TrimSpace(line[1:]))
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		szLine, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		sz, _ := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(szLine, "$")))
		argBuf := make([]byte, sz+2)
		if _, err := io.ReadFull(br, argBuf); err != nil {
			return nil, err
		}
		args = append(args, string(argBuf[:sz]))
	}
	return args, nil
}

func TestStatefulBMPRedisProductionSemantics(t *testing.T) {
	srv := newMockRedisServer(t)
	rdb := srv.client
	ctx := context.Background()
	const rt = "rt-prod"

	// 1. GenerateIPPrefixes on a CIDR starts at the CIDR mask length, never /32.
	cidrCandidates := generateIPPrefixes("192.0.2.0/24")
	if len(cidrCandidates) != 25 || cidrCandidates[0] != "192.0.2.0/24" || cidrCandidates[24] != "0.0.0.0/0" {
		t.Fatalf("unexpected CIDR LPM candidates: len=%d first=%v", len(cidrCandidates), cidrCandidates)
	}

	// 2. IPv6 peer + IPv6 prefix secondary indexes (Community, Large Community, AS-Path).
	v6Peer := "2001:db8::10"
	if err := UpdateBMPPeerLifecycle(ctx, rdb, rt, v6Peer, PeerInfo{
		IP:        v6Peer,
		ASN:       65010,
		State:     "established",
		BGPID:     "10.0.0.10",
		SessionID: "sess-1",
	}); err != nil {
		t.Fatalf("PeerUp v6Peer: %v", err)
	}

	v6Update := &BGPUpdate{
		Announced: []NLRI{{Prefix: "2001:db8:100::/48", NextHop: "2001:db8::10", AFI: AFIIPv6, SAFI: SAFIUnicast}},
		ASPath:    []uint32{65010, 203038},
		Origin:    "igp",
		MED:       42,
		LocalPref: 150,
		Communities: []string{
			"65010:100",
		},
		LargeCommunities: []string{
			"203038:1:2",
		},
	}
	if err := UpdateBMPRib(ctx, rdb, rt, v6Peer, v6Update); err != nil {
		t.Fatalf("UpdateBMPRib v6: %v", err)
	}

	commRoutes, err := FindBMPRoutesByCommunity(ctx, rdb, rt, "65010:100")
	if err != nil || len(commRoutes) != 1 || commRoutes[0].Prefix != "2001:db8:100::/48" {
		t.Fatalf("IPv6 FindBMPRoutesByCommunity failed: err=%v routes=%+v", err, commRoutes)
	}
	lcRoutes, err := FindBMPRoutesByLargeCommunity(ctx, rdb, rt, "203038:1:2")
	if err != nil || len(lcRoutes) != 1 || lcRoutes[0].Prefix != "2001:db8:100::/48" {
		t.Fatalf("IPv6 FindBMPRoutesByLargeCommunity failed: err=%v routes=%+v", err, lcRoutes)
	}
	asRoutes, err := FindBMPRoutesByASPath(ctx, rdb, rt, "_203038_")
	if err != nil || len(asRoutes) != 1 || asRoutes[0].Prefix != "2001:db8:100::/48" {
		t.Fatalf("IPv6 FindBMPRoutesByASPath failed: err=%v routes=%+v", err, asRoutes)
	}

	// 3. AS-path regex with alternation (cannot use SInter; falls back to HScan cleanly).
	altRoutes, err := FindBMPRoutesByASPath(ctx, rdb, rt, "65010|65999")
	if err != nil || len(altRoutes) != 1 || altRoutes[0].Prefix != "2001:db8:100::/48" {
		t.Fatalf("AS-path alternation fallback failed: err=%v routes=%+v", err, altRoutes)
	}

	// 4. Pre-policy (L=0) vs Post-policy (L=1) transitions and Adj-RIB-Out isolation.
	v4Peer := "192.0.2.20"
	if err := UpdateBMPPeerLifecycle(ctx, rdb, rt, v4Peer, PeerInfo{
		IP:        v4Peer,
		ASN:       65020,
		State:     "established",
		BGPID:     "10.0.0.20",
		SessionID: "sess-1",
	}); err != nil {
		t.Fatalf("PeerUp v4Peer: %v", err)
	}

	// Pre-policy announces two prefixes: 198.51.100.0/24 and 203.0.113.0/24.
	resPre, err := ApplyRIBMutations(ctx, rdb, rt, TableAdjRIBIn, v4Peer, v4Peer, 65020, false, []RIBBatchMutation{
		{NLRI: NLRI{Prefix: "198.51.100.0/24", NextHop: v4Peer}, Attrs: RouteAttrs{ASPath: []uint32{65020}, Timestamp: 1000}},
		{NLRI: NLRI{Prefix: "203.0.113.0/24", NextHop: v4Peer}, Attrs: RouteAttrs{ASPath: []uint32{65020}, Timestamp: 1000}},
	})
	if err != nil {
		t.Fatalf("ApplyRIBMutations pre-policy: %v", err)
	}
	_ = applyPeerCounterDelta(ctx, rdb, rt, v4Peer, TableAdjRIBIn, false, resPre)

	// Post-policy accepts 198.51.100.0/24, leaving 203.0.113.0/24 rejected!
	resPost, err := ApplyRIBMutations(ctx, rdb, rt, TableAdjRIBIn, v4Peer, v4Peer, 65020, true, []RIBBatchMutation{
		{PostPolicy: true, NLRI: NLRI{Prefix: "198.51.100.0/24", NextHop: v4Peer}, Attrs: RouteAttrs{ASPath: []uint32{65020}, LocalPref: 200, Timestamp: 1001}},
	})
	if err != nil {
		t.Fatalf("ApplyRIBMutations post-policy: %v", err)
	}
	_ = applyPeerCounterDelta(ctx, rdb, rt, v4Peer, TableAdjRIBIn, true, resPost)

	received, err := GetBMPPeerRoutes(ctx, rdb, rt, v4Peer, "received")
	if err != nil || len(received) != 2 {
		t.Fatalf("expected 2 received routes, got %d (%v)", len(received), err)
	}
	accepted, err := GetBMPPeerRoutes(ctx, rdb, rt, v4Peer, "accepted")
	if err != nil || len(accepted) != 1 || accepted[0].Prefix != "198.51.100.0/24" {
		t.Fatalf("expected 1 accepted route 198.51.100.0/24, got %+v (%v)", accepted, err)
	}
	rejected, err := GetBMPPeerRoutes(ctx, rdb, rt, v4Peer, "rejected")
	if err != nil || len(rejected) != 1 || rejected[0].Prefix != "203.0.113.0/24" {
		t.Fatalf("expected 1 rejected route 203.0.113.0/24, got %+v (%v)", rejected, err)
	}

	// Adj-RIB-Out does NOT leak Adj-RIB-In; advertised returns only Adj-RIB-Out!
	advEmpty, err := GetBMPPeerRoutes(ctx, rdb, rt, v4Peer, "advertised")
	if err != nil || len(advEmpty) != 0 {
		t.Fatalf("expected 0 advertised routes before Adj-RIB-Out, got %+v (%v)", advEmpty, err)
	}
	resOut, err := ApplyRIBMutations(ctx, rdb, rt, TableAdjRIBOut, v4Peer, v4Peer, 65020, true, []RIBBatchMutation{
		{PostPolicy: true, NLRI: NLRI{Prefix: "172.16.0.0/16", NextHop: "192.0.2.254"}, Attrs: RouteAttrs{ASPath: []uint32{203038}, Timestamp: 1002}},
	})
	if err != nil {
		t.Fatalf("ApplyRIBMutations Adj-RIB-Out: %v", err)
	}
	_ = applyPeerCounterDelta(ctx, rdb, rt, v4Peer, TableAdjRIBOut, true, resOut)

	adv, err := GetBMPPeerRoutes(ctx, rdb, rt, v4Peer, "advertised")
	if err != nil || len(adv) != 1 || adv[0].Prefix != "172.16.0.0/16" {
		t.Fatalf("expected 1 advertised route 172.16.0.0/16, got %+v (%v)", adv, err)
	}

	// 5. ADD-PATH multi-path announce, partial withdraw preserves sibling & index terms.
	apPeer := "192.0.2.30"
	_ = UpdateBMPPeerLifecycle(ctx, rdb, rt, apPeer, PeerInfo{IP: apPeer, ASN: 65030, State: "established", SessionID: "sess-1"})
	_, err = ApplyRIBMutations(ctx, rdb, rt, TableAdjRIBIn, apPeer, apPeer, 65030, false, []RIBBatchMutation{
		{NLRI: NLRI{Prefix: "10.10.0.0/16", PathID: 1, HasPathID: true, NextHop: "192.0.2.30"}, Attrs: RouteAttrs{ASPath: []uint32{65030}, Communities: []string{"65030:1"}}},
		{NLRI: NLRI{Prefix: "10.10.0.0/16", PathID: 2, HasPathID: true, NextHop: "192.0.2.31"}, Attrs: RouteAttrs{ASPath: []uint32{65030, 65031}, Communities: []string{"65030:1", "65030:2"}}},
	})
	if err != nil {
		t.Fatalf("ADD-PATH announce: %v", err)
	}
	apRoutes, err := GetBMPPeerRoutes(ctx, rdb, rt, apPeer, "received")
	if err != nil || len(apRoutes) != 2 {
		t.Fatalf("expected 2 ADD-PATH entries, got %d (%v)", len(apRoutes), err)
	}
	// Withdraw PathID 2 only; PathID 1 and shared community 65030:1 must remain indexed!
	_, err = ApplyRIBMutations(ctx, rdb, rt, TableAdjRIBIn, apPeer, apPeer, 65030, false, []RIBBatchMutation{
		{Withdraw: true, NLRI: NLRI{Prefix: "10.10.0.0/16", PathID: 2, HasPathID: true}},
	})
	if err != nil {
		t.Fatalf("ADD-PATH partial withdraw: %v", err)
	}
	c1, _ := FindBMPRoutesByCommunity(ctx, rdb, rt, "65030:1")
	c2, _ := FindBMPRoutesByCommunity(ctx, rdb, rt, "65030:2")
	if len(c1) != 1 || c1[0].PathID != 1 || len(c2) != 0 {
		t.Fatalf("unexpected ADD-PATH index state after partial withdraw: c1=%+v c2=%+v", c1, c2)
	}

	// 6. Global LPM across peers & Loc-RIB bestpath annotation.
	// v6Peer has no 10.10/16; apPeer has 10.10.0.0/16; v4Peer has 0.0.0.0/0. Lookup 10.10.1.5 must return ONLY 10.10.0.0/16.
	_, _ = ApplyRIBMutations(ctx, rdb, rt, TableAdjRIBIn, v4Peer, v4Peer, 65020, true, []RIBBatchMutation{
		{PostPolicy: true, NLRI: NLRI{Prefix: "0.0.0.0/0", NextHop: v4Peer}, Attrs: RouteAttrs{ASPath: []uint32{65020}}},
	})
	_, _ = ApplyRIBMutations(ctx, rdb, rt, TableLocRIB, "locrib", "", 0, false, []RIBBatchMutation{
		{NLRI: NLRI{Prefix: "10.10.0.0/16", NextHop: "192.0.2.30"}, Attrs: RouteAttrs{ASPath: []uint32{65030}}},
	})
	lpm, err := FindBMPRoutesByPrefix(ctx, rdb, rt, "10.10.1.5")
	if err != nil || len(lpm) != 1 || lpm[0].Prefix != "10.10.0.0/16" || !lpm[0].Bestpath {
		t.Fatalf("expected global LPM 10.10.0.0/16 with Bestpath=true, got %+v (%v)", lpm, err)
	}

	// 7. Dynamic UptimeSeconds on read.
	_ = rdb.HSet(ctx, redisBMPPeersPrefix+rt, "192.0.2.99", fmt.Sprintf(`{"peer_ip":"192.0.2.99","peer_asn":65099,"state":"established","established_at":%d}`, time.Now().Add(-45*time.Second).Unix())).Err()
	peers, err := GetBMPPeers(ctx, rdb, rt)
	if err != nil {
		t.Fatalf("GetBMPPeers: %v", err)
	}
	var foundDyn bool
	for _, p := range peers {
		if p.IP == "192.0.2.99" {
			foundDyn = true
			if p.UptimeSeconds < 40 {
				t.Errorf("expected dynamic UptimeSeconds >= 40, got %d", p.UptimeSeconds)
			}
		}
	}
	if !foundDyn {
		t.Errorf("missing peer 192.0.2.99")
	}

	// 8. Session fencing + stale peer reconciliation.
	_ = UpsertBMPRouterSession(ctx, rdb, rt, RouterSessionInfo{SessionID: "sess-2", LocalASN: 203038, RouterID: "192.0.2.254", ConnectedAt: time.Now().Unix()}, 30*time.Second)
	// Expire called with old owner "sess-1" must be ignored!
	_ = ExpireBMPSessionIfOwner(ctx, rdb, rt, "sess-1", 30*time.Second, true)
	if !srv.keyPresent(redisBMPSessionPrefix + rt) {
		t.Fatalf("old session owner unexpectedly deleted active session")
	}
	// ReconcileStalePeers removes sess-1 peers when sess-2 is active.
	if err := ReconcileStalePeers(ctx, rdb, rt, "sess-2"); err != nil {
		t.Fatalf("ReconcileStalePeers: %v", err)
	}
	afterReconcile, _ := GetBMPPeers(ctx, rdb, rt)
	if len(afterReconcile) != 0 {
		t.Fatalf("expected all stale sess-1 peers reconciled, got %+v", afterReconcile)
	}
	// Clean termination by current owner "sess-2" deletes session & Loc-RIB.
	_ = ExpireBMPSessionIfOwner(ctx, rdb, rt, "sess-2", 30*time.Second, true)
	if srv.keyPresent(redisBMPSessionPrefix+rt) || srv.keyPresent(redisBMPLocRIBPrefix+rt) {
		t.Fatalf("expected active owner deleteNow to clear session and Loc-RIB")
	}

	// 9. StreamBMPRoutesByPrefix, RefreshBMPSessionHeartbeat, TTL-only Expire, Loc-RIB-only IsBMPActive, canUseASNIndex, and matchQueryType.
	const rt2 = "rt-loconly"
	_ = UpsertBMPRouterSession(ctx, rdb, rt2, RouterSessionInfo{SessionID: "s-loc", ConnectedAt: time.Now().Unix()}, 30*time.Second)
	if err := RefreshBMPSessionHeartbeat(ctx, rdb, rt2, "s-loc", RouterSessionInfo{LocalASN: 65000}, 30*time.Second); err != nil {
		t.Fatalf("RefreshBMPSessionHeartbeat: %v", err)
	}
	_, _ = ApplyRIBMutations(ctx, rdb, rt2, TableLocRIB, "locrib", "", 0, false, []RIBBatchMutation{
		{NLRI: NLRI{Prefix: "198.51.100.0/24", NextHop: "192.0.2.1"}, Attrs: RouteAttrs{ASPath: []uint32{65001}}},
	})
	if !IsBMPActive(ctx, rdb, rt2) {
		t.Errorf("expected Loc-RIB-only router to report IsBMPActive=true")
	}
	var streamed []RouteInfo
	if err := StreamBMPRoutesByPrefix(ctx, rdb, rt2, "198.51.100.42", func(b []RouteInfo) error {
		streamed = append(streamed, b...)
		return nil
	}); err != nil || len(streamed) != 1 || !streamed[0].Bestpath {
		t.Fatalf("StreamBMPRoutesByPrefix Loc-RIB failed: err=%v streamed=%+v", err, streamed)
	}
	if err := ExpireBMPSessionIfOwner(ctx, rdb, rt2, "s-loc", 15*time.Second, false); err != nil {
		t.Fatalf("ExpireBMPSessionIfOwner TTL: %v", err)
	}
	if !srv.hasExpiry(redisBMPLocRIBPrefix + rt2) {
		t.Errorf("expected Loc-RIB key to have expiry set")
	}
	if canUseASNIndex("") || canUseASNIndex("65001") || canUseASNIndex("_65001|65002_") || !canUseASNIndex("^65001_65002$") {
		t.Errorf("canUseASNIndex edge cases failed")
	}
	if !matchQueryType(RouteInfo{Rejected: true}, "rejected") ||
		!matchQueryType(RouteInfo{Accepted: true}, "accepted") ||
		!matchQueryType(RouteInfo{Bestpath: true}, "bestpath") ||
		!matchQueryType(RouteInfo{}, "received") {
		t.Errorf("matchQueryType failed")
	}
	if applyCounterDelta(5, -2) != 3 || applyCounterDelta(2, -5) != 0 {
		t.Errorf("applyCounterDelta negative delta failed")
	}
}

func TestResolveBMPPeerKeyVRF(t *testing.T) {
	srv := newMockRedisServer(t)
	rdb := srv.client
	ctx := context.Background()
	const rt = "rt-vrf"

	vrfPeer := PeerInfo{
		IP:          "198.51.100.5",
		ASN:         65100,
		RD:          "214503:1",
		Description: "upstream-vrf",
		BGPID:       "198.51.100.5",
		State:       "established",
		SessionID:   "sess-vrf",
	}
	if err := UpdateBMPPeerLifecycle(ctx, rdb, rt, vrfPeer.Key(), vrfPeer); err != nil {
		t.Fatalf("UpdateBMPPeerLifecycle: %v", err)
	}
	if _, err := ApplyRIBMutations(ctx, rdb, rt, TableAdjRIBIn, vrfPeer.Key(), vrfPeer.IP, vrfPeer.ASN, false, []RIBBatchMutation{
		{NLRI: NLRI{Prefix: "203.0.113.0/24", NextHop: vrfPeer.IP}, Attrs: RouteAttrs{ASPath: []uint32{65100}, Timestamp: 1000}},
	}); err != nil {
		t.Fatalf("ApplyRIBMutations: %v", err)
	}

	if got := ResolveBMPPeerKey(ctx, rdb, rt, "198.51.100.5", ""); got != "198.51.100.5@214503:1" {
		t.Fatalf("ResolveBMPPeerKey by IP = %q, want 198.51.100.5@214503:1", got)
	}
	if got := ResolveBMPPeerKey(ctx, rdb, rt, "", "upstream-vrf"); got != "198.51.100.5@214503:1" {
		t.Fatalf("ResolveBMPPeerKey by description = %q, want 198.51.100.5@214503:1", got)
	}

	resolved := ResolveBMPPeerKey(ctx, rdb, rt, "198.51.100.5", "")
	routes, nextCur, err := GetBMPPeerRoutesPaginated(ctx, rdb, rt, resolved, "received", 0, 50)
	if err != nil || nextCur != 0 || len(routes) != 1 || routes[0].Prefix != "203.0.113.0/24" {
		t.Fatalf("GetBMPPeerRoutesPaginated(%q) = (routes=%+v, cur=%d, err=%v)", resolved, routes, nextCur, err)
	}
}
