package oauth

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testDNSServer answers TXT queries for one name on a loopback address, so a
// lookup can be exercised without touching the machine's resolver.
type testDNSServer struct {
	udp net.PacketConn
	tcp net.Listener
	txt string
	// truncateUDP makes the UDP answer carry the TC flag and no records, which
	// is how a real server asks for the query to be retried over TCP.
	truncateUDP bool

	udpQueries atomic.Int32
	tcpQueries atomic.Int32
}

func newTestDNSServer(t *testing.T, txt string, truncateUDP bool) *testDNSServer {
	t.Helper()
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	// Go retries a truncated answer over TCP on the same address, so the TCP
	// listener must share the UDP port.
	tcp, err := net.Listen("tcp", udp.LocalAddr().String())
	if err != nil {
		udp.Close()
		t.Fatalf("listen tcp: %v", err)
	}
	server := &testDNSServer{udp: udp, tcp: tcp, txt: txt, truncateUDP: truncateUDP}
	t.Cleanup(func() {
		server.udp.Close()
		server.tcp.Close()
	})
	go server.serveUDP()
	go server.serveTCP()
	return server
}

// addr is the server address a lookup should be given.
func (s *testDNSServer) addr(t *testing.T) netip.AddrPort {
	t.Helper()
	addr, err := netip.ParseAddrPort(s.udp.LocalAddr().String())
	if err != nil {
		t.Fatalf("parse server address: %v", err)
	}
	return addr
}

func (s *testDNSServer) serveUDP() {
	for {
		buf := make([]byte, 512)
		n, from, err := s.udp.ReadFrom(buf)
		if err != nil {
			return
		}
		s.udpQueries.Add(1)
		answer, ok := s.answer(buf[:n], false)
		if !ok {
			continue
		}
		if _, err := s.udp.WriteTo(answer, from); err != nil {
			return
		}
	}
}

func (s *testDNSServer) serveTCP() {
	for {
		conn, err := s.tcp.Accept()
		if err != nil {
			return
		}
		go func(conn net.Conn) {
			defer conn.Close()
			for {
				var length [2]byte
				if _, err := io.ReadFull(conn, length[:]); err != nil {
					return
				}
				query := make([]byte, binary.BigEndian.Uint16(length[:]))
				if _, err := io.ReadFull(conn, query); err != nil {
					return
				}
				s.tcpQueries.Add(1)
				answer, ok := s.answer(query, true)
				if !ok {
					return
				}
				message := make([]byte, 2+len(answer))
				binary.BigEndian.PutUint16(message, uint16(len(answer)))
				copy(message[2:], answer)
				if _, err := conn.Write(message); err != nil {
					return
				}
			}
		}(conn)
	}
}

// answer echoes the question and appends the configured TXT record.
func (s *testDNSServer) answer(query []byte, tcp bool) ([]byte, bool) {
	end, ok := questionEnd(query)
	if !ok {
		return nil, false
	}
	answer := make([]byte, end, end+64)
	copy(answer, query[:end])
	answer[2] = 0x84 // QR: this is a response. AA: we are authoritative.
	answer[3] = 0
	answer[6], answer[7] = 0, 0
	if s.truncateUDP && !tcp {
		answer[2] |= 0x02 // TC: retry over TCP.
		return answer, true
	}
	answer[7] = 1 // one answer record
	// Name pointer to the question, type TXT, class IN, TTL 60.
	record := []byte{0xC0, 0x0C, 0x00, 0x10, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3C}
	// One <length, bytes> character-string.
	record = append(record, 0, byte(1+len(s.txt)), byte(len(s.txt)))
	record = append(record, s.txt...)
	answer = append(answer, record...)
	if len(s.txt) > 255 {
		return nil, false
	}
	return answer, true
}

// questionEnd returns the offset just past the question section of a DNS query.
func questionEnd(query []byte) (int, bool) {
	if len(query) < 12 {
		return 0, false
	}
	offset := 12
	for {
		if offset >= len(query) {
			return 0, false
		}
		label := int(query[offset])
		if label == 0 {
			offset++
			break
		}
		// Queries never use the compression pointers a response may carry.
		if label&0xC0 != 0 {
			return 0, false
		}
		offset += 1 + label
	}
	if offset+4 > len(query) {
		return 0, false
	}
	return offset + 4, true
}

func TestTXTLookupServers(t *testing.T) {
	servers, err := dnsAddrPorts([]string{"1.1.1.1", " ", "2606:4700:4700::1111", "fe80::1%wlan0"})
	if err != nil {
		t.Fatalf("dnsAddrPorts: %v", err)
	}
	want := []netip.AddrPort{
		netip.MustParseAddrPort("1.1.1.1:53"),
		netip.MustParseAddrPort("[2606:4700:4700::1111]:53"),
		netip.MustParseAddrPort("[fe80::1%wlan0]:53"),
	}
	if len(servers) != len(want) {
		t.Fatalf("servers = %v, want %v", servers, want)
	}
	for i := range want {
		if servers[i] != want[i] {
			t.Fatalf("server %d = %v, want %v", i, servers[i], want[i])
		}
	}
}

func TestTXTLookupRejectsUnusableServers(t *testing.T) {
	for _, servers := range [][]string{
		nil,
		{},
		{""},
		{"   "},
		// A name would have to go through the resolver being replaced.
		{"dns.google"},
		// Ports are fixed at 53: the app supplies the device's servers as IPs.
		{"1.1.1.1:53"},
		{"1.1.1.1."},
		{"1.1.1.999"},
	} {
		t.Run(strings.Join(servers, ","), func(t *testing.T) {
			if _, err := TXTLookup(servers); !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("error = %v, want ErrInvalidInput", err)
			}
		})
	}
}

func TestTXTLookupQueriesTheGivenServer(t *testing.T) {
	const txt = "did=did:plc:alice123"
	server := newTestDNSServer(t, txt, false)
	lookup := txtLookup([]netip.AddrPort{server.addr(t)})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := lookup(ctx, "_atproto.alice.test")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if len(got) != 1 || got[0] != txt {
		t.Fatalf("records = %q, want [%q]", got, txt)
	}
	if server.udpQueries.Load() == 0 {
		t.Fatal("the given server was never queried")
	}
}

func TestTXTLookupRetriesOverTCP(t *testing.T) {
	const txt = "did=did:plc:alice123"
	server := newTestDNSServer(t, txt, true)
	lookup := txtLookup([]netip.AddrPort{server.addr(t)})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	got, err := lookup(ctx, "_atproto.alice.test")
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if len(got) != 1 || got[0] != txt {
		t.Fatalf("records = %q, want [%q]", got, txt)
	}
	if server.tcpQueries.Load() == 0 {
		t.Fatal("a truncated answer did not fall back to TCP")
	}
}
