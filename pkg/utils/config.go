package utils

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/AS203038/looking-glass/pkg/logging"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	yaml "gopkg.in/yaml.v2"
)

// _version is the cached version string produced by [Version].
var _version = ""

// release is the build's release identifier, set via ldflags at build time.
var release = "untracked"

// Version returns the process version string. For ldflags-tagged
// builds this is the bare value of [release], which is stable across
// replicas of the same build so the RPC cache namespace, HTTP ETag,
// and Sentry release roll-up agree cluster-wide. For untagged
// development builds (release == "untracked") a per-process nanos
// suffix is appended so the HTTP ETag still rotates across local
// restarts and the operator's browser picks up edits.
func Version() string {
	if _version == "" {
		if release == "untracked" {
			_version = fmt.Sprintf("%s+%x", release, time.Now().UnixNano())
		} else {
			_version = release
		}
	}
	return _version
}

// Config is the root structure parsed from config.yaml at startup.
type Config struct {
	// Devices is the list of routers the server will expose.
	Devices []RouterConfig `yaml:"devices"`
	// Grpc controls the HTTP/2 listener.
	Grpc GrpcConfig `yaml:"grpc"`
	// Web controls the embedded WebUI.
	Web WebConfig `yaml:"web"`
	// SecurityTxt populates the /.well-known/security.txt endpoint.
	SecurityTxt SecurityTxtConfig `yaml:"security.txt"`
	// Redis configures the optional response cache.
	Redis RedisConfig `yaml:"redis"`
	// BMP configures the stateless BGP Monitoring Protocol collector.
	Bmp BMPConfig `yaml:"bmp"`
	// Communities configures BGP community decoding and discovery (draft-ietf-grow-yang-bgp-communities-10).
	Communities CommunitiesConfig `yaml:"communities"`
	// Metrics configures the dedicated Prometheus metrics HTTP listener.
	Metrics MetricsConfig `yaml:"metrics"`
	// Logging controls the slog-based event stream.
	Logging logging.Config `yaml:"logging"`
	// DroppedDevices records how many configured devices were dropped during [ValidateConfig] for an empty hostname.
	DroppedDevices int `yaml:"-"`
}

// DefaultMetricsListen is the default bind address for the Prometheus metrics listener.
const DefaultMetricsListen = ":9090"

// DefaultMetricsPath is the default HTTP path served by the Prometheus metrics listener.
const DefaultMetricsPath = "/metrics"

// MetricsConfig configures the isolated Prometheus metrics HTTP server.
type MetricsConfig struct {
	// Enabled toggles the dedicated Prometheus metrics listener.
	Enabled bool `yaml:"enabled"`
	// Listen is the bind address in "host:port" form (defaults to [DefaultMetricsListen]).
	Listen string `yaml:"listen"`
	// Path is the HTTP endpoint path serving Prometheus exposition data (defaults to [DefaultMetricsPath]).
	Path string `yaml:"path"`
	// GoRuntime toggles Go runtime, process, and build info collectors (nil defaults to true).
	GoRuntime *bool `yaml:"go_runtime"`
	// PerPeerBMP toggles per-BGP-peer Prometheus gauges on active BMP sessions.
	PerPeerBMP bool `yaml:"per_peer_bmp"`
}

// EffectiveListen returns the configured metrics listen address or [DefaultMetricsListen] when empty.
func (c MetricsConfig) EffectiveListen() string {
	if s := strings.TrimSpace(c.Listen); s != "" {
		return s
	}
	return DefaultMetricsListen
}

// EffectivePath returns the configured metrics HTTP path or [DefaultMetricsPath] when empty.
func (c MetricsConfig) EffectivePath() string {
	if c.Path != "" {
		return c.Path
	}
	return DefaultMetricsPath
}

// IsGoRuntimeEnabled reports whether Go runtime and process collectors are enabled (defaults to true).
func (c MetricsConfig) IsGoRuntimeEnabled() bool {
	return c.GoRuntime == nil || *c.GoRuntime
}

