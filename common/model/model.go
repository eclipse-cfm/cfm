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

package model

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-playground/validator/v10"
)

var Validator = initValidator()

// subjectTokenPattern restricts a reply-to subject token or a namespace to the characters allowed by the modeltype
// check, without dots, so that it is exactly one subject token.
var subjectTokenPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// ValidateReplyTo returns an error if the given reply-to value is not a single subject token, that is, if it is empty or
// contains anything other than letters, digits, underscores and hyphens. Dots, which separate subject tokens, and the
// wildcards '*' and '>' are rejected.
func ValidateReplyTo(replyTo string) error {
	if !subjectTokenPattern.MatchString(replyTo) {
		return fmt.Errorf("invalid replyTo %q: must be a single subject token of letters, digits, '_' and '-'", replyTo)
	}
	return nil
}

// DefaultNamespace is the namespace of a manifest, an orchestration or a definition that does not name one. Managers
// that do not use namespaces, such as the Tenant Manager, work in this namespace.
const DefaultNamespace = "default"

// ValidateNamespace returns an error if the given namespace is not a single subject token, that is, if it is empty or
// contains anything other than letters, digits, underscores and hyphens. The namespace becomes part of subjects and
// keys, so dots, which separate subject tokens, and the wildcards '*' and '>' are rejected.
func ValidateNamespace(namespace string) error {
	if !subjectTokenPattern.MatchString(namespace) {
		return fmt.Errorf("invalid namespace %q: must be a single subject token of letters, digits, '_' and '-'", namespace)
	}
	return nil
}

// NamespaceOrDefault returns the given namespace, or DefaultNamespace if it is empty.
func NamespaceOrDefault(namespace string) string {
	if namespace == "" {
		return DefaultNamespace
	}
	return namespace
}

// ValidateManifestID returns an error if the given manifest ID is not a single subject token, that is, if it is empty or
// contains anything other than letters, digits, underscores and hyphens. The ID becomes part of the key under which the
// orchestration is stored, so dots, which separate key tokens, and the wildcards '*' and '>' are rejected. The Provision
// Manager also limits the length of the ID, which depends on the namespace of the manifest.
func ValidateManifestID(id string) error {
	if !subjectTokenPattern.MatchString(id) {
		// the ID is not quoted, since it has no length limit at this point
		return errors.New("invalid id: must consist of letters, digits, '_' and '-'")
	}
	return nil
}

// MaxCorrelationIDLength is the maximum number of characters of the correlation ID of a manifest.
const MaxCorrelationIDLength = 255

// ValidateCorrelationID returns an error if the given correlation ID is longer than MaxCorrelationIDLength characters or
// contains control characters. The initiator chooses the correlation ID freely apart from that, since it is only stored
// and returned in the response, and is never part of a subject or a key.
func ValidateCorrelationID(correlationID string) error {
	if utf8.RuneCountInString(correlationID) > MaxCorrelationIDLength {
		return fmt.Errorf("invalid correlationId: must be at most %d characters", MaxCorrelationIDLength)
	}
	if strings.ContainsFunc(correlationID, unicode.IsControl) {
		return errors.New("invalid correlationId: must not contain control characters")
	}
	return nil
}

// OrchestrationManifest represents the configuration details for the execution of an orchestration.
//
// The manifest includes a unique identifier, the orchestration type, and a payload of orchestration-specific data, which
// will be passed as input to the Orchestration.
type OrchestrationManifest struct {
	// ID identifies the orchestration in its namespace. It is a single token without dots, see ValidateManifestID.
	ID string `json:"id" validate:"required,manifestid"`
	// CorrelationID is an ID of the initiator, which is returned in the response, see ValidateCorrelationID.
	CorrelationID     string            `json:"correlationId" validate:"required,correlationid"`
	OrchestrationType OrchestrationType `json:"orchestrationType" validate:"required"`
	Payload           map[string]any    `json:"payload,omitempty"`
	// ReplyTo is the subject token the Provision Manager publishes the orchestration response to, so that each
	// initiator receives its own responses. It is a single token without dots, see ValidateReplyTo. When it is empty,
	// the response is published to the default response subject, unless NoResponse is set.
	ReplyTo string `json:"replyTo,omitempty" validate:"omitempty,replyto"`
	// Namespace is the namespace of the manager that sends the manifest. The orchestration runs with the definitions of
	// this namespace. It is a single token without dots, see ValidateNamespace. When it is empty, the Provision Manager
	// uses DefaultNamespace.
	Namespace string `json:"namespace,omitempty" validate:"omitempty,namespace"`
	// CompensatedManifestID is set by the Provision Manager when it starts this orchestration to compensate a failed
	// one. It is never read from serialized manifests, so external callers cannot claim to compensate an orchestration.
	CompensatedManifestID string `json:"-"`
	// NoResponse is set by the Provision Manager when nobody waits for the response of this orchestration, so that none
	// is published. It is never read from serialized manifests.
	NoResponse bool `json:"-"`
}

