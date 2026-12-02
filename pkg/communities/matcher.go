package communities

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

const maxPatternLength = 4095

// ParsedCommunity is a validated, canonicalized standard or large BGP community.
type ParsedCommunity struct {
	Raw         string
	Type        pb.CommunityType
	Global      uint32
	Local1      uint32
	Local2      uint32
	IsWellKnown bool
}

// ParseRawCommunity parses and canonicalizes a standard ("ASN:VAL") or large ("GA:LD1:LD2") community.
func ParseRawCommunity(raw string) (ParsedCommunity, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ParsedCommunity{}, false
	}
	parts := strings.Split(s, ":")
	switch len(parts) {
	case 2:
		ga, err1 := strconv.ParseUint(parts[0], 10, 16)
		la, err2 := strconv.ParseUint(parts[1], 10, 16)
		if err1 != nil || err2 != nil {
			return ParsedCommunity{}, false
		}
		canon := strconv.FormatUint(ga, 10) + ":" + strconv.FormatUint(la, 10)
		return ParsedCommunity{
			Raw:         canon,
			Type:        pb.CommunityType_COMMUNITY_TYPE_REGULAR,
			Global:      uint32(ga),
			Local1:      uint32(la),
			IsWellKnown: ga == 65535,
		}, true
	case 3:
		ga, err1 := strconv.ParseUint(parts[0], 10, 32)
		ld1, err2 := strconv.ParseUint(parts[1], 10, 32)
		ld2, err3 := strconv.ParseUint(parts[2], 10, 32)
		if err1 != nil || err2 != nil || err3 != nil {
			return ParsedCommunity{}, false
		}
		canon := strconv.FormatUint(ga, 10) + ":" + strconv.FormatUint(ld1, 10) + ":" + strconv.FormatUint(ld2, 10)
		return ParsedCommunity{
			Raw:    canon,
			Type:   pb.CommunityType_COMMUNITY_TYPE_LARGE,
			Global: uint32(ga),
			Local1: uint32(ld1),
			Local2: uint32(ld2),
		}, true
	default:
		return ParsedCommunity{}, false
	}
}

// IsPrivateASN reports whether asn falls in RFC 6996 private-use or reserved ranges.
func IsPrivateASN(asn uint32) bool {
	if asn == 0 || asn == 65535 || asn == 4294967295 {
		return true
	}
	if asn >= 64512 && asn <= 65534 {
		return true
	}
	if asn >= 4200000000 && asn <= 4294967294 {
		return true
	}
	return false
}

// CompiledDocument is a pre-compiled draft-10 community definition set ready for fast matching.
type CompiledDocument struct {
	Doc        *Document
	SourceKind pb.CommunitySourceKind
	SourceURI  string
	OwnerOrg   string
	Regular    []compiledRegularRule
	Large      []compiledLargeRule
	byGlobalR  map[uint32][]int
	byGlobalL  map[uint32][]int
}

type compiledField struct {
	Name        string
	Length      uint8
	Pattern     string
	Description string
	IsDynamic   bool
	Re          *regexp.Regexp
}

type compiledLocalAdmin struct {
	Format     string
	BitWidth   int
	Fields     []compiledField
	HasLengths bool
	CombinedRe *regexp.Regexp
}

type compiledRegularRule struct {
	Name        string
	Category    pb.CommunityCategory
	Description string
	GlobalAdmin uint32
	LocalAdmin  compiledLocalAdmin
}

type compiledLargeRule struct {
	Name           string
	Category       pb.CommunityCategory
	Description    string
	GlobalAdmin    uint32
	LocalDataPart1 compiledLocalAdmin
	LocalDataPart2 compiledLocalAdmin
}

// CompileOptions configures compilation constraints for a Document.
type CompileOptions struct {
	SourceKind  pb.CommunitySourceKind
	SourceURI   string
	ExpectedASN uint32 // If non-zero, only rules matching ExpectedASN are kept.
}

