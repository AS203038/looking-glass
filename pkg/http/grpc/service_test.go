package grpc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectinprocess"
	"github.com/AS203038/looking-glass/pkg/communities"
	"github.com/AS203038/looking-glass/pkg/errs"
	"github.com/AS203038/looking-glass/pkg/routers"
	"github.com/AS203038/looking-glass/pkg/utils"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/ssh"
	emptypb "google.golang.org/protobuf/types/known/emptypb"
)

type mockGrpcRouter struct{}

func (mockRouter mockGrpcRouter) Ping(*utils.RouterConfig, *utils.IPNet) ([]string, error) {
	return []string{"ping"}, nil
}
func (mockRouter mockGrpcRouter) Traceroute(*utils.RouterConfig, *utils.IPNet) ([]string, error) {
	return []string{"traceroute"}, nil
}
func (mockRouter mockGrpcRouter) BGPSummary(*utils.RouterConfig) ([]string, error) {
	return []string{"bgp.summary"}, nil
}
func (mockRouter mockGrpcRouter) BGPRoute(*utils.RouterConfig, *utils.IPNet) ([]string, error) {
	return []string{"bgp.route"}, nil
}
func (mockRouter mockGrpcRouter) BGPCommunity(*utils.RouterConfig, string) ([]string, error) {
	return []string{"bgp.community"}, nil
}
func (mockRouter mockGrpcRouter) BGPLargeCommunity(*utils.RouterConfig, string) ([]string, error) {
	return []string{"bgp.largecommunity"}, nil
}
func (mockRouter mockGrpcRouter) BGPASPath(*utils.RouterConfig, string) ([]string, error) {
	return []string{"bgp.aspath"}, nil
}
func (mockRouter mockGrpcRouter) BGPPeerRoutes(*utils.RouterConfig, string, string, string) ([]string, error) {
	return []string{"bgp.peer_routes"}, nil
}

type mockPoolExhaustedRouter struct {
	mockGrpcRouter
}

func (mockPoolExhaustedRouter) Ping(*utils.RouterConfig, *utils.IPNet) ([]string, error) {
	return nil, errs.PoolExhausted
}
func (mockPoolExhaustedRouter) Traceroute(*utils.RouterConfig, *utils.IPNet) ([]string, error) {
	return nil, errs.PoolExhausted
}
func (mockPoolExhaustedRouter) BGPSummary(*utils.RouterConfig) ([]string, error) {
	return nil, errs.PoolExhausted
}
func (mockPoolExhaustedRouter) BGPRoute(*utils.RouterConfig, *utils.IPNet) ([]string, error) {
	return nil, errs.PoolExhausted
}
func (mockPoolExhaustedRouter) BGPCommunity(*utils.RouterConfig, string) ([]string, error) {
	return nil, errs.PoolExhausted
}
func (mockPoolExhaustedRouter) BGPLargeCommunity(*utils.RouterConfig, string) ([]string, error) {
	return nil, errs.PoolExhausted
}
func (mockPoolExhaustedRouter) BGPASPath(*utils.RouterConfig, string) ([]string, error) {
	return nil, errs.PoolExhausted
}
func (mockPoolExhaustedRouter) BGPPeerRoutes(*utils.RouterConfig, string, string, string) ([]string, error) {
	return nil, errs.PoolExhausted
}

