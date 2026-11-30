package readiness

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jacaudi/radar"
	"github.com/jacaudi/radar/internal/basemap"
	"github.com/jacaudi/radar/internal/clutter"
	"github.com/jacaudi/radar/internal/config"
	"github.com/jacaudi/radar/internal/render"
	"github.com/jacaudi/radar/internal/render/geojson"
	"github.com/jacaudi/radar/internal/render/png"
	"github.com/jacaudi/radar/internal/s3"
	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/source/level2"
	"github.com/jacaudi/radar/internal/source/level3"
)

// The smoke fixtures are real products committed under testdata/fixtures: a
// Level III N0B from TLX and a two-chunk Level II volume from the same site.
//
//go:embed smokedata
var smokeFS embed.FS

const (
	smokeSite = "TLX"
	smokeL3   = "smoke_l3.nids"
	smokeL2   = "smoke_l2.bin"
)

// fixtureReader returns an embedded smoke fixture by file name.
type fixtureReader func(name string) ([]byte, error)

func readSmoke(name string) ([]byte, error) { return smokeFS.ReadFile("smokedata/" + name) }

// SitesTable checks the site table resolved a known site: a truncated table
// silently rejects valid sites as unknown_site.
func SitesTable() Check {
	return withDetail("sites_table", KindStatic, true, func(context.Context) (string, error) {
		site, ok := radar.Lookup(smokeSite)
		if !ok {
			return "", fmt.Errorf("%s missing from the site table", smokeSite)
		}
		if code, _ := radar.NearestSite(site.Lat, site.Lon); code != site.Code {
			return "", fmt.Errorf("nearest site to %s is %q", site.Code, code)
		}
		return "site table loaded", nil
	})
}

// BasemapData checks the embedded basemap layers decode and are not empty.
func BasemapData() Check {
	return withDetail("basemap_data", KindStatic, true, func(context.Context) (string, error) {
		d, err := basemap.Load()
		if err != nil {
			return "", fmt.Errorf("basemap layers: %w", err)
		}
		if len(d.Land) == 0 || len(d.Coastline) == 0 || len(d.Places) == 0 {
			return "", errors.New("basemap layers decoded empty")
		}
		return fmt.Sprintf("%d land polygons, %d places, %d coastlines",
			len(d.Land), len(d.Places), len(d.Coastline)), nil
	})
}

// S3 checks one bucket answers an anonymous one-key listing. Separate checks
// per bucket because the two fail independently and each gates a different
// source (service design §7.3). The failure detail carries the S3 code.
func S3(name string, c *s3.Client, required bool) Check {
	return withDetail(name, KindNetwork, required, func(ctx context.Context) (string, error) {
		if err := c.Probe(ctx); err != nil {
			return "", errors.New(errChain(err))
		}
		return "list ok", nil
	})
}

// errChain is err's message followed by each wrapped cause's, so the S3 code
// on a scan.Error's cause reaches the document. The causes are the s3
// package's own errors, which drop the bucket host and key.
func errChain(err error) string {
	parts := []string{err.Error()}
	for e := errors.Unwrap(err); e != nil; e = errors.Unwrap(e) {
		// Wrappers usually repeat their cause's text; skip a repeat.
		if msg := e.Error(); msg != parts[len(parts)-1] { //nolint:tricorder // errstrcmp: deduplicating message text, not testing error identity
			parts = append(parts, msg)
		}
	}
	return strings.Join(parts, ": ")
}

// SmokeDecodeL2 decodes a Level II volume from the embedded fixture, once at
// startup. smoke_render decodes Level III, a different reader, so nothing else
// exercises the Message-31 parser and bzip2 chunk handling before the first
// source=l2 request. Decode only, deliberately: the render path is covered by
// SmokeRender. required tracks READY_REQUIRE_SOURCES for l2.
func SmokeDecodeL2(required bool) Check { return smokeDecodeL2(required, readSmoke) }

