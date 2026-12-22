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

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/eclipse-cfm/cfm/common/dag"
	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/types"
)

type OrchestrationState uint

const (
	OrchestrationStateInitialized OrchestrationState = 0
	OrchestrationStateRunning     OrchestrationState = 1
	OrchestrationStateCompleted   OrchestrationState = 2
	OrchestrationStateErrored     OrchestrationState = 3
)

func (s OrchestrationState) String() string {
	switch s {
	case OrchestrationStateErrored:
		return "Errored"
	case OrchestrationStateCompleted:
		return "Completed"
	case OrchestrationStateInitialized:
		return "Initialized"
	case OrchestrationStateRunning:
		return "Running"
	}
	return "Unknown, code: " + strconv.Itoa(int(s))
}

// Orchestration is a collection of activities that are executed to allocate resources in the system. Activities are
// organized into parallel execution steps based on dependencies.
//
// As actions are completed, the orchestration system will update the Completed map.
type Orchestration struct {
	ID            string `json:"id"`
	CorrelationID string `json:"correlationId"`
	// Namespace is the namespace of the manifest that started this orchestration. Its definition is in the same
	// namespace. An orchestration stored without a namespace is in model.DefaultNamespace.
	Namespace string `json:"namespace,omitempty"`
	// DefinitionID is the type of the orchestration definition that this orchestration is based on. A definition type is
	// unique within the namespace of the orchestration.
	DefinitionID      string                  `json:"definitionId"`
	State             OrchestrationState      `json:"state"`
	StateTimestamp    time.Time               `json:"stateTimestamp"`
	CreatedTimestamp  time.Time               `json:"createdTimestamp"`
	OrchestrationType model.OrchestrationType `json:"orchestrationType"`
	Steps             []OrchestrationStep     `json:"steps"`
	ProcessingData    map[string]any          `json:"processingData"`
	OutputData        map[string]any          `json:"outputData"`
	Completed         map[string]struct{}     `json:"completed"`
	// EngineState holds the orchestration engine's own bookkeeping. It is kept apart from ProcessingData so that
	// neither the caller's payload nor activities can read or overwrite it.
	EngineState EngineState `json:"engineState"`
	// OriginTraceContext carries the W3C trace context (traceparent/tracestate) of the request that started
	// this orchestration, captured at execution time. It lets reactive flows that have no inbound message to
	// extract context from — notably auto-compensation launched from the KV watcher — link back to the
	// originating trace.
	OriginTraceContext map[string]string `json:"originTraceContext,omitempty"`
	// CompensatedOrchestrationID is the ID of the failed orchestration this orchestration was started to compensate.
	CompensatedOrchestrationID string `json:"compensatedOrchestrationId,omitempty"`
	// ReplyTo is the subject token of the manifest that started this orchestration. The orchestration response is
	// published to it, see natsclient.ResponseSubject.
	ReplyTo string `json:"replyTo,omitempty"`
	// NoResponse is set when nobody asked for the response of this orchestration, which is then not published. It would
	// otherwise stay in the work-queue stream, since no consumer takes it.
	NoResponse bool `json:"noResponse,omitempty"`
}

// EngineState is the orchestration engine's internal bookkeeping for an orchestration.
type EngineState struct {
	// TraceContext is the W3C traceparent that a rescheduled activity continues its trace from.
	TraceContext string `json:"traceContext,omitempty"`
	// Attempts counts the executions of each activity, keyed by activity ID.
	Attempts map[string]int `json:"attempts,omitempty"`
	// Retries counts the retriable failures of each activity, keyed by activity ID. Unlike Attempts it does not count
	// reschedules, so it can bound how often a failing activity is retried.
	Retries map[string]int `json:"retries,omitempty"`
	// Error is the error that put the orchestration into the errored state.
	Error string `json:"error,omitempty"`
	// FinishedBy is the ID of the activity whose message put the orchestration into its final state, completed or
	// errored. That message also publishes the orchestration response, so when it is delivered again the response is
	// published again instead of running the activity.
	FinishedBy string `json:"finishedBy,omitempty"`
}

// FailureDetail describes the failure of an orchestration for callers that must not see EngineState.Error, which may quote
// internal addresses and downstream responses. activityID is the activity that failed, or empty if it is not known.
func FailureDetail(activityID string, orchestrationID string) string {
	if activityID == "" {
		return fmt.Sprintf("orchestration %s failed", orchestrationID)
	}
	return fmt.Sprintf("activity %s of orchestration %s failed", activityID, orchestrationID)
}

