package pipeline

import (
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
	"github.com/jacaudi/radar/internal/sites"
)

func TestResponseCarriesSpans360(t *testing.T) {
	pt := newParts(t)
	pt.l2.set(func(f *fakeFetcher) { f.rays = fullRays() })
	miss := mustServe(t, pt.p, req())
	hit := mustServe(t, pt.p, req())
	if !miss.Spans360 || !hit.Spans360 || !hit.CacheHit {
		t.Fatalf("miss.Spans360=%v hit.Spans360=%v hit.CacheHit=%v", miss.Spans360, hit.Spans360, hit.CacheHit)
	}
	pt2 := newParts(t) // default rays: 1, not a full sweep
	if r := mustServe(t, pt2.p, req()); r.Spans360 {
		t.Fatal("a one-ray sweep reported Spans360")
	}
}

func TestRenderRecordsFullSnapshotOnly(t *testing.T) {
	pt := newParts(t)
	mustServe(t, pt.p, req()) // one ray: partial
	if _, ok := pt.p.lastFull(discKey{"l2", "ATX", testProduct}); ok {
		t.Fatal("a partial render was recorded")
	}
	pt.l2.set(func(f *fakeFetcher) { f.rays, f.locator = fullRays(), []string{"k", "k2"} })
	mustServe(t, pt.p, req())
	got, ok := pt.p.lastFull(discKey{"l2", "ATX", testProduct})
	if !ok || got.Identity != "vol-1" || len(got.Locator) != 2 {
		t.Fatalf("lastFull = %+v, %v", got, ok)
	}
}

func TestFullSnapshotNeverMovesBackwards(t *testing.T) {
	pt := newParts(t)
	site, _ := sites.Lookup("ATX") // as at pipeline_test.go:924
	k := discKey{"l2", site.Code, testProduct}
	newer := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v2", ScanTime: when.Add(5 * time.Minute), Locator: []string{"a", "b"}}
	older := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v1", ScanTime: when, Locator: []string{"a", "b", "c"}}
	shorter := newer
	shorter.Locator = []string{"a"}
	longer := newer
	longer.Locator = []string{"a", "b", "c"}
	pt.p.recordFull(newer)
	pt.p.recordFull(older)   // older volume: ignored
	pt.p.recordFull(shorter) // same volume, shorter locator: ignored
	if got, _ := pt.p.lastFull(k); got.Identity != "v2" || len(got.Locator) != 2 {
		t.Fatalf("moved backwards: %+v", got)
	}
	pt.p.recordFull(longer)
	if got, _ := pt.p.lastFull(k); len(got.Locator) != 3 {
		t.Fatalf("did not advance: %+v", got)
	}
}

func TestFullSnapshotConcurrentWrites(t *testing.T) {
	// A fresh pipeline, so the memory starts empty and every write races.
	// Run with -race (task test does); the survivor is always `longer`.
	pt := newParts(t)
	site, _ := sites.Lookup("ATX")
	k := discKey{"l2", site.Code, testProduct}
	older := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v1", ScanTime: when, Locator: []string{"a", "b", "c"}}
	newer := scan.Ref{Source: "l2", Site: site, RequestedProduct: testProduct, Identity: "v2", ScanTime: when.Add(5 * time.Minute), Locator: []string{"a", "b"}}
	longer := newer
	longer.Locator = []string{"a", "b", "c"}
	var wg sync.WaitGroup
	for i := range 60 {
		wg.Go(func() { pt.p.recordFull([]scan.Ref{older, newer, longer}[i%3]) })
	}
	wg.Wait()
	if got, _ := pt.p.lastFull(k); got.Identity != "v2" || len(got.Locator) != 3 {
		t.Fatalf("after concurrent writes: %+v", got)
	}
}
