package channel

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func TestRecorderAggregatesRepeatedDestination(t *testing.T) {
	var r recorder
	first := r.observe("api.example", "203.0.113.7", "/v1/chat", "https", 443)
	r.attribute("api.example", "/v1/chat", headersOnly("authorization"))
	second := r.observe("api.example", "203.0.113.7", "/v1/chat", "https", 443)
	r.attribute("api.example", "/v1/chat", headersOnly("authorization"))

	if first != second {
		t.Fatal("the same destination must aggregate onto one entry")
	}
	destinations := r.result(Observation{}).Destinations
	if got := len(destinations); got != 1 {
		t.Fatalf("destinations = %d, want 1", got)
	}
	destination := destinations[0]
	if destination.Count != 2 {
		t.Fatalf("count = %d, want 2", destination.Count)
	}
	if destination.Host != "api.example" || destination.IP != "203.0.113.7" ||
		destination.Path != "/v1/chat" || destination.Protocol != "https" {
		t.Fatalf("destination identity not recorded: %+v", destination)
	}
	if destination.FirstSeen.IsZero() || destination.LastSeen.Before(destination.FirstSeen) {
		t.Fatalf("timestamps not recorded: first=%v last=%v", destination.FirstSeen, destination.LastSeen)
	}
}

// TestRecorderObservedPointerStaysValid pins the recorder's pointer contract: a
// request hook holds the entry observe returned until the response hook, so a
// later observe that grows the recorder must not invalidate it, and what the
// holder wrote through it must reach the artefact.
func TestRecorderObservedPointerStaysValid(t *testing.T) {
	var r recorder
	held := r.observe("api.example", "203.0.113.7", "/v1/chat", "https", 443)
	r.attribute("api.example", "/v1/chat", headersOnly("authorization"))

	// More destinations reallocate whatever backs the recorder's collection.
	r.observe("other.example", "198.51.100.2", "/v1/models", "https", 443)
	r.observe("third.example", "198.51.100.3", "/", "connect", 443)

	held.Port = 443
	held.Success = true

	for _, destination := range r.result(Observation{}).Destinations {
		if destination.Host != "api.example" || destination.Path != "/v1/chat" {
			continue
		}
		if destination.Port != 443 || !destination.Success {
			t.Fatalf("a mutation through the held pointer was lost: %+v", destination)
		}
		return
	}
	t.Fatal("the held destination is missing from the artefact")
}

// TestRecorderNamesAnIPTunnelByItsSNIHostname: the msb runtime opens a tunnel
// by IP and names the host only in the TLS SNI. Once the name is known the
// tunnel is recorded under it, keeping the IP, so the analyser proposes a
// hostname rather than an address a CDN may rotate.
func TestRecorderNamesAnIPTunnelByItsSNIHostname(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "160.79.104.10", "160.79.104.10", 443)
	r.observeTunnel(2, "160.79.104.10", "160.79.104.10", 443)

	r.nameTunnel(1, "160.79.104.10", 443, "api.anthropic.com")

	destinations := r.result(Observation{}).Destinations
	if len(destinations) != 2 {
		t.Fatalf("destinations = %+v, want the named tunnel and the one still unnamed", destinations)
	}
	named := destinationByHost(t, destinations, "api.anthropic.com")
	if named.IP != "160.79.104.10" || named.Protocol != "connect" || named.Port != 443 {
		t.Errorf("named tunnel = %+v, want connect to 160.79.104.10:443", named)
	}
	if !named.Success || named.Count != 1 {
		t.Errorf("named tunnel = %+v, want one successful tunnel", named)
	}
	unnamed := destinationByHost(t, destinations, "160.79.104.10")
	if unnamed.Count != 1 {
		t.Errorf("unnamed tunnel count = %d, want 1 left", unnamed.Count)
	}
}

func TestRecorderNamingTheLastIPTunnelRemovesTheIPEntry(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "160.79.104.10", "160.79.104.10", 443)

	r.nameTunnel(1, "160.79.104.10", 443, "api.anthropic.com")

	destinations := r.result(Observation{}).Destinations
	if len(destinations) != 1 || destinations[0].Host != "api.anthropic.com" {
		t.Fatalf("destinations = %+v, want only the named tunnel", destinations)
	}
}

func TestRecorderNameTunnelIgnoresAnUnknownTunnel(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "api.example", "", 443)

	r.nameTunnel(1, "203.0.113.7", 443, "other.example")
	r.nameTunnel(2, "203.0.113.7", 443, "unknown-session.example")

	destinations := r.result(Observation{}).Destinations
	if len(destinations) != 1 || destinations[0].Host != "api.example" {
		t.Fatalf("destinations = %+v, want the hostname tunnel untouched and nothing invented", destinations)
	}
}

