package journeys

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
)

// stubOriginEnv overrides the advertised destination origin (scheme://host) the
// provider config points the agent at. The stub always binds host loopback on an
// ephemeral port; only the *advertised* origin changes. Unset (or invalid) uses
// stubOriginDefault.
const stubOriginEnv = "AGENTS_SANDBOX_JOURNEYS_STUB_ORIGIN"

// stubOriginDefault is the advertised destination a run uses with no override:
// microsandbox's host gateway name, which a VM reaches under the `host` network
// profile and which lands on the host's loopback listener. Host-gateway traffic
// does not pass the learn-mode observation proxy, so a turn to it completes but
// is not observed; StartProxiedStubProvider serves the journeys that need that.
const stubOriginDefault = "http://" + stubGatewayHost

// stubGatewayHost is microsandbox's name for the host machine inside a VM.
const stubGatewayHost = "host.microsandbox.internal"

// stubOrigin returns the advertised destination origin, from stubOriginEnv when
// it names a usable http(s) origin, else stubOriginDefault.
func stubOrigin() string {
	//testenv:allow the stub provider reads its own advertised-route override
	return stubOriginFromValue(os.Getenv(stubOriginEnv))
}

// stubAdvertisedHost is the host part of the advertised origin the stub points
// agents at, so a journey scopes its credential assertion to the route the run
// actually used (the default, or a host accept's override). It reads the same
// override stubOrigin does, and an origin with no host yields "".
func stubAdvertisedHost() string {
	parsed, err := url.Parse(stubOrigin())
	if err != nil || parsed.Hostname() == "" {
		return ""
	}
	return parsed.Hostname()
}

// stubOriginFromValue parses an advertised-origin override: an http(s) URL with
// a host yields scheme://hostname (its port, userinfo, and path are dropped,
// because the listener's own port is always used); anything else yields
// stubOriginDefault. An IPv6 literal host is re-bracketed, so `http://[::1]`
// round-trips rather than re-emitting the invalid `http://::1`. Kept pure so it
// is testable without the host.
func stubOriginFromValue(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Hostname() == "" {
		return stubOriginDefault
	}
	switch parsed.Scheme {
	case "http", "https":
		return parsed.Scheme + "://" + bracketedHost(parsed.Hostname())
	default:
		return stubOriginDefault
	}
}

// bracketedHost wraps an IPv6 literal host in brackets, so an origin URL is
// valid; every other host is returned unchanged. url.Hostname strips the
// brackets, which must be restored when the host is emitted in a URL.
func bracketedHost(hostname string) string {
	if strings.Contains(hostname, ":") {
		return "[" + hostname + "]"
	}
	return hostname
}

// dockerBridgeName is the interface of docker's default bridge. Its address is not
// on the host's LAN, so a peer there reaches the stub only over an explicit route.
const dockerBridgeName = "docker0"

// hostInterface is one host network interface and its addresses.
type hostInterface struct {
	name  string
	up    bool
	addrs []netip.Addr
}

// proxiedStubAddress returns the host address a proxied stub listens on and
// advertises. microsandbox admits the host's own interface addresses under the
// `host` profile and, unlike the gateway's, does not rewrite them, so its
// outbound proxy carries the connection. It is a seam, so a test needs no such
// address.
var proxiedStubAddress = func() (netip.Addr, error) {
	//testenv:allow a proxied stub needs a real host address the VM can dial
	interfaces, err := net.Interfaces()
	if err != nil {
		return netip.Addr{}, fmt.Errorf("list the host's network interfaces: %w", err)
	}
	var candidates []hostInterface
	for _, networkInterface := range interfaces {
		if networkInterface.Flags&net.FlagPointToPoint != 0 {
			continue // a VPN's address is the wrong network to serve a stub on
		}
		// An interface that vanished since it was listed has no address to use.
		addrs, _ := networkInterface.Addrs()
		candidate := hostInterface{name: networkInterface.Name, up: networkInterface.Flags&net.FlagUp != 0}
		for _, addr := range addrs {
			if prefix, err := netip.ParsePrefix(addr.String()); err == nil {
				candidate.addrs = append(candidate.addrs, prefix.Addr())
			}
		}
		candidates = append(candidates, candidate)
	}
	return chooseProxiedStubAddress(candidates)
}

// chooseProxiedStubAddress picks the private IPv4 address of docker's bridge, or
// else the first one of an interface that is up.
func chooseProxiedStubAddress(interfaces []hostInterface) (netip.Addr, error) {
	var chosen netip.Addr
	for _, candidate := range interfaces {
		if !candidate.up {
			continue
		}
		for _, addr := range candidate.addrs {
			if !addr.Is4() || !addr.IsPrivate() {
				continue
			}
			if candidate.name == dockerBridgeName {
				return addr, nil
			}
			if !chosen.IsValid() {
				chosen = addr
			}
		}
	}
	if !chosen.IsValid() {
		return netip.Addr{}, errors.New(
			"no interface of the host has a private IPv4 address to serve a proxied stub on",
		)
	}
	return chosen, nil
}
