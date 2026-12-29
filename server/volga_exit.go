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
)

// NewVolgaExit serializes POSTs. Small queued records can share one
// request, bounded by both their count and their total framed size.
func NewVolgaExit(docURL string, base transport.TransportConfig) *YandexVolgaTransport {
	cfg := DefaultVolgaConfig()
	cfg.WorkerCount = 1
	cfg.QueueSize = 64
	cfg.BatchSize = 8
	cfg.BatchMaxBytes = volgaExitBatchBytes
	cfg.BatchTimeout = 15 * time.Millisecond
	cfg.exitPacer = &volgaExitPacer{}
	t := NewYandexVolgaTransportWithConfig(docURL, base, cfg)
	utils.Infof("[VOLGA] exit profile: MTU hint=%d batch hint=%d max records/POST=%d workers=%d min_interval=%v",
		volgaExitMTU, volgaExitBatchBytes, cfg.BatchSize, cfg.WorkerCount, volgaMinInterval)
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
