package radarclient

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fullEnvelope = `{
  "site": "TLX",
  "icao": "KTLX",
  "source": "l3",
  "product": "N0Q",
  "requested_product": "N0B",
  "format": "geojson",
  "scan_time": "2026-09-22T17:04:31Z",
  "elevation_deg": 0.5,
  "vcp": 212,
  "bbox": [-99.1, 34.0, -95.4, 36.6],
  "data_age_seconds": 143.25,
  "complete": true,
  "service_version": "1.4.0"
}`

func TestDecodeMetadata_EveryField(t *testing.T) {
	md, err := decodeMetadata([]byte(fullEnvelope))
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
	}
	if md.Source != SourceL3 {
		t.Errorf("Source = %q, want %q", md.Source, SourceL3)
	}
	want := Metadata{
		Site:             "TLX",
		ICAO:             "KTLX",
		Source:           "l3",
		Product:          "N0Q",
		RequestedProduct: "N0B",
		Format:           "geojson",
		ScanTime:         time.Date(2026, 9, 22, 17, 4, 31, 0, time.UTC),
		ElevationDeg:     0.5,
		VCP:              212,
		BBox:             []float64{-99.1, 34.0, -95.4, 36.6},
		DataAgeSeconds:   143.25,
		Complete:         true,
		ServiceVersion:   "1.4.0",
	}
	if !md.ScanTime.Equal(want.ScanTime) {
		t.Errorf("ScanTime = %v, want %v", md.ScanTime, want.ScanTime)
	}
	if md.ScanTime.Location() != time.UTC {
		t.Errorf("ScanTime location = %v, want UTC (iso_z always emits Z)", md.ScanTime.Location())
	}
	if len(md.BBox) != 4 {
		t.Fatalf("BBox = %v, want 4 elements", md.BBox)
	}
	for i := range want.BBox {
		if md.BBox[i] != want.BBox[i] {
			t.Errorf("BBox[%d] = %v, want %v", i, md.BBox[i], want.BBox[i])
		}
	}
	// Metadata carries a []float64, so the struct is NOT comparable with
	// != — that is a property of the type, not of the runtime values, and
	// nilling the slice does not change it. reflect.DeepEqual, with the two
	// non-comparable fields already asserted above and zeroed here.
	md.ScanTime, want.ScanTime = time.Time{}, time.Time{}
	md.BBox, want.BBox = nil, nil
	if !reflect.DeepEqual(md, want) {
		t.Errorf("Metadata = %+v, want %+v", md, want)
	}
}

func TestDecodeMetadata_ProductDiffersFromRequested(t *testing.T) {
	// Level III serves N0Q when N0B is absent (level3.py:74-76). A caller
	// that asked for N0B and tests Product == "N0B" is wrong; the client
	// must carry both values through so it can find that out.
	md, err := decodeMetadata([]byte(fullEnvelope))
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
	}
	if md.Product == md.RequestedProduct {
		t.Fatalf("Product and RequestedProduct collapsed to %q", md.Product)
	}
	if md.Product != "N0Q" || md.RequestedProduct != "N0B" {
		t.Errorf("Product/RequestedProduct = %q/%q, want N0Q/N0B", md.Product, md.RequestedProduct)
	}
}

func TestDecodeMetadata_BBoxNullDecodesToNil(t *testing.T) {
	// bbox is null on BOTH formats whenever no gate is finite (PNG) or none
	// survives the floor (GeoJSON), so nil is a normal value and not a decode
	// failure.
	raw := `{"site":"TLX","icao":"KTLX","source":"l2","product":"base_reflectivity",
	  "requested_product":"base_reflectivity","format":"png",
	  "scan_time":"2026-09-22T17:04:31Z","elevation_deg":0.5,"vcp":212,"bbox":null,
	  "data_age_seconds":1,"complete":false,"service_version":"dev"}`
	md, err := decodeMetadata([]byte(raw))
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
	}
	if md.BBox != nil {
		t.Errorf("BBox = %v, want nil", md.BBox)
	}
}

