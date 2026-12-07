package bmp

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/AS203038/looking-glass/pkg/utils"
	"github.com/redis/go-redis/v9"
)

// maxBMPMessageLen caps the maximum accepted BMP message size (1 MiB).
var maxBMPMessageLen uint32 = 1 << 20

const (
	defaultMaxConnections = 256
	defaultStaleTTL       = 90 * time.Second
	defaultFlushInterval  = 100 * time.Millisecond
	defaultFlushBatchSize = 256
	eventQueueCapacity    = 1024
	reconcileFallbackWait = 10 * time.Second
)

// Collector manages the BMP TCP listener, active router sessions, and graceful shutdown.
type Collector struct {
	cfg             utils.BMPConfig
	rdb             *redis.Client
	rm              utils.RouterMap
	allowedPrefixes []netip.Prefix
	sem             chan struct{}
	ln              net.Listener
	log             *slog.Logger

	mu          sync.Mutex
	sessions    map[string]*bmpSession
	activeConns atomic.Int64
	wg          sync.WaitGroup
}

// Stats returns a point-in-time snapshot of the BMP collector's in-memory session and peer state.
func (c *Collector) Stats() metrics.BMPSnapshot {
	if c == nil {
		return metrics.BMPSnapshot{}
	}
	c.mu.Lock()
	sessList := make([]*bmpSession, 0, len(c.sessions))
	for _, s := range c.sessions {
		sessList = append(sessList, s)
	}
	c.mu.Unlock()

	snap := metrics.BMPSnapshot{
		ActiveConnections: int(c.activeConns.Load()),
		MaxConnections:    c.cfg.MaxConnections,
		QueueCapacity:     eventQueueCapacity,
		Sessions:          make([]metrics.BMPSessionSnapshot, 0, len(sessList)),
	}
	for _, s := range sessList {
		s.mu.RLock()
		rLabel := "<unmatched>"
		if s.matched && s.routerName != "" {
			rLabel = s.routerName
		}
		var recv, acc, sent uint64
		for _, ps := range s.peerStates {
			recv += ps.info.PrefixesReceived
			acc += ps.info.PrefixesAccepted
			sent += ps.info.PrefixesSent
			snap.Peers = append(snap.Peers, metrics.BMPPeerSnapshot{
				Router:           rLabel,
				PeerIP:           ps.info.IP,
				PeerASN:          ps.info.ASN,
				Up:               ps.info.State == "established",
				ReceivedPrefixes: ps.info.PrefixesReceived,
				AcceptedPrefixes: ps.info.PrefixesAccepted,
				SentPrefixes:     ps.info.PrefixesSent,
			})
		}
		ss := metrics.BMPSessionSnapshot{
			Router:           rLabel,
			Matched:          s.matched,
			ConnectedAt:      s.connectedAt,
			PeersEstablished: len(s.peerStates),
			QueueLen:         len(s.events),
			ReceivedPrefixes: recv,
			AcceptedPrefixes: acc,
			SentPrefixes:     sent,
			LocRIBPrefixes:   s.locRIBRoutes,
		}
		s.mu.RUnlock()
		snap.Sessions = append(snap.Sessions, ss)
	}
	return snap
}

// Addr returns the listener's bound network address.
func (c *Collector) Addr() net.Addr {
	if c == nil || c.ln == nil {
		return nil
	}
	return c.ln.Addr()
}

// Wait blocks until all active BMP connection handlers have flushed and exited.
func (c *Collector) Wait() {
	if c != nil {
		c.wg.Wait()
	}
}

// StartBMPListener initializes the concurrent TCP server to receive BMP feeds with default settings.
func StartBMPListener(ctx context.Context, listenAddr string, rdb *redis.Client, rm utils.RouterMap) error {
	_, err := StartBMPListenerWithConfig(ctx, utils.BMPConfig{
		Enabled: true,
		Listen:  listenAddr,
	}, rdb, rm)
	return err
}

// StartBMPListenerWithConfig initializes the BMP collector using cfg and returns the running Collector.
func StartBMPListenerWithConfig(ctx context.Context, cfg utils.BMPConfig, rdb *redis.Client, rm utils.RouterMap) (*Collector, error) {
	log := logging.Component("bmp")
	listenAddr := cfg.Listen
	if listenAddr == "" {
		listenAddr = ":11019"
	}

	allowed, err := parseAllowedCIDRs(cfg.AllowedCIDRs)
	if err != nil {
		log.Error("invalid BMP allowed_cidrs", slog.Any("err", err))
		return nil, err
	}

	if cfg.MaxConnections <= 0 {
		cfg.MaxConnections = defaultMaxConnections
	}
	if cfg.StaleTTL <= 0 {
		cfg.StaleTTL = defaultStaleTTL
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = defaultFlushInterval
	}
	if cfg.FlushBatchSize <= 0 {
		cfg.FlushBatchSize = defaultFlushBatchSize
	}

	ln, err := net.Listen("tcp", listenAddr)
	if err != nil {
		log.Error("failed to start BMP listener", slog.String("listen", listenAddr), slog.Any("err", err))
		return nil, err
	}

	c := &Collector{
		cfg:             cfg,
		rdb:             rdb,
		rm:              rm,
		allowedPrefixes: allowed,
		sem:             make(chan struct{}, cfg.MaxConnections),
		ln:              ln,
		log:             log,
		sessions:        make(map[string]*bmpSession),
	}

	log.Info("BMP collector active",
		slog.String("listen", ln.Addr().String()),
		slog.Int("max_connections", cfg.MaxConnections),
		slog.Duration("stale_ttl", cfg.StaleTTL))

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	go c.acceptLoop(ctx)

	return c, nil
}

