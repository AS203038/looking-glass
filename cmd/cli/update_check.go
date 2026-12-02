package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	defaultReleaseBaseURL = "https://github.com/AS203038/looking-glass/releases"
	updateCheckInterval   = 24 * time.Hour
	updateCheckTimeout    = 2 * time.Second
	updateCheckCacheFile  = "update_check.json"
)

var (
	releaseBaseURL    = defaultReleaseBaseURL
	updateHTTPClient  = &http.Client{}
	updateCheckNow    = time.Now
	updateStderrIsTTY = func() bool { return isTTY(os.Stderr) }
)

type semver struct {
	major      int
	minor      int
	patch      int
	prerelease string
}

type updateCheckState struct {
	CheckedAt     time.Time `json:"checked_at"`
	LatestVersion string    `json:"latest_version"`
	ReleaseURL    string    `json:"release_url"`
}

type pendingUpdateCheck struct {
	cached *updateCheckState
	ch     <-chan *updateCheckState
	done   chan struct{}
	cancel context.CancelFunc
}

func (p *pendingUpdateCheck) wait() {
	if p != nil && p.done != nil {
		<-p.done
	}
}

// normalizeTag trims whitespace and ensures a leading "v" prefix when non-empty.
func normalizeTag(tag string) string {
	t := strings.TrimSpace(tag)
	if t == "" {
		return ""
	}
	if !strings.HasPrefix(t, "v") && !strings.HasPrefix(t, "V") {
		return "v" + t
	}
	if strings.HasPrefix(t, "V") {
		return "v" + t[1:]
	}
	return t
}

// parseSemver parses a semantic version string (with optional leading "v").
// Development, untracked, CI, and git-describe dirty/offset strings return false.
func parseSemver(s string) (semver, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return semver{}, false
	}
	lower := strings.ToLower(s)
	if lower == "dev" || lower == "untracked" || strings.HasPrefix(lower, "ci-") {
		return semver{}, false
	}
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		s = s[1:]
	}
	if s == "" {
		return semver{}, false
	}

	// Strip build metadata (+...) before parsing core/prerelease.
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		if idx == len(s)-1 {
			return semver{}, false
		}
		s = s[:idx]
	}

	// Reject git-describe dirty/offset suffixes (e.g. v1.2.3-dirty, v1.2.3-4-gabcdef).
	if isGitDescribeSuffix(s) {
		return semver{}, false
	}

	core := s
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		core = s[:idx]
		pre = s[idx+1:]
		if pre == "" {
			return semver{}, false
		}
		for _, id := range strings.Split(pre, ".") {
			if id == "" {
				return semver{}, false
			}
		}
	}

	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	maj, ok := parseDecimalUint(parts[0])
	if !ok {
		return semver{}, false
	}
	min, ok := parseDecimalUint(parts[1])
	if !ok {
		return semver{}, false
	}
	pat, ok := parseDecimalUint(parts[2])
	if !ok {
		return semver{}, false
	}

	return semver{
		major:      maj,
		minor:      min,
		patch:      pat,
		prerelease: pre,
	}, true
}

