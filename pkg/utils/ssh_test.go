package utils

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AS203038/looking-glass/pkg/errs"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

var mockRejectSession = false

// TestSSHPool verifies connection pooling liveness, recycle, and fail-fast operations, and tests SSHExec and command execution.
func TestSSHPoolAndExec(t *testing.T) {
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
					if mockRejectSession || newChan.ChannelType() != "session" {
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
								// Parse command payload
								cmdStr := string(req.Payload)
								req.Reply(true, nil)

								if strings.Contains(cmdStr, "fail") {
									// Simulate standard error and exit status 1
									channel.Stderr().Write([]byte("mock exec command failed with error"))
									exitStatus := []byte{0, 0, 0, 1} // exit-status 1
									channel.SendRequest("exit-status", false, exitStatus)
								} else {
									// Simulate standard output success and exit status 0
									channel.Write([]byte("mock-execution-output"))
									exitStatus := []byte{0, 0, 0, 0} // exit-status 0
									channel.SendRequest("exit-status", false, exitStatus)
								}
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

	clientConfig := &ssh.ClientConfig{
		User:            "test",
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	}
	newConfig := func() (*ssh.ClientConfig, error) { return clientConfig, nil }

	router := &RouterConfig{
		Name:        "test-router",
		Hostname:    addr,
		Username:    "test",
		Password:    "password",
		SSHPoolSize: 2,
	}

	pool := getPool(router)
	if pool.maxSize != 2 {
		t.Errorf("expected pool maxSize 2, got %v", pool.maxSize)
	}

	// 1. Checkout on empty pool
	client1, err := pool.Checkout(context.Background(), router, true, newConfig)
	if err != nil {
		t.Fatalf("failed to checkout client1: %v", err)
	}

	// Verify liveness
	if !isAlive(context.Background(), client1) {
		t.Errorf("expected client1 to be alive")
	}

	// Recycle client1 to pool (success=true)
	pool.Recycle(client1, router, true)

	// 2. Checkout on non-empty pool (reused)
	client2, err := pool.Checkout(context.Background(), router, true, newConfig)
	if err != nil {
		t.Fatalf("failed to checkout client2: %v", err)
	}
	if client2 != client1 {
		t.Errorf("expected to reuse the same client connection")
	}

	// 3. Checkout a second connection concurrently (pool maxSize is 2)
	client3, err := pool.Checkout(context.Background(), router, true, newConfig)
	if err != nil {
		t.Fatalf("failed to checkout client3: %v", err)
	}

	// 4. Try to checkout a third connection (should fail-fast immediately because maxSize is 2)
	client4, err := pool.Checkout(context.Background(), router, true, newConfig)
	if err == nil {
		client4.Close()
		t.Errorf("expected fail-fast error on third checkout when pool is fully utilized")
	} else if !errors.Is(err, errs.PoolExhausted) {
		t.Errorf("expected errs.PoolExhausted, got %v", err)
	}

	// Recycle both connections
	pool.Recycle(client2, router, true)
	pool.Recycle(client3, router, true)

	// Test Recycle with excess connection (pool maxSize is 2, conns has client2 and client3)
	clientExtra, err := ssh.Dial("tcp", addr, clientConfig)
	if err != nil {
		t.Fatalf("failed to dial extra client: %v", err)
	}
	pool.Recycle(clientExtra, router, true)

	// Add a dead connection to the pool to test dead-connection checkout filtering (isAlive = false)
	clientDead, err := pool.Checkout(context.Background(), router, true, newConfig)
	if err != nil {
		t.Fatalf("checkout failed: %v", err)
	}
	clientDead.Close() // make it dead
	pool.mu.Lock()
	pool.conns = append(pool.conns, clientDead)
	pool.mu.Unlock()

	// Checkout should detect clientDead, discard it, and dial/return a new alive connection!
	clientAlive, err := pool.Checkout(context.Background(), router, true, newConfig)
	if err != nil {
		t.Fatalf("checkout failed: %v", err)
	}
	if clientAlive == clientDead {
		t.Errorf("expected to get a new client connection, not the dead one")
	}
	pool.Recycle(clientAlive, router, true)

	// Recycle with success=false (discard failed connection)
	clientFail, err := pool.Checkout(context.Background(), router, true, newConfig)
	if err != nil {
		t.Fatalf("checkout failed: %v", err)
	}
	pool.Recycle(clientFail, router, false)

	// Test routerAttrs with nil router
	attrsNil := routerAttrs(nil)
	if len(attrsNil) != 1 || attrsNil[0].Value.String() != "<nil>" {
		t.Errorf("expected <nil> router attribute")
	}

	// 5. Test SSHExec with connection pooling
	out, err := SSHExec(context.Background(), router, []string{"show bgp summary", "show version"})
	if err != nil {
		t.Fatalf("pooled SSHExec failed: %v", err)
	}
	if len(out) != 2 || out[0] != "mock-execution-output" || out[1] != "mock-execution-output" {
		t.Errorf("unexpected output from pooled SSHExec: %v", out)
	}

	// Test SSHExec with empty command list
	outEmpty, err := SSHExec(context.Background(), router, []string{})
	if err != nil || len(outEmpty) != 0 {
		t.Errorf("expected empty output, got %v, err %v", outEmpty, err)
	}

	// 6. Test SSHExec with failed command execution
	_, err = SSHExec(context.Background(), router, []string{"show fail"})
	if !errors.Is(err, errs.ExecFailed) {
		t.Errorf("expected errs.ExecFailed for failed command, got %v", err)
	}

	// 7. Test SSHExec unpooled path
	routerUnpooled := &RouterConfig{
		Name:        "test-router-unpooled",
		Hostname:    addr,
		Username:    "test",
		Password:    "password",
		SSHPoolSize: 0,
	}

	outUnpooled, err := SSHExec(context.Background(), routerUnpooled, []string{"show bgp summary"})
	if err != nil {
		t.Fatalf("unpooled SSHExec failed: %v", err)
	}
	if len(outUnpooled) != 1 || outUnpooled[0] != "mock-execution-output" {
		t.Errorf("unexpected output from unpooled SSHExec: %v", outUnpooled)
	}

	// Test unpooled SSHExec command execution failure
	_, err = SSHExec(context.Background(), routerUnpooled, []string{"show fail"})
	if !errors.Is(err, errs.ExecFailed) {
		t.Errorf("expected errs.ExecFailed for unpooled command failure, got %v", err)
	}

	// 8. Test SSHExec checkout failure on unreachable host
	routerUnreachable := &RouterConfig{
		Name:        "test-router-unreachable",
		Hostname:    "127.0.0.1:1", // closed port
		Username:    "test",
		SSHPoolSize: 2,
	}
	_, err = SSHExec(context.Background(), routerUnreachable, []string{"show version"})
	if !errors.Is(err, errs.ConnectionFailed) {
		t.Errorf("expected errs.ConnectionFailed for unreachable host, got %v", err)
	}

	// 9. Test unpooled SSHExec dial failure on unreachable host
	routerUnpooledUnreachable := &RouterConfig{
		Name:        "test-router-unpooled-unreachable",
		Hostname:    "127.0.0.1:1", // closed port
		Username:    "test",
		SSHPoolSize: 0,
	}
	_, err = SSHExec(context.Background(), routerUnpooledUnreachable, []string{"show version"})
	if !errors.Is(err, errs.ConnectionFailed) {
		t.Errorf("expected errs.ConnectionFailed for unpooled unreachable host, got %v", err)
	}

	// 11. Test SSHExec auth config failure (invalid private key path)
	routerBadKey := &RouterConfig{
		Name:        "test-router-badkey",
		Hostname:    addr,
		Username:    "test",
		SSHKey:      "non-existent-key.pem",
		SSHPoolSize: 0,
	}
	_, err = SSHExec(context.Background(), routerBadKey, []string{"show version"})
	if !errors.Is(err, errs.AuthFailed) {
		t.Errorf("expected errs.AuthFailed (bad key path), got %v", err)
	}

	// 12. Test private key loading happy path
	// Marshal the generated RSA private key to PEM
	privateKeyPEM := x509.MarshalPKCS1PrivateKey(privateKey)
	pemBlock := &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: privateKeyPEM,
	}
	tmpKeyFile, err := os.CreateTemp("", "lg-test-key-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpKeyFile.Name())

	if err := pem.Encode(tmpKeyFile, pemBlock); err != nil {
		t.Fatal(err)
	}
	tmpKeyFile.Close()

	routerWithKey := &RouterConfig{
		Name:        "test-router-withkey",
		Hostname:    addr,
		Username:    "test",
		SSHKey:      tmpKeyFile.Name(),
		SSHPoolSize: 0,
	}
	outWithKey, err := SSHExec(context.Background(), routerWithKey, []string{"show version"})
	if err != nil {
		t.Fatalf("SSHExec with valid SSHKey failed: %v", err)
	}
	if len(outWithKey) != 1 || outWithKey[0] != "mock-execution-output" {
		t.Errorf("unexpected output from SSHKey SSHExec: %v", outWithKey)
	}

	// 13. Test SSHExec session creation failure (NewSession returns error)
	mockRejectSession = true
	_, err = SSHExec(context.Background(), router, []string{"show version"})
	mockRejectSession = false
	if !errors.Is(err, errs.ExecFailed) {
		t.Errorf("expected errs.ExecFailed for session creation failure, got %v", err)
	}

	// Manually add another pool containing active connections to cover multiple pools in ClosePools
	pool2 := getPool(&RouterConfig{Name: "test-router-pool2", SSHPoolSize: 1})
	clientExtra2, err := ssh.Dial("tcp", addr, clientConfig)
	if err == nil {
		pool2.mu.Lock()
		pool2.conns = append(pool2.conns, clientExtra2)
		pool2.mu.Unlock()
	}

	// Test close pools
	ClosePools()

	p := getPool(router)
	if len(p.conns) != 0 {
		t.Errorf("expected conns to be empty after ClosePools, got %v", len(p.conns))
	}
}

// TestTruncate verifies that the truncate helper function works correctly.
func TestTruncate(t *testing.T) {
	cases := []struct {
		in       string
		n        int
		expected string
	}{
		{"hello", 10, "hello"},
		{"hello", 5, "hello"},
		{"hello world", 5, "hello…(truncated)"},
		{"", 5, ""},
	}

	for _, tc := range cases {
		got := truncate(tc.in, tc.n)
		if got != tc.expected {
			t.Errorf("truncate(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.expected)
		}
	}
}

// startKeepaliveStallServer starts an SSH server that answers each command. When stall is
// set, it stops answering global requests such as keepalives, like a half-open connection.
func startKeepaliveStallServer(t *testing.T, stall *atomic.Bool) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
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
				go func() {
					for req := range reqs {
						if !stall.Load() {
							req.Reply(true, nil)
						}
					}
				}()
				for newChan := range chans {
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func() {
						for req := range chReqs {
							req.Reply(true, nil)
							if req.Type == "exec" {
								ch.Write([]byte("output\n"))
								ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								ch.Close()
							}
						}
					}()
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// TestSSHExecKeepaliveTimeout verifies that an idle connection that stops answering
// keepalives does not hold the only pool slot: the request dials a new connection.
func TestSSHExecKeepaliveTimeout(t *testing.T) {
	old := sshKeepaliveTimeout
	sshKeepaliveTimeout = 200 * time.Millisecond
	t.Cleanup(func() { sshKeepaliveTimeout = old })

	var stall atomic.Bool
	addr := startKeepaliveStallServer(t, &stall)
	router := &RouterConfig{Name: "keepalive@" + addr, Hostname: addr, Username: "test", SSHPoolSize: 1}
	if _, err := SSHExec(context.Background(), router, []string{"show version"}); err != nil {
		t.Fatalf("first SSHExec: %v", err)
	}

	stall.Store(true)
	done := make(chan error, 1)
	go func() {
		_, err := SSHExec(context.Background(), router, []string{"show version"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("SSHExec with a stalled idle connection: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SSHExec did not return: the keepalive has no timeout")
	}
	pool := getPool(router)
	pool.mu.Lock()
	defer pool.mu.Unlock()
	if len(pool.conns) != 0 || pool.numOpen != 0 {
		t.Errorf("pool idle=%d open=%d, want the stalled connections discarded", len(pool.conns), pool.numOpen)
	}
}

// TestSSHExecHandshakeTimeout verifies that a device that accepts TCP but never
// completes the SSH handshake fails the request with errs.ConnectionFailed and
// frees the pool slot.
func TestSSHExecHandshakeTimeout(t *testing.T) {
	old := sshDialTimeout
	sshDialTimeout = 200 * time.Millisecond
	t.Cleanup(func() { sshDialTimeout = old })

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
		}
	}()
	addr := listener.Addr().String()

	for _, tc := range []struct {
		name     string
		poolSize int
	}{{"unpooled", 0}, {"pooled", 1}} {
		router := &RouterConfig{Name: "stall-" + tc.name + "@" + addr, Hostname: addr, Username: "test", Password: "x", SSHPoolSize: tc.poolSize}
		for i := range 2 {
			done := make(chan error, 1)
			go func() {
				_, err := SSHExec(context.Background(), router, []string{"show version"})
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, errs.ConnectionFailed) {
					t.Errorf("%s request %d: err = %v, want errs.ConnectionFailed", tc.name, i, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s request %d: SSHExec did not return", tc.name, i)
			}
		}
	}
}

// startCommandHangServer starts an SSH server where commands containing "hang" never reply,
// commands containing "slow" sleep for 120ms before replying, and all other commands reply immediately.
// When cmdCh is non-nil, each exec command string is sent to it.
func startCommandHangServer(t *testing.T, cmdCh chan<- string) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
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
					ch, chReqs, err := newChan.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer ch.Close()
						for req := range chReqs {
							req.Reply(true, nil)
							if req.Type != "exec" {
								continue
							}
							payload := string(req.Payload)
							if cmdCh != nil {
								select {
								case cmdCh <- payload:
								default:
								}
							}
							if strings.Contains(payload, "hang") {
								// Hold the channel open without replying until the client closes it.
								for range chReqs {
								}
								return
							}
							if strings.Contains(payload, "slow") {
								time.Sleep(120 * time.Millisecond)
							}
							ch.Write([]byte("output\n"))
							ch.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
							return
						}
					}()
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// TestSSHExecCommandTimeout verifies default sshCommandTimeout and per-device CommandTimeout
// return errs.ExecTimeout, discard the timed-out connection, and free the pool slot.
func TestSSHExecCommandTimeout(t *testing.T) {
	old := sshCommandTimeout
	sshCommandTimeout = 200 * time.Millisecond
	t.Cleanup(func() { sshCommandTimeout = old })

	addr := startCommandHangServer(t, nil)

	// 1. Default sshCommandTimeout path (CommandTimeout == 0).
	routerDefault := &RouterConfig{
		Name:        "cmd-timeout-default@" + addr,
		Hostname:    addr,
		Username:    "test",
		SSHPoolSize: 1,
	}
	start := time.Now()
	_, err := SSHExec(context.Background(), routerDefault, []string{"show hang"})
	if !errors.Is(err, errs.ExecTimeout) {
		t.Fatalf("default timeout err = %v, want errs.ExecTimeout", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("SSHExec took %v, default sshCommandTimeout did not apply", d)
	}

	pool := getPool(routerDefault)
	pool.mu.Lock()
	idle, open := len(pool.conns), pool.numOpen
	pool.mu.Unlock()
	if idle != 0 || open != 0 {
		t.Errorf("pool idle=%d open=%d after timeout, want 0 and 0", idle, open)
	}

	out, err := SSHExec(context.Background(), routerDefault, []string{"show version"})
	if err != nil || len(out) != 1 || out[0] != "output\n" {
		t.Errorf("SSHExec after timeout: out=%q err=%v, want output", out, err)
	}

	// 2. Per-device CommandTimeout override (shorter than sshCommandTimeout).
	sshCommandTimeout = 5 * time.Second
	routerOverride := &RouterConfig{
		Name:           "cmd-timeout-override@" + addr,
		Hostname:       addr,
		Username:       "test",
		SSHPoolSize:    1,
		CommandTimeout: 150 * time.Millisecond,
	}
	start = time.Now()
	_, err = SSHExec(context.Background(), routerOverride, []string{"show hang"})
	if !errors.Is(err, errs.ExecTimeout) {
		t.Fatalf("override timeout err = %v, want errs.ExecTimeout", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("SSHExec took %v, per-device CommandTimeout did not override sshCommandTimeout", d)
	}
}

// TestSSHExecMultiCommandTimeout verifies a single shared CommandTimeout bounds
// multi-command sequences and returns errs.ExecTimeout.
func TestSSHExecMultiCommandTimeout(t *testing.T) {
	addr := startCommandHangServer(t, nil)
	router := &RouterConfig{
		Name:           "cmd-timeout-multi@" + addr,
		Hostname:       addr,
		Username:       "test",
		SSHPoolSize:    1,
		CommandTimeout: 250 * time.Millisecond,
	}

	start := time.Now()
	_, err := SSHExec(context.Background(), router, []string{"show slow", "show hang"})
	if !errors.Is(err, errs.ExecTimeout) {
		t.Fatalf("err = %v, want errs.ExecTimeout", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("SSHExec took %v, shared timeout did not bound multi-command run", d)
	}
}

// TestSSHExecCallerCanceled verifies caller cancellation returns errs.ExecCanceled
// rather than errs.ExecTimeout and frees the pool slot.
func TestSSHExecCallerCanceled(t *testing.T) {
	old := sshCommandTimeout
	sshCommandTimeout = 5 * time.Second
	t.Cleanup(func() { sshCommandTimeout = old })

	cmdCh := make(chan string, 1)
	addr := startCommandHangServer(t, cmdCh)
	router := &RouterConfig{
		Name:        "cmd-canceled@" + addr,
		Hostname:    addr,
		Username:    "test",
		SSHPoolSize: 1,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := SSHExec(ctx, router, []string{"show hang"})
		done <- err
	}()

	select {
	case <-cmdCh:
	case <-time.After(5 * time.Second):
		t.Fatal("mock SSH server did not receive command")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, errs.ExecCanceled) {
			t.Fatalf("err = %v, want errs.ExecCanceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SSHExec did not return after cancel")
	}

	pool := getPool(router)
	pool.mu.Lock()
	idle, open := len(pool.conns), pool.numOpen
	pool.mu.Unlock()
	if idle != 0 || open != 0 {
		t.Errorf("pool idle=%d open=%d after cancel, want 0 and 0", idle, open)
	}
}

// TestSSHExecOutputAndStderrBounds verifies large stdout is rejected with errs.ExecFailed, large stderr is capped, and Checkout clears popped slots.
func TestSSHExecOutputAndStderrBounds(t *testing.T) {
	oldMax := maxSSHOutputBytes
	maxSSHOutputBytes = 64
	t.Cleanup(func() { maxSSHOutputBytes = oldMax })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	srvCfg := &ssh.ServerConfig{NoClientAuth: true}
	srvCfg.AddHostKey(signer)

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
								if payload.Command == "big-stdout" {
									_, _ = channel.Write([]byte(strings.Repeat("x", 256)))
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								} else if payload.Command == "big-stderr" {
									_, _ = channel.Stderr().Write([]byte(strings.Repeat("e", 1024)))
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 1})
								} else {
									_, _ = channel.Write([]byte("ok"))
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								}
								return
							}
						}
					}(ch, chReqs)
				}
			}()
		}
	}()

	router := &RouterConfig{
		Name:        "bounds@" + ln.Addr().String(),
		Hostname:    ln.Addr().String(),
		Username:    "test",
		SSHPoolSize: 1,
	}

	if _, err := SSHExec(context.Background(), router, []string{"big-stdout"}); !errors.Is(err, errs.ExecFailed) {
		t.Errorf("big-stdout err = %v, want errs.ExecFailed", err)
	}
	if _, err := SSHExec(context.Background(), router, []string{"big-stderr"}); !errors.Is(err, errs.ExecFailed) {
		t.Errorf("big-stderr err = %v, want errs.ExecFailed", err)
	}

	pool := getPool(router)
	c, err := pool.Checkout(context.Background(), router, true, func() (*ssh.ClientConfig, error) {
		return &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.InsecureIgnoreHostKey()}, nil
	})
	if err != nil {
		t.Fatalf("Checkout: %v", err)
	}
	pool.Recycle(c, router, true)
	c2, err := pool.Checkout(context.Background(), router, true, func() (*ssh.ClientConfig, error) {
		return &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.InsecureIgnoreHostKey()}, nil
	})
	if err != nil {
		t.Fatalf("Checkout 2: %v", err)
	}
	pool.mu.Lock()
	backing := pool.conns[:cap(pool.conns)]
	leaked := backing[0] != nil
	pool.mu.Unlock()
	if leaked {
		t.Errorf("expected popped pool slot to be zeroed in backing array")
	}
	pool.Recycle(c2, router, false)
}

