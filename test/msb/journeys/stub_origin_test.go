package journeys

import (
	"errors"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

// TestStubOriginFromValue pins the advertised-route override: a valid
// http(s) origin is kept (port and any path dropped), and anything else falls
// back to the documented placeholder, so an unset or malformed override can
// never expose the stub on a surprising scheme or host.
func TestStubOriginFromValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{name: "unset", in: "", want: stubOriginDefault},
		{name: "blank", in: "   ", want: stubOriginDefault},
		{name: "loopback http", in: "http://127.0.0.1", want: "http://127.0.0.1"},
		{name: "loopback https", in: "https://127.0.0.1", want: "https://127.0.0.1"},
		{name: "host http", in: "http://stub.internal", want: "http://stub.internal"},
		{name: "port dropped", in: "http://127.0.0.1:8080", want: "http://127.0.0.1"},
		{name: "userinfo and path dropped", in: "https://user:pass@host/path", want: "https://host"},
		{name: "ipv6 literal", in: "http://[::1]", want: "http://[::1]"},
		{name: "ipv6 literal with port", in: "https://[2001:db8::1]:8443", want: "https://[2001:db8::1]"},
		{name: "unsupported scheme", in: "ftp://host", want: stubOriginDefault},
		{name: "no host", in: "https://", want: stubOriginDefault},
		{name: "not a url", in: "not a url", want: stubOriginDefault},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := stubOriginFromValue(tc.in); got != tc.want {
				t.Errorf("stubOriginFromValue(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestStubAdvertisedHostTracksTheOrigin pins that the host a journey scopes its
// credential assertion to is the advertised origin's host (the default, or a
// host accept's override), so the asserted host and env.secret.yaml's scoping
// host cannot disagree.
func TestStubAdvertisedHostTracksTheOrigin(t *testing.T) {
	t.Setenv(stubOriginEnv, "https://stub.example:8443/path")
	if got, want := stubAdvertisedHost(), "stub.example"; got != want {
		t.Errorf("stubAdvertisedHost() = %q, want %q", got, want)
	}
}

func TestChooseProxiedStubAddress(t *testing.T) {
	t.Parallel()
	addrs := func(values ...string) []netip.Addr {
		var parsed []netip.Addr
		for _, value := range values {
			parsed = append(parsed, netip.MustParseAddr(value))
		}
		return parsed
	}
	lan := hostInterface{name: "eth0", up: true, addrs: addrs("fe80::1", "192.168.0.7")}
	other := hostInterface{name: "wlan0", up: true, addrs: addrs("10.0.0.7")}
	docker := hostInterface{name: dockerBridgeName, up: true, addrs: addrs("172.17.0.1")}
	down := docker
	down.up = false
	for name, tc := range map[string]struct {
		interfaces []hostInterface
		want       string
	}{
		"docker's bridge is preferred": {[]hostInterface{lan, docker}, "172.17.0.1"},
		"the first one otherwise":      {[]hostInterface{lan, other}, "192.168.0.7"},
		"a bridge that is down":        {[]hostInterface{down, other}, "10.0.0.7"},
		"neither loopback nor public": {
			[]hostInterface{{name: "lo", up: true, addrs: addrs("127.0.0.1", "8.8.8.8", "fd00::1")}, other}, "10.0.0.7",
		},
		"none": {[]hostInterface{down}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := chooseProxiedStubAddress(tc.interfaces)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("address = %v, want an error", got)
				}
				return
			}
			if err != nil || got != netip.MustParseAddr(tc.want) {
				t.Fatalf("address = %v (%v), want %s", got, err, tc.want)
			}
		})
	}
}

func TestProxiedStubServesOnTheChosenAddress(t *testing.T) {
	t.Parallel()
	original := proxiedStubAddress
	t.Cleanup(func() { proxiedStubAddress = original })
	c := &Context{TB: t, Agent: opencode2AgentName, Harness: opencode2Harness, Home: t.TempDir()}

	unavailable := errors.New("no address")
	proxiedStubAddress = func() (netip.Addr, error) { return netip.Addr{}, unavailable }
	if err := StepSeedProxiedStub().Run(c); !errors.Is(err, unavailable) {
		t.Fatalf("err = %v, want %v", err, unavailable)
	}

	proxiedStubAddress = func() (netip.Addr, error) { return netip.MustParseAddr(stubLoopback), nil }
	if err := StepSeedProxiedStub().Run(c); err != nil {
		t.Fatal(err)
	}
	advertised, err := url.Parse(c.Stub.Addr())
	if err != nil || advertised.Scheme != "http" || advertised.Host != c.Stub.(*stubProvider).listener.Addr().String() {
		t.Errorf("advertised = %q (%v), want HTTP at the listener", c.Stub.Addr(), err)
	}
	if _, err := os.Stat(filepath.Join(c.Home, "config", launcherConfigDirName, "config.json")); err != nil {
		t.Errorf("the launcher config is not seeded: %v", err)
	}
}
