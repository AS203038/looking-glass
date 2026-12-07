package bmp

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/redis/go-redis/v9"
)

const (
	redisBMPPeersPrefix               = "lg:bmp:peers:"
	redisBMPRibPrefix                 = "lg:bmp:rib:"
	redisBMPRibOutPrefix              = "lg:bmp:rib:out:"
	redisBMPLocRIBPrefix              = "lg:bmp:locrib:"
	redisBMPSessionPrefix             = "lg:bmp:session:"
	redisBMPIndexASPrefix             = "lg:bmp:index:as:"
	redisBMPIndexCommunityPrefix      = "lg:bmp:index:community:"
	redisBMPIndexLargeCommunityPrefix = "lg:bmp:index:large_community:"

	indexMemberSeparator = "|"

	maxEmptyHScanRounds = 64
	hmgetBatchSize      = 500
	bmpStreamBatchSize  = 500
	bmpSetScanCount     = 2000
	bmpPeerPipeBatch    = 64
)

// RIBTable selects which BGP RIB table a BMP message targets.
type RIBTable uint8

const (
	TableAdjRIBIn RIBTable = iota
	TableAdjRIBOut
	TableLocRIB
)

// RouterSessionInfo records metadata and liveness for a router's active BMP collector connection.
type RouterSessionInfo struct {
	SessionID   string `json:"session_id"`
	RemoteAddr  string `json:"remote_addr,omitempty"`
	SysName     string `json:"sys_name,omitempty"`
	SysDescr    string `json:"sys_descr,omitempty"`
	LocalASN    uint32 `json:"local_asn,omitempty"`
	RouterID    string `json:"router_id,omitempty"`
	ConnectedAt int64  `json:"connected_at"`
	LastSeen    int64  `json:"last_seen"`
}

// PeerInfo records BGP peer session status retrieved via BMP.
type PeerInfo struct {
	IP               string `json:"peer_ip"`
	ASN              uint32 `json:"peer_asn"`
	State            string `json:"state"`
	StateDetail      string `json:"state_detail,omitempty"`
	Description      string `json:"description,omitempty"`
	AddressFamily    string `json:"address_family,omitempty"`
	UptimeSeconds    uint64 `json:"uptime_seconds"`
	EstablishedAt    int64  `json:"established_at,omitempty"`
	BGPID            string `json:"bgp_id"`
	LocalIP          string `json:"local_ip,omitempty"`
	PeerType         uint8  `json:"peer_type,omitempty"`
	RD               string `json:"rd,omitempty"`
	Timestamp        int64  `json:"timestamp"`
	PrefixesReceived uint64 `json:"prefixes_received"`
	PrefixesAccepted uint64 `json:"prefixes_accepted"`
	PrefixesSent     uint64 `json:"prefixes_sent,omitempty"`
	HasPrePolicy     bool   `json:"has_pre_policy,omitempty"`
	HasPostPolicy    bool   `json:"has_post_policy,omitempty"`
	HasAdjRIBOut     bool   `json:"has_adj_rib_out,omitempty"`
	SessionID        string `json:"session_id,omitempty"`
}

// Key returns the canonical Redis field/RIB suffix key for this peer.
func (p PeerInfo) Key() string {
	if p.RD != "" {
		return p.IP + "@" + p.RD
	}
	return p.IP
}

func normalizePeerInfo(p *PeerInfo, now int64) {
	if p == nil {
		return
	}
	if p.State == "established" {
		if p.EstablishedAt > 0 {
			diff := now - p.EstablishedAt
			if diff < 1 {
				diff = 1
			}
			p.UptimeSeconds = uint64(diff)
		} else if p.UptimeSeconds == 0 {
			p.UptimeSeconds = 1
		}
	} else {
		p.UptimeSeconds = 0
	}
}

// RouteInfo holds the BGP path attributes for a prefix.
type RouteInfo struct {
	Prefix           string   `json:"prefix"`
	PathID           uint32   `json:"path_id,omitempty"`
	HasPathID        bool     `json:"has_path_id,omitempty"`
	ASPath           []uint32 `json:"as_path"`
	NextHop          string   `json:"next_hop"`
	Origin           string   `json:"origin,omitempty"`
	MED              uint32   `json:"med,omitempty"`
	LocalPref        uint32   `json:"local_pref,omitempty"`
	Communities      []string `json:"communities"`
	LargeCommunities []string `json:"large_communities"`
	PeerIP           string   `json:"peer_ip,omitempty"`
	PeerASN          uint32   `json:"peer_asn,omitempty"`
	Timestamp        int64    `json:"timestamp"`
	Accepted         bool     `json:"accepted"`
	Bestpath         bool     `json:"bestpath"`
	Rejected         bool     `json:"rejected"`
	PrePolicy        bool     `json:"pre_policy,omitempty"`
	PostPolicy       bool     `json:"post_policy,omitempty"`
}

// RouteAttrs carries shared BGP path attributes for a batch of NLRI updates.
type RouteAttrs struct {
	ASPath           []uint32
	Origin           string
	MED              uint32
	LocalPref        uint32
	Communities      []string
	LargeCommunities []string
	Timestamp        int64
}

func asIndexKey(router string, asn uint32) string {
	return redisBMPIndexASPrefix + router + ":" + strconv.FormatUint(uint64(asn), 10)
}

func communityIndexKey(router, comm string) string {
	return redisBMPIndexCommunityPrefix + router + ":" + comm
}

func largeCommunityIndexKey(router, lc string) string {
	return redisBMPIndexLargeCommunityPrefix + router + ":" + lc
}

func formatIndexMember(peerKey, prefix string) string {
	return peerKey + indexMemberSeparator + prefix
}

func splitIndexMember(member string) (peerKey, prefix string, ok bool) {
	if idx := strings.IndexByte(member, '|'); idx >= 0 {
		return member[:idx], member[idx+1:], true
	}
	// Legacy IPv4 fallback ("peerIP:prefix") for pre-upgrade index entries.
	return strings.Cut(member, ":")
}

func tableRIBKey(table RIBTable, router, peerKey string) string {
	switch table {
	case TableAdjRIBOut:
		return redisBMPRibOutPrefix + router + ":" + peerKey
	case TableLocRIB:
		return redisBMPLocRIBPrefix + router
	default:
		return redisBMPRibPrefix + router + ":" + peerKey
	}
}

func isRouteRejected(r RouteInfo, hasPostPolicy bool) bool {
	if r.PrePolicy || r.PostPolicy {
		if hasPostPolicy {
			return r.PrePolicy && !r.PostPolicy
		}
		return r.Rejected
	}
	return r.Rejected
}

func matchRouteQuery(r RouteInfo, queryType string, hasPostPolicy bool) bool {
	switch queryType {
	case "rejected":
		if r.PrePolicy || r.PostPolicy {
			if hasPostPolicy {
				return r.PrePolicy && !r.PostPolicy
			}
			return r.Rejected
		}
		return r.Rejected
	case "accepted":
		if r.PrePolicy || r.PostPolicy {
			if hasPostPolicy {
				return r.PostPolicy
			}
			return r.Accepted
		}
		return r.Accepted
	case "bestpath":
		return r.Bestpath
	case "advertised":
		return true
	default:
		return true
	}
}

func matchQueryType(r RouteInfo, queryType string) bool {
	return matchRouteQuery(r, queryType, false)
}

func marshalRouteEntries(entries []RouteInfo) ([]byte, error) {
	if len(entries) == 1 {
		return json.Marshal(entries[0])
	}
	return json.Marshal(entries)
}

func unmarshalRouteEntries(raw string) ([]RouteInfo, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("empty route entry")
	}
	if trimmed[0] == '[' {
		var list []RouteInfo
		if err := json.Unmarshal([]byte(trimmed), &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var single RouteInfo
	if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
		return nil, err
	}
	return []RouteInfo{single}, nil
}

