package main

import (
	"fmt"
	"os"
	"runtime"
)

func main() { os.Exit(run()) }

// run loads and validates the configuration and returns the process exit
// code. A bad environment refuses to start, naming the variable.
func run() int {
	if _, err := loadConfig(os.LookupEnv, runtime.GOMAXPROCS(0)); err != nil {
		fmt.Fprintln(os.Stderr, "radar:", err)
		return 1
	}
	return 0
}
