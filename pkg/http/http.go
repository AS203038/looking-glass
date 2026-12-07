// Package http composes the HTTP/2 listener that fronts the gRPC API,
// the optional embedded WebUI, and the security.txt endpoint.
package http

import (
	"context"
	"crypto/tls"
	"errors"
	"io/fs"
	stdlog "log"
	"log/slog"
	"net/http"
	"net/url"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/AS203038/looking-glass/pkg/bmp"
	"github.com/AS203038/looking-glass/pkg/communities"
	"github.com/AS203038/looking-glass/pkg/http/grpc"
	"github.com/AS203038/looking-glass/pkg/http/webui"
	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/AS203038/looking-glass/pkg/routers"
	"github.com/AS203038/looking-glass/pkg/utils"
	"github.com/getsentry/sentry-go"
	sentryhttp "github.com/getsentry/sentry-go/http"
	"github.com/redis/go-redis/v9"
	"github.com/rs/cors"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

// httpwriter is a recording [http.ResponseWriter] that captures the
// status code and response byte count written through it.
type httpwriter struct {
	http.ResponseWriter
	// Status records the most recent value passed to WriteHeader.
	Status int
	// Bytes records the total response body bytes written through Write.
	Bytes int64
}

var _ http.Flusher = (*httpwriter)(nil)

// Header delegates to the wrapped ResponseWriter.
func (w *httpwriter) Header() http.Header {
	return w.ResponseWriter.Header()
}

// Unwrap returns the wrapped ResponseWriter.
func (w *httpwriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// WriteHeader records the status code locally and forwards the call.
func (w *httpwriter) WriteHeader(status int) {
	w.Status = status
	w.ResponseWriter.WriteHeader(status)
}

// Write forwards the payload to the wrapped ResponseWriter and counts
// written body bytes without mutating Status before WriteHeader.
func (w *httpwriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.Bytes += int64(n)
	return n, err
}

// FlushError forwards flush requests to the wrapped ResponseWriter via
// [http.ResponseController], preserving underlying flush errors.
func (w *httpwriter) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Flush delegates to the wrapped ResponseWriter via [http.ResponseController].
func (w *httpwriter) Flush() {
	_ = w.FlushError()
}

// loggingHandler wraps h with a structured slog access log and emits
// the process version as an ETag for static asset 304s.
func loggingHandler(h http.Handler) http.Handler {
	log := logging.Component("httpaccess")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		route := metrics.NormalizeHTTPRoute(r.URL.Path)
		reg := metrics.Default()
		reg.IncHTTPInFlight(route)
		defer reg.DecHTTPInFlight(route)

		wr := &httpwriter{ResponseWriter: w}
		v := utils.Version()
		staticCacheable := (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			r.URL.Path != "/_app/env.js" &&
			r.URL.Path != "/site.webmanifest" &&
			r.URL.Path != "/.well-known/bgp-communities.json"
		if staticCacheable && v != "untracked" && r.Header.Get("If-None-Match") == v {
			wr.WriteHeader(http.StatusNotModified)
			reg.RecordHTTPEtagNotModified(route)
		} else {
			if staticCacheable && v != "untracked" {
				wr.Header().Set("Etag", v)
			}
			h.ServeHTTP(wr, r)
		}

		dur := time.Since(start)
		status := wr.Status
		if status == 0 {
			status = http.StatusOK
		}
		reg.RecordHTTPRequest(route, r.Method, status, dur, wr.Bytes)

		log.Info("http access",
			slog.String("remote", r.RemoteAddr),
			slog.String("xff", r.Header.Get("X-Forwarded-For")),
			slog.String("method", r.Method),
			slog.String("uri", r.RequestURI),
			slog.String("proto", r.Proto),
			slog.Int("status", wr.Status),
			slog.Int64("content_length", r.ContentLength),
			slog.String("referer", r.Referer()),
			slog.String("user_agent", r.UserAgent()),
			slog.Duration("duration", dur),
			slog.String("cache", wr.Header().Get("X-Cache")),
		)
	})
}

// parseOrigin extracts a sanitized "scheme://host" origin from rawURL when it is a
// valid HTTP or HTTPS URL. Returns "" otherwise.
func parseOrigin(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	if strings.ContainsAny(u.Host, "; \t\r\n") {
		return ""
	}
	return scheme + "://" + u.Host
}

// buildCSP constructs the Content-Security-Policy header value for the server,
// dynamically permitting configured gRPC-Web and Sentry origins in connect-src.
func buildCSP(cfg *utils.Config) string {
	connectSources := []string{"'self'"}
	seen := map[string]struct{}{"'self'": {}}
	addConnect := func(raw string) {
		if origin := parseOrigin(raw); origin != "" {
			if _, ok := seen[origin]; !ok {
				seen[origin] = struct{}{}
				connectSources = append(connectSources, origin)
			}
		}
	}
	if cfg != nil {
		addConnect(cfg.Web.GrpcURL)
		if cfg.Web.Sentry.Enabled {
			addConnect(cfg.Web.Sentry.DSN)
		}
	}
	return "default-src 'self'; " +
		"script-src 'self' 'unsafe-inline'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: https:; " +
		"font-src 'self' data:; " +
		"worker-src 'self' blob:; " +
		"connect-src " + strings.Join(connectSources, " ") + "; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		"frame-ancestors 'none'"
}

// securityHeadersHandlerWithConfig wraps h and sets HTTP security headers
// (including CSP derived from cfg and HSTS when serving over TLS).
func securityHeadersHandlerWithConfig(cfg *utils.Config, h http.Handler) http.Handler {
	csp := buildCSP(cfg)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", csp)
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		h.ServeHTTP(w, r)
	})
}