func TestRecorderNameTunnelRequiresTheTrackedHostAndPort(t *testing.T) {
	for _, tc := range []struct {
		name string
		host string
		port uint16
	}{
		{name: "host mismatch", host: "198.51.100.8", port: 443},
		{name: "port mismatch", host: "203.0.113.7", port: 8443},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := new(recorder)
			r.observeTunnel(1, "203.0.113.7", "203.0.113.7", 443)

			r.nameTunnel(1, tc.host, tc.port, "api.example")

			destinations := r.result(Observation{}).Destinations
			if len(destinations) != 1 || destinations[0].Host != "203.0.113.7" {
				t.Fatalf("destinations = %+v, want the tunnel unchanged", destinations)
			}
		})
	}
}

func TestRecorderNameTunnelIgnoresAnEntryRemovedBeforeNaming(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "203.0.113.7", "203.0.113.7", 443)
	r.destinations = nil
	r.observeTunnel(2, "other.example", "", 443)

	r.nameTunnel(1, "203.0.113.7", 443, "api.example")

	destinations := r.result(Observation{}).Destinations
	if len(destinations) != 1 || destinations[0].Host != "other.example" {
		t.Fatalf("destinations = %+v, want no entry invented for the removed tunnel", destinations)
	}
}

func destinationByHost(t *testing.T, destinations []Destination, host string) Destination {
	t.Helper()
	for _, destination := range destinations {
		if destination.Host == host {
			return destination
		}
	}
	t.Fatalf("no destination for host %q in %+v", host, destinations)
	return Destination{}
}

func TestDestinationAddressOnlyTunnel(t *testing.T) {
	cases := map[string]struct {
		destination Destination
		want        bool
	}{
		"IPv4 tunnel":       {Destination{Host: "160.79.104.10", Protocol: ConnectProtocol}, true},
		"IPv6 tunnel":       {Destination{Host: "2607:6bc0::10", Protocol: ConnectProtocol}, true},
		"named tunnel":      {Destination{Host: "api.example", IP: "160.79.104.10", Protocol: ConnectProtocol}, false},
		"request to an IP":  {Destination{Host: "160.79.104.10", Protocol: "https"}, false},
		"request to a host": {Destination{Host: "api.example", Protocol: "https"}, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := tc.destination.AddressOnlyTunnel(); got != tc.want {
				t.Errorf("AddressOnlyTunnel(%+v) = %v, want %v", tc.destination, got, tc.want)
			}
		})
	}
}

// TestRecorderFailTunnelUsesTheSessionID: goproxy's handshake warning carries
// the CONNECT session, so a no-SNI failure is charged to that tunnel even when
// another named tunnel shares its target IP:port.
func TestRecorderFailTunnelUsesTheSessionID(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "203.0.113.7", "203.0.113.7", 443)
	r.observeTunnel(2, "203.0.113.7", "203.0.113.7", 443)
	r.nameTunnel(2, "203.0.113.7", 443, "api.example")

	if !r.failTunnel(1, "203.0.113.7:443") {
		t.Fatal("failTunnel did not attribute the known session")
	}

	destinations := r.result(Observation{}).Destinations
	underTarget := destinationByHost(t, destinations, "203.0.113.7")
	if underTarget.Failed != 1 {
		t.Errorf("address-only tunnel = %+v, want its one handshake failed", underTarget)
	}
	named := destinationByHost(t, destinations, "api.example")
	if named.Failed != 0 {
		t.Errorf("named tunnel = %+v, want the healthy host not charged", named)
	}
}

// TestRecorderFailTunnelChecksTheTarget: a mismatching target is left
// unattributed, while a non-canonical IPv6 target matches its tracked session.
func TestRecorderFailTunnelChargesOnlyTheMatchingTunnel(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "2607:6bc0::10", "2607:6bc0::10", 443)
	r.observeTunnel(2, "2607:6bc0::10", "2607:6bc0::10", 8443)

	if r.failTunnel(1, "[2607:6BC0:0::10]:8443") {
		t.Fatal("failTunnel attributed a target whose port did not match the session")
	}
	if !r.failTunnel(1, "[2607:6BC0:0::10]:443") {
		t.Fatal("failTunnel did not canonicalize the tracked IPv6 target")
	}

	for _, destination := range r.result(Observation{}).Destinations {
		want := 0
		if destination.Protocol == ConnectProtocol && destination.Port == 443 {
			want = 1
		}
		if destination.Failed != want {
			t.Errorf("destination %+v Failed = %d, want %d", destination, destination.Failed, want)
		}
	}
}

// TestRecorderFailTunnelMatchesTheSNIName: the runtime's warning names the IP,
// but the session mapping follows the tunnel after SNI names it.
func TestRecorderFailTunnelMatchesTheSNIName(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(17, "203.0.113.7", "203.0.113.7", 443)
	r.nameTunnel(17, "203.0.113.7", 443, "api.example")

	if !r.failTunnel(17, "203.0.113.7:443") {
		t.Fatal("failTunnel did not attribute the named tunnel")
	}

	if failed := r.result(Observation{}).Destinations[0].Failed; failed != 1 {
		t.Errorf("Failed = %d, want the named tunnel charged by its IP", failed)
	}
}

