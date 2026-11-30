package main

import (
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	cgroupMemoryMax = "/sys/fs/cgroup/memory.max"
	// memLimitPercent is the share of the container limit the Go runtime
	// may use (ledger ruling): the rest is headroom for stacks and
	// non-heap memory.
	memLimitPercent = 85
)

// applyMemLimit sets the Go memory limit to memLimitPercent of the cgroup's
// memory.max, unless GOMEMLIMIT is set (the runtime has applied it already)
// or memory.max holds no number ("max", unreadable, zero). set is
// debug.SetMemoryLimit in production. It reports whether it set a limit.
func applyMemLimit(lookup func(string) (string, bool), path string, set func(int64) int64) bool {
	if raw, ok := lookup("GOMEMLIMIT"); ok && raw != "" {
		return false
	}
	text, err := os.ReadFile(path) //nolint:gosec // G304: path is the constant cgroup file, or a test's temp file
	if err != nil {
		return false
	}
	limit, err := strconv.ParseInt(strings.TrimSpace(string(text)), 10, 64)
	if err != nil || limit <= 0 {
		return false
	}
	set(limit * memLimitPercent / 100)
	return true
}

// setMemLimit applies the cgroup-derived limit to the running process.
func setMemLimit(lookup func(string) (string, bool)) bool {
	return applyMemLimit(lookup, cgroupMemoryMax, debug.SetMemoryLimit)
}
