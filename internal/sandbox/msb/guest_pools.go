package msb

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
)

// The runtime derives each sandbox's guest address from a pool and the sandbox
// slot. These are microsandbox's own defaults; the launcher passes a pool only to
// move the guest off an address the host already holds.
const (
	defaultGuestIPv4Pool = "172.16.0.0/12"
	defaultGuestIPv6Pool = "fd42:6d73:62::/48"
)

// guestIPv4PoolCandidates lists the pools in preference order. The runtime's
// default comes first so a host with no collision keeps microsandbox's addresses;
// the private blocks after it each hold their own /30s, so a host address rules
// out only one candidate.
var guestIPv4PoolCandidates = func() []netip.Prefix {
	candidates := []netip.Prefix{netip.MustParsePrefix(defaultGuestIPv4Pool)}
	for block := range 16 {
		candidates = append(candidates, netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(block * 16), 0, 0}), 12))
	}
	return append(candidates, netip.MustParsePrefix("192.168.0.0/16"))
}()

// guestIPv6PoolCandidates lists unique-local /48s in preference order, starting
// with the runtime's default.
var guestIPv6PoolCandidates = func() []netip.Prefix {
	candidates := make([]netip.Prefix, 0, 16)
	for thirdHextet := 0x62; thirdHextet < 0x72; thirdHextet++ {
		candidates = append(candidates, netip.PrefixFrom(
			netip.AddrFrom16([16]byte{0xfd, 0x42, 0x6d, 0x73, 0x00, byte(thirdHextet)}), 48))
	}
	return candidates
}()

// guestPools is the microsandbox guest addressing for one sandbox creation.
type guestPools struct {
	IPv4 netip.Prefix
	IPv6 netip.Prefix
}

// hostInterfaceAddresses is the seam tests pin; it reports the addresses the host
// itself holds. The guest must not be addressed from a pool holding one of them,
// so the guest would otherwise treat a connection to the host's address as its
// own: the packet never reaches the runtime's outbound path, and with it neither
// TLS interception nor a configured proxy. A nested agents-sandbox run hits this
// every time, because the outer sandbox's guest address comes from the same
// default pool.
var hostInterfaceAddresses = discoverHostAddresses

// discoverHostAddresses enumerates the host's interface addresses.
func discoverHostAddresses() ([]netip.Addr, error) {
	interfaceAddresses, err := interfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("list the host's interface addresses: %w", err)
	}
	return usableInterfaceAddresses(interfaceAddresses), nil
}

// interfaceAddrs is a seam for the enumeration failure, which a real host cannot
// be made to produce.
var interfaceAddrs = net.InterfaceAddrs

// usableInterfaceAddresses keeps the entries that carry an IP network. A host
// reports address kinds the pool comparison cannot use, and an address that does
// not parse is skipped rather than failing the whole enumeration.
func usableInterfaceAddresses(interfaceAddresses []net.Addr) []netip.Addr {
	addresses := make([]netip.Addr, 0, len(interfaceAddresses))
	for _, interfaceAddress := range interfaceAddresses {
		network, ok := interfaceAddress.(*net.IPNet)
		if !ok {
			continue
		}
		address, ok := netip.AddrFromSlice(network.IP)
		if !ok {
			continue
		}
		addresses = append(addresses, address.Unmap())
	}
	return addresses
}

// chooseGuestPools picks a pool per family that holds none of hostAddresses. A
// family whose candidates all collide keeps the runtime default, since an
// arbitrary move would be no safer.
func chooseGuestPools(hostAddresses []netip.Addr) guestPools {
	return guestPools{
		IPv4: firstPoolWithoutHostAddress(guestIPv4PoolCandidates, hostAddresses),
		IPv6: firstPoolWithoutHostAddress(guestIPv6PoolCandidates, hostAddresses),
	}
}

// guestPoolsForHost picks the pools for this host. A host that cannot enumerate
// its interfaces keeps the runtime defaults: a possible collision is a worse
// route, not a reason to refuse every sandbox.
func guestPoolsForHost() guestPools {
	hostAddresses, err := hostInterfaceAddresses()
	if err != nil {
		return chooseGuestPools(nil)
	}
	return chooseGuestPools(hostAddresses)
}

func firstPoolWithoutHostAddress(candidates []netip.Prefix, hostAddresses []netip.Addr) netip.Prefix {
	for _, candidate := range candidates {
		if !poolHoldsAny(candidate, hostAddresses) {
			return candidate
		}
	}
	return candidates[0]
}

func poolHoldsAny(pool netip.Prefix, addresses []netip.Addr) bool {
	return slices.ContainsFunc(addresses, pool.Contains)
}
