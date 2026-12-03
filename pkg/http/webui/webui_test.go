package webui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AS203038/looking-glass/pkg/utils"
)

// TestConfigInjector verifies that ConfigInjector correctly serializes
// the WebConfig structure to an exported Javascript env object, setting the
// proper javascript content-type header, and correctly mapping Sentry fields.
func TestConfigInjector(t *testing.T) {
	tests := []struct {
		name       string
		cfg        utils.WebConfig
		wantSentry bool
	}{
		{
			name: "Sentry Disabled",
			cfg: utils.WebConfig{
				Title: "Test LG",
				Header: utils.HFBlock{
					Text: "Test Header",
				},
				Footer: utils.HFBlock{
					Text: "Test Footer",
				},
				GrpcURL: "/grpc",
			},
			wantSentry: false,
		},
		{
			name: "Sentry Enabled with Replay",
			cfg: utils.WebConfig{
				Title: "Test LG",
				Header: utils.HFBlock{
					Text: "Test Header",
				},
				Footer: utils.HFBlock{
					Text: "Test Footer",
				},
				GrpcURL: "/grpc",
				Sentry: utils.SentryConfig{
					Enabled:     true,
					DSN:         "https://example.com/sentry",
					Environment: "production",
					SampleRate:  0.5,
					Replay:      true,
				},
			},
			wantSentry: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := ConfigInjector(tt.cfg)
			req := httptest.NewRequest(http.MethodGet, "/_app/env.js", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected HTTP 200, got %d", rec.Code)
			}

			if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
				t.Errorf("expected Cache-Control no-cache, got %q", cc)
			}
			etag := rec.Header().Get("ETag")
			if etag == "" {
				t.Errorf("expected non-empty ETag")
			}

			req304 := httptest.NewRequest(http.MethodGet, "/_app/env.js", nil)
			req304.Header.Set("If-None-Match", etag)
			rec304 := httptest.NewRecorder()
			handler.ServeHTTP(rec304, req304)
			if rec304.Code != http.StatusNotModified {
				t.Errorf("expected 304 Not Modified on matching ETag, got %d", rec304.Code)
			}

			contentType := rec.Header().Get("Content-Type")
			if contentType != "application/javascript" {
				t.Errorf("expected Content-Type application/javascript, got %q", contentType)
			}

			body := rec.Body.String()
			const prefix = "export const env = "
			if !strings.HasPrefix(body, prefix) {
				t.Fatalf("expected prefix %q, got %q", prefix, body)
			}

			jsonStr := strings.TrimPrefix(body, prefix)
			var env EnvJS
			if err := json.Unmarshal([]byte(jsonStr), &env); err != nil {
				t.Fatalf("failed to unmarshal JSON env payload: %v", err)
			}

			if env.PageTitle != tt.cfg.Title {
				t.Errorf("expected PageTitle %q, got %q", tt.cfg.Title, env.PageTitle)
			}

			if env.GrpcURL != tt.cfg.GrpcURL {
				t.Errorf("expected GrpcURL %q, got %q", tt.cfg.GrpcURL, env.GrpcURL)
			}

			if tt.wantSentry {
				if env.SentryDSN != tt.cfg.Sentry.DSN {
					t.Errorf("expected SentryDSN %q, got %q", tt.cfg.Sentry.DSN, env.SentryDSN)
				}
				if env.SentryEnv != tt.cfg.Sentry.Environment {
					t.Errorf("expected SentryEnv %q, got %q", tt.cfg.Sentry.Environment, env.SentryEnv)
				}
				if env.SentrySampleRate != tt.cfg.Sentry.SampleRate {
					t.Errorf("expected SentrySampleRate %f, got %f", tt.cfg.Sentry.SampleRate, env.SentrySampleRate)
				}
				if env.SentryReplay != tt.cfg.Sentry.Replay {
					t.Errorf("expected SentryReplay %v, got %v", tt.cfg.Sentry.Replay, env.SentryReplay)
				}
			} else {
				if env.SentryDSN != "" {
					t.Errorf("expected empty SentryDSN, got %q", env.SentryDSN)
				}
				if env.SentryReplay {
					t.Errorf("expected SentryReplay false when sentry disabled")
				}
			}
		})
	}

	h1 := ConfigInjector(utils.WebConfig{Title: "First"})
	h2 := ConfigInjector(utils.WebConfig{Title: "Second"})
	r1 := httptest.NewRecorder()
	r2 := httptest.NewRecorder()
	h1.ServeHTTP(r1, httptest.NewRequest(http.MethodGet, "/_app/env.js", nil))
	h2.ServeHTTP(r2, httptest.NewRequest(http.MethodGet, "/_app/env.js", nil))
	if r1.Header().Get("ETag") == r2.Header().Get("ETag") {
		t.Errorf("expected distinct ETags for distinct configs, got %q", r1.Header().Get("ETag"))
	}
}

