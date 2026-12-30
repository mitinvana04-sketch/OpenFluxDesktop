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
		if err := r.deliver([][]byte{{1}}); err == nil || len(times) != 3 {
			t.Fatal("expected exactly two retries")
		}
		if err := r.deliver([][]byte{{2}}); err == nil {
			t.Fatal("missing second refusal")
		}
		if !slices.Equal(times, []time.Duration{0, 2 * time.Second, 6 * time.Second, 14 * time.Second}) {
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
		r.Start()
		var packets [][]byte
		for i, n := range []int{1400, 1400, 1900, 1300} {
			p := bytes.Repeat([]byte{byte(i + 1)}, n)
			packets = append(packets, p)
			if err := r.Send(p); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Second)
		r.Stop()
		if len(posts) != 2 {
			t.Fatalf("got %d POSTs, want 2", len(posts))
		}
		for i, b := range posts {
			parts := decodeBatch(b)
			if len(b) > volgaExitPostBytes || len(parts) != 2 || !bytes.Equal(parts[0], packets[2*i]) || !bytes.Equal(parts[1], packets[2*i+1]) {
				t.Fatalf("changed record or size in POST %d", i)
			}
		}
	})
}

func TestVolgaExitDuringWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		posts := make(chan []byte, 5)
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			var post struct {
				Message struct{ Bundle []json.RawMessage }
			}
			if err := json.NewDecoder(req.Body).Decode(&post); err != nil {
				return nil, err
			}
			var blob []byte
			if err := json.Unmarshal(post.Message.Bundle[2], &blob); err != nil {
				return nil, err
			}
			posts <- blob
			return exitReply(204, ""), nil
		})
		r.Start()
		defer r.Stop()
		// During a long Retry-After, the worker can still collect replies.
		r.config.exitPacer.rejected("4")
		for i := range 5 {
			if err := r.Send(bytes.Repeat([]byte{byte(i + 1)}, 400)); err != nil {
				t.Fatal(err)
			}
			time.Sleep(250 * time.Millisecond)
		}
		synctest.Wait()
		if len(posts) != 0 {
			t.Fatal("sent before the service pause ended")
		}
		time.Sleep(4 * time.Second)
		synctest.Wait()
		if len(posts) != 1 {
			t.Fatalf("expected a single grouped POST, got %d", len(posts))
		}
		if post := <-posts; len(decodeBatch(post)) != 5 || len(post) != 2010 {
			t.Fatal("missing or corrupted grouped records")
		}
	})
}

func TestVolgaExitQueueCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := exitTestRelay(nil)
		for range cap(r.batchQueue) {
			if err := r.Send([]byte{1}); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		if err := r.Send([]byte{2}); err == nil || time.Since(start) != 500*time.Millisecond {
			t.Fatal("expected a bounded wait at capacity")
		}
		done := make(chan error, 1)
		go func() { done <- r.Send([]byte{3}) }()
		synctest.Wait()
		r.Stop()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("send on stop: %v", err)
		}
		if r.config.exitPacer.pending != 0 || r.config.exitPacer.committedBytes != 0 || r.stats.Unconfirmed.Load() != uint64(cap(r.batchQueue)) {
			t.Fatal("pending records leaked on shutdown")
		}
		if r.stats.QueueWaits.Load() != 2 || r.stats.QueueDrops.Load() != 1 {
			t.Fatal("waits and failed enqueues were not counted separately")
		}
	})
}

func TestVolgaExitSplitAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var times []time.Duration
		var successful []byte
		var attempts [][]byte
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			blob, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			attempts = append(attempts, blob)
			times = append(times, time.Since(start))
			var m struct {
				Message struct{ Bundle []json.RawMessage }
			}
			if err := json.Unmarshal(blob, &m); err != nil {
				return nil, err
			}
			var data []byte
			if err := json.Unmarshal(m.Message.Bundle[2], &data); err != nil {
				return nil, err
			}
			parts := decodeBatch(data)
			if len(parts) > 2 {
				return exitReply(413, ""), nil
			}
			if len(attempts) == 2 || len(attempts) == 3 {
				return exitReply(429, "1"), nil
			}
			for _, p := range parts {
				successful = append(successful, p...)
			}
			return exitReply(204, ""), nil
		})
		defer r.Stop()
		if err := r.deliverRecords([][]byte{{1}, {2}, {3}, {4}}); err != nil {
			t.Fatal(err)
		}
		if len(attempts) != 5 || !bytes.Equal(attempts[1], attempts[2]) || !bytes.Equal(attempts[2], attempts[3]) || !bytes.Equal(successful, []byte{1, 2, 3, 4}) {
			t.Fatalf("incorrect order or duplication: %v", successful)
		}
		if times[1] < volgaMinInterval || times[2]-times[1] < 2*time.Second || times[3]-times[2] < 4*time.Second || times[4]-times[3] < volgaMinInterval {
			t.Fatal(times)
		}
		if r.stats.Unconfirmed.Load() != 0 || r.stats.Split413.Load() != 1 || r.stats.HTTPReqsSent.Load() != 2 || r.stats.Recovered429.Load() != 1 {
			t.Fatal("incorrect split counters")
		}
	})
}

func TestVolgaExitSingleRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls int
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			req.Body.Close()
			calls++
			return exitReply(413, ""), nil
		})
		defer r.Stop()
		if err := r.deliverRecords([][]byte{{1}}); !errors.Is(err, errExitOversize) || calls != 1 || r.stats.Unconfirmed.Load() != 1 {
			t.Fatal("single failed record should be counted once")
		}
		if err := r.Send(make([]byte, 65536)); !errors.Is(err, transport.ErrRecordTooLarge) {
			t.Fatal("record length would overflow")
		}
	})
}

