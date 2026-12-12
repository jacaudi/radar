package config

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// errHas reports whether err is non-nil and its text contains want.
func errHas(err error, want string) bool {
	return err != nil && strings.Contains(err.Error(), want)
}

// env builds a lookup over alternating key, value arguments.
func env(kv ...string) func(string) (string, bool) {
	m := make(map[string]string, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func load(t *testing.T, cpus int, kv ...string) (Config, error) {
	t.Helper()
	return FromValues(env(kv...), cpus)
}

func mustLoad(t *testing.T, cpus int, kv ...string) Config {
	t.Helper()
	cfg, err := load(t, cpus, kv...)
	if err != nil {
		t.Fatalf("FromValues(%v) = %v", kv, err)
	}
	return cfg
}

// with returns the defaults for a 4-CPU host, adjusted by mod.
func with(mod func(c *Config)) Config {
	c := defaults()
	c.RenderWorkers, c.RenderQueueDepth = 4, 8
	mod(&c)
	return c
}

func TestFromValuesMatchesPythonConfig(t *testing.T) {
	accepts := []struct {
		name string
		env  []string
		want Config
	}{
		// test_config.py::test_defaults, test_ready_defaults and
		// test_renderer_support.py::test_style_defaults_match_dras: every
		// default, the style ones included, in one comparison.
		{name: "defaults", want: with(func(*Config) {})},
		// test_env_overrides.
		{name: "env_overrides", env: []string{
			"PORT", "9000", "LOG_LEVEL", "debug", "CACHE_MAX_BYTES", "1024", "GEOJSON_DECIMATE", "4",
			"GEOJSON_DBZ_LEVELS", "10:60:10", "RENDER_WORKERS", "2",
		}, want: with(func(c *Config) {
			c.Port, c.LogLevelName, c.LogLevel, c.CacheMaxBytes, c.GeoJSONDecimate = 9000, "DEBUG", slog.LevelDebug, 1024, 4
			c.GeoJSONDBZLevels, c.RenderWorkers, c.RenderQueueDepth = [3]int{10, 60, 10}, 2, 4
		})},
		// test_explicit_queue_depth_wins.
		{name: "explicit_queue_depth_wins", env: []string{"RENDER_WORKERS", "2", "RENDER_QUEUE_DEPTH", "7"},
			want: with(func(c *Config) { c.RenderWorkers, c.RenderQueueDepth = 2, 7 })},
		{name: "range_limit_km_from_env", env: []string{"RANGE_LIMIT_KM", "150"},
			want: with(func(c *Config) { c.RangeLimitKM = 150 })},
		{name: "geojson_min_dbz_from_env", env: []string{"GEOJSON_MIN_DBZ", "-5"},
			want: with(func(c *Config) { c.GeoJSONMinDBZ = -5 })},
		{name: "ready_require_sources_subset", env: []string{"READY_REQUIRE_SOURCES", "l2"},
			want: with(func(c *Config) { c.ReadyRequireSources = []string{"l2"} })},
		{name: "ready_require_sources_tolerates_spacing", env: []string{"READY_REQUIRE_SOURCES", " l3 , l2 "},
			want: with(func(*Config) {})},
		{name: "ready_fail_on_queue_full_can_be_disabled", env: []string{"READY_FAIL_ON_QUEUE_FULL", "false"},
			want: with(func(c *Config) { c.ReadyFailOnQueueFull = false })},
		{name: "ready_queue_saturated_seconds_allows_zero", env: []string{"READY_QUEUE_SATURATED_SECONDS", "0"},
			want: with(func(c *Config) { c.ReadyQueueSaturated = 0 })},
		// test_style_reads_the_environment.
		{name: "style_reads_the_environment",
			env: []string{"RENDER_SHOW_ROADS", "false", "RENDER_CLUTTER_MIN_DBZ", "22.5", "RENDER_DPI", "150"},
			want: with(func(c *Config) {
				c.Style.ShowRoads, c.Style.ClutterMinDBZ, c.Style.DPI = false, 22.5, 150
			})},
		// The colormap name is the unprefixed one.
		{name: "style_cmap_nwsref_accepted", env: []string{"RENDER_CMAP", "NWSRef"}, want: with(func(*Config) {})},
	}
	for _, tc := range accepts {
		t.Run(tc.name, func(t *testing.T) {
			got := mustLoad(t, 4, tc.env...)
			if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", tc.want) {
				t.Errorf("FromValues(%v)\n got %+v\nwant %+v", tc.env, got, tc.want)
			}
		})
	}

	refuses := []struct {
		name    string
		env     []string
		wantErr string
	}{
		// test_invalid_config_refuses_to_start.
		{name: "port_zero", env: []string{"PORT", "0"}, wantErr: "PORT"},
		{name: "port_too_large", env: []string{"PORT", "70000"}, wantErr: "PORT"},
		{name: "port_not_a_number", env: []string{"PORT", "not-a-number"}, wantErr: "PORT"},
		{name: "log_level_unknown", env: []string{"LOG_LEVEL", "LOUD"}, wantErr: "LOG_LEVEL"},
		{name: "cache_max_bytes_negative", env: []string{"CACHE_MAX_BYTES", "-1"}, wantErr: "CACHE_MAX_BYTES"},
		{name: "cache_max_entries_zero", env: []string{"CACHE_MAX_ENTRIES", "0"}, wantErr: "CACHE_MAX_ENTRIES"},
		{name: "max_payload_bytes_zero", env: []string{"MAX_PAYLOAD_BYTES", "0"}, wantErr: "MAX_PAYLOAD_BYTES"},
		{name: "geojson_decimate_zero", env: []string{"GEOJSON_DECIMATE", "0"}, wantErr: "GEOJSON_DECIMATE"},
		{name: "levels_two_parts", env: []string{"GEOJSON_DBZ_LEVELS", "5:80"}, wantErr: "GEOJSON_DBZ_LEVELS"},
		{name: "levels_stop_before_start", env: []string{"GEOJSON_DBZ_LEVELS", "80:5:5"}, wantErr: "GEOJSON_DBZ_LEVELS"},
		{name: "levels_zero_step", env: []string{"GEOJSON_DBZ_LEVELS", "5:80:0"}, wantErr: "GEOJSON_DBZ_LEVELS"},
		{name: "render_workers_zero", env: []string{"RENDER_WORKERS", "0"}, wantErr: "RENDER_WORKERS"},
		{name: "render_queue_depth_zero", env: []string{"RENDER_QUEUE_DEPTH", "0"}, wantErr: "RENDER_QUEUE_DEPTH"},
		{name: "render_queue_timeout_zero", env: []string{"RENDER_QUEUE_TIMEOUT", "0"}, wantErr: "RENDER_QUEUE_TIMEOUT"},
		{name: "discovery_ttl_negative", env: []string{"DISCOVERY_TTL_SECONDS", "-1"}, wantErr: "DISCOVERY_TTL_SECONDS"},
		{name: "blank_bucket_l2", env: []string{"S3_BUCKET_L2", ""}, wantErr: "S3_BUCKET_L2"},
		{name: "blank_bucket_l3_spaces", env: []string{"S3_BUCKET_L3", "   "}, wantErr: "S3_BUCKET_L3"},
		{name: "blank_bucket_mrms", env: []string{"S3_BUCKET_MRMS", ""}, wantErr: "S3_BUCKET_MRMS"},
		{name: "blank_region", env: []string{"AWS_REGION", ""}, wantErr: "AWS_REGION"},
		{name: "blank_log_level", env: []string{"LOG_LEVEL", ""}, wantErr: "LOG_LEVEL"},
		{name: "blank_port", env: []string{"PORT", ""}, wantErr: "PORT"},
		{name: "blank_render_queue_timeout", env: []string{"RENDER_QUEUE_TIMEOUT", ""}, wantErr: "RENDER_QUEUE_TIMEOUT"},
		{name: "blank_levels", env: []string{"GEOJSON_DBZ_LEVELS", "  "}, wantErr: "GEOJSON_DBZ_LEVELS"},
		{name: "queue_timeout_nan", env: []string{"RENDER_QUEUE_TIMEOUT", "nan"}, wantErr: "RENDER_QUEUE_TIMEOUT"},
		{name: "queue_timeout_inf", env: []string{"RENDER_QUEUE_TIMEOUT", "inf"}, wantErr: "RENDER_QUEUE_TIMEOUT"},
		// The range, dBZ and source messages.
		{name: "range_limit_blank", env: []string{"RANGE_LIMIT_KM", ""}, wantErr: "RANGE_LIMIT_KM is set but empty"},
		{name: "range_limit_below_minimum", env: []string{"RANGE_LIMIT_KM", "5"}, wantErr: "RANGE_LIMIT_KM must be >= 10"},
		{name: "range_limit_past_longest_sweep", env: []string{"RANGE_LIMIT_KM", "600"}, wantErr: "RANGE_LIMIT_KM must be <= 460"},
		{name: "geojson_min_dbz_blank", env: []string{"GEOJSON_MIN_DBZ", ""}, wantErr: "GEOJSON_MIN_DBZ is set but empty"},
		{name: "geojson_min_dbz_below_floor", env: []string{"GEOJSON_MIN_DBZ", "-99"}, wantErr: "GEOJSON_MIN_DBZ must be >= -32"},
		{name: "geojson_min_dbz_above_ceiling", env: []string{"GEOJSON_MIN_DBZ", "120"}, wantErr: "GEOJSON_MIN_DBZ must be <= 95"},
		{name: "ready_sources_unknown", env: []string{"READY_REQUIRE_SOURCES", "l2,l4"}, wantErr: "unknown source"},
		{name: "ready_sources_empty_selection", env: []string{"READY_REQUIRE_SOURCES", ","}, wantErr: "must name at least one source"},
		{name: "ready_sources_blank", env: []string{"READY_REQUIRE_SOURCES", ""}, wantErr: "READY_REQUIRE_SOURCES is set but empty"},
		{name: "ready_cache_seconds_zero", env: []string{"READY_CACHE_SECONDS", "0"}, wantErr: "READY_CACHE_SECONDS must be >= 1"},
		// test_renderer_support.py style errors.
		{name: "style_blank_dpi", env: []string{"RENDER_DPI", ""}, wantErr: "RENDER_DPI"},
		{name: "style_zero_dpi", env: []string{"RENDER_DPI", "0"}, wantErr: "RENDER_DPI"},
		{name: "style_unrecognized_boolean", env: []string{"RENDER_SHOW_ROADS", "flase"}, wantErr: "RENDER_SHOW_ROADS"},
		// The colormap name is the unprefixed one.
		{name: "style_cmap_prefixed_rejected", env: []string{"RENDER_CMAP", "pyart_NWSRef"}, wantErr: "RENDER_CMAP"},
	}
	for _, tc := range refuses {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := load(t, 4, tc.env...); !errHas(err, tc.wantErr) {
				t.Fatalf("FromValues(%v) = %v, want error containing %q", tc.env, err, tc.wantErr)
			}
		})
	}
}