// TestLookingGlassService verifies ConnectRPC services end-to-end.
func TestLookingGlassService(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	defer listener.Close()

	addr := listener.Addr().String()

	config := &ssh.ServerConfig{
		NoClientAuth: true,
	}
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatalf("failed to create signer: %v", err)
	}
	config.AddHostKey(signer)

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					if newChan.ChannelType() != "session" {
						newChan.Reject(ssh.UnknownChannelType, "unknown channel type")
						continue
					}
					ch, reqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func(channel ssh.Channel, requests <-chan *ssh.Request) {
						defer channel.Close()
						for req := range requests {
							switch req.Type {
							case "exec":
								req.Reply(true, nil)
								channel.Write([]byte("mock output\n"))
								exitStatus := []byte{0, 0, 0, 0}
								channel.SendRequest("exit-status", false, exitStatus)
								return
							default:
								req.Reply(true, nil)
							}
						}
					}(ch, reqs)
				}
			}()
		}
	}()

	redisLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock RESP Redis server: %v", err)
	}
	defer redisLn.Close()

	var cacheMap = make(map[string]string)
	var cacheMu sync.Mutex

	go func() {
		for {
			conn, err := redisLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 2048)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					req := string(buf[:n])
					lowerReq := strings.ToLower(req)

					if strings.Contains(lowerReq, "setinfo") {
						c.Write([]byte("+OK\r\n+OK\r\n"))
					} else if strings.Contains(lowerReq, "hello") {
						c.Write([]byte("%1\r\n$5\r\nproto\r\n:2\r\n"))
					} else if strings.Contains(lowerReq, "hlen") {
						if strings.Contains(lowerReq, "test-router") {
							c.Write([]byte(":1\r\n"))
						} else {
							c.Write([]byte(":0\r\n"))
						}
					} else if strings.Contains(lowerReq, "sscan") {
						c.Write([]byte("*2\r\n$1\r\n0\r\n*1\r\n$19\r\n10.0.0.2:1.1.1.0/24\r\n"))
					} else if strings.Contains(lowerReq, "smembers") || strings.Contains(lowerReq, "sinter") {
						c.Write([]byte("*1\r\n$19\r\n10.0.0.2:1.1.1.0/24\r\n"))
					} else if strings.Contains(lowerReq, "zcard") {
						c.Write([]byte(":1\r\n"))
					} else if strings.Contains(lowerReq, "zrange") {
						routeJSON := `{"prefix":"1.1.1.0/24","as_path":[65001,65002,203038],"next_hop":"10.0.0.2","origin":"igp","med":10,"local_pref":200,"communities":["65000:100"],"large_communities":[],"peer_ip":"10.0.0.2","peer_asn":65001,"timestamp":1700000000,"bestpath":true}`
						c.Write([]byte("*1\r\n$" + strconv.Itoa(len(routeJSON)) + "\r\n" + routeJSON + "\r\n"))
					} else if strings.Contains(lowerReq, "hscan") {
						routeJSON := `{"prefix":"1.1.1.0/24","as_path":[65001,65002,203038],"next_hop":"10.0.0.2","origin":"igp","med":10,"local_pref":200,"communities":["65000:100"],"large_communities":[],"peer_ip":"10.0.0.2","peer_asn":65001,"timestamp":1700000000,"bestpath":true}`
						c.Write([]byte("*2\r\n$1\r\n0\r\n*2\r\n$10\r\n1.1.1.0/24\r\n$" + strconv.Itoa(len(routeJSON)) + "\r\n" + routeJSON + "\r\n"))
					} else if strings.Contains(lowerReq, "hgetall") {
						if strings.Contains(lowerReq, "lg:bmp:peers:") {
							peerJSON := `{"peer_ip":"10.0.0.2","peer_asn":65001,"description":"transit-a","state":"established","state_detail":"up","address_family":"ipv4-unicast","uptime_seconds":123456,"bgp_id":"10.0.0.2","timestamp":1700000000,"prefixes_received":100,"prefixes_accepted":90,"prefixes_sent":50}`
							c.Write([]byte("*2\r\n$8\r\n10.0.0.2\r\n$" + strconv.Itoa(len(peerJSON)) + "\r\n" + peerJSON + "\r\n"))
						} else {
							routeJSON := `{"prefix":"1.1.1.0/24","as_path":[65001,65002,203038],"next_hop":"10.0.0.2","origin":"igp","med":10,"local_pref":200,"communities":["65000:100"],"large_communities":[],"peer_ip":"10.0.0.2","peer_asn":65001,"timestamp":1700000000,"bestpath":true}`
							c.Write([]byte("*2\r\n$10\r\n1.1.1.0/24\r\n$" + strconv.Itoa(len(routeJSON)) + "\r\n" + routeJSON + "\r\n"))
						}
					} else if strings.Contains(lowerReq, "hmget") {
						parts := strings.Split(req, "\r\n")
						count := 0
						if len(parts) > 0 && strings.HasPrefix(parts[0], "*") {
							n, err := strconv.Atoi(parts[0][1:])
							if err == nil {
								count = n - 2
							}
						}
						if count <= 0 {
							count = 1
						}
						var sb strings.Builder
						sb.WriteString("*" + strconv.Itoa(count) + "\r\n")
						routeJSON := `{"prefix":"1.1.1.0/24","as_path":[65001,65002,203038],"next_hop":"10.0.0.2","origin":"igp","med":10,"local_pref":200,"communities":["65000:100"],"large_communities":[],"peer_ip":"10.0.0.2","peer_asn":65001,"timestamp":1700000000,"bestpath":true}`
						sb.WriteString("$" + strconv.Itoa(len(routeJSON)) + "\r\n" + routeJSON + "\r\n")
						for i := 1; i < count; i++ {
							sb.WriteString("$-1\r\n")
						}
						c.Write([]byte(sb.String()))
					} else if strings.Contains(lowerReq, "get") {
						parts := strings.Split(req, "\r\n")
						key := ""
						for idx, p := range parts {
							if strings.ToLower(p) == "get" && idx+2 < len(parts) {
								key = parts[idx+2]
								break
							}
						}
						if strings.HasPrefix(key, "lg:bmp:session:") {
							sessJSON := `{"session_id":"s1","local_asn":203038,"router_id":"192.0.2.254"}`
							c.Write([]byte("$" + strconv.Itoa(len(sessJSON)) + "\r\n" + sessJSON + "\r\n"))
						} else {
							cacheMu.Lock()
							val, ok := cacheMap[key]
							cacheMu.Unlock()
							if ok {
								c.Write([]byte("$" + strconv.Itoa(len(val)) + "\r\n" + val + "\r\n"))
							} else {
								c.Write([]byte("$-1\r\n"))
							}
						}
					} else if strings.Contains(lowerReq, "set") {
						parts := strings.Split(req, "\r\n")
						key := ""
						val := ""
						for idx, p := range parts {
							if strings.ToLower(p) == "set" && idx+4 < len(parts) {
								key = parts[idx+2]
								val = parts[idx+4]
								break
							}
						}
						cacheMu.Lock()
						cacheMap[key] = val
						cacheMu.Unlock()
						c.Write([]byte("+OK\r\n"))
					} else {
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{
		Addr:     redisLn.Addr().String(),
		Protocol: 2,
	})
	defer client.Close()

	SetRedis(client)
	SetRPCCache(client, 1*time.Minute)
	defer SetRedis(nil)
	defer SetRPCCache(nil, 0)

	ri := &utils.RouterInstance{
		Config: &utils.RouterConfig{
			Name:        "test-router",
			Hostname:    addr,
			Username:    "test",
			SSHPoolSize: 0,
		},
		Router:      mockGrpcRouter{},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}

	riFailed := &utils.RouterInstance{
		Config: &utils.RouterConfig{
			Name:        "failed-router",
			Hostname:    "127.0.0.1:1",
			Username:    "test",
			SSHPoolSize: 0,
		},
		Router:      mockGrpcRouter{},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}

	riSSH := &utils.RouterInstance{
		Config: &utils.RouterConfig{
			Name:        "test-ssh-router",
			Hostname:    addr,
			Username:    "test",
			SSHPoolSize: 0,
		},
		Router:      mockGrpcRouter{},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}

	riExhausted := &utils.RouterInstance{
		Config: &utils.RouterConfig{
			Name:        "exhausted-router",
			Hostname:    addr,
			Username:    "test",
			SSHPoolSize: 0,
		},
		Router:      mockPoolExhaustedRouter{},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}

	rts := utils.RouterMap{ri, riFailed, riSSH, riExhausted}
	srv := NewLookingGlassService(context.Background(), rts)
	server := newServer(srv)
	cli := lookingglassconnect.NewLookingGlassServiceClient(
		connect.NewClient(connectinprocess.New(server)),
	)
	ctx := context.Background()

	infoResp, err := cli.GetInfo(ctx, &emptypb.Empty{})
	if err != nil {
		t.Fatalf("GetInfo failed: %v", err)
	}
	if infoResp.Version == "" {
		t.Errorf("empty version in GetInfo response")
	}

	rResp, err := cli.GetRouters(ctx, &pb.GetRoutersRequest{Limit: 10, PageToken: 1})
	if err != nil {
		t.Fatalf("GetRouters failed: %v", err)
	}
	if len(rResp.Routers) != 4 {
		t.Errorf("unexpected router catalog count: %d", len(rResp.Routers))
	}

	verifyCacheHit := func(t *testing.T, reqFunc func() (string, string, error)) {
		res1, cache1, err1 := reqFunc()
		if err1 != nil {
			t.Fatalf("initial request failed: %v", err1)
		}
		if cache1 == "HIT" {
			t.Errorf("expected cache MISS on first call")
		}

		res2, cache2, err2 := reqFunc()
		if err2 != nil {
			t.Fatalf("subsequent request failed: %v", err2)
		}
		if cache2 != "HIT" {
			t.Errorf("expected cache HIT on second call")
		}
		if res1 != res2 {
			t.Errorf("mismatched results on cache hit: %q vs %q", res1, res2)
		}
	}

	verifyCacheHit(t, func() (string, string, error) {
		callCtx, info := connect.NewClientContext(ctx)
		resp, err := cli.Ping(callCtx, &pb.PingRequest{RouterId: 1, Target: "1.1.1.1"})
		if err != nil {
			return "", "", err
		}
		return string(resp.Result), info.ResponseHeader().Get("X-Cache"), nil
	})

	verifyCacheHit(t, func() (string, string, error) {
		callCtx, info := connect.NewClientContext(ctx)
		resp, err := cli.Traceroute(callCtx, &pb.TracerouteRequest{RouterId: 1, Target: "1.1.1.1"})
		if err != nil {
			return "", "", err
		}
		return string(resp.Result), info.ResponseHeader().Get("X-Cache"), nil
	})

	verifyCacheHit(t, func() (string, string, error) {
		callCtx, info := connect.NewClientContext(ctx)
		resp, err := cli.BGPSummary(callCtx, &pb.BGPSummaryRequest{RouterId: 1})
		if err != nil {
			return "", "", err
		}
		if resp.GetParsed().GetLocalAsn() != 203038 || resp.GetParsed().GetRouterId() != "192.0.2.254" {
			t.Errorf("BGPSummary BMP session metadata = (%d, %q), want (203038, 192.0.2.254)",
				resp.GetParsed().GetLocalAsn(), resp.GetParsed().GetRouterId())
		}
		if peers := resp.GetParsed().GetPeers(); len(peers) != 1 ||
			peers[0].GetDescription() != "transit-a" ||
			peers[0].GetStateDetail() != "up" ||
			peers[0].GetPrefixesSent() != 50 ||
			peers[0].GetAddressFamily() != "ipv4-unicast" {
			t.Errorf("BGPSummary BMP peer fields mismatch: %+v", peers)
		}
		return string(resp.Result), info.ResponseHeader().Get("X-Cache"), nil
	})

	verifyCacheHit(t, func() (string, string, error) {
		callCtx, info := connect.NewClientContext(ctx)
		resp, err := cli.BGPRoute(callCtx, &pb.BGPRouteRequest{RouterId: 1, Target: "1.1.1.1"})
		if err != nil {
			return "", "", err
		}
		if paths := resp.GetParsed().GetPaths(); len(paths) != 1 ||
			paths[0].GetOrigin() != "igp" ||
			paths[0].GetMed() != 10 ||
			paths[0].GetLocalPref() != 200 ||
			!paths[0].GetBest() ||
			paths[0].GetPeerAsn() != 65001 ||
			paths[0].GetPeerIp() != "10.0.0.2" ||
			paths[0].GetAgeSeconds() == 0 {
			t.Errorf("BGPRoute BMP path fields mismatch: %+v", paths)
		}
		return string(resp.Result), info.ResponseHeader().Get("X-Cache"), nil
	})

	verifyCacheHit(t, func() (string, string, error) {
		callCtx, info := connect.NewClientContext(ctx)
		resp, err := cli.BGPCommunity(callCtx, &pb.BGPCommunityRequest{
			RouterId:  1,
			Community: &pb.BGPCommunity{Asn: 65000, Value: 100},
		})
		if err != nil {
			return "", "", err
		}
		return string(resp.Result), info.ResponseHeader().Get("X-Cache"), nil
	})

	verifyCacheHit(t, func() (string, string, error) {
		callCtx, info := connect.NewClientContext(ctx)
		resp, err := cli.BGPLargeCommunity(callCtx, &pb.BGPLargeCommunityRequest{
			RouterId: 1,
			Community: &pb.BGPLargeCommunity{
				GlobalAdmin: 65000,
				LocalData1:  100,
				LocalData2:  200,
			},
		})
		if err != nil {
			return "", "", err
		}
		return string(resp.Result), info.ResponseHeader().Get("X-Cache"), nil
	})

	verifyCacheHit(t, func() (string, string, error) {
		callCtx, info := connect.NewClientContext(ctx)
		resp, err := cli.BGPASPath(callCtx, &pb.BGPASPathRequest{RouterId: 1, Pattern: "203038"})
		if err != nil {
			return "", "", err
		}
		return string(resp.Result), info.ResponseHeader().Get("X-Cache"), nil
	})

	verifyCacheHit(t, func() (string, string, error) {
		callCtx, info := connect.NewClientContext(ctx)
		resp, err := cli.BGPPeerRoutes(callCtx, &pb.BGPPeerRoutesRequest{
			RouterId:  1,
			PeerIp:    "192.0.2.1",
			PeerName:  "peer_1",
			QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
		})
		if err != nil {
			return "", "", err
		}
		return string(resp.Result), info.ResponseHeader().Get("X-Cache"), nil
	})

	_, err = cli.BGPSummary(ctx, &pb.BGPSummaryRequest{RouterId: 3})
	if err != nil {
		t.Errorf("BGPSummary SSH failed: %v", err)
	}
	_, err = cli.BGPRoute(ctx, &pb.BGPRouteRequest{RouterId: 3, Target: "1.1.1.1"})
	if err != nil {
		t.Errorf("BGPRoute SSH failed: %v", err)
	}
	_, err = cli.BGPCommunity(ctx, &pb.BGPCommunityRequest{
		RouterId:  3,
		Community: &pb.BGPCommunity{Asn: 65000, Value: 100},
	})
	if err != nil {
		t.Errorf("BGPCommunity SSH failed: %v", err)
	}
	_, err = cli.BGPLargeCommunity(ctx, &pb.BGPLargeCommunityRequest{
		RouterId:  3,
		Community: &pb.BGPLargeCommunity{GlobalAdmin: 65000, LocalData1: 100, LocalData2: 100},
	})
	if err != nil {
		t.Errorf("BGPLargeCommunity SSH failed: %v", err)
	}
	_, err = cli.BGPASPath(ctx, &pb.BGPASPathRequest{RouterId: 3, Pattern: "203038"})
	if err != nil {
		t.Errorf("BGPASPath SSH failed: %v", err)
	}
	_, err = cli.BGPPeerRoutes(ctx, &pb.BGPPeerRoutesRequest{
		RouterId:  3,
		PeerIp:    "1.1.1.1",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
	})
	if err != nil {
		t.Errorf("BGPPeerRoutes SSH failed: %v", err)
	}

	_, err = cli.BGPCommunity(ctx, &pb.BGPCommunityRequest{
		RouterId:  1,
		Community: &pb.BGPCommunity{Asn: 100000, Value: 100},
	})
	if err == nil {
		t.Errorf("expected error for malformed community")
	}

	_, err = cli.BGPPeerRoutes(ctx, &pb.BGPPeerRoutesRequest{
		RouterId: 1,
		PeerIp:   "invalid-peer-ip",
	})
	if err == nil {
		t.Errorf("expected error for malformed peer IP")
	}

	_, err = cli.BGPASPath(ctx, &pb.BGPASPathRequest{RouterId: 1, Pattern: "invalid-char-!"})
	if err == nil {
		t.Errorf("expected error for malformed ASPath pattern")
	}

	_, err = cli.Ping(ctx, &pb.PingRequest{RouterId: 99, Target: "1.1.1.1"})
	if err == nil {
		t.Errorf("expected error for non-existent router ID")
	}

	_, err = cli.Ping(ctx, &pb.PingRequest{RouterId: 1, Target: "invalid-target-ip"})
	if err == nil {
		t.Errorf("expected error for invalid target on Ping")
	}

	_, err = cli.Traceroute(ctx, &pb.TracerouteRequest{RouterId: 1, Target: "invalid-target-ip"})
	if err == nil {
		t.Errorf("expected error for invalid target on Traceroute")
	}

	_, err = cli.BGPRoute(ctx, &pb.BGPRouteRequest{RouterId: 1, Target: "invalid-target-ip"})
	if err == nil {
		t.Errorf("expected error for invalid target on BGPRoute")
	}

	assertExecFailure := func(err error) {
		if err == nil {
			t.Errorf("expected execution error, got nil")
		}
		if !errors.Is(err, errs.ExecFailed) && !errors.Is(err, errs.ConnectionFailed) {
			t.Errorf("unexpected error kind: %v", err)
		}
	}

	_, err = cli.Ping(ctx, &pb.PingRequest{RouterId: 2, Target: "1.1.1.1"})
	assertExecFailure(err)

	_, err = cli.Traceroute(ctx, &pb.TracerouteRequest{RouterId: 2, Target: "1.1.1.1"})
	assertExecFailure(err)

	_, err = cli.BGPSummary(ctx, &pb.BGPSummaryRequest{RouterId: 2})
	assertExecFailure(err)

	_, err = cli.BGPRoute(ctx, &pb.BGPRouteRequest{RouterId: 2, Target: "1.1.1.1"})
	assertExecFailure(err)

	_, err = cli.BGPCommunity(ctx, &pb.BGPCommunityRequest{
		RouterId:  2,
		Community: &pb.BGPCommunity{Asn: 65000, Value: 100},
	})
	assertExecFailure(err)

	_, err = cli.BGPLargeCommunity(ctx, &pb.BGPLargeCommunityRequest{
		RouterId:  2,
		Community: &pb.BGPLargeCommunity{GlobalAdmin: 65000, LocalData1: 100, LocalData2: 100},
	})
	assertExecFailure(err)

	_, err = cli.BGPASPath(ctx, &pb.BGPASPathRequest{RouterId: 2, Pattern: "203038"})
	assertExecFailure(err)

	_, err = cli.BGPPeerRoutes(ctx, &pb.BGPPeerRoutesRequest{
		RouterId:  2,
		PeerIp:    "1.1.1.1",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
	})
	assertExecFailure(err)

	assertPoolExhausted := func(err error) {
		if err == nil {
			t.Errorf("expected PoolExhausted error, got nil")
		}
		if !strings.Contains(err.Error(), "resource_exhausted") {
			t.Errorf("expected resource_exhausted, got: %v", err)
		}
	}

	_, err = cli.Ping(ctx, &pb.PingRequest{RouterId: 4, Target: "1.1.1.1"})
	assertPoolExhausted(err)

	_, err = cli.Traceroute(ctx, &pb.TracerouteRequest{RouterId: 4, Target: "1.1.1.1"})
	assertPoolExhausted(err)

	_, err = cli.BGPSummary(ctx, &pb.BGPSummaryRequest{RouterId: 4})
	assertPoolExhausted(err)

	_, err = cli.BGPRoute(ctx, &pb.BGPRouteRequest{RouterId: 4, Target: "1.1.1.1"})
	assertPoolExhausted(err)

	_, err = cli.BGPCommunity(ctx, &pb.BGPCommunityRequest{
		RouterId:  4,
		Community: &pb.BGPCommunity{Asn: 65000, Value: 100},
	})
	assertPoolExhausted(err)

	_, err = cli.BGPLargeCommunity(ctx, &pb.BGPLargeCommunityRequest{
		RouterId:  4,
		Community: &pb.BGPLargeCommunity{GlobalAdmin: 65000, LocalData1: 100, LocalData2: 100},
	})
	assertPoolExhausted(err)

	_, err = cli.BGPASPath(ctx, &pb.BGPASPathRequest{RouterId: 4, Pattern: "203038"})
	assertPoolExhausted(err)

	_, err = cli.BGPPeerRoutes(ctx, &pb.BGPPeerRoutesRequest{
		RouterId:  4,
		PeerIp:    "1.1.1.1",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
	})
	assertPoolExhausted(err)

	// Test that querying for REJECTED routes on a BMP-active router returns successfully with empty routes and never falls back to SSH
	respRejected, err := cli.BGPPeerRoutes(ctx, &pb.BGPPeerRoutesRequest{
		RouterId:  1,
		PeerIp:    "192.0.2.1",
		PeerName:  "peer_1",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_REJECTED,
	})
	if err != nil {
		t.Errorf("expected success for REJECTED routes under BMP, got error: %v", err)
	} else if len(respRejected.Parsed.Paths) != 0 {
		t.Errorf("expected 0 rejected routes under BMP, got %d", len(respRejected.Parsed.Paths))
	}

	_, err = cli.GetRouters(ctx, &pb.GetRoutersRequest{Limit: 0, PageToken: 0})
	if err != nil {
		t.Errorf("expected success on invalid limit/page GetRouters, got %v", err)
	}
	_, err = cli.GetRouters(ctx, &pb.GetRoutersRequest{Limit: 10, PageToken: 99})
	if err != nil {
		t.Errorf("expected success on page token out of bounds GetRouters, got %v", err)
	}
}