// UpsertBMPRouterSession writes or refreshes the router's active BMP session record in Redis with ttl.
func UpsertBMPRouterSession(ctx context.Context, rdb *redis.Client, router string, info RouterSessionInfo, ttl time.Duration) error {
	if rdb == nil {
		return nil
	}
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	pipe := rdb.Pipeline()
	pipe.Set(ctx, redisBMPSessionPrefix+router, raw, ttl)
	if ttl > 0 {
		pipe.Expire(ctx, redisBMPPeersPrefix+router, ttl)
	}
	_, err = pipe.Exec(ctx)
	return err
}

// GetBMPRouterSession fetches the router's active BMP session metadata from Redis.
func GetBMPRouterSession(ctx context.Context, rdb *redis.Client, router string) (*RouterSessionInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	raw, err := rdb.Get(ctx, redisBMPSessionPrefix+router).Result()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var info RouterSessionInfo
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// RefreshBMPSessionHeartbeat updates last_seen and extends TTL on the session and peers hash if sessionID owns the session.
func RefreshBMPSessionHeartbeat(ctx context.Context, rdb *redis.Client, router, sessionID string, info RouterSessionInfo, ttl time.Duration) error {
	if rdb == nil || ttl <= 0 {
		return nil
	}
	cur, err := GetBMPRouterSession(ctx, rdb, router)
	if err != nil {
		return err
	}
	if cur != nil && cur.SessionID != "" && cur.SessionID != sessionID {
		return nil
	}
	info.SessionID = sessionID
	info.LastSeen = time.Now().Unix()
	if cur != nil && cur.ConnectedAt > 0 {
		info.ConnectedAt = cur.ConnectedAt
	}
	raw, err := json.Marshal(info)
	if err != nil {
		return err
	}
	pipe := rdb.Pipeline()
	pipe.Set(ctx, redisBMPSessionPrefix+router, raw, ttl)
	pipe.Expire(ctx, redisBMPPeersPrefix+router, ttl)
	_, err = pipe.Exec(ctx)
	return err
}

// ExpireBMPSessionIfOwner sets a short expiration (or deletes immediately when deleteNow is true)
// on the router's BMP session and peer keys only if sessionID still owns the session.
func ExpireBMPSessionIfOwner(ctx context.Context, rdb *redis.Client, router, sessionID string, ttl time.Duration, deleteNow bool) error {
	if rdb == nil {
		return nil
	}
	cur, err := GetBMPRouterSession(ctx, rdb, router)
	if err != nil {
		return err
	}
	if cur != nil && cur.SessionID != "" && cur.SessionID != sessionID {
		return nil
	}

	peersKey := redisBMPPeersPrefix + router
	sessionKey := redisBMPSessionPrefix + router
	locRIBKey := redisBMPLocRIBPrefix + router

	if deleteNow {
		peers, _ := getBMPPeers(ctx, rdb, router)
		for _, p := range peers {
			cleanPeerAllTables(ctx, rdb, router, p.Key())
		}
		pipe := rdb.Pipeline()
		pipe.Del(ctx, sessionKey, peersKey, locRIBKey)
		_, err = pipe.Exec(ctx)
		return err
	}

	if ttl <= 0 {
		return nil
	}
	pipe := rdb.Pipeline()
	pipe.Expire(ctx, sessionKey, ttl)
	pipe.Expire(ctx, peersKey, ttl)
	pipe.Expire(ctx, locRIBKey, ttl)
	_, err = pipe.Exec(ctx)
	return err
}

// ReconcileStalePeers removes any peers on router whose SessionID differs from activeSessionID
// and cleans up their RIB-In, RIB-Out, and secondary indexes.
func ReconcileStalePeers(ctx context.Context, rdb *redis.Client, router, activeSessionID string) error {
	if rdb == nil || activeSessionID == "" {
		return nil
	}
	peers, err := getBMPPeers(ctx, rdb, router)
	if err != nil {
		return err
	}
	peersKey := redisBMPPeersPrefix + router
	removed := 0
	for _, p := range peers {
		if p.SessionID == activeSessionID {
			continue
		}
		pk := p.Key()
		cleanPeerAllTables(ctx, rdb, router, pk)
		_ = rdb.HDel(ctx, peersKey, pk).Err()
		removed++
	}
	metrics.RecordBMPStalePeersRemoved(router, removed)
	return nil
}

// UpdateBMPPeerStatus writes/updates a peer's connectivity status in Redis.
func UpdateBMPPeerStatus(ctx context.Context, rdb *redis.Client, router string, ip string, asn uint32, state string, bgpID string) error {
	info := PeerInfo{
		IP:    ip,
		ASN:   asn,
		State: state,
		BGPID: bgpID,
	}
	return UpdateBMPPeerLifecycle(ctx, rdb, router, info.Key(), info)
}

// UpdateBMPPeerLifecycle applies a PeerUp or PeerDown state transition, flushing stale RIBs and indexes.
func UpdateBMPPeerLifecycle(ctx context.Context, rdb *redis.Client, router, peerKey string, update PeerInfo) error {
	if rdb == nil {
		return nil
	}
	key := redisBMPPeersPrefix + router
	now := time.Now().Unix()

	var peer PeerInfo
	val, err := rdb.HGet(ctx, key, peerKey).Result()
	if err == nil {
		_ = json.Unmarshal([]byte(val), &peer)
	}

	peer.IP = update.IP
	peer.ASN = update.ASN
	peer.State = update.State
	peer.StateDetail = update.StateDetail
	if update.Description != "" {
		peer.Description = update.Description
	}
	if update.AddressFamily != "" {
		peer.AddressFamily = update.AddressFamily
	}
	if update.BGPID != "" {
		peer.BGPID = update.BGPID
	}
	if update.LocalIP != "" {
		peer.LocalIP = update.LocalIP
	}
	peer.PeerType = update.PeerType
	peer.RD = update.RD
	if update.SessionID != "" {
		peer.SessionID = update.SessionID
	}
	peer.Timestamp = now

	cleanPeerAllTables(ctx, rdb, router, peerKey)

	if update.State == "established" {
		peer.EstablishedAt = now
		peer.UptimeSeconds = 1
		peer.PrefixesReceived = 0
		peer.PrefixesAccepted = 0
		peer.PrefixesSent = 0
		peer.HasPrePolicy = false
		peer.HasPostPolicy = false
		peer.HasAdjRIBOut = false
	} else {
		peer.EstablishedAt = 0
		peer.UptimeSeconds = 0
		peer.PrefixesReceived = 0
		peer.PrefixesAccepted = 0
		peer.PrefixesSent = 0
		peer.HasPrePolicy = false
		peer.HasPostPolicy = false
		peer.HasAdjRIBOut = false
	}

	raw, err := json.Marshal(peer)
	if err != nil {
		return err
	}
	return rdb.HSet(ctx, key, peerKey, raw).Err()
}

// UpdateBMPPeerStats reconciles peer route counters from a BMP Stats Report.
func UpdateBMPPeerStats(ctx context.Context, rdb *redis.Client, router, peerKey string, report *StatsReport) error {
	if rdb == nil || report == nil {
		return nil
	}
	if !report.HasAdjRIBIn && !report.HasRejected && !report.HasAdjRIBOutPost && !report.HasAdjRIBOutPre {
		return nil
	}
	peersKey := redisBMPPeersPrefix + router
	val, err := rdb.HGet(ctx, peersKey, peerKey).Result()
	if err != nil {
		return nil
	}
	var peer PeerInfo
	if err := json.Unmarshal([]byte(val), &peer); err != nil {
		return err
	}
	if report.HasAdjRIBIn {
		peer.PrefixesReceived = report.AdjRIBInRoutes
		if report.HasRejected && report.AdjRIBInRoutes >= report.RejectedPrefixes {
			peer.PrefixesAccepted = report.AdjRIBInRoutes - report.RejectedPrefixes
		}
	}
	if report.HasAdjRIBOutPost {
		peer.PrefixesSent = report.AdjRIBOutPostRoutes
	} else if report.HasAdjRIBOutPre {
		peer.PrefixesSent = report.AdjRIBOutPreRoutes
	}
	peer.Timestamp = time.Now().Unix()
	raw, err := json.Marshal(peer)
	if err != nil {
		return err
	}
	return rdb.HSet(ctx, peersKey, peerKey, raw).Err()
}

// UpdateBMPRib processes a single BGP Update in Redis (backward-compatible helper).
func UpdateBMPRib(ctx context.Context, rdb *redis.Client, router string, peerIP string, update *BGPUpdate) error {
	if rdb == nil || update == nil {
		return nil
	}
	announced := update.Announced
	if len(announced) == 0 && len(update.AnnouncedPrefixes) > 0 {
		announced = make([]NLRI, len(update.AnnouncedPrefixes))
		for i, p := range update.AnnouncedPrefixes {
			announced[i] = NLRI{Prefix: p, NextHop: update.NextHop}
		}
	}
	withdrawn := update.Withdrawn
	if len(withdrawn) == 0 && len(update.WithdrawnPrefixes) > 0 {
		withdrawn = make([]NLRI, len(update.WithdrawnPrefixes))
		for i, p := range update.WithdrawnPrefixes {
			withdrawn[i] = NLRI{Prefix: p}
		}
	}
	now := time.Now().Unix()
	meta := RouteAttrs{
		ASPath:           update.ASPath,
		Origin:           update.Origin,
		MED:              update.MED,
		LocalPref:        update.LocalPref,
		Communities:      update.Communities,
		LargeCommunities: update.LargeCommunities,
		Timestamp:        now,
	}
	res, err := UpdateBMPRibBatch(ctx, rdb, router, TableAdjRIBIn, peerIP, peerIP, 0, false, false, announced, withdrawn, meta)
	if err != nil {
		return err
	}
	return applyPeerCounterDelta(ctx, rdb, router, peerIP, TableAdjRIBIn, false, res)
}

// RIBBatchMutation describes one announcement or withdrawal inside a coalesced RIB batch.
type RIBBatchMutation struct {
	Withdraw   bool
	NLRI       NLRI
	Attrs      RouteAttrs
	PostPolicy bool
}

// RIBBatchResult summarizes the counter changes produced by one RIB batch write.
type RIBBatchResult struct {
	ReceivedDelta int64
	AcceptedDelta int64
	SawPrePolicy  bool
	SawPostPolicy bool
}

func applyCounterDelta(cur uint64, delta int64) uint64 {
	if delta >= 0 {
		return cur + uint64(delta)
	}
	dec := uint64(-delta)
	if dec >= cur {
		return 0
	}
	return cur - dec
}

func applyPeerCounterDelta(ctx context.Context, rdb *redis.Client, router, peerKey string, table RIBTable, hasPostPolicy bool, res RIBBatchResult) error {
	if rdb == nil || table == TableLocRIB {
		return nil
	}
	peersKey := redisBMPPeersPrefix + router
	val, err := rdb.HGet(ctx, peersKey, peerKey).Result()
	if err != nil {
		if err == redis.Nil {
			return nil
		}
		return err
	}
	var peer PeerInfo
	if err := json.Unmarshal([]byte(val), &peer); err != nil {
		return err
	}

	switch table {
	case TableAdjRIBIn:
		prevPost := peer.HasPostPolicy
		if res.SawPrePolicy {
			peer.HasPrePolicy = true
		}
		if res.SawPostPolicy {
			peer.HasPostPolicy = true
		}
		if hasPostPolicy {
			peer.HasPostPolicy = true
		}
		peer.PrefixesReceived = applyCounterDelta(peer.PrefixesReceived, res.ReceivedDelta)
		if peer.HasPostPolicy {
			if !prevPost {
				// First post-policy update transitions PrefixesAccepted to track post-policy routes only.
				peer.PrefixesAccepted = 0
			}
			peer.PrefixesAccepted = applyCounterDelta(peer.PrefixesAccepted, res.AcceptedDelta)
		} else {
			peer.PrefixesAccepted = peer.PrefixesReceived
		}
	case TableAdjRIBOut:
		peer.HasAdjRIBOut = true
		peer.PrefixesSent = applyCounterDelta(peer.PrefixesSent, res.ReceivedDelta)
	}
	peer.Timestamp = time.Now().Unix()

	raw, err := json.Marshal(peer)
	if err != nil {
		return err
	}
	return rdb.HSet(ctx, peersKey, peerKey, raw).Err()
}

// UpdateBMPRibBatch applies a batch of announcements/withdrawals for a single (router, table, peerKey)
// using one batched HMGet read and one pipelined write.
func UpdateBMPRibBatch(
	ctx context.Context,
	rdb *redis.Client,
	router string,
	table RIBTable,
	peerKey string,
	peerIP string,
	peerASN uint32,
	isPostPolicy bool,
	hasPostPolicy bool,
	announced []NLRI,
	withdrawn []NLRI,
	meta RouteAttrs,
) (RIBBatchResult, error) {
	mutations := make([]RIBBatchMutation, 0, len(withdrawn)+len(announced))
	for _, n := range withdrawn {
		mutations = append(mutations, RIBBatchMutation{
			Withdraw:   true,
			NLRI:       n,
			Attrs:      meta,
			PostPolicy: isPostPolicy,
		})
	}
	for _, n := range announced {
		mutations = append(mutations, RIBBatchMutation{
			Withdraw:   false,
			NLRI:       n,
			Attrs:      meta,
			PostPolicy: isPostPolicy,
		})
	}
	return ApplyRIBMutations(ctx, rdb, router, table, peerKey, peerIP, peerASN, hasPostPolicy, mutations)
}

// ApplyRIBMutations coalesces an ordered list of mutations for one (router, table, peerKey)
// into a single HMGet phase and a single Redis pipeline write phase.
func ApplyRIBMutations(
	ctx context.Context,
	rdb *redis.Client,
	router string,
	table RIBTable,
	peerKey string,
	peerIP string,
	peerASN uint32,
	hasPostPolicy bool,
	mutations []RIBBatchMutation,
) (RIBBatchResult, error) {
	var res RIBBatchResult
	if rdb == nil || len(mutations) == 0 {
		return res, nil
	}

	ribKey := tableRIBKey(table, router, peerKey)
	touchedOrder := make([]string, 0, len(mutations))
	seenPrefix := make(map[string]bool, len(mutations))
	for _, m := range mutations {
		if m.NLRI.Prefix == "" {
			continue
		}
		if !seenPrefix[m.NLRI.Prefix] {
			seenPrefix[m.NLRI.Prefix] = true
			touchedOrder = append(touchedOrder, m.NLRI.Prefix)
		}
		if m.PostPolicy {
			res.SawPostPolicy = true
		} else {
			res.SawPrePolicy = true
		}
	}
	if len(touchedOrder) == 0 {
		return res, nil
	}

	// Single batched HMGet read across all touched prefixes.
	oldEntriesByPrefix := make(map[string][]RouteInfo, len(touchedOrder))
	for start := 0; start < len(touchedOrder); start += hmgetBatchSize {
		end := start + hmgetBatchSize
		if end > len(touchedOrder) {
			end = len(touchedOrder)
		}
		vals, err := rdb.HMGet(ctx, ribKey, touchedOrder[start:end]...).Result()
		if err != nil {
			return res, err
		}
		for i, val := range vals {
			valStr, ok := val.(string)
			if !ok || valStr == "" {
				continue
			}
			entries, uerr := unmarshalRouteEntries(valStr)
			if uerr == nil && len(entries) > 0 {
				oldEntriesByPrefix[touchedOrder[start+i]] = entries
			}
		}
	}

	curEntriesByPrefix := make(map[string][]RouteInfo, len(touchedOrder))
	for pfx, entries := range oldEntriesByPrefix {
		cp := make([]RouteInfo, len(entries))
		copy(cp, entries)
		curEntriesByPrefix[pfx] = cp
	}

	effHasPostPolicy := hasPostPolicy || res.SawPostPolicy

	for _, m := range mutations {
		pfx := m.NLRI.Prefix
		if pfx == "" {
			continue
		}
		entries := curEntriesByPrefix[pfx]
		idx := findEntryIndex(entries, m.NLRI)

		if m.Withdraw {
			if idx < 0 {
				continue
			}
			existing := entries[idx]
			if table == TableAdjRIBIn && m.PostPolicy && existing.PrePolicy && effHasPostPolicy {
				// Withdrawn from post-policy RIB-In while still in pre-policy RIB-In => rejected.
				existing.PostPolicy = false
				existing.Accepted = false
				existing.Rejected = true
				existing.Bestpath = false
				if m.Attrs.Timestamp > 0 {
					existing.Timestamp = m.Attrs.Timestamp
				}
				entries[idx] = existing
				curEntriesByPrefix[pfx] = entries
			} else {
				entries = append(entries[:idx], entries[idx+1:]...)
				curEntriesByPrefix[pfx] = entries
			}
			continue
		}

		// Announcement.
		ts := m.Attrs.Timestamp
		if ts == 0 {
			ts = time.Now().Unix()
		}
		nh := m.NLRI.NextHop
		var prev RouteInfo
		hadPrev := idx >= 0
		if hadPrev {
			prev = entries[idx]
		}

		ri := RouteInfo{
			Prefix:           pfx,
			PathID:           m.NLRI.PathID,
			HasPathID:        m.NLRI.HasPathID,
			ASPath:           m.Attrs.ASPath,
			NextHop:          nh,
			Origin:           m.Attrs.Origin,
			MED:              m.Attrs.MED,
			LocalPref:        m.Attrs.LocalPref,
			Communities:      m.Attrs.Communities,
			LargeCommunities: m.Attrs.LargeCommunities,
			PeerIP:           peerIP,
			PeerASN:          peerASN,
			Timestamp:        ts,
		}

		switch table {
		case TableAdjRIBOut:
			ri.Accepted = true
		case TableLocRIB:
			ri.Accepted = true
			ri.Bestpath = true
		default:
			if m.PostPolicy {
				ri.PrePolicy = hadPrev && prev.PrePolicy
				ri.PostPolicy = true
				ri.Accepted = true
				ri.Rejected = false
			} else {
				ri.PrePolicy = true
				if effHasPostPolicy {
					if hadPrev && prev.PostPolicy {
						// Keep post-policy acceptance and post-policy attributes when L=0 refreshes later.
						ri = prev
						ri.PrePolicy = true
						ri.Timestamp = ts
					} else {
						ri.PostPolicy = false
						ri.Accepted = false
						ri.Rejected = true
					}
				} else {
					ri.Accepted = true
					ri.Rejected = false
				}
			}
		}

		if hadPrev {
			entries[idx] = ri
		} else {
			entries = append(entries, ri)
		}
		curEntriesByPrefix[pfx] = entries
	}

	pipe := rdb.Pipeline()
	delFields := make([]string, 0, len(touchedOrder))

	for _, pfx := range touchedOrder {
		oldEntries := oldEntriesByPrefix[pfx]
		newEntries := curEntriesByPrefix[pfx]

		res.ReceivedDelta += int64(len(newEntries)) - int64(len(oldEntries))
		res.AcceptedDelta += countAcceptedEntries(newEntries, effHasPostPolicy) - countAcceptedEntries(oldEntries, effHasPostPolicy)

		if len(newEntries) == 0 {
			delFields = append(delFields, pfx)
		} else {
			raw, err := marshalRouteEntries(newEntries)
			if err != nil {
				return res, err
			}
			pipe.HSet(ctx, ribKey, pfx, raw)
		}

		if table == TableAdjRIBIn {
			emitRouteIndexDiff(ctx, pipe, router, peerKey, pfx, oldEntries, newEntries, effHasPostPolicy)
		}
	}

	if len(delFields) > 0 {
		pipe.HDel(ctx, ribKey, delFields...)
	}

	if _, err := pipe.Exec(ctx); err != nil {
		return res, err
	}
	return res, nil
}

func findEntryIndex(entries []RouteInfo, nlri NLRI) int {
	if nlri.HasPathID {
		for i, e := range entries {
			if e.HasPathID && e.PathID == nlri.PathID {
				return i
			}
		}
		return -1
	}
	for i, e := range entries {
		if !e.HasPathID {
			return i
		}
	}
	if len(entries) > 0 {
		return 0
	}
	return -1
}

func countAcceptedEntries(entries []RouteInfo, hasPostPolicy bool) int64 {
	var n int64
	for _, e := range entries {
		if !isRouteRejected(e, hasPostPolicy) {
			n++
		}
	}
	return n
}

type routeIndexTerms struct {
	asns   map[uint32]struct{}
	comms  map[string]struct{}
	lcomms map[string]struct{}
}

func collectAcceptedIndexTerms(entries []RouteInfo, hasPostPolicy bool) routeIndexTerms {
	terms := routeIndexTerms{
		asns:   make(map[uint32]struct{}),
		comms:  make(map[string]struct{}),
		lcomms: make(map[string]struct{}),
	}
	for _, r := range entries {
		if isRouteRejected(r, hasPostPolicy) {
			continue
		}
		for _, asn := range r.ASPath {
			terms.asns[asn] = struct{}{}
		}
		for _, c := range r.Communities {
			terms.comms[c] = struct{}{}
		}
		for _, lc := range r.LargeCommunities {
			terms.lcomms[lc] = struct{}{}
		}
	}
	return terms
}

func emitRouteIndexDiff(ctx context.Context, pipe redis.Pipeliner, router, peerKey, prefix string, oldEntries, newEntries []RouteInfo, hasPostPolicy bool) {
	oldTerms := collectAcceptedIndexTerms(oldEntries, hasPostPolicy)
	newTerms := collectAcceptedIndexTerms(newEntries, hasPostPolicy)
	member := formatIndexMember(peerKey, prefix)

	for asn := range oldTerms.asns {
		if _, keep := newTerms.asns[asn]; !keep {
			pipe.SRem(ctx, asIndexKey(router, asn), member)
		}
	}
	for asn := range newTerms.asns {
		if _, existed := oldTerms.asns[asn]; !existed {
			pipe.SAdd(ctx, asIndexKey(router, asn), member)
		}
	}

	for comm := range oldTerms.comms {
		if _, keep := newTerms.comms[comm]; !keep {
			pipe.SRem(ctx, communityIndexKey(router, comm), member)
		}
	}
	for comm := range newTerms.comms {
		if _, existed := oldTerms.comms[comm]; !existed {
			pipe.SAdd(ctx, communityIndexKey(router, comm), member)
		}
	}

	for lc := range oldTerms.lcomms {
		if _, keep := newTerms.lcomms[lc]; !keep {
			pipe.SRem(ctx, largeCommunityIndexKey(router, lc), member)
		}
	}
	for lc := range newTerms.lcomms {
		if _, existed := oldTerms.lcomms[lc]; !existed {
			pipe.SAdd(ctx, largeCommunityIndexKey(router, lc), member)
		}
	}
}

// ResolveBMPPeerKey resolves a peer IP or peer name/description/BGP-ID to its canonical Redis peer key
// (including any Route Distinguisher suffix such as "<peer_ip>@<rd>" for non-default VRFs).
func ResolveBMPPeerKey(ctx context.Context, rdb *redis.Client, router, peerIP, peerName string) string {
	if rdb == nil {
		return peerIP
	}
	if peerIP != "" {
		if n, err := rdb.HExists(ctx, redisBMPPeersPrefix+router, peerIP).Result(); err == nil && n {
			return peerIP
		}
		if peers, err := getBMPPeers(ctx, rdb, router); err == nil {
			for _, p := range peers {
				if p.IP == peerIP {
					return p.Key()
				}
			}
		}
		return peerIP
	}
	if peerName != "" {
		if peers, err := getBMPPeers(ctx, rdb, router); err == nil {
			for _, p := range peers {
				if p.IP == peerName || p.BGPID == peerName || p.Description == peerName {
					return p.Key()
				}
			}
		}
	}
	return ""
}

func getBMPPeers(ctx context.Context, rdb *redis.Client, router string) ([]PeerInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	key := redisBMPPeersPrefix + router
	res, err := rdb.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	peers := make([]PeerInfo, 0, len(res))
	for _, val := range res {
		var peer PeerInfo
		if err := json.Unmarshal([]byte(val), &peer); err == nil {
			normalizePeerInfo(&peer, now)
			peers = append(peers, peer)
		}
	}
	return peers, nil
}

// GetBMPPeers retrieves all BGP peers for a given router from Redis.
func GetBMPPeers(ctx context.Context, rdb *redis.Client, router string) ([]PeerInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	start := time.Now()
	peers, err := getBMPPeers(ctx, rdb, router)
	res := "ok"
	if err != nil {
		res = "error"
	}
	metrics.RecordBMPQuery("peers", "direct", res, time.Since(start))
	return peers, err
}

func getPeerHasPostPolicy(ctx context.Context, rdb *redis.Client, router, peerKey string) bool {
	if rdb == nil {
		return false
	}
	val, err := rdb.HGet(ctx, redisBMPPeersPrefix+router, peerKey).Result()
	if err != nil {
		return false
	}
	var peer PeerInfo
	if err := json.Unmarshal([]byte(val), &peer); err != nil {
		return false
	}
	return peer.HasPostPolicy
}

func peerRIBKeyForQuery(router, peerKey, queryType string) string {
	if queryType == "advertised" {
		return redisBMPRibOutPrefix + router + ":" + peerKey
	}
	return redisBMPRibPrefix + router + ":" + peerKey
}

// GetBMPPeerRoutes retrieves RIB routes for a specific peer.
func GetBMPPeerRoutes(ctx context.Context, rdb *redis.Client, router string, peerIP string, queryType string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	start := time.Now()
	ribKey := peerRIBKeyForQuery(router, peerIP, queryType)
	hasPost := false
	if queryType == "accepted" || queryType == "rejected" {
		hasPost = getPeerHasPostPolicy(ctx, rdb, router, peerIP)
	}
	res, err := rdb.HGetAll(ctx, ribKey).Result()
	if err != nil {
		metrics.RecordBMPQuery("peer_routes", "direct", "error", time.Since(start))
		return nil, err
	}
	routes := make([]RouteInfo, 0, len(res))
	for _, val := range res {
		entries, uerr := unmarshalRouteEntries(val)
		if uerr != nil {
			continue
		}
		for _, r := range entries {
			if matchRouteQuery(r, queryType, hasPost) {
				routes = append(routes, r)
			}
		}
	}
	metrics.RecordBMPQuery("peer_routes", "direct", "ok", time.Since(start))
	return routes, nil
}

// GetBMPPeerRoutesPaginated retrieves a cursor-paginated chunk of routes for a peer, matching queryType.
func GetBMPPeerRoutesPaginated(ctx context.Context, rdb *redis.Client, router string, peerIP string, queryType string, cursor uint64, limit int64) ([]RouteInfo, uint64, error) {
	if rdb == nil {
		return nil, 0, nil
	}
	start := time.Now()
	ribKey := peerRIBKeyForQuery(router, peerIP, queryType)
	hasPost := false
	if queryType == "accepted" || queryType == "rejected" {
		hasPost = getPeerHasPostPolicy(ctx, rdb, router, peerIP)
	}

	if limit <= 0 {
		limit = 2000
	}
	if limit > 50000 {
		limit = 50000
	}

	var routes []RouteInfo
	for round := 0; round < maxEmptyHScanRounds; round++ {
		rem := limit - int64(len(routes))
		if rem <= 0 {
			break
		}
		keys, nextCursor, err := rdb.HScan(ctx, ribKey, cursor, "*", rem).Result()
		if err != nil {
			metrics.RecordBMPQuery("peer_routes", "scan", "error", time.Since(start))
			return nil, 0, err
		}
		if routes == nil {
			routes = make([]RouteInfo, 0, len(keys)/2)
		}
		for i := 0; i+1 < len(keys); i += 2 {
			entries, uerr := unmarshalRouteEntries(keys[i+1])
			if uerr != nil {
				continue
			}
			for _, r := range entries {
				if matchRouteQuery(r, queryType, hasPost) {
					routes = append(routes, r)
				}
			}
		}
		cursor = nextCursor
		if len(routes) > 0 || cursor == 0 {
			break
		}
	}

	metrics.RecordBMPQuery("peer_routes", "scan", "ok", time.Since(start))
	return routes, cursor, nil
}

// FindBMPRoutesByPrefix searches all peer RIBs (and Loc-RIB) on a router using longest prefix match.
func FindBMPRoutesByPrefix(ctx context.Context, rdb *redis.Client, router string, targetPrefix string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	start := time.Now()
	candidates := generateIPPrefixes(targetPrefix)
	if len(candidates) == 0 {
		metrics.RecordBMPQuery("prefix", "direct", "ok", time.Since(start))
		return nil, nil
	}

	peers, err := getBMPPeers(ctx, rdb, router)
	if err != nil {
		metrics.RecordBMPQuery("prefix", "direct", "error", time.Since(start))
		return nil, err
	}

	type peerResult struct {
		peer PeerInfo
		vals []any
	}
	peerResults := make([]peerResult, 0, len(peers))

	if len(peers) == 1 {
		p := peers[0]
		vals, merr := rdb.HMGet(ctx, redisBMPRibPrefix+router+":"+p.Key(), candidates...).Result()
		if merr == nil {
			peerResults = append(peerResults, peerResult{peer: p, vals: vals})
		}
	} else if len(peers) > 1 {
		for start := 0; start < len(peers); start += bmpPeerPipeBatch {
			end := start + bmpPeerPipeBatch
			if end > len(peers) {
				end = len(peers)
			}
			pipe := rdb.Pipeline()
			cmds := make([]*redis.SliceCmd, 0, end-start)
			for _, p := range peers[start:end] {
				cmds = append(cmds, pipe.HMGet(ctx, redisBMPRibPrefix+router+":"+p.Key(), candidates...))
			}
			_, _ = pipe.Exec(ctx)
			for i, cmd := range cmds {
				vals, cerr := cmd.Result()
				if cerr == nil {
					peerResults = append(peerResults, peerResult{peer: peers[start+i], vals: vals})
				}
			}
		}
	}

	// Query Loc-RIB bestpaths if present.
	var locVals []any
	if lvals, lerr := rdb.HMGet(ctx, redisBMPLocRIBPrefix+router, candidates...).Result(); lerr == nil {
		locVals = lvals
	}

	// Find the global longest matching prefix across all peers and Loc-RIB.
	winningIdx := -1
	for idx := range candidates {
		foundAtIdx := false
		for _, pr := range peerResults {
			if idx < len(pr.vals) {
				if valStr, ok := pr.vals[idx].(string); ok && valStr != "" {
					if entries, uerr := unmarshalRouteEntries(valStr); uerr == nil {
						for _, r := range entries {
							if !isRouteRejected(r, pr.peer.HasPostPolicy) {
								foundAtIdx = true
								break
							}
						}
					}
				}
			}
			if foundAtIdx {
				break
			}
		}
		if !foundAtIdx && idx < len(locVals) {
			if valStr, ok := locVals[idx].(string); ok && valStr != "" {
				if entries, uerr := unmarshalRouteEntries(valStr); uerr == nil && len(entries) > 0 {
					foundAtIdx = true
				}
			}
		}
		if foundAtIdx {
			winningIdx = idx
			break
		}
	}

	if winningIdx < 0 {
		metrics.RecordBMPQuery("prefix", "direct", "ok", time.Since(start))
		return nil, nil
	}

	var locBest []RouteInfo
	if winningIdx < len(locVals) {
		if valStr, ok := locVals[winningIdx].(string); ok && valStr != "" {
			if entries, uerr := unmarshalRouteEntries(valStr); uerr == nil {
				locBest = entries
			}
		}
	}

	var routes []RouteInfo
	for _, pr := range peerResults {
		if winningIdx >= len(pr.vals) {
			continue
		}
		valStr, ok := pr.vals[winningIdx].(string)
		if !ok || valStr == "" {
			continue
		}
		entries, uerr := unmarshalRouteEntries(valStr)
		if uerr != nil {
			continue
		}
		for _, r := range entries {
			if isRouteRejected(r, pr.peer.HasPostPolicy) {
				continue
			}
			if r.PeerIP == "" {
				r.PeerIP = pr.peer.IP
			}
			if r.PeerASN == 0 {
				r.PeerASN = pr.peer.ASN
			}
			if len(locBest) > 0 && matchesLocBest(r, locBest) {
				r.Bestpath = true
			}
			routes = append(routes, r)
		}
	}

	if len(routes) == 0 && len(locBest) > 0 {
		routes = append(routes, locBest...)
	}
	metrics.RecordBMPQuery("prefix", "direct", "ok", time.Since(start))
	return routes, nil
}

func matchesLocBest(r RouteInfo, locBest []RouteInfo) bool {
	for _, b := range locBest {
		if b.NextHop != "" && r.NextHop != "" && b.NextHop != r.NextHop {
			continue
		}
		if len(b.ASPath) > 0 && len(r.ASPath) > 0 {
			if !uint32SlicesEqual(b.ASPath, r.ASPath) {
				continue
			}
		}
		return true
	}
	return false
}

func uint32SlicesEqual(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// generateIPPrefixes generates the possible enclosing CIDR candidates for a given IP address or prefix,
// ordered from longest (most specific) to shortest (/0). Address family is preserved strictly via netip
// so IPv4-mapped IPv6 inputs stay IPv6 and never cross-encode to IPv4 candidates.
func generateIPPrefixes(target string) []string {
	var addr netip.Addr
	var startBits int

	if strings.Contains(target, "/") {
		pfx, err := netip.ParsePrefix(target)
		if err != nil || pfx.Addr().Zone() != "" {
			return nil
		}
		addr = pfx.Addr()
		startBits = pfx.Bits()
		if startBits < 0 || startBits > addr.BitLen() {
			return nil
		}
	} else {
		parsed, err := netip.ParseAddr(target)
		if err != nil || parsed.Zone() != "" {
			return nil
		}
		addr = parsed
		startBits = addr.BitLen()
	}

	prefixes := make([]string, 0, startBits+1)
	for maskLen := startBits; maskLen >= 0; maskLen-- {
		prefixes = append(prefixes, netip.PrefixFrom(addr, maskLen).Masked().String())
	}
	return prefixes
}

// IsBMPActive reports whether a router has active BMP peer or Loc-RIB telemetry in Redis.
func IsBMPActive(ctx context.Context, rdb *redis.Client, router string) bool {
	if rdb == nil {
		return false
	}
	if count, err := rdb.HLen(ctx, redisBMPPeersPrefix+router).Result(); err == nil && count > 0 {
		return true
	}
	if count, err := rdb.HLen(ctx, redisBMPLocRIBPrefix+router).Result(); err == nil && count > 0 {
		return true
	}
	return false
}

// ipContains reports whether cidr prefix contains target ip/prefix using strict address-family matching.
func ipContains(cidr string, target string) bool {
	pfx, err := netip.ParsePrefix(cidr)
	if err != nil {
		return false
	}
	if addr, err := netip.ParseAddr(target); err == nil {
		return pfx.Contains(addr)
	}
	if targetPfx, err := netip.ParsePrefix(target); err == nil {
		return pfx.Bits() <= targetPfx.Bits() && pfx.Contains(targetPfx.Masked().Addr())
	}
	return false
}

func cleanPeerAllTables(ctx context.Context, rdb *redis.Client, router, peerKey string) {
	cleanPeerIndexes(ctx, rdb, router, peerKey)
	pipe := rdb.Pipeline()
	pipe.Del(ctx, redisBMPRibPrefix+router+":"+peerKey)
	pipe.Del(ctx, redisBMPRibOutPrefix+router+":"+peerKey)
	_, _ = pipe.Exec(ctx)
}

// cleanPeerIndexes removes all index entries associated with a BGP peer.
func cleanPeerIndexes(ctx context.Context, rdb *redis.Client, router string, ip string) {
	ribKey := redisBMPRibPrefix + router + ":" + ip
	cursor := uint64(0)
	for {
		keys, nextCursor, err := rdb.HScan(ctx, ribKey, cursor, "*", 1000).Result()
		if err != nil {
			break
		}
		pipe := rdb.Pipeline()
		for i := 0; i+1 < len(keys); i += 2 {
			entries, uerr := unmarshalRouteEntries(keys[i+1])
			if uerr != nil {
				continue
			}
			for _, r := range entries {
				deleteRouteIndex(ctx, pipe, router, ip, r.Prefix, r)
			}
		}
		_, _ = pipe.Exec(ctx)
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}
}

// deleteRouteIndex removes index entries for a single prefix from Redis Sets.
func deleteRouteIndex(ctx context.Context, pipe redis.Pipeliner, router string, peerIP string, prefix string, ri RouteInfo) {
	member := formatIndexMember(peerIP, prefix)
	for _, asn := range ri.ASPath {
		pipe.SRem(ctx, asIndexKey(router, asn), member)
	}
	for _, comm := range ri.Communities {
		pipe.SRem(ctx, communityIndexKey(router, comm), member)
	}
	for _, lc := range ri.LargeCommunities {
		pipe.SRem(ctx, largeCommunityIndexKey(router, lc), member)
	}
}

// FindBMPRoutesByCommunity returns all routes tagged with the supplied community across all peers on a router.
func FindBMPRoutesByCommunity(ctx context.Context, rdb *redis.Client, router string, community string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	var routes []RouteInfo
	if err := StreamBMPRoutesByCommunity(ctx, rdb, router, community, func(batch []RouteInfo) error {
		routes = append(routes, batch...)
		return nil
	}); err != nil {
		return nil, err
	}
	return routes, nil
}

// FindBMPRoutesByLargeCommunity returns all routes tagged with the supplied large community across all peers on a router.
func FindBMPRoutesByLargeCommunity(ctx context.Context, rdb *redis.Client, router string, largeCommunity string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	var routes []RouteInfo
	if err := StreamBMPRoutesByLargeCommunity(ctx, rdb, router, largeCommunity, func(batch []RouteInfo) error {
		routes = append(routes, batch...)
		return nil
	}); err != nil {
		return nil, err
	}
	return routes, nil
}

// FindBMPRoutesByASPath returns all routes matching the ASPath regex across all peers on a router.
func FindBMPRoutesByASPath(ctx context.Context, rdb *redis.Client, router string, pattern string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	var routes []RouteInfo
	if err := StreamBMPRoutesByASPath(ctx, rdb, router, pattern, func(batch []RouteInfo) error {
		routes = append(routes, batch...)
		return nil
	}); err != nil {
		return nil, err
	}
	return routes, nil
}

var asnRegex = regexp.MustCompile(`[0-9]+`)

// canUseASNIndex reports whether pattern is a conjunction of boundary-delimited literal ASNs
// with no regex alternation, quantifiers, or character-class metacharacters.
func canUseASNIndex(pattern string) bool {
	if pattern == "" {
		return false
	}
	hasDigit := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c >= '0' && c <= '9':
			hasDigit = true
		case c == '_' || c == '^' || c == '$' || c == ' ' || c == '\t':
		default:
			return false
		}
	}
	if !hasDigit {
		return false
	}
	// Verify every digit run has boundary delimiters on both sides so partial ASN substrings never miss.
	locs := asnRegex.FindAllStringIndex(pattern, -1)
	for _, loc := range locs {
		if loc[0] == 0 {
			return false
		}
		prev := pattern[loc[0]-1]
		if prev != '_' && prev != '^' && prev != ' ' && prev != '\t' {
			return false
		}
		if loc[1] == len(pattern) {
			return false
		}
		next := pattern[loc[1]]
		if next != '_' && next != '$' && next != ' ' && next != '\t' {
			return false
		}
	}
	return len(locs) > 0
}