// securityHeadersHandler wraps h and sets baseline HTTP security headers
// on every response.
func securityHeadersHandler(h http.Handler) http.Handler {
	return securityHeadersHandlerWithConfig(nil, h)
}

// SecurityTxtInjector returns an [http.Handler] that serves cfg as a
// plain-text RFC 9116 security.txt document.
func SecurityTxtInjector(cfg utils.SecurityTxtConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte(cfg.String()))
	})
}

// redactRedisURI strips userinfo credentials and sensitive query parameters
// from raw before it is written to logs. Unparseable URIs return "<redacted>".
func redactRedisURI(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<redacted>"
	}
	if u.User != nil {
		if _, hasPass := u.User.Password(); hasPass {
			u.User = url.UserPassword(u.User.Username(), "xxxxx")
		} else if u.User.Username() != "" {
			u.User = url.User("xxxxx")
		}
	}
	if u.RawQuery != "" {
		q, qerr := url.ParseQuery(u.RawQuery)
		if qerr != nil {
			u.RawQuery = "redacted"
		} else {
			changed := false
			for k := range q {
				switch strings.ToLower(k) {
				case "password", "pass", "passwd", "pwd", "auth", "token", "secret":
					q.Set(k, "xxxxx")
					changed = true
				}
			}
			if changed {
				u.RawQuery = q.Encode()
			}
		}
	}
	return u.String()
}

// sanitizeRedisParseErr redacts any embedded URL and invalid escape sequence
// from err so Redis credentials are not echoed in parse-failure logs.
func sanitizeRedisParseErr(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	cause := urlErr.Err
	var escErr url.EscapeError
	if errors.As(cause, &escErr) {
		cause = errors.New("invalid URL escape")
	}
	return &url.Error{
		Op:  urlErr.Op,
		URL: redactRedisURI(urlErr.URL),
		Err: cause,
	}
}

