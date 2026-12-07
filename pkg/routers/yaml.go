package routers

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"sync"
	"text/template"

	"github.com/AS203038/looking-glass/pkg/errs"
	"github.com/AS203038/looking-glass/pkg/logging"
	"github.com/AS203038/looking-glass/pkg/metrics"
	"github.com/AS203038/looking-glass/pkg/routers/parse"
	"github.com/AS203038/looking-glass/pkg/utils"
	yaml "gopkg.in/yaml.v2"
)

// tplLog is the component-tagged logger for template rendering events.
var tplLog = logging.Component("tpl")

// yamlLog is the component-tagged logger for YAML-loader events.
var yamlLog = logging.Component("yaml")

// Exit codes for fatal YAML-loader failures.
const (
	exitRouterDirRead     = 20
	exitRouterDirReadFile = 21
	exitRouterDirParse    = 22
	exitBuiltinDirRead    = 23
	exitBuiltinReadFile   = 24
	exitBuiltinParse      = 25
	exitRouterDirInvalid  = 26
	exitBuiltinInvalid    = 27
)

// Transports a template can select with `transport:`.
const (
	transportSSH     = "ssh"
	transportNetconf = "netconf"
)

// tplAttrs builds the slog attributes describing a single render attempt.
func tplAttrs(routerType, op string, cfg *utils.RouterConfig) []slog.Attr {
	attrs := []slog.Attr{
		slog.String("router_type", routerType),
		slog.String("op", op),
	}
	if cfg != nil {
		attrs = append(attrs,
			slog.String("router", cfg.Name),
			slog.String("vrf", cfg.VRF))
	}
	return attrs
}

// _tpl_data is the data context handed to every vendor-template render.
type _tpl_data struct {
	// Cfg is the per-device configuration.
	Cfg *utils.RouterConfig
	// IP is the validated IP/CIDR operand.
	IP *utils.IPNet
	// Community is the RFC 1997 standard BGP community in "ASN:VALUE" form.
	Community string
	// LargeCommunity is the RFC 8092 large community in "GLOBAL:LOCAL1:LOCAL2" form.
	LargeCommunity string
	// ASPath is the sanitised AS-path regex.
	ASPath string
	// peerIP is the IP address of the peer session.
	peerIP string
	// peerName is the administrative name of the peer session.
	peerName string
}

// PeerIP gives the peer address to a template, and fails the render when the request has none.
func (d _tpl_data) PeerIP() (string, error) {
	if d.peerIP == "" {
		return "", errs.PeerIPRequired
	}
	return d.peerIP, nil
}

// PeerName gives the peer name to a template, and fails the render when the request has none.
func (d _tpl_data) PeerName() (string, error) {
	if d.peerName == "" {
		return "", errs.PeerNameRequired
	}
	return d.peerName, nil
}

// peerRouteCommands holds the command lists for one peer_routes query type,
// keyed by peer IP family (IPv4, IPv6), peer name (Name), or fallback (Any).
type peerRouteCommands struct {
	Any  []string `yaml:"any"`
	IPv4 []string `yaml:"ipv4"`
	IPv6 []string `yaml:"ipv6"`
	Name []string `yaml:"name"`
}

// UnmarshalYAML decodes a YAML sequence into Any or a mapping into Any, IPv4, IPv6, and Name.
func (p *peerRouteCommands) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var list []string
	if err := unmarshal(&list); err == nil {
		p.Any = list
		return nil
	}
	type rawPeerRouteCommands peerRouteCommands
	var m rawPeerRouteCommands
	if err := unmarshal(&m); err != nil {
		return err
	}
	*p = peerRouteCommands(m)
	return nil
}

