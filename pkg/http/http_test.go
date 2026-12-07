package http

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/AS203038/looking-glass/pkg/http/grpc"
	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/AS203038/looking-glass/pkg/utils"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	"github.com/redis/go-redis/v9"
)

type nonFlushableResponseWriter struct {
	header http.Header
	code   int
}

func (w *nonFlushableResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *nonFlushableResponseWriter) Write(p []byte) (int, error) {
	return len(p), nil
}

func (w *nonFlushableResponseWriter) WriteHeader(statusCode int) {
	w.code = statusCode
}

// TestHttpWriter verifies that httpwriter correctly wraps ResponseWriter, intercepts status codes, and delegates Flusher.
func TestHttpWriter(t *testing.T) {
	rec := httptest.NewRecorder()
	writer := &httpwriter{ResponseWriter: rec, Status: 200}

	writer.WriteHeader(http.StatusNotFound)
	if writer.Status != http.StatusNotFound {
		t.Errorf("writer.Status = %d, want %d", writer.Status, http.StatusNotFound)
	}

	if rec.Code != http.StatusNotFound {
		t.Errorf("rec.Code = %d, want %d", rec.Code, http.StatusNotFound)
	}

	if writer.Unwrap() != rec {
		t.Errorf("Unwrap did not return the original ResponseWriter")
	}

	flusher, ok := http.ResponseWriter(writer).(http.Flusher)
	if !ok {
		t.Fatalf("*httpwriter does not implement http.Flusher")
	}
	flusher.Flush()
	if !rec.Flushed {
		t.Errorf("rec.Flushed = false after Flush(), want true")
	}

	plain := &nonFlushableResponseWriter{}
	plainWriter := &httpwriter{ResponseWriter: plain}
	plainWriter.Flush()
	if err := http.NewResponseController(plainWriter).Flush(); !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("ResponseController.Flush() error = %v, want %v", err, http.ErrNotSupported)
	}
}

// TestSecurityTxtInjector verifies that the security.txt injector correctly serves the structured fields.
func TestSecurityTxtInjector(t *testing.T) {
	cfg := utils.SecurityTxtConfig{
		Enabled:            true,
		Contact:            "mailto:security@example.com",
		Encryption:         "https://keybase.io/example",
		Acknowledgements:   "https://example.com/hall-of-fame",
		PreferredLanguages: "en, fr",
		Policy:             "https://example.com/security-policy",
		Hiring:             "https://example.com/jobs",
	}

	handler := SecurityTxtInjector(cfg)
	req := httptest.NewRequest("GET", "/.well-known/security.txt", nil)
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 OK, got %d", rec.Code)
	}

	contentType := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(contentType, "text/plain") {
		t.Errorf("expected text/plain Content-Type, got %q", contentType)
	}

	body := rec.Body.String()
	if !strings.Contains(body, "Contact: mailto:security@example.com") {
		t.Errorf("security.txt body does not contain Contact line: %q", body)
	}
	if !strings.Contains(body, "Preferred-Languages: en, fr") {
		t.Errorf("security.txt body does not contain Preferred-Languages line: %q", body)
	}
}

