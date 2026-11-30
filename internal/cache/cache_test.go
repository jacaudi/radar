package cache

import (
	"bytes"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jacaudi/radar/internal/scan"
)

var when = time.Date(2026, 9, 18, 14, 32, 7, 0, time.UTC)

func meta(site string) scan.Metadata {
	return scan.Metadata{
		Site: site, ICAO: "K" + site, Source: "l2",
		Product: "base_reflectivity", RequestedProduct: "base_reflectivity",
		Format: "png", ScanTime: scan.Timestamp(when), ElevationDeg: 0.48,
		VCP: 35, DataAgeSeconds: 1, Complete: true, ServiceVersion: "test",
	}
}

func entry(payload []byte, site string) Entry {
	return Entry{Payload: payload, Metadata: meta(site), MediaType: "image/png"}
}

func mustNew(t *testing.T, maxBytes int64, maxEntries int) *Cache {
	t.Helper()
	c, err := New(maxBytes, maxEntries)
	if err != nil {
		t.Fatalf("New(%d, %d): %v", maxBytes, maxEntries, err)
	}
	return c
}

func TestMissReturnsNotFound(t *testing.T) {
	if _, ok := mustNew(t, 1000, 10).Get("nope"); ok {
		t.Fatal("Get on an empty cache reported a hit")
	}
}

func TestRoundTrip(t *testing.T) {
	c := mustNew(t, 1000, 10)
	in := entry([]byte("12345"), "TLX")
	in.Spans360 = true
	c.Set("k", in)
	got, ok := c.Get("k")
	if !ok {
		t.Fatal("miss after Set")
	}
	sameMeta := got.Metadata.Site == "TLX" && got.MediaType == "image/png"
	if !bytes.Equal(got.Payload, []byte("12345")) || !sameMeta || !got.Spans360 {
		t.Fatalf("entry changed in the round trip: %+v", got)
	}
}

func TestEvictsOnTheByteBudgetNotTheEntryCount(t *testing.T) {
	c := mustNew(t, 100, 1000)
	c.Set("a", entry(bytes.Repeat([]byte("x"), 60), "ATX"))
	c.Set("b", entry(bytes.Repeat([]byte("y"), 60), "BOX"))
	if _, ok := c.Get("a"); ok {
		t.Error("oldest entry should be evicted by bytes")
	}
	if _, ok := c.Get("b"); !ok {
		t.Error("newest entry missing")
	}
	if c.Bytes() > 100 {
		t.Errorf("Bytes = %d, over the budget", c.Bytes())
	}
}

func TestEvictsOnTheEntryCapToo(t *testing.T) {
	c := mustNew(t, 10_000, 2)
	c.Set("a", entry([]byte("1"), "A"))
	c.Set("b", entry([]byte("2"), "B"))
	c.Set("c", entry([]byte("3"), "C"))
	if c.Len() != 2 {
		t.Errorf("Len = %d, want 2", c.Len())
	}
	if _, ok := c.Get("a"); ok {
		t.Error("a should have been evicted")
	}
}

func TestLRUOrderAReadProtectsAnEntry(t *testing.T) {
	c := mustNew(t, 10_000, 2)
	c.Set("a", entry([]byte("1"), "A"))
	c.Set("b", entry([]byte("2"), "B"))
	if _, ok := c.Get("a"); !ok { // promotes a
		t.Fatal("a missing")
	}
	c.Set("c", entry([]byte("3"), "C"))
	if _, ok := c.Get("a"); !ok {
		t.Error("a was evicted despite the read")
	}
	if _, ok := c.Get("b"); ok {
		t.Error("b should have been evicted")
	}
}

func TestAPayloadLargerThanTheWholeBudgetIsNotCached(t *testing.T) {
	c := mustNew(t, 10, 10)
	c.Set("big", entry(bytes.Repeat([]byte("x"), 100), "A"))
	if _, ok := c.Get("big"); ok {
		t.Error("oversized payload was cached")
	}
	if c.Bytes() != 0 {
		t.Errorf("Bytes = %d, want 0", c.Bytes())
	}
	if c.Evictions() != 0 {
		t.Errorf("Evictions = %d: a refused entry is not an eviction", c.Evictions())
	}
}

func TestOverwritingAKeyAccountsBytesCorrectly(t *testing.T) {
	c := mustNew(t, 1000, 10)
	c.Set("k", entry(bytes.Repeat([]byte("x"), 100), "A"))
	c.Set("k", entry(bytes.Repeat([]byte("y"), 10), "A"))
	if c.Bytes() != 10 || c.Len() != 1 {
		t.Errorf("Bytes = %d, Len = %d; want 10, 1", c.Bytes(), c.Len())
	}
}

func TestOversizedOverwriteLeavesExistingEntryUntouched(t *testing.T) {
	c := mustNew(t, 100, 10)
	c.Set("k", entry(bytes.Repeat([]byte("x"), 10), "A"))
	c.Set("k", entry(bytes.Repeat([]byte("y"), 1000), "A")) // refused: a no-op
	got, ok := c.Get("k")
	if !ok || !bytes.Equal(got.Payload, bytes.Repeat([]byte("x"), 10)) {
		t.Fatalf("existing entry disturbed: ok=%v payload=%q", ok, got.Payload)
	}
	if c.Bytes() != 10 || c.Len() != 1 {
		t.Errorf("Bytes = %d, Len = %d; want 10, 1", c.Bytes(), c.Len())
	}
}