// startExecRecorder starts an SSH server that answers each exec request and sends its command to cmds.
func startExecRecorder(t *testing.T, cmds chan<- string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer ch.Close()
						for req := range chReqs {
							req.Reply(true, nil)
							if req.Type == "exec" {
								var payload struct{ Command string }
								_ = ssh.Unmarshal(req.Payload, &payload)
								cmds <- payload.Command
								ch.Write([]byte("output\n"))
								ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								return
							}
						}
					}()
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// startRESPRecorder starts a Redis stand-in that sends each request to reqs. BMP is active for routers named bmp-*, with no routes.
func startRESPRecorder(t *testing.T, reqs chan<- string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 4096)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					req := strings.ToLower(string(buf[:n]))
					reqs <- req
					switch {
					case strings.Contains(req, "hello"):
						c.Write([]byte("-ERR unknown command\r\n"))
					case strings.Contains(req, "setinfo"):
						c.Write([]byte("+OK\r\n+OK\r\n"))
					case strings.Contains(req, "hlen") && strings.Contains(req, "bmp-"):
						c.Write([]byte(":1\r\n"))
					case strings.Contains(req, "hlen"):
						c.Write([]byte(":0\r\n"))
					case strings.Contains(req, "hgetall"):
						c.Write([]byte("*0\r\n"))
					case strings.Contains(req, "hscan"):
						c.Write([]byte("*2\r\n$1\r\n0\r\n*0\r\n"))
					case strings.Contains(req, "get"):
						c.Write([]byte("$-1\r\n"))
					default:
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

// A link-local peer from a Junos BGP summary keeps its interface up to the router command, also on a BMP router.
func TestBGPPeerRoutesLinkLocalPeer(t *testing.T) {
	cmds := make(chan string, 8)
	reqs := make(chan string, 256)
	client := redis.NewClient(&redis.Options{Addr: startRESPRecorder(t, reqs), Protocol: 2})
	defer client.Close()
	SetRedis(client)
	SetRPCCache(client, time.Minute)
	defer SetRedis(nil)
	defer SetRPCCache(nil, 0)

	addr := startExecRecorder(t, cmds)
	router := func(name string) *utils.RouterInstance {
		return &utils.RouterInstance{
			Config:      &utils.RouterConfig{Name: name, Hostname: addr, Username: "test"},
			Router:      routers.Get("juniper_junos"),
			HealthCheck: &utils.HealthCheck{Healthy: true},
		}
	}
	server := connect.NewServer()
	lookingglassconnect.RegisterLookingGlassServiceHandler(server,
		NewLookingGlassService(context.Background(), utils.RouterMap{router("ssh-router"), router("bmp-router")}))
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(connectinprocess.New(server)))
	ask := func(routerID int64, peer string) error {
		_, err := cli.BGPPeerRoutes(context.Background(), &pb.BGPPeerRoutesRequest{
			RouterId: routerID, PeerIp: peer, QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
		})
		return err
	}
	const scoped = "fe80::5a86:70ff:fe78:e0d5%et-0/0/1:0.0"

	for _, peer := range []string{scoped, "192.0.2.1"} {
		if err := ask(1, peer); err != nil {
			t.Fatalf("BGPPeerRoutes(%q): %v", peer, err)
		}
		select {
		case got := <-cmds:
			if want := "show route receive-protocol bgp " + peer + " detail"; got != want {
				t.Errorf("command %q, want %q", got, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no router command for %q", peer)
		}
	}

	// The interface goes unquoted into the router command, and only a link-local address has one.
	for _, peer := range []string{
		"fe80::1%et-0/0/1;show configuration",
		"fe80::1%et 0",
		`fe80::1%"x"`,
		"fe80::1%",
		"2001:db8::1%et-0/0/1:0.0",
		"192.0.2.1%eth0",
		"::ffff:169.254.1.2%eth0",
	} {
		if err := ask(1, peer); !errors.Is(err, errs.IPInvalid) {
			t.Errorf("BGPPeerRoutes(%q) = %v, want %v", peer, err, errs.IPInvalid)
		}
	}
	select {
	case got := <-cmds:
		t.Errorf("router got command %q for a rejected peer", got)
	default:
	}

	// BMP has no interface in its key, so it cannot select the peer: a scoped peer goes to the router.
	for len(reqs) > 0 {
		<-reqs
	}
	if err := ask(2, scoped); err != nil {
		t.Fatalf("BGPPeerRoutes(%q) on a BMP router: %v", scoped, err)
	}
	select {
	case got := <-cmds:
		if want := "show route receive-protocol bgp " + scoped + " detail"; got != want {
			t.Errorf("command %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Errorf("no router command for %q on a BMP router", scoped)
	}
	for len(reqs) > 0 {
		if req := <-reqs; strings.Contains(req, "hscan") || strings.Contains(req, "hgetall") {
			t.Errorf("BMP lookup for a scoped peer: %q", req)
		}
	}

	// A peer without an interface stays on BMP.
	const unscoped = "fe80::5a86:70ff:fe78:e0d5"
	if err := ask(2, unscoped); err != nil {
		t.Fatalf("BGPPeerRoutes(%q) on a BMP router: %v", unscoped, err)
	}
	select {
	case got := <-cmds:
		t.Errorf("router got command %q for a peer on BMP", got)
	default:
	}
	ribKey := "\r\nlg:bmp:rib:bmp-router:" + unscoped + "\r\n"
	for found := false; !found; {
		select {
		case req := <-reqs:
			found = strings.Contains(req, "hscan") && strings.Contains(req, ribKey)
		default:
			t.Fatalf("BMP lookup did not use the key %q", strings.TrimSpace(ribKey))
		}
	}
}

// TestBGPPeerRoutesCommandNeedsPeerOperand verifies that a router command does not run with an empty peer address or name.
func TestBGPPeerRoutesCommandNeedsPeerOperand(t *testing.T) {
	cmds := make(chan string, 8)
	addr := startExecRecorder(t, cmds)
	router := func(name, kind string) *utils.RouterInstance {
		return &utils.RouterInstance{
			Config:      &utils.RouterConfig{Name: name, Hostname: addr, Username: "test"},
			Router:      routers.Get(kind),
			HealthCheck: &utils.HealthCheck{Healthy: true},
		}
	}
	server := newServer(NewLookingGlassService(context.Background(), utils.RouterMap{router("ros", "mikrotik_routeros"), router("bird", "bird")}))
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(connectinprocess.New(server)))

	for _, tc := range []struct {
		name     string
		routerID int64
		peerIP   string
		peerName string
		qType    pb.PeerRouteQueryType
		want     error
	}{
		{"routeros advertised by address", 1, "192.0.2.1", "", pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ADVERTISED, errs.PeerNameRequired},
		{"routeros received by name", 1, "", "peer1", pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED, errs.PeerIPRequired},
		{"bird received by address", 2, "192.0.2.1", "", pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED, errs.PeerNameRequired},
	} {
		_, err := cli.BGPPeerRoutes(context.Background(), &pb.BGPPeerRoutesRequest{
			RouterId: tc.routerID, PeerIp: tc.peerIP, PeerName: tc.peerName, QueryType: tc.qType,
		})
		if !errors.Is(err, tc.want) || connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: BGPPeerRoutes = %v (code %v), want %v (code %v)", tc.name, err, connect.CodeOf(err), tc.want, connect.CodeInvalidArgument)
		}
	}
	select {
	case got := <-cmds:
		t.Errorf("router got command %q with an empty peer operand", got)
	default:
	}

	_, err := cli.BGPPeerRoutes(context.Background(), &pb.BGPPeerRoutesRequest{
		RouterId: 1, PeerName: "peer1", QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ADVERTISED,
	})
	if err != nil {
		t.Fatalf("BGPPeerRoutes(advertised, peer1): %v", err)
	}
	select {
	case got := <-cmds:
		if want := `/routing bgp advertisements print detail where peer~"peer1"`; got != want {
			t.Errorf("command %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no router command for advertised peer1")
	}
}

// TestBGPPeerRoutesAristaEOSFamilySelection verifies Arista EOS executes only the peer IP family command and rejects name-only queries.
func TestBGPPeerRoutesAristaEOSFamilySelection(t *testing.T) {
	cmds := make(chan string, 8)
	addr := startExecRecorder(t, cmds)
	ri := &utils.RouterInstance{
		Config: &utils.RouterConfig{
			Name:     "rt3.sto1.se",
			Hostname: addr,
			Username: "test",
			VRF:      "PROUD-BEAVER",
		},
		Router:      routers.Get("arista_eos"),
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}
	server := newServer(NewLookingGlassService(context.Background(), utils.RouterMap{ri}))
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(connectinprocess.New(server)))

	if _, err := cli.BGPPeerRoutes(context.Background(), &pb.BGPPeerRoutesRequest{
		RouterId:  1,
		PeerIp:    "10.19.0.14",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
	}); err != nil {
		t.Fatalf("BGPPeerRoutes(10.19.0.14): %v", err)
	}
	select {
	case got := <-cmds:
		want := "show ip bgp neighbors 10.19.0.14 received-routes detail vrf PROUD-BEAVER"
		if got != want {
			t.Errorf("command = %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for IPv4 command")
	}
	select {
	case extra := <-cmds:
		t.Errorf("unexpected extra command for IPv4 peer: %q", extra)
	default:
	}

	if _, err := cli.BGPPeerRoutes(context.Background(), &pb.BGPPeerRoutesRequest{
		RouterId:  1,
		PeerIp:    "2001:db8::1",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
	}); err != nil {
		t.Fatalf("BGPPeerRoutes(2001:db8::1): %v", err)
	}
	select {
	case got := <-cmds:
		want := "show ipv6 bgp neighbors 2001:db8::1 received-routes detail vrf PROUD-BEAVER"
		if got != want {
			t.Errorf("command = %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for IPv6 command")
	}
	select {
	case extra := <-cmds:
		t.Errorf("unexpected extra command for IPv6 peer: %q", extra)
	default:
	}

	_, err := cli.BGPPeerRoutes(context.Background(), &pb.BGPPeerRoutesRequest{
		RouterId:  1,
		PeerName:  "UPSTREAM",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
	})
	if !errors.Is(err, errs.PeerIPRequired) || connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("BGPPeerRoutes(UPSTREAM) = %v (code %v), want PeerIPRequired (InvalidArgument)", err, connect.CodeOf(err))
	}
	select {
	case extra := <-cmds:
		t.Errorf("unexpected command for name-only query: %q", extra)
	default:
	}
}

// TestBGPPeerRoutesBMPPagination verifies BGPPeerRoutes propagates HScan cursors into NextPageToken and clears it on completion.
func TestBGPPeerRoutesBMPPagination(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	routeJSON := `{"prefix":"192.0.2.0/24","as_path":[65001],"next_hop":"10.0.0.2","accepted":true}`
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 4096)
				for {
					n, err := c.Read(buf)
					if err != nil {
						return
					}
					req := string(buf[:n])
					lower := strings.ToLower(req)
					switch {
					case strings.Contains(lower, "hello"):
						c.Write([]byte("-ERR unknown command\r\n"))
					case strings.Contains(lower, "setinfo"):
						c.Write([]byte("+OK\r\n+OK\r\n"))
					case strings.Contains(lower, "hlen"):
						c.Write([]byte(":1\r\n"))
					case strings.Contains(lower, "hscan"):
						cursor := "0"
						if strings.Contains(req, "\r\n$1\r\n0\r\n") {
							cursor = "77"
						}
						c.Write([]byte("*2\r\n$" + strconv.Itoa(len(cursor)) + "\r\n" + cursor + "\r\n*2\r\n$12\r\n192.0.2.0/24\r\n$" + strconv.Itoa(len(routeJSON)) + "\r\n" + routeJSON + "\r\n"))
					case strings.Contains(lower, "get"):
						c.Write([]byte("$-1\r\n"))
					default:
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{Addr: ln.Addr().String(), Protocol: 2})
	defer client.Close()
	SetRPCCache(client, 0)
	defer SetRPCCache(nil, 0)

	server := newServer(NewLookingGlassService(context.Background(), utils.RouterMap{
		&utils.RouterInstance{
			Config:      &utils.RouterConfig{Name: "bmp-paginated"},
			HealthCheck: &utils.HealthCheck{Healthy: true},
		},
	}))
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(connectinprocess.New(server)))

	page1, err := cli.BGPPeerRoutes(context.Background(), &pb.BGPPeerRoutesRequest{
		RouterId:  1,
		PeerIp:    "10.0.0.2",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("page1: %v", err)
	}
	if page1.GetNextPageToken() != "77" || len(page1.GetParsed().GetPaths()) != 1 {
		t.Fatalf("page1 NextPageToken=%q paths=%d, want 77 and 1", page1.GetNextPageToken(), len(page1.GetParsed().GetPaths()))
	}

	page2, err := cli.BGPPeerRoutes(context.Background(), &pb.BGPPeerRoutesRequest{
		RouterId:  1,
		PeerIp:    "10.0.0.2",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
		Limit:     10,
		PageToken: page1.GetNextPageToken(),
	})
	if err != nil {
		t.Fatalf("page2: %v", err)
	}
	if page2.GetNextPageToken() != "" || len(page2.GetParsed().GetPaths()) != 1 {
		t.Fatalf("page2 NextPageToken=%q paths=%d, want empty and 1", page2.GetNextPageToken(), len(page2.GetParsed().GetPaths()))
	}
}

// TestCommunitiesRPCsAndRouteEnrichment verifies ListCommunityDefinitions
// and automatic BGPPaths.community_metadata enrichment on path-returning RPCs.
func TestCommunitiesRPCsAndRouteEnrichment(t *testing.T) {
	dir := t.TempDir()
	yamlDoc := `
autonomous-system-id: 203038
contact:
  - email-address: "noc@as203038.net"
    organization: "AS203038"
large:
  - name: "IX-LOC"
    category: "informational"
    description: "Route learned at IX"
    global-admin: 203038
    local-data-part-1:
      field:
        - name: "Type"
          pattern: "1"
          description: "IX"
    local-data-part-2:
      field:
        - name: "City"
          pattern: "100"
          description: "Frankfurt"
`
	if err := os.WriteFile(filepath.Join(dir, "as203038.yaml"), []byte(yamlDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	res := communities.NewResolver(communities.Options{
		Enabled:       true,
		LocalDir:      dir,
		WellKnownIANA: true,
	}, nil)
	SetCommunityResolver(res)
	defer SetCommunityResolver(nil)

	server := newServer(NewLookingGlassService(context.Background(), utils.RouterMap{}))
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(connectinprocess.New(server)))

	listResp, err := cli.ListCommunityDefinitions(context.Background(), &pb.ListCommunityDefinitionsRequest{
		Query: "Frankfurt",
		Limit: 10,
	})
	if err != nil {
		t.Fatalf("ListCommunityDefinitions: %v", err)
	}
	if len(listResp.GetDefinitions()) != 1 || listResp.GetDefinitions()[0].GetPatternExample() != "203038:1:100" {
		t.Errorf("unexpected ListCommunityDefinitions: %+v", listResp.GetDefinitions())
	}

	bp := &pb.BGPPaths{
		Paths: []*pb.BGPPath{
			{
				Prefix:           "203.0.113.0/24",
				Communities:      []string{"65535:666", "65535:65281", "64499:1"},
				LargeCommunities: []string{"203038:1:100"},
			},
		},
	}
	enrichBGPPaths(context.Background(), bp)
	if bp.GetCommunityMetadata()["65535:666"].GetDisplayLabel() != "BLACKHOLE" {
		t.Errorf("missing BLACKHOLE metadata: %+v", bp.GetCommunityMetadata())
	}
	if bp.GetCommunityMetadata()["65535:65281"].GetDisplayLabel() != "NO_EXPORT" {
		t.Errorf("missing NO_EXPORT metadata: %+v", bp.GetCommunityMetadata())
	}
	if bp.GetCommunityMetadata()["203038:1:100"].GetDisplayLabel() != "IX · Frankfurt" {
		t.Errorf("missing 203038:1:100 metadata: %+v", bp.GetCommunityMetadata())
	}
	if _, ok := bp.GetCommunityMetadata()["64499:1"]; ok {
		t.Errorf("unknown community should not have metadata entry")
	}
}

type apiVersionHeaderTransport struct {
	base  http.RoundTripper
	value string
}

func (t apiVersionHeaderTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.value != "" {
		r2 := req.Clone(req.Context())
		r2.Header.Set("Api-Version", t.value)
		req = r2
	}
	return t.base.RoundTrip(req)
}

func TestMicroversionNegotiationAndLegacyCompat(t *testing.T) {
	cmds := make(chan string, 8)
	addr := startExecRecorder(t, cmds)
	src4, _ := utils.NewIPNET("127.0.0.1")
	src6, _ := utils.NewIPNET("::1")
	ri := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "frr-mv", Hostname: addr, Username: "test", Source4: src4, Source6: src6},
		Router:      routers.Get("frrouting"),
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}

	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := Mux(ctx, mux, utils.RouterMap{ri})
	t.Cleanup(func() { cancel(); <-done })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// 1. Legacy client (no Api-Version header): unary works, Deprecation: true, Api-* headers present.
	resp, err := http.Post(srv.URL+"/lookingglass.v0.LookingGlassService/Ping", "application/json", strings.NewReader(`{"routerId":1,"target":"192.0.2.1"}`))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("legacy unary Ping status = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("Deprecation") != "true" {
		t.Errorf("legacy unary Deprecation = %q, want true", resp.Header.Get("Deprecation"))
	}
	if resp.Header.Get("Api-Version") != "lookingglass 1.1" || resp.Header.Get("Api-Min-Version") != "1.0" || resp.Header.Get("Api-Max-Version") != "1.1" {
		t.Errorf("unexpected version headers: Api-Version=%q Min=%q Max=%q",
			resp.Header.Get("Api-Version"), resp.Header.Get("Api-Min-Version"), resp.Header.Get("Api-Max-Version"))
	}

	// Non-deprecated GetInfo should NOT carry Deprecation: true even on 1.1.
	infoResp, err := http.Post(srv.URL+"/lookingglass.v0.LookingGlassService/GetInfo", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, infoResp.Body)
	infoResp.Body.Close()
	if infoResp.StatusCode != http.StatusOK || infoResp.Header.Get("Deprecation") != "" {
		t.Errorf("GetInfo status=%d Deprecation=%q, want 200 and empty", infoResp.StatusCode, infoResp.Header.Get("Deprecation"))
	}

	// 2. Pinned 1.0 client: unary succeeds WITHOUT Deprecation header; PingStream returns CodeUnimplemented.
	http10 := &http.Client{Transport: apiVersionHeaderTransport{base: srv.Client().Transport, value: "lookingglass 1.0"}}
	cli10 := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(http10, srv.URL),
	))
	pingCtx, pingInfo := connect.NewClientContext(context.Background())
	_, err = cli10.Ping(pingCtx, &pb.PingRequest{RouterId: 1, Target: "192.0.2.1"})
	if err != nil {
		t.Fatalf("1.0 unary Ping failed: %v", err)
	}
	pingHdr := pingInfo.ResponseHeader()
	if pingHdr.Get("Deprecation") != "" {
		t.Errorf("1.0 unary Ping got Deprecation=%q, want empty", pingHdr.Get("Deprecation"))
	}
	if pingHdr.Get("Api-Version") != "lookingglass 1.0" {
		t.Errorf("1.0 unary Ping Api-Version=%q, want lookingglass 1.0", pingHdr.Get("Api-Version"))
	}

	st10, err := cli10.PingStream(context.Background(), &pb.PingStreamRequest{RouterId: 1, Target: "192.0.2.1"})
	if err == nil {
		_, err = st10.Receive()
		_ = st10.Close()
	}
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("1.0 PingStream err = %v (code %v), want CodeUnimplemented", err, connect.CodeOf(err))
	}

	// 3. Invalid and unsupported Api-Version headers return 400 and 406.
	for _, tc := range []struct {
		hdr  string
		want int
	}{
		{"wrongservice 1.0", http.StatusBadRequest},
		{"lookingglass 9.9", http.StatusNotAcceptable},
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/lookingglass.v0.LookingGlassService/GetInfo", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Api-Version", tc.hdr)
		r, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode != tc.want {
			t.Errorf("Api-Version %q status = %d, want %d", tc.hdr, r.StatusCode, tc.want)
		}
	}

	// 4. Health check bypasses version negotiation even with a bogus Api-Version header.
	hReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/grpc.health.v1.Health/Check", strings.NewReader(`{}`))
	hReq.Header.Set("Content-Type", "application/json")
	hReq.Header.Set("Api-Version", "lookingglass 9.9")
	hResp, err := srv.Client().Do(hReq)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, hResp.Body)
	hResp.Body.Close()
	if hResp.StatusCode != http.StatusOK {
		t.Errorf("health check with 9.9 header status = %d, want 200", hResp.StatusCode)
	}
}

