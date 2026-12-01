package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

const (
	// failDeltaPercent and failAlpha are the committed-baseline gate of design
	// §2 goal 2: more than 10% slower, and significant at p < 0.05.
	failDeltaPercent = 10.0
	failAlpha        = 0.05

	// Columns of `benchstat -format csv`: name, old, CI, new, CI, delta, P.
	colName  = 0
	colDelta = 5
	colP     = 6
	minCols  = 7
)

func newPerfCompareCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "compare",
		Short: "Read `go tool benchstat -format csv` on stdin; exit 1 when a row is significantly more than 10% slower",
		Long: `Read the CSV that "go tool benchstat -format csv <baseline> <new>" prints on
standard input. Exit 1, listing the rows, when any row is more than 10% slower
with p < 0.05; improvements, insignificant changes and the geomean never fail.`,
		Example: "  go tool benchstat -format csv baseline.txt new.txt | radar perf compare",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			bad, err := failures(cmd.InOrStdin())
			if err != nil {
				return err
			}
			for _, b := range bad {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), "REGRESSION", b); err != nil {
					return fmt.Errorf("write: %w", err)
				}
			}
			if len(bad) > 0 {
				return fmt.Errorf("%d benchmark(s) significantly slower than the baseline", len(bad))
			}
			return nil
		},
	}
}

// failures returns one line per benchstat row whose delta is above
// failDeltaPercent with p below failAlpha. Header and geomean rows, rows with
// no delta ("~") and improvements never fail.
func failures(r io.Reader) ([]string, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1
	var bad []string
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return bad, nil
		}
		if err != nil {
			return nil, fmt.Errorf("parse benchstat csv: %w", err)
		}
		if len(rec) < minCols || rec[colName] == "" || rec[colName] == "geomean" {
			continue
		}
		delta, ok := parseDelta(rec[colDelta])
		if !ok || delta <= failDeltaPercent {
			continue
		}
		if p, ok := parseP(rec[colP]); ok && p < failAlpha {
			bad = append(bad, fmt.Sprintf("%s %+.2f%% p=%.3f", rec[colName], delta, p))
		}
	}
}

// parseDelta reads "+12.00%"; "~" and anything else is not a delta.
func parseDelta(s string) (float64, bool) {
	v, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(s), "%"), 64)
	return v, err == nil
}

// parseP reads "p=0.010 n=10".
func parseP(s string) (float64, bool) {
	field, _, _ := strings.Cut(strings.TrimSpace(s), " ")
	v, err := strconv.ParseFloat(strings.TrimPrefix(field, "p="), 64)
	return v, err == nil
}
