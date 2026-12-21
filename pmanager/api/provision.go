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

package api

import (
	"context"
	"encoding/json"
	"iter"
	"reflect"

	"time"

	"github.com/eclipse-cfm/cfm/common/model"
	"github.com/eclipse-cfm/cfm/common/query"
	"github.com/eclipse-cfm/cfm/common/store"
	"github.com/eclipse-cfm/cfm/common/system"
)

const (
	ProvisionManagerKey  system.ServiceType = "pmapi:ProvisionManager"
	DefinitionStoreKey   system.ServiceType = "pmapi:DefinitionStore"
	OrchestratorKey      system.ServiceType = "pmapi:Orchestrator"
	DefinitionManagerKey system.ServiceType = "pmapi:DefinitionManager"
)

// ProvisionManager handles orchestration execution and resource management.
//
// An orchestration belongs to the namespace of the manifest that started it. The methods that read orchestrations only
// return orchestrations of the given namespace. An empty namespace is model.DefaultNamespace.
type ProvisionManager interface {

	// Start initializes a new orchestration and starts its execution, using the definitions of the namespace of the
	// manifest. A manifest without a namespace is started in model.DefaultNamespace.
	// If a recoverable error is encountered one of model.RecoverableError, model.ClientError, or model.FatalError will be returned.
	Start(ctx context.Context, manifest *model.OrchestrationManifest) (*Orchestration, error)

	// Cancel terminates an orchestration execution.
	// If a recoverable error is encountered one of model.RecoverableError, model.ClientError, or model.FatalError will be returned.
	Cancel(ctx context.Context, namespace string, orchestrationID string) error

	// GetOrchestration returns the orchestration of the namespace with the given ID, or nil if not found.
	GetOrchestration(ctx context.Context, namespace string, orchestrationID string) (*Orchestration, error)

	// QueryOrchestrations returns a sequence of the orchestration entries of the namespace matching the given predicate.
	QueryOrchestrations(
		ctx context.Context,
		namespace string,
		predicate query.Predicate,
		options store.PaginationOptions) iter.Seq2[*OrchestrationEntry, error]

	// CountOrchestrations returns the number of orchestrations of the namespace matching the given predicate.
	CountOrchestrations(ctx context.Context, namespace string, predicate query.Predicate) (int64, error)
}

// Orchestrator manages asynchronous execution of orchestrations.
// Implementations must support idempotent behavior.
type Orchestrator interface {

	// Execute starts the execution of the specified orchestration, processing its steps and activities.
	Execute(ctx context.Context, orchestration *Orchestration) error

	// GetOrchestration retrieves the Orchestration of the namespace with the given ID or nil if not found.
	GetOrchestration(ctx context.Context, namespace string, id string) (*Orchestration, error)
}

// ActivityProcessor processes the activities of an orchestration that an agent is responsible for.
// Process handles an activity, taking an ActivityContext and returning an ActivityResult. The engine calls Process for
// every activity, whatever its discriminator; an implementation that handles several kinds of work can select by
// ActivityContext.Discriminator.
type ActivityProcessor interface {
	Process(activityContext ActivityContext) ActivityResult
}

type ActivityResultType int

func (r ActivityResultType) String() string {
	switch r {
	case ActivityResultWait:
		return "wait"
	case ActivityResultComplete:
		return "complete"
	case ActivityResultSchedule:
		return "schedule"
	case ActivityResultRetryError:
		return "retry_error"
	case ActivityResultFatalError:
		return "fatal_error"
	default:
		return "unknown"
	}
}

const (
	ActivityResultWait       = 0
	ActivityResultComplete   = 1
	ActivityResultSchedule   = 2
	ActivityResultRetryError = -1
	ActivityResultFatalError = -2
)

type ActivityResult struct {
	Result           ActivityResultType
	WaitOnReschedule time.Duration
	Error            error
}

type Discriminator string

func (ad Discriminator) String() string {
	return string(ad)
}

