package radarclient

import (
	"encoding/json"
	"fmt"
	"time"
)

// Metadata mirrors model.py:152-170's to_dict() — thirteen fields, the same
// shape on both formats and under both encodings — plus Tilt (issue #47).
//
// ElevationDeg is the served sweep's angle and Tilt its 1-based index among
// the scan pattern's distinct angles; a service older than tilts sends none,
// and Tilt is then 0.
//
// Product and RequestedProduct can differ and a caller must not assume
// otherwise: a Level III request for ProductVelocity is served from the NWS
// product N0G, and the envelope then carries product "N0G" with
// requested_product "velocity". RequestedProduct echoes what was asked;
// Product is what was served. (There is no fallback between products: a
// request for N0B is never served N0Q.)
//
// BBox describes the DATA, not the rendered view: WithCenter and WithRangeKM
// change a PNG's framing and do not change BBox. It is null on a PNG when no
// gate is finite (png.py:300-302 applies no dBZ floor), and null on GeoJSON
// when the floor-masked set is empty (geojson.py:59-65) or decimation empties
// it (geojson.py:71-75). Either way nil is a normal value, not a decode
// failure.
//
// Source is the named type so it compares against SourceL2 / SourceL3; a
// value the service adds later still decodes, because the type is an open
// string.
type Metadata struct {
	Site             string
	ICAO             string
	Source           Source
	Product          string
	RequestedProduct string
	Format           string
	ScanTime         time.Time
	ElevationDeg     float64
	Tilt             int
	VCP              int
	BBox             []float64
	DataAgeSeconds   float64
	Complete         bool
	ServiceVersion   string
	// Overlays is each overlay the request asked for with WithOverlays, in
	// name order; nil when it asked for none.
	Overlays []OverlayStatus
}

// OverlayStatus is one requested overlay: whether it was drawn and, for the
// storm tracks, the volume they are from and how many cells they hold; for
// ProbSevere, the file's time and version and how many objects it drew. An
// overlay is not drawn when the radar published nothing to draw for the scan,
// which for the newest scan's storm tracks is common: an NST appears about
// six minutes after its volume starts.
type OverlayStatus struct {
	Name       Overlay
	Drawn      bool
	VolumeTime time.Time // zero when not drawn
	Cells      int
	// Shown is how many of the Cells were drawn under WithTrackLimit, or of
	// the Objects under WithProbMin. A service older than track_limit sends
	// none, so it is 0 there even for a drawn overlay.
	Shown int
	// ValidTime is the ProbSevere file's time; zero for other overlays and
	// when not drawn.
	ValidTime time.Time
	// Product is the ProbSevere file's version, such as "ProbSevere 3.0".
	Product string
	// Objects is how many ProbSevere objects met the view: the PNG's map, or
	// the scan's extent in GeoJSON.
	Objects int
}

// metadataWire is the JSON shape. It exists because scan_time crosses the
// wire as an RFC3339 string and Metadata exposes a time.Time.
//
// No DisallowUnknownFields: a fourteenth field added to the envelope must
// not break every deployed client.
type metadataWire struct {
	Site             string    `json:"site"`
	ICAO             string    `json:"icao"`
	Source           string    `json:"source"`
	Product          string    `json:"product"`
	RequestedProduct string    `json:"requested_product"`
	Format           string    `json:"format"`
	ScanTime         string    `json:"scan_time"`
	ElevationDeg     float64   `json:"elevation_deg"`
	Tilt             int       `json:"tilt"`
	VCP              int       `json:"vcp"`
	BBox             []float64 `json:"bbox"`
	DataAgeSeconds   float64   `json:"data_age_seconds"`
	Complete         bool      `json:"complete"`
	ServiceVersion   string    `json:"service_version"`
	Overlays         []struct {
		Name       string `json:"name"`
		Drawn      bool   `json:"drawn"`
		VolumeTime string `json:"volume_time"`
		Cells      int    `json:"cells"`
		ValidTime  string `json:"valid_time"`
		Product    string `json:"product"`
		Objects    int    `json:"objects"`
		Shown      int    `json:"shown"`
	} `json:"overlays"`
}

// decodeMetadata parses one metadata envelope. One decoder, two call sites:
// the X-Radar-Metadata header on the raw path and the "metadata" member on
// the base64 path, because app.py:273 serializes the same to_dict() into
// both.
//
// A failure here is a CLIENT-SIDE fault and is returned as a plain wrapped
// error, never mapped onto one of the six service codes — flattening it into
// ErrInternal would tell a caller the service failed when it did not.
func decodeMetadata(raw []byte) (Metadata, error) {
	var w metadataWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return Metadata{}, fmt.Errorf("decode metadata envelope: %w", err)
	}
	// iso_z (model.py:90-105) refuses a naive datetime and emits
	// astimezone(UTC) with a Z suffix, so time.RFC3339 parses it. The service
	// always sends Z; the .UTC() below normalises any other RFC3339 offset.
	scanTime, err := time.Parse(time.RFC3339, w.ScanTime)
	if err != nil {
		return Metadata{}, fmt.Errorf("parse scan_time %q: %w", w.ScanTime, err)
	}
	var overlays []OverlayStatus
	for _, o := range w.Overlays {
		st := OverlayStatus{Name: Overlay(o.Name), Drawn: o.Drawn, Cells: o.Cells, Shown: o.Shown, Product: o.Product, Objects: o.Objects}
		for _, t := range []struct {
			name, raw string
			dst       *time.Time
		}{{"volume_time", o.VolumeTime, &st.VolumeTime}, {"valid_time", o.ValidTime, &st.ValidTime}} {
			if t.raw == "" {
				continue
			}
			v, err := time.Parse(time.RFC3339, t.raw)
			if err != nil {
				return Metadata{}, fmt.Errorf("parse overlay %s %q: %w", t.name, t.raw, err)
			}
			*t.dst = v.UTC()
		}
		overlays = append(overlays, st)
	}
	return Metadata{
		Site:             w.Site,
		ICAO:             w.ICAO,
		Source:           Source(w.Source),
		Product:          w.Product,
		RequestedProduct: w.RequestedProduct,
		Format:           w.Format,
		ScanTime:         scanTime.UTC(),
		ElevationDeg:     w.ElevationDeg,
		Tilt:             w.Tilt,
		VCP:              w.VCP,
		BBox:             w.BBox,
		DataAgeSeconds:   w.DataAgeSeconds,
		Complete:         w.Complete,
		ServiceVersion:   w.ServiceVersion,
		Overlays:         overlays,
	}, nil
}
