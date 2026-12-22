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

package natsclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var (
	natsMetricsOnce sync.Once
	natsMsgDuration metric.Float64Histogram
	natsMsgErrors   metric.Int64Counter
	natsMsgNaks     metric.Int64Counter
	natsMsgDead     metric.Int64Counter
)

func initNatsMetrics() {
	natsMetricsOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter("cfm.natsclient")
		natsMsgDuration, _ = meter.Float64Histogram("cfm.nats.process.duration", metric.WithUnit("s"))
		natsMsgErrors, _ = meter.Int64Counter("cfm.nats.process.errors.total")
		natsMsgNaks, _ = meter.Int64Counter("cfm.nats.message.naks.total")
		natsMsgDead, _ = meter.Int64Counter("cfm.nats.message.dead_lettered.total")
	})
}

// RetriableMessageProcessor delegates to a dispatcher to process messages from a JetStream consumer and retries on failure.
//
// Two dispatcher forms are supported. Dispatcher receives only the decoded payload and is sufficient for most callers.
// DispatcherCtx additionally receives the raw jetstream.Msg, giving access to the message subject, headers and bytes;
// it is useful for agents that subscribe to multiple subjects and must branch on the subject. When DispatcherCtx is set
// it takes precedence over Dispatcher.
//
// A dispatcher error has the message redelivered after a growing delay, unless it is a client or fatal error (see
// common/types), which acks the message. Retries stop at the message's last allowed delivery (MaxDeliver): the message
// is then dead-lettered, which means it is terminated, logged at severe level and counted in the
// cfm.nats.message.dead_lettered.total metric.
//
// The dispatcher runs under a deadline of DispatchTimeout. A dispatcher that fails because it ran out of time is
// retried, however its error is classified.
type RetriableMessageProcessor[T any] struct {
	Client        MsgClient
	Dispatcher    func(ctx context.Context, payload T) error
	DispatcherCtx func(ctx context.Context, payload T, message jetstream.Msg) error
	Monitor       system.LogMonitor
	Processing    atomic.Bool
	// MaxDeliver must match the MaxDeliver of the consumer the processor reads from. It defaults to DefaultMaxDeliver,
	// which is what SetupConsumer and SetupMultiSubjectConsumer configure.
	MaxDeliver int
	// DispatchTimeout bounds how long the dispatcher may run. It defaults to DefaultDispatchTimeout.
	DispatchTimeout time.Duration
	// Loop drives message fetching; set Loop.Recreate to let the processor recover from a deleted consumer.
	Loop FetchLoop
}

// ProcessLoop handles the main loop for consuming and processing messages from a JetStream consumer.
// It runs continuously until the provided context is canceled or Loop is stopped, retrying fetch errors rather than exiting
// on them. Returns the context's error once it is canceled, and nil once Loop is stopped.
func (n *RetriableMessageProcessor[T]) ProcessLoop(ctx context.Context, consumer jetstream.Consumer) error {
	n.Processing.Store(true)
	defer n.Processing.Store(false)
	return n.Loop.Run(ctx, consumer, n.Monitor, func(ctx context.Context, message jetstream.Msg) {
		if err := n.ProcessMessage(ctx, message); err != nil {
			n.Monitor.Warnf("Error processing received message: %v", err)
		}
	})
}

func (n *RetriableMessageProcessor[T]) ProcessMessage(ctx context.Context, message jetstream.Msg) (err error) {
	defer TermOnPanic(message, n.Monitor, &err)
	initNatsMetrics()
	start := time.Now()
	subject := message.Subject()
	defer func() {
		natsMsgDuration.Record(ctx, time.Since(start).Seconds(),
			metric.WithAttributes(attribute.String("messaging.destination", subject)))
	}()

	// Extract trace context from message headers
	propagator := otel.GetTextMapPropagator()
	carrier := &natsHeaderCarrier{headers: message.Headers()}
	ctx = propagator.Extract(ctx, carrier)

	// Start span with extracted context
	ctx, span := otel.GetTracerProvider().Tracer("cfm.natsclient").Start(ctx, "nats.process_message")
	defer span.End()

	var payload T

	if err := json.Unmarshal(message.Data(), &payload); err != nil {
		err2 := AckMessage(message)
		if err2 != nil {
			n.Monitor.Warnf("Failed to ACK message on %s: %v", subject, err2)
		}
		span.RecordError(err)
		natsMsgErrors.Add(ctx, 1, metric.WithAttributes(attribute.String("messaging.destination", subject)))
		return fmt.Errorf("failed to unmarshal message: %w", err)
	}

	resultErr := n.dispatch(ctx, payload, message)
	if resultErr == nil {
		return AckMessage(message)
	}

	switch {
	case shouldRetry(resultErr) && IsFinalDelivery(message, n.maxDeliver()):
		span.RecordError(resultErr)
		natsMsgDead.Add(ctx, 1, metric.WithAttributes(attribute.String("messaging.destination", subject)))
		n.Monitor.Severef("Giving up on message on %s after %d deliveries: %v", subject, deliveryCount(message), resultErr)
		if err := message.Term(); err != nil {
			return fmt.Errorf("retriable failure on final delivery and TERM response (errors: %w, %v)", resultErr, err)
		}
		return fmt.Errorf("retriable failure on final delivery, message dead-lettered: %w", resultErr)
	case shouldRetry(resultErr):
		if err := NakWithBackoff(message); err != nil {
			span.RecordError(err)
			natsMsgErrors.Add(ctx, 1, metric.WithAttributes(attribute.String("messaging.destination", subject)))
			return fmt.Errorf("retriable failure when dispatching message and NAK response (errors: %w, %v)", resultErr, err)
		}
		span.RecordError(resultErr)
		natsMsgNaks.Add(ctx, 1, metric.WithAttributes(attribute.String("messaging.destination", subject)))
		return fmt.Errorf("retriable failure when dispatching message: %w", resultErr)
	default:
		// Client and fatal errors are permanent
		if err := message.Ack(); err != nil {
			span.RecordError(err)
			natsMsgErrors.Add(ctx, 1, metric.WithAttributes(attribute.String("messaging.destination", subject)))
			return fmt.Errorf("fatal failure when dispatching message (errors: %w, %v)", resultErr, err)
		}
		span.RecordError(resultErr)
		natsMsgErrors.Add(ctx, 1, metric.WithAttributes(attribute.String("messaging.destination", subject)))
		return fmt.Errorf("fatal failure when dispatching message: %w", resultErr)
	}
}