func TestDBZLevelValuesAreExclusiveOfStop(t *testing.T) {
	got := mustLoad(t, 4).DBZLevelValues()
	want := []int{20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75}
	if !slices.Equal(got, want) {
		t.Errorf("levels = %v, want %v", got, want)
	}
}

func TestNewVariables(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		key  string
	}{
		{name: "admin_port_equals_default_port", env: []string{"ADMIN_PORT", "8080"}, key: "ADMIN_PORT"},
		{name: "admin_port_equals_custom_port", env: []string{"PORT", "9090"}, key: "ADMIN_PORT"},
		{name: "admin_port_zero", env: []string{"ADMIN_PORT", "0"}, key: "ADMIN_PORT"},
		{name: "admin_port_too_large", env: []string{"ADMIN_PORT", "65536"}, key: "ADMIN_PORT"},
		{name: "prewarm_interval_below_one", env: []string{"PREWARM_INTERVAL_SECONDS", "0.5"}, key: "PREWARM_INTERVAL_SECONDS"},
		{name: "shutdown_drain_negative", env: []string{"SHUTDOWN_DRAIN_SECONDS", "-1"}, key: "SHUTDOWN_DRAIN_SECONDS"},
		{name: "shutdown_timeout_negative", env: []string{"SHUTDOWN_TIMEOUT_SECONDS", "-0.5"}, key: "SHUTDOWN_TIMEOUT_SECONDS"},
		{name: "prewarm_min_rerender_negative", env: []string{"PREWARM_MIN_RERENDER_SECONDS", "-3"}, key: "PREWARM_MIN_RERENDER_SECONDS"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := load(t, 4, tc.env...); !errHas(err, tc.key) {
				t.Fatalf("error = %v, want one naming %s", err, tc.key)
			}
		})
	}

	t.Run("durations_are_built_from_seconds", func(t *testing.T) {
		cfg := mustLoad(t, 4, "ADMIN_PORT", "9091", "PREWARM_INTERVAL_SECONDS", "1.5",
			"PREWARM_MIN_RERENDER_SECONDS", "0", "SHUTDOWN_DRAIN_SECONDS", "2", "SHUTDOWN_TIMEOUT_SECONDS", "7.25")
		if cfg.AdminPort != 9091 || cfg.PrewarmInterval != 1500*time.Millisecond || cfg.PrewarmMinRerender != 0 {
			t.Errorf("admin/interval/rerender = %d %v %v", cfg.AdminPort, cfg.PrewarmInterval, cfg.PrewarmMinRerender)
		}
		if cfg.ShutdownDrain != 2*time.Second || cfg.ShutdownTimeout != 7250*time.Millisecond {
			t.Errorf("drain/timeout = %v %v", cfg.ShutdownDrain, cfg.ShutdownTimeout)
		}
	})
}

