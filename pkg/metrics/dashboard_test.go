package metrics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

type dashboardDoc struct {
	SchemaVersion int    `json:"schemaVersion"`
	Title         string `json:"title"`
	UID           string `json:"uid"`
	Templating    struct {
		List []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"list"`
	} `json:"templating"`
	Panels []dashboardPanel `json:"panels"`
}

type dashboardPanel struct {
	ID      int              `json:"id"`
	Type    string           `json:"type"`
	Title   string           `json:"title"`
	GridPos dashboardGridPos `json:"gridPos"`
	Targets []struct {
		RefID        string `json:"refId"`
		Expr         string `json:"expr"`
		LegendFormat string `json:"legendFormat"`
		Format       string `json:"format"`
		Instant      bool   `json:"instant"`
	} `json:"targets"`
	FieldConfig struct {
		Overrides []struct {
			Matcher struct {
				ID      string          `json:"id"`
				Options json.RawMessage `json:"options"`
			} `json:"matcher"`
		} `json:"overrides"`
	} `json:"fieldConfig"`
	Panels []dashboardPanel `json:"panels"`
}

type dashboardGridPos struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

var metricTokenRE = regexp.MustCompile(`\blooking_glass_[a-z0-9_]+\b`)
var descFQNameRE = regexp.MustCompile(`fqName:\s*"([^"]+)"`)

// collectRegisteredMetricNames returns all looking_glass_* metric family names
// registered on a fully initialized [Registry] together with the subset that
// are histograms.
func collectRegisteredMetricNames(t *testing.T, reg *Registry) (map[string]struct{}, map[string]struct{}) {
	t.Helper()
	names := make(map[string]struct{})
	histograms := make(map[string]struct{})

	for _, c := range reg.collectors() {
		_, isHistVec := c.(*prometheus.HistogramVec)
		_, isHist := c.(prometheus.Histogram)
		descCh := make(chan *prometheus.Desc, 8)
		c.Describe(descCh)
		close(descCh)
		for d := range descCh {
			if m := descFQNameRE.FindStringSubmatch(d.String()); len(m) == 2 {
				names[m[1]] = struct{}{}
				if isHistVec || isHist {
					histograms[m[1]] = struct{}{}
				}
			}
		}
	}

	if err := RegisterRouterCollector(reg, func() []RouterSnapshot {
		return []RouterSnapshot{{Router: "r1", Type: "junos", Location: "fra", Transport: "ssh", HasSSH: true, HostKeyMode: "insecure", Healthy: true}}
	}); err != nil {
		t.Fatalf("RegisterRouterCollector: %v", err)
	}
	if err := RegisterSSHPoolCollector(reg, func() []SSHPoolSnapshot {
		return []SSHPoolSnapshot{{Router: "r1", MaxSize: 5, InUse: 1, Idle: 2}}
	}); err != nil {
		t.Fatalf("RegisterSSHPoolCollector: %v", err)
	}
	if err := RegisterRedisPoolCollector(reg, func() RedisPoolSnapshot {
		return RedisPoolSnapshot{Hits: 1, TotalConns: 1}
	}); err != nil {
		t.Fatalf("RegisterRedisPoolCollector: %v", err)
	}
	if err := RegisterBMPCollector(reg, func() BMPSnapshot {
		return BMPSnapshot{
			ActiveConnections: 1,
			MaxConnections:    256,
			QueueCapacity:     1024,
			Sessions:          []BMPSessionSnapshot{{Router: "r1", Matched: true}},
			Peers:             []BMPPeerSnapshot{{Router: "r1", PeerIP: "192.0.2.1", PeerASN: 64512, Up: true}},
		}
	}); err != nil {
		t.Fatalf("RegisterBMPCollector: %v", err)
	}
	if err := RegisterCommunitiesCollector(reg, func() CommunitiesSnapshot {
		return CommunitiesSnapshot{LocalDocuments: 1}
	}); err != nil {
		t.Fatalf("RegisterCommunitiesCollector: %v", err)
	}

	fams, err := reg.Registerer().(*prometheus.Registry).Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, mf := range fams {
		names[mf.GetName()] = struct{}{}
	}
	return names, histograms
}

// resolveMetricBase checks whether a PromQL metric token matches a registered family
// directly or as a histogram _bucket/_sum/_count suffix, returning its base metric name.
func resolveMetricBase(tok string, registered, histograms map[string]struct{}) (string, bool) {
	if _, ok := registered[tok]; ok {
		return tok, true
	}
	for _, suf := range []string{"_bucket", "_sum", "_count"} {
		if strings.HasSuffix(tok, suf) {
			base := strings.TrimSuffix(tok, suf)
			if _, ok := histograms[base]; ok {
				return base, true
			}
		}
	}
	return "", false
}

var nonRPCOpMetrics = []string{
	"looking_glass_parse_",
	"looking_glass_template_render_errors_total",
	"looking_glass_rpc_cache_requests_total",
	"looking_glass_rpc_cache_writes_total",
	"looking_glass_rpc_cache_entry_bytes",
	"looking_glass_bmp_queries_total",
	"looking_glass_bmp_query_duration_seconds",
}

