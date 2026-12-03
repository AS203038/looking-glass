package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// newInstancesCmd builds the `instances` subcommand.
func newInstancesCmd() *cobra.Command {
	var filter string

	cmd := &cobra.Command{
		Use:   "instances",
		Short: "List Looking Glass instances from the public index",
		Long: "List every Looking Glass entry in the public index " +
			"(--index / LG_INDEX_URL). Useful for discovering what `<instance>` " +
			"values you can pass to other commands.",
		Example: strings.Trim(`
  lg-cli instances
  lg-cli instances --filter de
  lg-cli -o json instances
`, "\n"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, cancel := cmdContext()
			defer cancel()

			spin := newSpinner("Fetching public Looking Glass index…")
			idx, err := fetchIndex(ctx)
			spin.Stop()
			if err != nil {
				return err
			}

			entries := idx.LookingGlasses
			if needle := strings.ToLower(strings.TrimSpace(filter)); needle != "" {
				var matched []LookingGlass
				for _, lg := range entries {
					if strings.Contains(strings.ToLower(lg.ASN), needle) ||
						strings.Contains(strings.ToLower(lg.Name), needle) ||
						strings.Contains(strings.ToLower(lg.URL), needle) {
						matched = append(matched, lg)
					}
				}
				entries = matched
			}

			switch opts.Output {
			case "json":
				return printJSON(entries)
			case "raw":
				for _, lg := range entries {
					fmt.Println(lg.Name)
				}
				return nil
			default:
				tw := newTabWriter(os.Stdout)
				fmt.Fprintln(tw, cBold+"ASN\tNAME\tURL"+cReset)
				for _, lg := range entries {
					fmt.Fprintf(tw, "%s\t%s\t%s\n", sanitizeTableCell(lg.ASN), sanitizeTableCell(lg.Name), sanitizeTableCell(lg.URL))
				}
				if err := tw.Flush(); err != nil {
					return err
				}
				if !opts.Quiet {
					fmt.Fprintln(os.Stderr, colorizeStderr(fmt.Sprintf("%d instance(s)", len(entries)), ansiDim))
				}
				return nil
			}
		},
	}

	cmd.Flags().StringVar(&filter, "filter", "", "filter instances by ASN, name, or URL substring")
	return cmd
}
