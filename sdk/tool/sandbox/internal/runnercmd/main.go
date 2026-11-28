// Command zenloop-sandbox supervises one invocation inside a backend-provided isolation boundary.
package main

import (
	"context"
	"os"

	"github.com/tfukaza/zenloop/sdk/tool/sandbox/internal/runner"
)

func main() {
	if runner.Run(context.Background(), os.Stdin, os.Stdout, len(os.Args) == 2 && os.Args[1] == "--loopback-bridge") != nil {
		os.Exit(1)
	}
}
