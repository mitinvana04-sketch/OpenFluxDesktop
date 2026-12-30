package transport

import (
	"bytes"
	"encoding/binary"
	"sync"

	"github.com/p1neappleXpress/OpenFlux/network"
	"github.com/p1neappleXpress/OpenFlux/transport/control"
)

// Only the paced exit uses this queue. Do the scheduling before batching
// and encryption. Once records enter the HTTP worker they remain FIFO.
type exitFlowQueue struct {
	mu                         sync.Mutex
	flows                      map[flowKeyBytes]*exitFlow
	ring                       []*exitFlow
	serial                     uint64
	opening                    map[flowKeyBytes]webStart
	turn                       uint64
	count, regular, shortBytes int
	combined, retired, refused uint64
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
	short    bool
	serial   uint64
}

func (b *BatchedTransport) initExitQueue() {
	b.exitQ = &exitFlowQueue{flows: make(map[flowKeyBytes]*exitFlow), opening: make(map[flowKeyBytes]webStart)}
	b.exitReady = make(chan struct{}, 1)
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
	if p[9] == 1 && p[h] == 3 {
		return k, 2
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

// A single coalesced wakeup represents any number of queued packets.
// Reset cleanup can empty a queue after the consumer takes a wakeup.
const exitShortSlots = 96

func (b *BatchedTransport) wakeExit() {
	select {
	case b.exitReady <- struct{}{}:
	default:
	}
}

// Return a TCP segment only for a complete, unfragmented IPv4 packet.
func exitSegment(raw []byte) []byte {
	if len(raw) < control.EnvelopeSize+40 || raw[4] != byte(control.KindIPv4) {
		return nil
	}
	p := raw[control.EnvelopeSize:]
	h := int(p[0]&15) * 4
	if p[0]>>4 != 4 || p[9] != 6 || h < 20 || h+20 > len(p) || int(binary.BigEndian.Uint16(p[2:])) != len(p) || binary.BigEndian.Uint16(p[6:])&0x3fff != 0 {
		return nil
	}
	tcp := p[h:]
	if n := int(tcp[12]>>4) * 4; n < 20 || n > len(tcp) {
		return nil
	}
	return tcp
}

// Never combine distinct sessions, different payloads, duplicate pure ACKs
// (used for loss recovery), SACK updates, FIN, or window transitions.
func replaceExitTail(old, next []byte) bool {
	if len(old) != len(next) {
		return false
	}
	a, c := exitSegment(old), exitSegment(next)
	if len(a) == 0 || len(a) != len(c) || !bytes.Equal(old[6:70], next[6:70]) || !bytes.Equal(a[:8], c[:8]) || !bytes.Equal(a[12:16], c[12:16]) {
		return false
	}
	h := int(a[12]>>4) * 4
	if a[13] == 0x12 || a[13] == 4 || a[13] == 0x14 {
		return h == len(a) && bytes.Equal(a, c)
	}
	if a[13] != 0x10 && a[13] != 0x18 {
		return false
	}
	if h != 20 && !(h == 32 && bytes.Equal(a[20:24], []byte{1, 1, 8, 10}) && bytes.Equal(a[20:24], c[20:24])) {
		return false
	}
	if !bytes.Equal(a[18:20], c[18:20]) {
		return false
	}
	delta := int32(binary.BigEndian.Uint32(c[8:]) - binary.BigEndian.Uint32(a[8:]))
	if h == len(a) {
		return a[13] == 0x10 && delta > 0 && binary.BigEndian.Uint16(a[14:]) != 0
	}
	return delta == 0 && bytes.Equal(a[h:], c[h:])
}

// gVisor can hold an endpoint lock while emitting ACKs, replies and
// retransmissions. Waiting for the relay here can prevent that same stack
// from processing incoming ACKs. Bound admission by packet AND byte counts.
func (b *BatchedTransport) sendExit(p []byte) error {
	q := b.exitQ
	q.mu.Lock()
	defer q.mu.Unlock()
	if !b.running.Load() {
		return ErrCarrierStuck
	}
	k, priority := q.classify(p)
	f := q.flows[k]
	if k[12] == 6 && f != nil {
		tail := &f.packets[len(f.packets)-1]
		if replaceExitTail(tail.data, p) {
			putBuf(tail.data)
			tail.data = p
			q.combined++
			return nil
		}
		// The sender can time out on the *first* unsent data segment
		// while later segments of that flow are also queued. Retain the
		// earlier copy (and timestamp order). Do not combine pure ACKs
		// across intervening packets or anything already sent to framing.
		if seg := exitSegment(p); seg != nil && int(seg[12]>>4)*4 < len(seg) {
			for _, earlier := range f.packets[:len(f.packets)-1] {
				if replaceExitTail(earlier.data, p) {
					putBuf(p)
					q.combined++
					return nil
				}
			}
		}
	}
	// Small TCP control, name resolution and short datagrams have headroom
	// even during simultaneous large replies. Keep a single ordered flow.
	short := priority > 0 && len(p) <= control.EnvelopeSize+512
	if q.count >= batchQueueDepth+exitShortSlots || (!short && q.regular >= batchQueueDepth) ||
		(b.budget > 0 && q.count > 0 && b.queuedBytes.Load()+int64(len(p)) > b.budget) {
		q.refused++
		return ErrQueueFull
	}
	if f == nil {
		f = &exitFlow{key: k}
		q.flows[k] = f
		q.ring = append(q.ring, f)
	}
	f.packets = append(f.packets, exitPacket{data: p, priority: priority, short: short, serial: q.opening[k].serial})
	q.count++
	if !short {
		q.regular++
	}
	b.queuedBytes.Add(int64(len(p)))
	b.wakeExit()
	return nil
}

func (b *BatchedTransport) removeExit(pkt exitPacket) {
	b.exitQ.count--
	if !pkt.short {
		b.exitQ.regular--
	}
	b.queuedBytes.Add(-int64(len(pkt.data)))
}

// Retire unsent packets only on a validated, matching reset. The original
// packet always goes to the TCP stack. No changes to packets already framed.
func (b *BatchedTransport) retireReset(raw []byte) {
	tcp := exitSegment(raw)
	if tcp == nil || tcp[13]&4 == 0 || tcp[13]&3 != 0 || len(tcp) != int(tcp[12]>>4)*4 {
		return
	}
	ip := raw[control.EnvelopeSize:]
	if network.IPChecksum(ip[:len(ip)-len(tcp)]) != 0 || network.TCPChecksum(tcp, [4]byte(ip[12:16]), [4]byte(ip[16:20])) != 0 {
		return
	}
	k := extractFlowKeyBytes(ip)
	copy(k[:4], ip[16:20])
	copy(k[4:8], ip[12:16])
	copy(k[8:10], tcp[2:4])
	copy(k[10:12], tcp[:2])
	q := b.exitQ
	q.mu.Lock()
	defer q.mu.Unlock()
	f := q.flows[k]
	if f == nil {
		return
	}
	last := f.packets[len(f.packets)-1].data
	ack := exitSegment(last)
	if ack == nil || ack[13]&16 == 0 || !bytes.Equal(ack[8:12], tcp[4:8]) ||
		!bytes.Equal(last[6:38], raw[38:70]) || !bytes.Equal(last[38:70], raw[6:38]) {
		return
	}
	for _, pkt := range f.packets {
		if len(pkt.data) < control.EnvelopeSize || !bytes.Equal(last[6:70], pkt.data[6:70]) {
			return
		}
	}
	for i, flow := range q.ring {
		if flow != f {
			continue
		}
		for _, pkt := range f.packets {
			b.removeExit(pkt)
			putBuf(pkt.data)
			q.retired++
		}
		delete(q.flows, k)
		delete(q.opening, k)
		q.remove(i)
		break
	}
}

func (q *exitFlowQueue) remove(i int) {
	copy(q.ring[i:], q.ring[i+1:])
	n := len(q.ring) - 1
	q.ring[n] = nil
	q.ring = q.ring[:n]
}

// Give control traffic a byte budget instead of making every small ACK
// compete one-for-one with full-size downloads. One interactive and one
// round-robin turn follow each control burst. Only flow heads can be sent.
func (b *BatchedTransport) takeExit() []byte {
	q := b.exitQ
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.ring) == 0 {
		return nil
	}
	pick := 0
	turn := q.turn % 4
	if turn != 3 {
		best := 0
		var newest uint64
		for i, f := range q.ring {
			pkt := f.packets[0]
			rank := pkt.priority
			var serial uint64
			if rank == 2 {
				if seg := exitSegment(pkt.data); seg != nil && seg[13]&2 != 0 {
					rank = 4
				}
				if binary.BigEndian.Uint16(f.key[8:10]) == 53 {
					rank = 3
					if turn == 1 {
						rank = 5
					}
				}
			}
			// Do not strand a new TLS response behind its own small
			// ACK when DNS and SYN replies are continuously arriving.
			// Keep the ACK in front of the data on the wire.
			if turn == 2 && rank == 2 && len(f.packets) > 1 && f.packets[1].priority == 1 {
				rank, serial = 5, f.packets[1].serial
			}
			if rank == 1 {
				serial = pkt.serial
				if turn == 2 {
					rank = 5
				}
				if serial == 0 && (turn == 2 || turn == 1 && q.shortBytes == 0) {
					rank = 6
				}
			}
			if rank > best || rank == best && serial > newest {
				best, pick, newest = rank, i, serial
			}
		}
	}
	f := q.ring[pick]
	pkt := f.packets[0]
	if turn == 1 && pkt.short && (pkt.priority == 2 || pkt.serial == 0) {
		q.shortBytes += len(pkt.data) + 2
	} else {
		q.shortBytes = 0
	}
	if q.shortBytes == 0 || q.shortBytes >= 1200 {
		q.turn++
		q.shortBytes = 0
	}
	f.packets[0] = exitPacket{}
	f.packets = f.packets[1:]
	q.remove(pick)
	if len(f.packets) == 0 {
		delete(q.flows, f.key)
	} else {
		q.ring = append(q.ring, f)
	}
	b.removeExit(pkt)
	if q.count > 0 {
		b.wakeExit()
	}
	return pkt.data
}

// ExitQueueStats is an aggregate snapshot from the pre-framing queue.
// It never includes addresses or packet data.
func (s *Session) ExitQueueStats() (depth int, queuedBytes int64, combined, retired, refused uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.links {
		b := l.batched
		if q := b.exitQ; q != nil {
			q.mu.Lock()
			depth += q.count
			queuedBytes += b.queuedBytes.Load()
			combined += q.combined
			retired += q.retired
			refused += q.refused
			q.mu.Unlock()
		}
	}
	return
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
