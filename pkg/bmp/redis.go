package bmp

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	redisBMPPeersPrefix               = "lg:bmp:peers:"
	redisBMPRibPrefix                 = "lg:bmp:rib:"
	redisBMPIndexASPrefix             = "lg:bmp:index:as:"
	redisBMPIndexCommunityPrefix      = "lg:bmp:index:community:"
	redisBMPIndexLargeCommunityPrefix = "lg:bmp:index:large_community:"

	maxEmptyHScanRounds = 64
	hmgetBatchSize      = 500
	bmpStreamBatchSize  = 500
)

// PeerInfo records BGP peer session status retrieved via BMP.
type PeerInfo struct {
	IP               string `json:"peer_ip"`
	ASN              uint32 `json:"peer_asn"`
	State            string `json:"state"`
	UptimeSeconds    uint64 `json:"uptime_seconds"`
	BGPID            string `json:"bgp_id"`
	Timestamp        int64  `json:"timestamp"`
	PrefixesReceived uint64 `json:"prefixes_received"`
	PrefixesAccepted uint64 `json:"prefixes_accepted"`
}

// RouteInfo holds the BGP path attributes for a prefix.
type RouteInfo struct {
	Prefix           string   `json:"prefix"`
	ASPath           []uint32 `json:"as_path"`
	NextHop          string   `json:"next_hop"`
	Communities      []string `json:"communities"`
	LargeCommunities []string `json:"large_communities"`
	Timestamp        int64    `json:"timestamp"`
	Accepted         bool     `json:"accepted"`
	Bestpath         bool     `json:"bestpath"`
	Rejected         bool     `json:"rejected"`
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

func matchQueryType(r RouteInfo, queryType string) bool {
	switch queryType {
	case "rejected":
		return r.Rejected
	case "accepted":
		return r.Accepted
	case "bestpath":
		return r.Bestpath
	default:
		return true
	}
}

// UpdateBMPPeerStatus writes/updates a peer's connectivity status in Redis.
func UpdateBMPPeerStatus(ctx context.Context, rdb *redis.Client, router string, ip string, asn uint32, state string, bgpID string) error {
	if rdb == nil {
		return nil
	}
	key := redisBMPPeersPrefix + router

	var peer PeerInfo
	val, err := rdb.HGet(ctx, key, ip).Result()
	if err == nil {
		_ = json.Unmarshal([]byte(val), &peer)
	}

	peer.IP = ip
	peer.ASN = asn
	peer.State = state
	peer.BGPID = bgpID
	peer.Timestamp = time.Now().Unix()

	if state == "established" {
		cleanPeerIndexes(ctx, rdb, router, ip)
		_ = rdb.Del(ctx, redisBMPRibPrefix+router+":"+ip)

		if peer.UptimeSeconds == 0 {
			peer.UptimeSeconds = 1
		}
	} else {
		peer.UptimeSeconds = 0
		peer.PrefixesReceived = 0
		peer.PrefixesAccepted = 0
		cleanPeerIndexes(ctx, rdb, router, ip)
		_ = rdb.Del(ctx, redisBMPRibPrefix+router+":"+ip)
	}

	raw, _ := json.Marshal(peer)
	return rdb.HSet(ctx, key, ip, raw).Err()
}

// UpdateBMPRib processes BGP updates (announcements and withdrawals) in Redis.
func UpdateBMPRib(ctx context.Context, rdb *redis.Client, router string, peerIP string, update *BGPUpdate) error {
	if rdb == nil {
		return nil
	}
	ribKey := redisBMPRibPrefix + router + ":" + peerIP
	peersKey := redisBMPPeersPrefix + router

	now := time.Now().Unix()

	allPrefixes := make([]string, 0, len(update.WithdrawnPrefixes)+len(update.AnnouncedPrefixes))
	allPrefixes = append(allPrefixes, update.WithdrawnPrefixes...)
	allPrefixes = append(allPrefixes, update.AnnouncedPrefixes...)

	existingRoutes := make(map[string]RouteInfo, len(allPrefixes))
	if len(allPrefixes) > 0 {
		vals, err := rdb.HMGet(ctx, ribKey, allPrefixes...).Result()
		if err == nil {
			for i, val := range vals {
				if val != nil {
					if valStr, ok := val.(string); ok && valStr != "" {
						var ri RouteInfo
						if err := json.Unmarshal([]byte(valStr), &ri); err == nil {
							existingRoutes[allPrefixes[i]] = ri
						}
					}
				}
			}
		}
	}

	if len(update.WithdrawnPrefixes) > 0 {
		pipe := rdb.Pipeline()
		fields := make([]string, len(update.WithdrawnPrefixes))
		for i, prefix := range update.WithdrawnPrefixes {
			fields[i] = prefix
			if ri, exists := existingRoutes[prefix]; exists {
				deleteRouteIndex(ctx, pipe, router, peerIP, prefix, ri)
			}
		}
		pipe.HDel(ctx, ribKey, fields...)
		_, _ = pipe.Exec(ctx)
	}

	if len(update.AnnouncedPrefixes) > 0 {
		pipe := rdb.Pipeline()
		for _, prefix := range update.AnnouncedPrefixes {
			if oldRi, exists := existingRoutes[prefix]; exists {
				deleteRouteIndex(ctx, pipe, router, peerIP, prefix, oldRi)
			}

			ri := RouteInfo{
				Prefix:           prefix,
				ASPath:           update.ASPath,
				NextHop:          update.NextHop,
				Communities:      update.Communities,
				LargeCommunities: update.LargeCommunities,
				Timestamp:        now,
				Accepted:         true,
				Bestpath:         true,
				Rejected:         false,
			}
			raw, _ := json.Marshal(ri)
			pipe.HSet(ctx, ribKey, prefix, raw)

			addRouteIndex(ctx, pipe, router, peerIP, prefix, ri)
		}
		_, _ = pipe.Exec(ctx)
	}

	count, err := rdb.HLen(ctx, ribKey).Result()
	if err == nil {
		var peer PeerInfo
		val, err := rdb.HGet(ctx, peersKey, peerIP).Result()
		if err == nil {
			_ = json.Unmarshal([]byte(val), &peer)
			peer.PrefixesReceived = uint64(count)
			peer.PrefixesAccepted = uint64(count)
			raw, _ := json.Marshal(peer)
			_ = rdb.HSet(ctx, peersKey, peerIP, raw).Err()
		}
	}

	return nil
}

// GetBMPPeers retrieves all BGP peers for a given router from Redis.
func GetBMPPeers(ctx context.Context, rdb *redis.Client, router string) ([]PeerInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	key := redisBMPPeersPrefix + router
	res, err := rdb.HGetAll(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	peers := make([]PeerInfo, 0, len(res))
	for _, val := range res {
		var peer PeerInfo
		if err := json.Unmarshal([]byte(val), &peer); err == nil {
			peers = append(peers, peer)
		}
	}
	return peers, nil
}

// GetBMPPeerRoutes retrieves RIB routes for a specific peer.
func GetBMPPeerRoutes(ctx context.Context, rdb *redis.Client, router string, peerIP string, queryType string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	ribKey := redisBMPRibPrefix + router + ":" + peerIP
	res, err := rdb.HGetAll(ctx, ribKey).Result()
	if err != nil {
		return nil, err
	}
	routes := make([]RouteInfo, 0, len(res))
	for _, val := range res {
		var r RouteInfo
		if err := json.Unmarshal([]byte(val), &r); err == nil && matchQueryType(r, queryType) {
			routes = append(routes, r)
		}
	}
	return routes, nil
}

// GetBMPPeerRoutesPaginated retrieves a cursor-paginated chunk of routes received from a peer, matching the requested queryType.
func GetBMPPeerRoutesPaginated(ctx context.Context, rdb *redis.Client, router string, peerIP string, queryType string, cursor uint64, limit int64) ([]RouteInfo, uint64, error) {
	if rdb == nil {
		return nil, 0, nil
	}
	ribKey := redisBMPRibPrefix + router + ":" + peerIP

	if limit <= 0 {
		limit = 2000
	}
	if limit > 50000 {
		limit = 50000
	}

	var routes []RouteInfo
	for round := 0; round < maxEmptyHScanRounds; round++ {
		keys, nextCursor, err := rdb.HScan(ctx, ribKey, cursor, "*", limit).Result()
		if err != nil {
			return nil, 0, err
		}
		if routes == nil {
			routes = make([]RouteInfo, 0, len(keys)/2)
		}
		for i := 0; i+1 < len(keys); i += 2 {
			var r RouteInfo
			if err := json.Unmarshal([]byte(keys[i+1]), &r); err == nil && matchQueryType(r, queryType) {
				routes = append(routes, r)
			}
		}
		cursor = nextCursor
		if len(routes) > 0 || cursor == 0 {
			break
		}
	}

	return routes, cursor, nil
}

// FindBMPRoutesByPrefix searches all peer RIBs on a router to locate a specific destination prefix.
func FindBMPRoutesByPrefix(ctx context.Context, rdb *redis.Client, router string, targetPrefix string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	peers, err := GetBMPPeers(ctx, rdb, router)
	if err != nil {
		return nil, err
	}

	var routes []RouteInfo

	if strings.Contains(targetPrefix, "/") {
		for _, p := range peers {
			ribKey := redisBMPRibPrefix + router + ":" + p.IP
			val, err := rdb.HGet(ctx, ribKey, targetPrefix).Result()
			if err == nil {
				var r RouteInfo
				if err := json.Unmarshal([]byte(val), &r); err == nil {
					routes = append(routes, r)
				}
			}
		}
	}

	if len(routes) == 0 {
		candidates := generateIPPrefixes(targetPrefix)
		if len(candidates) > 0 {
			for _, p := range peers {
				ribKey := redisBMPRibPrefix + router + ":" + p.IP
				res, err := rdb.HMGet(ctx, ribKey, candidates...).Result()
				if err == nil {
					for _, val := range res {
						if val != nil {
							if valStr, ok := val.(string); ok && valStr != "" {
								var r RouteInfo
								if err := json.Unmarshal([]byte(valStr), &r); err == nil {
									routes = append(routes, r)
									break
								}
							}
						}
					}
				}
			}
		}
	}

	return routes, nil
}

// generateIPPrefixes generates the possible enclosing CIDR candidates for a given IP address.
func generateIPPrefixes(target string) []string {
	addr, err := netip.ParseAddr(target)
	if err != nil {
		pfx, perr := netip.ParsePrefix(target)
		if perr != nil {
			return nil
		}
		addr = pfx.Addr()
	}
	addr = addr.Unmap()
	bits := 128
	if addr.Is4() {
		bits = 32
	}
	prefixes := make([]string, 0, bits+1)
	for maskLen := bits; maskLen >= 0; maskLen-- {
		prefixes = append(prefixes, netip.PrefixFrom(addr, maskLen).Masked().String())
	}
	return prefixes
}

// IsBMPActive reports whether a router has any active BMP peer telemetry in Redis.
func IsBMPActive(ctx context.Context, rdb *redis.Client, router string) bool {
	if rdb == nil {
		return false
	}
	key := redisBMPPeersPrefix + router
	count, err := rdb.HLen(ctx, key).Result()
	return err == nil && count > 0
}

// ipContains reports whether cidr prefix contains target ip/prefix.
func ipContains(cidr string, target string) bool {
	_, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(target)
	if ip == nil {
		targetIP, _, err := net.ParseCIDR(target)
		if err == nil {
			ip = targetIP
		}
	}
	if ip != nil {
		return ipnet.Contains(ip)
	}
	return strings.HasPrefix(cidr, target) || strings.HasPrefix(target, cidr)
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
			var r RouteInfo
			if err := json.Unmarshal([]byte(keys[i+1]), &r); err == nil {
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
	member := peerIP + ":" + prefix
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

// addRouteIndex adds index entries for a single prefix to Redis Sets.
func addRouteIndex(ctx context.Context, pipe redis.Pipeliner, router string, peerIP string, prefix string, ri RouteInfo) {
	member := peerIP + ":" + prefix
	for _, asn := range ri.ASPath {
		pipe.SAdd(ctx, asIndexKey(router, asn), member)
	}
	for _, comm := range ri.Communities {
		pipe.SAdd(ctx, communityIndexKey(router, comm), member)
	}
	for _, lc := range ri.LargeCommunities {
		pipe.SAdd(ctx, largeCommunityIndexKey(router, lc), member)
	}
}

// FindBMPRoutesByCommunity returns all routes tagged with the supplied community across all peers on a router.
func FindBMPRoutesByCommunity(ctx context.Context, rdb *redis.Client, router string, community string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	key := communityIndexKey(router, community)
	members, err := rdb.SMembers(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	return fetchRoutesFromIndexMembers(ctx, rdb, router, members)
}

// FindBMPRoutesByLargeCommunity returns all routes tagged with the supplied large community across all peers on a router.
func FindBMPRoutesByLargeCommunity(ctx context.Context, rdb *redis.Client, router string, largeCommunity string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	key := largeCommunityIndexKey(router, largeCommunity)
	members, err := rdb.SMembers(ctx, key).Result()
	if err != nil {
		return nil, err
	}
	return fetchRoutesFromIndexMembers(ctx, rdb, router, members)
}

// FindBMPRoutesByASPath returns all routes matching the ASPath regex across all peers on a router.
func FindBMPRoutesByASPath(ctx context.Context, rdb *redis.Client, router string, pattern string) ([]RouteInfo, error) {
	if rdb == nil {
		return nil, nil
	}
	asns := extractASNsFromPattern(pattern)
	if len(asns) > 0 {
		keys := make([]string, 0, len(asns))
		for _, asn := range asns {
			keys = append(keys, asIndexKey(router, asn))
		}
		var (
			members []string
			err     error
		)
		if len(keys) == 1 {
			members, err = rdb.SMembers(ctx, keys[0]).Result()
		} else {
			members, err = rdb.SInter(ctx, keys...).Result()
		}
		if err != nil {
			return nil, err
		}
		routes, err := fetchRoutesFromIndexMembers(ctx, rdb, router, members)
		if err != nil {
			return nil, err
		}
		return matchASPathRegex(pattern, routes)
	}

	re, err := compileASPathRegex(pattern)
	if err != nil {
		return nil, err
	}
	peers, err := GetBMPPeers(ctx, rdb, router)
	if err != nil {
		return nil, err
	}
	var matched []RouteInfo
	scratch := make([]byte, 0, 128)
	for _, p := range peers {
		ribKey := redisBMPRibPrefix + router + ":" + p.IP
		cursor := uint64(0)
		for {
			keys, nextCursor, err := rdb.HScan(ctx, ribKey, cursor, "*", 1000).Result()
			if err != nil {
				break
			}
			for i := 0; i+1 < len(keys); i += 2 {
				var r RouteInfo
				if err := json.Unmarshal([]byte(keys[i+1]), &r); err == nil && r.Accepted {
					var ok bool
					ok, scratch = matchASPathBytes(re, r.ASPath, scratch)
					if ok {
						matched = append(matched, r)
					}
				}
			}
			cursor = nextCursor
			if cursor == 0 {
				break
			}
		}
	}
	return matched, nil
}

var asnRegex = regexp.MustCompile(`[0-9]+`)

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

// fetchRoutesFromIndexMembers retrieves RouteInfo objects from the peer RIB hashes given a list of "peerIP:prefix" members.
func fetchRoutesFromIndexMembers(ctx context.Context, rdb *redis.Client, router string, members []string) ([]RouteInfo, error) {
	if len(members) == 0 {
		return nil, nil
	}

	byPeer := make(map[string][]string)
	for _, m := range members {
		if peerIP, prefix, ok := strings.Cut(m, ":"); ok {
			byPeer[peerIP] = append(byPeer[peerIP], prefix)
		}
	}

	routes := make([]RouteInfo, 0, len(members))
	for peerIP, prefixes := range byPeer {
		ribKey := redisBMPRibPrefix + router + ":" + peerIP
		for start := 0; start < len(prefixes); start += hmgetBatchSize {
			end := start + hmgetBatchSize
			if end > len(prefixes) {
				end = len(prefixes)
			}
			vals, err := rdb.HMGet(ctx, ribKey, prefixes[start:end]...).Result()
			if err != nil {
				continue
			}
			for _, val := range vals {
				if valStr, ok := val.(string); ok && valStr != "" {
					var r RouteInfo
					if err := json.Unmarshal([]byte(valStr), &r); err == nil {
						routes = append(routes, r)
					}
				}
			}
		}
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
	key := redisBMPPeersPrefix + router
	cursor := uint64(0)
	for {
		keys, nextCursor, err := rdb.HScan(ctx, key, cursor, "*", bmpStreamBatchSize).Result()
		if err != nil {
			return err
		}
		batch := make([]PeerInfo, 0, len(keys)/2)
		for i := 0; i+1 < len(keys); i += 2 {
			var peer PeerInfo
			if err := json.Unmarshal([]byte(keys[i+1]), &peer); err == nil {
				batch = append(batch, peer)
			}
		}
		if len(batch) > 0 {
			if err := onBatch(batch); err != nil {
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

// StreamBMPPeerRoutes streams peer RIB routes matching queryType to onBatch.
// When limit > 0, it streams up to one bounded page starting at cursor and returns
// the next cursor; when limit <= 0, it streams the full RIB starting at cursor.
func StreamBMPPeerRoutes(ctx context.Context, rdb *redis.Client, router, peerIP, queryType string, cursor uint64, limit int64, onBatch func([]RouteInfo) error) (uint64, error) {
	if rdb == nil {
		return 0, nil
	}
	ribKey := redisBMPRibPrefix + router + ":" + peerIP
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
			return 0, err
		}
		batch := make([]RouteInfo, 0, len(keys)/2)
		for i := 0; i+1 < len(keys); i += 2 {
			var r RouteInfo
			if err := json.Unmarshal([]byte(keys[i+1]), &r); err == nil && matchQueryType(r, queryType) {
				batch = append(batch, r)
			}
		}
		if len(batch) > 0 {
			emptyRounds = 0
			emitted += int64(len(batch))
			if err := emitRouteBatches(batch, onBatch); err != nil {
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
	return cursor, nil
}

// StreamBMPRoutesByPrefix streams matching prefix/LPM routes across all peers on router.
func StreamBMPRoutesByPrefix(ctx context.Context, rdb *redis.Client, router, targetPrefix string, onBatch func([]RouteInfo) error) error {
	if rdb == nil {
		return nil
	}
	var peers []PeerInfo
	if err := StreamBMPPeers(ctx, rdb, router, func(b []PeerInfo) error {
		peers = append(peers, b...)
		return nil
	}); err != nil {
		return err
	}

	foundExact := false
	if strings.Contains(targetPrefix, "/") {
		batch := make([]RouteInfo, 0, min(len(peers), bmpStreamBatchSize))
		for _, p := range peers {
			ribKey := redisBMPRibPrefix + router + ":" + p.IP
			val, err := rdb.HGet(ctx, ribKey, targetPrefix).Result()
			if err == nil {
				var r RouteInfo
				if err := json.Unmarshal([]byte(val), &r); err == nil {
					foundExact = true
					batch = append(batch, r)
					if len(batch) >= bmpStreamBatchSize {
						if onBatch != nil {
							if err := onBatch(batch); err != nil {
								return err
							}
						}
						batch = batch[:0]
					}
				}
			}
		}
		if len(batch) > 0 && onBatch != nil {
			if err := onBatch(batch); err != nil {
				return err
			}
		}
	}

	if !foundExact {
		candidates := generateIPPrefixes(targetPrefix)
		if len(candidates) > 0 {
			batch := make([]RouteInfo, 0, min(len(peers), bmpStreamBatchSize))
			for _, p := range peers {
				ribKey := redisBMPRibPrefix + router + ":" + p.IP
				res, err := rdb.HMGet(ctx, ribKey, candidates...).Result()
				if err == nil {
					for _, val := range res {
						if val != nil {
							if valStr, ok := val.(string); ok && valStr != "" {
								var r RouteInfo
								if err := json.Unmarshal([]byte(valStr), &r); err == nil {
									batch = append(batch, r)
									if len(batch) >= bmpStreamBatchSize {
										if onBatch != nil {
											if err := onBatch(batch); err != nil {
												return err
											}
										}
										batch = batch[:0]
									}
									break
								}
							}
						}
					}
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

// StreamBMPRoutesByCommunity streams all routes tagged with community across all peers on router.
func StreamBMPRoutesByCommunity(ctx context.Context, rdb *redis.Client, router, community string, onBatch func([]RouteInfo) error) error {
	if rdb == nil {
		return nil
	}
	members, err := rdb.SMembers(ctx, communityIndexKey(router, community)).Result()
	if err != nil {
		return err
	}
	return streamRoutesFromIndexMembers(ctx, rdb, router, members, onBatch)
}

// StreamBMPRoutesByLargeCommunity streams all routes tagged with largeCommunity across all peers on router.
func StreamBMPRoutesByLargeCommunity(ctx context.Context, rdb *redis.Client, router, largeCommunity string, onBatch func([]RouteInfo) error) error {
	if rdb == nil {
		return nil
	}
	members, err := rdb.SMembers(ctx, largeCommunityIndexKey(router, largeCommunity)).Result()
	if err != nil {
		return err
	}
	return streamRoutesFromIndexMembers(ctx, rdb, router, members, onBatch)
}

// StreamBMPRoutesByASPath streams all routes matching pattern across all peers on router.
func StreamBMPRoutesByASPath(ctx context.Context, rdb *redis.Client, router, pattern string, onBatch func([]RouteInfo) error) error {
	if rdb == nil {
		return nil
	}
	asns := extractASNsFromPattern(pattern)
	if len(asns) > 0 {
		keys := make([]string, 0, len(asns))
		for _, asn := range asns {
			keys = append(keys, asIndexKey(router, asn))
		}
		var (
			members []string
			err     error
		)
		if len(keys) == 1 {
			members, err = rdb.SMembers(ctx, keys[0]).Result()
		} else {
			members, err = rdb.SInter(ctx, keys...).Result()
		}
		if err != nil {
			return err
		}
		re, err := compileASPathRegex(pattern)
		if err != nil {
			return err
		}
		scratch := make([]byte, 0, 128)
		return streamRoutesFromIndexMembers(ctx, rdb, router, members, func(batch []RouteInfo) error {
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
		})
	}

	re, err := compileASPathRegex(pattern)
	if err != nil {
		return err
	}
	var peers []PeerInfo
	if err := StreamBMPPeers(ctx, rdb, router, func(b []PeerInfo) error {
		peers = append(peers, b...)
		return nil
	}); err != nil {
		return err
	}
	scratch := make([]byte, 0, 128)
	for _, p := range peers {
		ribKey := redisBMPRibPrefix + router + ":" + p.IP
		cursor := uint64(0)
		for {
			keys, nextCursor, err := rdb.HScan(ctx, ribKey, cursor, "*", bmpStreamBatchSize).Result()
			if err != nil {
				break
			}
			batch := make([]RouteInfo, 0, len(keys)/2)
			for i := 0; i+1 < len(keys); i += 2 {
				var r RouteInfo
				if err := json.Unmarshal([]byte(keys[i+1]), &r); err == nil && r.Accepted {
					var ok bool
					ok, scratch = matchASPathBytes(re, r.ASPath, scratch)
					if ok {
						batch = append(batch, r)
					}
				}
			}
			if len(batch) > 0 {
				if err := emitRouteBatches(batch, onBatch); err != nil {
					return err
				}
			}
			cursor = nextCursor
			if cursor == 0 {
				break
			}
		}
	}
	return nil
}

// streamRoutesFromIndexMembers fetches RouteInfo objects in hmgetBatchSize chunks
// and passes each decoded batch directly to onBatch.
func streamRoutesFromIndexMembers(ctx context.Context, rdb *redis.Client, router string, members []string, onBatch func([]RouteInfo) error) error {
	if len(members) == 0 {
		return nil
	}

	byPeer := make(map[string][]string)
	for _, m := range members {
		if peerIP, prefix, ok := strings.Cut(m, ":"); ok {
			byPeer[peerIP] = append(byPeer[peerIP], prefix)
		}
	}

	for peerIP, prefixes := range byPeer {
		ribKey := redisBMPRibPrefix + router + ":" + peerIP
		for start := 0; start < len(prefixes); start += hmgetBatchSize {
			end := start + hmgetBatchSize
			if end > len(prefixes) {
				end = len(prefixes)
			}
			vals, err := rdb.HMGet(ctx, ribKey, prefixes[start:end]...).Result()
			if err != nil {
				continue
			}
			batch := make([]RouteInfo, 0, len(vals))
			for _, val := range vals {
				if valStr, ok := val.(string); ok && valStr != "" {
					var r RouteInfo
					if err := json.Unmarshal([]byte(valStr), &r); err == nil {
						batch = append(batch, r)
					}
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
