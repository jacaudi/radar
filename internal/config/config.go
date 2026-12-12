package config

import (
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

// Bounds shared by validation and its messages. The two range bounds are the
// physical limits of a NEXRAD sweep; the dBZ pair is what NEXRAD encodes.
const (
	minRangeKM        = 10.0
	maxRangeKM        = 460.0
	minEncodableDBZ   = -32.0
	maxEncodableDBZ   = 95.0
	maxRenderWorkers  = 4
	minQueueTimeout   = 0.1
	maxQueueTimeout   = 40.0
	maxPort           = 65535
	defaultCMap       = "NWSRef"
	defaultAdminPort  = 9090
	defaultServerPort = 8080
)

// DefaultPort is the API port when PORT is unset; `radar healthcheck` probes
// it too.
const DefaultPort = defaultServerPort

// Target is one pre-render target: a site, a source ("l2" or "l3") and an
// output format ("png" or "geojson").
type Target struct {
	Site   sites.Site
	Source string
	Format string
}

// Style is the deployment-wide PNG styling of renderers/style.py.
type Style struct {
	DPI                int
	BorderPX           int
	VMin, VMax         float64
	CMap               string
	ClutterFilter      bool
	ClutterMinDBZ      float64
	ClutterMinRhoHV    float64
	DespeckleSize      int
	ShowLakes          bool
	ShowBorders        bool
	ShowCities         bool
	CitiesMaxScaleRank int
	ShowCounties       bool
	ShowRoads          bool
	ShowPeaks          bool
	ShowColorbar       bool
	ShowScaleBar       bool
	ShowNorthArrow     bool
	ShowFooter         bool
	ShowRadarMarker    bool
	DeconflictLabels   bool
}

// Config is the process configuration: one field per environment variable of
// config.py and style.py, plus the variables the Go service adds.
type Config struct {
	Port                 int
	AdminPort            int
	LogLevelName         string // upper-case, one of DEBUG INFO WARNING ERROR CRITICAL
	LogLevel             slog.Level
	S3BucketL2           string
	S3BucketL3           string
	S3BucketL2Archive    string
	S3BucketMRMS         string // the MRMS bucket the ProbSevere overlay reads (issue #50)
	AWSRegion            string
	DiscoveryTTL         time.Duration
	MaxPayloadBytes      int
	CacheMaxBytes        int
	CacheMaxEntries      int
	GeoJSONDecimate      int
	GeoJSONDBZLevels     [3]int // start, stop (exclusive), step
	RenderWorkers        int
	RenderQueueDepth     int
	RenderQueueTimeout   time.Duration
	RangeLimitKM         float64
	GeoJSONMinDBZ        float64
	ReadyRequireSources  []string // sorted
	ReadyCache           time.Duration
	ReadyFailOnQueueFull bool
	ReadyQueueSaturated  time.Duration
	PrewarmTargets       []Target
	PrewarmInterval      time.Duration
	PrewarmMinRerender   time.Duration
	ShutdownDrain        time.Duration
	ShutdownTimeout      time.Duration
	Style                Style
}

// DBZLevelValues returns the contour levels; stop is exclusive, as in range().
func (c Config) DBZLevelValues() []int {
	var out []int
	for v := c.GeoJSONDBZLevels[0]; v < c.GeoJSONDBZLevels[1]; v += c.GeoJSONDBZLevels[2] {
		out = append(out, v)
	}
	return out
}

// ParseLogLevel maps DEBUG, INFO, WARNING, ERROR and CRITICAL (any case) to
// slog levels; CRITICAL is above Error.
func ParseLogLevel(name string) (slog.Level, error) {
	switch strings.ToUpper(name) {
	case "DEBUG":
		return slog.LevelDebug, nil
	case "INFO":
		return slog.LevelInfo, nil
	case "WARNING":
		return slog.LevelWarn, nil
	case "ERROR":
		return slog.LevelError, nil
	case "CRITICAL":
		return slog.LevelError + 4, nil
	}
	return 0, fmt.Errorf("must be one of [CRITICAL DEBUG ERROR INFO WARNING], got %q", name)
}

// defaults is every default, declared once. Workers and queue depth are
// computed afterwards from the CPU count.
func defaults() Config {
	return Config{
		Port:                 defaultServerPort,
		AdminPort:            defaultAdminPort,
		LogLevelName:         "INFO",
		LogLevel:             slog.LevelInfo,
		S3BucketL2:           "unidata-nexrad-level2-chunks",
		S3BucketL3:           "unidata-nexrad-level3",
		S3BucketL2Archive:    "unidata-nexrad-level2",
		S3BucketMRMS:         "noaa-mrms-pds",
		AWSRegion:            "us-east-1",
		DiscoveryTTL:         30 * time.Second,
		MaxPayloadBytes:      64 * 1024 * 1024,
		CacheMaxBytes:        256 * 1024 * 1024,
		CacheMaxEntries:      256,
		GeoJSONDecimate:      1,
		GeoJSONDBZLevels:     [3]int{20, 80, 5},
		RenderQueueTimeout:   10 * time.Second,
		RangeLimitKM:         230,
		GeoJSONMinDBZ:        20,
		ReadyRequireSources:  []string{scan.SourceL2, scan.SourceL3},
		ReadyCache:           30 * time.Second,
		ReadyFailOnQueueFull: true,
		ReadyQueueSaturated:  15 * time.Second,
		PrewarmInterval:      30 * time.Second,
		PrewarmMinRerender:   120 * time.Second,
		ShutdownDrain:        5 * time.Second,
		ShutdownTimeout:      20 * time.Second,
		Style: Style{
			DPI: 100, BorderPX: 15, VMin: 5, VMax: 75, CMap: defaultCMap,
			ClutterFilter: true, ClutterMinDBZ: 15, ClutterMinRhoHV: 0.85, DespeckleSize: 10,
			ShowLakes: true, ShowBorders: true, ShowCities: true, CitiesMaxScaleRank: 8,
			ShowCounties: true, ShowRoads: true, ShowPeaks: true, ShowColorbar: true,
			ShowScaleBar: true, ShowNorthArrow: true, ShowFooter: true, ShowRadarMarker: true,
			DeconflictLabels: true,
		},
	}
}

// entry assigns one environment variable, already known to be present and
// non-blank, into the config through its parser.
type entry struct {
	key string
	set func(raw string) error
}

func intEntry(key string, dst *int) entry {
	return entry{key, func(raw string) error {
		v, err := parseInt(raw)
		*dst = v
		return err
	}}
}

func floatEntry(key string, dst *float64) entry {
	return entry{key, func(raw string) error {
		v, err := parseFloat(raw)
		*dst = v
		return err
	}}
}

func boolEntry(key string, dst *bool) entry {
	return entry{key, func(raw string) error {
		v, err := parseBool(raw)
		*dst = v
		return err
	}}
}

// stringEntry stores the value untrimmed, as config.py's str_env does.
func stringEntry(key string, dst *string) entry {
	return entry{key, func(raw string) error {
		*dst = raw
		return nil
	}}
}

// maxSeconds keeps a seconds value inside what a time.Duration can hold.
const maxSeconds = float64(math.MaxInt64 / int64(time.Second))

// secondsEntry reads a float number of seconds into a duration.
func secondsEntry(key string, dst *time.Duration) entry {
	return entry{key, func(raw string) error {
		vSec, err := parseFloat(raw)
		if err == nil && math.Abs(vSec) > maxSeconds {
			err = fmt.Errorf("is too large, got %q", raw)
		}
		if err == nil {
			*dst = time.Duration(vSec * float64(time.Second))
		}
		return err
	}}
}

// wholeSecondsEntry reads an integer number of seconds into a duration, for
// the variables config.py reads with int_env.
func wholeSecondsEntry(key string, dst *time.Duration) entry {
	return entry{key, func(raw string) error {
		vSec, err := parseInt(raw)
		if err == nil && math.Abs(float64(vSec)) > maxSeconds {
			err = fmt.Errorf("is too large, got %q", raw)
		}
		if err == nil {
			*dst = time.Duration(vSec) * time.Second
		}
		return err
	}}
}

// entries is the table of every known variable, in a stable order.
func entries(c *Config, port, admin *int) []entry {
	s := &c.Style
	return []entry{
		intEntry("PORT", port),
		{"LOG_LEVEL", func(raw string) error {
			c.LogLevelName = strings.ToUpper(raw)
			lv, err := ParseLogLevel(raw)
			c.LogLevel = lv
			return err
		}},
		stringEntry("S3_BUCKET_L2", &c.S3BucketL2),
		stringEntry("S3_BUCKET_L3", &c.S3BucketL3),
		stringEntry("S3_BUCKET_L2_ARCHIVE", &c.S3BucketL2Archive),
		stringEntry("S3_BUCKET_MRMS", &c.S3BucketMRMS),
		stringEntry("AWS_REGION", &c.AWSRegion),
		wholeSecondsEntry("DISCOVERY_TTL_SECONDS", &c.DiscoveryTTL),
		intEntry("MAX_PAYLOAD_BYTES", &c.MaxPayloadBytes),
		intEntry("CACHE_MAX_BYTES", &c.CacheMaxBytes),
		intEntry("CACHE_MAX_ENTRIES", &c.CacheMaxEntries),
		intEntry("GEOJSON_DECIMATE", &c.GeoJSONDecimate),
		{"GEOJSON_DBZ_LEVELS", func(raw string) error {
			v, err := parseLevels(raw)
			c.GeoJSONDBZLevels = v
			return err
		}},
		intEntry("RENDER_WORKERS", &c.RenderWorkers),
		intEntry("RENDER_QUEUE_DEPTH", &c.RenderQueueDepth),
		secondsEntry("RENDER_QUEUE_TIMEOUT", &c.RenderQueueTimeout),
		floatEntry("RANGE_LIMIT_KM", &c.RangeLimitKM),
		floatEntry("GEOJSON_MIN_DBZ", &c.GeoJSONMinDBZ),
		{"READY_REQUIRE_SOURCES", func(raw string) error {
			v, err := parseSources(raw)
			c.ReadyRequireSources = v
			return err
		}},
		wholeSecondsEntry("READY_CACHE_SECONDS", &c.ReadyCache),
		boolEntry("READY_FAIL_ON_QUEUE_FULL", &c.ReadyFailOnQueueFull),
		secondsEntry("READY_QUEUE_SATURATED_SECONDS", &c.ReadyQueueSaturated),

		intEntry("RENDER_DPI", &s.DPI),
		intEntry("RENDER_BORDER_PX", &s.BorderPX),
		floatEntry("RENDER_VMIN", &s.VMin),
		floatEntry("RENDER_VMAX", &s.VMax),
		stringEntry("RENDER_CMAP", &s.CMap),
		boolEntry("RENDER_CLUTTER_FILTER", &s.ClutterFilter),
		floatEntry("RENDER_CLUTTER_MIN_DBZ", &s.ClutterMinDBZ),
		floatEntry("RENDER_CLUTTER_MIN_RHOHV", &s.ClutterMinRhoHV),
		intEntry("RENDER_DESPECKLE_SIZE", &s.DespeckleSize),
		boolEntry("RENDER_SHOW_LAKES", &s.ShowLakes),
		boolEntry("RENDER_SHOW_BORDERS", &s.ShowBorders),
		boolEntry("RENDER_SHOW_CITIES", &s.ShowCities),
		intEntry("RENDER_CITIES_MAX_SCALERANK", &s.CitiesMaxScaleRank),
		boolEntry("RENDER_SHOW_COUNTIES", &s.ShowCounties),
		boolEntry("RENDER_SHOW_ROADS", &s.ShowRoads),
		boolEntry("RENDER_SHOW_PEAKS", &s.ShowPeaks),
		boolEntry("RENDER_SHOW_COLORBAR", &s.ShowColorbar),
		boolEntry("RENDER_SHOW_SCALE_BAR", &s.ShowScaleBar),
		boolEntry("RENDER_SHOW_NORTH_ARROW", &s.ShowNorthArrow),
		boolEntry("RENDER_SHOW_FOOTER", &s.ShowFooter),
		boolEntry("RENDER_SHOW_RADAR_MARKER", &s.ShowRadarMarker),
		boolEntry("RENDER_DECONFLICT_LABELS", &s.DeconflictLabels),

		intEntry("ADMIN_PORT", admin),
		{"PREWARM_TARGETS", func(raw string) error {
			v, err := parseTargets(raw)
			c.PrewarmTargets = v
			return err
		}},
		secondsEntry("PREWARM_INTERVAL_SECONDS", &c.PrewarmInterval),
		secondsEntry("PREWARM_MIN_RERENDER_SECONDS", &c.PrewarmMinRerender),
		secondsEntry("SHUTDOWN_DRAIN_SECONDS", &c.ShutdownDrain),
		secondsEntry("SHUTDOWN_TIMEOUT_SECONDS", &c.ShutdownTimeout),
	}
}

// KnownKeys lists every environment variable the service reads.
func KnownKeys() []string {
	table := entries(new(Config), new(int), new(int))
	keys := make([]string, len(table))
	for i, e := range table {
		keys[i] = e.key
	}
	return keys
}

// parseTargets reads SITE:source:format entries, e.g. "KATX:l2:png,TLX:l3:geojson".
// Sites are resolved (ATX and KATX are one site) and duplicates dropped,
// keeping the first.
func parseTargets(raw string) ([]Target, error) {
	var out []Target
	for part := range strings.SplitSeq(raw, ",") {
		part = trim(part)
		if part == "" {
			continue
		}
		fields := strings.Split(part, ":")
		if len(fields) != 3 {
			return nil, fmt.Errorf("entry %q must be SITE:source:format", part)
		}
		site, ok := sites.Lookup(fields[0])
		if !ok {
			return nil, fmt.Errorf("entry %q names an unknown site", part)
		}
		source, format := strings.ToLower(trim(fields[1])), strings.ToLower(trim(fields[2]))
		if source != scan.SourceL2 && source != scan.SourceL3 {
			return nil, fmt.Errorf("entry %q has unknown source %q, valid: [l2 l3]", part, source)
		}
		if format != scan.FormatPNG && format != scan.FormatGeoJSON {
			return nil, fmt.Errorf("entry %q has unknown format %q, valid: [geojson png]", part, format)
		}
		t := Target{Site: site, Source: source, Format: format}
		if !slices.ContainsFunc(out, func(o Target) bool {
			return o.Site.ICAO == t.Site.ICAO && o.Source == t.Source && o.Format == t.Format
		}) {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("must name at least one target, got %q", raw)
	}
	return out, nil
}

// FromValues builds the validated configuration from get, which reports a
// variable's raw value and whether it is set. cpus is the usable CPU count
// (runtime.GOMAXPROCS(0)); it only seeds the computed worker default.
func FromValues(get func(key string) (string, bool), cpus int) (Config, error) {
	c := defaults()
	port, admin := defaultServerPort, defaultAdminPort
	table := entries(&c, &port, &admin)

	keys := make([]string, len(table))
	for i, e := range table {
		keys[i] = e.key
	}
	if err := guardBlank(keys, get); err != nil {
		return Config{}, err
	}

	present := make(map[string]bool, len(table))
	for _, e := range table {
		raw, ok := get(e.key)
		if !ok {
			continue
		}
		present[e.key] = true
		if err := e.set(raw); err != nil {
			return Config{}, fmt.Errorf("%s: %w", e.key, err)
		}
	}
	c.Port, c.AdminPort = port, admin

	if !present["RENDER_WORKERS"] {
		c.RenderWorkers = max(1, min(maxRenderWorkers, cpus))
	}
	if !present["RENDER_QUEUE_DEPTH"] {
		c.RenderQueueDepth = 2 * c.RenderWorkers
	}
	if err := validate(c); err != nil {
		return Config{}, err
	}
	return c, nil
}

// validate checks every minimum and range over the decoded struct. LOG_LEVEL
// and the list-valued variables are validated by their parsers.
func validate(c Config) error {
	atLeast := func(key string, v, lo float64) error {
		if v < lo {
			return fmt.Errorf("%s must be >= %g, got %g", key, lo, v)
		}
		return nil
	}
	atMost := func(key string, v, hi float64) error {
		if v > hi {
			return fmt.Errorf("%s must be <= %g, got %g", key, hi, v)
		}
		return nil
	}
	s := c.Style
	checks := []error{
		atLeast("PORT", float64(c.Port), 1),
		atMost("PORT", float64(c.Port), maxPort),
		atLeast("ADMIN_PORT", float64(c.AdminPort), 1),
		atMost("ADMIN_PORT", float64(c.AdminPort), maxPort),
		atLeast("DISCOVERY_TTL_SECONDS", c.DiscoveryTTL.Seconds(), 0),
		atLeast("MAX_PAYLOAD_BYTES", float64(c.MaxPayloadBytes), 1),
		atLeast("CACHE_MAX_BYTES", float64(c.CacheMaxBytes), 1),
		atLeast("CACHE_MAX_ENTRIES", float64(c.CacheMaxEntries), 1),
		atLeast("GEOJSON_DECIMATE", float64(c.GeoJSONDecimate), 1),
		atLeast("RENDER_WORKERS", float64(c.RenderWorkers), 1),
		atLeast("RENDER_QUEUE_DEPTH", float64(c.RenderQueueDepth), 1),
		atLeast("RENDER_QUEUE_TIMEOUT", c.RenderQueueTimeout.Seconds(), minQueueTimeout),
		atMost("RENDER_QUEUE_TIMEOUT", c.RenderQueueTimeout.Seconds(), maxQueueTimeout),
		atLeast("RANGE_LIMIT_KM", c.RangeLimitKM, minRangeKM),
		atMost("RANGE_LIMIT_KM", c.RangeLimitKM, maxRangeKM),
		atLeast("GEOJSON_MIN_DBZ", c.GeoJSONMinDBZ, minEncodableDBZ),
		atMost("GEOJSON_MIN_DBZ", c.GeoJSONMinDBZ, maxEncodableDBZ),
		atLeast("READY_CACHE_SECONDS", c.ReadyCache.Seconds(), 1),
		atLeast("READY_QUEUE_SATURATED_SECONDS", c.ReadyQueueSaturated.Seconds(), 0),
		atLeast("RENDER_DPI", float64(s.DPI), 1),
		atLeast("RENDER_BORDER_PX", float64(s.BorderPX), 0),
		atLeast("RENDER_DESPECKLE_SIZE", float64(s.DespeckleSize), 0),
		atLeast("RENDER_CITIES_MAX_SCALERANK", float64(s.CitiesMaxScaleRank), 0),
		atLeast("PREWARM_INTERVAL_SECONDS", c.PrewarmInterval.Seconds(), 1),
		atLeast("PREWARM_MIN_RERENDER_SECONDS", c.PrewarmMinRerender.Seconds(), 0),
		atLeast("SHUTDOWN_DRAIN_SECONDS", c.ShutdownDrain.Seconds(), 0),
		atLeast("SHUTDOWN_TIMEOUT_SECONDS", c.ShutdownTimeout.Seconds(), 0),
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}
	if c.AdminPort == c.Port {
		return fmt.Errorf("ADMIN_PORT must differ from PORT, both are %d", c.Port)
	}
	if s.CMap != defaultCMap {
		return fmt.Errorf("RENDER_CMAP must be %q, got %q", defaultCMap, s.CMap)
	}
	return nil
}