func (c *Collector) acceptLoop(ctx context.Context) {
	defer c.ln.Close()
	for {
		conn, err := c.ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return
			default:
				metrics.RecordBMPConnection("accept_error")
				c.log.Debug("BMP accept failed", slog.Any("err", err))
				continue
			}
		}

		remoteIP, ok := extractNormalizedAddr(conn.RemoteAddr().String())
		if len(c.allowedPrefixes) > 0 && (!ok || !addrInPrefixes(remoteIP, c.allowedPrefixes)) {
			metrics.RecordBMPConnection("rejected_cidr")
			c.log.Warn("rejected BMP connection outside allowed_cidrs",
				slog.String("remote", conn.RemoteAddr().String()))
			_ = conn.Close()
			continue
		}

		select {
		case c.sem <- struct{}{}:
		default:
			metrics.RecordBMPConnection("rejected_max_connections")
			c.log.Warn("rejected BMP connection: max_connections reached",
				slog.String("remote", conn.RemoteAddr().String()),
				slog.Int("max_connections", c.cfg.MaxConnections))
			_ = conn.Close()
			continue
		}
		metrics.RecordBMPConnection("accepted")
		c.activeConns.Add(1)

		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetKeepAlive(true)
			_ = tc.SetKeepAlivePeriod(30 * time.Second)
		}

		c.wg.Add(1)
		go func(nc net.Conn) {
			defer c.wg.Done()
			defer c.activeConns.Add(-1)
			defer func() { <-c.sem }()
			c.handleConnection(ctx, nc)
		}(conn)
	}
}

type sessionPeerState struct {
	info          PeerInfo
	addPathIn     map[AFISAFI]bool
	addPathOut    map[AFISAFI]bool
	hasPostPolicy bool
}

type bmpSession struct {
	mu                sync.RWMutex
	id                string
	routerName        string
	matched           bool
	registered        bool
	remoteAddr        string
	sysName           string
	sysDescr          string
	localASN          uint32
	routerID          string
	connectedAt       int64
	ctx               context.Context
	cancel            context.CancelFunc
	events            chan bmpEvent
	peerStates        map[string]*sessionPeerState
	seenPeers         map[string]bool
	eorPeers          map[string]bool
	locRIBRoutes      uint64
	reconciled        bool
	terminatedCleanly bool
}

func (s *bmpSession) metricRouter() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.matched && s.routerName != "" {
		return s.routerName
	}
	return "<unmatched>"
}

func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (c *Collector) registerSession(routerName string, sess *bmpSession) {
	c.mu.Lock()
	prev := c.sessions[routerName]
	c.sessions[routerName] = sess
	c.mu.Unlock()

	if prev != nil && prev != sess {
		metrics.RecordBMPSessionReplacement(sess.metricRouter())
		c.log.Info("replacing active BMP session for router",
			slog.String("router", routerName),
			slog.String("old_session", prev.id),
			slog.String("new_session", sess.id))
		prev.cancel()
	}
}

func (c *Collector) unregisterSession(routerName string, sess *bmpSession) {
	c.mu.Lock()
	if cur, ok := c.sessions[routerName]; ok && cur == sess {
		delete(c.sessions, routerName)
	}
	c.mu.Unlock()
}

type bmpEventKind uint8

const (
	evtInitiation bmpEventKind = iota
	evtPeerUp
	evtPeerDown
	evtRouteMonitoring
	evtStatsReport
	evtTermination
)

type bmpEvent struct {
	kind   bmpEventKind
	peer   *PerPeerHeader
	init   *InitiationMessage
	peerUp *PeerUpMessage
	peerDn *PeerDownMessage
	update *BGPUpdate
	stats  *StatsReport
	term   *TerminationMessage
}

type batchKey struct {
	table   RIBTable
	peerKey string
}

type pendingRIBBatch struct {
	table         RIBTable
	peerKey       string
	peerIP        string
	peerASN       uint32
	hasPostPolicy bool
	mutations     []RIBBatchMutation
}

func (c *Collector) handleConnection(parentCtx context.Context, conn net.Conn) {
	defer conn.Close()

	sessCtx, sessCancel := context.WithCancel(parentCtx)
	defer sessCancel()

	stopClose := context.AfterFunc(sessCtx, func() { _ = conn.Close() })
	defer stopClose()

	routerName := findRouterByRemoteIP(conn.RemoteAddr(), c.rm)
	matched := routerName != ""
	remoteHost, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	if norm, ok := extractNormalizedAddr(conn.RemoteAddr().String()); ok {
		remoteHost = norm.String()
	}

	events := make(chan bmpEvent, eventQueueCapacity)
	sess := &bmpSession{
		id:          newSessionID(),
		routerName:  routerName,
		matched:     matched,
		remoteAddr:  conn.RemoteAddr().String(),
		connectedAt: time.Now().Unix(),
		ctx:         sessCtx,
		cancel:      sessCancel,
		events:      events,
		peerStates:  make(map[string]*sessionPeerState),
		seenPeers:   make(map[string]bool),
		eorPeers:    make(map[string]bool),
	}

	if matched {
		c.registerSession(routerName, sess)
		sess.registered = true
		c.upsertSessionRecord(sess)
		defer c.unregisterSession(routerName, sess)
	}

	logName := routerName
	if logName == "" {
		logName = remoteHost
	}
	log := c.log.With(
		slog.String("router", logName),
		slog.String("remote", conn.RemoteAddr().String()),
		slog.String("session", sess.id))
	log.Info("BMP router telemetry feed connected")

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		c.runSessionWriter(sess, events, remoteHost, log)
	}()

	c.runSessionReader(sessCtx, sess, conn, events, log)
	close(events)
	<-writerDone
}

