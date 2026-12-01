// Package queue bounds concurrent renders with semaphore admission. It ports
// the Python service's RenderQueue: a full queue is rejected at once, and the
// timeout applies only to waiting for a worker once admitted. It admits work
// and does not run it, and it owns no goroutines.
package queue