// Merge copies the bookkeeping in from onto s. Attempts and Retries are merged per activity so that counts recorded for
// other activities in s are kept. TraceContext is last-writer-wins.
func (s *EngineState) Merge(from EngineState) {
	s.TraceContext = from.TraceContext
	if from.Error != "" {
		s.Error = from.Error
	}
	if len(from.Attempts) > 0 && s.Attempts == nil {
		s.Attempts = make(map[string]int, len(from.Attempts))
	}
	for id, attempt := range from.Attempts {
		s.Attempts[id] = attempt
	}
	if len(from.Retries) > 0 && s.Retries == nil {
		s.Retries = make(map[string]int, len(from.Retries))
	}
	for id, retries := range from.Retries {
		s.Retries[id] = retries
	}
}

func (o *Orchestration) SetState(state OrchestrationState) {
	o.State = state
	o.StateTimestamp = time.Now()
}

// CanProceedToNextStep returns if the orchestration is able to proceed to the next step or must wait.
func (o *Orchestration) CanProceedToNextStep(activityId string) (bool, error) {
	step, err := o.GetStepForActivity(activityId)
	if err != nil {
		return false, err // If the step can't be found, then, we shouldn't proceed
	}

	// Check completion
	for _, activity := range step.Activities {
		if activity.ID == activityId {
			continue // Skip current activity since it is completed but not yet tracked
		}
		if _, exists := o.Completed[activity.ID]; !exists {
			return false, nil
		}
	}
	return true, nil
}

// GetStepForActivity retrieves the orchestration step containing the specified activity ID. Returns an error if not found.
func (o *Orchestration) GetStepForActivity(activityId string) (*OrchestrationStep, error) {
	for _, step := range o.Steps {
		for _, activity := range step.Activities {
			if activity.ID == activityId {
				return &step, nil
			}
		}
	}
	return nil, errors.New("step not found for activity: " + activityId)
}

// GetActivity returns the activity with the given ID from the steps of the orchestration, and false if no step contains it.
func (o *Orchestration) GetActivity(activityID string) (Activity, bool) {
	for _, step := range o.Steps {
		for _, activity := range step.Activities {
			if activity.ID == activityID {
				return activity, true
			}
		}
	}
	return Activity{}, false
}

// GetNextStepActivities retrieves activities from the step immediately following the one containing the specified activity.
// Returns an empty slice if the specified activity is in the last step or not found.
func (o *Orchestration) GetNextStepActivities(currentActivity string) []Activity {
	for stepIndex, step := range o.Steps {
		for _, activity := range step.Activities {
			if activity.ID == currentActivity {
				// Found the current activity, return the next step's activities
				if stepIndex+1 < len(o.Steps) {
					return o.Steps[stepIndex+1].Activities
				}
				// No next step available
				return []Activity{}
			}
		}
	}
	// Current activity not found
	return []Activity{}
}

type OrchestrationStep struct {
	Activities []Activity `json:"activities"`
}

type ActivityType string

func (at ActivityType) String() string {
	return string(at)
}

type Activity struct {
	ID            string        `json:"id"`
	Type          ActivityType  `json:"type"`
	Discriminator Discriminator `json:"discriminator"`
	DependsOn     []string      `json:"dependsOn"`
}

// ActivityMessage used to enqueue an activity for processing.
// ActivityMessage asks the agent of an activity type to execute an activity of an orchestration. It is published to the
// subject of the activity type in the namespace of the orchestration, so the namespace of the agent that receives it
// is the namespace of the orchestration.
type ActivityMessage struct {
	OrchestrationID string   `json:"orchestrationID"`
	Activity        Activity `json:"activity"`
}

type MappingEntry struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

