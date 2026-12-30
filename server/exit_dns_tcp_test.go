package tunnel

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func testDNSQuestion() dnsmessage.Message {
	return dnsmessage.Message{
		Header:    dnsmessage.Header{ID: 0x5321, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName("example.org."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
	}
}

func TestExitDNSReplySizeAndIdentity(t *testing.T) {
	q := testDNSQuestion()
	r := testDNSQuestion()
	r.Response = true
	for range 40 {
		r.Answers = append(r.Answers, dnsmessage.Resource{
			Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Class: dnsmessage.ClassINET, TTL: 10},
			Body:   &dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}},
		})
	}
	wire, err := r.Pack()
	if err != nil || len(wire) <= 512 || len(wire) > 1232 {
		t.Fatalf("invalid fixture %d: %v", len(wire), err)
	}
	short, err := fitDNSReply(&q, wire)
	var got dnsmessage.Message
	if err != nil || got.Unpack(short) != nil || !got.Truncated || got.ID != q.ID || len(got.Questions) != 1 || len(got.Answers) != 0 || len(short) > 512 {
		t.Fatalf("expected a short TC response: %v", err)
	}
	q.Additionals = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Type: dnsmessage.TypeOPT, Class: 1232}}}
	full, err := fitDNSReply(&q, wire)
	if err != nil || !bytes.Equal(full, wire) {
		t.Fatalf("EDNS reply altered: %v", err)
	}
	q.ID++
	if _, err := fitDNSReply(&q, wire); err == nil {
		t.Fatal("accepted wrong transaction")
	}
	q.ID--
	q.Questions[0].Type = dnsmessage.TypeAAAA
	if _, err := fitDNSReply(&q, wire); err == nil {
		t.Fatal("accepted wrong question")
	}
	if _, err := fitDNSReply(&q, wire[:5]); err == nil {
		t.Fatal("accepted incomplete response")
	}
}

func TestExitDNSTCPStrictProxyReturnsFailure(t *testing.T) {
	// No upstream proxy is configured. A strict exit must fail locally.
	t.Setenv("OPENFLUX_STRICT_PROXY", "1")
	old := exitUpstream.Swap(nil)
	defer exitUpstream.Store(old)
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_ = a.SetDeadline(time.Now().Add(2 * time.Second))
	var stats exitDNSStats
	go stats.serveTCP(b, "127.0.0.1:0")
	q := testDNSQuestion()
	wire, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Write(wire); err != nil {
		t.Fatal(err)
	}
	resp := make([]byte, len(wire))
	if _, err := io.ReadFull(a, resp); err != nil {
		t.Fatal(err)
	}
	var got dnsmessage.Message
	if got.Unpack(resp) != nil || !got.Response || got.ID != q.ID || got.RCode != dnsmessage.RCodeServerFailure {
		t.Fatal("missing SERVFAIL")
	}
	if stats.sent.Load() != 0 || stats.received.Load() != 0 || stats.failed.Load() != 1 {
		t.Fatal("local error counted as upstream traffic")
	}
}
