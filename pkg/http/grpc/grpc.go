// Package grpc wires the LookingGlassService into a [http.ServeMux]
// and drives the background router health-check loop.
package grpc

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/grpchealth/v2"
	"github.com/AS203038/looking-glass/pkg/bmp"
	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/AS203038/looking-glass/pkg/utils"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	"go.f0o.dev/version-intercept/router"
	routerconnect "go.f0o.dev/version-intercept/router/connect"
)

// Health is the process-wide [grpchealth.Checker].
var Health = grpchealth.NewStaticChecker(lookingglassconnect.LookingGlassServiceName)

// maxRequestBytes bounds the size of a single inbound RPC message. Requests
// carry a router id plus a target, peer, or AS-path expression, so 1 MiB is
// orders of magnitude above any legitimate payload.
const maxRequestBytes = 1 << 20

var healthcheckInterval = time.Minute

const maxConcurrentProbes = 16

// Mux mounts the microversioned LookingGlassService and the unversioned gRPC
// health endpoint onto mux, marks the service as Serving, and launches the
// [healthcheck] loop. The returned channel is closed when the loop returns after
// ctx is cancelled.
func Mux(ctx context.Context, mux *http.ServeMux, rts utils.RouterMap) <-chan struct{} {
	lgServer := newServer(NewLookingGlassService(ctx, rts))
	svcMux := http.NewServeMux()
	connecthttp.Mount(svcMux, lgServer, connecthttp.WithReadMaxBytes(maxRequestBytes))

	vr := router.New("lookingglass")
	v10 := router.MustParseVersion("1.0")
	v11 := router.MustParseVersion("1.1")
	vr.Register(v10, router.Range{Min: v10, Max: v10}, svcMux)
	vr.Register(v11, router.Range{Min: v11}, svcMux)
	mux.Handle("/"+lookingglassconnect.LookingGlassServiceName+"/", vr)

	healthServer := connect.NewServer()
	grpchealth.Register(healthServer, Health)
	connecthttp.Mount(mux, healthServer, connecthttp.WithReadMaxBytes(maxRequestBytes))

	Health.SetStatus(lookingglassconnect.LookingGlassServiceName, grpchealth.StatusServing)
	done := make(chan struct{})
	go func() {
		defer close(done)
		healthcheck(ctx, rts)
	}()
	return done
}

// newServer returns a Connect server with svc registered, microversion
// enforcement, and the error codes of publicErrors.
func newServer(svc lookingglassconnect.LookingGlassServiceHandler) *connect.Server {
	server := connect.NewServer(
		routerconnect.VersioningInterceptor(routerconnect.WithLogger(logging.Component("version"))),
		publicErrorInterceptor,
	)
	lookingglassconnect.RegisterLookingGlassServiceHandler(server, svc)
	return server
}

// sweepRouters runs one [probeRouterOnce] pass over rts with bounded concurrency.
func sweepRouters(ctx context.Context, log *slog.Logger, rts utils.RouterMap) {
	if len(rts) == 0 || ctx.Err() != nil {
		return
	}
	sem := make(chan struct{}, maxConcurrentProbes)
	var wg sync.WaitGroup
	for _, r := range rts {
		if ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func(ri *utils.RouterInstance) {
			defer wg.Done()
			defer func() { <-sem }()
			probeRouterOnce(ctx, log, ri)
		}(r)
	}
	wg.Wait()
}

// healthcheck immediately runs a coordinated startup sweep over rts and then
// sweeps once per [healthcheckInterval] until ctx is cancelled.
func healthcheck(ctx context.Context, rts utils.RouterMap) {
	log := logging.Component("health")
	if healthRedis != nil {
		log.Info("healthcheck coordinated via redis",
			slog.String("node", nodeID),
			slog.Duration("lease_ttl", healthLeaseTTL),
			slog.Duration("state_ttl", healthStateTTL))
	} else {
		log.Info("healthcheck uncoordinated; every replica probes every router")
	}
	if ctx.Err() != nil {
		return
	}
	log.Debug("healthcheck startup sweep", slog.Int("routers", len(rts)))
	sweepRouters(ctx, log, rts)
	if ctx.Err() != nil {
		return
	}
	ticker := time.NewTicker(healthcheckInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			log.Debug("healthcheck tick", slog.Int("routers", len(rts)))
			sweepRouters(ctx, log, rts)
		}
	}
}

