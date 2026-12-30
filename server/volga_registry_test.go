package registry

import (
	"testing"

	"github.com/p1neappleXpress/OpenFlux/transport"
)

func TestVolgaExitRegistry(t *testing.T) {
	cfg := Options{Base: transport.DefaultConfig(), IsExit: true}
	for _, url := range []string{"", " ", transport.ContextPlaceholder} {
		if _, err := New("vyandex", url, nil, cfg); err == nil {
			t.Fatalf("accepted missing document %q", url)
		}
	}
	for _, c := range []struct {
		exit, mobile bool
		mtu, batch   int
	}{
		{true, false, 1280, 1536},
		{false, false, transport.DefaultCarrierMTU, 0},
		{false, true, transport.DefaultCarrierMTU, 0},
	} {
		cfg.IsExit, cfg.LowMemory = c.exit, c.mobile
		raw, err := New("vyandex", "https://example.invalid", nil, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := raw.(transport.CarrierMTUer).CarrierMTU(); got != c.mtu {
			t.Errorf("MTU = %d, want %d", got, c.mtu)
		}
		if got := raw.(transport.BatchSizeHinter).PreferredBatchBytes(); got != c.batch {
			t.Errorf("batch = %d, want %d", got, c.batch)
		}
	}
}