func extractASNsFromPattern(pattern string) []uint32 {
	matches := asnRegex.FindAllString(pattern, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[uint32]bool, len(matches))
	asns := make([]uint32, 0, len(matches))
	for _, m := range matches {
		v, err := strconv.ParseUint(m, 10, 32)
		if err == nil {
			asn := uint32(v)
			if !seen[asn] {
				seen[asn] = true
				asns = append(asns, asn)
			}
		}
	}
	return asns
}

func compileASPathRegex(pattern string) (*regexp.Regexp, error) {
	translated := strings.ReplaceAll(pattern, "_", `(?:^|\s|$)`)
	return regexp.Compile(translated)
}

func matchASPathBytes(re *regexp.Regexp, asPath []uint32, scratch []byte) (bool, []byte) {
	scratch = scratch[:0]
	for i, asn := range asPath {
		if i > 0 {
			scratch = append(scratch, ' ')
		}
		scratch = strconv.AppendUint(scratch, uint64(asn), 10)
	}
	return re.Match(scratch), scratch
}

func matchASPathRegex(pattern string, routes []RouteInfo) ([]RouteInfo, error) {
	re, err := compileASPathRegex(pattern)
	if err != nil {
		return nil, err
	}

	var matched []RouteInfo
	scratch := make([]byte, 0, 128)
	for _, r := range routes {
		var ok bool
		ok, scratch = matchASPathBytes(re, r.ASPath, scratch)
		if ok {
			matched = append(matched, r)
		}
	}
	return matched, nil
}

