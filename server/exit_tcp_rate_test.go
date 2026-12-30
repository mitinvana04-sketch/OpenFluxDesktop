//go:build exitrelaytest

package tunnel

import (
	"bytes"
	"context"
	"fmt"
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

// Compare identical HTTPS downloads through the real sender and a local
// receiver. Include TCP and TLS setup, and verify all response bytes.
// Log elapsed time rather than making CPU timing a pass/fail condition.
func TestVolgaExitRate(t *testing.T) {
	for _, n := range []int{1, 4} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var stats *yandex.VolgaStats
			client, exit := webPair(t, func(pipe *volgaExitPipe, profile *yandex.YandexVolgaTransport) transport.Transport {
				send, stop, counters := profile.LocalCleanRelay(pipe.Send)
				t.Cleanup(stop)
				stats = counters
				return &pacedExitPipe{pipe, send, profile.ExitBatchWait()}
			})
			const total = 128 * 1024
			data := make([]byte, total/n)
			rand.New(rand.NewSource(42)).Read(data)
			web := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data) }))
			defer web.Close()
			old := exitUpstream.Swap(&upstreamDialer{d: localHTTPSDialer(web.Listener.Addr().String())})
			defer exitUpstream.Store(old)
			browser := web.Client()
			browser.Timeout = 90 * time.Second
			browser.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
				return client.DialTCP("192.0.2.1:443")
			}
			done := make(chan error, n)
			start := time.Now()
			for range n {
				go func() {
					resp, err := browser.Get(web.URL)
					if err != nil {
						done <- err
						return
					}
					got, err := io.ReadAll(resp.Body)
					resp.Body.Close()
					if err == nil && (resp.StatusCode != 200 || !bytes.Equal(got, data)) {
						err = fmt.Errorf("response mismatch: %d bytes, HTTP %d", len(got), resp.StatusCode)
					}
					done <- err
				}()
			}
			for range n {
				if err := <-done; err != nil {
					t.Error(err)
				}
			}
			elapsed := time.Since(start)
			t.Logf("streams=%d bytes=%d elapsed=%.3fs KiB/s=%.2f posts=%d retrans=%d", n, total, elapsed.Seconds(), total/1024/elapsed.Seconds(), stats.HTTPReqsSent.Load(), exit.gvisorStack.Stats().TCP.Retransmits.Value())
			if stats.Unconfirmed.Load() != 0 || stats.HTTPReqsFailed.Load() != 0 || exit.web.refused.Load() != 0 {
				t.Fatal("unexpected refusal or failed delivery")
			}
		})
	}
}
