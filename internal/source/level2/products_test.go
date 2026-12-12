package level2

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

func TestProductsListTheCatalogueAfterReflectivity(t *testing.T) {
	want := []string{"base_reflectivity", "velocity", "correlation_coefficient", "differential_reflectivity"}
	if got := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Products(); !slices.Equal(got, want) {
		t.Fatalf("Products() = %v, want %v", got, want)
	}
}

// Discovery is the same for every product (a volume holds all of them); the
// ref names the product asked for.
func TestRefsNameTheRequestedProduct(t *testing.T) {
	r := newRing()
	r.fill(span(1, 60), 29, 1000)
	s, _ := newTestSource(r)
	site := sites.Site{ICAO: "KTST"}
	for _, p := range []string{"velocity", "correlation_coefficient", "differential_reflectivity"} {
		latest, err := s.Latest(t.Context(), site, p)
		if err != nil || latest == nil {
			t.Fatalf("%s: Latest = %v, %v", p, latest, err)
		}
		hist, err := s.History(t.Context(), site, p, 2)
		if err != nil || len(hist) != 2 {
			t.Fatalf("%s: History = %v, %v", p, hist, err)
		}
		for _, ref := range append(hist, *latest) {
			if ref.Product != p || ref.RequestedProduct != p {
				t.Errorf("%s: ref names %q / %q", p, ref.Product, ref.RequestedProduct)
			}
		}
		base, _ := s.Latest(t.Context(), site, "base_reflectivity")
		if latest.Identity != base.Identity {
			t.Errorf("%s: newest volume %s, base_reflectivity's %s", p, latest.Identity, base.Identity)
		}
	}
}

func decodeProduct(t *testing.T, file, product string) *scan.DecodedScan {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixturesDir, file))
	if err != nil {
		t.Fatal(err)
	}
	ref := testRef()
	ref.Product, ref.RequestedProduct = product, product
	d, err := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(t.Context(), raw, ref)
	if err != nil {
		t.Fatalf("Decode(%s, %s): %v", file, product, err)
	}
	return d
}

func rangeOf(vals []float32) (lo, hi float64, valid int) {
	lo, hi = math.Inf(1), math.Inf(-1)
	for _, v := range vals {
		if !math.IsNaN(float64(v)) {
			lo, hi, valid = min(lo, float64(v)), max(hi, float64(v)), valid+1
		}
	}
	return lo, hi, valid
}

// KIND's storm volume: velocity from the Doppler cut (sweep 1), in knots; the
// dual-pol fields from the surveillance cut (sweep 0), in their own units.
// Ranges and counts are Py-ART's for the same sweeps (l2_storm.bin).
func TestDecodeEachProductFromItsCut(t *testing.T) {
	const kt = 3600.0 / 1852.0
	for _, tc := range []struct {
		product string
		lo, hi  float64
		valid   int
	}{
		{"velocity", -24 * kt, 24 * kt, 425700},
		{"correlation_coefficient", 0.2083333283662796, 1.0516666173934937, 508059},
		{"differential_reflectivity", -13, 20, 508059},
	} {
		t.Run(tc.product, func(t *testing.T) {
			d := decodeProduct(t, "l2_storm.bin", tc.product)
			lo, hi, n := rangeOf(d.REF)
			if math.Abs(lo-tc.lo) > 1e-4 || math.Abs(hi-tc.hi) > 1e-4 || n != tc.valid {
				t.Errorf("%d values %v..%v, want %d %v..%v", n, lo, hi, tc.valid, tc.lo, tc.hi)
			}
			if d.Product != tc.product || d.RequestedProduct != tc.product || d.RHO != nil {
				t.Errorf("Product %q RequestedProduct %q RHO set %v", d.Product, d.RequestedProduct, d.RHO != nil)
			}
			if len(d.REF) != d.NRays()*d.NGates || d.NRays() != 720 {
				t.Errorf("%d values for %d rays x %d gates", len(d.REF), d.NRays(), d.NGates)
			}
			if math.Abs(d.ElevationDeg-0.4833984375) > 1e-6 {
				t.Errorf("ElevationDeg %v", d.ElevationDeg)
			}
		})
	}
	// Velocity's cut starts after the surveillance cut it follows.
	vel, ref := decodeProduct(t, "l2_storm.bin", "velocity"), decodeProduct(t, "l2_storm.bin", "differential_reflectivity")
	if !vel.ScanTime.After(ref.ScanTime) {
		t.Errorf("velocity cut at %v, not after the surveillance cut at %v", vel.ScanTime, ref.ScanTime)
	}
}

func TestDecodeVelocityBeforeItsCutIsNoRecentScan(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixturesDir, "smoke_l2.bin"))
	if err != nil {
		t.Fatal(err)
	}
	ref := testRef()
	ref.Product, ref.RequestedProduct = "velocity", "velocity"
	_, err = newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(t.Context(), raw, ref)
	var se *scan.Error
	if !errors.As(err, &se) || se.Code != scan.NoRecentScan {
		t.Fatalf("err = %v, want no_recent_scan", err)
	}
}

func TestNewestInNamesTheRequestedProduct(t *testing.T) {
	ref, err := archiveSource(newFakeArchive(dayKeys...)).NewestIn(t.Context(), archiveSite, "velocity",
		time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 16, 20, 0, 0, time.UTC))
	if err != nil || ref == nil {
		t.Fatalf("NewestIn = %v, %v", ref, err)
	}
	if ref.Product != "velocity" || ref.RequestedProduct != "velocity" {
		t.Errorf("ref names %q / %q, want velocity", ref.Product, ref.RequestedProduct)
	}
}

// tilt reaches the product's cut: velocity at tilt 2 is the 0.88° Doppler cut.
func TestDecodeVelocityAtTiltTwo(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(fixturesDir, "l2_storm.bin"))
	if err != nil {
		t.Fatal(err)
	}
	ref := testRef()
	ref.Product, ref.RequestedProduct, ref.Tilt = "velocity", "velocity", 2
	d, err := newSource(&fakeBucket{fakeLister: newRing().finish(false)}).Decode(t.Context(), raw, ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, n := rangeOf(d.REF); d.Tilt != 2 || math.Abs(d.ElevationDeg-0.87890625) > 1e-6 || n == 0 {
		t.Errorf("tilt %d at %v° with %d values, want tilt 2 at 0.879°", d.Tilt, d.ElevationDeg, n)
	}
}