func (c *Collector) upsertSessionRecord(sess *bmpSession) {
	if c.rdb == nil || sess.routerName == "" {
		return
	}
	info := RouterSessionInfo{
		SessionID:   sess.id,
		RemoteAddr:  sess.remoteAddr,
		SysName:     sess.sysName,
		SysDescr:    sess.sysDescr,
		LocalASN:    sess.localASN,
		RouterID:    sess.routerID,
		ConnectedAt: sess.connectedAt,
		LastSeen:    time.Now().Unix(),
	}
	_ = UpsertBMPRouterSession(sess.ctx, c.rdb, sess.routerName, info, c.cfg.StaleTTL)
}

func bmpMsgTypeLabel(msgType uint8) string {
	switch msgType {
	case BMPMsgTypeRouteMonitoring:
		return "route_monitoring"
	case BMPMsgTypeStatsReport:
		return "stats_report"
	case BMPMsgTypePeerDown:
		return "peer_down"
	case BMPMsgTypePeerUp:
		return "peer_up"
	case BMPMsgTypeInitiation:
		return "initiation"
	case BMPMsgTypeTermination:
		return "termination"
	case BMPMsgTypeRouteMirroring:
		return "route_mirroring"
	default:
		return "unknown"
	}
}

func (c *Collector) runSessionReader(ctx context.Context, sess *bmpSession, conn net.Conn, events chan<- bmpEvent, log *slog.Logger) {
	br := bufio.NewReaderSize(conn, 64*1024)
	headerBuf := make([]byte, bmpCommonHeaderLen)
	var payloadBuf []byte

	// Reader-local per-peer ADD-PATH capabilities extracted from PeerUp OPEN messages.
	type peerCaps struct {
		addPathIn  map[AFISAFI]bool
		addPathOut map[AFISAFI]bool
	}
	capsByPeer := make(map[string]peerCaps)

	for {
		if c.cfg.ReadTimeout > 0 {
			_ = conn.SetReadDeadline(time.Now().Add(c.cfg.ReadTimeout))
		}
		_, err := io.ReadFull(br, headerBuf)
		if err != nil {
			reason := "read_error"
			if ctx.Err() != nil {
				reason = "context_canceled"
			} else if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				reason = "eof"
			}
			metrics.RecordBMPSessionDisconnect(sess.metricRouter(), reason)
			log.Info("BMP telemetry feed disconnected", slog.Any("err", err))
			return
		}
		version, length, msgType, err := ParseBMPCommonHeader(headerBuf)
		if err != nil {
			metrics.RecordBMPDecodeError(sess.metricRouter(), "common_header")
			metrics.RecordBMPSessionDisconnect(sess.metricRouter(), "header_error")
			log.Error("malformed BMP common header", slog.Any("err", err))
			return
		}
		if version != BMPVersion {
			metrics.RecordBMPDecodeError(sess.metricRouter(), "common_header")
			metrics.RecordBMPSessionDisconnect(sess.metricRouter(), "unsupported_version")
			log.Error("unsupported BMP version", slog.Int("version", int(version)))
			return
		}
		if length < bmpCommonHeaderLen {
			metrics.RecordBMPDecodeError(sess.metricRouter(), "common_header")
			metrics.RecordBMPSessionDisconnect(sess.metricRouter(), "invalid_length")
			log.Error("invalid BMP message length", slog.Uint64("length", uint64(length)))
			return
		}
		if length > maxBMPMessageLen {
			metrics.RecordBMPDecodeError(sess.metricRouter(), "common_header")
			metrics.RecordBMPSessionDisconnect(sess.metricRouter(), "payload_too_large")
			log.Error("BMP message exceeds max length", slog.Uint64("length", uint64(length)))
			return
		}

		payloadLen := int(length - bmpCommonHeaderLen)
		if cap(payloadBuf) < payloadLen {
			payloadBuf = make([]byte, payloadLen)
		}
		payload := payloadBuf[:payloadLen]
		if payloadLen > 0 {
			_, err = io.ReadFull(br, payload)
			if err != nil {
				reason := "read_error"
				if ctx.Err() != nil {
					reason = "context_canceled"
				} else if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
					reason = "eof"
				}
				metrics.RecordBMPSessionDisconnect(sess.metricRouter(), reason)
				log.Error("failed to read BMP payload", slog.Any("err", err))
				return
			}
		}

		rlabel := sess.metricRouter()
		metrics.RecordBMPMessage(rlabel, bmpMsgTypeLabel(msgType), int(length))

		var ev bmpEvent
		var sendEvent bool

		switch msgType {
		case BMPMsgTypeInitiation:
			initMsg, ierr := ParseInitiationMessage(payload)
			if ierr != nil {
				metrics.RecordBMPDecodeError(rlabel, "initiation")
				log.Debug("malformed BMP Initiation message", slog.Any("err", ierr))
				continue
			}
			ev = bmpEvent{kind: evtInitiation, init: initMsg}
			sendEvent = true

		case BMPMsgTypeTermination:
			termMsg, terr := ParseTerminationMessage(payload)
			if terr != nil {
				metrics.RecordBMPDecodeError(rlabel, "termination")
				log.Debug("malformed BMP Termination message", slog.Any("err", terr))
				termMsg = &TerminationMessage{ReasonText: "terminated"}
			}
			ev = bmpEvent{kind: evtTermination, term: termMsg}
			sendEvent = true

		case BMPMsgTypePeerUp:
			if len(payload) < bmpPerPeerHeaderLen {
				metrics.RecordBMPDecodeError(rlabel, "per_peer_header")
				continue
			}
			peer, perr := ParsePerPeerHeader(payload[:bmpPerPeerHeaderLen])
			if perr != nil {
				metrics.RecordBMPDecodeError(rlabel, "per_peer_header")
				continue
			}
			var peerUp *PeerUpMessage
			if len(payload) > bmpPerPeerHeaderLen {
				var uerr error
				peerUp, uerr = ParsePeerUpMessage(peer, payload[bmpPerPeerHeaderLen:])
				if uerr != nil {
					metrics.RecordBMPDecodeError(rlabel, "peer_up")
					log.Debug("malformed BMP PeerUp body", slog.String("peer", peer.PeerAddress), slog.Any("err", uerr))
				} else {
					capsByPeer[peer.PeerKey()] = peerCaps{
						addPathIn:  peerUp.AddPathIn(),
						addPathOut: peerUp.AddPathOut(),
					}
				}
			}
			ev = bmpEvent{kind: evtPeerUp, peer: peer, peerUp: peerUp}
			sendEvent = true

		case BMPMsgTypePeerDown:
			if len(payload) < bmpPerPeerHeaderLen {
				metrics.RecordBMPDecodeError(rlabel, "per_peer_header")
				continue
			}
			peer, perr := ParsePerPeerHeader(payload[:bmpPerPeerHeaderLen])
			if perr != nil {
				metrics.RecordBMPDecodeError(rlabel, "per_peer_header")
				continue
			}
			var peerDn *PeerDownMessage
			if len(payload) > bmpPerPeerHeaderLen {
				var derr error
				peerDn, derr = ParsePeerDownMessage(payload[bmpPerPeerHeaderLen:])
				if derr != nil {
					metrics.RecordBMPDecodeError(rlabel, "peer_down")
					log.Debug("malformed BMP PeerDown body", slog.String("peer", peer.PeerAddress), slog.Any("err", derr))
				}
			}
			delete(capsByPeer, peer.PeerKey())
			ev = bmpEvent{kind: evtPeerDown, peer: peer, peerDn: peerDn}
			sendEvent = true

		case BMPMsgTypeStatsReport:
			if len(payload) < bmpPerPeerHeaderLen {
				metrics.RecordBMPDecodeError(rlabel, "per_peer_header")
				continue
			}
			peer, perr := ParsePerPeerHeader(payload[:bmpPerPeerHeaderLen])
			if perr != nil {
				metrics.RecordBMPDecodeError(rlabel, "per_peer_header")
				continue
			}
			stats, serr := ParseStatsReport(payload[bmpPerPeerHeaderLen:])
			if serr != nil {
				metrics.RecordBMPDecodeError(rlabel, "stats_report")
				log.Debug("malformed BMP StatsReport", slog.String("peer", peer.PeerAddress), slog.Any("err", serr))
				continue
			}
			ev = bmpEvent{kind: evtStatsReport, peer: peer, stats: stats}
			sendEvent = true

		case BMPMsgTypeRouteMonitoring:
			if len(payload) < bmpPerPeerHeaderLen {
				metrics.RecordBMPDecodeError(rlabel, "per_peer_header")
				continue
			}
			peer, perr := ParsePerPeerHeader(payload[:bmpPerPeerHeaderLen])
			if perr != nil {
				metrics.RecordBMPDecodeError(rlabel, "per_peer_header")
				continue
			}
			bgpPayload := payload[bmpPerPeerHeaderLen:]
			bgpMsg, _, berr := ParseBGPMessage(bgpPayload)
			if berr != nil {
				metrics.RecordBMPDecodeError(rlabel, "bgp_frame")
				continue
			}
			if bgpMsg.Type != BGPMsgUpdate {
				continue
			}
			opts := BGPUpdateOptions{
				TwoByteASN: peer.Is2ByteASN(),
			}
			if caps, ok := capsByPeer[peer.PeerKey()]; ok {
				if peer.IsAdjRIBOut() {
					opts.AddPath = caps.addPathOut
				} else if !peer.IsLocRIB() {
					opts.AddPath = caps.addPathIn
				}
			}
			update, uerr := ParseBGPUpdateWithOptions(bgpMsg.Body, opts)
			if uerr != nil {
				metrics.RecordBMPDecodeError(rlabel, "bgp_update")
				log.Debug("malformed BGP UPDATE in BMP RouteMonitoring",
					slog.String("peer", peer.PeerAddress),
					slog.Any("err", uerr))
				continue
			}
			ev = bmpEvent{kind: evtRouteMonitoring, peer: peer, update: update}
			sendEvent = true

		case BMPMsgTypeRouteMirroring:
			log.Debug("ignoring BMP RouteMirroring message")
			continue

		default:
			log.Debug("ignoring unknown BMP message type", slog.Int("type", int(msgType)))
			continue
		}

		if sendEvent {
			select {
			case events <- ev:
			case <-ctx.Done():
				metrics.RecordBMPSessionDisconnect(sess.metricRouter(), "context_canceled")
				return
			}
		}
		if msgType == BMPMsgTypeTermination {
			metrics.RecordBMPSessionDisconnect(sess.metricRouter(), "clean_termination")
			return
		}
	}
}

