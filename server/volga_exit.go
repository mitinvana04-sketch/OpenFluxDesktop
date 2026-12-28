package yandex

import (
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

// NewVolgaExit keeps the Session's size limit from being undone by the
// relay worker grouping multiple encrypted records into the same POST.
func NewVolgaExit(docURL string, base transport.TransportConfig) *YandexVolgaTransport {
	cfg := DefaultVolgaConfig()
	cfg.BatchSize = 1
	// Bound simultaneous requests and outstanding work on a slow link.
	cfg.WorkerCount = 8
	cfg.QueueSize = 256
	t := NewYandexVolgaTransportWithConfig(docURL, base, cfg)
	t.exitProfile = true
	utils.Infof("[VOLGA] exit profile: MTU hint=%d batch hint=%d records/POST=%d workers=%d",
		volgaExitMTU, volgaExitBatchBytes, cfg.BatchSize, cfg.WorkerCount)
	return t
}

func (t *YandexVolgaTransport) PreferredBatchBytes() int {
	if t.exitProfile {
		return volgaExitBatchBytes
	}
	return 0
}

func (t *YandexVolgaTransport) CarrierMTU() int {
	if t.exitProfile {
		return volgaExitMTU
	}
	return transport.DefaultCarrierMTU
}
