package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/tfukaza/zenloop/sdk/credential"
	"golang.org/x/term"
)

// authReadError preserves reader failure identity without displaying arbitrary text.
type authReadError struct{ cause error }

func (e authReadError) Error() string { return "cannot read API key" }
func (e authReadError) Unwrap() error { return e.cause }

func readAuthKey(ctx context.Context, input io.Reader, output io.Writer, provider string, fromStdin bool) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	file, isFile := input.(*os.File)
	terminal := isFile && term.IsTerminal(int(file.Fd()))
	if !fromStdin {
		if !terminal {
			return "", fmt.Errorf("login needs terminal stdin; use --stdin explicitly for piped input")
		}
		return readTerminalKey(ctx, file, output, provider)
	}
	if terminal {
		return "", fmt.Errorf("use login without --stdin for hidden terminal input")
	}
	var data []byte
	var err error
	if isFile {
		data, err = readAuthFile(ctx, file)
	} else {
		data, err = io.ReadAll(io.LimitReader(input, credential.MaxBytes+1))
	}
	if err != nil {
		return "", authReadError{err}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return credential.Validate(string(data))
}