func TestDecodeMetadata_NonRFC3339ScanTimeIsAnError(t *testing.T) {
	// DRAS tolerates a bad timestamp by falling back to time.Now()
	// (client.go:113-120) because its renderer's format was not guaranteed.
	// Here it is: iso_z (model.py:90-105) raises on a naive datetime and
	// always emits a Z suffix. A parse failure is a real fault.
	raw := `{"site":"TLX","icao":"KTLX","source":"l2","product":"p","requested_product":"p",
	  "format":"png","scan_time":"22 Sep 2026 17:04","elevation_deg":0,"vcp":0,"bbox":null,
	  "data_age_seconds":0,"complete":false,"service_version":"dev"}`
	_, err := decodeMetadata([]byte(raw))
	if err == nil {
		t.Fatal("decodeMetadata accepted a non-RFC3339 scan_time")
	}
	// It is a client-side fault, not one of the six service codes.
	if errors.Is(err, ErrInternal) {
		t.Error("a metadata parse failure must not be flattened into ErrInternal")
	}
}

func TestDecodeMetadata_UnknownFieldsAreIgnored(t *testing.T) {
	// A fourteenth field added to the envelope must not break every
	// deployed client. Plain encoding/json, no DisallowUnknownFields.
	raw := `{"site":"TLX","icao":"KTLX","source":"l2","product":"p","requested_product":"p",
	  "format":"png","scan_time":"2026-09-22T17:04:31Z","elevation_deg":0,"vcp":0,"bbox":null,
	  "data_age_seconds":0,"complete":false,"service_version":"dev","sweep_count":9}`
	md, err := decodeMetadata([]byte(raw))
	if err != nil {
		t.Fatalf("decodeMetadata rejected an unknown field: %v", err)
	}
	if md.Site != "TLX" {
		t.Errorf("Site = %q, want TLX", md.Site)
	}
}

func TestDecodeMetadata_Overlays(t *testing.T) {
	raw := strings.Replace(fullEnvelope, `"service_version": "1.4.0"`,
		`"service_version": "1.4.0","overlays":[{"name":"storm_tracks","drawn":true,"volume_time":"2026-09-22T16:58:40Z","cells":6,"shown":4},{"name":"prob_severe","drawn":true,"valid_time":"2026-09-22T16:58:37Z","product":"ProbSevere 3.0","objects":15,"shown":7},{"name":"other","drawn":false}]`, 1)
	if raw == fullEnvelope {
		t.Fatal("the fixture's service_version was not found")
	}
	md, err := decodeMetadata([]byte(raw))
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
	}
	want := []OverlayStatus{
		{Name: OverlayStormTracks, Drawn: true, VolumeTime: time.Date(2026, 9, 22, 16, 58, 40, 0, time.UTC), Cells: 6, Shown: 4},
		{Name: OverlayProbSevere, Drawn: true, ValidTime: time.Date(2026, 9, 22, 16, 58, 37, 0, time.UTC), Product: "ProbSevere 3.0", Objects: 15, Shown: 7},
		{Name: "other"},
	}
	if !reflect.DeepEqual(md.Overlays, want) {
		t.Errorf("Overlays = %+v, want %+v", md.Overlays, want)
	}
}

func TestDecodeMetadata_NoOverlaysIsNil(t *testing.T) {
	md, err := decodeMetadata([]byte(fullEnvelope))
	if err != nil {
		t.Fatal(err)
	}
	if md.Overlays != nil {
		t.Errorf("Overlays = %+v, want nil", md.Overlays)
	}
}

func TestDecodeMetadata_BadOverlayVolumeTimeIsAnError(t *testing.T) {
	raw := strings.Replace(fullEnvelope, `"service_version": "1.4.0"`,
		`"service_version": "1.4.0","overlays":[{"name":"storm_tracks","drawn":true,"volume_time":"yesterday","cells":1}]`, 1)
	if _, err := decodeMetadata([]byte(raw)); err == nil {
		t.Error("a bad volume_time decoded")
	}
}
