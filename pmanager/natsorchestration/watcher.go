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

package natsorchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/common/types"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// watcherRedeliveryDelay is how long a rejected orchestration update waits before it is redelivered for the first time.
// The delay doubles with every further delivery up to watcherMaxRedeliveryDelay. It keeps an update that keeps failing,
// for example while the database is unavailable, from being retried in a hot loop.
const watcherRedeliveryDelay = 5 * time.Second

// watcherMaxRedeliveryDelay is the longest time a rejected orchestration update waits before it is redelivered.
const watcherMaxRedeliveryDelay = 5 * time.Minute

// watcherMaxRedeliveries is how often a rejected orchestration update is delivered again before the watcher gives it up.
// An update that is waiting for its redelivery occupies one of the pending slots of the watcher consumer, and no update
// is delivered any more once all slots are taken. The limit frees the slots of updates that fail for a reason the
// watcher does not recognize as permanent. With the delays above, an update is retried for about 100 minutes.
const watcherMaxRedeliveries = 25

// watcherMaxDeliver is how often an orchestration update is delivered at most: once, and then watcherMaxRedeliveries
// times again.
const watcherMaxDeliver = watcherMaxRedeliveries + 1

// indexTimestampPrecision is the precision of the timestamps in the index. Postgres stores microseconds, while the clock
// that sets the state timestamp of an orchestration can return nanoseconds.
const indexTimestampPrecision = time.Microsecond

// MessageAck acknowledges a JetStream message. It is implemented by jetstream.Msg.
type MessageAck interface {
	Ack() error
	NakWithDelay(delay time.Duration) error
	// Term tells the server not to redeliver the message
	Term() error
	// Metadata returns the JetStream metadata of the message, which holds how often it was delivered
	Metadata() (*jetstream.MsgMetadata, error)
}

// OrchestrationIndexWatcher watches the underlying Jetsream KV subject for orchestration changes and updates the
// orchestration index. The Orchestration Index provides a query mechanism over orchestrations being processed as
// the Jetstream KV store is not optimized for queries. The Jetstream KV store is using an underlying stream and
// the watcher consumers update messages, recording relevant changes in the index.
type OrchestrationIndexWatcher struct {
	index             store.EntityStore[*api.OrchestrationEntry]
	definitionManager api.DefinitionManager
	trxContext        store.TransactionContext
	monitor           system.LogMonitor
	provisionManager  api.ProvisionManager
}

// onMessage records an orchestration update in the index and starts a compensation when an orchestration has failed.
// The bucket keeps only the latest revision of an orchestration, so the first update the watcher receives may already
// be the failure. It is compensated in the same way as a failure of an orchestration that is already indexed.
// The message is acknowledged only once the index transaction has committed. If the index cannot be read or written,
// or the compensation cannot be started, the transaction is rolled back and the message is rejected so that it is
// redelivered. An update that can never be indexed is dropped instead, see reject.
func (w *OrchestrationIndexWatcher) onMessage(data []byte, msg MessageAck) {
	ctx := context.Background()

	var orchestration api.Orchestration
	err := json.Unmarshal(data, &orchestration)
	if err != nil {
		w.monitor.Infof("Failed to unmarshal orchestration entry: %v", err)
		_ = msg.Ack()
		return
	}

	revision := messageRevision(msg)
	err = w.trxContext.Execute(ctx, func(ctx context.Context) error {
		// entries are keyed by namespace and ID, see api.OrchestrationEntry.GetID
		currentEntry, err := w.index.FindByID(ctx, api.OrchestrationKey(orchestration.Namespace, orchestration.ID))
		if err != nil && !errors.Is(err, types.ErrNotFound) {
			return fmt.Errorf("failed to look up orchestration entry: %w", err)
		}

		entry := convertToEntry(orchestration)
		entry.Revision = revision
		if currentEntry == nil {
			if _, err := w.index.Create(ctx, entry); err != nil {
				return fmt.Errorf("failed to create orchestration entry: %w", err)
			}
		} else {
			if skipUpdate(currentEntry, orchestration, revision) {
				return nil
			}
			if err := w.index.Update(ctx, entry); err != nil {
				return fmt.Errorf("failed to update orchestration entry: %w", err)
			}
		}

		if orchestration.State == api.OrchestrationStateErrored {
			return w.compensate(ctx, orchestration)
		}
		return nil
	})
	if err != nil {
		w.reject(orchestration.ID, msg, err)
		return
	}
	if err := msg.Ack(); err != nil {
		w.monitor.Infof("Failed to acknowledge message for orchestration %s: %v", orchestration.ID, err)
	}
}