// TestGrafanaDashboard verifies the reference Grafana dashboard structure, template variables, grid geometry, and PromQL metric parity.
func TestGrafanaDashboard(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "deploy", "grafana", "looking-glass-dashboard.json"))
	if err != nil {
		t.Fatalf("read dashboard json: %v", err)
	}

	var doc dashboardDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal dashboard json: %v", err)
	}
	if doc.SchemaVersion < 39 {
		t.Fatalf("schemaVersion = %d, want >= 39", doc.SchemaVersion)
	}
	if doc.Title == "" || doc.UID == "" {
		t.Fatalf("dashboard title/uid must be non-empty")
	}

	vars := make(map[string]struct{}, len(doc.Templating.List))
	for _, v := range doc.Templating.List {
		vars[v.Name] = struct{}{}
	}
	for _, req := range []string{"datasource", "job", "instance", "router", "op"} {
		if _, ok := vars[req]; !ok {
			t.Fatalf("missing template variable %q", req)
		}
	}

	reg := New(Options{GoRuntime: true, PerPeerBMP: true, Version: "test"})
	registered, histograms := collectRegisteredMetricNames(t, reg)
	referenced := make(map[string]struct{}, len(registered))
	ids := make(map[int]string)
	var allPanels []dashboardPanel

	var walk func(panels []dashboardPanel)
	walk = func(panels []dashboardPanel) {
		for _, p := range panels {
			if prev, dup := ids[p.ID]; dup {
				t.Fatalf("duplicate panel id %d (%q vs %q)", p.ID, prev, p.Title)
			}
			ids[p.ID] = p.Title
			if p.GridPos.W <= 0 || p.GridPos.W > 24 || p.GridPos.X < 0 || p.GridPos.X+p.GridPos.W > 24 || p.GridPos.H <= 0 {
				t.Fatalf("panel %q (id=%d) has invalid gridPos %+v", p.Title, p.ID, p.GridPos)
			}
			allPanels = append(allPanels, p)

			refIDs := make(map[string]struct{}, len(p.Targets))
			legends := make(map[string]struct{}, len(p.Targets))
			for i, tgt := range p.Targets {
				if tgt.RefID == "" {
					t.Errorf("panel %q (id=%d) target[%d] has empty refId", p.Title, p.ID, i)
				} else if _, dup := refIDs[tgt.RefID]; dup {
					t.Errorf("panel %q (id=%d) has duplicate refId %q", p.Title, p.ID, tgt.RefID)
				} else {
					refIDs[tgt.RefID] = struct{}{}
				}

				if p.Type == "timeseries" {
					if tgt.LegendFormat == "" {
						t.Errorf("timeseries panel %q (id=%d) target %q has empty legendFormat", p.Title, p.ID, tgt.RefID)
					} else if _, dup := legends[tgt.LegendFormat]; dup {
						t.Errorf("timeseries panel %q (id=%d) has duplicate legendFormat %q", p.Title, p.ID, tgt.LegendFormat)
					} else {
						legends[tgt.LegendFormat] = struct{}{}
					}
				}

				if p.Type == "table" {
					if tgt.Format != "table" || !tgt.Instant {
						t.Errorf("table panel %q (id=%d) target %q must set format=\"table\" and instant=true (got format=%q instant=%v)", p.Title, p.ID, tgt.RefID, tgt.Format, tgt.Instant)
					}
				}

				for _, tok := range metricTokenRE.FindAllString(tgt.Expr, -1) {
					base, ok := resolveMetricBase(tok, registered, histograms)
					if !ok {
						t.Errorf("panel %q references unknown metric %q in expr %q", p.Title, tok, tgt.Expr)
					} else {
						referenced[base] = struct{}{}
					}
				}

				if strings.Contains(tgt.Expr, `op=~"$op"`) {
					for _, bad := range nonRPCOpMetrics {
						if strings.Contains(tgt.Expr, bad) {
							t.Errorf("panel %q (id=%d) target %q filters non-RPC metric %s with op=~\"$op\"", p.Title, p.ID, tgt.RefID, bad)
						}
					}
				}
			}

			for _, ov := range p.FieldConfig.Overrides {
				if ov.Matcher.ID == "byFrameRefID" {
					var targetRef string
					if err := json.Unmarshal(ov.Matcher.Options, &targetRef); err != nil {
						t.Errorf("panel %q (id=%d) has non-string byFrameRefID options %s: %v", p.Title, p.ID, string(ov.Matcher.Options), err)
						continue
					}
					if _, ok := refIDs[targetRef]; !ok {
						t.Errorf("panel %q (id=%d) override byFrameRefID=%q does not match any target refId", p.Title, p.ID, targetRef)
					}
				}
			}

			if len(p.Panels) > 0 {
				walk(p.Panels)
			}
		}
	}
	walk(doc.Panels)

	for i := 0; i < len(allPanels); i++ {
		a := allPanels[i]
		for j := i + 1; j < len(allPanels); j++ {
			b := allPanels[j]
			if a.GridPos.X < b.GridPos.X+b.GridPos.W &&
				b.GridPos.X < a.GridPos.X+a.GridPos.W &&
				a.GridPos.Y < b.GridPos.Y+b.GridPos.H &&
				b.GridPos.Y < a.GridPos.Y+a.GridPos.H {
				t.Errorf("panels %q (id=%d, %+v) and %q (id=%d, %+v) overlap", a.Title, a.ID, a.GridPos, b.Title, b.ID, b.GridPos)
			}
		}
	}

	var missing []string
	for name := range registered {
		if !strings.HasPrefix(name, "looking_glass_") {
			continue
		}
		if _, ok := referenced[name]; !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf("registered looking_glass_* metrics unreferenced by dashboard: %v", missing)
	}

	if len(ids) < 20 {
		t.Fatalf("expected at least 20 panels/rows, got %d", len(ids))
	}
}
