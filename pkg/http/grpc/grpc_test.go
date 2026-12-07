package grpc

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/AS203038/looking-glass/pkg/utils"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/ssh"
)

// TestMuxAndHealthcheck verifies Mux mounting and healthcheck loop behavior.
func TestMuxAndHealthcheck(t *testing.T) {
	mux := http.NewServeMux()
	rts := utils.RouterMap{
		{
			Config:      &utils.RouterConfig{Name: "router1"},
			HealthCheck: &utils.HealthCheck{Healthy: false},
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	<-Mux(ctx, mux, rts)
	if _, checked := rts[0].HealthCheck.Snapshot(); !checked.IsZero() {
		t.Errorf("expected pre-cancelled Mux not to run startup healthcheck, got checked=%v", checked)
	}

	ctx2, cancel2 := context.WithCancel(context.Background())
	healthcheckInterval = 2 * time.Millisecond
	defer func() {
		healthcheckInterval = time.Minute
	}()

	mux2 := http.NewServeMux()
	done := Mux(ctx2, mux2, rts)
	time.Sleep(10 * time.Millisecond)
	cancel2()
	<-done
}

// TestProbeRouterOnce verifies the probeRouterOnce reachability state machine.
func TestProbeRouterOnce(t *testing.T) {
	log := slog.Default()

	r := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "router1"},
		HealthCheck: &utils.HealthCheck{Healthy: false},
	}

	probeRouterOnce(context.Background(), log, r)
	if r.HealthCheck.Healthy {
		t.Errorf("expected router to be unhealthy on SSH failure when Redis is nil")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock RESP server: %v", err)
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
					lowerReq := strings.ToLower(req)

					if strings.Contains(lowerReq, "setinfo") {
						c.Write([]byte("+OK\r\n+OK\r\n"))
					} else if strings.Contains(lowerReq, "setnx") {
						c.Write([]byte(":1\r\n"))
					} else if strings.Contains(lowerReq, "hlen") {
						c.Write([]byte(":1\r\n"))
					} else if strings.Contains(lowerReq, "get") {
						c.Write([]byte("$-1\r\n"))
					} else if strings.Contains(lowerReq, "hello") {
						c.Write([]byte("%1\r\n$5\r\nproto\r\n:2\r\n"))
					} else {
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{
		Addr:     ln.Addr().String(),
		Protocol: 2,
	})
	defer client.Close()

	SetRedis(client)
	defer SetRedis(nil)

	r2 := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "router2"},
		HealthCheck: &utils.HealthCheck{Healthy: false},
	}

	probeRouterOnce(context.Background(), log, r2)
	if !r2.HealthCheck.Healthy {
		t.Errorf("expected router to be healthy due to active BMP override")
	}

	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock RESP server 2: %v", err)
	}
	defer ln2.Close()

	mockStateJSON := `{"healthy":true,"checked":"2026-06-05T08:00:00Z","source":"peer-node"}`

	go func() {
		for {
			conn, err := ln2.Accept()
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
					lowerReq := strings.ToLower(req)

					if strings.Contains(lowerReq, "setinfo") {
						c.Write([]byte("+OK\r\n+OK\r\n"))
					} else if strings.Contains(lowerReq, "lg:health:lease:") {
						c.Write([]byte("$-1\r\n"))
					} else if strings.Contains(lowerReq, "hlen") {
						c.Write([]byte(":0\r\n"))
					} else if strings.Contains(lowerReq, "get") {
						c.Write([]byte("$" + strconv.Itoa(len(mockStateJSON)) + "\r\n" + mockStateJSON + "\r\n"))
					} else if strings.Contains(lowerReq, "hello") {
						c.Write([]byte("%1\r\n$5\r\nproto\r\n:2\r\n"))
					} else {
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client2 := redis.NewClient(&redis.Options{
		Addr:     ln2.Addr().String(),
		Protocol: 2,
	})
	defer client2.Close()

	SetRedis(client2)

	r3 := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "router3"},
		HealthCheck: &utils.HealthCheck{Healthy: false},
	}

	probeRouterOnce(context.Background(), log, r3)
	if !r3.HealthCheck.Healthy {
		t.Errorf("expected router to adopt peer health check state and be healthy")
	}

	ln3, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock RESP server 3: %v", err)
	}
	defer ln3.Close()

	go func() {
		for {
			conn, err := ln3.Accept()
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
					lowerReq := strings.ToLower(req)

					if strings.Contains(lowerReq, "setinfo") {
						c.Write([]byte("+OK\r\n+OK\r\n"))
					} else if strings.Contains(lowerReq, "lg:health:lease:") {
						c.Write([]byte("$-1\r\n"))
					} else if strings.Contains(lowerReq, "hlen") {
						c.Write([]byte(":0\r\n"))
					} else if strings.Contains(lowerReq, "get") {
						c.Write([]byte("-ERR mock redis error\r\n"))
					} else if strings.Contains(lowerReq, "hello") {
						c.Write([]byte("%1\r\n$5\r\nproto\r\n:2\r\n"))
					} else {
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client3 := redis.NewClient(&redis.Options{
		Addr:     ln3.Addr().String(),
		Protocol: 2,
	})
	defer client3.Close()

	SetRedis(client3)

	r4 := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "router4"},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}

	probeRouterOnce(context.Background(), log, r4)
	if r4.HealthCheck.Healthy {
		t.Errorf("expected router to fall back to local probe (unhealthy) on state read failure")
	}

	ln4, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock RESP server 4: %v", err)
	}
	defer ln4.Close()

	go func() {
		for {
			conn, err := ln4.Accept()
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
					lowerReq := strings.ToLower(req)

					if strings.Contains(lowerReq, "setinfo") {
						c.Write([]byte("+OK\r\n+OK\r\n"))
					} else if strings.Contains(lowerReq, "lg:health:lease:") {
						c.Write([]byte("$-1\r\n"))
					} else if strings.Contains(lowerReq, "hlen") {
						c.Write([]byte(":0\r\n"))
					} else if strings.Contains(lowerReq, "get") {
						c.Write([]byte("$-1\r\n"))
					} else if strings.Contains(lowerReq, "hello") {
						c.Write([]byte("%1\r\n$5\r\nproto\r\n:2\r\n"))
					} else {
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client4 := redis.NewClient(&redis.Options{
		Addr:     ln4.Addr().String(),
		Protocol: 2,
	})
	defer client4.Close()

	SetRedis(client4)

	r5 := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "router5"},
		HealthCheck: &utils.HealthCheck{Healthy: false},
	}

	probeRouterOnce(context.Background(), log, r5)
	if r5.HealthCheck.Healthy {
		t.Errorf("expected router to skip state transition and remain unhealthy when peer state is not yet published")
	}

	r5.HealthCheck.Healthy = false
	SetRedis(nil)
}

