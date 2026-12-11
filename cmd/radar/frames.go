package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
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
	site, from, out, require string
	frames                   int
}

func newFramesCmd(lookup func(string) (string, bool)) *cobra.Command {
	var o framesOptions
	cmd := &cobra.Command{
		Use:   "frames",
		Short: "Build the viewer's frame set: N consecutive scans as GeoJSON plus a manifest",
		Long: `Build the viewer's frame set: N consecutive scans as GeoJSON plus a frames.json manifest.

Without --from the scans are downloaded and rendered in process, as the radar
service renders them. With --from the newest Level III frame is fetched over
HTTP from a running service by its pinned URL (at=<scan_time>), which
exercises the wire contract.`,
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
	f.StringVar(&o.require, "require", "", "keep only frames that meet this rule: sweep or volume (in process only)")
	return cmd
}

func runFrames(cmd *cobra.Command, lookup func(string) (string, bool), o framesOptions) error {
	ctx, w := cmd.Context(), cmd.OutOrStdout()
	site, ok := sites.Lookup(o.site)
	if !ok {
		return usageError(fmt.Sprintf("unknown site %q", o.site))
	}
	var req scan.Require
	if o.require != "" {
		if o.from != "" {
			return usageError("--require cannot be used with --from")
		}
		if req, ok = scan.ParseRequire(o.require); !ok {
			return usageError(fmt.Sprintf("--require must be sweep or volume, got %q", o.require))
		}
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
	return inProcess(ctx, p, site, o.frames, req, o.out, w)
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
// frames.json to out. A HEAD of the latest scan names the frame, which is
// then fetched by its canonical pinned URL: at=<scan_time>, the parameters
// sorted as url.Values.Encode sorts them (issue #51).
func fromService(ctx context.Context, client *http.Client, baseURL string, site sites.Site, out string, w io.Writer) error {
	if err := prepareOut(out); err != nil {
		return err
	}
	base := strings.TrimRight(baseURL, "/") + "/v1/scan/" + site.ICAO
	q := url.Values{"source": {"l3"}, "format": {"geojson"}}
	latest, _, err := fetchFrame(ctx, client, http.MethodHead, base+"?"+q.Encode())
	if err != nil {
		return err
	}
	if latest.ScanTime == "" {
		return errors.New("the latest scan's X-Radar-Metadata has no scan_time")
	}
	q.Set("at", latest.ScanTime)
	header, body, err := fetchFrame(ctx, client, http.MethodGet, base+"?"+q.Encode())
	if err != nil {
		return err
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

// frameHeader is the part of X-Radar-Metadata a frame keeps.
type frameHeader struct {
	ScanTime string    `json:"scan_time"`
	BBox     []float64 `json:"bbox"`
	Complete bool      `json:"complete"`
}

// fetchFrame sends one request, requires a 200 with GeoJSON, and returns its
// X-Radar-Metadata and body.
func fetchFrame(ctx context.Context, client *http.Client, method, target string) (header frameHeader, body []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, method, target, http.NoBody)
	if err != nil {
		return header, nil, fmt.Errorf("build request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return header, nil, fmt.Errorf("%s %s: %w", method, target, err)
	}
	defer func() {
		if cerr := resp.Body.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close body: %w", cerr)
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return header, nil, fmt.Errorf("%s %s returned %d", method, target, resp.StatusCode)
	}
	// A malformed media type parses to "", which fails the comparison below.
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")) //nolint:errcheck // see above
	if mt != geoMediaType {
		return header, nil, fmt.Errorf("expected %s, got %q", geoMediaType, resp.Header.Get("Content-Type"))
	}
	if err := json.Unmarshal([]byte(resp.Header.Get("X-Radar-Metadata")), &header); err != nil {
		return header, nil, fmt.Errorf("X-Radar-Metadata: %w", err)
	}
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		return header, nil, fmt.Errorf("read body: %w", err)
	}
	return header, body, nil
}

// rendered is one volume's GeoJSON held in memory until the survivors are known.
type rendered struct {
	ref     scan.Ref
	payload []byte
	bbox    []float64
	took    time.Duration
}

// inProcess renders the n newest volumes of site locally: download, decode,
// clip to range, mask, render, as the service's pipeline does. A non-empty req
// keeps only the volumes that pass it, by the rule the service applies
// (design §6): it asks for one more volume than n, because the newest is often
// still being written and fails, and keeps the newest n survivors.
func inProcess(ctx context.Context, p localParams, site sites.Site, n int, req scan.Require, out string, w io.Writer) error {
	if err := prepareOut(out); err != nil {
		return err
	}
	ask := n
	if req != "" {
		ask = n + 1
	}
	refs, err := p.History.History(ctx, site, p.Product, ask)
	if err != nil {
		return fmt.Errorf("history: %w", err)
	}
	if len(refs) == 0 {
		return fmt.Errorf("no recent volumes for %s", site.Code)
	}
	if _, err := fmt.Fprintf(w, "  %d volumes from the source history\n", len(refs)); err != nil {
		return fmt.Errorf("write log: %w", err)
	}
	kept, err := p.renderKept(ctx, refs, req, w)
	if err != nil {
		return err
	}
	if len(kept) == 0 {
		return fmt.Errorf("no volumes of %s meet --require=%s", site.Code, req)
	}
	kept = kept[max(0, len(kept)-n):]
	frames := make([]frame, 0, len(kept))
	for i := range kept {
		k := &kept[i]
		name := fmt.Sprintf("f%02d.geojson", i)
		if err := os.WriteFile(filepath.Join(out, name), k.payload, fileMode); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
		if _, err := fmt.Fprintf(w, "  %2d  %s  %5.2f MB  %4.1fs\n", i, k.ref.ScanTime.UTC().Format(clockLayout), float64(len(k.payload))/bytesPerMB, k.took.Seconds()); err != nil {
			return fmt.Errorf("write log: %w", err)
		}
		frames = append(frames, frame{File: name, Time: k.ref.ScanTime.UTC().Format(timeLayout), BBox: k.bbox, Complete: k.ref.Complete})
	}
	return writeManifest(out, site, frames, w)
}

// renderKept renders refs oldest first and drops the ones req rejects, logging
// each drop; the per-frame line is logged when the frame is written. A
// decode failure on an incomplete volume is a drop under a requirement, not an
// error: the volume may still be mid-write. Under --require volume an
// incomplete ref is dropped before it is downloaded, as the pipeline does.
func (p localParams) renderKept(ctx context.Context, refs []scan.Ref, req scan.Require, w io.Writer) ([]rendered, error) {
	kept := make([]rendered, 0, len(refs))
	for i := range refs {
		ref := refs[i]
		reason := ""
		var r rendered
		if req == scan.RequireVolume && !ref.Complete {
			reason = "incomplete volume"
		} else {
			var err error
			if r, reason, err = p.renderOne(ctx, ref, req); err != nil {
				return nil, fmt.Errorf("frame %d: %w", i, err)
			}
		}
		if reason != "" {
			if _, err := fmt.Fprintf(w, "  skip  %s  %s\n", ref.ScanTime.UTC().Format(clockLayout), reason); err != nil {
				return nil, fmt.Errorf("write log: %w", err)
			}
			continue
		}
		kept = append(kept, r)
	}
	return kept, nil
}

// clockLayout is the time of day the frame log lines show.
const clockLayout = "15:04:05Z"

// renderOne renders ref and reports why req drops it, if it does.
func (p localParams) renderOne(ctx context.Context, ref scan.Ref, req scan.Require) (r rendered, reason string, err error) {
	start := time.Now()
	payload, bbox, spans360, err := p.renderRef(ctx, ref)
	switch {
	case err != nil && req != "" && !ref.Complete && isDecodeFailed(err):
		return rendered{}, "decode failed", nil
	case err != nil:
		return rendered{}, "", err
	case !req.Passes(ref.Complete, spans360):
		return rendered{}, "partial sweep", nil
	}
	return rendered{ref: ref, payload: payload, bbox: bbox, took: time.Since(start)}, "", nil
}

func isDecodeFailed(err error) bool {
	se, ok := errors.AsType[*scan.Error](err)
	return ok && se.Code == scan.DecodeFailed
}

// renderRef also reports whether the decoded sweep spans 360 degrees, the
// input to scan.Require.Passes.
func (p localParams) renderRef(ctx context.Context, ref scan.Ref) (payload []byte, bbox []float64, spans360 bool, err error) {
	raw, err := p.Fetch.Download(ctx, ref)
	if err != nil {
		return nil, nil, false, fmt.Errorf("download: %w", err)
	}
	d, err := p.Fetch.Decode(ctx, raw, ref)
	if err != nil {
		return nil, nil, false, fmt.Errorf("decode: %w", err)
	}
	// The service does this between decode and render; a tool driving the
	// renderer directly has to, or it renders a wider extent than the API.
	render.ClipToRange(d, p.RangeKM)
	spans360 = d.Spans360()
	excluded, err := clutter.Mask(ctx, d, p.FloorDBZ, p.MinRHO, p.Despeckle, p.ClutterFilter)
	if err != nil {
		return nil, nil, false, fmt.Errorf("mask: %w", err)
	}
	opts := scan.DefaultRenderOptions()
	// Without the floors the renderer cannot tell a gate cut by the dBZ floor
	// from the rest, and falls back to whole-quad contouring.
	opts.Floors = &scan.MaskFloors{MinDBZ: p.FloorDBZ, MinRHO: p.MinRHO}
	payload, bbox, err = p.Render.Render(ctx, d, excluded, opts)
	if err != nil {
		return nil, nil, false, fmt.Errorf("render: %w", err)
	}
	return payload, bbox, spans360, nil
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
