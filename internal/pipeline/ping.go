package pipeline

import (
	"context"
	"crypto/tls"
	"net"
	"strconv"
	"strings"
	"time"

	"cips/internal/domain"
)

// FastPing performs a low-overhead TCP/TLS handshake to verify remote node reachability.
func FastPing(ctx context.Context, cfg domain.ProxyConfig, timeoutMs int) (int64, error) {
	if timeoutMs <= 0 {
		timeoutMs = 3000
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond

	addr := net.JoinHostPort(cfg.Server, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: timeout}

	start := time.Now()

	// For standard TLS, execute TLS handshake with proper SNI fallback (SNI -> Host -> Server)
	// so Cloudflare/CDN WS+TLS configs with Host set and empty SNI do not fail on IP SNI.
	// For Reality, use TCP dial in Stage 1 because Reality servers forward non-Reality Go TLS
	// ClientHellos to the camouflage dest, which can cause false-negative handshake failures.
	if strings.EqualFold(cfg.Security, "tls") {
		sni := cfg.SNI
		if sni == "" {
			sni = cfg.Host
		}
		if sni == "" {
			sni = cfg.Server
		}
		tlsDialer := &tls.Dialer{
			NetDialer: dialer,
			Config: &tls.Config{
				ServerName:         sni,
				InsecureSkipVerify: true,
			},
		}

		conn, err := tlsDialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return 0, err
		}
		_ = conn.Close()
	} else {
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return 0, err
		}
		_ = conn.Close()
	}

	latency := time.Since(start).Milliseconds()
	if latency < 1 {
		latency = 1
	}
	return latency, nil
}