// TestLoggingHandler verifies that the access logging and ETag logic works under normal operations.
func TestLoggingHandler(t *testing.T) {
	mockHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		w.Write([]byte("short body"))
	})

	logged := loggingHandler(mockHandler)

	req := httptest.NewRequest("GET", "/test-path", nil)
	rec := httptest.NewRecorder()

	logged.ServeHTTP(rec, req)

	if rec.Code != http.StatusTeapot {
		t.Errorf("expected status 418 Teapot, got %d", rec.Code)
	}

	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Errorf("expected non-empty ETag header")
	}

	reqCached := httptest.NewRequest("GET", "/test-path", nil)
	reqCached.Header.Set("If-None-Match", etag)
	recCached := httptest.NewRecorder()

	logged.ServeHTTP(recCached, reqCached)

	if recCached.Code != http.StatusNotModified {
		t.Errorf("expected 304 Not Modified, got %d", recCached.Code)
	}

	// /_app/env.js and /site.webmanifest must bypass the binary-version ETag shortcut so config edits take effect.
	for _, path := range []string{"/_app/env.js", "/site.webmanifest"} {
		reqDynamic := httptest.NewRequest("GET", path, nil)
		reqDynamic.Header.Set("If-None-Match", etag)
		recDynamic := httptest.NewRecorder()
		logged.ServeHTTP(recDynamic, reqDynamic)
		if recDynamic.Code != http.StatusTeapot {
			t.Errorf("expected %s to reach inner handler (418), got %d", path, recDynamic.Code)
		}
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

// TestLoggingHandlerStreamingFlusher verifies that loggingHandler preserves http.Flusher for direct handlers and Connect streaming RPCs.
func TestLoggingHandlerStreamingFlusher(t *testing.T) {
	direct := loggingHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatalf("inner ResponseWriter (%T) does not implement http.Flusher", w)
		}
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
	}))
	rec := httptest.NewRecorder()
	direct.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stream", nil))
	if !rec.Flushed {
		t.Errorf("expected underlying ResponseRecorder to be flushed through loggingHandler")
	}

	ctx, cancel := context.WithCancel(context.Background())
	mux := http.NewServeMux()
	done := grpc.Mux(ctx, mux, utils.RouterMap{})
	t.Cleanup(func() {
		cancel()
		<-done
	})

	srv := httptest.NewServer(loggingHandler(securityHeadersHandler(mux)))
	t.Cleanup(srv.Close)

	http11 := &http.Client{Transport: apiVersionHeaderTransport{base: srv.Client().Transport, value: "lookingglass 1.1"}}
	cli := lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(http11, srv.URL),
	))

	st, err := cli.PingStream(context.Background(), &pb.PingStreamRequest{RouterId: 1, Target: "192.0.2.1"})
	if err == nil {
		_, err = st.Receive()
		_ = st.Close()
	}
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("PingStream through loggingHandler error = %v (code %v), want CodeNotFound", err, connect.CodeOf(err))
	}
}

// TestSecurityHeadersHandler verifies that baseline HTTP security headers are added to responses.
func TestSecurityHeadersHandler(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handler := securityHeadersHandler(inner)
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "strict-origin-when-cross-origin" {
		t.Errorf("Referrer-Policy = %q, want strict-origin-when-cross-origin", got)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("Content-Security-Policy = %q, want default-src 'self' and frame-ancestors 'none'", csp)
	}
	if hsts := rec.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Errorf("Strict-Transport-Security on plaintext request = %q, want empty", hsts)
	}
}