func TestStreamingRPCsSSHAndJSON(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	srvCfg := &ssh.ServerConfig{NoClientAuth: true}
	srvCfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(conn, srvCfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func(channel ssh.Channel, requests <-chan *ssh.Request) {
						defer channel.Close()
						for req := range requests {
							req.Reply(true, nil)
							if req.Type == "exec" {
								var payload struct{ Command string }
								_ = ssh.Unmarshal(req.Payload, &payload)
								cmd := payload.Command
								switch {
								case strings.HasPrefix(cmd, "ping "):
									_, _ = channel.Write([]byte("PING 192.0.2.1 (192.0.2.1) 56(84) bytes of data.\n"))
									_, _ = channel.Write([]byte("2 packets transmitted, 2 received, 0% packet loss\nrtt min/avg/max/mdev = 1.0/2.0/3.0/0.5 ms\n"))
								case strings.HasPrefix(cmd, "traceroute "):
									_, _ = channel.Write([]byte("traceroute to 192.0.2.1 (192.0.2.1), 30 hops max\n 1  192.0.2.1  1.2 ms\n"))
								case strings.Contains(cmd, "summary json"):
									if strings.Contains(cmd, "ipv4") {
										_, _ = channel.Write([]byte(`{"routerId":"1.1.1.1","as":203038,"peers":{"192.0.2.1":{"remoteAs":65001,"state":"Established","peerUptimeMsec":10000,"pfxRcd":5,"pfxSnt":2}}}`))
									} else {
										_, _ = channel.Write([]byte(`{}`))
									}
								case strings.Contains(cmd, "ipv4") && strings.Contains(cmd, " json"):
									_, _ = channel.Write([]byte(`{"routes":{"192.0.2.0/24":[{"valid":true,"bestpath":true,"aspath":"65001","origin":"igp","nexthops":[{"ip":"192.0.2.1"}],"peer":{"peerId":"192.0.2.1","asn":65001}}]}}`))
								case strings.Contains(cmd, "ipv6") && strings.Contains(cmd, " json"):
									// Empty object on v6 while v4 succeeded: overall parse status should stay OK.
									_, _ = channel.Write([]byte(`{}`))
								default:
									_, _ = channel.Write([]byte("raw output\n"))
								}
								_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								return
							}
						}
					}(ch, chReqs)
				}
			}()
		}
	}()

	// Mock Redis cache to verify cache write-back and cache HIT replay on PingStream.
	rln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rln.Close() })
	var (
		cacheMu sync.Mutex
		cacheKV = map[string]string{}
	)
	go func() {
		for {
			c, err := rln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				for {
					buf := make([]byte, 64*1024)
					n, err := conn.Read(buf)
					if err != nil {
						return
					}
					req := string(buf[:n])
					lower := strings.ToLower(req)
					switch {
					case strings.Contains(lower, "hello"):
						conn.Write([]byte("-ERR unknown command\r\n"))
					case strings.Contains(lower, "setinfo"):
						conn.Write([]byte("+OK\r\n+OK\r\n"))
					case strings.Contains(lower, "hlen"):
						conn.Write([]byte(":0\r\n"))
					case strings.Contains(lower, "\r\nget\r\n"):
						lines := strings.Split(req, "\r\n")
						key := ""
						if len(lines) >= 5 {
							key = lines[4]
						}
						cacheMu.Lock()
						val, ok := cacheKV[key]
						cacheMu.Unlock()
						if !ok {
							conn.Write([]byte("$-1\r\n"))
						} else {
							conn.Write([]byte("$" + strconv.Itoa(len(val)) + "\r\n" + val + "\r\n"))
						}
					case strings.Contains(lower, "\r\nset\r\n"):
						// Extract key and raw value between $len\r\n and \r\n$2\r\nEX
						parts := strings.SplitN(req, "\r\n", 7)
						if len(parts) >= 7 {
							key := parts[4]
							sz, _ := strconv.Atoi(strings.TrimPrefix(parts[5], "$"))
							rest := parts[6]
							if len(rest) >= sz {
								cacheMu.Lock()
								cacheKV[key] = rest[:sz]
								cacheMu.Unlock()
							}
						}
						conn.Write([]byte("+OK\r\n"))
					default:
						conn.Write([]byte("+OK\r\n"))
					}
				}
			}(c)
		}
	}()
	rClient := redis.NewClient(&redis.Options{Addr: rln.Addr().String(), Protocol: 2})
	t.Cleanup(func() { rClient.Close() })
	SetRPCCache(rClient, time.Minute)
	t.Cleanup(func() { SetRPCCache(nil, 0) })

	src4, _ := utils.NewIPNET("127.0.0.1")
	src6, _ := utils.NewIPNET("::1")
	ri := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "frr-stream", Hostname: ln.Addr().String(), Username: "test", Source4: src4, Source6: src6},
		Router:      routers.Get("frrouting"),
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}
	rawRi := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "raw-stream", Hostname: ln.Addr().String(), Username: "test"},
		Router:      mockGrpcRouter{},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}
	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := Mux(ctx, mux, utils.RouterMap{ri, rawRi})
	t.Cleanup(func() { cancel(); <-done })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	http11 := &http.Client{Transport: apiVersionHeaderTransport{base: srv.Client().Transport, value: "lookingglass 1.1"}}
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(http11, srv.URL),
	))

	// PingStream miss -> streams chunks + complete, sets X-Accel-Buffering: no, writes cache.
	sCtx, sInfo := connect.NewClientContext(context.Background())
	st, err := cli.PingStream(sCtx, &pb.PingStreamRequest{RouterId: 1, Target: "192.0.2.1"})
	if err != nil {
		t.Fatalf("PingStream: %v", err)
	}
	var rawOut strings.Builder
	var pingComplete *pb.PingStreamComplete
	for {
		msg, err := st.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("PingStream recv: %v", err)
		}
		if c := msg.GetChunk(); len(c) > 0 {
			rawOut.Write(c)
		}
		if comp := msg.GetComplete(); comp != nil {
			pingComplete = comp
		}
	}
	_ = st.Close()
	hdr := sInfo.ResponseHeader()
	if hdr.Get("X-Accel-Buffering") != "no" {
		t.Errorf("X-Accel-Buffering = %q, want no", hdr.Get("X-Accel-Buffering"))
	}
	if pingComplete == nil || pingComplete.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK || pingComplete.GetParsed().GetPacketsReceived() != 2 {
		t.Fatalf("unexpected PingStream complete: %+v raw=%q", pingComplete, rawOut.String())
	}

	// PingStream second call hits cache and emits X-Cache: HIT.
	hCtx, hInfo := connect.NewClientContext(context.Background())
	stHit, err := cli.PingStream(hCtx, &pb.PingStreamRequest{RouterId: 1, Target: "192.0.2.1"})
	if err != nil {
		t.Fatalf("PingStream cache hit: %v", err)
	}
	var hitChunks int
	for {
		msg, err := stHit.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("PingStream cache hit recv: %v", err)
		}
		if len(msg.GetChunk()) > 0 {
			hitChunks++
		}
	}
	_ = stHit.Close()
	hitHdr := hInfo.ResponseHeader()
	if hitHdr.Get("X-Cache") != "HIT" || hitChunks == 0 {
		t.Errorf("PingStream cache hit header=%q chunks=%d", hitHdr.Get("X-Cache"), hitChunks)
	}

	// TracerouteStream.
	trSt, err := cli.TracerouteStream(context.Background(), &pb.TracerouteStreamRequest{RouterId: 1, Target: "192.0.2.1"})
	if err != nil {
		t.Fatalf("TracerouteStream: %v", err)
	}
	var trLiveHops []*pb.TracerouteHop
	var trComplete *pb.TracerouteStreamComplete
	for {
		msg, err := trSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("TracerouteStream recv: %v", err)
		}
		if h := msg.GetHop(); h != nil {
			trLiveHops = append(trLiveHops, h)
		}
		if c := msg.GetComplete(); c != nil {
			trComplete = c
		}
	}
	_ = trSt.Close()
	if len(trLiveHops) != 1 || trLiveHops[0].GetTtl() != 1 {
		t.Fatalf("expected 1 live TracerouteHop frame, got %+v", trLiveHops)
	}
	if trComplete == nil || trComplete.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK || len(trComplete.GetParsed().GetHops()) != 1 {
		t.Fatalf("unexpected TracerouteStream complete: %+v", trComplete)
	}

	// BGPSummaryStream (multi-command v4+v6).
	sumSt, err := cli.BGPSummaryStream(context.Background(), &pb.BGPSummaryStreamRequest{RouterId: 1})
	if err != nil {
		t.Fatalf("BGPSummaryStream: %v", err)
	}
	var sumPeers []*pb.BGPPeer
	var sumComplete *pb.BGPSummaryStreamComplete
	for {
		msg, err := sumSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPSummaryStream recv: %v", err)
		}
		if p := msg.GetPeers(); p != nil {
			sumPeers = append(sumPeers, p.GetPeers()...)
		}
		if c := msg.GetComplete(); c != nil {
			sumComplete = c
		}
	}
	_ = sumSt.Close()
	if sumComplete == nil || sumComplete.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK || len(sumPeers) != 1 || sumComplete.GetLocalAsn() != 203038 {
		t.Fatalf("unexpected BGPSummaryStream: complete=%+v peers=%+v", sumComplete, sumPeers)
	}

	// BGPRouteStream, BGPCommunityStream, BGPLargeCommunityStream, BGPASPathStream, BGPPeerRoutesStream.
	commSt, err := cli.BGPCommunityStream(context.Background(), &pb.BGPCommunityStreamRequest{
		RouterId:  1,
		Community: &pb.BGPCommunity{Asn: 65001, Value: 100},
	})
	if err != nil {
		t.Fatalf("BGPCommunityStream: %v", err)
	}
	var commPaths []*pb.BGPPath
	var commComplete *pb.StreamComplete
	for {
		msg, err := commSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPCommunityStream recv: %v", err)
		}
		if p := msg.GetPaths(); p != nil {
			commPaths = append(commPaths, p.GetPaths()...)
		}
		if c := msg.GetComplete(); c != nil {
			commComplete = c
		}
	}
	_ = commSt.Close()
	if commComplete == nil || commComplete.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK || len(commPaths) != 1 {
		t.Fatalf("unexpected BGPCommunityStream: complete=%+v paths=%+v", commComplete, commPaths)
	}

	// Raw-disabled PingStream (router 2) emits PARSE_STATUS_DISABLED.
	rawSt, err := cli.PingStream(context.Background(), &pb.PingStreamRequest{RouterId: 2, Target: "192.0.2.1"})
	if err != nil {
		t.Fatalf("raw PingStream: %v", err)
	}
	var rawComplete *pb.PingStreamComplete
	for {
		msg, err := rawSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("raw PingStream recv: %v", err)
		}
		if c := msg.GetComplete(); c != nil {
			rawComplete = c
		}
	}
	_ = rawSt.Close()
	if rawComplete == nil || rawComplete.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_DISABLED {
		t.Fatalf("unexpected raw PingStream complete: %+v", rawComplete)
	}

	// BGPRouteStream, BGPLargeCommunityStream, BGPASPathStream, and BGPPeerRoutesStream.
	routeSt, err := cli.BGPRouteStream(context.Background(), &pb.BGPRouteStreamRequest{RouterId: 1, Target: "192.0.2.0/24"})
	if err != nil {
		t.Fatalf("BGPRouteStream: %v", err)
	}
	var routePaths []*pb.BGPPath
	for {
		msg, err := routeSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPRouteStream recv: %v", err)
		}
		if p := msg.GetPaths(); p != nil {
			routePaths = append(routePaths, p.GetPaths()...)
		}
	}
	_ = routeSt.Close()
	if len(routePaths) != 1 || routePaths[0].GetPrefix() != "192.0.2.0/24" {
		t.Fatalf("BGPRouteStream paths = %+v", routePaths)
	}

	lcSt, err := cli.BGPLargeCommunityStream(context.Background(), &pb.BGPLargeCommunityStreamRequest{
		RouterId:  1,
		Community: &pb.BGPLargeCommunity{GlobalAdmin: 203038, LocalData1: 1, LocalData2: 2},
	})
	if err != nil {
		t.Fatalf("BGPLargeCommunityStream: %v", err)
	}
	var lcPaths []*pb.BGPPath
	for {
		msg, err := lcSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPLargeCommunityStream recv: %v", err)
		}
		if p := msg.GetPaths(); p != nil {
			lcPaths = append(lcPaths, p.GetPaths()...)
		}
	}
	_ = lcSt.Close()
	if len(lcPaths) != 1 {
		t.Fatalf("BGPLargeCommunityStream paths = %+v", lcPaths)
	}

	asSt, err := cli.BGPASPathStream(context.Background(), &pb.BGPASPathStreamRequest{RouterId: 1, Pattern: "^65001$"})
	if err != nil {
		t.Fatalf("BGPASPathStream: %v", err)
	}
	var asPaths []*pb.BGPPath
	for {
		msg, err := asSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPASPathStream recv: %v", err)
		}
		if p := msg.GetPaths(); p != nil {
			asPaths = append(asPaths, p.GetPaths()...)
		}
	}
	_ = asSt.Close()
	if len(asPaths) != 1 {
		t.Fatalf("BGPASPathStream paths = %+v", asPaths)
	}

	prSt, err := cli.BGPPeerRoutesStream(context.Background(), &pb.BGPPeerRoutesStreamRequest{
		RouterId:  1,
		PeerIp:    "192.0.2.1",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
	})
	if err != nil {
		t.Fatalf("BGPPeerRoutesStream: %v", err)
	}
	var prPaths []*pb.BGPPath
	for {
		msg, err := prSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPPeerRoutesStream recv: %v", err)
		}
		if p := msg.GetPaths(); p != nil {
			prPaths = append(prPaths, p.GetPaths()...)
		}
	}
	_ = prSt.Close()
	if len(prPaths) != 1 {
		t.Fatalf("BGPPeerRoutesStream paths = %+v", prPaths)
	}
}

