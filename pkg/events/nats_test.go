package events

import (
	"strings"
	"testing"

	"github.com/wyrd-company/gelato/pkg/config"
)

func TestConnectNATSDoesNotRepeatTheURL(t *testing.T) {
	_, err := ConnectNATS(config.NATSConfig{URL: "nats://bot:s3cret@localhost:42x2"}, "test")
	if err == nil {
		t.Fatal("ConnectNATS() accepted the URL")
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("a password in %q", err)
	}
}
