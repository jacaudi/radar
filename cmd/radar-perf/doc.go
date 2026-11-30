// Radar-perf measures and gates the radar service's performance: it pins one
// Level II and one Level III scan, times the four cache-miss stages of every
// source and format pair, watches the payload cache turn over against live
// storage, and decides a benchstat comparison.
package main