func TestBGPPeerRoutesStreamBMPAndCancelFreesPool(t *testing.T) {
	// 1. BMP streaming with limit=0 (full stream) and limit>0 (paginated NextPageToken).
	rln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { rln.Close() })

	route1 := `{"prefix":"192.0.2.0/24","as_path":[65001],"next_hop":"10.0.0.2","accepted":true}`
	route2 := `{"prefix":"198.51.100.0/24","as_path":[65002],"next_hop":"10.0.0.2","accepted":true}`
	go func() {
		for {
			c, err := rln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 4096)
				for {
					n, err := conn.Read(buf)
					if err != nil {
						return
					}
					req := string(buf[:n])
					lower := strings.ToLower(req)
					switch {
					case strings.Contains(lower, "hello"):
						conn.Write([]byte("-ERR unknown command\r\n"))
					case strings.Contains(lower, "setinfo"):
						conn.Write([]byte("+OK\r\n+OK\r\n"))
					case strings.Contains(lower, "hlen"):
						conn.Write([]byte(":1\r\n"))
					case strings.Contains(lower, "hscan"):
						if strings.Contains(req, "\r\n$1\r\n0\r\n") {
							conn.Write([]byte("*2\r\n$2\r\n55\r\n*2\r\n$12\r\n192.0.2.0/24\r\n$" + strconv.Itoa(len(route1)) + "\r\n" + route1 + "\r\n"))
						} else {
							conn.Write([]byte("*2\r\n$1\r\n0\r\n*2\r\n$15\r\n198.51.100.0/24\r\n$" + strconv.Itoa(len(route2)) + "\r\n" + route2 + "\r\n"))
						}
					case strings.Contains(lower, "get"):
						conn.Write([]byte("$-1\r\n"))
					default:
						conn.Write([]byte("+OK\r\n"))
					}
				}
			}(c)
		}
	}()

	rClient := redis.NewClient(&redis.Options{Addr: rln.Addr().String(), Protocol: 2})
	t.Cleanup(func() { rClient.Close() })
	SetRPCCache(rClient, 0)
	t.Cleanup(func() { SetRPCCache(nil, 0) })

	hung := make(chan struct{}, 1)
	sshAddr := startHangingSSHServer(t, hung)

	rts := utils.RouterMap{
		{
			Config:      &utils.RouterConfig{Name: "bmp-stream-rt"},
			HealthCheck: &utils.HealthCheck{Healthy: true},
		},
		{
			Config:      &utils.RouterConfig{Name: "hang-stream@" + t.Name(), Hostname: sshAddr, Username: "test", SSHPoolSize: 1},
			Router:      mockGrpcRouter{},
			HealthCheck: &utils.HealthCheck{Healthy: true},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := Mux(ctx, mux, rts)
	t.Cleanup(func() { cancel(); <-done })
	waitForInitialHealthcheck(t, rts...)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
	))

	// Unbounded limit=0 streams both HScan pages and leaves NextPageToken empty.
	fullSt, err := cli.BGPPeerRoutesStream(context.Background(), &pb.BGPPeerRoutesStreamRequest{
		RouterId:  1,
		PeerIp:    "10.0.0.2",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
		Limit:     0,
	})
	if err != nil {
		t.Fatalf("BGPPeerRoutesStream(limit=0): %v", err)
	}
	var fullPaths []*pb.BGPPath
	var fullDone *pb.StreamComplete
	for {
		msg, err := fullSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("fullSt recv: %v", err)
		}
		if p := msg.GetPaths(); p != nil {
			fullPaths = append(fullPaths, p.GetPaths()...)
		}
		if c := msg.GetComplete(); c != nil {
			fullDone = c
		}
	}
	_ = fullSt.Close()
	if len(fullPaths) != 2 || fullDone == nil || fullDone.GetNextPageToken() != "" {
		t.Fatalf("full stream got %d paths complete=%+v", len(fullPaths), fullDone)
	}

	// Bounded limit=1 emits NextPageToken="55".
	p1St, err := cli.BGPPeerRoutesStream(context.Background(), &pb.BGPPeerRoutesStreamRequest{
		RouterId:  1,
		PeerIp:    "10.0.0.2",
		QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED,
		Limit:     1,
	})
	if err != nil {
		t.Fatalf("BGPPeerRoutesStream(limit=1): %v", err)
	}
	var p1Done *pb.StreamComplete
	for {
		msg, err := p1St.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("p1St recv: %v", err)
		}
		if c := msg.GetComplete(); c != nil {
			p1Done = c
		}
	}
	_ = p1St.Close()
	if p1Done == nil || p1Done.GetNextPageToken() != "55" {
		t.Fatalf("bounded stream NextPageToken = %+v, want 55", p1Done)
	}

	// Mid-stream cancellation on router 2 frees the single SSH pool slot.
	cCtx, cCancel := context.WithCancel(context.Background())
	go func() {
		<-hung
		cCancel()
	}()
	hangSt, err := cli.TracerouteStream(cCtx, &pb.TracerouteStreamRequest{RouterId: 2, Target: "192.0.2.1"})
	if err == nil {
		for {
			_, rerr := hangSt.Receive()
			if rerr != nil {
				break
			}
		}
		_ = hangSt.Close()
	} else {
		cCancel()
	}

	// Subsequent PingStream succeeds once the canceled SSH slot is released.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		okSt, err := cli.PingStream(context.Background(), &pb.PingStreamRequest{RouterId: 2, Target: "192.0.2.1"})
		if err == nil {
			var rerr error
			for {
				_, rerr = okSt.Receive()
				if rerr != nil {
					break
				}
			}
			_ = okSt.Close()
			if errors.Is(rerr, io.EOF) {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("PingStream after TracerouteStream cancel did not succeed")
		}
	}
}

