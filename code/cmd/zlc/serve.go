package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/tfukaza/zenloop/code/api"
	"github.com/tfukaza/zenloop/code/brokerclient"
	"github.com/tfukaza/zenloop/code/server"
)

// runServe is a supervised worker; stdin owns its lifetime after authentication.
func runServe(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (result error) {
	flags := flag.NewFlagSet("zlc serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	enableModelRuns := flags.Bool("enable-model-runs", false, "Approve the project startup model run grants")
	containerImage, connectorManifest := toolContainerFlags(flags)
	cwd := flags.String("cwd", ".", "Project directory")
	address := flags.String("listen", "127.0.0.1:0", "Loopback worker address")
	broker := brokerclient.Config{}
	flags.StringVar(&broker.Namespace, "broker-namespace", "", "Namespace of a shared Code broker")
	flags.StringVar(&broker.SocketPath, "broker-socket", "", "Absolute path to the broker Unix socket")
	flags.StringVar(&broker.Endpoint, "broker-endpoint", "", "Broker HTTPS origin")
	ca := flags.String("broker-ca", "", "Trusted broker CA PEM file")
	cert := flags.String("broker-cert", "", "Broker client certificate PEM file")
	key := flags.String("broker-key", "", "Broker client private key PEM file")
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
	var brokerConfig *brokerclient.Config
	forBroker := false
	flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "broker-namespace", "broker-socket", "broker-endpoint", "broker-ca", "broker-cert", "broker-key":
			forBroker = true
		}
	})
	if forBroker {
		if err := configureServeBroker(&broker, *ca, *cert, *key); err != nil {
			return err
		}
		brokerConfig = &broker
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

	backend, err := server.New(ctx, server.Config{ToolContainerImage: *containerImage, MCPConnectorManifest: *connectorManifest, EnableModelRuns: *enableModelRuns, WorkingDir: *cwd, Token: startup.Token, Broker: brokerConfig, OpenMCP: openMCP})
	if err != nil {
		return err
	}
	defer func() {
		wait, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		result = errors.Join(result, backend.Close(wait))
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

func configureServeBroker(cfg *brokerclient.Config, ca, cert, key string) error {
	if cfg.Namespace == "" || (cfg.SocketPath == "") == (cfg.Endpoint == "") {
		return fmt.Errorf("broker requires --broker-namespace and exactly one of --broker-socket or --broker-endpoint")
	}
	if cfg.SocketPath != "" {
		if ca != "" || cert != "" || key != "" {
			return fmt.Errorf("broker TLS options require --broker-endpoint")
		}
		return nil
	}
	if ca == "" || cert == "" || key == "" {
		return fmt.Errorf("--broker-endpoint requires --broker-ca, --broker-cert, and --broker-key")
	}
	pem, err := os.ReadFile(ca)
	if err != nil {
		return fmt.Errorf("load broker CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return fmt.Errorf("broker CA file contains no certificates")
	}
	pair, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		return fmt.Errorf("load broker client certificate: %w", err)
	}
	cfg.TLSConfig = &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}
	return nil
}
