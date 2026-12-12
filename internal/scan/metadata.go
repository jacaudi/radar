package scan

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// timestampLayout is RFC 3339 in UTC with a Z suffix and no fractional
// seconds.
const timestampLayout = "2006-01-02T15:04:05Z"

// Timestamp is a time that marshals as 2006-01-02T15:04:05Z. The value is
// converted to UTC first, never relabelled.
type Timestamp time.Time

// String is the timestamp as the envelope writes it.
func (t Timestamp) String() string {
	return time.Time(t).UTC().Format(timestampLayout)
}

// MarshalJSON implements json.Marshaler.
func (t Timestamp) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.String())
}

// Metadata is the X-Radar-Metadata envelope shared by both formats. Field and
// tag order is the order of model.py Metadata.to_dict, with tilt (issue #47)
// after the elevation it numbers.
type Metadata struct {
	Site             string    `json:"site"`
	ICAO             string    `json:"icao"`
	Source           string    `json:"source"`
	Product          string    `json:"product"`
	RequestedProduct string    `json:"requested_product"`
	Format           string    `json:"format"`
	ScanTime         Timestamp `json:"scan_time"`
	ElevationDeg     float64   `json:"elevation_deg"`
	Tilt             int       `json:"tilt"`
	VCP              int       `json:"vcp"`
	BBox             []float64 `json:"bbox"`
	DataAgeSeconds   float64   `json:"data_age_seconds"`
	Complete         bool      `json:"complete"`
	ServiceVersion   string    `json:"service_version"`
	// Overlays is each overlay the request asked for, in name order; absent
	// when it asked for none (issue #49).
	Overlays []OverlayStatus `json:"overlays,omitempty"`
}

// NewMetadata builds the envelope for a decoded scan. bbox is copied; nil
// stays nil and serializes as null.
func NewMetadata(d *DecodedScan, format string, bbox []float64, dataAgeSeconds float64, serviceVersion string) Metadata {
	b := slices.Clone(bbox)
	return Metadata{
		Site: d.Site.Code, ICAO: d.Site.ICAO, Source: d.Source,
		Product: d.Product, RequestedProduct: d.RequestedProduct, Format: format,
		ScanTime: Timestamp(d.ScanTime), ElevationDeg: d.ElevationDeg, Tilt: d.Tilt, VCP: d.VCP,
		BBox: b, DataAgeSeconds: dataAgeSeconds, Complete: d.Complete,
		ServiceVersion: serviceVersion,
	}
}

// Header is the compact single-line JSON for the X-Radar-Metadata header. It
// returns an error when a field cannot be encoded, which for this struct means
// a NaN or infinite float; there is no fallback value, because a blank or
// partial header would be served as if it were the scan's metadata.
func (m Metadata) Header() (string, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return "", fmt.Errorf("scan: encode metadata header: %w", err)
	}
	return string(b), nil
}