// TestManifestInjector verifies that ManifestInjector renders a valid, branded
// web app manifest with content-hash ETag caching and 304 support.
func TestManifestInjector(t *testing.T) {
	tests := []struct {
		name          string
		cfg           utils.WebConfig
		wantName      string
		wantShortName string
	}{
		{
			name:          "empty config falls back to Looking Glass / LG",
			cfg:           utils.WebConfig{},
			wantName:      "Looking Glass",
			wantShortName: "LG",
		},
		{
			name:          "short title used for both name and short_name",
			cfg:           utils.WebConfig{Title: "AS203038 LG"},
			wantName:      "AS203038 LG",
			wantShortName: "AS203038 LG",
		},
		{
			name: "long title uses shorter header text as short_name",
			cfg: utils.WebConfig{
				Title:  "AS203038 Looking Glass",
				Header: utils.HFBlock{Text: "AS203038"},
			},
			wantName:      "AS203038 Looking Glass",
			wantShortName: "AS203038",
		},
		{
			name: "empty title falls back to header text",
			cfg: utils.WebConfig{
				Header: utils.HFBlock{Text: "AS203038"},
			},
			wantName:      "AS203038",
			wantShortName: "AS203038",
		},
		{
			name:          "long title without header text avoids truncation",
			cfg:           utils.WebConfig{Title: "Example Network Looking Glass"},
			wantName:      "Example Network Looking Glass",
			wantShortName: "Example Network Looking Glass",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler := ManifestInjector(tt.cfg)
			req := httptest.NewRequest(http.MethodGet, "/site.webmanifest", nil)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("expected HTTP 200, got %d", rec.Code)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/manifest+json" {
				t.Errorf("Content-Type = %q, want application/manifest+json", ct)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
				t.Errorf("Cache-Control = %q, want no-cache", cc)
			}
			etag := rec.Header().Get("ETag")
			if etag == "" {
				t.Errorf("expected non-empty ETag")
			}

			req304 := httptest.NewRequest(http.MethodGet, "/site.webmanifest", nil)
			req304.Header.Set("If-None-Match", etag)
			rec304 := httptest.NewRecorder()
			handler.ServeHTTP(rec304, req304)
			if rec304.Code != http.StatusNotModified {
				t.Errorf("expected 304 Not Modified, got %d", rec304.Code)
			}

			var m WebManifest
			if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
				t.Fatalf("failed to unmarshal manifest JSON: %v", err)
			}

			if m.ID != "/" || m.StartURL != "/" || m.Scope != "/" {
				t.Errorf("unexpected id/start_url/scope: %+v", m)
			}
			if m.Display != "standalone" {
				t.Errorf("Display = %q, want standalone", m.Display)
			}
			if m.ThemeColor != "#1e1e2e" || m.BackgroundColor != "#1e1e2e" {
				t.Errorf("unexpected colors: theme=%q bg=%q", m.ThemeColor, m.BackgroundColor)
			}
			if m.Name != tt.wantName {
				t.Errorf("Name = %q, want %q", m.Name, tt.wantName)
			}
			if m.ShortName != tt.wantShortName {
				t.Errorf("ShortName = %q, want %q", m.ShortName, tt.wantShortName)
			}
			if len(m.Icons) != 2 {
				t.Fatalf("expected 2 icons, got %d", len(m.Icons))
			}
			if m.Icons[0].Sizes != "192x192" || m.Icons[1].Sizes != "512x512" {
				t.Errorf("unexpected icon sizes: %+v", m.Icons)
			}
			for _, icon := range m.Icons {
				if icon.Purpose != "any" {
					t.Errorf("expected icon purpose 'any', got %q", icon.Purpose)
				}
			}
		})
	}

	h1 := ManifestInjector(utils.WebConfig{Title: "First LG"})
	h2 := ManifestInjector(utils.WebConfig{Title: "Second LG"})
	r1 := httptest.NewRecorder()
	r2 := httptest.NewRecorder()
	h1.ServeHTTP(r1, httptest.NewRequest(http.MethodGet, "/site.webmanifest", nil))
	h2.ServeHTTP(r2, httptest.NewRequest(http.MethodGet, "/site.webmanifest", nil))
	if r1.Header().Get("ETag") == r2.Header().Get("ETag") {
		t.Errorf("expected distinct ETags for distinct configs, got %q", r1.Header().Get("ETag"))
	}
}
