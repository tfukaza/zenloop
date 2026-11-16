package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/server"
)

// runServe is a supervised worker; stdin owns its lifetime after authentication.
func runServe(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("zlc serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	cwd := flags.String("cwd", ".", "Project directory")
	address := flags.String("listen", "127.0.0.1:0", "Loopback worker address")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected serve arguments")
	}
	host, _, err := net.SplitHostPort(*address)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return fmt.Errorf("serve requires a loopback IP address")
	}
	reader := bufio.NewReader(stdin)
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("read worker startup: %w", err)
	}
	var startup api.Startup
	if err = json.Unmarshal(line, &startup); err != nil {
		return fmt.Errorf("invalid worker startup")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	backend, err := server.New(ctx, server.Config{WorkingDir: *cwd, Token: startup.Token})
	if err != nil {
		return err
	}
	defer func() {
		wait, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_ = backend.Close(wait)
	}()
	listener, err := net.Listen("tcp", *address)
	if err != nil {
		return err
	}
	go func() { _, _ = io.Copy(io.Discard, reader); cancel() }()
	httpServer := &http.Server{Handler: backend.Handler(), ReadHeaderTimeout: 5 * time.Second}
	done := make(chan error, 1)
	go func() { done <- httpServer.Serve(listener) }()
	if err = json.NewEncoder(stdout).Encode(api.Ready{Version: api.Version, URL: "http://" + listener.Addr().String()}); err != nil {
		_ = httpServer.Close()
		return err
	}
	select {
	case <-ctx.Done():
		_ = httpServer.Close()
		return nil
	case err := <-done:
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}
