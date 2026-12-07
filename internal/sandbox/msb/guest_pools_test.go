package msb

import (
	"net/netip"
	"slices"
	"testing"
)

// TestChooseGuestPoolsKeepsTheRuntimeDefaultsOnAClearHost pins that a host whose
// own addresses are outside microsandbox's pools keeps the runtime defaults: the
// launcher changes the guest addressing only when it has to.
func TestChooseGuestPoolsKeepsTheRuntimeDefaultsOnAClearHost(t *testing.T) {
	pools := chooseGuestPools([]netip.Addr{
		netip.MustParseAddr("192.168.1.10"),
		netip.MustParseAddr("2001:db8::1"),
	})

	if got := pools.IPv4.String(); got != defaultGuestIPv4Pool {
		t.Errorf("IPv4 pool = %q, want the runtime default %q", got, defaultGuestIPv4Pool)
	}
	if got := pools.IPv6.String(); got != defaultGuestIPv6Pool {
		t.Errorf("IPv6 pool = %q, want the runtime default %q", got, defaultGuestIPv6Pool)
	}
}

// TestChooseGuestPoolsAvoidsAHostAddressInTheDefaultIPv4Pool pins the nested
// case: the outer sandbox's guest address sits inside the runtime's default pool,
// so the next pool is used and the inner guest cannot land on the host's own
// address.
func TestChooseGuestPoolsAvoidsAHostAddressInTheDefaultIPv4Pool(t *testing.T) {
	pools := chooseGuestPools([]netip.Addr{netip.MustParseAddr("172.16.0.6")})

	if got := pools.IPv4.String(); got != "10.0.0.0/12" {
		t.Errorf("IPv4 pool = %q, want 10.0.0.0/12", got)
	}
	if got := pools.IPv6.String(); got != defaultGuestIPv6Pool {
		t.Errorf("IPv6 pool = %q, want the runtime default %q (an IPv4 host address must not move it)",
			got, defaultGuestIPv6Pool)
	}
}

// TestChooseGuestPoolsAvoidsAHostAddressInTheDefaultIPv6Pool pins the same rule
// for the IPv6 family.
func TestChooseGuestPoolsAvoidsAHostAddressInTheDefaultIPv6Pool(t *testing.T) {
	pools := chooseGuestPools([]netip.Addr{netip.MustParseAddr("fd42:6d73:62:1::2")})

	if got := pools.IPv6.String(); got != "fd42:6d73:63::/48" {
		t.Errorf("IPv6 pool = %q, want fd42:6d73:63::/48", got)
	}
	if got := pools.IPv4.String(); got != defaultGuestIPv4Pool {
		t.Errorf("IPv4 pool = %q, want the runtime default %q", got, defaultGuestIPv4Pool)
	}
}

// TestChooseGuestPoolsFallsBackToTheDefaultsWhenEveryPoolIsTaken pins the
// degenerate host: every candidate holds an address, so the runtime default is
// kept rather than an arbitrary pool.
func TestChooseGuestPoolsFallsBackToTheDefaultsWhenEveryPoolIsTaken(t *testing.T) {
	var hostAddresses []netip.Addr
	for _, pool := range guestIPv4PoolCandidates {
		hostAddresses = append(hostAddresses, pool.Addr().Next())
	}
	for _, pool := range guestIPv6PoolCandidates {
		hostAddresses = append(hostAddresses, pool.Addr().Next())
	}

	pools := chooseGuestPools(hostAddresses)

	if got := pools.IPv4.String(); got != defaultGuestIPv4Pool {
		t.Errorf("IPv4 pool = %q, want the runtime default %q", got, defaultGuestIPv4Pool)
	}
	if got := pools.IPv6.String(); got != defaultGuestIPv6Pool {
		t.Errorf("IPv6 pool = %q, want the runtime default %q", got, defaultGuestIPv6Pool)
	}
}

// TestHostInterfaceAddressesReadsTheHostInterfaces pins the enumeration seam used
// in production: it reports loopback, so an empty result means discovery broke.
func TestHostInterfaceAddressesReadsTheHostInterfaces(t *testing.T) {
	addresses, err := hostInterfaceAddresses()
	if err != nil {
		t.Fatalf("hostInterfaceAddresses: %v", err)
	}
	if len(addresses) == 0 {
		t.Fatal("hostInterfaceAddresses returned no addresses")
	}
	for _, loopback := range []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()} {
		if !slices.Contains(addresses, loopback) {
			t.Errorf("host addresses %v do not include %s", addresses, loopback)
		}
	}
}