// CommunitiesConfig configures BGP community definition loading, discovery, and publishing.
type CommunitiesConfig struct {
	// Enabled toggles BGP community decoding. Nil defaults to true (built-in IANA well-known).
	Enabled *bool `yaml:"enabled"`
	// LocalDir is a directory of *.yaml/*.yml/*.json draft-10 community definition files.
	LocalDir string `yaml:"local_dir"`
	// Files is an explicit list of local draft-10 YAML/JSON files.
	Files []string `yaml:"files"`
	// RefreshInterval reloads local community files periodically when positive.
	RefreshInterval time.Duration `yaml:"refresh_interval"`
	// WellKnownIANA toggles built-in RFC/IANA well-known communities. Nil defaults to true.
	WellKnownIANA *bool `yaml:"well_known_iana"`
	// RPKICDR configures RPKI Community Definition Reference ingestion.
	RPKICDR RPKICDRConfig `yaml:"rpki_cdr"`
	// WellKnownHTTP configures HTTP /.well-known/bgp-communities.json discovery.
	WellKnownHTTP WellKnownHTTPConfig `yaml:"well_known_http"`
	// Publish configures serving local definitions at /.well-known/bgp-communities.json.
	Publish CommunityPublishConfig `yaml:"publish"`
}

// IsEnabled reports whether community decoding is enabled (defaults to true when omitted).
func (c CommunitiesConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// IsWellKnownIANAEnabled reports whether built-in IANA well-known communities are enabled (defaults to true).
func (c CommunitiesConfig) IsWellKnownIANAEnabled() bool {
	return c.WellKnownIANA == nil || *c.WellKnownIANA
}

// RPKICDRConfig configures RPKI CDR discovery.
type RPKICDRConfig struct {
	// Enabled toggles RPKI CDR ingestion.
	Enabled bool `yaml:"enabled"`
	// FeedURL is an HTTP(S) Relying Party JSON CDR export URL.
	FeedURL string `yaml:"feed_url"`
	// FeedFile is a local Relying Party JSON CDR export file.
	FeedFile string `yaml:"feed_file"`
	// CDRDir is a directory containing signed .cdr DER/CMS files.
	CDRDir string `yaml:"cdr_dir"`
	// RefreshInterval refreshes FeedURL/CDRDir periodically when positive.
	RefreshInterval time.Duration `yaml:"refresh_interval"`
}

// WellKnownHTTPConfig configures HTTP /.well-known/bgp-communities.json discovery.
type WellKnownHTTPConfig struct {
	// Enabled toggles HTTP /.well-known/bgp-communities.json discovery.
	Enabled bool `yaml:"enabled"`
	// Domains maps public ASNs to operator hostnames or base URLs.
	Domains map[uint32]string `yaml:"domains"`
	// Resolver configures automatic ASN-to-website resolution: "none" (default), "peeringdb", or "rdap".
	Resolver string `yaml:"resolver"`
	// CacheTTL sets positive cache lifetime for discovered definitions (default 6h).
	CacheTTL time.Duration `yaml:"cache_ttl"`
	// NegativeTTL sets negative cache lifetime for failed/missing lookups (default 1h).
	NegativeTTL time.Duration `yaml:"negative_ttl"`
}

// CommunityPublishConfig configures publishing local definitions at /.well-known/bgp-communities.json.
type CommunityPublishConfig struct {
	// Enabled toggles the /.well-known/bgp-communities.json HTTP endpoint.
	Enabled bool `yaml:"enabled"`
	// SourceFile selects the local definition file to publish.
	SourceFile string `yaml:"source_file"`
	// ASN selects the local definition document matching this ASN to publish.
	ASN uint32 `yaml:"asn"`
}

// BMPConfig configures the stateless BGP Monitoring Protocol listener.
type BMPConfig struct {
	// Enabled toggles the BMP listener.
	Enabled bool `yaml:"enabled"`
	// Listen is the bind address in "host:port" form (e.g. ":11019").
	Listen string `yaml:"listen"`
	// MaxConnections caps concurrent BMP TCP feeds (<= 0 defaults to 256).
	MaxConnections int `yaml:"max_connections"`
	// ReadTimeout bounds idle reads on an open BMP feed (0 relies on TCP keepalives).
	ReadTimeout time.Duration `yaml:"read_timeout"`
	// StaleTTL sets the session heartbeat expiry and disconnect grace period (<= 0 defaults to 90s).
	StaleTTL time.Duration `yaml:"stale_ttl"`
	// FlushInterval sets the write-coalescing flush interval (<= 0 defaults to 100ms).
	FlushInterval time.Duration `yaml:"flush_interval"`
	// FlushBatchSize caps updates buffered per flush (<= 0 defaults to 256).
	FlushBatchSize int `yaml:"flush_batch_size"`
	// AllowedCIDRs restricts incoming BMP connections to matching IP addresses or CIDR prefixes.
	AllowedCIDRs []string `yaml:"allowed_cidrs"`
	// StrictRouterMatch closes connections that do not match any configured device.
	StrictRouterMatch bool `yaml:"strict_router_match"`
}

// DefaultSSHPoolSize is applied to devices that omit ssh_pool_size (or set it to 0).
// Set a negative value (e.g. -1) to explicitly disable SSH connection pooling.
const DefaultSSHPoolSize = 5

// RouterConfig describes a single managed device.
type RouterConfig struct {
	// Name is the human-readable identifier shown in the UI.
	Name string `yaml:"name"`
	// Hostname is the SSH target ("host:port"). The port is required.
	Hostname string `yaml:"hostname"`
	// BMPAddress optionally specifies the IP, CIDR, or hostname from which this device sends BMP telemetry.
	BMPAddress string `yaml:"bmp_address"`
	// Username is the SSH login.
	Username string `yaml:"username"`
	// Password is the SSH password. Ignored when SSHKey is set.
	Password string `yaml:"password"`
	// SSHKey is the path to a private key on the server filesystem.
	SSHKey string `yaml:"ssh_key"`
	// SSHCert is the path to an OpenSSH user certificate for SSHKey.
	SSHCert string `yaml:"ssh_cert"`
	// HostKey is an optional SSH host public key in OpenSSH authorized-key format
	// (e.g. "ssh-ed25519 AAAA..."). When set, the server verifies the router's host key against it.
	HostKey string `yaml:"host_key"`
	// KnownHosts is an optional path to an OpenSSH known_hosts file used to verify the router's host key.
	KnownHosts string `yaml:"known_hosts"`
	// VRF is the routing instance interpolated into vendor templates.
	VRF string `yaml:"vrf"`
	// Location is the free-form site label.
	Location string `yaml:"location"`
	// Source4 is the IPv4 source address bound to ping/traceroute.
	Source4 *IPNet `yaml:"source4"`
	// Source6 is the IPv6 source address bound to ping/traceroute.
	Source6 *IPNet `yaml:"source6"`
	// Type is the registered router-template name.
	Type string `yaml:"type"`
	// SSHPoolSize is the maximum number of open SSH connections to this device.
	// Zero (omitted) defaults to DefaultSSHPoolSize; negative values disable pooling.
	SSHPoolSize int `yaml:"ssh_pool_size"`
	// CommandTimeout bounds command execution for this device. Zero inherits grpc.command_timeout or the transport default.
	CommandTimeout time.Duration `yaml:"command_timeout"`
}

// HasSSHCredentials reports whether the router config has username configured.
func (rc *RouterConfig) HasSSHCredentials() bool {
	return rc.Username != ""
}

// commandTimeout returns the configured per-device command timeout, or def when unset.
func (rc *RouterConfig) commandTimeout(def time.Duration) time.Duration {
	if rc != nil && rc.CommandTimeout > 0 {
		return rc.CommandTimeout
	}
	return def
}

// GrpcConfig controls the gRPC listener.
type GrpcConfig struct {
	// Enabled toggles the gRPC service mount.
	Enabled bool `yaml:"enabled"`
	// Listen is the bind address in "host:port" form.
	Listen string `yaml:"listen"`
	// TLS configures TLS termination.
	TLS TLSConfig `yaml:"tls"`
	// CommandTimeout sets the default per-request command timeout for devices that omit command_timeout.
	CommandTimeout time.Duration `yaml:"command_timeout"`
	// CORSAllowedOrigins restricts cross-origin browser requests. When empty, cross-origin
	// CORS headers are withheld (same-origin requests remain unaffected).
	CORSAllowedOrigins []string `yaml:"cors_allowed_origins"`
}

// TLSConfig configures TLS termination.
type TLSConfig struct {
	// Enabled toggles TLS.
	Enabled bool `yaml:"enabled"`
	// Cert is the path to a PEM-encoded certificate chain.
	Cert string `yaml:"cert"`
	// Key is the path to a PEM-encoded private key.
	Key string `yaml:"key"`
	// SelfSigned causes the server to generate a fresh in-memory certificate at startup.
	SelfSigned bool `yaml:"self_signed"`
}

// RedisConfig configures the optional shared response cache.
type RedisConfig struct {
	// Enabled toggles the cache middleware.
	Enabled bool `yaml:"enabled"`
	// URI is a redis:// or rediss:// URL.
	URI string `yaml:"uri"`
	// TTL is a time.ParseDuration string controlling cache lifetime.
	TTL string `yaml:"ttl"`
}

// WebConfig controls the embedded WebUI.
type WebConfig struct {
	// Enabled toggles serving of the embedded WebUI bundle.
	Enabled bool `yaml:"enabled"`
	// GrpcURL is the gRPC-Web endpoint the WebUI dials.
	GrpcURL string `yaml:"grpc_url"`
	// Title is the document title shown in the browser tab.
	Title string `yaml:"title"`
	// Header populates the top-of-page brand block.
	Header HFBlock `yaml:"header"`
	// Footer populates the bottom-of-page link block.
	Footer HFBlock `yaml:"footer"`
	// Sentry configures the optional browser-side Sentry SDK.
	Sentry SentryConfig `yaml:"sentry"`
}

// SentryConfig describes the optional Sentry SDK configuration.
type SentryConfig struct {
	// Enabled toggles both server-side capture and the WebUI flag.
	Enabled bool `yaml:"enabled"`
	// DSN is the Sentry project DSN.
	DSN string `yaml:"dsn"`
	// Environment is a free-form tag attached to every event.
	Environment string `yaml:"environment"`
	// SampleRate is the traces-sample-rate in [0, 1].
	SampleRate float64 `yaml:"sample_rate"`
	// Replay enables Sentry Session Replay in the browser when true.
	Replay bool `yaml:"replay"`
}

// HFBlock describes a header or footer content block.
type HFBlock struct {
	// Text is the plain-text label.
	Text string `yaml:"text"`
	// Logo is a URL to a logo image.
	Logo string `yaml:"logo"`
	// Links is the ordered list of branded links.
	Links []Link `yaml:"links"`
}

// LinksString serialises the link list to "name|href,name|href" form.
func (hf *HFBlock) LinksString() string {
	var pre []string
	for _, link := range hf.Links {
		pre = append(pre, link.Text+"|"+link.URL)
	}
	return strings.Join(pre, ",")
}

// Link is one entry in an [HFBlock]'s link list.
type Link struct {
	// Text is the visible link label.
	Text string `yaml:"text"`
	// URL is the link target.
	URL string `yaml:"url"`
}

// ParseConfigYaml reads and unmarshals the configuration file at path and runs [ValidateConfig].
func ParseConfigYaml(path string) (*Config, error) {
	var config Config
	yamlFile, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	err = yaml.Unmarshal(yamlFile, &config)
	if err != nil {
		return nil, err
	}
	if err := ValidateConfig(&config); err != nil {
		return nil, err
	}
	return &config, nil
}

// SecurityTxtConfig holds the fields exposed via /.well-known/security.txt.
type SecurityTxtConfig struct {
	// Enabled toggles the /.well-known/security.txt handler.
	Enabled bool `yaml:"enabled"`
	// Contact is one or more contact URIs.
	Contact string `yaml:"contact"`
	// Canonical is the canonical URL where this security.txt lives.
	Canonical string `yaml:"canonical"`
	// Encryption is a URL pointing to a PGP/OpenPGP key.
	Encryption string `yaml:"encryption"`
	// Acknowledgements is a URL listing security-researcher credits.
	Acknowledgements string `yaml:"acknowledgements"`
	// PreferredLanguages is a comma-separated list of RFC 5646 tags.
	PreferredLanguages string `yaml:"preferred-languages"`
	// Policy is a URL to the organisation's vulnerability policy.
	Policy string `yaml:"policy"`
	// Hiring is a URL to a security-jobs page.
	Hiring string `yaml:"hiring"`
	// CSAF is a URL to a CSAF provider-metadata document.
	CSAF string `yaml:"csaf"`
	// Expires is the RFC 3339 expiration timestamp; empty synthesises one year from now.
	Expires string `yaml:"expires"`
}

// String renders the config as an RFC 9116 security.txt document.
func (s *SecurityTxtConfig) String() string {
	exp := s.Expires
	if exp == "" {
		exp = time.Now().AddDate(1, 0, 0).Format(time.RFC3339)
	}
	return strings.Join([]string{
		"Contact: " + s.Contact,
		"Expires: " + exp,
		"Encryption: " + s.Encryption,
		"Acknowledgements: " + s.Acknowledgements,
		"Preferred-Languages: " + s.PreferredLanguages,
		"Canonical: " + s.Canonical,
		"Policy: " + s.Policy,
		"Hiring: " + s.Hiring,
		"CSAF: " + s.CSAF,
	}, "\n")
}

// ValidateMetricsPath checks that path is a clean single-slash HTTP path without query, fragment, backslash, whitespace, control characters, or ".." segments.
func ValidateMetricsPath(path string) error {
	if path == "" {
		return fmt.Errorf("metrics.path must not be empty")
	}
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("metrics.path %q must start with '/'", path)
	}
	if strings.HasPrefix(path, "//") {
		return fmt.Errorf("metrics.path %q must not start with '//'", path)
	}
	for _, r := range path {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return fmt.Errorf("metrics.path %q must not contain whitespace or control characters", path)
		}
		if r == '?' || r == '#' || r == '\\' {
			return fmt.Errorf("metrics.path %q must not contain query, fragment, or backslash characters", path)
		}
	}
	for _, seg := range strings.Split(path, "/") {
		if seg == ".." {
			return fmt.Errorf("metrics.path %q must not contain '..' segments", path)
		}
	}
	return nil
}

