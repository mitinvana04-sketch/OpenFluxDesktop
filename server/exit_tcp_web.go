package tunnel

import (
	"encoding/binary"
	"sync"
	"sync/atomic"

	"github.com/p1neappleXpress/OpenFlux/utils"
)

// Header-only counters for all IPv4 flows on 80/443. Acknowledging a
// segment proves receipt by the peer stack, not a successful TLS request.
type webStats struct {
	syn, sent, acked, resets, udp, refused atomic.Uint64
	opened, dialFailed                     atomic.Uint64
	mu                                     sync.Mutex
	flows                                  map[[12]byte]webReceipt
}

type webReceipt struct {
	firstEnd uint32
	seen     bool
}

func (w *webStats) observe(p []byte, fromPhone bool) {
	if len(p) < 20 || p[0]>>4 != 4 || binary.BigEndian.Uint16(p[6:])&0x3fff != 0 {
		return
	}
	h, n := int(p[0]&15)*4, int(binary.BigEndian.Uint16(p[2:]))
	if h < 20 || h+8 > n || n > len(p) {
		return
	}
	seg := p[h:n]
	src, dst := binary.BigEndian.Uint16(seg), binary.BigEndian.Uint16(seg[2:])
	port := src
	if fromPhone {
		port = dst
	}
	if port != 80 && port != 443 {
		return
	}
	if p[9] == 17 && port == 443 && fromPhone {
		w.udp.Add(1)
		return
	}
	if p[9] != 6 || len(seg) < 20 {
		return
	}
	size := int(seg[12]>>4) * 4
	if size < 20 || size > len(seg) {
		return
	}
	flags := seg[13]
	var k [12]byte
	if fromPhone {
		copy(k[:8], p[12:20])
		copy(k[8:], seg[:4])
	} else {
		copy(k[:4], p[16:20])
		copy(k[4:8], p[12:16])
		copy(k[8:10], seg[2:4])
		copy(k[10:], seg[:2])
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if flags&4 != 0 {
		delete(w.flows, k)
		w.resets.Add(1)
		return
	}
	if fromPhone && flags&0x12 == 2 {
		w.syn.Add(1)
		if w.flows == nil {
			w.flows = make(map[[12]byte]webReceipt)
		}
		if len(w.flows) >= 1024 {
			for old := range w.flows {
				delete(w.flows, old)
				break
			}
		}
		w.flows[k] = webReceipt{}
		return
	}
	r, ok := w.flows[k]
	if !ok {
		return
	}
	if !fromPhone && !r.seen && len(seg) > size {
		r.firstEnd = binary.BigEndian.Uint32(seg[4:]) + uint32(len(seg)-size)
		r.seen = true
		w.sent.Add(1)
		w.flows[k] = r
	}
	if fromPhone && r.seen && flags&16 != 0 && int32(binary.BigEndian.Uint32(seg[8:])-r.firstEnd) >= 0 {
		w.acked.Add(1)
		delete(w.flows, k)
	}
}

func (w *webStats) report() {
	utils.Infof("[EXIT-WEB] syn=%d opened=%d dial_fail=%d first_data=%d first_acked=%d rst=%d udp443=%d all_send_errors=%d",
		w.syn.Load(), w.opened.Load(), w.dialFailed.Load(), w.sent.Load(), w.acked.Load(), w.resets.Load(), w.udp.Load(), w.refused.Load())
}
