package msb

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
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

// TestGuestIPv4PoolCandidatesPinThePreferenceOrder pins the exact candidate
// list: the runtime default first, then the sixteen 10.0.0.0/12 blocks through
// 10.240.0.0/12, then the private 192.168 block. The list is the contract the
// collision search walks, so its length, order, and entries are all asserted.
func TestGuestIPv4PoolCandidatesPinThePreferenceOrder(t *testing.T) {
	want := []string{
		"172.16.0.0/12",
		"10.0.0.0/12", "10.16.0.0/12", "10.32.0.0/12", "10.48.0.0/12",
		"10.64.0.0/12", "10.80.0.0/12", "10.96.0.0/12", "10.112.0.0/12",
		"10.128.0.0/12", "10.144.0.0/12", "10.160.0.0/12", "10.176.0.0/12",
		"10.192.0.0/12", "10.208.0.0/12", "10.224.0.0/12", "10.240.0.0/12",
		"192.168.0.0/16",
	}

	got := make([]string, len(guestIPv4PoolCandidates))
	for index, candidate := range guestIPv4PoolCandidates {
		got[index] = candidate.String()
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("IPv4 candidates = %v, want %v (-want +got):\n%s", got, want, diff)
	}
	assertUniqueCandidates(t, got)
	if first := guestIPv4PoolCandidates[0].String(); first != defaultGuestIPv4Pool {
		t.Errorf("IPv4 candidate 0 = %q, want the runtime default %q", first, defaultGuestIPv4Pool)
	}
}

// TestGuestIPv6PoolCandidatesPinThePreferenceOrder pins the exact sixteen
// unique-local /48s: the runtime default (fd42:6d73:62::/48) through
// fd42:6d73:71::/48, in order.
func TestGuestIPv6PoolCandidatesPinThePreferenceOrder(t *testing.T) {
	want := []string{
		"fd42:6d73:62::/48", "fd42:6d73:63::/48", "fd42:6d73:64::/48", "fd42:6d73:65::/48",
		"fd42:6d73:66::/48", "fd42:6d73:67::/48", "fd42:6d73:68::/48", "fd42:6d73:69::/48",
		"fd42:6d73:6a::/48", "fd42:6d73:6b::/48", "fd42:6d73:6c::/48", "fd42:6d73:6d::/48",
		"fd42:6d73:6e::/48", "fd42:6d73:6f::/48", "fd42:6d73:70::/48", "fd42:6d73:71::/48",
	}

	got := make([]string, len(guestIPv6PoolCandidates))
	for index, candidate := range guestIPv6PoolCandidates {
		got[index] = candidate.String()
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("IPv6 candidates = %v, want %v (-want +got):\n%s", got, want, diff)
	}
	assertUniqueCandidates(t, got)
	if first := guestIPv6PoolCandidates[0].String(); first != defaultGuestIPv6Pool {
		t.Errorf("IPv6 candidate 0 = %q, want the runtime default %q", first, defaultGuestIPv6Pool)
	}
}

func assertUniqueCandidates(t *testing.T, candidates []string) {
	t.Helper()
	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		if _, duplicate := seen[candidate]; duplicate {
			t.Errorf("candidate %q appears more than once", candidate)
		}
		seen[candidate] = struct{}{}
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

//nolint:gochecknoinits // test-only seam pin: every test in the binary must be independent of the machine's interfaces, and the test binary already has one TestMain in the external msb_test package
func init() {
	// Unit tests must not read the machine's own interfaces. Pinning the seam here,
	// rather than in every sandboxOptions and networkConfig test, keeps the whole
	// test binary deterministic, the external msb_test package included; the
	// integration-tagged tests call discoverHostAddresses directly.
	hostInterfaceAddresses = func() ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.IPv6Loopback()}, nil
	}
}

