package basemap

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"reflect"
	"testing"
)

// inside is an even-odd point-in-polygon test over all of a polygon's rings.
func inside(p Polygon, lon, lat float64) bool {
	in := false
	for _, ring := range p {
		for i, j := 0, len(ring)-1; i < len(ring); j, i = i, i+1 {
			a, b := ring[i], ring[j]
			if (a[1] > lat) != (b[1] > lat) && lon < (b[0]-a[0])*(lat-a[1])/(b[1]-a[1])+a[0] {
				in = !in
			}
		}
	}
	return in
}

func onLand(d *Data, lon, lat float64) bool {
	for _, p := range d.Land {
		if inside(p, lon, lat) {
			return true
		}
	}
	return false
}

func TestLoadEmbedded(t *testing.T) {
	d, err := Load()
	if err != nil {
		t.Fatal(err)
	}

	if !onLand(d, -122.33, 47.61) {
		t.Error("Seattle is not on land")
	}
	if onLand(d, -124.5, 47.5) {
		t.Error("the Pacific is on land")
	}
	if len(d.States) < 49 {
		t.Errorf("States = %d, want >= 49", len(d.States))
	}
	for name, n := range map[string]int{
		"Counties": len(d.Counties), "Coastline": len(d.Coastline), "Borders": len(d.Borders),
		"Lakes": len(d.Lakes), "LakesNA": len(d.LakesNA), "Interstates": len(d.Interstates),
		"Secondary": len(d.Secondary), "Land": len(d.Land), "Places": len(d.Places),
	} {
		if n == 0 {
			t.Errorf("%s is empty", name)
		}
		t.Logf("%s: %d features", name, n)
	}

	names := map[string]bool{}
	for _, p := range d.Places {
		names[p.Name] = true
		if !Covered(p.Lon, p.Lat) {
			t.Errorf("%s at %v,%v is outside the coverage boxes", p.Name, p.Lon, p.Lat)
		}
	}
	for _, want := range []string{"Seattle", "Oklahoma City"} {
		if !names[want] {
			t.Errorf("Places lacks %s", want)
		}
	}

	open := 0
	for _, set := range [][]Polygon{d.Land, d.Lakes, d.LakesNA} {
		for _, p := range set {
			for _, ring := range p {
				if len(ring) < 4 || ring[0] != ring[len(ring)-1] {
					open++
				}
			}
		}
	}
	if open != 0 {
		t.Errorf("%d rings are open or degenerate", open)
	}

	var total int64
	err = fs.WalkDir(dataFS, "data", func(_ string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		info, err := e.Info()
		if err == nil {
			total += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("embedded layer data: %d bytes", total)

	d2, err := Load()
	if err != nil || d2 != d {
		t.Errorf("Load decodes once: same pointer = %v, err = %v", d2 == d, err)
	}
}

func TestCovered(t *testing.T) {
	for _, c := range []struct {
		name     string
		lon, lat float64
		want     bool
	}{
		{"Guam", 144.8, 13.45, true},
		{"Honolulu", -157.9, 21.3, true},
		{"Oklahoma", -97.4, 35.5, true},
		{"null_island", 0, 0, false},
		{"too_far_north", -97, 80, false},
		{"east_of_guam_box", 160, 15, false},
	} {
		if got := Covered(c.lon, c.lat); got != c.want {
			t.Errorf("%s: Covered = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestLayerRoundTrip(t *testing.T) {
	polys := []Polygon{{{{-100, 40}, {-100, 41}, {-99, 41}, {-100, 40}}}}
	lines := []Line{{{-100.5, 40.25}, {-99.125, 41}}}
	places := []Place{{Name: "Zürich-ish", Lon: -97.5, Lat: 35.25, ScaleRank: 3}}

	var b bytes.Buffer
	if err := EncodePolygons(&b, polys); err != nil {
		t.Fatal(err)
	}
	if got, err := decodePolygons(b.Bytes()); err != nil || !reflect.DeepEqual(got, polys) {
		t.Errorf("polygons: %v, %v", got, err)
	}

	b.Reset()
	if err := EncodeLines(&b, lines); err != nil {
		t.Fatal(err)
	}
	if got, err := decodeLines(b.Bytes()); err != nil || !reflect.DeepEqual(got, lines) {
		t.Errorf("lines: %v, %v", got, err)
	}
	if _, err := decodePlaces(b.Bytes()); err == nil {
		t.Error("a lines file decoded as places")
	}

	b.Reset()
	if err := EncodePlaces(&b, places); err != nil {
		t.Fatal(err)
	}
	if got, err := decodePlaces(b.Bytes()); err != nil || !reflect.DeepEqual(got, places) {
		t.Errorf("places: %v, %v", got, err)
	}
	if _, err := decodeLines(b.Bytes()); err == nil {
		t.Error("a places file decoded as lines")
	}
}

func TestEncodeIsDeterministic(t *testing.T) {
	lines := []Line{{{-100.5, 40.25}, {-99.125, 41}}}
	var a, b bytes.Buffer
	if err := EncodeLines(&a, lines); err != nil {
		t.Fatal(err)
	}
	if err := EncodeLines(&b, lines); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Error("two encodes of the same layer differ")
	}
}

func TestEncodeRejectsOutOfRange(t *testing.T) {
	if err := EncodeLines(new(bytes.Buffer), []Line{{{999, 0}, {0, 0}}}); err == nil {
		t.Error("a longitude of 999 was encoded")
	}
}

func TestDecodeRefusesHostileCounts(t *testing.T) {
	// a valid gzip stream whose header promises over a billion lines
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte("RBML\x01\x00\x00\x00\x02\xff\xff\xff\x3f"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeLines(gz.Bytes()); err == nil {
		t.Error("a line count the stream cannot hold was accepted")
	}
}

func FuzzLoadLayer(f *testing.F) {
	var b bytes.Buffer
	if err := EncodePolygons(&b, []Polygon{{{{-100, 40}, {-100, 41}, {-99, 41}, {-100, 40}}}}); err != nil {
		f.Fatal(err)
	}
	f.Add(b.Bytes())
	b.Reset()
	if err := EncodeLines(&b, []Line{{{-100.5, 40.25}, {-99.125, 41}}}); err != nil {
		f.Fatal(err)
	}
	f.Add(b.Bytes())
	b.Reset()
	if err := EncodePlaces(&b, []Place{{Name: "Seattle", Lon: -122.33, Lat: 47.61, ScaleRank: 1}}); err != nil {
		f.Fatal(err)
	}
	f.Add(b.Bytes())
	for _, name := range []string{BordersFile, PlacesFile} { // real layers, the smallest two
		raw, err := dataFS.ReadFile("data/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(raw)
	}
	f.Fuzz(func(_ *testing.T, raw []byte) {
		_, _ = decodePolygons(raw)
		_, _ = decodeLines(raw)
		_, _ = decodePlaces(raw)
	})
}
