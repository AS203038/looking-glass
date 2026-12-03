package parse

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

// TestRawParser verifies that [RawParser] always reports DISABLED
// with no payload, regardless of operation or input.
func TestRawParser(t *testing.T) {
	var p Parser = RawParser{}
	if p.Name() != "raw" {
		t.Fatalf("Name() = %q, want %q", p.Name(), "raw")
	}

	cases := []struct {
		name string
		op   Op
		raw  []byte
	}{
		{"ping empty", OpPing, nil},
		{"ping data", OpPing, []byte("64 bytes from 1.1.1.1: time=2.1 ms\n")},
		{"bgp.route empty", OpBGPRoute, []byte{}},
		{"bgp.summary data", OpBGPSummary, []byte("Neighbor V AS")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := p.Parse(tc.op, tc.raw, Config{})
			if r.Payload != nil {
				t.Errorf("Payload = %v, want nil", r.Payload)
			}
			if r.Kind != pb.ParserKind_PARSER_KIND_UNSPECIFIED {
				t.Errorf("Kind = %v, want UNSPECIFIED", r.Kind)
			}
			if r.Status != pb.ParseStatus_PARSE_STATUS_DISABLED {
				t.Errorf("Status = %v, want DISABLED", r.Status)
			}
		})
	}
}

// TestResultHelpers verifies the Kind/Status pairs returned by
// [Disabled], [Missing], [Failed], and [OK].
func TestResultHelpers(t *testing.T) {
	if r := Disabled(); r.Kind != pb.ParserKind_PARSER_KIND_UNSPECIFIED ||
		r.Status != pb.ParseStatus_PARSE_STATUS_DISABLED || r.Payload != nil {
		t.Errorf("Disabled() = %+v", r)
	}
	if r := Missing(pb.ParserKind_PARSER_KIND_TEXTFSM); r.Kind != pb.ParserKind_PARSER_KIND_TEXTFSM ||
		r.Status != pb.ParseStatus_PARSE_STATUS_TEMPLATE_MISSING || r.Payload != nil {
		t.Errorf("Missing() = %+v", r)
	}
	if r := Failed(pb.ParserKind_PARSER_KIND_NATIVE_JSON); r.Kind != pb.ParserKind_PARSER_KIND_NATIVE_JSON ||
		r.Status != pb.ParseStatus_PARSE_STATUS_PARSE_FAILED || r.Payload != nil {
		t.Errorf("Failed() = %+v", r)
	}
	payload := &pb.PingStats{PacketsSent: 5, PacketsReceived: 5}
	if r := OK(pb.ParserKind_PARSER_KIND_BUILTIN, payload); r.Kind != pb.ParserKind_PARSER_KIND_BUILTIN ||
		r.Status != pb.ParseStatus_PARSE_STATUS_OK || r.Payload != payload {
		t.Errorf("OK() = %+v", r)
	}
}

// TestReadTemplateBodyRejectsTraversal verifies path traversal and path separators
// in TextFSM template names are rejected even when ROUTER_DIR is configured.
func TestReadTemplateBodyRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	secretPath := filepath.Join(dir, "secret.textfsm")
	if err := os.WriteFile(secretPath, []byte("Value FOO (.*)\nStart\n  ^${FOO} -> Record\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROUTER_DIR", filepath.Join(dir, "routers"))

	for _, bad := range []string{"", "../secret", `..\secret`, "sub/tpl", "/etc/passwd"} {
		_, err := readTemplateBody(bad)
		if err == nil || !strings.Contains(err.Error(), "invalid template name") {
			t.Errorf("readTemplateBody(%q) err = %v, want invalid template name", bad, err)
		}
	}
}
