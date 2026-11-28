//go:build !linux || (!amd64 && !arm64)

package worker

import "fmt"

func restrictSockets() error {
	return fmt.Errorf("offline tool worker requires Linux amd64 or arm64")
}
