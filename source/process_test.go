package main

import (
	"context"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A program that ends by itself, as an MCP server asked to stop does,
// takes what it started with it.
func TestWaitProcessEndsWhatTheProgramLeft(test *testing.T) {
	var output strings.Builder

	process := programProcess(context.Background(), test.TempDir(), []string{"sh", "-c", "sleep 300 </dev/null >/dev/null 2>&1 & echo $!"})
	process.Stdout = &output

	if err := process.Start(); err != nil {
		test.Fatal(err)
	}

	if err := waitProcess(process); err != nil {
		test.Fatal(err)
	}

	childID, err := strconv.Atoi(strings.TrimSpace(output.String()))

	if err != nil {
		test.Fatalf("no child id in %q", output.String())
	}

	// The child is gone once whoever adopted it has collected it.
	deadline := time.Now().Add(5 * time.Second)

	for syscall.Kill(childID, 0) == nil {
		if time.Now().After(deadline) {
			syscall.Kill(childID, syscall.SIGKILL)
			test.Fatal("the program's child still runs after it ended")
		}

		time.Sleep(20 * time.Millisecond)
	}
}
