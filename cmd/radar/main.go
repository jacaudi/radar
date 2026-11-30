package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

const (
	exitFailure = 1
	exitUsage   = 2
)

// usageError is a command line the program does not accept.
type usageError string

func (e usageError) Error() string { return string(e) }

func (usageError) exitCode() int { return exitUsage }

func main() { os.Exit(run()) }

// run dispatches on the first argument and turns the result into an exit
// code: 0, 1 for a failure, 2 for a usage error. SIGTERM and SIGINT cancel the
// context serving runs under.
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := dispatch(ctx, os.Args[1:], os.LookupEnv, os.Stdout)
	if err == nil {
		return 0
	}
	if _, werr := fmt.Fprintln(os.Stderr, "radar:", err); werr != nil {
		return exitFailure
	}
	if ue, ok := errors.AsType[usageError](err); ok {
		return ue.exitCode()
	}
	return exitFailure
}

// dispatch runs healthcheck, version, or (anything else) the service.
func dispatch(ctx context.Context, args []string, lookup func(string) (string, bool), stdout io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "healthcheck":
			if err := healthcheck(ctx, lookup); err != nil {
				return fmt.Errorf("healthcheck: %w", err)
			}
			return nil
		case "version":
			return versionCommand(args[1:], stdout)
		}
	}
	return serveCommand(ctx, lookup, stdout)
}

// versionCommand prints the version, or with --json the version, commit and
// build date.
func versionCommand(args []string, stdout io.Writer) error {
	asJSON := false
	switch {
	case len(args) == 0:
	case len(args) == 1 && args[0] == "--json":
		asJSON = true
	default:
		return usageError("usage: radar version [--json]")
	}
	return printVersion(stdout, versionInfo{Version: version, Commit: commit, Date: date}, asJSON)
}
