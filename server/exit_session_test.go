package transport

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/utils"
)

// A second instance can announce itself on the same carrier while the VPN
// is still moving user traffic. A keepalive alone must not hold the exit.
func TestExitProtectActive(t *testing.T) {
	client, exit, _, _ := linkedSessions(t, "direct")
	exit.ProtectActiveExit()
	var received atomic.Int32
	exit.Receive(func([]byte) { received.Add(1) })
	startPair(t, client, exit)

	send := func(want int32) {
		t.Helper()
		if err := client.Send(testIPv4(40, 6)); err != nil {
			t.Fatal(err)
		}
		eventually(t, "original client traffic", func() bool { return received.Load() == want })
	}
	send(1)
	exit.mu.Lock()
	link, peer := exit.links["direct"], exit.peer
	exit.mu.Unlock()
	other := [32]byte{1}
	initial := hello(t, other, [32]byte{})
	for i := 0; i < 3; i++ {
		exit.receive(link, initial)
	}
	exit.mu.Lock()
	protected := exit.peer == peer && exit.candidate == nil && !exit.lastIPv4.IsZero()
	exit.mu.Unlock()
	if !protected {
		t.Fatal("an offer was issued despite active IPv4 traffic")
	}
	send(2)

	// Advance just the data clock, leaving the link's keepalive recent.
	exit.mu.Lock()
	exit.lastIPv4 = time.Now().Add(-6 * time.Second)
	exit.mu.Unlock()
	exit.receive(link, initial)
	exit.mu.Lock()
	candidate := exit.candidate
	unchanged := exit.peer == peer
	exit.mu.Unlock()
	if candidate == nil || !unchanged {
		t.Fatal("idle exit must offer a new handshake and wait for confirmation")
	}
	// Traffic in flight after an offer must not strand the restarting peer.
	send(3)
	exit.receive(link, hello(t, other, candidate.local))
	exit.mu.Lock()
	defer exit.mu.Unlock()
	if exit.peer != other || !exit.lastIPv4.IsZero() {
		t.Fatal("confirmed replacement did not start with a clean data clock")
	}
}

// A context can contain the full private document URL. Normal session
// diagnostics must still work without printing either profile value.
func TestExitProtectActiveLogPrivacy(t *testing.T) {
	var seen, leaked atomic.Bool
	utils.SetLogSink(func(line string) {
		if strings.Contains(line, "context #1") {
			seen.Store(true)
		}
		if strings.Contains(line, "example.invalid") {
			leaked.Store(true)
		}
	})
	defer utils.SetLogSink(nil)
	// Diagnostics are throttled per side, so isolate repeated runs.
	r := &keyRing{keyStore: &keyStore{side: t.Name() + time.Now().String(), exit: true, keys: []*contextKeys{
		{context: "https://example.invalid/private-profile"},
		{context: "https://example.invalid/alternate-profile"},
	}}}
	r.adopt(1, true)
	if !seen.Load() || leaked.Load() {
		t.Fatal("expected a context index without profile URLs")
	}
}
