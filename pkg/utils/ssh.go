package utils

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AS203038/looking-glass/pkg/errs"
	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/AS203038/looking-glass/pkg/metrics"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// sshDialTimeout bounds the TCP connect and the SSH handshake of a new connection.
var sshDialTimeout = 30 * time.Second

// sshKeepaliveTimeout bounds the wait for the answer to a keepalive.
var sshKeepaliveTimeout = 10 * time.Second

// sshCommandTimeout bounds command execution in one SSHExec call when no
// command_timeout is configured. Defaults to 60s and can be overridden via
// grpc.command_timeout or devices[].command_timeout (e.g. lowered below a
// reverse proxy's gateway timeout so the server returns deadline_exceeded
// before the proxy responds with HTTP 504).
var sshCommandTimeout = 60 * time.Second

// maxSSHOutputBytes bounds buffered stdout/NETCONF reply size per command (64 MiB).
var maxSSHOutputBytes = 64 << 20

// maxSSHStderrBytes retains enough stderr for the 512-byte log truncation marker.
const maxSSHStderrBytes = 513

// sshStreamChunkSize is the buffer flush threshold when streaming command stdout.
const sshStreamChunkSize = 32 * 1024

// streamMaxDuration bounds the total wall-clock runtime of a single streaming
// command sequence so slow-trickling streams cannot hold a pool slot indefinitely.
var streamMaxDuration = 30 * time.Minute

// streamMaxPause bounds how long downstream backpressure (onChunk / stream.Send)
// may pause the sliding idle watchdog before terminating the stream.
var streamMaxPause = 2 * time.Minute

type streamWatchdog struct {
	mu           sync.Mutex
	stopped      bool
	reason       string
	paused       atomic.Bool
	pausedSince  atomic.Int64
	lastActivity atomic.Int64
	idleTimeout  time.Duration
	idleTimer    *time.Timer
	maxTimer     *time.Timer
}

// newStreamWatchdog derives an execution context canceled with [errs.ExecTimeout]
// if no activity occurs for idleTimeout or if total elapsed time exceeds maxDuration.
func newStreamWatchdog(ctx context.Context, idleTimeout, maxDuration time.Duration) (context.Context, context.CancelCauseFunc, *streamWatchdog) {
	execCtx, cancel := context.WithCancelCause(ctx)
	wd := &streamWatchdog{idleTimeout: idleTimeout}
	wd.lastActivity.Store(time.Now().UnixNano())

	var checkIdle func()
	checkIdle = func() {
		wd.mu.Lock()
		defer wd.mu.Unlock()
		if wd.stopped {
			return
		}
		if wd.paused.Load() {
			if ps := wd.pausedSince.Load(); ps != 0 && streamMaxPause > 0 {
				pausedFor := time.Since(time.Unix(0, ps))
				if pausedFor >= streamMaxPause {
					if wd.reason == "" {
						wd.reason = "downstream_stall"
					}
					cancel(errs.ExecTimeout)
					return
				}
				next := min(wd.idleTimeout, streamMaxPause-pausedFor)
				if next <= 0 {
					next = time.Millisecond
				}
				wd.idleTimer.Reset(next)
				return
			}
			wd.idleTimer.Reset(wd.idleTimeout)
			return
		}
		rem := wd.idleTimeout - time.Since(time.Unix(0, wd.lastActivity.Load()))
		if rem <= 0 {
			if wd.reason == "" {
				wd.reason = "idle"
			}
			cancel(errs.ExecTimeout)
			return
		}
		wd.idleTimer.Reset(rem)
	}
	wd.idleTimer = time.AfterFunc(idleTimeout, checkIdle)
	hardLimit := max(maxDuration, idleTimeout)
	wd.maxTimer = time.AfterFunc(hardLimit, func() {
		wd.mu.Lock()
		if wd.reason == "" {
			wd.reason = "max_duration"
		}
		wd.mu.Unlock()
		cancel(errs.ExecTimeout)
	})
	return execCtx, cancel, wd
}

// Touch records forward progress so the sliding idle timer waits another full window.
func (w *streamWatchdog) Touch() {
	w.lastActivity.Store(time.Now().UnixNano())
}

// PauseIdle suspends the sliding idle timeout while downstream consumers process a chunk,
// subject to the [streamMaxPause] upper bound.
func (w *streamWatchdog) PauseIdle() {
	w.pausedSince.Store(time.Now().UnixNano())
	w.paused.Store(true)
}

// ResumeIdle resets the activity timestamp and re-enables the sliding idle timeout.
func (w *streamWatchdog) ResumeIdle() {
	w.Touch()
	w.paused.Store(false)
	w.pausedSince.Store(0)
}

// Reason returns the watchdog timeout cause ("idle" or "max_duration"), or empty if unset.
func (w *streamWatchdog) Reason() string {
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reason
}

// timeoutReason returns w.Reason() if set, or "caller_deadline" as fallback.
func timeoutReason(w *streamWatchdog) string {
	if r := w.Reason(); r != "" {
		return r
	}
	return "caller_deadline"
}