// UnmarshalJSON handles deserializing a MappingEntry from a string to a source/target pair.
func (m *MappingEntry) UnmarshalJSON(data []byte) error {
	// Try to unmarshal as string first
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		// If successful, use the string as both source and target
		m.Source = s
		m.Target = s
		return nil
	}

	// If string unmarshal fails, try as an object
	var objMap struct {
		Source string `json:"source"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal(data, &objMap); err != nil {
		return fmt.Errorf("failed to unmarshal MappingEntry: %w", err)
	}

	m.Source = objMap.Source
	m.Target = objMap.Target
	return nil
}

type OrchestrationDefinition struct {
	// Namespace is the namespace the definition belongs to. Together with Type it identifies the definition. An empty
	// namespace is model.DefaultNamespace.
	Namespace   string                  `json:"namespace,omitempty"`
	Type        model.OrchestrationType `json:"type"`
	TemplateRef string                  `json:"templateRef"`
	Version     int64                   `json:"version"`
	Description string                  `json:"description"`
	Active      bool                    `json:"active"`
	Schema      map[string]any          `json:"schema"`
	Activities  []Activity              `json:"activities"`
	// CompensationType is the orchestration type that is started when an orchestration of this definition fails. The
	// compensating definition is generated from the same template. When it is empty, a failed orchestration is not
	// compensated.
	CompensationType model.OrchestrationType `json:"compensationType,omitempty"`
}

// GetID returns the key of the definition, which is made of its namespace and its type, see DefinitionKey.
func (o *OrchestrationDefinition) GetID() string {
	return DefinitionKey(o.Namespace, o.Type.String())
}

func (o *OrchestrationDefinition) GetVersion() int64 {
	return o.Version
}

func (o *OrchestrationDefinition) IncrementVersion() {
	o.Version++
}

// ActivityDefinition represents a single activity in the orchestration
type ActivityDefinition struct {
	// Namespace is the namespace the definition belongs to. Together with Type it identifies the definition. Only
	// orchestration definitions of the same namespace can use it. An empty namespace is model.DefaultNamespace.
	Namespace    string         `json:"namespace,omitempty"`
	Type         ActivityType   `json:"type"`
	Version      int64          `json:"version"`
	Description  string         `json:"description"`
	InputSchema  map[string]any `json:"inputSchema"`
	OutputSchema map[string]any `json:"outputSchema"`
}

// GetID returns the key of the definition, which is made of its namespace and its type, see DefinitionKey.
func (o *ActivityDefinition) GetID() string {
	return DefinitionKey(o.Namespace, o.Type.String())
}

func (o *ActivityDefinition) GetVersion() int64 {
	return o.Version
}

func (o *ActivityDefinition) IncrementVersion() {
	o.Version++
}

// definitionKeySeparator separates the namespace from the type in a definition key. Neither a namespace nor a type can
// contain it, see model.ValidateNamespace and the modeltype validation.
const definitionKeySeparator = "/"

// DefinitionKey returns the key that identifies the orchestration or activity definition of the given type in the given
// namespace. An empty namespace is model.DefaultNamespace.
func DefinitionKey(namespace string, definitionType string) string {
	return model.NamespaceOrDefault(namespace) + definitionKeySeparator + definitionType
}

// MaxDefinitionKeyLength is the longest definition key that the definition store holds, see DefinitionKey.
const MaxDefinitionKeyLength = 255

// Validate returns a client error if no orchestration can ever run with the definition. The type must be a valid type
// whose key, see DefinitionKey, fits into the definition store. There must be at least one activity, the activity IDs
// must be unique, and the activities must only depend on each other, without a cycle. Whether the activity types exist
// and provide each other's input is not checked.
func (o *OrchestrationDefinition) Validate() error {
	if err := model.Validator.Var(o.Type.String(), "required,modeltype"); err != nil {
		return types.NewClientError("invalid orchestration type %q: must consist of letters, digits, '.', '_' and '-'", o.Type)
	}
	if maxLength := MaxDefinitionKeyLength - len(DefinitionKey(o.Namespace, "")); len(o.Type) > maxLength {
		// the type is not quoted, since it is too long
		return types.NewClientError("invalid orchestration type: must be at most %d characters in this namespace", max(maxLength, 0))
	}

	path := "activities." + o.Type.String()
	if len(o.Activities) == 0 {
		return types.NewValidationError(path, "an orchestration type must have at least one activity")
	}
	ids := make(map[string]struct{}, len(o.Activities))
	for _, activity := range o.Activities {
		if activity.ID == "" {
			return types.NewValidationError(path, "an activity must have an ID")
		}
		if _, exists := ids[activity.ID]; exists {
			return types.NewValidationError(path, fmt.Sprintf("duplicate activity ID: %s", activity.ID))
		}
		ids[activity.ID] = struct{}{}
	}
	if _, err := sortActivities(o.Activities); err != nil {
		return types.NewValidationError(path, err.Error())
	}
	return nil
}

// OrchestrationKey returns the key of the orchestration with the given ID in the given namespace, under which its state
// is stored in the JetStream key-value store and its entry in the orchestration index: namespace + "." + ID. An empty
// namespace is model.DefaultNamespace. A namespace does not contain a dot, so the keys of different namespaces never
// collide, and "<bucket>.<namespace>.>" are exactly the keys of a namespace, also in NATS permissions.
func OrchestrationKey(namespace string, id string) string {
	return model.NamespaceOrDefault(namespace) + "." + id
}

// MaxOrchestrationKeyLength is the longest orchestration key that the orchestration index stores, see OrchestrationKey.
const MaxOrchestrationKeyLength = 255

// compensationIDSuffix is appended to the ID of a failed orchestration to form the ID of its compensation.
const compensationIDSuffix = "-compensation"

// CompensationID returns the ID of the compensation orchestration for the given orchestration. It is derived from the
// orchestration ID so that the compensation is started only once, even if the failure is handled more than once.
func CompensationID(orchestrationID string) string {
	return orchestrationID + compensationIDSuffix
}

// ValidateOrchestrationID returns an error if an orchestration with the given manifest ID cannot be stored and indexed in
// the given namespace. The ID must be a single token, see model.ValidateManifestID, and short enough for its key, see
// OrchestrationKey, to fit into the orchestration index. An orchestration that is started by a caller must also leave
// room for the ID of its compensation, see CompensationID. A compensation, which is started by the Provision Manager with
// that longer ID, only has to fit itself.
func ValidateOrchestrationID(namespace string, id string, compensation bool) error {
	if err := model.ValidateManifestID(id); err != nil {
		return err
	}
	maxLength := MaxOrchestrationKeyLength - len(OrchestrationKey(namespace, ""))
	if !compensation {
		maxLength -= len(compensationIDSuffix)
	}
	if maxLength < 1 {
		return errors.New("invalid id: the namespace is too long to hold an orchestration")
	}
	if len(id) > maxLength {
		return fmt.Errorf("invalid id: must be at most %d characters in this namespace", maxLength)
	}
	return nil
}

// InstantiateOrchestration creates and returns an initialized Orchestration based on the provided definition and inputs.
// It validates activity dependencies and organizes activities into parallel execution steps based on those dependencies.
func InstantiateOrchestration(id string, correlationID string, orchestrationType model.OrchestrationType, definitionID string, activities []Activity, data map[string]any) (*Orchestration, error) {

	if definitionID == "" {
		return nil, types.NewValidationError("definitionID", "cannot be empty")
	}

	processingData := make(map[string]any)
	for k, v := range data {
		processingData[k] = v
	}

	now := time.Now()
	orchestration := &Orchestration{
		ID:                id,
		CorrelationID:     correlationID,
		DefinitionID:      definitionID,
		OrchestrationType: orchestrationType,
		State:             OrchestrationStateInitialized,
		StateTimestamp:    now,
		CreatedTimestamp:  now,
		Steps:             make([]OrchestrationStep, 0, len(activities)),
		ProcessingData:    processingData,
		OutputData:        make(map[string]any),
		Completed:         make(map[string]struct{}),
	}

	sorted, err := sortActivities(activities)
	if err != nil {
		return nil, err
	}

	// Reverse the iteration order because the sorted list starts with the activities that must be processed last
	levels := slices.Clone(sorted.ParallelLevels)
	slices.Reverse(levels)

	for _, level := range levels {
		step := OrchestrationStep{
			Activities: make([]Activity, 0, len(level.Vertices)),
		}
		for _, vertex := range level.Vertices {
			step.Activities = append(step.Activities, vertex.Value)
		}
		orchestration.Steps = append(orchestration.Steps, step)
	}

	return orchestration, nil
}

// sortActivities groups the activities into levels that can run in parallel, starting with the activities that must be
// processed last. It returns an error if an activity depends on an activity that is not in the list, or if the
// dependencies form a cycle. Of several activities with the same ID only the first is kept.
func sortActivities(activities []Activity) (*dag.ParallelSortResult[Activity], error) {
	graph := dag.NewGraph[Activity]()
	for _, activity := range activities {
		graph.AddVertex(activity.ID, &activity)
	}
	for _, activity := range activities {
		for _, dependency := range activity.DependsOn {
			if _, exists := graph.Vertices[dependency]; !exists {
				return nil, fmt.Errorf("dependency not found: %s", dependency)
			}
			graph.AddEdge(activity.ID, dependency)
		}
	}
	sorted := graph.ParallelTopologicalSort()
	if sorted.HasCycle {
		return nil, fmt.Errorf("cycle detected in orchestration definition: %s", sorted.CyclePath)
	}
	return sorted, nil
}
