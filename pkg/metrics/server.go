package metrics

import (
	"context"
	"errors"
	"fmt"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/AS203038/looking-glass/pkg/logging"
)

// ErrListen is returned wrapped when binding the metrics TCP listener fails.
var ErrListen = errors.New("metrics listener failed")

// ServerConfig configures the isolated Prometheus HTTP server.
type ServerConfig struct {
	// Listen is the TCP bind address (defaults to ":9090").
	Listen string
	// Path is the HTTP path serving exposition output (defaults to "/metrics").
	Path string
	// Registry supplies the Prometheus registry and HTTP handler (defaults to [Default]).
	Registry *Registry
}

// Server wraps the running isolated Prometheus HTTP server and listener.
type Server struct {
	ln   net.Listener
	srv  *http.Server
	done chan struct{}
}

// Addr returns the listener's bound network address.
func (s *Server) Addr() net.Addr {
	if s == nil || s.ln == nil {
		return nil
	}
	return s.ln.Addr()
}

// Wait blocks until the metrics HTTP server goroutine exits.
func (s *Server) Wait() {
	if s != nil && s.done != nil {
		<-s.done
	}
}

type metricsStdlogWriter struct {
	log *slog.Logger
}

func (w metricsStdlogWriter) Write(p []byte) (int, error) {
	msg := strings.TrimRight(string(p), "\n")
	if w.log != nil {
		w.log.Warn("metrics http server error", slog.String("err", msg))
	}
	return len(p), nil
}

// StartServer synchronously binds cfg.Listen, mounts the Prometheus handler exclusively
// on cfg.Path, and serves GET/HEAD requests until ctx is canceled.
func StartServer(ctx context.Context, cfg ServerConfig) (*Server, error) {
	log := logging.Component("metrics")

	listen := strings.TrimSpace(cfg.Listen)
	if listen == "" {
		listen = ":9090"
	}
	metricsPath := cfg.Path
	if metricsPath == "" {
		metricsPath = "/metrics"
	}
	reg := cfg.Registry
	if reg == nil {
		reg = Default()
	}
	if reg == nil {
		return nil, fmt.Errorf("%w: metrics registry is nil", ErrListen)
	}

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		log.Error("metrics listener bind failed",
			slog.String("listen", listen),
			slog.Any("err", err))
		return nil, fmt.Errorf("%w: %v", ErrListen, err)
	}

	promHandler := reg.Handler()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")

		if r.URL.Path != metricsPath {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		start := time.Now()
		promHandler.ServeHTTP(w, r)
		log.Debug("metrics scrape",
			slog.String("remote", r.RemoteAddr),
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Duration("duration", time.Since(start)))
	})

	srv := &http.Server{
		Handler:           mux,
		ErrorLog:          stdlog.New(metricsStdlogWriter{log: log}, "", 0),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}

	log.Info("metrics listening",
		slog.String("addr", ln.Addr().String()),
		slog.String("path", metricsPath))

	done := make(chan struct{})
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	go func() {
		defer close(done)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server exited unexpectedly", slog.Any("err", err))
		}
	}()

	return &Server{
		ln:   ln,
		srv:  srv,
		done: done,
	}, nil
}
