package metrics

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/attribute"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"

	"github.com/jacaudi/radar/internal/cache"
	"github.com/jacaudi/radar/internal/queue"
)

const scopeName = "radar"

// renderBuckets are in seconds, not the SDK's millisecond-shaped defaults: a
// render takes 10-16 s native and about 40 s under emulation (metrics.py:36).
//
//nolint:gochecknoglobals // an immutable bucket table; a pure var expression (go-standards §5.4)
var renderBuckets = []float64{0.5, 1, 2, 5, 10, 15, 20, 30, 45, 60, 90, 120}

// discoveryBuckets are in seconds too: a discovery is a handful of S3 listings,
// well under the SDK default first boundary of 5 s.
//
//nolint:gochecknoglobals // an immutable bucket table; a pure var expression (go-standards §5.4)
var discoveryBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30}

// Instruments is the set of synchronous instruments plus the meter that
// RegisterObservables adds the scrape-time gauges to. It is safe for
// concurrent use.
type Instruments struct {
	meter             metric.Meter
	requests          metric.Int64Counter
	renderDuration    metric.Float64Histogram
	prewarm           metric.Int64Counter
	discoveryDuration metric.Float64Histogram
	discoveryFallback metric.Int64Counter
	requireServed     metric.Int64Counter
}

// builder creates instruments and keeps the first error, so a constructor
// reads as a list of instruments and checks once.
type builder struct {
	meter metric.Meter
	err   error
}

func (b *builder) fail(name string, err error) {
	if b.err == nil && err != nil {
		b.err = fmt.Errorf("metrics: %s: %w", name, err)
	}
}

//nolint:ireturn // OpenTelemetry instruments are interface types; there is no concrete type to return
func (b *builder) counter(name, desc string) metric.Int64Counter {
	inst, err := b.meter.Int64Counter(name, metric.WithDescription(desc))
	b.fail(name, err)
	return inst
}

//nolint:ireturn // OpenTelemetry instruments are interface types; there is no concrete type to return
func (b *builder) histogram(name, desc string) metric.Float64Histogram {
	inst, err := b.meter.Float64Histogram(name, metric.WithUnit("s"), metric.WithDescription(desc))
	b.fail(name, err)
	return inst
}

//nolint:ireturn // OpenTelemetry instruments are interface types; there is no concrete type to return
func (b *builder) intGauge(name, desc string) metric.Int64ObservableGauge {
	inst, err := b.meter.Int64ObservableGauge(name, metric.WithDescription(desc))
	b.fail(name, err)
	return inst
}

//nolint:ireturn // OpenTelemetry instruments are interface types; there is no concrete type to return
func (b *builder) secondsGauge(name, desc string) metric.Float64ObservableGauge {
	inst, err := b.meter.Float64ObservableGauge(name, metric.WithUnit("s"), metric.WithDescription(desc))
	b.fail(name, err)
	return inst
}

//nolint:ireturn // OpenTelemetry instruments are interface types; there is no concrete type to return
func (b *builder) intCounter(name, desc string) metric.Int64ObservableCounter {
	inst, err := b.meter.Int64ObservableCounter(name, metric.WithDescription(desc))
	b.fail(name, err)
	return inst
}

