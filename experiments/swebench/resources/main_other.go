//go:build !linux

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "SWE-bench process resource measurement requires Linux")
	os.Exit(1)
}
