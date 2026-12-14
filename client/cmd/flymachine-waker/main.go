// Command flymachine-waker is the agent that runs inside a Fly.io Machine:
// it decides when the Machine may stop, tells the waker when to wake it,
// stops it, and sends heartbeats. It is configured by WAKER_* environment
// variables (see README.md).
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	_ "time/tzdata" // WAKER_TZ must work in images without a zoneinfo database

	"github.com/jethro-chms/flymachine-waker/client/internal/agent"
)

func main() {
	if len(os.Args) > 1 {
		fmt.Fprintln(os.Stderr, "usage: flymachine-waker (no arguments; configured by WAKER_* environment variables)")
		os.Exit(2)
	}
	cfg, err := agent.LoadConfig(os.Getenv)
	if err != nil {
		fmt.Fprintf(os.Stderr, "flymachine-waker: invalid configuration:\n%v\n", err)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	a := agent.New(cfg, os.Stdout)
	a.Run(ctx)
	a.Logf("exiting on signal")
}
