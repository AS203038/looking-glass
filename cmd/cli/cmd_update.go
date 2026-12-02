package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"
)

const (
	maxChecksumBytes = 1 << 20   // 1 MiB
	maxArchiveBytes  = 100 << 20 // 100 MiB
)

var (
	updateGOOS            = runtime.GOOS
	updateGOARCH          = runtime.GOARCH
	resolveExecutablePath = defaultResolveExecutablePath
)

type updateOpts struct {
	Check   bool
	Version string
	Force   bool
}

type updateOutput struct {
	Current         string `json:"current"`
	Target          string `json:"target"`
	UpdateAvailable bool   `json:"update_available"`
	Updated         bool   `json:"updated"`
	Path            string `json:"path,omitempty"`
	ReleaseURL      string `json:"release_url"`
}

// newUpdateCmd builds the `update` subcommand.
func newUpdateCmd() *cobra.Command {
	uOpts := &updateOpts{}
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Check for or install lg-cli updates",
		Long: strings.TrimSpace(`
Check for a newer lg-cli release or update the current binary in place.

Release archives are downloaded from GitHub Releases and verified against the
published SHA-256 checksums.txt manifest before replacing the executable.
`),
		Example: strings.Trim(`
  lg-cli update --check
  lg-cli update
  lg-cli update --version v1.2.3
  lg-cli update --force
`, "\n"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := cmdContext()
			defer cancel()
			return runUpdate(ctx, *uOpts)
		},
	}

	cmd.Flags().BoolVar(&uOpts.Check, "check", false, "check for updates without modifying the binary")
	cmd.Flags().StringVar(&uOpts.Version, "version", "", "install a specific release version (e.g. v1.2.3)")
	cmd.Flags().BoolVar(&uOpts.Force, "force", false, "reinstall even if already on target version or running a dev build")

	return cmd
}

func defaultResolveExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable: %w", err)
	}
	realPath, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", fmt.Errorf("resolve executable symlinks (%s): %w", exe, err)
	}
	return realPath, nil
}

func runUpdate(ctx context.Context, uOpts updateOpts) error {
	base := strings.TrimRight(releaseBaseURL, "/")

	var targetTag, relURL string
	var err error
	if strings.TrimSpace(uOpts.Version) != "" {
		targetTag = normalizeTag(uOpts.Version)
		if !isReleaseVersion(targetTag) {
			return fmt.Errorf("invalid --version %q: expected semantic version like v1.2.3", uOpts.Version)
		}
		relURL = base + "/tag/" + targetTag
	} else {
		if opts.Output == "pretty" && !opts.Quiet {
			fmt.Fprintln(os.Stderr, colorizeStderr("Checking for updates...", ansiDim))
		}
		targetTag, relURL, err = fetchLatestReleaseTag(ctx)
		if err != nil {
			return err
		}
		if cacheErr := writeUpdateCheckCache(updateCheckState{
			CheckedAt:     updateCheckNow().UTC(),
			LatestVersion: targetTag,
			ReleaseURL:    relURL,
		}); cacheErr != nil {
			verbosef("write update check cache failed: %v", cacheErr)
		}
	}

	isDevBuild := !isReleaseVersion(Version)
	currentDisplay := Version
	if !isDevBuild {
		currentDisplay = normalizeTag(Version)
	}

	var updateAvailable bool
	if isDevBuild {
		updateAvailable = true
	} else {
		updateAvailable = isNewerVersion(Version, targetTag)
	}

	if uOpts.Check {
		out := updateOutput{
			Current:         currentDisplay,
			Target:          targetTag,
			UpdateAvailable: updateAvailable,
			Updated:         false,
			ReleaseURL:      relURL,
		}
		return printUpdateResult(out, isDevBuild, true)
	}

	if isDevBuild && !uOpts.Force && strings.TrimSpace(uOpts.Version) == "" {
		return fmt.Errorf("current binary is a non-release build (%s); pass --force or --version <tag> to install a release", Version)
	}

	if !isDevBuild && currentDisplay == targetTag && !uOpts.Force {
		out := updateOutput{
			Current:         currentDisplay,
			Target:          targetTag,
			UpdateAvailable: false,
			Updated:         false,
			ReleaseURL:      relURL,
		}
		return printUpdateResult(out, false, false)
	}

	realPath, err := resolveExecutablePath()
	if err != nil {
		return err
	}

	if mgr, hint := detectManagedInstall(realPath); mgr != "" && !uOpts.Force {
		return fmt.Errorf("lg-cli appears to be managed by %s (%s); update via %s (or pass --force to overwrite)", mgr, realPath, hint)
	}

	if err := probeWritableDir(filepath.Dir(realPath)); err != nil {
		return err
	}

	archiveName, binaryName := releaseAssetNames(targetTag, updateGOOS, updateGOARCH)
	downloadBase := base + "/download/" + targetTag

	if opts.Output == "pretty" && !opts.Quiet {
		fmt.Fprintf(os.Stderr, "%s\n", colorizeStderr(fmt.Sprintf("Downloading lg-cli %s (%s/%s)...", targetTag, updateGOOS, updateGOARCH), ansiDim))
	}

	checksumData, err := downloadBytes(ctx, downloadBase+"/checksums.txt", maxChecksumBytes)
	if err != nil {
		return fmt.Errorf("download checksums.txt: %w", err)
	}
	expectedHash, err := parseChecksumFile(checksumData, archiveName)
	if err != nil {
		return fmt.Errorf("resolve checksum for %s: %w", archiveName, err)
	}

	archiveTmp, err := os.CreateTemp("", "lg-cli-archive-*")
	if err != nil {
		return fmt.Errorf("create temp archive file: %w", err)
	}
	archiveTmpPath := archiveTmp.Name()
	_ = archiveTmp.Close()
	defer func() { _ = os.Remove(archiveTmpPath) }()

	actualHash, err := downloadFileWithSHA256(ctx, downloadBase+"/"+archiveName, archiveTmpPath, maxArchiveBytes)
	if err != nil {
		return fmt.Errorf("download %s: %w", archiveName, err)
	}

	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) != 1 {
		return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", archiveName, expectedHash, actualHash)
	}

	if opts.Output == "pretty" && !opts.Quiet {
		fmt.Fprintln(os.Stderr, colorizeStderr("Verified SHA-256 checksum.", ansiDim))
	}

	binTmpPath, err := extractBinaryToTemp(archiveTmpPath, archiveName, binaryName, realPath)
	if err != nil {
		return err
	}
	defer func() {
		if binTmpPath != "" {
			_ = os.Remove(binTmpPath)
		}
	}()

	if err := replaceExecutable(binTmpPath, realPath); err != nil {
		return fmt.Errorf("replace executable %s: %w", realPath, err)
	}
	binTmpPath = ""

	if strings.TrimSpace(uOpts.Version) == "" {
		if cacheErr := writeUpdateCheckCache(updateCheckState{
			CheckedAt:     updateCheckNow().UTC(),
			LatestVersion: targetTag,
			ReleaseURL:    relURL,
		}); cacheErr != nil {
			verbosef("write update check cache failed: %v", cacheErr)
		}
	}

	out := updateOutput{
		Current:         currentDisplay,
		Target:          targetTag,
		UpdateAvailable: updateAvailable,
		Updated:         true,
		Path:            realPath,
		ReleaseURL:      relURL,
	}
	return printUpdateResult(out, isDevBuild, false)
}

