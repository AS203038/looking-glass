// Package webui hosts the runtime-config injector for the embedded WebUI.
package webui

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/AS203038/looking-glass/pkg/utils"
)

// EnvJS is the JSON shape serialised into `/_app/env.js`'s `env` object.
type EnvJS struct {
	// PageTitle is the document title shown in the browser tab.
	PageTitle string `json:"PUBLIC_PAGE_TITLE"`
	// HeaderText is the brand-bar text label.
	HeaderText string `json:"PUBLIC_HEADER_TEXT"`
	// HeaderLinks is the serialised header link list in "name|href,name|href" form.
	HeaderLinks string `json:"PUBLIC_HEADER_LINKS"`
	// HeaderLogo is the URL of the header logo image.
	HeaderLogo string `json:"PUBLIC_HEADER_LOGO"`
	// FooterText is the bottom-of-page text label.
	FooterText string `json:"PUBLIC_FOOTER_TEXT"`
	// FooterLinks is the serialised footer link list in "name|href,name|href" form.
	FooterLinks string `json:"PUBLIC_FOOTER_LINKS"`
	// FooterLogo is the URL of the footer logo image.
	FooterLogo string `json:"PUBLIC_FOOTER_LOGO"`
	// GrpcURL is the gRPC-Web endpoint the WebUI dials.
	GrpcURL string `json:"PUBLIC_GRPC_URL"`
	// LGVersion is the server's [utils.Version] string.
	LGVersion string `json:"PUBLIC_LG_VERSION"`
	// SentryDSN, when non-empty, enables the browser Sentry SDK.
	SentryDSN string `json:"PUBLIC_SENTRY_DSN"`
	// SentryEnv is the Sentry environment tag.
	SentryEnv string `json:"PUBLIC_SENTRY_ENV"`
	// SentrySampleRate is the traces-sample-rate in [0, 1].
	SentrySampleRate float64 `json:"PUBLIC_SENTRY_SAMPLE_RATE"`
	// SentryReplay enables Sentry Session Replay in the browser when true.
	SentryReplay bool `json:"PUBLIC_SENTRY_REPLAY"`
}

// ConfigInjector builds the `/_app/env.js` handler. The response body and
// content-hash ETag are precomputed from cfg at construction time and reused
// per request.
func ConfigInjector(cfg utils.WebConfig) http.Handler {
	envobj := EnvJS{
		PageTitle:   cfg.Title,
		HeaderText:  cfg.Header.Text,
		HeaderLinks: cfg.Header.LinksString(),
		HeaderLogo:  cfg.Header.Logo,
		FooterText:  cfg.Footer.Text,
		FooterLinks: cfg.Footer.LinksString(),
		FooterLogo:  cfg.Footer.Logo,
		GrpcURL:     cfg.GrpcURL,
		LGVersion:   utils.Version(),
	}
	if cfg.Sentry.Enabled {
		envobj.SentryDSN = cfg.Sentry.DSN
		envobj.SentryEnv = cfg.Sentry.Environment
		envobj.SentrySampleRate = cfg.Sentry.SampleRate
		envobj.SentryReplay = cfg.Sentry.Replay
	}
	envjson, _ := json.Marshal(envobj)
	envjs := []byte("export const env = " + string(envjson))
	return etagHandler("application/javascript", envjs)
}

// ManifestIcon describes a single icon entry in [WebManifest].
type ManifestIcon struct {
	// Src is the icon URL path.
	Src string `json:"src"`
	// Sizes specifies the pixel dimensions (e.g. "192x192").
	Sizes string `json:"sizes"`
	// Type is the icon MIME type.
	Type string `json:"type"`
	// Purpose declares intended icon usage (e.g. "any").
	Purpose string `json:"purpose,omitempty"`
}

// WebManifest is the JSON shape serialised into `/site.webmanifest`.
type WebManifest struct {
	// ID uniquely identifies the web application scope.
	ID string `json:"id"`
	// Name is the full application name shown during installation.
	Name string `json:"name"`
	// ShortName is the compact label used under home-screen/launcher icons.
	ShortName string `json:"short_name"`
	// Description summarizes the application's purpose.
	Description string `json:"description"`
	// StartURL is the navigation path loaded when launched from an icon.
	StartURL string `json:"start_url"`
	// Scope restricts navigation considered part of the installed app.
	Scope string `json:"scope"`
	// Display controls the browser chrome presentation mode.
	Display string `json:"display"`
	// ThemeColor sets the default OS toolbar/titlebar color.
	ThemeColor string `json:"theme_color"`
	// BackgroundColor sets the splash screen background color.
	BackgroundColor string `json:"background_color"`
	// Icons lists the available application icons.
	Icons []ManifestIcon `json:"icons"`
}

func manifestNames(cfg utils.WebConfig) (name, shortName string) {
	title := strings.TrimSpace(cfg.Title)
	header := strings.TrimSpace(cfg.Header.Text)
	if title == "" && header == "" {
		return "Looking Glass", "LG"
	}
	if title != "" {
		name = title
	} else {
		name = header
	}
	if len([]rune(name)) <= 12 {
		return name, name
	}
	if header != "" && len([]rune(header)) < len([]rune(name)) {
		return name, header
	}
	return name, name
}

// ManifestInjector builds the `/site.webmanifest` handler using operator branding
// from cfg. The response body and content-hash ETag are precomputed at
// construction time and reused per request.
func ManifestInjector(cfg utils.WebConfig) http.Handler {
	name, shortName := manifestNames(cfg)
	manifest := WebManifest{
		ID:              "/",
		Name:            name,
		ShortName:       shortName,
		Description:     "Network diagnostic looking glass for BGP, ping, and traceroute queries.",
		StartURL:        "/",
		Scope:           "/",
		Display:         "standalone",
		ThemeColor:      "#1e1e2e",
		BackgroundColor: "#1e1e2e",
		Icons: []ManifestIcon{
			{
				Src:     "/android-chrome-192x192.png",
				Sizes:   "192x192",
				Type:    "image/png",
				Purpose: "any",
			},
			{
				Src:     "/android-chrome-512x512.png",
				Sizes:   "512x512",
				Type:    "image/png",
				Purpose: "any",
			},
		},
	}
	body, _ := json.Marshal(manifest)
	return etagHandler("application/manifest+json", body)
}

func etagHandler(contentType string, body []byte) http.Handler {
	etag := fmt.Sprintf("\"%x\"", sha256.Sum256(body))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Write(body)
	})
}
