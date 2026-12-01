package main

import (
	"github.com/spf13/cobra"
)

// defaultDir is where the pinned scans live, relative to the repository root,
// where the taskfile runs every perf command.
const defaultDir = "testdata/perf"

// addDirFlag gives cmd its --dir flag.
func addDirFlag(cmd *cobra.Command, dir *string) {
	cmd.Flags().StringVar(dir, "dir", defaultDir, "directory of the pinned scans")
}

func newPerfCmd(lookup func(string) (string, bool)) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "perf",
		Short: "Pin scans, measure the cache-miss stages, watch cache turnover and gate regressions",
		Long: `Measure and gate the service's performance: pin one Level II and one Level III
scan, time the four cache-miss stages of every source and format pair, watch the
payload cache turn over against live storage, and decide a benchstat comparison.
Run from the repository root; with no command, print this help.`,
		Example: `  radar perf fetch
  radar perf measure --runs 10
  go tool benchstat -format csv base.txt new.txt | radar perf compare`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newPerfFetchCmd(lookup), newPerfMeasureCmd(lookup), newPerfTurnoverCmd(lookup), newPerfCompareCmd())
	return cmd
}