// CompileDocument compiles a parsed Document into a fast matcher.
func CompileDocument(doc *Document, opts CompileOptions) (*CompiledDocument, error) {
	if doc == nil {
		return nil, fmt.Errorf("cannot compile nil document")
	}
	uri := strings.TrimSpace(doc.URI)
	if opts.SourceURI != "" {
		uri = opts.SourceURI
	}
	cd := &CompiledDocument{
		Doc:        doc,
		SourceKind: opts.SourceKind,
		SourceURI:  uri,
		OwnerOrg:   primaryOrg(doc),
		byGlobalR:  make(map[uint32][]int),
		byGlobalL:  make(map[uint32][]int),
	}

	external := opts.SourceKind == pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_RPKI_CDR ||
		opts.SourceKind == pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN_URI

	for _, r := range doc.Regular {
		if opts.ExpectedASN != 0 && r.GlobalAdmin != opts.ExpectedASN {
			continue
		}
		if external && IsPrivateASN(r.GlobalAdmin) {
			continue
		}
		if r.GlobalAdmin > 65535 {
			// RFC 1997 standard community Global Administrator is 16-bit.
			continue
		}
		la, err := compileLocalAdmin(r.LocalAdmin, 16)
		if err != nil {
			continue
		}
		idx := len(cd.Regular)
		cd.Regular = append(cd.Regular, compiledRegularRule{
			Name:        strings.TrimSpace(r.Name),
			Category:    toProtoCategory(r.Category),
			Description: strings.TrimSpace(r.Description),
			GlobalAdmin: r.GlobalAdmin,
			LocalAdmin:  la,
		})
		cd.byGlobalR[r.GlobalAdmin] = append(cd.byGlobalR[r.GlobalAdmin], idx)
	}

	for _, l := range doc.Large {
		if opts.ExpectedASN != 0 && l.GlobalAdmin != opts.ExpectedASN {
			continue
		}
		if external && IsPrivateASN(l.GlobalAdmin) {
			continue
		}
		ld1, err := compileLocalAdmin(l.LocalDataPart1, 32)
		if err != nil {
			continue
		}
		ld2, err := compileLocalAdmin(l.LocalDataPart2, 32)
		if err != nil {
			continue
		}
		idx := len(cd.Large)
		cd.Large = append(cd.Large, compiledLargeRule{
			Name:           strings.TrimSpace(l.Name),
			Category:       toProtoCategory(l.Category),
			Description:    strings.TrimSpace(l.Description),
			GlobalAdmin:    l.GlobalAdmin,
			LocalDataPart1: ld1,
			LocalDataPart2: ld2,
		})
		cd.byGlobalL[l.GlobalAdmin] = append(cd.byGlobalL[l.GlobalAdmin], idx)
	}

	return cd, nil
}

func compileLocalAdmin(la LocalAdmin, bitWidth int) (compiledLocalAdmin, error) {
	out := compiledLocalAdmin{
		Format:   normalizeFormat(la.Format),
		BitWidth: bitWidth,
		Fields:   make([]compiledField, 0, len(la.Field)),
	}
	if len(la.Field) == 0 {
		return out, nil
	}

	var anyLength bool
	for _, f := range la.Field {
		if f.Length > 0 {
			anyLength = true
		}
		pat := strings.TrimSpace(f.Pattern)
		if pat == "" {
			pat = ".*"
		}
		if len(pat) > maxPatternLength {
			return out, fmt.Errorf("field %q pattern exceeds %d bytes", f.Name, maxPatternLength)
		}
		re, err := compilePOSIXAnchored(pat)
		if err != nil {
			return out, fmt.Errorf("field %q invalid POSIX pattern %q: %w", f.Name, pat, err)
		}
		desc := strings.TrimSpace(f.Description)
		out.Fields = append(out.Fields, compiledField{
			Name:        strings.TrimSpace(f.Name),
			Length:      f.Length,
			Pattern:     pat,
			Description: desc,
			IsDynamic:   desc == "*",
			Re:          re,
		})
	}
	out.HasLengths = anyLength

	if !anyLength && len(out.Fields) > 1 {
		var b strings.Builder
		b.WriteByte('^')
		for _, f := range out.Fields {
			inner := stripAnchors(f.Pattern)
			b.WriteByte('(')
			b.WriteString(inner)
			b.WriteByte(')')
		}
		b.WriteByte('$')
		re, err := regexp.CompilePOSIX(b.String())
		if err != nil {
			return out, fmt.Errorf("combined field pattern invalid: %w", err)
		}
		out.CombinedRe = re
	}

	return out, nil
}

func compilePOSIXAnchored(pattern string) (*regexp.Regexp, error) {
	inner := stripAnchors(pattern)
	return regexp.CompilePOSIX("^(" + inner + ")$")
}

func stripAnchors(pattern string) string {
	s := strings.TrimPrefix(pattern, "^")
	s = strings.TrimSuffix(s, "$")
	if s == "" {
		return ".*"
	}
	return s
}

