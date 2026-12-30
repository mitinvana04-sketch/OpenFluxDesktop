package tunnel

import (
	"encoding/binary"
	"sync"
	"sync/atomic"

	"github.com/p1neappleXpress/OpenFlux/utils"
)

// Set at startup only. This opt-in diagnostic applies to all apps on
// the tunnel. A port number alone cannot identify Chrome or QUIC.
var exitTCPWeb atomic.Bool

func EnableExitTCPWeb() { exitTCPWeb.Store(true) }

// Header-only counters for all IPv4 flows on 80/443. Acknowledging a
// segment proves receipt by the peer stack, not a successful TLS request.
type webStats struct {
	largeWriters                                     atomic.Int32
	fittedSYN                                        atomic.Uint64
	ackBytes                                         atomic.Uint64
	syn, sent, acked, resets, udp, refused           atomic.Uint64
	opened, dialFailed, phoneRST, udpDown, udpDenied atomic.Uint64
	mu                                               sync.Mutex
	flows                                            map[[12]byte]webReceipt
}

type webReceipt struct {
	firstEnd, next, high, fin uint32
	seen, confirmed, closing  bool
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
	if p[9] == 17 && port == 443 {
		if fromPhone {
			w.udp.Add(1)
		} else {
			w.udpDown.Add(uint64(n - h - 8))
		}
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
		if fromPhone {
			w.phoneRST.Add(1)
		}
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
	if !fromPhone {
		seq := binary.BigEndian.Uint32(seg[4:])
		end := seq + uint32(len(seg)-size)
		if len(seg) > size {
			if !r.seen {
				r.firstEnd, r.next, r.high = end, seq, end
				r.seen = true
				w.sent.Add(1)
			} else if int32(end-r.high) > 0 {
				r.high = end
			}
		}
		if flags&1 != 0 {
			r.closing = true
			r.fin = end + 1
		}
		w.flows[k] = r
		return
	}
	if flags&16 == 0 {
		return
	}
	ack := binary.BigEndian.Uint32(seg[8:])
	if r.seen {
		// Limit to observed data. SYN, FIN and duplicated ACKs add no bytes.
		// Valid TCP windows fit in half the sequence number space.
		upto := ack
		if int32(upto-r.high) > 0 {
			upto = r.high
		}
		if advance := int32(upto - r.next); advance > 0 {
			w.ackBytes.Add(uint64(advance))
			r.next = upto
			if !r.confirmed && int32(upto-r.firstEnd) >= 0 {
				w.acked.Add(1)
				r.confirmed = true
			}
			w.flows[k] = r
		}
	}
	if r.closing && int32(ack-r.fin) >= 0 {
		delete(w.flows, k)
	}
}

func (w *webStats) report() {
	utils.Infof("[EXIT-WEB] syn=%d opened=%d dial_fail=%d first_data=%d first_acked=%d rst=%d udp443=%d all_send_errors=%d phone_rst=%d udp443_down_bytes=%d udp443_denied=%d phone_ack_bytes=%d fitted_syn=%d",
		w.syn.Load(), w.opened.Load(), w.dialFailed.Load(), w.sent.Load(), w.acked.Load(), w.resets.Load(), w.udp.Load(), w.refused.Load(), w.phoneRST.Load(), w.udpDown.Load(), w.udpDenied.Load(), w.ackBytes.Load(), w.fittedSYN.Load())
}
