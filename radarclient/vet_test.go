package radarclient_test

import (
	"bytes"
	"os/exec"
	"testing"
)

// The two option interfaces exist so that passing a PNG-only option to
// GeoJSON is a COMPILE error rather than a 400 from the service
// (service.py:200-218). Nothing else in the suite can assert that, because a
// test that asserts a compile failure cannot itself compile.
//
// So: radarclient/testdata/badopts is a package that must NOT build, and this
// test drives go vet at it and reads the message.
func TestPNGOptionOnGeoJSONIsACompileError(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "vet", "./testdata/badopts").CombinedOutput()
	if err == nil {
		t.Fatalf("go vet ./testdata/badopts succeeded; the option interfaces are not sealed.\n%s", out)
	}
	if !bytes.Contains(out, []byte("missing method applyGeoJSON")) {
		t.Errorf("go vet failed for the wrong reason.\ngot:\n%s\nwant a message containing %q",
			out, "missing method applyGeoJSON")
	}
}