// ActivityContext provides context to current activity, including access to persistent storage.
//
// Activities of the same step run in parallel, and each works on the values as they were when it was started. When an
// activity returns, the engine stores only the keys it changed: those whose value differs from the one it started with,
// and those it deleted. Keys it did not change keep the value that a parallel activity may have stored in the meantime.
// If parallel activities change the same key, the change stored last wins, also if it deletes the key. A value is stored
// as a whole, so parallel changes within one value are not merged. The same applies to the output values.
type ActivityContext interface {
	// OID returns the ID of the orchestration that owns the activity
	OID() string

	// ID returns the ID of the current activity
	ID() string

	// Discriminator returns the discriminator of the current activity; may be empty
	Discriminator() Discriminator

	// SetValue sets a value in the persistent context that can be accessed by other activities
	SetValue(key string, value any)

	// Value retrieves a value from the context
	Value(key string) (any, bool)

	// Values returns the map of persistent context values
	Values() map[string]any

	// ReadValues deserializes the payload into the given result object; must be a pointer. Use JSON tags to control field names and validation.
	ReadValues(result any) error

	// Delete removes a persistent value from the context. The key is also removed from the stored values, even if a
	// parallel activity changed it in the meantime. Deleting a key that did not exist when the activity was started has
	// no effect on the stored values.
	Delete(key string)

	// SetOutputValue sets a value to be returned by the orchestrator
	SetOutputValue(key string, value any)

	// OutputValues returns the map of output values to be returned by the orchestrator
	OutputValues() map[string]any

	// Context returns the underlying context
	Context() context.Context
}

// DefinitionManager manages the orchestration and activity definitions of each namespace. An orchestration definition
// can only use the activity definitions of its own namespace. An empty namespace is model.DefaultNamespace.
type DefinitionManager interface {
	// CreateOrchestrationDefinition stores the definition in its namespace. It returns types.ErrConflict if a definition
	// of the same namespace and type exists.
	CreateOrchestrationDefinition(ctx context.Context, definition *OrchestrationDefinition) (*OrchestrationDefinition, error)
	// CreateOrchestrationDefinitions stores the definitions, for example those of one orchestration template, in one
	// transaction: either all of them are stored or none is. It returns types.ErrConflict if one of them exists.
	CreateOrchestrationDefinitions(ctx context.Context, definitions []*OrchestrationDefinition) ([]*OrchestrationDefinition, error)
	DeleteOrchestrationDefinition(ctx context.Context, namespace string, templateRef string) error
	GetOrchestrationDefinitions(ctx context.Context, namespace string) ([]OrchestrationDefinition, error)
	GetOrchestrationDefinitionsByTemplate(ctx context.Context, namespace string, templateRef string) ([]OrchestrationDefinition, error)
	QueryOrchestrationDefinitions(ctx context.Context, namespace string, predicate query.Predicate) ([]OrchestrationDefinition, error)

	// CreateActivityDefinition stores the definition in its namespace. It returns types.ErrConflict if a definition of
	// the same namespace and type exists.
	CreateActivityDefinition(ctx context.Context, definition *ActivityDefinition) (*ActivityDefinition, error)
	DeleteActivityDefinition(ctx context.Context, namespace string, atype ActivityType) error
	GetActivityDefinitions(ctx context.Context, namespace string) ([]ActivityDefinition, error)
}

type defaultActivityContext struct {
	activity       Activity
	oID            string
	context        context.Context
	processingData map[string]any
	outputData     map[string]any
}

func NewActivityContext(
	ctx context.Context,
	oID string,
	activity Activity,
	processingData map[string]any,
	outputData map[string]any) ActivityContext {
	return defaultActivityContext{
		activity:       activity,
		oID:            oID,
		context:        ctx,
		processingData: processingData,
		outputData:     outputData,
	}
}

func (d defaultActivityContext) Context() context.Context {
	return d.context
}

func (d defaultActivityContext) Discriminator() Discriminator {
	return d.activity.Discriminator
}

func (d defaultActivityContext) ID() string {
	return d.activity.ID
}

func (d defaultActivityContext) OID() string {
	return d.oID
}

func (d defaultActivityContext) SetValue(key string, value any) {
	d.processingData[key] = value
}

func (d defaultActivityContext) Value(key string) (any, bool) {
	value, ok := d.processingData[key]
	return value, ok
}

func (d defaultActivityContext) ReadValues(result any) error {
	input, err := json.Marshal(d.processingData)
	if err != nil {
		return err
	}
	err = json.Unmarshal(input, result)
	if err != nil {
		return err
	}

	kind := reflect.TypeOf(result).Kind()
	if kind == reflect.Ptr {
		kind = reflect.TypeOf(result).Elem().Kind()
	}
	if kind == reflect.Struct || kind == reflect.Interface {
		if err := model.Validator.Struct(result); err != nil {
			return err
		}
	}
	return nil
}

func (d defaultActivityContext) Values() map[string]any {
	return d.processingData
}

func (d defaultActivityContext) Delete(key string) {
	delete(d.processingData, key)
}

func (d defaultActivityContext) SetOutputValue(key string, value any) {
	d.outputData[key] = value
}

func (d defaultActivityContext) OutputValues() map[string]any {
	return d.outputData
}
