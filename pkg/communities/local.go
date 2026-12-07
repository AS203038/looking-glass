package communities

import (
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/AS203038/looking-glass/pkg/metrics"
	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

// LocalEntry pairs a compiled local repository document with its source file path.
type LocalEntry struct {
	Path     string
	Compiled *CompiledDocument
}

// LoadLocalRepository loads all *.yaml, *.yml, and *.json files from localDir
// (lexicographically) followed by any explicit files, returning compiled documents
// and logging per-file parse errors without failing the entire repository.
func LoadLocalRepository(localDir string, files []string, log *slog.Logger) []LocalEntry {
	entries, _ := loadLocalRepositoryWithStats(localDir, files, log)
	return entries
}

func loadLocalRepositoryWithStats(localDir string, files []string, log *slog.Logger) ([]LocalEntry, int) {
	var paths []string
	seen := make(map[string]struct{})
	errCount := 0

	if strings.TrimSpace(localDir) != "" {
		entries, err := os.ReadDir(localDir)
		if err != nil {
			errCount++
			metrics.RecordCommunityReloadError("local", "read")
			if log != nil {
				log.Warn("failed to read local communities directory",
					slog.String("dir", localDir),
					slog.Any("err", err))
			}
		} else {
			var names []string
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				ext := strings.ToLower(filepath.Ext(e.Name()))
				if ext == ".yaml" || ext == ".yml" || ext == ".json" {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			for _, name := range names {
				p := filepath.Join(localDir, name)
				abs, _ := filepath.Abs(p)
				if abs == "" {
					abs = p
				}
				if _, ok := seen[abs]; !ok {
					seen[abs] = struct{}{}
					paths = append(paths, p)
				}
			}
		}
	}

	for _, f := range files {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		abs, _ := filepath.Abs(f)
		if abs == "" {
			abs = f
		}
		if _, ok := seen[abs]; !ok {
			seen[abs] = struct{}{}
			paths = append(paths, f)
		}
	}

	out := make([]LocalEntry, 0, len(paths))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			errCount++
			metrics.RecordCommunityReloadError("local", "read")
			if log != nil {
				log.Warn("failed to read local community file",
					slog.String("file", p),
					slog.Any("err", err))
			}
			continue
		}
		doc, err := ParseDocument(data)
		if err != nil {
			errCount++
			metrics.RecordCommunityReloadError("local", "parse")
			if log != nil {
				log.Warn("failed to parse local community file",
					slog.String("file", p),
					slog.Any("err", err))
			}
			continue
		}
		compiled, err := CompileDocument(doc, CompileOptions{
			SourceKind: pb.CommunitySourceKind_COMMUNITY_SOURCE_KIND_LOCAL,
			SourceURI:  doc.URI,
		})
		if err != nil {
			errCount++
			metrics.RecordCommunityReloadError("local", "compile")
			if log != nil {
				log.Warn("failed to compile local community file",
					slog.String("file", p),
					slog.Any("err", err))
			}
			continue
		}
		out = append(out, LocalEntry{
			Path:     p,
			Compiled: compiled,
		})
	}
	return out, errCount
}
