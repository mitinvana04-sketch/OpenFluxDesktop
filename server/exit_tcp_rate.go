package tunnel

import (
	"encoding/binary"
	"sync/atomic"

	"github.com/p1neappleXpress/OpenFlux/network"
	"github.com/p1neappleXpress/OpenFlux/tunnel/l3"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
)

const (
	exitBaseFlight   = 3600
	exitBusyFlight   = 7200
	exitLargeWriters = 4
)

// Let a few large responses fill a larger HTTP group. Do not assign
// the larger buffer to every idle socket or to every background download.
type exitWebConn struct {
	*gonet.TCPConn
	opts  *tcpip.SocketOptions
	slots *atomic.Int32
}

func (c *exitWebConn) Write(data []byte) (int, error) {
	if len(data) < exitBaseFlight {
		return c.TCPConn.Write(data)
	}
	if c.slots.Add(1) > exitLargeWriters {
		c.slots.Add(-1)
		return c.TCPConn.Write(data)
	}
	defer c.slots.Add(-1)
	c.opts.SetSendBufferSize(exitBusyFlight, true)
	defer c.opts.SetSendBufferSize(exitBaseFlight, true)
	return c.TCPConn.Write(data)
}

// Some clients cap the initial receive window to a few KiB. Rounding
// down to the negotiated scale can leave room for just one full segment
// per relay round trip. Fit whole segments to that conservative estimate.
// Return a private copy only if MSS changes. Never rewrite the receive
// window or other TCP options, and never repair an invalid checksum.
func fitWebMSS(p []byte) []byte {
	if len(p) < 44 || p[0] != 0x45 || p[9] != 6 || int(binary.BigEndian.Uint16(p[2:])) != len(p) || binary.BigEndian.Uint16(p[6:])&0x3fff != 0 {
		return nil
	}
	seg := p[20:]
	port := binary.BigEndian.Uint16(seg[2:])
	if (port != 80 && port != 443) || seg[13]&0x3f != 2 || int(seg[12]>>4)*4 != len(seg) {
		return nil
	}
	window := int(binary.BigEndian.Uint16(seg[14:]))
	if window < 1800 || window > 4096 || network.IPChecksum(p[:20]) != 0 || network.TCPChecksum(seg, [4]byte(p[12:16]), [4]byte(p[16:20])) != 0 {
		return nil
	}
	scale := header.ParseSynOptions(seg[20:], false).WS
	if scale > 0 {
		window = window >> scale << scale
	}
	if window < 1800 {
		return nil
	}
	// With the 1280-byte carrier MTU this stack sends up to 1200
	// data bytes per segment with timestamps and SACK enabled.
	count := (window + 1199) / 1200
	mss := window / count
	if mss >= 1200 {
		return nil
	}
	out := append([]byte(nil), p...)
	if l3.ClampSynMSS(out, func() int { return mss }) {
		return out
	}
	return nil
}