func printUpdateResult(out updateOutput, isDevBuild, checkOnly bool) error {
	switch opts.Output {
	case "json":
		return printJSON(out)
	case "ndjson":
		return json.NewEncoder(os.Stdout).Encode(out)
	case "raw":
		fmt.Println(out.Target)
		return nil
	default:
		if out.Updated {
			fmt.Printf("%s lg-cli: %s → %s (%s)\n",
				colorize("Updated", ansiGreen), out.Current, out.Target, out.Path)
			return nil
		}
		if checkOnly {
			if isDevBuild {
				fmt.Printf("Current build is %s; latest release is %s (%s)\n",
					out.Current, out.Target, out.ReleaseURL)
				return nil
			}
			if out.UpdateAvailable {
				fmt.Printf("%s %s → %s\nRun `lg-cli update` to upgrade (%s)\n",
					colorize("Update available:", ansiYellow), out.Current, out.Target, out.ReleaseURL)
				return nil
			}
			fmt.Printf("lg-cli is already up to date (%s)\n", out.Current)
			return nil
		}
		fmt.Printf("lg-cli is already up to date (%s)\n", out.Current)
		return nil
	}
}

func releaseAssetNames(tag, goos, goarch string) (archiveName, binaryName string) {
	ext := "tar.gz"
	binaryName = "lg-cli"
	if goos == "windows" {
		ext = "zip"
		binaryName = "lg-cli.exe"
	}
	archiveName = fmt.Sprintf("lg-cli-%s-%s-%s.%s", tag, goos, goarch, ext)
	return archiveName, binaryName
}

func detectManagedInstall(realPath string) (manager, hint string) {
	p := filepath.ToSlash(realPath)
	switch {
	case strings.HasPrefix(p, "/opt/homebrew/"),
		strings.HasPrefix(p, "/usr/local/Cellar/"),
		strings.HasPrefix(p, "/home/linuxbrew/"):
		return "Homebrew", "`brew upgrade lg-cli`"
	case strings.HasPrefix(p, "/nix/store/"):
		return "Nix", "your Nix configuration"
	case strings.HasPrefix(p, "/snap/"):
		return "Snap", "`snap refresh lg-cli`"
	default:
		return "", ""
	}
}

