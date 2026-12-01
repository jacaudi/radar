package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeCgroup(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "memory.max")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMemLimitFromCgroup(t *testing.T) {
	noEnv := func(string) (string, bool) { return "", false }
	tests := []struct {
		name    string
		content string
		env     map[string]string
		want    int64
		applied bool
	}{
		{"one_gib", "1073741824\n", nil, 912680550, true},
		{"max_is_unlimited", "max\n", nil, 0, false},
		{"garbage", "lots", nil, 0, false},
		{"zero", "0", nil, 0, false},
		{"gomemlimit_wins", "1073741824", map[string]string{"GOMEMLIMIT": "512MiB"}, 0, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lookup := noEnv
			if tc.env != nil {
				lookup = lookupFrom(tc.env)
			}
			var got int64
			applied := applyMemLimit(lookup, writeCgroup(t, tc.content), func(n int64) int64 {
				got = n
				return 0
			})
			if applied != tc.applied || got != tc.want {
				t.Errorf("applied = %v, limit = %d; want %v, %d", applied, got, tc.applied, tc.want)
			}
		})
	}
	t.Run("missing_file", func(t *testing.T) {
		called := false
		applied := applyMemLimit(noEnv, filepath.Join(t.TempDir(), "absent"), func(int64) int64 {
			called = true
			return 0
		})
		if applied || called {
			t.Error("a missing memory.max must leave the limit alone")
		}
	})
}