func isGitDescribeSuffix(s string) bool {
	if strings.HasSuffix(s, "-dirty") {
		return true
	}
	// Match -<N>-g<hex> at end.
	lastDash := strings.LastIndexByte(s, '-')
	if lastDash <= 0 {
		return false
	}
	gPart := s[lastDash+1:]
	if len(gPart) < 2 || gPart[0] != 'g' {
		return false
	}
	for i := 1; i < len(gPart); i++ {
		c := gPart[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	rest := s[:lastDash]
	prevDash := strings.LastIndexByte(rest, '-')
	if prevDash <= 0 {
		return false
	}
	_, ok := parseDecimalUint(rest[prevDash+1:])
	return ok
}

func parseDecimalUint(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// isReleaseVersion reports whether v is a clean release semver string.
func isReleaseVersion(v string) bool {
	_, ok := parseSemver(v)
	return ok
}

// compareSemver compares a and b per SemVer 2.0.0 (-1, 0, +1).
func compareSemver(a, b semver) int {
	if a.major != b.major {
		if a.major < b.major {
			return -1
		}
		return 1
	}
	if a.minor != b.minor {
		if a.minor < b.minor {
			return -1
		}
		return 1
	}
	if a.patch != b.patch {
		if a.patch < b.patch {
			return -1
		}
		return 1
	}
	if a.prerelease == b.prerelease {
		return 0
	}
	if a.prerelease == "" {
		return 1
	}
	if b.prerelease == "" {
		return -1
	}

	aIDs := strings.Split(a.prerelease, ".")
	bIDs := strings.Split(b.prerelease, ".")
	n := len(aIDs)
	if len(bIDs) < n {
		n = len(bIDs)
	}
	for i := 0; i < n; i++ {
		if aIDs[i] == bIDs[i] {
			continue
		}
		aNum, aIsNum := parseDecimalUint(aIDs[i])
		bNum, bIsNum := parseDecimalUint(bIDs[i])
		switch {
		case aIsNum && bIsNum:
			if aNum < bNum {
				return -1
			}
			return 1
		case aIsNum && !bIsNum:
			return -1
		case !aIsNum && bIsNum:
			return 1
		default:
			if aIDs[i] < bIDs[i] {
				return -1
			}
			return 1
		}
	}
	if len(aIDs) < len(bIDs) {
		return -1
	}
	return 1
}

// isNewerVersion reports whether latest is strictly newer than current.
func isNewerVersion(current, latest string) bool {
	cur, okCur := parseSemver(current)
	lat, okLat := parseSemver(latest)
	if !okCur || !okLat {
		return false
	}
	return compareSemver(cur, lat) < 0
}

func noRedirectHTTPClient() *http.Client {
	c := *updateHTTPClient
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &c
}

// fetchLatestReleaseTag discovers the latest stable release tag by inspecting
// the redirect Location from <releaseBaseURL>/latest without hitting API quotas.
func fetchLatestReleaseTag(ctx context.Context) (string, string, error) {
	return fetchLatestReleaseTagWith(ctx, releaseBaseURL, "lg-cli/"+Version, noRedirectHTTPClient())
}

func fetchLatestReleaseTagWith(ctx context.Context, baseURL, userAgent string, client *http.Client) (string, string, error) {
	base := strings.TrimRight(baseURL, "/")
	latestURL := base + "/latest"

	doReq := func(method string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, latestURL, nil)
		if err != nil {
			return nil, fmt.Errorf("build release check request: %w", err)
		}
		req.Header.Set("User-Agent", userAgent)
		return client.Do(req)
	}

	resp, err := doReq(http.MethodHead)
	if err != nil {
		return "", "", fmt.Errorf("check latest release: %w", err)
	}
	if resp.StatusCode == http.StatusMethodNotAllowed {
		_ = resp.Body.Close()
		resp, err = doReq(http.MethodGet)
		if err != nil {
			return "", "", fmt.Errorf("check latest release: %w", err)
		}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return "", "", fmt.Errorf("check latest release: unexpected HTTP %d", resp.StatusCode)
	}

	loc := strings.TrimSpace(resp.Header.Get("Location"))
	if loc == "" {
		return "", "", fmt.Errorf("check latest release: redirect missing Location header")
	}

	tag, err := extractTagFromLocation(loc)
	if err != nil {
		return "", "", fmt.Errorf("check latest release: %w", err)
	}
	return tag, base + "/tag/" + tag, nil
}

func extractTagFromLocation(loc string) (string, error) {
	u, err := url.Parse(loc)
	if err != nil {
		return "", fmt.Errorf("invalid redirect Location %q: %w", loc, err)
	}
	path := strings.TrimRight(u.Path, "/")
	const marker = "/tag/"
	idx := strings.LastIndex(path, marker)
	if idx < 0 {
		return "", fmt.Errorf("redirect Location %q does not contain /tag/", loc)
	}
	rawTag := path[idx+len(marker):]
	if rawTag == "" || strings.Contains(rawTag, "/") {
		return "", fmt.Errorf("redirect Location %q contains invalid tag %q", loc, rawTag)
	}
	tag, err := url.PathUnescape(rawTag)
	if err != nil {
		return "", fmt.Errorf("unescape tag %q: %w", rawTag, err)
	}
	tag = strings.TrimSpace(tag)
	if tag == "" || strings.Contains(tag, "/") {
		return "", fmt.Errorf("redirect Location %q contains invalid tag %q", loc, rawTag)
	}
	return tag, nil
}

func updateCheckCachePath() string {
	return filepath.Join(getCacheDir(), updateCheckCacheFile)
}

func readUpdateCheckCache() (*updateCheckState, error) {
	data, err := os.ReadFile(updateCheckCachePath())
	if err != nil {
		return nil, err
	}
	var st updateCheckState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func writeUpdateCheckCache(st updateCheckState) error {
	return writeUpdateCheckCacheAt(updateCheckCachePath(), st)
}

func writeUpdateCheckCacheAt(cachePath string, st updateCheckState) error {
	dir := filepath.Dir(cachePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".update_check-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func envTruthy(name string) bool {
	v, ok := os.LookupEnv(name)
	if !ok {
		return false
	}
	v = strings.TrimSpace(strings.ToLower(v))
	return v != "" && v != "0" && v != "false"
}

func isCommandExcludedFromUpdateCheck(cmd *cobra.Command) bool {
	for c := cmd; c != nil; c = c.Parent() {
		switch c.Name() {
		case "update", "completion", "__complete", "__completeNoDesc", "help":
			return true
		}
	}
	return false
}

func shouldCheckForUpdates(cmd *cobra.Command) bool {
	if envTruthy("LG_NO_UPDATE_CHECK") || envTruthy("CI") {
		return false
	}
	if opts.Quiet || opts.Output != "pretty" {
		return false
	}
	if !updateStderrIsTTY() {
		return false
	}
	if !isReleaseVersion(Version) {
		return false
	}
	if isCommandExcludedFromUpdateCheck(cmd) {
		return false
	}
	return true
}

func startBackgroundUpdateCheck(cmd *cobra.Command) *pendingUpdateCheck {
	if !shouldCheckForUpdates(cmd) {
		return nil
	}
	cached, _ := readUpdateCheckCache()
	if cached != nil && cached.LatestVersion != "" && updateCheckNow().Sub(cached.CheckedAt) < updateCheckInterval {
		return &pendingUpdateCheck{cached: cached}
	}

	// Snapshot package globals synchronously before spawning so background work
	// never races with subsequent configuration changes or test cleanup.
	baseURL := releaseBaseURL
	userAgent := "lg-cli/" + Version
	client := noRedirectHTTPClient()
	nowFn := updateCheckNow
	verbose := opts.Verbose
	cachePath := updateCheckCachePath()

	ch := make(chan *updateCheckState, 1)
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), updateCheckTimeout)
	go func() {
		defer close(done)
		defer close(ch)
		tag, relURL, err := fetchLatestReleaseTagWith(ctx, baseURL, userAgent, client)
		if err != nil {
			if verbose {
				fmt.Fprintf(os.Stderr, "lg-cli: update check failed: %v\n", err)
			}
			return
		}
		st := updateCheckState{
			CheckedAt:     nowFn().UTC(),
			LatestVersion: tag,
			ReleaseURL:    relURL,
		}
		if err := writeUpdateCheckCacheAt(cachePath, st); err != nil && verbose {
			fmt.Fprintf(os.Stderr, "lg-cli: write update check cache failed: %v\n", err)
		}
		ch <- &st
	}()

	return &pendingUpdateCheck{
		cached: cached,
		ch:     ch,
		done:   done,
		cancel: cancel,
	}
}

func finishUpdateCheckNotice(p *pendingUpdateCheck, stderr io.Writer) {
	if p == nil {
		return
	}
	if p.cancel != nil {
		defer p.cancel()
	}

	var st *updateCheckState
	if p.ch != nil {
		select {
		case fresh, ok := <-p.ch:
			if ok && fresh != nil {
				st = fresh
			}
		default:
		}
	}
	if st == nil {
		st = p.cached
	}
	if st == nil || !isNewerVersion(Version, st.LatestVersion) {
		return
	}

	relURL := st.ReleaseURL
	if relURL == "" {
		relURL = strings.TrimRight(releaseBaseURL, "/") + "/tag/" + st.LatestVersion
	}

	header := fmt.Sprintf("A new version of lg-cli is available: %s → %s", normalizeTag(Version), normalizeTag(st.LatestVersion))
	hint := fmt.Sprintf("Run `lg-cli update` to upgrade (%s)", relURL)
	if stderr == os.Stderr {
		header = colorizeStderr(header, ansiYellow)
		hint = colorizeStderr(hint, ansiDim)
	}
	fmt.Fprintf(stderr, "\n%s\n%s\n", header, hint)
}
