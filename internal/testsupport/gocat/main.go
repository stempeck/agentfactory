// Command gocat writes one file to stdout and, like every Go program, dies of SIGPIPE when its
// reader closes early, as a Go test runner does. The system cat need not die: uutils cat, the
// default on Ubuntu 26.04, exits 0 when its reader closes early.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: gocat <file>")
		os.Exit(64)
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "gocat:", err)
		os.Exit(66)
	}
	if _, err := os.Stdout.Write(data); err != nil {
		fmt.Fprintln(os.Stderr, "gocat:", err)
		os.Exit(1)
	}
}
