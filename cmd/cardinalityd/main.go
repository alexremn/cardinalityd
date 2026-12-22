// Command cardinalityd analyses the cardinality of Prometheus, OpenMetrics
// and OpenTelemetry metrics.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/alexremn/cardinalityd/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// The first signal cancels ctx; a second one then ends the process, even
	// while it blocks on a read that takes no context, such as a report on
	// stdin.
	go func() { <-ctx.Done(); stop() }()
	code := cli.Execute(ctx, os.Args[1:], cli.IO{
		Stdin:  os.Stdin,
		Stdout: os.Stdout,
		Stderr: os.Stderr,
		Getenv: os.Getenv,
		Now:    time.Now,
	})
	stop()
	os.Exit(code)
}
