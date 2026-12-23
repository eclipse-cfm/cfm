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
	"sync"
	"time"
	"unicode/utf8"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/natsclient"
	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/eclipse-cfm/cfm/pmanager/api"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
)

var (
	activityMetricsOnce       sync.Once
	activityStartedCounter    metric.Int64Counter
	activityDurationHistogram metric.Float64Histogram
)

func initActivityMetrics() {
	activityMetricsOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter("cfm.pmanager.orchestrator")
		activityStartedCounter, _ = meter.Int64Counter("cfm.activity.started.total")
		activityDurationHistogram, _ = meter.Float64Histogram("cfm.activity.duration",
			metric.WithUnit("ms"))
	})
}

// DefaultActivityTimeout is how long an activity processor may run before its context is canceled. Activities that wait
// for something to happen should reschedule themselves rather than block, so the limit only stops activities that
// hang, for example on a downstream that does not answer.
const DefaultActivityTimeout = 5 * time.Minute

type NatsActivityExecutor struct {
	Client     natsclient.MsgClient
	StreamName string
	// Namespace is the namespace the executor runs the activities of. It only receives the activity messages of its
	// namespace, and only reads and writes the state of the orchestrations of its namespace. An empty namespace is
	// model.DefaultNamespace.
	Namespace         string
	ActivityType      string
	ActivityProcessor api.ActivityProcessor
	Monitor           system.LogMonitor
	// MaxActivityRetries is how often an activity may fail with a retriable error before the orchestration is marked
	// errored. It defaults to natsclient.DefaultMaxDeliver.
	MaxActivityRetries int
	// ActivityTimeout bounds how long the activity processor may run. It defaults to DefaultActivityTimeout.
	ActivityTimeout time.Duration
	// Loop drives message fetching. Execute sets Loop.Recreate if it is not already set.
	Loop natsclient.FetchLoop
}

func (e *NatsActivityExecutor) maxActivityRetries() int {
	if e.MaxActivityRetries <= 0 {
		return natsclient.DefaultMaxDeliver
	}
	return e.MaxActivityRetries
}

func (e *NatsActivityExecutor) activityTimeout() time.Duration {
	if e.ActivityTimeout <= 0 {
		return DefaultActivityTimeout
	}
	return e.ActivityTimeout
}

// Execute starts a goroutine to process messages from the activity queue.
func (e *NatsActivityExecutor) Execute(ctx context.Context) error {
	stream, err := e.Client.Stream(ctx, e.StreamName)
	if err != nil {
		return fmt.Errorf("error opening stream: %w", err)
	}

	consumerName := natsclient.ConsumerName(e.Namespace, e.ActivityType)
	consumer, err := stream.Consumer(ctx, consumerName)
	if err != nil {
		return fmt.Errorf("error connecting to consumer %s: %w", consumerName, err)
	}

	if e.Loop.Recreate == nil {
		e.Loop.Recreate = func(ctx context.Context) (jetstream.Consumer, error) {
			stream, err := e.Client.Stream(ctx, e.StreamName)
			if err != nil {
				return nil, fmt.Errorf("error opening stream: %w", err)
			}
			return natsclient.SetupActivityConsumer(ctx, stream, e.Namespace, e.ActivityType)
		}
	}

	go func() {
		err := e.processLoop(ctx, consumer)
		if err != nil {
			e.Monitor.Warnf("Error processing message: %v", err)
		}
	}()
	return nil
}

// processLoop handles the main loop for consuming and processing messages from a JetStream consumer.
// It runs continuously until the provided context is canceled or Loop is stopped, retrying fetch errors rather than exiting
// on them. Returns the context's error once it is canceled, and nil once Loop is stopped.
func (e *NatsActivityExecutor) processLoop(ctx context.Context, consumer jetstream.Consumer) error {
	return e.Loop.Run(ctx, consumer, e.Monitor, func(ctx context.Context, message jetstream.Msg) {
		if err := e.processMessage(ctx, message); err != nil {
			e.Monitor.Warnf("Error processing message: %v", err)
		}
	})
}

