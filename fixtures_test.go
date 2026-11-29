package radar

import (
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"testing"
)

// TestFixtureCopiesMatchPython checks that each fixture copied into testdata/
// is a byte copy of its Python original, until service/ is removed.
func TestFixtureCopiesMatchPython(t *testing.T) {
	tests := []struct {
		name, copyPath, original string
	}{
		{"katx_test_ar2v_gz", "testdata/fixtures/KATX_test.ar2v.gz", "service/tests/fixtures/KATX_test.ar2v.gz"},
		{"smoke_l2_bin", "testdata/fixtures/smoke_l2.bin", "service/src/radar_service/fixtures/smoke_l2.bin"},
		{"smoke_l3_nids", "testdata/fixtures/smoke_l3.nids", "service/src/radar_service/fixtures/smoke_l3.nids"},
		{"metadata_envelope_json", "testdata/fixtures/metadata_envelope.json", "service/tests/fixtures/metadata_envelope.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want, err := os.ReadFile(tt.original)
			if errors.Is(err, fs.ErrNotExist) {
				t.Skip("service/ removed")
			}
			if err != nil {
				t.Fatalf("read original: %v", err)
			}
			got, err := os.ReadFile(tt.copyPath)
			if err != nil {
				t.Fatalf("read copy: %v", err)
			}
			if sha256.Sum256(got) != sha256.Sum256(want) {
				t.Errorf("%s differs from %s", tt.copyPath, tt.original)
			}
		})
	}
}
