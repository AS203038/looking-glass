package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func setupUpdateTestEnv(t *testing.T) string {
	t.Helper()
	cacheHome := t.TempDir()
	homeDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)
	t.Setenv("HOME", homeDir)
	t.Setenv("LG_NO_UPDATE_CHECK", "")
	t.Setenv("CI", "")

	origVersion := Version
	origBaseURL := releaseBaseURL
	origClient := updateHTTPClient
	origNow := updateCheckNow
	origTTY := updateStderrIsTTY
	origGOOS := updateGOOS
	origGOARCH := updateGOARCH
	origResolveExe := resolveExecutablePath
	origOpts := *opts

	opts = &globalOpts{
		IndexURL: defaultIndexURL,
		Output:   "pretty",
		Timeout:  defaultTimeout,
	}

	t.Cleanup(func() {
		Version = origVersion
		releaseBaseURL = origBaseURL
		updateHTTPClient = origClient
		updateCheckNow = origNow
		updateStderrIsTTY = origTTY
		updateGOOS = origGOOS
		updateGOARCH = origGOARCH
		resolveExecutablePath = origResolveExe
		*opts = origOpts
	})

	return cacheHome
}

func makeTarGzBytes(t *testing.T, entries []struct {
	name string
	data []byte
	typ  byte
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0o755,
			Size:     int64(len(e.data)),
			Typeflag: typ,
		}
		if typ == tar.TypeSymlink {
			hdr.Linkname = "/etc/passwd"
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if len(e.data) > 0 && typ == tar.TypeReg {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatalf("write tar data: %v", err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

func makeZipBytes(t *testing.T, entries []struct {
	name string
	data []byte
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		fh := &zip.FileHeader{
			Name:   e.name,
			Method: zip.Deflate,
		}
		fh.SetMode(0o755)
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatalf("create zip header: %v", err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatalf("write zip data: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func captureStdoutErr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	var runErr error
	out := captureStdout(t, func() {
		runErr = fn()
	})
	return out, runErr
}

func TestSemverParsingAndComparison(t *testing.T) {
	valid := []string{
		"v1.2.3",
		"1.2.3",
		"v0.0.1",
		"v1.2.3-rc.1",
		"v1.2.3-alpha.1+build.42",
	}
	for _, v := range valid {
		if !isReleaseVersion(v) {
			t.Errorf("isReleaseVersion(%q) = false, want true", v)
		}
	}

	nonRelease := []string{
		"",
		"dev",
		"untracked",
		"ci-abc1234",
		"v1.2.3-dirty",
		"v1.2.3-4-gabcdef",
		"v1.2.3-4-gabcdef-dirty",
		"v1.2",
		"v1.2.3.4",
		"v1.-2.3",
		"v1.2.3-",
		"v1.2.3+",
	}
	for _, v := range nonRelease {
		if isReleaseVersion(v) {
			t.Errorf("isReleaseVersion(%q) = true, want false", v)
		}
	}

	newerCases := []struct {
		cur, lat string
		want     bool
	}{
		{"v1.0.0", "v1.0.1", true},
		{"1.0.0", "v1.1.0", true},
		{"v1.9.9", "v2.0.0", true},
		{"v1.2.0-rc.1", "v1.2.0", true},
		{"v1.2.0-alpha.1", "v1.2.0-alpha.2", true},
		{"v1.2.0-1", "v1.2.0-alpha", true},
		{"v1.2.0-rc.1", "v1.2.0-rc.1.1", true},
		{"v1.2.0", "v1.2.0", false},
		{"v1.2.1", "v1.2.0", false},
		{"v1.2.0", "v1.2.0-rc.1", false},
		{"dev", "v1.2.0", false},
		{"v1.2.0", "dev", false},
	}
	for _, tc := range newerCases {
		if got := isNewerVersion(tc.cur, tc.lat); got != tc.want {
			t.Errorf("isNewerVersion(%q, %q) = %v, want %v", tc.cur, tc.lat, got, tc.want)
		}
	}
}

func TestFetchLatestReleaseTag(t *testing.T) {
	setupUpdateTestEnv(t)

	t.Run("302 redirect", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/releases/latest" {
				w.Header().Set("Location", "https://github.com/AS203038/looking-glass/releases/tag/v1.4.2")
				w.WriteHeader(http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		releaseBaseURL = srv.URL + "/releases"
		tag, relURL, err := fetchLatestReleaseTag(context.Background())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if tag != "v1.4.2" {
			t.Fatalf("got tag %q, want v1.4.2", tag)
		}
		if relURL != srv.URL+"/releases/tag/v1.4.2" {
			t.Fatalf("got releaseURL %q", relURL)
		}
	})

	t.Run("405 HEAD falls back to GET", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Location", "/releases/tag/v2.0.0")
			w.WriteHeader(http.StatusFound)
		}))
		defer srv.Close()

		releaseBaseURL = srv.URL + "/releases"
		tag, _, err := fetchLatestReleaseTag(context.Background())
		if err != nil || tag != "v2.0.0" {
			t.Fatalf("got (%q, %v), want (v2.0.0, nil)", tag, err)
		}
	})

	t.Run("non-redirect errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		releaseBaseURL = srv.URL + "/releases"
		if _, _, err := fetchLatestReleaseTag(context.Background()); err == nil {
			t.Fatal("expected error on HTTP 200 without redirect")
		}
	})

	t.Run("malformed location errors", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "/releases/other/path")
			w.WriteHeader(http.StatusFound)
		}))
		defer srv.Close()

		releaseBaseURL = srv.URL + "/releases"
		if _, _, err := fetchLatestReleaseTag(context.Background()); err == nil {
			t.Fatal("expected error on malformed Location")
		}
	})
}