func TestBlankGuard(t *testing.T) {
	for _, key := range KnownKeys() {
		t.Run(strings.ToLower(key), func(t *testing.T) {
			if _, err := load(t, 4, key, "   "); !errHas(err, key) || !errHas(err, "set but empty") {
				t.Fatalf("error = %v, want the blank-guard message naming %s", err, key)
			}
		})
	}
}

func TestKnownKeysAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, key := range KnownKeys() {
		if seen[key] {
			t.Errorf("duplicate key %s", key)
		}
		seen[key] = true
	}
	for _, want := range []string{"PORT", "RENDER_DPI", "ADMIN_PORT", "PREWARM_TARGETS", "SHUTDOWN_TIMEOUT_SECONDS"} {
		if !seen[want] {
			t.Errorf("KnownKeys lacks %s", want)
		}
	}
}

func TestPrewarmTargets(t *testing.T) {
	t.Run("deduplicates_by_site_source_format", func(t *testing.T) {
		cfg := mustLoad(t, 4, "PREWARM_TARGETS", "KATX:l2:png,ATX:l2:png,KATX:l2:geojson,TLX:l3:geojson")
		if len(cfg.PrewarmTargets) != 3 {
			t.Fatalf("targets = %+v", cfg.PrewarmTargets)
		}
		first := cfg.PrewarmTargets[0]
		if first.Site.ICAO != "KATX" || first.Source != "l2" || first.Format != "png" {
			t.Errorf("first = %+v", first)
		}
		last := cfg.PrewarmTargets[2]
		if last.Site.ICAO != "KTLX" || last.Source != "l3" || last.Format != "geojson" {
			t.Errorf("last = %+v", last)
		}
	})
	t.Run("tolerates_spacing_and_case", func(t *testing.T) {
		cfg := mustLoad(t, 4, "PREWARM_TARGETS", " katx : L2 : PNG , ")
		if len(cfg.PrewarmTargets) != 1 || cfg.PrewarmTargets[0].Site.ICAO != "KATX" || cfg.PrewarmTargets[0].Format != "png" {
			t.Errorf("targets = %+v", cfg.PrewarmTargets)
		}
	})
	for name, value := range map[string]string{
		"unknown_site":   "ZZZ:l2:png",
		"unknown_source": "KATX:l4:png",
		"unknown_format": "KATX:l2:gif",
		"two_parts":      "KATX:l2",
		"only_commas":    ",",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := load(t, 4, "PREWARM_TARGETS", value); !errHas(err, "PREWARM_TARGETS") {
				t.Fatalf("error = %v, want one naming PREWARM_TARGETS", err)
			}
		})
	}
}