// skipUpdate returns whether an update of an orchestration that is already indexed is left out. Updates can arrive out of
// order: a rejected update is redelivered after a delay of up to watcherMaxRedeliveryDelay, and later revisions of the
// same orchestration are handled in the meantime. An update is therefore applied only if its KV revision is higher than
// the revision of the update that wrote the entry. An update or an entry without a revision, such as an entry that was
// written before revisions were recorded, is not ordered by revision. Besides that, an update is left out if the entry
// is in a terminal state, or if it carries the state and state timestamp the entry already has. That is the case for most
// updates, since every activity step writes a new revision of the orchestration. The entry then keeps the revision of the
// update that wrote it.
func skipUpdate(current *api.OrchestrationEntry, orchestration api.Orchestration, revision uint64) bool {
	if current.State == api.OrchestrationStateCompleted || current.State == api.OrchestrationStateErrored {
		return true
	}
	if revision != 0 && current.Revision != 0 && revision <= current.Revision {
		return true
	}
	return current.State == orchestration.State && sameIndexTimestamp(current.StateTimestamp, orchestration.StateTimestamp)
}

// sameIndexTimestamp returns whether a timestamp that was read from the index is the given timestamp of an orchestration.
// The two may differ by less than indexTimestampPrecision, whether the index rounds or truncates.
func sameIndexTimestamp(indexed time.Time, timestamp time.Time) bool {
	return indexed.Sub(timestamp).Abs() < indexTimestampPrecision
}

// messageRevision returns the KV revision of the orchestration update, which is the sequence of the message in the stream
// that backs the bucket. A message without JetStream metadata has no revision, which is returned as zero.
func messageRevision(msg MessageAck) uint64 {
	metadata, err := msg.Metadata()
	if err != nil || metadata == nil {
		return 0
	}
	return metadata.Sequence.Stream
}

// compensate kicks off the compensation that the definition of the failed orchestration declares. An error is returned
// only if a retry may start the compensation. If it can never be started, for example because the definition was deleted
// or because the compensation ID is taken by another orchestration, the missing compensation is reported instead, so
// that the failure is still recorded in the index.
func (w *OrchestrationIndexWatcher) compensate(ctx context.Context, orchestration api.Orchestration) error {
	err := w.startCompensationOrchestration(ctx, orchestration)
	if err == nil {
		return nil
	}
	if !isPermanent(err) {
		return fmt.Errorf("failed to start compensation: %w", err)
	}
	if errors.Is(err, types.ErrConflict) {
		// The compensation may have been started before with another type, if the definition has changed since then
		compensated, lookupErr := w.isCompensated(ctx, orchestration)
		if lookupErr != nil {
			return fmt.Errorf("failed to look up existing compensation: %w", lookupErr)
		}
		if compensated {
			w.monitor.Infof("Orchestration [%s] failed and its compensation was already started", orchestration.ID)
			return nil
		}
	}
	w.monitor.Severef("Orchestration [%s] failed and its compensation cannot be started: %v", orchestration.ID, err)
	return nil
}

// isCompensated returns whether the orchestration that holds the compensation ID of the failed orchestration was started
// to compensate it. Callers can choose the IDs of their orchestrations, so the ID alone does not prove that.
func (w *OrchestrationIndexWatcher) isCompensated(ctx context.Context, orchestration api.Orchestration) (bool, error) {
	existing, err := w.provisionManager.GetOrchestration(ctx, model.NamespaceOrDefault(orchestration.Namespace), CompensationID(orchestration.ID))
	if err != nil {
		return false, err
	}
	return existing != nil && existing.CompensatedOrchestrationID == orchestration.ID, nil
}

