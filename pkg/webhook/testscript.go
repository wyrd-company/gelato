//go:build gelato_testscript

package webhook

import (
	"context"
	"net"
	"net/http"
	"os"
	"strconv"

	"github.com/wyrd-company/gelato/pkg/ssrf"
)

func init() {
	port, err := strconv.ParseUint(os.Getenv("GELATO_TEST_WEBHOOK_PORT"), 10, 16)
	if err != nil || port == 0 {
		return
	}

	// Allow only the loopback receiver started by the webhook test script.
	addr := net.JoinHostPort("127.0.0.1", strconv.FormatUint(port, 10))
	receiverURL := "http://" + addr + "/webhook"
	validateWebhookURL = func(rawURL string) error {
		if rawURL == receiverURL {
			return nil
		}
		return ssrf.ValidateURL(rawURL)
	}

	transport := secureHTTPClient.Transport.(*http.Transport)
	secureDial := transport.DialContext
	dialer := &net.Dialer{}
	transport.DialContext = func(ctx context.Context, network, target string) (net.Conn, error) {
		if target == addr {
			return dialer.DialContext(ctx, network, addr)
		}
		return secureDial(ctx, network, target)
	}
}
