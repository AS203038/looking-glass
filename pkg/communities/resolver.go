package communities

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/AS203038/looking-glass/pkg/metrics"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/redis/go-redis/v9"
)

const (
	defaultCacheTTL            = 6 * time.Hour
	defaultNegativeTTL         = 1 * time.Hour
	defaultMaxExternalASNs     = 2048
	maxConcurrentExternalFetch = 8
	redisCommKeyPrefix         = "lg:commdef:v1:"
)

// Options configures a [Resolver].
type Options struct {
	Enabled         bool
	LocalDir        string
	Files           []string
	RefreshInterval time.Duration
	WellKnownIANA   bool
	RPKICDR         RPKICDROptions
	WellKnownHTTP   WellKnownHTTPOptions
}

// RPKICDROptions configures RPKI Community Definition Reference ingestion.
type RPKICDROptions struct {
	Enabled         bool
	FeedURL         string
	FeedFile        string
	CDRDir          string
	RefreshInterval time.Duration
}

// WellKnownHTTPOptions configures HTTP /.well-known/bgp-communities.json discovery.
type WellKnownHTTPOptions struct {
	Enabled     bool
	Domains     map[uint32]string
	Resolver    string
	CacheTTL    time.Duration
	NegativeTTL time.Duration
}

type externalCacheEntry struct {
	compiled  *CompiledDocument
	notFound  bool
	expiresAt time.Time
}

type redisExternalRecord struct {
	NotFound   bool                   `json:"not_found,omitempty"`
	SourceKind pb.CommunitySourceKind `json:"source_kind,omitempty"`
	SourceURI  string                 `json:"source_uri,omitempty"`
	Document   *Document              `json:"document,omitempty"`
}

// Resolver decodes BGP communities across local repositories, IANA well-known
// communities, RPKI CDR feeds, and HTTP /.well-known/ discovery.
type Resolver struct {
	opts    Options
	redis   *redis.Client
	fetcher *Fetcher
	log     *slog.Logger

	mu       sync.RWMutex
	local    []LocalEntry
	iana     *CompiledDocument
	cdrIndex map[uint32][]string
	extCache map[uint32]externalCacheEntry

	inflightMu sync.Mutex
	inflight   map[uint32]chan struct{}
	fetchSem   chan struct{}
}

// DefaultOptions returns options with IANA well-known communities enabled.
func DefaultOptions() Options {
	return Options{
		Enabled:       true,
		WellKnownIANA: true,
	}
}

// NewResolver initializes a Resolver and synchronously loads local files,
// built-in IANA communities, and any local RPKI CDR files/feeds.
func NewResolver(opts Options, redisClient *redis.Client) *Resolver {
	log := logging.Component("communities")
	if opts.WellKnownHTTP.CacheTTL <= 0 {
		opts.WellKnownHTTP.CacheTTL = defaultCacheTTL
	}
	if opts.WellKnownHTTP.NegativeTTL <= 0 {
		opts.WellKnownHTTP.NegativeTTL = defaultNegativeTTL
	}

	r := &Resolver{
		opts:     opts,
		redis:    redisClient,
		fetcher:  NewFetcher(defaultFetchTimeout),
		log:      log,
		cdrIndex: make(map[uint32][]string),
		extCache: make(map[uint32]externalCacheEntry),
		inflight: make(map[uint32]chan struct{}),
		fetchSem: make(chan struct{}, maxConcurrentExternalFetch),
	}

	if !opts.Enabled {
		return r
	}

	if opts.WellKnownIANA {
		r.iana = WellKnownIANADocument()
	}

	r.ReloadLocal()

	if opts.RPKICDR.Enabled && (opts.RPKICDR.FeedFile != "" || opts.RPKICDR.CDRDir != "") {
		idx := LoadCDRIndex(context.Background(), r.fetcher, opts.RPKICDR.FeedFile, "", opts.RPKICDR.CDRDir, log)
		r.mu.Lock()
		r.cdrIndex = idx
		r.mu.Unlock()
	}

	return r
}

// ReloadLocal re-reads configured local YAML/JSON definition files.
func (r *Resolver) ReloadLocal() {
	if !r.opts.Enabled {
		return
	}
	entries, errCount := loadLocalRepositoryWithStats(r.opts.LocalDir, r.opts.Files, r.log)
	r.mu.Lock()
	r.local = entries
	r.mu.Unlock()
	if r.opts.LocalDir != "" || len(r.opts.Files) > 0 {
		switch {
		case errCount == 0:
			metrics.RecordCommunityReload("local", "ok")
		case len(entries) > 0:
			metrics.RecordCommunityReload("local", "partial_error")
		default:
			metrics.RecordCommunityReload("local", "error")
		}
	}
	if len(entries) > 0 {
		r.log.Info("loaded local BGP community definitions", slog.Int("documents", len(entries)))
	}
}

