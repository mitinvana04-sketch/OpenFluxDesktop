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
		"10.1.2.3+,1.1.1.1", "+10.1.2.3,1.1.1.1", "10.1.2.3+1.1.1.1,8.8.8.8",
		"10.1.2.3+192.168.3.2,192.168.3.2", "10.1.2.3,192.168.3.2,1.1.1.1",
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
		if got, viaTCP := exitDestination(addr); got != want || viaTCP != (addr == src) {
			t.Errorf("destination(%q) = %q, want %q", addr, got, want)
		}
	}
	if err := SetExitDNSMap("10.1.2.3+192.168.3.2,172.16.0.2", false); err != nil {
		t.Fatal(err)
	}
	if SetExitDNSMap("10.1.2.3+bad,172.16.0.1", true) == nil {
		t.Fatal("accepted invalid second IP")
	}
	for _, addr := range []string{src, "192.168.3.2:53", "192.168.3.2:443", "8.8.4.4:53", "192.168.3.4:53"} {
		want := addr
		if addr == src || addr == "192.168.3.2:53" {
			want = "172.16.0.2:53"
		}
		if got, viaTCP := exitDestination(addr); got != want || viaTCP {
			t.Errorf("after failed update %s became %s, TCP=%v", addr, got, viaTCP)
		}
	}
	if err := SetExitDNSMap("", false); err != nil {
		t.Fatal(err)
	}
	if got, viaTCP := exitDestination(src); got != src || viaTCP {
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
	for _, proto := range []string{"udp", "tcp", "udp-via-tcp", "yandex-udp", "yandex-tcp"} {
		t.Run(proto, func(t *testing.T) {
			dest := "10.1.2.3:53"
			if err := SetExitDNSMap("10.1.2.3+192.168.3.2,172.16.0.2", proto == "udp-via-tcp"); err != nil {
				t.Fatal(err)
			}
			if proto == "yandex-udp" || proto == "yandex-tcp" {
				oldResolver := net.DefaultResolver
				defer func() { net.DefaultResolver = oldResolver }()
				EnableYandexDNS()
				dest = "8.8.4.4:53"
				if proto == "yandex-udp" {
					proto = "udp-via-tcp"
				} else {
					proto = "tcp"
				}
			}
			// Only replace the target with the ephemeral local test port.
			useLocalTarget := func(addr string) {
				cfg := *exitDNS.Load()
				cfg.to = addr
				exitDNS.Store(&cfg)
			}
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
				useLocalTarget(s.LocalAddr().String())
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
				useLocalTarget(s.Addr().String())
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

// Alternate both destinations in one session, including a return to the
// original network. One resolver, no process restart or configuration swap.
func TestExitDNSNetworkChange(t *testing.T) {
	t.Setenv("OPENFLUX_STRICT_PROXY", "")
	t.Setenv("OPENFLUX_EXIT_SOCKS5", "")
	old := exitDNS.Load()
	t.Cleanup(func() { exitDNS.Store(old) })
	if err := SetExitDNSMap("10.1.2.3+192.168.3.2,172.16.0.2", true); err != nil {
		t.Fatal(err)
	}
	resolver, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.Close()
	cfg := *exitDNS.Load()
	cfg.to = resolver.Addr().String()
	exitDNS.Store(&cfg)
	deadline := time.Now().Add(5 * time.Second)
	endpoints := []string{"192.168.3.2:53", "10.1.2.3:53", "192.168.3.2:53"}
	go func() {
		for range endpoints {
			c, err := resolver.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(deadline)
			var prefix [2]byte
			if _, err := io.ReadFull(c, prefix[:]); err != nil {
				c.Close()
				return
			}
			buf := make([]byte, int(binary.BigEndian.Uint16(prefix[:])))
			if _, err := io.ReadFull(c, buf); err != nil || len(buf) < 12 {
				c.Close()
				return
			}
			buf[2], buf[3] = 0x81, 0x80
			_, _ = c.Write(append(prefix[:], buf...))
			c.Close()
		}
	}()
	a, b := newTransportPair()
	exit := NewTCPTunnelMode(b, true, ExitModeL4)
	defer exit.Close()
	client := NewTCPTunnelMode(a, false, ExitModeL4)
	defer client.Close()
	for i, addr := range endpoints {
		conn, err := client.DialUDP(addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(deadline)
		request := testDNSQuestion()
		request.ID += uint16(i)
		q, err := request.Pack()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(q); err != nil {
			t.Fatal(err)
		}
		data := make([]byte, 512)
		n, err := conn.Read(data)
		if err != nil {
			t.Fatalf("step %d %s: %v", i, addr, err)
		}
		q[2], q[3] = 0x81, 0x80
		if conn.RemoteAddr().String() != addr || !bytes.Equal(data[:n], q) {
			t.Fatalf("wrong reply for %s", addr)
		}
	}
	if exit.dnsUDP.sent.Load() != uint64(len(endpoints)) || exit.dnsUDP.failed.Load() != 0 {
		t.Fatal("one or more queries missed the mapping")
	}
}