func TestVolgaExitPartialSplit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			req.Body.Close()
			calls++
			switch calls {
			case 1, 2:
				return exitReply(413, ""), nil
			case 3:
				return exitReply(204, ""), nil
			default:
				return exitReply(429, "60"), nil
			}
		})
		defer r.Stop()
		err := r.deliverRecords([][]byte{{1}, {2}, {3}, {4}})
		if err == nil || calls != 4 || r.stats.PacketsSent.Load() != 1 || r.stats.Unconfirmed.Load() != 3 || !r.config.exitPacer.paused() {
			t.Fatalf("partial split lost count or retried during a pause, calls=%d", calls)
		}
	})
}

// Keep one scheduling opportunity open for a request arriving between POSTs.
// No dependency on real time, DNS, a browser or an external document.
func TestVolgaExitWaitForWorker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		carrier := NewVolgaExit("https://example.invalid", transport.DefaultConfig())
		p := carrier.config.exitPacer
		wait := carrier.ExitBatchWait()
		stop := make(chan struct{})
		if !wait(stop) {
			t.Fatal("initial slot unavailable")
		}
		p.adjustPending(4, 1100)
		if !wait(stop) {
			t.Fatal("compact records blocked prematurely")
		}
		p.adjustPending(-4, -1100)
		if err := p.wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		p.adjustPending(3, 3*volgaExitBatchBytes)
		returned := make(chan bool, 1)
		go func() { returned <- wait(stop) }()
		synctest.Wait()
		if len(returned) != 0 {
			t.Fatal("prebuilt a fourth record")
		}
		p.adjustPending(-3, -3*volgaExitBatchBytes)
		if !<-returned || time.Since(start) != volgaMinInterval-2*carrier.config.BatchTimeout {
			t.Fatal("wrong scheduling lead time", time.Since(start))
		}
		p.observeGroup(4000, 3, true)
		p.adjustPending(1, 1*volgaExitBatchBytes)
		go func() { returned <- wait(stop) }()
		synctest.Wait()
		if len(returned) != 0 {
			t.Fatal("excess record after 413")
		}
		close(stop)
		if <-returned {
			t.Fatal("worker shutdown did not cancel wait")
		}
		p.adjustPending(-1, -1*volgaExitBatchBytes)
		stop = make(chan struct{})
		p.rejected("60")
		go func() { returned <- wait(stop) }()
		synctest.Wait()
		close(stop)
		if <-returned {
			t.Fatal("did not stop during retry delay")
		}
	})
}

// Exercise the actual serializer, scheduler clock, size feedback and split
// path with a synthetic 8 KiB HTTP ceiling. No external requests.
func TestVolgaExitGroupFeedback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var attempts, refused int
		var previous time.Time
		var delivered []byte
		r := exitTestRelay(func(req *http.Request) (*http.Response, error) {
			defer req.Body.Close()
			attempts++
			if !previous.IsZero() && time.Since(previous) < volgaMinInterval {
				t.Fatal("group size changed HTTP pacing")
			}
			previous = time.Now()
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			if len(body) > 8192 {
				refused++
				return exitReply(413, ""), nil
			}
			var post struct {
				Message struct{ Bundle []json.RawMessage }
			}
			if err := json.Unmarshal(body, &post); err != nil {
				return nil, err
			}
			var raw []byte
			if err := json.Unmarshal(post.Message.Bundle[2], &raw); err != nil {
				return nil, err
			}
			for _, record := range decodeBatch(raw) {
				delivered = append(delivered, record[0])
			}
			return exitReply(204, ""), nil
		})
		defer r.Stop()
		var want []byte
		send := func(n int) {
			t.Helper()
			var batch [][]byte
			for range n {
				id := byte(len(want) + 1)
				want = append(want, id)
				batch = append(batch, bytes.Repeat([]byte{id}, 1370))
			}
			if err := r.deliverRecords(batch); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct{ n, limit int }{{3, 4608}, {4, 5632}} {
			for range 3 {
				if r.exitBatchLimit() != tc.limit {
					t.Fatal("early growth or no growth", r.exitBatchLimit())
				}
				send(tc.n)
			}
		}
		if r.exitBatchLimit() != 7040 {
			t.Fatal("missing upper step")
		}
		send(5)
		for range 5 {
			send(4)
		}
		if r.exitBatchLimit() != 5632 || attempts != 14 || refused != 1 || !bytes.Equal(delivered, want) || r.stats.Unconfirmed.Load() != 0 {
			t.Fatalf("limit=%d attempts=%d rejected=%d records=%v", r.exitBatchLimit(), attempts, refused, delivered)
		}
		r.config.exitPacer.observeGroup(5350, 4, true)
		if r.exitBatchLimit() != 4608 {
			t.Fatal("missing v8 fallback")
		}
		r.config.exitPacer.observeGroup(3900, 3, true)
		if r.exitBatchLimit() != 1536 {
			t.Fatal("missing single record fallback")
		}
	})
}

func TestVolgaExitSmallerSegments(t *testing.T) {
	var p volgaExitPacer
	for range 10 {
		p.observeGroup(1700, 2, false)
	}
	if p.postBudget(7040) != 4608 {
		t.Fatal("grew on sparse traffic")
	}
	for range 3 {
		p.observeGroup(3*1100, 3, false)
	}
	if p.postBudget(7040) != 5632 {
		t.Fatal("smaller packets blocked at initial group size")
	}
	for range 3 {
		p.observeGroup(4*1100, 4, false)
	}
	if p.postBudget(7040) != 7040 {
		t.Fatal("smaller packets blocked at intermediate size")
	}
	if p.postBudget(4800) != 4800 {
		t.Fatal("configured maximum ignored")
	}
}
