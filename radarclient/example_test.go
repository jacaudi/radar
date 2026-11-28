package radarclient_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/jacaudi/radar/radarclient"
)

// A stand-in for the radar service, so the example runs without one.
func exampleService() *httptest.Server {
	const envelope = `{"site":"TLX","icao":"KTLX","source":"l3","product":"N0B",` +
		`"requested_product":"N0B","format":"geojson","scan_time":"2026-09-22T17:04:31Z",` +
		`"elevation_deg":0.5,"vcp":212,"bbox":null,"data_age_seconds":12.5,"complete":true,` +
		`"service_version":"example"}`
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Radar-Metadata", envelope)
		w.Header().Set("Content-Type", "application/geo+json")
		fmt.Fprint(w, `{"type":"FeatureCollection","features":[]}`)
	}))
}

func ExampleClient_GeoJSON() {
	srv := exampleService()
	defer srv.Close()

	c, err := radarclient.New(radarclient.Config{BaseURL: srv.URL})
	if err != nil {
		fmt.Println("new:", err)
		return
	}
	scan, err := c.GeoJSON(context.Background(), "KTLX",
		radarclient.WithSource(radarclient.SourceL3),
		radarclient.WithMinDBZ(20),
	)
	if err != nil {
		fmt.Println("geojson:", err)
		return
	}
	fmt.Println(scan.Metadata.Site, scan.Metadata.Product, len(scan.Data))
	// Output: TLX N0B 42
}
