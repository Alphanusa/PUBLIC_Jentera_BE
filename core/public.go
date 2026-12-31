package core

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"
)

// notPublic are the ranges that netip does not already call private, loopback, or such,
// but that still lead into somebody's own network, or hide another address.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2001::/32"), netip.MustParsePrefix("2002::/16"),
}

// PublicAddress returns an error for an address and port that is not on the internet.
func PublicAddress(address string) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := target.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(ip) }) {
		return fmt.Errorf("%s is not a public address", ip)
	}
	return nil
}

// PublicClient returns an HTTP client for addresses that somebody else chose. It connects
// to public addresses only, checked after the name was resolved, and follows no redirect.
// local is only for development: it allows every address.
func PublicClient(timeout time.Duration, local bool) *http.Client {
	dialer := &net.Dialer{Timeout: timeout / 2}
	if !local {
		dialer.Control = func(_, address string, _ syscall.RawConn) error { return PublicAddress(address) }
	}
	return &http.Client{
		Timeout: timeout,
		// No Proxy: a proxy would resolve the name itself, past the check above.
		Transport:     &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: timeout / 2, IdleConnTimeout: time.Minute, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
