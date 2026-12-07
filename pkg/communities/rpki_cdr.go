package communities

import (
	"context"
	"encoding/asn1"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/AS203038/looking-glass/pkg/metrics"
)

// CDRRecord represents a single Community Definition Reference entry
// mapping an AS number to its published definition URI.
type CDRRecord struct {
	ASN          uint32
	YANGRevision string
	Location     string
}

// LoadCDRIndex loads RPKI CDR records from a local JSON feed file, an HTTP(S)
// RP JSON feed URL, and/or a directory of DER/CMS .cdr files.
func LoadCDRIndex(ctx context.Context, fetcher *Fetcher, feedFile, feedURL, cdrDir string, log *slog.Logger) map[uint32][]string {
	index, _ := loadCDRIndexWithStats(ctx, fetcher, feedFile, feedURL, cdrDir, log)
	return index
}

func loadCDRIndexWithStats(ctx context.Context, fetcher *Fetcher, feedFile, feedURL, cdrDir string, log *slog.Logger) (map[uint32][]string, int) {
	index := make(map[uint32][]string)
	seen := make(map[uint32]map[string]struct{})
	allowInsecure := fetcher != nil && fetcher.allowInsecureForTests
	errCount := 0

	addRecord := func(rec CDRRecord) {
		if rec.ASN == 0 || IsPrivateASN(rec.ASN) {
			return
		}
		loc := strings.TrimSpace(rec.Location)
		u, err := url.Parse(loc)
		if err != nil || u.Hostname() == "" {
			return
		}
		if !allowInsecure && !strings.EqualFold(u.Scheme, "https") {
			return
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return
		}
		if seen[rec.ASN] == nil {
			seen[rec.ASN] = make(map[string]struct{})
		}
		if _, dup := seen[rec.ASN][loc]; dup {
			return
		}
		seen[rec.ASN][loc] = struct{}{}
		index[rec.ASN] = append(index[rec.ASN], loc)
	}

	if strings.TrimSpace(feedFile) != "" {
		data, err := os.ReadFile(feedFile)
		if err != nil {
			errCount++
			metrics.RecordCommunityReloadError("rpki_cdr", "read")
			if log != nil {
				log.Warn("failed to read RPKI CDR feed file",
					slog.String("file", feedFile),
					slog.Any("err", err))
			}
		} else {
			recs, err := ParseCDRFeedJSON(data)
			if err != nil {
				errCount++
				metrics.RecordCommunityReloadError("rpki_cdr", "parse")
				if log != nil {
					log.Warn("failed to parse RPKI CDR feed file",
						slog.String("file", feedFile),
						slog.Any("err", err))
				}
			} else {
				for _, r := range recs {
					addRecord(r)
				}
			}
		}
	}

	if strings.TrimSpace(feedURL) != "" && fetcher != nil {
		data, err := fetcher.FetchBytes(ctx, feedURL)
		if err != nil {
			errCount++
			metrics.RecordCommunityReloadError("rpki_cdr", "fetch")
			if log != nil {
				log.Warn("failed to fetch RPKI CDR feed URL",
					slog.String("url", feedURL),
					slog.Any("err", err))
			}
		} else {
			recs, err := ParseCDRFeedJSON(data)
			if err != nil {
				errCount++
				metrics.RecordCommunityReloadError("rpki_cdr", "parse")
				if log != nil {
					log.Warn("failed to parse RPKI CDR feed response",
						slog.String("url", feedURL),
						slog.Any("err", err))
				}
			} else {
				for _, r := range recs {
					addRecord(r)
				}
			}
		}
	}

	if strings.TrimSpace(cdrDir) != "" {
		err := filepath.WalkDir(cdrDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".cdr") {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				errCount++
				metrics.RecordCommunityReloadError("rpki_cdr", "read")
				if log != nil {
					log.Warn("failed to read .cdr file",
						slog.String("file", path),
						slog.Any("err", err))
				}
				return nil
			}
			rec, err := ParseCDRBinary(raw)
			if err != nil {
				errCount++
				metrics.RecordCommunityReloadError("rpki_cdr", "parse")
				if log != nil {
					log.Warn("failed to parse .cdr file",
						slog.String("file", path),
						slog.Any("err", err))
				}
				return nil
			}
			addRecord(rec)
			return nil
		})
		if err != nil {
			errCount++
			metrics.RecordCommunityReloadError("rpki_cdr", "walk")
			if log != nil {
				log.Warn("failed to walk RPKI CDR directory",
					slog.String("dir", cdrDir),
					slog.Any("err", err))
			}
		}
	}

	return index, errCount
}

