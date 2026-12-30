package yandex

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/p1neappleXpress/OpenFlux/utils"
)

// This is a conservative local ceiling. The provider may require a longer pause.
const volgaMinInterval = 500 * time.Millisecond

// All incarnations of the one exit worker share the same schedule, including
// across cookie refreshes. The lock is never held while waiting or doing I/O.
type volgaExitPacer struct {
	mu                      sync.Mutex
	next                    time.Time
	gap                     time.Duration
	backoff                 time.Duration
	pending, committedBytes int
	limit, filled           int
	fixed                   bool
	released                chan struct{}
}

func (p *volgaExitPacer) wait(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		now := time.Now()
		wait := p.next.Sub(now)
		if wait <= 0 {
			p.next = now.Add(max(p.gap, volgaMinInterval))
			p.mu.Unlock()
			return nil
		}
		p.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Retry-After can be an integer number of seconds or an HTTP date.
// Saturate large delays instead of wrapping them into the past.
func volgaRetryAfter(value string, now time.Time) time.Duration {
	v := strings.TrimSpace(value)
	if v == "" {
		return 0
	}
	if n, err := strconv.ParseUint(v, 10, 64); err == nil {
		if n > uint64(math.MaxInt64/int64(time.Second)) {
			return math.MaxInt64
		}
		return time.Duration(n) * time.Second
	} else if e, ok := err.(*strconv.NumError); ok && e.Err == strconv.ErrRange {
		return math.MaxInt64
	}
	if at, err := http.ParseTime(v); err == nil {
		return max(0, at.Sub(now))
	}
	return 0
}

func (p *volgaExitPacer) rejected(header string) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.gap = min(2*time.Second, 2*max(p.gap, volgaMinInterval))
	p.backoff = min(time.Minute, max(2*time.Second, 2*p.backoff))
	delay := max(p.backoff, volgaRetryAfter(header, now))
	p.next = now.Add(delay)
	return delay
}

func (p *volgaExitPacer) accepted() {
	p.mu.Lock()
	// A single success should not immediately restore the original rate.
	p.backoff = 0
	p.gap = max(volgaMinInterval, p.gap-10*time.Millisecond)
	p.mu.Unlock()
}

// Only an explicit rejection may be retried at most twice. Reuse the exact
// operation IDs and bytes. Never replay a timeout or ambiguous network error.
func (r *relayClient) postRelay(client *http.Client, req *http.Request) (*http.Response, error) {
	p := r.config.exitPacer
	if p == nil {
		return client.Do(req)
	}
	for attempt := 0; ; attempt++ {
		if err := p.wait(req.Context()); err != nil {
			if attempt == 0 && req.Body != nil {
				req.Body.Close()
			}
			return nil, err
		}
		// Client.Do may add cookies to the request. Start each attempt with
		// the original headers so the client's jar is applied only once.
		current := req.Clone(req.Context())
		if attempt > 0 {
			var err error
			current.Body, err = req.GetBody()
			if err != nil {
				return nil, err
			}
		}
		resp, err := client.Do(current)
		if err != nil {
			return resp, err
		}
		switch resp.StatusCode {
		case http.StatusNoContent, http.StatusOK:
			p.accepted()
			if attempt > 0 {
				r.stats.Recovered429.Add(1)
			}
		case http.StatusTooManyRequests:
			r.stats.HTTP429.Add(1)
			r.stats.LastBadStatus.Store(http.StatusTooManyRequests)
			delay := p.rejected(resp.Header.Get("Retry-After"))
			retry := attempt < 2 && req.GetBody != nil && delay <= 5*time.Second
			utils.Infof("[VOLGA] HTTP 429: pause=%v attempt=%d retry=%t", delay, attempt+1, retry)
			if retry {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				continue
			}
		}
		return resp, nil
	}
}

// remaining only observes the schedule. It never makes a reservation.
func (p *volgaExitPacer) remaining() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return max(0, time.Until(p.next))
}

// Keep packets eligible for scheduling until just before the next POST.
// Once encrypted, a batch cannot be reordered or interrupted by a new SYN.
// Track all committed records, including the worker's local batch, records
// waiting in the channel and a delivery currently observing Retry-After.
func (p *volgaExitPacer) adjustPending(delta, size int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pending += delta
	p.committedBytes += size
	if delta < 0 && p.released != nil {
		close(p.released)
		p.released = nil
	}
}

// ExitBatchWait is local to the exit. It limits work ahead of the scheduler,
// never grants permission to issue HTTP. postRelay owns that decision.
func (t *YandexVolgaTransport) ExitBatchWait() func(<-chan struct{}) bool {
	p := t.config.exitPacer
	if p == nil {
		return nil
	}
	return func(stop <-chan struct{}) bool {
		for {
			p.mu.Lock()
			// A compressed ACK group can occupy only a fraction of a
			// full-size record. Leave room for one full record but allow
			// additional small groups. The worker enforces the exact limit.
			limit := min(t.config.BatchMaxBytes, p.budgetLocked())
			// One MTU packet plus envelope, record and length headers
			// normally fits in 1408 bytes. Do not reserve the entire 1536
			// grouping budget for the last packet in a busy slot.
			full := p.pending >= t.config.BatchSize || p.committedBytes > limit-volgaRecordEstimate
			if limit <= volgaExitBatchBytes {
				full = p.pending >= 1
			}
			if full {
				if p.released == nil {
					p.released = make(chan struct{})
				}
				ch := p.released
				p.mu.Unlock()
				select {
				case <-stop:
					return false
				case <-ch:
					continue
				}
			}
			delay := max(0, time.Until(p.next)) - 2*t.config.BatchTimeout
			p.mu.Unlock()
			if delay <= 0 {
				return true
			}
			timer := time.NewTimer(delay)
			select {
			case <-stop:
				timer.Stop()
				return false
			case <-timer.C:
			}
		}
	}
}

var errExitOversize = errors.New("status 413")

func (p *volgaExitPacer) paused() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.backoff > 0 && time.Now().Before(p.next)
}

// A 413 explicitly refused this POST. Split only whole, independent
// records, in order, never a record's contents. A worker batch has at
// most eight records. Every child goes through the same HTTP scheduler.
// Never replay a successful sibling or retry an ambiguous I/O error.
func (r *relayClient) deliverRecords(batch [][]byte) error {
	err := r.deliver(batch)
	if err == nil || r.config.exitPacer == nil {
		return err
	}
	if len(batch) > 1 && errors.Is(err, errExitOversize) && r.ctx.Err() == nil {
		r.stats.Split413.Add(1)
		mid := len(batch) / 2
		left := r.deliverRecords(batch[:mid])
		if r.ctx.Err() != nil || (left != nil && r.config.exitPacer.paused()) {
			r.stats.Unconfirmed.Add(uint64(len(batch) - mid))
			return errors.Join(left, r.ctx.Err())
		}
		return errors.Join(left, r.deliverRecords(batch[mid:]))
	}
	r.stats.Unconfirmed.Add(uint64(len(batch)))
	return err
}
