package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/jacaudi/radar"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/source/level2"
	"github.com/jacaudi/radar/internal/source/level3"
)

// historyDepth is how many Level II volumes the search looks back over for a
// complete one: the newest is often still arriving.
const historyDepth = 3

func newPerfFetchCmd(lookup func(string) (string, bool)) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "fetch",
		Short: "Pin the newest complete KTLX Level II volume and the latest TLX N0B product into the data directory",
		Long: `Download the newest complete KTLX Level II volume and the latest TLX N0B
product from live storage into the data directory, with refs.json naming them.
Both sides of the Go-versus-Python comparison then decode and render these bytes.`,
		Example: "  radar perf fetch --dir testdata/perf",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runFetch(cmd.Context(), lookup, dir, cmd.OutOrStdout())
		},
	}
	addDirFlag(cmd, &dir)
	return cmd
}

func runFetch(ctx context.Context, lookup func(string) (string, bool), dir string, w io.Writer) error {
	cfg, err := loadConfig(lookup, runtime.GOMAXPROCS(0))
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	l2 := level2.New(s3.New(cfg.S3BucketL2, cfg.AWSRegion))
	l3 := level3.New(s3.New(cfg.S3BucketL3, cfg.AWSRegion))
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	ref2, err := newestComplete(ctx, l2, pinnedSiteL2)
	if err != nil {
		return err
	}
	ref3, err := latestL3(ctx, l3, pinnedSiteL3)
	if err != nil {
		return err
	}
	var doc refsDoc
	for _, p := range []*struct {
		src  scanSource
		ref  scan.Ref
		file string
		dst  *refEntry
	}{{l2, ref2, l2File, &doc.L2}, {l3, ref3, l3File, &doc.L3}} {
		raw, err := p.src.Download(ctx, p.ref)
		if err != nil {
			return fmt.Errorf("download %s: %w", p.ref.Source, err)
		}
		// A pin that does not decode would fail every later run; say so now.
		if _, err := p.src.Decode(ctx, raw, p.ref); err != nil {
			return fmt.Errorf("decode %s: %w", p.ref.Source, err)
		}
		if err := os.WriteFile(filepath.Join(dir, p.file), raw, fileMode); err != nil {
			return fmt.Errorf("write %s: %w", p.file, err)
		}
		*p.dst = entryOf(p.ref)
		if _, err := fmt.Fprintf(w, "pinned %s %s %s (%.1f MB) -> %s\n", p.ref.Source, p.ref.Site.ICAO, p.ref.Identity, float64(len(raw))/1e6, p.file); err != nil {
			return fmt.Errorf("write log: %w", err)
		}
	}
	out, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", refsFile, err)
	}
	if err := os.WriteFile(filepath.Join(dir, refsFile), append(out, '\n'), fileMode); err != nil {
		return fmt.Errorf("write %s: %w", refsFile, err)
	}
	return nil
}

// scanSource is the part of a scan source the stages use.
type scanSource interface {
	Latest(ctx context.Context, site radar.Site, product string) (*scan.Ref, error)
	Download(ctx context.Context, ref scan.Ref) ([]byte, error)
	Decode(ctx context.Context, raw []byte, ref scan.Ref) (*scan.DecodedScan, error)
}

func newestComplete(ctx context.Context, l2 *level2.Source, icao string) (scan.Ref, error) {
	site, ok := radar.Lookup(icao)
	if !ok {
		return scan.Ref{}, fmt.Errorf("unknown site %q", icao)
	}
	refs, err := l2.History(ctx, site, l2.DefaultProduct(), historyDepth)
	if err != nil {
		return scan.Ref{}, fmt.Errorf("level II history: %w", err)
	}
	for i := range slices.Backward(refs) { // oldest first, so the newest is last
		if refs[i].Complete {
			return refs[i], nil
		}
	}
	return scan.Ref{}, errors.New("no complete Level II volume among the newest " + strconv.Itoa(historyDepth))
}

func latestL3(ctx context.Context, l3 *level3.Source, code string) (scan.Ref, error) {
	site, ok := radar.Lookup(code)
	if !ok {
		return scan.Ref{}, fmt.Errorf("unknown site %q", code)
	}
	ref, err := l3.Latest(ctx, site, l3.DefaultProduct())
	if err != nil {
		return scan.Ref{}, fmt.Errorf("level III latest: %w", err)
	}
	if ref == nil {
		return scan.Ref{}, errors.New("no Level III product found")
	}
	return *ref, nil
}
