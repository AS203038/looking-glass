package communities

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/AS203038/looking-glass/pkg/metrics"
)

// PublishConfig selects which local community definition document to publish
// at /.well-known/bgp-communities.json.
type PublishConfig struct {
	Enabled    bool
	SourceFile string
	ASN        uint32
}

// PublishHandler returns an HTTP handler serving the selected local community
// definition in RFC 7951 JSON (`application/yang-data+json`) with an ETag.
func PublishHandler(r *Resolver, cfg PublishConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			metrics.RecordCommunityPublishRequest(http.StatusMethodNotAllowed)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r == nil || !cfg.Enabled {
			metrics.RecordCommunityPublishRequest(http.StatusNotFound)
			http.NotFound(w, req)
			return
		}

		doc := selectPublishedDoc(r.LocalDocuments(), cfg)
		if doc == nil {
			metrics.RecordCommunityPublishRequest(http.StatusNotFound)
			http.NotFound(w, req)
			return
		}

		body, err := MarshalRFC7951(doc)
		if err != nil {
			metrics.RecordCommunityPublishRequest(http.StatusInternalServerError)
			http.Error(w, "failed to serialize community definitions", http.StatusInternalServerError)
			return
		}

		etag := fmt.Sprintf("\"%x\"", sha256.Sum256(body))
		w.Header().Set("Content-Type", "application/yang-data+json; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("ETag", etag)

		if req.Header.Get("If-None-Match") == etag {
			metrics.RecordCommunityPublishRequest(http.StatusNotModified)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if req.Method == http.MethodHead {
			metrics.RecordCommunityPublishRequest(http.StatusOK)
			w.WriteHeader(http.StatusOK)
			return
		}
		metrics.RecordCommunityPublishRequest(http.StatusOK)
		_, _ = w.Write(body)
	})
}

func selectPublishedDoc(entries []LocalEntry, cfg PublishConfig) *Document {
	if len(entries) == 0 {
		return nil
	}
	if sf := strings.TrimSpace(cfg.SourceFile); sf != "" {
		absTarget, _ := filepath.Abs(sf)
		for _, e := range entries {
			if e.Path == sf || (absTarget != "" && sameAbsPath(e.Path, absTarget)) || filepath.Base(e.Path) == sf {
				if e.Compiled != nil {
					return e.Compiled.Doc
				}
			}
		}
	}
	if cfg.ASN != 0 {
		for _, e := range entries {
			if e.Compiled != nil && e.Compiled.Doc != nil && e.Compiled.Doc.AutonomousSystemID == cfg.ASN {
				return e.Compiled.Doc
			}
		}
	}
	if entries[0].Compiled != nil {
		return entries[0].Compiled.Doc
	}
	return nil
}

func sameAbsPath(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	return errA == nil && errB == nil && absA == absB
}
