//go:build exitrelaytest

package tunnel

import (
	"math/rand"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
	"github.com/p1neappleXpress/OpenFlux/transport/yandex"
)

type pacedExitPipe struct {
	*volgaExitPipe
	send  func([]byte) error
	delay func(<-chan struct{}) bool
}

func (p *pacedExitPipe) ExitBatchWait() func(<-chan struct{}) bool { return p.delay }
func (p *pacedExitPipe) Send(b []byte) error                       { return p.send(b) }

func TestVolgaExitRelayLoss(t *testing.T) {
	var stats *yandex.VolgaStats
	wrap := func(pipe *volgaExitPipe, profile *yandex.YandexVolgaTransport) transport.Transport {
		send, stop, counters := profile.LocalLossRelay(pipe.Send)
		t.Cleanup(stop)
		stats = counters
		return &pacedExitPipe{pipe, send, profile.ExitBatchWait()}
	}
	data := make([]byte, 60395)
	rand.New(rand.NewSource(42)).Read(data)
	retrans := runVolgaExitHTTPS(t, wrap, nil, data, 140*time.Second)
	t.Logf("%d bytes matched, 413=%d splits=%d 429=%d recovered=%d errors=%d unconfirmed=%d retrans=%d",
		len(data), stats.HTTP413.Load(), stats.Split413.Load(), stats.HTTP429.Load(),
		stats.Recovered429.Load(), stats.HTTPDoErrors.Load(), stats.Unconfirmed.Load(), retrans)
	if stats.HTTP429.Load() != 1 || stats.Recovered429.Load() != 1 ||
		stats.Split413.Load() == 0 || stats.HTTPDoErrors.Load() != 1 ||
		stats.Unconfirmed.Load() == 0 || retrans == 0 {
		t.Fatal("expected a split, a rate limit recovery and TCP retransmission after a lost POST")
	}
}
