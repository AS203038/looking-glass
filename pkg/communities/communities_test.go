package communities

import (
	"context"
	"encoding/asn1"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

const appendixA1JSON = `{
  "ietf-bgp-communities:bgp-communities": {
    "autonomous-system-id": 64497,
    "serial": 2023080101,
    "uri": "https://example.net/peering/communities",
    "description": "BGP Community example for ASN-Based Selective NO_EXPORT",
    "contact": [
      {
        "email-address": "noc@example.net",
        "name": "Example.net contact",
        "role": "Administrative contact",
        "organization": "Example.net",
        "organizational-unit": "NOC"
      }
    ],
    "large": [
      {
        "name": "RFC8195-NOEXPORT-ASN",
        "category": "action",
        "description": "Do not export route to ASN",
        "global-admin": 64497,
        "local-data-part-1": {
          "field": [
            {
              "name": "Function",
              "pattern": "4",
              "description": "ASN-No-Export"
            }
          ]
        },
        "local-data-part-2": {
          "field": [
            {
              "name": "ASN",
              "pattern": ".*",
              "description": "*"
            }
          ]
        }
      }
    ]
  }
}`

func TestParseAndDecodeAppendixA1(t *testing.T) {
	doc, err := ParseDocument([]byte(appendixA1JSON))
	if err != nil {
		t.Fatalf("ParseDocument: %v", err)
	}
	if doc.AutonomousSystemID != 64497 || doc.Serial != 2023080101 {
		t.Fatalf("unexpected header metadata: %+v", doc)
	}
	cd, err := CompileDocument(doc, CompileOptions{
		SourceKind: pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_LOCAL,
	})
	if err != nil {
		t.Fatalf("CompileDocument: %v", err)
	}

	pc, ok := ParseRawCommunity("64497:4:64496")
	if !ok {
		t.Fatal("ParseRawCommunity failed")
	}
	meta, matched := cd.Match(pc)
	if !matched {
		t.Fatal("expected 64497:4:64496 to match")
	}
	if meta.DisplayLabel != "ASN-No-Export: 64496" {
		t.Errorf("DisplayLabel = %q, want %q", meta.DisplayLabel, "ASN-No-Export: 64496")
	}
	if meta.Category != pb.CommunityCategory_COMMUNITY_CATEGORY_ACTION {
		t.Errorf("Category = %v, want ACTION", meta.Category)
	}
	if meta.OwnerAsn != 64497 || meta.OwnerOrg != "Example.net" {
		t.Errorf("owner mismatch: asn=%d org=%q", meta.OwnerAsn, meta.OwnerOrg)
	}
	if len(meta.Fields) != 2 || meta.Fields[0].Description != "ASN-No-Export" || meta.Fields[1].Description != "64496" {
		t.Errorf("unexpected fields: %+v", meta.Fields)
	}

	// Non-matching function code
	pcNoMatch, _ := ParseRawCommunity("64497:5:64496")
	if _, matched := cd.Match(pcNoMatch); matched {
		t.Fatal("expected 64497:5:64496 not to match")
	}
}

func TestLocalYAMLPrecedenceAndBinaryFields(t *testing.T) {
	dir := t.TempDir()
	yamlDoc := `
autonomous-system-id: 65001
uri: "https://noc.internal.example/communities"
description: "Internal lab communities"
contact:
  - email-address: "noc@internal.example"
    organization: "Internal Lab"
regular:
  - name: "SPECIFIC-123"
    category: "informational"
    description: "Exact match takes precedence over range"
    global-admin: 65001
    local-admin:
      field:
        - name: "Code"
          pattern: "123"
          description: "Frankfurt IX"
  - name: "RANGE-1XX"
    category: "informational"
    description: "Covering range"
    global-admin: 65001
    local-admin:
      field:
        - name: "Prefix"
          length: 1
          pattern: "1"
          description: "Region-1"
        - name: "Site"
          length: 2
          pattern: "[0-9]{2}"
          description: "*"
  - name: "BIN-FLAGS"
    category: "action"
    description: "Binary bitfield community"
    global-admin: 65002
    local-admin:
      format: binary
      field:
        - name: "Action"
          length: 8
          pattern: "00000001"
          description: "Prepend"
        - name: "Count"
          length: 8
          pattern: "[01]{8}"
          description: "*"
`
	if err := os.WriteFile(filepath.Join(dir, "01-lab.yaml"), []byte(yamlDoc), 0o600); err != nil {
		t.Fatal(err)
	}

	r := NewResolver(Options{
		Enabled:       true,
		LocalDir:      dir,
		WellKnownIANA: true,
	}, nil)

	// 1. First-match wins: 65001:123 matches SPECIFIC-123, not RANGE-1XX.
	m, ok := r.Decode(context.Background(), "65001:123")
	if !ok || m.Name != "SPECIFIC-123" || m.DisplayLabel != "Frankfurt IX" {
		t.Fatalf("expected SPECIFIC-123 for 65001:123, got ok=%v meta=%+v", ok, m)
	}
	if m.SourceKind != pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_LOCAL {
		t.Errorf("SourceKind = %v, want LOCAL", m.SourceKind)
	}

	// 2. Multi-field length slicing: 65001:145 matches RANGE-1XX.
	m2, ok := r.Decode(context.Background(), "65001:145")
	if !ok || m2.Name != "RANGE-1XX" || m2.DisplayLabel != "Region-1: 45" {
		t.Fatalf("expected RANGE-1XX for 65001:145, got ok=%v meta=%+v", ok, m2)
	}

	// 3. Binary format: 65002:258 -> 0x0102 -> 00000001 + 00000010.
	m3, ok := r.Decode(context.Background(), "65002:258")
	if !ok || m3.Name != "BIN-FLAGS" {
		t.Fatalf("expected BIN-FLAGS for 65002:258, got ok=%v meta=%+v", ok, m3)
	}
	if len(m3.Fields) != 2 || m3.Fields[0].RawValue != "00000001" || m3.Fields[1].RawValue != "00000010" {
		t.Errorf("unexpected binary fields: %+v", m3.Fields)
	}

	// 4. Built-in IANA well-known communities.
	for raw, want := range map[string]string{
		"65535:666":   "BLACKHOLE",
		"65535:65281": "NO_EXPORT",
		"65535:0":     "GRACEFUL_SHUTDOWN",
	} {
		wm, ok := r.Decode(context.Background(), raw)
		if !ok || wm.DisplayLabel != want || wm.SourceKind != pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN {
			t.Errorf("IANA %s: ok=%v meta=%+v", raw, ok, wm)
		}
	}

	// 5. Unknown community returns false.
	if _, ok := r.Decode(context.Background(), "64499:999"); ok {
		t.Fatal("expected unknown community to return false")
	}
}

func TestPrivateASNBlockedFromExternalSources(t *testing.T) {
	privDocJSON := `{
	  "ietf-bgp-communities:bgp-communities": {
	    "autonomous-system-id": 65001,
	    "regular": [
	      { "name": "PRIV", "global-admin": 65001, "local-admin": { "field": [{ "name": "v", "pattern": "1", "description": "Priv" }] } }
	    ]
	  }
	}`
	doc, err := ParseDocument([]byte(privDocJSON))
	if err != nil {
		t.Fatal(err)
	}
	cd, err := CompileDocument(doc, CompileOptions{
		SourceKind: pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_RPKI_CDR,
	})
	if err != nil {
		t.Fatal(err)
	}
	pc, _ := ParseRawCommunity("65001:1")
	if _, matched := cd.Match(pc); matched {
		t.Fatal("expected external source not to match private ASN 65001")
	}
}

func TestRPKICDRFeedAndBinaryCMSParsing(t *testing.T) {
	// Build a genuine CMS SignedData .cdr DER payload with trailing signerInfos SET.
	cdrSeq := asn1CDRContent{
		Version:      0,
		ASID:         64497,
		YANGRevision: "2024-01-01",
		Location:     "https://example.net/.well-known/bgp-communities.json",
	}
	eContent, err := asn1.Marshal(cdrSeq)
	if err != nil {
		t.Fatal(err)
	}
	signedData := struct {
		Version          int
		DigestAlgorithms struct{} `asn1:"set"`
		EncapContentInfo struct {
			EContentType asn1.ObjectIdentifier
			EContent     []byte `asn1:"explicit,tag:0"`
		}
		SignerInfos struct{} `asn1:"set"`
	}{
		Version: 3,
		EncapContentInfo: struct {
			EContentType asn1.ObjectIdentifier
			EContent     []byte `asn1:"explicit,tag:0"`
		}{
			EContentType: asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 16, 1, 51},
			EContent:     eContent,
		},
	}
	sdBytes, err := asn1.Marshal(signedData)
	if err != nil {
		t.Fatal(err)
	}
	contentInfo := struct {
		ContentType asn1.ObjectIdentifier
		Content     asn1.RawValue `asn1:"explicit,tag:0"`
	}{
		ContentType: asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 7, 2},
		Content:     asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: sdBytes},
	}
	cmsDER, err := asn1.Marshal(contentInfo)
	if err != nil {
		t.Fatal(err)
	}

	rec, err := ParseCDRBinary(cmsDER)
	if err != nil {
		t.Fatalf("ParseCDRBinary: %v", err)
	}
	if rec.ASN != 64497 || rec.Location != "https://example.net/.well-known/bgp-communities.json" {
		t.Fatalf("unexpected CDR record: %+v", rec)
	}

	// Test directory + JSON feed loading together.
	dir := t.TempDir()
	cdrDir := filepath.Join(dir, "cdrs")
	if err := os.MkdirAll(cdrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cdrDir, "as64497.cdr"), cmsDER, 0o600); err != nil {
		t.Fatal(err)
	}
	feedPath := filepath.Join(dir, "feed.json")
	feedBody := `{"cdrs": [{"asn": 64498, "location": "https://as64498.example/comm.json"}, {"asn": 65001, "location": "https://priv.example/c.json"}, {"asn": 64499, "location": "http://insecure.example/c.json"}]}`
	if err := os.WriteFile(feedPath, []byte(feedBody), 0o600); err != nil {
		t.Fatal(err)
	}

	idx := LoadCDRIndex(context.Background(), NewFetcher(time.Second), feedPath, "", cdrDir, nil)
	if len(idx[64497]) != 1 || idx[64497][0] != "https://example.net/.well-known/bgp-communities.json" {
		t.Errorf("missing CDR dir entry: %+v", idx)
	}
	if len(idx[64498]) != 1 || idx[64498][0] != "https://as64498.example/comm.json" {
		t.Errorf("missing JSON feed entry: %+v", idx)
	}
	if _, hasPriv := idx[65001]; hasPriv {
		t.Errorf("private ASN should be rejected from CDR index")
	}
	if _, hasHTTP := idx[64499]; hasHTTP {
		t.Errorf("non-https URI should be rejected from CDR index")
	}
}

