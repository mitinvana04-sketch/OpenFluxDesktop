package tunnel

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func TestExitDNSMap(t *testing.T) {
	old := exitDNS.Load()
	t.Cleanup(func() { exitDNS.Store(old) })
	for _, s := range []string{
		"missing", "8.8.8.8,1.1.1.1", "10.1.2.3,dns.example", "10.1.2.3,::1",
		"10.1.2.3,0.0.0.0", "10.1.2.3,10.1.2.3", "10.1.2.3,1.1.1.1:54",
	} {
		if SetExitDNSMap(s, false) == nil {
			t.Errorf("accepted invalid mapping %q", s)
		}
	}
	if SetExitDNSMap("", true) == nil {
		t.Fatal("enabled TCP without a mapping")
	}
	const src = "10.1.2.3:53"
	if err := SetExitDNSMap("10.1.2.3,192.168.1.1", true); err != nil {
		t.Fatal(err)
	}
	if !exitDNS.Load().viaTCP {
		t.Fatal("TCP option lost")
	}
	for addr, want := range map[string]string{
		src: "192.168.1.1:53", "10.1.2.3:853": "10.1.2.3:853",
		"10.1.2.3:443": "10.1.2.3:443", "10.1.2.4:53": "10.1.2.4:53",
		"1.1.1.1:53": "1.1.1.1:53",
	} {
		if got := exitDestination(addr); got != want {
			t.Errorf("destination(%q) = %q, want %q", addr, got, want)
		}
	}
	if err := SetExitDNSMap("", false); err != nil || exitDestination(src) != src {
		t.Fatal("disabled map changed the destination")
	}
}

// Exercise both gVisor endpoints without a real DNS service or privileged port.
// The client must see a response from the original resolver, not the test server.
func TestExitDNSRoundTrip(t *testing.T) {
	t.Setenv("OPENFLUX_STRICT_PROXY", "")
	t.Setenv("OPENFLUX_EXIT_SOCKS5", "")
	old := exitDNS.Load()
	t.Cleanup(func() { exitDNS.Store(old) })
	for _, proto := range []string{"udp", "tcp", "udp-via-tcp"} {
		t.Run(proto, func(t *testing.T) {
			const dest = "10.1.2.3:53"
			// A query for example.org and a response with the same ID.
			q := []byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03org\x00\x00\x01\x00\x01")
			r := bytes.Clone(q)
			r[2], r[3], r[7] = 0x81, 0x80, 1
			r = append(r, []byte("\xc0\x0c\x00\x01\x00\x01\x00\x00\x00\x3c\x00\x04\xc0\x00\x02\x01")...)
			deadline := time.Now().Add(5 * time.Second)
			a, b := newTransportPair()
			exit := NewTCPTunnelMode(b, true, ExitModeL4)
			defer exit.Close()
			client := NewTCPTunnelMode(a, false, ExitModeL4)
			defer client.Close()
			dial := client.DialUDP
			if proto == "udp" {
				s, err := net.ListenPacket("udp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				exitDNS.Store(&exitDNSMap{from: dest, to: s.LocalAddr().String()})
				go func() {
					buf := make([]byte, 512)
					n, addr, err := s.ReadFrom(buf)
					if err == nil && bytes.Equal(buf[:n], q) {
						_, _ = s.WriteTo(r, addr)
					}
				}()
			} else {
				wireQ := append(binary.BigEndian.AppendUint16(nil, uint16(len(q))), q...)
				wireR := append(binary.BigEndian.AppendUint16(nil, uint16(len(r))), r...)
				if proto == "tcp" {
					dial = client.DialTCP
					q, r = wireQ, wireR
				}
				s, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				exitDNS.Store(&exitDNSMap{from: dest, to: s.Addr().String(), viaTCP: proto == "udp-via-tcp"})
				go func() {
					c, err := s.Accept()
					if err != nil {
						return
					}
					defer c.Close()
					_ = c.SetDeadline(deadline)
					buf := make([]byte, len(wireQ))
					if _, err := io.ReadFull(c, buf); err == nil && bytes.Equal(buf, wireQ) {
						_, _ = c.Write(wireR[:1])
						_, _ = c.Write(wireR[1:])
					}
				}()
			}
			conn, err := dial(dest)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if got := conn.RemoteAddr().String(); got != dest {
				t.Fatalf("unexpected peer %s", got)
			}
			_ = conn.SetDeadline(deadline)
			if _, err := conn.Write(q); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(r))
			if _, err := io.ReadFull(conn, got); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, r) {
				t.Fatal("altered DNS response")
			}
			if proto != "tcp" {
				// The client may read the packet before the write returns.
				for (exit.dnsUDP.sent.Load() == 0 || exit.dnsUDP.received.Load() == 0) && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if exit.dnsUDP.sent.Load() != 1 || exit.dnsUDP.received.Load() != 1 {
					t.Fatalf("expected one datagram each way, sent=%d replies=%d", exit.dnsUDP.sent.Load(), exit.dnsUDP.received.Load())
				}
			} else if exit.dnsUDP.sent.Load() != 0 || exit.dnsUDP.received.Load() != 0 {
				t.Fatal("TCP changed UDP counters")
			}
			if exit.tunnelEP.packetIn.Load() == 0 || exit.tunnelEP.packetOut.Load() == 0 {
				t.Fatal("missing packet counters")
			}
		})
	}
}
