package journeys

import (
	"context"
	"fmt"
	"math"
	"net"
	"strings"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

const (
	// stubDNSTTL outlasts a journey. The runtime substitutes a secret only while
	// the answer that named the destination lives, which a client's own address
	// cache may outlast.
	stubDNSTTL = 3600
	// dnsDatagramSize holds any UDP payload.
	dnsDatagramSize = math.MaxUint16
)

// stubDNSAddress is from TEST-NET-3: the public profile admits it and nothing
// routes it.
var stubDNSAddress = [4]byte{203, 0, 113, 1}

// startDNSStub serves DNS over UDP on loopback, knowing host and no other name.
// It returns its host:port.
func startDNSStub(tb driver.TB, host string) (string, error) {
	//testenv:allow the stub is a real host-side listener the sandbox runtime queries
	listener, err := new(net.ListenConfig).ListenPacket(
		context.Background(), "udp", net.JoinHostPort(stubLoopback, "0"),
	)
	// gomutants:disable-next-line BRANCH_IF reason="listening on an ephemeral loopback port cannot be made to fail in a test"
	if err != nil {
		return "", fmt.Errorf("start the DNS stub: %w", err)
	}
	tb.Cleanup(func() { _ = listener.Close() })
	go serveDNS(listener, host+".")
	return listener.LocalAddr().String(), nil
}

// serveDNS answers queries until the listener is closed.
func serveDNS(listener net.PacketConn, name string) {
	buffer := make([]byte, dnsDatagramSize)
	for {
		length, client, err := listener.ReadFrom(buffer)
		if err != nil {
			return
		}
		var query dnsmessage.Message
		if query.Unpack(buffer[:length]) != nil || len(query.Questions) != 1 {
			continue
		}
		answer := answerDNS(query, name)
		if packed, err := answer.Pack(); err == nil {
			// A lost answer is the client's to ask for again.
			_, _ = listener.WriteTo(packed, client)
		}
	}
}

// answerDNS answers a query of one question for a server that knows name.
func answerDNS(query dnsmessage.Message, name string) dnsmessage.Message {
	question := query.Questions[0]
	answer := dnsmessage.Message{
		ID:                 query.ID,
		Response:           true,
		RecursionDesired:   query.RecursionDesired,
		RecursionAvailable: true,
		Questions:          query.Questions,
	}
	switch {
	case !strings.EqualFold(question.Name.String(), name):
		answer.RCode = dnsmessage.RCodeNameError
	case question.Type == dnsmessage.TypeA:
		answer.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: question.Name, Class: question.Class, TTL: stubDNSTTL},
			Body:   &dnsmessage.AResource{A: stubDNSAddress},
		}}
	}
	return answer
}