// reject handles an orchestration update that could not be indexed. The update is redelivered after a delay that grows
// with every delivery, so that a temporary failure, such as an unavailable database, is retried. It is dropped, and not
// delivered again, if the index can never store it, which the store reports as types.ErrInvalidInput, or if it was
// delivered watcherMaxDeliver times. An update that keeps failing would otherwise occupy a pending slot of the consumer
// forever, and enough of them stop the indexing of all orchestrations.
func (w *OrchestrationIndexWatcher) reject(orchestrationID string, msg MessageAck, cause error) {
	delivered := deliveryCount(msg)
	switch {
	case errors.Is(cause, types.ErrInvalidInput):
		w.monitor.Severef("Orchestration %s cannot be indexed, its update is dropped: %v", orchestrationID, cause)
	case delivered >= watcherMaxDeliver:
		w.monitor.Severef("Orchestration %s not indexed after %d deliveries, its update is dropped: %v", orchestrationID, delivered, cause)
	default:
		w.monitor.Warnf("Orchestration %s not indexed, it will be redelivered: %v", orchestrationID, cause)
		_ = msg.NakWithDelay(redeliveryDelay(delivered))
		return
	}
	if err := msg.Term(); err != nil {
		w.monitor.Infof("Failed to terminate message for orchestration %s: %v", orchestrationID, err)
	}
}

// isPermanent returns whether the error of a compensation start is a client error, which by convention describes a
// condition that a retry does not change, see the sentinels in the types package. An error that is also marked as
// recoverable or fatal is not treated as permanent, since those wrap failures of the stores and of NATS.
func isPermanent(err error) bool {
	return types.IsClientError(err) && !types.IsRecoverable(err) && !types.IsFatal(err)
}

// deliveryCount returns how often the message was delivered, including the current delivery. A message without
// JetStream metadata counts as delivered once.
func deliveryCount(msg MessageAck) uint64 {
	metadata, err := msg.Metadata()
	if err != nil || metadata == nil || metadata.NumDelivered == 0 {
		return 1
	}
	return metadata.NumDelivered
}

// redeliveryDelay returns how long an update that was delivered the given number of times waits for its next delivery:
// watcherRedeliveryDelay after the first delivery, doubled after every further one, at most watcherMaxRedeliveryDelay.
func redeliveryDelay(delivered uint64) time.Duration {
	delay := watcherRedeliveryDelay
	for i := uint64(1); i < delivered && delay < watcherMaxRedeliveryDelay; i++ {
		delay *= 2
	}
	return min(delay, watcherMaxRedeliveryDelay)
}

// CompensationID returns the ID of the compensation orchestration for the given orchestration, see api.CompensationID.
func CompensationID(orchestrationID string) string {
	return api.CompensationID(orchestrationID)
}