func TestComputedDefaults(t *testing.T) {
	tests := []struct {
		name              string
		cpus              int
		env               []string
		wantWorkers, want int
	}{
		{name: "two_cpus", cpus: 2, wantWorkers: 2, want: 4},
		{name: "explicit_workers", cpus: 2, env: []string{"RENDER_WORKERS", "3"}, wantWorkers: 3, want: 6},
		{name: "sixteen_cpus_cap_at_four", cpus: 16, wantWorkers: 4, want: 8},
		{name: "zero_cpus_floor_at_one", cpus: 0, wantWorkers: 1, want: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := mustLoad(t, tc.cpus, tc.env...)
			if cfg.RenderWorkers != tc.wantWorkers || cfg.RenderQueueDepth != tc.want {
				t.Errorf("workers/depth = %d/%d, want %d/%d", cfg.RenderWorkers, cfg.RenderQueueDepth, tc.wantWorkers, tc.want)
			}
			if cfg.S3BucketL2Archive != "unidata-nexrad-level2" {
				t.Errorf("S3BucketL2Archive = %q, want %q", cfg.S3BucketL2Archive, "unidata-nexrad-level2")
			}
			if cfg.S3BucketMRMS != "noaa-mrms-pds" {
				t.Errorf("S3BucketMRMS = %q, want %q", cfg.S3BucketMRMS, "noaa-mrms-pds")
			}
		})
	}
}