// RefreshCDR reloads RPKI CDR indices from local and remote sources.
func (r *Resolver) RefreshCDR(ctx context.Context) {
	if !r.opts.Enabled || !r.opts.RPKICDR.Enabled {
		return
	}
	idx, errCount := loadCDRIndexWithStats(ctx, r.fetcher, r.opts.RPKICDR.FeedFile, r.opts.RPKICDR.FeedURL, r.opts.RPKICDR.CDRDir, r.log)
	r.mu.Lock()
	r.cdrIndex = idx
	r.mu.Unlock()
	switch {
	case errCount == 0:
		metrics.RecordCommunityReload("rpki_cdr", "ok")
	case len(idx) > 0:
		metrics.RecordCommunityReload("rpki_cdr", "partial_error")
	default:
		metrics.RecordCommunityReload("rpki_cdr", "error")
	}
	r.log.Debug("refreshed RPKI CDR index", slog.Int("asns", len(idx)))
}

// Stats returns a point-in-time snapshot of loaded community documents, rules, CDR indices, and external cache state.
func (r *Resolver) Stats() metrics.CommunitiesSnapshot {
	if r == nil {
		return metrics.CommunitiesSnapshot{}
	}
	var snap metrics.CommunitiesSnapshot
	now := time.Now()
	r.mu.RLock()
	snap.LocalDocuments = len(r.local)
	for _, e := range r.local {
		if e.Compiled != nil {
			snap.LocalRules += len(e.Compiled.Regular) + len(e.Compiled.Large)
		}
	}
	if r.iana != nil {
		snap.IANADocuments = 1
		snap.IANARules = len(r.iana.Regular) + len(r.iana.Large)
	}
	snap.CDRIndexASNs = len(r.cdrIndex)
	for _, urls := range r.cdrIndex {
		snap.CDRIndexURLs += len(urls)
	}
	for _, entry := range r.extCache {
		if now.After(entry.expiresAt) {
			snap.ExtCacheExpired++
		} else if entry.notFound {
			snap.ExtCacheNegative++
		} else {
			snap.ExtCachePositive++
		}
	}
	r.mu.RUnlock()

	r.inflightMu.Lock()
	snap.ExtFetchesInFlight = len(r.inflight)
	r.inflightMu.Unlock()
	return snap
}

// StartRefreshLoop periodically refreshes local definitions and RPKI CDR feeds until ctx cancels.
func (r *Resolver) StartRefreshLoop(ctx context.Context) {
	if !r.opts.Enabled {
		return
	}
	if r.opts.RPKICDR.Enabled && r.opts.RPKICDR.FeedURL != "" {
		go r.RefreshCDR(ctx)
	}
	if r.opts.RefreshInterval > 0 && (r.opts.LocalDir != "" || len(r.opts.Files) > 0) {
		go func() {
			t := time.NewTicker(r.opts.RefreshInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					r.ReloadLocal()
				}
			}
		}()
	}
	if r.opts.RPKICDR.Enabled && r.opts.RPKICDR.RefreshInterval > 0 {
		go func() {
			t := time.NewTicker(r.opts.RPKICDR.RefreshInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					r.RefreshCDR(ctx)
				}
			}
		}()
	}
}

// LocalDocuments returns a snapshot of the loaded local repository entries.
func (r *Resolver) LocalDocuments() []LocalEntry {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]LocalEntry, len(r.local))
	copy(out, r.local)
	return out
}

// Decode resolves a single raw community string using local, IANA, and cached external
// sources. When an external ASN misses cache, a non-blocking background fetch is scheduled.
func (r *Resolver) Decode(ctx context.Context, raw string) (*pb.BGPCommunityMeta, bool) {
	return r.decodeOne(ctx, raw, false)
}

// DecodeSync resolves a single raw community string, waiting for external discovery if needed.
func (r *Resolver) DecodeSync(ctx context.Context, raw string) (*pb.BGPCommunityMeta, bool) {
	return r.decodeOne(ctx, raw, true)
}

func externalSourceMetricLabel(cd *CompiledDocument) string {
	if cd != nil && cd.SourceKind == pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_RPKI_CDR {
		return "rpki_cdr"
	}
	return "well_known_http"
}

