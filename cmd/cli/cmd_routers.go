package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	pb "github.com/AS203038/looking-glass/protobuf/lookingglass/v0"
	"github.com/spf13/cobra"
)

// routerView is the JSON shape emitted for `routers` and `info`.
type routerView struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Location  string `json:"location"`
	Healthy   bool   `json:"healthy"`
	BMPActive bool   `json:"bmp_active,omitempty"`
	Timestamp string `json:"timestamp"`
}

// newRoutersCmd builds the `routers <instance>` subcommand.
func newRoutersCmd() *cobra.Command {
	var (
		healthyOnly bool
		bmpOnly     bool
		location    string
	)

	cmd := &cobra.Command{
		Use:   "routers [<instance>]",
		Short: "List the routers exposed by a Looking Glass instance",
		Long: "List every router exposed by the chosen instance, including the " +
			"latest health-check status and timestamp. Use the ID or NAME from " +
			"this list as the <router> argument to ping/traceroute/bgp commands.",
		Example: strings.Trim(`
  lg-cli routers as203038
  lg-cli routers as203038 --healthy --location ams
  lg-cli -i as203038 routers --bmp
`, "\n"),
		Args:              cobra.RangeArgs(0, 1),
		ValidArgsFunction: completeInstanceOnly,
		RunE: func(cmd *cobra.Command, args []string) error {
			instanceArg, _, err := resolveInstanceArg(args, 0)
			if err != nil {
				return err
			}

			ctx, cancel := cmdContext()
			defer cancel()

			spin := newSpinner("Fetching routers…")
			defer spin.Stop()

			lg, err := resolveInstance(ctx, instanceArg)
			if err != nil {
				spin.Stop()
				return err
			}
			client := newClient(lg)

			routers, err := fetchAllRouters(ctx, client, lg.URL, true)
			spin.Stop()
			if err != nil {
				return err
			}

			locNeedle := strings.ToLower(strings.TrimSpace(location))
			filtered := make([]*pb.Router, 0, len(routers))
			for _, rt := range routers {
				if healthyOnly && !rt.GetHealth().GetHealthy() {
					continue
				}
				if bmpOnly && !rt.GetBmpActive() {
					continue
				}
				if locNeedle != "" && !strings.Contains(strings.ToLower(rt.GetLocation()), locNeedle) {
					continue
				}
				filtered = append(filtered, rt)
			}

			switch opts.Output {
			case "json":
				out := make([]routerView, 0, len(filtered))
				for _, rt := range filtered {
					out = append(out, routerView{
						ID:        rt.GetId(),
						Name:      rt.GetName(),
						Location:  rt.GetLocation(),
						Healthy:   rt.GetHealth().GetHealthy(),
						BMPActive: rt.GetBmpActive(),
						Timestamp: rt.GetHealth().GetTimestamp().AsTime().Format(time.RFC3339),
					})
				}
				return printJSON(out)
			case "raw":
				for _, rt := range filtered {
					fmt.Printf("%d\t%s\n", rt.GetId(), rt.GetName())
				}
				return nil
			default:
				hasAnyBMP := false
				healthyCount := 0
				unknownCount := 0
				for _, rt := range filtered {
					if rt.GetBmpActive() {
						hasAnyBMP = true
					}
					h := rt.GetHealth()
					if h == nil || h.GetTimestamp() == nil {
						unknownCount++
					} else if h.GetHealthy() {
						healthyCount++
					}
				}

				tw := newTabWriter(os.Stdout)
				if hasAnyBMP {
					fmt.Fprintln(tw, cBold+"ID\tNAME\tLOCATION\tHEALTH\tBMP\tLAST CHECK"+cReset)
				} else {
					fmt.Fprintln(tw, cBold+"ID\tNAME\tLOCATION\tHEALTH\tLAST CHECK"+cReset)
				}
				for _, rt := range filtered {
					h := rt.GetHealth()
					var healthMsg, sColor string
					ts := "-"
					switch {
					case h == nil || h.GetTimestamp() == nil:
						healthMsg = "? unknown"
						sColor = cDim
					case h.GetHealthy():
						healthMsg = "✓ healthy"
						sColor = cGreen
						ts = fmtRelativeTime(h.GetTimestamp().AsTime())
					default:
						healthMsg = "✗ unhealthy"
						sColor = cRed
						ts = fmtRelativeTime(h.GetTimestamp().AsTime())
					}

					loc := sanitizeTableCell(rt.GetLocation())
					if loc == "" {
						loc = "—"
					}
					rtName := sanitizeTableCell(rt.GetName())

					if hasAnyBMP {
						bmpCol := cDim + "—" + cReset
						if rt.GetBmpActive() {
							bmpCol = cCyan + "BMP" + cReset
						}
						fmt.Fprintf(tw, "%d\t%s\t%s\t%s%s%s\t%s\t%s\n",
							rt.GetId(), rtName, loc,
							sColor, healthMsg, cReset, bmpCol, ts)
					} else {
						fmt.Fprintf(tw, "%d\t%s\t%s\t%s%s%s\t%s\n",
							rt.GetId(), rtName, loc,
							sColor, healthMsg, cReset, ts)
					}
				}
				if err := tw.Flush(); err != nil {
					return err
				}
				if !opts.Quiet {
					unhealthyCount := len(filtered) - healthyCount - unknownCount
					summary := fmt.Sprintf("%d router(s) · %d healthy", len(filtered), healthyCount)
					if unhealthyCount > 0 {
						summary += fmt.Sprintf(", %d unhealthy", unhealthyCount)
					}
					if unknownCount > 0 {
						summary += fmt.Sprintf(", %d unknown", unknownCount)
					}
					fmt.Fprintln(os.Stderr, colorizeStderr(summary, ansiDim))
				}
				return nil
			}
		},
	}

	cmd.Flags().BoolVar(&healthyOnly, "healthy", false, "show only healthy routers")
	cmd.Flags().BoolVar(&bmpOnly, "bmp", false, "show only routers with active BMP telemetry")
	cmd.Flags().StringVar(&location, "location", "", "filter routers by location substring")
	return cmd
}