// TestRecorderFailTunnelCorrelatesConcurrentNamedTunnelsSharingTheIP: two hosts
// behind one IP:port are distinguishable by the CONNECT session, even when
// their handshakes are reported after both SNI names have been observed.
func TestRecorderFailTunnelCorrelatesConcurrentNamedTunnelsSharingTheIP(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "203.0.113.7", "203.0.113.7", 443)
	r.observeTunnel(2, "203.0.113.7", "203.0.113.7", 443)
	r.nameTunnel(1, "203.0.113.7", 443, "api.example")
	r.nameTunnel(2, "203.0.113.7", 443, "www.example")

	if !r.failTunnel(2, "203.0.113.7:443") {
		t.Fatal("failTunnel did not attribute the second session")
	}

	for _, destination := range r.result(Observation{}).Destinations {
		want := 0
		if destination.Host == "www.example" {
			want = 1
		}
		if destination.Failed != want {
			t.Errorf(
				"destination %+v Failed = %d, want %d for the session that failed",
				destination,
				destination.Failed,
				want,
			)
		}
	}
}

// TestRecorderFailTunnelKeysByTheFullSession: goproxy's session numbers are
// 64-bit, so two tunnels whose sessions share the low 16 bits stay apart and a
// handshake failure is charged only to its own tunnel.
func TestRecorderFailTunnelKeysByTheFullSession(t *testing.T) {
	const lowBitsShared = int64(1)<<16 + 9
	r := new(recorder)
	r.observeTunnel(9, "203.0.113.7", "203.0.113.7", 443)
	r.nameTunnel(9, "203.0.113.7", 443, "api.example")
	r.observeTunnel(lowBitsShared, "203.0.113.7", "203.0.113.7", 443)
	r.nameTunnel(lowBitsShared, "203.0.113.7", 443, "www.example")

	if !r.failTunnel(9, "203.0.113.7:443") {
		t.Fatal("failTunnel did not attribute the earlier session")
	}

	for _, destination := range r.result(Observation{}).Destinations {
		want := 0
		if destination.Host == "api.example" {
			want = 1
		}
		if destination.Failed != want {
			t.Errorf(
				"destination %+v Failed = %d, want %d for the session that failed",
				destination,
				destination.Failed,
				want,
			)
		}
	}
}

// TestRecorderFailTunnelLooksPastANonMatchingEntry: an earlier entry that does
// not match does not end the search.
func TestRecorderFailTunnelLooksPastANonMatchingEntry(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "api.example", "", 443)
	r.observeTunnel(2, "other.example", "", 443)

	if !r.failTunnel(1, "api.example:443") {
		t.Fatal("failTunnel did not attribute the matching session")
	}

	for _, destination := range r.result(Observation{}).Destinations {
		want := 0
		if destination.Host == "api.example" {
			want = 1
		}
		if destination.Failed != want {
			t.Errorf("destination %+v Failed = %d, want %d", destination, destination.Failed, want)
		}
	}
}

func TestRecorderFailTunnelMatchesAHostnameTarget(t *testing.T) {
	r := new(recorder)
	r.observeTunnel(1, "api.example", "", 443)

	if !r.failTunnel(1, "api.example:443") {
		t.Fatal("failTunnel did not attribute the hostname target")
	}
	if r.failTunnel(1, "other.example:443") {
		t.Fatal("failTunnel attributed a different target to the session")
	}

	destinations := r.result(Observation{}).Destinations
	if len(destinations) != 1 || destinations[0].Failed != 1 {
		t.Fatalf("destinations = %+v, want the one tunnel failed once and nothing invented", destinations)
	}
}

func TestDestinationHandshakeFailed(t *testing.T) {
	cases := map[string]struct {
		destination Destination
		want        bool
	}{
		"request":      {Destination{Protocol: "https", Success: true, Count: 1, Failed: 1}, false},
		"empty tunnel": {Destination{Protocol: ConnectProtocol}, false},
		"tunnel":       {Destination{Protocol: ConnectProtocol, Success: true, Count: 2}, false},
		"tunnel, one of two failed": {
			Destination{Protocol: ConnectProtocol, Success: true, Count: 2, Failed: 1},
			false,
		},
		"tunnel, every one failed": {Destination{Protocol: ConnectProtocol, Success: true, Count: 2, Failed: 2}, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := tc.destination.HandshakeFailed(); got != tc.want {
				t.Errorf("HandshakeFailed(%+v) = %v, want %v", tc.destination, got, tc.want)
			}
		})
	}
}

func TestRecorderKeepsDestinationsDistinct(t *testing.T) {
	var r recorder
	r.observe("api.example", "203.0.113.7", "/v1/chat", "https", 443)
	r.observe("api.example", "203.0.113.7", "/v1/models", "https", 443)
	r.observe("api.example", "203.0.113.7", "/v1/chat", "http", 443)

	if got := len(r.result(Observation{}).Destinations); got != 3 {
		t.Fatalf("destinations = %d, want 3 (path and protocol both identify)", got)
	}
}