// newCORSHandler constructs the CORS middleware using grpc.cors_allowed_origins
// when set, or denies cross-origin requests by default while leaving same-origin
// WebUI and CLI/gRPC traffic unaffected.
func newCORSHandler(cfg *utils.Config) *cors.Cors {
	opts := cors.Options{
		Debug: false,
		AllowedMethods: []string{
			http.MethodGet,
			http.MethodPost,
		},
		AllowedHeaders: []string{
			"Api-Version",
			"Authorization",
			"Accept-Encoding",
			"Content-Encoding",
			"Content-Type",
			"Connect-Protocol-Version",
			"Connect-Timeout-Ms",
			"Connect-Accept-Encoding",  // Unused in web browsers, but added for future-proofing.
			"Connect-Content-Encoding", // Unused in web browsers, but added for future-proofing.
			"Grpc-Timeout",             // Used for gRPC-web.
			"X-Grpc-Web",               // Used for gRPC-web.
			"X-User-Agent",             // Used for gRPC-web.
			"baggage",                  // Used for Sentry distributed tracing.
			"sentry-trace",             // Used for Sentry distributed tracing.
		},
		ExposedHeaders: []string{
			"Api-Version",
			"Api-Min-Version",
			"Api-Max-Version",
			"Deprecation",
			"Content-Encoding",         // Unused in web browsers, but added for future-proofing.
			"Connect-Content-Encoding", // Unused in web browsers, but added for future-proofing.
			"Grpc-Status",              // Required for gRPC-web.
			"Grpc-Message",             // Required for gRPC-web.
			"X-Cache",                  // Cache hit indicator emitted by RPC handlers.
		},
	}
	if cfg != nil && len(cfg.Grpc.CORSAllowedOrigins) > 0 {
		opts.AllowedOrigins = cfg.Grpc.CORSAllowedOrigins
	} else {
		// Default deny cross-origin browser requests; same-origin WebUI and CLI/gRPC clients omit or match Origin.
		opts.AllowOriginFunc = func(string) bool { return false }
	}
	return cors.New(opts)
}

