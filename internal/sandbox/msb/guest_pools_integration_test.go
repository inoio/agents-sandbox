//go:build integration

package msb

import (
	"net"
	"net/netip"
	"slices"
	"testing"
)

// TestDiscoverHostAddressesReadsTheHostInterfaces pins the enumeration seam
// against the machine: it reports loopback, so an empty result means discovery
// broke. The unit tests pin hostInterfaceAddresses instead.
func TestDiscoverHostAddressesReadsTheHostInterfaces(t *testing.T) {
	addresses, err := discoverHostAddresses()
	if err != nil {
		t.Fatalf("hostInterfaceAddresses: %v", err)
	}
	if len(addresses) == 0 {
		t.Fatal("hostInterfaceAddresses returned no addresses")
	}
	if !slices.Contains(addresses, netip.MustParseAddr("127.0.0.1")) {
		t.Errorf("host addresses %v do not include 127.0.0.1", addresses)
	}
}

// TestUsableInterfaceAddressesKeepsTheHostsOwnNetworks pins the skipped-entry
// rule against the real enumeration: whatever the host reports, every kept entry
// is a parseable address and the count never exceeds the raw addresses.
func TestUsableInterfaceAddressesKeepsTheHostsOwnNetworks(t *testing.T) {
	interfaceAddresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("list the host's interface addresses: %v", err)
	}

	addresses := usableInterfaceAddresses(interfaceAddresses)

	if len(addresses) > len(interfaceAddresses) {
		t.Errorf("usableInterfaceAddresses returned %d addresses for %d raw entries",
			len(addresses), len(interfaceAddresses))
	}
	for _, address := range addresses {
		if !address.IsValid() || address.Is4In6() {
			t.Errorf("usableInterfaceAddresses kept %v, want a valid, unmapped address", address)
		}
	}
}