func TestStreamingMidCommandIncrementalParsedDelivery(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	srvCfg := &ssh.ServerConfig{NoClientAuth: true}
	srvCfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	var (
		aristaGate      = make(chan struct{})
		frrGate         = make(chan struct{})
		aristaPingGate  = make(chan struct{})
		frrPingGate     = make(chan struct{})
		aristaTraceGate = make(chan struct{})
		frrTraceGate    = make(chan struct{})
	)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(conn, srvCfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func(channel ssh.Channel, requests <-chan *ssh.Request) {
						defer channel.Close()
						for req := range requests {
							req.Reply(true, nil)
							if req.Type == "exec" {
								var payload struct{ Command string }
								_ = ssh.Unmarshal(req.Payload, &payload)
								cmd := payload.Command
								switch {
								case strings.Contains(cmd, "ping vrf "):
									_, _ = channel.Write([]byte("PING 192.0.2.1 (192.0.2.1) from 127.0.0.1 : 56(84) bytes of data.\n64 bytes from 192.0.2.1: icmp_seq=1 ttl=58 time=2.0 ms\n"))
									<-aristaPingGate
									_, _ = channel.Write([]byte("64 bytes from 192.0.2.1: icmp_seq=2 ttl=58 time=4.0 ms\n2 packets transmitted, 2 received, 0% packet loss\nrtt min/avg/max/mdev = 2.0/3.0/4.0/1.0 ms\n"))
								case strings.HasPrefix(cmd, "ping "):
									_, _ = channel.Write([]byte("PING 192.0.2.1 (192.0.2.1) from 127.0.0.1 : 56(84) bytes of data.\n64 bytes from 192.0.2.1: icmp_seq=1 ttl=58 time=1.5 ms\n"))
									<-frrPingGate
									_, _ = channel.Write([]byte("64 bytes from 192.0.2.1: icmp_seq=2 ttl=58 time=2.5 ms\n2 packets transmitted, 2 received, 0% packet loss\nrtt min/avg/max/mdev = 1.5/2.0/2.5/0.5 ms\n"))
								case strings.Contains(cmd, "traceroute vrf "):
									_, _ = channel.Write([]byte("traceroute to 192.0.2.1 (192.0.2.1) from 127.0.0.1, 30 hops max\n 1  10.0.0.1  0.5 ms\n"))
									<-aristaTraceGate
									_, _ = channel.Write([]byte(" 2  192.0.2.1  1.2 ms\n"))
								case strings.HasPrefix(cmd, "traceroute "):
									_, _ = channel.Write([]byte("traceroute to 192.0.2.1 (192.0.2.1) from 127.0.0.1, 30 hops max\n 1  10.0.0.1  0.4 ms\n"))
									<-frrTraceGate
									_, _ = channel.Write([]byte(" 2  192.0.2.1  1.1 ms\n"))
								case strings.Contains(cmd, " json"):
									_, _ = channel.Write([]byte("{\"routes\":{\"192.0.2.0/24\":[{\"valid\":true,\"bestpath\":true,\"aspath\":\"65001\",\"origin\":\"igp\",\"nexthops\":[{\"ip\":\"10.0.0.1\"}],\"peer\":{\"peerId\":\"10.0.0.1\",\"asn\":65001}}],\n"))
									<-frrGate
									_, _ = channel.Write([]byte("\"198.51.100.0/24\":[{\"valid\":true,\"bestpath\":false,\"aspath\":\"65002\",\"origin\":\"igp\",\"nexthops\":[{\"ip\":\"10.0.0.2\"}],\"peer\":{\"peerId\":\"10.0.0.2\",\"asn\":65002}}]}}\n"))
								case strings.Contains(cmd, "show "):
									_, _ = channel.Write([]byte("BGP routing table entry for 192.0.2.0/24\n Paths: (1 available, best #1)\n  65001\n    10.0.0.1 from 10.0.0.1 (10.0.0.1)\n      Origin IGP, metric 0, localpref 100, weight 0, valid, external, best\n      Last update: 1d02h ago\n"))
									<-aristaGate
									_, _ = channel.Write([]byte("BGP routing table entry for 198.51.100.0/24\n Paths: (1 available, best #1)\n  65002\n    10.0.0.2 from 10.0.0.2 (10.0.0.2)\n      Origin IGP, metric 0, localpref 100, weight 0, valid, external\n      Last update: 2d01h ago\n"))
								}
								_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								return
							}
						}
					}(ch, chReqs)
				}
			}()
		}
	}()

	src4, _ := utils.NewIPNET("127.0.0.1")
	src6, _ := utils.NewIPNET("::1")
	rts := utils.RouterMap{
		{
			Config:      &utils.RouterConfig{Name: "eos-inc", Hostname: ln.Addr().String(), Username: "test", Source4: src4, Source6: src6},
			Router:      routers.Get("arista_eos"),
			HealthCheck: &utils.HealthCheck{Healthy: true},
		},
		{
			Config:      &utils.RouterConfig{Name: "frr-inc", Hostname: ln.Addr().String(), Username: "test", Source4: src4, Source6: src6},
			Router:      routers.Get("frrouting"),
			HealthCheck: &utils.HealthCheck{Healthy: true},
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := Mux(ctx, mux, rts)
	t.Cleanup(func() { cancel(); <-done })
	waitForInitialHealthcheck(t, rts...)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
	))

	for _, tc := range []struct {
		name     string
		routerID int64
		gate     chan struct{}
	}{
		{name: "TextFSM(arista_eos)", routerID: 1, gate: aristaGate},
		{name: "JSON(frr)", routerID: 2, gate: frrGate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var openOnce sync.Once
			openGate := func() { openOnce.Do(func() { close(tc.gate) }) }
			t.Cleanup(openGate)

			rCtx, rCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer rCancel()
			st, err := cli.BGPRouteStream(rCtx, &pb.BGPRouteStreamRequest{RouterId: tc.routerID, Target: "192.0.2.0/24"})
			if err != nil {
				t.Fatalf("BGPRouteStream: %v", err)
			}
			var gotPaths []*pb.BGPPath
			var unlocked bool
			var complete *pb.StreamComplete
			for {
				msg, err := st.Receive()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("Receive: %v", err)
				}
				if p := msg.GetPaths(); p != nil {
					gotPaths = append(gotPaths, p.GetPaths()...)
					if !unlocked {
						unlocked = true
						openGate()
					}
				}
				if c := msg.GetComplete(); c != nil {
					complete = c
				}
			}
			_ = st.Close()
			if !unlocked {
				t.Fatalf("did not receive mid-command paths frame before SSH command exited")
			}
			if len(gotPaths) != 2 {
				t.Fatalf("got %d paths, want 2: %+v", len(gotPaths), gotPaths)
			}
			if complete == nil || complete.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK {
				t.Fatalf("complete = %+v, want PARSE_STATUS_OK", complete)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		routerID int64
		gate     chan struct{}
	}{
		{name: "PingStream/TextFSM(arista_eos)", routerID: 1, gate: aristaPingGate},
		{name: "PingStream/Builtin(frr)", routerID: 2, gate: frrPingGate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var openOnce sync.Once
			openGate := func() { openOnce.Do(func() { close(tc.gate) }) }
			t.Cleanup(openGate)

			rCtx, rCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer rCancel()
			st, err := cli.PingStream(rCtx, &pb.PingStreamRequest{RouterId: tc.routerID, Target: "192.0.2.1"})
			if err != nil {
				t.Fatalf("PingStream: %v", err)
			}
			var gotStats []*pb.PingStats
			var unlocked bool
			var complete *pb.PingStreamComplete
			for {
				msg, err := st.Receive()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("Receive: %v", err)
				}
				if s := msg.GetStats(); s != nil {
					gotStats = append(gotStats, s)
					if !unlocked {
						unlocked = true
						openGate()
					}
				}
				if c := msg.GetComplete(); c != nil {
					complete = c
				}
			}
			_ = st.Close()
			if !unlocked {
				t.Fatalf("did not receive mid-command stats frame before SSH command exited")
			}
			if len(gotStats) < 2 {
				t.Fatalf("got %d stats frames, want >=2: %+v", len(gotStats), gotStats)
			}
			if complete == nil || complete.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK || complete.GetParsed().GetPacketsReceived() != 2 {
				t.Fatalf("complete = %+v, want PARSE_STATUS_OK with 2 received", complete)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		routerID int64
		gate     chan struct{}
	}{
		{name: "TracerouteStream/TextFSM(arista_eos)", routerID: 1, gate: aristaTraceGate},
		{name: "TracerouteStream/Builtin(frr)", routerID: 2, gate: frrTraceGate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var openOnce sync.Once
			openGate := func() { openOnce.Do(func() { close(tc.gate) }) }
			t.Cleanup(openGate)

			rCtx, rCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer rCancel()
			st, err := cli.TracerouteStream(rCtx, &pb.TracerouteStreamRequest{RouterId: tc.routerID, Target: "192.0.2.1"})
			if err != nil {
				t.Fatalf("TracerouteStream: %v", err)
			}
			var gotHops []*pb.TracerouteHop
			var unlocked bool
			var complete *pb.TracerouteStreamComplete
			for {
				msg, err := st.Receive()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatalf("Receive: %v", err)
				}
				if h := msg.GetHop(); h != nil {
					gotHops = append(gotHops, h)
					if !unlocked {
						unlocked = true
						openGate()
					}
				}
				if c := msg.GetComplete(); c != nil {
					complete = c
				}
			}
			_ = st.Close()
			if !unlocked {
				t.Fatalf("did not receive mid-command hop frame before SSH command exited")
			}
			if len(gotHops) != 2 {
				t.Fatalf("got %d hops, want 2: %+v", len(gotHops), gotHops)
			}
			if complete == nil || complete.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK || len(complete.GetParsed().GetHops()) != 2 {
				t.Fatalf("complete = %+v, want PARSE_STATUS_OK with 2 hops", complete)
			}
		})
	}
}

func TestStreamModes(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	srvCfg := &ssh.ServerConfig{NoClientAuth: true}
	srvCfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(conn, srvCfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newChan := range chans {
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func(channel ssh.Channel, requests <-chan *ssh.Request) {
						defer channel.Close()
						for req := range requests {
							req.Reply(true, nil)
							if req.Type == "exec" {
								var payload struct{ Command string }
								_ = ssh.Unmarshal(req.Payload, &payload)
								cmd := payload.Command
								switch {
								case strings.HasPrefix(cmd, "ping "):
									_, _ = channel.Write([]byte("PING 192.0.2.1 (192.0.2.1) 56(84) bytes of data.\n"))
									_, _ = channel.Write([]byte("2 packets transmitted, 2 received, 0% packet loss\nrtt min/avg/max/mdev = 1.0/2.0/3.0/0.5 ms\n"))
								case strings.Contains(cmd, "198.51.100."):
									_, _ = channel.Write([]byte("% Network not in table\n"))
								case strings.Contains(cmd, "ipv4") && strings.Contains(cmd, " json"):
									_, _ = channel.Write([]byte(`{"routes":{"192.0.2.0/24":[{"valid":true,"bestpath":true,"aspath":"65001","origin":"igp","nexthops":[{"ip":"192.0.2.1"}],"peer":{"peerId":"192.0.2.1","asn":65001}}]}}`))
								case strings.Contains(cmd, "ipv6") && strings.Contains(cmd, " json"):
									_, _ = channel.Write([]byte(`{}`))
								default:
									_, _ = channel.Write([]byte("raw output\n"))
								}
								_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								return
							}
						}
					}(ch, chReqs)
				}
			}()
		}
	}()

	rln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rln.Close() })
	var (
		cacheMu sync.Mutex
		cacheKV = map[string]string{}
	)
	go func() {
		for {
			c, err := rln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				for {
					buf := make([]byte, 64*1024)
					n, err := conn.Read(buf)
					if err != nil {
						return
					}
					req := string(buf[:n])
					lower := strings.ToLower(req)
					switch {
					case strings.Contains(lower, "hello"):
						conn.Write([]byte("-ERR unknown command\r\n"))
					case strings.Contains(lower, "setinfo"):
						conn.Write([]byte("+OK\r\n+OK\r\n"))
					case strings.Contains(lower, "hlen"):
						conn.Write([]byte(":0\r\n"))
					case strings.Contains(lower, "\r\nget\r\n"):
						lines := strings.Split(req, "\r\n")
						key := ""
						if len(lines) >= 5 {
							key = lines[4]
						}
						cacheMu.Lock()
						val, ok := cacheKV[key]
						cacheMu.Unlock()
						if !ok {
							conn.Write([]byte("$-1\r\n"))
						} else {
							conn.Write([]byte("$" + strconv.Itoa(len(val)) + "\r\n" + val + "\r\n"))
						}
					case strings.Contains(lower, "\r\nset\r\n"):
						parts := strings.SplitN(req, "\r\n", 7)
						if len(parts) >= 7 {
							key := parts[4]
							sz, _ := strconv.Atoi(strings.TrimPrefix(parts[5], "$"))
							rest := parts[6]
							if len(rest) >= sz {
								cacheMu.Lock()
								cacheKV[key] = rest[:sz]
								cacheMu.Unlock()
							}
						}
						conn.Write([]byte("+OK\r\n"))
					default:
						conn.Write([]byte("+OK\r\n"))
					}
				}
			}(c)
		}
	}()
	rClient := redis.NewClient(&redis.Options{Addr: rln.Addr().String(), Protocol: 2})
	t.Cleanup(func() { rClient.Close() })
	SetRPCCache(rClient, time.Minute)
	t.Cleanup(func() { SetRPCCache(nil, 0) })

	src4, _ := utils.NewIPNET("127.0.0.1")
	src6, _ := utils.NewIPNET("::1")
	ri := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "frr-modes", Hostname: ln.Addr().String(), Username: "test", Source4: src4, Source6: src6},
		Router:      routers.Get("frrouting"),
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}
	rawRi := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "raw-modes", Hostname: ln.Addr().String(), Username: "test"},
		Router:      mockGrpcRouter{},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}
	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := Mux(ctx, mux, utils.RouterMap{ri, rawRi})
	t.Cleanup(func() { cancel(); <-done })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	http11 := &http.Client{Transport: apiVersionHeaderTransport{base: srv.Client().Transport, value: "lookingglass 1.1"}}
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(http11, srv.URL),
	))

	// 1. PREFER_STRUCTURED on live BGPRouteStream omits raw chunks while delivering parsed paths and populating cache.
	st, err := cli.BGPRouteStream(context.Background(), &pb.BGPRouteStreamRequest{
		RouterId: 1,
		Target:   "192.0.2.0/24",
		Mode:     pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED,
	})
	if err != nil {
		t.Fatalf("BGPRouteStream PREFER_STRUCTURED: %v", err)
	}
	var chunkBytes int
	var gotPaths []*pb.BGPPath
	var comp *pb.StreamComplete
	for {
		msg, err := st.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Receive: %v", err)
		}
		chunkBytes += len(msg.GetChunk())
		if p := msg.GetPaths(); p != nil {
			gotPaths = append(gotPaths, p.GetPaths()...)
		}
		if c := msg.GetComplete(); c != nil {
			comp = c
		}
	}
	_ = st.Close()
	if chunkBytes != 0 {
		t.Errorf("PREFER_STRUCTURED live chunkBytes = %d, want 0", chunkBytes)
	}
	if len(gotPaths) != 1 || comp == nil || comp.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("PREFER_STRUCTURED live gotPaths=%+v comp=%+v", gotPaths, comp)
	}

	// 2. PREFER_STRUCTURED on PingStream (live & cache hit) omits raw chunks; RAW_ONLY hits the same cache for raw chunks.
	pingSt, err := cli.PingStream(context.Background(), &pb.PingStreamRequest{
		RouterId: 1,
		Target:   "192.0.2.1",
		Mode:     pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED,
	})
	if err != nil {
		t.Fatalf("PingStream PREFER_STRUCTURED: %v", err)
	}
	var pingChunks int
	var pingComp *pb.PingStreamComplete
	for {
		msg, err := pingSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("PingStream recv: %v", err)
		}
		pingChunks += len(msg.GetChunk())
		if c := msg.GetComplete(); c != nil {
			pingComp = c
		}
	}
	_ = pingSt.Close()
	if pingChunks != 0 || pingComp == nil || pingComp.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK || pingComp.GetParsed().GetPacketsReceived() != 2 {
		t.Fatalf("PingStream PREFER_STRUCTURED chunks=%d comp=%+v", pingChunks, pingComp)
	}

	// Cache hit in PREFER_STRUCTURED still omits raw chunks.
	psCtx, psInfo := connect.NewClientContext(context.Background())
	pingHitSt, err := cli.PingStream(psCtx, &pb.PingStreamRequest{
		RouterId: 1,
		Target:   "192.0.2.1",
		Mode:     pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED,
	})
	if err != nil {
		t.Fatalf("PingStream cache hit PREFER_STRUCTURED: %v", err)
	}
	var hitRaw int
	for {
		msg, err := pingHitSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("PingStream cache hit recv: %v", err)
		}
		hitRaw += len(msg.GetChunk())
	}
	_ = pingHitSt.Close()
	if psInfo.ResponseHeader().Get("X-Cache") != "HIT" || hitRaw != 0 {
		t.Errorf("PREFER_STRUCTURED cache hit X-Cache=%q raw=%d, want HIT and 0", psInfo.ResponseHeader().Get("X-Cache"), hitRaw)
	}

	// Cache hit in RAW_ONLY sends raw chunks and omits parsed payload.
	rawCtx, rawInfo := connect.NewClientContext(context.Background())
	rawHitSt, err := cli.PingStream(rawCtx, &pb.PingStreamRequest{
		RouterId: 1,
		Target:   "192.0.2.1",
		Mode:     pb.StreamMode_STREAM_MODE_RAW_ONLY,
	})
	if err != nil {
		t.Fatalf("PingStream cache hit RAW_ONLY: %v", err)
	}
	var rawHitBytes strings.Builder
	var rawHitComp *pb.PingStreamComplete
	for {
		msg, err := rawHitSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("PingStream RAW_ONLY recv: %v", err)
		}
		rawHitBytes.Write(msg.GetChunk())
		if c := msg.GetComplete(); c != nil {
			rawHitComp = c
		}
	}
	_ = rawHitSt.Close()
	if rawInfo.ResponseHeader().Get("X-Cache") != "HIT" || !strings.Contains(rawHitBytes.String(), "2 packets transmitted") {
		t.Fatalf("RAW_ONLY cache hit X-Cache=%q raw=%q", rawInfo.ResponseHeader().Get("X-Cache"), rawHitBytes.String())
	}
	if rawHitComp == nil || rawHitComp.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_DISABLED || rawHitComp.GetParsed() != nil {
		t.Fatalf("RAW_ONLY cache hit leaked parsed payload: %+v", rawHitComp)
	}

	// 3. PREFER_STRUCTURED falls back to raw chunks when parser is disabled or parse fails.
	disSt, err := cli.PingStream(context.Background(), &pb.PingStreamRequest{
		RouterId: 2,
		Target:   "192.0.2.1",
		Mode:     pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED,
	})
	if err != nil {
		t.Fatalf("PingStream disabled fallback: %v", err)
	}
	var disRaw strings.Builder
	for {
		msg, err := disSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("PingStream disabled recv: %v", err)
		}
		disRaw.Write(msg.GetChunk())
	}
	_ = disSt.Close()
	if !strings.Contains(disRaw.String(), "raw output") {
		t.Errorf("PREFER_STRUCTURED disabled router raw fallback missing: %q", disRaw.String())
	}

	failSt, err := cli.BGPRouteStream(context.Background(), &pb.BGPRouteStreamRequest{
		RouterId: 1,
		Target:   "198.51.100.0/24",
		Mode:     pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED,
	})
	if err != nil {
		t.Fatalf("BGPRouteStream parse fail fallback: %v", err)
	}
	var failRaw strings.Builder
	var failComp *pb.StreamComplete
	for {
		msg, err := failSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPRouteStream fail recv: %v", err)
		}
		failRaw.Write(msg.GetChunk())
		if c := msg.GetComplete(); c != nil {
			failComp = c
		}
	}
	_ = failSt.Close()
	if !strings.Contains(failRaw.String(), "Network not in table") {
		t.Errorf("PREFER_STRUCTURED parse-failure raw fallback missing: %q", failRaw.String())
	}
	if failComp == nil || failComp.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_PARSE_FAILED {
		t.Fatalf("failComp = %+v, want PARSE_STATUS_PARSE_FAILED", failComp)
	}

	// 4. RAW_ONLY on cache miss skips parsing and does not poison cache for subsequent UNSPECIFIED calls.
	rOnlySt, err := cli.BGPRouteStream(context.Background(), &pb.BGPRouteStreamRequest{
		RouterId: 1,
		Target:   "192.0.3.0/24",
		Mode:     pb.StreamMode_STREAM_MODE_RAW_ONLY,
	})
	if err != nil {
		t.Fatalf("BGPRouteStream RAW_ONLY miss: %v", err)
	}
	var rOnlyRaw strings.Builder
	var rOnlyPaths int
	var rOnlyComp *pb.StreamComplete
	for {
		msg, err := rOnlySt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPRouteStream RAW_ONLY recv: %v", err)
		}
		rOnlyRaw.Write(msg.GetChunk())
		if p := msg.GetPaths(); p != nil {
			rOnlyPaths += len(p.GetPaths())
		}
		if c := msg.GetComplete(); c != nil {
			rOnlyComp = c
		}
	}
	_ = rOnlySt.Close()
	if rOnlyRaw.Len() == 0 || rOnlyPaths != 0 || rOnlyComp == nil || rOnlyComp.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_DISABLED {
		t.Fatalf("RAW_ONLY live miss unexpected: raw=%d paths=%d comp=%+v", rOnlyRaw.Len(), rOnlyPaths, rOnlyComp)
	}

	unspecCtx, unspecInfo := connect.NewClientContext(context.Background())
	unspecSt, err := cli.BGPRouteStream(unspecCtx, &pb.BGPRouteStreamRequest{
		RouterId: 1,
		Target:   "192.0.3.0/24",
	})
	if err != nil {
		t.Fatalf("BGPRouteStream UNSPECIFIED after RAW_ONLY: %v", err)
	}
	var unspecPaths int
	var unspecComp *pb.StreamComplete
	for {
		msg, err := unspecSt.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPRouteStream UNSPECIFIED recv: %v", err)
		}
		if p := msg.GetPaths(); p != nil {
			unspecPaths += len(p.GetPaths())
		}
		if c := msg.GetComplete(); c != nil {
			unspecComp = c
		}
	}
	_ = unspecSt.Close()
	if unspecInfo.ResponseHeader().Get("X-Cache") == "HIT" {
		t.Errorf("RAW_ONLY miss poisoned cache (subsequent call saw X-Cache: HIT)")
	}
	if unspecPaths != 1 || unspecComp == nil || unspecComp.GetParseStatus() != pb.ParseStatus_PARSE_STATUS_OK {
		t.Fatalf("UNSPECIFIED after RAW_ONLY paths=%d comp=%+v", unspecPaths, unspecComp)
	}
}

