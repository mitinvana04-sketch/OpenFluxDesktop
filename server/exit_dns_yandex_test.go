package tunnel

import (
	"context"
	"errors"
	"net"
	"slices"
	"testing"
	"time"
)

func TestExitDNSYandex(t *testing.T) {
	oldDNS, oldResolver := exitDNS.Load(), net.DefaultResolver
	defer func() { net.DefaultResolver = oldResolver; exitDNS.Store(oldDNS) }()
	EnableYandexDNS()
	if !net.DefaultResolver.PreferGo || net.DefaultResolver.Dial == nil {
		t.Fatal("missing process resolver")
	}
	for _, addr := range []string{"10.1.2.3:53", "192.168.3.2:53", "8.8.4.4:53", "77.88.8.8:53"} {
		if dst, tcp := exitDestination(addr); dst != "77.88.8.8:53" || !tcp {
			t.Fatalf("%s mapped to %q TCP=%v", addr, dst, tcp)
		}
	}
	for _, addr := range []string{"192.168.3.2:443", "8.8.4.4:853", "[::1]:53", "example.invalid:53", "77.88.8.8:5353"} {
		if dst, tcp := exitDestination(addr); dst != addr || tcp {
			t.Fatalf("changed %s", addr)
		}
	}
	var calls []string
	c, err := dialYandexDNS(context.Background(), func(ctx context.Context, network, endpoint string) (net.Conn, error) {
		if _, ok := ctx.Deadline(); !ok || network != "tcp4" {
			t.Fatal("missing deadline or wrong protocol")
		}
		calls = append(calls, endpoint)
		if endpoint == "77.88.8.8:53" {
			return nil, errors.New("test dial failure")
		}
		a, b := net.Pipe()
		b.Close()
		return a, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if !slices.Equal(calls, []string{"77.88.8.8:53", "77.88.8.1:53"}) {
		t.Fatal(calls)
	}
	t.Setenv("OPENFLUX_STRICT_PROXY", "1")
	old := exitUpstream.Swap(nil)
	defer exitUpstream.Store(old)
	if c, err := dialMappedTCP(yandexPrimary, time.Second); err == nil {
		c.Close()
		t.Fatal("strict proxy policy lost")
	}
}