// TestListenAndServe exercises all major configuration paths in ListenAndServe.
func TestListenAndServe(t *testing.T) {
	mockFS := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("welcome")},
	}

	tests := []struct {
		name    string
		setup   func() (*utils.Config, utils.RouterMap, fs.FS)
		wantErr bool
	}{
		{
			name: "Standard Cleartext with Redis parse error and invalid TTL",
			setup: func() (*utils.Config, utils.RouterMap, fs.FS) {
				cfg := &utils.Config{}
				cfg.Grpc.Listen = "127.0.0.1:0"
				cfg.Redis.Enabled = true
				cfg.Redis.URI = "redis://invalid uri with space"
				cfg.Redis.TTL = "invalid-ttl-duration"
				return cfg, utils.RouterMap{}, mockFS
			},
			wantErr: false,
		},
		{
			name: "Standard Cleartext with Redis parsed and Sentry error",
			setup: func() (*utils.Config, utils.RouterMap, fs.FS) {
				cfg := &utils.Config{}
				cfg.Grpc.Listen = "127.0.0.1:0"
				cfg.Redis.Enabled = true
				cfg.Redis.URI = "redis://localhost:6379/0"
				cfg.Redis.TTL = "30s"
				cfg.Web.Enabled = true
				cfg.Web.Sentry.Enabled = true
				cfg.Web.Sentry.DSN = "ftp://invalid-sentry"
				cfg.SecurityTxt.Enabled = true
				cfg.Grpc.Enabled = true
				return cfg, utils.RouterMap{}, mockFS
			},
			wantErr: false,
		},
		{
			name: "TLS SelfSigned Enabled",
			setup: func() (*utils.Config, utils.RouterMap, fs.FS) {
				cfg := &utils.Config{}
				cfg.Grpc.Listen = "127.0.0.1:0"
				cfg.Grpc.TLS.Enabled = true
				cfg.Grpc.TLS.SelfSigned = true
				return cfg, utils.RouterMap{}, mockFS
			},
			wantErr: false,
		},
		{
			name: "TLS Configured Certs (expect error due to missing cert files)",
			setup: func() (*utils.Config, utils.RouterMap, fs.FS) {
				cfg := &utils.Config{}
				cfg.Grpc.Listen = "127.0.0.1:0"
				cfg.Grpc.TLS.Enabled = true
				cfg.Grpc.TLS.SelfSigned = false
				cfg.Grpc.TLS.Cert = "nonexistent_cert.pem"
				cfg.Grpc.TLS.Key = "nonexistent_key.pem"
				return cfg, utils.RouterMap{}, mockFS
			},
			wantErr: true,
		},
		{
			name: "BMP Enabled with Empty Listen and Sentry Enabled with Valid DSN",
			setup: func() (*utils.Config, utils.RouterMap, fs.FS) {
				cfg := &utils.Config{}
				cfg.Grpc.Listen = "127.0.0.1:0"
				cfg.Redis.Enabled = true
				cfg.Redis.URI = "redis://localhost:6379/0"
				cfg.Redis.TTL = "30s"
				cfg.Bmp.Enabled = true
				cfg.Bmp.Listen = ""
				cfg.Web.Enabled = true
				cfg.Web.Sentry.Enabled = true
				cfg.Web.Sentry.DSN = "https://public@sentry.example.com/1"
				return cfg, utils.RouterMap{}, mockFS
			},
			wantErr: false,
		},
		{
			name: "BMP Enabled with Specified Listen Port",
			setup: func() (*utils.Config, utils.RouterMap, fs.FS) {
				cfg := &utils.Config{}
				cfg.Grpc.Listen = "127.0.0.1:0"
				cfg.Redis.Enabled = true
				cfg.Redis.URI = "redis://localhost:6379/0"
				cfg.Redis.TTL = "30s"
				cfg.Bmp.Enabled = true
				cfg.Bmp.Listen = "127.0.0.1:0"
				return cfg, utils.RouterMap{}, mockFS
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, rts, webfs := tt.setup()

			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()

			errCh := make(chan error, 1)
			go func() {
				errCh <- ListenAndServe(ctx, cfg, rts, webfs)
			}()

			select {
			case err := <-errCh:
				if (err != nil) != tt.wantErr {
					t.Errorf("ListenAndServe() returned error %v, wantErr %v", err, tt.wantErr)
				}
			case <-time.After(150 * time.Millisecond):
				cancel()
				err := <-errCh
				if err != nil && err != http.ErrServerClosed && !tt.wantErr {
					t.Errorf("ListenAndServe() failed on shutdown: %v", err)
				}
			}
		})
	}
}