// TestProbeRouterOnceNoCredentials verifies healthcheck when SSH credentials are not configured.
func TestProbeRouterOnceNoCredentials(t *testing.T) {
	log := slog.Default()

	// Setup a mock RESP server that returns count > 0 for hlen
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock RESP server: %v", err)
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
					lowerReq := strings.ToLower(req)

					if strings.Contains(lowerReq, "setinfo") {
						c.Write([]byte("+OK\r\n+OK\r\n"))
					} else if strings.Contains(lowerReq, "hlen") {
						c.Write([]byte(":1\r\n")) // HLEN > 0 (BMP Active)
					} else if strings.Contains(lowerReq, "get") {
						c.Write([]byte("$-1\r\n"))
					} else if strings.Contains(lowerReq, "hello") {
						c.Write([]byte("%1\r\n$5\r\nproto\r\n:2\r\n"))
					} else {
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{
		Addr:     ln.Addr().String(),
		Protocol: 2,
	})
	defer client.Close()

	SetRedis(client)
	defer SetRedis(nil)

	// Case 1: No SSH credentials, BMP is active (hlen > 0). Router should be healthy.
	rActive := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "router_active"}, // has no username/password/sshkey
		HealthCheck: &utils.HealthCheck{Healthy: false},
	}
	probeRouterOnce(context.Background(), log, rActive)
	if !rActive.HealthCheck.Healthy {
		t.Errorf("expected router to be healthy when SSH credentials are not configured but BMP is active")
	}

	// Case 2: No SSH credentials, BMP is inactive.
	// Let's stop the previous mock server and start one where hlen returns 0
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start second mock RESP server: %v", err)
	}
	defer ln2.Close()

	go func() {
		for {
			conn, err := ln2.Accept()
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
					lowerReq := strings.ToLower(req)

					if strings.Contains(lowerReq, "setinfo") {
						c.Write([]byte("+OK\r\n+OK\r\n"))
					} else if strings.Contains(lowerReq, "hlen") {
						c.Write([]byte(":0\r\n")) // HLEN = 0 (BMP Inactive)
					} else if strings.Contains(lowerReq, "get") {
						c.Write([]byte("$-1\r\n"))
					} else if strings.Contains(lowerReq, "hello") {
						c.Write([]byte("%1\r\n$5\r\nproto\r\n:2\r\n"))
					} else {
						c.Write([]byte("+OK\r\n"))
					}
				}
			}(conn)
		}
	}()

	client2 := redis.NewClient(&redis.Options{
		Addr:     ln2.Addr().String(),
		Protocol: 2,
	})
	defer client2.Close()

	SetRedis(client2)

	rInactive := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "router_inactive"},
		HealthCheck: &utils.HealthCheck{Healthy: true},
	}
	probeRouterOnce(context.Background(), log, rInactive)
	if rInactive.HealthCheck.Healthy {
		t.Errorf("expected router to be unhealthy when SSH credentials are not configured and BMP is inactive")
	}
}

