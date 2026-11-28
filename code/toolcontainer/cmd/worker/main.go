package main

import (
	"context"
	"fmt"
	"os"

	"github.com/tfukaza/zenloop/code/toolcontainer/worker"
)

func main() {
	if err := worker.Serve(context.Background(), os.Stdin, os.Stdout, worker.Extensions{}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
