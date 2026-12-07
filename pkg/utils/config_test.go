package utils

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// TestVersion verifies that the Version function behaves correctly in untracked and tagged modes.
func TestVersion(t *testing.T) {
	_version = "" // Reset cached version
	v1 := Version()
	if !strings.HasPrefix(v1, "untracked+") {
		t.Errorf("expected dev version prefix untracked+, got %q", v1)
	}

	// Mock release build
	_version = ""
	release = "1.9.0"
	v2 := Version()
	if v2 != "1.9.0" {
		t.Errorf("expected version to be exactly release build %q, got %q", "1.9.0", v2)
	}

	// Restore default
	_version = ""
	release = "untracked"
}

// TestSecurityTxtConfigString verifies that the security.txt rendering works correctly.
func TestSecurityTxtConfigString(t *testing.T) {
	s := &SecurityTxtConfig{
		Contact:            "mailto:security@example.com",
		Encryption:         "https://keybase.io/example",
		Acknowledgements:   "https://example.com/thanks",
		PreferredLanguages: "en, fr",
		Canonical:          "https://example.com/.well-known/security.txt",
		Policy:             "https://example.com/policy",
		Hiring:             "https://example.com/jobs",
		CSAF:               "https://example.com/csaf",
	}

	rendered := s.String()
	if !strings.Contains(rendered, "Contact: mailto:security@example.com") {
		t.Errorf("missing Contact line in rendered output")
	}
	if !strings.Contains(rendered, "Acknowledgements: https://example.com/thanks") {
		t.Errorf("missing Acknowledgements line in rendered output")
	}
	if !strings.Contains(rendered, "Preferred-Languages: en, fr") {
		t.Errorf("missing Preferred-Languages line in rendered output")
	}
}

// TestLinksString verifies serializing of links.
func TestLinksString(t *testing.T) {
	hf := HFBlock{
		Links: []Link{
			{Text: "GitHub", URL: "https://github.com"},
			{Text: "Privacy", URL: "/privacy"},
		},
	}
	serialized := hf.LinksString()
	expected := "GitHub|https://github.com,Privacy|/privacy"
	if serialized != expected {
		t.Errorf("LinksString() = %q, want %q", serialized, expected)
	}
}