func waitForInitialHealthcheck(t *testing.T, rts ...*utils.RouterInstance) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		allChecked := true
		for _, r := range rts {
			if _, checked := r.HealthCheck.Snapshot(); checked.IsZero() {
				allChecked = false
				break
			}
		}
		if allChecked {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for initial healthcheck sweep")
}

func startHealthSSHServer(t *testing.T, dials *atomic.Int32) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					_ = c.Close()
					return
				}
				dials.Add(1)
				go ssh.DiscardRequests(reqs)
				go func() {
					for nc := range chans {
						_ = nc.Reject(ssh.UnknownChannelType, "unused")
					}
				}()
				_ = sc.Wait()
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func startHealthMockRedis(t *testing.T, handler func(lowerReq string) (resp string, closeConn bool)) *redis.Client {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start mock RESP server: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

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
					lowerReq := strings.ToLower(string(buf[:n]))
					if strings.Contains(lowerReq, "setinfo") {
						cnt := strings.Count(lowerReq, "setinfo")
						_, _ = c.Write([]byte(strings.Repeat("+OK\r\n", cnt)))
						continue
					}
					if strings.Contains(lowerReq, "hello") {
						_, _ = c.Write([]byte("%1\r\n$5\r\nproto\r\n:2\r\n"))
						continue
					}
					resp, shouldClose := handler(lowerReq)
					if resp != "" {
						_, _ = c.Write([]byte(resp))
					}
					if shouldClose {
						return
					}
				}
			}(conn)
		}
	}()

	client := redis.NewClient(&redis.Options{
		Addr:     ln.Addr().String(),
		Protocol: 2,
	})
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestStartupHealthcheckUncoordinated(t *testing.T) {
	prevInterval := healthcheckInterval
	healthcheckInterval = time.Hour
	t.Cleanup(func() { healthcheckInterval = prevInterval })

	SetRedis(nil)
	t.Cleanup(func() { SetRedis(nil) })

	var dials atomic.Int32
	addr := startHealthSSHServer(t, &dials)

	rts := utils.RouterMap{
		{
			Config:      &utils.RouterConfig{Name: "uncoord-r1", Hostname: addr, Username: "test"},
			HealthCheck: &utils.HealthCheck{},
		},
		{
			Config:      &utils.RouterConfig{Name: "uncoord-r2", Hostname: addr, Username: "test"},
			HealthCheck: &utils.HealthCheck{},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := Mux(ctx, mux, rts)
	t.Cleanup(func() {
		cancel()
		<-done
	})

	waitForInitialHealthcheck(t, rts...)

	for _, r := range rts {
		healthy, checked := r.HealthCheck.Snapshot()
		if !healthy || checked.IsZero() {
			t.Errorf("router %s: got healthy=%v checked=%v, want healthy=true and non-zero checked", r.Config.Name, healthy, checked)
		}
	}
	if got := dials.Load(); got < 2 {
		t.Errorf("expected at least 2 SSH dials on uncoordinated startup, got %d", got)
	}

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
	))
	resp, err := cli.GetRouters(context.Background(), &pb.GetRoutersRequest{Limit: 10})
	if err != nil {
		t.Fatalf("GetRouters: %v", err)
	}
	if len(resp.GetRouters()) != 2 {
		t.Fatalf("GetRouters returned %d routers, want 2", len(resp.GetRouters()))
	}
	for _, r := range resp.GetRouters() {
		if !r.GetHealth().GetHealthy() {
			t.Errorf("GetRouters router %s healthy=false, want true", r.GetName())
		}
	}
}

