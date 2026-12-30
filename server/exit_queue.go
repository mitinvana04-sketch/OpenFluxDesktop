package transport

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport/control"
)

// Only the paced exit uses this queue. Do the scheduling before batching
// and encryption. Once records enter the HTTP worker they remain FIFO.
type exitFlowQueue struct {
	mu      sync.Mutex
	flows   map[flowKeyBytes]*exitFlow
	ring    []*exitFlow
	serial  uint64
	opening map[flowKeyBytes]webStart
	turn    uint64
}

type webStart struct {
	syn, seq, ack, budget uint32
	serial                uint64
}

type exitFlow struct {
	key     flowKeyBytes
	packets []exitPacket
}

type exitPacket struct {
	data     []byte
	priority int
	serial   uint64
}

func (b *BatchedTransport) initExitQueue() {
	b.exitQ = &exitFlowQueue{flows: make(map[flowKeyBytes]*exitFlow), opening: make(map[flowKeyBytes]webStart)}
	b.exitReady = make(chan struct{}, batchQueueDepth)
}

func (q *exitFlowQueue) classify(raw []byte) (flowKeyBytes, int) {
	if len(raw) < control.EnvelopeSize+20 || raw[4] != byte(control.KindIPv4) {
		// A bulk control message has no IP flow.
		return flowKeyBytes{}, 0
	}
	p := raw[control.EnvelopeSize:]
	k := extractFlowKeyBytes(p)
	h := int(p[0]&15) * 4
	if h < 20 || h+8 > len(p) || p[0]>>4 != 4 || binary.BigEndian.Uint16(p[6:8])&0x3fff != 0 {
		// Keep fragments in order even when only the first has port numbers.
		clear(k[8:12])
		return k, 0
	}
	src := binary.BigEndian.Uint16(p[h:])
	if p[9] == 17 {
		if src == 53 {
			return k, 2
		}
		if len(p) <= 512 {
			return k, 1
		}
		return k, 0
	}
	if p[9] != 6 || h+20 > len(p) {
		return k, 0
	}
	tcp := p[h:]
	flags := tcp[13]
	size := int(tcp[12]>>4) * 4
	if size < 20 || size > len(tcp) {
		return k, 0
	}
	if flags&5 != 0 {
		delete(q.opening, k)
	}
	if src == 80 || src == 443 {
		// An advance of the return ACK means the client sent additional
		// bytes. This is a scheduling hint, not an HTTP parser. Reused
		// TLS connections need a chance to start the next reply too.
		seq, ack := binary.BigEndian.Uint32(tcp[4:8]), binary.BigEndian.Uint32(tcp[8:12])
		if flags&2 != 0 {
			// A duplicate SYN-ACK must not repeatedly restart priority.
			if prior, found := q.opening[k]; !found || prior.syn != seq {
				if !found && len(q.opening) >= 1024 {
					for old := range q.opening {
						delete(q.opening, old)
						break
					}
				}
				q.serial++
				q.opening[k] = webStart{syn: seq, seq: seq + 1, ack: ack, budget: 6144, serial: q.serial}
			}
		}
		if start, ok := q.opening[k]; ok && flags&2 == 0 {
			if flags&16 != 0 && int32(ack-start.ack) > 0 {
				q.serial++
				start.seq, start.ack, start.serial = seq, ack, q.serial
				start.budget = 24 * 1024
				q.opening[k] = start
			}
			// Sequence-space accounting avoids granting fresh credit for
			// duplicate ACKs, window updates and retransmitted segments.
			if len(tcp) > size && seq-start.seq < start.budget {
				return k, 1
			}
		}
	}
	if src == 53 || len(tcp) == size || flags&2 != 0 {
		return k, 2
	}
	return k, 0
}

// There is a ready token for each packet. The consumer obtains the same
// lock after taking a token. No caller waits for capacity under this lock.
func (b *BatchedTransport) offerExit(p []byte) bool {
	q := b.exitQ
	q.mu.Lock()
	defer q.mu.Unlock()
	select {
	case b.exitReady <- struct{}{}:
	default:
		return false
	}
	k, priority := q.classify(p)
	f := q.flows[k]
	if f == nil {
		f = &exitFlow{key: k}
		q.flows[k] = f
		q.ring = append(q.ring, f)
	}
	// Keep the classification of an already queued packet even if a
	// later ACK advances the hint or a FIN retires it.
	f.packets = append(f.packets, exitPacket{p, priority, q.opening[k].serial})
	return true
}

func (b *BatchedTransport) sendExit(p []byte) error {
	if b.offerExit(p) {
		return nil
	}
	b.queueWaits.Add(1)
	// A gVisor writer can be holding a socket lock. A hard deadline
	// avoids wedging ACK processing or shutdown under sustained load.
	timeout := time.NewTimer(b.stuckAfter)
	defer timeout.Stop()
	for {
		select {
		case <-b.stopCh:
			return errors.New("exit queue stopped")
		case <-b.space:
		case <-timeout.C:
			return errors.New("exit packet queue full")
		}
		if b.stuck() {
			b.noteStuck()
			return ErrCarrierStuck
		}
		if b.offerExit(p) {
			return nil
		}
	}
}

// Only ever choose a flow's head. Serve control packets first, then
// interactive packets. Reserve one turn in four for regular round robin,
// and one for interactive traffic even during a flood of short ACKs.
func (b *BatchedTransport) takeExit() []byte {
	q := b.exitQ
	q.mu.Lock()
	defer q.mu.Unlock()
	pick := 0
	turn := q.turn % 4
	q.turn++
	if turn != 3 {
		best := 0
		var newest uint64
		for i, f := range q.ring {
			rank := f.packets[0].priority
			// Favor recent connections and replies on reused connections.
			// Give their first flight a head start even when older
			// downloads also use 443. Every fourth pick remains FIFO
			// across active flows, regardless of arrivals.
			var serial uint64
			if rank == 1 {
				serial = f.packets[0].serial
				if turn == 2 {
					rank = 3
					if serial == 0 {
						rank = 4
					}
				}
			}
			if rank > best || rank == best && serial > newest {
				best, pick, newest = rank, i, serial
			}
		}
	}
	f := q.ring[pick]
	p := f.packets[0].data
	f.packets[0] = exitPacket{}
	f.packets = f.packets[1:]
	n := len(q.ring) - 1
	copy(q.ring[pick:], q.ring[pick+1:])
	if len(f.packets) == 0 {
		delete(q.flows, f.key)
		q.ring[n] = nil
		q.ring = q.ring[:n]
	} else {
		q.ring[n] = f
	}
	b.took(p)
	return p
}

// PacedExit identifies an exit with a single paced carrier. A manager can
// expose its session before Start, while the link is still connecting.
func (s *Session) PacedExit() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.exit || len(s.links) != 1 {
		return false
	}
	for _, l := range s.links {
		return l.batched.exitQ != nil
	}
	return false
}
