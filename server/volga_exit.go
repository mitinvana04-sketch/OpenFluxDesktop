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
	volgaExitPostBytes  = 4608 // combined records, before base64 and JSON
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
	utils.Infof("[VOLGA] exit profile: MTU hint=%d batch hint=%d max records/POST=%d framed bytes/POST=%d workers=%d min_interval=%v",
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

// Keep the Session record budget unchanged. If the relay refuses a
// request as oversized, stop grouping beyond that budget for the rest
// of the run. Never replay a rejected 413, or fragment a record here.
func (r *relayClient) exitBatchLimit() int {
	if r.config.exitPacer != nil && r.stats.HTTP413.Load() > 0 {
		return min(r.config.BatchMaxBytes, volgaExitBatchBytes)
	}
	return r.config.BatchMaxBytes
}