// commands selects the command list for peerIP and peerName, returning
// [errs.IPInvalid], [errs.PeerIPRequired], or [errs.PeerNameRequired] on invalid operands.
func (p peerRouteCommands) commands(peerIP, peerName string) ([]string, error) {
	if len(p.Any) == 0 && len(p.IPv4) == 0 && len(p.IPv6) == 0 && len(p.Name) == 0 {
		return nil, nil
	}
	if peerIP != "" {
		addr, err := netip.ParseAddr(peerIP)
		if err != nil {
			return nil, errs.IPInvalid
		}
		if addr.Is4() && len(p.IPv4) > 0 {
			return p.IPv4, nil
		}
		if addr.Is6() && len(p.IPv6) > 0 {
			return p.IPv6, nil
		}
		if len(p.Any) > 0 {
			return p.Any, nil
		}
		if len(p.Name) > 0 {
			return p.Name, nil
		}
		return nil, nil
	}
	if peerName != "" {
		if len(p.Name) > 0 {
			return p.Name, nil
		}
		if len(p.Any) > 0 {
			return p.Any, nil
		}
		return nil, errs.PeerIPRequired
	}
	if len(p.Any) > 0 {
		return p.Any, nil
	}
	if len(p.IPv4) > 0 || len(p.IPv6) > 0 {
		return nil, errs.PeerIPRequired
	}
	return nil, errs.PeerNameRequired
}

// parserSpec is the YAML projection of a per-operation parser declaration.
type parserSpec struct {
	// Kind selects the parser pipe: "raw", "textfsm", "native_json", or "builtin".
	Kind string `yaml:"kind"`
	// Template names the TextFSM template asset; used when Kind == "textfsm".
	Template string `yaml:"template"`
	// Schema selects the JSON normalisation schema; used when Kind == "native_json".
	Schema string `yaml:"schema"`
}

var yamlTplFuncs = template.FuncMap{
	"bird_community": func(c string) string {
		if a, v, ok := strings.Cut(c, ":"); ok && !strings.Contains(v, ":") {
			return "(" + a + ", " + v + ")"
		}
		return c
	},
	"bird_large_community": func(c string) string {
		if g, rest, ok := strings.Cut(c, ":"); ok {
			if l1, l2, ok2 := strings.Cut(rest, ":"); ok2 && !strings.Contains(l2, ":") {
				return "(" + g + ", " + l1 + ", " + l2 + ")"
			}
		}
		return c
	},
}

var tplBufPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

// Yaml is the [utils.Router] implementation that backs every shipped vendor template.
type Yaml struct {
	// Path is the source filename, used only for log messages.
	Path string
	// netconf is set by compile when the template selects the netconf transport.
	netconf *utils.NetconfSpec
	// compiledTpls caches parsed Go text/templates keyed by raw template string.
	compiledTpls sync.Map
	// Template holds the unmarshalled template body.
	Template struct {
		// Name is the unique template identifier.
		Name string `yaml:"name"`
		// Transport selects how commands reach the device: "ssh" (default) or "netconf".
		Transport string `yaml:"transport"`
		// Netconf configures the netconf transport. It is nil when the template has no netconf block.
		Netconf *struct {
			// RPC is the RPC body template; {{.Command}} is the XML-escaped command.
			RPC string `yaml:"rpc"`
			// Output is the local name of the reply elements that hold the command output.
			Output string `yaml:"output"`
			// Error is the local name of the reply elements whose text is added to the output as a command error.
			Error string `yaml:"error"`
		} `yaml:"netconf"`
		// Ping holds the ping command sequences, keyed by IP family.
		Ping struct {
			Any  []string `yaml:"any"`
			IPv4 []string `yaml:"ipv4"`
			IPv6 []string `yaml:"ipv6"`
		} `yaml:"ping"`
		// Traceroute holds the traceroute command sequences, keyed by IP family.
		Traceroute struct {
			Any  []string `yaml:"any"`
			IPv4 []string `yaml:"ipv4"`
			IPv6 []string `yaml:"ipv6"`
		} `yaml:"traceroute"`
		// BGP holds the BGP query command sequences.
		BGP struct {
			// Summary is the neighbour-summary command sequence.
			Summary        []string `yaml:"summary"`
			Route          []string `yaml:"route"`
			Community      []string `yaml:"community"`
			LargeCommunity []string `yaml:"largecommunity"`
			ASPath         []string `yaml:"aspath"`
			PeerRoutes     struct {
				Received   peerRouteCommands `yaml:"received"`
				Accepted   peerRouteCommands `yaml:"accepted"`
				Rejected   peerRouteCommands `yaml:"rejected"`
				Advertised peerRouteCommands `yaml:"advertised"`
			} `yaml:"peer_routes"`
		} `yaml:"bgp"`
		// Parsers is the per-operation parser declaration map.
		Parsers map[string]parserSpec `yaml:"parsers"`
	}
}