// processMessage processes a single message from the JetStream consumer by delegating to its ActivityProcessor. When
// processing is complete, the orchestration state is updated, messages for the next activities are enqueued if the
// orchestration can proceed, and the original message is acknowledged.
//
// The message only selects the activity: what runs is the activity stored with the orchestration, see storedActivity. A
// message that does not match the stored orchestration is terminated without changing the orchestration.
//
// Returns an error if message processing fails.
func (e *NatsActivityExecutor) processMessage(ctx context.Context, message jetstream.Msg) (err error) {
	defer natsclient.TermOnPanic(message, e.Monitor, &err)

	var oMessage api.ActivityMessage
	if err := json.Unmarshal(message.Data(), &oMessage); err != nil {
		ackErr := natsclient.AckMessage(message)
		if ackErr != nil {
			e.Monitor.Warnf("Failed to ACK message: %v", ackErr)
		}
		return fmt.Errorf("failed to unmarshal orchestration message: %w", err)
	}

	finalDelivery := natsclient.IsFinalDelivery(message, natsclient.ActivityMaxDeliver)

	orchestration, revision, err := ReadOrchestration(ctx, e.Namespace, oMessage.OrchestrationID, e.Client)
	if err == nil && model.NamespaceOrDefault(orchestration.Namespace) != model.NamespaceOrDefault(e.Namespace) {
		// The state is stored under the key of the executor's namespace, so it can only be of another namespace if it
		// was written by something else than the engine. Don't run an activity of another namespace.
		err = fmt.Errorf("orchestration %s is in namespace %s, not in %s", oMessage.OrchestrationID,
			model.NamespaceOrDefault(orchestration.Namespace), model.NamespaceOrDefault(e.Namespace))
	}
	if err != nil {
		if finalDelivery {
			// Last chance: without the orchestration it cannot be marked errored, so drop the message loudly
			e.Monitor.Severef("Giving up on activity message %s for orchestration %s after %d deliveries: %v",
				oMessage.Activity.ID, oMessage.OrchestrationID, natsclient.ActivityMaxDeliver, err)
			if termErr := message.Term(); termErr != nil {
				err = errors.Join(err, fmt.Errorf("failed to TERM message: %w", termErr))
			}
		}
		return fmt.Errorf("failed to read orchestration data: %w", err)
	}

	activity, err := e.storedActivity(orchestration, oMessage.Activity.ID)
	if err != nil {
		// The steps of an orchestration never change, so delivering the message again cannot succeed. The orchestration is
		// left alone: failing it would let a wrong message stop an orchestration that is otherwise fine.
		e.Monitor.Severef("Dropping activity message: %v", err)
		if termErr := message.Term(); termErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to TERM message: %w", termErr))
		}
		return fmt.Errorf("activity message does not match its orchestration: %w", err)
	}
	oMessage.Activity = activity // Don't use the type or the discriminator of the message from here on

	if orchestration.ProcessingData == nil {
		orchestration.ProcessingData = make(map[string]any)
	}

	// attempt to restore trace ID from stored orchestration
	if traceParent := orchestration.EngineState.TraceContext; traceParent != "" {
		e.Monitor.Infof("Telemetry: continue trace from Orchestration's traceparent: %s", traceParent)
		carrier := propagation.MapCarrier{"traceparent": traceParent}
		ctx = otel.GetTextMapPropagator().Extract(ctx, carrier)
		orchestration.EngineState.TraceContext = "" // Clean up trace context after restoring it
	} else {
		e.Monitor.Debugf("Telemetry: continue trace from NATS message")
		// Extract trace context from message headers
		carrier := &natsHeaderCarrier{headers: message.Headers()}
		ctx = otel.GetTextMapPropagator().Extract(ctx, carrier)
	}

	if finishedBy(orchestration, oMessage.Activity.ID) {
		// The message finished the orchestration and was delivered again, so the response could not be published or the
		// message could not be acknowledged. Publish the response again; there is nothing left to run.
		e.Monitor.Infof("Orchestration %s already finished, publishing its response again", oMessage.OrchestrationID)
		return e.republishResponse(ctx, orchestration, message)
	}

	if orchestration.State == api.OrchestrationStateCompleted || orchestration.State == api.OrchestrationStateErrored {
		// The orchestration has already ended, for example because a parallel activity of the same step failed after this
		// message was enqueued, or because the message was delivered again after the end. Running the activity would start
		// work for an orchestration that is over, possibly after its compensation, so drop the message.
		e.Monitor.Infof("Skipping activity %s: orchestration %s is already %s", oMessage.Activity.ID,
			oMessage.OrchestrationID, orchestration.State)
		return natsclient.AckMessage(message)
	}

	if _, done := orchestration.Completed[oMessage.Activity.ID]; done && !finalDelivery {
		// The activity already completed and the message was delivered again, for example because enqueueing the next
		// step failed. Don't run the activity again; continue with the next step instead.
		e.Monitor.Infof("Activity %s of orchestration %s already completed, continuing with the next step",
			oMessage.Activity.ID, oMessage.OrchestrationID)
		activityContext := api.NewActivityContext(ctx, orchestration.ID, oMessage.Activity, orchestration.ProcessingData, orchestration.OutputData)
		return e.processOnActivityCompletion(activityContext, activityChanges{}, orchestration, revision, message, oMessage)
	}

	// Track attempt number for this activity — persisted across reschedules so all executions can be correlated
	if orchestration.EngineState.Attempts == nil {
		orchestration.EngineState.Attempts = make(map[string]int)
	}
	attempt := orchestration.EngineState.Attempts[oMessage.Activity.ID] + 1
	orchestration.EngineState.Attempts[oMessage.Activity.ID] = attempt

	// Start span with extracted context
	ctx, span := otel.GetTracerProvider().Tracer("cfm.pmanager.orchestrator").Start(ctx, "activity.process_message")
	defer span.End()
	span.SetAttributes(
		attribute.String("activity.type", string(oMessage.Activity.Type)),
		attribute.Int("activity.attempt", attempt),
	)

	activityContext := api.NewActivityContext(
		ctx,
		orchestration.ID,
		oMessage.Activity,
		orchestration.ProcessingData,
		orchestration.OutputData)

	if finalDelivery {
		// Safety net: the message has been redelivered so often that something is stuck, for example an activity that
		// reschedules forever or a completion that keeps failing. Stop here and mark the orchestration errored.
		e.Monitor.Severef("Giving up on activity %s of orchestration %s after %d deliveries",
			oMessage.Activity.ID, oMessage.OrchestrationID, natsclient.ActivityMaxDeliver)
		return e.handleFatalError(activityContext, activityChanges{}, orchestration, revision,
			fmt.Errorf("activity %s was delivered %d times without completing", oMessage.Activity.ID, natsclient.ActivityMaxDeliver), message)
	}

	e.Monitor.Debugf("Received activity message %s for orchestration %s (attempt %d)", oMessage.Activity.ID, oMessage.OrchestrationID, attempt)

	initActivityMetrics()
	activityAttrs := metric.WithAttributes(
		attribute.String("activity.type", string(oMessage.Activity.Type)),
		attribute.Int("activity.attempt", attempt),
	)
	activityStartedCounter.Add(ctx, 1, activityAttrs)
	activityStart := time.Now()

	// The activity works on the maps of the orchestration. Record what it changed, so that only its changes are written to
	// a state that parallel activities may have updated in the meantime.
	processingBefore, outputBefore := snapshotData(orchestration.ProcessingData), snapshotData(orchestration.OutputData)
	result := e.runActivity(ctx, orchestration, oMessage.Activity)
	changes := activityChanges{
		processing: processingBefore.changes(orchestration.ProcessingData),
		output:     outputBefore.changes(orchestration.OutputData),
	}

	activityDurationHistogram.Record(ctx, float64(time.Since(activityStart).Milliseconds()),
		metric.WithAttributes(
			attribute.String("activity.type", string(oMessage.Activity.Type)),
			attribute.String("result", result.Result.String()),
			attribute.Int("activity.attempt", attempt),
		))

	switch result.Result {
	case api.ActivityResultRetryError:
		return e.handleRetryError(activityContext, changes, orchestration, revision, message, oMessage.Activity.ID, result)

	case api.ActivityResultFatalError:
		return e.handleFatalError(activityContext, changes, orchestration, revision, result.Error, message)

	case api.ActivityResultWait:
		if err := e.persistState(activityContext, changes, orchestration, revision); err != nil {
			// Acking would lose the state the activity produced for good, so run the activity again later
			return natsclient.NakError(message, err)
		}
		return natsclient.AckMessage(message)

	case api.ActivityResultSchedule:
		// IMPORTANT: Must persist state BEFORE rescheduling
		// This ensures processing data is saved for the next invocation

		// Inject trace context into the engine state so that subsequent executions are under the same trace-id
		m := propagation.MapCarrier{}
		otel.GetTextMapPropagator().Inject(ctx, m)
		orchestration.EngineState.TraceContext = m["traceparent"]

		if err := e.persistState(activityContext, changes, orchestration, revision); err != nil {
			// The rescheduled run would see stale state, so run the activity again from the last persisted state
			return natsclient.NakError(message, err)
		}
		if err := message.NakWithDelay(result.WaitOnReschedule); err != nil {
			return fmt.Errorf("failed to reschedule schedule activity %s: %w", oMessage.OrchestrationID, err)
		}
		return nil
	}

	return e.processOnActivityCompletion(activityContext, changes, orchestration, revision, message, oMessage)
}