// Stop disables both the idle and hard ceiling timers.
func (w *streamWatchdog) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	if w.idleTimer != nil {
		w.idleTimer.Stop()
	}
	if w.maxTimer != nil {
		w.maxTimer.Stop()
	}
}

var errOutputTooLarge = errors.New("command output exceeded maximum size")

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.max > 0 {
		rem := b.max - b.buf.Len()
		if rem > 0 {
			if len(p) > rem {
				_, _ = b.buf.Write(p[:rem])
			} else {
				_, _ = b.buf.Write(p)
			}
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	return b.buf.String()
}

type limitedStringBuilder struct {
	b        strings.Builder
	max      int
	exceeded bool
}

func (w *limitedStringBuilder) Write(p []byte) (int, error) {
	if w.max > 0 && w.b.Len()+len(p) > w.max {
		w.exceeded = true
		return 0, errOutputTooLarge
	}
	return w.b.Write(p)
}

func (w *limitedStringBuilder) String() string {
	return w.b.String()
}

// sshLog is the component-tagged logger for SSH-related events.
var sshLog = logging.Component("ssh")

// routerAttrs returns the slog attributes describing a router for log lines.
func routerAttrs(router *RouterConfig) []slog.Attr {
	if router == nil {
		return []slog.Attr{slog.String("router", "<nil>")}
	}
	return []slog.Attr{
		slog.String("router", router.Name),
		slog.String("host", router.Hostname),
		slog.String("user", router.Username),
	}
}

// sshLogAt emits a structured record at lvl for an SSH-side event.
func sshLogAt(lvl slog.Level, msg string, router *RouterConfig, extra ...slog.Attr) {
	attrs := routerAttrs(router)
	attrs = append(attrs, extra...)
	sshLog.LogAttrs(context.Background(), lvl, msg, attrs...)
}

type sshPool struct {
	mu      sync.Mutex
	conns   []*ssh.Client
	maxSize int
	numOpen int
}

func routerMetricName(router *RouterConfig) string {
	if router == nil || router.Name == "" {
		return "unknown"
	}
	return router.Name
}

// isAlive reports whether client answers a keepalive within sshKeepaliveTimeout
// or before ctx is canceled. A caller closes a client that is not alive, which
// ends the request goroutine.
func isAlive(ctx context.Context, client *ssh.Client) bool {
	ok, _ := isAliveWithReason(ctx, client)
	return ok
}

func isAliveWithReason(ctx context.Context, client *ssh.Client) (bool, string) {
	done := make(chan error, 1)
	go func() {
		_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
		done <- err
	}()
	timer := time.NewTimer(sshKeepaliveTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err == nil {
			return true, "ok"
		}
		return false, "error"
	case <-timer.C:
		return false, "timeout"
	case <-ctx.Done():
		if isExecTimeout(ctx) {
			return false, "timeout"
		}
		return false, "canceled"
	}
}

// Checkout returns an idle connection that is still alive, or dials a new one.
// When reuse is false, it always dials. newConfig runs only for a new
// connection: an idle connection keeps the credentials of its original handshake.
func (p *sshPool) Checkout(ctx context.Context, router *RouterConfig, reuse bool, newConfig func() (*ssh.ClientConfig, error)) (*ssh.Client, error) {
	rname := routerMetricName(router)
	for {
		if ctx.Err() != nil {
			err := callerError(ctx)
			if errors.Is(err, errs.ExecTimeout) {
				metrics.RecordSSHPoolCheckout(rname, "timeout")
			} else {
				metrics.RecordSSHPoolCheckout(rname, "canceled")
			}
			return nil, err
		}
		p.mu.Lock()
		if reuse && len(p.conns) > 0 {
			idx := len(p.conns) - 1
			client := p.conns[idx]
			p.conns[idx] = nil
			p.conns = p.conns[:idx]
			p.mu.Unlock()

			alive, kaRes := isAliveWithReason(ctx, client)
			metrics.RecordSSHKeepalive(rname, "checkout", kaRes)
			if alive {
				metrics.RecordSSHPoolCheckout(rname, "hit")
				return client, nil
			}
			client.Close()

			p.mu.Lock()
			p.numOpen--
			p.mu.Unlock()
			metrics.RecordSSHPoolCheckout(rname, "dead_discarded")
			sshLogAt(slog.LevelDebug, "discarded dead pooled connection on checkout", router)
			continue
		}

		if p.numOpen >= p.maxSize {
			p.mu.Unlock()
			metrics.RecordSSHPoolCheckout(rname, "exhausted")
			sshLogAt(slog.LevelWarn, "pool fully utilized, fail-fast triggered", router, slog.Int("pool_size", p.maxSize))
			return nil, errs.PoolExhausted
		}

		p.numOpen++
		p.mu.Unlock()

		config, err := newConfig()
		if err != nil {
			p.mu.Lock()
			p.numOpen--
			p.mu.Unlock()
			metrics.RecordSSHPoolCheckout(rname, "config_error")
			return nil, err
		}
		sshLogAt(slog.LevelDebug, "ssh pool slot acquired, dialing new connection", router)
		dialStart := time.Now()
		client, err := dialSSH(ctx, router, config)
		dialDur := time.Since(dialStart)
		if err != nil {
			p.mu.Lock()
			p.numOpen--
			p.mu.Unlock()
			if ctx.Err() != nil {
				cerr := callerError(ctx)
				if errors.Is(cerr, errs.ExecTimeout) {
					metrics.RecordSSHDial(rname, "pooled", "timeout", dialDur)
					metrics.RecordSSHPoolCheckout(rname, "timeout")
				} else {
					metrics.RecordSSHDial(rname, "pooled", "canceled", dialDur)
					metrics.RecordSSHPoolCheckout(rname, "canceled")
				}
				return nil, cerr
			}
			metrics.RecordSSHDial(rname, "pooled", "error", dialDur)
			metrics.RecordSSHPoolCheckout(rname, "dial_error")
			return nil, err
		}
		metrics.RecordSSHDial(rname, "pooled", "ok", dialDur)
		metrics.RecordSSHPoolCheckout(rname, "dial")
		return client, nil
	}
}

// dialSSH connects to router and completes the SSH handshake within
// sshDialTimeout or before ctx ends. ssh.ClientConfig.Timeout bounds only the TCP connect.
func dialSSH(ctx context.Context, router *RouterConfig, config *ssh.ClientConfig) (*ssh.Client, error) {
	dialer := net.Dialer{Timeout: sshDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", router.Hostname)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(sshDialTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	c, chans, reqs, err := ssh.NewClientConn(conn, router.Hostname, config)
	if !stop() {
		if err == nil {
			c.Close()
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		c.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

func (p *sshPool) Recycle(client *ssh.Client, router *RouterConfig, success bool) {
	p.recycleConn(client, router, success, true)
}

func (p *sshPool) recycleConn(client *ssh.Client, router *RouterConfig, success, reuse bool) {
	if client == nil {
		return
	}
	rname := routerMetricName(router)

	if !reuse || !success {
		client.Close()
		p.mu.Lock()
		p.numOpen--
		p.mu.Unlock()
		if !reuse && success {
			metrics.RecordSSHPoolRecycle(rname, "closed_no_reuse")
		} else {
			metrics.RecordSSHPoolRecycle(rname, "closed_failed")
		}
		sshLogAt(slog.LevelDebug, "closed connection on recycle (dead or failed)", router)
		return
	}

	alive, kaRes := isAliveWithReason(context.Background(), client)
	metrics.RecordSSHKeepalive(rname, "recycle", kaRes)
	if !alive {
		client.Close()
		p.mu.Lock()
		p.numOpen--
		p.mu.Unlock()
		metrics.RecordSSHPoolRecycle(rname, "closed_dead")
		sshLogAt(slog.LevelDebug, "closed connection on recycle (dead or failed)", router)
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.conns) < p.maxSize {
		p.conns = append(p.conns, client)
		metrics.RecordSSHPoolRecycle(rname, "returned")
		sshLogAt(slog.LevelDebug, "recycled connection to pool", router, slog.Int("idle_conns", len(p.conns)))
	} else {
		client.Close()
		p.numOpen--
		metrics.RecordSSHPoolRecycle(rname, "closed_full")
		sshLogAt(slog.LevelDebug, "closed connection (pool full)", router)
	}
}

// poolKey is the connection identity of a device. Device names need not be
// unique, and an idle connection keeps the credentials of its handshake.
type poolKey struct {
	name, hostname, username, password, sshKey, sshCert, hostKey, knownHosts string
}

var (
	poolsMu sync.Mutex
	pools   = make(map[poolKey]*sshPool)
)

func getPool(router *RouterConfig) *sshPool {
	poolsMu.Lock()
	defer poolsMu.Unlock()

	key := poolKey{
		router.Name, router.Hostname, router.Username, router.Password,
		router.SSHKey, router.SSHCert, router.HostKey, router.KnownHosts,
	}
	pool, ok := pools[key]
	if !ok {
		pool = &sshPool{
			maxSize: router.SSHPoolSize,
		}
		pools[key] = pool
	}
	return pool
}

// SSHPoolStat summarizes the current connection counts for one SSH pool.
type SSHPoolStat struct {
	Router  string
	MaxSize int
	InUse   int
	Idle    int
}

// SSHPoolStats returns aggregated connection counts across active SSH pools keyed by router name.
func SSHPoolStats() []SSHPoolStat {
	poolsMu.Lock()
	defer poolsMu.Unlock()

	order := make([]string, 0, len(pools))
	byRouter := make(map[string]SSHPoolStat, len(pools))
	for key, pool := range pools {
		pool.mu.Lock()
		idle := len(pool.conns)
		inUse := pool.numOpen - idle
		if inUse < 0 {
			inUse = 0
		}
		maxSize := pool.maxSize
		pool.mu.Unlock()

		cur, ok := byRouter[key.name]
		if !ok {
			order = append(order, key.name)
			byRouter[key.name] = SSHPoolStat{
				Router:  key.name,
				MaxSize: maxSize,
				InUse:   inUse,
				Idle:    idle,
			}
			continue
		}
		cur.MaxSize += maxSize
		cur.InUse += inUse
		cur.Idle += idle
		byRouter[key.name] = cur
	}
	out := make([]SSHPoolStat, 0, len(order))
	for _, name := range order {
		out = append(out, byRouter[name])
	}
	return out
}

// ClosePools closes all idle connections across all configured pools.
func ClosePools() {
	poolsMu.Lock()
	defer poolsMu.Unlock()

	for key, pool := range pools {
		pool.mu.Lock()
		closedCount := 0
		for _, client := range pool.conns {
			client.Close()
			closedCount++
			pool.numOpen--
		}
		sshLog.Debug("closed ssh pool", slog.String("router", key.name), slog.Int("closed_conns", closedCount))
		pool.conns = nil
		pool.mu.Unlock()
	}
}

// execOnClient runs the command sequence sequentially over newly instantiated
// sessions on the provided active client connection.
func execOnClient(ctx context.Context, client *ssh.Client, router *RouterConfig, cmd []string) ([]string, error) {
	rname := routerMetricName(router)
	ret := make([]string, len(cmd))
	for i, c := range cmd {
		if ctx.Err() != nil {
			cerr := callerError(ctx)
			if errors.Is(cerr, errs.ExecTimeout) {
				metrics.RecordSSHCommand(rname, "buffered", "timeout", 0, 0)
			} else {
				metrics.RecordSSHCommand(rname, "buffered", "canceled", 0, 0)
			}
			return nil, cerr
		}
		sshLogAt(slog.LevelDebug, "ssh exec start", router,
			slog.Int("cmd_index", i),
			slog.String("cmd", c))
		execStart := time.Now()
		session, err := client.NewSession()
		if err != nil {
			dur := time.Since(execStart)
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				metrics.RecordSSHCommand(rname, "buffered", "timeout", dur, 0)
				sshLogAt(slog.LevelWarn, "command timed out", router,
					slog.Int("cmd_index", i),
					slog.String("cmd", c),
					slog.Duration("duration", dur),
					slog.Any("err", err))
				return nil, errs.ExecTimeout
			}
			metrics.RecordSSHCommand(rname, "buffered", "session_failed", dur, 0)
			sshLogAt(execLogLevel(ctx), "new session failed", router,
				slog.Int("cmd_index", i),
				slog.String("cmd", c),
				slog.Any("err", err))
			return nil, errs.ExecFailed
		}
		stdout := limitedStringBuilder{max: maxSSHOutputBytes}
		stderr := cappedBuffer{max: maxSSHStderrBytes}
		session.Stdout = &stdout
		session.Stderr = &stderr
		err = session.Run(c)
		if err != nil || stdout.exceeded {
			dur := time.Since(execStart)
			if stdout.exceeded || errors.Is(err, errOutputTooLarge) {
				metrics.RecordSSHCommand(rname, "buffered", "output_too_large", dur, 0)
				sshLogAt(slog.LevelWarn, "command output exceeded maximum size", router,
					slog.Int("cmd_index", i),
					slog.String("cmd", c),
					slog.Int("max_bytes", maxSSHOutputBytes),
					slog.Duration("duration", dur))
				session.Close()
				return nil, errs.ExecFailed
			}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				metrics.RecordSSHCommand(rname, "buffered", "timeout", dur, 0)
				sshLogAt(slog.LevelWarn, "command timed out", router,
					slog.Int("cmd_index", i),
					slog.String("cmd", c),
					slog.Duration("duration", dur),
					slog.String("stderr", truncate(stderr.String(), 512)),
					slog.Any("err", err))
				session.Close()
				return nil, errs.ExecTimeout
			}
			resLabel := "error"
			if errors.Is(ctx.Err(), context.Canceled) {
				resLabel = "canceled"
			}
			metrics.RecordSSHCommand(rname, "buffered", resLabel, dur, 0)
			sshLogAt(execLogLevel(ctx), "command failed", router,
				slog.Int("cmd_index", i),
				slog.String("cmd", c),
				slog.Duration("duration", dur),
				slog.String("stderr", truncate(stderr.String(), 512)),
				slog.Any("err", err))
			session.Close()
			return nil, errs.ExecFailed
		}
		output := stdout.String()
		dur := time.Since(execStart)
		metrics.RecordSSHCommand(rname, "buffered", "ok", dur, len(output))
		sshLogAt(slog.LevelDebug, "ssh exec ok", router,
			slog.Int("cmd_index", i),
			slog.Duration("duration", dur),
			slog.Int("output_bytes", len(output)))
		ret[i] = output
		session.Close()
	}
	return ret, nil
}

// SSHExec opens an SSH connection to the configured router and runs each
// command sequentially, returning the per-command stdout strings in order.
// Authentication methods offered: publickey (when SSHKey is set, with the
// SSHCert certificate offered before the plain key when SSHCert is set), or
// password and keyboard-interactive (when Password is set without SSHKey). Failures are
// returned as the coarse [errs] sentinels; detailed diagnostics are written
// to the server log. When ctx ends or the command timeout expires, the
// connection closes and the request ends with [errs.ExecCanceled] or [errs.ExecTimeout].
func SSHExec(ctx context.Context, router *RouterConfig, cmd []string) ([]string, error) {
	timeout := router.commandTimeout(sshCommandTimeout)
	return withSSHClient(ctx, router, len(cmd), true, func(client *ssh.Client) ([]string, error) {
		execCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		closed := make(chan struct{})
		stop := context.AfterFunc(execCtx, func() {
			client.Close()
			close(closed)
		})
		ret, err := execOnClient(execCtx, client, router, cmd)
		if !stop() {
			<-closed
			return nil, callerError(execCtx)
		}
		return ret, err
	})
}

// execOnClientStream runs the command sequence sequentially over newly
// instantiated sessions on client, streaming stdout chunks to onChunk as they
// arrive (flushed on newline or sshStreamChunkSize). If wd is non-nil, it records
// forward progress on command start and stdout reads while pausing idle checks
// during synchronous onChunk delivery.
func execOnClientStream(ctx context.Context, cancel context.CancelCauseFunc, wd *streamWatchdog, client *ssh.Client, router *RouterConfig, cmd []string, onChunk func(cmdIndex int, chunk []byte) error) error {
	rname := routerMetricName(router)
	buf := make([]byte, sshStreamChunkSize)
	pending := make([]byte, 0, sshStreamChunkSize)

	emit := func(cmdIndex int, data []byte) error {
		if len(data) == 0 || onChunk == nil {
			return nil
		}
		cp := make([]byte, len(data))
		copy(cp, data)
		if wd != nil {
			wd.PauseIdle()
			defer wd.ResumeIdle()
		}
		return onChunk(cmdIndex, cp)
	}

	for i, c := range cmd {
		if ctx.Err() != nil {
			cerr := callerError(ctx)
			if errors.Is(cerr, errs.ExecTimeout) {
				metrics.RecordSSHCommand(rname, "stream", "timeout", 0, 0)
			} else {
				metrics.RecordSSHCommand(rname, "stream", "canceled", 0, 0)
			}
			return cerr
		}
		if wd != nil {
			wd.Touch()
		}
		sshLogAt(slog.LevelDebug, "ssh stream exec start", router,
			slog.Int("cmd_index", i),
			slog.String("cmd", c))
		execStart := time.Now()
		session, err := client.NewSession()
		if err != nil {
			dur := time.Since(execStart)
			if isExecTimeout(ctx) {
				metrics.RecordSSHCommand(rname, "stream", "timeout", dur, 0)
				sshLogAt(slog.LevelWarn, "command timed out", router,
					slog.Int("cmd_index", i),
					slog.String("cmd", c),
					slog.Duration("duration", dur),
					slog.String("timeout_reason", timeoutReason(wd)),
					slog.Any("err", err))
				return errs.ExecTimeout
			}
			metrics.RecordSSHCommand(rname, "stream", "session_failed", dur, 0)
			sshLogAt(execLogLevel(ctx), "new session failed", router,
				slog.Int("cmd_index", i),
				slog.String("cmd", c),
				slog.Any("err", err))
			return errs.ExecFailed
		}

		stdoutPipe, err := session.StdoutPipe()
		if err != nil {
			session.Close()
			metrics.RecordSSHCommand(rname, "stream", "session_failed", time.Since(execStart), 0)
			sshLogAt(execLogLevel(ctx), "stdout pipe failed", router,
				slog.Int("cmd_index", i),
				slog.String("cmd", c),
				slog.Any("err", err))
			return errs.ExecFailed
		}
		stderr := cappedBuffer{max: maxSSHStderrBytes}
		session.Stderr = &stderr

		if err := session.Start(c); err != nil {
			session.Close()
			dur := time.Since(execStart)
			if isExecTimeout(ctx) {
				metrics.RecordSSHCommand(rname, "stream", "timeout", dur, 0)
				sshLogAt(slog.LevelWarn, "command timed out", router,
					slog.Int("cmd_index", i),
					slog.String("cmd", c),
					slog.Duration("duration", dur),
					slog.String("timeout_reason", timeoutReason(wd)),
					slog.Any("err", err))
				return errs.ExecTimeout
			}
			metrics.RecordSSHCommand(rname, "stream", "error", dur, 0)
			sshLogAt(execLogLevel(ctx), "command start failed", router,
				slog.Int("cmd_index", i),
				slog.String("cmd", c),
				slog.Any("err", err))
			return errs.ExecFailed
		}

		pending = pending[:0]
		totalBytes := 0
		var readErr error
		for {
			n, rerr := stdoutPipe.Read(buf)
			if n > 0 {
				if wd != nil {
					wd.Touch()
				}
				totalBytes += n
				pending = append(pending, buf[:n]...)

				if nl := bytes.LastIndexByte(pending, '\n'); nl >= 0 {
					if cbErr := emit(i, pending[:nl+1]); cbErr != nil {
						cancel(cbErr)
						session.Close()
						metrics.RecordSSHCommand(rname, "stream", "callback_error", time.Since(execStart), totalBytes)
						return cbErr
					}
					rem := copy(pending, pending[nl+1:])
					pending = pending[:rem]
				}
				if len(pending) >= sshStreamChunkSize {
					if cbErr := emit(i, pending); cbErr != nil {
						cancel(cbErr)
						session.Close()
						metrics.RecordSSHCommand(rname, "stream", "callback_error", time.Since(execStart), totalBytes)
						return cbErr
					}
					pending = pending[:0]
				}
			}
			if rerr != nil {
				readErr = rerr
				break
			}
		}

		if len(pending) > 0 {
			if cbErr := emit(i, pending); cbErr != nil {
				cancel(cbErr)
				session.Close()
				metrics.RecordSSHCommand(rname, "stream", "callback_error", time.Since(execStart), totalBytes)
				return cbErr
			}
			pending = pending[:0]
		}

		waitErr := session.Wait()
		if waitErr != nil || (readErr != nil && !errors.Is(readErr, io.EOF)) {
			err := waitErr
			if err == nil {
				err = readErr
			}
			dur := time.Since(execStart)
			if isExecTimeout(ctx) {
				metrics.RecordSSHCommand(rname, "stream", "timeout", dur, totalBytes)
				sshLogAt(slog.LevelWarn, "command timed out", router,
					slog.Int("cmd_index", i),
					slog.String("cmd", c),
					slog.Duration("duration", dur),
					slog.String("timeout_reason", timeoutReason(wd)),
					slog.String("stderr", truncate(stderr.String(), 512)),
					slog.Any("err", err))
				session.Close()
				return errs.ExecTimeout
			}
			resLabel := "error"
			if errors.Is(ctx.Err(), context.Canceled) {
				resLabel = "canceled"
			}
			metrics.RecordSSHCommand(rname, "stream", resLabel, dur, totalBytes)
			sshLogAt(execLogLevel(ctx), "command failed", router,
				slog.Int("cmd_index", i),
				slog.String("cmd", c),
				slog.Duration("duration", dur),
				slog.String("stderr", truncate(stderr.String(), 512)),
				slog.Any("err", err))
			session.Close()
			return errs.ExecFailed
		}
		dur := time.Since(execStart)
		metrics.RecordSSHCommand(rname, "stream", "ok", dur, totalBytes)
		sshLogAt(slog.LevelDebug, "ssh stream exec ok", router,
			slog.Int("cmd_index", i),
			slog.Duration("duration", dur),
			slog.Int("output_bytes", totalBytes))
		session.Close()
	}
	return nil
}

// SSHExecStream opens an SSH connection to the configured router and runs each
// command sequentially, invoking onChunk with incremental stdout bytes as they
// arrive without an output byte cap. The router's command_timeout (default
// sshCommandTimeout) acts as a sliding idle-read timeout reset whenever output
// bytes arrive, bounded overall by streamMaxDuration or caller cancellation.
func SSHExecStream(ctx context.Context, router *RouterConfig, cmd []string, onChunk func(cmdIndex int, chunk []byte) error) error {
	timeout := router.commandTimeout(sshCommandTimeout)
	rname := routerMetricName(router)
	_, err := withSSHClient(ctx, router, len(cmd), true, func(client *ssh.Client) ([]string, error) {
		execCtx, cancel, wd := newStreamWatchdog(ctx, timeout, streamMaxDuration)
		defer cancel(nil)
		defer wd.Stop()
		closed := make(chan struct{})
		stop := context.AfterFunc(execCtx, func() {
			client.Close()
			close(closed)
		})
		err := execOnClientStream(execCtx, cancel, wd, client, router, cmd, onChunk)
		if !stop() {
			<-closed
			if ctx.Err() != nil {
				cerr := callerError(ctx)
				if errors.Is(cerr, errs.ExecTimeout) {
					metrics.RecordStreamWatchdogTimeout(rname, "ssh", timeoutReason(wd))
				}
				return nil, cerr
			}
			if isExecTimeout(execCtx) {
				metrics.RecordStreamWatchdogTimeout(rname, "ssh", timeoutReason(wd))
				return nil, errs.ExecTimeout
			}
			return nil, err
		}
		return nil, err
	})
	return err
}

// isExecTimeout reports whether ctx ended due to a deadline or [errs.ExecTimeout].
func isExecTimeout(ctx context.Context) bool {
	return errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(context.Cause(ctx), errs.ExecTimeout)
}

// callerError returns the sentinel for the end of the caller's context ctx.
func callerError(ctx context.Context) error {
	if isExecTimeout(ctx) {
		return errs.ExecTimeout
	}
	return errs.ExecCanceled
}

// execLogLevel returns the level of a failure log: a caller that went away is not a router failure.
func execLogLevel(ctx context.Context) slog.Level {
	if errors.Is(ctx.Err(), context.Canceled) && !errors.Is(context.Cause(ctx), errs.ExecTimeout) {
		return slog.LevelInfo
	}
	return slog.LevelError
}

// withSSHClient authenticates to the router and calls run with a connected
// client. The client comes from the router's pool, or is dialed for this call
// only when pooling is off. When reuse is false, the client is new and is
// closed after run, and the pool only limits the open connections. commands is
// only logged.
func withSSHClient(ctx context.Context, router *RouterConfig, commands int, reuse bool, run func(*ssh.Client) ([]string, error)) ([]string, error) {
	rname := routerMetricName(router)
	if !router.HasSSHCredentials() {
		metrics.RecordSSHAuthError(rname, "no_credentials")
		return nil, errs.AuthFailed
	}

	if router.SSHPoolSize <= 0 {
		config, methods, err := sshClientConfig(router)
		if err != nil {
			return nil, err
		}
		sshLogAt(slog.LevelDebug, "ssh dial start (unpooled)", router,
			slog.Any("auth_methods", methods),
			slog.Int("commands", commands))
		dialStart := time.Now()
		client, err := dialSSH(ctx, router, config)
		dialDur := time.Since(dialStart)
		if err != nil {
			if ctx.Err() != nil {
				cerr := callerError(ctx)
				if errors.Is(cerr, errs.ExecTimeout) {
					metrics.RecordSSHDial(rname, "unpooled", "timeout", dialDur)
				} else {
					metrics.RecordSSHDial(rname, "unpooled", "canceled", dialDur)
				}
				return nil, cerr
			}
			metrics.RecordSSHDial(rname, "unpooled", "error", dialDur)
			sshLogAt(slog.LevelError, "dial failed", router,
				slog.Duration("duration", dialDur),
				slog.Any("err", err))
			return nil, errs.ConnectionFailed
		}
		metrics.RecordSSHDial(rname, "unpooled", "ok", dialDur)
		sshLogAt(slog.LevelDebug, "ssh dial ok (unpooled)", router,
			slog.Duration("duration", dialDur))
		defer func() {
			client.Close()
			sshLogAt(slog.LevelDebug, "ssh client close (unpooled)", router)
		}()
		return run(client)
	}

	// Pooled Execution Path
	pool := getPool(router)
	client, err := pool.Checkout(ctx, router, reuse, func() (*ssh.ClientConfig, error) {
		config, _, err := sshClientConfig(router)
		return config, err
	})
	if err != nil {
		if errors.Is(err, errs.PoolExhausted) || errors.Is(err, errs.AuthFailed) || errors.Is(err, errs.ExecCanceled) || errors.Is(err, errs.ExecTimeout) {
			return nil, err
		}
		sshLogAt(slog.LevelError, "checkout failed", router, slog.Any("err", err))
		return nil, errs.ConnectionFailed
	}

	ret, err := run(client)
	pool.recycleConn(client, router, err == nil, reuse)
	if err != nil {
		return nil, err
	}

	return ret, nil
}

// sshClientConfig reads the key and the certificate of router and returns the
// client config for one new connection with the names of its auth methods.
func sshClientConfig(router *RouterConfig) (*ssh.ClientConfig, []string, error) {
	rname := routerMetricName(router)
	auths := []ssh.AuthMethod{}
	methods := make([]string, 0, 3)
	if router.SSHKey != "" {
		k, err := os.ReadFile(router.SSHKey)
		if err != nil {
			metrics.RecordSSHAuthError(rname, "key_read")
			sshLogAt(slog.LevelError, "read ssh key failed", router,
				slog.String("key", router.SSHKey),
				slog.Any("err", err))
			return nil, nil, errs.AuthFailed
		}
		key, err := ssh.ParsePrivateKey(k)
		if err != nil {
			metrics.RecordSSHAuthError(rname, "key_parse")
			sshLogAt(slog.LevelError, "parse ssh key failed", router,
				slog.String("key", router.SSHKey),
				slog.Any("err", err))
			return nil, nil, errs.AuthFailed
		}
		signers := []ssh.Signer{key}
		if router.SSHCert != "" {
			certSigner, err := loadCertSigner(router, key)
			if err != nil {
				return nil, nil, err
			}
			signers = []ssh.Signer{certSigner, key}
			methods = append(methods, "publickey-cert")
		}
		auths = append(auths, ssh.PublicKeys(signers...))
		methods = append(methods, "publickey")
	} else if router.Password != "" {
		auths = append(auths,
			ssh.Password(router.Password),
			ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range questions {
					answers[i] = router.Password
				}
				return answers, nil
			}),
		)
		methods = append(methods, "password", "keyboard-interactive")
	}

	hostKeyCallback, err := sshHostKeyCallback(router)
	if err != nil {
		return nil, nil, err
	}

	return &ssh.ClientConfig{
		User:            router.Username,
		Auth:            auths,
		HostKeyCallback: hostKeyCallback,
	}, methods, nil
}

// sshHostKeyCallback returns the host-key verification callback for router,
// falling back to [ssh.InsecureIgnoreHostKey] when neither HostKey nor
// KnownHosts is configured.
func sshHostKeyCallback(router *RouterConfig) (ssh.HostKeyCallback, error) {
	rname := routerMetricName(router)
	if router.HostKey != "" && router.KnownHosts != "" {
		metrics.RecordSSHAuthError(rname, "host_key_config")
		sshLogAt(slog.LevelError, "ssh host_key and known_hosts are mutually exclusive", router)
		return nil, errs.AuthFailed
	}
	if router.HostKey != "" {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(router.HostKey))
		if err != nil {
			metrics.RecordSSHAuthError(rname, "host_key_config")
			sshLogAt(slog.LevelError, "parse ssh host_key failed", router, slog.Any("err", err))
			return nil, errs.AuthFailed
		}
		return ssh.FixedHostKey(pub), nil
	}
	if router.KnownHosts != "" {
		cb, err := knownhosts.New(router.KnownHosts)
		if err != nil {
			metrics.RecordSSHAuthError(rname, "host_key_config")
			sshLogAt(slog.LevelError, "load ssh known_hosts failed", router,
				slog.String("known_hosts", router.KnownHosts),
				slog.Any("err", err))
			return nil, errs.AuthFailed
		}
		return cb, nil
	}
	return ssh.InsecureIgnoreHostKey(), nil
}