type readFS interface {
	ReadDir(name string) ([]fs.DirEntry, error)
	ReadFile(name string) ([]byte, error)
}

// compiledRouters embeds every `*.yml` file in this package directory.
//
//go:embed all:*.yml
var compiledRouters embed.FS

var compiledRoutersFS readFS = compiledRouters

// init populates the global template registry, first from the optional
// ROUTER_DIR directory (where loaded templates win on name collision)
// and then from the bundled `*.yml` files. Exits the process on any
// parse error.
func init() {
	loadCustomDir(os.Getenv("ROUTER_DIR"))
	loadBuiltin()
}

func loadCustomDir(rd string) {
	if rd == "" {
		return
	}
	files, err := os.ReadDir(rd)
	if err != nil {
		yamlLog.Error("could not read router dir",
			slog.String("dir", rd), slog.Any("err", err))
		os.Exit(exitRouterDirRead)
	}
	yamlLog.Info("loading routers from dir", slog.String("dir", rd))
	for _, file := range files {
		if file.IsDir() || (!strings.HasSuffix(file.Name(), ".yml") && !strings.HasSuffix(file.Name(), ".yaml")) {
			continue
		}
		y := &Yaml{Path: file.Name()}
		yamlFile, err := os.ReadFile(rd + "/" + y.Path)
		if err != nil {
			yamlLog.Error("could not read router file",
				slog.String("dir", rd),
				slog.String("path", y.Path),
				slog.Any("err", err))
			os.Exit(exitRouterDirReadFile)
		}
		err = yaml.Unmarshal(yamlFile, &y.Template)
		if err != nil {
			yamlLog.Error("could not unmarshal router file",
				slog.String("dir", rd),
				slog.String("path", y.Path),
				slog.Any("err", err))
			os.Exit(exitRouterDirParse)
		}
		if y.Template.Name == "" {
			yamlLog.Error("router name cannot be empty",
				slog.String("dir", rd),
				slog.String("path", y.Path))
			continue
		}
		if err := y.compile(); err != nil {
			yamlLog.Error("invalid router file",
				slog.String("dir", rd),
				slog.String("path", y.Path),
				slog.Any("err", err))
			os.Exit(exitRouterDirInvalid)
		}
		register(y.Template.Name, y)
		customTemplates.Add(1)
		yamlLog.Info("router registered",
			slog.String("router", y.Template.Name),
			slog.String("source", rd+"/"+y.Path))
	}
}

func loadBuiltin() {
	files, err := compiledRoutersFS.ReadDir(".")
	if err != nil {
		yamlLog.Error("could not read builtin dir", slog.Any("err", err))
		os.Exit(exitBuiltinDirRead)
	}
	for _, file := range files {
		y := &Yaml{Path: file.Name()}
		yamlFile, err := compiledRoutersFS.ReadFile(y.Path)
		if err != nil {
			yamlLog.Error("could not read builtin file",
				slog.String("path", y.Path),
				slog.Any("err", err))
			os.Exit(exitBuiltinReadFile)
		}
		err = yaml.Unmarshal(yamlFile, &y.Template)
		if err != nil {
			yamlLog.Error("could not unmarshal builtin file",
				slog.String("path", y.Path),
				slog.Any("err", err))
			os.Exit(exitBuiltinParse)
		}
		if err := y.compile(); err != nil {
			yamlLog.Error("invalid builtin file",
				slog.String("path", y.Path),
				slog.Any("err", err))
			os.Exit(exitBuiltinInvalid)
		}
		if _, ok := _routers[y.Template.Name]; !ok {
			register(y.Template.Name, y)
			builtinTemplates.Add(1)
			yamlLog.Info("router registered",
				slog.String("router", y.Template.Name),
				slog.String("source", "builtin:"+y.Path))
		} else {
			overrideTemplates.Add(1)
			yamlLog.Warn("router already registered; skipping builtin",
				slog.String("router", y.Template.Name),
				slog.String("source", "builtin:"+y.Path))
		}
	}
}