func TestStartupHealthcheckCoordinatedLeader(t *testing.T) {
	prevInterval := healthcheckInterval
	healthcheckInterval = time.Hour
	t.Cleanup(func() { healthcheckInterval = prevInterval })

	published := make(chan struct{}, 1)
	client := startHealthMockRedis(t, func(lowerReq string) (string, bool) {
		switch {
		case strings.Contains(lowerReq, "lg:health:lease:"):
			return "+OK\r\n", false
		case strings.Contains(lowerReq, "lg:health:state:") && strings.Contains(lowerReq, "set"):
			select {
			case published <- struct{}{}:
			default:
			}
			return "+OK\r\n", false
		case strings.Contains(lowerReq, "hlen"):
			return ":0\r\n", false
		default:
			return "+OK\r\n", false
		}
	})

	SetRedis(nil)
	t.Cleanup(func() { SetRedis(nil) })
	SetRedis(client)

	var dials atomic.Int32
	addr := startHealthSSHServer(t, &dials)

	rts := utils.RouterMap{
		{
			Config:      &utils.RouterConfig{Name: "leader-r1", Hostname: addr, Username: "test"},
			HealthCheck: &utils.HealthCheck{},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := Mux(ctx, mux, rts)
	t.Cleanup(func() {
		cancel()
		<-done
	})

	waitForInitialHealthcheck(t, rts...)

	select {
	case <-published:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for leader to publish health state to Redis")
	}

	healthy, checked := rts[0].HealthCheck.Snapshot()
	if !healthy || checked.IsZero() {
		t.Errorf("got healthy=%v checked=%v, want healthy=true and non-zero checked", healthy, checked)
	}
	if got := dials.Load(); got != 1 {
		t.Errorf("expected 1 SSH dial when instance wins lease, got %d", got)
	}
}

func TestStartupHealthcheckCoordinatedFollower(t *testing.T) {
	t.Run("adopts published peer state", func(t *testing.T) {
		prevInterval := healthcheckInterval
		healthcheckInterval = time.Hour
		t.Cleanup(func() { healthcheckInterval = prevInterval })

		mockStateJSON := `{"healthy":true,"checked":"2026-06-05T08:00:00Z","source":"leader-node"}`
		client := startHealthMockRedis(t, func(lowerReq string) (string, bool) {
			switch {
			case strings.Contains(lowerReq, "lg:health:lease:"):
				return "$-1\r\n", false
			case strings.Contains(lowerReq, "lg:health:state:") && strings.Contains(lowerReq, "get"):
				return "$" + strconv.Itoa(len(mockStateJSON)) + "\r\n" + mockStateJSON + "\r\n", false
			case strings.Contains(lowerReq, "hlen"):
				return ":0\r\n", false
			default:
				return "+OK\r\n", false
			}
		})

		SetRedis(nil)
		t.Cleanup(func() { SetRedis(nil) })
		SetRedis(client)

		var dials atomic.Int32
		addr := startHealthSSHServer(t, &dials)

		rts := utils.RouterMap{
			{
				Config:      &utils.RouterConfig{Name: "follower-r1", Hostname: addr, Username: "test"},
				HealthCheck: &utils.HealthCheck{},
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		mux := http.NewServeMux()
		done := Mux(ctx, mux, rts)
		t.Cleanup(func() {
			cancel()
			<-done
		})

		waitForInitialHealthcheck(t, rts...)

		healthy, checked := rts[0].HealthCheck.Snapshot()
		wantChecked, _ := time.Parse(time.RFC3339, "2026-06-05T08:00:00Z")
		if !healthy || !checked.Equal(wantChecked) {
			t.Errorf("got healthy=%v checked=%v, want healthy=true checked=%v", healthy, checked, wantChecked)
		}
		if got := dials.Load(); got != 0 {
			t.Errorf("expected 0 SSH dials when follower adopts peer state, got %d", got)
		}
	})

	t.Run("skips when peer state not yet published", func(t *testing.T) {
		prevInterval := healthcheckInterval
		healthcheckInterval = time.Hour
		t.Cleanup(func() { healthcheckInterval = prevInterval })

		stateChecked := make(chan struct{}, 1)
		client := startHealthMockRedis(t, func(lowerReq string) (string, bool) {
			switch {
			case strings.Contains(lowerReq, "lg:health:lease:"):
				return "$-1\r\n", false
			case strings.Contains(lowerReq, "lg:health:state:") && strings.Contains(lowerReq, "get"):
				select {
				case stateChecked <- struct{}{}:
				default:
				}
				return "$-1\r\n", false
			case strings.Contains(lowerReq, "hlen"):
				return ":0\r\n", false
			default:
				return "+OK\r\n", false
			}
		})

		SetRedis(nil)
		t.Cleanup(func() { SetRedis(nil) })
		SetRedis(client)

		var dials atomic.Int32
		addr := startHealthSSHServer(t, &dials)

		rts := utils.RouterMap{
			{
				Config:      &utils.RouterConfig{Name: "follower-r2", Hostname: addr, Username: "test"},
				HealthCheck: &utils.HealthCheck{},
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		mux := http.NewServeMux()
		done := Mux(ctx, mux, rts)
		t.Cleanup(func() {
			cancel()
			<-done
		})

		select {
		case <-stateChecked:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for follower to check peer state in Redis")
		}
		// Wait briefly for probeRouterOnce to finish returning before inspecting state.
		cancel()
		<-done

		healthy, checked := rts[0].HealthCheck.Snapshot()
		if healthy || !checked.IsZero() {
			t.Errorf("got healthy=%v checked=%v, want healthy=false and zero checked", healthy, checked)
		}
		if got := dials.Load(); got != 0 {
			t.Errorf("expected 0 SSH dials when peer state unpublished, got %d", got)
		}
	})
}

func TestProbeRouterOnceLeaseErrorFallback(t *testing.T) {
	var getCalled atomic.Bool
	client := startHealthMockRedis(t, func(lowerReq string) (string, bool) {
		switch {
		case strings.Contains(lowerReq, "lg:health:lease:"):
			return "-ERR redis down\r\n", false
		case strings.Contains(lowerReq, "lg:health:state:") && strings.Contains(lowerReq, "get"):
			getCalled.Store(true)
			return "$-1\r\n", false
		case strings.Contains(lowerReq, "hlen"):
			return ":0\r\n", false
		default:
			return "+OK\r\n", false
		}
	})

	SetRedis(client)
	t.Cleanup(func() { SetRedis(nil) })

	var dials atomic.Int32
	addr := startHealthSSHServer(t, &dials)

	r := &utils.RouterInstance{
		Config:      &utils.RouterConfig{Name: "err-fallback", Hostname: addr, Username: "test"},
		HealthCheck: &utils.HealthCheck{},
	}

	probeRouterOnce(context.Background(), slog.Default(), r)

	healthy, checked := r.HealthCheck.Snapshot()
	if !healthy || checked.IsZero() {
		t.Errorf("got healthy=%v checked=%v, want healthy=true and non-zero checked", healthy, checked)
	}
	if got := dials.Load(); got != 1 {
		t.Errorf("expected 1 SSH dial on lease error fallback, got %d", got)
	}
	if getCalled.Load() {
		t.Errorf("expected no redundant GET lg:health:state on lease acquire error")
	}
}

// TestMetricsInterceptorAndShortProcedureName verifies procedure extraction and ConnectRPC interceptor metrics recording.
func TestMetricsInterceptorAndShortProcedureName(t *testing.T) {
	if got := shortProcedureName("/lookingglass.v0.LookingGlassService/Ping"); got != "Ping" {
		t.Errorf("shortProcedureName full = %q, want Ping", got)
	}
	if got := shortProcedureName(""); got != "unknown" {
		t.Errorf("shortProcedureName empty = %q, want unknown", got)
	}
	if got := shortProcedureName("Ping"); got != "Ping" {
		t.Errorf("shortProcedureName bare = %q, want Ping", got)
	}

	reg := metrics.New(metrics.Options{})
	prev := metrics.SetDefault(reg)
	defer metrics.SetDefault(prev)

	srv := newServer(&LookingGlassService{})
	if srv == nil {
		t.Fatal("newServer returned nil")
	}
	mux := http.NewServeMux()
	connecthttp.Mount(mux, srv)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	client := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(ts.Client(), ts.URL),
	))
	_, _ = client.GetRouters(context.Background(), &pb.GetRoutersRequest{})

	fams, err := reg.Gatherer().Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	found := false
	for _, mf := range fams {
		if mf.GetName() == "looking_glass_rpc_requests_total" && len(mf.GetMetric()) > 0 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected looking_glass_rpc_requests_total after GetRouters call")
	}
}
