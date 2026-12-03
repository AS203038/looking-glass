package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/AS203038/looking-glass/protobuf/lookingglass/v0/lookingglassconnect"
	autopinconnect "go.f0o.dev/version-intercept/autopin/connect"
	"google.golang.org/protobuf/proto"
)

// newClient builds a ConnectRPC client pointed at lg's URL with microversion
// auto-pinning enabled. Responses carry raw router command output and can
// exceed v2's default per-message read limit, so the CLI keeps reads unbounded.
func newClient(lg *LookingGlass) lookingglassconnect.LookingGlassServiceClient {
	verbosef("connecting to %s (%s)", lg.Name, lg.URL)
	sd := pb.File_lookingglass_v0_lookingglass_proto.Services().ByName("LookingGlassService")
	icOpts := []autopinconnect.Option{
		autopinconnect.WithServiceToken("lookingglass"),
	}
	if opts.APIVersion != "" {
		icOpts = append(icOpts, autopinconnect.WithVersion(opts.APIVersion))
	}
	return lookingglassconnect.NewLookingGlassServiceClient(connect.NewClient(
		connecthttp.NewTransport(http.DefaultClient, lg.URL, connecthttp.WithReadMaxBytes(0)),
		autopinconnect.Interceptor(sd, icOpts...),
	))
}

// fetchAllRouters pages through GetRouters and returns every router.
func fetchAllRouters(ctx context.Context, client lookingglassconnect.LookingGlassServiceClient, instanceURL string, skipCache bool) ([]*pb.Router, error) {
	cdir := getCacheDir()
	hash := sha256.Sum256([]byte(instanceURL))
	cachePath := filepath.Join(cdir, fmt.Sprintf("routers_%x.json", hash))

	if !opts.Update && !skipCache {
		if st, err := os.Stat(cachePath); err == nil {
			if time.Since(st.ModTime()) < 1*time.Hour { // 1 hour TTL for router list
				data, err := os.ReadFile(cachePath)
				if err == nil {
					var routers []*pb.Router
					if json.Unmarshal(data, &routers) == nil {
						verbosef("loaded routers from cache (%s)", cachePath)
						return routers, nil
					}
				}
			}
		}
	}

	const pageSize = 1024
	var (
		all  []*pb.Router
		page uint32 = 1
	)
	for {
		resp, err := client.GetRouters(ctx, &pb.GetRoutersRequest{
			Limit:     pageSize,
			PageToken: page,
		})
		if err != nil {
			return nil, err
		}
		all = append(all, resp.GetRouters()...)
		next := resp.GetNextPage()
		if next == 0 || next == page {
			break
		}
		page = next
	}

	if data, err := json.Marshal(all); err == nil {
		if err := os.MkdirAll(cdir, 0755); err == nil {
			_ = os.WriteFile(cachePath, data, 0644)
		}
	}

	return all, nil
}

// resolveRouter turns a user-supplied router argument into a router ID.
// Accepts a positive integer or a case-insensitive substring of the router
// name; exact name matches win over substring matches.
func resolveRouter(
	ctx context.Context,
	client lookingglassconnect.LookingGlassServiceClient,
	instanceURL string,
	arg string,
	requireExists bool,
) (int64, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return 0, fmt.Errorf("router argument is required")
	}

	if id, err := strconv.ParseInt(arg, 10, 64); err == nil && id > 0 {
		if !requireExists {
			return id, nil
		}
		routers, err := fetchAllRouters(ctx, client, instanceURL, false)
		if err != nil {
			return 0, fmt.Errorf("list routers for validation: %w", err)
		}
		for _, rt := range routers {
			if rt.GetId() == id {
				return id, nil
			}
		}
		return 0, fmt.Errorf("router id %d not found on this instance", id)
	}

	routers, err := fetchAllRouters(ctx, client, instanceURL, false)
	if err != nil {
		return 0, fmt.Errorf("list routers for name resolution: %w", err)
	}
	needle := strings.ToLower(arg)
	for _, rt := range routers {
		if strings.ToLower(rt.GetName()) == needle {
			return rt.GetId(), nil
		}
	}
	var matches []*pb.Router
	for _, rt := range routers {
		if strings.Contains(strings.ToLower(rt.GetName()), needle) {
			matches = append(matches, rt)
		}
	}
	switch len(matches) {
	case 0:
		return 0, fmt.Errorf("no router on this instance matches %q (try `lg-cli routers <instance>`)", arg)
	case 1:
		return matches[0].GetId(), nil
	default:
		var names []string
		for _, m := range matches {
			names = append(names, fmt.Sprintf("%d:%s", m.GetId(), m.GetName()))
		}
		return 0, fmt.Errorf("router %q is ambiguous; matches %d routers: %s",
			arg, len(matches), strings.Join(names, ", "))
	}
}

