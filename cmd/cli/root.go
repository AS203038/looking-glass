package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// globalOpts holds flags that apply to every subcommand.
type globalOpts struct {
	IndexURL       string
	Instance       string
	Output         string // pretty | json | ndjson | raw
	Timeout        time.Duration
	NoColor        bool
	ForceColor     bool
	Quiet          bool
	Verbose        bool
	Update         bool
	RawCommunities bool
	APIVersion     string
}

var opts = &globalOpts{}

const (
	defaultIndexURL    = "https://raw.githubusercontent.com/AS203038/looking-glass/next/public_index.yaml"
	defaultTimeout     = 60 * time.Second
	streamMaxWallClock = 30 * time.Minute
)

// envOr returns the value of `env` if set and non-empty, otherwise `def`.
func envOr(env, def string) string {
	if v, ok := os.LookupEnv(env); ok && v != "" {
		return v
	}
	return def
}

// newRootCmd builds the top-level cobra command.
func newRootCmd() *cobra.Command {
	var pendingUpdate *pendingUpdateCheck
	root := &cobra.Command{
		Use:   "lg-cli",
		Short: "Command-line client for Looking Glass (BGP/network looking-glass) instances",
		Long: strings.TrimSpace(`
lg-cli is a command-line client for Looking Glass instances exposed over
ConnectRPC. It can list instances from the public index, enumerate routers,
and execute ping / traceroute / BGP queries against one or more routers.

Instance argument accepts (positional, -i/--instance, or LG_INSTANCE):
  - a public-index name (case-insensitive, e.g. as203038)
  - an ASN, with or without the "AS" prefix (e.g. 203038, AS203038)
  - a full URL (e.g. https://lg.example.com)

Router argument accepts:
  - a numeric router ID (e.g. 1)
  - a case-insensitive substring of the router name (e.g. rt1.sto1)
  - a comma-separated list of router IDs/names (e.g. ams-01,fra-01)
  - "all" to run against every healthy router on the instance
`),
		Example: strings.Trim(`
  lg-cli instances
  lg-cli routers as203038
  lg-cli ping as203038 rt1.sto1 1.1.1.1
  lg-cli traceroute as203038 ams-01,fra-01 8.8.8.8
  lg-cli -i as203038 bgp route all 8.8.8.0/24
`, "\n"),
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			switch opts.Output {
			case "pretty", "json", "ndjson", "raw":
			default:
				return fmt.Errorf("invalid --output %q: want one of pretty|json|ndjson|raw", opts.Output)
			}
			if opts.Quiet && opts.Verbose {
				return fmt.Errorf("--quiet and --verbose are mutually exclusive")
			}
			pendingUpdate = startBackgroundUpdateCheck(cmd)
			return nil
		},
		PersistentPostRun: func(cmd *cobra.Command, args []string) {
			finishUpdateCheckNotice(pendingUpdate, os.Stderr)
		},
	}

	root.PersistentFlags().StringVar(&opts.IndexURL, "index",
		envOr("LG_INDEX_URL", defaultIndexURL),
		"URL of the public Looking Glass index (env: LG_INDEX_URL)")
	root.PersistentFlags().StringVarP(&opts.Instance, "instance", "i",
		envOr("LG_INSTANCE", ""),
		"default Looking Glass instance name, ASN, or URL (env: LG_INSTANCE)")
	root.PersistentFlags().StringVarP(&opts.Output, "output", "o",
		envOr("LG_OUTPUT", "pretty"),
		"output format: pretty | json | ndjson | raw (env: LG_OUTPUT)")
	root.PersistentFlags().DurationVar(&opts.Timeout, "timeout",
		parseDurationOr(envOr("LG_TIMEOUT", ""), defaultTimeout),
		"request timeout (env: LG_TIMEOUT)")
	root.PersistentFlags().BoolVar(&opts.NoColor, "no-color",
		envOr("LG_NO_COLOR", "") != "" || envOr("NO_COLOR", "") != "",
		"disable ANSI colour in pretty output (env: LG_NO_COLOR or NO_COLOR)")
	root.PersistentFlags().BoolVar(&opts.ForceColor, "force-color", false,
		"force ANSI colour in pretty output")
	root.PersistentFlags().BoolVarP(&opts.Quiet, "quiet", "q", false,
		"suppress trailing timestamp footer and progress output")
	root.PersistentFlags().BoolVarP(&opts.Verbose, "verbose", "v", false,
		"verbose diagnostics to stderr")
	root.PersistentFlags().BoolVarP(&opts.Update, "update", "u", false,
		"force update of locally cached data (index and routers)")
	root.PersistentFlags().BoolVar(&opts.RawCommunities, "raw-communities",
		envOr("LG_RAW_COMMUNITIES", "") != "",
		"display raw numeric BGP communities instead of decoded labels (env: LG_RAW_COMMUNITIES)")
	root.PersistentFlags().StringVar(&opts.APIVersion, "api-version",
		envOr("LG_API_VERSION", ""),
		"microversion to request (default: auto-pinned from schema; env: LG_API_VERSION)")

	_ = root.RegisterFlagCompletionFunc("output", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{
			"pretty\tFormatted tables with ANSI colour on TTY",
			"json\tMachine-readable JSON",
			"ndjson\tStreaming newline-delimited JSON records",
			"raw\tUnprocessed router text output",
		}, cobra.ShellCompDirectiveNoFileComp
	})
	_ = root.RegisterFlagCompletionFunc("instance", completeInstances)

	root.AddCommand(
		newInstancesCmd(),
		newInfoCmd(),
		newRoutersCmd(),
		newPingCmd(),
		newTracerouteCmd(),
		newBGPCmd(),
		newVersionCmd(),
		newUpdateCmd(),
		newCompletionCmd(),
	)
	return root
}

// resolveInstanceArg extracts the instance and remaining positional arguments,
// allowing the instance to be omitted when -i/--instance or LG_INSTANCE is set.
func resolveInstanceArg(args []string, restCount int) (string, []string, error) {
	switch len(args) {
	case restCount + 1:
		return args[0], args[1:], nil
	case restCount:
		if strings.TrimSpace(opts.Instance) != "" {
			return opts.Instance, args, nil
		}
		return "", nil, fmt.Errorf("missing <instance> argument (pass it positionally, via -i/--instance, or set LG_INSTANCE)")
	default:
		return "", nil, fmt.Errorf("accepts %d arg(s) (or %d with -i/--instance), received %d",
			restCount+1, restCount, len(args))
	}
}

func parseDurationOr(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return def
	}
	return d
}

// cmdContext returns a context honouring --timeout and SIGINT/SIGTERM.
// The caller must defer the returned cancel.
func cmdContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	return sigCtx, func() {
		stop()
		cancel()
	}
}

// streamBaseContext returns a context bounded by streamMaxWallClock (or
// opts.Timeout when larger) and SIGINT/SIGTERM so long-running streams use
// opts.Timeout as a sliding idle-receive timeout instead of a 60s wall cap.
func streamBaseContext() (context.Context, context.CancelFunc) {
	maxWall := streamMaxWallClock
	if opts.Timeout > maxWall {
		maxWall = opts.Timeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), maxWall)
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	return sigCtx, func() {
		stop()
		cancel()
	}
}

// verbosef writes a diagnostic to stderr when --verbose is set.
func verbosef(format string, a ...any) {
	if !opts.Verbose {
		return
	}
	fmt.Fprintf(os.Stderr, "lg-cli: "+format+"\n", a...)
}