// TestSSHExecStream verifies incremental chunk delivery, output bounds, timeout, and early abort releasing the pool slot.
func TestSSHExecStream(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	defer listener.Close()

	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("failed to create signer: %v", err)
	}
	srvCfg := &ssh.ServerConfig{NoClientAuth: true}
	srvCfg.AddHostKey(signer)

	go func() {
		for {
			conn, err := listener.Accept()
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
								switch payload.Command {
								case "multi":
									_, _ = channel.Write([]byte("line1\n"))
									time.Sleep(15 * time.Millisecond)
									_, _ = channel.Write([]byte("line2\ntail"))
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								case "hang":
									_, _ = channel.Write([]byte("first\n"))
									time.Sleep(160 * time.Millisecond)
									_, _ = channel.Write([]byte("second\n"))
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								case "trickle":
									for _, part := range []string{"c0\n", "c1\n", "c2\n", "c3\n"} {
										_, _ = channel.Write([]byte(part))
										time.Sleep(35 * time.Millisecond)
									}
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								case "slow_trickle":
									for {
										if _, err := channel.Write([]byte("x\n")); err != nil {
											return
										}
										time.Sleep(25 * time.Millisecond)
									}
								case "silent_hang":
									time.Sleep(500 * time.Millisecond)
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								case "big":
									_, _ = channel.Write([]byte(strings.Repeat("a", 512)))
									_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								}
								return
							}
						}
					}(ch, chReqs)
				}
			}()
		}
	}()

	router := &RouterConfig{
		Name:        "stream@" + listener.Addr().String(),
		Hostname:    listener.Addr().String(),
		Username:    "test",
		SSHPoolSize: 1,
	}

	var chunks []string
	var indices []int
	err = SSHExecStream(context.Background(), router, []string{"multi", "multi"}, func(cmdIndex int, chunk []byte) error {
		indices = append(indices, cmdIndex)
		chunks = append(chunks, string(chunk))
		return nil
	})
	if err != nil {
		t.Fatalf("SSHExecStream multi err = %v", err)
	}
	if len(chunks) < 4 {
		t.Fatalf("expected >=4 streamed chunks across 2 commands, got %d (%q)", len(chunks), chunks)
	}
	var cmd0, cmd1 strings.Builder
	for i, ch := range chunks {
		if indices[i] == 0 {
			cmd0.WriteString(ch)
		} else {
			cmd1.WriteString(ch)
		}
	}
	if cmd0.String() != "line1\nline2\ntail" || cmd1.String() != "line1\nline2\ntail" {
		t.Errorf("unexpected streamed output: cmd0=%q cmd1=%q", cmd0.String(), cmd1.String())
	}

	// Early abort via onChunk error must release the single pool slot immediately.
	abortErr := errors.New("client gone")
	err = SSHExecStream(context.Background(), router, []string{"hang"}, func(_ int, _ []byte) error {
		return abortErr
	})
	if !errors.Is(err, abortErr) {
		t.Fatalf("abort err = %v, want %v", err, abortErr)
	}
	pool := getPool(router)
	pool.mu.Lock()
	openAfterAbort := pool.numOpen
	pool.mu.Unlock()
	if openAfterAbort != 0 {
		t.Errorf("pool numOpen after abort = %d, want 0", openAfterAbort)
	}

	// Verify streaming is not capped by maxSSHOutputBytes (unary-only bound).
	oldMax := maxSSHOutputBytes
	maxSSHOutputBytes = 128
	var bigOut strings.Builder
	err = SSHExecStream(context.Background(), router, []string{"big"}, func(_ int, chunk []byte) error {
		bigOut.Write(chunk)
		return nil
	})
	maxSSHOutputBytes = oldMax
	if err != nil {
		t.Errorf("large stream err = %v, want nil", err)
	}
	if bigOut.Len() != 512 {
		t.Errorf("large stream output len = %d, want 512", bigOut.Len())
	}

	// Active multi-chunk stream whose total duration exceeds CommandTimeout succeeds while output keeps arriving.
	router.CommandTimeout = 80 * time.Millisecond
	var trickleOut strings.Builder
	err = SSHExecStream(context.Background(), router, []string{"trickle"}, func(_ int, chunk []byte) error {
		trickleOut.Write(chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("streaming trickle err = %v, want nil", err)
	}
	if trickleOut.String() != "c0\nc1\nc2\nc3\n" {
		t.Errorf("streaming trickle output = %q, want %q", trickleOut.String(), "c0\nc1\nc2\nc3\n")
	}

	// Mid-stream silent stall past CommandTimeout times out with errs.ExecTimeout and frees the pool slot.
	err = SSHExecStream(context.Background(), router, []string{"hang"}, func(_ int, _ []byte) error { return nil })
	if !errors.Is(err, errs.ExecTimeout) {
		t.Errorf("mid-stream stall err = %v, want errs.ExecTimeout", err)
	}
	pool.mu.Lock()
	openAfterStall := pool.numOpen
	pool.mu.Unlock()
	if openAfterStall != 0 {
		t.Errorf("pool numOpen after mid-stream stall = %d, want 0", openAfterStall)
	}

	// If no output arrives before CommandTimeout, the stream times out and frees the pool slot.
	err = SSHExecStream(context.Background(), router, []string{"silent_hang"}, func(_ int, _ []byte) error { return nil })
	if !errors.Is(err, errs.ExecTimeout) {
		t.Errorf("silent timeout stream err = %v, want errs.ExecTimeout", err)
	}
	pool.mu.Lock()
	openAfterTimeout := pool.numOpen
	pool.mu.Unlock()
	if openAfterTimeout != 0 {
		t.Errorf("pool numOpen after silent timeout = %d, want 0", openAfterTimeout)
	}

	// Subsequent command in a multi-command sequence that silently hangs also times out.
	err = SSHExecStream(context.Background(), router, []string{"multi", "silent_hang"}, func(_ int, _ []byte) error { return nil })
	if !errors.Is(err, errs.ExecTimeout) {
		t.Errorf("second-command silent timeout err = %v, want errs.ExecTimeout", err)
	}
	pool.mu.Lock()
	openAfterMultiTimeout := pool.numOpen
	pool.mu.Unlock()
	if openAfterMultiTimeout != 0 {
		t.Errorf("pool numOpen after second-command timeout = %d, want 0", openAfterMultiTimeout)
	}

	// A continuously trickling stream exceeding streamMaxDuration is bounded with errs.ExecTimeout.
	oldMaxDur := streamMaxDuration
	streamMaxDuration = 120 * time.Millisecond
	t.Cleanup(func() { streamMaxDuration = oldMaxDur })
	err = SSHExecStream(context.Background(), router, []string{"slow_trickle"}, func(_ int, _ []byte) error { return nil })
	streamMaxDuration = oldMaxDur
	if !errors.Is(err, errs.ExecTimeout) {
		t.Errorf("streamMaxDuration err = %v, want errs.ExecTimeout", err)
	}
	pool.mu.Lock()
	openAfterMaxDur := pool.numOpen
	pool.mu.Unlock()
	if openAfterMaxDur != 0 {
		t.Errorf("pool numOpen after streamMaxDuration = %d, want 0", openAfterMaxDur)
	}

	// Mid-stream caller cancel aborts with errs.ExecCanceled and frees the pool slot.
	cancelCtx, cancelStream := context.WithCancel(context.Background())
	err = SSHExecStream(cancelCtx, router, []string{"hang"}, func(_ int, _ []byte) error {
		cancelStream()
		return nil
	})
	if !errors.Is(err, errs.ExecCanceled) {
		t.Errorf("mid-stream cancel err = %v, want errs.ExecCanceled", err)
	}
	pool.mu.Lock()
	openAfterCancel := pool.numOpen
	pool.mu.Unlock()
	if openAfterCancel != 0 {
		t.Errorf("pool numOpen after mid-stream cancel = %d, want 0", openAfterCancel)
	}

	// Slow downstream onChunk backpressure exceeding CommandTimeout must NOT falsely trigger ExecTimeout.
	var backpressureOut strings.Builder
	var slowed bool
	err = SSHExecStream(context.Background(), router, []string{"multi"}, func(_ int, chunk []byte) error {
		if !slowed {
			slowed = true
			time.Sleep(120 * time.Millisecond)
		}
		backpressureOut.Write(chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("downstream backpressure err = %v, want nil", err)
	}
	if backpressureOut.String() != "line1\nline2\ntail" {
		t.Errorf("downstream backpressure output = %q, want %q", backpressureOut.String(), "line1\nline2\ntail")
	}

	// Explicit caller deadline aborts with errs.ExecTimeout and frees the pool slot.
	dlCtx, dlCancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer dlCancel()
	err = SSHExecStream(dlCtx, router, []string{"hang"}, func(_ int, _ []byte) error { return nil })
	if !errors.Is(err, errs.ExecTimeout) {
		t.Errorf("caller deadline stream err = %v, want errs.ExecTimeout", err)
	}
	pool.mu.Lock()
	openAfterDeadline := pool.numOpen
	pool.mu.Unlock()
	if openAfterDeadline != 0 {
		t.Errorf("pool numOpen after caller deadline = %d, want 0", openAfterDeadline)
	}
}

// TestSSHHostKeyAndKeyOnlyAuth verifies optional host_key/known_hosts verification
// and that Password/KeyboardInteractive methods are omitted when SSHKey is configured.
func TestSSHHostKeyAndKeyOnlyAuth(t *testing.T) {
	hostSigner, _ := newTestSigner(t)
	wrongHostSigner, _ := newTestSigner(t)
	clientSigner, clientPriv := newTestSigner(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir, clientPriv)

	srvCfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if string(key.Marshal()) == string(clientSigner.PublicKey().Marshal()) {
				return nil, nil
			}
			return nil, errors.New("rejected")
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveExec(c, srvCfg)
		}
	}()
	addr := ln.Addr().String()

	// 1. Key-only auth skips password and keyboard-interactive even when Password is set.
	_, methods, err := sshClientConfig(&RouterConfig{
		Name:     "key-only",
		Hostname: addr,
		Username: "lg",
		Password: "ignored-password",
		SSHKey:   keyPath,
	})
	if err != nil {
		t.Fatalf("sshClientConfig: %v", err)
	}
	if !slices.Equal(methods, []string{"publickey"}) {
		t.Errorf("auth methods = %v, want [publickey]", methods)
	}

	// 2. HostKey pinning succeeds on matching key and rejects mismatched key.
	matchHostKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostSigner.PublicKey())))
	wrongHostKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(wrongHostSigner.PublicKey())))

	if out, err := SSHExec(context.Background(), &RouterConfig{
		Name: "hostkey-match", Hostname: addr, Username: "lg", SSHKey: keyPath, HostKey: matchHostKey,
	}, []string{"show version"}); err != nil || len(out) != 1 || out[0] != "ok" {
		t.Fatalf("HostKey match SSHExec = (%q, %v), want ([\"ok\"], nil)", out, err)
	}

	if _, err := SSHExec(context.Background(), &RouterConfig{
		Name: "hostkey-mismatch", Hostname: addr, Username: "lg", SSHKey: keyPath, HostKey: wrongHostKey,
	}, []string{"show version"}); !errors.Is(err, errs.ConnectionFailed) {
		t.Errorf("HostKey mismatch err = %v, want errs.ConnectionFailed", err)
	}

	// 3. KnownHosts verification succeeds on matching entry and rejects mismatch.
	khGood := filepath.Join(dir, "known_hosts_good")
	if err := os.WriteFile(khGood, []byte(knownhosts.Line([]string{addr}, hostSigner.PublicKey())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := SSHExec(context.Background(), &RouterConfig{
		Name: "kh-match", Hostname: addr, Username: "lg", SSHKey: keyPath, KnownHosts: khGood,
	}, []string{"show version"}); err != nil || len(out) != 1 || out[0] != "ok" {
		t.Fatalf("KnownHosts match SSHExec = (%q, %v), want ([\"ok\"], nil)", out, err)
	}

	khBad := filepath.Join(dir, "known_hosts_bad")
	if err := os.WriteFile(khBad, []byte(knownhosts.Line([]string{addr}, wrongHostSigner.PublicKey())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SSHExec(context.Background(), &RouterConfig{
		Name: "kh-mismatch", Hostname: addr, Username: "lg", SSHKey: keyPath, KnownHosts: khBad,
	}, []string{"show version"}); !errors.Is(err, errs.ConnectionFailed) {
		t.Errorf("KnownHosts mismatch err = %v, want errs.ConnectionFailed", err)
	}

	// 4. Omitting both HostKey and KnownHosts stays backwards-compatible.
	if out, err := SSHExec(context.Background(), &RouterConfig{
		Name: "no-hostkey", Hostname: addr, Username: "lg", SSHKey: keyPath,
	}, []string{"show version"}); err != nil || len(out) != 1 || out[0] != "ok" {
		t.Fatalf("backwards-compat no host_key SSHExec = (%q, %v), want ([\"ok\"], nil)", out, err)
	}
}

// TestSSHDialCancelAndStreamPauseBound verifies context cancellation aborts
// a stalled SSH handshake cleanly and bounded PauseIdle terminates a stalled stream consumer.
func TestSSHDialCancelAndStreamPauseBound(t *testing.T) {
	// 1. Handshake stall canceled via caller context.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var held []net.Conn
	var heldMu sync.Mutex
	t.Cleanup(func() {
		ln.Close()
		heldMu.Lock()
		defer heldMu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	accepted := make(chan struct{}, 1)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			heldMu.Lock()
			held = append(held, c)
			heldMu.Unlock()
			select {
			case accepted <- struct{}{}:
			default:
			}
		}
	}()

	routerDial := &RouterConfig{
		Name:        "dial-cancel@" + ln.Addr().String(),
		Hostname:    ln.Addr().String(),
		Username:    "test",
		Password:    "x",
		SSHPoolSize: 1,
	}
	dialCtx, cancelDial := context.WithCancel(context.Background())
	dialErrCh := make(chan error, 1)
	go func() {
		_, err := SSHExec(dialCtx, routerDial, []string{"show version"})
		dialErrCh <- err
	}()
	select {
	case <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("server did not accept dial connection")
	}
	cancelDial()
	select {
	case err := <-dialErrCh:
		if !errors.Is(err, errs.ExecCanceled) {
			t.Errorf("canceled handshake err = %v, want errs.ExecCanceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("SSHExec did not abort after dial context cancel")
	}
	poolDial := getPool(routerDial)
	poolDial.mu.Lock()
	openDial := poolDial.numOpen
	poolDial.mu.Unlock()
	if openDial != 0 {
		t.Errorf("pool numOpen after dial cancel = %d, want 0", openDial)
	}

	// 2. Slow-reader downstream stall exceeding streamMaxPause terminates with ExecTimeout.
	oldMaxPause := streamMaxPause
	streamMaxPause = 100 * time.Millisecond
	t.Cleanup(func() { streamMaxPause = oldMaxPause })

	addrHang := startCommandHangServer(t, nil)
	routerStream := &RouterConfig{
		Name:           "pause-bound@" + addrHang,
		Hostname:       addrHang,
		Username:       "test",
		SSHPoolSize:    1,
		CommandTimeout: 50 * time.Millisecond,
	}
	err = SSHExecStream(context.Background(), routerStream, []string{"show version"}, func(_ int, _ []byte) error {
		time.Sleep(200 * time.Millisecond)
		return nil
	})
	if !errors.Is(err, errs.ExecTimeout) {
		t.Errorf("stalled onChunk past streamMaxPause err = %v, want errs.ExecTimeout", err)
	}
	poolStream := getPool(routerStream)
	poolStream.mu.Lock()
	openStream := poolStream.numOpen
	poolStream.mu.Unlock()
	if openStream != 0 {
		t.Errorf("pool numOpen after downstream stall = %d, want 0", openStream)
	}
}

// TestSSHPoolStats verifies per-router SSH pool statistics aggregation and clamp handling.
func TestSSHPoolStats(t *testing.T) {
	poolsMu.Lock()
	savedPools := pools
	pools = make(map[poolKey]*sshPool)
	poolsMu.Unlock()
	t.Cleanup(func() {
		poolsMu.Lock()
		pools = savedPools
		poolsMu.Unlock()
	})

	if got := SSHPoolStats(); len(got) != 0 {
		t.Fatalf("SSHPoolStats() on empty pools = %+v, want empty", got)
	}

	r1a := &RouterConfig{Name: "agg-r1", Hostname: "192.0.2.1:22", Username: "u1", SSHPoolSize: 3}
	r1b := &RouterConfig{Name: "agg-r1", Hostname: "192.0.2.2:22", Username: "u2", SSHPoolSize: 4}
	p1 := getPool(r1a)
	p2 := getPool(r1b)
	p1.mu.Lock()
	p1.numOpen = 2
	p1.conns = []*ssh.Client{nil}
	p1.mu.Unlock()
	p2.mu.Lock()
	p2.numOpen = 0
	p2.conns = []*ssh.Client{nil} // triggers inUse < 0 clamp to 0
	p2.mu.Unlock()

	stats := SSHPoolStats()
	if len(stats) != 1 {
		t.Fatalf("SSHPoolStats len = %d, want 1", len(stats))
	}
	if stats[0].Router != "agg-r1" || stats[0].MaxSize != 7 || stats[0].InUse != 1 || stats[0].Idle != 2 {
		t.Fatalf("SSHPoolStats[0] = %+v, want {Router:agg-r1 MaxSize:7 InUse:1 Idle:2}", stats[0])
	}

	// Clear fake nil clients before ClosePools runs.
	p1.mu.Lock()
	p1.conns = nil
	p1.mu.Unlock()
	p2.mu.Lock()
	p2.conns = nil
	p2.mu.Unlock()
}
