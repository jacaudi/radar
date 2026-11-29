package main

import (
	"fmt"
	"reflect"

	"github.com/spf13/viper"

	"github.com/jacaudi/radar/internal/config"
)

// These are set by -ldflags "-X main.version=… -X main.commit=… -X main.date=…".
//
//nolint:unused // set by -ldflags; read by the version subcommand (Task 29)
var (
	version = "development"
	commit  = ""
	date    = ""
)

// envValues holds the raw text of every known variable, one string per key.
// viper fills it from the environment map; internal/config parses it.
type envValues struct {
	Port                       string `mapstructure:"PORT"`
	LogLevel                   string `mapstructure:"LOG_LEVEL"`
	S3BucketL2                 string `mapstructure:"S3_BUCKET_L2"`
	S3BucketL3                 string `mapstructure:"S3_BUCKET_L3"`
	AwsRegion                  string `mapstructure:"AWS_REGION"`
	DiscoveryTTLSeconds        string `mapstructure:"DISCOVERY_TTL_SECONDS"`
	MaxPayloadBytes            string `mapstructure:"MAX_PAYLOAD_BYTES"`
	CacheMaxBytes              string `mapstructure:"CACHE_MAX_BYTES"`
	CacheMaxEntries            string `mapstructure:"CACHE_MAX_ENTRIES"`
	GeojsonDecimate            string `mapstructure:"GEOJSON_DECIMATE"`
	GeojsonDbzLevels           string `mapstructure:"GEOJSON_DBZ_LEVELS"`
	RenderWorkers              string `mapstructure:"RENDER_WORKERS"`
	RenderQueueDepth           string `mapstructure:"RENDER_QUEUE_DEPTH"`
	RenderQueueTimeout         string `mapstructure:"RENDER_QUEUE_TIMEOUT"`
	RangeLimitKm               string `mapstructure:"RANGE_LIMIT_KM"`
	GeojsonMinDbz              string `mapstructure:"GEOJSON_MIN_DBZ"`
	ReadyRequireSources        string `mapstructure:"READY_REQUIRE_SOURCES"`
	ReadyCacheSeconds          string `mapstructure:"READY_CACHE_SECONDS"`
	ReadyFailOnQueueFull       string `mapstructure:"READY_FAIL_ON_QUEUE_FULL"`
	ReadyQueueSaturatedSeconds string `mapstructure:"READY_QUEUE_SATURATED_SECONDS"`
	RenderDpi                  string `mapstructure:"RENDER_DPI"`
	RenderBorderPx             string `mapstructure:"RENDER_BORDER_PX"`
	RenderVmin                 string `mapstructure:"RENDER_VMIN"`
	RenderVmax                 string `mapstructure:"RENDER_VMAX"`
	RenderCmap                 string `mapstructure:"RENDER_CMAP"`
	RenderClutterFilter        string `mapstructure:"RENDER_CLUTTER_FILTER"`
	RenderClutterMinDbz        string `mapstructure:"RENDER_CLUTTER_MIN_DBZ"`
	RenderClutterMinRhohv      string `mapstructure:"RENDER_CLUTTER_MIN_RHOHV"`
	RenderDespeckleSize        string `mapstructure:"RENDER_DESPECKLE_SIZE"`
	RenderShowLakes            string `mapstructure:"RENDER_SHOW_LAKES"`
	RenderShowBorders          string `mapstructure:"RENDER_SHOW_BORDERS"`
	RenderShowCities           string `mapstructure:"RENDER_SHOW_CITIES"`
	RenderCitiesMaxScalerank   string `mapstructure:"RENDER_CITIES_MAX_SCALERANK"`
	RenderShowCounties         string `mapstructure:"RENDER_SHOW_COUNTIES"`
	RenderShowRoads            string `mapstructure:"RENDER_SHOW_ROADS"`
	RenderShowPeaks            string `mapstructure:"RENDER_SHOW_PEAKS"`
	RenderShowColorbar         string `mapstructure:"RENDER_SHOW_COLORBAR"`
	RenderShowScaleBar         string `mapstructure:"RENDER_SHOW_SCALE_BAR"`
	RenderShowNorthArrow       string `mapstructure:"RENDER_SHOW_NORTH_ARROW"`
	RenderShowFooter           string `mapstructure:"RENDER_SHOW_FOOTER"`
	RenderShowRadarMarker      string `mapstructure:"RENDER_SHOW_RADAR_MARKER"`
	RenderDeconflictLabels     string `mapstructure:"RENDER_DECONFLICT_LABELS"`
	AdminPort                  string `mapstructure:"ADMIN_PORT"`
	PrewarmTargets             string `mapstructure:"PREWARM_TARGETS"`
	PrewarmIntervalSeconds     string `mapstructure:"PREWARM_INTERVAL_SECONDS"`
	PrewarmMinRerenderSeconds  string `mapstructure:"PREWARM_MIN_RERENDER_SECONDS"`
	ShutdownDrainSeconds       string `mapstructure:"SHUTDOWN_DRAIN_SECONDS"`
	ShutdownTimeoutSeconds     string `mapstructure:"SHUTDOWN_TIMEOUT_SECONDS"`
}

// loadConfig reads the configuration through viper (go-standards §10): the
// variables lookup reports are merged into viper, decoded into envValues, and
// handed to internal/config, whose Python-identical parsers do the typing.
// Viper's own weak decoding never sees a number or a boolean.
func loadConfig(lookup func(string) (string, bool), cpus int) (config.Config, error) {
	present := make(map[string]bool)
	merged := make(map[string]any)
	for _, key := range config.KnownKeys() {
		if raw, ok := lookup(key); ok {
			present[key] = true
			merged[key] = raw
		}
	}
	v := viper.NewWithOptions(viper.ExperimentalBindStruct())
	// viper lower-cases the keys of the map it is given, in place; present
	// keeps the original names.
	if err := v.MergeConfigMap(merged); err != nil {
		return config.Config{}, fmt.Errorf("merge environment: %w", err)
	}
	var ev envValues
	if err := v.Unmarshal(&ev); err != nil {
		return config.Config{}, fmt.Errorf("decode environment: %w", err)
	}

	byKey := make(map[string]string, len(present))
	rv := reflect.ValueOf(ev)
	for i := range rv.NumField() {
		key := rv.Type().Field(i).Tag.Get("mapstructure")
		if present[key] {
			byKey[key] = rv.Field(i).String()
		}
	}
	return config.FromValues(func(key string) (string, bool) {
		raw, ok := byKey[key]
		return raw, ok
	}, cpus)
}
