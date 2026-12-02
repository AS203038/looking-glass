package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
)

const multiRouterConcurrency = 6

type collectedOpResult struct {
	Router      *pb.Router
	Raw         string
	Timestamp   time.Time
	Parsed      any
	ParserKind  pb.ParserKind
	ParseStatus pb.ParseStatus
	Elapsed     time.Duration
	Err         error
}

type multiRouterJSONEntry struct {
	RouterID    int64  `json:"router_id"`
	RouterName  string `json:"router_name"`
	Location    string `json:"location,omitempty"`
	Result      string `json:"result,omitempty"`
	Timestamp   string `json:"timestamp,omitempty"`
	Parsed      any    `json:"parsed,omitempty"`
	ParserKind  string `json:"parser_kind,omitempty"`
	ParseStatus string `json:"parse_status,omitempty"`
	Error       string `json:"error,omitempty"`
}

// execMultiRouter runs fn concurrently across routers (bounded by multiRouterConcurrency)
// and emits ordered pretty, json, ndjson, or raw output.
func execMultiRouter(
	ctx context.Context,
	routers []*pb.Router,
	fn func(context.Context, *pb.Router) collectedOpResult,
) error {
	results := make([]collectedOpResult, len(routers))
	total := len(routers)
	var doneCount atomic.Int64

	spin := newSpinner(fmt.Sprintf("Querying %d routers… 0/%d done", total, total))
	defer spin.Stop()

	sem := make(chan struct{}, multiRouterConcurrency)
	var wg sync.WaitGroup
	for i, rt := range routers {
		wg.Add(1)
		go func(idx int, router *pb.Router) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = collectedOpResult{Router: router, Err: ctx.Err()}
				return
			}
			started := time.Now()
			res := fn(ctx, router)
			res.Router = router
			if res.Elapsed == 0 {
				res.Elapsed = time.Since(started)
			}
			results[idx] = res
			n := doneCount.Add(1)
			spin.Update(fmt.Sprintf("Querying %d routers… %d/%d done", total, n, total))
		}(i, rt)
	}
	wg.Wait()
	spin.Stop()

	return renderMultiRouterResults(results)
}

func renderMultiRouterResults(results []collectedOpResult) error {
	var failCount int
	for _, r := range results {
		if r.Err != nil {
			failCount++
		}
	}

	switch opts.Output {
	case "raw":
		for i, r := range results {
			if i > 0 {
				fmt.Fprintln(os.Stdout)
			}
			name := r.Router.GetName()
			if name == "" {
				name = fmt.Sprintf("router-%d", r.Router.GetId())
			}
			fmt.Fprintf(os.Stdout, "# === %s ===\n", name)
			if r.Err != nil {
				fmt.Fprintf(os.Stderr, "Error (%s): %s\n", name, formatCLIError(r.Err))
				continue
			}
			if _, err := io.WriteString(os.Stdout, r.Raw); err != nil {
				return err
			}
			if len(r.Raw) > 0 && r.Raw[len(r.Raw)-1] != '\n' {
				fmt.Fprintln(os.Stdout)
			}
		}

	case "json":
		out := make([]multiRouterJSONEntry, 0, len(results))
		for _, r := range results {
			entry := multiRouterJSONEntry{
				RouterID:   r.Router.GetId(),
				RouterName: r.Router.GetName(),
				Location:   r.Router.GetLocation(),
			}
			if r.Err != nil {
				entry.Error = formatCLIError(r.Err)
			} else {
				entry.Result = r.Raw
				if !r.Timestamp.IsZero() {
					entry.Timestamp = r.Timestamp.Format(time.RFC3339)
				}
				entry.Parsed = r.Parsed
				entry.ParserKind = parserKindLabel(r.ParserKind)
				entry.ParseStatus = parseStatusLabel(r.ParseStatus)
			}
			out = append(out, entry)
		}
		if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
			return err
		}

	case "ndjson":
		enc := json.NewEncoder(os.Stdout)
		for _, r := range results {
			if err := encodeMultiRouterNDJSON(enc, r); err != nil {
				return err
			}
		}

	default: // pretty
		for i, r := range results {
			if i > 0 {
				fmt.Fprintln(os.Stdout)
			}
			printRouterBanner(os.Stdout, r.Router)
			if r.Err != nil {
				errPrefix := colorize("Error:", ansiBold+ansiRed)
				fmt.Fprintf(os.Stdout, "%s %s\n", errPrefix, formatCLIError(r.Err))
				continue
			}
			if err := printParsedResultPrettyOnly(r.Raw, r.Timestamp, r.Parsed, r.ParserKind, r.ParseStatus, r.Elapsed); err != nil {
				return err
			}
		}
	}

	if failCount > 0 {
		return fmt.Errorf("%d of %d router(s) failed", failCount, len(results))
	}
	return nil
}

