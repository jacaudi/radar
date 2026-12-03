package pipeline

import "github.com/jacaudi/radar/internal/scan"

// refKey is the rung-memory key of ref: the same discKey Serve builds from
// the source name, site code and validated product.
func refKey(ref scan.Ref) discKey {
	return discKey{source: ref.Source, site: ref.Site.Code, product: ref.RequestedProduct}
}

// recordFull remembers ref as its target's newest full-circle snapshot
// (design §4.3). A write never moves the memory backwards: a render of an
// older volume finishing after a newer one is ignored, and so is a shorter
// view of the same growing volume.
func (p *Pipeline) recordFull(ref scan.Ref) {
	k := refKey(ref)
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.fullSnap[k]
	if !ok || ref.ScanTime.After(cur.ScanTime) || (ref.Identity == cur.Identity && len(ref.Locator) > len(cur.Locator)) {
		p.fullSnap[k] = ref
	}
}

// lastFull returns the newest full-circle snapshot recorded for k.
func (p *Pipeline) lastFull(k discKey) (scan.Ref, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ref, ok := p.fullSnap[k]
	return ref, ok
}