func smokeDecodeL2(required bool, read fixtureReader) Check {
	return withDetail("smoke_decode_l2", KindStartup, required, func(ctx context.Context) (string, error) {
		raw, err := read(smokeL2)
		if err != nil {
			return "", err
		}
		site, ok := radar.Lookup(smokeSite)
		if !ok {
			return "", fmt.Errorf("%s missing from the site table", smokeSite)
		}
		// Incomplete: there is no end chunk in a two-chunk set, and the
		// service serves in-progress volumes marked as such.
		d, err := level2.New(nil).Decode(ctx, raw, scan.Ref{
			Site: site, Product: "base_reflectivity", RequestedProduct: "base_reflectivity",
		})
		if err != nil {
			return "", err
		}
		// Rays, not sweeps: Decode returns one sweep by construction, so only
		// the ray count would be zero if the decode had produced nothing.
		if d.NRays() < 1 {
			return "", errors.New("level II fixture decoded to zero rays")
		}
		return fmt.Sprintf("level II decoded: %d rays from %d KiB", d.NRays(), len(raw)/1024), nil
	})
}

// formatRenderer is the render call both output formats share.
type formatRenderer interface {
	Render(ctx context.Context, d *scan.DecodedScan, excluded []bool, opts scan.RenderOptions) ([]byte, []float64, error)
}

// smokeFormat is one output format and the dBZ floor the pipeline masks it with.
type smokeFormat struct {
	name  string
	floor float64
	r     formatRenderer
}

// SmokeRender renders both formats from the embedded Level III fixture, once
// at startup, as the pipeline would: decode, clip to range, mask, render. Both
// formats because they share a decode path and nothing else. The error names
// the format that failed.
func SmokeRender(cfg config.Config, p *png.Renderer, g *geojson.Renderer) Check {
	return smokeRender(cfg, []smokeFormat{
		{name: scan.FormatPNG, floor: cfg.Style.ClutterMinDBZ, r: p},
		{name: scan.FormatGeoJSON, floor: cfg.GeoJSONMinDBZ, r: g},
	}, readSmoke)
}

func smokeRender(cfg config.Config, formats []smokeFormat, read fixtureReader) Check {
	return withDetail("smoke_render", KindStartup, true, func(ctx context.Context) (string, error) {
		raw, err := read(smokeL3)
		if err != nil {
			return "", err
		}
		site, ok := radar.Lookup(smokeSite)
		if !ok {
			return "", fmt.Errorf("%s missing from the site table", smokeSite)
		}
		now := time.Now()
		d, err := level3.New(nil).Decode(ctx, raw, scan.Ref{
			Site: site, Product: "N0B", RequestedProduct: "N0B",
			ScanTime: now, UploadedAt: now, Complete: true,
		})
		if err != nil {
			return "", err
		}
		// As the pipeline does, between decode and render.
		render.ClipToRange(d, cfg.RangeLimitKM)

		var sizes []string
		for _, f := range formats {
			excluded, err := clutter.Mask(ctx, d, f.floor, cfg.Style.ClutterMinRhoHV, cfg.Style.DespeckleSize, cfg.Style.ClutterFilter)
			if err != nil {
				return "", fmt.Errorf("%s: %w", f.name, err)
			}
			opts := scan.DefaultRenderOptions()
			// Without Floors the GeoJSON renderer falls back to whole-quad
			// contouring and the smoke render would still pass.
			opts.Floors = &scan.MaskFloors{MinDBZ: f.floor, MinRHO: cfg.Style.ClutterMinRhoHV}
			payload, _, err := f.r.Render(ctx, d, excluded, opts)
			if err != nil {
				return "", fmt.Errorf("%s: %w", f.name, err)
			}
			if len(payload) == 0 {
				return "", fmt.Errorf("%s renderer returned an empty payload", f.name)
			}
			sizes = append(sizes, fmt.Sprintf("%dB %s", len(payload), f.name))
		}
		names := make([]string, len(formats))
		for i, f := range formats {
			names[i] = f.name
		}
		return fmt.Sprintf("%s rendered from fixture (%s)", strings.Join(names, "+"), strings.Join(sizes, ", ")), nil
	})
}