// loadCertSigner reads the OpenSSH certificate at router.SSHCert and binds it
// to key. The file is read at every call, so a renewed certificate is used on
// the next connection.
func loadCertSigner(router *RouterConfig, key ssh.Signer) (ssh.Signer, error) {
	rname := routerMetricName(router)
	c, err := os.ReadFile(router.SSHCert)
	if err != nil {
		metrics.RecordSSHAuthError(rname, "cert_read")
		sshLogAt(slog.LevelError, "read ssh cert failed", router,
			slog.String("cert", router.SSHCert),
			slog.Any("err", err))
		return nil, errs.AuthFailed
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey(c)
	if err != nil {
		metrics.RecordSSHAuthError(rname, "cert_parse")
		sshLogAt(slog.LevelError, "parse ssh cert failed", router,
			slog.String("cert", router.SSHCert),
			slog.Any("err", err))
		return nil, errs.AuthFailed
	}
	cert, ok := pub.(*ssh.Certificate)
	if !ok {
		metrics.RecordSSHAuthError(rname, "cert_type")
		sshLogAt(slog.LevelError, "ssh cert file holds a plain public key, not a certificate", router,
			slog.String("cert", router.SSHCert),
			slog.String("key_type", pub.Type()))
		return nil, errs.AuthFailed
	}
	if cert.CertType != ssh.UserCert {
		metrics.RecordSSHAuthError(rname, "cert_type")
		sshLogAt(slog.LevelError, "ssh cert is not a user certificate", router,
			slog.String("cert", router.SSHCert),
			slog.Uint64("cert_type", uint64(cert.CertType)))
		return nil, errs.AuthFailed
	}
	signer, err := ssh.NewCertSigner(cert, key)
	if err != nil {
		metrics.RecordSSHAuthError(rname, "cert_mismatch")
		sshLogAt(slog.LevelError, "ssh cert does not match ssh key", router,
			slog.String("cert", router.SSHCert),
			slog.String("key", router.SSHKey),
			slog.Any("err", err))
		return nil, errs.AuthFailed
	}
	sshLogAt(slog.LevelDebug, "ssh cert loaded", router,
		slog.String("cert", router.SSHCert),
		slog.String("key_id", cert.KeyId),
		slog.Uint64("serial", cert.Serial),
		certTimeAttr("valid_before", cert.ValidBefore))
	if cert.ValidBefore <= math.MaxInt64 && cert.ValidBefore != ssh.CertTimeInfinity {
		metrics.SetSSHCertValidBefore(rname, int64(cert.ValidBefore))
	}
	// The server rejects a cert outside its validity window with a generic auth error, so name the cause here.
	now := time.Now().Unix()
	if cert.ValidAfter > math.MaxInt64 || now < int64(cert.ValidAfter) {
		metrics.RecordSSHCertWarning(rname, "not_yet_valid")
		sshLogAt(slog.LevelWarn, "ssh cert not yet valid", router,
			slog.String("cert", router.SSHCert),
			certTimeAttr("valid_after", cert.ValidAfter))
	}
	if cert.ValidBefore <= math.MaxInt64 && now >= int64(cert.ValidBefore) {
		metrics.RecordSSHCertWarning(rname, "expired")
		sshLogAt(slog.LevelWarn, "ssh cert expired", router,
			slog.String("cert", router.SSHCert),
			certTimeAttr("valid_before", cert.ValidBefore))
	}
	return signer, nil
}

// certTimeAttr renders an unsigned certificate time as a log attribute.
func certTimeAttr(key string, v uint64) slog.Attr {
	switch {
	case v == ssh.CertTimeInfinity:
		return slog.String(key, "forever")
	case v > math.MaxInt64:
		return slog.Uint64(key, v)
	default:
		return slog.Time(key, time.Unix(int64(v), 0).UTC())
	}
}

// truncate shortens s to at most n bytes, appending an ellipsis marker
// when truncation occurs.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…(truncated)"
}