// resolveRouters expands a single router, comma-separated list, or "all" into
// an ordered deduplicated slice of routers.
func resolveRouters(
	ctx context.Context,
	client lookingglassconnect.LookingGlassServiceClient,
	instanceURL string,
	arg string,
) ([]*pb.Router, error) {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		return nil, fmt.Errorf("router argument is required")
	}

	if strings.EqualFold(trimmed, "all") {
		routers, err := fetchAllRouters(ctx, client, instanceURL, false)
		if err != nil {
			return nil, fmt.Errorf("list routers: %w", err)
		}
		var healthy []*pb.Router
		for _, rt := range routers {
			if rt.GetHealth().GetHealthy() {
				healthy = append(healthy, rt)
			}
		}
		if len(healthy) == 0 {
			return nil, fmt.Errorf("no healthy routers found on this instance")
		}
		return healthy, nil
	}

	if !strings.Contains(trimmed, ",") {
		if id, err := strconv.ParseInt(trimmed, 10, 64); err == nil && id > 0 {
			return []*pb.Router{{Id: id, Name: fmt.Sprintf("router-%d", id)}}, nil
		}
		id, err := resolveRouter(ctx, client, instanceURL, trimmed, false)
		if err != nil {
			return nil, err
		}
		routers, _ := fetchAllRouters(ctx, client, instanceURL, false)
		for _, rt := range routers {
			if rt.GetId() == id {
				return []*pb.Router{rt}, nil
			}
		}
		return []*pb.Router{{Id: id, Name: trimmed}}, nil
	}

	parts := strings.Split(trimmed, ",")
	routers, err := fetchAllRouters(ctx, client, instanceURL, false)
	if err != nil {
		return nil, fmt.Errorf("list routers for resolution: %w", err)
	}
	byID := make(map[int64]*pb.Router, len(routers))
	for _, rt := range routers {
		byID[rt.GetId()] = rt
	}

	seen := make(map[int64]bool, len(parts))
	out := make([]*pb.Router, 0, len(parts))
	for _, rawPart := range parts {
		part := strings.TrimSpace(rawPart)
		if part == "" {
			continue
		}
		var rt *pb.Router
		if id, perr := strconv.ParseInt(part, 10, 64); perr == nil && id > 0 {
			if found, ok := byID[id]; ok {
				rt = found
			} else {
				return nil, fmt.Errorf("router id %d not found on this instance", id)
			}
		} else {
			needle := strings.ToLower(part)
			for _, candidate := range routers {
				if strings.ToLower(candidate.GetName()) == needle {
					rt = candidate
					break
				}
			}
			if rt == nil {
				var matches []*pb.Router
				for _, candidate := range routers {
					if strings.Contains(strings.ToLower(candidate.GetName()), needle) {
						matches = append(matches, candidate)
					}
				}
				switch len(matches) {
				case 0:
					return nil, fmt.Errorf("no router on this instance matches %q (try `lg-cli routers`)", part)
				case 1:
					rt = matches[0]
				default:
					var names []string
					for _, m := range matches {
						names = append(names, fmt.Sprintf("%d:%s", m.GetId(), m.GetName()))
					}
					return nil, fmt.Errorf("router %q is ambiguous; matches %d routers: %s",
						part, len(matches), strings.Join(names, ", "))
				}
			}
		}
		if !seen[rt.GetId()] {
			seen[rt.GetId()] = true
			out = append(out, rt)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("router argument is required")
	}
	return out, nil
}

// callWithRetry executes a ConnectRPC client request, retrying with exponential backoff
// if the server reports that the SSH connection pool is exhausted.
func callWithRetry[Req, Resp proto.Message](
	ctx context.Context,
	req Req,
	call func(context.Context, Req) (Resp, error),
) (Resp, error) {
	var zero Resp
	backoff := 100 * time.Millisecond
	maxBackoff := 5 * time.Second
	for {
		resp, err := call(ctx, req)
		if err == nil {
			return resp, nil
		}

		var connectErr *connect.Error
		if errors.As(err, &connectErr) && connectErr.Code() == connect.CodeResourceExhausted {
			verbosef("SSH pool exhausted, retrying in %s...", backoff)
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
				continue
			}
		}

		return zero, err
	}
}

// cliStreamMode maps opts.Output to the StreamMode wire hint.
func cliStreamMode() pb.StreamMode {
	if opts.Output == "raw" {
		return pb.StreamMode_STREAM_MODE_RAW_ONLY
	}
	return pb.StreamMode_STREAM_MODE_PREFER_STRUCTURED
}

// streamWithRetry opens and drains a server stream, retrying on
// CodeResourceExhausted only if no response frames have been received yet.
// When opts.Timeout > 0, it acts as a sliding idle-receive deadline reset on
// every call to touch() rather than a fixed wall-clock cutoff.
func streamWithRetry[S interface{ Close() error }](
	ctx context.Context,
	open func(context.Context) (S, error),
	drain func(S, func()) (gotAny bool, err error),
) error {
	backoff := 100 * time.Millisecond
	maxBackoff := 5 * time.Second
	idleTimeout := opts.Timeout
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		attemptCtx := ctx
		var attemptCancel context.CancelFunc
		var idleTimedOut atomic.Bool
		var mu sync.Mutex
		var timer *time.Timer
		stopped := false
		touch := func() {}
		if idleTimeout > 0 {
			attemptCtx, attemptCancel = context.WithCancel(ctx)
			timer = time.AfterFunc(idleTimeout, func() {
				idleTimedOut.Store(true)
				attemptCancel()
			})
			touch = func() {
				mu.Lock()
				if !stopped && timer != nil {
					timer.Reset(idleTimeout)
				}
				mu.Unlock()
			}
		}
		stopTimer := func() {
			mu.Lock()
			stopped = true
			if timer != nil {
				timer.Stop()
			}
			mu.Unlock()
			if attemptCancel != nil {
				attemptCancel()
			}
		}

		st, err := open(attemptCtx)
		var gotAny bool
		if err == nil {
			gotAny, err = drain(st, touch)
			_ = st.Close()
		}
		stopTimer()

		if err == nil || errors.Is(err, io.EOF) {
			return nil
		}
		if idleTimedOut.Load() {
			return fmt.Errorf("stream idle timeout after %s (no data received)", idleTimeout)
		}

		var connectErr *connect.Error
		if !gotAny && errors.As(err, &connectErr) && connectErr.Code() == connect.CodeResourceExhausted {
			verbosef("SSH pool exhausted, retrying in %s...", backoff)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(backoff):
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
				continue
			}
		}
		return err
	}
}
