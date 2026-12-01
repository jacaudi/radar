package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/jacaudi/radar/internal/basemap"
)

const (
	userAgent   = "radar-basemap-gen"
	outDir      = "data"
	httpTimeout = 5 * time.Minute
	// maxDownload bounds one file; the largest pinned member is under 50 MB.
	maxDownload = 256 << 20
	// unknownRank is what a missing SCALERANK counts as (basemap.py: 99).
	unknownRank = 99
)

// layerFile is one output file: a name under data/ and its encoded bytes.
type layerFile struct {
	name string
	data []byte
}

func main() {
	g := &generator{
		client:  &http.Client{Timeout: httpTimeout},
		baseURL: pinnedBase,
		outDir:  outDir,
		sources: pinnedSources(),
	}
	if err := g.run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

type generator struct {
	client  *http.Client
	baseURL string
	outDir  string
	sources []source
}

// run downloads and verifies every source, builds the layers, and only then
// writes them, so a failed run leaves the committed data as it was.
func (g *generator) run(ctx context.Context) error {
	var files []layerFile
	for _, s := range g.sources {
		out, err := g.process(ctx, s)
		if err != nil {
			return fmt.Errorf("%s: %w", path.Base(s.path), err)
		}
		files = append(files, out...)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(g.outDir, f.name), f.data, 0o644); err != nil { //nolint:gosec // generated data, world-readable like the rest of the tree
			return err
		}
	}
	return nil
}

func (g *generator) process(ctx context.Context, s source) ([]layerFile, error) {
	shp, err := g.fetch(ctx, s.path+".shp", s.shpSHA)
	if err != nil {
		return nil, err
	}
	dbfRaw, err := g.fetch(ctx, s.path+".dbf", s.dbfSHA)
	if err != nil {
		return nil, err
	}
	recs, err := readSHP(shp)
	if err != nil {
		return nil, err
	}
	attrs, err := readDBF(dbfRaw)
	if err != nil {
		return nil, err
	}
	if attrs.len() != len(recs) {
		return nil, fmt.Errorf("%d shapes but %d attribute rows", len(recs), attrs.len())
	}
	return s.build(recs, attrs)
}

// fetch downloads one member and checks its sha256 against the pin. Errors
// name the member only, never the URL.
func (g *generator) fetch(ctx context.Context, rel, want string) ([]byte, error) {
	name := path.Base(rel)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.baseURL+"/"+rel, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	defer resp.Body.Close() //nolint:errcheck // a fully read download body; nothing to recover from a failed close
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{name: name, code: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(body) > maxDownload {
		return nil, fmt.Errorf("%s: larger than %d bytes", name, maxDownload)
	}
	if sum := sha256.Sum256(body); hex.EncodeToString(sum[:]) != want {
		return nil, &hashError{name: name, got: hex.EncodeToString(sum[:]), want: want}
	}
	return body, nil
}

// polygons clips each record's rings to the coverage boxes.
func polygons(file string) func([]shpRecord, *dbf) ([]layerFile, error) {
	return func(recs []shpRecord, _ *dbf) ([]layerFile, error) {
		var out []basemap.Polygon
		for _, r := range recs {
			for _, box := range coverage() {
				var p basemap.Polygon
				for _, ring := range r.parts {
					if !box.intersects(ring) {
						continue
					}
					if c := clipRing(ring, box); c != nil {
						p = append(p, c)
					}
				}
				if p != nil {
					out = append(out, p)
				}
			}
		}
		return encode(file, func(b *bytes.Buffer) error { return basemap.EncodePolygons(b, out) })
	}
}

// outlines draws each part (a ring of a polygon, or a polyline) as lines
// clipped to the coverage boxes.
func outlines(file string) func([]shpRecord, *dbf) ([]layerFile, error) {
	return func(recs []shpRecord, _ *dbf) ([]layerFile, error) {
		return encode(file, func(b *bytes.Buffer) error {
			return basemap.EncodeLines(b, clipParts(recs, nil))
		})
	}
}

// clipParts clips every part of the records chosen by keep (nil keeps all).
func clipParts(recs []shpRecord, keep func(i int) bool) []basemap.Line {
	var out []basemap.Line
	for i, r := range recs {
		if keep != nil && !keep(i) {
			continue
		}
		for _, part := range r.parts {
			for _, box := range coverage() {
				if !box.intersects(part) {
					continue
				}
				for _, l := range clipLine(part, box) {
					out = append(out, l)
				}
			}
		}
	}
	return out
}

// roads splits the highways by class (renderers/basemap.py): interstates are
// Major Highway and Beltway, secondaries Secondary Highway and Bypass; every
// other class drops.
func roads(recs []shpRecord, attrs *dbf) ([]layerFile, error) {
	class := func(i int) string { s, _ := attrs.str(i, "type"); return s }
	interstate := func(i int) bool { c := class(i); return c == "Major Highway" || c == "Beltway" }
	secondary := func(i int) bool { c := class(i); return c == "Secondary Highway" || c == "Bypass" }

	var files []layerFile
	for _, l := range []struct {
		file string
		keep func(int) bool
	}{{basemap.InterstatesFile, interstate}, {basemap.SecondaryFile, secondary}} {
		out, err := encode(l.file, func(b *bytes.Buffer) error {
			return basemap.EncodeLines(b, clipParts(recs, l.keep))
		})
		if err != nil {
			return nil, err
		}
		files = append(files, out...)
	}
	return files, nil
}

// places keeps NAME and SCALERANK of the places inside a coverage box.
func places(recs []shpRecord, attrs *dbf) ([]layerFile, error) {
	var out []basemap.Place
	for i, r := range recs {
		name, _ := attrs.str(i, "NAME")
		if name == "" || len(r.parts) != 1 || len(r.parts[0]) != 1 {
			continue
		}
		p := r.parts[0][0]
		if !slices.ContainsFunc(coverage(), func(b bbox) bool { return b.contains(p) }) {
			continue
		}
		rank, ok := attrs.integer(i, "SCALERANK")
		if !ok || rank < 0 || rank > unknownRank {
			rank = unknownRank
		}
		out = append(out, basemap.Place{Name: name, Lon: p[0], Lat: p[1], ScaleRank: rank})
	}
	return encode(basemap.PlacesFile, func(b *bytes.Buffer) error { return basemap.EncodePlaces(b, out) })
}

func encode(name string, fn func(*bytes.Buffer) error) ([]layerFile, error) {
	var b bytes.Buffer
	if err := fn(&b); err != nil {
		return nil, errors.Join(fmt.Errorf("encode %s", name), err)
	}
	return []layerFile{{name: name, data: b.Bytes()}}, nil
}

// hashError is a download whose sha256 is not the pinned one.
type hashError struct{ name, got, want string }

func (e *hashError) Error() string {
	return fmt.Sprintf("%s: sha256 %s does not match the pinned %s", e.name, e.got, e.want)
}

// statusError is a download answered with something other than 200.
type statusError struct {
	name string
	code int
}

func (e *statusError) Error() string { return fmt.Sprintf("%s: HTTP %d", e.name, e.code) }