// TestParseConfigYaml verifies parsing config file and validating it.
func TestParseConfigYaml(t *testing.T) {
	// 1. Invalid path
	_, err := ParseConfigYaml("non-existent-config.yaml")
	if err == nil {
		t.Errorf("expected error parsing non-existent file")
	}

	// 1b. Test ParseConfigYaml with invalid YAML syntax
	invalidYaml := `
devices:
  - name: "Router1"
  this-is-not-valid-yaml-!
`
	tmpInvalid, err := os.CreateTemp("", "lg-config-invalid-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpInvalid.Name())

	if _, err := tmpInvalid.Write([]byte(invalidYaml)); err != nil {
		t.Fatal(err)
	}
	tmpInvalid.Close()

	_, err = ParseConfigYaml(tmpInvalid.Name())
	if err == nil {
		t.Errorf("expected error unmarshaling invalid YAML")
	}

	// 2. Valid config content
	validYaml := `
devices:
  - name: "Router1"
    hostname: "10.0.0.1"
    type: "frrouting"
  - name: "RouterInvalid"
    type: "arista_eos" # host is empty, should be removed
grpc:
  enabled: true
  listen: "0.0.0.0:443"
`
	tmp, err := os.CreateTemp("", "lg-config-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write([]byte(validYaml)); err != nil {
		t.Fatal(err)
	}
	tmp.Close()

	cfg, err := ParseConfigYaml(tmp.Name())
	if err != nil {
		t.Fatalf("unexpected error parsing valid yaml: %v", err)
	}

	// RouterInvalid must have been removed since Hostname is empty, leaving only 1 device
	if len(cfg.Devices) != 1 {
		t.Errorf("len(Devices) = %d, want 1", len(cfg.Devices))
	}

	d := cfg.Devices[0]
	if d.Name != "Router1" {
		t.Errorf("expected device name Router1, got %q", d.Name)
	}

	// Check fallback loopback Source IPs
	if d.Source4 == nil || d.Source4.IP != "127.0.0.1" {
		t.Errorf("expected fallback Source4 127.0.0.1, got %v", d.Source4)
	}
	if d.Source6 == nil || d.Source6.IP != "::1" {
		t.Errorf("expected fallback Source6 ::1, got %v", d.Source6)
	}
}

// TestRouterConfigHasSSHCredentials verifies that HasSSHCredentials accurately identifies whether required credentials are set.
func TestRouterConfigHasSSHCredentials(t *testing.T) {
	tests := []struct {
		name     string
		config   RouterConfig
		expected bool
	}{
		{
			name:     "no credentials at all",
			config:   RouterConfig{Name: "rt1"},
			expected: false,
		},
		{
			name:     "username only",
			config:   RouterConfig{Name: "rt2", Username: "user1"},
			expected: true,
		},
		{
			name:     "password only",
			config:   RouterConfig{Name: "rt3", Password: "pass"},
			expected: false,
		},
		{
			name:     "ssh key only",
			config:   RouterConfig{Name: "rt4", SSHKey: "/path/to/key"},
			expected: false,
		},
		{
			name:     "username and password",
			config:   RouterConfig{Name: "rt5", Username: "user1", Password: "pass"},
			expected: true,
		},
		{
			name:     "username and ssh key",
			config:   RouterConfig{Name: "rt6", Username: "user1", SSHKey: "/path/to/key"},
			expected: true,
		},
		{
			name:     "all credentials",
			config:   RouterConfig{Name: "rt7", Username: "user1", Password: "pass", SSHKey: "/path/to/key"},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.config.HasSSHCredentials(); got != tt.expected {
				t.Errorf("RouterConfig.HasSSHCredentials() = %v, want %v", got, tt.expected)
			}
		})
	}
}

