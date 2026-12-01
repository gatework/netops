package cli

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/gatework/netops/term"
)

// RunProcess runs a foreground command with signal cancellation and restores
// the terminal before returning the process exit code.
func RunProcess(run func(context.Context) int) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return term.RunQuiet(ctx, os.Stdin, os.Stderr, run)
}