func TestRedactRedisURI(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "no credentials",
			raw:  "redis://localhost:6379/0",
			want: "redis://localhost:6379/0",
		},
		{
			name: "non-sensitive query",
			raw:  "redis://redis-svc:6379/0?protocol=3",
			want: "redis://redis-svc:6379/0?protocol=3",
		},
		{
			name: "password only",
			raw:  "redis://:supersecret@localhost:6379/0",
			want: "redis://:xxxxx@localhost:6379/0",
		},
		{
			name: "user and password with tls and query",
			raw:  "rediss://alice:supersecret@redis.example.com:6380/2?protocol=3",
			want: "rediss://alice:xxxxx@redis.example.com:6380/2?protocol=3",
		},
		{
			name: "bare userinfo without colon",
			raw:  "redis://supersecret@localhost:6379/0",
			want: "redis://xxxxx@localhost:6379/0",
		},
		{
			name: "unix socket with credentials",
			raw:  "unix://alice:supersecret@/var/run/redis.sock?db=1",
			want: "unix://alice:xxxxx@/var/run/redis.sock?db=1",
		},
		{
			name: "ipv6 host with password",
			raw:  "redis://:supersecret@[::1]:6379/0",
			want: "redis://:xxxxx@[::1]:6379/0",
		},
		{
			name: "unparseable uri with space",
			raw:  "redis://:my secret@localhost:6379/0",
			want: "<redacted>",
		},
		{
			name: "unparseable uri with invalid escape",
			raw:  "redis://:my%zzsecret@localhost:6379/0",
			want: "<redacted>",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactRedisURI(tc.raw)
			if got != tc.want {
				t.Errorf("redactRedisURI(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}

	t.Run("sensitive query parameter", func(t *testing.T) {
		got := redactRedisURI("redis://localhost:6379/0?password=supersecret&protocol=3")
		if strings.Contains(got, "supersecret") {
			t.Fatalf("expected secret to be redacted, got %q", got)
		}
		if !strings.Contains(got, "password=xxxxx") {
			t.Errorf("expected password=xxxxx in %q", got)
		}
		if !strings.Contains(got, "protocol=3") {
			t.Errorf("expected protocol=3 in %q", got)
		}
	})
}

func TestSanitizeRedisParseErr(t *testing.T) {
	t.Run("unparseable uri with space", func(t *testing.T) {
		_, err := redis.ParseURL("redis://:mysecret pw@localhost:6379/0")
		if err == nil {
			t.Fatal("expected parse error")
		}
		sanitized := sanitizeRedisParseErr(err).Error()
		if strings.Contains(sanitized, "mysecret") || strings.Contains(sanitized, "pw") {
			t.Fatalf("sanitized error leaked credentials: %q", sanitized)
		}
		if !strings.Contains(sanitized, "<redacted>") {
			t.Errorf("expected <redacted> in %q", sanitized)
		}
	})

	t.Run("unparseable uri with invalid escape", func(t *testing.T) {
		_, err := redis.ParseURL("redis://:my%zzsecret@localhost:6379/0")
		if err == nil {
			t.Fatal("expected parse error")
		}
		sanitized := sanitizeRedisParseErr(err).Error()
		for _, forbidden := range []string{"my", "secret", "%zz"} {
			if strings.Contains(sanitized, forbidden) {
				t.Fatalf("sanitized error leaked %q: %q", forbidden, sanitized)
			}
		}
		if !strings.Contains(sanitized, "<redacted>") {
			t.Errorf("expected <redacted> in %q", sanitized)
		}
		if !strings.Contains(sanitized, "invalid URL escape") {
			t.Errorf("expected invalid URL escape in %q", sanitized)
		}
	})

	t.Run("parseable url with invalid scheme", func(t *testing.T) {
		_, err := redis.ParseURL("http://:mysecret@localhost:6379/0")
		if err == nil {
			t.Fatal("expected parse error")
		}
		sanitized := sanitizeRedisParseErr(err).Error()
		if strings.Contains(sanitized, "mysecret") {
			t.Fatalf("sanitized error leaked credentials: %q", sanitized)
		}
	})
}

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestListenAndServeRedactsRedisPassword(t *testing.T) {
	mockFS := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("welcome")},
	}

	prev := slog.Default()
	defer slog.SetDefault(prev)
	defer func() {
		grpc.SetRedis(nil)
		grpc.SetRPCCache(nil, 0)
	}()

	cases := []struct {
		name         string
		uri          string
		wantContains []string
		wantAbsent   []string
	}{
		{
			name:         "valid uri with password",
			uri:          "redis://alice:top-secret-pw@127.0.0.1:6379/0?protocol=3",
			wantContains: []string{"connecting to redis", "redis://alice:xxxxx@127.0.0.1:6379/0?protocol=3"},
			wantAbsent:   []string{"top-secret-pw"},
		},
		{
			name:         "parseable invalid-scheme uri with password",
			uri:          "http://:top-secret-pw@127.0.0.1:6379/0",
			wantContains: []string{"redis url parse failed", "http://:xxxxx@127.0.0.1:6379/0"},
			wantAbsent:   []string{"top-secret-pw"},
		},
		{
			name:         "unparseable uri with invalid escape and password",
			uri:          "redis://:top%zzsecret@127.0.0.1:6379/0",
			wantContains: []string{"redis url parse failed", "<redacted>"},
			wantAbsent:   []string{"top", "%zz", "secret"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := &syncLogBuffer{}
			slog.SetDefault(slog.New(slog.NewJSONHandler(buf, nil)))

			cfg := &utils.Config{}
			cfg.Grpc.Listen = "127.0.0.1:0"
			cfg.Redis.Enabled = true
			cfg.Redis.URI = tc.uri

			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()

			errCh := make(chan error, 1)
			go func() {
				errCh <- ListenAndServe(ctx, cfg, utils.RouterMap{}, mockFS)
			}()

			select {
			case err := <-errCh:
				if err != nil && err != http.ErrServerClosed {
					t.Fatalf("ListenAndServe() error = %v", err)
				}
			case <-time.After(100 * time.Millisecond):
				cancel()
				if err := <-errCh; err != nil && err != http.ErrServerClosed {
					t.Fatalf("ListenAndServe() shutdown error = %v", err)
				}
			}

			logs := buf.String()
			for _, want := range tc.wantContains {
				if !strings.Contains(logs, want) {
					t.Errorf("expected logs to contain %q, got:\n%s", want, logs)
				}
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(logs, absent) {
					t.Errorf("expected logs NOT to contain %q, got:\n%s", absent, logs)
				}
			}
		})
	}
}

