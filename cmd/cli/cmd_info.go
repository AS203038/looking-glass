package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/emptypb"
)

// newInfoCmd builds the `info <instance>` subcommand.
func newInfoCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "info [<instance>]",
		Short: "Show hostname and version of a Looking Glass instance",
		Example: strings.Trim(`
  lg-cli info as203038
  lg-cli -i as203038 info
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

			spin := newSpinner("Connecting to Looking Glass instance…")
			defer spin.Stop()

			lg, err := resolveInstance(ctx, instanceArg)
			if err != nil {
				spin.Stop()
				return err
			}
			client := newClient(lg)

			resp, err := client.GetInfo(ctx, &emptypb.Empty{})
			spin.Stop()
			if err != nil {
				return err
			}
			info := resp

			switch opts.Output {
			case "json":
				return printJSON(map[string]string{
					"instance": lg.Name,
					"url":      lg.URL,
					"hostname": info.GetHostname(),
					"version":  info.GetVersion(),
				})
			case "raw":
				fmt.Println(info.GetVersion())
				return nil
			default:
				tw := newTabWriter(os.Stdout)
				fmt.Fprintf(tw, "%sInstance:%s\t%s\n", cBold, cReset, sanitizeTableCell(lg.Name))
				fmt.Fprintf(tw, "%sURL:%s\t%s\n", cBold, cReset, sanitizeTableCell(lg.URL))
				fmt.Fprintf(tw, "%sHostname:%s\t%s\n", cBold, cReset, sanitizeTableCell(info.GetHostname()))
				fmt.Fprintf(tw, "%sVersion:%s\t%s\n", cBold, cReset, sanitizeTableCell(info.GetVersion()))
				return tw.Flush()
			}
		},
	}
}
