//go:build gelato_testscript

package ssrf

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
)

func init() {
	port, err := strconv.ParseUint(os.Getenv("GELATO_TEST_GIT_HTTP_PORT"), 10, 16)
	if err != nil || port == 0 {
		return
	}

	// Allow only the repository served by the script harness.
	loopback := netip.AddrFrom4([4]byte{127, 0, 0, 1})
	fixture := "http://" + net.JoinHostPort(loopback.String(), strconv.FormatUint(port, 10)) + "/source.git"
	validateHTTPRemoteHost = func(ctx context.Context, u *url.URL) (netip.Addr, error) {
		if u.String() == fixture {
			return loopback, nil
		}
		return validateRemoteHost(ctx, u.Hostname())
	}
}
