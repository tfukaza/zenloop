// Package garden implements the optional Unix-socket or authenticated TLS messaging service.
// Inspired by Kaleado's https://github.com/Kaleado/nqueue and
// https://github.com/Kaleado/nchat; independently implemented in Go.
package garden

import (
	"crypto/tls"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tfukaza/zenloop/sdk/messaging"
)

// Config is snapshotted at Start. Callback captures remain application-owned.
// The service owns one namespace and private Valkey instance. Queue policy runs
// here; remote consumption handlers run in the calling Zenloop process.
type Config struct {
	// SocketPath selects the private same-user Unix transport.
	SocketPath string
	// ListenAddress selects the authenticated TLS transport instead of SocketPath.
	ListenAddress string
	// TLSConfig supplies static Certificates and ClientCAs. Keys must remain immutable.
	TLSConfig *tls.Config
	// AllowedClientIdentities lists exact URI SAN identities admitted over TLS.
	AllowedClientIdentities []string
	Namespace               string
	DataDir                 string
	ValkeyBinary            string
	Messaging               messaging.Config
	MaxClients              int
	// MaxPendingChannelOperations bounds durable unsubscribe/delete wait state.
	MaxPendingChannelOperations int
	// HeartbeatInterval defaults to five seconds and LeaseDuration to sixty.
	// Expiry fences the client and discards its registrations and pending inboxes.
	HeartbeatInterval time.Duration
	LeaseDuration     time.Duration
	// MaxReadMessages and MaxReadBytes bound server batches. Smaller caller budgets
	// still apply. Zero defaults to 64 and max(256 KiB, MaxMessageBytes).
	MaxReadMessages int
	MaxReadBytes    int
}

func (c *Config) resolve() error {
	if err := c.Messaging.Validate(); err != nil {
		return err
	}
	if err := c.resolveTransport(); err != nil {
		return err
	}
	if c.DataDir == "" || c.ValkeyBinary == "" || c.MaxClients <= 0 || c.MaxPendingChannelOperations <= 0 || !filepath.IsAbs(c.DataDir) || !filepath.IsAbs(c.ValkeyBinary) {
		return fmt.Errorf("%w: absolute data directory, Valkey executable and positive MaxClients/MaxPendingChannelOperations required", messaging.ErrInvalidArgument)
	}
	if c.Namespace == "" || len(c.Namespace) > 128 || !utf8.ValidString(c.Namespace) || strings.ContainsAny(c.Namespace, "{}\r\n") {
		return fmt.Errorf("%w: namespace", messaging.ErrInvalidArgument)
	}
	if c.HeartbeatInterval == 0 {
		c.HeartbeatInterval = 5 * time.Second
	}
	if c.LeaseDuration == 0 {
		c.LeaseDuration = 60 * time.Second
	}
	if c.HeartbeatInterval <= 0 || c.LeaseDuration <= c.HeartbeatInterval || c.LeaseDuration > time.Duration(math.MaxInt64/2) {
		return fmt.Errorf("%w: heartbeat must be positive and shorter than lease", messaging.ErrInvalidArgument)
	}
	if c.MaxReadMessages == 0 {
		c.MaxReadMessages = 64
	}
	if c.MaxReadBytes == 0 {
		c.MaxReadBytes = max(256<<10, c.Messaging.Limits.MaxMessageBytes)
	}
	if c.MaxReadMessages < 1 || c.MaxReadBytes < c.Messaging.Limits.MaxMessageBytes || c.MaxReadBytes > 16<<20 || c.MaxReadMessages > 16384 || c.Messaging.Limits.MaxMessageBytes > 16<<20 {
		return fmt.Errorf("%w: bounded read limits (up to 16 MiB and 16384 messages) required", messaging.ErrInvalidArgument)
	}
	if c.Messaging.DefaultChannelUrgency == messaging.Unspecified {
		c.Messaging.DefaultChannelUrgency = messaging.Normal
	}
	if c.Messaging.Limits.MaxChannels > ((64<<20)-(64<<10))/2048 || c.frameBytes() > 64<<20 {
		return fmt.Errorf("%w: channel discovery response exceeds frame limit", messaging.ErrInvalidArgument)
	}
	if c.Messaging.DefaultUrgency == messaging.Unspecified {
		c.Messaging.DefaultUrgency = messaging.Urgent
	}
	return nil
}

func (c Config) frameBytes() int64 {
	return max(int64(2*max(c.MaxReadBytes, c.Messaging.Limits.MaxMessageBytes)+1024*c.MaxReadMessages+64<<10), int64(c.Messaging.Limits.MaxChannels)*2048+64<<10)
}