// storedActivity returns the activity with the given ID as it is stored with the orchestration. It returns an error if the
// orchestration has no such activity, or if the activity is not of the type that the executor runs. Types that differ only
// in dots and dashes share a consumer, see natsclient.ConsumerName, so they count as the same type.
func (e *NatsActivityExecutor) storedActivity(orchestration api.Orchestration, activityID string) (api.Activity, error) {
	activity, found := orchestration.GetActivity(activityID)
	if !found {
		return api.Activity{}, fmt.Errorf("orchestration %s has no activity %q", orchestration.ID, activityID)
	}
	if natsclient.ConsumerName(e.Namespace, activity.Type.String()) != natsclient.ConsumerName(e.Namespace, e.ActivityType) {
		return api.Activity{}, fmt.Errorf("activity %s of orchestration %s is of type %q, not of type %q",
			activityID, orchestration.ID, activity.Type, e.ActivityType)
	}
	return activity, nil
}

// runActivity runs the activity processor with a deadline of ActivityTimeout. Only the processor gets the deadline: the
// executor's own updates afterwards use the caller's context, so that the outcome is still recorded after an activity
// ran out of time. An activity that fails because it ran out of time is retried rather than failed, since agents
// commonly report any error from a downstream as fatal, and a slow downstream must not fail the orchestration for good.
func (e *NatsActivityExecutor) runActivity(ctx context.Context, orchestration api.Orchestration, activity api.Activity) api.ActivityResult {
	timeout := e.activityTimeout()
	activityCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// The context shares the orchestration's data maps, so values set by the processor are seen by the executor
	activityContext := api.NewActivityContext(activityCtx, orchestration.ID, activity, orchestration.ProcessingData, orchestration.OutputData)

	result := e.ActivityProcessor.Process(activityContext)

	if result.Result == api.ActivityResultFatalError && errors.Is(activityCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		e.Monitor.Warnf("Activity %s of orchestration %s did not finish within %s, retrying it", activity.ID, orchestration.ID, timeout)
		resultErr := result.Error
		if resultErr == nil {
			resultErr = context.DeadlineExceeded
		}
		return api.ActivityResult{
			Result: api.ActivityResultRetryError,
			Error:  fmt.Errorf("activity %s did not finish within %s: %w", activity.ID, timeout, resultErr),
		}
	}
	return result
}

