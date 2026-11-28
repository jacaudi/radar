package radarclient_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The two option interfaces exist so that passing a PNG-only option to
// GeoJSON, or min_dbz to PNG, is a COMPILE error rather than a 400 from the
// service (service.py:200-218). Nothing else in the suite can assert that,
// because a test that asserts a compile failure cannot itself compile.
//
// So: each directory under radarclient/testdata named here is a package that
// must NOT build, and this test drives go vet at it and reads the message.
//
// One directory per route, never several in one package. Every conversion
// reports "cannot convert", so a package holding two of them would keep
// failing to build after one had started compiling.
func TestMixingOptionFamiliesIsACompileError(t *testing.T) {
	cases := []struct {
		dir  string
		want string
	}{
		// Passing an option straight to the method of the other family.
		{"badopts", "missing method applyGeoJSON"},
		{"badoptspng", "missing method applyPNG"},
		// Converting it into the other family first. This is what distinct
		// field names on the three option types prevent.
		{"badconv", "PNGOnlyOption) to type radarclient.GeoJSONOnlyOption"},
		{"badconvgeopng", "GeoJSONOnlyOption) to type radarclient.PNGOnlyOption"},
		// Converting it into SharedOption, which both methods accept.
		{"badconvpngshared", "PNGOnlyOption) to type radarclient.SharedOption"},
		{"badconvgeoshared", "GeoJSONOnlyOption) to type radarclient.SharedOption"},
	}
	for _, tc := range cases {
		t.Run(tc.dir, func(t *testing.T) {
			dir := filepath.Join("testdata", tc.dir)
			// Read the fixture in-process. go vet runs as a subprocess, so
			// without this the test cache never learns the fixture is an
			// input, and an edit to it alone yields a stale cached PASS.
			if _, err := os.ReadFile(filepath.Join(dir, tc.dir+".go")); err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			out, err := exec.CommandContext(t.Context(), "go", "vet", "./"+dir).CombinedOutput()
			if err == nil {
				t.Fatalf("go vet ./%s succeeded; the option types are not sealed.\n%s", dir, out)
			}
			if !bytes.Contains(out, []byte(tc.want)) {
				t.Errorf("go vet ./%s failed for the wrong reason: %v\ngot:\n%s\nwant a message containing %q",
					dir, err, out, tc.want)
			}
		})
	}
}
