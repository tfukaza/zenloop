// Command broker starts the Unix-socket or authenticated TLS messaging service.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tfukaza/zenloop/code/broker"
	"github.com/tfukaza/zenloop/sdk/messaging"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	socket := flag.String("socket", "", "absolute service socket path")
	listen := flag.String("listen", "", "TLS listen address instead of -socket")
	cert := flag.String("tls-cert", "", "server PEM certificate file")
	key := flag.String("tls-key", "", "server PEM private key file")
	ca := flag.String("tls-client-ca", "", "trusted client CA PEM file")
	identities := flag.String("tls-client-identities", "", "comma-separated allowed client URI SAN identities")
	data := flag.String("data", "", "absolute persistent directory")
	binary := flag.String("valkey", "", "absolute Valkey executable path")
	namespace := flag.String("namespace", "demo", "shared namespace")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var tlsConfig *tls.Config
	var allowed []string
	if *listen != "" || *cert != "" || *key != "" || *ca != "" || *identities != "" {
		pair, err := tls.LoadX509KeyPair(*cert, *key)
		if err != nil {
			return fmt.Errorf("load Broker TLS certificate: %w", err)
		}
		pem, err := os.ReadFile(*ca)
		if err != nil {
			return fmt.Errorf("load Broker client CA: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return errors.New("Broker client CA contains no certificates")
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{pair}, ClientCAs: roots}
		allowed = strings.Split(*identities, ",")
	}
	server, err := broker.Start(ctx, broker.Config{SocketPath: *socket, ListenAddress: *listen, TLSConfig: tlsConfig, AllowedClientIdentities: allowed, DataDir: *data, ValkeyBinary: *binary, Namespace: *namespace, MaxClients: 64, MaxPendingChannelOperations: 64, Messaging: messaging.Config{Limits: messaging.Limits{MaxAgents: 512, MaxChannels: 64, MaxPendingMessages: 4096, MaxPendingBytes: 32 << 20, MaxInboxMessages: 256, MaxInboxBytes: 4 << 20, MaxMessageBytes: 64 << 10}}})
	if err != nil {
		return err
	}
	fmt.Println("zlc-broker ready:", server.Addr())
	select {
	case <-ctx.Done():
	case <-server.Done():
	}
	cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return server.Close(cleanup)
}