func TestParseChecksumFile(t *testing.T) {
	validHash := strings.Repeat("a", 64)
	data := []byte(fmt.Sprintf(`
# comment
%s  other-file.tar.gz
%s *./lg-cli-v1.0.0-linux-amd64.tar.gz
badhash  broken.tar.gz
`, strings.Repeat("b", 64), strings.ToUpper(validHash)))

	got, err := parseChecksumFile(data, "lg-cli-v1.0.0-linux-amd64.tar.gz")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != validHash {
		t.Fatalf("got %q, want %q", got, validHash)
	}

	if _, err := parseChecksumFile(data, "missing.tar.gz"); err == nil {
		t.Fatal("expected error for missing archive entry")
	}
	if _, err := parseChecksumFile(data, "broken.tar.gz"); err == nil {
		t.Fatal("expected error for malformed hash")
	}
}

func TestArchiveExtractionSecurityAndFormats(t *testing.T) {
	dir := t.TempDir()
	targetExe := filepath.Join(dir, "lg-cli")
	if err := os.WriteFile(targetExe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("tar.gz valid", func(t *testing.T) {
		archiveBytes := makeTarGzBytes(t, []struct {
			name string
			data []byte
			typ  byte
		}{
			{name: "LICENSE", data: []byte("gpl")},
			{name: "./lg-cli", data: []byte("new-binary-tar")},
		})
		archivePath := filepath.Join(dir, "valid.tar.gz")
		if err := os.WriteFile(archivePath, archiveBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		tmpPath, err := extractBinaryToTemp(archivePath, "lg-cli.tar.gz", "lg-cli", targetExe)
		if err != nil {
			t.Fatalf("extract tar.gz: %v", err)
		}
		defer os.Remove(tmpPath)
		got, _ := os.ReadFile(tmpPath)
		if string(got) != "new-binary-tar" {
			t.Fatalf("got %q, want new-binary-tar", string(got))
		}
	})

	t.Run("tar.gz rejects traversal and missing", func(t *testing.T) {
		archiveBytes := makeTarGzBytes(t, []struct {
			name string
			data []byte
			typ  byte
		}{
			{name: "../lg-cli", data: []byte("evil")},
		})
		archivePath := filepath.Join(dir, "traversal.tar.gz")
		if err := os.WriteFile(archivePath, archiveBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := extractBinaryToTemp(archivePath, "lg-cli.tar.gz", "lg-cli", targetExe); err == nil {
			t.Fatal("expected traversal archive to fail")
		}
	})

	t.Run("tar.gz rejects symlink", func(t *testing.T) {
		archiveBytes := makeTarGzBytes(t, []struct {
			name string
			data []byte
			typ  byte
		}{
			{name: "lg-cli", typ: tar.TypeSymlink},
		})
		archivePath := filepath.Join(dir, "symlink.tar.gz")
		if err := os.WriteFile(archivePath, archiveBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := extractBinaryToTemp(archivePath, "lg-cli.tar.gz", "lg-cli", targetExe); err == nil {
			t.Fatal("expected symlink entry to fail")
		}
	})

	t.Run("zip valid and traversal rejected", func(t *testing.T) {
		zipBytes := makeZipBytes(t, []struct {
			name string
			data []byte
		}{
			{name: "../lg-cli.exe", data: []byte("evil")},
			{name: "lg-cli.exe", data: []byte("new-binary-zip")},
		})
		zipPath := filepath.Join(dir, "valid.zip")
		if err := os.WriteFile(zipPath, zipBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		tmpPath, err := extractBinaryToTemp(zipPath, "lg-cli.zip", "lg-cli.exe", targetExe)
		if err != nil {
			t.Fatalf("extract zip: %v", err)
		}
		defer os.Remove(tmpPath)
		got, _ := os.ReadFile(tmpPath)
		if string(got) != "new-binary-zip" {
			t.Fatalf("got %q, want new-binary-zip", string(got))
		}
	})
}

func TestRunUpdateEndToEnd(t *testing.T) {
	setupUpdateTestEnv(t)

	updateGOOS = "linux"
	updateGOARCH = "amd64"
	archiveName := "lg-cli-v2.0.0-linux-amd64.tar.gz"
	newBinary := []byte("#!/bin/sh\necho v2.0.0\n")
	archiveBytes := makeTarGzBytes(t, []struct {
		name string
		data []byte
		typ  byte
	}{
		{name: "lg-cli", data: newBinary},
	})
	archiveHash := sha256Hex(archiveBytes)

	var badChecksum bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			w.Header().Set("Location", "/releases/tag/v2.0.0")
			w.WriteHeader(http.StatusFound)
		case "/releases/download/v2.0.0/checksums.txt":
			h := archiveHash
			if badChecksum {
				h = strings.Repeat("0", 64)
			}
			_, _ = fmt.Fprintf(w, "%s  %s\n", h, archiveName)
		case "/releases/download/v2.0.0/" + archiveName:
			_, _ = w.Write(archiveBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	releaseBaseURL = srv.URL + "/releases"

	t.Run("check mode json leaves binary intact and updates cache", func(t *testing.T) {
		Version = "v1.0.0"
		opts.Output = "json"
		out, err := captureStdoutErr(t, func() error {
			return runUpdate(context.Background(), updateOpts{Check: true})
		})
		if err != nil {
			t.Fatalf("check failed: %v", err)
		}
		var parsed updateOutput
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("decode json: %v\nout=%s", err, out)
		}
		if parsed.Current != "v1.0.0" || parsed.Target != "v2.0.0" || !parsed.UpdateAvailable || parsed.Updated {
			t.Fatalf("unexpected output: %+v", parsed)
		}
		st, err := readUpdateCheckCache()
		if err != nil || st.LatestVersion != "v2.0.0" {
			t.Fatalf("expected cached v2.0.0, got (%+v, %v)", st, err)
		}
	})

	t.Run("checksum mismatch aborts cleanly without touching binary", func(t *testing.T) {
		Version = "v1.0.0"
		opts.Output = "pretty"
		opts.Quiet = true
		badChecksum = true
		defer func() { badChecksum = false }()

		binDir := t.TempDir()
		binPath := filepath.Join(binDir, "lg-cli")
		if err := os.WriteFile(binPath, []byte("original"), 0o755); err != nil {
			t.Fatal(err)
		}
		resolveExecutablePath = func() (string, error) { return binPath, nil }

		if err := runUpdate(context.Background(), updateOpts{}); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
			t.Fatalf("expected checksum mismatch error, got %v", err)
		}
		got, _ := os.ReadFile(binPath)
		if string(got) != "original" {
			t.Fatalf("binary modified on checksum mismatch: %q", string(got))
		}
		entries, _ := os.ReadDir(binDir)
		if len(entries) != 1 {
			t.Fatalf("expected no leftover temp files in %s, got %d entries", binDir, len(entries))
		}
	})

	t.Run("full update swaps binary atomically", func(t *testing.T) {
		Version = "v1.0.0"
		opts.Output = "json"
		binDir := t.TempDir()
		binPath := filepath.Join(binDir, "lg-cli")
		if err := os.WriteFile(binPath, []byte("original"), 0o755); err != nil {
			t.Fatal(err)
		}
		resolveExecutablePath = func() (string, error) { return binPath, nil }

		out, err := captureStdoutErr(t, func() error {
			return runUpdate(context.Background(), updateOpts{})
		})
		if err != nil {
			t.Fatalf("update failed: %v", err)
		}
		var parsed updateOutput
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("decode json: %v", err)
		}
		if !parsed.Updated || parsed.Path != binPath {
			t.Fatalf("unexpected updateOutput: %+v", parsed)
		}
		got, err := os.ReadFile(binPath)
		if err != nil || !bytes.Equal(got, newBinary) {
			t.Fatalf("updated binary mismatch: err=%v got=%q", err, string(got))
		}
		info, _ := os.Stat(binPath)
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("expected executable bit set, mode=%v", info.Mode().Perm())
		}
	})

	t.Run("dev build guard and --force override", func(t *testing.T) {
		Version = "dev"
		opts.Output = "pretty"
		opts.Quiet = true
		binDir := t.TempDir()
		binPath := filepath.Join(binDir, "lg-cli")
		if err := os.WriteFile(binPath, []byte("devbin"), 0o755); err != nil {
			t.Fatal(err)
		}
		resolveExecutablePath = func() (string, error) { return binPath, nil }

		if err := runUpdate(context.Background(), updateOpts{}); err == nil {
			t.Fatal("expected error updating dev build without --force")
		}
		if _, err := captureStdoutErr(t, func() error {
			return runUpdate(context.Background(), updateOpts{Force: true})
		}); err != nil {
			t.Fatalf("expected --force to update dev build, got %v", err)
		}
		got, _ := os.ReadFile(binPath)
		if !bytes.Equal(got, newBinary) {
			t.Fatalf("expected updated binary, got %q", string(got))
		}
	})

	t.Run("managed paths and unwritable dir fail before download", func(t *testing.T) {
		Version = "v1.0.0"
		var downloads atomic.Int32
		noDownloadSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/releases/latest" {
				w.Header().Set("Location", "/releases/tag/v2.0.0")
				w.WriteHeader(http.StatusFound)
				return
			}
			downloads.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer noDownloadSrv.Close()
		releaseBaseURL = noDownloadSrv.URL + "/releases"

		resolveExecutablePath = func() (string, error) { return "/opt/homebrew/bin/lg-cli", nil }
		if err := runUpdate(context.Background(), updateOpts{}); err == nil || !strings.Contains(err.Error(), "Homebrew") {
			t.Fatalf("expected Homebrew guard error, got %v", err)
		}

		resolveExecutablePath = func() (string, error) { return "/nix/store/abc-lg-cli/bin/lg-cli", nil }
		if err := runUpdate(context.Background(), updateOpts{}); err == nil || !strings.Contains(err.Error(), "Nix") {
			t.Fatalf("expected Nix guard error, got %v", err)
		}

		if os.Geteuid() != 0 {
			roDir := t.TempDir()
			roBin := filepath.Join(roDir, "lg-cli")
			if err := os.WriteFile(roBin, []byte("x"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(roDir, 0o555); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chmod(roDir, 0o755) }()
			resolveExecutablePath = func() (string, error) { return roBin, nil }
			if err := runUpdate(context.Background(), updateOpts{}); err == nil || !strings.Contains(err.Error(), "cannot write") {
				t.Fatalf("expected unwritable dir error, got %v", err)
			}
		}

		if downloads.Load() != 0 {
			t.Fatalf("expected zero download requests on pre-flight failure, got %d", downloads.Load())
		}
	})
}

func TestPeriodicUpdateCheckAndSuppression(t *testing.T) {
	setupUpdateTestEnv(t)

	Version = "v1.0.0"
	updateStderrIsTTY = func() bool { return true }
	fixedNow := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	updateCheckNow = func() time.Time { return fixedNow }

	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		if r.URL.Path == "/releases/latest" {
			w.Header().Set("Location", "/releases/tag/v1.5.0")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	releaseBaseURL = srv.URL + "/releases"

	t.Run("fresh cache emits notice with zero HTTP calls", func(t *testing.T) {
		reqCount.Store(0)
		err := writeUpdateCheckCache(updateCheckState{
			CheckedAt:     fixedNow.Add(-2 * time.Hour),
			LatestVersion: "v1.5.0",
			ReleaseURL:    srv.URL + "/releases/tag/v1.5.0",
		})
		if err != nil {
			t.Fatal(err)
		}

		pending := startBackgroundUpdateCheck(&cobra.Command{Use: "version"})
		if pending == nil {
			t.Fatal("expected non-nil pending check")
		}
		var stderr bytes.Buffer
		finishUpdateCheckNotice(pending, &stderr)
		if reqCount.Load() != 0 {
			t.Fatalf("expected 0 HTTP requests for fresh cache, got %d", reqCount.Load())
		}
		if !strings.Contains(stderr.String(), "v1.0.0 → v1.5.0") || !strings.Contains(stderr.String(), "lg-cli update") {
			t.Fatalf("unexpected notice output: %q", stderr.String())
		}
	})

	t.Run("fresh cache with same or older version emits nothing", func(t *testing.T) {
		Version = "v1.5.0"
		defer func() { Version = "v1.0.0" }()

		pending := startBackgroundUpdateCheck(&cobra.Command{Use: "version"})
		var stderr bytes.Buffer
		finishUpdateCheckNotice(pending, &stderr)
		pending.wait()
		if stderr.Len() != 0 {
			t.Fatalf("expected empty notice when up to date, got %q", stderr.String())
		}
	})

	t.Run("stale cache triggers background fetch and persists", func(t *testing.T) {
		reqCount.Store(0)
		if err := writeUpdateCheckCache(updateCheckState{
			CheckedAt:     fixedNow.Add(-25 * time.Hour),
			LatestVersion: "v1.0.0",
		}); err != nil {
			t.Fatal(err)
		}

		pending := startBackgroundUpdateCheck(&cobra.Command{Use: "version"})
		if pending == nil {
			t.Fatal("expected pending check")
		}
		// Wait for the background goroutine to finish both cache persistence and
		// sending the fresh result on pending.ch before calling finishUpdateCheckNotice.
		pending.wait()

		var stderr bytes.Buffer
		finishUpdateCheckNotice(pending, &stderr)

		if reqCount.Load() == 0 {
			t.Fatal("expected background HTTP fetch on stale cache")
		}
		st, err := readUpdateCheckCache()
		if err != nil {
			t.Fatalf("readUpdateCheckCache: %v", err)
		}
		if st.LatestVersion != "v1.5.0" {
			t.Fatalf("expected persisted LatestVersion v1.5.0, got %q", st.LatestVersion)
		}
		if !strings.Contains(stderr.String(), "v1.5.0") {
			t.Fatalf("expected v1.5.0 notice, got %q", stderr.String())
		}
	})

	t.Run("offline server degrades silently", func(t *testing.T) {
		_ = os.Remove(updateCheckCachePath())
		closedSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedSrv.Close()
		releaseBaseURL = closedSrv.URL + "/releases"
		defer func() { releaseBaseURL = srv.URL + "/releases" }()

		pending := startBackgroundUpdateCheck(&cobra.Command{Use: "version"})
		var stderr bytes.Buffer
		finishUpdateCheckNotice(pending, &stderr)
		pending.wait()
		if stderr.Len() != 0 {
			t.Fatalf("expected silent degradation on error, got %q", stderr.String())
		}
	})

	t.Run("suppression matrix", func(t *testing.T) {
		assertSuppressed := func(name string, setup func(), cmd *cobra.Command) {
			t.Helper()
			t.Run(name, func(t *testing.T) {
				Version = "v1.0.0"
				opts.Quiet = false
				opts.Output = "pretty"
				updateStderrIsTTY = func() bool { return true }
				t.Setenv("LG_NO_UPDATE_CHECK", "")
				t.Setenv("CI", "")
				setup()
				if shouldCheckForUpdates(cmd) {
					t.Fatalf("expected update check to be suppressed for %s", name)
				}
			})
		}

		versionCmd := &cobra.Command{Use: "version"}
		assertSuppressed("LG_NO_UPDATE_CHECK", func() { t.Setenv("LG_NO_UPDATE_CHECK", "1") }, versionCmd)
		assertSuppressed("CI", func() { t.Setenv("CI", "true") }, versionCmd)
		assertSuppressed("--quiet", func() { opts.Quiet = true }, versionCmd)
		assertSuppressed("-o json", func() { opts.Output = "json" }, versionCmd)
		assertSuppressed("-o ndjson", func() { opts.Output = "ndjson" }, versionCmd)
		assertSuppressed("-o raw", func() { opts.Output = "raw" }, versionCmd)
		assertSuppressed("non-TTY stderr", func() { updateStderrIsTTY = func() bool { return false } }, versionCmd)
		assertSuppressed("dev version", func() { Version = "dev" }, versionCmd)
		assertSuppressed("dirty version", func() { Version = "v1.0.0-dirty" }, versionCmd)
		assertSuppressed("update cmd", func() {}, &cobra.Command{Use: "update"})
		assertSuppressed("completion cmd", func() {}, &cobra.Command{Use: "completion"})
		assertSuppressed("__complete cmd", func() {}, &cobra.Command{Use: "__complete"})
		assertSuppressed("help cmd", func() {}, &cobra.Command{Use: "help"})
	})
}

func TestInstallCLIScriptEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell installer test skipped on Windows")
	}
	scriptPath := filepath.Join("..", "..", "docs", "install-cli.sh")
	if _, err := os.Stat(scriptPath); err != nil {
		t.Skipf("installer script not found at %s: %v", scriptPath, err)
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available")
	}

	osName := runtime.GOOS
	archName := runtime.GOARCH
	if (osName != "linux" && osName != "darwin") || (archName != "amd64" && archName != "arm64") {
		t.Skipf("unsupported host platform %s/%s for install-cli.sh", osName, archName)
	}

	archiveV1 := fmt.Sprintf("lg-cli-v1.0.0-%s-%s.tar.gz", osName, archName)
	binV1 := []byte("#!/bin/sh\nif [ \"$1\" = \"version\" ]; then echo v1.0.0; fi\n")
	tarV1 := makeTarGzBytes(t, []struct {
		name string
		data []byte
		typ  byte
	}{{name: "lg-cli", data: binV1}})
	hashV1 := sha256Hex(tarV1)

	archiveV2 := fmt.Sprintf("lg-cli-v2.0.0-%s-%s.tar.gz", osName, archName)
	binV2 := []byte("#!/bin/sh\nif [ \"$1\" = \"version\" ]; then echo v2.0.0; fi\n")
	tarV2 := makeTarGzBytes(t, []struct {
		name string
		data []byte
		typ  byte
	}{{name: "lg-cli", data: binV2}})
	hashV2 := sha256Hex(tarV2)

	var corruptV2 atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			w.Header().Set("Location", "/releases/tag/v2.0.0")
			w.WriteHeader(http.StatusFound)
		case "/releases/download/v1.0.0/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  %s\n", hashV1, archiveV1)
		case "/releases/download/v1.0.0/" + archiveV1:
			_, _ = w.Write(tarV1)
		case "/releases/download/v2.0.0/checksums.txt":
			h := hashV2
			if corruptV2.Load() {
				h = strings.Repeat("f", 64)
			}
			_, _ = fmt.Fprintf(w, "%s  %s\n", h, archiveV2)
		case "/releases/download/v2.0.0/" + archiveV2:
			_, _ = w.Write(tarV2)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	installDir := t.TempDir()
	runScript := func(args ...string) (string, error) {
		cmdArgs := append([]string{scriptPath, "--dir", installDir}, args...)
		cmd := exec.Command("sh", cmdArgs...)
		cmd.Env = append(os.Environ(), "LG_RELEASE_BASE_URL="+srv.URL+"/releases")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// 1. Install pinned v1.0.0
	if out, err := runScript("--version", "1.0.0"); err != nil {
		t.Fatalf("install v1.0.0 failed: %v\n%s", err, out)
	}
	installed := filepath.Join(installDir, "lg-cli")
	got, err := os.ReadFile(installed)
	if err != nil || !bytes.Equal(got, binV1) {
		t.Fatalf("v1.0.0 mismatch: err=%v got=%q", err, string(got))
	}

	// 2. Idempotent re-run skips
	out, err := runScript("--version", "v1.0.0")
	if err != nil || !strings.Contains(out, "already installed") {
		t.Fatalf("expected already installed skip, err=%v out=%q", err, out)
	}

	// 3. Corrupt checksum fails without overwriting existing v1.0.0
	corruptV2.Store(true)
	if out, err := runScript(); err == nil {
		t.Fatalf("expected checksum failure, got success:\n%s", out)
	}
	got, _ = os.ReadFile(installed)
	if !bytes.Equal(got, binV1) {
		t.Fatalf("existing binary overwritten on checksum failure")
	}

	// 4. Valid latest install upgrades to v2.0.0
	corruptV2.Store(false)
	if out, err := runScript(); err != nil {
		t.Fatalf("install latest v2.0.0 failed: %v\n%s", err, out)
	}
	got, _ = os.ReadFile(installed)
	if !bytes.Equal(got, binV2) {
		t.Fatalf("expected v2.0.0 binary, got %q", string(got))
	}

	// 5. --force reinstalls even when already at v2.0.0
	out, err = runScript("--force")
	if err != nil || !strings.Contains(out, "Installed lg-cli v2.0.0") {
		t.Fatalf("expected forced reinstall, err=%v out=%q", err, out)
	}
}
