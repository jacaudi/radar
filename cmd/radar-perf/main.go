package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
)

// These are set by -ldflags "-X main.version=… -X main.commit=… -X main.date=…".
var (
	version = "development"
	commit  = ""
	date    = ""
)

// addDirFlag gives cmd its --dir flag.
func addDirFlag(cmd *cobra.Command, dir *string) {
	cmd.Flags().StringVar(dir, "dir", defaultDir, "directory of the pinned scans")
}

const (
	exitFailure = 1
	exitUsage   = 2

	// defaultDir is where the pinned scans live, relative to the repository
	// root, where the taskfile runs every command.
	defaultDir = "testdata/perf"
)

// usageError is a command line the program does not accept.
type usageError string

func (e usageError) Error() string { return string(e) }

func (usageError) exitCode() int { return exitUsage }

func main() { os.Exit(run()) }

// run executes the command and turns its error into an exit code: 0, 1 for a
// failure, 2 for a usage error. cobra has already printed the error.
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := newCommand().ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	if ue, ok := errors.AsType[usageError](err); ok {
		return ue.exitCode()
	}
	return exitFailure
}

func newCommand() *cobra.Command {
	root := &cobra.Command{
		Use:          "radar-perf",
		Short:        "Pin scans, measure the cache-miss stages, watch cache turnover and gate regressions",
		Version:      fmt.Sprintf("%s (commit %s, built %s)", version, commit, date),
		SilenceUsage: true,
	}
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError(err.Error()) })
	root.AddCommand(fetchCommand(), measureCommand(), turnoverCommand(), compareCommand())
	return root
}