// TestCommandTimeoutConfig verifies YAML parsing, inheritance from grpc.command_timeout,
// per-device overrides, and rejection of negative or invalid durations.
func TestCommandTimeoutConfig(t *testing.T) {
	writeTmp := func(t *testing.T, body string) string {
		t.Helper()
		f, err := os.CreateTemp("", "lg-config-timeout-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(f.Name()) })
		if _, err := f.WriteString(body); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return f.Name()
	}

	cfg, err := ParseConfigYaml(writeTmp(t, `
grpc:
  enabled: true
  command_timeout: 50s
devices:
  - name: "inherited"
    hostname: "10.0.0.1:22"
  - name: "overridden"
    hostname: "10.0.0.2:22"
    command_timeout: 2m
`))
	if err != nil {
		t.Fatalf("ParseConfigYaml valid timeout config: %v", err)
	}
	if cfg.Grpc.CommandTimeout != 50*time.Second {
		t.Errorf("Grpc.CommandTimeout = %v, want 50s", cfg.Grpc.CommandTimeout)
	}
	if got := cfg.Devices[0].CommandTimeout; got != 50*time.Second {
		t.Errorf("inherited device CommandTimeout = %v, want 50s", got)
	}
	if got := cfg.Devices[1].CommandTimeout; got != 2*time.Minute {
		t.Errorf("overridden device CommandTimeout = %v, want 2m", got)
	}

	// Unset everywhere leaves device CommandTimeout at 0 and commandTimeout() returns default.
	cfgDefault, err := ParseConfigYaml(writeTmp(t, `
devices:
  - name: "defaulted"
    hostname: "10.0.0.3:22"
`))
	if err != nil {
		t.Fatalf("ParseConfigYaml default timeout config: %v", err)
	}
	if got := cfgDefault.Devices[0].CommandTimeout; got != 0 {
		t.Errorf("defaulted device CommandTimeout = %v, want 0", got)
	}
	if got := cfgDefault.Devices[0].commandTimeout(60 * time.Second); got != 60*time.Second {
		t.Errorf("commandTimeout(60s) = %v, want 60s", got)
	}

	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "negative grpc.command_timeout",
			yaml: "grpc:\n  command_timeout: -5s\ndevices: []\n",
			want: "grpc.command_timeout must not be negative",
		},
		{
			name: "negative device command_timeout",
			yaml: "devices:\n  - name: \"rt1\"\n    hostname: \"10.0.0.1:22\"\n    command_timeout: -1s\n",
			want: `device "rt1": command_timeout must not be negative`,
		},
		{
			name: "invalid duration string",
			yaml: "grpc:\n  command_timeout: not-a-duration\ndevices: []\n",
			want: "cannot unmarshal",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseConfigYaml(writeTmp(t, tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ParseConfigYaml err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

// TestCommunitiesConfig verifies defaults, YAML parsing, and validation of the communities block.
func TestCommunitiesConfig(t *testing.T) {
	var def CommunitiesConfig
	if !def.IsEnabled() || !def.IsWellKnownIANAEnabled() {
		t.Fatal("expected CommunitiesConfig defaults to be enabled")
	}

	f, err := os.CreateTemp("", "lg-config-comm-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(f.Name())
	_, _ = f.WriteString(`
devices: []
communities:
  enabled: true
  local_dir: "/etc/lg/communities"
  refresh_interval: 10m
  well_known_iana: false
  rpki_cdr:
    enabled: true
    feed_url: "https://rpki.example/cdrs.json"
    refresh_interval: 30m
  well_known_http:
    enabled: true
    domains:
      64497: "example.net"
    resolver: "peeringdb"
    cache_ttl: 6h
    negative_ttl: 30m
  publish:
    enabled: true
    asn: 64497
`)
	f.Close()

	cfg, err := ParseConfigYaml(f.Name())
	if err != nil {
		t.Fatalf("ParseConfigYaml communities: %v", err)
	}
	if !cfg.Communities.IsEnabled() || cfg.Communities.IsWellKnownIANAEnabled() {
		t.Errorf("unexpected enabled flags: enabled=%v iana=%v",
			cfg.Communities.IsEnabled(), cfg.Communities.IsWellKnownIANAEnabled())
	}
	if cfg.Communities.WellKnownHTTP.Domains[64497] != "example.net" {
		t.Errorf("domains = %+v", cfg.Communities.WellKnownHTTP.Domains)
	}
	if !cfg.Communities.Publish.Enabled || cfg.Communities.Publish.ASN != 64497 {
		t.Errorf("publish = %+v", cfg.Communities.Publish)
	}

	// Invalid resolver fails validation.
	bad := &Config{
		Communities: CommunitiesConfig{
			WellKnownHTTP: WellKnownHTTPConfig{Resolver: "invalid"},
		},
	}
	if err := ValidateConfig(bad); err == nil {
		t.Fatal("expected invalid well_known_http.resolver error")
	}
}

// TestBMPConfigValidation verifies BMPConfig and RouterConfig.BMPAddress parsing and validation.
func TestBMPConfigValidation(t *testing.T) {
	writeTmp := func(t *testing.T, body string) string {
		t.Helper()
		f, err := os.CreateTemp("", "lg-config-bmp-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(f.Name()) })
		if _, err := f.WriteString(body); err != nil {
			t.Fatal(err)
		}
		f.Close()
		return f.Name()
	}

	cfg, err := ParseConfigYaml(writeTmp(t, `
devices:
  - name: "rt1"
    hostname: "10.0.0.1:22"
    bmp_address: "198.51.100.0/24"
bmp:
  enabled: true
  listen: ":11019"
  max_connections: 128
  read_timeout: 5m
  stale_ttl: 2m
  flush_interval: 200ms
  flush_batch_size: 512
  allowed_cidrs:
    - "198.51.100.0/24"
    - "2001:db8::1"
  strict_router_match: true
`))
	if err != nil {
		t.Fatalf("ParseConfigYaml valid BMP config: %v", err)
	}
	if cfg.Devices[0].BMPAddress != "198.51.100.0/24" {
		t.Errorf("BMPAddress = %q, want 198.51.100.0/24", cfg.Devices[0].BMPAddress)
	}
	if !cfg.Bmp.Enabled || cfg.Bmp.Listen != ":11019" || cfg.Bmp.MaxConnections != 128 ||
		cfg.Bmp.ReadTimeout != 5*time.Minute || cfg.Bmp.StaleTTL != 2*time.Minute ||
		cfg.Bmp.FlushInterval != 200*time.Millisecond || cfg.Bmp.FlushBatchSize != 512 ||
		!cfg.Bmp.StrictRouterMatch || len(cfg.Bmp.AllowedCIDRs) != 2 {
		t.Errorf("unexpected BMP config: %+v", cfg.Bmp)
	}

	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "negative max_connections",
			yaml: "bmp:\n  max_connections: -1\ndevices: []\n",
			want: "bmp.max_connections must not be negative",
		},
		{
			name: "negative read_timeout",
			yaml: "bmp:\n  read_timeout: -1s\ndevices: []\n",
			want: "bmp.read_timeout must not be negative",
		},
		{
			name: "negative stale_ttl",
			yaml: "bmp:\n  stale_ttl: -1s\ndevices: []\n",
			want: "bmp.stale_ttl must not be negative",
		},
		{
			name: "negative flush_interval",
			yaml: "bmp:\n  flush_interval: -1ms\ndevices: []\n",
			want: "bmp.flush_interval must not be negative",
		},
		{
			name: "negative flush_batch_size",
			yaml: "bmp:\n  flush_batch_size: -10\ndevices: []\n",
			want: "bmp.flush_batch_size must not be negative",
		},
		{
			name: "invalid allowed_cidrs entry",
			yaml: "bmp:\n  allowed_cidrs:\n    - \"not-an-ip\"\ndevices: []\n",
			want: "bmp.allowed_cidrs entry \"not-an-ip\": invalid IP or CIDR",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseConfigYaml(writeTmp(t, tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ParseConfigYaml err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

// TestSSHHostKeyConfigValidation verifies optional host_key and known_hosts validation.
func TestSSHHostKeyConfigValidation(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	authKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))

	dir := t.TempDir()
	khPath := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(khPath, []byte(knownhosts.Line([]string{"10.0.0.1:22"}, sshPub)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	writeCfg := func(t *testing.T, body string) string {
		t.Helper()
		p := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_")+".yaml")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	if cfg, err := ParseConfigYaml(writeCfg(t, "devices:\n  - name: rt1\n    hostname: 10.0.0.1:22\n    host_key: \""+authKey+"\"\n")); err != nil {
		t.Fatalf("valid host_key failed: %v", err)
	} else if cfg.Devices[0].HostKey != authKey {
		t.Errorf("HostKey = %q, want %q", cfg.Devices[0].HostKey, authKey)
	}

	if cfg, err := ParseConfigYaml(writeCfg(t, "devices:\n  - name: rt1\n    hostname: 10.0.0.1:22\n    known_hosts: \""+khPath+"\"\n")); err != nil {
		t.Fatalf("valid known_hosts failed: %v", err)
	} else if cfg.Devices[0].KnownHosts != khPath {
		t.Errorf("KnownHosts = %q, want %q", cfg.Devices[0].KnownHosts, khPath)
	}

	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "invalid-host-key",
			yaml: "devices:\n  - name: rt1\n    hostname: 10.0.0.1:22\n    host_key: not-a-key\n",
			want: "invalid host_key",
		},
		{
			name: "missing-known-hosts",
			yaml: "devices:\n  - name: rt1\n    hostname: 10.0.0.1:22\n    known_hosts: " + filepath.Join(dir, "missing") + "\n",
			want: "invalid known_hosts",
		},
		{
			name: "mutually-exclusive",
			yaml: "devices:\n  - name: rt1\n    hostname: 10.0.0.1:22\n    host_key: \"" + authKey + "\"\n    known_hosts: \"" + khPath + "\"\n",
			want: "mutually exclusive",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseConfigYaml(writeCfg(t, tc.yaml))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

// TestDefaultSSHPoolSizeConfig verifies omitted/0 ssh_pool_size defaults to DefaultSSHPoolSize,
// explicit positive values are preserved, and negative values disable pooling.
func TestDefaultSSHPoolSizeConfig(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "pool.yaml")
	err := os.WriteFile(cfgPath, []byte(`
devices:
  - name: omitted
    hostname: 10.0.0.1:22
  - name: zero
    hostname: 10.0.0.2:22
    ssh_pool_size: 0
  - name: positive
    hostname: 10.0.0.3:22
    ssh_pool_size: 12
  - name: disabled
    hostname: 10.0.0.4:22
    ssh_pool_size: -1
`), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfigYaml(cfgPath)
	if err != nil {
		t.Fatalf("ParseConfigYaml: %v", err)
	}
	if cfg.Devices[0].SSHPoolSize != DefaultSSHPoolSize {
		t.Errorf("omitted SSHPoolSize = %d, want %d", cfg.Devices[0].SSHPoolSize, DefaultSSHPoolSize)
	}
	if cfg.Devices[1].SSHPoolSize != DefaultSSHPoolSize {
		t.Errorf("zero SSHPoolSize = %d, want %d", cfg.Devices[1].SSHPoolSize, DefaultSSHPoolSize)
	}
	if cfg.Devices[2].SSHPoolSize != 12 {
		t.Errorf("positive SSHPoolSize = %d, want 12", cfg.Devices[2].SSHPoolSize)
	}
	if cfg.Devices[3].SSHPoolSize != -1 {
		t.Errorf("disabled SSHPoolSize = %d, want -1", cfg.Devices[3].SSHPoolSize)
	}
}

// TestMetricsConfigDefaultsAndValidation verifies MetricsConfig defaults, overlap checks, path validation, and DroppedDevices tracking.
func TestMetricsConfigDefaultsAndValidation(t *testing.T) {
	var mc MetricsConfig
	if mc.EffectiveListen() != DefaultMetricsListen || mc.EffectiveListen() != ":9090" {
		t.Errorf("EffectiveListen() = %q, want %q (:9090)", mc.EffectiveListen(), DefaultMetricsListen)
	}
	if mc.EffectivePath() != DefaultMetricsPath {
		t.Errorf("EffectivePath() = %q, want %q", mc.EffectivePath(), DefaultMetricsPath)
	}
	if !mc.IsGoRuntimeEnabled() {
		t.Errorf("IsGoRuntimeEnabled() = false, want true when nil")
	}
	f := false
	mc.GoRuntime = &f
	if mc.IsGoRuntimeEnabled() {
		t.Errorf("IsGoRuntimeEnabled() = true, want false when explicitly false")
	}

	// Disabled metrics config does not fail even with overlapping listen or bad path.
	disabledCfg := &Config{
		Grpc: GrpcConfig{Listen: ":9090"},
		Metrics: MetricsConfig{
			Enabled: false,
			Listen:  ":9090",
			Path:    "bad-path",
		},
		Devices: []RouterConfig{
			{Name: "drop-me", Hostname: ""},
			{Name: "keep-me", Hostname: "10.0.0.1:22"},
		},
	}
	if err := ValidateConfig(disabledCfg); err != nil {
		t.Fatalf("disabled metrics ValidateConfig unexpected error: %v", err)
	}
	if disabledCfg.DroppedDevices != 1 || len(disabledCfg.Devices) != 1 {
		t.Errorf("DroppedDevices = %d len(Devices) = %d, want 1 and 1", disabledCfg.DroppedDevices, len(disabledCfg.Devices))
	}

	// Valid enabled metrics config passes.
	validCfg := &Config{
		Grpc: GrpcConfig{Listen: ":8080"},
		Bmp:  BMPConfig{Enabled: true, Listen: ""},
		Metrics: MetricsConfig{
			Enabled:    true,
			Listen:     "127.0.0.1:9090",
			Path:       "/prom/metrics",
			PerPeerBMP: true,
		},
	}
	if err := ValidateConfig(validCfg); err != nil {
		t.Fatalf("valid enabled metrics ValidateConfig error: %v", err)
	}

	// Distinct IPs on same port do not overlap; ephemeral port 0 does not overlap.
	if ListenersOverlap("127.0.0.1:9090", "127.0.0.2:9090") {
		t.Errorf("distinct loopback IPs should not overlap")
	}
	if ListenersOverlap("127.0.0.1:0", ":0") {
		t.Errorf("ephemeral port 0 should not overlap")
	}
	if !ListenersOverlap("[::]:9090", "127.0.0.1:9090") {
		t.Errorf("wildcard IPv6 and loopback on same port should overlap")
	}
	if !ListenersOverlap("LocalHost:9090", "localhost:9090") {
		t.Errorf("case-insensitive hostnames on same port should overlap")
	}

	cases := []struct {
		name string
		cfg  Config
		want string
	}{
		{
			name: "invalid-listen",
			cfg:  Config{Metrics: MetricsConfig{Enabled: true, Listen: "bad-listen"}},
			want: "invalid host:port",
		},
		{
			name: "out-of-range-port",
			cfg:  Config{Metrics: MetricsConfig{Enabled: true, Listen: "127.0.0.1:70000"}},
			want: "invalid host:port",
		},
		{
			name: "path-no-leading-slash",
			cfg:  Config{Metrics: MetricsConfig{Enabled: true, Path: "metrics"}},
			want: "must start with '/'",
		},
		{
			name: "path-double-slash",
			cfg:  Config{Metrics: MetricsConfig{Enabled: true, Path: "//metrics"}},
			want: "must not start with '//'",
		},
		{
			name: "path-query",
			cfg:  Config{Metrics: MetricsConfig{Enabled: true, Path: "/metrics?a=1"}},
			want: "query, fragment, or backslash",
		},
		{
			name: "path-whitespace",
			cfg:  Config{Metrics: MetricsConfig{Enabled: true, Path: "/met rics"}},
			want: "whitespace or control",
		},
		{
			name: "path-dotdot",
			cfg:  Config{Metrics: MetricsConfig{Enabled: true, Path: "/metrics/../secret"}},
			want: "'..' segments",
		},
		{
			name: "overlap-grpc",
			cfg: Config{
				Grpc:    GrpcConfig{Listen: ":8080"},
				Metrics: MetricsConfig{Enabled: true, Listen: "127.0.0.1:8080"},
			},
			want: "overlaps grpc.listen",
		},
		{
			name: "overlap-bmp-default",
			cfg: Config{
				Grpc:    GrpcConfig{Listen: ":8080"},
				Bmp:     BMPConfig{Enabled: true},
				Metrics: MetricsConfig{Enabled: true, Listen: "127.0.0.1:11019"},
			},
			want: "overlaps bmp.listen",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateConfig(&tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ValidateConfig() error = %v, want substring %q", err, tc.want)
			}
		})
	}
	if err := ValidateMetricsPath(""); err == nil {
		t.Errorf("ValidateMetricsPath(\"\") = nil, want error")
	}
}
