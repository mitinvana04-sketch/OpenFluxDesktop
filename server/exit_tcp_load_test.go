//go:build exitrelaytest

package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync/atomic"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/network"
	"github.com/p1neappleXpress/OpenFlux/transport"
	"github.com/p1neappleXpress/OpenFlux/transport/yandex"
)

// An HTTPS page starts while the same return path is busy with other
// downloads. The local relay accepts every request. No WAN is involved.
func TestVolgaExitWebLoad(t *testing.T) {
	t.Run("HTTP1", func(t *testing.T) { webRepeatLoad(t, 1, 30, false) })
	t.Run("HTTP2", func(t *testing.T) { webRepeatLoad(t, 2, 30, false) })
	t.Run("Burst", func(t *testing.T) { webRepeatLoad(t, 2, 68, true) })
}

func webRepeatLoad(t *testing.T, version, count int, burst bool) {
	var stats *yandex.VolgaStats
	wrap := func(pipe *volgaExitPipe, profile *yandex.YandexVolgaTransport) transport.Transport {
		send, stop, counters := profile.LocalCleanRelay(pipe.Send)
		t.Cleanup(stop)
		stats = counters
		return &pacedExitPipe{pipe, send, profile.ExitBatchWait()}
	}
	client, exit := webPair(t, wrap)
	// Start several downloads together, after establishing the connections.

	var down atomic.Int64
	bg := &loadDialer{start: make(chan struct{})}
	page := make([]byte, 8250)
	rand.New(rand.NewSource(42)).Read(page)
	web := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/large" {
			w.Write(page)
		} else {
			io.WriteString(w, "small page")
		}
	}))
	web.EnableHTTP2 = version == 2
	web.StartTLS()
	defer web.Close()
	bg.site = localHTTPSDialer(web.Listener.Addr().String())
	old := exitUpstream.Swap(&upstreamDialer{d: bg})
	t.Cleanup(func() { exitUpstream.Store(old) })
	opened := make(chan error, count)
	for range count {
		go func() {
			c, err := client.DialTCP("192.0.2.2:443")
			opened <- err
			if err != nil {
				return
			}
			defer c.Close()
			buf := make([]byte, 4096)
			for {
				n, e := c.Read(buf)
				down.Add(int64(n))
				if e != nil {
					return
				}
			}
		}()
	}
	for range count {
		if err := <-opened; err != nil {
			t.Fatal(err)
		}
	}
	close(bg.start)
	deadline := time.Now().Add(4 * time.Second)
	for down.Load() < 2400 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if down.Load() < 2400 {
		t.Fatal("no background load")
	}
	if burst {
		// A burst of small, incompressible, DNS-sized IPv4 datagrams. Use
		// local Session only. No real network, DNS names or external traffic.
		rng := rand.New(rand.NewSource(11))
		for j := range 90 {
			packet := make([]byte, 152)
			packet[0], packet[9], packet[3], packet[8] = 0x45, 17, 152, 64
			copy(packet[12:20], []byte{192, 0, 2, 1, 10, 10, 10, 2})
			binary.BigEndian.PutUint16(packet[10:12], network.IPChecksum(packet[:20]))
			packet[21], packet[22], packet[23], packet[25] = 53, 125, byte(j), 132
			rng.Read(packet[28:])
			if err := exit.transport.Send(packet); err != nil {
				t.Fatalf("burst %d: %v", j, err)
			}
		}
	}
	browser := web.Client()
	browser.Timeout = 18 * time.Second
	browser.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		start := time.Now()
		c, e := client.DialTCP("192.0.2.1:443")
		t.Logf("DialTCP %v, %v", time.Since(start), e)
		return c, e
	}
	for i, path := range []string{"/", "/large", "/", "/"} {
		if i == 3 {
			browser.CloseIdleConnections()
		}
		var reused atomic.Bool
		req, err := http.NewRequest("GET", web.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
			GotConn: func(info httptrace.GotConnInfo) { reused.Store(info.Reused) },
		}))
		then := time.Now()
		resp, err := browser.Do(req)
		if err != nil {
			t.Fatalf("request #%d: %v", i+1, err)
		}
		got, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		want := []byte("small page")
		if path == "/large" {
			want = page
		}
		t.Logf("page %d: %v, reused=%t bytes=%d, background=%d, posted=%d retrans=%d, retries=%d", i+1, time.Since(then), reused.Load(), len(got), down.Load(), stats.HTTPReqsSent.Load(), exit.gvisorStack.Stats().TCP.Retransmits.Value(), exit.transport.Stats().SendRetries)
		if err != nil || !bytes.Equal(got, want) || resp.StatusCode != http.StatusOK || resp.ProtoMajor != version || reused.Load() != (i == 1 || i == 2) {
			t.Fatalf("request #%d failed: %v", i+1, err)
		}
	}
	if down.Load() <= 2400 || stats.Unconfirmed.Load() != 0 || exit.web == nil || exit.web.refused.Load() != 0 {
		t.Error("expected continued background traffic without rejected packets")
	}
}

type loadDialer struct {
	start chan struct{}
	site  localHTTPSDialer
}

func (d *loadDialer) DialContext(ctx context.Context, n, addr string) (net.Conn, error) {
	if addr == "192.0.2.1:443" {
		return d.site.DialContext(ctx, n, addr)
	}
	a, b := net.Pipe()
	go func() {
		defer b.Close()
		select {
		case <-d.start:
		case <-time.After(15 * time.Second):
			return
		}
		_ = b.SetWriteDeadline(time.Now().Add(65 * time.Second))
		data := make([]byte, 65536)
		rand.New(rand.NewSource(42)).Read(data)
		_, _ = b.Write(data)
	}()
	return a, nil
}