func (c *Collector) runSessionWriter(sess *bmpSession, events <-chan bmpEvent, remoteHost string, log *slog.Logger) {
	pending := make(map[batchKey]*pendingRIBBatch)
	var pendingOrder []batchKey
	pendingCount := 0

	flushTicker := time.NewTicker(c.cfg.FlushInterval)
	defer flushTicker.Stop()

	hbInterval := c.cfg.StaleTTL / 3
	if hbInterval < time.Second {
		hbInterval = time.Second
	}
	heartbeatTicker := time.NewTicker(hbInterval)
	defer heartbeatTicker.Stop()

	reconcileTimer := time.NewTimer(reconcileFallbackWait)
	defer reconcileTimer.Stop()

	var lastRedisErrLog time.Time
	logRedisErr := func(msg string, err error) {
		if time.Since(lastRedisErrLog) >= 5*time.Second {
			lastRedisErrLog = time.Now()
			log.Warn(msg, slog.Any("err", err))
		}
	}

	bindFallbackRouter := func() bool {
		if sess.routerName != "" {
			return true
		}
		if c.cfg.StrictRouterMatch {
			metrics.RecordBMPConnection("rejected_strict_match")
			log.Warn("closing unmatched BMP connection under strict_router_match")
			sess.cancel()
			return false
		}
		sess.mu.Lock()
		sess.routerName = remoteHost
		sess.mu.Unlock()
		c.registerSession(sess.routerName, sess)
		sess.registered = true
		c.upsertSessionRecord(sess)
		return true
	}

	flushPending := func() {
		if len(pendingOrder) == 0 || c.rdb == nil || sess.routerName == "" {
			pending = make(map[batchKey]*pendingRIBBatch)
			pendingOrder = pendingOrder[:0]
			pendingCount = 0
			return
		}
		rlabel := sess.metricRouter()
		flushStart := time.Now()
		totalMutations := 0
		hadErr := false
		for _, k := range pendingOrder {
			b := pending[k]
			if b == nil || len(b.mutations) == 0 {
				continue
			}
			totalMutations += len(b.mutations)
			res, err := ApplyRIBMutations(
				sess.ctx, c.rdb, sess.routerName,
				b.table, b.peerKey, b.peerIP, b.peerASN,
				b.hasPostPolicy, b.mutations,
			)
			if err != nil {
				hadErr = true
				logRedisErr("BMP RIB batch write failed", err)
				continue
			}
			if b.table == TableLocRIB {
				sess.mu.Lock()
				sess.locRIBRoutes = applyCounterDelta(sess.locRIBRoutes, res.ReceivedDelta)
				sess.mu.Unlock()
			} else {
				sess.mu.Lock()
				if ps := sess.peerStates[b.peerKey]; ps != nil {
					switch b.table {
					case TableAdjRIBIn:
						prevPost := ps.info.HasPostPolicy
						if res.SawPrePolicy {
							ps.info.HasPrePolicy = true
						}
						if res.SawPostPolicy {
							ps.info.HasPostPolicy = true
						}
						if b.hasPostPolicy {
							ps.info.HasPostPolicy = true
						}
						ps.info.PrefixesReceived = applyCounterDelta(ps.info.PrefixesReceived, res.ReceivedDelta)
						if ps.info.HasPostPolicy {
							if !prevPost {
								ps.info.PrefixesAccepted = 0
							}
							ps.info.PrefixesAccepted = applyCounterDelta(ps.info.PrefixesAccepted, res.AcceptedDelta)
						} else {
							ps.info.PrefixesAccepted = ps.info.PrefixesReceived
						}
					case TableAdjRIBOut:
						ps.info.HasAdjRIBOut = true
						ps.info.PrefixesSent = applyCounterDelta(ps.info.PrefixesSent, res.ReceivedDelta)
					}
				}
				sess.mu.Unlock()
				if err := applyPeerCounterDelta(sess.ctx, c.rdb, sess.routerName, b.peerKey, b.table, b.hasPostPolicy, res); err != nil {
					hadErr = true
					logRedisErr("BMP peer counter update failed", err)
				}
			}
		}
		if totalMutations > 0 {
			resLabel := "ok"
			if hadErr {
				resLabel = "error"
			}
			metrics.RecordBMPFlush(rlabel, resLabel, totalMutations, time.Since(flushStart))
		}
		pending = make(map[batchKey]*pendingRIBBatch)
		pendingOrder = pendingOrder[:0]
		pendingCount = 0
	}

	defer func() {
		if sess.registered {
			c.unregisterSession(sess.routerName, sess)
			if c.rdb != nil {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = ExpireBMPSessionIfOwner(cleanupCtx, c.rdb, sess.routerName, sess.id, c.cfg.StaleTTL, sess.terminatedCleanly)
			}
		}
	}()

	for {
		select {
		case ev, ok := <-events:
			if !ok {
				flushPending()
				return
			}

			switch ev.kind {
			case evtInitiation:
				if ev.init != nil {
					if ev.init.SysName != "" {
						sess.sysName = ev.init.SysName
					}
					if ev.init.SysDescr != "" {
						sess.sysDescr = ev.init.SysDescr
					}
					if !sess.matched && ev.init.SysName != "" {
						if rn := findRouterBySysName(ev.init.SysName, c.rm); rn != "" {
							sess.mu.Lock()
							sess.routerName = rn
							sess.matched = true
							sess.mu.Unlock()
							c.registerSession(rn, sess)
							sess.registered = true
							log = c.log.With(
								slog.String("router", rn),
								slog.String("remote", sess.remoteAddr),
								slog.String("session", sess.id))
							log.Info("matched BMP connection via Initiation sysName", slog.String("sys_name", ev.init.SysName))
						}
					}
					if sess.registered {
						c.upsertSessionRecord(sess)
					}
				}

			case evtTermination:
				flushPending()
				sess.terminatedCleanly = true
				if ev.term != nil {
					log.Info("BMP session terminated by router", slog.String("reason", ev.term.ReasonText))
				}

			case evtPeerUp:
				if !bindFallbackRouter() {
					return
				}
				flushPending()
				peer := ev.peer
				pk := peer.PeerKey()
				info := PeerInfo{
					IP:        peer.PeerAddress,
					ASN:       peer.PeerAS,
					State:     "established",
					BGPID:     peer.PeerBGPID,
					PeerType:  peer.PeerType,
					RD:        peer.RDString(),
					SessionID: sess.id,
				}
				var ps sessionPeerState
				if ev.peerUp != nil {
					info.LocalIP = ev.peerUp.LocalAddress
					info.Description = ev.peerUp.Description
					fams := ev.peerUp.NegotiatedFamilies()
					if len(fams) > 0 {
						parts := make([]string, len(fams))
						for i, f := range fams {
							parts[i] = f.String()
						}
						info.AddressFamily = strings.Join(parts, ",")
					}
					ps.addPathIn = ev.peerUp.AddPathIn()
					ps.addPathOut = ev.peerUp.AddPathOut()
					if ev.peerUp.SentOpen != nil {
						changed := false
						if sess.localASN == 0 && ev.peerUp.SentOpen.ASN != 0 {
							sess.localASN = ev.peerUp.SentOpen.ASN
							changed = true
						}
						if sess.routerID == "" && ev.peerUp.SentOpen.BGPID != "" {
							sess.routerID = ev.peerUp.SentOpen.BGPID
							changed = true
						}
						if changed {
							c.upsertSessionRecord(sess)
						}
					}
				}
				if info.AddressFamily == "" {
					if peer.IsIPv6() {
						info.AddressFamily = "ipv6-unicast"
					} else {
						info.AddressFamily = "ipv4-unicast"
					}
				}
				ps.info = info
				sess.mu.Lock()
				sess.peerStates[pk] = &ps
				sess.mu.Unlock()
				sess.seenPeers[pk] = true

				metrics.RecordBMPPeerEvent(sess.metricRouter(), "up")
				log.Info("BMP BGP Peer session established",
					slog.String("peer_ip", peer.PeerAddress),
					slog.Uint64("peer_asn", uint64(peer.PeerAS)))
				if err := UpdateBMPPeerLifecycle(sess.ctx, c.rdb, sess.routerName, pk, info); err != nil {
					logRedisErr("BMP PeerUp Redis update failed", err)
				}

			case evtPeerDown:
				if !bindFallbackRouter() {
					return
				}
				flushPending()
				peer := ev.peer
				pk := peer.PeerKey()
				info := PeerInfo{
					IP:        peer.PeerAddress,
					ASN:       peer.PeerAS,
					State:     "down",
					BGPID:     peer.PeerBGPID,
					PeerType:  peer.PeerType,
					RD:        peer.RDString(),
					SessionID: sess.id,
				}
				if ev.peerDn != nil {
					info.StateDetail = ev.peerDn.ReasonText
				}
				sess.mu.Lock()
				delete(sess.peerStates, pk)
				sess.mu.Unlock()

				metrics.RecordBMPPeerEvent(sess.metricRouter(), "down")
				log.Info("BMP BGP Peer session terminated",
					slog.String("peer_ip", peer.PeerAddress),
					slog.Uint64("peer_asn", uint64(peer.PeerAS)),
					slog.String("detail", info.StateDetail))
				if err := UpdateBMPPeerLifecycle(sess.ctx, c.rdb, sess.routerName, pk, info); err != nil {
					logRedisErr("BMP PeerDown Redis update failed", err)
				}

			case evtStatsReport:
				if !bindFallbackRouter() {
					return
				}
				flushPending()
				sess.mu.Lock()
				if ev.stats != nil {
					if ps := sess.peerStates[ev.peer.PeerKey()]; ps != nil {
						if ev.stats.HasAdjRIBIn {
							ps.info.PrefixesReceived = ev.stats.AdjRIBInRoutes
							if ev.stats.HasRejected && ev.stats.AdjRIBInRoutes >= ev.stats.RejectedPrefixes {
								ps.info.PrefixesAccepted = ev.stats.AdjRIBInRoutes - ev.stats.RejectedPrefixes
							}
						}
						if ev.stats.HasAdjRIBOutPost {
							ps.info.PrefixesSent = ev.stats.AdjRIBOutPostRoutes
						} else if ev.stats.HasAdjRIBOutPre {
							ps.info.PrefixesSent = ev.stats.AdjRIBOutPreRoutes
						}
					}
					if ev.stats.HasLocRIB {
						sess.locRIBRoutes = ev.stats.LocRIBRoutes
					}
				}
				sess.mu.Unlock()
				if err := UpdateBMPPeerStats(sess.ctx, c.rdb, sess.routerName, ev.peer.PeerKey(), ev.stats); err != nil {
					logRedisErr("BMP StatsReport Redis update failed", err)
				}

			case evtRouteMonitoring:
				if !bindFallbackRouter() {
					return
				}
				peer := ev.peer
				pk := peer.PeerKey()
				table := TableAdjRIBIn
				if peer.IsLocRIB() {
					table = TableLocRIB
				} else if peer.IsAdjRIBOut() {
					table = TableAdjRIBOut
				}

				sess.mu.RLock()
				ps := sess.peerStates[pk]
				sess.mu.RUnlock()
				if ps == nil && table != TableLocRIB {
					// RouteMonitoring arrived before PeerUp (e.g. direct stream); create baseline peer record.
					info := PeerInfo{
						IP:        peer.PeerAddress,
						ASN:       peer.PeerAS,
						State:     "established",
						BGPID:     peer.PeerBGPID,
						PeerType:  peer.PeerType,
						RD:        peer.RDString(),
						SessionID: sess.id,
					}
					if peer.IsIPv6() {
						info.AddressFamily = "ipv6-unicast"
					} else {
						info.AddressFamily = "ipv4-unicast"
					}
					ps = &sessionPeerState{info: info}
					sess.mu.Lock()
					sess.peerStates[pk] = ps
					sess.mu.Unlock()
					sess.seenPeers[pk] = true
					metrics.RecordBMPPeerEvent(sess.metricRouter(), "implicit_up")
					_ = UpdateBMPPeerLifecycle(sess.ctx, c.rdb, sess.routerName, pk, info)
				}

				if ps != nil && table == TableAdjRIBIn && peer.IsPostPolicy() {
					ps.hasPostPolicy = true
				}

				if ev.update.IsEoR {
					flushPending()
					metrics.RecordBMPEoR(sess.metricRouter())
					sess.eorPeers[pk] = true
					if !sess.reconciled && len(sess.seenPeers) > 0 && len(sess.eorPeers) >= len(sess.seenPeers) {
						sess.reconciled = true
						recRes := "ok"
						if err := ReconcileStalePeers(sess.ctx, c.rdb, sess.routerName, sess.id); err != nil {
							recRes = "error"
						}
						metrics.RecordBMPReconciliation(sess.metricRouter(), "eor", recRes)
					}
				}

				if len(ev.update.Withdrawn) == 0 && len(ev.update.Announced) == 0 {
					continue
				}

				ts := time.Now().Unix()
				if pt := peer.Timestamp(); !pt.IsZero() {
					ts = pt.Unix()
				}
				attrs := RouteAttrs{
					ASPath:           ev.update.ASPath,
					Origin:           ev.update.Origin,
					MED:              ev.update.MED,
					LocalPref:        ev.update.LocalPref,
					Communities:      ev.update.Communities,
					LargeCommunities: ev.update.LargeCommunities,
					Timestamp:        ts,
				}
				isPost := peer.IsPostPolicy()
				hasPost := ps != nil && ps.hasPostPolicy
				tableLabel := "adj_rib_in"
				policyLabel := "pre"
				switch table {
				case TableAdjRIBOut:
					tableLabel = "adj_rib_out"
					policyLabel = "na"
				case TableLocRIB:
					tableLabel = "loc_rib"
					policyLabel = "na"
				default:
					if isPost {
						policyLabel = "post"
					}
				}
				rlabel := sess.metricRouter()
				metrics.RecordBMPRouteMutations(rlabel, tableLabel, "withdraw", policyLabel, len(ev.update.Withdrawn))
				metrics.RecordBMPRouteMutations(rlabel, tableLabel, "announce", policyLabel, len(ev.update.Announced))

				bk := batchKey{table: table, peerKey: pk}
				batch := pending[bk]
				if batch == nil {
					batch = &pendingRIBBatch{
						table:         table,
						peerKey:       pk,
						peerIP:        peer.PeerAddress,
						peerASN:       peer.PeerAS,
						hasPostPolicy: hasPost,
					}
					pending[bk] = batch
					pendingOrder = append(pendingOrder, bk)
				} else if hasPost {
					batch.hasPostPolicy = true
				}

				for _, n := range ev.update.Withdrawn {
					batch.mutations = append(batch.mutations, RIBBatchMutation{
						Withdraw:   true,
						NLRI:       n,
						Attrs:      attrs,
						PostPolicy: isPost,
					})
					pendingCount++
				}
				for _, n := range ev.update.Announced {
					batch.mutations = append(batch.mutations, RIBBatchMutation{
						Withdraw:   false,
						NLRI:       n,
						Attrs:      attrs,
						PostPolicy: isPost,
					})
					pendingCount++
				}
				if pendingCount >= c.cfg.FlushBatchSize {
					flushPending()
				}
			}

		case <-flushTicker.C:
			flushPending()

		case <-heartbeatTicker.C:
			if sess.registered && c.rdb != nil {
				info := RouterSessionInfo{
					SessionID:   sess.id,
					RemoteAddr:  sess.remoteAddr,
					SysName:     sess.sysName,
					SysDescr:    sess.sysDescr,
					LocalASN:    sess.localASN,
					RouterID:    sess.routerID,
					ConnectedAt: sess.connectedAt,
				}
				if err := RefreshBMPSessionHeartbeat(sess.ctx, c.rdb, sess.routerName, sess.id, info, c.cfg.StaleTTL); err != nil {
					metrics.RecordBMPHeartbeat(sess.metricRouter(), "error")
					logRedisErr("BMP heartbeat refresh failed", err)
				} else {
					metrics.RecordBMPHeartbeat(sess.metricRouter(), "ok")
				}
			}

		case <-reconcileTimer.C:
			if sess.registered && !sess.reconciled && c.rdb != nil {
				sess.reconciled = true
				recRes := "ok"
				if err := ReconcileStalePeers(sess.ctx, c.rdb, sess.routerName, sess.id); err != nil {
					recRes = "error"
				}
				metrics.RecordBMPReconciliation(sess.metricRouter(), "fallback_timer", recRes)
			}
		}
	}
}