// persistState saves the data the activity produced and the engine's bookkeeping to the KV store.
func (e *NatsActivityExecutor) persistState(activityContext api.ActivityContext, changes activityChanges, orchestration api.Orchestration, revision uint64) error {
	engineState := orchestration.EngineState
	if _, _, err := UpdateOrchestration(activityContext.Context(), orchestration, revision, e.Client, func(o *api.Orchestration) {
		changes.applyTo(o)
		o.EngineState.Merge(engineState)
	}); err != nil {
		e.Monitor.Warnf("Failed to persist orchestration state for %s: %v", orchestration.ID, err)
		return fmt.Errorf("failed to persist orchestration state for %s: %w", orchestration.ID, err)
	}
	return nil
}

func (e *NatsActivityExecutor) processOnActivityCompletion(
	activityContext api.ActivityContext,
	changes activityChanges,
	orchestration api.Orchestration,
	revision uint64,
	message jetstream.Msg,
	oMessage api.ActivityMessage) error {

	// The orchestration state must be saved and re-read to determine if activities completed after the last read and the orchestration is complete.
	engineState := orchestration.EngineState
	orchestration, revision, err := UpdateOrchestration(activityContext.Context(), orchestration, revision, e.Client, func(o *api.Orchestration) {
		changes.applyTo(o)
		o.EngineState.Merge(engineState)
		o.Completed[oMessage.Activity.ID] = struct{}{} // Mark current activity as completed
	})
	if err != nil {
		err = natsclient.NakError(message, err)
		return err
	}

	// Return if orchestration is in the error state since processing should stop
	if orchestration.State == api.OrchestrationStateErrored {
		return natsclient.AckMessage(message)
	}

	// Check if all parallel activities have completed and the orchestration can continue to the next step
	canProceed, err := orchestration.CanProceedToNextStep(oMessage.Activity.ID)
	if err != nil {
		err = natsclient.NakError(message, err)
		return fmt.Errorf("failed to proceed with orchestration %s: %w", oMessage.OrchestrationID, err)
	}

	if !canProceed {
		// Waiting for parallel activities to complete
		return natsclient.AckMessage(message)
	}

	next := orchestration.GetNextStepActivities(oMessage.Activity.ID)
	if len(next) == 0 {
		// No more steps, mark as completed
		return e.handleOrchestrationCompletion(activityContext, orchestration, revision, message)
	}

	// Enqueue next activities
	if err := EnqueueActivityMessages(activityContext.Context(), orchestration.Namespace, orchestration.ID, next, e.Client); err != nil {
		// Failed redeliver the message
		err = natsclient.NakError(message, err)
		return fmt.Errorf("failed to enqueue next orchestration activities %s: %w", oMessage.OrchestrationID, err)
	}

	return natsclient.AckMessage(message)
}

