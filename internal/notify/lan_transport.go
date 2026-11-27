package notify

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"time"
)

// Separate pools keep automatic full messages off connections opened by
// brief messages or an explicit full setting. TLS still verifies the URL's
// hostname; only the dial address is replaced with a checked IP literal.
var lanTransport = func() *http.Transport {
	t := transport.Clone()
	t.DialContext = dialLAN
	return t
}()

var errLANChanged = errors.New("notify: destination is no longer on the LAN; check its address or choose brief messages")

func dialLAN(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errLANChanged
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		resolveCtx, cancel := context.WithTimeout(ctx, resolveTimeout)
		addrs, err = lookupIP(resolveCtx, host)
		cancel()
		if err != nil || len(addrs) == 0 {
			return nil, errLANChanged
		}
	}
	// Refuse mixed answers before opening any connection. Never pass the
	// hostname back to DialContext: that would permit a second DNS answer.
	for _, a := range addrs {
		if lanRange(a) == "" {
			return nil, errLANChanged
		}
	}
	d := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	for _, a := range addrs {
		var conn net.Conn
		conn, err = d.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, err
}
