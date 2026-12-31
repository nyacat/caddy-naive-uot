// Package uotrelay serves sing-box "UDP over TCP" (UoT) sessions.
//
// A UoT client does not ask its proxy for a real destination. It asks for a TCP
// tunnel to a magic hostname and then sends UDP datagrams through that tunnel,
// each one framed with its destination address and length. This package decodes
// those frames, sends the datagrams from a local UDP socket, and frames the
// replies on the way back.
//
// The wire format is implemented by github.com/sagernet/sing/common/uot, the
// same code sing-box itself uses, so both protocol versions stay compatible
// with sing-box clients.
package uotrelay

import (
	"context"
	"net"
	"net/netip"
	"time"

	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"
)

// lookupTimeout bounds one DNS lookup for a datagram addressed to a domain name.
const lookupTimeout = 5 * time.Second

// maxCachedNames bounds the per-session DNS cache. A session that names more
// domains than this still works; the extra names are looked up every time.
const maxCachedNames = 256

// IsMagicAddress reports whether host is one of the hostnames a UoT client
// connects to in place of a real destination.
func IsMagicAddress(host string) bool {
	return host == uot.MagicAddress || host == uot.LegacyMagicAddress
}

// Allow decides whether a datagram may be sent to ip:port. host is what the
// client asked for: a domain name, or the textual form of ip.
type Allow func(host string, ip net.IP, port uint16) bool

// Dial starts a UoT session for a client that connected to the magic hostname
// host. It returns the proxy's end of the tunnel: the proxy writes what the
// client sent and reads what the client should receive, exactly as it would
// with a TCP connection to a real destination. Closing it ends the session.
func Dial(host string, allow Allow) (net.Conn, error) {
	udpConn, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, err
	}
	tunnel, stream := net.Pipe()
	go serve(stream, udpConn, host == uot.MagicAddress, allow)
	return uotTunnel{tunnel}, nil
}

// dualStream calls CloseWrite when the client stops sending. A pipe cannot
// half-close, and UDP has no EOF to unblock the other direction.
type uotTunnel struct{ net.Conn }

func (t uotTunnel) CloseWrite() error {
	return t.Close()
}

func serve(stream net.Conn, udpConn *net.UDPConn, version2 bool, allow Allow) {
	defer stream.Close()
	defer udpConn.Close()

	// Version 2 opens with a header saying whether every datagram goes to one
	// fixed destination ("connect" mode) or each carries its own. Version 1 has
	// no header and always carries a destination per datagram.
	var request uot.Request
	if version2 {
		header, err := uot.ReadRequest(stream)
		if err != nil {
			return
		}
		request = *header
	}
	conn := uot.NewConn(stream, request)
	names := resolver{allow: allow, cache: make(map[string][]netip.Addr)}

	var fixed netip.AddrPort
	if request.IsConnect {
		var ok bool
		if fixed, ok = names.resolve(request.Destination); !ok {
			return
		}
	}

	go func() {
		defer stream.Close()
		defer udpConn.Close()
		buffer := make([]byte, 65535)
		for {
			n, from, err := udpConn.ReadFromUDPAddrPort(buffer)
			if err != nil {
				return
			}
			// The socket is dual-stack, so IPv4 peers arrive as IPv4-mapped
			// IPv6 addresses. The client must see them as plain IPv4.
			from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
			if request.IsConnect && from != fixed {
				continue
			}
			// uot.Conn writes address, length and payload in a single Write, so
			// each reply reaches the client as one frame.
			if _, err := conn.WriteTo(buffer[:n], net.UDPAddrFromAddrPort(from)); err != nil {
				return
			}
		}
	}()

	buffer := buf.NewPacket()
	defer buffer.Release()
	for {
		buffer.Reset()
		destination, err := conn.ReadPacket(buffer)
		if err != nil {
			return
		}
		target := fixed
		if !request.IsConnect {
			var ok bool
			if target, ok = names.resolve(destination); !ok {
				// Not allowed or not resolvable: drop this datagram only. Its
				// payload has been consumed, so the stream stays in frame.
				continue
			}
		}
		// A failed send (for example an unreachable network) loses one datagram,
		// as UDP would. It is not a reason to end the session.
		_, _ = udpConn.WriteToUDPAddrPort(buffer.Bytes(), target)
	}
}

// resolver turns the destination of a datagram into an address the session is
// allowed to send to, looking up domain names at most once per session.
type resolver struct {
	allow Allow
	cache map[string][]netip.Addr
}

func (r *resolver) resolve(destination M.Socksaddr) (netip.AddrPort, bool) {
	if !destination.IsFqdn() {
		addr := destination.Addr.Unmap()
		if !addr.IsValid() || !r.allow(addr.String(), addr.AsSlice(), destination.Port) {
			return netip.AddrPort{}, false
		}
		return netip.AddrPortFrom(addr, destination.Port), true
	}
	for _, addr := range r.lookup(destination.Fqdn) {
		if r.allow(destination.Fqdn, addr.AsSlice(), destination.Port) {
			return netip.AddrPortFrom(addr, destination.Port), true
		}
	}
	return netip.AddrPort{}, false
}

func (r *resolver) lookup(name string) []netip.Addr {
	if addrs, ok := r.cache[name]; ok {
		return addrs
	}
	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	// A failed lookup is cached as "no addresses" too, so a name that does not
	// resolve costs one lookup per session instead of one per datagram.
	addrs, _ := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	for i := range addrs {
		addrs[i] = addrs[i].Unmap()
	}
	if len(r.cache) < maxCachedNames {
		r.cache[name] = addrs
	}
	return addrs
}