func TestCORSCSPAndFullAccessLog(t *testing.T) {
	// 1. Logging handler records both remote (RemoteAddr) and xff (X-Forwarded-For).
	prev := slog.Default()
	defer slog.SetDefault(prev)
	buf := &syncLogBuffer{}
	slog.SetDefault(slog.New(slog.NewJSONHandler(buf, nil)))

	logged := loggingHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/ok", nil)
	req.RemoteAddr = "198.51.100.10:54321"
	req.Header.Set("X-Forwarded-For", "203.0.113.5, 198.51.100.10")
	logged.ServeHTTP(httptest.NewRecorder(), req)
	logLine := buf.String()
	if !strings.Contains(logLine, `"remote":"198.51.100.10:54321"`) || !strings.Contains(logLine, `"xff":"203.0.113.5, 198.51.100.10"`) {
		t.Errorf("expected both remote and xff in log, got:\n%s", logLine)
	}

	// 2. securityHeadersHandlerWithConfig includes dynamic connect-src and emits HSTS over TLS.
	cfg := &utils.Config{}
	cfg.Web.GrpcURL = "https://api.lg.example.net/rpc"
	cfg.Web.Sentry.Enabled = true
	cfg.Web.Sentry.DSN = "https://abc@sentry.example.net/1"
	secHandler := securityHeadersHandlerWithConfig(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	tlsReq := httptest.NewRequest(http.MethodGet, "/", nil)
	tlsReq.TLS = &tls.ConnectionState{}
	tlsRec := httptest.NewRecorder()
	secHandler.ServeHTTP(tlsRec, tlsReq)
	csp := tlsRec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "https://api.lg.example.net") || !strings.Contains(csp, "https://sentry.example.net") {
		t.Errorf("CSP missing configured connect-src origins: %q", csp)
	}
	if hsts := tlsRec.Header().Get("Strict-Transport-Security"); !strings.Contains(hsts, "max-age=31536000") {
		t.Errorf("Strict-Transport-Security on TLS = %q, want max-age=31536000", hsts)
	}

	// 3. CORS blocks arbitrary cross-origin by default and allows explicit origins when configured.
	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	defaultCORS := newCORSHandler(nil).Handler(okHandler)
	corsReq := httptest.NewRequest(http.MethodPost, "/", nil)
	corsReq.Header.Set("Origin", "https://evil.example")
	corsRec := httptest.NewRecorder()
	defaultCORS.ServeHTTP(corsRec, corsReq)
	if acao := corsRec.Header().Get("Access-Control-Allow-Origin"); acao != "" {
		t.Errorf("default CORS returned Access-Control-Allow-Origin = %q, want empty", acao)
	}

	cfgCORS := &utils.Config{}
	cfgCORS.Grpc.CORSAllowedOrigins = []string{"https://ui.example.net"}
	customCORS := newCORSHandler(cfgCORS).Handler(okHandler)
	allowedReq := httptest.NewRequest(http.MethodPost, "/", nil)
	allowedReq.Header.Set("Origin", "https://ui.example.net")
	allowedRec := httptest.NewRecorder()
	customCORS.ServeHTTP(allowedRec, allowedReq)
	if acao := allowedRec.Header().Get("Access-Control-Allow-Origin"); acao != "https://ui.example.net" {
		t.Errorf("configured CORS Access-Control-Allow-Origin = %q, want https://ui.example.net", acao)
	}
}

func reserveEphemeralAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// TestMetricsHTTPAndRedisHook verifies HTTP byte/ETag/in-flight metric recording, Redis hook metrics, and isolated /metrics serving in ListenAndServe.
func TestMetricsHTTPAndRedisHook(t *testing.T) {
	reg := metrics.New(metrics.Options{GoRuntime: false, Version: "1.0.0"})
	prev := metrics.SetDefault(reg)
	defer metrics.SetDefault(prev)

	// 1. httpwriter Write increments Bytes without overwriting Status before WriteHeader.
	rec := httptest.NewRecorder()
	hw := &httpwriter{ResponseWriter: rec}
	n, err := hw.Write([]byte("hello"))
	if err != nil || n != 5 || hw.Bytes != 5 || hw.Status != 0 {
		t.Fatalf("httpwriter.Write = (%d, %v, Bytes=%d, Status=%d)", n, err, hw.Bytes, hw.Status)
	}

	// 2. loggingHandler records implicit 200 bytes and ETag 304 without exposing /metrics.
	h := loggingHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("payload"))
	}))
	req := httptest.NewRequest(http.MethodGet, "/_app/immutable/app.js", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)
	if v := utils.Version(); v != "untracked" {
		req304 := httptest.NewRequest(http.MethodGet, "/_app/immutable/app.js", nil)
		req304.Header.Set("If-None-Match", v)
		rec304 := httptest.NewRecorder()
		h.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("expected 304 for matching ETag, got %d", rec304.Code)
		}
	}

	// 3. redisMetricsHook and redisPoolStatsFunc cover DialHook, ProcessHook (ok/Nil/err), ProcessPipelineHook, and PoolStats.
	hook := newRedisMetricsHook(reg)
	dialFn := hook.DialHook(func(ctx context.Context, network, addr string) (net.Conn, error) {
		return nil, errors.New("dial stub")
	})
	if _, err := dialFn(context.Background(), "tcp", "127.0.0.1:0"); err == nil {
		t.Fatal("expected stub dial error")
	}

	procOK := hook.ProcessHook(func(ctx context.Context, cmd redis.Cmder) error { return nil })
	procNil := hook.ProcessHook(func(ctx context.Context, cmd redis.Cmder) error { return redis.Nil })
	procErr := hook.ProcessHook(func(ctx context.Context, cmd redis.Cmder) error { return errors.New("boom") })
	pipeOK := hook.ProcessPipelineHook(func(ctx context.Context, cmds []redis.Cmder) error { return nil })

	cmd := redis.NewStatusCmd(context.Background(), "get", "k")
	_ = procOK(context.Background(), cmd)
	_ = procNil(context.Background(), cmd)
	_ = procErr(context.Background(), cmd)
	_ = pipeOK(context.Background(), []redis.Cmder{cmd})

	if ps := redisPoolStatsFunc(nil)(); ps.TotalConns != 0 || ps.Hits != 0 {
		t.Fatalf("redisPoolStatsFunc(nil) non-zero: %+v", ps)
	}
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:0"})
	defer rdb.Close()
	_ = redisPoolStatsFunc(rdb)()

	fams, err := reg.Gatherer().Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	foundRedis := false
	for _, mf := range fams {
		if mf.GetName() == "looking_glass_redis_commands_total" && len(mf.GetMetric()) >= 3 {
			foundRedis = true
		}
	}
	if !foundRedis {
		t.Fatalf("expected looking_glass_redis_commands_total series for ok/nil/error")
	}

	// 4. ListenAndServe exposes /prom exclusively on metrics.listen and returns ErrListen if already bound.
	busyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen busyLn: %v", err)
	}
	defer busyLn.Close()

	busyCfg := &utils.Config{}
	busyCfg.Grpc.Listen = reserveEphemeralAddr(t)
	busyCfg.Metrics = utils.MetricsConfig{Enabled: true, Listen: busyLn.Addr().String(), Path: "/prom"}
	if err := ListenAndServe(context.Background(), busyCfg, nil, nil); !errors.Is(err, metrics.ErrListen) {
		t.Fatalf("ListenAndServe(busy metrics port) err = %v, want metrics.ErrListen", err)
	}

	grpcAddr := reserveEphemeralAddr(t)
	metricsAddr := reserveEphemeralAddr(t)
	cfg := &utils.Config{}
	cfg.Grpc.Enabled = false
	cfg.Grpc.Listen = grpcAddr
	cfg.Web.Enabled = false
	cfg.Metrics = utils.MetricsConfig{Enabled: true, Listen: metricsAddr, Path: "/prom"}
	cfg.DroppedDevices = 1
	rts := utils.RouterMap{
		nil,
		{
			Config: &utils.RouterConfig{Name: "r1", Type: "junos", Location: "fra", Username: "lg", HostKey: "ssh-ed25519 AAAA"},
			HealthCheck: func() *utils.HealthCheck {
				hc := &utils.HealthCheck{}
				hc.Set(true, time.Now())
				return hc
			}(),
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- ListenAndServe(ctx, cfg, rts, nil)
	}()

	var bodyStr string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, gerr := http.Get("http://" + metricsAddr + "/prom")
		if gerr == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				bodyStr = string(b)
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if bodyStr == "" {
		cancel()
		<-done
		t.Fatalf("metrics listener on %s/prom never became ready", metricsAddr)
	}
	if !strings.Contains(bodyStr, "looking_glass_routers_configured 2") {
		t.Fatalf("expected routers_configured=2 in /prom output")
	}

	// Verify grpc.listen does not serve /prom.
	grpcResp, err := http.Get("http://" + grpcAddr + "/prom")
	if err == nil {
		grpcResp.Body.Close()
		if grpcResp.StatusCode == http.StatusOK {
			t.Fatalf("grpc listener unexpectedly served /prom with 200 OK")
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("ListenAndServe exit err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ListenAndServe did not exit after cancel")
	}
}