func TestFetcherSecurityAndExternalCaching(t *testing.T) {
	// 1. Production fetcher blocks non-HTTPS and private/loopback IPs (SSRF).
	prod := NewFetcher(time.Second)
	if _, err := prod.FetchBytes(context.Background(), "http://example.net/c.json"); err == nil {
		t.Fatal("expected non-https URL to be rejected")
	}
	if _, err := prod.FetchBytes(context.Background(), "https://127.0.0.1/c.json"); err == nil {
		t.Fatal("expected loopback IP to be rejected by SSRF dialer")
	}
	if _, err := prod.FetchBytes(context.Background(), "https://10.0.0.1/c.json"); err == nil {
		t.Fatal("expected RFC1918 IP to be rejected by SSRF dialer")
	}

	// 2. Test server for size cap, ASN mismatch, well-known discovery, and negative caching.
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/.well-known/bgp-communities.json":
			w.Header().Set("Content-Type", "application/yang-data+json")
			_, _ = w.Write([]byte(appendixA1JSON))
		case "/oversized.json":
			_, _ = w.Write([]byte(strings.Repeat("a", 256)))
		case "/wrong-asn.json":
			_, _ = w.Write([]byte(`{"ietf-bgp-communities:bgp-communities":{"autonomous-system-id":64499}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tf := NewFetcher(time.Second)
	tf.allowInsecureForTests = true
	tf.MaxBytes = 128

	if _, err := tf.FetchBytes(context.Background(), srv.URL+"/oversized.json"); err == nil {
		t.Fatal("expected oversized response error")
	}
	tf.MaxBytes = defaultMaxBodyBytes
	if _, err := tf.FetchDocument(context.Background(), srv.URL+"/wrong-asn.json", 64497); err == nil {
		t.Fatal("expected ASN mismatch error")
	}

	// Integrate with Resolver well-known HTTP discovery.
	r := NewResolver(Options{
		Enabled:       true,
		WellKnownIANA: true,
		WellKnownHTTP: WellKnownHTTPOptions{
			Enabled:     true,
			Domains:     map[uint32]string{64497: srv.URL, 64498: srv.URL + "/missing.json"},
			CacheTTL:    time.Minute,
			NegativeTTL: time.Minute,
		},
	}, nil)
	r.fetcher.allowInsecureForTests = true

	// Sync decode hits well-known server and caches result.
	hitsBefore := hits
	m, ok := r.DecodeSync(context.Background(), "64497:4:64510")
	if !ok || m.DisplayLabel != "ASN-No-Export: 64510" || m.SourceKind != pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN_URI {
		t.Fatalf("expected well-known URI decode, got ok=%v meta=%+v", ok, m)
	}
	// Second decode hits cache (no extra HTTP call).
	_, _ = r.DecodeSync(context.Background(), "64497:4:64511")
	if hits != hitsBefore+1 {
		t.Errorf("expected exactly 1 HTTP request due to caching, got %d", hits-hitsBefore)
	}

	// Negative caching on 404.
	if _, ok := r.DecodeSync(context.Background(), "64498:1"); ok {
		t.Fatal("expected 404 ASN not to match")
	}
	hitsAfter404 := hits
	if _, ok := r.DecodeSync(context.Background(), "64498:2"); ok {
		t.Fatal("expected cached negative entry not to match")
	}
	if hits != hitsAfter404 {
		t.Errorf("expected negative cache hit to avoid repeat HTTP fetch")
	}
}

func TestPublishHandler(t *testing.T) {
	dir := t.TempDir()
	yamlDoc := `
autonomous-system-id: 203038
serial: 1
description: "AS203038 communities"
large:
  - name: "PEER-IX"
    category: "informational"
    global-admin: 203038
    local-data-part-1:
      field:
        - name: "Type"
          pattern: "1"
          description: "IX"
    local-data-part-2:
      field:
        - name: "IX"
          pattern: ".*"
          description: "*"
`
	if err := os.WriteFile(filepath.Join(dir, "as203038.yaml"), []byte(yamlDoc), 0o600); err != nil {
		t.Fatal(err)
	}

	r := NewResolver(Options{Enabled: true, LocalDir: dir}, nil)
	h := PublishHandler(r, PublishConfig{Enabled: true, ASN: 203038})

	req := httptest.NewRequest(http.MethodGet, "/.well-known/bgp-communities.json", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/yang-data+json") {
		t.Errorf("Content-Type = %q", ct)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag header")
	}
	var parsed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON body: %v", err)
	}
	if _, ok := parsed["ietf-bgp-communities:bgp-communities"]; !ok {
		t.Fatalf("missing RFC 7951 wrapper in published JSON: %s", rec.Body.String())
	}

	// Conditional GET returns 304 Not Modified.
	req304 := httptest.NewRequest(http.MethodGet, "/.well-known/bgp-communities.json", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := httptest.NewRecorder()
	h.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("conditional GET status = %d, want 304", rec304.Code)
	}
}

func TestFetcherBlocksExtendedNonPublicIPsAndNon443Ports(t *testing.T) {
	for _, raw := range []string{"100.64.0.1", "0.0.0.1", "240.0.0.1", "255.255.255.255", "64:ff9b::10.0.0.1"} {
		if !isBlockedIP(netip.MustParseAddr(raw)) {
			t.Errorf("isBlockedIP(%q) = false, want true", raw)
		}
	}
	prod := NewFetcher(time.Second)
	if _, err := prod.FetchBytes(context.Background(), "https://example.net:8443/.well-known/bgp-communities.json"); err == nil {
		t.Fatal("expected non-443 port to be rejected in production Fetcher")
	}
}

func TestListDefinitionsMergesLocalAndIANA(t *testing.T) {
	dir := t.TempDir()
	var sb strings.Builder
	sb.WriteString("autonomous-system-id: 65010\nregular:\n")
	for i := 1; i <= 250; i++ {
		fmt.Fprintf(&sb, "  - name: \"CUSTOM-%03d\"\n    category: \"informational\"\n    description: \"Custom rule %d\"\n    global-admin: 65010\n    local-admin:\n      field:\n        - name: \"Code\"\n          pattern: \"%d\"\n          description: \"Custom %d\"\n", i, i, i, i)
	}
	if err := os.WriteFile(filepath.Join(dir, "custom.yaml"), []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	r := NewResolver(Options{
		Enabled:       true,
		LocalDir:      dir,
		WellKnownIANA: true,
	}, nil)

	ianaCount := len(WellKnownIANADocument().CatalogEntries())
	countSources := func(entries []*pb.CommunityDefinitionEntry) (local, iana int) {
		for _, e := range entries {
			switch e.GetSourceKind() {
			case pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_LOCAL:
				local++
			case pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN:
				iana++
			}
		}
		return local, iana
	}

	// Default limit (50) preserves all IANA entries alongside local entries.
	defEntries := r.ListDefinitions("", 0)
	if len(defEntries) != 50 {
		t.Fatalf("ListDefinitions('', 0) len = %d, want 50", len(defEntries))
	}
	l50, i50 := countSources(defEntries)
	if l50 != 50-ianaCount || i50 != ianaCount {
		t.Errorf("limit 0 (50): local=%d iana=%d, want local=%d iana=%d", l50, i50, 50-ianaCount, ianaCount)
	}

	// Limit 200 includes all IANA entries merged with 185 local entries.
	entries200 := r.ListDefinitions("", 200)
	if len(entries200) != 200 {
		t.Fatalf("ListDefinitions('', 200) len = %d, want 200", len(entries200))
	}
	l200, i200 := countSources(entries200)
	if l200 != 200-ianaCount || i200 != ianaCount {
		t.Errorf("limit 200: local=%d iana=%d, want local=%d iana=%d", l200, i200, 200-ianaCount, ianaCount)
	}

	// Limit 1000 includes all 250 local entries AND all IANA entries.
	entries1000 := r.ListDefinitions("", 1000)
	if len(entries1000) != 250+ianaCount {
		t.Fatalf("ListDefinitions('', 1000) len = %d, want %d", len(entries1000), 250+ianaCount)
	}
	l1000, i1000 := countSources(entries1000)
	if l1000 != 250 || i1000 != ianaCount {
		t.Errorf("limit 1000: local=%d iana=%d, want local=250 iana=%d", l1000, i1000, ianaCount)
	}

	// Small limits reserve at most half for IANA when local entries exist, and never panic at 1.
	entries10 := r.ListDefinitions("", 10)
	l10, i10 := countSources(entries10)
	if len(entries10) != 10 || l10 != 5 || i10 != 5 {
		t.Errorf("limit 10: len=%d local=%d iana=%d, want 10/5/5", len(entries10), l10, i10)
	}
	entries1 := r.ListDefinitions("", 1)
	l1, i1 := countSources(entries1)
	if len(entries1) != 1 || l1 != 1 || i1 != 0 {
		t.Errorf("limit 1: len=%d local=%d iana=%d, want 1/1/0", len(entries1), l1, i1)
	}

	// Querying "rfc" matches built-in IANA entries.
	rfcEntries := r.ListDefinitions("rfc", 50)
	if len(rfcEntries) == 0 {
		t.Fatal("expected 'rfc' query to return IANA entries")
	}
	for _, e := range rfcEntries {
		if e.GetSourceKind() != pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN {
			t.Errorf("expected WELL_KNOWN entry for 'rfc' query, got %+v", e)
		}
	}

	// Local override for an exact IANA community (65535:666) deduplicates in favor of local.
	overrideDir := t.TempDir()
	overrideYAML := `
regular:
  - name: "LOCAL-BLACKHOLE"
    category: "action"
    description: "Custom blackhole override"
    global-admin: 65535
    local-admin:
      field:
        - name: "Value"
          pattern: "666"
          description: "Local Blackhole"
`
	if err := os.WriteFile(filepath.Join(overrideDir, "override.yaml"), []byte(overrideYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	rOverride := NewResolver(Options{
		Enabled:       true,
		LocalDir:      overrideDir,
		WellKnownIANA: true,
	}, nil)
	ovEntries := rOverride.ListDefinitions("", 100)
	var bhMatches []*pb.CommunityDefinitionEntry
	for _, e := range ovEntries {
		if e.GetPatternExample() == "65535:666" {
			bhMatches = append(bhMatches, e)
		}
	}
	if len(ovEntries) != ianaCount {
		t.Errorf("override catalog len = %d, want %d", len(ovEntries), ianaCount)
	}
	if len(bhMatches) != 1 || bhMatches[0].GetSourceKind() != pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_LOCAL || bhMatches[0].GetName() != "LOCAL-BLACKHOLE" {
		t.Errorf("expected single LOCAL override for 65535:666, got %+v", bhMatches)
	}
}

// TestResolverStats verifies nil-safe snapshot reporting across local, IANA, CDR, and external cache entries.
func TestResolverStats(t *testing.T) {
	var nilResolver *Resolver
	if got := nilResolver.Stats(); got.LocalDocuments != 0 || got.ExtCachePositive != 0 {
		t.Fatalf("nilResolver.Stats() = %+v, want zero value", got)
	}
	r := NewResolver(Options{Enabled: true, WellKnownIANA: true}, nil)
	r.mu.Lock()
	r.cdrIndex[64512] = []string{"https://example.net/.well-known/bgp-communities.json"}
	now := time.Now()
	r.extCache[64501] = externalCacheEntry{expiresAt: now.Add(time.Minute)}
	r.extCache[64502] = externalCacheEntry{notFound: true, expiresAt: now.Add(time.Minute)}
	r.extCache[64503] = externalCacheEntry{expiresAt: now.Add(-time.Minute)}
	r.mu.Unlock()

	snap := r.Stats()
	if snap.IANADocuments != 1 || snap.IANARules == 0 {
		t.Fatalf("unexpected IANA snapshot: %+v", snap)
	}
	if snap.CDRIndexASNs != 1 || snap.CDRIndexURLs != 1 {
		t.Fatalf("unexpected CDR snapshot: %+v", snap)
	}
	if snap.ExtCachePositive != 1 || snap.ExtCacheNegative != 1 || snap.ExtCacheExpired != 1 {
		t.Fatalf("unexpected ExtCache snapshot: %+v", snap)
	}
}