// Match attempts to decode pc against this compiled document in published order.
func (cd *CompiledDocument) Match(pc ParsedCommunity) (*pb.BGPCommunityMeta, bool) {
	if cd == nil {
		return nil, false
	}
	switch pc.Type {
	case pb.CommunityType_COMMUNITY_TYPE_REGULAR:
		for _, idx := range cd.byGlobalR[pc.Global] {
			rule := cd.Regular[idx]
			fields, ok := rule.LocalAdmin.matchValue(pc.Local1)
			if !ok {
				continue
			}
			return cd.buildMeta(pc, rule.Name, rule.Category, rule.Description, rule.GlobalAdmin, fields), true
		}
	case pb.CommunityType_COMMUNITY_TYPE_LARGE:
		for _, idx := range cd.byGlobalL[pc.Global] {
			rule := cd.Large[idx]
			f1, ok1 := rule.LocalDataPart1.matchValue(pc.Local1)
			if !ok1 {
				continue
			}
			f2, ok2 := rule.LocalDataPart2.matchValue(pc.Local2)
			if !ok2 {
				continue
			}
			fields := make([]decodedField, 0, len(f1)+len(f2))
			fields = append(fields, f1...)
			fields = append(fields, f2...)
			return cd.buildMeta(pc, rule.Name, rule.Category, rule.Description, rule.GlobalAdmin, fields), true
		}
	}
	return nil, false
}

type decodedField struct {
	name      string
	rawValue  string
	desc      string
	isDynamic bool
}

func (la compiledLocalAdmin) matchValue(val uint32) ([]decodedField, bool) {
	if len(la.Fields) == 0 {
		return nil, true
	}

	var repr string
	if la.Format == FormatBinary {
		repr = fmt.Sprintf("%0*b", la.BitWidth, val)
	} else {
		repr = strconv.FormatUint(uint64(val), 10)
	}

	// Single field without explicit length consumes the entire string.
	if len(la.Fields) == 1 && la.Fields[0].Length == 0 {
		f := la.Fields[0]
		if !f.Re.MatchString(repr) {
			return nil, false
		}
		return []decodedField{makeDecodedField(f, repr)}, true
	}

	// Multiple fields without explicit lengths use combined capture groups.
	if !la.HasLengths && la.CombinedRe != nil {
		matches := la.CombinedRe.FindStringSubmatch(repr)
		if len(matches) != len(la.Fields)+1 {
			return nil, false
		}
		out := make([]decodedField, 0, len(la.Fields))
		for i, f := range la.Fields {
			out = append(out, makeDecodedField(f, matches[i+1]))
		}
		return out, true
	}

	// Explicit lengths: slice sequentially across repr.
	out := make([]decodedField, 0, len(la.Fields))
	pos := 0
	for i, f := range la.Fields {
		var seg string
		if f.Length == 0 {
			if i != len(la.Fields)-1 {
				return nil, false
			}
			seg = repr[pos:]
			pos = len(repr)
		} else {
			end := pos + int(f.Length)
			if end > len(repr) {
				return nil, false
			}
			seg = repr[pos:end]
			pos = end
		}
		if !f.Re.MatchString(seg) {
			return nil, false
		}
		out = append(out, makeDecodedField(f, seg))
	}
	if pos != len(repr) {
		return nil, false
	}
	return out, true
}

func makeDecodedField(f compiledField, rawSlice string) decodedField {
	desc := f.Description
	if f.IsDynamic {
		desc = rawSlice
	}
	return decodedField{
		name:      f.Name,
		rawValue:  rawSlice,
		desc:      desc,
		isDynamic: f.IsDynamic,
	}
}

func (cd *CompiledDocument) buildMeta(
	pc ParsedCommunity,
	name string,
	category pb.CommunityCategory,
	description string,
	ownerASN uint32,
	fields []decodedField,
) *pb.BGPCommunityMeta {
	if cd.Doc != nil && cd.Doc.AutonomousSystemID != 0 {
		ownerASN = cd.Doc.AutonomousSystemID
	}
	pbFields := make([]*pb.BGPCommunityField, 0, len(fields))
	for _, f := range fields {
		pbFields = append(pbFields, &pb.BGPCommunityField{
			Name:        f.name,
			RawValue:    f.rawValue,
			Description: f.desc,
		})
	}

	return &pb.BGPCommunityMeta{
		Raw:          pc.Raw,
		Name:         name,
		DisplayLabel: synthesizeDisplayLabel(cd.SourceKind, name, fields),
		Category:     category,
		Description:  description,
		Fields:       pbFields,
		OwnerAsn:     ownerASN,
		OwnerOrg:     cd.OwnerOrg,
		SourceUri:    cd.SourceURI,
		SourceKind:   cd.SourceKind,
		Type:         pc.Type,
	}
}

