package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/jacaudi/radar/internal/clutter"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/render/geojson"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
	"github.com/jacaudi/radar/internal/source/level2"
)

const (
	geoMediaType = "application/geo+json"
	timeLayout   = "2006-01-02T15:04:05Z"
	bytesPerMB   = 1e6

	// fetchTimeout bounds one frame fetched from a running service.
	fetchTimeout = 180 * time.Second
)

// framesOptions are the frames command's flags.
type framesOptions struct {
	site, from, out string
	frames          int
}

func newFramesCmd(lookup func(string) (string, bool)) *cobra.Command {
	var o framesOptions
	cmd := &cobra.Command{
		Use:   "frames",
		Short: "Build the viewer's frame set: N consecutive scans as GeoJSON plus a manifest",
		Long: `Build the viewer's frame set: N consecutive scans as GeoJSON plus a frames.json manifest.

Without --from the scans are downloaded and rendered in process, as the radar
service renders them. With --from one frame is fetched over HTTP from a running
service, which exercises the wire contract.`,
		Example: `  radar frames --site KSGF --frames 20
  radar frames --site KSGF --frames 1 --from http://localhost:8080`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return runFrames(cmd, lookup, o) },
	}
	f := cmd.Flags()
	f.StringVar(&o.site, "site", "KSGF", "radar site, 3- or 4-letter code")
	f.IntVar(&o.frames, "frames", 20, "number of consecutive scans to render")
	f.StringVar(&o.from, "from", "", "fetch one frame from a running service at this base URL")
	f.StringVar(&o.out, "out", "tools/viewer/frames", "output directory")
	return cmd
}

func runFrames(cmd *cobra.Command, lookup func(string) (string, bool), o framesOptions) error {
	ctx, w := cmd.Context(), cmd.OutOrStdout()
	site, ok := sites.Lookup(o.site)
	if !ok {
		return usageError(fmt.Sprintf("unknown site %q", o.site))
	}
	if o.from != "" {
		return fromService(ctx, &http.Client{Timeout: fetchTimeout}, o.from, site, o.out, w)
	}
	if o.frames < 1 {
		return usageError(fmt.Sprintf("--frames must be at least 1, got %d", o.frames))
	}
	cfg, err := loadConfig(lookup, runtime.GOMAXPROCS(0))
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

// historyLister is the part of a scan source that names recent volumes.
type historyLister interface {
	History(ctx context.Context, site sites.Site, product string, n int) ([]scan.Ref, error)
}

// scanFetcher downloads and decodes one volume.
type scanFetcher interface {
	Download(ctx context.Context, ref scan.Ref) ([]byte, error)
	Decode(ctx context.Context, raw []byte, ref scan.Ref) (*scan.DecodedScan, error)
}

// frameRenderer is the GeoJSON renderer's Render call.
type frameRenderer interface {
	Render(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error)
}

// localParams is everything the in-process path needs: the volume source and
// the clip and mask settings the service applies between decode and render.
type localParams struct {
	History       historyLister
	Fetch         scanFetcher
	Render        frameRenderer
	Product       string
	RangeKM       float64
	FloorDBZ      float64
	MinRHO        float64
	Despeckle     int
	ClutterFilter bool
}

// frame is one manifest entry.
type frame struct {
	File     string    `json:"file"`
	Time     string    `json:"time"`
	BBox     []float64 `json:"bbox"`
	Complete bool      `json:"complete"`
}

// manifest is frames.json.
type manifest struct {
	Site   string  `json:"site"`
	ICAO   string  `json:"icao"`
	Lat    float64 `json:"lat"`
	Lon    float64 `json:"lon"`
	Frames []frame `json:"frames"`
}

// prepareOut creates dir and removes the *.geojson files a previous run left.
func prepareOut(dir string) error {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	stale, err := filepath.Glob(filepath.Join(dir, "*.geojson"))
	if err != nil {
		return fmt.Errorf("list %s: %w", dir, err)
	}
	for _, f := range stale {
		if err := os.Remove(f); err != nil {
			return fmt.Errorf("remove %s: %w", f, err)
		}
	}
	return nil
}

// fromService fetches one frame the way any client would, so a broken route,
// envelope or media type fails the smoke test, and writes f00.geojson and
// frames.json to out.
func fromService(ctx context.Context, client *http.Client, baseURL string, site sites.Site, out string, w io.Writer) (err error) {
	if err := prepareOut(out); err != nil {
		return err
	}
	url := strings.TrimRight(baseURL, "/") + "/v1/scan/" + site.ICAO + "?source=l3&format=geojson"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("get %s: %w", url, err)
	}
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close body: %w", cerr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s returned %d", url, resp.StatusCode)
	}
	// A malformed media type parses to "", which fails the comparison below.
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")) //nolint:errcheck // see above
	if mt != geoMediaType {
		return fmt.Errorf("expected %s, got %q", geoMediaType, resp.Header.Get("Content-Type"))
	}
	var header struct {
		ScanTime string    `json:"scan_time"`
		BBox     []float64 `json:"bbox"`
		Complete bool      `json:"complete"`
	}
	if err := json.Unmarshal([]byte(resp.Header.Get("X-Radar-Metadata")), &header); err != nil {
		return fmt.Errorf("X-Radar-Metadata: %w", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read body: %w", err)
	}
	const name = "f00.geojson"
	if err := os.WriteFile(filepath.Join(out, name), body, fileMode); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if _, err := fmt.Fprintf(w, "  fetched %.1f MB from %s (%s)\n", float64(len(body))/bytesPerMB, baseURL, header.ScanTime); err != nil {
		return fmt.Errorf("write log: %w", err)
	}
	return writeManifest(out, site, []frame{{File: name, Time: header.ScanTime, BBox: header.BBox, Complete: header.Complete}}, w)
}

