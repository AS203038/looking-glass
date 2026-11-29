package parse

import (
	"regexp"
	"strconv"
	"strings"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

var (
	probeASBlockRE  = regexp.MustCompile(`\[AS\s+([^\]]+)\]`)
	probeSingleASRE = regexp.MustCompile(`^\s*(\d+)\s*$`)
	rfcMPLSBlockRE  = regexp.MustCompile(`(?i)<MPLS:\s*([^>]*)>`)
	ciscoMPLSRE     = regexp.MustCompile(`(?i)\[MPLS:\s*Labels?\s+([0-9/]+)([^\]]*)\]`)
	ciscoMPLSExpRE  = regexp.MustCompile(`(?i)\bExp\s+(\d+)`)
	ciscoMPLSTTLRE  = regexp.MustCompile(`(?i)\bTTL\s+(\d+)`)
)

// parseProbeMeta extracts a single unambiguous [AS <n>] ASN and any MPLS
// label stack entries (<MPLS:...> RFC 4950 or [MPLS: Label ...] Cisco style)
// from a traceroute probe decoration string.
func parseProbeMeta(meta string) (uint32, []*pb.MPLSLabel) {
	if meta == "" {
		return 0, nil
	}
	var asn uint32
	if m := probeASBlockRE.FindStringSubmatch(meta); len(m) == 2 {
		if single := probeSingleASRE.FindStringSubmatch(m[1]); len(single) == 2 {
			if v, err := strconv.ParseUint(single[1], 10, 32); err == nil {
				asn = uint32(v)
			}
		}
	}

	var labels []*pb.MPLSLabel
	for _, m := range rfcMPLSBlockRE.FindAllStringSubmatch(meta, -1) {
		for entry := range strings.SplitSeq(m[1], "/") {
			lbl := parseRFCMPLSEntry(entry)
			if lbl != nil {
				labels = append(labels, lbl)
			}
		}
	}
	for _, m := range ciscoMPLSRE.FindAllStringSubmatch(meta, -1) {
		var expVal, ttlVal uint32
		if em := ciscoMPLSExpRE.FindStringSubmatch(m[2]); len(em) == 2 {
			if v, err := strconv.ParseUint(em[1], 10, 32); err == nil {
				expVal = uint32(v)
			}
		}
		if tm := ciscoMPLSTTLRE.FindStringSubmatch(m[2]); len(tm) == 2 {
			if v, err := strconv.ParseUint(tm[1], 10, 32); err == nil {
				ttlVal = uint32(v)
			}
		}
		parts := strings.Split(m[1], "/")
		for i, raw := range parts {
			v, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 32)
			if err != nil {
				continue
			}
			labels = append(labels, &pb.MPLSLabel{
				Label:         uint32(v),
				Exp:           expVal,
				BottomOfStack: i == len(parts)-1,
				Ttl:           ttlVal,
			})
		}
	}
	return asn, labels
}

func parseRFCMPLSEntry(entry string) *pb.MPLSLabel {
	var lbl pb.MPLSLabel
	hasLabel := false
	for kv := range strings.SplitSeq(entry, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "L", "LABEL":
			if n, err := strconv.ParseUint(val, 10, 32); err == nil {
				lbl.Label = uint32(n)
				hasLabel = true
			}
		case "E", "EXP", "COS", "TC":
			if n, err := strconv.ParseUint(val, 10, 32); err == nil {
				lbl.Exp = uint32(n)
			}
		case "S", "BOS":
			lbl.BottomOfStack = val == "1" || strings.EqualFold(val, "true")
		case "T", "TTL":
			if n, err := strconv.ParseUint(val, 10, 32); err == nil {
				lbl.Ttl = uint32(n)
			}
		}
	}
	if !hasLabel {
		return nil
	}
	return &lbl
}

// parseProbeAnnotations extracts whitespace-separated ICMP flag tokens such as
// "!H", "!N", "!P", or "!X" from a probe fragment.
func parseProbeAnnotations(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, tok := range strings.Fields(s) {
		if strings.HasPrefix(tok, "!") && len(tok) > 1 {
			out = append(out, tok)
		}
	}
	return out
}

func cloneMPLSLabels(in []*pb.MPLSLabel) []*pb.MPLSLabel {
	if len(in) == 0 {
		return nil
	}
	out := make([]*pb.MPLSLabel, len(in))
	for i, l := range in {
		if l != nil {
			out[i] = &pb.MPLSLabel{
				Label:         l.Label,
				Exp:           l.Exp,
				BottomOfStack: l.BottomOfStack,
				Ttl:           l.Ttl,
			}
		}
	}
	return out
}