// TestStreamingBGPCommunityEnrichment verifies ListCommunityDefinitions works
// across microversions 1.0/1.1 and streaming BGP path batches emit deduplicated
// community metadata once per stream.
func TestStreamingBGPCommunityEnrichment(t *testing.T) {
	dir := t.TempDir()
	yamlDoc := `
autonomous-system-id: 203038
contact:
  - email-address: "noc@as203038.net"
    organization: "AS203038"
large:
  - name: "IX-LOC"
    category: "informational"
    description: "Route learned at IX"
    global-admin: 203038
    local-data-part-1:
      field:
        - name: "Type"
          pattern: "1"
          description: "IX"
    local-data-part-2:
      field:
        - name: "City"
          pattern: "100"
          description: "Frankfurt"
`
	if err := os.WriteFile(filepath.Join(dir, "as203038.yaml"), []byte(yamlDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	res := communities.NewResolver(communities.Options{
		Enabled:       true,
		LocalDir:      dir,
		WellKnownIANA: true,
	}, nil)
	SetCommunityResolver(res)
	t.Cleanup(func() { SetCommunityResolver(nil) })

	// 1. Batch-level deduplication across multiple streamProtoBatchSize batches.
	paths := make([]*pb.BGPPath, streamProtoBatchSize+2)
	for i := range paths {
		paths[i] = &pb.BGPPath{
			Prefix:           "203.0.113.0/24",
			Communities:      []string{"65535:666"},
			LargeCommunities: []string{"203038:1:100"},
		}
	}
	var batches []*pb.BGPPaths
	seenMeta := make(map[string]struct{})
	if err := sendBGPPathBatches(context.Background(), paths, seenMeta, func(b *pb.BGPPaths) error {
		batches = append(batches, b)
		return nil
	}); err != nil {
		t.Fatalf("sendBGPPathBatches: %v", err)
	}
	if len(batches) != 2 {
		t.Fatalf("got %d batches, want 2", len(batches))
	}
	if batches[0].GetCommunityMetadata()["65535:666"].GetDisplayLabel() != "BLACKHOLE" ||
		batches[0].GetCommunityMetadata()["203038:1:100"].GetDisplayLabel() != "IX · Frankfurt" {
		t.Fatalf("batch 0 missing community metadata: %+v", batches[0].GetCommunityMetadata())
	}
	if len(batches[1].GetCommunityMetadata()) != 0 {
		t.Fatalf("batch 1 should omit already-sent community metadata, got %+v", batches[1].GetCommunityMetadata())
	}

	// 2. End-to-end microversion checks for ListCommunityDefinitions (1.0 & 1.1) and BGPRouteStream enrichment.
	rln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { rln.Close() })
	routeJSON := `{"prefix":"203.0.113.0/24","as_path":[65001],"next_hop":"10.0.0.2","communities":["65535:666"],"large_communities":["203038:1:100"]}`
	peerJSON := `{"peer_ip":"10.0.0.2","peer_asn":65001,"state":"established"}`
	go func() {
		for {
			c, err := rln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 4096)
				for {
					n, err := conn.Read(buf)
					if err != nil {
						return
					}
					req := string(buf[:n])
					lower := strings.ToLower(req)
					switch {
					case strings.Contains(lower, "hello"):
						conn.Write([]byte("-ERR unknown command\r\n"))
					case strings.Contains(lower, "setinfo"):
						conn.Write([]byte("+OK\r\n+OK\r\n"))
					case strings.Contains(lower, "hlen"):
						conn.Write([]byte(":1\r\n"))
					case strings.Contains(lower, "hgetall"):
						conn.Write([]byte("*2\r\n$8\r\n10.0.0.2\r\n$" + strconv.Itoa(len(peerJSON)) + "\r\n" + peerJSON + "\r\n"))
					case strings.Contains(lower, "hmget"):
						parts := strings.Split(req, "\r\n")
						count := 0
						if len(parts) > 0 && strings.HasPrefix(parts[0], "*") {
							if arrN, aerr := strconv.Atoi(parts[0][1:]); aerr == nil {
								count = arrN - 2
							}
						}
						if count <= 0 {
							count = 1
						}
						var sb strings.Builder
						sb.WriteString("*" + strconv.Itoa(count) + "\r\n")
						if strings.Contains(lower, "lg:bmp:locrib:") {
							for i := 0; i < count; i++ {
								sb.WriteString("$-1\r\n")
							}
						} else {
							sb.WriteString("$" + strconv.Itoa(len(routeJSON)) + "\r\n" + routeJSON + "\r\n")
							for i := 1; i < count; i++ {
								sb.WriteString("$-1\r\n")
							}
						}
						conn.Write([]byte(sb.String()))
					case strings.Contains(lower, "hscan"):
						conn.Write([]byte("*2\r\n$1\r\n0\r\n*2\r\n$8\r\n10.0.0.2\r\n$" + strconv.Itoa(len(peerJSON)) + "\r\n" + peerJSON + "\r\n"))
					case strings.Contains(lower, "hget"):
						conn.Write([]byte("$" + strconv.Itoa(len(routeJSON)) + "\r\n" + routeJSON + "\r\n"))
					case strings.Contains(lower, "get"):
						conn.Write([]byte("$-1\r\n"))
					default:
						conn.Write([]byte("+OK\r\n"))
					}
				}
			}(c)
		}
	}()
	rClient := redis.NewClient(&redis.Options{Addr: rln.Addr().String(), Protocol: 2})
	t.Cleanup(func() { rClient.Close() })
	SetRPCCache(rClient, 0)
	t.Cleanup(func() { SetRPCCache(nil, 0) })

	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := Mux(ctx, mux, utils.RouterMap{{
		Config:      &utils.RouterConfig{Name: "bmp-comm"},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}})
	t.Cleanup(func() { cancel(); <-done })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	for _, ver := range []string{"lookingglass 1.0", "lookingglass 1.1"} {
		hc := &http.Client{Transport: apiVersionHeaderTransport{base: srv.Client().Transport, value: ver}}
		c := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
			connecthttp.NewTransport(hc, srv.URL),
		))
		resp, err := c.ListCommunityDefinitions(context.Background(), &pb.ListCommunityDefinitionsRequest{
			Query: "Frankfurt",
			Limit: 10,
		})
		if err != nil {
			t.Fatalf("ListCommunityDefinitions (%s): %v", ver, err)
		}
		if len(resp.GetDefinitions()) != 1 {
			t.Fatalf("ListCommunityDefinitions (%s) len = %d, want 1", ver, len(resp.GetDefinitions()))
		}
	}

	http11 := &http.Client{Transport: apiVersionHeaderTransport{base: srv.Client().Transport, value: "lookingglass 1.1"}}
	cli11 := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(http11, srv.URL),
	))
	st, err := cli11.BGPRouteStream(context.Background(), &pb.BGPRouteStreamRequest{
		RouterId: 1,
		Target:   "203.0.113.0/24",
		Mode:     pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED,
	})
	if err != nil {
		t.Fatalf("BGPRouteStream: %v", err)
	}
	gotMeta := make(map[string]*pb.BGPCommunityMeta)
	for {
		msg, err := st.Receive()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("BGPRouteStream recv: %v", err)
		}
		if p := msg.GetPaths(); p != nil {
			for k, v := range p.GetCommunityMetadata() {
				gotMeta[k] = v
			}
		}
	}
	_ = st.Close()
	if gotMeta["65535:666"].GetDisplayLabel() != "BLACKHOLE" || gotMeta["203038:1:100"].GetDisplayLabel() != "IX · Frankfurt" {
		t.Fatalf("BGPRouteStream missing community metadata: %+v", gotMeta)
	}
}

