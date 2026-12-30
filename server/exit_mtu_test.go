package tunnel

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
	"github.com/p1neappleXpress/OpenFlux/transport/yandex"
)

// Run the actual Session and L4 stacks with the exit's hints, leaving the
// client at the usual MTU. Only the carrier is replaced by a local pipe.
type volgaExitPipe struct {
	*pairedTransport
	transport.CarrierMTUer
	transport.BatchSizeHinter
}

// An IP stack drops packets addressed to 127/8 arriving over a tunnel.
// Give the test site a documentation address inside the tunnel and keep the
// real HTTPS listener bound to loopback.
type localHTTPSDialer string

func (d localHTTPSDialer) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	return (&net.Dialer{}).DialContext(ctx, network, string(d))
}

func TestVolgaExitHTTPS(t *testing.T) {
	data := make([]byte, 128*1024)
	rand.New(rand.NewSource(42)).Read(data)
	runVolgaExitHTTPS(t, nil, data, data, 10*time.Second)
}

func runVolgaExitHTTPS(t *testing.T, wrap func(*volgaExitPipe, *yandex.YandexVolgaTransport) transport.Transport, upload, download []byte, timeout time.Duration) uint64 {
	t.Helper()
	client, exit := webPair(t, wrap)
	web := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		input, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(input, upload) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write(download)
	}))
	defer web.Close()
	old := exitUpstream.Swap(&upstreamDialer{d: localHTTPSDialer(web.Listener.Addr().String())})
	defer exitUpstream.Store(old)
	browser := web.Client()
	browser.Timeout = timeout
	browser.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		return client.DialTCP("192.0.2.1:443")
	}
	resp, err := browser.Post(web.URL, "application/octet-stream", bytes.NewReader(upload))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || !bytes.Equal(got, download) {
		t.Fatalf("status %d, received %d bytes: %v", resp.StatusCode, len(got), err)
	}
	return exit.gvisorStack.Stats().TCP.Retransmits.Value()
}

func webPair(t *testing.T, wrap func(*volgaExitPipe, *yandex.YandexVolgaTransport) transport.Transport) (*TCPTunnel, *TCPTunnel) {
	t.Helper()
	for _, k := range []string{"OPENFLUX_TUNNEL_MTU", "OPENFLUX_BATCH_BYTES", "OPENFLUX_STRICT_PROXY", "OPENFLUX_EXIT_SOCKS5"} {
		t.Setenv(k, "")
	}
	a, b := newTransportPair()
	profile := yandex.NewVolgaExit("https://example.invalid", transport.DefaultConfig())
	start := func(raw transport.Transport, exit bool) *transport.Session {
		t.Helper()
		caps := transport.CapabilityIPv4 | transport.CapabilityTCP | transport.CapabilityUDP
		if !exit || exitTCPWeb.Load() {
			caps |= transport.CapabilityICMPErrors
		}
		s, err := transport.NewSession(transport.PeerParameters{
			Capabilities:  caps,
			MaxPacketSize: 1500,
		}, exit)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddTransport("vyandex", raw, "integration-test-secret-only", t.Name(), 100); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Stop() })
		return s
	}
	clientSession := start(a, false)
	pipe := &volgaExitPipe{b, profile, profile}
	var reverse transport.Transport = pipe
	if wrap != nil {
		reverse = wrap(pipe, profile)
	}
	exitSession := start(reverse, true)
	errs := make(chan error, 2)
	go func() { errs <- clientSession.Start() }()
	go func() { errs <- exitSession.Start() }()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}

	exit := NewTCPTunnelMode(exitSession, true, ExitModeL4)
	t.Cleanup(exit.Close)
	client := NewTCPTunnelMode(clientSession, false, ExitModeL4)
	t.Cleanup(client.Close)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, ready := clientSession.PeerParameters()
		if ready && exit.tunnelEP.MTU() == 1280 {
			break
		}
		time.Sleep(time.Millisecond * 10)
	}
	if _, ready := clientSession.PeerParameters(); !ready || client.tunnelEP.MTU() != 1500 || exit.tunnelEP.MTU() != 1280 {
		t.Fatalf("unexpected client/exit MTU %d/%d", client.tunnelEP.MTU(), exit.tunnelEP.MTU())
	}

	return client, exit
}