func scanSetMembers(ctx context.Context, rdb *redis.Client, key string, onMembers func([]string) error) error {
	cursor := uint64(0)
	for {
		members, nextCursor, err := rdb.SScan(ctx, key, cursor, "*", bmpSetScanCount).Result()
		if err != nil {
			return err
		}
		if len(members) > 0 {
			if err := onMembers(members); err != nil {
				return err
			}
		}
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}
	return nil
}

// fetchRoutesFromIndexMembers retrieves RouteInfo objects from the peer RIB hashes given a list of "peerKey|prefix" members.
func fetchRoutesFromIndexMembers(ctx context.Context, rdb *redis.Client, router string, members []string) ([]RouteInfo, error) {
	if len(members) == 0 {
		return nil, nil
	}
	routes := make([]RouteInfo, 0, len(members))
	if err := streamRoutesFromIndexMembers(ctx, rdb, router, members, func(batch []RouteInfo) error {
		routes = append(routes, batch...)
		return nil
	}); err != nil {
		return nil, err
	}
	return routes, nil
}

// emitRouteBatches delivers routes to onBatch in chunks of at most bmpStreamBatchSize.
func emitRouteBatches(routes []RouteInfo, onBatch func([]RouteInfo) error) error {
	if onBatch == nil || len(routes) == 0 {
		return nil
	}
	for start := 0; start < len(routes); start += bmpStreamBatchSize {
		end := start + bmpStreamBatchSize
		if end > len(routes) {
			end = len(routes)
		}
		if err := onBatch(routes[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// StreamBMPPeers streams BGP peers for router in HScan batches to onBatch.
func StreamBMPPeers(ctx context.Context, rdb *redis.Client, router string, onBatch func([]PeerInfo) error) error {
	if rdb == nil || onBatch == nil {
		return nil
	}
	start := time.Now()
	key := redisBMPPeersPrefix + router
	cursor := uint64(0)
	now := time.Now().Unix()
	for {
		keys, nextCursor, err := rdb.HScan(ctx, key, cursor, "*", bmpStreamBatchSize).Result()
		if err != nil {
			metrics.RecordBMPQuery("peers", "scan", "error", time.Since(start))
			return err
		}
		batch := make([]PeerInfo, 0, len(keys)/2)
		for i := 0; i+1 < len(keys); i += 2 {
			var peer PeerInfo
			if err := json.Unmarshal([]byte(keys[i+1]), &peer); err == nil {
				normalizePeerInfo(&peer, now)
				batch = append(batch, peer)
			}
		}
		if len(batch) > 0 {
			if err := onBatch(batch); err != nil {
				metrics.RecordBMPQuery("peers", "scan", "error", time.Since(start))
				return err
			}
		}
		cursor = nextCursor
		if cursor == 0 {
			break
		}
	}
	metrics.RecordBMPQuery("peers", "scan", "ok", time.Since(start))
	return nil
}

// StreamBMPPeerRoutes streams peer RIB routes matching queryType to onBatch.
// When limit > 0, it streams up to one bounded page starting at cursor and returns
// the next cursor; when limit <= 0, it streams the full RIB starting at cursor.
func StreamBMPPeerRoutes(ctx context.Context, rdb *redis.Client, router, peerIP, queryType string, cursor uint64, limit int64, onBatch func([]RouteInfo) error) (uint64, error) {
	if rdb == nil {
		return 0, nil
	}
	start := time.Now()
	ribKey := peerRIBKeyForQuery(router, peerIP, queryType)
	hasPost := false
	if queryType == "accepted" || queryType == "rejected" {
		hasPost = getPeerHasPostPolicy(ctx, rdb, router, peerIP)
	}
	bounded := limit > 0
	if bounded && limit > 50000 {
		limit = 50000
	}

	var emitted int64
	emptyRounds := 0
	for {
		scanCount := int64(bmpStreamBatchSize)
		if bounded {
			rem := limit - emitted
			if rem <= 0 {
				break
			}
			if rem < scanCount {
				scanCount = rem
			}
		}
		keys, nextCursor, err := rdb.HScan(ctx, ribKey, cursor, "*", scanCount).Result()
		if err != nil {
			metrics.RecordBMPQuery("peer_routes", "scan", "error", time.Since(start))
			return 0, err
		}
		batch := make([]RouteInfo, 0, len(keys)/2)
		for i := 0; i+1 < len(keys); i += 2 {
			entries, uerr := unmarshalRouteEntries(keys[i+1])
			if uerr != nil {
				continue
			}
			for _, r := range entries {
				if matchRouteQuery(r, queryType, hasPost) {
					batch = append(batch, r)
				}
			}
		}
		if len(batch) > 0 {
			emptyRounds = 0
			emitted += int64(len(batch))
			if err := emitRouteBatches(batch, onBatch); err != nil {
				metrics.RecordBMPQuery("peer_routes", "scan", "error", time.Since(start))
				return 0, err
			}
		} else if bounded {
			emptyRounds++
		}
		cursor = nextCursor
		if cursor == 0 {
			break
		}
		if bounded && (emitted >= limit || emptyRounds >= maxEmptyHScanRounds) {
			break
		}
	}
	metrics.RecordBMPQuery("peer_routes", "scan", "ok", time.Since(start))
	return cursor, nil
}

// StreamBMPRoutesByPrefix streams matching prefix/LPM routes across all peers on router.
func StreamBMPRoutesByPrefix(ctx context.Context, rdb *redis.Client, router, targetPrefix string, onBatch func([]RouteInfo) error) error {
	routes, err := FindBMPRoutesByPrefix(ctx, rdb, router, targetPrefix)
	if err != nil {
		return err
	}
	return emitRouteBatches(routes, onBatch)
}

// StreamBMPRoutesByCommunity streams all routes tagged with community across all peers on router.
func StreamBMPRoutesByCommunity(ctx context.Context, rdb *redis.Client, router, community string, onBatch func([]RouteInfo) error) error {
	if rdb == nil {
		return nil
	}
	start := time.Now()
	err := scanSetMembers(ctx, rdb, communityIndexKey(router, community), func(members []string) error {
		return streamRoutesFromIndexMembers(ctx, rdb, router, members, onBatch)
	})
	res := "ok"
	if err != nil {
		res = "error"
	}
	metrics.RecordBMPQuery("community", "indexed", res, time.Since(start))
	return err
}

// StreamBMPRoutesByLargeCommunity streams all routes tagged with largeCommunity across all peers on router.
func StreamBMPRoutesByLargeCommunity(ctx context.Context, rdb *redis.Client, router, largeCommunity string, onBatch func([]RouteInfo) error) error {
	if rdb == nil {
		return nil
	}
	start := time.Now()
	err := scanSetMembers(ctx, rdb, largeCommunityIndexKey(router, largeCommunity), func(members []string) error {
		return streamRoutesFromIndexMembers(ctx, rdb, router, members, onBatch)
	})
	res := "ok"
	if err != nil {
		res = "error"
	}
	metrics.RecordBMPQuery("large_community", "indexed", res, time.Since(start))
	return err
}

// StreamBMPRoutesByASPath streams all routes matching pattern across all peers on router.
func StreamBMPRoutesByASPath(ctx context.Context, rdb *redis.Client, router, pattern string, onBatch func([]RouteInfo) error) error {
	if rdb == nil {
		return nil
	}
	start := time.Now()
	strategy := "scan"
	if canUseASNIndex(pattern) {
		strategy = "indexed"
	}
	re, err := compileASPathRegex(pattern)
	if err != nil {
		metrics.RecordBMPQuery("aspath", strategy, "error", time.Since(start))
		return err
	}
	scratch := make([]byte, 0, 128)
	filterBatch := func(batch []RouteInfo) error {
		matched := make([]RouteInfo, 0, len(batch))
		for _, r := range batch {
			var ok bool
			ok, scratch = matchASPathBytes(re, r.ASPath, scratch)
			if ok {
				matched = append(matched, r)
			}
		}
		if len(matched) > 0 && onBatch != nil {
			return onBatch(matched)
		}
		return nil
	}

	if strategy == "indexed" {
		asns := extractASNsFromPattern(pattern)
		if len(asns) == 1 {
			err := scanSetMembers(ctx, rdb, asIndexKey(router, asns[0]), func(members []string) error {
				return streamRoutesFromIndexMembers(ctx, rdb, router, members, filterBatch)
			})
			res := "ok"
			if err != nil {
				res = "error"
			}
			metrics.RecordBMPQuery("aspath", strategy, res, time.Since(start))
			return err
		}
		if len(asns) > 1 {
			keys := make([]string, 0, len(asns))
			for _, asn := range asns {
				keys = append(keys, asIndexKey(router, asn))
			}
			members, err := rdb.SInter(ctx, keys...).Result()
			if err != nil {
				metrics.RecordBMPQuery("aspath", strategy, "error", time.Since(start))
				return err
			}
			err = streamRoutesFromIndexMembers(ctx, rdb, router, members, filterBatch)
			res := "ok"
			if err != nil {
				res = "error"
			}
			metrics.RecordBMPQuery("aspath", strategy, res, time.Since(start))
			return err
		}
	}

	peers, err := getBMPPeers(ctx, rdb, router)
	if err != nil {
		metrics.RecordBMPQuery("aspath", strategy, "error", time.Since(start))
		return err
	}
	for _, p := range peers {
		ribKey := redisBMPRibPrefix + router + ":" + p.Key()
		cursor := uint64(0)
		for {
			keys, nextCursor, err := rdb.HScan(ctx, ribKey, cursor, "*", bmpStreamBatchSize).Result()
			if err != nil {
				metrics.RecordBMPQuery("aspath", strategy, "error", time.Since(start))
				return err
			}
			batch := make([]RouteInfo, 0, len(keys)/2)
			for i := 0; i+1 < len(keys); i += 2 {
				entries, uerr := unmarshalRouteEntries(keys[i+1])
				if uerr != nil {
					continue
				}
				for _, r := range entries {
					if isRouteRejected(r, p.HasPostPolicy) {
						continue
					}
					if r.PeerIP == "" {
						r.PeerIP = p.IP
					}
					if r.PeerASN == 0 {
						r.PeerASN = p.ASN
					}
					var ok bool
					ok, scratch = matchASPathBytes(re, r.ASPath, scratch)
					if ok {
						batch = append(batch, r)
					}
				}
			}
			if len(batch) > 0 {
				if err := emitRouteBatches(batch, onBatch); err != nil {
					metrics.RecordBMPQuery("aspath", strategy, "error", time.Since(start))
					return err
				}
			}
			cursor = nextCursor
			if cursor == 0 {
				break
			}
		}
	}
	metrics.RecordBMPQuery("aspath", strategy, "ok", time.Since(start))
	return nil
}

// streamRoutesFromIndexMembers fetches RouteInfo objects in hmgetBatchSize chunks
// and passes each decoded batch directly to onBatch.
func streamRoutesFromIndexMembers(ctx context.Context, rdb *redis.Client, router string, members []string, onBatch func([]RouteInfo) error) error {
	if len(members) == 0 {
		return nil
	}

	peerMap := make(map[string]PeerInfo)
	if peers, err := getBMPPeers(ctx, rdb, router); err == nil {
		for _, p := range peers {
			peerMap[p.Key()] = p
		}
	}

	byPeer := make(map[string][]string)
	for _, m := range members {
		if peerKey, prefix, ok := splitIndexMember(m); ok {
			byPeer[peerKey] = append(byPeer[peerKey], prefix)
		}
	}

	for peerKey, prefixes := range byPeer {
		ribKey := redisBMPRibPrefix + router + ":" + peerKey
		peerMeta := peerMap[peerKey]
		for start := 0; start < len(prefixes); start += hmgetBatchSize {
			end := start + hmgetBatchSize
			if end > len(prefixes) {
				end = len(prefixes)
			}
			vals, err := rdb.HMGet(ctx, ribKey, prefixes[start:end]...).Result()
			if err != nil {
				return err
			}
			batch := make([]RouteInfo, 0, len(vals))
			for _, val := range vals {
				valStr, ok := val.(string)
				if !ok || valStr == "" {
					continue
				}
				entries, uerr := unmarshalRouteEntries(valStr)
				if uerr != nil {
					continue
				}
				for _, r := range entries {
					if isRouteRejected(r, peerMeta.HasPostPolicy) {
						continue
					}
					if r.PeerIP == "" && peerMeta.IP != "" {
						r.PeerIP = peerMeta.IP
					}
					if r.PeerASN == 0 && peerMeta.ASN != 0 {
						r.PeerASN = peerMeta.ASN
					}
					batch = append(batch, r)
				}
			}
			if len(batch) > 0 && onBatch != nil {
				if err := onBatch(batch); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
