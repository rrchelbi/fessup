package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	// The first Ctrl-C ends sampling early and still prints the report.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ec := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(int(ec))
}