func synthesizeDisplayLabel(sourceKind pb.CommunitySourceKind, name string, fields []decodedField) string {
	if sourceKind == pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN && name != "" {
		return name
	}

	var statics []string
	var dynamics []string
	for _, f := range fields {
		if f.desc == "" {
			continue
		}
		if f.isDynamic {
			dynamics = append(dynamics, f.desc)
		} else {
			statics = append(statics, f.desc)
		}
	}

	var label string
	switch {
	case len(statics) > 0 && len(dynamics) > 0:
		label = strings.Join(statics, " · ") + ": " + strings.Join(dynamics, ", ")
	case len(statics) > 0:
		label = strings.Join(statics, " · ")
	case len(dynamics) > 0 && name != "":
		label = name + ": " + strings.Join(dynamics, ", ")
	case name != "":
		label = name
	default:
		return ""
	}

	return truncateRunes(label, 56)
}

func truncateRunes(s string, max int) string {
	if max <= 1 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max-1]) + "…"
}

// CatalogEntries produces searchable definition entries for CommandDock autocomplete.
func (cd *CompiledDocument) CatalogEntries() []*pb.CommunityDefinitionEntry {
	if cd == nil {
		return nil
	}
	entries := make([]*pb.CommunityDefinitionEntry, 0, len(cd.Regular)+len(cd.Large))
	ownerASN := uint32(0)
	if cd.Doc != nil {
		ownerASN = cd.Doc.AutonomousSystemID
	}

	for _, r := range cd.Regular {
		ex, exact := localAdminExample(r.LocalAdmin)
		asn := r.GlobalAdmin
		if ownerASN != 0 && asn == 0 {
			asn = ownerASN
		}
		entries = append(entries, &pb.CommunityDefinitionEntry{
			Name:           r.Name,
			DisplayLabel:   catalogLabel(cd.SourceKind, r.Name, r.LocalAdmin),
			PatternExample: fmt.Sprintf("%d:%s", r.GlobalAdmin, ex),
			Exact:          exact,
			Category:       r.Category,
			Description:    r.Description,
			OwnerAsn:       asn,
			OwnerOrg:       cd.OwnerOrg,
			SourceKind:     cd.SourceKind,
			Type:           pb.CommunityType_COMMUNITY_TYPE_REGULAR,
		})
	}

	for _, l := range cd.Large {
		ex1, exact1 := localAdminExample(l.LocalDataPart1)
		ex2, exact2 := localAdminExample(l.LocalDataPart2)
		asn := l.GlobalAdmin
		if ownerASN != 0 && asn == 0 {
			asn = ownerASN
		}
		entries = append(entries, &pb.CommunityDefinitionEntry{
			Name:           l.Name,
			DisplayLabel:   catalogLabel(cd.SourceKind, l.Name, l.LocalDataPart1, l.LocalDataPart2),
			PatternExample: fmt.Sprintf("%d:%s:%s", l.GlobalAdmin, ex1, ex2),
			Exact:          exact1 && exact2,
			Category:       l.Category,
			Description:    l.Description,
			OwnerAsn:       asn,
			OwnerOrg:       cd.OwnerOrg,
			SourceKind:     cd.SourceKind,
			Type:           pb.CommunityType_COMMUNITY_TYPE_LARGE,
		})
	}

	return entries
}

var literalDigitsRe = regexp.MustCompile(`^[0-9]+$`)

func localAdminExample(la compiledLocalAdmin) (string, bool) {
	if len(la.Fields) == 0 {
		return "*", false
	}
	var b strings.Builder
	exact := la.Format != FormatBinary
	for _, f := range la.Fields {
		inner := stripAnchors(f.Pattern)
		if la.Format != FormatBinary && literalDigitsRe.MatchString(inner) {
			b.WriteString(inner)
			continue
		}
		exact = false
		label := f.Name
		if label == "" {
			label = "VALUE"
		}
		b.WriteByte('<')
		b.WriteString(label)
		b.WriteByte('>')
	}
	return b.String(), exact
}

func catalogLabel(sourceKind pb.CommunitySourceKind, name string, parts ...compiledLocalAdmin) string {
	if sourceKind == pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_WELL_KNOWN && name != "" {
		return name
	}
	var statics []string
	for _, p := range parts {
		for _, f := range p.Fields {
			if f.Description != "" && !f.IsDynamic {
				statics = append(statics, f.Description)
			}
		}
	}
	if len(statics) > 0 {
		return truncateRunes(strings.Join(statics, " · "), 56)
	}
	return name
}
