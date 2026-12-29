//go:build exitrelaytest

package tunnel

import (
	"context"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
	"github.com/p1neappleXpress/OpenFlux/transport/yandex"
)

// An HTTPS page starts while the same return path is busy with other
// downloads. The local relay accepts every request. No WAN is involved.
func TestVolgaExitWebLoad(t *testing.T) {
	var stats *yandex.VolgaStats
	wrap := func(pipe *volgaExitPipe, profile *yandex.YandexVolgaTransport) transport.Transport {
		send, stop, counters := profile.LocalCleanRelay(pipe.Send)
		t.Cleanup(stop)
		stats = counters
		return &pacedExitPipe{pipe, send, profile.ExitBatchDelay()}
	}
	client, exit := webPair(t, wrap)
	// Start several downloads together, after establishing the connections.
	const count = 30
	var down atomic.Int64
	bg := &loadDialer{start: make(chan struct{})}
	web := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "small page") }))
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
	start := time.Now()
	browser := web.Client()
	browser.Timeout = 14 * time.Second
	browser.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		c, e := client.DialTCP("192.0.2.1:443")
		t.Logf("DialTCP %v, %v", time.Since(start), e)
		return c, e
	}
	resp, err := browser.Get(web.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != "small page" || resp.StatusCode != http.StatusOK {
		t.Fatal(err, string(got))
	}
	t.Logf("page took %v, background=%d, posted=%d retrans=%d, retries=%d", time.Since(start), down.Load(), stats.HTTPReqsSent.Load(), exit.gvisorStack.Stats().TCP.Retransmits.Value(), exit.transport.Stats().SendRetries)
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
		_ = b.SetWriteDeadline(time.Now().Add(20 * time.Second))
		data := make([]byte, 65536)
		rand.New(rand.NewSource(42)).Read(data)
		_, _ = b.Write(data)
	}()
	return a, nil
}
