package radarclient

import (
	"os"
	"reflect"
	"testing"
	"time"
)

// The other half of the contract test. The fixture is the /v1/scan metadata
// the Python service produced (its test_metadata_contract.py held it fixed
// until the service was removed after v0.1.0); this asserts the Go decoder
// still reads every field Go knows.
func TestMetadataDecoder_MatchesTheCommittedFixture(t *testing.T) {
	raw, err := os.ReadFile("../testdata/fixtures/metadata_envelope.json")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	md, err := decodeMetadata(raw)
	if err != nil {
		t.Fatalf("decodeMetadata: %v", err)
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
		Tilt:             1,
		VCP:              212,
		DataAgeSeconds:   143.25,
		Complete:         true,
		ServiceVersion:   "1.4.0",
	}
	wantBBox := []float64{-99.1, 34.0, -95.4, 36.6}
	if len(md.BBox) != len(wantBBox) {
		t.Fatalf("BBox = %v, want %v", md.BBox, wantBBox)
	}
	for i := range wantBBox {
		if md.BBox[i] != wantBBox[i] {
			t.Errorf("BBox[%d] = %v, want %v", i, md.BBox[i], wantBBox[i])
		}
	}
	if !md.ScanTime.Equal(want.ScanTime) {
		t.Errorf("ScanTime = %v, want %v", md.ScanTime, want.ScanTime)
	}
	// reflect.DeepEqual, not !=: Metadata carries a []float64.
	md.BBox, md.ScanTime = nil, time.Time{}
	want.ScanTime = time.Time{}
	if !reflect.DeepEqual(md, want) {
		t.Errorf("Metadata = %+v, want %+v", md, want)
	}
}
