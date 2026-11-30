// Package level2 finds the newest NEXRAD Level II volume of a site in the
// real-time chunks bucket.
//
// The bucket holds, per site, a ring of slot directories 1–999 with one
// volume each, written in order and wrapping from 999 to 1. Latest searches
// that ring with about 64 sampled LISTs instead of one per slot, guarded by a
// rotation check and a freshness check that fall back to listing every slot.
// This package logs nothing; the caller reports Ref.Fallback.
package level2