func (r *Resolver) decodeOne(ctx context.Context, raw string, waitExternal bool) (*pb.BGPCommunityMeta, bool) {
	if r == nil || !r.opts.Enabled {
		return nil, false
	}
	pc, ok := ParseRawCommunity(raw)
	if !ok {
		metrics.RecordCommunityDecode("invalid_raw")
		return nil, false
	}

	r.mu.RLock()
	local := r.local
	iana := r.iana
	r.mu.RUnlock()

	// 1. Local repository (highest precedence; allows private ASNs).
	for _, entry := range local {
		if meta, matched := entry.Compiled.Match(pc); matched {
			metrics.RecordCommunityDecode("local")
			return meta, true
		}
	}

	// 2. Built-in IANA well-known communities.
	if iana != nil && pc.IsWellKnown {
		if meta, matched := iana.Match(pc); matched {
			metrics.RecordCommunityDecode("iana")
			return meta, true
		}
	}

	// 3. External discovery (public ASNs only per draft-10 Section 7.2).
	if IsPrivateASN(pc.Global) {
		metrics.RecordCommunityDecode("private_unmatched")
		return nil, false
	}
	if !r.externalDiscoveryEnabledFor(pc.Global) {
		metrics.RecordCommunityDecode("unmatched")
		return nil, false
	}

	if cd, hit := r.lookupExternalCached(ctx, pc.Global); hit {
		if cd == nil {
			metrics.RecordCommunityDecode("unmatched")
			return nil, false
		}
		meta, matched := cd.Match(pc)
		if matched {
			metrics.RecordCommunityDecode(externalSourceMetricLabel(cd))
		} else {
			metrics.RecordCommunityDecode("unmatched")
		}
		return meta, matched
	}

	if waitExternal {
		if cd := r.fetchExternalSync(ctx, pc.Global); cd != nil {
			meta, matched := cd.Match(pc)
			if matched {
				metrics.RecordCommunityDecode(externalSourceMetricLabel(cd))
			} else {
				metrics.RecordCommunityDecode("unmatched")
			}
			return meta, matched
		}
		metrics.RecordCommunityDecode("unmatched")
		return nil, false
	}

	r.triggerBackgroundFetch(pc.Global)
	metrics.RecordCommunityDecode("unmatched")
	return nil, false
}

// DecodeMany resolves multiple raw communities (non-blocking for external cache misses).
func (r *Resolver) DecodeMany(ctx context.Context, raws []string) map[string]*pb.BGPCommunityMeta {
	return r.decodeMany(ctx, raws, false)
}

