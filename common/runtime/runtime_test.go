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

package runtime

import (
	"errors"
	"strings"
	"testing"

	"github.com/eclipse-cfm/cfm/common/system"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingAssembly reports the failure, if any, once it is started, and counts how often it is shut down.
type failingAssembly struct {
	system.DefaultServiceAssembly
	failure   error
	shutdowns int
}

func (a *failingAssembly) Name() string { return "failing" }

func (a *failingAssembly) Start(ctx *system.StartContext) error {
	if a.failure != nil {
		ctx.ReportFailure(a.failure)
	}
	return nil
}

func (a *failingAssembly) Shutdown() error {
	a.shutdowns++
	return nil
}

func TestAssembleAndLaunch_StopsWhenAnAssemblyFails(t *testing.T) {
	assembly := &failingAssembly{failure: errors.New("listener failed")}
	assembler := system.NewServiceAssembler(system.NoopMonitor{}, viper.New(), system.DebugMode)
	assembler.Register(assembly)

	require.PanicsWithError(t, "test failed: listener failed", func() {
		AssembleAndLaunch(assembler, "test", system.NoopMonitor{}, make(chan struct{}))
	})

	assert.Equal(t, 1, assembly.shutdowns, "the runtime must be shut down before the process exits")
}

func TestAssembleAndLaunch_StopsOnSignal(t *testing.T) {
	assembly := &failingAssembly{}
	assembler := system.NewServiceAssembler(system.NoopMonitor{}, viper.New(), system.DebugMode)
	assembler.Register(assembly)
	shutdown := make(chan struct{})
	close(shutdown)

	require.NotPanics(t, func() { AssembleAndLaunch(assembler, "test", system.NoopMonitor{}, shutdown) })

	assert.Equal(t, 1, assembly.shutdowns)
}

func TestCheckRequiredParams(t *testing.T) {
	tests := []struct {
		name        string
		params      []any
		expectError bool
		errorMsg    string
	}{
		{
			name:        "empty parameters should pass",
			params:      []any{},
			expectError: false,
		},
		{
			name:        "valid pair of parameters should pass",
			params:      []any{"key", "value"},
			expectError: false,
		},
		{
			name:        "multiple valid pairs should pass",
			params:      []any{"key1", "value1", "key2", "value2"},
			expectError: false,
		},
		{
			name:        "odd number of parameters should fail",
			params:      []any{"key"},
			expectError: true,
			errorMsg:    "arguments must be even, got 1",
		},
		{
			name:        "three parameters should fail",
			params:      []any{"key1", "value1", "key2"},
			expectError: true,
			errorMsg:    "arguments must be even, got 3",
		},
		{
			name:        "nil value at odd index should fail",
			params:      []any{"key", nil},
			expectError: true,
			errorMsg:    "key not specified",
		},
		{
			name:        "nil value in second pair should fail",
			params:      []any{"key1", "value1", "key2", nil},
			expectError: true,
			errorMsg:    "key2 not specified",
		},
		{
			name:        "multiple nil values should fail with multiple errors",
			params:      []any{"key1", nil, "key2", nil},
			expectError: true,
			errorMsg:    "key1 not specified, key2 not specified",
		},
		{
			name:        "nil key at even index is allowed",
			params:      []any{nil, "value"},
			expectError: false,
		},
		{
			name:        "mix of valid and invalid parameters",
			params:      []any{"key1", "value1", "key2", nil, "key3", "value3"},
			expectError: true,
			errorMsg:    "key2 not specified",
		},
		{
			name:        "empty string values are not allowed",
			params:      []any{"key1", 0, "key2", "", "key3", false},
			expectError: true,
			errorMsg:    "key2 is empty",
		},
		{
			name:        "zero integer value is allowed",
			params:      []any{"key", 0},
			expectError: false,
		},
		{
			name:        "false boolean value is allowed",
			params:      []any{"key", false},
			expectError: false,
		},
		{
			name:        "multiple nil keys with valid values",
			params:      []any{nil, "value1", nil, "value2"},
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckRequiredParams(tt.params...)

			if tt.expectError {
				if err == nil {
					t.Errorf("expected error but got none")
					return
				}

				if !strings.Contains(err.Error(), "missing parameters:") {
					t.Errorf("expected error to contain 'missing parameters:', got: %v", err)
				}

				if tt.errorMsg != "" && !strings.Contains(err.Error(), tt.errorMsg) {
					t.Errorf("expected error to contain '%s', got: %v", tt.errorMsg, err)
				}
			} else {
				if err != nil {
					t.Errorf("expected no error but got: %v", err)
				}
			}
		})
	}
}

func TestValidateParamsOddNumberCheck(t *testing.T) {
	// Test specifically for odd number validation
	tests := []struct {
		name   string
		params []any
		count  int
	}{
		{"single param", []any{"key"}, 1},
		{"three params", []any{"key1", "value1", "key2"}, 3},
		{"five params", []any{"key1", "value1", "key2", "value2", "key3"}, 5},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckRequiredParams(tt.params...)

			if err == nil {
				t.Error("expected error for odd number of parameters")
				return
			}

			expectedMsg := "arguments must be even, got " + string(rune(tt.count+'0'))
			if !strings.Contains(err.Error(), expectedMsg) {
				t.Errorf("expected error to contain '%s', got: %v", expectedMsg, err)
			}
		})
	}
}

func TestValidateParamsNilValueCheck(t *testing.T) {
	// Test specifically for nil value validation at odd indices
	tests := []struct {
		name     string
		params   []any
		errorMsg string
	}{
		{
			name:     "nil at index 1",
			params:   []any{"key", nil},
			errorMsg: "key not specified",
		},
		{
			name:     "nil at index 3",
			params:   []any{"key1", "value1", "key2", nil},
			errorMsg: "key2 not specified",
		},
		{
			name:     "nil at index 5",
			params:   []any{"key1", "value1", "key2", "value2", "key3", nil},
			errorMsg: "key3 not specified",
		},
		{
			name:     "multiple nils at odd indices",
			params:   []any{"key1", nil, "key2", nil, "key3", nil},
			errorMsg: "key1 not specified, key2 not specified, key3 not specified",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckRequiredParams(tt.params...)

			if err == nil {
				t.Error("expected error for nil values")
				return
			}

			if !strings.Contains(err.Error(), tt.errorMsg) {
				t.Errorf("expected error to contain '%s', got: %v", tt.errorMsg, err)
			}
		})
	}
}
