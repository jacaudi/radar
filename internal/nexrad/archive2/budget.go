package archive2

import (
	"errors"
	"sync/atomic"
)

// Per-decode memory budgets. A real volume inflates to tens of MB and decodes
// to under 15 M gates; the caps leave an order of magnitude of headroom while
// keeping a hostile input (a few KB of bzip2 expands ~6000x, and one message
// may point several moments at the same gate bytes) well under the 16 GiB
// container: 256 MiB of inflated bytes, plus 128 Mi gates (512 MiB of
// float32).
const (
	maxInflatedBytes = 256 << 20
	maxGates         = 512 << 20 / 4
)

// One sentinel per budget, so a failure names the cap it hit.
var (
	errInflatedBudget = errors.New("inflated-bytes budget exceeded")
	errGateBudget     = errors.New("gate budget exceeded")
)

// limits are the caps a decode is held to.
type limits struct {
	inflated int64 // bytes: gunzip output plus every inflated LDM record
	gates    int64 // decoded moment gates kept across all radials
}

func defaultLimits() limits {
	return limits{inflated: maxInflatedBytes, gates: maxGates}
}

// budget is one decode's running totals. The counters are atomic so that
// records unpacked in parallel can share it.
type budget struct {
	limits

	inflated, gates atomic.Int64
}

func newBudget(l limits) *budget { return &budget{limits: l} }

// reserveInflated charges up to want bytes before they are read and returns
// how many it charged: want, or what is left of the budget, or 0 when none
// is. The counter never passes the limit, however many readers reserve at
// once. The caller returns what it did not use with refundInflated.
func (b *budget) reserveInflated(want int64) int64 {
	for {
		cur := b.inflated.Load()
		got := min(want, max(b.limits.inflated-cur, 0))
		if got == 0 || b.inflated.CompareAndSwap(cur, cur+got) {
			return got
		}
	}
}

// refundInflated gives back reserved bytes that were not read.
func (b *budget) refundInflated(n int64) { b.inflated.Add(-n) }

// chargeGates records n decoded gates, before they are allocated.
func (b *budget) chargeGates(n int) error {
	if b.gates.Add(int64(n)) > b.limits.gates {
		return errGateBudget
	}
	return nil
}
