package tunnel

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/p1neappleXpress/OpenFlux/utils"
	"golang.org/x/net/dns/dnsmessage"
)

// serveTCP handles only the operator's mapped DNS endpoint. A short idle
// timeout releases the shared UDP flow slots used by one-shot DNS clients.
func (s *exitDNSStats) serveTCP(local net.Conn, target string) {
	buf := make([]byte, 4097)
	for {
		_ = local.SetReadDeadline(time.Now().Add(8 * time.Second))
		n, err := local.Read(buf)
		if err != nil {
			return
		}
		var q dnsmessage.Message
		if n > 4096 || q.Unpack(buf[:n]) != nil || q.Response || q.OpCode != 0 || len(q.Questions) != 1 {
			s.failed.Add(1)
			continue
		}
		answer, err := s.exchangeTCP(target, buf[:n])
		if err == nil {
			answer, err = fitDNSReply(&q, answer)
		}
		success := err == nil
		if !success {
			s.failed.Add(1)
			if utils.Throttled("exit.dns.tcp", 5*time.Second) {
				utils.Debugf("[EXIT-DNS] upstream TCP failed: %v", err)
			}
			// End the client's wait explicitly. Do not send the question to any
			// resolver other than the one the operator selected.
			failure := dnsmessage.Message{Header: dnsmessage.Header{
				ID: q.ID, Response: true, RecursionDesired: q.RecursionDesired, RCode: dnsmessage.RCodeServerFailure,
			}, Questions: q.Questions}
			answer, err = failure.Pack()
			if err != nil {
				continue
			}
		}
		_ = local.SetWriteDeadline(time.Now().Add(time.Second))
		if _, err := local.Write(answer); err != nil {
			if success {
				s.failed.Add(1)
			}
			return
		}
		if success {
			if answer[2]&0x02 != 0 {
				s.truncated.Add(1)
			}
			s.received.Add(1)
		}
	}
}

// One length-prefixed query per connection. The existing upstream proxy
// policy applies to this TCP dial too. Do not log names or DNS payloads.
func (s *exitDNSStats) exchangeTCP(target string, query []byte) ([]byte, error) {
	const budget = 3 * time.Second
	deadline := time.Now().Add(budget)
	c, err := dialExitTCPTimeout(target, budget)
	if err != nil {
		return nil, errors.New("connect")
	}
	defer c.Close()
	if err := c.SetDeadline(deadline); err != nil {
		return nil, errors.New("set deadline")
	}
	msg := binary.BigEndian.AppendUint16(make([]byte, 0, len(query)+2), uint16(len(query)))
	msg = append(msg, query...)
	if n, err := c.Write(msg); err != nil || n != len(msg) {
		return nil, errors.New("send question")
	}
	s.sent.Add(1)
	var prefix [2]byte
	if _, err := io.ReadFull(c, prefix[:]); err != nil {
		return nil, errors.New("read length")
	}
	n := int(binary.BigEndian.Uint16(prefix[:]))
	if n < 12 {
		return nil, errors.New("short response")
	}
	ans := make([]byte, n)
	if _, err := io.ReadFull(c, ans); err != nil {
		return nil, errors.New("read response")
	}
	return ans, nil
}

// Preserve the original wire bytes when they fit. On an oversized reply,
// set TC so the client can use the existing mapped TCP/53 path.
func fitDNSReply(q *dnsmessage.Message, raw []byte) ([]byte, error) {
	var r dnsmessage.Message
	if r.Unpack(raw) != nil || !r.Response || r.ID != q.ID || r.OpCode != q.OpCode || len(r.Questions) != 1 {
		return nil, errors.New("invalid response header")
	}
	a, b := q.Questions[0], r.Questions[0]
	if a.Type != b.Type || a.Class != b.Class || !strings.EqualFold(a.Name.String(), b.Name.String()) {
		return nil, errors.New("question mismatch")
	}
	limit := 512
	for _, extra := range q.Additionals {
		if extra.Header.Type == dnsmessage.TypeOPT {
			limit = min(1232, max(512, int(extra.Header.Class)))
			break
		}
	}
	if len(raw) <= limit {
		return raw, nil
	}
	short := dnsmessage.Message{Header: r.Header, Questions: q.Questions}
	short.Truncated = true
	short.AuthenticData = false
	return short.Pack()
}