type jsonCDREntry struct {
	ASN          uint32 `json:"asn"`
	ASIDAlt      uint32 `json:"asID"`
	ASIDSnake    uint32 `json:"as_id"`
	Location     string `json:"location"`
	URIAlt       string `json:"uri"`
	YANGRevision string `json:"yang_revision"`
	YANGRevCamel string `json:"yangRevision"`
}

func (e jsonCDREntry) toRecord() CDRRecord {
	asn := e.ASN
	if asn == 0 {
		asn = e.ASIDAlt
	}
	if asn == 0 {
		asn = e.ASIDSnake
	}
	loc := e.Location
	if loc == "" {
		loc = e.URIAlt
	}
	rev := e.YANGRevision
	if rev == "" {
		rev = e.YANGRevCamel
	}
	return CDRRecord{
		ASN:          asn,
		YANGRevision: rev,
		Location:     loc,
	}
}

// ParseCDRFeedJSON parses a Relying Party CDR export in {"cdrs": [...]} or [...] JSON form.
func ParseCDRFeedJSON(data []byte) ([]CDRRecord, error) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, errors.New("empty CDR feed")
	}

	var entries []jsonCDREntry
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
			return nil, fmt.Errorf("parse CDR array: %w", err)
		}
	} else {
		var wrapper struct {
			CDRs []jsonCDREntry `json:"cdrs"`
		}
		if err := json.Unmarshal([]byte(trimmed), &wrapper); err != nil {
			return nil, fmt.Errorf("parse CDR object: %w", err)
		}
		entries = wrapper.CDRs
	}

	out := make([]CDRRecord, 0, len(entries))
	for _, e := range entries {
		rec := e.toRecord()
		if rec.ASN > 0 && rec.Location != "" {
			out = append(out, rec)
		}
	}
	return out, nil
}

type cmsContentInfo struct {
	ContentType asn1.ObjectIdentifier
	Content     asn1.RawValue `asn1:"explicit,tag:0"`
}

type cmsSignedData struct {
	Version          int
	DigestAlgorithms asn1.RawValue
	EncapContentInfo cmsEncapContentInfo
	Rest             []asn1.RawValue `asn1:"optional"`
}

type cmsEncapContentInfo struct {
	EContentType asn1.ObjectIdentifier
	EContent     []byte `asn1:"explicit,optional,tag:0"`
}

type asn1CDRContent struct {
	Version      int `asn1:"optional,explicit,tag:0,default:0"`
	ASID         int64
	YANGRevision string `asn1:"ia5"`
	Location     string `asn1:"ia5"`
}

// ParseCDRBinary extracts a CommunityDefinitionReference from a CMS SignedData .cdr
// object (draft-ietf-grow-yang-bgp-communities-10 Section 8.1) or bare DER sequence.
func ParseCDRBinary(data []byte) (CDRRecord, error) {
	if len(data) == 0 {
		return CDRRecord{}, errors.New("empty .cdr payload")
	}

	// Try CMS ContentInfo -> SignedData -> EncapContentInfo first.
	var ci cmsContentInfo
	if rest, err := asn1.Unmarshal(data, &ci); err == nil && len(rest) == 0 && len(ci.Content.Bytes) > 0 {
		var sd cmsSignedData
		if _, err := asn1.Unmarshal(ci.Content.Bytes, &sd); err == nil && len(sd.EncapContentInfo.EContent) > 0 {
			if rec, err := parseCDRContent(sd.EncapContentInfo.EContent); err == nil {
				return rec, nil
			}
		}
	}

	// Fallback: bare DER CommunityDefinitionReference sequence.
	return parseCDRContent(data)
}

func parseCDRContent(der []byte) (CDRRecord, error) {
	var c asn1CDRContent
	if _, err := asn1.Unmarshal(der, &c); err != nil {
		return CDRRecord{}, fmt.Errorf("invalid CDR ASN.1 sequence: %w", err)
	}
	if c.Version != 0 {
		return CDRRecord{}, fmt.Errorf("unsupported CDR version %d", c.Version)
	}
	if c.ASID <= 0 || c.ASID > 0xFFFFFFFF {
		return CDRRecord{}, fmt.Errorf("invalid CDR asID %d", c.ASID)
	}
	if strings.TrimSpace(c.Location) == "" {
		return CDRRecord{}, errors.New("CDR location is empty")
	}
	return CDRRecord{
		ASN:          uint32(c.ASID),
		YANGRevision: c.YANGRevision,
		Location:     c.Location,
	}, nil
}
