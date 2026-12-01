// Package metrics defines the service's OpenTelemetry instruments and serves
// them in the Prometheus text format. The exported radar_* family names,
// label keys and render-duration buckets are those of the Python service's
// metrics.py (removed after v0.1.0), so existing dashboards and alerts keep
// working. Each Instruments owns a private meter provider and
// Prometheus registry, so nothing global is touched.
package metrics
