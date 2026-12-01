// Package prewarm is the pre-render poller of design §6.9. Each cycle it walks
// the configured targets one at a time, discovers each target's newest scan,
// decides whether the scan is worth rendering, renders it only when the render
// queue is idle, and tells the pipeline what it learned so that on-demand
// requests for the default options key to a rendered scan.
package prewarm
