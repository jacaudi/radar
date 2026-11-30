package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jacaudi/radar"
	"github.com/jacaudi/radar/internal/scan"
)

const (
	fileMode = 0o644
	dirMode  = 0o755

	refsFile = "refs.json"
	l2File   = "l2.bin"
	l3File   = "l3.nids"

	pinnedSiteL2 = "KTLX"
	pinnedSiteL3 = "TLX"
)

// refEntry is one pinned scan's reference in refs.json: the fields of a
// scan.Ref that decoding needs, in a shape perf_python.py reads too.
type refEntry struct {
	Source           string    `json:"source"`
	Site             string    `json:"site"`
	Product          string    `json:"product"`
	RequestedProduct string    `json:"requested_product"`
	Identity         string    `json:"identity"`
	ScanTime         time.Time `json:"scan_time"`
	UploadedAt       time.Time `json:"uploaded_at"`
	Complete         bool      `json:"complete"`
	Locator          []string  `json:"locator"`
}

// refsDoc is refs.json.
type refsDoc struct {
	L2 refEntry `json:"l2"`
	L3 refEntry `json:"l3"`
}

func entryOf(r scan.Ref) refEntry {
	return refEntry{
		Source: r.Source, Site: r.Site.ICAO, Product: r.Product, RequestedProduct: r.RequestedProduct,
		Identity: r.Identity, ScanTime: r.ScanTime.UTC(), UploadedAt: r.UploadedAt.UTC(),
		Complete: r.Complete, Locator: r.Locator,
	}
}

func (e refEntry) ref() (scan.Ref, error) {
	site, ok := radar.Lookup(e.Site)
	if !ok {
		return scan.Ref{}, fmt.Errorf("refs.json names unknown site %q", e.Site)
	}
	return scan.Ref{
		Source: e.Source, Site: site, Product: e.Product, RequestedProduct: e.RequestedProduct,
		Identity: e.Identity, ScanTime: e.ScanTime, UploadedAt: e.UploadedAt,
		Complete: e.Complete, Locator: e.Locator,
	}, nil
}

// pinnedScan is a reference with the bytes it was downloaded as.
type pinnedScan struct {
	Ref scan.Ref
	Raw []byte
}

// loadPinned reads refs.json and the two recorded objects from dir.
func loadPinned(dir string) (l2, l3 pinnedScan, err error) {
	raw, err := os.ReadFile(filepath.Join(dir, refsFile)) //nolint:gosec // dir is the operator's --dir flag, a developer tool
	if err != nil {
		return l2, l3, fmt.Errorf("read pinned refs (run `radar-perf fetch` first): %w", err)
	}
	var doc refsDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return l2, l3, fmt.Errorf("parse %s: %w", refsFile, err)
	}
	for _, p := range []*struct {
		dst  *pinnedScan
		e    refEntry
		file string
	}{{&l2, doc.L2, l2File}, {&l3, doc.L3, l3File}} {
		if p.dst.Ref, err = p.e.ref(); err != nil {
			return l2, l3, err
		}
		if p.dst.Raw, err = os.ReadFile(filepath.Join(dir, p.file)); err != nil { //nolint:gosec // dir is the operator's --dir flag, a developer tool
			return l2, l3, fmt.Errorf("read pinned object: %w", err)
		}
	}
	return l2, l3, nil
}
