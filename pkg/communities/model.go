// Package communities implements draft-ietf-grow-yang-bgp-communities-10
// parsing, matching, discovery (local YAML/JSON, IANA well-known, RPKI CDR,
// and HTTP /.well-known/), and RFC 7951 publishing for BGP communities.
package communities

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	yaml "gopkg.in/yaml.v2"
)

// Category constants defined in ietf-bgp-communities.
const (
	CategoryInformational = "informational"
	CategoryAction        = "action"
)

// Format constants for local-admin / local-data-part representation.
const (
	FormatDecimal = "decimal"
	FormatBinary  = "binary"
)

// Document models the `bgp-communities` container from draft-ietf-grow-yang-bgp-communities-10.
type Document struct {
	Serial             uint32              `json:"serial,omitempty" yaml:"serial,omitempty"`
	AutonomousSystemID uint32              `json:"autonomous-system-id,omitempty" yaml:"autonomous-system-id,omitempty"`
	URI                string              `json:"uri,omitempty" yaml:"uri,omitempty"`
	Description        string              `json:"description,omitempty" yaml:"description,omitempty"`
	ContactURL         string              `json:"contact-url,omitempty" yaml:"contact-url,omitempty"`
	Contact            []Contact           `json:"contact,omitempty" yaml:"contact,omitempty"`
	Regular            []RegularCommunity  `json:"regular,omitempty" yaml:"regular,omitempty"`
	Extended           []ExtendedCommunity `json:"extended,omitempty" yaml:"extended,omitempty"`
	Large              []LargeCommunity    `json:"large,omitempty" yaml:"large,omitempty"`
}

// Contact models an entry in the `contact` list.
type Contact struct {
	EmailAddress       string `json:"email-address" yaml:"email-address"`
	Name               string `json:"name,omitempty" yaml:"name,omitempty"`
	Role               string `json:"role,omitempty" yaml:"role,omitempty"`
	Organization       string `json:"organization,omitempty" yaml:"organization,omitempty"`
	OrganizationalUnit string `json:"organizational-unit,omitempty" yaml:"organizational-unit,omitempty"`
}

// RegularCommunity models an entry in the `regular` community list.
type RegularCommunity struct {
	Name        string     `json:"name" yaml:"name"`
	Category    string     `json:"category,omitempty" yaml:"category,omitempty"`
	Description string     `json:"description,omitempty" yaml:"description,omitempty"`
	GlobalAdmin uint32     `json:"global-admin" yaml:"global-admin"`
	LocalAdmin  LocalAdmin `json:"local-admin" yaml:"local-admin"`
}

// ExtendedCommunity models an entry in the `extended` community list for schema parity and publishing.
type ExtendedCommunity struct {
	Name            string     `json:"name" yaml:"name"`
	Category        string     `json:"category,omitempty" yaml:"category,omitempty"`
	Description     string     `json:"description,omitempty" yaml:"description,omitempty"`
	Type            uint8      `json:"type,omitempty" yaml:"type,omitempty"`
	SubType         uint8      `json:"sub-type,omitempty" yaml:"sub-type,omitempty"`
	GlobalAdmin     string     `json:"global-admin,omitempty" yaml:"global-admin,omitempty"`
	GlobalAdminAS2  uint32     `json:"global-admin-as2,omitempty" yaml:"global-admin-as2,omitempty"`
	GlobalAdminAS4  uint32     `json:"global-admin-as4,omitempty" yaml:"global-admin-as4,omitempty"`
	GlobalAdminIPv4 string     `json:"global-admin-ipv4,omitempty" yaml:"global-admin-ipv4,omitempty"`
	LocalAdmin      LocalAdmin `json:"local-admin,omitempty" yaml:"local-admin,omitempty"`
}

// LargeCommunity models an entry in the `large` community list (RFC 8092).
type LargeCommunity struct {
	Name           string     `json:"name" yaml:"name"`
	Category       string     `json:"category,omitempty" yaml:"category,omitempty"`
	Description    string     `json:"description,omitempty" yaml:"description,omitempty"`
	GlobalAdmin    uint32     `json:"global-admin" yaml:"global-admin"`
	LocalDataPart1 LocalAdmin `json:"local-data-part-1" yaml:"local-data-part-1"`
	LocalDataPart2 LocalAdmin `json:"local-data-part-2" yaml:"local-data-part-2"`
}