func probeWritableDir(dir string) error {
	f, err := os.CreateTemp(dir, ".lg-cli-write-check-*")
	if err != nil {
		return fmt.Errorf("cannot write to %s: %w (re-run with elevated permissions or reinstall to ~/.local/bin)", dir, err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

func downloadBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "lg-cli/"+Version)

	resp, err := updateHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds %d byte limit", maxBytes)
	}
	return data, nil
}

func downloadFileWithSHA256(ctx context.Context, rawURL, dstPath string, maxBytes int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "lg-cli/"+Version)

	resp, err := updateHTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	n, err := io.Copy(f, io.TeeReader(io.LimitReader(resp.Body, maxBytes+1), h))
	if err != nil {
		return "", err
	}
	if n > maxBytes {
		return "", fmt.Errorf("download exceeds %d byte limit", maxBytes)
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func parseChecksumFile(data []byte, targetFile string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		name = strings.TrimPrefix(name, "./")
		if name != targetFile {
			continue
		}
		if len(sum) != 64 {
			return "", fmt.Errorf("malformed SHA-256 digest %q for %s", fields[0], targetFile)
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return "", fmt.Errorf("malformed SHA-256 digest %q for %s: %w", fields[0], targetFile, err)
		}
		return sum, nil
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return "", fmt.Errorf("no checksum entry found for %s", targetFile)
}

func extractBinaryToTemp(archivePath, archiveName, binaryName, targetExePath string) (string, error) {
	dir := filepath.Dir(targetExePath)
	mode := os.FileMode(0o755)
	if info, err := os.Stat(targetExePath); err == nil {
		if perm := info.Mode().Perm() | 0o111; perm != 0 {
			mode = perm
		}
	}

	tmp, err := os.CreateTemp(dir, ".lg-cli-update-*")
	if err != nil {
		return "", fmt.Errorf("create temp binary in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if strings.HasSuffix(archiveName, ".zip") {
		err = extractFromZip(archivePath, binaryName, tmp)
	} else {
		err = extractFromTarGz(archivePath, binaryName, tmp)
	}
	if err != nil {
		return "", err
	}

	if err := tmp.Chmod(mode); err != nil {
		return "", fmt.Errorf("chmod temp binary: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return "", fmt.Errorf("sync temp binary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp binary: %w", err)
	}
	cleanup = false
	return tmpPath, nil
}

func cleanArchiveEntryName(name string) (string, bool) {
	if strings.ContainsRune(name, '\x00') {
		return "", false
	}
	normalized := strings.ReplaceAll(name, "\\", "/")
	cleaned := path.Clean(strings.TrimPrefix(normalized, "./"))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	return cleaned, true
}

func extractFromTarGz(archivePath, binaryName string, dst io.Writer) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip archive: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar archive: %w", err)
		}
		cleaned, ok := cleanArchiveEntryName(hdr.Name)
		if !ok || cleaned != binaryName {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("archive entry %q is not a regular file", hdr.Name)
		}
		n, err := io.Copy(dst, io.LimitReader(tr, maxArchiveBytes+1))
		if err != nil {
			return fmt.Errorf("extract %s: %w", binaryName, err)
		}
		if n > maxArchiveBytes {
			return fmt.Errorf("extracted binary %s exceeds %d byte limit", binaryName, maxArchiveBytes)
		}
		return nil
	}
	return fmt.Errorf("binary %q not found in archive", binaryName)
}

func extractFromZip(archivePath, binaryName string, dst io.Writer) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open zip archive: %w", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		cleaned, ok := cleanArchiveEntryName(f.Name)
		if !ok || cleaned != binaryName {
			continue
		}
		if !f.Mode().IsRegular() {
			return fmt.Errorf("archive entry %q is not a regular file", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("open zip entry %s: %w", binaryName, err)
		}
		n, copyErr := io.Copy(dst, io.LimitReader(rc, maxArchiveBytes+1))
		closeErr := rc.Close()
		if copyErr != nil {
			return fmt.Errorf("extract %s: %w", binaryName, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close zip entry %s: %w", binaryName, closeErr)
		}
		if n > maxArchiveBytes {
			return fmt.Errorf("extracted binary %s exceeds %d byte limit", binaryName, maxArchiveBytes)
		}
		return nil
	}
	return fmt.Errorf("binary %q not found in archive", binaryName)
}

func replaceExecutable(tmpPath, realPath string) error {
	if updateGOOS == "windows" {
		oldPath := realPath + ".old"
		_ = os.Remove(oldPath)
		if err := os.Rename(realPath, oldPath); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, realPath); err != nil {
			_ = os.Rename(oldPath, realPath)
			return err
		}
		_ = os.Remove(oldPath)
		return nil
	}
	return os.Rename(tmpPath, realPath)
}