// ListenAndServe builds the middleware stack and starts the HTTP/2
// listener described by cfg. It blocks for the lifetime of the listener.
func ListenAndServe(ctx context.Context, cfg *utils.Config, rts utils.RouterMap, webfs fs.FS) error {
	log := logging.Component("http")

	var reg *metrics.Registry
	if cfg.Metrics.Enabled {
		reg = metrics.New(metrics.Options{
			GoRuntime:  cfg.Metrics.IsGoRuntimeEnabled(),
			PerPeerBMP: cfg.Metrics.PerPeerBMP,
			Version:    utils.Version(),
		})
		reg.SetRuntimeInfo(runtime.GOMAXPROCS(0), debug.SetMemoryLimit(-1))
		reg.SetFeatureEnabled("grpc", cfg.Grpc.Enabled)
		reg.SetFeatureEnabled("web", cfg.Web.Enabled)
		reg.SetFeatureEnabled("redis", cfg.Redis.Enabled)
		reg.SetFeatureEnabled("bmp", cfg.Bmp.Enabled)
		reg.SetFeatureEnabled("communities", cfg.Communities.IsEnabled())
		reg.SetFeatureEnabled("communities_rpki_cdr", cfg.Communities.IsEnabled() && cfg.Communities.RPKICDR.Enabled)
		reg.SetFeatureEnabled("communities_well_known_http", cfg.Communities.IsEnabled() && cfg.Communities.WellKnownHTTP.Enabled)
		reg.SetFeatureEnabled("communities_publish", cfg.Communities.IsEnabled() && cfg.Communities.Publish.Enabled)
		reg.SetFeatureEnabled("sentry", cfg.Web.Sentry.Enabled)
		reg.SetFeatureEnabled("security_txt", cfg.SecurityTxt.Enabled)
		reg.SetFeatureEnabled("grpc_tls", cfg.Grpc.TLS.Enabled)
		reg.SetRoutersConfigured(len(rts))
		if cfg.DroppedDevices > 0 {
			reg.IncRoutersDropped("empty_hostname", cfg.DroppedDevices)
		}
		if skipped := routers.SkippedUnknownType(); skipped > 0 {
			reg.IncRoutersDropped("unknown_type", skipped)
		}
		b, o, c := routers.TemplateStats()
		reg.SetRouterTemplatesLoaded(b, o, c)

		prevReg := metrics.SetDefault(reg)
		defer metrics.SetDefault(prevReg)
		prevObs := logging.SetRecordObserver(reg.ObserveLog)
		defer logging.SetRecordObserver(prevObs)

		if err := metrics.RegisterRouterCollector(reg, func() []metrics.RouterSnapshot {
			out := make([]metrics.RouterSnapshot, 0, len(rts))
			for _, rt := range rts {
				if rt == nil || rt.Config == nil {
					continue
				}
				transport := "ssh"
				if nr, ok := rt.Router.(utils.NetconfRouter); ok && nr.Netconf() != nil {
					transport = "netconf"
				}
				hostKeyMode := "insecure"
				if rt.Config.HostKey != "" {
					hostKeyMode = "host_key"
				} else if rt.Config.KnownHosts != "" {
					hostKeyMode = "known_hosts"
				}
				var healthy bool
				var lastChecked time.Time
				if rt.HealthCheck != nil {
					healthy, lastChecked = rt.HealthCheck.Snapshot()
				}
				out = append(out, metrics.RouterSnapshot{
					Router:      rt.Config.Name,
					Type:        rt.Config.Type,
					Location:    rt.Config.Location,
					Transport:   transport,
					HasSSH:      rt.Config.HasSSHCredentials(),
					HostKeyMode: hostKeyMode,
					Healthy:     healthy,
					LastChecked: lastChecked,
				})
			}
			return out
		}); err != nil {
			log.Warn("failed to register router metrics collector", slog.Any("err", err))
		}
		if err := metrics.RegisterSSHPoolCollector(reg, func() []metrics.SSHPoolSnapshot {
			stats := utils.SSHPoolStats()
			out := make([]metrics.SSHPoolSnapshot, 0, len(stats))
			for _, st := range stats {
				out = append(out, metrics.SSHPoolSnapshot{
					Router:  st.Router,
					MaxSize: st.MaxSize,
					InUse:   st.InUse,
					Idle:    st.Idle,
				})
			}
			return out
		}); err != nil {
			log.Warn("failed to register SSH pool metrics collector", slog.Any("err", err))
		}

		metricsCtx, cancelMetrics := context.WithCancel(ctx)
		metricsSrv, merr := metrics.StartServer(metricsCtx, metrics.ServerConfig{
			Listen:   cfg.Metrics.EffectiveListen(),
			Path:     cfg.Metrics.EffectivePath(),
			Registry: reg,
		})
		if merr != nil {
			cancelMetrics()
			return merr
		}
		defer func() {
			cancelMetrics()
			metricsSrv.Wait()
		}()
	}

	var redisClient *redis.Client
	if cfg.Redis.Enabled {
		opts, err := redis.ParseURL(cfg.Redis.URI)
		if err != nil {
			log.Error("redis url parse failed; cache and health-coordination disabled",
				slog.String("uri", redactRedisURI(cfg.Redis.URI)),
				slog.Any("err", sanitizeRedisParseErr(err)))
		} else {
			log.Info("connecting to redis", slog.String("uri", redactRedisURI(cfg.Redis.URI)))
			redisClient = redis.NewClient(opts)
			if reg != nil {
				redisClient.AddHook(newRedisMetricsHook(reg))
				if rerr := metrics.RegisterRedisPoolCollector(reg, redisPoolStatsFunc(redisClient)); rerr != nil {
					log.Warn("failed to register Redis pool metrics collector", slog.Any("err", rerr))
				}
			}
			grpc.SetRedis(redisClient)
			ttl, perr := time.ParseDuration(cfg.Redis.TTL)
			if perr != nil {
				log.Warn("ttl parse failed; using default",
					slog.String("ttl", cfg.Redis.TTL),
					slog.Duration("default", 60*time.Second),
					slog.Any("err", perr))
				ttl = 60 * time.Second
			}
			grpc.SetRPCCache(redisClient, ttl)

			if cfg.Bmp.Enabled {
				bmpCol, berr := bmp.StartBMPListenerWithConfig(ctx, cfg.Bmp, redisClient, rts)
				if berr != nil {
					log.Error("failed to start BMP listener", slog.Any("err", berr))
				} else if reg != nil && bmpCol != nil {
					if cerr := metrics.RegisterBMPCollector(reg, bmpCol.Stats); cerr != nil {
						log.Warn("failed to register BMP metrics collector", slog.Any("err", cerr))
					}
				}
			}
		}
	} else if cfg.Bmp.Enabled {
		log.Error("BMP collector enabled but Redis is disabled; BMP requires Redis")
	}

	commResolver := communities.NewResolver(communities.Options{
		Enabled:         cfg.Communities.IsEnabled(),
		LocalDir:        cfg.Communities.LocalDir,
		Files:           cfg.Communities.Files,
		RefreshInterval: cfg.Communities.RefreshInterval,
		WellKnownIANA:   cfg.Communities.IsWellKnownIANAEnabled(),
		RPKICDR: communities.RPKICDROptions{
			Enabled:         cfg.Communities.RPKICDR.Enabled,
			FeedURL:         cfg.Communities.RPKICDR.FeedURL,
			FeedFile:        cfg.Communities.RPKICDR.FeedFile,
			CDRDir:          cfg.Communities.RPKICDR.CDRDir,
			RefreshInterval: cfg.Communities.RPKICDR.RefreshInterval,
		},
		WellKnownHTTP: communities.WellKnownHTTPOptions{
			Enabled:     cfg.Communities.WellKnownHTTP.Enabled,
			Domains:     cfg.Communities.WellKnownHTTP.Domains,
			Resolver:    cfg.Communities.WellKnownHTTP.Resolver,
			CacheTTL:    cfg.Communities.WellKnownHTTP.CacheTTL,
			NegativeTTL: cfg.Communities.WellKnownHTTP.NegativeTTL,
		},
	}, redisClient)
	if reg != nil {
		if cerr := metrics.RegisterCommunitiesCollector(reg, commResolver.Stats); cerr != nil {
			log.Warn("failed to register communities metrics collector", slog.Any("err", cerr))
		}
	}
	if cfg.Communities.IsEnabled() {
		commResolver.StartRefreshLoop(ctx)
	}
	grpc.SetCommunityResolver(commResolver)

	mux := http.NewServeMux()
	if cfg.Grpc.Enabled {
		grpc.Mux(ctx, mux, rts)
	}
	if cfg.SecurityTxt.Enabled {
		mux.Handle("/.well-known/security.txt", SecurityTxtInjector(cfg.SecurityTxt))
	}
	if cfg.Communities.IsEnabled() && cfg.Communities.Publish.Enabled {
		mux.Handle("/.well-known/bgp-communities.json", communities.PublishHandler(commResolver, communities.PublishConfig{
			Enabled:    cfg.Communities.Publish.Enabled,
			SourceFile: cfg.Communities.Publish.SourceFile,
			ASN:        cfg.Communities.Publish.ASN,
		}))
	}
	if cfg.Web.Enabled {
		mux.Handle("/_app/env.js", webui.ConfigInjector(cfg.Web))
		mux.Handle("/site.webmanifest", webui.ManifestInjector(cfg.Web))
		mux.Handle("/", http.FileServerFS(webfs))
	}

	corsHandler := newCORSHandler(cfg)
	handler := loggingHandler(securityHeadersHandlerWithConfig(cfg, corsHandler.Handler(mux)))

	if cfg.Web.Sentry.Enabled {
		err := sentry.Init(sentry.ClientOptions{
			Dsn:              cfg.Web.Sentry.DSN,
			EnableTracing:    true,
			TracesSampleRate: cfg.Web.Sentry.SampleRate,
			Release:          strings.Split(utils.Version(), "+")[0],
			Environment:      cfg.Web.Sentry.Environment,
		})
		if err != nil {
			log.Warn("sentry init failed; sentry middleware disabled",
				slog.Any("err", err))
		} else {
			log.Info("sentry initialized")
			handler = sentryhttp.New(
				sentryhttp.Options{
					Repanic:         true,
					WaitForDelivery: true,
				},
			).Handle(handler)
		}
	}

	srv := &http.Server{

		Addr:     cfg.Grpc.Listen,
		ErrorLog: stdlog.Default(),
	}

	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
	}()

	if cfg.Grpc.TLS.Enabled {
		log.Info("listening", slog.String("addr", cfg.Grpc.Listen), slog.Bool("tls", true))
		srv.Handler = handler
		if cfg.Grpc.TLS.SelfSigned {
			log.Info("using self-signed certificate")
			key, crt, err := utils.GenerateSelfSignedPair()
			if err != nil {
				panic(err)
			}
			srv.TLSConfig = &tls.Config{
				Certificates: []tls.Certificate{{
					Certificate: [][]byte{crt},
					PrivateKey:  key,
				}},
			}
			return srv.ListenAndServeTLS("", "")
		} else {
			log.Info("using configured certificate",
				slog.String("cert", cfg.Grpc.TLS.Cert))
			return srv.ListenAndServeTLS(cfg.Grpc.TLS.Cert, cfg.Grpc.TLS.Key)
		}
	} else {
		log.Info("listening", slog.String("addr", cfg.Grpc.Listen), slog.Bool("tls", false))
		srv.Handler = h2c.NewHandler(handler, &http2.Server{})
		return srv.ListenAndServe()
	}
}
