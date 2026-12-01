package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jacaudi/radar/internal/config"
)

// mentions reports whether text contains want.
func mentions(text, want string) bool {
	return strings.Contains(text, want)
}

func lookupFrom(m map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		v, ok := m[key]
		return v, ok
	}
}

func TestLoadConfigViaViper(t *testing.T) {
	cfg, err := loadConfig(lookupFrom(map[string]string{"PORT": "9000", "RENDER_SHOW_ROADS": "no"}), 4)
	if err != nil {
		t.Fatalf("loadConfig = %v", err)
	}
	if cfg.Port != 9000 || cfg.Style.ShowRoads {
		t.Errorf("Port = %d, ShowRoads = %v; want 9000, false", cfg.Port, cfg.Style.ShowRoads)
	}
	if cfg.RenderWorkers != 4 || !cfg.Style.ShowLakes {
		t.Errorf("defaults lost: workers = %d, lakes = %v", cfg.RenderWorkers, cfg.Style.ShowLakes)
	}
}

func TestLoadConfigKeepsValuesVerbatim(t *testing.T) {
	// Viper must not trim, case-fold or reinterpret a value on its way through.
	cfg, err := loadConfig(lookupFrom(map[string]string{"S3_BUCKET_L2": " Mixed.Case_Bucket ", "AWS_REGION": "eu-west-1"}), 2)
	if err != nil {
		t.Fatalf("loadConfig = %v", err)
	}
	if cfg.S3BucketL2 != " Mixed.Case_Bucket " || cfg.AWSRegion != "eu-west-1" {
		t.Errorf("bucket = %q, region = %q", cfg.S3BucketL2, cfg.AWSRegion)
	}
}

func TestLoadConfigRefusesBlankAndHex(t *testing.T) {
	for name, value := range map[string]string{"blank": "", "spaces": "   ", "hex": "0x10"} {
		t.Run(name, func(t *testing.T) {
			if _, err := loadConfig(lookupFrom(map[string]string{"PORT": value}), 4); err == nil || !mentions(err.Error(), "PORT") {
				t.Fatalf("error = %v, want one naming PORT", err)
			}
		})
	}
}

func TestEnvValuesCoverEveryKnownKey(t *testing.T) {
	fields := map[string]bool{}
	for field := range reflect.TypeFor[envValues]().Fields() {
		fields[field.Tag.Get("mapstructure")] = true
	}
	for _, key := range config.KnownKeys() {
		if !fields[key] {
			t.Errorf("envValues has no field for %s", key)
		}
		delete(fields, key)
	}
	for extra := range fields {
		t.Errorf("envValues has %s, which is not a known key", extra)
	}
}

func TestBadEnvExitsNonZero(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "radar")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	for name, value := range map[string]string{"blank": "", "hex": "0x10"} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), bin)
			cmd.Env = append(os.Environ(), "PORT="+value)
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
				t.Fatalf("err = %v, want a non-zero exit", err)
			}
			if !strings.Contains(string(out), "PORT") {
				t.Errorf("stderr = %q, want it to name PORT", out)
			}
		})
	}
	// A good environment no longer exits: it serves (TestShutdownSequence).

	t.Run("unknown_command_exits_2", func(t *testing.T) {
		err := exec.CommandContext(t.Context(), bin, "bogus").Run()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != exitUsage {
			t.Errorf("err = %v, want exit %d", err, exitUsage)
		}
	})
}