func TestAccountingInvariantHoldsAcrossAMixedSequence(t *testing.T) {
	c := mustNew(t, 100, 3)
	c.Set("a", entry(bytes.Repeat([]byte("x"), 30), "A"))
	c.Set("b", entry(bytes.Repeat([]byte("y"), 30), "B"))
	c.Set("c", entry(bytes.Repeat([]byte("z"), 30), "C"))
	check := func(step string, wantBytes int64, wantLen int) {
		t.Helper()
		if c.Bytes() != wantBytes || c.Len() != wantLen {
			t.Fatalf("%s: Bytes = %d, Len = %d; want %d, %d", step, c.Bytes(), c.Len(), wantBytes, wantLen)
		}
	}
	check("three inserts", 90, 3)

	c.Get("a")                                            // promotes a
	c.Set("d", entry(bytes.Repeat([]byte("w"), 30), "D")) // evicts LRU b, not a
	check("eviction", 90, 3)
	if _, ok := c.Get("b"); ok {
		t.Error("b should have been evicted")
	}
	if _, ok := c.Get("a"); !ok {
		t.Error("a should have survived")
	}

	c.Set("d", entry(bytes.Repeat([]byte("v"), 5), "D")) // shrinks by 25
	check("shrinking overwrite", 65, 3)

	c.Set("d", entry(bytes.Repeat([]byte("u"), 1000), "D")) // refused
	check("refused overwrite", 65, 3)
	got, ok := c.Get("d")
	if !ok || !bytes.Equal(got.Payload, bytes.Repeat([]byte("v"), 5)) {
		t.Errorf("d changed by a refused overwrite: ok=%v %q", ok, got.Payload)
	}

	c.Clear()
	check("clear", 0, 0)
}

func TestClearEmptiesEverything(t *testing.T) {
	c := mustNew(t, 1000, 10)
	c.Set("k", entry([]byte("x"), "A"))
	c.Clear()
	if c.Len() != 0 || c.Bytes() != 0 {
		t.Errorf("Len = %d, Bytes = %d after Clear", c.Len(), c.Bytes())
	}
	if _, ok := c.Get("k"); ok {
		t.Error("hit after Clear")
	}
}

// TestConcurrentWritersLeaveConsistentAccounting mirrors the Python test: a
// tiny budget over a shared keyspace, so the multi-step paths (eviction,
// resizing overwrite, refusal) all run concurrently. Run with -race.
func TestConcurrentWritersLeaveConsistentAccounting(t *testing.T) {
	c := mustNew(t, 500, 20)
	payloads := [][]byte{
		bytes.Repeat([]byte("x"), 10),
		bytes.Repeat([]byte("y"), 25),
		bytes.Repeat([]byte("z"), 40),
		bytes.Repeat([]byte("q"), 600), // over the whole budget: refused
	}
	var wg sync.WaitGroup
	for n := range 8 {
		wg.Go(func() {
			for i := range 300 {
				c.Set(fmt.Sprintf("k%d", (n*300+i)%40), entry(payloads[i%4], "A"))
				c.Get(fmt.Sprintf("k%d", i%40))
				_ = c.Bytes()
				_ = c.Len()
				_ = c.Evictions()
			}
		})
	}
	wg.Wait()

	// Recount from the outside: every stored entry is reachable by key.
	var stored int64
	var n int
	for i := range 40 {
		if e, ok := c.Get(fmt.Sprintf("k%d", i)); ok {
			stored += int64(len(e.Payload))
			n++
		}
	}
	if c.Bytes() != stored {
		t.Errorf("Bytes = %d, sum of stored payloads = %d", c.Bytes(), stored)
	}
	if c.Len() != n {
		t.Errorf("Len = %d, reachable entries = %d", c.Len(), n)
	}
	if c.Bytes() > 500 || c.Len() > 20 {
		t.Errorf("over budget: Bytes = %d, Len = %d", c.Bytes(), c.Len())
	}
}

func TestInvalidBoundsAreRejected(t *testing.T) {
	if _, err := New(0, 10); err == nil {
		t.Error("maxBytes 0 accepted")
	}
	if _, err := New(1000, 0); err == nil {
		t.Error("maxEntries 0 accepted")
	}
	if _, err := New(-1, -1); err == nil {
		t.Error("negative bounds accepted")
	}
}

func TestEvictionsCounted(t *testing.T) {
	c := mustNew(t, 100, 2)
	c.Set("a", entry(bytes.Repeat([]byte("x"), 10), "A"))
	c.Set("b", entry(bytes.Repeat([]byte("x"), 10), "B"))
	c.Set("c", entry(bytes.Repeat([]byte("x"), 10), "C")) // entry cap: evicts a
	if got := c.Evictions(); got != 1 {
		t.Fatalf("after entry-cap eviction: Evictions = %d, want 1", got)
	}
	c.Set("d", entry(bytes.Repeat([]byte("x"), 95), "D")) // byte budget: evicts b and c
	if got := c.Evictions(); got != 3 {
		t.Fatalf("after byte-budget eviction: Evictions = %d, want 3", got)
	}
	c.Set("d", entry([]byte("y"), "D")) // replacement: not an eviction
	c.Clear()                           // not an eviction
	if got := c.Evictions(); got != 3 {
		t.Fatalf("replacement or Clear counted: Evictions = %d, want 3", got)
	}
}