// New builds a private meter provider and Prometheus registry, and returns
// the instruments with the handler that serves the registry. Nothing global is
// registered, so tests and several instances never collide. The default Go and
// process collectors are not attached.
func New() (*Instruments, http.Handler, error) {
	reg := prometheus.NewRegistry()
	exporter, err := otelprom.New(otelprom.WithRegisterer(reg))
	if err != nil {
		return nil, nil, fmt.Errorf("metrics: prometheus exporter: %w", err)
	}
	renderView := sdkmetric.NewView(
		sdkmetric.Instrument{Name: "radar_render_duration"},
		sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{Boundaries: renderBuckets}},
	)
	discoveryView := sdkmetric.NewView(
		sdkmetric.Instrument{Name: "radar_discovery_duration"},
		sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{Boundaries: discoveryBuckets}},
	)
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(exporter),
		sdkmetric.WithResource(resource.NewSchemaless(semconv.ServiceName(scopeName))),
		sdkmetric.WithView(renderView, discoveryView),
	)
	m := provider.Meter(scopeName)
	b := &builder{meter: m}
	i := &Instruments{meter: m}
	i.requests = b.counter("radar_requests", "Scan requests served, by source, format and outcome")
	i.renderDuration = b.histogram("radar_render_duration", "Wall-clock time spent serving one scan request")
	i.prewarm = b.counter("radar_prewarm", "Prewarm attempts, by site, source, format and outcome")
	i.discoveryDuration = b.histogram("radar_discovery_duration", "Time spent discovering the latest scan")
	i.discoveryFallback = b.counter("radar_discovery_fallback", "Discovery fell back from the primary search")
	i.requireServed = b.counter("radar_require_served", "Scan requests with require served, by source, require and the rung that served them")
	if b.err != nil {
		return nil, nil, b.err
	}
	return i, noStore(promhttp.HandlerFor(reg, promhttp.HandlerOpts{})), nil
}

// noStore marks the exposition uncacheable, as the Python /metrics route does.
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// Request counts one served scan request.
func (i *Instruments) Request(source, format, outcome string) {
	i.requests.Add(context.Background(), 1, metric.WithAttributes(
		attribute.String("source", source),
		attribute.String("format", format),
		attribute.String("outcome", outcome)))
}

// RequireServed counts one scan request with require that was served, by the
// rung that served it (design §4.7).
func (i *Instruments) RequireServed(source, require, rung string) {
	i.requireServed.Add(context.Background(), 1, metric.WithAttributes(
		attribute.String("source", source),
		attribute.String("require", require),
		attribute.String("rung", rung)))
}

// RenderDuration records the time spent serving one scan request.
func (i *Instruments) RenderDuration(source, format string, d time.Duration) {
	i.renderDuration.Record(context.Background(), d.Seconds(), metric.WithAttributes(
		attribute.String("source", source),
		attribute.String("format", format)))
}

// Prewarm counts one prewarm attempt.
func (i *Instruments) Prewarm(site, source, format, outcome string) {
	i.prewarm.Add(context.Background(), 1, metric.WithAttributes(
		attribute.String("site", site),
		attribute.String("source", source),
		attribute.String("format", format),
		attribute.String("outcome", outcome)))
}

// DiscoveryDuration records the time one discovery took.
func (i *Instruments) DiscoveryDuration(source string, d time.Duration) {
	i.discoveryDuration.Record(context.Background(), d.Seconds(),
		metric.WithAttributes(attribute.String("source", source)))
}

// DiscoveryFallback counts a discovery that fell back from the primary search.
func (i *Instruments) DiscoveryFallback(source, reason string) {
	i.discoveryFallback.Add(context.Background(), 1, metric.WithAttributes(
		attribute.String("source", source),
		attribute.String("reason", reason)))
}

// CheckSample is one readiness check as the scrape sees it. A zero LastPass
// means the check has never passed and exports no last-success sample.
type CheckSample struct {
	Name, Kind string
	Up         bool
	Latency    time.Duration
	LastPass   time.Time
}

// Observables are the scrape-time sources. Each field is optional; a nil one
// exports nothing. The functions run on every scrape and must be cheap and
// must not block.
type Observables struct {
	Checks        func() []CheckSample
	Queue         *queue.Queue
	Cache         *cache.Cache
	LabelsDropped func() int64
	PublishedAge  func(now time.Time) map[[3]string]float64
}

// observed holds the scrape-time instruments the callback writes to.
type observed struct {
	up                                              metric.Int64ObservableGauge
	dur, last, age                                  metric.Float64ObservableGauge
	depth, capacity, busy, cacheBytes, cacheEntries metric.Int64ObservableGauge
	dropped                                         metric.Int64ObservableCounter
}

