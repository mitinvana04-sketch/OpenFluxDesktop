package yandex

import (
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
	"github.com/p1neappleXpress/OpenFlux/utils"
)

// The tunnel MTU limits one IPv4 packet. The Session batch budget also has to
// accommodate its envelope and framing, before encryption and HTTP encoding.
// These are local settings, not a claim about a service's exact request limit.
const (
	volgaExitMTU        = 1280
	volgaExitBatchBytes = 1536
	// Group whole records. All three budgets include the length prefixes,
	// before base64 and JSON. Keep the v8 budget until the path is busy.
	volgaStartBytes    = 4608
	volgaMediumBytes   = 5632
	volgaExitPostBytes = 7040
	// Reserve enough for a typical full-size packet with encapsulation.
	// Use the same threshold for scheduling and feedback so a group of
	// smaller MSS segments can also trigger a larger budget.
	volgaRecordEstimate = volgaExitMTU + 128
)

// NewVolgaExit serializes POSTs. Small queued records can share one
// request, bounded by both their count and their total framed size.
func NewVolgaExit(docURL string, base transport.TransportConfig) *YandexVolgaTransport {
	cfg := DefaultVolgaConfig()
	cfg.WorkerCount = 1
	cfg.QueueSize = 2
	cfg.BatchSize = 8
	cfg.BatchMaxBytes = volgaExitPostBytes
	cfg.BatchTimeout = 15 * time.Millisecond
	cfg.exitPacer = &volgaExitPacer{}
	t := NewYandexVolgaTransportWithConfig(docURL, base, cfg)
	utils.Infof("[VOLGA] exit profile: MTU hint=%d batch hint=%d max records/POST=%d max framed bytes/POST=%d workers=%d min_interval=%v",
		volgaExitMTU, volgaExitBatchBytes, cfg.BatchSize, cfg.BatchMaxBytes, cfg.WorkerCount, volgaMinInterval)
	return t
}

func (t *YandexVolgaTransport) PreferredBatchBytes() int {
	if t.config.exitPacer != nil {
		return volgaExitBatchBytes
	}
	return 0
}

func (t *YandexVolgaTransport) CarrierMTU() int {
	if t.config.exitPacer != nil {
		return volgaExitMTU
	}
	return transport.DefaultCarrierMTU
}

// The worker and the upstream scheduler must use the same live limit,
// even after an authorization refresh replaces the relay client.
func (r *relayClient) exitBatchLimit() int {
	return r.config.exitPacer.postBudget(r.config.BatchMaxBytes)
}

func (p *volgaExitPacer) postBudget(maxBytes int) int {
	if p == nil {
		return maxBytes
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return min(maxBytes, p.budgetLocked())
}

func (p *volgaExitPacer) budgetLocked() int {
	if p.limit == 0 {
		return volgaStartBytes
	}
	return p.limit
}

// A larger budget never delays a small request or changes the HTTP clock.
// Only grow after three well-filled, successful groups at the current size.
// Once any 413 is observed, keep a smaller limit for this transport's life.
func (p *volgaExitPacer) observeGroup(bytes, records int, oversized bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	limit := p.budgetLocked()
	if oversized {
		p.fixed = true
		p.filled = 0
		// Select a strictly lower step with headroom below the actual
		// rejected size, even if the request was only partly full.
		switch {
		case records > 1 && limit > volgaMediumBytes && bytes >= volgaMediumBytes+256:
			p.limit = volgaMediumBytes
		case records > 1 && limit > volgaStartBytes && bytes >= volgaStartBytes+256:
			p.limit = volgaStartBytes
		default:
			p.limit = volgaExitBatchBytes
		}
		return
	}
	if p.fixed || limit >= volgaExitPostBytes || records < 2 || bytes <= limit-volgaRecordEstimate || bytes > limit {
		return
	}
	p.filled++
	if p.filled >= 3 {
		p.filled = 0
		if limit == volgaStartBytes {
			p.limit = volgaMediumBytes
		} else {
			p.limit = volgaExitPostBytes
		}
	}
}
