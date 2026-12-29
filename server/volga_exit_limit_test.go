package yandex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
)

func exitTestRelay(rt roundTripFunc) *relayClient {
	cfg := NewVolgaExit("https://example.invalid", transport.DefaultConfig()).config
	var auth atomic.Pointer[volgaAuth]
	auth.Store(&volgaAuth{Token: "test", RequestPath: "p"})
	r := newRelayClient(&auth, cfg, &VolgaStats{})
	r.httpClient = &http.Client{Transport: rt}
	return r
}

func exitReply(status int, delay string) *http.Response {
	h := http.Header{}
	if delay != "" {
		h.Set("Retry-After", delay)
	}
	return &http.Response{StatusCode: status, Body: http.NoBody, Header: h}
}

func TestVolgaExitRetryHeader(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for v, want := range map[string]time.Duration{
		"": 0, "garbage": 0, "-2": 0, " 8 ": 8 * time.Second,
		now.Add(17 * time.Second).Format(http.TimeFormat): 17 * time.Second,
		now.Add(-time.Hour).Format(http.TimeFormat):       0,
		"99999999999999999999999":                         math.MaxInt64,
	} {
		if got := volgaRetryAfter(v, now); got != want {
			t.Errorf("%q => %s, want %s", v, got, want)
		}
	}
}

func TestVolgaExitRetryOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var times []time.Duration
		var bodies [][]byte
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			b, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			bodies = append(bodies, b)
			times = append(times, time.Since(start))
			if len(times) == 1 {
				return exitReply(429, "3"), nil
			}
			return exitReply(204, ""), nil
		})
		defer r.Stop()
		for _, v := range []byte{1, 2} {
			if err := r.deliver([][]byte{{v}}); err != nil {
				t.Fatal(err)
			}
		}
		if len(times) != 3 || times[0] != 0 || times[1] != 3*time.Second || times[2]-times[1] < 2*volgaMinInterval || !bytes.Equal(bodies[0], bodies[1]) || bytes.Equal(bodies[1], bodies[2]) {
			t.Fatalf("incorrect replay or pacing: %v", times)
		}
		if r.stats.HTTP429.Load() != 1 || r.stats.Recovered429.Load() != 1 || r.stats.PacketsSent.Load() != 2 || r.stats.HTTPDoErrors.Load() != 0 {
			t.Fatal("wrong recovery counters")
		}
	})
}

func TestVolgaExitRepeatedLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var times []time.Duration
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			req.Body.Close()
			times = append(times, time.Since(start))
			return exitReply(429, ""), nil
		})
		defer r.Stop()
		if err := r.deliver([][]byte{{1}}); err == nil || len(times) != 2 {
			t.Fatal("expected a single retry")
		}
		if err := r.deliver([][]byte{{2}}); err == nil {
			t.Fatal("missing second refusal")
		}
		if !slices.Equal(times, []time.Duration{0, 2 * time.Second, 6 * time.Second}) {
			t.Fatalf("unexpected schedule %v", times)
		}
	})
}

func TestVolgaExitLongPauseAndStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			req.Body.Close()
			calls++
			return exitReply(429, start.Add(90*time.Second).UTC().Format(http.TimeFormat)), nil
		})
		if err := r.deliver([][]byte{{1}}); err == nil || calls != 1 {
			t.Fatal("long refusal should not be replayed")
		}
		// A new relay created during a cookie refresh must respect the same pause.
		next := newRelayClient(r.auth, r.config, r.stats)
		next.httpClient = r.httpClient
		r.Stop()
		done := make(chan error, 1)
		go func() { done <- next.deliver([][]byte{{2}}) }()
		time.Sleep(88 * time.Second)
		if calls != 1 {
			t.Fatal("sent before Retry-After")
		}
		next.Stop()
		if err := <-done; !errors.Is(err, context.Canceled) || time.Since(start) != 88*time.Second {
			t.Fatalf("did not stop during pause: %v", err)
		}
	})
}

func TestVolgaExitNoReplayOfIOError(t *testing.T) {
	calls := 0
	r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
		req.Body.Close()
		calls++
		return nil, io.ErrUnexpectedEOF
	})
	defer r.Stop()
	if err := r.deliver([][]byte{{1}}); err == nil || calls != 1 || r.stats.HTTPDoErrors.Load() != 1 {
		t.Fatal("ambiguous failure must not be replayed")
	}
}

func TestVolgaExitSmallRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var posts [][]byte
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			var post struct {
				Message struct{ Bundle []json.RawMessage }
			}
			if err := json.NewDecoder(req.Body).Decode(&post); err != nil {
				return nil, err
			}
			var raw []byte
			if err := json.Unmarshal(post.Message.Bundle[2], &raw); err != nil {
				return nil, err
			}
			posts = append(posts, raw)
			return exitReply(204, ""), nil
		})
		var packets [][]byte
		for i, n := range []int{600, 600, 400, 700} {
			p := bytes.Repeat([]byte{byte(i + 1)}, n)
			packets = append(packets, p)
			if err := r.Send(p); err != nil {
				t.Fatal(err)
			}
		}
		r.Start()
		time.Sleep(time.Second)
		r.Stop()
		if len(posts) != 2 {
			t.Fatalf("got %d POSTs, want 2", len(posts))
		}
		for i, b := range posts {
			parts := decodeBatch(b)
			if len(b) > volgaExitBatchBytes || len(parts) != 2 || !bytes.Equal(parts[0], packets[2*i]) || !bytes.Equal(parts[1], packets[2*i+1]) {
				t.Fatalf("changed record or size in POST %d", i)
			}
		}
	})
}
