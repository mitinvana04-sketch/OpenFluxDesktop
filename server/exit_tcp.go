package tunnel

import (
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
)

// These are stream bytes accepted by the next socket, not end-to-end acknowledgements.
type exitTCPStats struct {
	connected, dialFailed, copyFailed, up, down, dns, udpLimited atomic.Uint64
}

type countedTCPWriter struct {
	io.Writer
	count    *atomic.Uint64
	progress *atomic.Uint64
}

func (w countedTCPWriter) Write(b []byte) (int, error) {
	n, err := w.Writer.Write(b)
	w.count.Add(uint64(n))
	w.progress.Add(uint64(n))
	return n, err
}

// EOF means only one direction finished. Propagate its FIN and leave the
// opposite stream open, bounding idle time for an abandoned half-open flow.
func (s *exitTCPStats) bridge(local, remote net.Conn, stop <-chan struct{}) {
	defer local.Close()
	defer remote.Close()
	done := make(chan error, 2)
	var progress atomic.Uint64
	pump := func(dst, src net.Conn, counter *atomic.Uint64) {
		_, err := io.CopyBuffer(countedTCPWriter{dst, counter, &progress}, src, make([]byte, 32*1024))
		if err == nil {
			if h, ok := dst.(interface{ CloseWrite() error }); ok {
				err = h.CloseWrite()
			}
		}
		done <- err
	}
	go pump(remote, local, &s.up)
	go pump(local, remote, &s.down)
	select {
	case <-stop:
		return
	case err := <-done:
		if err != nil {
			s.copyFailed.Add(1)
			return
		}
	}
	last := progress.Load()
	tick := time.NewTicker(90 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case err := <-done:
			if err != nil {
				s.copyFailed.Add(1)
			}
			return
		case <-tick.C:
			now := progress.Load()
			if now == last {
				s.copyFailed.Add(1)
				return
			}
			last = now
		}
	}
}

func exitSession(t transport.Transport) *transport.Session {
	if m, ok := t.(interface{ Session() *transport.Session }); ok {
		t = m.Session()
	}
	if s, ok := t.(*transport.Session); ok {
		return s
	}
	return nil
}

func pacedExit(t transport.Transport) bool { s := exitSession(t); return s != nil && s.PacedExit() }
