package tunnel

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"
)

// A client may send FIN after the request but still expect an entire reply.
func TestExitTCPHalfClose(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	deadline := time.Now().Add(5 * time.Second)
	old := exitUpstream.Swap(&upstreamDialer{d: localHTTPSDialer(ln.Addr().String())})
	defer exitUpstream.Store(old)
	request := []byte("request until EOF")
	reply := bytes.Repeat([]byte("reverse traffic"), 4096)
	sent := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			sent <- err
			return
		}
		defer c.Close()
		_ = c.SetDeadline(deadline)
		if in, err := io.ReadAll(c); err != nil || !bytes.Equal(in, request) {
			sent <- io.ErrUnexpectedEOF
			return
		}
		_, err = c.Write(reply)
		sent <- err
	}()
	a, b := newTransportPair()
	exit := NewTCPTunnelMode(b, true, ExitModeL4)
	defer exit.Close()
	client := NewTCPTunnelMode(a, false, ExitModeL4)
	defer client.Close()
	c, err := client.DialTCP("192.0.2.1:443")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(deadline)
	if _, err = c.Write(request); err != nil {
		t.Fatal(err)
	}
	if err = c.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || !bytes.Equal(got, reply) {
		t.Fatalf("after client FIN got %d of %d bytes: %v", len(got), len(reply), err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}
