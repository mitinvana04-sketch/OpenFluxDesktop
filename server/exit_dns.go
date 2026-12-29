package tunnel

import (
	"fmt"
	"net/netip"
	"strings"
	"sync/atomic"
	"time"

	"github.com/p1neappleXpress/OpenFlux/utils"
)

// Like the exit upstream, this is local process configuration. It never
// travels in a profile, and the peer cannot choose a replacement resolver.
type exitDNSMap struct {
	all    bool
	from   map[string]bool
	to     string
	viaTCP bool
}

// Count mapped UDP questions sent upstream and replies passed back to the
// tunnel. Locally generated failures do not count as upstream replies.
type exitDNSStats struct {
	sent, received, failed, truncated atomic.Uint64
}

var exitDNS atomic.Pointer[exitDNSMap]

// SetExitDNSMap replaces explicitly listed private resolvers at the L4 dial boundary.
// Preserve the original gVisor endpoints, including the reply source.
// Limit both endpoints to DNS port 53. Never resolve a hostname here.
func SetExitDNSMap(spec string, viaTCP bool) error {
	if spec == "" {
		if viaTCP {
			return fmt.Errorf("TCP requires a DNS mapping")
		}
		exitDNS.Store(nil)
		return nil
	}
	src, dst, ok := strings.Cut(spec, ",")
	if !ok {
		return fmt.Errorf("expected PRIVATE_IPV4[+PRIVATE_IPV4...],RESOLVER_IPV4")
	}
	to, err := netip.ParseAddr(dst)
	if err != nil || !to.Is4() || !to.IsGlobalUnicast() {
		return fmt.Errorf("resolver must be a unicast IPv4 address")
	}
	// Validate the full list before publishing. Never change it in place:
	// active connections may still reference an earlier configuration.
	m := &exitDNSMap{from: make(map[string]bool), to: to.String() + ":53", viaTCP: viaTCP}
	for _, ip := range strings.Split(src, "+") {
		from, err := netip.ParseAddr(ip)
		if err != nil || !from.Is4() || !from.IsPrivate() || from == to {
			return fmt.Errorf("each DNS source must be a private IPv4 address different from the resolver")
		}
		m.from[from.String()+":53"] = true
	}
	exitDNS.Store(m)
	return nil
}

// exitDestination uses one configuration snapshot for both the endpoint
// and the decision to proxy an incoming UDP question over TCP.
func exitDestination(dest string) (target string, viaTCP bool) {
	m := exitDNS.Load()
	if m == nil || !strings.HasSuffix(dest, ":53") {
		return dest, false
	}
	if m.all {
		ep, err := netip.ParseAddrPort(dest)
		if err == nil && ep.Addr().Is4() && ep.Port() == 53 {
			return m.to, true
		}
		return dest, false
	}
	if m.from[dest] {
		utils.Debugf("[EXIT-DNS] %s -> %s", dest, m.to)
		return m.to, m.viaTCP
	}
	if ep, err := netip.ParseAddrPort(dest); err == nil && ep.Addr().Is4() && ep.Addr().IsPrivate() && utils.Throttled("exit.unmapped-dns", 30*time.Second) {
		utils.Infof("[EXIT-DNS] unmapped private resolver %s, check --exit-dns-map", dest)
	}
	return dest, false
}
