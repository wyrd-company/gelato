package events

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"charm.land/log/v2"
	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/messages"
	"github.com/wyrd-company/gelato/pkg/openbao"
)

type NATSPublisher struct {
	conn   *nats.Conn
	prefix string
}

// ConnectNATS connects to the NATS server as the named client, with the
// credentials that nats.creds names, if any. The error does not repeat the
// URL, which may hold a password.
func ConnectNATS(cfg *config.Config, name string) (*nats.Conn, error) {
	opts := []nats.Option{nats.Name(name)}
	if read := credsReader(cfg); read != nil {
		opts = append(opts, withCreds(read))
	}
	conn, err := nats.Connect(cfg.NATS.URL, opts...)
	var invalid *url.Error
	// A failed request to OpenBao is a *url.Error too, with another Op.
	if errors.As(err, &invalid) && invalid.Op == "parse" {
		return nil, errors.New("connect to NATS: nats.url is not a valid URL")
	}
	if err != nil {
		return nil, fmt.Errorf("connect to NATS: %w", err)
	}
	return conn, nil
}

// credsReader returns a function that reads the content of the .creds file
// that nats.creds names, or nil when it names none.
func credsReader(cfg *config.Config) func() (string, error) {
	creds := cfg.NATS.Creds
	switch {
	case creds.File != "":
		return func() (string, error) {
			b, err := os.ReadFile(creds.File)
			return string(b), err
		}
	case creds.Vault.Address != "":
		return func() (string, error) {
			return openbao.ReadSecret(context.Background(), cfg.OpenBao, creds.Vault)
		}
	default:
		return nil
	}
}

// withCreds signs in with the user JWT and the NKey seed of a .creds file. The
// client calls UserJWT and then SignatureCB each time it connects, so each
// connection takes up credentials that were rotated since the last one.
func withCreds(read func() (string, error)) nats.Option {
	return func(o *nats.Options) error {
		var key nkeys.KeyPair
		o.UserJWT = func() (string, error) {
			var jwt string
			var err error
			if jwt, key, err = readCreds(read); err != nil {
				err = fmt.Errorf("NATS credentials: %w", err)
				// The client drops the error when it is reconnecting.
				log.Error(err.Error())
			}
			return jwt, err
		}
		o.SignatureCB = func(nonce []byte) ([]byte, error) { return key.Sign(nonce) }

		// By default the client gives up for good when the server refuses it
		// twice, or after two minutes, which would lose it to credentials
		// that expired before they were rotated.
		o.IgnoreAuthErrorAbort = true
		o.MaxReconnect = -1
		return nil
	}
}

func readCreds(read func() (string, error)) (string, nkeys.KeyPair, error) {
	text, err := read()
	if err != nil {
		return "", nil, err
	}
	key, err := nkeys.ParseDecoratedUserNKey([]byte(text))
	if err != nil {
		return "", nil, fmt.Errorf("no user NKey seed in the .creds content: %w", err)
	}
	// Without a JWT block, the parser returns the whole text, seed included,
	// and the client would send it. A JWT starts with an encoded {" and is one
	// word, while the seed is on a line of its own.
	jwt, err := nkeys.ParseDecoratedJWT([]byte(text))
	if err != nil || !strings.HasPrefix(jwt, "eyJ") || len(strings.Fields(jwt)) != 1 {
		return "", nil, errors.New("no user JWT in the .creds content")
	}
	return jwt, key, nil
}

func NewNATSPublisher(cfg *config.Config) (*NATSPublisher, error) {
	if cfg == nil || !cfg.NATS.Enabled {
		return nil, nil
	}

	conn, err := ConnectNATS(cfg, "gelato-events")
	if err != nil {
		return nil, err
	}

	return &NATSPublisher{
		conn:   conn,
		prefix: cfg.NATS.SubjectPrefix,
	}, nil
}

func (p *NATSPublisher) PublishRepositoryEvent(_ context.Context, event messages.RepositoryEvent) error {
	if p == nil || p.conn == nil {
		return nil
	}

	data, err := messages.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}

	for _, subject := range messages.EventSubjects(p.prefix, event.Type, event.Repository) {
		msg := &nats.Msg{
			Subject: subject,
			Data:    data,
			Header:  nats.Header{},
		}
		msg.Header.Set(messages.HeaderContentType, messages.MediaTypeMessagePack)
		if err := p.conn.PublishMsg(msg); err != nil {
			return fmt.Errorf("publish event to %s: %w", subject, err)
		}
	}

	return nil
}

func (p *NATSPublisher) Close() error {
	if p == nil || p.conn == nil {
		return nil
	}

	p.conn.Drain() //nolint:errcheck
	p.conn.Close()
	return nil
}
