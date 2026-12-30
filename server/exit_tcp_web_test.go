package tunnel

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"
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
	pkt(false, 16, 17, 61, 512)
	pkt(false, 16, 17, 61, 512)
	pkt(true, 16, 61, 129, 0)
	pkt(true, 16, 61, 129, 0)
	pkt(true, 16, 61, 17, 0)
	if w.acked.Load() != 1 || w.ackBytes.Load() != 144 {
		t.Fatal("incorrect partial/duplicate acknowledgement")
	}
	pkt(false, 17, 529, 61, 0)
	pkt(true, 16, 61, 530, 0)
	if w.acked.Load() != 1 || w.ackBytes.Load() != 544 || len(w.flows) != 0 {
		t.Fatal("incorrect final acknowledgement or FIN leak")
	}
	pkt(true, 2, 60, 0, 0)
	pkt(true, 4, 0, 0, 0)
	if w.resets.Load() != 1 || len(w.flows) != 0 {
		t.Fatal("reset did not release flow")
	}
}

// A real UDP socket on the simulated phone must receive an explicit error
// instead of waiting for a silent timeout. Both ends run through Session.
func TestExitTCPWebFallback(t *testing.T) {
	old := exitTCPWeb.Load()
	t.Cleanup(func() { exitTCPWeb.Store(old) })
	EnableExitTCPWeb()
	client, exit := webPair(t, nil)
	refusal := make(chan struct{}, 1)
	client.transport.Receive(func(data []byte) {
		client.tunnelEP.InjectInbound(data)
		if len(data) >= 28 && data[9] == 1 && data[20] == 3 && data[21] == 3 {
			select {
			case refusal <- struct{}{}:
			default:
			}
		}
	})
	c, err := client.DialUDP("192.0.2.1:443")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(make([]byte, 1200)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-refusal:
	case <-time.After(time.Second):
		t.Fatal("no ICMP Port Unreachable through Session")
	}
	_, err = c.Read(make([]byte, 10))
	if err == nil || !strings.Contains(err.Error(), "refused") || exit.udpFlows.Load() != 0 {
		t.Fatalf("expected UDP rejection, got %v, flows=%d", err, exit.udpFlows.Load())
	}
	t.Logf("UDP/443: %v", err)
}
