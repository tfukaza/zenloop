package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/code/ui"
)

type paths []string

func (p *paths) String() string     { return fmt.Sprint([]string(*p)) }
func (p *paths) Set(v string) error { *p = append(*p, v); return nil }
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	flags := flag.NewFlagSet("zlc-ui", flag.ContinueOnError)
	var projects paths
	flags.Var(&projects, "project", "Open project directory; repeat for multiple projects")
	binary := flags.String("zlc", "", "Worker executable; defaults to sibling zlc, then PATH")
	listen := flags.String("listen", "127.0.0.1:0", "Loopback HTTP listener")
	noOpen := flags.Bool("no-open", false, "Print startup URL without opening browser")
	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("use --project PATH")
	}
	if ui.Assets() == nil {
		return fmt.Errorf("frontend not built; run code/scripts/build-ui.sh")
	}
	if *binary == "" {
		exe, _ := os.Executable()
		candidate := filepath.Join(filepath.Dir(exe), "zlc")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			*binary = candidate
		} else {
			var err error
			*binary, err = exec.LookPath("zlc")
			if err != nil {
				return err
			}
		}
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("listener must use a loopback IP")
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	config, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app, err := ui.New(ctx, ui.Config{Binary: *binary, RegistryPath: filepath.Join(config, "zenloop", "ui", "projects.json"), Host: ln.Addr().String(), Assets: ui.Assets()})
	if err != nil {
		return err
	}
	defer app.Close()
	server := &http.Server{Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	// Initial project admission shares the same validated registry path as browser requests.
	for _, p := range projects {
		if err := app.OpenProject(p); err != nil {
			return err
		}
	}
	url := "http://" + ln.Addr().String() + "/bootstrap?token=" + app.BootstrapToken()
	fmt.Fprintln(os.Stdout, url)
	if !*noOpen {
		var cmd *exec.Cmd
		if runtime.GOOS == "darwin" {
			cmd = exec.Command("open", url)
		} else if runtime.GOOS == "linux" {
			cmd = exec.Command("xdg-open", url)
		}
		if cmd != nil {
			if err := cmd.Run(); err != nil {
				fmt.Fprintln(os.Stderr, "Open the printed URL in your browser:", err)
			}
		}
	}
	err = server.Serve(ln)
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
