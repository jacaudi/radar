// Package metrics defines the service's OpenTelemetry instruments and serves
// them in the Prometheus text format. It ports service/.../metrics.py: the
// exported radar_* family names, label keys and render-duration buckets match
// the Python service. Each Instruments owns a private meter provider and
// Prometheus registry, so nothing global is touched.
package metrics
