// Command lg-cli is the command-line client for Looking Glass instances.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"connectrpc.com/connect/v2"
)

// Version is overridden at build time via -ldflags "-X main.Version=...".
var Version = "dev"

func main() {
	if err := newRootCmd().Execute(); err != nil {
		if errors.Is(err, context.Canceled) {
			if !opts.Quiet {
				msg := "Interrupted."
				if isStderrColorEnabled() {
					msg = ansiDim + msg + ansiReset
				}
				fmt.Fprintln(os.Stderr, msg)
			}
			os.Exit(130)
		}

		prefix := "Error:"
		if isStderrColorEnabled() {
			prefix = ansiBold + ansiRed + prefix + ansiReset
		}
		fmt.Fprintf(os.Stderr, "%s %s\n", prefix, formatCLIError(err))
		os.Exit(1)
	}
}

// formatCLIError produces a concise, actionable error message for stderr.
func formatCLIError(err error) string {
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		msg := strings.TrimSpace(cerr.Message())
		if msg == "" {
			msg = err.Error()
		}
		switch cerr.Code() {
		case connect.CodeUnavailable:
			return fmt.Sprintf("%s (hint: verify the instance URL and network reachability)", msg)
		case connect.CodeDeadlineExceeded:
			return fmt.Sprintf("%s (hint: try increasing --timeout, e.g. --timeout 3m)", msg)
		default:
			return msg
		}
	}
	return err.Error()
}
