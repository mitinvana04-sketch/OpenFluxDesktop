package tunnel

import (
	"encoding/binary"
	"testing"
)

func TestExitTCPWebReceipt(t *testing.T) {
	var w webStats
	pkt := func(fromPhone bool, flags byte, seq, ack uint32, body int) {
		p := make([]byte, 40+body)
		p[0], p[9], p[32], p[33] = 0x45, 6, 0x50, flags
		binary.BigEndian.PutUint16(p[2:], uint16(len(p)))
		a, b := uint16(40123), uint16(443)
		if !fromPhone {
			a, b = b, a
			p[12], p[16] = 1, 2
		} else {
			p[12], p[16] = 2, 1
		}
		binary.BigEndian.PutUint16(p[20:], a)
		binary.BigEndian.PutUint16(p[22:], b)
		binary.BigEndian.PutUint32(p[24:], seq)
		binary.BigEndian.PutUint32(p[28:], ack)
		w.observe(p, fromPhone)
	}
	pkt(true, 2, 60, 0, 0)
	pkt(false, 18, 0xfffffff0, 61, 0)
	pkt(false, 16, 0xfffffff1, 61, 32)
	pkt(false, 16, 0xfffffff1, 61, 32)
	pkt(true, 16, 61, 0xfffffff1, 0)
	if w.acked.Load() != 0 || w.sent.Load() != 1 {
		t.Fatal("premature or repeated receipt")
	}
	pkt(true, 16, 61, 17, 0)
	pkt(true, 16, 61, 17, 0)
	if w.acked.Load() != 1 || len(w.flows) != 0 {
		t.Fatal("missing or repeated acknowledgement")
	}
	pkt(true, 2, 60, 0, 0)
	pkt(true, 4, 0, 0, 0)
	if w.resets.Load() != 1 || len(w.flows) != 0 {
		t.Fatal("reset did not release flow")
	}
}
