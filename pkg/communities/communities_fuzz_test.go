package communities

import (
	"context"
	"testing"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

func FuzzParseDocument(f *testing.F) {
	f.Add([]byte(appendixA1JSON))
	f.Add([]byte("autonomous-system-id: 65000\nregular:\n  - name: test\n    global-admin: 65000\n    local-admin:\n      field:\n        - name: x\n          pattern: '.*'\n          description: '*'\n"))
	f.Add([]byte("{}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		doc, err := ParseDocument(data)
		if err != nil || doc == nil {
			return
		}
		cd, err := CompileDocument(doc, CompileOptions{
			SourceKind: pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_LOCAL,
		})
		if err != nil {
			return
		}
		if pc, ok := ParseRawCommunity("65000:100"); ok {
			cd.Match(pc)
		}
		_ = cd.CatalogEntries()
	})
}

func FuzzDecodeCommunity(f *testing.F) {
	f.Add("65535:666")
	f.Add("65535:65281")
	f.Add("203038:100:200")
	f.Add("not:a:community")
	f.Add("")

	r := NewResolver(DefaultOptions(), nil)
	f.Fuzz(func(t *testing.T, raw string) {
		_, _ = r.Decode(context.Background(), raw)
	})
}