// probeLocal performs a single local probe on r. It returns whether the probe succeeded (is healthy) and any associated error.
func probeLocal(ctx context.Context, r *utils.RouterInstance) (bool, error) {
	if r.Config.HasSSHCredentials() {
		probeErr := r.Healthcheck(ctx)
		healthy := probeErr == nil
		if !healthy && bmp.IsBMPActive(ctx, healthRedis, r.Config.Name) {
			r.HealthCheck.Set(true, time.Now())
			return true, nil
		}
		// r.HealthCheck is already updated by r.Healthcheck()
		return healthy, probeErr
	}

	// No SSH credentials configured. We rely solely on BMP activity.
	if bmp.IsBMPActive(ctx, healthRedis, r.Config.Name) {
		r.HealthCheck.Set(true, time.Now())
		return true, nil
	}
	r.HealthCheck.Set(false, time.Now())
	return false, errors.New("no SSH credentials configured and BMP is inactive")
}

// probeRouterOnce runs one health sweep for r. If [healthRedis] is
// configured the probe is gated by [tryAcquireHealthLease]: the lease
// holder probes and publishes via [writeHealthState], everyone else
// reads via [readHealthState]. Without [healthRedis] r is probed
// locally. The resulting Healthy bit is applied to r's
// [utils.HealthCheck] record and the gRPC health checker.
func probeRouterOnce(ctx context.Context, log *slog.Logger, r *utils.RouterInstance) {
	prev, _ := r.HealthCheck.Snapshot()

	leased, err := tryAcquireHealthLease(ctx, r.Config.Name)
	if err != nil {
		log.Warn("healthcheck lease acquire failed; probing locally",
			slog.String("router", r.Config.Name),
			slog.Any("err", err))
		probeStart := time.Now()
		healthy, probeErr := probeLocal(ctx, r)
		probeDur := time.Since(probeStart)
		log.Debug("healthcheck fallback probe complete",
			slog.String("router", r.Config.Name),
			slog.Duration("duration", probeDur),
			slog.Bool("healthy", healthy))
		applyHealthTransition(log, r, prev, healthy, probeErr, "fallback")
		return
	}

	if healthRedis == nil || leased {
		probeStart := time.Now()
		healthy, probeErr := probeLocal(ctx, r)
		probeDur := time.Since(probeStart)
		if healthy {
			log.Debug("healthcheck probe ok",
				slog.String("router", r.Config.Name),
				slog.Duration("duration", probeDur))
		} else {
			log.Debug("healthcheck probe failed",
				slog.String("router", r.Config.Name),
				slog.Duration("duration", probeDur),
				slog.Any("err", probeErr))
		}
		if werr := writeHealthState(ctx, r.Config.Name, healthState{
			Healthy: healthy,
			Checked: time.Now(),
			Source:  nodeID,
		}); werr != nil {
			log.Warn("healthcheck state publish failed",
				slog.String("router", r.Config.Name),
				slog.Any("err", werr))
		}
		applyHealthTransition(log, r, prev, healthy, probeErr, "local")
		return
	}

	state, ok, err := readHealthState(ctx, r.Config.Name)
	if err != nil {
		log.Warn("healthcheck state read failed; probing locally",
			slog.String("router", r.Config.Name),
			slog.Any("err", err))
		probeStart := time.Now()
		healthy, probeErr := probeLocal(ctx, r)
		probeDur := time.Since(probeStart)
		log.Debug("healthcheck fallback probe complete",
			slog.String("router", r.Config.Name),
			slog.Duration("duration", probeDur),
			slog.Bool("healthy", healthy))
		applyHealthTransition(log, r, prev, healthy, probeErr, "fallback")
		return
	}
	if !ok {
		log.Debug("healthcheck state not yet published; skipping",
			slog.String("router", r.Config.Name))
		return
	}
	log.Debug("healthcheck adopted peer state",
		slog.String("router", r.Config.Name),
		slog.String("peer", state.Source),
		slog.Bool("healthy", state.Healthy),
		slog.Time("checked", state.Checked))
	r.HealthCheck.Set(state.Healthy, state.Checked)
	applyHealthTransition(log, r, prev, state.Healthy, nil, "peer:"+state.Source)
}

// applyHealthTransition flips the gRPC health status for r when its
// healthy bit changed between prev and now, emitting source and err
// as context on the transition log line.
func applyHealthTransition(log *slog.Logger, r *utils.RouterInstance, prev, now bool, err error, source string) {
	if prev == now {
		return
	}
	if now {
		Health.SetStatus(lookingglassconnect.LookingGlassServiceName+"/"+r.Config.Name, grpchealth.StatusServing)
		log.Info("router healthy",
			slog.String("router", r.Config.Name),
			slog.String("source", source))
		return
	}
	Health.SetStatus(lookingglassconnect.LookingGlassServiceName+"/"+r.Config.Name, grpchealth.StatusNotServing)
	log.Warn("router unhealthy",
		slog.String("router", r.Config.Name),
		slog.String("source", source),
		slog.Any("err", err))
}