func parseListenHostPort(addr string) (host string, port int, ok bool) {
	h, p, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || p == "" {
		return "", 0, false
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 0 || n > 65535 {
		return "", 0, false
	}
	return h, n, true
}

func normalizeListenHost(host string) (norm string, wildcard bool) {
	h := strings.TrimSpace(host)
	if h == "" || h == "0.0.0.0" || h == "::" {
		return "", true
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		u := ip.Unmap()
		if u.IsUnspecified() {
			return "", true
		}
		return u.String(), false
	}
	return strings.ToLower(h), false
}

// ListenersOverlap reports whether two "host:port" listener addresses bind overlapping TCP endpoints with the same non-zero port.
func ListenersOverlap(a, b string) bool {
	ha, pa, oka := parseListenHostPort(a)
	hb, pb, okb := parseListenHostPort(b)
	if !oka || !okb || pa == 0 || pb == 0 || pa != pb {
		return false
	}
	na, wa := normalizeListenHost(ha)
	nb, wb := normalizeListenHost(hb)
	if wa || wb {
		return true
	}
	return na == nb
}

// ValidateConfig normalises a freshly-parsed [Config] in place: drops devices
// without a Hostname, inherits grpc.command_timeout onto devices that omit
// command_timeout, and supplies loopback defaults for missing Source4/Source6.
// It returns an error for negative timeouts, invalid metrics listener settings,
// or a kept device that sets SSHCert without SSHKey.
func ValidateConfig(c *Config) error {
	if c.Grpc.CommandTimeout < 0 {
		return fmt.Errorf("grpc.command_timeout must not be negative")
	}
	if c.Communities.RefreshInterval < 0 {
		return fmt.Errorf("communities.refresh_interval must not be negative")
	}
	if c.Communities.RPKICDR.RefreshInterval < 0 {
		return fmt.Errorf("communities.rpki_cdr.refresh_interval must not be negative")
	}
	if c.Communities.WellKnownHTTP.CacheTTL < 0 {
		return fmt.Errorf("communities.well_known_http.cache_ttl must not be negative")
	}
	if c.Communities.WellKnownHTTP.NegativeTTL < 0 {
		return fmt.Errorf("communities.well_known_http.negative_ttl must not be negative")
	}
	switch strings.ToLower(strings.TrimSpace(c.Communities.WellKnownHTTP.Resolver)) {
	case "", "none", "peeringdb", "rdap":
	default:
		return fmt.Errorf("communities.well_known_http.resolver must be one of none, peeringdb, or rdap")
	}
	if c.Bmp.MaxConnections < 0 {
		return fmt.Errorf("bmp.max_connections must not be negative")
	}
	if c.Bmp.ReadTimeout < 0 {
		return fmt.Errorf("bmp.read_timeout must not be negative")
	}
	if c.Bmp.StaleTTL < 0 {
		return fmt.Errorf("bmp.stale_ttl must not be negative")
	}
	if c.Bmp.FlushInterval < 0 {
		return fmt.Errorf("bmp.flush_interval must not be negative")
	}
	if c.Bmp.FlushBatchSize < 0 {
		return fmt.Errorf("bmp.flush_batch_size must not be negative")
	}
	for _, entry := range c.Bmp.AllowedCIDRs {
		if _, err := netip.ParsePrefix(entry); err != nil {
			if _, aerr := netip.ParseAddr(entry); aerr != nil {
				return fmt.Errorf("bmp.allowed_cidrs entry %q: invalid IP or CIDR", entry)
			}
		}
	}
	if c.Metrics.Enabled {
		effListen := c.Metrics.EffectiveListen()
		if _, _, ok := parseListenHostPort(effListen); !ok {
			return fmt.Errorf("metrics.listen %q: invalid host:port", effListen)
		}
		if err := ValidateMetricsPath(c.Metrics.EffectivePath()); err != nil {
			return err
		}
		if c.Grpc.Listen != "" && ListenersOverlap(effListen, c.Grpc.Listen) {
			return fmt.Errorf("metrics.listen %q overlaps grpc.listen %q", effListen, c.Grpc.Listen)
		}
		if c.Bmp.Enabled {
			bmpListen := strings.TrimSpace(c.Bmp.Listen)
			if bmpListen == "" {
				bmpListen = ":11019"
			}
			if ListenersOverlap(effListen, bmpListen) {
				return fmt.Errorf("metrics.listen %q overlaps bmp.listen %q", effListen, bmpListen)
			}
		}
	}
	c.DroppedDevices = 0
	var valid []RouterConfig
	for _, v := range c.Devices {
		if v.Hostname == "" {
			c.DroppedDevices++
			continue
		}
		if v.CommandTimeout < 0 {
			return fmt.Errorf("device %q: command_timeout must not be negative", v.Name)
		}
		if v.CommandTimeout == 0 && c.Grpc.CommandTimeout > 0 {
			v.CommandTimeout = c.Grpc.CommandTimeout
		}
		if v.SSHCert != "" && v.SSHKey == "" {
			return fmt.Errorf("device %q: ssh_cert requires ssh_key", v.Name)
		}
		if v.HostKey != "" && v.KnownHosts != "" {
			return fmt.Errorf("device %q: host_key and known_hosts are mutually exclusive", v.Name)
		}
		if v.HostKey != "" {
			if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(v.HostKey)); err != nil {
				return fmt.Errorf("device %q: invalid host_key: %w", v.Name, err)
			}
		}
		if v.KnownHosts != "" {
			if _, err := knownhosts.New(v.KnownHosts); err != nil {
				return fmt.Errorf("device %q: invalid known_hosts %q: %w", v.Name, v.KnownHosts, err)
			}
		}
		if v.SSHPoolSize == 0 {
			v.SSHPoolSize = DefaultSSHPoolSize
		}
		if v.Source4 == nil {
			v.Source4, _ = NewIPNET("127.0.0.1")
		}
		if v.Source6 == nil {
			v.Source6, _ = NewIPNET("::1")
		}
		valid = append(valid, v)
	}
	c.Devices = valid
	return nil
}
