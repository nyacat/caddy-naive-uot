package forwardproxy

import (
	"errors"
	"net"
	"net/http"
	"strconv"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"github.com/caddyserver/forwardproxy/uotrelay"
)

// dialUoT answers a CONNECT to a sing-box "UDP over TCP" magic hostname. It
// returns a connection that the CONNECT handler treats like any other target,
// while the other end relays the client's UDP datagrams.
//
// Datagram destinations are chosen by the client frame by frame, so they are
// checked here against the same port list and ACL as CONNECT targets.
func (h Handler) dialUoT(host string) (net.Conn, error) {
	if h.upstream != nil {
		// An HTTP proxy upstream cannot carry UDP, and sending the datagrams
		// from this host instead would silently bypass that upstream.
		return nil, caddyhttp.Error(http.StatusBadGateway,
			errors.New("UDP over TCP is not available when an upstream proxy is configured"))
	}
	return uotrelay.Dial(host, func(host string, ip net.IP, port uint16) bool {
		return h.portIsAllowed(strconv.Itoa(int(port))) && h.hostIsAllowed(host, ip)
	})
}