func TestObservedDestinationUpdatesFirstAndLastSeen(t *testing.T) {
	var r recorder
	first := r.observe("api.example", "", "/v1/chat", "https", 443)
	if first.Count != 1 || first.FirstSeen.IsZero() || first.LastSeen.IsZero() {
		t.Fatalf("first observed destination = %+v, want count 1 and timestamps", first)
	}
	firstSeen := first.FirstSeen
	first.LastSeen = time.Unix(1, 0)
	second := r.observe("api.example", "", "/v1/chat", "https", 443)
	if second.Count != 2 {
		t.Fatalf("second count = %d, want 2", second.Count)
	}
	if !second.FirstSeen.Equal(firstSeen) {
		t.Fatalf("first seen changed: got %v, want %v", second.FirstSeen, firstSeen)
	}
	if !second.LastSeen.After(firstSeen) {
		t.Fatalf("last seen = %v, want it after first seen %v", second.LastSeen, firstSeen)
	}
}

func TestRecorderRecordsNoAttributionWithoutCredentialHeader(t *testing.T) {
	var r recorder
	r.observe("api.example", "203.0.113.7", "/v1/chat", "https", 443)

	if got := len(r.result(Observation{}).Attribution); got != 0 {
		t.Fatalf("attributions = %d, want 0: a request with no credential header is unattributed", got)
	}
}

func TestRecorderDenyMarksDestinationWithoutAllow(t *testing.T) {
	var r recorder
	destination := r.observe("blocked.example", "198.51.100.4", "/v1/chat", "https", 443)
	r.attribute("blocked.example", "/v1/chat", headersOnly("authorization"))
	destination.Success = true

	r.deny("blocked.example", "198.51.100.4", "/v1/chat", "https", 443)

	destinations := r.result(Observation{}).Destinations
	if len(destinations) != 1 {
		t.Fatalf("destinations = %d, want 1", len(destinations))
	}
	got := destinations[0]
	if !got.Denied {
		t.Fatal("deny must mark the destination denied")
	}
	if got.Success {
		t.Fatal("a denied destination must not be marked successful")
	}
	if got.Count != 1 {
		t.Fatalf("count = %d, want 1: deny must not change the request count", got.Count)
	}
}

func TestRecorderDenyRecordsUnobservedDestination(t *testing.T) {
	var r recorder
	r.deny("blocked.example", "198.51.100.4", "/v1/chat", "", 0)

	destinations := r.result(Observation{}).Destinations
	if len(destinations) != 1 {
		t.Fatalf("destinations = %d, want 1", len(destinations))
	}
	if !destinations[0].Denied {
		t.Fatal("a denial before any observed request must still be recorded")
	}
	if destinations[0].Protocol != "" {
		t.Fatalf("protocol = %q, want empty: a protocol-less deny cannot name one", destinations[0].Protocol)
	}
	if destinations[0].Port != 0 {
		t.Errorf("port = %d, want 0: a denial arrives before any request names a port", destinations[0].Port)
	}
	if destinations[0].Count != 0 {
		t.Errorf("count = %d, want 0: a denial is not a request", destinations[0].Count)
	}
	if destinations[0].Channel != observedViaProxy {
		t.Errorf("channel = %q, want %q", destinations[0].Channel, observedViaProxy)
	}
	// A denial is not a failed handshake, so the entry carries no failure count
	// and the serialised artefact omits the omitempty key entirely.
	if destinations[0].Failed != 0 {
		t.Errorf("failed = %d, want 0: a denial is not a failed handshake", destinations[0].Failed)
	}
	encoded, err := json.Marshal(destinations[0])
	if err != nil {
		t.Fatalf("marshal the deny entry: %v", err)
	}
	if strings.Contains(string(encoded), `"failed"`) {
		t.Errorf("deny entry = %s, want no failed count in the artefact", encoded)
	}
}

// A protocol-less deny must not match a "connect" entry: the tunnel was
// accepted, and a bare deny (which cannot name a protocol) clearing its
// Success would report a live tunnel as refused.
func TestRecorderDenyDoesNotClearConnectEntry(t *testing.T) {
	var r recorder
	connectEntry := r.observe("api.example", "", "", "connect", 443)
	connectEntry.Success = true

	r.deny("api.example", "", "", "", 0)

	for _, destination := range r.result(Observation{}).Destinations {
		if destination.Protocol != "connect" {
			continue
		}
		if !destination.Success {
			t.Fatalf("the connect entry lost its Success: %+v", destination)
		}
		if destination.Denied {
			t.Fatalf("the connect entry was marked denied: %+v", destination)
		}
		return
	}
	t.Fatal("the connect entry is missing from the artefact")
}