// compile checks the transport settings, prepares the NETCONF RPC
// template when selected, and warms the parsed command template cache.
func (rt *Yaml) compile() error {
	rt.warmTemplates()
	nc := rt.Template.Netconf
	switch rt.Template.Transport {
	case "", transportSSH:
		if nc != nil {
			return errors.New("netconf block requires transport: netconf")
		}
		return nil
	case transportNetconf:
		if nc == nil {
			return errors.New("netconf.rpc is required")
		}
		spec, err := utils.NewNetconfSpec(nc.RPC, nc.Output, nc.Error)
		if err != nil {
			return err
		}
		rt.netconf = spec
		return nil
	default:
		return fmt.Errorf("unknown transport %q (want %q or %q)",
			rt.Template.Transport, transportSSH, transportNetconf)
	}
}

func (rt *Yaml) warmTemplates() {
	groups := [][]string{
		rt.Template.Ping.Any,
		rt.Template.Ping.IPv4,
		rt.Template.Ping.IPv6,
		rt.Template.Traceroute.Any,
		rt.Template.Traceroute.IPv4,
		rt.Template.Traceroute.IPv6,
		rt.Template.BGP.Summary,
		rt.Template.BGP.Route,
		rt.Template.BGP.Community,
		rt.Template.BGP.LargeCommunity,
		rt.Template.BGP.ASPath,
		rt.Template.BGP.PeerRoutes.Received.Any,
		rt.Template.BGP.PeerRoutes.Received.IPv4,
		rt.Template.BGP.PeerRoutes.Received.IPv6,
		rt.Template.BGP.PeerRoutes.Received.Name,
		rt.Template.BGP.PeerRoutes.Accepted.Any,
		rt.Template.BGP.PeerRoutes.Accepted.IPv4,
		rt.Template.BGP.PeerRoutes.Accepted.IPv6,
		rt.Template.BGP.PeerRoutes.Accepted.Name,
		rt.Template.BGP.PeerRoutes.Rejected.Any,
		rt.Template.BGP.PeerRoutes.Rejected.IPv4,
		rt.Template.BGP.PeerRoutes.Rejected.IPv6,
		rt.Template.BGP.PeerRoutes.Rejected.Name,
		rt.Template.BGP.PeerRoutes.Advertised.Any,
		rt.Template.BGP.PeerRoutes.Advertised.IPv4,
		rt.Template.BGP.PeerRoutes.Advertised.IPv6,
		rt.Template.BGP.PeerRoutes.Advertised.Name,
	}
	for _, list := range groups {
		for _, raw := range list {
			_, _ = rt.compiledTemplate(raw)
		}
	}
}

func (rt *Yaml) compiledTemplate(raw string) (*template.Template, error) {
	if v, ok := rt.compiledTpls.Load(raw); ok {
		return v.(*template.Template), nil
	}
	tt, err := template.New(raw).Funcs(yamlTplFuncs).Parse(raw)
	if err != nil {
		return nil, err
	}
	actual, _ := rt.compiledTpls.LoadOrStore(raw, tt)
	return actual.(*template.Template), nil
}

// Netconf returns the NETCONF settings, or nil when the template uses SSH exec.
func (rt *Yaml) Netconf() *utils.NetconfSpec {
	return rt.netconf
}