// OrchestrationResponse returned when a system deployment completes.
type OrchestrationResponse struct {
	ID                string            `json:"id" validate:"required"`
	ManifestID        string            `json:"manifestId" validate:"required"`
	CorrelationID     string            `json:"correlationId" validate:"required"`
	OrchestrationType OrchestrationType `json:"orchestrationType" validate:"required"`
	Success           bool              `json:"success"`
	// ErrorDetail says why the orchestration failed in words written for the caller that started it.
	ErrorDetail string `json:"errorDetail,omitempty"`
	// ErrorCause is the underlying error of a failed orchestration. It may quote internal addresses and downstream
	// responses, so it must only be shown to operators.
	ErrorCause string         `json:"errorCause,omitempty"`
	Properties map[string]any `json:"properties"`
	// CompensatedManifestID references the failed orchestration this orchestration compensated, if any.
	CompensatedManifestID string `json:"compensatedManifestId,omitempty"`
}

type OrchestrationType string

func (dt OrchestrationType) String() string {
	return string(dt)
}

// MaxQueryLimit is the largest number of entities that one query request returns.
const MaxQueryLimit = 10000

// DefaultQueryLimit is the number of entities that a query request returns at most when it names no limit.
const DefaultQueryLimit = 100

// Query is the body of a query request. The limits of the predicate are enforced by query.ParsePredicate; the
// maxLength tag documents the length limit in the OpenAPI document and has to match query.MaxPredicateLength.
//
// Offset and Limit are checked by Validator, so a value out of range is rejected and not corrected. The minimum and
// maximum tags document the range in the OpenAPI document and have to match the validate tags and MaxQueryLimit, and
// the description of Limit has to name DefaultQueryLimit.
//
// Counting the matching entities takes a second pass over them, so it is only done when Count is set.
type Query struct {
	Predicate string `json:"predicate" required:"true" maxLength:"4096" description:"A predicate in the CFM query language with at most 32 nested levels of parentheses"`
	Offset    int64  `json:"offset" validate:"min=0" minimum:"0" description:"The number of matching entities to skip"`
	Limit     int64  `json:"limit" validate:"min=0,max=10000" minimum:"0" maximum:"10000" description:"The largest number of entities to return. 0 or a missing value means 100"`
	Count     bool   `json:"count" description:"Whether to count all matching entities. The number is returned in the X-Total-Count header, and the Link header then also names the next and the last page"`
}

func None() Query {
	return Query{
		Predicate: "true",
	}
}

func initValidator() *validator.Validate {
	v := validator.New()

	// Report fields by their JSON names, so that errors refer to what the client sent
	v.RegisterTagNameFunc(func(field reflect.StructField) string {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		switch name {
		case "-":
			return ""
		case "":
			return field.Name
		default:
			return name
		}
	})

	_ = v.RegisterValidation("modeltype", func(fl validator.FieldLevel) bool {
		value := fl.Field().String()
		// Only allow alphanumeric, dots, underscores, and hyphens
		match, _ := regexp.MatchString(`^[a-zA-Z0-9._-]+$`, value)
		return match
	})

	// replyto validates reply-to subject tokens, see ValidateReplyTo
	_ = v.RegisterValidation("replyto", func(fl validator.FieldLevel) bool {
		return ValidateReplyTo(fl.Field().String()) == nil
	})

	// namespace validates namespaces, see ValidateNamespace
	_ = v.RegisterValidation("namespace", func(fl validator.FieldLevel) bool {
		return ValidateNamespace(fl.Field().String()) == nil
	})

	// manifestid validates manifest IDs, see ValidateManifestID
	_ = v.RegisterValidation("manifestid", func(fl validator.FieldLevel) bool {
		return ValidateManifestID(fl.Field().String()) == nil
	})

	// correlationid validates correlation IDs, see ValidateCorrelationID
	_ = v.RegisterValidation("correlationid", func(fl validator.FieldLevel) bool {
		return ValidateCorrelationID(fl.Field().String()) == nil
	})
	return v
}

// ValidationMessage describes a validation error returned by Validator as a list of the failed fields and checks, for
// example "field 'dataspaceSpec.credentialSpecs[0].id' failed the 'required' check". Other errors are returned as is.
func ValidationMessage(err error) string {
	var fieldErrors validator.ValidationErrors
	if !errors.As(err, &fieldErrors) {
		return err.Error()
	}
	messages := make([]string, 0, len(fieldErrors))
	for _, fieldError := range fieldErrors {
		// The namespace starts with the name of the validated struct, which means nothing to the client
		field := fieldError.Namespace()
		if _, rest, found := strings.Cut(field, "."); found {
			field = rest
		}
		check := fieldError.Tag()
		if fieldError.Param() != "" {
			check += "=" + fieldError.Param()
		}
		messages = append(messages, fmt.Sprintf("field '%s' failed the '%s' check", field, check))
	}
	return strings.Join(messages, "; ")
}