func TestRecorderResultIsDeterministic(t *testing.T) {
	observations := []struct {
		host, ip, path, protocol string
		headerNames              []string
	}{
		{"z.example", "198.51.100.9", "/z", "https", []string{"authorization"}},
		{"a.example", "203.0.113.1", "/a", "https", []string{"x-api-key"}},
		{"m.example", "203.0.113.2", "/m", "connect", nil},
	}

	forward := new(recorder)
	for _, observation := range observations {
		forward.observe(observation.host, observation.ip, observation.path, observation.protocol, 443)
		forward.attribute(observation.host, observation.path, headersOnly(observation.headerNames...))
	}
	backward := new(recorder)
	for _, observation := range slices.Backward(observations) {
		backward.observe(observation.host, observation.ip, observation.path, observation.protocol, 443)
		backward.attribute(observation.host, observation.path, headersOnly(observation.headerNames...))
	}

	result := forward.result(Observation{})
	if diff := cmp.Diff([]string{"a.example", "m.example", "z.example"}, destinationHosts(result)); diff != "" {
		t.Fatalf(
			"hosts = %v, want %v (sorted) (-want +got):\n%s",
			destinationHosts(result),
			[]string{"a.example", "m.example", "z.example"},
			diff,
		)
	}
	if got, want := withoutTimestamps(
		backward.result(Observation{}),
	), withoutTimestamps(
		result,
	); !reflect.DeepEqual(
		got,
		want,
	) {
		t.Fatalf("insertion order changed the artefact:\n got %+v\nwant %+v", got, want)
	}
	if got, want := forward.result(Observation{}), result; !reflect.DeepEqual(got, want) {
		t.Fatalf("result must be repeatable and must not mutate the recorder:\n got %+v\nwant %+v", got, want)
	}
	if got := attributionHosts(result); !slices.Equal(got, []string{"a.example", "z.example"}) {
		t.Fatalf("attributions = %v, want sorted [a.example z.example]", got)
	}
}

func TestRecorderResultUnionsObservedAndGivenArtefacts(t *testing.T) {
	var r recorder
	r.observe("api.example", "203.0.113.7", "/v1/chat", "https", 443)
	r.attribute("api.example", "/v1/chat", headersOnly("authorization"))

	given := Observation{Destinations: []Destination{{Host: "config.example", Path: "/", Channel: "readback"}}}
	got := r.result(given)

	if diff := cmp.Diff([]string{"api.example", "config.example"}, destinationHosts(got)); diff != "" {
		t.Fatalf(
			"hosts = %v, want %v (-want +got):\n%s",
			destinationHosts(got),
			[]string{"api.example", "config.example"},
			diff,
		)
	}
	if merged := r.result(r.result(Observation{})); len(merged.Destinations) != 1 {
		t.Fatalf("merging a recorder's own artefact must not duplicate: %+v", merged.Destinations)
	}
}

// TestObservationCarriesNoValueBearingField pins the serialised shape of the
// frozen artefact. A new field must not be able to carry a request body or a
// header value, so the exact key set fails the test when it grows. Every field
// is populated, because an omitempty field on a zero value serialises no key
// and would otherwise slip past the guard.
func TestObservationCarriesNoValueBearingField(t *testing.T) {
	seen := time.Date(2026, 11, 18, 9, 30, 0, 0, time.UTC)
	wantKeys := map[string][]string{
		"Destination": {
			"channel", "count", "denied", "failed", "first_seen", "host", "ip",
			"last_seen", "path", "port", "protocol", "success",
		},
		"Attribution": {"credential", "header_names", "host", "path", "saw_placeholder", "saw_real"},
		"Observation": {
			"attribution", "destinations", "proxy_log", "proxy_log_truncated",
			"proxy_log_write_failed", "proxy_warnings", "unattributed_handshakes",
		},
	}
	shapes := map[string]any{
		"Destination": Destination{
			Host: "api.example", IP: "203.0.113.7", Port: 443, Protocol: "https",
			Path: "/v1/chat", Success: true, Denied: true, Count: 1,
			FirstSeen: seen, LastSeen: seen, Channel: observedViaProxy, Failed: 1,
		},
		"Attribution": Attribution{
			Host: "api.example", Path: "/v1/chat", Credential: "EXAMPLE_API_TOKEN",
			HeaderNames: []string{"authorization"}, SawReal: true, SawPlaceholder: true,
		},
		"Observation": Observation{
			Destinations:           []Destination{{Host: "api.example"}},
			Attribution:            []Attribution{{Host: "api.example"}},
			ProxyLog:               "/state/learn/proxy-logs/1763458200-random.log",
			ProxyWarnings:          1,
			UnattributedHandshakes: 1,
			ProxyLogTruncated:      true,
			ProxyLogWriteFailed:    true,
		},
	}
	for name, shape := range shapes {
		if got := jsonKeys(shape); !slices.Equal(got, wantKeys[name]) {
			t.Errorf("%s JSON keys = %v, want %v (hub invariant 3)", name, got, wantKeys[name])
		}
	}
	// Header NAMES are the one credential-adjacent thing the artefact carries.
	encoded, err := json.Marshal(Observation{Attribution: []Attribution{{HeaderNames: []string{"authorization"}}}})
	if err != nil {
		t.Fatalf("marshal observation: %v", err)
	}
	if !strings.Contains(string(encoded), `"authorization"`) {
		t.Fatalf("header names must serialise, got %s", encoded)
	}
}