// TestUsableInterfaceAddressesKeepsOnlyParsableIPNetworks pins that the entries a
// host reports outside the pool comparison are skipped instead of failing or
// producing a zero address: a non-IPNet entry, an IPNet whose IP is neither four
// nor sixteen bytes, and a v4-mapped address that must compare as its IPv4 form.
func TestUsableInterfaceAddressesKeepsOnlyParsableIPNetworks(t *testing.T) {
	addresses := usableInterfaceAddresses([]net.Addr{
		&net.IPNet{IP: net.ParseIP("172.16.0.6").To4(), Mask: net.CIDRMask(30, 32)},
		&net.IPAddr{IP: net.ParseIP("127.0.0.1")},
		&net.IPNet{IP: net.IP{10, 0, 0}, Mask: net.CIDRMask(24, 32)},
		&net.IPNet{IP: net.ParseIP("fd42:6d73:62:1::2"), Mask: net.CIDRMask(64, 128)},
		&net.IPNet{IP: net.ParseIP("::ffff:192.168.1.10"), Mask: net.CIDRMask(120, 128)},
	})

	want := []netip.Addr{
		netip.MustParseAddr("172.16.0.6"),
		netip.MustParseAddr("fd42:6d73:62:1::2"),
		netip.MustParseAddr("192.168.1.10"),
	}
	if diff := cmp.Diff(want, addresses, cmpopts.EquateComparable(netip.Addr{})); diff != "" {
		t.Errorf("usableInterfaceAddresses = %v, want %v (-want +got):\n%s", addresses, want, diff)
	}
}

// TestDiscoverHostAddressesKeepsTheParsableInterfaces pins the enumeration result
// without reading the machine: the interfaces' addresses reach the pool choice
// with their v4-mapped forms reduced to IPv4.
func TestDiscoverHostAddressesKeepsTheParsableInterfaces(t *testing.T) {
	original := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = original })
	interfaceAddrs = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("172.16.0.6").To4(), Mask: net.CIDRMask(30, 32)},
			&net.IPNet{IP: net.ParseIP("::ffff:192.168.1.10"), Mask: net.CIDRMask(120, 128)},
		}, nil
	}

	addresses, err := discoverHostAddresses()
	if err != nil {
		t.Fatalf("discoverHostAddresses: %v", err)
	}
	want := []netip.Addr{netip.MustParseAddr("172.16.0.6"), netip.MustParseAddr("192.168.1.10")}
	if diff := cmp.Diff(want, addresses, cmpopts.EquateComparable(netip.Addr{})); diff != "" {
		t.Errorf("discoverHostAddresses = %v, want %v (-want +got):\n%s", addresses, want, diff)
	}
}

// TestDiscoverHostAddressesWrapsTheEnumerationError pins the failure path a real
// host cannot be made to produce: the error names what failed instead of yielding
// an empty address list that would look like a clear host.
func TestDiscoverHostAddressesWrapsTheEnumerationError(t *testing.T) {
	original := interfaceAddrs
	t.Cleanup(func() { interfaceAddrs = original })
	cause := errors.New("no interfaces")
	interfaceAddrs = func() ([]net.Addr, error) {
		return nil, cause
	}

	_, err := discoverHostAddresses()
	if !errors.Is(err, cause) {
		t.Errorf("discoverHostAddresses error = %v, want it to wrap the cause", err)
	}
	if err == nil || !strings.Contains(err.Error(), "list the host's interface addresses: no interfaces") {
		t.Errorf("discoverHostAddresses error = %v, want the wrapped enumeration error", err)
	}
}

// TestGuestPoolsForHostKeepsTheDefaultsWhenDiscoveryFails pins the degraded host:
// an enumeration error must not refuse every sandbox, so the runtime defaults are
// used even though their pools are unknown. A partially filled address list that
// arrives alongside the error is discarded too: a colliding address must not
// move the guest when the enumeration cannot be trusted.
func TestGuestPoolsForHostKeepsTheDefaultsWhenDiscoveryFails(t *testing.T) {
	for _, test := range []struct {
		name      string
		addresses []netip.Addr
	}{
		{name: "no addresses"},
		{
			name:      "partial addresses alongside the error",
			addresses: []netip.Addr{netip.MustParseAddr("172.16.0.6")},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := hostInterfaceAddresses
			t.Cleanup(func() { hostInterfaceAddresses = original })
			hostInterfaceAddresses = func() ([]netip.Addr, error) {
				return test.addresses, errors.New("no interfaces")
			}

			pools := guestPoolsForHost()

			if got := pools.IPv4.String(); got != defaultGuestIPv4Pool {
				t.Errorf("IPv4 pool = %q, want the runtime default %q", got, defaultGuestIPv4Pool)
			}
			if got := pools.IPv6.String(); got != defaultGuestIPv6Pool {
				t.Errorf("IPv6 pool = %q, want the runtime default %q", got, defaultGuestIPv6Pool)
			}
		})
	}
}
