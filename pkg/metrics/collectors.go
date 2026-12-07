package metrics

import (
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// RouterSnapshot captures one configured router's static metadata and latest health state.
type RouterSnapshot struct {
	Router      string
	Type        string
	Location    string
	Transport   string
	HasSSH      bool
	HostKeyMode string
	Healthy     bool
	LastChecked time.Time
}

// SSHPoolSnapshot captures one router's current SSH connection pool occupancy.
type SSHPoolSnapshot struct {
	Router  string
	MaxSize int
	InUse   int
	Idle    int
}

// RedisPoolSnapshot captures a snapshot of go-redis client pool counters and connections.
type RedisPoolSnapshot struct {
	Hits       uint32
	Misses     uint32
	Timeouts   uint32
	TotalConns uint32
	IdleConns  uint32
	StaleConns uint32
}

// BMPSessionSnapshot captures live per-router BMP session metrics.
type BMPSessionSnapshot struct {
	Router           string
	Matched          bool
	ConnectedAt      int64
	PeersEstablished int
	QueueLen         int
	ReceivedPrefixes uint64
	AcceptedPrefixes uint64
	SentPrefixes     uint64
	LocRIBPrefixes   uint64
}

// BMPPeerSnapshot captures live per-BGP-peer BMP metrics when per_peer_bmp is enabled.
type BMPPeerSnapshot struct {
	Router           string
	PeerIP           string
	PeerASN          uint32
	Up               bool
	ReceivedPrefixes uint64
	AcceptedPrefixes uint64
	SentPrefixes     uint64
}

// BMPSnapshot captures a point-in-time view of the BMP collector.
type BMPSnapshot struct {
	ActiveConnections int
	MaxConnections    int
	QueueCapacity     int
	Sessions          []BMPSessionSnapshot
	Peers             []BMPPeerSnapshot
}

// CommunitiesSnapshot captures in-memory state for the BGP community resolver.
type CommunitiesSnapshot struct {
	LocalDocuments     int
	LocalRules         int
	IANADocuments      int
	IANARules          int
	CDRIndexASNs       int
	CDRIndexURLs       int
	ExtCachePositive   int
	ExtCacheNegative   int
	ExtCacheExpired    int
	ExtFetchesInFlight int
}

type funcCollector struct {
	descs   []*prometheus.Desc
	collect func(ch chan<- prometheus.Metric)
}

func (c *funcCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range c.descs {
		ch <- d
	}
}

func (c *funcCollector) Collect(ch chan<- prometheus.Metric) {
	if c.collect != nil {
		c.collect(ch)
	}
}

// RegisterRouterCollector attaches a scrape-time collector emitting router inventory and health gauges.
func RegisterRouterCollector(r *Registry, fn func() []RouterSnapshot) error {
	if r == nil || fn == nil {
		return nil
	}
	infoDesc := prometheus.NewDesc(
		"looking_glass_router_info",
		"Static inventory metadata for each configured router.",
		[]string{"router", "type", "location", "transport", "has_ssh", "host_key_mode"}, nil,
	)
	healthDesc := prometheus.NewDesc(
		"looking_glass_router_health_up",
		"Whether the router is currently marked healthy (1) or unhealthy (0).",
		[]string{"router", "type", "location"}, nil,
	)
	checkedDesc := prometheus.NewDesc(
		"looking_glass_router_health_last_check_timestamp_seconds",
		"Unix timestamp in seconds of the router's most recent health check (0 if never checked).",
		[]string{"router"}, nil,
	)

	return r.reg.Register(&funcCollector{
		descs: []*prometheus.Desc{infoDesc, healthDesc, checkedDesc},
		collect: func(ch chan<- prometheus.Metric) {
			seen := make(map[string]struct{})
			for _, s := range fn() {
				if _, dup := seen[s.Router]; dup {
					continue
				}
				seen[s.Router] = struct{}{}
				ch <- prometheus.MustNewConstMetric(
					infoDesc, prometheus.GaugeValue, 1,
					s.Router, s.Type, s.Location, s.Transport, strconv.FormatBool(s.HasSSH), s.HostKeyMode,
				)
				healthVal := 0.0
				if s.Healthy {
					healthVal = 1.0
				}
				ch <- prometheus.MustNewConstMetric(
					healthDesc, prometheus.GaugeValue, healthVal,
					s.Router, s.Type, s.Location,
				)
				var checked float64
				if !s.LastChecked.IsZero() {
					checked = float64(s.LastChecked.UnixNano()) / 1e9
				}
				ch <- prometheus.MustNewConstMetric(
					checkedDesc, prometheus.GaugeValue, checked, s.Router,
				)
			}
		},
	})
}

// RegisterSSHPoolCollector attaches a scrape-time collector emitting SSH pool occupancy gauges.
func RegisterSSHPoolCollector(r *Registry, fn func() []SSHPoolSnapshot) error {
	if r == nil || fn == nil {
		return nil
	}
	maxDesc := prometheus.NewDesc(
		"looking_glass_ssh_pool_max_size",
		"Configured maximum SSH connection pool size per router.",
		[]string{"router"}, nil,
	)
	connsDesc := prometheus.NewDesc(
		"looking_glass_ssh_pool_connections",
		"Current SSH pool connection counts by router and state.",
		[]string{"router", "state"}, nil,
	)

	return r.reg.Register(&funcCollector{
		descs: []*prometheus.Desc{maxDesc, connsDesc},
		collect: func(ch chan<- prometheus.Metric) {
			order := make([]string, 0)
			agg := make(map[string]SSHPoolSnapshot)
			for _, s := range fn() {
				cur, ok := agg[s.Router]
				if !ok {
					order = append(order, s.Router)
					agg[s.Router] = s
					continue
				}
				cur.MaxSize += s.MaxSize
				cur.InUse += s.InUse
				cur.Idle += s.Idle
				agg[s.Router] = cur
			}
			for _, name := range order {
				s := agg[name]
				ch <- prometheus.MustNewConstMetric(maxDesc, prometheus.GaugeValue, float64(s.MaxSize), s.Router)
				ch <- prometheus.MustNewConstMetric(connsDesc, prometheus.GaugeValue, float64(s.InUse), s.Router, "in_use")
				ch <- prometheus.MustNewConstMetric(connsDesc, prometheus.GaugeValue, float64(s.Idle), s.Router, "idle")
			}
		},
	})
}

// RegisterRedisPoolCollector attaches a scrape-time collector emitting go-redis pool metrics.
func RegisterRedisPoolCollector(r *Registry, fn func() RedisPoolSnapshot) error {
	if r == nil || fn == nil {
		return nil
	}
	hitsDesc := prometheus.NewDesc(
		"looking_glass_redis_pool_hits_total",
		"Total times a free Redis pool connection was found.",
		nil, nil,
	)
	missesDesc := prometheus.NewDesc(
		"looking_glass_redis_pool_misses_total",
		"Total times a free Redis pool connection was not found.",
		nil, nil,
	)
	timeoutsDesc := prometheus.NewDesc(
		"looking_glass_redis_pool_timeouts_total",
		"Total Redis pool wait timeouts.",
		nil, nil,
	)
	connsDesc := prometheus.NewDesc(
		"looking_glass_redis_pool_connections",
		"Current Redis client pool connection counts by state.",
		[]string{"state"}, nil,
	)

	return r.reg.Register(&funcCollector{
		descs: []*prometheus.Desc{hitsDesc, missesDesc, timeoutsDesc, connsDesc},
		collect: func(ch chan<- prometheus.Metric) {
			s := fn()
			ch <- prometheus.MustNewConstMetric(hitsDesc, prometheus.CounterValue, float64(s.Hits))
			ch <- prometheus.MustNewConstMetric(missesDesc, prometheus.CounterValue, float64(s.Misses))
			ch <- prometheus.MustNewConstMetric(timeoutsDesc, prometheus.CounterValue, float64(s.Timeouts))
			ch <- prometheus.MustNewConstMetric(connsDesc, prometheus.GaugeValue, float64(s.TotalConns), "total")
			ch <- prometheus.MustNewConstMetric(connsDesc, prometheus.GaugeValue, float64(s.IdleConns), "idle")
			ch <- prometheus.MustNewConstMetric(connsDesc, prometheus.GaugeValue, float64(s.StaleConns), "stale")
		},
	})
}

// RegisterBMPCollector attaches a scrape-time collector emitting BMP collector, session, and optional per-peer gauges.
func RegisterBMPCollector(r *Registry, fn func() BMPSnapshot) error {
	if r == nil || fn == nil {
		return nil
	}
	activeConnsDesc := prometheus.NewDesc(
		"looking_glass_bmp_connections_active",
		"Current number of open BMP TCP connections.",
		nil, nil,
	)
	maxConnsDesc := prometheus.NewDesc(
		"looking_glass_bmp_connections_max",
		"Configured maximum concurrent BMP TCP connections.",
		nil, nil,
	)
	sessUpDesc := prometheus.NewDesc(
		"looking_glass_bmp_session_up",
		"Active BMP session indicator per router.",
		[]string{"router", "matched"}, nil,
	)
	sessConnDesc := prometheus.NewDesc(
		"looking_glass_bmp_session_connected_timestamp_seconds",
		"Unix timestamp in seconds when the active BMP session connected.",
		[]string{"router"}, nil,
	)
	sessPeersDesc := prometheus.NewDesc(
		"looking_glass_bmp_session_peers_established",
		"Current number of established BGP peers observed on the active BMP session.",
		[]string{"router"}, nil,
	)
	sessQueueLenDesc := prometheus.NewDesc(
		"looking_glass_bmp_session_queue_length",
		"Current number of buffered BMP events waiting for the session writer.",
		[]string{"router"}, nil,
	)
	sessQueueCapDesc := prometheus.NewDesc(
		"looking_glass_bmp_session_queue_capacity",
		"Configured capacity of each BMP session event queue.",
		nil, nil,
	)
	ribPrefixesDesc := prometheus.NewDesc(
		"looking_glass_bmp_rib_prefixes",
		"Current in-memory BMP prefix counts by router and RIB table type.",
		[]string{"router", "type"}, nil,
	)
	peerUpDesc := prometheus.NewDesc(
		"looking_glass_bmp_peer_up",
		"Per-BGP-peer session up state (1 = established) when metrics.per_peer_bmp is enabled.",
		[]string{"router", "peer_ip", "peer_asn"}, nil,
	)
	peerPrefixesDesc := prometheus.NewDesc(
		"looking_glass_bmp_peer_prefixes",
		"Per-BGP-peer prefix counts when metrics.per_peer_bmp is enabled.",
		[]string{"router", "peer_ip", "peer_asn", "type"}, nil,
	)

	descs := []*prometheus.Desc{
		activeConnsDesc,
		maxConnsDesc,
		sessUpDesc,
		sessConnDesc,
		sessPeersDesc,
		sessQueueLenDesc,
		sessQueueCapDesc,
		ribPrefixesDesc,
	}
	if r.PerPeerBMP() {
		descs = append(descs, peerUpDesc, peerPrefixesDesc)
	}

	return r.reg.Register(&funcCollector{
		descs: descs,
		collect: func(ch chan<- prometheus.Metric) {
			snap := fn()
			ch <- prometheus.MustNewConstMetric(activeConnsDesc, prometheus.GaugeValue, float64(snap.ActiveConnections))
			ch <- prometheus.MustNewConstMetric(maxConnsDesc, prometheus.GaugeValue, float64(snap.MaxConnections))
			ch <- prometheus.MustNewConstMetric(sessQueueCapDesc, prometheus.GaugeValue, float64(snap.QueueCapacity))

			type sessKey struct {
				router  string
				matched bool
			}
			upCounts := make(map[sessKey]int)
			routerOrder := make([]string, 0, len(snap.Sessions))
			routerAgg := make(map[string]BMPSessionSnapshot, len(snap.Sessions))
			for _, s := range snap.Sessions {
				upCounts[sessKey{router: s.Router, matched: s.Matched}]++
				cur, ok := routerAgg[s.Router]
				if !ok {
					routerOrder = append(routerOrder, s.Router)
					routerAgg[s.Router] = s
					continue
				}
				if s.ConnectedAt > cur.ConnectedAt {
					cur.ConnectedAt = s.ConnectedAt
				}
				cur.PeersEstablished += s.PeersEstablished
				cur.QueueLen += s.QueueLen
				cur.ReceivedPrefixes += s.ReceivedPrefixes
				cur.AcceptedPrefixes += s.AcceptedPrefixes
				cur.SentPrefixes += s.SentPrefixes
				cur.LocRIBPrefixes += s.LocRIBPrefixes
				routerAgg[s.Router] = cur
			}
			for k, count := range upCounts {
				ch <- prometheus.MustNewConstMetric(
					sessUpDesc, prometheus.GaugeValue, float64(count),
					k.router, strconv.FormatBool(k.matched),
				)
			}
			for _, name := range routerOrder {
				s := routerAgg[name]
				ch <- prometheus.MustNewConstMetric(sessConnDesc, prometheus.GaugeValue, float64(s.ConnectedAt), s.Router)
				ch <- prometheus.MustNewConstMetric(sessPeersDesc, prometheus.GaugeValue, float64(s.PeersEstablished), s.Router)
				ch <- prometheus.MustNewConstMetric(sessQueueLenDesc, prometheus.GaugeValue, float64(s.QueueLen), s.Router)
				ch <- prometheus.MustNewConstMetric(ribPrefixesDesc, prometheus.GaugeValue, float64(s.ReceivedPrefixes), s.Router, "received")
				ch <- prometheus.MustNewConstMetric(ribPrefixesDesc, prometheus.GaugeValue, float64(s.AcceptedPrefixes), s.Router, "accepted")
				ch <- prometheus.MustNewConstMetric(ribPrefixesDesc, prometheus.GaugeValue, float64(s.SentPrefixes), s.Router, "sent")
				ch <- prometheus.MustNewConstMetric(ribPrefixesDesc, prometheus.GaugeValue, float64(s.LocRIBPrefixes), s.Router, "locrib")
			}

			if r.PerPeerBMP() {
				type peerMetricKey struct {
					router string
					ip     string
					asn    string
				}
				seenPeers := make(map[peerMetricKey]struct{}, len(snap.Peers))
				for _, p := range snap.Peers {
					asnStr := strconv.FormatUint(uint64(p.PeerASN), 10)
					pk := peerMetricKey{router: p.Router, ip: p.PeerIP, asn: asnStr}
					if _, dup := seenPeers[pk]; dup {
						continue
					}
					seenPeers[pk] = struct{}{}
					up := 0.0
					if p.Up {
						up = 1.0
					}
					ch <- prometheus.MustNewConstMetric(peerUpDesc, prometheus.GaugeValue, up, p.Router, p.PeerIP, asnStr)
					ch <- prometheus.MustNewConstMetric(peerPrefixesDesc, prometheus.GaugeValue, float64(p.ReceivedPrefixes), p.Router, p.PeerIP, asnStr, "received")
					ch <- prometheus.MustNewConstMetric(peerPrefixesDesc, prometheus.GaugeValue, float64(p.AcceptedPrefixes), p.Router, p.PeerIP, asnStr, "accepted")
					ch <- prometheus.MustNewConstMetric(peerPrefixesDesc, prometheus.GaugeValue, float64(p.SentPrefixes), p.Router, p.PeerIP, asnStr, "sent")
				}
			}
		},
	})
}

// RegisterCommunitiesCollector attaches a scrape-time collector emitting BGP community resolver gauges.
func RegisterCommunitiesCollector(r *Registry, fn func() CommunitiesSnapshot) error {
	if r == nil || fn == nil {
		return nil
	}
	docsDesc := prometheus.NewDesc(
		"looking_glass_communities_documents_loaded",
		"Number of loaded BGP community documents by source.",
		[]string{"source"}, nil,
	)
	rulesDesc := prometheus.NewDesc(
		"looking_glass_communities_rules_loaded",
		"Number of compiled BGP community rules by source.",
		[]string{"source"}, nil,
	)
	cdrASNsDesc := prometheus.NewDesc(
		"looking_glass_communities_cdr_index_asns",
		"Number of ASNs indexed in the RPKI CDR map.",
		nil, nil,
	)
	cdrURLsDesc := prometheus.NewDesc(
		"looking_glass_communities_cdr_index_urls",
		"Total CDR definition URLs indexed across all ASNs.",
		nil, nil,
	)
	extCacheDesc := prometheus.NewDesc(
		"looking_glass_communities_external_cache_entries",
		"In-memory external community cache entries by state.",
		[]string{"state"}, nil,
	)
	inFlightDesc := prometheus.NewDesc(
		"looking_glass_communities_external_fetches_in_flight",
		"Current number of in-flight external community ASN fetches.",
		nil, nil,
	)

	return r.reg.Register(&funcCollector{
		descs: []*prometheus.Desc{docsDesc, rulesDesc, cdrASNsDesc, cdrURLsDesc, extCacheDesc, inFlightDesc},
		collect: func(ch chan<- prometheus.Metric) {
			s := fn()
			ch <- prometheus.MustNewConstMetric(docsDesc, prometheus.GaugeValue, float64(s.LocalDocuments), "local")
			ch <- prometheus.MustNewConstMetric(docsDesc, prometheus.GaugeValue, float64(s.IANADocuments), "iana")
			ch <- prometheus.MustNewConstMetric(rulesDesc, prometheus.GaugeValue, float64(s.LocalRules), "local")
			ch <- prometheus.MustNewConstMetric(rulesDesc, prometheus.GaugeValue, float64(s.IANARules), "iana")
			ch <- prometheus.MustNewConstMetric(cdrASNsDesc, prometheus.GaugeValue, float64(s.CDRIndexASNs))
			ch <- prometheus.MustNewConstMetric(cdrURLsDesc, prometheus.GaugeValue, float64(s.CDRIndexURLs))
			ch <- prometheus.MustNewConstMetric(extCacheDesc, prometheus.GaugeValue, float64(s.ExtCachePositive), "positive")
			ch <- prometheus.MustNewConstMetric(extCacheDesc, prometheus.GaugeValue, float64(s.ExtCacheNegative), "negative")
			ch <- prometheus.MustNewConstMetric(extCacheDesc, prometheus.GaugeValue, float64(s.ExtCacheExpired), "expired")
			ch <- prometheus.MustNewConstMetric(inFlightDesc, prometheus.GaugeValue, float64(s.ExtFetchesInFlight))
		},
	})
}
