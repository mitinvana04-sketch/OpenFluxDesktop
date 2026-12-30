package transport

import (
	"encoding/binary"
	"testing"
	"testing/synctest"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport/control"
)

func exitTestPacket(port, peer uint16, flags byte, seq uint32, size int) []byte {
	buf := make([]byte, control.EnvelopeSize+40+size)
	buf[4] = byte(control.KindIPv4)
	p := buf[control.EnvelopeSize:]
	p[0], p[9] = 0x45, 6
	binary.BigEndian.PutUint16(p[2:], uint16(len(p)))
	binary.BigEndian.PutUint16(p[20:], port)
	binary.BigEndian.PutUint16(p[22:], peer)
	binary.BigEndian.PutUint32(p[24:], seq)
	p[32], p[33] = 5<<4, flags
	return buf
}

func TestVolgaExitScheduling(t *testing.T) {
	b := NewBatchedTransport(nil)
	b.initExitQueue()
	b.running.Store(true)
	send := func(p []byte) {
		t.Helper()
		if err := b.SendOwned(p); err != nil {
			t.Fatal(err)
		}
	}
	take := func() []byte {
		t.Helper()
		select {
		case <-b.exitReady:
			return b.takeExit()
		default:
			t.Fatal("no packet")
			return nil
		}
	}
	// Preserve the old connection's packet order, even when it has a FIN
	// behind its data, while leaving room for DNS and a new connection.
	send(exitTestPacket(443, 1, 18, 900, 0))
	take()
	for i := range 6 {
		send(exitTestPacket(443, 1, 16, 901+uint32(i)*1200, 1200))
	}
	send(exitTestPacket(443, 1, 17, 8101, 0))
	send(exitTestPacket(443, 2, 18, 150, 0))
	send(exitTestPacket(443, 2, 16, 151, 800))
	dns := exitTestPacket(53, 3, 0, 0, 100)
	dns[control.EnvelopeSize+9] = 17
	send(dns)
	var old, new int
	for i := range 10 {
		pkt := take()[control.EnvelopeSize:]
		switch binary.BigEndian.Uint16(pkt[22:]) {
		case 1:
			if binary.BigEndian.Uint32(pkt[24:]) != 901+uint32(old)*1200 || old == 0 && i > 3 {
				t.Fatal("out of order or starved")
			}
			old++
		case 2:
			if i > 4 || binary.BigEndian.Uint32(pkt[24:]) != 150+uint32(new) {
				t.Fatal("web startup behind bulk or reordered")
			}
			new++
		case 3:
			if i > 3 {
				t.Fatal("DNS delayed")
			}
		}
	}
	if old != 7 || new != 2 || len(b.exitQ.flows) != 0 || b.queuedBytes.Load() != 0 {
		t.Fatal("queue accounting")
	}
}

func TestVolgaExitQueueBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := NewBatchedTransport(nil)
		b.initExitQueue()
		b.running.Store(true)
		for range cap(b.exitReady) {
			if err := b.SendOwned(exitTestPacket(80, 1, 16, 1, 5)); err != nil {
				t.Fatal(err)
			}
		}
		before := b.queuedBytes.Load()
		start := time.Now()
		if b.SendOwned(exitTestPacket(80, 1, 16, 1, 5)) == nil || time.Since(start) != b.stuckAfter {
			t.Fatal("unbounded wait")
		}
		done := make(chan error, 1)
		go func() { done <- b.SendOwned(exitTestPacket(80, 1, 16, 1, 5)) }()
		synctest.Wait()
		close(b.stopCh)
		if <-done == nil || b.queuedBytes.Load() != before {
			t.Fatal("shutdown or reservation leak")
		}
	})
}

func TestVolgaExitCallUnderLoad(t *testing.T) {
	b := NewBatchedTransport(nil)
	b.initExitQueue()
	b.running.Store(true)
	send := func(p []byte) {
		if e := b.SendOwned(p); e != nil {
			t.Fatal(e)
		}
	}
	send(exitTestPacket(443, 301, 18, 321, 0))
	<-b.exitReady
	b.takeExit()
	for i := range 5 {
		send(exitTestPacket(443, 301, 16, 322+uint32(i)*1000, 1000))
		send(exitTestPacket(443, uint16(400+i), 18, 420, 0))
	}
	voice := exitTestPacket(12345, 21, 0, 0, 160)
	voice[control.EnvelopeSize+9] = 17
	send(voice)
	for range 4 {
		<-b.exitReady
		if b.takeExit()[control.EnvelopeSize+9] == 17 {
			return
		}
	}
	t.Fatal("short datagram stranded behind TCP flows")
}

// A second TLS request can arrive after the initial flight has lost its
// priority. Pure client ACKs do not advance the reverse ACK number.
func TestVolgaExitReuse(t *testing.T) {
	b := NewBatchedTransport(nil)
	b.initExitQueue()
	q := b.exitQ
	check := func(seq, ack uint32, flags byte, size, want int) {
		t.Helper()
		p := exitTestPacket(443, 31, flags, seq, size)
		binary.BigEndian.PutUint32(p[control.EnvelopeSize+28:], ack)
		_, got := q.classify(p)
		if got != want {
			t.Fatalf("seq=%d ack=%d flags=%x priority=%d want %d", seq, ack, flags, got, want)
		}
	}
	const nearWrap = 0xfffffff0
	check(nearWrap, nearWrap, 18, 0, 2)
	check(1, nearWrap, 16, 500, 1)
	check(6190, nearWrap, 16, 200, 0)
	check(6390, 18, 16, 0, 2)
	check(6390, 18, 16, 800, 1)
	check(14300, 18, 16, 800, 1)
	check(6390+24*1024, 18, 16, 900, 0)
	check(32000, 17, 16, 800, 0)
	check(33000, 100, 16, 800, 1)
	check(33800, 100, 17, 0, 2)
	if len(q.opening) != 0 {
		t.Fatal("FIN leaked classifier state")
	}
}