func printParsedResultPrettyOnly(
	raw string,
	ts time.Time,
	parsed any,
	kind pb.ParserKind,
	status pb.ParseStatus,
	elapsed time.Duration,
) error {
	if parsed == nil || status != pb.ParseStatus_PARSE_STATUS_OK {
		if _, err := io.WriteString(os.Stdout, raw); err != nil {
			return err
		}
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Fprintln(os.Stdout)
		}
		return nil
	}
	switch p := parsed.(type) {
	case *pb.PingStats:
		printPingPretty(p)
	case *pb.TracerouteParsed:
		printTraceroutePretty(p)
	case *pb.BGPSummaryParsed:
		printBGPSummaryPretty(p)
	case *pb.BGPPaths:
		printBGPPathsPretty(p)
	default:
		if _, err := io.WriteString(os.Stdout, raw); err != nil {
			return err
		}
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Fprintln(os.Stdout)
		}
	}
	if !opts.Quiet && elapsed > 0 {
		msg := fmt.Sprintf("elapsed: %s", fmtElapsed(elapsed))
		if label := parserKindLabel(kind); label != "" {
			msg += " · parser: " + label
		}
		if !ts.IsZero() {
			msg = "ts: " + ts.Format(time.RFC3339) + " · " + msg
		}
		fmt.Fprintln(os.Stderr, colorizeStderr(msg, ansiDim))
	}
	return nil
}

func encodeMultiRouterNDJSON(enc *json.Encoder, r collectedOpResult) error {
	if r.Err != nil {
		return enc.Encode(map[string]any{
			"router_id":   r.Router.GetId(),
			"router_name": r.Router.GetName(),
			"error":       formatCLIError(r.Err),
		})
	}
	if r.Parsed == nil || r.ParseStatus != pb.ParseStatus_PARSE_STATUS_OK {
		return enc.Encode(multiRouterJSONEntry{
			RouterID:    r.Router.GetId(),
			RouterName:  r.Router.GetName(),
			Location:    r.Router.GetLocation(),
			Result:      r.Raw,
			Timestamp:   r.Timestamp.Format(time.RFC3339),
			ParserKind:  parserKindLabel(r.ParserKind),
			ParseStatus: parseStatusLabel(r.ParseStatus),
		})
	}

	emitAnnotated := func(rec any) error {
		b, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			return err
		}
		m["router_id"] = r.Router.GetId()
		m["router_name"] = r.Router.GetName()
		return enc.Encode(m)
	}

	switch p := r.Parsed.(type) {
	case *pb.PingStats:
		return emitAnnotated(p)
	case *pb.TracerouteParsed:
		for _, h := range p.GetHops() {
			if err := emitAnnotated(h); err != nil {
				return err
			}
		}
		return nil
	case *pb.BGPSummaryParsed:
		for _, peer := range p.GetPeers() {
			if err := emitAnnotated(peer); err != nil {
				return err
			}
		}
		return nil
	case *pb.BGPPaths:
		for _, path := range p.GetPaths() {
			if err := emitAnnotated(path); err != nil {
				return err
			}
		}
		return nil
	default:
		return enc.Encode(multiRouterJSONEntry{
			RouterID:    r.Router.GetId(),
			RouterName:  r.Router.GetName(),
			Location:    r.Router.GetLocation(),
			Result:      r.Raw,
			Timestamp:   r.Timestamp.Format(time.RFC3339),
			Parsed:      r.Parsed,
			ParserKind:  parserKindLabel(r.ParserKind),
			ParseStatus: parseStatusLabel(r.ParseStatus),
		})
	}
}
