package yandex

import (
	"encoding/binary"
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
)

// Stand in for a record with 33 bytes of overhead. Exercise the real batch
// queue, relay workers and HTTP serialization with an in-memory RoundTripper.
type exitRelaySink struct {
	transport.Transport
	relay *relayClient
}

func (s *exitRelaySink) Start() error { s.relay.Start(); return nil }
func (s *exitRelaySink) Stop() error  { s.relay.Stop(); return nil }
func (s *exitRelaySink) Send(frame []byte) error {
	return s.relay.Send(append(make([]byte, 33), frame...))
}

func TestVolgaExitBurst(t *testing.T) {
	t.Setenv("OPENFLUX_BATCH_BYTES", "")
	t.Setenv("OPENFLUX_BATCH_COUNT", "")
	t.Setenv("OPENFLUX_BATCH_LINGER_MS", "")
	carrier := NewVolgaExit("https://example.invalid", transport.DefaultConfig())
	if carrier.config.WorkerCount != 1 || carrier.config.BatchMaxBytes != volgaExitPostBytes || carrier.config.QueueSize != 8 {
		t.Fatal("unexpected exit limits")
	}
	var shared atomic.Pointer[volgaAuth]
	shared.Store(&volgaAuth{Token: "test", RequestPath: "p"})
	relay := newRelayClient(&shared, carrier.config, carrier.stats)
	defer relay.Stop()

	// A synthetic ceiling only. It is not a measured service limit.
	const limit = 4096
	posts := make(chan []byte, 16)
	relay.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		posts <- body
		code := http.StatusNoContent
		if len(body) > limit {
			code = http.StatusRequestEntityTooLarge
		}
		return &http.Response{StatusCode: code, Body: http.NoBody, Header: make(http.Header)}, nil
	})}

	rng := rand.New(rand.NewSource(12))
	var packets [][]byte
	want := map[string]bool{}
	for _, size := range []int{1450, 258, 1450, 1450, 1450, 857} {
		data := make([]byte, size)
		rng.Read(data)
		packets = append(packets, data)
		want[string(transport.EncodeBatchFrame([][]byte{data}))] = true
	}
	full := append(make([]byte, 33), transport.EncodeBatchFrame(packets)...)
	if err := relay.deliver([][]byte{full}); err == nil || !strings.Contains(err.Error(), "status 413 (body=") {
		t.Fatalf("expected size diagnostic, got %v", err)
	}
	if carrier.stats.HTTP413.Load() != 1 || carrier.stats.LastBadStatus.Load() != 413 || carrier.stats.HTTPDoErrors.Load() != 0 {
		t.Fatal("wrong HTTP failure counters")
	}
	if relay.exitBatchLimit() != 1536 {
		t.Fatal("did not return to the smaller grouping budget after a 413")
	}
	oldSize := len(<-posts)
	if len(posts) != 0 {
		t.Fatal("retried a 413")
	}

	b := transport.NewBatchedTransport(&exitRelaySink{relay: relay}, carrier.PreferredBatchBytes())
	b.SetLinger(30)
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	defer b.Stop()
	for _, p := range packets {
		if err := b.Send(p); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.After(6 * time.Second)
	sizes := []int{}
	for len(want) > 0 {
		select {
		case body := <-posts:
			if len(body) > limit {
				t.Fatalf("oversized body: %d bytes", len(body))
			}
			sizes = append(sizes, len(body))
			var post struct {
				Message struct{ Bundle []json.RawMessage }
			}
			if err := json.Unmarshal(body, &post); err != nil || len(post.Message.Bundle) != 3 {
				t.Fatalf("invalid relay POST: %v", err)
			}
			var blob []byte
			if err := json.Unmarshal(post.Message.Bundle[2], &blob); err != nil {
				t.Fatal(err)
			}
			if len(blob) < 35 || int(binary.BigEndian.Uint16(blob)) != len(blob)-2 {
				t.Fatal("expected one complete record")
			}
			frame := string(blob[35:])
			if !want[frame] {
				t.Fatal("changed, combined or duplicated record")
			}
			delete(want, frame)
		case <-deadline:
			t.Fatalf("missing %d records", len(want))
		}
	}
	relay.Stop()
	if got := carrier.stats.HTTPReqsSent.Load(); got != uint64(len(packets)) || carrier.stats.HTTPReqsFailed.Load() != 0 {
		t.Fatalf("successful requests: %d, failed: %d", got, carrier.stats.HTTPReqsFailed.Load())
	}
	t.Logf("one combined POST: %d bytes; exit POST sizes: %v", oldSize, sizes)
}