// RegisterObservables adds the dependency, queue, cache, label and prewarm-age
// instruments (metrics.py:149-200), read from o at scrape time through one
// callback, so Checks is evaluated once per scrape.
func (i *Instruments) RegisterObservables(o Observables) error {
	b := &builder{meter: i.meter}
	var v observed
	v.up = b.intGauge("radar_dependency_up", "1 when a readiness check passes, 0 when it fails")
	v.dur = b.secondsGauge("radar_dependency_check_duration", "How long the latest evaluation of each check took")
	v.last = b.secondsGauge("radar_dependency_last_success_timestamp", "Unix time of each check's most recent pass")
	v.depth = b.intGauge("radar_render_queue_depth", "Admitted render work not yet complete")
	v.capacity = b.intGauge("radar_render_queue_capacity", "Total admitted work the queue will hold")
	v.busy = b.intGauge("radar_render_workers_busy", "Render workers currently executing")
	v.cacheBytes = b.intGauge("radar_cache_bytes", "Bytes held by the payload cache")
	v.cacheEntries = b.intGauge("radar_cache_entries", "Entries held by the payload cache")
	v.dropped = b.intCounter("radar_labels_dropped", "Map labels dropped for want of room")
	v.age = b.secondsGauge("radar_prewarm_published_age", "Age of the scan each prewarm entry last published")
	if b.err != nil {
		return b.err
	}
	_, err := i.meter.RegisterCallback(func(_ context.Context, obs metric.Observer) error {
		v.observeChecks(obs, o.Checks)
		v.observeQueue(obs, o.Queue)
		v.observeCache(obs, o.Cache)
		if o.LabelsDropped != nil {
			obs.ObserveInt64(v.dropped, o.LabelsDropped())
		}
		v.observeAge(obs, o.PublishedAge)
		return nil
	}, v.up, v.dur, v.last, v.depth, v.capacity, v.busy, v.cacheBytes, v.cacheEntries, v.dropped, v.age)
	if err != nil {
		return fmt.Errorf("metrics: register callback: %w", err)
	}
	return nil
}

func (ob observed) observeChecks(obs metric.Observer, checks func() []CheckSample) {
	if checks == nil {
		return
	}
	for _, c := range checks() {
		name := metric.WithAttributes(attribute.String("name", c.Name))
		nameKind := metric.WithAttributes(attribute.String("name", c.Name), attribute.String("kind", c.Kind))
		obs.ObserveInt64(ob.up, boolToInt(c.Up), nameKind)
		obs.ObserveFloat64(ob.dur, c.Latency.Seconds(), name)
		// Retained across failures: how long a dependency has been down is
		// the only question this gauge answers.
		if !c.LastPass.IsZero() {
			obs.ObserveFloat64(ob.last, float64(c.LastPass.UnixNano())/1e9, name)
		}
	}
}

func (ob observed) observeQueue(obs metric.Observer, q *queue.Queue) {
	if q == nil {
		return
	}
	obs.ObserveInt64(ob.depth, int64(q.Depth()))
	obs.ObserveInt64(ob.capacity, int64(q.Capacity()))
	obs.ObserveInt64(ob.busy, int64(q.Busy()))
}

func (ob observed) observeCache(obs metric.Observer, c *cache.Cache) {
	if c == nil {
		return
	}
	obs.ObserveInt64(ob.cacheBytes, c.Bytes())
	obs.ObserveInt64(ob.cacheEntries, int64(c.Len()))
}

func (ob observed) observeAge(obs metric.Observer, ages func(time.Time) map[[3]string]float64) {
	if ages == nil {
		return
	}
	for k, age := range ages(time.Now()) {
		obs.ObserveFloat64(ob.age, age, metric.WithAttributes(
			attribute.String("site", k[0]),
			attribute.String("source", k[1]),
			attribute.String("format", k[2])))
	}
}

func boolToInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}