// TestGetRoutersPaginationAndOverflow verifies pagination boundaries and guards
// against uint32 wraparound OOM/panic on extreme Limit/PageToken inputs.
func TestGetRoutersPaginationAndOverflow(t *testing.T) {
	rts := make(utils.RouterMap, 4)
	for i := range rts {
		rts[i] = &utils.RouterInstance{
			Config:      &utils.RouterConfig{Name: "rt-" + strconv.Itoa(i+1)},
			HealthCheck: &utils.HealthCheck{Healthy: true},
		}
	}
	svc := NewLookingGlassService(context.Background(), rts)
	ctx := context.Background()

	// 1. uint32 overflow inputs must return empty cleanly without panic or OOM.
	resp, err := svc.GetRouters(ctx, &pb.GetRoutersRequest{
		Limit:     math.MaxUint32,
		PageToken: math.MaxUint32,
	})
	if err != nil {
		t.Fatalf("GetRouters overflow inputs: %v", err)
	}
	if len(resp.GetRouters()) != 0 || resp.GetNextPage() != 0 {
		t.Errorf("overflow GetRouters = (%d routers, next=%d), want (0, 0)", len(resp.GetRouters()), resp.GetNextPage())
	}

	// 2. Limit exceeding maxRoutersPageSize clamps cleanly and returns all routers on page 1.
	resp, err = svc.GetRouters(ctx, &pb.GetRoutersRequest{
		Limit:     math.MaxUint32,
		PageToken: 1,
	})
	if err != nil {
		t.Fatalf("GetRouters huge limit: %v", err)
	}
	if len(resp.GetRouters()) != 4 || resp.GetNextPage() != 0 {
		t.Errorf("huge limit page 1 = (%d routers, next=%d), want (4, 0)", len(resp.GetRouters()), resp.GetNextPage())
	}

	// 3. Exact pagination boundaries (start < total and start == total).
	resp, err = svc.GetRouters(ctx, &pb.GetRoutersRequest{Limit: 2, PageToken: 2})
	if err != nil {
		t.Fatalf("GetRouters page 2: %v", err)
	}
	if len(resp.GetRouters()) != 2 || resp.GetNextPage() != 0 || resp.GetRouters()[0].GetId() != 3 {
		t.Errorf("page 2 = (%d routers, next=%d), want (2, 0, first id 3)", len(resp.GetRouters()), resp.GetNextPage())
	}

	resp, err = svc.GetRouters(ctx, &pb.GetRoutersRequest{Limit: 2, PageToken: 3})
	if err != nil {
		t.Fatalf("GetRouters page 3 (start == total): %v", err)
	}
	if len(resp.GetRouters()) != 0 || resp.GetNextPage() != 0 {
		t.Errorf("page 3 (start == total) = (%d routers, next=%d), want (0, 0)", len(resp.GetRouters()), resp.GetNextPage())
	}
}

// TestPingTracerouteRejectsNonPublicTargets verifies H-1 blocking across unary
// and streaming Ping/Traceroute while allowing private prefixes in BGPRoute.
func TestPingTracerouteRejectsNonPublicTargets(t *testing.T) {
	sshAddr := startExecRecorder(t, make(chan string, 4))
	ri := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "rt1", Hostname: sshAddr, Username: "u", SSHPoolSize: 0},
		Router:      mockGrpcRouter{},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}
	srv := NewLookingGlassService(context.Background(), utils.RouterMap{ri})
	c := newServer(srv)
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(connectinprocess.New(c)))
	ctx := context.Background()

	nonPublic := []string{
		"10.0.0.1", "172.16.0.1", "192.168.1.1", "127.0.0.1",
		"169.254.169.254", "100.64.0.1", "224.0.0.1", "255.255.255.255",
		"0.0.0.0", "fe80::1", "fc00::1", "::1", "::", "localhost",
	}
	for _, target := range nonPublic {
		if _, err := cli.Ping(ctx, &pb.PingRequest{RouterId: 1, Target: target}); err == nil {
			t.Errorf("Ping(%q) succeeded, want invalid target error", target)
		}
		if _, err := cli.Traceroute(ctx, &pb.TracerouteRequest{RouterId: 1, Target: target}); err == nil {
			t.Errorf("Traceroute(%q) succeeded, want invalid target error", target)
		}
		stP, err := cli.PingStream(ctx, &pb.PingStreamRequest{RouterId: 1, Target: target})
		if err == nil {
			_, err = stP.Receive()
			_ = stP.Close()
		}
		if err == nil {
			t.Errorf("PingStream(%q) succeeded, want invalid target error", target)
		}
		stT, err := cli.TracerouteStream(ctx, &pb.TracerouteStreamRequest{RouterId: 1, Target: target})
		if err == nil {
			_, err = stT.Receive()
			_ = stT.Close()
		}
		if err == nil {
			t.Errorf("TracerouteStream(%q) succeeded, want invalid target error", target)
		}
	}

	// BGPRoute continues to accept RFC 1918 / internal prefixes.
	if _, err := cli.BGPRoute(ctx, &pb.BGPRouteRequest{RouterId: 1, Target: "10.0.0.0/8"}); err != nil {
		t.Errorf("BGPRoute(10.0.0.0/8) failed: %v", err)
	}
}

// TestCacheKeyNormalizationAndRawOnlyCaching verifies H-5 protections:
// canonical IP/CIDR keys, Ping/Traceroute ignoring CIDR masks, SSH BGPPeerRoutes
// ignoring pagination args, Limit=0 stream caching, and RAW_ONLY non-poisoning caching.
func TestCacheKeyNormalizationAndRawOnlyCaching(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	var mu sync.Mutex
	store := make(map[string]string)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 65536)
				for {
					n, err := conn.Read(buf)
					if err != nil {
						return
					}
					req := string(buf[:n])
					lower := strings.ToLower(req)
					switch {
					case strings.Contains(lower, "hello"):
						conn.Write([]byte("-ERR unknown command\r\n"))
					case strings.Contains(lower, "setinfo"):
						conn.Write([]byte("+OK\r\n+OK\r\n"))
					case strings.Contains(lower, "hlen") || strings.Contains(lower, "hgetall"):
						conn.Write([]byte(":0\r\n"))
					case strings.Contains(lower, "get"):
						parts := strings.Split(req, "\r\n")
						key := ""
						for idx, p := range parts {
							if strings.ToLower(p) == "get" && idx+2 < len(parts) {
								key = parts[idx+2]
								break
							}
						}
						mu.Lock()
						val, ok := store[key]
						mu.Unlock()
						if !ok {
							conn.Write([]byte("$-1\r\n"))
						} else {
							conn.Write([]byte("$" + strconv.Itoa(len(val)) + "\r\n" + val + "\r\n"))
						}
					case strings.Contains(lower, "set"):
						parts := strings.Split(req, "\r\n")
						key, val := "", ""
						for idx, p := range parts {
							if strings.ToLower(p) == "set" && idx+4 < len(parts) {
								key = parts[idx+2]
								val = parts[idx+4]
								break
							}
						}
						mu.Lock()
						store[key] = val
						mu.Unlock()
						conn.Write([]byte("+OK\r\n"))
					default:
						conn.Write([]byte("+OK\r\n"))
					}
				}
			}(c)
		}
	}()

	rc := redis.NewClient(&redis.Options{Addr: ln.Addr().String(), Protocol: 2})
	defer rc.Close()
	SetRedis(rc)
	SetRPCCache(rc, time.Minute)
	defer SetRedis(nil)
	defer SetRPCCache(nil, 0)

	sshAddr := startExecRecorder(t, make(chan string, 32))
	ri := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "ssh-norm", Hostname: sshAddr, Username: "test", SSHPoolSize: 2},
		Router:      mockGrpcRouter{},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}
	srv := NewLookingGlassService(context.Background(), utils.RouterMap{ri})
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(connectinprocess.New(newServer(srv))))
	ctx := context.Background()

	// 1. Ping("1.1.1.1") -> Ping("1.1.1.1/24") -> HIT.
	if _, err := cli.Ping(ctx, &pb.PingRequest{RouterId: 1, Target: "1.1.1.1"}); err != nil {
		t.Fatalf("Ping 1: %v", err)
	}
	cCtx, info := connect.NewClientContext(ctx)
	if _, err := cli.Ping(cCtx, &pb.PingRequest{RouterId: 1, Target: "1.1.1.1/24"}); err != nil {
		t.Fatalf("Ping 2: %v", err)
	}
	if info.ResponseHeader().Get("X-Cache") != "HIT" {
		t.Errorf("Ping CIDR variant X-Cache = %q, want HIT", info.ResponseHeader().Get("X-Cache"))
	}

	// 2. BGPRoute("2001:0db8::0001/64") -> BGPRoute("2001:db8::1/64") -> HIT.
	if _, err := cli.BGPRoute(ctx, &pb.BGPRouteRequest{RouterId: 1, Target: "2001:0db8::0001/64"}); err != nil {
		t.Fatalf("BGPRoute 1: %v", err)
	}
	cCtx2, info2 := connect.NewClientContext(ctx)
	if _, err := cli.BGPRoute(cCtx2, &pb.BGPRouteRequest{RouterId: 1, Target: "2001:db8::1/64"}); err != nil {
		t.Fatalf("BGPRoute 2: %v", err)
	}
	if info2.ResponseHeader().Get("X-Cache") != "HIT" {
		t.Errorf("BGPRoute canonical IPv6 X-Cache = %q, want HIT", info2.ResponseHeader().Get("X-Cache"))
	}

	// 3. SSH BGPPeerRoutes ignores limit/page_token for cache key.
	if _, err := cli.BGPPeerRoutes(ctx, &pb.BGPPeerRoutesRequest{
		RouterId: 1, PeerIp: "192.0.2.1", QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED, Limit: 10, PageToken: "1",
	}); err != nil {
		t.Fatalf("BGPPeerRoutes 1: %v", err)
	}
	cCtx3, info3 := connect.NewClientContext(ctx)
	if _, err := cli.BGPPeerRoutes(cCtx3, &pb.BGPPeerRoutesRequest{
		RouterId: 1, PeerIp: "192.0.2.1", QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_RECEIVED, Limit: 99, PageToken: "42",
	}); err != nil {
		t.Fatalf("BGPPeerRoutes 2: %v", err)
	}
	if info3.ResponseHeader().Get("X-Cache") != "HIT" {
		t.Errorf("SSH BGPPeerRoutes different pagination X-Cache = %q, want HIT", info3.ResponseHeader().Get("X-Cache"))
	}

	// 4. BGPPeerRoutesStream with Limit: 0 caches cleanly.
	drainPeerStream := func(c context.Context) error {
		st, err := cli.BGPPeerRoutesStream(c, &pb.BGPPeerRoutesStreamRequest{
			RouterId: 1, PeerIp: "192.0.2.2", QueryType: pb.PeerRouteQueryType_PEER_ROUTE_QUERY_TYPE_ACCEPTED, Limit: 0,
		})
		if err != nil {
			return err
		}
		for {
			if _, rerr := st.Receive(); errors.Is(rerr, io.EOF) {
				break
			} else if rerr != nil {
				return rerr
			}
		}
		return st.Close()
	}
	if err := drainPeerStream(ctx); err != nil {
		t.Fatalf("BGPPeerRoutesStream limit=0 (1): %v", err)
	}
	cCtx4, info4 := connect.NewClientContext(ctx)
	if err := drainPeerStream(cCtx4); err != nil {
		t.Fatalf("BGPPeerRoutesStream limit=0 (2): %v", err)
	}
	if info4.ResponseHeader().Get("X-Cache") != "HIT" {
		t.Errorf("BGPPeerRoutesStream Limit=0 X-Cache = %q, want HIT", info4.ResponseHeader().Get("X-Cache"))
	}

	// 5. Two consecutive RAW_ONLY PingStream calls hit :raw cache, without poisoning UNSPECIFIED.
	runPingStream := func(c context.Context, target string, mode pb.StreamMode) error {
		st, err := cli.PingStream(c, &pb.PingStreamRequest{RouterId: 1, Target: target, Mode: mode})
		if err != nil {
			return err
		}
		for {
			if _, rerr := st.Receive(); errors.Is(rerr, io.EOF) {
				break
			} else if rerr != nil {
				return rerr
			}
		}
		return st.Close()
	}
	if err := runPingStream(ctx, "8.8.4.4", pb.StreamMode_STREAM_MODE_RAW_ONLY); err != nil {
		t.Fatalf("RAW_ONLY 1: %v", err)
	}
	cCtx5, info5 := connect.NewClientContext(ctx)
	if err := runPingStream(cCtx5, "8.8.4.4", pb.StreamMode_STREAM_MODE_RAW_ONLY); err != nil {
		t.Fatalf("RAW_ONLY 2: %v", err)
	}
	if info5.ResponseHeader().Get("X-Cache") != "HIT" {
		t.Errorf("second RAW_ONLY call X-Cache = %q, want HIT", info5.ResponseHeader().Get("X-Cache"))
	}
	cCtx6, info6 := connect.NewClientContext(ctx)
	if err := runPingStream(cCtx6, "8.8.4.4", pb.StreamMode_STREAM_MODE_UNSPECIFIED); err != nil {
		t.Fatalf("UNSPECIFIED after RAW_ONLY: %v", err)
	}
	if info6.ResponseHeader().Get("X-Cache") == "HIT" {
		t.Errorf("RAW_ONLY poisoned primary cache for UNSPECIFIED mode")
	}
}