// LocalAdmin models the `local-admin-fields` grouping (`format` and ordered `field` list).
type LocalAdmin struct {
	Format string  `json:"format,omitempty" yaml:"format,omitempty"`
	Field  []Field `json:"field,omitempty" yaml:"field,omitempty"`
}

// Field models a single sub-field inside `local-admin`, `local-data-part-1`, or `local-data-part-2`.
type Field struct {
	Name        string `json:"name" yaml:"name"`
	Length      uint8  `json:"length,omitempty" yaml:"length,omitempty"`
	Pattern     string `json:"pattern" yaml:"pattern"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// rfc7951Envelope wraps a Document in the RFC 7951 module-qualified root object.
type rfc7951Envelope struct {
	IETF *Document `json:"ietf-bgp-communities:bgp-communities,omitempty" yaml:"ietf-bgp-communities:bgp-communities,omitempty"`
	Bare *Document `json:"bgp-communities,omitempty" yaml:"bgp-communities,omitempty"`
}

// ParseDocument parses a draft-ietf-grow-yang-bgp-communities-10 document from
// RFC 7951 JSON, bare JSON, or YAML (wrapped or top-level).
func ParseDocument(data []byte) (*Document, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("empty community definition document")
	}

	if trimmed[0] == '{' {
		var env rfc7951Envelope
		if err := json.Unmarshal(trimmed, &env); err != nil {
			return nil, fmt.Errorf("parse community JSON: %w", err)
		}
		if env.IETF != nil {
			return normalizeDoc(env.IETF), nil
		}
		if env.Bare != nil {
			return normalizeDoc(env.Bare), nil
		}
		var doc Document
		if err := json.Unmarshal(trimmed, &doc); err != nil {
			return nil, fmt.Errorf("parse community JSON document: %w", err)
		}
		return normalizeDoc(&doc), nil
	}

	var env rfc7951Envelope
	if err := yaml.Unmarshal(trimmed, &env); err != nil {
		return nil, fmt.Errorf("parse community YAML: %w", err)
	}
	if env.IETF != nil {
		return normalizeDoc(env.IETF), nil
	}
	if env.Bare != nil {
		return normalizeDoc(env.Bare), nil
	}

	var doc Document
	if err := yaml.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("parse community YAML document: %w", err)
	}
	return normalizeDoc(&doc), nil
}

// MarshalRFC7951 serializes doc in canonical RFC 7951 JSON format.
func MarshalRFC7951(doc *Document) ([]byte, error) {
	if doc == nil {
		return nil, errors.New("cannot marshal nil community document")
	}
	payload := struct {
		Root *Document `json:"ietf-bgp-communities:bgp-communities"`
	}{Root: doc}
	return json.MarshalIndent(payload, "", "  ")
}

func normalizeDoc(doc *Document) *Document {
	if doc == nil {
		return nil
	}
	for i := range doc.Regular {
		doc.Regular[i].Category = strings.ToLower(strings.TrimSpace(doc.Regular[i].Category))
		doc.Regular[i].LocalAdmin.Format = normalizeFormat(doc.Regular[i].LocalAdmin.Format)
	}
	for i := range doc.Large {
		doc.Large[i].Category = strings.ToLower(strings.TrimSpace(doc.Large[i].Category))
		doc.Large[i].LocalDataPart1.Format = normalizeFormat(doc.Large[i].LocalDataPart1.Format)
		doc.Large[i].LocalDataPart2.Format = normalizeFormat(doc.Large[i].LocalDataPart2.Format)
	}
	return doc
}

func normalizeFormat(f string) string {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case FormatBinary:
		return FormatBinary
	default:
		return FormatDecimal
	}
}

func toProtoCategory(cat string) pb.CommunityCategory {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case CategoryInformational:
		return pb.CommunityCategory_COMMUNITY_CATEGORY_INFORMATIONAL
	case CategoryAction:
		return pb.CommunityCategory_COMMUNITY_CATEGORY_ACTION
	default:
		return pb.CommunityCategory_COMMUNITY_CATEGORY_UNSPECIFIED
	}
}

func primaryOrg(doc *Document) string {
	for _, c := range doc.Contact {
		if org := strings.TrimSpace(c.Organization); org != "" {
			return org
		}
		if name := strings.TrimSpace(c.Name); name != "" {
			return name
		}
	}
	return ""
}