func (e *NatsActivityExecutor) handleOrchestrationCompletion(
	activityContext api.ActivityContext,
	orchestration api.Orchestration,
	revision uint64,
	message jetstream.Msg) error {
	// Mark as completed. The message is recorded as the one that finished the orchestration, so that a redelivery
	// publishes the response again if publishing it fails below, see finishedBy.
	_, _, err := UpdateOrchestration(activityContext.Context(), orchestration, revision, e.Client, func(o *api.Orchestration) {
		o.SetState(api.OrchestrationStateCompleted)
		o.EngineState.FinishedBy = activityContext.ID()
	})
	if err != nil {
		// Error marking, redeliver the message
		err = natsclient.NakError(message, err)
		return fmt.Errorf("failed to mark orchestration %s as completed: %v", orchestration.ID, err)
	}

	initOrchMetrics()
	orchCompletedCounter.Add(activityContext.Context(), 1, metric.WithAttributes(attribute.String("result", "success")))
	orchDurationHistogram.Record(activityContext.Context(), float64(time.Since(orchestration.CreatedTimestamp).Milliseconds()),
		metric.WithAttributes(attribute.String("result", "success")))

	err = e.publishResponse(activityContext.Context(), orchestration, "", "")
	if err != nil {
		return e.retryResponse(orchestration, message, err)
	}

	return natsclient.AckMessage(message)
}

// finishedBy reports whether the message of the given activity put the orchestration into its final state, see
// api.EngineState.FinishedBy.
func finishedBy(orchestration api.Orchestration, activityID string) bool {
	finished := orchestration.State == api.OrchestrationStateCompleted || orchestration.State == api.OrchestrationStateErrored
	return finished && activityID != "" && orchestration.EngineState.FinishedBy == activityID
}

// republishResponse publishes the response of a finished orchestration again and acknowledges the message. It handles a
// redelivery of the message that finished the orchestration: the response is built from the stored state and carries
// the same message ID as the first one, see ResponseMessageID.
func (e *NatsActivityExecutor) republishResponse(ctx context.Context, orchestration api.Orchestration, message jetstream.Msg) error {
	errorDetail, errorCause := "", ""
	if orchestration.State == api.OrchestrationStateErrored {
		errorDetail = api.FailureDetail(orchestration.EngineState.FinishedBy, orchestration.ID)
		errorCause = orchestration.EngineState.Error
	}
	if err := e.publishResponse(ctx, orchestration, errorDetail, errorCause); err != nil {
		return e.retryResponse(orchestration, message, err)
	}
	return natsclient.AckMessage(message)
}

