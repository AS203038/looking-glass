package communities

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/AS203038/looking-glass/pkg/utils"
)

const (
	defaultFetchTimeout = 5 * time.Second
	defaultMaxBodyBytes = 2 << 20 // 2 MiB
	defaultMaxRedirects = 3
	fetcherUserAgent    = "as203038-looking-glass/communities"
)

// Fetcher performs SSRF-hardened, bounded HTTPS fetches for remote community definitions.
type Fetcher struct {
	Client                *http.Client
	MaxBytes              int64
	allowInsecureForTests bool
}

// NewFetcher returns a production SSRF-safe Fetcher.
func NewFetcher(timeout time.Duration) *Fetcher {
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	f := &Fetcher{
		MaxBytes: defaultMaxBodyBytes,
	}
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 15 * time.Second,
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if f.allowInsecureForTests {
				return dialer.DialContext(ctx, network, addr)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			if literal, perr := netip.ParseAddr(host); perr == nil {
				if isBlockedIP(literal) {
					metrics.RecordCommunitySSRFBlocked("non_public_ip")
					return nil, fmt.Errorf("blocked non-public destination IP %s for host %s", literal, host)
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(literal.String(), port))
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			if len(ips) == 0 {
				return nil, fmt.Errorf("no IP addresses resolved for host %s", host)
			}
			for i, ip := range ips {
				// Go's LookupNetIP wraps LookupIP ([]net.IP) with AddrFromSlice, which
				// leaves cgo-resolved IPv4 addresses as 4-in-6 (::ffff:a.b.c.d).
				ip = ip.Unmap()
				if isBlockedIP(ip) {
					metrics.RecordCommunitySSRFBlocked("non_public_ip")
					return nil, fmt.Errorf("blocked non-public destination IP %s for host %s", ip, host)
				}
				ips[i] = ip
			}
			// Dial the verified public IP directly to prevent DNS rebinding.
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
		},
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		IdleConnTimeout:       30 * time.Second,
	}
	f.Client = &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= defaultMaxRedirects {
				metrics.RecordCommunitySSRFBlocked("too_many_redirects")
				return errors.New("too many redirects")
			}
			if !f.allowInsecureForTests && !strings.EqualFold(req.URL.Scheme, "https") {
				metrics.RecordCommunitySSRFBlocked("non_https")
				return fmt.Errorf("redirect to non-https scheme %q rejected", req.URL.Scheme)
			}
			if !f.allowInsecureForTests {
				if err := checkAllowedPort(req.URL); err != nil {
					metrics.RecordCommunitySSRFBlocked("non_443_port")
					return err
				}
			}
			return nil
		},
	}
	return f
}

func checkAllowedPort(u *url.URL) error {
	if p := u.Port(); p != "" && p != "443" {
		return fmt.Errorf("non-443 port %q rejected", p)
	}
	return nil
}

func isBlockedIP(ip netip.Addr) bool {
	return utils.IsNonPublicIP(ip)
}

// FetchBytes retrieves raw bytes from rawURL enforcing HTTPS (unless test mode),
// public-IP checks, timeout, and size cap.
func (f *Fetcher) FetchBytes(ctx context.Context, rawURL string) ([]byte, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("invalid URL %q: %w", rawURL, err)
	}
	if !f.allowInsecureForTests && !strings.EqualFold(u.Scheme, "https") {
		metrics.RecordCommunitySSRFBlocked("non_https")
		return nil, fmt.Errorf("refusing non-https URL %q", rawURL)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		metrics.RecordCommunitySSRFBlocked("non_https")
		return nil, fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("URL %q missing hostname", rawURL)
	}
	if !f.allowInsecureForTests {
		if err := checkAllowedPort(u); err != nil {
			metrics.RecordCommunitySSRFBlocked("non_443_port")
			return nil, fmt.Errorf("URL %q: %w", rawURL, err)
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/yang-data+json, application/json, application/yaml, text/yaml;q=0.9")
	req.Header.Set("User-Agent", fetcherUserAgent)

	resp, err := f.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}

	limit := f.MaxBytes
	if limit <= 0 {
		limit = defaultMaxBodyBytes
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		metrics.RecordCommunitySSRFBlocked("body_too_large")
		return nil, fmt.Errorf("response from %s exceeds %d bytes", rawURL, limit)
	}
	return body, nil
}

// FetchDocument fetches, parses, and ASN-validates a remote draft-10 community document.
func (f *Fetcher) FetchDocument(ctx context.Context, rawURL string, expectedASN uint32) (*Document, error) {
	body, err := f.FetchBytes(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	doc, err := ParseDocument(body)
	if err != nil {
		return nil, err
	}
	if expectedASN != 0 {
		if IsPrivateASN(expectedASN) {
			metrics.RecordCommunitySSRFBlocked("asn_mismatch")
			return nil, fmt.Errorf("refusing external community definition for private ASN %d", expectedASN)
		}
		if doc.AutonomousSystemID != 0 && doc.AutonomousSystemID != expectedASN {
			metrics.RecordCommunitySSRFBlocked("asn_mismatch")
			return nil, fmt.Errorf("ASN mismatch in %s: document declares AS%d, expected AS%d",
				rawURL, doc.AutonomousSystemID, expectedASN)
		}
		if doc.AutonomousSystemID == 0 {
			doc.AutonomousSystemID = expectedASN
		}
	}
	return doc, nil
}
