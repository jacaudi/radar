package level3

import (
	"math"
	"slices"
	"testing"

	"github.com/jacaudi/radar/internal/scan"
)

func TestProductsListTheCatalogueAfterReflectivity(t *testing.T) {
	want := []string{"N0B", "N0Q", "velocity", "correlation_coefficient", "differential_reflectivity"}
	if got := New(nil).Products(); !slices.Equal(got, want) {
		t.Fatalf("Products() = %v, want %v", got, want)
	}
}

// A word product lists the bucket under its NWS key and serves that key as
// Product, with the word as RequestedProduct.
func TestWordProductsListTheirNWSKey(t *testing.T) {
	for _, tc := range []struct{ product, key string }{
		{"velocity", "N0G"},
		{"correlation_coefficient", "N0C"},
		{"differential_reflectivity", "N0X"},
	} {
		t.Run(tc.product, func(t *testing.T) {
			s, b := newTestSource()
			b.put(key(tc.key, today(0, 5)), nil)
			b.put(key("N0B", today(0, 6)), nil)
			ref, err := s.Latest(t.Context(), tlx, tc.product)
			if err != nil {
				t.Fatal(err)
			}
			if ref == nil || ref.Identity != key(tc.key, today(0, 5)) {
				t.Fatalf("ref = %+v, want the %s object", ref, tc.key)
			}
			if ref.Product != tc.key || ref.RequestedProduct != tc.product {
				t.Errorf("Product %q RequestedProduct %q, want %q %q", ref.Product, ref.RequestedProduct, tc.key, tc.product)
			}
			for _, p := range b.lists {
				if p[:8] != "TLX_"+tc.key+"_" {
					t.Errorf("listed %q, want only %s prefixes", p, tc.key)
				}
			}
			at, err := s.NewestIn(t.Context(), tlx, tc.product, today(0, 0), today(0, 9))
			if err != nil || at == nil || at.Product != tc.key || at.RequestedProduct != tc.product {
				t.Errorf("NewestIn = %+v, %v", at, err)
			}
		})
	}
}

func TestDecodeVelocityIsInKnots(t *testing.T) {
	raw := fixture(t, "hgx_n0g.nids")
	ref := scan.Ref{Source: "l3", Site: tlx, Product: "N0G", RequestedProduct: "velocity"}
	d, err := New(nil).Decode(t.Context(), raw, ref)
	if err != nil {
		t.Fatal(err)
	}
	if d.Product != "N0G" || d.RequestedProduct != "velocity" || d.RHO != nil {
		t.Errorf("Product %q RequestedProduct %q RHO nil %v", d.Product, d.RequestedProduct, d.RHO == nil)
	}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, v := range d.REF {
		if !math.IsNaN(float64(v)) {
			lo, hi = min(lo, float64(v)), max(hi, float64(v))
		}
	}
	// Py-ART reads -53.5 and 63.0 m/s from this file (hgx_n0g.nids).
	const kt = 3600.0 / 1852.0
	if math.Abs(lo+53.5*kt) > 1e-3 || math.Abs(hi-63.0*kt) > 1e-3 {
		t.Errorf("velocity range %v..%v kt, want %v..%v", lo, hi, -53.5*kt, 63.0*kt)
	}
}

func TestDecodeDualPolKeepsItsUnits(t *testing.T) {
	for _, tc := range []struct {
		fixture, key, product string
		lo, hi                float64
	}{
		{"hgx_n0c.nids", "N0C", "correlation_coefficient", 0.2083333283662796, 1.0516666173934937},
		{"hgx_n0x.nids", "N0X", "differential_reflectivity", -7.875, 7.9375},
	} {
		d, err := New(nil).Decode(t.Context(), fixture(t, tc.fixture), scan.Ref{Site: tlx, Product: tc.key, RequestedProduct: tc.product})
		if err != nil {
			t.Fatal(err)
		}
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, v := range d.REF {
			if !math.IsNaN(float64(v)) {
				lo, hi = min(lo, float64(v)), max(hi, float64(v))
			}
		}
		if lo != tc.lo || hi != tc.hi {
			t.Errorf("%s range %v..%v, want %v..%v", tc.product, lo, hi, tc.lo, tc.hi)
		}
	}
}

// A file whose product code is not the one the request names is refused, so a
// mislabelled object never renders under another product's colours.
func TestDecodeRefusesAFileOfAnotherProduct(t *testing.T) {
	for _, tc := range []struct{ fixture, product string }{
		{"smoke_l3.nids", "velocity"},
		{"hgx_n0g.nids", "correlation_coefficient"},
		{"hgx_n0c.nids", "N0B"},
	} {
		_, err := New(nil).Decode(t.Context(), fixture(t, tc.fixture), scan.Ref{Site: tlx, RequestedProduct: tc.product})
		wantCode(t, err, scan.DecodeFailed)
	}
}