// Destinations that share a host are ordered by the IP, path, then protocol
// tie-breakers, so the artefact does not depend on insertion order. Each pair
// differs in exactly one field after its predecessor, forcing that tie-breaker.
func TestRecorderOrdersDestinationsByTieBreakers(t *testing.T) {
	cases := []struct {
		name          string
		greaterLesser [2]Destination
	}{
		{
			"IP breaks a host tie",
			[2]Destination{
				{Host: "api.example", IP: "203.0.113.2", Path: "/a", Protocol: "https"},
				{Host: "api.example", IP: "203.0.113.1", Path: "/a", Protocol: "https"},
			},
		},
		{
			"path breaks an IP tie",
			[2]Destination{
				{Host: "api.example", IP: "203.0.113.1", Path: "/b", Protocol: "https"},
				{Host: "api.example", IP: "203.0.113.1", Path: "/a", Protocol: "https"},
			},
		},
		{
			"protocol breaks a path tie",
			[2]Destination{
				{Host: "api.example", IP: "203.0.113.1", Path: "/a", Protocol: "https"},
				{Host: "api.example", IP: "203.0.113.1", Path: "/a", Protocol: "http"},
			},
		},
		{
			"port breaks a protocol tie",
			[2]Destination{
				{Host: "api.example", IP: "203.0.113.1", Path: "/a", Protocol: "https", Port: 8443},
				{Host: "api.example", IP: "203.0.113.1", Path: "/a", Protocol: "https", Port: 443},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r recorder
			for _, destination := range tc.greaterLesser {
				r.observe(
					destination.Host,
					destination.IP,
					destination.Path,
					destination.Protocol,
					destination.Port,
				)
			}

			got := r.result(Observation{}).Destinations
			if len(got) != 2 {
				t.Fatalf("destinations = %+v, want two", got)
			}
			lesser := tc.greaterLesser[1]
			if got[0].IP != lesser.IP || got[0].Path != lesser.Path ||
				got[0].Protocol != lesser.Protocol || got[0].Port != lesser.Port {
				t.Fatalf("first destination = %+v, want the lesser of the pair %+v", got[0], lesser)
			}
		})
	}
}

// Attributions that share a host are ordered by path, so two credentials sent to
// different paths on one host sort deterministically.
func TestRecorderOrdersAttributionsByPath(t *testing.T) {
	var r recorder
	r.observe("api.example", "", "/b", "https", 443)
	r.attribute("api.example", "/b", headersOnly("authorization"))
	r.observe("api.example", "", "/a", "https", 443)
	r.attribute("api.example", "/a", headersOnly("x-api-key"))

	got := r.result(Observation{}).Attribution
	if len(got) != 2 {
		t.Fatalf("attributions = %+v, want two", got)
	}
	if got[0].Path != "/a" || got[1].Path != "/b" {
		t.Fatalf("attribution order = %q, %q, want /a, /b", got[0].Path, got[1].Path)
	}
}

// headersOnly are credential-bearing headers no configured secret matched.
func headersOnly(names ...string) []observedCredential {
	credentials := make([]observedCredential, 0, len(names))
	for _, name := range names {
		credentials = append(credentials, observedCredential{HeaderName: name})
	}
	return credentials
}

// destinationHosts lists the destination hosts in the artefact's order, so a
// test can compare ordering without comparing timestamps.
func destinationHosts(obs Observation) []string {
	hosts := make([]string, 0, len(obs.Destinations))
	for _, destination := range obs.Destinations {
		hosts = append(hosts, destination.Host)
	}
	return hosts
}

// attributionHosts lists the attribution hosts in the artefact's order.
func attributionHosts(obs Observation) []string {
	hosts := make([]string, 0, len(obs.Attribution))
	for _, attribution := range obs.Attribution {
		hosts = append(hosts, attribution.Host)
	}
	return hosts
}

// withoutTimestamps zeroes the observation times so two artefacts recorded at
// different moments can be compared for everything else.
func withoutTimestamps(obs Observation) Observation {
	destinations := make([]Destination, len(obs.Destinations))
	for i, destination := range obs.Destinations {
		destination.FirstSeen = time.Time{}
		destination.LastSeen = time.Time{}
		destinations[i] = destination
	}
	obs.Destinations = destinations
	return obs
}