// startCompensationOrchestration starts an orchestration of the compensation type that the definition of the failed
// orchestration declares. Nothing is started if the definition declares no compensation type, or if the template of the
// definition does not contain a definition of that type. An error is returned if the definitions cannot be read or the
// compensation cannot be started. De-duplication is handled by the ProvisionManager.
func (w *OrchestrationIndexWatcher) startCompensationOrchestration(ctx context.Context, orchestration api.Orchestration) error {
	namespace := model.NamespaceOrDefault(orchestration.Namespace)
	definition, err := w.findOrchestrationDefinition(ctx, namespace, orchestration.DefinitionID)
	if err != nil {
		return err
	}
	compensationType := definition.CompensationType
	if compensationType == "" {
		w.monitor.Infof("Orchestration [%s] failed. Its definition [%s] declares no compensation", orchestration.ID, orchestration.DefinitionID)
		return nil
	}

	exists, err := w.existsCompensationOrchestration(ctx, namespace, compensationType, definition.TemplateRef)
	if err != nil {
		return err
	}
	if !exists {
		w.monitor.Warnf("No compensation orchestration definition of type [%s] found for orchestration [%s]", compensationType, orchestration.ID)
		return nil
	}

	// The KV watcher runs under a fresh context with no inbound message to extract trace context from, so
	// without this the compensation would start a brand-new, disconnected trace. Link it back to the
	// originating trace of the failed orchestration. A link (rather than a parent) is used because
	// compensation is a reactive saga step, not a continuation of the original request.
	var links []trace.Link
	if len(orchestration.OriginTraceContext) > 0 {
		originCtx := otel.GetTextMapPropagator().Extract(context.Background(), propagation.MapCarrier(orchestration.OriginTraceContext))
		links = append(links, trace.LinkFromContext(originCtx))
	}
	ctx, span := otel.GetTracerProvider().Tracer("cfm.pmanager.orchestrator").Start(ctx, "nats.auto_compensation", trace.WithLinks(links...))
	defer span.End()

	w.monitor.Infof("Orchestration [%s] is in state [%s] with error: [%s]. Starting auto-compensation", orchestration.ID, orchestration.State.String(), orchestration.EngineState.Error)

	correlationID := orchestration.CorrelationID //eg. participant profile id, etc.
	pData := orchestration.ProcessingData        // the processing data of the failed orchestration
	manifest := model.OrchestrationManifest{
		ID:                    CompensationID(orchestration.ID),
		CorrelationID:         correlationID,
		OrchestrationType:     compensationType,
		Payload:               pData,
		CompensatedManifestID: orchestration.ID,
		// The compensation runs in the namespace of the failed orchestration and reports to its initiator
		Namespace:  namespace,
		ReplyTo:    orchestration.ReplyTo,
		NoResponse: orchestration.NoResponse,
	}
	compensation, err := w.provisionManager.Start(ctx, &manifest)
	if err != nil {
		return err
	}
	w.monitor.Infof("Launching Orchestration [%s] as compensation for [%s]", compensation.ID, orchestration.ID)
	return nil
}

// findOrchestrationDefinition returns the orchestration definition of the namespace with the given ID
func (w *OrchestrationIndexWatcher) findOrchestrationDefinition(ctx context.Context, namespace string, orchestrationDefinitionID string) (*api.OrchestrationDefinition, error) {
	idPredicate := query.Eq("type", orchestrationDefinitionID)
	definitions, err := w.definitionManager.QueryOrchestrationDefinitions(ctx, namespace, idPredicate)
	if err != nil {
		return nil, err
	}
	if len(definitions) == 0 {
		// The definition was deleted after the orchestration was started. That is permanent, so it is not retried.
		return nil, fmt.Errorf("orchestration definition %s in namespace %s: %w", orchestrationDefinitionID, namespace, types.ErrNotFound)
	}
	if len(definitions) != 1 {
		return nil, types.NewFatalError("expected exactly one orchestration definition with ID %s in namespace %s, found %d", orchestrationDefinitionID, namespace, len(definitions))
	}
	return &definitions[0], nil
}

// existsCompensationOrchestration verifies that an orchestration definition of the desired orchestration type exists
// that was generated based on the given template
func (w *OrchestrationIndexWatcher) existsCompensationOrchestration(ctx context.Context, namespace string, orchestrationType model.OrchestrationType, templateRef string) (bool, error) {
	templateRefPredicate := query.And(query.Eq("templateRef", templateRef), query.Eq("type", orchestrationType.String()))
	compensationDefinitions, err := w.definitionManager.QueryOrchestrationDefinitions(ctx, namespace, templateRefPredicate)

	return len(compensationDefinitions) == 1, err
}

func convertToEntry(orchestration api.Orchestration) *api.OrchestrationEntry {
	entry := &api.OrchestrationEntry{
		ID:                orchestration.ID,
		Namespace:         model.NamespaceOrDefault(orchestration.Namespace),
		OrchestrationType: orchestration.OrchestrationType,
		CorrelationID:     orchestration.CorrelationID,
		DefinitionID:      orchestration.DefinitionID,
		State:             orchestration.State,
		StateTimestamp:    orchestration.StateTimestamp,
		CreatedTimestamp:  orchestration.CreatedTimestamp,
	}
	return entry
}