func (r *Resolver) decodeMany(ctx context.Context, raws []string, waitExternal bool) map[string]*pb.BGPCommunityMeta {
	if r == nil || !r.opts.Enabled || len(raws) == 0 {
		return nil
	}
	out := make(map[string]*pb.BGPCommunityMeta)
	seen := make(map[string]struct{}, len(raws))
	for _, raw := range raws {
		if _, dup := seen[raw]; dup {
			continue
		}
		seen[raw] = struct{}{}
		if meta, ok := r.decodeOne(ctx, raw, waitExternal); ok {
			out[meta.Raw] = meta
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// EnrichPaths populates bp.CommunityMetadata for all unique standard and large
// communities present on bp.Paths without blocking on external HTTP discovery.
func (r *Resolver) EnrichPaths(ctx context.Context, bp *pb.BGPPaths) {
	r.EnrichPathsExcluding(ctx, bp, nil)
}

// EnrichPathsExcluding populates bp.CommunityMetadata for unique standard and
// large communities on bp.Paths that are not already in seen, recording newly
// visited keys in seen.
func (r *Resolver) EnrichPathsExcluding(ctx context.Context, bp *pb.BGPPaths, seen map[string]struct{}) {
	if r == nil || !r.opts.Enabled || bp == nil || len(bp.Paths) == 0 {
		return
	}
	if seen == nil {
		seen = make(map[string]struct{})
	}
	unique := make([]string, 0, 16)
	for _, p := range bp.Paths {
		if p == nil {
			continue
		}
		for _, c := range p.Communities {
			if _, ok := seen[c]; !ok {
				seen[c] = struct{}{}
				unique = append(unique, c)
			}
		}
		for _, c := range p.LargeCommunities {
			if _, ok := seen[c]; !ok {
				seen[c] = struct{}{}
				unique = append(unique, c)
			}
		}
	}
	if len(unique) == 0 {
		return
	}
	bp.CommunityMetadata = r.decodeMany(ctx, unique, false)
}

// ListDefinitions returns searchable catalog entries across local, IANA well-known,
// and cached external definitions, merging sources so local definitions do not crowd
// out built-in IANA/RFC entries and deduplicating exact overrides.
func (r *Resolver) ListDefinitions(query string, limit int) []*pb.CommunityDefinitionEntry {
	if r == nil || !r.opts.Enabled {
		return nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 1000 {
		limit = 1000
	}
	q := strings.ToLower(strings.TrimSpace(query))

	r.mu.RLock()
	localDocs := make([]*CompiledDocument, 0, len(r.local))
	for _, e := range r.local {
		localDocs = append(localDocs, e.Compiled)
	}
	ianaDoc := r.iana
	now := time.Now()
	var extASNs []uint32
	for asn, entry := range r.extCache {
		if !entry.notFound && entry.compiled != nil && now.Before(entry.expiresAt) {
			extASNs = append(extASNs, asn)
		}
	}
	sort.Slice(extASNs, func(i, j int) bool { return extASNs[i] < extASNs[j] })
	extDocs := make([]*CompiledDocument, 0, len(extASNs))
	for _, asn := range extASNs {
		extDocs = append(extDocs, r.extCache[asn].compiled)
	}
	r.mu.RUnlock()

	seenExact := make(map[string]struct{})
	collect := func(docs []*CompiledDocument) []*pb.CommunityDefinitionEntry {
		var matched []*pb.CommunityDefinitionEntry
		for _, d := range docs {
			if d == nil {
				continue
			}
			for _, entry := range d.CatalogEntries() {
				if q != "" && !matchesCatalogQuery(entry, q) {
					continue
				}
				if entry.Exact && entry.PatternExample != "" {
					key := fmt.Sprintf("%d:%s", entry.Type, entry.PatternExample)
					if _, dup := seenExact[key]; dup {
						continue
					}
					seenExact[key] = struct{}{}
				}
				matched = append(matched, entry)
			}
		}
		return matched
	}

	localEntries := collect(localDocs)
	var ianaEntries []*pb.CommunityDefinitionEntry
	if ianaDoc != nil {
		ianaEntries = collect([]*CompiledDocument{ianaDoc})
	}
	extEntries := collect(extDocs)

	ianaReserve := len(ianaEntries)
	if ianaReserve > limit {
		ianaReserve = limit
	}
	if len(localEntries) > 0 && ianaReserve > limit/2 {
		ianaReserve = limit / 2
	}
	localMax := limit - ianaReserve
	if len(localEntries) > localMax {
		localEntries = localEntries[:localMax]
	}

	out := make([]*pb.CommunityDefinitionEntry, 0, limit)
	out = append(out, localEntries...)
	for _, e := range ianaEntries {
		if len(out) >= limit {
			break
		}
		out = append(out, e)
	}
	for _, e := range extEntries {
		if len(out) >= limit {
			break
		}
		out = append(out, e)
	}
	return out
}

func matchesCatalogQuery(e *pb.CommunityDefinitionEntry, q string) bool {
	if strings.Contains(strings.ToLower(e.Name), q) {
		return true
	}
	if strings.Contains(strings.ToLower(e.DisplayLabel), q) {
		return true
	}
	if strings.Contains(strings.ToLower(e.Description), q) {
		return true
	}
	if strings.Contains(strings.ToLower(e.PatternExample), q) {
		return true
	}
	if strings.Contains(strings.ToLower(e.OwnerOrg), q) {
		return true
	}
	if e.OwnerAsn != 0 && strings.Contains(fmt.Sprintf("as%d", e.OwnerAsn), q) {
		return true
	}
	if e.SourceKind == pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN && strings.Contains("rfc well-known iana", q) {
		return true
	}
	return false
}

func (r *Resolver) externalDiscoveryEnabledFor(asn uint32) bool {
	if r.opts.RPKICDR.Enabled {
		r.mu.RLock()
		_, hasCDR := r.cdrIndex[asn]
		r.mu.RUnlock()
		if hasCDR {
			return true
		}
	}
	if r.opts.WellKnownHTTP.Enabled {
		if _, ok := r.opts.WellKnownHTTP.Domains[asn]; ok {
			return true
		}
		res := strings.ToLower(strings.TrimSpace(r.opts.WellKnownHTTP.Resolver))
		if res == ResolverPeeringDB || res == ResolverRDAP {
			return true
		}
	}
	return false
}

func (r *Resolver) lookupExternalCached(ctx context.Context, asn uint32) (*CompiledDocument, bool) {
	now := time.Now()
	r.mu.RLock()
	entry, ok := r.extCache[asn]
	r.mu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		if entry.notFound {
			metrics.RecordCommunityCacheLookup("memory", "hit_negative")
			return nil, true
		}
		metrics.RecordCommunityCacheLookup("memory", "hit_positive")
		return entry.compiled, true
	}
	metrics.RecordCommunityCacheLookup("memory", "miss")

	if r.redis != nil {
		raw, err := r.redis.Get(ctx, redisCommKeyPrefix+itoaUint32(asn)).Bytes()
		if err == redis.Nil {
			metrics.RecordCommunityCacheLookup("redis", "miss")
			return nil, false
		}
		if err != nil {
			metrics.RecordCommunityCacheLookup("redis", "error")
			return nil, false
		}
		var rec redisExternalRecord
		if json.Unmarshal(raw, &rec) != nil {
			metrics.RecordCommunityCacheLookup("redis", "error")
			return nil, false
		}
		if rec.NotFound {
			metrics.RecordCommunityCacheLookup("redis", "hit_negative")
			r.storeExtMemory(asn, externalCacheEntry{
				notFound:  true,
				expiresAt: time.Now().Add(r.opts.WellKnownHTTP.NegativeTTL),
			})
			return nil, true
		}
		if rec.Document != nil {
			cd, err := CompileDocument(rec.Document, CompileOptions{
				SourceKind:  rec.SourceKind,
				SourceURI:   rec.SourceURI,
				ExpectedASN: asn,
			})
			if err == nil {
				metrics.RecordCommunityCacheLookup("redis", "hit_positive")
				r.storeExtMemory(asn, externalCacheEntry{
					compiled:  cd,
					expiresAt: time.Now().Add(r.opts.WellKnownHTTP.CacheTTL),
				})
				return cd, true
			}
			metrics.RecordCommunityCacheLookup("redis", "error")
		}
	}
	return nil, false
}

func (r *Resolver) storeExtMemory(asn uint32, entry externalCacheEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.extCache) >= defaultMaxExternalASNs {
		now := time.Now()
		for k, v := range r.extCache {
			if now.After(v.expiresAt) {
				delete(r.extCache, k)
				metrics.RecordCommunityCacheEviction("expired")
			}
		}
		if len(r.extCache) >= defaultMaxExternalASNs {
			// Evict one arbitrary entry to enforce bound.
			for k := range r.extCache {
				delete(r.extCache, k)
				metrics.RecordCommunityCacheEviction("capacity")
				break
			}
		}
	}
	r.extCache[asn] = entry
}

func (r *Resolver) triggerBackgroundFetch(asn uint32) {
	if r.fetchSem != nil {
		select {
		case r.fetchSem <- struct{}{}:
		default:
			metrics.RecordCommunityExternalFetch("background_gate", "dropped_semaphore", 0, false)
			return
		}
	}
	r.inflightMu.Lock()
	if _, running := r.inflight[asn]; running {
		r.inflightMu.Unlock()
		if r.fetchSem != nil {
			<-r.fetchSem
		}
		metrics.RecordCommunityExternalFetch("background_gate", "deduplicated", 0, false)
		return
	}
	ch := make(chan struct{})
	r.inflight[asn] = ch
	r.inflightMu.Unlock()

	go func() {
		if r.fetchSem != nil {
			defer func() { <-r.fetchSem }()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		r.doFetchExternal(ctx, asn, ch)
	}()
}

func (r *Resolver) fetchExternalSync(ctx context.Context, asn uint32) *CompiledDocument {
	r.inflightMu.Lock()
	if ch, running := r.inflight[asn]; running {
		r.inflightMu.Unlock()
		metrics.RecordCommunityExternalFetch("background_gate", "deduplicated", 0, false)
		select {
		case <-ch:
		case <-ctx.Done():
			return nil
		}
		cd, _ := r.lookupExternalCached(ctx, asn)
		return cd
	}
	ch := make(chan struct{})
	r.inflight[asn] = ch
	r.inflightMu.Unlock()

	return r.doFetchExternal(ctx, asn, ch)
}

func (r *Resolver) doFetchExternal(ctx context.Context, asn uint32, done chan struct{}) *CompiledDocument {
	defer func() {
		r.inflightMu.Lock()
		delete(r.inflight, asn)
		r.inflightMu.Unlock()
		close(done)
	}()

	// Re-check cache in case another goroutine finished just before us.
	if cd, hit := r.lookupExternalCached(ctx, asn); hit {
		return cd
	}

	// 1. RPKI CDR URLs (higher precedence than HTTP /.well-known/).
	if r.opts.RPKICDR.Enabled {
		r.mu.RLock()
		cdrURLs := append([]string(nil), r.cdrIndex[asn]...)
		r.mu.RUnlock()
		for _, u := range cdrURLs {
			fetchStart := time.Now()
			doc, err := r.fetcher.FetchDocument(ctx, u, asn)
			fetchDur := time.Since(fetchStart)
			if err != nil {
				metrics.RecordCommunityExternalFetch("rpki_cdr", "error", fetchDur, true)
				r.log.Debug("RPKI CDR fetch failed",
					slog.Uint64("asn", uint64(asn)),
					slog.String("url", u),
					slog.Any("err", err))
				continue
			}
			cd, err := CompileDocument(doc, CompileOptions{
				SourceKind:  pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_RPKI_CDR,
				SourceURI:   firstNonEmpty(doc.URI, u),
				ExpectedASN: asn,
			})
			if err == nil {
				metrics.RecordCommunityExternalFetch("rpki_cdr", "ok", fetchDur, true)
				r.cacheExternalSuccess(ctx, asn, cd, doc)
				return cd
			}
			metrics.RecordCommunityExternalFetch("rpki_cdr", "compile_error", fetchDur, true)
		}
	}

	// 2. HTTP /.well-known/bgp-communities.json discovery.
	if r.opts.WellKnownHTTP.Enabled {
		urls := ResolveWellKnownURLs(ctx, r.fetcher, asn, r.opts.WellKnownHTTP.Domains, r.opts.WellKnownHTTP.Resolver)
		for _, u := range urls {
			fetchStart := time.Now()
			doc, err := r.fetcher.FetchDocument(ctx, u, asn)
			fetchDur := time.Since(fetchStart)
			if err != nil {
				metrics.RecordCommunityExternalFetch("well_known_http", "error", fetchDur, true)
				r.log.Debug("well-known community fetch failed",
					slog.Uint64("asn", uint64(asn)),
					slog.String("url", u),
					slog.Any("err", err))
				continue
			}
			cd, err := CompileDocument(doc, CompileOptions{
				SourceKind:  pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN_URI,
				SourceURI:   firstNonEmpty(doc.URI, u),
				ExpectedASN: asn,
			})
			if err == nil {
				metrics.RecordCommunityExternalFetch("well_known_http", "ok", fetchDur, true)
				r.cacheExternalSuccess(ctx, asn, cd, doc)
				return cd
			}
			metrics.RecordCommunityExternalFetch("well_known_http", "compile_error", fetchDur, true)
		}
	}

	negSource := "well_known_http"
	if !r.opts.WellKnownHTTP.Enabled && r.opts.RPKICDR.Enabled {
		negSource = "rpki_cdr"
	}
	metrics.RecordCommunityExternalFetch(negSource, "negative_cached", 0, false)
	r.cacheExternalNegative(ctx, asn)
	return nil
}

func (r *Resolver) cacheExternalSuccess(ctx context.Context, asn uint32, cd *CompiledDocument, doc *Document) {
	ttl := r.opts.WellKnownHTTP.CacheTTL
	r.storeExtMemory(asn, externalCacheEntry{
		compiled:  cd,
		expiresAt: time.Now().Add(ttl),
	})
	if r.redis != nil {
		payload, err := json.Marshal(redisExternalRecord{
			SourceKind: cd.SourceKind,
			SourceURI:  cd.SourceURI,
			Document:   doc,
		})
		if err == nil {
			_ = r.redis.Set(ctx, redisCommKeyPrefix+itoaUint32(asn), payload, ttl).Err()
		}
	}
}

func (r *Resolver) cacheExternalNegative(ctx context.Context, asn uint32) {
	ttl := r.opts.WellKnownHTTP.NegativeTTL
	r.storeExtMemory(asn, externalCacheEntry{
		notFound:  true,
		expiresAt: time.Now().Add(ttl),
	})
	if r.redis != nil {
		payload, err := json.Marshal(redisExternalRecord{NotFound: true})
		if err == nil {
			_ = r.redis.Set(ctx, redisCommKeyPrefix+itoaUint32(asn), payload, ttl).Err()
		}
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
