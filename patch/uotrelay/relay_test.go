package uotrelay

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
)

// The client side in these tests is sing's own UoT client code, which is what
// sing-box runs. A reply that comes back intact therefore shows the relay
// agrees with sing-box on the wire format.

const replyTimeout = 2 * time.Second

// echoServer answers every datagram with the same payload.
func echoServer(t *testing.T) *net.UDPAddr {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			n, from, err := conn.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			_, _ = conn.WriteToUDP(buffer[:n], from)
		}
	}()
	return conn.LocalAddr().(*net.UDPAddr)
}

func allowAll(string, net.IP, uint16) bool { return true }

// dial opens a session the way a sing-box client would for the given version.
func dial(t *testing.T, version uint8, allow Allow, connect bool, destination M.Socksaddr) *uot.Conn {
	t.Helper()
	magic := uot.MagicAddress
	if version == uot.LegacyVersion {
		magic = uot.LegacyMagicAddress
	}
	tunnel, err := Dial(magic, allow)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tunnel.Close() })
	client := uot.Client{Version: version}
	conn, err := client.DialConn(tunnel, connect, destination)
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func expectEcho(t *testing.T, conn *uot.Conn, to net.Addr, payload string) {
	t.Helper()
	if _, err := conn.WriteTo([]byte(payload), to); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(replyTimeout))
	buffer := make([]byte, 2048)
	n, from, err := conn.ReadFrom(buffer)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := string(buffer[:n]); got != payload {
		t.Fatalf("payload: got %q, want %q", got, payload)
	}
	if from.String() != to.String() {
		t.Fatalf("source address: got %s, want %s", from, to)
	}
}

func expectNoReply(t *testing.T, conn *uot.Conn, to net.Addr) {
	t.Helper()
	if _, err := conn.WriteTo([]byte("should be dropped"), to); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	_, _, err := conn.ReadFrom(make([]byte, 2048))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected no reply, got err=%v", err)
	}
}

func TestMagicAddress(t *testing.T) {
	for host, want := range map[string]bool{
		"sp.v2.udp-over-tcp.arpa": true,
		"sp.udp-over-tcp.arpa":    true,
		"example.com":             false,
		"":                        false,
	} {
		if got := IsMagicAddress(host); got != want {
			t.Errorf("IsMagicAddress(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestClientEOFUnblocksRead(t *testing.T) {
	for _, host := range []string{uot.LegacyMagicAddress, uot.MagicAddress} {
		t.Run(host, func(t *testing.T) {
			conn, err := Dial(host, allowAll)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := conn.SetReadDeadline(time.Now().Add(replyTimeout)); err != nil {
				t.Fatal(err)
			}

			// Match forwardproxy's dualStream when the client stops sending.
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				if err := cw.CloseWrite(); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, io.EOF) {
				t.Fatalf("expected tunnel to close after client EOF, got %v", err)
			}
		})
	}
}

func TestVersion2PerPacketDestination(t *testing.T) {
	echo := echoServer(t)
	conn := dial(t, uot.Version, allowAll, false, M.SocksaddrFromNet(echo))
	expectEcho(t, conn, echo, "first")
	expectEcho(t, conn, echo, "second")
}

func TestVersion2Connect(t *testing.T) {
	echo := echoServer(t)
	conn := dial(t, uot.Version, allowAll, true, M.SocksaddrFromNet(echo))
	expectEcho(t, conn, echo, "connected")
}

func TestVersion1(t *testing.T) {
	echo := echoServer(t)
	conn := dial(t, uot.LegacyVersion, allowAll, false, M.SocksaddrFromNet(echo))
	expectEcho(t, conn, echo, "legacy")
}

func TestDomainDestination(t *testing.T) {
	echo := echoServer(t)
	// "localhost" may resolve to ::1 first. The echo server only listens on
	// IPv4, so allowing IPv4 alone also checks that the relay moves on to the
	// next resolved address.
	ipv4Only := func(_ string, ip net.IP, _ uint16) bool { return ip.To4() != nil }
	conn := dial(t, uot.Version, ipv4Only, false, M.SocksaddrFromNet(echo))
	if err := conn.WritePacket(buf.As([]byte("by name")), M.Socksaddr{Fqdn: "localhost", Port: uint16(echo.Port)}); err != nil {
		t.Fatalf("write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(replyTimeout))
	buffer := make([]byte, 2048)
	n, _, err := conn.ReadFrom(buffer)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := string(buffer[:n]); got != "by name" {
		t.Fatalf("payload: got %q", got)
	}
}

func TestDeniedDestinationIsDroppedAndSessionSurvives(t *testing.T) {
	allowed := echoServer(t)
	denied := echoServer(t)
	allow := func(_ string, _ net.IP, port uint16) bool { return int(port) == allowed.Port }
	conn := dial(t, uot.Version, allow, false, M.SocksaddrFromNet(allowed))
	expectNoReply(t, conn, denied)
	expectEcho(t, conn, allowed, "still alive")
}

func TestDeniedConnectClosesSession(t *testing.T) {
	echo := echoServer(t)
	denyAll := func(string, net.IP, uint16) bool { return false }
	conn := dial(t, uot.Version, denyAll, true, M.SocksaddrFromNet(echo))
	_ = conn.SetReadDeadline(time.Now().Add(replyTimeout))
	if _, _, err := conn.ReadFrom(make([]byte, 16)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected the session to be closed, got err=%v", err)
	}
}

// Each reply must reach the proxy as one Read. The proxy flushes after every
// Read, so a reply split into address, length and payload would leave as three
// small frames on the wire.
func TestReplyArrivesAsOneFrame(t *testing.T) {
	echo := echoServer(t)
	tunnel, err := Dial(uot.MagicAddress, allowAll)
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Close()

	destination := M.SocksaddrFromNet(echo)
	payload := []byte("one frame please")
	if err := uot.WriteRequest(tunnel, uot.Request{Destination: destination}); err != nil {
		t.Fatal(err)
	}
	var frame bytes.Buffer
	if err := uot.AddrParser.WriteAddrPort(&frame, destination); err != nil {
		t.Fatal(err)
	}
	frame.Write([]byte{byte(len(payload) >> 8), byte(len(payload))})
	frame.Write(payload)
	if _, err := tunnel.Write(frame.Bytes()); err != nil {
		t.Fatal(err)
	}

	_ = tunnel.SetReadDeadline(time.Now().Add(replyTimeout))
	buffer := make([]byte, 65535)
	n, err := tunnel.Read(buffer)
	if err != nil {
		t.Fatal(err)
	}
	// The reply carries the echo server's address, which has the same encoded
	// size as the destination we sent to.
	if n != frame.Len() {
		t.Fatalf("first Read returned %d bytes, want the whole %d-byte frame", n, frame.Len())
	}
	if !bytes.Equal(buffer[:n], frame.Bytes()) {
		t.Fatalf("reply frame differs from the frame that was sent")
	}
}