// jsonKeys lists the JSON keys a value serialises to, sorted.
func jsonKeys(value any) []string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		panic(err)
	}
	keys := make([]string, 0, len(decoded))
	for key := range decoded {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// deny must match a destination on its whole identity: each case varies exactly
// one identity field from the denied identity, so removing that operand from the
// match lets the deny clear the success of an entry it does not name.
func TestRecorderDenyMatchesOnlyExactIdentity(t *testing.T) {
	observed := Destination{Host: "api.example", IP: "203.0.113.7", Path: "/v1/chat", Protocol: "https", Port: 443}
	cases := []struct {
		name                     string
		host, ip, path, protocol string
		port                     uint16
	}{
		{"host differs", "other.example", observed.IP, observed.Path, observed.Protocol, observed.Port},
		{"ip differs", observed.Host, "198.51.100.2", observed.Path, observed.Protocol, observed.Port},
		{"path differs", observed.Host, observed.IP, "/v1/models", observed.Protocol, observed.Port},
		{"protocol differs", observed.Host, observed.IP, observed.Path, "http", observed.Port},
		{"port differs", observed.Host, observed.IP, observed.Path, observed.Protocol, 8443},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r recorder
			entry := r.observe(observed.Host, observed.IP, observed.Path, observed.Protocol, observed.Port)
			entry.Success = true

			r.deny(tc.host, tc.ip, tc.path, tc.protocol, tc.port)

			for _, destination := range r.result(Observation{}).Destinations {
				if destination.Host != observed.Host || destination.IP != observed.IP ||
					destination.Path != observed.Path || destination.Protocol != observed.Protocol ||
					destination.Port != observed.Port {
					continue
				}
				if destination.Denied || !destination.Success {
					t.Fatalf("a deny with a differing identity cleared the observed entry: %+v", destination)
				}
				return
			}
			t.Fatal("the observed destination is missing from the artefact")
		})
	}
}

// A destination is keyed on host, IP, port, path and protocol, so entries
// differing in any one of those stay distinct, and observe records the port it
// is handed.
func TestRecorderKeepsPortAndIdentityDistinct(t *testing.T) {
	var r recorder
	fresh := r.observe("a.example", "203.0.113.7", "/v1/chat", "https", 8443)
	if fresh.Port != 8443 {
		t.Fatalf("destination port = %d, want the observed 8443", fresh.Port)
	}
	r.observe("b.example", "203.0.113.7", "/v1/chat", "https", 8443)  // host differs
	r.observe("a.example", "198.51.100.2", "/v1/chat", "https", 8443) // ip differs
	r.observe("a.example", "203.0.113.7", "/v1/chat", "https", 443)   // port differs

	if got := len(r.result(Observation{}).Destinations); got != 4 {
		t.Fatalf("destinations = %d, want 4: host, ip, and port all identify", got)
	}
}

// Attribution is keyed on the destination's host and path: two credentials to
// one host at different paths, or to different hosts at the same path, stay
// separate entries.
func TestRecorderAttributesSeparatelyPerHostAndPath(t *testing.T) {
	var r recorder
	r.observe("a.example", "", "/v1/chat", "https", 443)
	r.attribute("a.example", "/v1/chat", headersOnly("authorization"))
	r.observe("b.example", "", "/v1/chat", "https", 443)
	r.attribute("b.example", "/v1/chat", headersOnly("cookie"))
	r.observe("a.example", "", "/v1/models", "https", 443)
	r.attribute("a.example", "/v1/models", headersOnly("x-api-key"))

	if got := len(r.result(Observation{}).Attribution); got != 3 {
		t.Fatalf("attributions = %d, want 3: host and path both identify", got)
	}
}

// dedupeDestinations keeps the last entry of each destination identity and
// restores the original relative order, and never merges entries that differ in
// host, IP, port, path, or protocol.
func TestDedupeDestinationsKeepsLastAndFullIdentity(t *testing.T) {
	first := Destination{Host: "a.example", IP: "1.1.1.1", Path: "/a", Protocol: "https", Port: 443, Count: 1}
	last := first
	last.Count = 2
	otherHost := first
	otherHost.Host = "b.example"
	otherIP := first
	otherIP.IP = "2.2.2.2"
	otherPath := first
	otherPath.Path = "/b"
	otherProtocol := first
	otherProtocol.Protocol = "http"
	otherPort := first
	otherPort.Port = 8443

	distinct := []Destination{otherHost, otherIP, otherPath, otherProtocol, otherPort}
	got := dedupeDestinations(append(append([]Destination{}, distinct...), first, last))
	if len(got) != len(distinct)+1 {
		t.Fatalf("dedupeDestinations = %+v, want the duplicate collapsed and every distinct identity kept", got)
	}
	for i, want := range append(append([]Destination{}, distinct...), last) {
		if got[i] != want {
			t.Fatalf("dedupeDestinations[%d] = %+v, want %+v (last wins, original order)", i, got[i], want)
		}
	}
}

// Attributions with different hosts order by host, not by path.
func TestRecorderOrdersAttributionsByHost(t *testing.T) {
	var r recorder
	r.observe("z.example", "", "/a", "https", 443)
	r.attribute("z.example", "/a", headersOnly("authorization"))
	r.observe("a.example", "", "/z", "https", 443)
	r.attribute("a.example", "/z", headersOnly("x-api-key"))

	got := r.result(Observation{}).Attribution
	if len(got) != 2 || got[0].Host != "a.example" || got[1].Host != "z.example" {
		t.Fatalf("attribution order = %+v, want a.example then z.example", got)
	}
}