// TermOnPanic recovers from a panic raised while processing a message, so that a single message cannot take down the
// process. The message is terminated rather than NAKed, since redelivering it would most likely panic again. It must be
// deferred directly by the function that processes the message, and reports the panic through err.
func TermOnPanic(message jetstream.Msg, monitor system.LogMonitor, err *error) {
	p := recover()
	if p == nil {
		return
	}
	if monitor != nil {
		monitor.Severef("Recovered from panic while processing message on %s: %v\n%s", message.Subject(), p, debug.Stack())
	}
	*err = fmt.Errorf("panic while processing message: %v", p)
	if termErr := message.Term(); termErr != nil {
		*err = errors.Join(*err, fmt.Errorf("failed to TERM message: %w", termErr))
	}
}

// dispatch runs the dispatcher with a deadline of DispatchTimeout. FetchLoop keeps a message for as long as its handler
// runs, so without the deadline a dispatcher that hangs would hold its message forever. An error caused by running out
// of time is marked recoverable, so that the message is retried rather than dropped.
func (n *RetriableMessageProcessor[T]) dispatch(ctx context.Context, payload T, message jetstream.Msg) error {
	timeout := n.DispatchTimeout
	if timeout <= 0 {
		timeout = DefaultDispatchTimeout
	}
	dispatchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var err error
	if n.DispatcherCtx != nil {
		err = n.DispatcherCtx(dispatchCtx, payload, message)
	} else {
		err = n.Dispatcher(dispatchCtx, payload)
	}
	if err != nil && errors.Is(dispatchCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return types.NewRecoverableWrappedError(err, "dispatching message on %s did not finish within %s", message.Subject(), timeout)
	}
	return err
}

func (n *RetriableMessageProcessor[T]) maxDeliver() int {
	if n.MaxDeliver == 0 {
		return DefaultMaxDeliver
	}
	return n.MaxDeliver
}

// shouldRetry reports whether a dispatcher error should have the message redelivered. Only errors that are explicitly
// permanent (client or fatal errors) are not retried; an unclassified error is retried, since dropping a message by
// mistake (for example a key revocation) is worse than retrying it a bounded number of times. An error that is marked
// recoverable is retried even if it wraps a permanent one.
func shouldRetry(err error) bool {
	return types.IsRecoverable(err) || (!types.IsClientError(err) && !types.IsFatal(err))
}

func AckMessage(message jetstream.Msg) error {
	if err := message.Ack(); err != nil {
		return fmt.Errorf("failed to ACK message: %w", err)
	}
	return nil
}

// NakError asks for the message to be redelivered after a backoff delay (see NakWithBackoff) and returns err, joined
// with the NAK error if the NAK fails.
func NakError(message jetstream.Msg, err error) error {
	err2 := NakWithBackoff(message) // Attempt redelivery
	if err2 != nil {
		err = errors.Join(err, err2)
	}
	return err
}

// natsHeaderCarrier implements propagation.TextMapCarrier for NATS message headers
type natsHeaderCarrier struct {
	headers nats.Header
}

func (c *natsHeaderCarrier) Get(key string) string {
	return c.headers.Get(key)
}

func (c *natsHeaderCarrier) Set(key string, value string) {
	c.headers.Set(key, value)
}

func (c *natsHeaderCarrier) Keys() []string {
	keys := make([]string, 0, len(c.headers))
	for key := range c.headers {
		keys = append(keys, key)
	}
	return keys
}