func TestQueueTimeoutBounds(t *testing.T) {
	if _, err := load(t, 4, "RENDER_QUEUE_TIMEOUT", "41"); !errHas(err, "RENDER_QUEUE_TIMEOUT") {
		t.Errorf("41 = %v, want an error naming RENDER_QUEUE_TIMEOUT", err)
	}
	cfg := mustLoad(t, 4, "RENDER_QUEUE_TIMEOUT", "40")
	if cfg.RenderQueueTimeout != 40*time.Second {
		t.Errorf("40 = %v", cfg.RenderQueueTimeout)
	}
	cfg = mustLoad(t, 4, "RENDER_QUEUE_TIMEOUT", "0.1")
	if cfg.RenderQueueTimeout != 100*time.Millisecond {
		t.Errorf("0.1 = %v", cfg.RenderQueueTimeout)
	}
}

func TestParseLogLevel(t *testing.T) {
	tests := []struct {
		name string
		want slog.Level
	}{
		{"DEBUG", slog.LevelDebug}, {"INFO", slog.LevelInfo}, {"WARNING", slog.LevelWarn},
		{"ERROR", slog.LevelError}, {"CRITICAL", slog.LevelError + 4}, {"warning", slog.LevelWarn},
	}
	for _, tc := range tests {
		t.Run(strings.ToLower(tc.name), func(t *testing.T) {
			got, err := ParseLogLevel(tc.name)
			if err != nil || got != tc.want {
				t.Errorf("ParseLogLevel(%q) = %v, %v; want %v", tc.name, got, err, tc.want)
			}
		})
	}
	for _, bad := range []string{"TRACE", "", " info", "WARN"} {
		if _, err := ParseLogLevel(bad); err == nil {
			t.Errorf("ParseLogLevel(%q) succeeded", bad)
		}
	}
}

func TestWholeSecondsVariablesRejectFractions(t *testing.T) {
	for _, key := range []string{"DISCOVERY_TTL_SECONDS", "READY_CACHE_SECONDS"} {
		if _, err := load(t, 4, key, "1.5"); !errHas(err, key) {
			t.Errorf("%s=1.5 = %v, want an error naming it", key, err)
		}
	}
	if _, err := load(t, 4, "SHUTDOWN_TIMEOUT_SECONDS", "1e30"); err == nil {
		t.Error("an unrepresentable duration was accepted")
	}
}