// Attribution identity is the destination, the credential, and the header, so a
// real value on one header never vouches for a header that carried only a
// placeholder.
func TestRecorderKeepsAttributionIdentitiesApart(t *testing.T) {
	var r recorder
	r.attribute("a.example", "/a", []observedCredential{
		{HeaderName: "authorization", EnvVar: "TOKEN", SawReal: true},
		{HeaderName: "x-api-key", EnvVar: "TOKEN", SawPlaceholder: true},
		{HeaderName: "authorization", EnvVar: "OTHER", SawPlaceholder: true},
	})
	r.attribute("a.example", "/b", []observedCredential{{HeaderName: "authorization", EnvVar: "TOKEN"}})
	r.attribute("b.example", "/a", []observedCredential{{HeaderName: "authorization", EnvVar: "TOKEN"}})

	want := []Attribution{
		{
			Host:           "a.example",
			Path:           "/a",
			Credential:     "OTHER",
			HeaderNames:    []string{"authorization"},
			SawPlaceholder: true,
		},
		{Host: "a.example", Path: "/a", Credential: "TOKEN", HeaderNames: []string{"authorization"}, SawReal: true},
		{Host: "a.example", Path: "/a", Credential: "TOKEN", HeaderNames: []string{"x-api-key"}, SawPlaceholder: true},
		{Host: "a.example", Path: "/b", Credential: "TOKEN", HeaderNames: []string{"authorization"}},
		{Host: "b.example", Path: "/a", Credential: "TOKEN", HeaderNames: []string{"authorization"}},
	}
	if got := r.result(Observation{}).Attribution; !reflect.DeepEqual(got, want) {
		t.Fatalf("attribution = %+v, want %+v", got, want)
	}
}

// A repeated identity keeps every flag it was seen with, whichever came first.
func TestRecorderMergesFlagsOfARepeatedAttribution(t *testing.T) {
	realValue := observedCredential{HeaderName: "authorization", EnvVar: "TOKEN", SawReal: true}
	placeholder := observedCredential{HeaderName: "authorization", EnvVar: "TOKEN", SawPlaceholder: true}
	for name, order := range map[string][]observedCredential{
		"real first":        {realValue, placeholder},
		"placeholder first": {placeholder, realValue},
	} {
		t.Run(name, func(t *testing.T) {
			var r recorder
			r.attribute("a.example", "/a", []observedCredential{order[0]})
			r.attribute("z.example", "/z", append(headersOnly("cookie"), order...))
			r.attribute("a.example", "/a", []observedCredential{order[1]})

			want := []Attribution{
				{
					Host: "a.example", Path: "/a", Credential: "TOKEN", HeaderNames: []string{"authorization"},
					SawReal: true, SawPlaceholder: true,
				},
				{Host: "z.example", Path: "/z", HeaderNames: []string{"cookie"}},
				{
					Host: "z.example", Path: "/z", Credential: "TOKEN", HeaderNames: []string{"authorization"},
					SawReal: true, SawPlaceholder: true,
				},
			}
			if got := r.result(Observation{}).Attribution; !reflect.DeepEqual(got, want) {
				t.Fatalf("attribution = %+v, want %+v", got, want)
			}
		})
	}
}

// result keeps the recorder's entry for an identity both sides carry, and one
// entry of an identity the given artefact repeats.
func TestRecorderResultDedupesGivenAttributions(t *testing.T) {
	var r recorder
	r.attribute("a.example", "/a", []observedCredential{{HeaderName: "cookie", EnvVar: "TOKEN", SawReal: true}})
	other := Attribution{Host: "a.example", Path: "/a", Credential: "TOKEN", HeaderNames: []string{"authorization"}}
	given := Observation{Attribution: []Attribution{
		other,
		{Host: "a.example", Path: "/a", Credential: "TOKEN", HeaderNames: []string{"cookie"}, SawPlaceholder: true},
		other,
	}}

	want := []Attribution{
		other,
		{Host: "a.example", Path: "/a", Credential: "TOKEN", HeaderNames: []string{"cookie"}, SawReal: true},
	}
	if got := r.result(given).Attribution; !reflect.DeepEqual(got, want) {
		t.Fatalf("attribution = %+v, want %+v", got, want)
	}
}

// Attributions are ordered by host, then path, then credential, then header.
func TestCompareAttributionOrder(t *testing.T) {
	want := []Attribution{
		{Host: "a.example", Path: "/a", Credential: "B", HeaderNames: []string{"x"}},
		{Host: "a.example", Path: "/b", Credential: "A", HeaderNames: []string{"b"}},
		{Host: "a.example", Path: "/b", Credential: "B", HeaderNames: []string{"a"}},
		{Host: "a.example", Path: "/b", Credential: "B", HeaderNames: []string{"b"}},
		{Host: "b.example", Path: "/a", Credential: "A", HeaderNames: []string{"a"}},
	}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortFunc(got, compareAttribution)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("sorted = %+v, want %+v (-want +got):\n%s", got, want, diff)
	}
}
