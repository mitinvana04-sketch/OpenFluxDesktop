package tunnel

import (
	"fmt"
	"net/netip"
	"strings"
	"sync/atomic"

	"github.com/p1neappleXpress/OpenFlux/utils"
)

// Like the exit upstream, this is local process configuration. It never
// travels in a profile, and the peer cannot choose a replacement resolver.
type exitDNSMap struct {
	from, to string
	viaTCP   bool
}

// Count mapped UDP questions sent upstream and replies passed back to the
// tunnel. Locally generated failures do not count as upstream replies.
type exitDNSStats struct {
	sent, received, failed, truncated atomic.Uint64
}

var exitDNS atomic.Pointer[exitDNSMap]

// SetExitDNSMap replaces one private resolver at the L4 dial boundary.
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
	from, err := netip.ParseAddr(src)
	if !ok || err != nil || !from.Is4() || !from.IsPrivate() {
		return fmt.Errorf("expected PRIVATE_IPV4,RESOLVER_IPV4")
	}
	to, err := netip.ParseAddr(dst)
	if err != nil || !to.Is4() || !to.IsGlobalUnicast() || from == to {
		return fmt.Errorf("resolver must be a different unicast IPv4 address")
	}
	exitDNS.Store(&exitDNSMap{from: from.String() + ":53", to: to.String() + ":53", viaTCP: viaTCP})
	return nil
}

func exitDestination(dest string) string {
	if m := exitDNS.Load(); m != nil && dest == m.from {
		utils.Debugf("[EXIT-DNS] %s -> %s", dest, m.to)
		return m.to
	}
	return dest
}
