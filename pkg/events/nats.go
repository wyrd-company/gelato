package events

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	nats "github.com/nats-io/nats.go"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/messages"
)

type NATSPublisher struct {
	conn   *nats.Conn
	prefix string
}

// ConnectNATS connects to the NATS server as the named client. The error does
// not repeat the URL, which may hold a password.
func ConnectNATS(cfg config.NATSConfig, name string) (*nats.Conn, error) {
	conn, err := nats.Connect(cfg.URL, nats.Name(name))
	var invalid *url.Error
	if errors.As(err, &invalid) {
		return nil, errors.New("connect to NATS: nats.url is not a valid URL")
	}
	if err != nil {
		return nil, fmt.Errorf("connect to NATS: %w", err)
	}
	return conn, nil
}

func NewNATSPublisher(cfg *config.Config) (*NATSPublisher, error) {
	if cfg == nil || !cfg.NATS.Enabled {
		return nil, nil
	}

	conn, err := ConnectNATS(cfg.NATS, "gelato-events")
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