// inProcess renders the n newest volumes of site locally: download, decode,
// clip to range, mask, render, as the service's pipeline does.
func inProcess(ctx context.Context, p localParams, site sites.Site, n int, out string, w io.Writer) error {
	if err := prepareOut(out); err != nil {
		return err
	}
	refs, err := p.History.History(ctx, site, p.Product, n)
	if err != nil {
		return fmt.Errorf("history: %w", err)
	}
	if len(refs) == 0 {
		return fmt.Errorf("no recent volumes for %s", site.Code)
	}
	if _, err := fmt.Fprintf(w, "  %d volumes from the source history\n", len(refs)); err != nil {
		return fmt.Errorf("write log: %w", err)
	}
	frames := make([]frame, 0, len(refs))
	for i := range refs {
		ref := &refs[i]
		start := time.Now()
		payload, bbox, err := p.renderRef(ctx, *ref)
		if err != nil {
			return fmt.Errorf("frame %d: %w", i, err)
		}
		name := fmt.Sprintf("f%02d.geojson", i)
		if err := os.WriteFile(filepath.Join(out, name), payload, fileMode); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
		frames = append(frames, frame{File: name, Time: ref.ScanTime.UTC().Format(timeLayout), BBox: bbox, Complete: ref.Complete})
		clock, mb, secs := ref.ScanTime.UTC().Format("15:04:05Z"), float64(len(payload))/bytesPerMB, time.Since(start).Seconds()
		if _, err := fmt.Fprintf(w, "  %2d  %s  %5.2f MB  %4.1fs\n", i, clock, mb, secs); err != nil {
			return fmt.Errorf("write log: %w", err)
		}
	}
	return writeManifest(out, site, frames, w)
}

func (p localParams) renderRef(ctx context.Context, ref scan.Ref) ([]byte, []float64, error) {
	raw, err := p.Fetch.Download(ctx, ref)
	if err != nil {
		return nil, nil, fmt.Errorf("download: %w", err)
	}
	d, err := p.Fetch.Decode(ctx, raw, ref)
	if err != nil {
		return nil, nil, fmt.Errorf("decode: %w", err)
	}
	// The service does this between decode and render; a tool driving the
	// renderer directly has to, or it renders a wider extent than the API.
	render.ClipToRange(d, p.RangeKM)
	excluded, err := clutter.Mask(ctx, d, p.FloorDBZ, p.MinRHO, p.Despeckle, p.ClutterFilter)
	if err != nil {
		return nil, nil, fmt.Errorf("mask: %w", err)
	}
	opts := scan.DefaultRenderOptions()
	// Without the floors the renderer cannot tell a gate cut by the dBZ floor
	// from the rest, and falls back to whole-quad contouring.
	opts.Floors = &scan.MaskFloors{MinDBZ: p.FloorDBZ, MinRHO: p.MinRHO}
	payload, bbox, err := p.Render.Render(ctx, d, excluded, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("render: %w", err)
	}
	return payload, bbox, nil
}

func writeManifest(out string, site sites.Site, frames []frame, w io.Writer) error {
	raw, err := json.MarshalIndent(manifest{Site: site.Code, ICAO: site.ICAO, Lat: site.Lat, Lon: site.Lon, Frames: frames}, "", " ")
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(out, "frames.json"), raw, fileMode); err != nil {
		return fmt.Errorf("write frames.json: %w", err)
	}
	var total int64
	files, err := filepath.Glob(filepath.Join(out, "*.geojson"))
	if err != nil {
		return fmt.Errorf("list %s: %w", out, err)
	}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			return errors.Join(fmt.Errorf("stat %s", f), err)
		}
		total += st.Size()
	}
	if _, err := fmt.Fprintf(w, "\n%d frame(s), %.1f MB -> %s\n", len(frames), float64(total)/bytesPerMB, out); err != nil {
		return fmt.Errorf("write log: %w", err)
	}
	return nil
}