// retryResponse asks for the message that finished an orchestration to be delivered again, because the response could
// not be published. The redelivery publishes it again, see republishResponse. On the final delivery the message is
// dropped loudly instead: the outcome is stored with the orchestration, but its initiator is not told.
func (e *NatsActivityExecutor) retryResponse(orchestration api.Orchestration, message jetstream.Msg, err error) error {
	err = fmt.Errorf("failed to publish the response of orchestration %s: %w", orchestration.ID, err)
	if natsclient.IsFinalDelivery(message, natsclient.ActivityMaxDeliver) {
		e.Monitor.Severef("Giving up on the response of orchestration %s after %d deliveries: %v",
			orchestration.ID, natsclient.ActivityMaxDeliver, err)
		if termErr := message.Term(); termErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to TERM message: %w", termErr))
		}
		return err
	}
	return natsclient.NakError(message, err)
}

// publishResponse reports the outcome of an orchestration to its initiator, on the subject selected by the manifest's
// reply-to token in the namespace of the orchestration. A non-empty errorDetail reports a failure:
// errorDetail describes it for the caller and errorCause is the underlying error, for operators.
//
// The response is published with the message ID of ResponseMessageID, so that publishing it again does not deliver it
// twice within the stream's duplicate window.
//
// Nothing is published for an orchestration whose initiator did not ask for a response, see api.Orchestration.NoResponse.
func (e *NatsActivityExecutor) publishResponse(ctx context.Context, orchestration api.Orchestration, errorDetail string, errorCause string) error {
	if orchestration.NoResponse {
		return nil
	}
	response := &model.OrchestrationResponse{
		ID:                    uuid.New().String(),
		ManifestID:            orchestration.ID,
		CorrelationID:         orchestration.CorrelationID,
		Success:               errorDetail == "" && orchestration.State != api.OrchestrationStateErrored,
		ErrorDetail:           errorDetail,
		ErrorCause:            errorCause,
		OrchestrationType:     orchestration.OrchestrationType,
		Properties:            orchestration.OutputData,
		CompensatedManifestID: orchestration.CompensatedOrchestrationID,
	}
	ser, err := json.Marshal(response)
	if err != nil {
		return fmt.Errorf("failed to marshal orchestration response: %w", err)
	}
	subject := natsclient.ResponseSubject(orchestration.Namespace, orchestration.ReplyTo)
	messageID := ResponseMessageID(orchestration.Namespace, orchestration.ID, response.Success)
	_, err = e.Client.Publish(ctx, subject, ser, jetstream.WithMsgID(messageID))
	return err
}

// handleRetryError handles retriable errors by persisting the orchestration state and redelivering the message after a
// delay: the activity's WaitOnReschedule if it set one, otherwise a backoff that grows with each retry. Once the
// activity has failed MaxActivityRetries times, the error is handled as fatal instead, so the orchestration is marked
// errored rather than retried forever.
func (e *NatsActivityExecutor) handleRetryError(
	activityContext api.ActivityContext,
	changes activityChanges,
	orchestration api.Orchestration,
	revision uint64,
	message jetstream.Msg,
	activityID string,
	result api.ActivityResult) error {

	resultErr := result.Error
	if resultErr == nil {
		resultErr = errors.New("activity requested a retry")
	}

	if orchestration.EngineState.Retries == nil {
		orchestration.EngineState.Retries = make(map[string]int)
	}
	retries := orchestration.EngineState.Retries[activityID] + 1
	orchestration.EngineState.Retries[activityID] = retries

	if retries >= e.maxActivityRetries() {
		e.Monitor.Severef("Giving up on activity %s of orchestration %s after %d failed attempts: %v",
			activityID, orchestration.ID, retries, resultErr)
		return e.handleFatalError(activityContext, changes, orchestration, revision,
			fmt.Errorf("activity %s failed %d times: %w", activityID, retries, resultErr), message)
	}

	delay := result.WaitOnReschedule
	if delay <= 0 {
		delay = natsclient.RetryDelay(retries)
	}

	// The message is redelivered either way; if the retry count could not be saved, the cap is still enforced by the
	// consumer's MaxDeliver
	_ = e.persistState(activityContext, changes, orchestration, revision)
	if err := message.NakWithDelay(delay); err != nil {
		return fmt.Errorf("retriable failure when executing activity message and NAK response %s (errors: %w, %v)",
			orchestration.ID, resultErr, err)
	}
	return fmt.Errorf("retriable failure when executing activity %s: %w", orchestration.ID, resultErr)
}

