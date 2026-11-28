// Package httpretry provides an http.RoundTripper that retries transient
// failures with exponential backoff and jitter, on a per-status attempt
// budget.
//
// It is a port of dras/internal/httpretry, restructured: DRAS carried a
// single global attempt cap, which cannot express "503 queue_full gets 2
// attempts and 500 internal gets 4". attemptsFor is the table; the loop's
// terminal condition reads it. See the design's §6.1 and §6.2.
//
// All requests this module makes are GETs; retrying GETs is always safe.
package httpretry
