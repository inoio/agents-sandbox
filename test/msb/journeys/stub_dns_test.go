package journeys

import (
	"context"
	"net"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// askDNS sends the stub one query and returns its answer.
func askDNS(t *testing.T, server, name string, queried dnsmessage.Type) dnsmessage.Message {
	t.Helper()
	query, err := (&dnsmessage.Message{
		ID: 4711, RecursionDesired: true,
		Questions: []dnsmessage.Question{
			{Name: dnsmessage.MustNewName(name), Type: queried, Class: dnsmessage.ClassINET},
		},
	}).Pack()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), proxyAnswerTimeout)
	defer cancel()
	connection, err := new(net.Dialer).DialContext(ctx, "udp", server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	if err = connection.SetDeadline(time.Now().Add(proxyAnswerTimeout)); err != nil {
		t.Fatal(err)
	}
	if _, err = connection.Write(query); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, dnsDatagramSize)
	length, err := connection.Read(buffer)
	if err != nil {
		t.Fatal(err)
	}
	var answer dnsmessage.Message
	if err = answer.Unpack(buffer[:length]); err != nil {
		t.Fatal(err)
	}
	if answer.ID != 4711 || !answer.Response {
		t.Fatalf("header = %+v, want the response to query 4711", answer.Header)
	}
	return answer
}

func TestDNSStubGivesItsNameALongLivedPublicAddress(t *testing.T) {
	t.Parallel()
	server, err := startDNSStub(t, claudeSeedKeyHost)
	if err != nil {
		t.Fatal(err)
	}
	answer := askDNS(t, server, "API.Anthropic.com.", dnsmessage.TypeA)
	if answer.RCode != dnsmessage.RCodeSuccess || len(answer.Answers) != 1 {
		t.Fatalf("answer = %+v, want one address", answer)
	}
	if ttl := answer.Answers[0].Header.TTL; ttl != 3600 {
		t.Errorf("TTL = %d, want one hour", ttl)
	}
	address, ok := answer.Answers[0].Body.(*dnsmessage.AResource)
	if !ok || net.IP(address.A[:]).String() != "203.0.113.1" {
		t.Errorf("address = %v, want 203.0.113.1", answer.Answers[0].Body)
	}
}

// A client asking for IPv6 must not take the name for missing.
func TestDNSStubKnowsItsNameHasNoOtherRecords(t *testing.T) {
	t.Parallel()
	server, err := startDNSStub(t, claudeSeedKeyHost)
	if err != nil {
		t.Fatal(err)
	}
	answer := askDNS(t, server, claudeSeedKeyHost+".", dnsmessage.TypeAAAA)
	if answer.RCode != dnsmessage.RCodeSuccess || len(answer.Answers) != 0 {
		t.Errorf("answer = %+v, want success without records", answer)
	}
}

func TestDNSStubKnowsNoOtherName(t *testing.T) {
	t.Parallel()
	server, err := startDNSStub(t, claudeSeedKeyHost)
	if err != nil {
		t.Fatal(err)
	}
	answer := askDNS(t, server, upstreamCodexHost+".", dnsmessage.TypeA)
	if answer.RCode != dnsmessage.RCodeNameError || len(answer.Answers) != 0 {
		t.Errorf("answer = %+v, want no such name", answer)
	}
}

// packQuery packs a query with one A question per name.
func packQuery(t *testing.T, id uint16, names ...string) []byte {
	t.Helper()
	query := dnsmessage.Message{ID: id}
	for _, name := range names {
		query.Questions = append(query.Questions, dnsmessage.Question{
			Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET,
		})
	}
	packed, err := query.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return packed
}

// The stub handles datagrams in order, so the first answer after the ones it is
// to drop shows both that they got none and that it still serves.
func TestDNSStubDropsWhatIsNotOneQuestion(t *testing.T) {
	t.Parallel()
	server, err := startDNSStub(t, claudeSeedKeyHost)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), proxyAnswerTimeout)
	defer cancel()
	connection, err := new(net.Dialer).DialContext(ctx, "udp", server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	if err = connection.SetDeadline(time.Now().Add(proxyAnswerTimeout)); err != nil {
		t.Fatal(err)
	}
	name := claudeSeedKeyHost + "."
	for _, datagram := range [][]byte{
		[]byte("garbage"),
		packQuery(t, 1),
		packQuery(t, 2, name, name),
		packQuery(t, 3, name),
	} {
		if _, err = connection.Write(datagram); err != nil {
			t.Fatal(err)
		}
	}
	buffer := make([]byte, dnsDatagramSize)
	length, err := connection.Read(buffer)
	if err != nil {
		t.Fatal(err)
	}
	var answer dnsmessage.Message
	if err = answer.Unpack(buffer[:length]); err != nil {
		t.Fatal(err)
	}
	if answer.ID != 3 {
		t.Errorf("first answer is to query %d, want 3", answer.ID)
	}
}

func TestDNSStubStopsServingOnceClosed(t *testing.T) {
	t.Parallel()
	//testenv:allow a listener closed at once, for the server to find closed
	listener, err := new(net.ListenConfig).ListenPacket(t.Context(), "udp", net.JoinHostPort(stubLoopback, "0"))
	if err != nil {
		t.Fatal(err)
	}
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() {
		serveDNS(listener, claudeSeedKeyHost+".")
		close(served)
	}()
	select {
	case <-served:
	case <-time.After(proxyAnswerTimeout):
		t.Fatal("the server goes on after its listener closed")
	}
}

func TestDNSStubReleasesItsPortOnCleanup(t *testing.T) {
	// Not parallel: the test rebinds the ephemeral port the stub just released,
	// which another parallel test could acquire first.
	tb := &recordingTB{}
	server, err := startDNSStub(tb, claudeSeedKeyHost)
	if err != nil {
		t.Fatal(err)
	}
	for _, cleanup := range tb.cleanups {
		cleanup()
	}
	//testenv:allow rebinding shows that the stub's listener is closed
	listener, err := new(net.ListenConfig).ListenPacket(t.Context(), "udp", server)
	if err != nil {
		t.Fatalf("the stub still holds its port: %v", err)
	}
	_ = listener.Close()
}