// handleFatalError handles unrecoverable errors by updating the orchestration state to "Errored", publishing the failure
// response and acknowledging the message.
//
// The failure is only reported once the errored state is stored, because the compensation starts from the stored state.
// If the state cannot be stored, the message is delivered again, see retryErroredState. If the response cannot be
// published, the message is delivered again as well, and the redelivery publishes the response from the stored state
// without running the activity again, see finishedBy.
//
// Returns an error with specific details about the fatal failure.
func (e *NatsActivityExecutor) handleFatalError(
	activityContext api.ActivityContext,
	changes activityChanges,
	orchestration api.Orchestration,
	revision uint64,
	resultErr error,
	message jetstream.Msg) error {
	engineState := orchestration.EngineState
	errorCause := truncateError(resultErr.Error())
	if _, _, err := UpdateOrchestration(activityContext.Context(), orchestration, revision, e.Client, func(o *api.Orchestration) {
		changes.applyTo(o)
		o.SetState(api.OrchestrationStateErrored)
		o.EngineState.Merge(engineState)
		o.EngineState.Error = errorCause
		o.EngineState.FinishedBy = activityContext.ID()
		orchestration = *o
	}); err != nil {
		return e.retryErroredState(orchestration.ID, message, resultErr, err)
	}

	initOrchMetrics()
	orchCompletedCounter.Add(activityContext.Context(), 1, metric.WithAttributes(attribute.String("result", "fatal")))
	orchDurationHistogram.Record(activityContext.Context(), float64(time.Since(orchestration.CreatedTimestamp).Milliseconds()),
		metric.WithAttributes(attribute.String("result", "fatal")))

	errorDetail := api.FailureDetail(activityContext.ID(), orchestration.ID)
	err := e.publishResponse(activityContext.Context(), orchestration, errorDetail, errorCause)
	if err != nil {
		return e.retryResponse(orchestration, message, err)
	}

	if err := message.Ack(); err != nil {
		return fmt.Errorf("fatal failure while executing activity %s (errors: %w, %v)",
			orchestration.ID, resultErr, err)
	}
	return fmt.Errorf("fatal failure while executing activity %s: %w", orchestration.ID, resultErr)
}

// retryErroredState asks for the message of a fatally failed activity to be delivered again, because the errored state
// could not be stored. The orchestration is still running in the store, so the redelivery runs the activity again. On the
// final delivery the message is dropped loudly instead: the orchestration stays in its last stored state, and its
// initiator is not told.
func (e *NatsActivityExecutor) retryErroredState(orchestrationID string, message jetstream.Msg, resultErr error, updateErr error) error {
	err := fmt.Errorf("failed to mark orchestration %s as errored: %w (activity failure: %w)", orchestrationID, updateErr, resultErr)
	if natsclient.IsFinalDelivery(message, natsclient.ActivityMaxDeliver) {
		e.Monitor.Severef("Giving up on storing the failure of orchestration %s after %d deliveries: %v",
			orchestrationID, natsclient.ActivityMaxDeliver, err)
		if termErr := message.Term(); termErr != nil {
			err = errors.Join(err, fmt.Errorf("failed to TERM message: %w", termErr))
		}
		return err
	}
	return natsclient.NakError(message, err)
}

// maxPersistedErrorBytes bounds the error stored in an orchestration's engine state and sent in its response. The error
// is returned, to callers with the admin scope only, by the Provision Manager API and by the Tenant Manager API as a
// participant profile's error cause. It may contain downstream response bodies, so a long error chain must not grow it
// without limit.
const maxPersistedErrorBytes = 2048

// truncateError cuts message to at most maxPersistedErrorBytes, without splitting a multibyte character.
func truncateError(message string) string {
	if len(message) <= maxPersistedErrorBytes {
		return message
	}
	const marker = " (truncated)"
	cut := maxPersistedErrorBytes - len(marker)
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut] + marker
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
