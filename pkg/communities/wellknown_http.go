package communities

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/AS203038/looking-glass/pkg/metrics"
)

const wellKnownCommunitiesPath = "/.well-known/bgp-communities.json"

// WellKnownResolver names the optional ASN-to-domain lookup backend.
const (
	ResolverNone      = "none"
	ResolverPeeringDB = "peeringdb"
	ResolverRDAP      = "rdap"
)

// ResolveWellKnownURLs returns candidate HTTPS URLs for an ASN's /.well-known/bgp-communities.json
// using explicit domain mappings and/or the configured resolver (peeringdb, rdap, none).
func ResolveWellKnownURLs(
	ctx context.Context,
	fetcher *Fetcher,
	asn uint32,
	domains map[uint32]string,
	resolver string,
) []string {
	if asn == 0 || IsPrivateASN(asn) {
		return nil
	}

	var urls []string
	seen := make(map[string]struct{})
	addCandidate := func(raw string) {
		u := normalizeWellKnownURL(raw, fetcher != nil && fetcher.allowInsecureForTests)
		if u == "" {
			return
		}
		if _, ok := seen[u]; ok {
			return
		}
		seen[u] = struct{}{}
		urls = append(urls, u)
	}

	if host, ok := domains[asn]; ok {
		addCandidate(host)
	}

	if len(urls) == 0 && fetcher != nil {
		switch strings.ToLower(strings.TrimSpace(resolver)) {
		case ResolverPeeringDB:
			if site := lookupPeeringDBWebsite(ctx, fetcher, asn); site != "" {
				addCandidate(site)
			}
		case ResolverRDAP:
			if site := lookupRDAPWebsite(ctx, fetcher, asn); site != "" {
				addCandidate(site)
			}
		}
	}

	return urls
}

func normalizeWellKnownURL(raw string, allowHTTP bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	if !allowHTTP && !strings.EqualFold(u.Scheme, "https") {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = wellKnownCommunitiesPath
	} else if !strings.HasSuffix(u.Path, ".json") {
		u.Path = strings.TrimRight(u.Path, "/") + wellKnownCommunitiesPath
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func lookupPeeringDBWebsite(ctx context.Context, fetcher *Fetcher, asn uint32) string {
	endpoint := fmt.Sprintf("https://www.peeringdb.com/api/net?asn=%d", asn)
	body, err := fetcher.FetchBytes(ctx, endpoint)
	if err != nil {
		metrics.RecordCommunityResolverLookup("peeringdb", "error")
		return ""
	}
	var payload struct {
		Data []struct {
			Website string `json:"website"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		metrics.RecordCommunityResolverLookup("peeringdb", "error")
		return ""
	}
	if len(payload.Data) == 0 {
		metrics.RecordCommunityResolverLookup("peeringdb", "not_found")
		return ""
	}
	site := strings.TrimSpace(payload.Data[0].Website)
	if site == "" {
		metrics.RecordCommunityResolverLookup("peeringdb", "not_found")
	} else {
		metrics.RecordCommunityResolverLookup("peeringdb", "found")
	}
	return site
}

func lookupRDAPWebsite(ctx context.Context, fetcher *Fetcher, asn uint32) string {
	endpoints := []string{
		fmt.Sprintf("https://rdap.db.ripe.net/autnum/%d", asn),
		fmt.Sprintf("https://rdap.arin.net/registry/autnum/%d", asn),
	}
	hadErr := false
	for _, ep := range endpoints {
		body, err := fetcher.FetchBytes(ctx, ep)
		if err != nil {
			hadErr = true
			continue
		}
		var payload struct {
			Links []struct {
				Rel  string `json:"rel"`
				Href string `json:"href"`
			} `json:"links"`
			Entities []struct {
				VCardArray []any `json:"vcardArray"`
			} `json:"entities"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			hadErr = true
			continue
		}
		for _, ent := range payload.Entities {
			if site := extractURLFromVCard(ent.VCardArray); site != "" {
				metrics.RecordCommunityResolverLookup("rdap", "found")
				return site
			}
		}
	}
	if hadErr {
		metrics.RecordCommunityResolverLookup("rdap", "error")
	} else {
		metrics.RecordCommunityResolverLookup("rdap", "not_found")
	}
	return ""
}

func extractURLFromVCard(vcard []any) string {
	if len(vcard) < 2 {
		return ""
	}
	props, ok := vcard[1].([]any)
	if !ok {
		return ""
	}
	for _, item := range props {
		arr, ok := item.([]any)
		if !ok || len(arr) < 4 {
			continue
		}
		name, _ := arr[0].(string)
		if strings.EqualFold(name, "url") {
			if val, ok := arr[3].(string); ok && val != "" {
				return val
			}
		}
	}
	return ""
}
