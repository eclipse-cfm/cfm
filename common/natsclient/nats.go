//  Copyright (c) 2025 Metaform Systems, Inc
//
//  This program and the accompanying materials are made available under the
//  terms of the Apache License, Version 2.0 which is available at
//  https://www.apache.org/licenses/LICENSE-2.0
//
//  SPDX-License-Identifier: Apache-2.0
//
//  Contributors:
//       Metaform Systems, Inc. - initial API and implementation
//

//go:generate mockery

package natsclient

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
)

const (
	defaultDuration = 20 * time.Second
	defaultPings    = 5
	forever         = -1

	NatsClientKey system.ServiceType = "pmapi:NatsClient"
)

type NatsClient struct {
	Connection *nats.Conn
	JetStream  jetstream.JetStream
	KVStore    jetstream.KeyValue
	// Resources configures the streams this client creates.
	Resources JetStreamConfig
}

// ClientConfig configures a NATS client connection.
type ClientConfig struct {
	// URL of the NATS server(s).
	URL string
	// Bucket is the JetStream key-value bucket the client operates on.
	Bucket string
	// Auth supplies the authentication mechanism; nil connects anonymously.
	Auth AuthStrategy
	// TLS enables TLS, and mutual TLS when a client certificate is set; nil uses the transport implied by URL.
	TLS *TLSConfig
	// InboxPrefix is the subject prefix of the reply subjects (inboxes) of the connection, see InboxPrefixKey; empty uses
	// the NATS default "_INBOX", which all clients without a prefix share.
	InboxPrefix string
	// Resources configures the streams and the key-value bucket the client creates when they don't exist yet.
	Resources JetStreamConfig
}

// NewNatsClient creates and returns a new NatsClient instance connected according to the given config. Default
// connection resilience options are always applied; the TLS, authentication and inbox options derived from cfg.TLS,
// cfg.Auth and cfg.InboxPrefix and any extra options are appended after them and take precedence.
// Returns an error if the Connection to NATS or JetStream initialization fails.
func NewNatsClient(cfg ClientConfig, extra ...nats.Option) (*NatsClient, error) {
	options := []nats.Option{
		nats.PingInterval(defaultDuration),
		nats.MaxPingsOutstanding(defaultPings),
		nats.ReconnectWait(time.Second),
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(forever),
	}
	if cfg.TLS != nil {
		tlsOptions, err := cfg.TLS.Options()
		if err != nil {
			return nil, fmt.Errorf("failed to configure NATS TLS: %w", err)
		}
		options = append(options, tlsOptions...)
	}
	if cfg.Auth != nil {
		authOptions, err := cfg.Auth.Options()
		if err != nil {
			return nil, fmt.Errorf("failed to configure NATS authentication: %w", err)
		}
		options = append(options, authOptions...)
	}
	if cfg.InboxPrefix != "" {
		if err := validateInboxPrefix(cfg.InboxPrefix); err != nil {
			return nil, fmt.Errorf("failed to configure NATS inbox prefix: %w", err)
		}
		options = append(options, nats.CustomInboxPrefix(cfg.InboxPrefix))
	}
	options = append(options, extra...)

	connection, err := nats.Connect(cfg.URL, options...)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to NATS: %w", err)
	}

	jetStream, err := jetstream.New(connection)
	if err != nil {
		connection.Close()
		return nil, fmt.Errorf("failed to create jetstream context: %w", err)
	}

	kvManager, err := setupKeyValue(context.Background(), jetStream, cfg.Bucket, cfg.Resources)
	if err != nil {
		connection.Close()
		return nil, err
	}

	return &NatsClient{
		Connection: connection,
		JetStream:  jetStream,
		KVStore:    kvManager,
		Resources:  cfg.Resources,
	}, nil
}

// setupKeyValue returns the key-value bucket, creating it with the configured resources if it does not exist. An existing
// bucket is never updated, so a bucket provisioned out of band keeps its configuration.
func setupKeyValue(ctx context.Context, js jetstream.JetStream, bucket string, resources JetStreamConfig) (jetstream.KeyValue, error) {
	kv, err := js.KeyValue(ctx, bucket)
	if err == nil {
		return kv, nil
	}
	if !errors.Is(err, jetstream.ErrBucketNotFound) {
		return nil, fmt.Errorf("unable to access jetstream key value store with bucket %s: %w", bucket, err)
	}

	kv, err = js.CreateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket:   bucket,
		Replicas: resources.replicas(),
		MaxBytes: resources.KVMaxBytes,
		Storage:  jetstream.FileStorage,
	})
	if errors.Is(err, jetstream.ErrBucketExists) {
		// another component created the bucket concurrently
		return js.KeyValue(ctx, bucket)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create jetstream key value store with bucket %s: %w", bucket, err)
	}
	return kv, nil
}

// Close closes the NATS Connection.
func (nc *NatsClient) Close() {
	if nc.Connection != nil {
		nc.Connection.Close()
	}
}

// MsgClient is an interface for interacting with NATS. This interface is used to allow for mocking in unit tests that
// verify correct behavior in response to error conditions (i.e., negative tests).
type MsgClient interface {
	Update(ctx context.Context, key string, value []byte, version uint64) (uint64, error)
	Stream(ctx context.Context, streamName string) (jetstream.Stream, error)
	Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error)
	Publish(ctx context.Context, subject string, payload []byte, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error)
	PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error)
}

func NewMsgClient(nc *NatsClient) MsgClient {
	return natsClientAdapter{Client: nc}
}

// Wraps the NatsClient to satisfy the MsgClient interface.
type natsClientAdapter struct {
	Client *NatsClient
}

func (a natsClientAdapter) Update(ctx context.Context, key string, value []byte, version uint64) (uint64, error) {
	return a.Client.KVStore.Update(ctx, key, value, version)
}

func (a natsClientAdapter) Stream(ctx context.Context, streamName string) (jetstream.Stream, error) {
	return a.Client.JetStream.Stream(ctx, streamName)
}

func (a natsClientAdapter) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	return a.Client.KVStore.Get(ctx, key)
}

func (a natsClientAdapter) Publish(ctx context.Context, subject string, payload []byte, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	headers := nats.Header{}
	otel.GetTextMapPropagator().Inject(ctx, &natsHeaderCarrier{headers: headers})
	natsMsg := &nats.Msg{
		Header:  headers,
		Data:    payload,
		Subject: subject,
	}
	return a.PublishMsg(ctx, natsMsg, opts...)
}

func (a natsClientAdapter) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	return a.Client.JetStream.PublishMsg(ctx, msg, opts...)
}
