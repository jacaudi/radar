package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/jacaudi/radar"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/render/geojson"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/source/level2"
)

// These are set by -ldflags "-X main.version=… -X main.commit=… -X main.date=…".
var (
	version = "development"
	commit  = ""
	date    = ""
)

const (
	fetchTimeout = 180 * time.Second
	exitFailure  = 1
	exitUsage    = 2
)

// usageError is a command line the program does not accept.
type usageError string

func (e usageError) Error() string { return string(e) }

func (usageError) exitCode() int { return exitUsage }

type options struct {
	site, from, out string
	frames          int
}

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
	var o options
	cmd := &cobra.Command{
		Use:   "radar-frames",
		Short: "Build the viewer's frame set: N consecutive scans as GeoJSON plus a manifest",
		Long: `Build the viewer's frame set: N consecutive scans as GeoJSON plus a frames.json manifest.

Without --from the scans are downloaded and rendered in process, as the radar
service renders them. With --from one frame is fetched over HTTP from a running
service, which exercises the wire contract.`,
		Example: `  radar-frames --site KSGF --frames 20
  radar-frames --site KSGF --frames 1 --from http://localhost:8080`,
		Version:      fmt.Sprintf("%s (commit %s, built %s)", version, commit, date),
		SilenceUsage: true,
		Args:         cobra.NoArgs,
		RunE:         func(cmd *cobra.Command, _ []string) error { return runFrames(cmd, o) },
	}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError(err.Error()) })
	f := cmd.Flags()
	f.StringVar(&o.site, "site", "KSGF", "radar site, 3- or 4-letter code")
	f.IntVar(&o.frames, "frames", 20, "number of consecutive scans to render")
	f.StringVar(&o.from, "from", "", "fetch one frame from a running service at this base URL")
	f.StringVar(&o.out, "out", "tools/viewer/frames", "output directory")
	return cmd
}

func runFrames(cmd *cobra.Command, o options) error {
	ctx, w := cmd.Context(), cmd.OutOrStdout()
	site, ok := radar.Lookup(o.site)
	if !ok {
		return usageError(fmt.Sprintf("unknown site %q", o.site))
	}
	if o.from != "" {
		return fromService(ctx, &http.Client{Timeout: fetchTimeout}, o.from, site, o.out, w)
	}
	if o.frames < 1 {
		return usageError(fmt.Sprintf("--frames must be at least 1, got %d", o.frames))
	}
	cfg, err := config.FromValues(os.LookupEnv, runtime.GOMAXPROCS(0))
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	levels := make([]float64, 0, len(cfg.DBZLevelValues()))
	for _, v := range cfg.DBZLevelValues() {
		levels = append(levels, float64(v))
	}
	l2 := level2.New(s3.New(cfg.S3BucketL2, cfg.AWSRegion))
	p := localParams{
		History: l2, Fetch: l2,
		Render:  geojson.New(levels, cfg.GeoJSONDecimate, cfg.Style.VMin, cfg.Style.VMax),
		Product: l2.DefaultProduct(), RangeKM: cfg.RangeLimitKM,
		FloorDBZ: cfg.GeoJSONMinDBZ, MinRHO: cfg.Style.ClutterMinRhoHV,
		Despeckle: cfg.Style.DespeckleSize, ClutterFilter: cfg.Style.ClutterFilter,
	}
	return inProcess(ctx, p, site, o.frames, o.out, w)
}
