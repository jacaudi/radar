// Package readiness owns the service's /ready document. A Monitor runs a set
// of checks off the request path, latches their results, and answers every
// probe from that snapshot without doing any I/O. Static and startup checks
// run once at boot (a failed static check is retried so a fixed dependency
// recovers without a restart), network checks are refreshed every
// READY_CACHE_SECONDS and go stale after three intervals, and the render queue
// is evaluated inline with hysteresis in both directions. It ports the Python
// service's readiness package, document shape included.
package readiness
