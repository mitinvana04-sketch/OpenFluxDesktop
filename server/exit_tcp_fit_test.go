package tunnel

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/p1neappleXpress/OpenFlux/network"
)

func TestExitTCPFitWebMSS(t *testing.T) {
	syn := func(port, win, mss uint16, shift byte) []byte {
		p := make([]byte, 48)
		p[0], p[3], p[8], p[9] = 0x45, 48, 64, 6
		copy(p[12:20], []byte{10, 10, 10, 2, 192, 0, 2, 1})
		binary.BigEndian.PutUint16(p[10:], network.IPChecksum(p[:20]))
		binary.BigEndian.PutUint16(p[20:], 44444)
		binary.BigEndian.PutUint16(p[22:], port)
		p[32], p[33] = 0x70, 2
		binary.BigEndian.PutUint16(p[34:], win)
		copy(p[40:], []byte{2, 4, 0, 0, 1, 3, 3, shift})
		binary.BigEndian.PutUint16(p[42:], mss)
		binary.BigEndian.PutUint16(p[36:], network.TCPChecksum(p[20:], [4]byte(p[12:16]), [4]byte(p[16:20])))
		return p
	}
	for _, port := range []uint16{443, 80} {
		p := syn(port, 3600, 1460, 11)
		got := fitWebMSS(p)
		if !bytes.Equal(got, syn(port, 3600, 1024, 11)) || !bytes.Equal(p, syn(port, 3600, 1460, 11)) {
			t.Fatal("wrong fit, invalid checksums or changed caller's SYN")
		}
	}
	bad := syn(443, 3600, 1460, 11)
	bad[36] ^= 1
	badIP := syn(443, 3600, 1460, 11)
	badIP[10] ^= 1
	for _, p := range [][]byte{nil, bad[:12], bad, badIP, syn(443, 65535, 1460, 11), syn(53, 3600, 1460, 11), syn(443, 3600, 880, 11), syn(443, 3600, 1460, 0), syn(443, 1024, 1460, 11)} {
		if fitWebMSS(p) != nil {
			t.Error("unexpected change to unrelated, invalid or smaller packet")
		}
	}
}
