package tunnel

import (
	"context"
	"net"
	"time"
)

// Yandex DNS Basic, plain DNS over TCP. Only enabled explicitly by the operator.
const (
	yandexPrimary = "77.88.8.8:53"
	yandexBackup  = "77.88.8.1:53"
)

// The core's own lookups must be independent of the client tunnel and any
// SOCKS hostname it needs to resolve. Both bootstrap endpoints are literals.
func EnableYandexDNS() {
	exitDNS.Store(&exitDNSMap{all: true, to: yandexPrimary, viaTCP: true})
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialYandexDNS(ctx, (&net.Dialer{}).DialContext)
	}}
}

func dialYandexDNS(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error)) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	first, release := context.WithTimeout(ctx, 1500*time.Millisecond)
	conn, err := dial(first, "tcp4", yandexPrimary)
	release()
	if err == nil || ctx.Err() != nil {
		return conn, err
	}
	return dial(ctx, "tcp4", yandexBackup)
}

// Client DNS follows the exit's normal SOCKS and strict-proxy policy, even
// when falling back to the secondary resolver. Other dials are unchanged.
func dialMappedTCP(target string, budget time.Duration) (net.Conn, error) {
	if cfg := exitDNS.Load(); cfg != nil && cfg.all && target == yandexPrimary {
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		return dialYandexDNS(ctx, func(c context.Context, _ string, addr string) (net.Conn, error) {
			return dialExitTCPContext(c, addr)
		})
	}
	return dialExitTCPTimeout(target, budget)
}