// _tpl renders the command sequence for the named operation against data.
// Returns [errs.OperationUnknown] when the template defines no commands
// for the operation or when an individual command fails to render.
func (rt *Yaml) _tpl(name string, data _tpl_data) ([]string, error) {
	var tpl []string
	var ret []string
	switch name {
	case "ping":
		tpl = rt.Template.Ping.Any
		if data.IP.IsIPv4() {
			tpl = rt.Template.Ping.IPv4
		} else if data.IP.IsIPv6() {
			tpl = rt.Template.Ping.IPv6
		}
	case "traceroute":
		tpl = rt.Template.Traceroute.Any
		if data.IP.IsIPv4() {
			tpl = rt.Template.Traceroute.IPv4
		} else if data.IP.IsIPv6() {
			tpl = rt.Template.Traceroute.IPv6
		}
	case "bgp.summary":
		tpl = rt.Template.BGP.Summary
	case "bgp.route":
		tpl = rt.Template.BGP.Route
	case "bgp.community":
		tpl = rt.Template.BGP.Community
	case "bgp.largecommunity":
		tpl = rt.Template.BGP.LargeCommunity
	case "bgp.aspath":
		tpl = rt.Template.BGP.ASPath
	case "bgp.peer_routes.received":
		var err error
		if tpl, err = rt.Template.BGP.PeerRoutes.Received.commands(data.peerIP, data.peerName); err != nil {
			return nil, err
		}
	case "bgp.peer_routes.accepted":
		var err error
		if tpl, err = rt.Template.BGP.PeerRoutes.Accepted.commands(data.peerIP, data.peerName); err != nil {
			return nil, err
		}
	case "bgp.peer_routes.rejected":
		var err error
		if tpl, err = rt.Template.BGP.PeerRoutes.Rejected.commands(data.peerIP, data.peerName); err != nil {
			return nil, err
		}
	case "bgp.peer_routes.advertised":
		var err error
		if tpl, err = rt.Template.BGP.PeerRoutes.Advertised.commands(data.peerIP, data.peerName); err != nil {
			return nil, err
		}
	}
	if tpl == nil {
		metrics.RecordTemplateRenderError(rt.Template.Name, name, "undefined")
		attrs := tplAttrs(rt.Template.Name, name, data.Cfg)
		tplLog.LogAttrs(context.Background(), slog.LevelWarn, "operation not defined for router", attrs...)
		return nil, errs.OperationUnknown
	}
	ret = make([]string, 0, len(tpl))
	debugEnabled := tplLog.Enabled(context.Background(), slog.LevelDebug)
	for i, t := range tpl {
		tt, err := rt.compiledTemplate(t)
		if err != nil {
			metrics.RecordTemplateRenderError(rt.Template.Name, name, "parse_failed")
			attrs := tplAttrs(rt.Template.Name, name, data.Cfg)
			attrs = append(attrs,
				slog.Int("cmd_index", i),
				slog.String("raw", t),
				slog.Any("err", err))
			tplLog.LogAttrs(context.Background(), slog.LevelError, "parse failed", attrs...)
			return nil, errs.OperationUnknown
		}
		buf := tplBufPool.Get().(*bytes.Buffer)
		buf.Reset()
		err = tt.Execute(buf, data)
		if errors.Is(err, errs.PeerIPRequired) {
			metrics.RecordTemplateRenderError(rt.Template.Name, name, "missing_peer_ip")
			if buf.Cap() <= 4096 {
				tplBufPool.Put(buf)
			}
			return nil, err
		}
		if errors.Is(err, errs.PeerNameRequired) {
			metrics.RecordTemplateRenderError(rt.Template.Name, name, "missing_peer_name")
			if buf.Cap() <= 4096 {
				tplBufPool.Put(buf)
			}
			return nil, err
		}
		if err != nil {
			metrics.RecordTemplateRenderError(rt.Template.Name, name, "exec_failed")
			if buf.Cap() <= 4096 {
				tplBufPool.Put(buf)
			}
			attrs := tplAttrs(rt.Template.Name, name, data.Cfg)
			attrs = append(attrs,
				slog.Int("cmd_index", i),
				slog.String("raw", t),
				slog.Any("err", err))
			tplLog.LogAttrs(context.Background(), slog.LevelError, "execute failed", attrs...)
			return nil, errs.OperationUnknown
		}
		rendered := buf.String()
		if buf.Cap() <= 4096 {
			tplBufPool.Put(buf)
		}
		if debugEnabled {
			debugAttrs := tplAttrs(rt.Template.Name, name, data.Cfg)
			debugAttrs = append(debugAttrs,
				slog.Int("cmd_index", i),
				slog.String("rendered", rendered))
			tplLog.LogAttrs(context.Background(), slog.LevelDebug, "tpl render", debugAttrs...)
		}
		ret = append(ret, rendered)
	}
	return ret, nil
}

