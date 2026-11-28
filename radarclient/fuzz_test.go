package radarclient

import (
	"testing"
	"time"
)

// FuzzDecodeMetadata feeds decodeMetadata arbitrary bytes: it reads an
// envelope straight off the network, so it must never panic, and whatever it
// accepts must honour the one invariant callers rely on — ScanTime is UTC.
// go-standards §8.6.
func FuzzDecodeMetadata(f *testing.F) {
	f.Add([]byte(fullEnvelope))
	f.Add([]byte(`{"scan_time":"2026-09-22T17:04:31+02:00","bbox":null}`))
	f.Add([]byte(`{"scan_time":"22 Sep 2026 17:04"}`))
	f.Add([]byte(`{not json`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, raw []byte) {
		md, err := decodeMetadata(raw)
		if err != nil {
			return
		}
		if md.ScanTime.Location() != time.UTC {
			t.Errorf("ScanTime location = %v, want UTC", md.ScanTime.Location())
		}
	})
}
