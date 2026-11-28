//go:build !darwin && !linux

package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/tfukaza/zenloop/sdk/credential"
)

func readAuthFile(ctx context.Context, file *os.File) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(file, credential.MaxBytes+1))
}
func readTerminalKey(context.Context, *os.File, io.Writer, string) (string, error) {
	return "", fmt.Errorf("interactive keychain login requires macOS or Linux")
}