func parseAllowedCIDRs(entries []string) ([]netip.Prefix, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		if pfx, err := netip.ParsePrefix(entry); err == nil {
			addr := pfx.Addr().Unmap()
			if pfx.Addr().Is4In6() {
				out = append(out, netip.PrefixFrom(addr, pfx.Bits()-96).Masked())
			} else {
				out = append(out, netip.PrefixFrom(addr, pfx.Bits()).Masked())
			}
			continue
		}
		if addr, err := netip.ParseAddr(entry); err == nil {
			u := addr.Unmap()
			out = append(out, netip.PrefixFrom(u, u.BitLen()))
			continue
		}
		return nil, fmt.Errorf("invalid CIDR or IP %q", entry)
	}
	return out, nil
}

func addrInPrefixes(addr netip.Addr, prefixes []netip.Prefix) bool {
	u := addr.Unmap()
	for _, pfx := range prefixes {
		if pfx.Contains(u) {
			return true
		}
	}
	return false
}

func extractNormalizedAddr(raw string) (netip.Addr, bool) {
	host := raw
	if h, _, err := net.SplitHostPort(raw); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func stripPort(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}

// findRouterByRemoteIP matches the incoming BMP connection IP with configured devices.
func findRouterByRemoteIP(remoteAddr net.Addr, rm utils.RouterMap) string {
	if remoteAddr == nil || len(rm) == 0 {
		return ""
	}
	remoteIP, ok := extractNormalizedAddr(remoteAddr.String())
	if !ok {
		return ""
	}

	// Pass 1: explicit BMPAddress (IP or CIDR) or literal Hostname IP.
	for _, dev := range rm {
		if dev.Config == nil {
			continue
		}
		if dev.Config.BMPAddress != "" {
			if pfx, err := netip.ParsePrefix(dev.Config.BMPAddress); err == nil {
				u := pfx.Addr().Unmap()
				bits := pfx.Bits()
				if pfx.Addr().Is4In6() {
					bits -= 96
				}
				if netip.PrefixFrom(u, bits).Contains(remoteIP) {
					return dev.Config.Name
				}
			} else if addr, aok := extractNormalizedAddr(dev.Config.BMPAddress); aok && addr == remoteIP {
				return dev.Config.Name
			}
		}
		if addr, aok := extractNormalizedAddr(dev.Config.Hostname); aok && addr == remoteIP {
			return dev.Config.Name
		}
	}

	// Pass 2: Source4 / Source6 (ignoring default 127.0.0.1 / ::1 unless remote is loopback).
	for _, dev := range rm {
		if dev.Config == nil {
			continue
		}
		for _, src := range []*utils.IPNet{dev.Config.Source4, dev.Config.Source6} {
			if src == nil {
				continue
			}
			if addr, aerr := netip.ParseAddr(src.IP); aerr == nil {
				u := addr.Unmap()
				if u.IsLoopback() && !remoteIP.IsLoopback() {
					continue
				}
				if u == remoteIP {
					return dev.Config.Name
				}
			}
		}
	}

	// Pass 3: DNS resolution for non-IP BMPAddress or Hostname.
	for _, dev := range rm {
		if dev.Config == nil {
			continue
		}
		for _, candidate := range []string{dev.Config.BMPAddress, dev.Config.Hostname} {
			if candidate == "" {
				continue
			}
			host := stripPort(candidate)
			if _, err := netip.ParseAddr(host); err == nil {
				continue
			}
			if _, err := netip.ParsePrefix(host); err == nil {
				continue
			}
			lookupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			addrs, err := net.DefaultResolver.LookupHost(lookupCtx, host)
			cancel()
			if err == nil {
				for _, a := range addrs {
					if parsed, perr := netip.ParseAddr(a); perr == nil && parsed.Unmap() == remoteIP {
						return dev.Config.Name
					}
				}
			}
		}
	}
	return ""
}

func findRouterBySysName(sysName string, rm utils.RouterMap) string {
	target := strings.TrimSpace(sysName)
	if target == "" {
		return ""
	}
	for _, dev := range rm {
		if dev.Config == nil {
			continue
		}
		if strings.EqualFold(dev.Config.Name, target) {
			return dev.Config.Name
		}
		if strings.EqualFold(stripPort(dev.Config.Hostname), target) {
			return dev.Config.Name
		}
	}
	return ""
}
