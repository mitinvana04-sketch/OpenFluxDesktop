//go:build exitrelaytest

package yandex

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// Only the opt-in tunnel test builds this adapter. Run the normal exit
// queue, serializer and worker, replacing the HTTP round trip with a pipe.
func (t *YandexVolgaTransport) LocalLossRelay(deliver func([]byte) error) (func([]byte) error, func(), *VolgaStats) {
	return t.localTestRelay(deliver, true)
}

// LocalCleanRelay runs the actual HTTP sender with a loopback receiver.
func (t *YandexVolgaTransport) LocalCleanRelay(deliver func([]byte) error) (func([]byte) error, func(), *VolgaStats) {
	return t.localTestRelay(deliver, false)
}

func (t *YandexVolgaTransport) localTestRelay(deliver func([]byte) error, faults bool) (func([]byte) error, func(), *VolgaStats) {
	t.auth.Store(&volgaAuth{Token: "test", RequestPath: "test"})
	r := newRelayClient(&t.auth, t.config, t.stats)
	r.httpClient = &http.Client{Transport: &lossRelay{deliver: deliver, faults: faults}}
	r.Start()
	return r.Send, r.Stop, t.stats
}

// One worker. Refuse oversized bodies, impose one pause, then lose one
// data POST so TCP must recover without an HTTP replay.
type lossRelay struct {
	faults         bool
	deliver        func([]byte) error
	posts          int
	lost, rejected bool
}

func (l *lossRelay) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	l.posts++
	if l.faults && l.posts == 4 {
		return &http.Response{StatusCode: 429, Header: http.Header{"Retry-After": {"2"}}, Body: http.NoBody}, nil
	}
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	var post struct {
		Message struct{ Bundle []json.RawMessage }
	}
	if err := json.Unmarshal(raw, &post); err != nil {
		return nil, err
	}
	if len(post.Message.Bundle) < 3 {
		return nil, errors.New("missing relay payload")
	}
	var blob []byte
	if err := json.Unmarshal(post.Message.Bundle[2], &blob); err != nil {
		return nil, err
	}
	records := decodeBatch(blob)
	// The smaller client window sometimes keeps every body below 4096
	// bytes. Inject one explicit 413 on the first multi-record batch as
	// well, so the split path never depends on scheduler timing.
	if l.faults && (len(raw) > 4096 || (!l.rejected && len(records) > 1)) {
		l.rejected = true
		return &http.Response{StatusCode: 413, Body: http.NoBody}, nil
	}
	if l.faults && !l.lost && l.posts >= 9 && len(blob) > 1024 {
		l.lost = true
		return nil, io.ErrUnexpectedEOF
	}
	for _, p := range records {
		if err := l.deliver(p); err != nil {
			return nil, err
		}
	}
	return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
}
