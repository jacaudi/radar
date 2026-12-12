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
	}, nil
}
