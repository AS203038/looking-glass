package metrics

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
)

// TestStartServerLifecycle verifies ephemeral bind, custom path exposition, HEAD/GET/404/405 responses, security headers, and clean shutdown.
func TestStartServerLifecycle(t *testing.T) {
	t.Parallel()
	reg := New(Options{GoRuntime: false, Version: "1.0.0"})
	reg.SetRoutersConfigured(3)

	ctx, cancel := context.WithCancel(context.Background())
	srv, err := StartServer(ctx, ServerConfig{
		Listen:   "127.0.0.1:0",
		Path:     "/prom",
		Registry: reg,
	})
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	if srv.Addr() == nil {
		t.Fatalf("srv.Addr() returned nil")
	}

	base := "http://" + srv.Addr().String()
	client := &http.Client{}

	resp, err := client.Get(base + "/prom")
	if err != nil {
		t.Fatalf("GET /prom: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /prom status = %d, want 200", resp.StatusCode)
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" ||
		resp.Header.Get("Cache-Control") != "no-store" ||
		resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("missing expected security headers: %+v", resp.Header)
	}
	if !strings.Contains(string(body), "looking_glass_routers_configured 3") {
		t.Fatalf("GET /prom body missing expected gauge:\n%s", string(body))
	}

	headResp, err := client.Head(base + "/prom")
	if err != nil {
		t.Fatalf("HEAD /prom: %v", err)
	}
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD /prom status = %d, want 200", headResp.StatusCode)
	}

	postResp, err := client.Post(base+"/prom", "text/plain", nil)
	if err != nil {
		t.Fatalf("POST /prom: %v", err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /prom status = %d, want 405", postResp.StatusCode)
	}
	if allow := postResp.Header.Get("Allow"); allow != "GET, HEAD" {
		t.Fatalf("Allow = %q, want %q", allow, "GET, HEAD")
	}

	notFoundResp, err := client.Get(base + "/metrics")
	if err != nil {
		t.Fatalf("GET /metrics: %v", err)
	}
	notFoundResp.Body.Close()
	if notFoundResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /metrics status = %d, want 404", notFoundResp.StatusCode)
	}

	cancel()
	srv.Wait()
}

// TestStartServerErrorsAndNilHelpers verifies ErrListen wrapping for nil registries and busy ports as well as nil Server helpers.
func TestStartServerErrorsAndNilHelpers(t *testing.T) {
	var nilSrv *Server
	if nilSrv.Addr() != nil {
		t.Fatalf("nil Server.Addr() must be nil")
	}
	nilSrv.Wait()

	var buf bytes.Buffer
	w := metricsStdlogWriter{log: slog.New(slog.NewTextHandler(&buf, nil))}
	if n, err := w.Write([]byte("test error\n")); err != nil || n != 11 {
		t.Fatalf("Write = (%d, %v), want (11, nil)", n, err)
	}
	if !strings.Contains(buf.String(), "test error") {
		t.Fatalf("expected written log line, got %q", buf.String())
	}
	metricsStdlogWriter{}.Write([]byte("ignored"))

	prev := SetDefault(nil)
	defer SetDefault(prev)
	if _, err := StartServer(context.Background(), ServerConfig{Listen: "127.0.0.1:0"}); !errors.Is(err, ErrListen) {
		t.Fatalf("StartServer(nil reg) err = %v, want ErrListen", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer ln.Close()

	reg := New(Options{})
	if _, err := StartServer(context.Background(), ServerConfig{
		Listen:   ln.Addr().String(),
		Registry: reg,
	}); !errors.Is(err, ErrListen) {
		t.Fatalf("StartServer(busy port) err = %v, want ErrListen", err)
	}
}