// Ping renders the ping command sequence for cfg and ip.
func (rt *Yaml) Ping(cfg *utils.RouterConfig, ip *utils.IPNet) ([]string, error) {
	return rt._tpl("ping", _tpl_data{Cfg: cfg, IP: ip})
}

// Traceroute renders the traceroute command sequence for cfg and ip.
func (rt *Yaml) Traceroute(cfg *utils.RouterConfig, ip *utils.IPNet) ([]string, error) {
	return rt._tpl("traceroute", _tpl_data{Cfg: cfg, IP: ip})
}

// BGPSummary renders the neighbour-summary command sequence for cfg.
func (rt *Yaml) BGPSummary(cfg *utils.RouterConfig) ([]string, error) {
	return rt._tpl("bgp.summary", _tpl_data{Cfg: cfg})
}

// BGPRoute renders the BGP-route lookup command sequence for cfg and ip.
func (rt *Yaml) BGPRoute(cfg *utils.RouterConfig, ip *utils.IPNet) ([]string, error) {
	return rt._tpl("bgp.route", _tpl_data{Cfg: cfg, IP: ip})
}

// BGPCommunity renders the standard-community lookup command sequence.
func (rt *Yaml) BGPCommunity(cfg *utils.RouterConfig, community string) ([]string, error) {
	return rt._tpl("bgp.community", _tpl_data{Cfg: cfg, Community: community})
}

// BGPLargeCommunity renders the large-community lookup command sequence.
func (rt *Yaml) BGPLargeCommunity(cfg *utils.RouterConfig, largeCommunity string) ([]string, error) {
	return rt._tpl("bgp.largecommunity", _tpl_data{Cfg: cfg, LargeCommunity: largeCommunity})
}

// BGPASPath renders the AS-path regex lookup command sequence.
func (rt *Yaml) BGPASPath(cfg *utils.RouterConfig, aspath string) ([]string, error) {
	return rt._tpl("bgp.aspath", _tpl_data{Cfg: cfg, ASPath: aspath})
}

// BGPPeerRoutes renders the peer session route lookup command sequence.
func (rt *Yaml) BGPPeerRoutes(cfg *utils.RouterConfig, peerIP, peerName, queryType string) ([]string, error) {
	var op string
	switch queryType {
	case "received":
		op = "bgp.peer_routes.received"
	case "accepted":
		op = "bgp.peer_routes.accepted"
	case "rejected":
		op = "bgp.peer_routes.rejected"
	case "advertised":
		op = "bgp.peer_routes.advertised"
	default:
		return nil, errs.OperationUnknown
	}
	return rt._tpl(op, _tpl_data{Cfg: cfg, peerIP: peerIP, peerName: peerName})
}

// Parser returns the parser declared for op together with its
// parser-private configuration. Templates that omit a `parsers:`
// entry return [parse.RawParser]. Unknown parser kinds fall back to raw.
func (rt *Yaml) Parser(op string) (parse.Parser, parse.Config) {
	spec, ok := rt.Template.Parsers[op]
	if !ok {
		return parse.RawParser{}, parse.Config{}
	}
	cfg := parse.Config{Template: spec.Template, Schema: spec.Schema}
	switch spec.Kind {
	case "", "raw":
		return parse.RawParser{}, parse.Config{}
	case "textfsm":
		return parse.TextFSMParser{}, cfg
	case "native_json":
		return parse.JSONParser{}, cfg
	case "builtin":
		return parse.BuiltinParser{}, cfg
	default:
		yamlLog.Warn("unknown parser kind; falling back to raw",
			slog.String("kind", spec.Kind),
			slog.String("router_type", rt.Template.Name),
			slog.String("op", op))
		return parse.RawParser{}, parse.Config{}
	}
}
